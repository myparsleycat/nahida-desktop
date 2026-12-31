package gimifx

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/draw"
	"os"
	"path/filepath"
	"strings"

	"github.com/myparsleycat/ddsutil"

	"nahida.live/desktop/internal/infra"
)

const (
	ddsHeaderSize = 148

	dxgiRGBA8    = 28
	dxgiBC5      = 83
	dxgiBC7      = 98
	dxgiBC7SRGB  = 99
	bytesPerRGBA = 4
)

// ResourcePath resolves the file of a resource, which must stay inside dir.
func ResourcePath(dir string, resource Resource) (string, error) {
	name := filepath.Clean(filepath.FromSlash(strings.ReplaceAll(resource.Values["filename"], `\`, "/")))
	if resource.Values["filename"] == "" || !filepath.IsLocal(name) {
		return "", fmt.Errorf("resource %s has no file inside the mod folder", resource.Name)
	}
	return filepath.Join(dir, name), nil
}

// ReadTexture decodes a texture. A smaller stored mipmap is read instead of
// the full image when it still has minSide pixels on its longer side; 0 always
// reads the full image.
func ReadTexture(path string, minSide uint32) (*image.NRGBA, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return DecodeTexture(data, minSide)
}

func DecodeTexture(data []byte, minSide uint32) (*image.NRGBA, error) {
	if bytes.HasPrefix(data, []byte("DDS ")) {
		dds, err := ddsutil.Read(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		var mip uint32
		for minSide > 0 && mip+1 < dds.NumMipmapLevels() && max(dds.Width(), dds.Height())>>(mip+1) >= minSide {
			mip++
		}
		return ddsutil.NRGBAFromDds(dds, mip)
	}
	decoded, _, err := infra.DecodeImage(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return ToNRGBA(decoded), nil
}

func ToNRGBA(src image.Image) *image.NRGBA {
	bounds := src.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	if _, ok := src.(*image.NRGBA); ok {
		draw.Draw(out, out.Bounds(), src, bounds.Min, draw.Src)
		return out
	}
	for y := range bounds.Dy() {
		for x := range bounds.Dx() {
			out.Set(x, y, src.At(bounds.Min.X+x, bounds.Min.Y+y))
		}
	}
	return out
}

// Resize scales a texture without mixing texels, as a lightmap needs.
func Resize(src *image.NRGBA, width, height int) *image.NRGBA {
	from := src.Bounds()
	if from.Dx() == width && from.Dy() == height {
		return src
	}
	out := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			at := src.PixOffset(x*from.Dx()/width, y*from.Dy()/height)
			copy(out.Pix[out.PixOffset(x, y):], src.Pix[at:at+4])
		}
	}
	return out
}

// Format is a texture format the tools write.
type Format struct {
	dxgi   uint32
	blocks ddsutil.ImageFormat
}

var (
	FormatRGBA8   = Format{dxgi: dxgiRGBA8}
	FormatBC5     = Format{dxgi: dxgiBC5, blocks: ddsutil.BC5RgUnorm}
	FormatBC7     = Format{dxgi: dxgiBC7, blocks: ddsutil.BC7RgbaUnorm}
	FormatBC7SRGB = Format{dxgi: dxgiBC7SRGB, blocks: ddsutil.BC7RgbaUnormSrgb}
)

// Encode compresses one mipmap level, padded to whole blocks by repeating its
// edge.
func (f Format) Encode(level *image.NRGBA) ([]byte, error) {
	width, height := level.Bounds().Dx(), level.Bounds().Dy()
	if f == FormatRGBA8 {
		return level.Pix[:width*height*bytesPerRGBA], nil
	}
	padded := padToBlocks(level)
	surface := &ddsutil.SurfaceRgba8{
		Width: uint32(padded.Bounds().Dx()), Height: uint32(padded.Bounds().Dy()), //nolint:gosec // Texture sizes.
		Depth: 1, Layers: 1, Mipmaps: 1, Data: padded.Pix,
	}
	encoded, err := surface.Encode(f.blocks, ddsutil.QualityNormal, ddsutil.MipmapsDisabled)
	if err != nil {
		return nil, err
	}
	return encoded.Data, nil
}

// EncodeDDS writes the levels, the largest first, as a DDS file.
func EncodeDDS(format Format, levels []*image.NRGBA) ([]byte, error) {
	width, height := levels[0].Bounds().Dx(), levels[0].Bounds().Dy()
	out := make([]byte, ddsHeaderSize)
	for i, level := range levels {
		data, err := format.Encode(level)
		if err != nil {
			return nil, err
		}
		if i == 0 {
			size := len(data)
			if format == FormatRGBA8 {
				size = width * bytesPerRGBA
			}
			writeDDSHeader(out, format, width, height, len(levels), size)
		}
		out = append(out, data...)
	}
	return out, nil
}

func writeDDSHeader(out []byte, format Format, width, height, levels, linearSize int) {
	const (
		flagsBase       = 0x1 | 0x2 | 0x4 | 0x1000
		flagPitch       = 0x8
		flagMipmaps     = 0x20000
		flagLinearSize  = 0x80000
		capsTexture     = 0x1000
		capsMipmaps     = 0x400008
		pixelFormatSize = 32
		fourCC          = 0x4
		texture2D       = 3
	)
	flags, caps := flagsBase|flagLinearSize, capsTexture
	if format == FormatRGBA8 {
		flags = flagsBase | flagPitch
	}
	if levels > 1 {
		flags |= flagMipmaps
		caps |= capsMipmaps
	}
	copy(out, "DDS ")
	put := func(at, value int) {
		binary.LittleEndian.PutUint32(out[at:], uint32(value)) //nolint:gosec // Header fields fit 32 bits.
	}
	for i, value := range []int{124, flags, height, width, linearSize, 0, levels} {
		put(4+i*4, value)
	}
	put(76, pixelFormatSize)
	put(80, fourCC)
	copy(out[84:], "DX10")
	put(108, caps)
	for i, value := range []int{int(format.dxgi), texture2D, 0, 1, 0} {
		put(128+i*4, value)
	}
}
