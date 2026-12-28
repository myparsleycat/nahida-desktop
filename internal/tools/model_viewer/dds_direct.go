package modelviewer

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"strings"

	"github.com/myparsleycat/ddsutil"

	"nahida.live/desktop/internal/diskio"
)

const modelViewerDDSPreviewMaxDimension uint32 = 2048

const modelViewerGridPreviewDDSDimension uint32 = 512
const modelViewerDDSPreviewReadBufferBytes = 64 * 1024

type modelViewerDDSPreviewPlan struct {
	baseWidth    uint32
	baseHeight   uint32
	width        uint32
	height       uint32
	sourceWidth  uint32
	sourceHeight uint32
	sourceMip    uint32
	copyMip      bool
}

type modelViewerDDSMetadata struct {
	Format           string
	Width            uint32
	Height           uint32
	MipCount         uint32
	AutoInvertAlpha  bool
	AutoCoverageMask bool
	AutoOutlineMask  bool
}

func (d ddsDecoder) prepareFallback(ctx context.Context, path string, maxDimension uint32) ([]byte, error) {
	decoded, err := d.fallbackSource(ctx, path, maxDimension)
	if err != nil {
		return nil, err
	}
	prepared, err := encodeModelViewerPreparedTextureWithAlpha(
		ctx,
		decoded,
		path,
		"",
		modelViewerUncompressedPNGFormat,
		100,
		false,
	)
	if err != nil {
		return nil, err
	}
	return prepared.bytes, nil
}

func (d ddsDecoder) fallbackSource(
	ctx context.Context,
	path string,
	maxDimension uint32,
) (*modelViewerDecodedTexture, error) {
	if maxDimension == 0 {
		return d.decodeTextureSource(ctx, path)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxModelViewerBufferFileBytes {
		return nil, fmt.Errorf("viewer texture file is too large or invalid: %s", path)
	}

	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return nil, err
	}
	rgba, err := d.decodeWithMip(
		path,
		info.Size(),
		func(width, height, mipmaps uint32) (uint32, uint32, uint32) {
			// Resample from the smallest stored mip that still covers the limit.
			mipmap := uint32(0)
			for mipmap+1 < mipmaps &&
				max(ddsutil.MipDimension(width, mipmap+1), ddsutil.MipDimension(height, mipmap+1)) >= maxDimension {
				mipmap++
			}
			targetWidth, targetHeight := fitModelViewerDDSPreview(width, height, maxDimension)
			return mipmap, targetWidth, targetHeight
		},
	)
	release()
	if err != nil {
		return nil, err
	}
	return analyzeModelViewerTexture(rgba), nil
}

func prepareModelViewerDDSPreview(
	ctx context.Context,
	path string,
	expected modelViewerDDSMetadata,
) ([]byte, error) {
	return prepareModelViewerDDSPreviewWithLimit(ctx, path, expected, modelViewerDDSPreviewMaxDimension)
}

func prepareModelViewerDDSPreviewWithLimit(
	ctx context.Context,
	path string,
	expected modelViewerDDSMetadata,
	maxDimension uint32,
) ([]byte, error) {
	surface, err := readModelViewerDDSPreviewSurface(ctx, path, expected, maxDimension)
	if err != nil {
		return nil, err
	}
	return encodeModelViewerDDSSurface(ctx, surface)
}

func readModelViewerDDSPreviewSurface(
	ctx context.Context,
	path string,
	expected modelViewerDDSMetadata,
	maxDimension uint32,
) (*ddsutil.Surface, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return nil, err
	}
	defer release()

	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxModelViewerBufferFileBytes {
		return nil, fmt.Errorf("viewer texture file is too large or invalid: %s", path)
	}
	reader, err := newModelViewerDDSReader(file, info.Size())
	if err != nil {
		return nil, err
	}
	metadata := reader.Metadata()
	format, supported := modelViewerDDSFormat(metadata.ImageFormat)
	if !supported || metadata.Depth != 1 || metadata.Layers != 1 ||
		format != expected.Format || metadata.Width != expected.Width || metadata.Height != expected.Height ||
		metadata.Mipmaps != expected.MipCount {
		return nil, fmt.Errorf("DDS metadata changed while preparing model viewer preview: %s", path)
	}
	plan, needed := modelViewerDDSPreviewPlanFor(expected, maxDimension)
	if !needed {
		return nil, fmt.Errorf("DDS does not need a model viewer preview: %s", path)
	}

	var surface *ddsutil.Surface
	if plan.copyMip {
		surface, err = reader.ReadMip(0, plan.sourceMip)
	} else {
		var data []byte
		data, err = readModelViewerDDSDecimatedMip(ctx, file, metadata.ImageFormat, plan)
		if err == nil {
			surface = &ddsutil.Surface{
				Width:       plan.width,
				Height:      plan.height,
				Depth:       1,
				Layers:      1,
				Mipmaps:     1,
				ImageFormat: metadata.ImageFormat,
				Data:        data,
			}
		}
	}
	return surface, err
}

func modelViewerDDSPreviewPlanFor(
	metadata modelViewerDDSMetadata,
	maxDimension uint32,
) (modelViewerDDSPreviewPlan, bool) {
	if maxDimension == 0 || metadata.Width == 0 || metadata.Height == 0 || metadata.MipCount == 0 ||
		max(metadata.Width, metadata.Height) <= maxDimension {
		return modelViewerDDSPreviewPlan{}, false
	}

	width, height := metadata.Width, metadata.Height
	for mip := range metadata.MipCount {
		if max(width, height) <= maxDimension {
			return modelViewerDDSPreviewPlan{
				baseWidth: metadata.Width, baseHeight: metadata.Height,
				width: width, height: height, sourceWidth: width, sourceHeight: height, sourceMip: mip, copyMip: true,
			}, true
		}
		if mip+1 < metadata.MipCount {
			width, height = max(1, width/2), max(1, height/2)
		}
	}

	targetWidth, targetHeight := fitModelViewerDDSPreview(width, height, maxDimension)
	return modelViewerDDSPreviewPlan{
		baseWidth:    metadata.Width,
		baseHeight:   metadata.Height,
		width:        targetWidth,
		height:       targetHeight,
		sourceWidth:  width,
		sourceHeight: height,
		sourceMip:    metadata.MipCount - 1,
	}, true
}

// modelViewerDDSPreviewLimit returns the size limit for the compressed preview.
// The preferred size is served compressed only from a stored mip; block
// decimation is too lossy for it, so resample reports that the texture must be
// decoded and scaled into the fallback image instead.
func modelViewerDDSPreviewLimit(
	metadata modelViewerDDSMetadata,
	options modelViewerPayloadOptions,
) (limit uint32, resample bool) {
	plan, needed := modelViewerDDSPreviewPlanFor(metadata, options.ddsPreviewPreferredDimension)
	if !needed {
		return options.ddsPreviewMaxDimension, false
	}
	if plan.copyMip {
		return options.ddsPreviewPreferredDimension, false
	}
	return options.ddsPreviewMaxDimension, true
}

func fitModelViewerDDSPreview(width, height, maxDimension uint32) (uint32, uint32) {
	if max(width, height) <= maxDimension {
		return width, height
	}
	if width >= height {
		return maxDimension, max(1, uint32((uint64(height)*uint64(maxDimension)+uint64(width)/2)/uint64(width)))
	}
	return max(1, uint32((uint64(width)*uint64(maxDimension)+uint64(height)/2)/uint64(height))), maxDimension
}

// readModelViewerDDSDecimatedMip keeps one already-compressed block for each
// destination block. The lossy block-space sampling avoids both pixel decode
// and BC re-encoding on the model viewer's first load.
func readModelViewerDDSDecimatedMip(
	ctx context.Context,
	file *os.File,
	format ddsutil.ImageFormat,
	plan modelViewerDDSPreviewPlan,
) ([]byte, error) {
	blockBytes, ok := modelViewerDDSBlockBytes(format)
	if !ok {
		return nil, fmt.Errorf("unsupported DDS preview format: %v", format)
	}
	offset, err := ddsMipOffset(file, plan.baseWidth, plan.baseHeight, plan.sourceMip, blockBytes)
	if err != nil {
		return nil, err
	}
	sourceBlocksX := modelViewerDDSBlocks(plan.sourceWidth)
	sourceBlocksY := modelViewerDDSBlocks(plan.sourceHeight)
	targetBlocksX := modelViewerDDSBlocks(plan.width)
	targetBlocksY := modelViewerDDSBlocks(plan.height)
	sourceRowBytes := sourceBlocksX * uint64(blockBytes)
	targetRowBytes := targetBlocksX * uint64(blockBytes)
	outputBytes := targetRowBytes * targetBlocksY
	if sourceRowBytes > uint64(maxModelViewerBufferFileBytes) || outputBytes > uint64(maxModelViewerBufferFileBytes) ||
		outputBytes > uint64(^uint(0)>>1) {
		return nil, fmt.Errorf("DDS preview dimensions are too large")
	}
	sourceWindow := make([]byte, min(int(sourceRowBytes), modelViewerDDSPreviewReadBufferBytes))
	output := make([]byte, int(outputBytes))
	for targetY := range targetBlocksY {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		// Sampling block centers avoids the top-left bias of a simple stride.
		sourceY := ((2*targetY + 1) * sourceBlocksY) / (2 * targetBlocksY)
		rowOffset := offset + int64(sourceY*sourceRowBytes)
		targetRow := output[targetY*targetRowBytes : (targetY+1)*targetRowBytes]
		loadedWindowStart := sourceRowBytes
		for targetX := range targetBlocksX {
			sourceX := ((2*targetX + 1) * sourceBlocksX) / (2 * targetBlocksX)
			sourceStart := sourceX * uint64(blockBytes)
			windowBytes := uint64(len(sourceWindow))
			windowStart := (sourceStart / windowBytes) * windowBytes
			if windowStart != loadedWindowStart {
				readWindow := sourceWindow[:min(windowBytes, sourceRowBytes-windowStart)]
				read, readErr := file.ReadAt(readWindow, rowOffset+int64(windowStart))
				if readErr != nil && (readErr != io.EOF || read != len(readWindow)) {
					return nil, fmt.Errorf("read DDS preview source row: %w", readErr)
				}
				if read != len(readWindow) {
					return nil, io.ErrUnexpectedEOF
				}
				loadedWindowStart = windowStart
			}

			targetStart := targetX * uint64(blockBytes)
			windowBlockStart := sourceStart - loadedWindowStart
			copy(
				targetRow[targetStart:targetStart+uint64(blockBytes)],
				sourceWindow[windowBlockStart:windowBlockStart+uint64(blockBytes)],
			)
		}
	}
	return output, nil
}

func ddsMipOffset(file *os.File, width, height, mip uint32, blockBytes int) (int64, error) {
	headerBytes, err := modelViewerDDSHeaderBytes(file)
	if err != nil {
		return 0, err
	}
	offset := int64(headerBytes)

	for range mip {
		mipBytes := modelViewerDDSMipBytes(width, height, blockBytes)
		if mipBytes > uint64(maxModelViewerBufferFileBytes) {
			return 0, fmt.Errorf("DDS preview source mip is too large")
		}
		offset += int64(mipBytes)
		width, height = max(1, width/2), max(1, height/2)
	}

	return offset, nil
}

func (d ddsDecoder) decodeBC7(
	file *os.File,
	size int64,
	meta ddsutil.DdsMetadata,
	mip, targetWidth, targetHeight uint32,
) (*image.NRGBA, error) {
	const blockBytes = 16
	offset, err := ddsMipOffset(file, meta.Width, meta.Height, mip, blockBytes)
	if err != nil {
		return nil, err
	}
	width, height := ddsutil.MipDimension(meta.Width, mip), ddsutil.MipDimension(meta.Height, mip)
	if offset > size || modelViewerDDSMipBytes(width, height, blockBytes) > uint64(size-offset) {
		return nil, ddsutil.ErrShortFile
	}

	row := make([]byte, modelViewerDDSBlocks(width)*blockBytes)
	out := image.NewNRGBA(image.Rect(0, 0, int(targetWidth), int(targetHeight)))
	previous := ^uint32(0)
	for y := range targetHeight {
		srcY := uint32(uint64(y) * uint64(height) / uint64(targetHeight))
		if block := srcY / 4; block != previous {
			if _, err := file.ReadAt(row, offset+int64(block)*int64(len(row))); err != nil {
				return nil, err
			}
			previous = block
		}
		start := int(y) * out.Stride
		d.decodeBC7Row(row, width, out.Pix[start:start+out.Stride], srcY%4)
	}
	return out, nil
}

func modelViewerDDSHeaderBytes(file *os.File) (int, error) {
	header := make([]byte, 128)
	if _, err := file.ReadAt(header, 0); err != nil {
		return 0, fmt.Errorf("read DDS header: %w", err)
	}
	if binary.LittleEndian.Uint32(header[:4]) != 0x20534444 {
		return 0, fmt.Errorf("invalid DDS magic")
	}
	if string(header[84:88]) == "DX10" {
		return 148, nil
	}
	return 128, nil
}

func modelViewerDDSMipBytes(width, height uint32, blockBytes int) uint64 {
	return modelViewerDDSBlocks(width) * modelViewerDDSBlocks(height) * uint64(blockBytes)
}

func modelViewerDDSBlocks(dimension uint32) uint64 {
	return max(uint64(1), (uint64(dimension)+3)/4)
}

func modelViewerDDSBlockBytes(format ddsutil.ImageFormat) (int, bool) {
	switch format {
	case ddsutil.BC1RgbaUnorm, ddsutil.BC1RgbaUnormSrgb, ddsutil.BC4RUnorm, ddsutil.BC4RSnorm:
		return 8, true
	case ddsutil.BC2RgbaUnorm, ddsutil.BC2RgbaUnormSrgb,
		ddsutil.BC3RgbaUnorm, ddsutil.BC3RgbaUnormSrgb,
		ddsutil.BC5RgUnorm, ddsutil.BC5RgSnorm,
		ddsutil.BC6hRgbUfloat, ddsutil.BC6hRgbSfloat,
		ddsutil.BC7RgbaUnorm, ddsutil.BC7RgbaUnormSrgb:
		return 16, true
	default:
		return 0, false
	}
}

func encodeModelViewerDDSSurface(ctx context.Context, surface *ddsutil.Surface) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dds, err := surface.ToDds()
	if err != nil {
		return nil, err
	}
	var output bytes.Buffer
	output.Grow(148 + len(surface.Data))
	if err = dds.Write(&output); err != nil {
		return nil, err
	}
	return output.Bytes(), ctx.Err()
}

func (d ddsDecoder) inspect(ctx context.Context, path string) (modelViewerDDSMetadata, error) {
	if err := ctx.Err(); err != nil {
		return modelViewerDDSMetadata{}, err
	}
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return modelViewerDDSMetadata{}, err
	}
	defer release()

	file, err := os.Open(path)
	if err != nil {
		return modelViewerDDSMetadata{}, err
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil {
		return modelViewerDDSMetadata{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxModelViewerBufferFileBytes {
		return modelViewerDDSMetadata{}, fmt.Errorf("viewer texture file is too large or invalid: %s", path)
	}
	reader, err := newModelViewerDDSReader(file, info.Size())
	var format string
	if err == nil {
		format, _ = modelViewerDDSFormat(reader.Metadata().ImageFormat)
	}
	if format == "" {
		var header [148]byte
		n, _ := file.ReadAt(header[:], 0)
		if n >= 128 &&
			(luminanceDDS(header[:]) || n == 148 && string(header[84:88]) == "DX10" && binary.LittleEndian.Uint32(header[128:]) == 61) {
			layout, layoutErr := viewerDDSLayout(header[:n], int(info.Size()), false)
			if layoutErr != nil {
				return modelViewerDDSMetadata{}, layoutErr
			}
			return modelViewerDDSMetadata{
				Format:   "r8-unorm",
				Width:    layout.Width,
				Height:   layout.Height,
				MipCount: uint32(len(layout.Pitches)),
			}, ctx.Err()
		}
	}
	if err != nil {
		return modelViewerDDSMetadata{}, err
	}
	metadata := reader.Metadata()
	if metadata.Depth != 1 || metadata.Layers != 1 {
		format = ""
	}
	autoInvertAlpha, autoCoverageMask, autoOutlineMask := false, false, false
	if modelViewerDDSFormatHasAlpha(format) {
		mipmap, width, height := wwmiHintMipmap(metadata.Width, metadata.Height, metadata.Mipmaps)
		rgba, decodeErr := d.decodeMip(file, info.Size(), reader, mipmap, width, height)
		if decodeErr == nil {
			autoInvertAlpha = modelViewerTextureShouldInvertAlpha("", analyzeModelViewerTexture(rgba))
			autoCoverageMask = modelViewerTextureIsCoverageMask(rgba)
			autoOutlineMask = modelViewerTextureIsOutlineMask(rgba)
		}
	}
	if err := ctx.Err(); err != nil {
		return modelViewerDDSMetadata{}, err
	}
	return modelViewerDDSMetadata{
		Format:           format,
		Width:            metadata.Width,
		Height:           metadata.Height,
		MipCount:         metadata.Mipmaps,
		AutoInvertAlpha:  autoInvertAlpha,
		AutoCoverageMask: autoCoverageMask,
		AutoOutlineMask:  autoOutlineMask,
	}, nil
}

func modelViewerDDSFormatHasAlpha(format string) bool {
	return strings.HasPrefix(format, "bc1-") || strings.HasPrefix(format, "bc2-") ||
		strings.HasPrefix(format, "bc3-") || strings.HasPrefix(format, "bc7-")
}

// ddsutil v0.2.0 recognizes BC4U and BC5U in the codec but rejects their legacy
// container format. Expose a DX10 header without copying or changing the source payload.
func newModelViewerDDSReader(source io.ReaderAt, size int64) (*ddsutil.DdsReader, error) {
	reader, err := ddsutil.NewDdsReader(source, size)
	if !errors.Is(err, ddsutil.ErrUnsupportedFormat) {
		return reader, err
	}
	var header [148]byte
	if _, readErr := source.ReadAt(header[:128], 0); readErr != nil ||
		binary.LittleEndian.Uint32(header[112:116]) != 0 {
		return nil, err
	}
	var format ddsutil.DxgiFormat
	switch string(header[84:88]) {
	case "BC4U":
		format = ddsutil.DxgiFormatBC4_UNorm
	case "BC5U":
		format = ddsutil.DxgiFormatBC5_UNorm
	default:
		return nil, err
	}
	copy(header[84:88], "DX10")
	binary.LittleEndian.PutUint32(header[128:132], uint32(format))
	binary.LittleEndian.PutUint32(header[132:136], uint32(ddsutil.D3D10ResourceDimensionTexture2D))
	binary.LittleEndian.PutUint32(header[140:144], 1)
	return ddsutil.NewDdsReader(modelViewerDDSHeaderReader{source: source, header: header}, size+20)
}

type modelViewerDDSHeaderReader struct {
	source io.ReaderAt
	header [148]byte
}

func (r modelViewerDDSHeaderReader) ReadAt(buffer []byte, offset int64) (int, error) {
	if offset < 0 {
		return 0, fmt.Errorf("negative DDS read offset: %d", offset)
	}
	n := 0
	if offset < int64(len(r.header)) {
		n = copy(buffer, r.header[offset:])
		offset += int64(n)
	}
	if n == len(buffer) {
		return n, nil
	}
	read, err := r.source.ReadAt(buffer[n:], offset-20)
	return n + read, err
}

func modelViewerDDSFormat(format ddsutil.ImageFormat) (string, bool) {
	formats := map[ddsutil.ImageFormat]string{
		ddsutil.BC1RgbaUnorm:     "bc1-unorm",
		ddsutil.BC1RgbaUnormSrgb: "bc1-unorm-srgb",
		ddsutil.BC2RgbaUnorm:     "bc2-unorm",
		ddsutil.BC2RgbaUnormSrgb: "bc2-unorm-srgb",
		ddsutil.BC3RgbaUnorm:     "bc3-unorm",
		ddsutil.BC3RgbaUnormSrgb: "bc3-unorm-srgb",
		ddsutil.BC4RUnorm:        "bc4-unorm",
		ddsutil.BC4RSnorm:        "bc4-snorm",
		ddsutil.BC5RgUnorm:       "bc5-unorm",
		ddsutil.BC5RgSnorm:       "bc5-snorm",
		ddsutil.BC6hRgbUfloat:    "bc6h-ufloat",
		ddsutil.BC6hRgbSfloat:    "bc6h-sfloat",
		ddsutil.BC7RgbaUnorm:     "bc7-unorm",
		ddsutil.BC7RgbaUnormSrgb: "bc7-unorm-srgb",
	}
	value, ok := formats[format]
	return value, ok
}
