package mipmaps

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"
	"path/filepath"
	"strings"
	"sync"

	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

const (
	headerSize = 148
	// marker and the header fields it replaces sit in dwReserved1, which no
	// loader reads, so removing the levels gives back the original bytes.
	markerAt  = 32
	markerEnd = 60
	marker    = "MIPTOOL1"
	// ownerAt keeps what another tool wrote where the marker goes.
	ownerAt = 56

	minSide = 256
	maxSide = 1 << 14

	flagMipmaps = 0x20000
	capsMipmaps = 0x401008
	dxgiBC5     = 83
	dxgiBC7     = 98
	dxgiBC7SRGB = 99
)

var errUnsupported = errors.New("unsupported texture")

type kind int

const (
	kindOther kind = iota
	kindDiffuse
	kindLightMap
	kindNormal
)

func kindOf(name string) kind {
	name = strings.ToLower(strings.TrimSuffix(filepath.Base(name), filepath.Ext(name)))
	switch {
	case strings.Contains(name, "ramp"), strings.Contains(name, "mask"):
		return kindOther
	case strings.Contains(name, "lightmap"):
		return kindLightMap
	case strings.Contains(name, "normal"):
		return kindNormal
	case strings.Contains(name, "diffuse"):
		return kindDiffuse
	}
	return kindOther
}

type header struct {
	width, height, levels int
	dxgi                  uint32
	marked                bool
}

func field(data []byte, at int) uint32 { return binary.LittleEndian.Uint32(data[at:]) }

func setField(data []byte, at int, value uint32) { binary.LittleEndian.PutUint32(data[at:], value) }

func readHeader(data []byte) (header, error) {
	if len(data) < headerSize || !bytes.HasPrefix(data, []byte("DDS ")) || string(data[84:88]) != "DX10" {
		return header{}, errUnsupported
	}
	const texture2D, cubeFlag = 3, 4
	h := header{
		width: int(field(data, 16)), height: int(field(data, 12)), levels: max(int(field(data, 28)), 1),
		dxgi:   field(data, 128),
		marked: string(data[markerAt:markerAt+len(marker)]) == marker,
	}
	if h.dxgi != dxgiBC5 && h.dxgi != dxgiBC7 && h.dxgi != dxgiBC7SRGB ||
		field(data, 132) != texture2D || field(data, 136)&cubeFlag != 0 || field(data, 140) != 1 ||
		h.width <= 0 || h.height <= 0 || h.width > maxSide || h.height > maxSide {
		return h, errUnsupported
	}
	return h, nil
}

func stateOf(name string, data []byte) State {
	if kindOf(name) == kindOther {
		return StateOther
	}
	h, err := readHeader(data)
	switch {
	case err != nil:
		return StateOther
	case h.marked:
		return StateAdded
	case h.levels > 1:
		return StatePresent
	case min(h.width, h.height) < minSide || h.width%4 != 0 || h.height%4 != 0:
		return StateOther
	}
	return StateMissing
}

// level is one mipmap level. Diffuse colors are averaged in linear light.
type level struct {
	width, height int
	rgb           []float32
	alpha         []float32
}

var toLinear = sync.OnceValue(func() *[256]float32 {
	var table [256]float32
	for i := range table {
		c := float64(i) / 255
		if c <= 0.04045 {
			table[i] = float32(c / 12.92)
		} else {
			table[i] = float32(math.Pow((c+0.055)/1.055, 2.4))
		}
	}
	return &table
})

func fromImage(img *image.NRGBA, gamma bool) level {
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	out := level{
		width: width, height: height,
		rgb: make([]float32, width*height*3), alpha: make([]float32, width*height),
	}
	linear := toLinear()
	for i := range width * height {
		for c := range 3 {
			value := img.Pix[i*4+c]
			if gamma {
				out.rgb[i*3+c] = linear[value]
			} else {
				out.rgb[i*3+c] = float32(value)
			}
		}
		out.alpha[i] = float32(img.Pix[i*4+3])
	}
	return out
}

func (l level) image(gamma bool) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, l.width, l.height))
	for i := range l.width * l.height {
		for c := range 3 {
			value := float64(l.rgb[i*3+c])
			if gamma {
				if value <= 0.0031308 {
					value *= 12.92 * 255
				} else {
					value = (1.055*math.Pow(value, 1/2.4) - 0.055) * 255
				}
			}
			img.Pix[i*4+c] = clampByte(value)
		}
		img.Pix[i*4+3] = clampByte(float64(l.alpha[i]))
	}
	return img
}

func clampByte(value float64) uint8 { return uint8(min(max(math.RoundToEven(value), 0), 255)) }

// half averages each block of four pixels. A lightmap's alpha is a material
// number, so its blocks keep one of the four numbers instead.
func (l level) half(materials bool) level {
	out := level{width: max(l.width/2, 1), height: max(l.height/2, 1)}
	out.rgb, out.alpha = make([]float32, out.width*out.height*3), make([]float32, out.width*out.height)
	for y := range out.height {
		top, bottom := min(2*y, l.height-1), min(2*y+1, l.height-1)
		for x := range out.width {
			left, right := min(2*x, l.width-1), min(2*x+1, l.width-1)
			block := [4]int{top*l.width + left, top*l.width + right, bottom*l.width + left, bottom*l.width + right}
			at := y*out.width + x
			for c := range 3 {
				var sum float32
				for _, i := range block {
					sum += l.rgb[i*3+c]
				}
				out.rgb[at*3+c] = sum / 4
			}
			alpha := [4]float32{l.alpha[block[0]], l.alpha[block[1]], l.alpha[block[2]], l.alpha[block[3]]}
			if materials {
				out.alpha[at] = typical(alpha, x+y)
			} else {
				out.alpha[at] = (alpha[0] + alpha[1] + alpha[2] + alpha[3]) / 4
			}
		}
	}
	return out
}

// typical is the value closest to the others. Ties go to a corner that turns
// with the position, so that no side of a border grows from level to level.
func typical(values [4]float32, turn int) float32 {
	best, bestCost := values[0], float32(math.MaxFloat32)
	for i, value := range values {
		cost := float32((i+turn)%4) * 0.1
		for _, other := range values {
			cost += max(value-other, other-value)
		}
		if cost < bestCost {
			best, bestCost = value, cost
		}
	}
	return best
}

// Add appends the missing levels to a texture without touching the full image.
func Add(ctx context.Context, name string, data []byte) ([]byte, error) {
	h, err := readHeader(data)
	if err != nil {
		return nil, err
	}
	if stateOf(name, data) != StateMissing || len(data) != headerSize+h.width*h.height ||
		bytes.Count(data[markerAt+4:markerEnd], []byte{0}) != markerEnd-markerAt-4 {
		return nil, errUnsupported
	}
	full, err := gimifx.DecodeTexture(data, 0)
	if err != nil {
		return nil, err
	}

	format := gimifx.FormatBC7
	switch h.dxgi {
	case dxgiBC5:
		format = gimifx.FormatBC5
	case dxgiBC7SRGB:
		format = gimifx.FormatBC7SRGB
	}
	texture := kindOf(name)
	gamma := texture == kindDiffuse
	out := bytes.Clone(data)
	levels := uint32(1)
	for current := fromImage(full, gamma); current.width > 1 || current.height > 1; levels++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		current = current.half(texture == kindLightMap)
		var encoded []byte
		if texture == kindLightMap && format != gimifx.FormatBC5 {
			encoded, err = gimifx.EncodeMaterials(current.image(gamma), format)
		} else {
			encoded, err = format.Encode(current.image(gamma))
		}
		if err != nil {
			return nil, err
		}
		out = append(out, encoded...)
	}

	copy(out[markerAt:], marker)
	setField(out, 40, field(data, 8))
	setField(out, 44, field(data, 28))
	setField(out, 48, field(data, 108))
	setField(out, 52, uint32(len(data))) //nolint:gosec // maxSide bounds the size below 1 GiB.
	setField(out, ownerAt, field(data, markerAt))
	setField(out, 8, field(data, 8)|flagMipmaps)
	setField(out, 28, levels)
	setField(out, 108, field(data, 108)|capsMipmaps)
	if restored, err := remove(out); err != nil || !bytes.Equal(restored, data) {
		return nil, errors.Join(fmt.Errorf("mipmaps of %q could not be removed again", name), err)
	}
	return out, nil
}

// remove gives back the bytes the texture had before Add.
func remove(data []byte) ([]byte, error) {
	h, err := readHeader(data)
	if err != nil {
		return nil, err
	}
	size := int(field(data, 52))
	if !h.marked || size < headerSize || size > len(data) {
		return nil, errUnsupported
	}
	out := bytes.Clone(data[:size])
	flags, levels, caps := field(data, 40), field(data, 44), field(data, 48)
	clear(out[markerAt:markerEnd])
	setField(out, markerAt, field(data, ownerAt))
	setField(out, 8, flags)
	setField(out, 28, levels)
	setField(out, 108, caps)
	return out, nil
}
