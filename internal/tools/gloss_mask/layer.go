package glossmask

import (
	"encoding/binary"
	"image"
	"math"
	"slices"

	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

// Settings are the looks of one layer, each from 0 to 1.
type Settings struct {
	// Skin lets the skin show through and Edge darkens the outline of the leg.
	Skin, Edge float64
	// Top and Bottom are the strength of the shine at the two ends of a
	// gradient that runs between the heights Start and End of the layer.
	Top, Bottom float64
	Start, End  float64
	Wet         float64
}

// Preset names a starting point for the settings.
type Preset string

const (
	PresetBlackStocking Preset = "blackStocking"
	PresetWhiteStocking Preset = "whiteStocking"
	PresetSkin          Preset = "skin"
	PresetShinyClothes  Preset = "shinyClothes"
	PresetWetSkin       Preset = "wetSkin"
)

func Presets() []Preset {
	return []Preset{PresetBlackStocking, PresetWhiteStocking, PresetSkin, PresetShinyClothes, PresetWetSkin}
}

// Settings returns the look of the preset and whether its shine is round, as
// on skin and clothes, rather than the line of a stocking.
func (p Preset) Settings() (settings Settings, round bool) {
	settings = Settings{Skin: 1, Edge: 1, Top: 1, Bottom: 0.15, Start: 0.05, End: 0.85}
	switch p {
	case PresetBlackStocking:
	case PresetWhiteStocking:
		settings.Skin, settings.Edge = 0.5, 0.8
	case PresetSkin:
		settings.Skin, settings.Edge, settings.Top, settings.Bottom = 0, 0, 0.7, 0.7
	case PresetShinyClothes:
		settings.Skin, settings.Edge, settings.Bottom = 0, 0.5, 1
	case PresetWetSkin:
		settings.Skin, settings.Edge, settings.Top, settings.Bottom, settings.Wet = 0, 0, 0.8, 0.8, 0.8
	}
	return settings, p != PresetBlackStocking && p != PresetWhiteStocking
}

// Layer is an area of the texture with one look. Later layers cover earlier
// ones.
type Layer struct {
	Name     string
	Preset   Preset
	Settings Settings
	Round    bool
	// Hidden only hides the layer on the screen.
	Hidden bool
	Area   []bool
	// Fixed keeps the pixels of a mask made elsewhere, so it has no settings
	// and its area can only shrink.
	Fixed *Fixed
}

// Fixed holds the pixels of finished masks.
type Fixed struct {
	Main, Gloss *image.NRGBA
}

func (l *Layer) empty() bool { return !slices.Contains(l.Area, true) }

// NewLayer returns an empty layer for the sheet.
func (s *Sheet) NewLayer(name string, preset Preset) *Layer {
	settings, round := preset.Settings()
	return &Layer{Name: name, Preset: preset, Settings: settings, Round: round, Area: make([]bool, len(s.triangles))}
}

// masks are the textures StockingFX reads.
type masks struct {
	// main holds the area, the skin, the edge and the strength of line shine;
	// gloss the area, the wetness and the strength of round shine, or is nil.
	main, gloss *image.NRGBA
	line, wet   bool
}

// bleed widens the masks past the edge of the UV layout, where filtering
// would mix in the empty outside.
const bleed = 2

func (s *Sheet) compose(layers []*Layer) masks {
	bounds := image.Rect(0, 0, s.Width, s.Height)
	out := masks{main: image.NewNRGBA(bounds)}
	gloss, round := image.NewNRGBA(bounds), false

	owner := make([]int, len(s.triangles))
	for i := range owner {
		owner[i] = -1
	}
	for n, layer := range layers {
		for i, on := range layer.Area {
			if on && s.covered(i) {
				owner[i] = n
			}
		}
	}
	for n, layer := range layers {
		if layer.Fixed != nil {
			line, glossy, wet := s.copyFixed(out.main, gloss, owner, n, layer.Fixed)
			out.line, round, out.wet = out.line || line, round || glossy, out.wet || wet
			continue
		}
		low, high := math.Inf(1), math.Inf(-1)
		for i, o := range owner {
			if o == n {
				low, high = min(low, s.height(i)), max(high, s.height(i))
			}
		}
		if low > high {
			continue
		}
		p := layer.Settings
		glossy := layer.Round || p.Wet > 0
		out.line, round, out.wet = out.line || !layer.Round, round || glossy, out.wet || p.Wet > 0
		for i, o := range owner {
			if o != n {
				continue
			}
			shine := p.shine((s.height(i) - low) / max(high-low, 1e-6))
			line, soft := shine, 0.0
			if layer.Round {
				line, soft = 0, shine
			}
			putTexel(out.main, i, 1, p.Skin, p.Edge, line)
			if glossy {
				putTexel(gloss, i, 1, p.Wet, 0, soft)
			}
		}
	}
	s.bleed(out.main)
	if round {
		s.bleed(gloss)
		out.gloss = gloss
	}
	return out
}

func (p Settings) shine(height float64) float64 {
	t := min(max((height-p.Start)/max(p.End-p.Start, 1e-4), 0), 1)
	t = t * t * (3 - 2*t)
	return p.Bottom + (p.Top-p.Bottom)*t
}

func putTexel(img *image.NRGBA, at int, values ...float64) {
	for c, value := range values {
		img.Pix[at*4+c] = uint8(min(max(value*255+0.5, 0), 255))
	}
}

// copyFixed copies the pixels of a finished mask with the margin it had.
func (s *Sheet) copyFixed(main, gloss *image.NRGBA, owner []int, n int, fixed *Fixed) (line, round, wet bool) {
	const margin = 3
	near := make([]bool, len(owner))
	for i, o := range owner {
		near[i] = o == n
	}
	near = gimifx.Grow(near, s.Width, s.Height, margin)
	for i, o := range owner {
		inside := o == n
		if !inside && (!near[i] || s.covered(i) || fixed.Main.Pix[i*4] == 0) {
			continue
		}
		copy(main.Pix[i*4:i*4+4], fixed.Main.Pix[i*4:])
		line = line || inside && fixed.Main.Pix[i*4+3] > 0
		if fixed.Gloss != nil && fixed.Gloss.Pix[i*4] > 0 {
			copy(gloss.Pix[i*4:i*4+4], fixed.Gloss.Pix[i*4:])
			round, wet = true, wet || fixed.Gloss.Pix[i*4+1] > 0
		}
	}
	return line, round, wet
}

func (s *Sheet) bleed(img *image.NRGBA) {
	for range bleed {
		source := slices.Clone(img.Pix)
		for i := range s.triangles {
			if s.covered(i) || source[i*4] > 0 {
				continue
			}
			x, y := i%s.Width, i/s.Width
			for _, step := range [4][2]int{{-1, 0}, {1, 0}, {0, -1}, {0, 1}} {
				nx, ny := x+step[0], y+step[1]
				if nx < 0 || ny < 0 || nx >= s.Width || ny >= s.Height {
					continue
				}
				if from := (ny*s.Width + nx) * 4; source[from] > 0 {
					copy(img.Pix[i*4:i*4+4], source[from:from+4])
					break
				}
			}
		}
	}
}

// differs reports a change anyone would see. Texels near the edge of the UV
// layout do not count, since other tools round it differently.
func (s *Sheet) differs(a, b *image.NRGBA) bool {
	const margin, step, share = 3, 4, 0.002
	if a == nil && b == nil {
		return false
	}
	empty := image.NewNRGBA(image.Rect(0, 0, s.Width, s.Height))
	if a == nil {
		a = empty
	} else if b == nil {
		b = empty
	}
	outside := make([]bool, len(s.triangles))
	for i := range outside {
		outside[i] = !s.covered(i)
	}
	changed := 0
	for i, skip := range gimifx.Grow(outside, s.Width, s.Height, margin) {
		for c := range 4 {
			from, to := a.Pix[i*4+c], b.Pix[i*4+c]
			if !skip && max(from, to)-min(from, to) >= step {
				changed++
				break
			}
		}
	}
	return float64(changed) > share*float64(len(outside))
}

// encodeMask writes an uncompressed texture, since block compression would mix
// the four values.
func encodeMask(img *image.NRGBA) []byte {
	const headerSize, alphaAndRGB = 128, 0x41
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	out := make([]byte, headerSize+len(img.Pix))
	copy(out, "DDS ")
	for _, field := range [][2]int{
		{4, 124}, {8, 0x100F}, {12, height}, {16, width}, {20, width * 4}, {28, 1},
		{76, 32}, {80, alphaAndRGB}, {88, 32}, {92, 0xFF0000}, {96, 0xFF00}, {100, 0xFF}, {104, 0xFF000000}, {108, 0x1000},
	} {
		binary.LittleEndian.PutUint32(out[field[0]:], uint32(field[1])) //nolint:gosec // Header fields fit 32 bits.
	}
	for i := 0; i < len(img.Pix); i += 4 {
		pixel := out[headerSize+i:]
		pixel[0], pixel[1], pixel[2], pixel[3] = img.Pix[i+2], img.Pix[i+1], img.Pix[i], img.Pix[i+3]
	}
	return out
}
