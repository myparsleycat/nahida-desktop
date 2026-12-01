package videotexture

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/myparsleycat/ddsutil"

	"nahida.live/desktop/internal/diskio"
)

// opaqueAlpha is the lowest alpha a frame may have and still play as an opaque video. Block compression leaves
// opaque frames with alpha a few steps below 255, and stacked alpha, carried in limited-range 4:2:0 luma, is no
// more exact than that.
const opaqueAlpha = 250

type frameInfo struct {
	width, height        int
	size                 int64
	srgb, alpha, mipmaps bool
	reason, detail       string
}

func inspectFrames(ctx context.Context, paths []string, report reportFunc) (map[string]frameInfo, error) {
	results := make([]frameInfo, len(paths))
	readErrs := make([]error, len(paths))
	var next atomic.Int64
	done := 0
	var progressMu sync.Mutex
	var workers sync.WaitGroup
	report.send("decode", 0, len(paths), 0, 0)
	for range min(runtime.GOMAXPROCS(0), len(paths)) {
		workers.Go(func() {
			for ctx.Err() == nil {
				index := int(next.Add(1) - 1)
				if index >= len(paths) {
					return
				}
				info, err := inspectFrame(ctx, paths[index])
				// An os.File failure comes as a PathError; anything else is the file's content.
				var pathErr *fs.PathError
				if errors.As(err, &pathErr) {
					readErrs[index] = err
				} else if err != nil {
					info.reason, info.detail = ReasonTextureFormatUnsupported, err.Error()
				}
				results[index] = info
				progressMu.Lock()
				done++
				report.send("decode", done, len(paths), 0, 0)
				progressMu.Unlock()
			}
		})
	}
	workers.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := errors.Join(readErrs...); err != nil {
		return nil, err
	}
	out := make(map[string]frameInfo, len(paths))
	for index, path := range paths {
		out[path] = results[index]
	}
	return out, nil
}

func inspectFrame(ctx context.Context, path string) (frameInfo, error) {
	mip, info, err := readMip(ctx, path)
	if err != nil || info.reason != "" {
		return info, err
	}
	rgba, err := mip.DecodeRgba8()
	if err != nil {
		return info, err
	}
	for index := 3; index < len(rgba.Data); index += 4 {
		if rgba.Data[index] < opaqueAlpha {
			info.alpha = true
			break
		}
	}
	return info, nil
}

func decodeFrame(ctx context.Context, path string) (*ddsutil.SurfaceRgba8, error) {
	mip, info, err := readMip(ctx, path)
	if err != nil {
		return nil, err
	}
	if info.reason != "" {
		return nil, errors.New(info.reason)
	}
	return mip.DecodeRgba8()
}

func readMip(ctx context.Context, path string) (*ddsutil.Surface, frameInfo, error) {
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return nil, frameInfo{}, err
	}
	defer release()
	file, err := os.Open(path)
	if err != nil {
		return nil, frameInfo{}, err
	}
	defer func() { _ = file.Close() }()
	stat, err := file.Stat()
	if err != nil {
		return nil, frameInfo{}, err
	}
	info := frameInfo{size: stat.Size()}
	layout, err := texture2D(file)
	if err != nil {
		return nil, info, err
	}
	if !layout {
		info.reason = ReasonTextureLayoutUnsupported
		return nil, info, nil
	}
	reader, err := ddsutil.NewDdsReader(file, stat.Size())
	if err != nil {
		return nil, info, err
	}
	meta := reader.Metadata()
	info.width, info.height = int(meta.Width), int(meta.Height)
	info.mipmaps = meta.Mipmaps > 1
	info.srgb, layout = textureFormat(meta.ImageFormat)
	switch {
	case !layout:
		info.reason, info.detail = ReasonTextureFormatUnsupported, meta.ImageFormat.String()
	case meta.Depth != 1 || meta.Layers != 1:
		info.reason = ReasonTextureLayoutUnsupported
	case !videoFits(info.width, info.height):
		info.reason = ReasonVideoTooLarge
	}
	if info.reason != "" {
		return nil, info, nil
	}

	// The decoder can read from memory after the disk slot has been released.
	mip, err := reader.ReadMip(0, 0)
	if err != nil {
		return nil, info, err
	}
	return mip, info, nil
}

func texture2D(file io.ReaderAt) (bool, error) {
	headerReader := io.NewSectionReader(file, 4, 144)
	header, err := ddsutil.ReadHeader(headerReader)
	if err != nil {
		return false, err
	}
	if header.Caps2&(ddsutil.Caps2VOLUME|ddsutil.Caps2CUBEMAP|ddsutil.Caps2CUBEMAP_ALLFACES) != 0 {
		return false, nil
	}
	if header.SPF.FourCC == nil || *header.SPF.FourCC != ddsutil.FourCCDX10 {
		return true, nil
	}
	dx10, err := ddsutil.ReadHeader10(headerReader)
	if err != nil {
		return false, err
	}
	return dx10.ResourceDimension == ddsutil.D3D10ResourceDimensionTexture2D &&
		dx10.ArraySize == 1 && !dx10.MiscFlag.Contains(ddsutil.MiscFlagTEXTURECUBE), nil
}

func textureFormat(format ddsutil.ImageFormat) (srgb, supported bool) {
	switch format {
	case ddsutil.BC1RgbaUnorm, ddsutil.BC2RgbaUnorm, ddsutil.BC3RgbaUnorm, ddsutil.BC7RgbaUnorm,
		ddsutil.Rgba8Unorm, ddsutil.Bgra8Unorm:
		return false, true
	case ddsutil.BC1RgbaUnormSrgb, ddsutil.BC2RgbaUnormSrgb, ddsutil.BC3RgbaUnormSrgb, ddsutil.BC7RgbaUnormSrgb,
		ddsutil.Rgba8UnormSrgb, ddsutil.Bgra8UnormSrgb:
		return true, true
	default:
		return false, false
	}
}

func videoFits(width, height int) bool {
	return int64((width+15)/16)*int64((height+15)/16) <= 36864
}
