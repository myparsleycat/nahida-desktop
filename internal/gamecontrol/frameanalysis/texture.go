package frameanalysis

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"strconv"
	"strings"

	"github.com/myparsleycat/ddsutil"
)

type Texture struct {
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	Mip         uint32 `json:"mip"`
	Layer       uint32 `json:"layer"`
	Mips        uint32 `json:"mips"`
	Layers      uint32 `json:"layers"`
	Format      string `json:"format"`
	Fingerprint string `json:"dds_fingerprint"`
	DHash       string `json:"dds_dhash"`
	Pixels      []byte `json:"-"`
}

func Decode(data []byte, mip, layer uint32) (Texture, error) {
	var t Texture
	if len(data) < 128 {
		return t, errors.New("INVALID_DDS: missing header")
	}
	header := 128
	if string(data[84:88]) == "DX10" {
		header = 148
	}
	dds, err := ddsutil.Read(bytes.NewReader(data[:min(len(data), header)]))
	if err != nil {
		return t, fmt.Errorf("INVALID_DDS: %w", err)
	}
	dds.Data = data[header:]
	surface, err := ddsutil.SurfaceFromDds(dds)
	if err != nil {
		return t, fmt.Errorf("UNSUPPORTED_DDS: %w", err)
	}
	if surface.Depth != 1 || surface.Layers > 2048 || dds.NumArrayLayers() > 2048 || surface.Mipmaps > 15 ||
		max(surface.Width, surface.Height) > 16384 ||
		uint64(surface.Width)*uint64(surface.Height) > 16<<20 {
		return t, errors.New(
			"UNSUPPORTED_DDS: expected a 2D texture with at most 16 million pixels, 2048 layers and 15 mips",
		)
	}
	if layer >= surface.Layers || mip >= surface.Mipmaps {
		return t, errors.New("INVALID_ARGUMENT: subresource is outside the DDS")
	}
	decoded, err := surface.DecodeLayersMipmapsRgba8(layer, layer+1, mip, mip+1)
	if err != nil {
		return t, fmt.Errorf("DDS_DECODE: %w", err)
	}
	t = Texture{
		Width:  int(decoded.Width),
		Height: int(decoded.Height),
		Mip:    mip,
		Layer:  layer,
		Mips:   surface.Mipmaps,
		Layers: surface.Layers,
		Pixels: decoded.Data,
	}
	if len(t.Pixels) != 4*t.Width*t.Height || t.Width == 0 || t.Height == 0 {
		return Texture{}, errors.New("INVALID_DDS: incomplete image")
	}
	if format, ok := dds.DxgiFormat(); ok {
		t.Format = format.String()
	} else if legacy, ok := dds.D3DFormat(); ok {
		t.Format = legacy.String()
	}
	t.sampleHashes()
	return t, nil
}

// Mirrors Fingerprint.hlsl and DHash64.hlsl on decoded RGBA8. The runtime
// may bind a different view, mip or sRGB conversion.
func (t *Texture) sampleHashes() {
	var levels [256]float64
	srgb := strings.Contains(strings.ToUpper(t.Format), "SRGB")
	for i := range levels {
		x := float64(i) / 255
		if srgb {
			if x <= 0.04045 {
				x /= 12.92
			} else {
				x = math.Pow((x+0.055)/1.055, 2.4)
			}
		}
		levels[i] = x * 255
	}
	sample := func(u, v float64) [4]float64 {
		x := max(0.0, min(float64(t.Width-1), u*float64(t.Width)-0.5))
		y := max(0.0, min(float64(t.Height-1), v*float64(t.Height)-0.5))
		dx, dy := x-math.Floor(x), y-math.Floor(y)
		var result [4]float64
		a, b := int(x), min(int(x)+1, t.Width-1)
		top, bottom := int(y)*t.Width, min(int(y)+1, t.Height-1)*t.Width
		for c := range result {
			read := func(index int) float64 {
				v := t.Pixels[index*4+c]
				if c == 3 {
					return float64(v)
				}
				return levels[v]
			}
			left := read(top + a)
			upper := left + dx*(read(top+b)-left)
			left = read(bottom + a)
			lower := left + dx*(read(bottom+b)-left)
			result[c] = upper + dy*(lower-upper)
		}
		return result
	}
	var cells [64]float64
	for y := range 16 {
		for x := range 16 {
			pixel := sample((float64(x)+0.5)/16, (float64(y)+0.5)/16)
			for c, v := range pixel {
				cells[(y/4*4+x/4)*4+c] += v
			}
		}
	}
	var fp [64]byte
	for i, v := range cells {
		fp[i] = byte(math.Round(v / 16))
	}
	t.Fingerprint = "v1:" + hex.EncodeToString(fp[:])

	var hash uint64
	for y := range 8 {
		previous := 0.0
		for x := range 9 {
			p := sample((float64(x)+0.5)/9, (float64(y)+0.5)/8)
			sum := p[0] + p[1] + p[2] + p[3]
			if x > 0 && previous > sum {
				hash |= 1 << (8*y + x - 1)
			}
			previous = sum
		}
	}
	if hash == 0 {
		for _, v := range sample(.5, .5) {
			hash = hash<<16 | ((1 << uint(math.Round(v*16/255))) - 1)
		}
	}
	t.DHash = fmt.Sprintf("%016x", hash)
}

type Signature struct {
	rgba []byte
	bits uint64
}

func ParseSignature(value string) (Signature, error) {
	if len(value) == 131 && strings.HasPrefix(value, "v1:") {
		rgba, err := hex.DecodeString(value[3:])
		if err == nil {
			return Signature{rgba: rgba}, nil
		}
	}
	if len(value) == 16 {
		n, err := strconv.ParseUint(value, 16, 64)
		if err == nil {
			return Signature{bits: n}, nil
		}
	}
	return Signature{}, errors.New("INVALID_ARGUMENT: expected v1: with 128 hex digits or a 16-digit dHash")
}

func (s Signature) Distance(other Signature) (int, error) {
	if len(s.rgba) != len(other.rgba) {
		return 0, errors.New("INVALID_ARGUMENT: signatures use different algorithms")
	}
	if s.rgba == nil {
		return bits.OnesCount64(s.bits ^ other.bits), nil
	}
	distance := 0
	for i, v := range s.rgba {
		distance += max(int(v), int(other.rgba[i])) - min(int(v), int(other.rgba[i]))
	}
	return distance, nil
}

func Distance(a, b string) (int, error) {
	first, err := ParseSignature(a)
	if err != nil {
		return 0, err
	}
	second, err := ParseSignature(b)
	if err != nil {
		return 0, err
	}
	return first.Distance(second)
}

type Difference struct {
	Mean    float64 `json:"mean_absolute_error"`
	Max     int     `json:"max_absolute_error"`
	Changed int     `json:"changed_pixels"`
	Pixels  int     `json:"pixels"`
}

func ComparePixels(ctx context.Context, a, b []byte, channel string) (Difference, error) {
	var diff Difference
	if len(a) != len(b) || len(a) == 0 || len(a)%4 != 0 {
		return diff, errors.New("SIZE_MISMATCH: images must have the same dimensions")
	}
	start, end := 0, 4
	switch channel {
	case "rgba":
	case "rgb":
		end = 3
	case "r", "g", "b", "a":
		start = strings.Index("rgba", channel)
		end = start + 1
	default:
		return diff, errors.New("INVALID_ARGUMENT: choose rgba, rgb, r, g, b or a")
	}
	var sum int64
	for i := 0; i < len(a); i += 4 {
		if i%65536 == 0 && ctx.Err() != nil {
			return Difference{}, ctx.Err()
		}
		changed := false
		for c := start; c < end; c++ {
			x, y := int(a[i+c]), int(b[i+c])
			delta := max(x, y) - min(x, y)
			diff.Max = max(diff.Max, delta)
			sum += int64(delta)
			changed = changed || delta != 0
		}
		if changed {
			diff.Changed++
		}
	}
	diff.Pixels = len(a) / 4
	diff.Mean = float64(sum) / float64(diff.Pixels*(end-start))
	return diff, nil
}
