package outlinetint

import (
	"cmp"
	"context"
	"fmt"
	"image"
	"math"
	"slices"
	"strings"

	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

const (
	paletteSize = 6
	// sampleGrid is the UV resolution triangles are sampled at.
	sampleGrid         = 256
	maxTriangleSamples = 256
	// minTextureSide is enough detail for a palette and fast to decode.
	minTextureSide = 512
)

type rgb = [3]uint8

// partColors returns the colors the part shows most, the most used first. It
// samples the diffuse where the part's triangles map to it, so texture areas
// no model uses do not count.
func partColors(ctx context.Context, dir string, doc *gimifx.Document, part gimifx.Part) ([]rgb, error) {
	resources := doc.Resources()
	diffuse, ok := resources[strings.ToLower(part.Diffuse)]
	if !ok {
		return nil, nil
	}
	path, err := gimifx.ResourcePath(dir, diffuse.Values["filename"])
	if err != nil {
		return nil, err
	}
	texture, err := gimifx.ReadTexture(ctx, path, minTextureSide)
	if err != nil {
		return nil, fmt.Errorf("read diffuse %q: %w", path, err)
	}

	samples := sampleModel(ctx, dir, doc, part, texture)
	if len(samples) == 0 {
		bounds := texture.Bounds()
		for y := range sampleGrid {
			for x := range sampleGrid {
				samples = append(samples, pixel(texture, x*bounds.Dx()/sampleGrid, y*bounds.Dy()/sampleGrid))
			}
		}
	}
	return palette(samples, paletteSize), nil
}

func pixel(texture *image.NRGBA, x, y int) rgb {
	at := texture.PixOffset(x, y)
	return rgb(texture.Pix[at : at+3])
}

// sampleModel reads the diffuse across the part's triangles in proportion to
// their UV area. It returns nothing when the buffers cannot be read, which
// only costs the preview its precision.
func sampleModel(ctx context.Context, dir string, doc *gimifx.Document, part gimifx.Part, texture *image.NRGBA) []rgb {
	mesh, err := gimifx.ReadMesh(ctx, dir, doc, part, false)
	if err != nil {
		return nil
	}
	width, height := texture.Bounds().Dx(), texture.Bounds().Dy()
	wrap := func(v float64, size int) int {
		return min(int((v-math.Floor(v))*float64(size)), size-1)
	}

	var samples []rgb
	for _, triangle := range mesh.Triangles {
		a, b, c := mesh.UVs[triangle[0]], mesh.UVs[triangle[1]], mesh.UVs[triangle[2]]
		area := math.Abs((b[0]-a[0])*(c[1]-a[1])-(c[0]-a[0])*(b[1]-a[1])) / 2
		if math.IsNaN(area) || math.IsInf(area, 0) {
			continue
		}
		side := int(math.Ceil(math.Sqrt(min(area*sampleGrid*sampleGrid*2, maxTriangleSamples))))
		for u := range side {
			for v := range side - u {
				s, t := (float64(u)+1.0/3)/float64(side), (float64(v)+1.0/3)/float64(side)
				x := a[0] + (b[0]-a[0])*s + (c[0]-a[0])*t
				y := a[1] + (b[1]-a[1])*s + (c[1]-a[1])*t
				samples = append(samples, pixel(texture, wrap(x, width), wrap(y, height)))
			}
		}
	}
	return samples
}

// palette splits the samples at the median of their widest channel until
// there are size groups, and returns the mean of each.
func palette(samples []rgb, size int) []rgb {
	type box struct {
		samples []rgb
		channel int
		spread  int
	}
	measure := func(samples []rgb) box {
		b := box{samples: samples}
		for channel := range 3 {
			low, high := uint8(255), uint8(0)
			for _, s := range samples {
				low, high = min(low, s[channel]), max(high, s[channel])
			}
			if spread := int(high) - int(low); high > low && spread > b.spread {
				b.channel, b.spread = channel, spread
			}
		}
		return b
	}
	boxes := []box{measure(samples)}
	for len(boxes) < size {
		i := 0
		for j, b := range boxes {
			if b.spread*len(b.samples) > boxes[i].spread*len(boxes[i].samples) {
				i = j
			}
		}
		widest := boxes[i]
		if widest.spread == 0 {
			break
		}
		channel := widest.channel
		slices.SortFunc(widest.samples, func(a, b rgb) int { return cmp.Compare(a[channel], b[channel]) })
		// Equal values stay together, or one color would fill two groups.
		middle := widest.samples[len(widest.samples)/2][channel]
		at := slices.IndexFunc(widest.samples, func(s rgb) bool { return s[channel] >= middle })
		if at == 0 {
			at = slices.IndexFunc(widest.samples, func(s rgb) bool { return s[channel] > middle })
		}
		boxes[i] = measure(widest.samples[:at])
		boxes = append(boxes, measure(widest.samples[at:]))
	}

	slices.SortStableFunc(boxes, func(a, b box) int { return cmp.Compare(len(b.samples), len(a.samples)) })
	colors := make([]rgb, 0, len(boxes))
	for _, b := range boxes {
		if len(b.samples) == 0 {
			continue
		}
		var sum [3]int
		for _, s := range b.samples {
			for channel := range sum {
				sum[channel] += int(s[channel])
			}
		}
		var mean rgb
		for channel := range sum {
			mean[channel] = uint8(sum[channel] / len(b.samples)) //nolint:gosec // A mean of bytes fits a byte.
		}
		colors = append(colors, mean)
	}
	return colors
}
