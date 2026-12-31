package gimifx

import (
	"encoding/binary"
	"image"
	"math"
	"runtime"
	"sync"

	"github.com/myparsleycat/ddsutil"
)

// materialWeight makes an error in a material number cost as much as a far
// larger one in a color.
const materialWeight = 12

const blockTexels = 16

var (
	bc7Weights2 = [4]int{0, 21, 43, 64}
	bc7Weights3 = [8]int{0, 9, 18, 27, 37, 46, 55, 64}
)

type texels [blockTexels][4]int

// EncodeMaterials compresses a lightmap level as BC7. Its alpha is a material
// number that rarely follows the colors, so blocks may store the two apart,
// which the general encoder does not try.
func EncodeMaterials(level *image.NRGBA, format Format) ([]byte, error) {
	level = padToBlocks(level)
	base, err := format.Encode(level)
	if err != nil {
		return nil, err
	}
	width, height := level.Bounds().Dx(), level.Bounds().Dy()
	surface := &ddsutil.Surface{
		Width: uint32(width), Height: uint32(height), //nolint:gosec // Texture sizes.
		Depth: 1, Layers: 1, Mipmaps: 1, ImageFormat: format.blocks, Data: base,
	}
	decoded, err := surface.DecodeRgba8()
	if err != nil {
		return nil, err
	}

	rows := make(chan int)
	var workers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		workers.Go(func() {
			for y := range rows {
				for x := range width / 4 {
					at := (y*(width/4) + x) * blockTexels
					want := readBlock(level.Pix, width, x, y)
					best := blockError(want, readBlock(decoded.Data, width, x, y))
					for _, candidate := range [][blockTexels]byte{encodeMode5(want), encodeMode4(want)} {
						if err := blockError(want, decodeSeparate(candidate)); err < best {
							best = err
							copy(base[at:], candidate[:])
						}
					}
				}
			}
		})
	}
	for y := range height / 4 {
		rows <- y
	}
	close(rows)
	workers.Wait()
	return base, nil
}

func padToBlocks(level *image.NRGBA) *image.NRGBA {
	width, height := level.Bounds().Dx(), level.Bounds().Dy()
	if width%4 == 0 && height%4 == 0 {
		return level
	}
	padded := image.NewNRGBA(image.Rect(0, 0, (width+3)&^3, (height+3)&^3))
	for y := range padded.Bounds().Dy() {
		for x := range padded.Bounds().Dx() {
			padded.SetNRGBA(x, y, level.NRGBAAt(min(x, width-1), min(y, height-1)))
		}
	}
	return padded
}

func readBlock(pixels []byte, width, x, y int) texels {
	var out texels
	for i := range out {
		at := ((y*4+i/4)*width + x*4 + i%4) * bytesPerRGBA
		for c := range out[i] {
			out[i][c] = int(pixels[at+c])
		}
	}
	return out
}

func blockError(want, got texels) int {
	sum := 0
	for i := range want {
		for c := range 3 {
			d := want[i][c] - got[i][c]
			sum += d * d
		}
		d := want[i][3] - got[i][3]
		sum += d * d * materialWeight
	}
	return sum
}

type blockBits struct {
	words [2]uint64
	at    int
}

func (b *blockBits) put(value, count int) {
	word, shift := b.at/64, b.at%64
	b.words[word] |= uint64(value) << shift //nolint:gosec // Values are unsigned bit fields.
	if shift+count > 64 {
		b.words[word+1] |= uint64(value) >> (64 - shift) //nolint:gosec // As above.
	}
	b.at += count
}

func (b *blockBits) take(count int) int {
	word, shift := b.at/64, b.at%64
	value := b.words[word] >> shift
	if shift+count > 64 {
		value |= b.words[word+1] << (64 - shift)
	}
	b.at += count
	return int(value & (1<<count - 1)) //nolint:gosec // At most 8 bits.
}

func (b *blockBits) bytes() (out [blockTexels]byte) {
	binary.LittleEndian.PutUint64(out[:], b.words[0])
	binary.LittleEndian.PutUint64(out[8:], b.words[1])
	return out
}

func quantize(value float64, bits int) int {
	top := 1<<bits - 1
	return min(max(int(math.Round(value*float64(top)/255)), 0), top)
}

func expand(value, bits int) int { return value<<(8-bits) | value>>(2*bits-8) }

func interpolate(a, b, weight int) int { return ((64-weight)*a + weight*b + 32) >> 6 }

// channelFit is a pair of endpoints for some channels and an index per texel.
type channelFit struct {
	low, high [3]int
	indices   [blockTexels]int
}

// fit finds endpoints for the channels first to first+count-1: along their
// widest direction, then moved to where the chosen indices want them.
func fit(block texels, first, count, bits int, weights []int) channelFit {
	low, high := spread(block, first, count)
	var best channelFit
	bestError := math.MaxInt
	for range 4 {
		var current channelFit
		for c := range count {
			current.low[c], current.high[c] = quantize(low[c], bits), quantize(high[c], bits)
		}
		total := 0
		for i, texel := range block {
			nearest := math.MaxInt
			for index, weight := range weights {
				sum := 0
				for c := range count {
					d := texel[first+c] - interpolate(
						expand(current.low[c], bits),
						expand(current.high[c], bits),
						weight,
					)
					sum += d * d
				}
				if sum < nearest {
					nearest, current.indices[i] = sum, index
				}
			}
			total += nearest
		}
		if total >= bestError {
			break
		}
		best, bestError = current, total
		low, high = solve(block, first, count, current.indices, weights, low, high)
	}
	return best
}

func spread(block texels, first, count int) (low, high [3]float64) {
	var mean [3]float64
	for _, texel := range block {
		for c := range count {
			mean[c] += float64(texel[first+c]) / blockTexels
		}
	}
	axis := [3]float64{1, 1, 1}
	for range 6 {
		var next [3]float64
		for _, texel := range block {
			dot := 0.0
			for c := range count {
				dot += (float64(texel[first+c]) - mean[c]) * axis[c]
			}
			for c := range count {
				next[c] += dot * (float64(texel[first+c]) - mean[c])
			}
		}
		length := math.Sqrt(next[0]*next[0] + next[1]*next[1] + next[2]*next[2])
		if length < 1e-9 {
			break
		}
		for c := range next {
			axis[c] = next[c] / length
		}
	}
	nearest, farthest := math.MaxFloat64, -math.MaxFloat64
	for _, texel := range block {
		dot := 0.0
		for c := range count {
			dot += (float64(texel[first+c]) - mean[c]) * axis[c]
		}
		nearest, farthest = min(nearest, dot), max(farthest, dot)
	}
	scale := 0.0
	for c := range count {
		scale += axis[c] * axis[c]
	}
	for c := range count {
		low[c], high[c] = mean[c]+axis[c]*nearest/scale, mean[c]+axis[c]*farthest/scale
	}
	return low, high
}

// solve is the least squares fit of the endpoints to fixed indices.
func solve(block texels, first, count int, indices [blockTexels]int, weights []int, low, high [3]float64,
) (newLow, newHigh [3]float64) {
	var aa, ab, bb float64
	var ax, bx [3]float64
	for i, texel := range block {
		b := float64(weights[indices[i]]) / 64
		a := 1 - b
		aa, ab, bb = aa+a*a, ab+a*b, bb+b*b
		for c := range count {
			ax[c] += a * float64(texel[first+c])
			bx[c] += b * float64(texel[first+c])
		}
	}
	determinant := aa*bb - ab*ab
	if math.Abs(determinant) < 1e-9 {
		return low, high
	}
	for c := range count {
		newLow[c] = (ax[c]*bb - bx[c]*ab) / determinant
		newHigh[c] = (bx[c]*aa - ax[c]*ab) / determinant
	}
	return newLow, newHigh
}

// anchored turns the fit around when needed, since the first texel's index is
// stored without its top bit.
func (f channelFit) anchored(levels int) channelFit {
	if f.indices[0] < levels/2 {
		return f
	}
	f.low, f.high = f.high, f.low
	for i := range f.indices {
		f.indices[i] = levels - 1 - f.indices[i]
	}
	return f
}

func (b *blockBits) putIndices(indices [blockTexels]int, bits int) {
	for i, index := range indices {
		if i == 0 {
			b.put(index, bits-1)
		} else {
			b.put(index, bits)
		}
	}
}

func encodeSeparate(block texels, mode, colorBits, alphaBits int, alphaWeights []int, alphaIndexBits int,
) [blockTexels]byte {
	color := fit(block, 0, 3, colorBits, bc7Weights2[:]).anchored(len(bc7Weights2))
	alpha := fit(block, 3, 1, alphaBits, alphaWeights).anchored(len(alphaWeights))
	var bits blockBits
	bits.put(1<<mode, mode+1)
	bits.put(0, 2)
	if mode == 4 {
		bits.put(0, 1)
	}
	for c := range 3 {
		bits.put(color.low[c], colorBits)
		bits.put(color.high[c], colorBits)
	}
	bits.put(alpha.low[0], alphaBits)
	bits.put(alpha.high[0], alphaBits)
	bits.putIndices(color.indices, 2)
	bits.putIndices(alpha.indices, alphaIndexBits)
	return bits.bytes()
}

func encodeMode5(block texels) [blockTexels]byte {
	return encodeSeparate(block, 5, 7, 8, bc7Weights2[:], 2)
}

func encodeMode4(block texels) [blockTexels]byte {
	return encodeSeparate(block, 4, 5, 6, bc7Weights3[:], 3)
}

// decodeSeparate reads back the blocks encodeSeparate writes.
func decodeSeparate(data [blockTexels]byte) (out texels) {
	bits := blockBits{words: [2]uint64{
		binary.LittleEndian.Uint64(data[:]), binary.LittleEndian.Uint64(data[8:]),
	}}
	colorBits, alphaBits, alphaIndexBits, alphaWeights := 7, 8, 2, bc7Weights2[:]
	bits.at = 8
	if data[0]&0x1F == 1<<4 {
		colorBits, alphaBits, alphaIndexBits, alphaWeights = 5, 6, 3, bc7Weights3[:]
	}
	var ends [4][2]int
	for c := range 3 {
		ends[c] = [2]int{expand(bits.take(colorBits), colorBits), expand(bits.take(colorBits), colorBits)}
	}
	ends[3] = [2]int{expand(bits.take(alphaBits), alphaBits), expand(bits.take(alphaBits), alphaBits)}
	for i := range out {
		weight := bc7Weights2[bits.take(2-anchorBit(i))]
		for c := range 3 {
			out[i][c] = interpolate(ends[c][0], ends[c][1], weight)
		}
	}
	for i := range out {
		out[i][3] = interpolate(ends[3][0], ends[3][1], alphaWeights[bits.take(alphaIndexBits-anchorBit(i))])
	}
	return out
}

func anchorBit(texel int) int {
	if texel == 0 {
		return 1
	}
	return 0
}

// EncodeMaterialsDDS writes a lightmap as a BC7 DDS file.
func EncodeMaterialsDDS(level *image.NRGBA, srgb bool) ([]byte, error) {
	format := FormatBC7
	if srgb {
		format = FormatBC7SRGB
	}
	data, err := EncodeMaterials(level, format)
	if err != nil {
		return nil, err
	}
	out := make([]byte, ddsHeaderSize, ddsHeaderSize+len(data))
	writeDDSHeader(out, format, level.Bounds().Dx(), level.Bounds().Dy(), 1, len(data))
	return append(out, data...), nil
}

// IsSRGB reports a DDS file whose colors the game reads as sRGB.
func IsSRGB(data []byte) bool {
	if len(data) < ddsHeaderSize || string(data[84:88]) != "DX10" {
		return false
	}
	switch binary.LittleEndian.Uint32(data[128:]) {
	case 29, 72, 75, 78, 91, dxgiBC7SRGB:
		return true
	}
	return false
}
