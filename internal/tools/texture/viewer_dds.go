package texture

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"math/bits"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/myparsleycat/ddsutil"
	"golang.org/x/image/draw"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

// ViewerTextureDDS returns a cached DDS or encodes pixels. Passing nil for pixels only checks the cache.
func (t *Service) ViewerTextureDDS(
	ctx context.Context, key [32]byte, width, height uint32, pixels func() ([]byte, error),
) ([]byte, error) {
	if width == 0 || height == 0 || width > 4096 || height > 4096 || width%4 != 0 || height%4 != 0 {
		return nil, fmt.Errorf("unsupported BC7 texture size %dx%d", width, height)
	}
	var filename string
	if t.appData != nil {
		dir, err := t.appData.EnsureDir(appdata.ViewerTextureCacheDir)
		if err != nil {
			t.reportViewerCache(err, "open")
		} else {
			filename = filepath.Join(dir, fmt.Sprintf("%x-%dx%d.dds", key, width, height))
		}
	}
	if pixels == nil {
		return t.cachedViewerDDS(ctx, filename, width, height), ctx.Err()
	}
	if err := t.viewerEncoding.Acquire(ctx, 1); err != nil {
		return nil, err
	}
	defer t.viewerEncoding.Release(1)
	if cached := t.cachedViewerDDS(ctx, filename, width, height); cached != nil {
		return cached, ctx.Err()
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rgba, err := pixels()
	if err != nil {
		return nil, err
	}
	encoded, err := t.encodeViewerTexture(ctx, width, height, rgba)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dds, err := encoded.ToDds()
	if err != nil {
		return nil, err
	}
	var data bytes.Buffer
	if err := dds.Write(&data); err != nil {
		return nil, err
	}
	if filename != "" {
		if err := writeViewerCacheFile(ctx, filename, data.Bytes()); err != nil {
			t.reportViewerCache(err, "write")
		} else if now := time.Now(); !now.Before(t.viewerPruneAfter) {
			t.viewerPruneAfter = now.Add(time.Minute)
			t.reportViewerCache(pruneViewerCache(ctx, filepath.Dir(filename), 2<<30, ".dds", ".key"), "prune")
		}
	}
	return data.Bytes(), ctx.Err()
}

func (t *Service) cachedViewerDDS(ctx context.Context, filename string, width, height uint32) []byte {
	if filename == "" {
		return nil
	}
	cached, err := readViewerDDS(ctx, filename, width, height)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.reportViewerCache(err, "read")
	}
	return cached
}

func (t *Service) encodeViewerTexture(
	ctx context.Context,
	width, height uint32,
	rgba []byte,
) (*ddsutil.Surface, error) {
	if len(rgba) != int(width*height*4) {
		return nil, errors.New("invalid viewer texture pixel count")
	}

	var kernel *nativeBlocks
	if t.loadNative != nil && width*height >= nativeBlockMinPixels {
		kernel = t.loadNative()
	}
	var encoded *ddsutil.Surface
	for kernel != nil && kernel.mip != 0 && width*height >= nativeBlockMinPixels && width%4 == 0 && height%4 == 0 {
		if encoded == nil {
			encoded = &ddsutil.Surface{Width: width, Height: height, Layers: 1, Depth: 1,
				Mipmaps: uint32(bits.Len32(max(width, height))), ImageFormat: ddsutil.BC7RgbaUnorm,
				Data: make([]byte, 0, viewerBC7Size(width, height))}
		}
		size := int(width * height)
		offset := len(encoded.Data)
		encoded.Data = encoded.Data[:offset+size]
		next := make([]byte, size)
		if err := kernel.encodeViewerMip(ctx, width, height, rgba, encoded.Data[offset:], next); err != nil {
			return nil, err
		}
		rgba, width, height = next, width/2, height/2
	}

	source, err := viewerMipChain(ctx, width, height, rgba)
	if err != nil {
		return nil, err
	}
	native := t.nativeEncoder(ctx)
	tail, err := encodeTexture(ctx, source, ddsutil.BC7RgbaUnorm, ddsutil.MipmapsFromSurface,
		func(format ddsutil.ImageFormat, quality ddsutil.Quality, w, h uint32, rgba, dst []byte) (bool, error) {
			if native != nil {
				return native(format, quality, w, h, rgba, dst)
			}
			return false, ctx.Err()
		})
	if err != nil || encoded == nil {
		return tail, err
	}
	encoded.Data = append(encoded.Data, tail.Data...)
	return encoded, nil
}

func viewerBC7Size(width, height uint32) int {
	total := 0
	for level := range bits.Len32(max(width, height)) {
		w, h := max(1, width>>level), max(1, height>>level)
		total += int((w+3)/4) * int((h+3)/4) * ddsutil.BC7RgbaUnorm.BlockSizeInBytes()
	}
	return total
}

func viewerMipChain(ctx context.Context, width, height uint32, rgba []byte) (*ddsutil.SurfaceRgba8, error) {
	levels := bits.Len32(max(width, height))
	total := 0
	for level := range levels {
		total += int(max(1, width>>level) * max(1, height>>level) * 4)
	}
	data := make([]byte, len(rgba), total)
	copy(data, rgba)
	// RGBA uses the channels directly so filtering preserves the viewer's straight color and alpha separately.
	previous := &image.RGBA{Pix: data, Stride: int(width * 4), Rect: image.Rect(0, 0, int(width), int(height))}
	for level := 1; level < levels; level++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		w, h := int(max(1, width>>level)), int(max(1, height>>level))
		start := len(data)
		data = data[:start+w*h*4]
		next := &image.RGBA{Pix: data[start:], Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
		draw.ApproxBiLinear.Scale(next, next.Rect, previous, previous.Rect, draw.Src, nil)
		previous = next
	}
	return &ddsutil.SurfaceRgba8{
		Width:   width,
		Height:  height,
		Depth:   1,
		Layers:  1,
		Mipmaps: uint32(levels),
		Data:    data,
	}, nil
}

func readViewerDDS(ctx context.Context, filename string, width, height uint32) ([]byte, error) {
	release, err := diskio.Acquire(ctx, filename)
	if err != nil {
		return nil, err
	}
	defer release()
	file, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	count := bits.Len32(max(width, height))
	limit := int64(148 + viewerBC7Size(width, height))
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("cached viewer DDS exceeds its size limit")
	}
	reader, err := ddsutil.NewDdsReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	meta := reader.Metadata()
	if meta.Width != width || meta.Height != height || meta.Depth != 1 || meta.Layers != 1 ||
		meta.ImageFormat != ddsutil.BC7RgbaUnorm || meta.Mipmaps != uint32(count) {
		return nil, errors.New("invalid cached viewer DDS layout")
	}
	return data, nil
}

func writeViewerCacheFile(ctx context.Context, filename string, data []byte) error {
	release, err := diskio.Acquire(ctx, filename)
	if err != nil {
		return err
	}
	defer release()
	return platform.WriteFileAtomic(filename, data, 0o600)
}

func pruneViewerCache(ctx context.Context, dir string, maxBytes int64, extensions ...string) error {
	release, err := diskio.AcquireDir(ctx, dir)
	if err != nil {
		return err
	}
	defer release()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var files []os.FileInfo
	var total int64
	for _, entry := range entries {
		ext := filepath.Ext(entry.Name())
		if !entry.Type().IsRegular() || !slices.Contains(extensions, ext) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		total += info.Size()
		files = append(files, info)
	}
	if total <= maxBytes {
		return nil
	}
	slices.SortFunc(files, func(a, b os.FileInfo) int { return a.ModTime().Compare(b.ModTime()) })
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(dir, file.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		total -= file.Size()
		if total <= maxBytes {
			break
		}
	}
	return nil
}

func (t *Service) reportViewerCache(err error, stage string) {
	if err != nil && !infra.IsCancellationError(err) {
		_ = infra.ReportError(t.log, err, "Texture.viewerDDS", infra.Diagnostic{
			Operation: "viewer-texture-cache", Stage: stage, Severity: infra.DiagnosticWarn,
		})
	}
}
