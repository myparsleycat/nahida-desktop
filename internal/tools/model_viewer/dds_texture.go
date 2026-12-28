package modelviewer

import (
	"encoding/binary"
	"errors"
	"math"
	"math/bits"

	"github.com/myparsleycat/ddsutil"
)

const MaxTextureSize = 16384

type DDS struct {
	Format        ddsutil.DxgiFormat
	Width, Height uint32
	Mips          [][]byte
	Pitches       []uint32
}

const (
	ddsMagic        = 0x20534444
	ddsFourCCDX10   = 0x30315844
	ddsCaps2Cubemap = 0x200
	ddsCaps2Volume  = 0x200000
)

func luminanceDDS(data []byte) bool {
	return binary.LittleEndian.Uint32(data[80:]) == 0x20000 &&
		binary.LittleEndian.Uint32(data[88:]) == 8 && binary.LittleEndian.Uint32(data[92:]) == 255
}

// ParseDDS drops levels larger than the device allows.
func ParseDDS(data []byte) (*DDS, error) {
	return parseViewerDDS(data, false)
}

func parseViewerDDS(data []byte, shaderInput bool) (*DDS, error) {
	return viewerDDSLayout(data, len(data), shaderInput)
}

// Inspection passes only the header. Check all row and mip ranges against
// the file size before exposing either metadata or upload slices.
func viewerDDSLayout(data []byte, size int, shaderInput bool) (*DDS, error) {
	if len(data) < 128 || binary.LittleEndian.Uint32(data) != ddsMagic || binary.LittleEndian.Uint32(data[4:]) != 124 {
		return nil, errors.New("invalid DDS header")
	}
	height := binary.LittleEndian.Uint32(data[12:])
	width := binary.LittleEndian.Uint32(data[16:])
	mipCount := max(binary.LittleEndian.Uint32(data[28:]), 1)
	if width == 0 || height == 0 || mipCount > 32 || int(mipCount) > bits.Len32(max(width, height)) {
		return nil, errors.New("invalid DDS dimensions")
	}
	if binary.LittleEndian.Uint32(data[112:])&(ddsCaps2Cubemap|ddsCaps2Volume) != 0 {
		return nil, errors.New("DDS cube maps and volumes are unsupported")
	}
	offset := 128
	format := ddsLegacyFormat(string(data[84:88]))
	if luminanceDDS(data) {
		format = 61
	}
	if binary.LittleEndian.Uint32(data[84:]) == ddsFourCCDX10 {
		if len(data) < 148 || binary.LittleEndian.Uint32(data[132:]) != 3 ||
			binary.LittleEndian.Uint32(data[136:])&4 != 0 ||
			binary.LittleEndian.Uint32(data[140:]) != 1 {
			return nil, errors.New("DDS arrays and non-2D resources are unsupported")
		}
		dxgi := binary.LittleEndian.Uint32(data[128:])
		format = ddsDXGIFormat(dxgi)
		if dxgi == 61 || shaderInput && (dxgi == 28 || dxgi == 29 || dxgi == 35 || dxgi == 42 || dxgi == 49) {
			format = ddsutil.DxgiFormat(dxgi)
		}
		offset = 148
	}
	if format == 0 {
		return nil, errors.New("unsupported DDS format")
	}
	// Direct3D needs the top level of a block-compressed texture in whole blocks.
	blockBytes := ddsBlockBytes(format)
	pixelBytes := map[ddsutil.DxgiFormat]uint64{28: 4, 29: 4, 35: 4, 42: 4, 49: 2, 61: 1}[format]
	texture := &DDS{Format: format}
	w, h := width, height
	for level := range mipCount {
		pitch := max((uint64(w)+3)/4, 1) * uint64(blockBytes)
		rows := max((uint64(h)+3)/4, 1)
		if pixelBytes > 0 {
			rows, pitch = uint64(h), uint64(w)*pixelBytes
			if level == 0 && binary.LittleEndian.Uint32(data[8:])&8 != 0 {
				declared := uint64(binary.LittleEndian.Uint32(data[20:]))
				if declared < pitch {
					return nil, errors.New("invalid DDS row pitch")
				}
				pitch = declared
			}
		}
		if pitch > uint64(size-offset)/rows || pitch > math.MaxUint32 {
			return nil, errors.New("DDS mip data is truncated")
		}
		length := int(pitch * rows)
		fits := w <= MaxTextureSize && h <= MaxTextureSize
		if fits && (pixelBytes > 0 || len(texture.Pitches) > 0 || (w%4 == 0 && h%4 == 0)) {
			if len(texture.Pitches) == 0 {
				texture.Width, texture.Height = w, h
			}
			if len(data) == size {
				texture.Mips = append(texture.Mips, data[offset:offset+length])
			}
			texture.Pitches = append(texture.Pitches, uint32(pitch))
		}
		offset += length
		w, h = max(w/2, 1), max(h/2, 1)
	}
	if len(texture.Pitches) == 0 {
		return nil, errors.New("DDS has no level the device can sample")
	}
	return texture, nil
}

func ddsLegacyFormat(fourCC string) ddsutil.DxgiFormat {
	switch fourCC {
	case "DXT1":
		return ddsutil.DxgiFormatBC1_UNorm
	case "DXT2", "DXT3":
		return ddsutil.DxgiFormatBC2_UNorm
	case "DXT4", "DXT5":
		return ddsutil.DxgiFormatBC3_UNorm
	case "ATI1", "BC4U":
		return ddsutil.DxgiFormatBC4_UNorm
	case "BC4S":
		return ddsutil.DxgiFormatBC4_SNorm
	case "ATI2", "BC5U":
		return ddsutil.DxgiFormatBC5_UNorm
	case "BC5S":
		return ddsutil.DxgiFormatBC5_SNorm
	}
	return 0
}

// The viewer's shaders handle sRGB conversion, so sRGB formats use UNORM views.
func ddsDXGIFormat(format uint32) ddsutil.DxgiFormat {
	switch format {
	case 70, 71, 72:
		return ddsutil.DxgiFormatBC1_UNorm
	case 73, 74, 75:
		return ddsutil.DxgiFormatBC2_UNorm
	case 76, 77, 78:
		return ddsutil.DxgiFormatBC3_UNorm
	case 79, 80:
		return ddsutil.DxgiFormatBC4_UNorm
	case 81:
		return ddsutil.DxgiFormatBC4_SNorm
	case 82, 83:
		return ddsutil.DxgiFormatBC5_UNorm
	case 84:
		return ddsutil.DxgiFormatBC5_SNorm
	case 94, 95:
		return ddsutil.DxgiFormatBC6H_UF16
	case 96:
		return ddsutil.DxgiFormatBC6H_SF16
	case 97, 98, 99:
		return ddsutil.DxgiFormatBC7_UNorm
	}
	return 0
}

func ddsBlockBytes(format ddsutil.DxgiFormat) int {
	if format == ddsutil.DxgiFormatBC1_UNorm || format == ddsutil.DxgiFormatBC4_UNorm ||
		format == ddsutil.DxgiFormatBC4_SNorm {
		return 8
	}
	return 16
}
