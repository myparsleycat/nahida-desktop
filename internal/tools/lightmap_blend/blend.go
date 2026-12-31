package lightmapblend

import (
	"cmp"
	"image"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
)

// Pattern is how the second material is mixed in.
type Pattern string

const (
	// PatternSmooth moves the material number itself from one to the other,
	// which the ramp patch turns into a gradient.
	PatternSmooth Pattern = "smooth"
	PatternNoise  Pattern = "noise"
	PatternGrid   Pattern = "grid"
	PatternWeave  Pattern = "weave"
)

const (
	noiseSide = 64
	weaveSide = 6
	// faint is the share of the mask that still counts as unpainted.
	faint = 0.02
)

type mask struct {
	// share is how much of the second material each texel gets, 0 to 1.
	share []float32
	area  []bool
	any   bool
}

// readMask fits a painted mask to the lightmap: white is all of the second
// material, black or transparent none.
func readMask(src *image.NRGBA, width, height int) mask {
	fromWidth, fromHeight := src.Bounds().Dx(), src.Bounds().Dy()
	gray := make([]float64, fromWidth*fromHeight)
	for i := range gray {
		r, g, b, a := src.Pix[i*4], src.Pix[i*4+1], src.Pix[i*4+2], src.Pix[i*4+3]
		gray[i] = (0.299*float64(r) + 0.587*float64(g) + 0.114*float64(b)) * float64(a) / 255
	}
	at := func(x, y int) float64 {
		return gray[min(max(y, 0), fromHeight-1)*fromWidth+min(max(x, 0), fromWidth-1)]
	}
	out := mask{share: make([]float32, width*height), area: make([]bool, width*height)}
	for y := range height {
		sy := (float64(y)+0.5)*float64(fromHeight)/float64(height) - 0.5
		y0 := math.Floor(sy)
		for x := range width {
			sx := (float64(x)+0.5)*float64(fromWidth)/float64(width) - 0.5
			x0 := math.Floor(sx)
			fx, fy := sx-x0, sy-y0
			top := at(int(x0), int(y0))*(1-fx) + at(int(x0)+1, int(y0))*fx
			bottom := at(int(x0), int(y0)+1)*(1-fx) + at(int(x0)+1, int(y0)+1)*fx
			i := y*width + x
			out.share[i] = float32(min(max((top*(1-fy)+bottom*fy)/255, 0), 1))
			out.area[i] = at(x*fromWidth/width, y*fromHeight/height) >= 1
			out.any = out.any || out.area[i]
		}
	}
	return out
}

// baseMaterial is the material under the mask, taken where it is unpainted
// when it has such places.
func baseMaterial(alpha []uint8, m mask) uint8 {
	var faintCounts, counts [256]int
	found := false
	for i, on := range m.area {
		if !on {
			continue
		}
		counts[alpha[i]]++
		if m.share[i] <= faint {
			faintCounts[alpha[i]]++
			found = true
		}
	}
	if found {
		counts = faintCounts
	}
	return mostCommon(counts)
}

func mostCommon(counts [256]int) uint8 {
	best := 0
	for value, count := range counts {
		if count > counts[best] {
			best = value
		}
	}
	return uint8(best) //nolint:gosec // An index of 256 entries.
}

// mix puts the target material into the alpha where the mask asks for it.
func mix(alpha []uint8, width int, m mask, target uint8, pattern Pattern) []uint8 {
	out := slices.Clone(alpha)
	if pattern == PatternSmooth {
		for i, on := range m.area {
			if on {
				value := float64(alpha[i]) + (float64(target)-float64(alpha[i]))*float64(m.share[i])
				out[i] = uint8(min(max(math.RoundToEven(value), 0), 255))
			}
		}
		return out
	}
	tile, side := thresholds(pattern)
	for i, on := range m.area {
		x, y := i%width, i/width
		if on && m.share[i] > tile[(y%side)*side+x%side] {
			out[i] = target
		}
	}
	return out
}

func thresholds(pattern Pattern) (tile []float32, side int) {
	switch pattern {
	case PatternGrid:
		for _, rank := range []float32{0, 8, 2, 10, 12, 4, 14, 6, 3, 11, 1, 9, 15, 7, 13, 5} {
			tile = append(tile, (rank+0.5)/16)
		}
		return tile, 4
	case PatternWeave:
		return weave(), weaveSide
	default:
		return blueNoise(), noiseSide
	}
}

func ranked(order []int) []float32 {
	tile := make([]float32, len(order))
	for rank, i := range order {
		tile[i] = (float32(rank) + 0.5) / float32(len(order))
	}
	return tile
}

// weave is a diagonal net: the middle of each hole shows the second material
// first and the threads last.
var weave = sync.OnceValue(func() []float32 {
	const samples = 4
	depth := make([]float64, weaveSide*weaveSide)
	for i := range depth {
		for s := range samples * samples {
			x := float64(i%weaveSide) + (float64(s%samples)+0.5)/samples
			y := float64(i/weaveSide) + (float64(s/samples)+0.5)/samples
			_, u := math.Modf((x + y) / weaveSide)
			v := math.Mod((x-y)/weaveSide+1, 1)
			depth[i] += max(math.Abs(u-0.5), math.Abs(v-0.5))
		}
		depth[i] += float64(blueNoise()[i/weaveSide*noiseSide+i%weaveSide]) * 1e-6
	}
	order := make([]int, len(depth))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int { return cmp.Compare(depth[a], depth[b]) })
	return ranked(order)
})

// blueNoise is a void-and-cluster pattern: dots stay evenly apart at every
// share, so no clumps show.
var blueNoise = sync.OnceValue(func() []float32 {
	const count = noiseSide * noiseSide
	d := newDots()
	random := rand.New(rand.NewPCG(1, 1)) //nolint:gosec // The pattern must be the same every time.
	first := random.Perm(count)[:count/10]
	for _, i := range first {
		d.set(i, true)
	}
	for {
		crowded := d.crowded()
		d.set(crowded, false)
		empty := d.empty()
		d.set(empty, true)
		if crowded == empty {
			break
		}
	}

	order := make([]int, count)
	thinned := d.clone()
	for rank := len(first) - 1; rank >= 0; rank-- {
		order[rank] = thinned.crowded()
		thinned.set(order[rank], false)
	}
	for rank := len(first); rank < count; rank++ {
		order[rank] = d.empty()
		d.set(order[rank], true)
	}
	return ranked(order)
})

// dots is a wrapping tile of dots with how crowded each place is.
type dots struct {
	kernel, energy []float64
	on             []bool
}

func newDots() *dots {
	const count, sigma = noiseSide * noiseSide, 1.9
	d := &dots{kernel: make([]float64, count), energy: make([]float64, count), on: make([]bool, count)}
	for i := range d.kernel {
		x, y := i%noiseSide, i/noiseSide
		x, y = min(x, noiseSide-x), min(y, noiseSide-y)
		d.kernel[i] = math.Exp(-float64(x*x+y*y) / (2 * sigma * sigma))
	}
	return d
}

func (d *dots) clone() *dots {
	return &dots{kernel: d.kernel, energy: slices.Clone(d.energy), on: slices.Clone(d.on)}
}

func (d *dots) set(at int, on bool) {
	d.on[at] = on
	for i := range d.energy {
		x := (i%noiseSide - at%noiseSide + noiseSide) % noiseSide
		y := (i/noiseSide - at/noiseSide + noiseSide) % noiseSide
		if on {
			d.energy[i] += d.kernel[y*noiseSide+x]
		} else {
			d.energy[i] -= d.kernel[y*noiseSide+x]
		}
	}
}

func (d *dots) crowded() int {
	best := -1
	for i, on := range d.on {
		if on && (best < 0 || d.energy[i] > d.energy[best]) {
			best = i
		}
	}
	return best
}

func (d *dots) empty() int {
	best := -1
	for i, on := range d.on {
		if !on && (best < 0 || d.energy[i] < d.energy[best]) {
			best = i
		}
	}
	return best
}
