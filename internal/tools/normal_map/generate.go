package normalmap

import (
	"context"
	"image"
	"math"
	"runtime"
	"slices"
	"sync"

	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

const (
	// referenceSide is the texture size the detail sizes below are given for.
	referenceSide = 2048
	// metalRed is the lightmap red from which a texel is metal.
	metalRed = 150
	// uvMargin widens the used area so that filtering does not reach past it.
	uvMargin = 4
	minUsed  = 0.01
)

// Settings are how strongly each material is embossed: 0 leaves it flat and 1
// is the default.
type Settings struct {
	Cloth float64 `json:"cloth"`
	Metal float64 `json:"metal"`
	// FlatSkin leaves skin flat, where painted shading is not a fold.
	FlatSkin bool `json:"flatSkin"`
}

type plane struct {
	width, height int
	values        []float32
}

func newPlane(width, height int) plane {
	return plane{width: width, height: height, values: make([]float32, width*height)}
}

// rows runs work for every row on all processors.
func rows(height int, work func(y int)) {
	next := make(chan int)
	var workers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		workers.Go(func() {
			for y := range next {
				work(y)
			}
		})
	}
	for y := range height {
		next <- y
	}
	close(next)
	workers.Wait()
}

func (p plane) each(work func(i int) float32) plane {
	out := newPlane(p.width, p.height)
	rows(p.height, func(y int) {
		for i := y * p.width; i < (y+1)*p.width; i++ {
			out.values[i] = work(i)
		}
	})
	return out
}

// blur is a Gaussian blur that mirrors at the edges.
func (p plane) blur(sigma float64) plane {
	radius := max(int(sigma*3+0.5), 1)
	kernel, sum := make([]float32, 2*radius+1), 0.0
	for i := range kernel {
		d := float64(i - radius)
		weight := math.Exp(-d * d / (2 * sigma * sigma))
		kernel[i] = float32(weight)
		sum += weight
	}
	for i := range kernel {
		kernel[i] /= float32(sum)
	}
	mirror := func(i, size int) int {
		i = ((i % (2 * size)) + 2*size) % (2 * size)
		if i >= size {
			return 2*size - 1 - i
		}
		return i
	}

	across := newPlane(p.width, p.height)
	rows(p.height, func(y int) {
		padded := make([]float32, p.width+2*radius)
		row := p.values[y*p.width : (y+1)*p.width]
		copy(padded[radius:], row)
		for i := range radius {
			padded[i] = row[mirror(i-radius, p.width)]
			padded[radius+p.width+i] = row[mirror(p.width+i, p.width)]
		}
		for x := range p.width {
			var total float32
			for k, weight := range kernel {
				total += weight * padded[x+k]
			}
			across.values[y*p.width+x] = total
		}
	})
	out := newPlane(p.width, p.height)
	rows(p.height, func(y int) {
		target := out.values[y*p.width : (y+1)*p.width]
		for k, weight := range kernel {
			from := mirror(y+k-radius, p.height) * p.width
			for x, value := range across.values[from : from+p.width] {
				target[x] += weight * value
			}
		}
	})
	return out
}

func maskPlane(mask []bool, width, height int) plane {
	out := newPlane(width, height)
	for i, on := range mask {
		if on {
			out.values[i] = 1
		}
	}
	return out
}

func clamp(value, low, high float32) float32 { return min(max(value, low), high) }

// generate builds a normal map from the folds and seams painted into the
// diffuse and the metal the lightmap marks. Red points right and green up.
func generate(diffuse, lightmap *image.NRGBA, used []bool, settings Settings) *image.NRGBA {
	width, height := diffuse.Bounds().Dx(), diffuse.Bounds().Dy()
	scale := float64(max(width, height)) / referenceSide
	size := func(texels float64) float64 { return max(texels*scale, 0.5) }
	count := width * height

	metal, skin := make([]bool, count), make([]bool, count)
	brightness := newPlane(width, height)
	for i := range count {
		r, g, b := float32(diffuse.Pix[i*4])/255, float32(diffuse.Pix[i*4+1])/255, float32(diffuse.Pix[i*4+2])/255
		brightness.values[i] = float32(math.Sqrt(float64(0.30*r + 0.59*g + 0.11*b)))
		metal[i] = lightmap != nil && lightmap.Pix[i*4] > metalRed && used[i]
		skin[i] = settings.FlatSkin && r > 0.72 && r > g+0.02 && g > b-0.01 && r-b > 0.05 && r-b < 0.42 && g > 0.52
	}
	if settings.FlatSkin {
		soft := maskPlane(skin, width, height).blur(3 * max(scale, 0.34))
		for i := range skin {
			skin[i] = soft.values[i] > 0.5 && used[i] && !metal[i]
		}
	}
	cloth := make([]bool, count)
	for i := range cloth {
		cloth[i] = used[i] && !metal[i] && !skin[i]
	}
	clothWeight, metalWeight := maskPlane(cloth, width, height), maskPlane(metal, width, height)

	// local is the average within one material, so its borders do not count as
	// detail.
	local := func(values, weight plane, sigma float64) plane {
		above := values.each(func(i int) float32 { return values.values[i] * weight.values[i] }).blur(size(sigma))
		below := weight.blur(size(sigma))
		return above.each(func(i int) float32 { return above.values[i] / max(below.values[i], 1e-3) })
	}
	fine, broad := local(brightness, clothWeight, 2.2), local(brightness, clothWeight, 22)
	narrow, around := local(brightness, clothWeight, 1), local(brightness, clothWeight, 4)
	clothHeight := fine.each(func(i int) float32 {
		fold := fine.values[i] - broad.values[i]
		const noise = 0.008
		switch {
		case fold > noise:
			fold -= noise
		case fold < -noise:
			fold += noise
		default:
			fold = 0
		}
		seam := clamp(narrow.values[i]-around.values[i], -0.12, 0)
		return (clamp(fold, -0.16, 0.16)*42 + seam*14) * float32(scale)
	})

	// Metal gets rounded edges on top of its painted engraving.
	steps := max(int(math.RoundToEven(6*scale)), 2)
	depth, inside := newPlane(width, height), metal
	for range steps {
		outside := make([]bool, count)
		for i, on := range inside {
			if on {
				depth.values[i]++
			}
			outside[i] = !on
		}
		outside = gimifx.Grow(outside, width, height, 1)
		inside = make([]bool, count)
		for i, on := range outside {
			inside[i] = !on
		}
	}
	engraved, face := local(brightness, metalWeight, 1.2), local(brightness, metalWeight, 7)
	engraving := engraved.each(func(i int) float32 {
		return clamp(engraved.values[i]-face.values[i], -0.18, 0.18) * metalWeight.values[i]
	}).blur(size(0.6))
	metalHeight := depth.each(func(i int) float32 {
		t := min(float64(depth.values[i])/float64(steps), 1)
		return float32(math.Sqrt(max(1-(1-t)*(1-t), 0)) * float64(steps) * 0.55)
	}).blur(size(1))
	for i := range metalHeight.values {
		metalHeight.values[i] += engraving.values[i] * 16 * float32(scale)
	}

	spread := local(clothHeight, clothWeight, 2)
	for i, on := range cloth {
		if on {
			spread.values[i] = clothHeight.values[i]
		}
	}
	soft := clothWeight.blur(size(1.5))
	metalEdge := gimifx.Grow(metal, width, height, 1)
	out := image.NewNRGBA(image.Rect(0, 0, width, height))
	rows(height, func(y int) {
		for x := range width {
			i := y*width + x
			var nx, ny float64
			if used[i] {
				fx, fy := spread.slope(x, y, 24)
				zone := float64(min(clothWeight.values[i], soft.values[i])) * settings.Cloth
				nx, ny = -fx*zone, fy*zone
				if metalEdge[i] && !skin[i] {
					mx, my := metalHeight.slope(x, y, 42)
					nx, ny = nx-mx*settings.Metal, ny+my*settings.Metal
				}
			}
			length := math.Sqrt(nx*nx + ny*ny + 1)
			out.Pix[i*4], out.Pix[i*4+1] = normalByte(nx/length), normalByte(ny/length)
			out.Pix[i*4+2], out.Pix[i*4+3] = normalByte(1/length), 255
		}
	})
	return out
}

// slope is the gradient at a texel, eased so that it never exceeds the angle.
func (p plane) slope(x, y int, degrees float64) (dx, dy float64) {
	at := func(x, y int) float64 {
		return float64(p.values[min(max(y, 0), p.height-1)*p.width+min(max(x, 0), p.width-1)])
	}
	dx, dy = (at(x+1, y)-at(x-1, y))/2, (at(x, y+1)-at(x, y-1))/2
	limit := math.Tan(degrees * math.Pi / 180)
	length := math.Hypot(dx, dy)
	ease := limit * math.Tanh(length/limit) / max(length, 1e-6)
	return dx * ease, dy * ease
}

func normalByte(value float64) uint8 {
	return uint8(min(max(math.RoundToEven(value*127.5+128), 0), 255))
}

// levels returns the mipmaps of a normal map, with every level's normals back
// at unit length.
func levels(full *image.NRGBA) []*image.NRGBA {
	out := []*image.NRGBA{full}
	for {
		current := out[len(out)-1]
		width, height := current.Bounds().Dx(), current.Bounds().Dy()
		if width == 1 && height == 1 {
			return out
		}
		next := image.NewNRGBA(image.Rect(0, 0, max((width+1)/2, 1), max((height+1)/2, 1)))
		for y := range next.Bounds().Dy() {
			for x := range next.Bounds().Dx() {
				var sum [3]float64
				for _, corner := range [4][2]int{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
					at := current.PixOffset(min(2*x+corner[0], width-1), min(2*y+corner[1], height-1))
					for c := range sum {
						sum[c] += (float64(current.Pix[at+c]) - 128) / 127.5
					}
				}
				length := max(math.Sqrt(sum[0]*sum[0]+sum[1]*sum[1]+sum[2]*sum[2]), 1e-6)
				at := next.PixOffset(x, y)
				for c := range sum {
					next.Pix[at+c] = normalByte(sum[c] / length)
				}
				next.Pix[at+3] = 255
			}
		}
		out = append(out, next)
	}
}

// usedTexels marks the texture area the part shows, or all of it when the
// buffers cannot be read.
func usedTexels(ctx context.Context, dir string, doc *gimifx.Document, part gimifx.Part, width, height int) []bool {
	used := make([]bool, width*height)
	mesh, err := gimifx.ReadMesh(ctx, dir, doc, part, false)
	if err == nil {
		covered := 0
		for i, triangle := range mesh.Raster(width, height) {
			if used[i] = triangle != gimifx.NoTriangle; used[i] {
				covered++
			}
		}
		if float64(covered) > minUsed*float64(len(used)) {
			return gimifx.Grow(used, width, height, uvMargin)
		}
	}
	return slices.Repeat([]bool{true}, width*height)
}
