package modelviewer

import (
	"encoding/binary"
	"errors"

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

// ParseDDS reads a block-compressed 2D DDS into its mip levels. Levels larger than the device allows
// are dropped.
func ParseDDS(data []byte) (*DDS, error) {
	if len(data) < 128 || binary.LittleEndian.Uint32(data) != ddsMagic || binary.LittleEndian.Uint32(data[4:]) != 124 {
		return nil, errors.New("invalid DDS header")
	}
	height := binary.LittleEndian.Uint32(data[12:])
	width := binary.LittleEndian.Uint32(data[16:])
	mipCount := max(binary.LittleEndian.Uint32(data[28:]), 1)
	if width == 0 || height == 0 || mipCount > 32 {
		return nil, errors.New("invalid DDS dimensions")
	}
	if binary.LittleEndian.Uint32(data[112:])&(ddsCaps2Cubemap|ddsCaps2Volume) != 0 {
		return nil, errors.New("DDS cube maps and volumes are unsupported")
	}
	offset := 128
	format := ddsLegacyFormat(string(data[84:88]))
	if binary.LittleEndian.Uint32(data[84:]) == ddsFourCCDX10 {
		if len(data) < 148 || binary.LittleEndian.Uint32(data[132:]) != 3 ||
			binary.LittleEndian.Uint32(data[140:]) != 1 {
			return nil, errors.New("DDS arrays and non-2D resources are unsupported")
		}
		format = ddsDXGIFormat(binary.LittleEndian.Uint32(data[128:]))
		offset = 148
	}
	if format == 0 {
		return nil, errors.New("unsupported DDS format")
	}
	// Direct3D needs the top level of a block-compressed texture in whole blocks.
	blockBytes := ddsBlockBytes(format)
	texture := &DDS{Format: format}
	w, h := width, height
	for range mipCount {
		pitch := max((uint64(w)+3)/4, 1) * uint64(blockBytes)
		rows := max((uint64(h)+3)/4, 1)
		if pitch > uint64(len(data)-offset)/rows {
			return nil, errors.New("DDS mip data is truncated")
		}
		size := int(pitch * rows)
		fits := w <= MaxTextureSize && h <= MaxTextureSize
		if fits && (len(texture.Mips) > 0 || (w%4 == 0 && h%4 == 0)) {
			if len(texture.Mips) == 0 {
				texture.Width, texture.Height = w, h
			}
			texture.Mips = append(texture.Mips, data[offset:offset+size])
			texture.Pitches = append(texture.Pitches, uint32(pitch))
		}
		offset += size
		w, h = max(w/2, 1), max(h/2, 1)
	}
	if len(texture.Mips) == 0 {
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
