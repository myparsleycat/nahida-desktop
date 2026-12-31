package outlinetint

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/myparsleycat/ddsutil"

	"nahida.live/desktop/internal/infra"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

const (
	paletteSize = 6
	// sampleGrid is the UV resolution triangles are sampled at.
	sampleGrid         = 256
	maxTriangleSamples = 256
	defaultUVStride    = 20
	uvOffset           = 4
)

type rgb = [3]uint8

// partColors returns the colors the part shows most, the most used first. It
// samples the diffuse where the part's triangles map to it, so texture areas
// no model uses do not count.
func partColors(dir string, doc *gimifx.Document, part gimifx.Part) ([]rgb, error) {
	resources := doc.Resources()
	diffuse, ok := resources[strings.ToLower(part.Diffuse)]
	if !ok {
		return nil, nil
	}
	path, err := resourcePath(dir, diffuse)
	if err != nil {
		return nil, err
	}
	texture, err := readTexture(path)
	if err != nil {
		return nil, fmt.Errorf("read diffuse %q: %w", path, err)
	}

	samples := sampleModel(dir, resources, part, texture)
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

// resourcePath resolves a resource file, which must stay inside the mod.
func resourcePath(dir string, resource gimifx.Resource) (string, error) {
	name := filepath.Clean(filepath.FromSlash(strings.ReplaceAll(resource.Values["filename"], `\`, "/")))
	if !filepath.IsLocal(name) {
		return "", fmt.Errorf("resource %s points outside the mod folder", resource.Name)
	}
	return filepath.Join(dir, name), nil
}

func readTexture(path string) (*image.NRGBA, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if bytes.HasPrefix(data, []byte("DDS ")) {
		dds, err := ddsutil.Read(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		// A smaller stored mip is enough for a palette and far faster to decode.
		var mip uint32
		for mip+1 < dds.NumMipmapLevels() && max(dds.Width(), dds.Height())>>(mip+1) >= 512 {
			mip++
		}
		return ddsutil.NRGBAFromDds(dds, mip)
	}
	decoded, _, err := infra.DecodeImage(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	bounds := decoded.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	for y := range bounds.Dy() {
		for x := range bounds.Dx() {
			out.Set(x, y, decoded.At(bounds.Min.X+x, bounds.Min.Y+y))
		}
	}
	return out, nil
}

func pixel(texture *image.NRGBA, x, y int) rgb {
	at := texture.PixOffset(x, y)
	return rgb(texture.Pix[at : at+3])
}

// sampleModel reads the diffuse across the part's triangles in proportion to
// their UV area. It returns nothing when the buffers cannot be read, which
// only costs the preview its precision.
func sampleModel(dir string, resources map[string]gimifx.Resource, part gimifx.Part, texture *image.NRGBA) []rgb {
	indices := readIndices(dir, resources[strings.ToLower(part.Index)])
	uvs := readUVs(dir, resources, part.Index, indices)
	if len(uvs) == 0 {
		return nil
	}
	width, height := texture.Bounds().Dx(), texture.Bounds().Dy()
	wrap := func(v float64, size int) int {
		return min(int((v-math.Floor(v))*float64(size)), size-1)
	}

	var samples []rgb
	for i := 0; i+2 < len(indices); i += 3 {
		if int(max(indices[i], indices[i+1], indices[i+2])) >= len(uvs) {
			continue
		}
		a, b, c := uvs[indices[i]], uvs[indices[i+1]], uvs[indices[i+2]]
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

func readBuffer(dir string, resource gimifx.Resource) []byte {
	path, err := resourcePath(dir, resource)
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return data
}

func readIndices(dir string, resource gimifx.Resource) []uint32 {
	data := readBuffer(dir, resource)
	size := 4
	if strings.Contains(strings.ToUpper(resource.Values["format"]), "R16") {
		size = 2
	}
	indices := make([]uint32, len(data)/size)
	for i := range indices {
		if size == 2 {
			indices[i] = uint32(binary.LittleEndian.Uint16(data[i*2:]))
		} else {
			indices[i] = binary.LittleEndian.Uint32(data[i*4:])
		}
	}
	return indices
}

// readUVs reads the first UV set, which follows the vertex color in every
// GIMI texcoord buffer as either two floats or two half floats.
func readUVs(dir string, resources map[string]gimifx.Resource, index string, indices []uint32) [][2]float64 {
	texcoord, ok := texcoordResource(resources, index)
	if !ok {
		return nil
	}
	stride := defaultUVStride
	if value, err := strconv.Atoi(texcoord.Values["stride"]); err == nil {
		stride = value
	}
	data := readBuffer(dir, texcoord)
	if stride < uvOffset+4 || len(data) < stride {
		return nil
	}

	floats, halves := make([][2]float64, len(data)/stride), make([][2]float64, len(data)/stride)
	for i := range floats {
		at := data[i*stride+uvOffset:]
		halves[i] = [2]float64{
			halfFloat(binary.LittleEndian.Uint16(at)), halfFloat(binary.LittleEndian.Uint16(at[2:])),
		}
		if stride >= uvOffset+8 {
			floats[i] = [2]float64{
				float64(math.Float32frombits(binary.LittleEndian.Uint32(at))),
				float64(math.Float32frombits(binary.LittleEndian.Uint32(at[4:]))),
			}
		}
	}
	if stride < uvOffset+8 {
		return halves
	}
	valid, total := 0, 0
	for _, i := range indices {
		if int(i) >= len(floats) {
			continue
		}
		total++
		uv := floats[i]
		if math.Abs(uv[0]) < 4 && math.Abs(uv[1]) < 4 && (uv[0] == 0 || math.Abs(uv[0]) > 1e-9) {
			valid++
		}
	}
	if valid*20 < total*19 {
		return halves
	}
	return floats
}

// texcoordResource picks the texcoord buffer whose name shares the most with
// the index buffer, among those of the same merged variant.
func texcoordResource(resources map[string]gimifx.Resource, index string) (gimifx.Resource, bool) {
	index = strings.ToLower(index)
	version := index[strings.LastIndexByte(index, '.')+1:]
	score := func(id string) int {
		n := 0
		for n < min(len(id), len(index)) && id[n] == index[n] {
			n++
		}
		if version != index && strings.HasSuffix(id, "."+version) {
			n += len(index)
		}
		return n
	}
	var ids []string
	for id, resource := range resources {
		if strings.Contains(id, "texcoord") &&
			strings.HasSuffix(strings.ToLower(resource.Values["filename"]), ".buf") {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return gimifx.Resource{}, false
	}
	best := slices.MaxFunc(ids, func(a, b string) int {
		return cmp.Or(cmp.Compare(score(a), score(b)), strings.Compare(b, a))
	})
	return resources[best], true
}

func halfFloat(bits uint16) float64 {
	sign := 1.0
	if bits&0x8000 != 0 {
		sign = -1
	}
	exponent, fraction := int(bits>>10&0x1F), float64(bits&0x3FF)
	switch exponent {
	case 0:
		return sign * math.Ldexp(fraction, -24)
	case 0x1F:
		return math.NaN()
	}
	return sign * math.Ldexp(1024+fraction, exponent-25)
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
