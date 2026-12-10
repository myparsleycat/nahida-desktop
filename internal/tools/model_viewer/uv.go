package modelviewer

import (
	"encoding/binary"
	"math"
	"sort"
)

// A real UV stream can tile well outside the strict range, while a float32 read
// as two halves scatters across the whole half-float range and stays below the
// required share at any plausible limit.
const modelViewerTiledUVLimit = 32

func detectModelViewerUVBest(data []byte, vertexStride, baseOffset, texcoordStride int) (int, string) {
	total := 0
	if vertexStride > 0 {
		total = len(data) / vertexStride
	}
	if total == 0 {
		return baseOffset + 4, "DXGI_FORMAT_R16G16_FLOAT"
	}
	if texcoordStride == 48 && modelViewerFloatColorTexcoords(data, vertexStride, baseOffset, total) {
		return baseOffset + 16, "DXGI_FORMAT_R32G32_FLOAT"
	}
	type score struct {
		live            bool
		inRange, spread float64
		offset          int
		format          string
	}
	step := max(1, total/4096)
	collect := func(low, high float64) []score {
		var scores []score
		for _, relative := range []int{0, 4} {
			for _, format := range []string{"DXGI_FORMAT_R16G16_FLOAT", "DXGI_FORMAT_R32G32_FLOAT"} {
				decoder, decoderErr := resolveModelViewerFormatDecoder(format)
				if decoderErr != nil || decoder.byteSize <= 0 {
					continue
				}
				size := decoder.byteSize
				if relative+size > texcoordStride {
					continue
				}
				var us, vs []float64
				values := make([]float32, max(decoder.components, 2))
				sampled := 0
				for vertex := 0; vertex < total; vertex += step {
					if err := readModelViewerDecoded(
						data,
						vertex*vertexStride+baseOffset+relative,
						decoder,
						values,
					); err != nil {
						break
					}
					sampled++
					u, v := float64(values[0]), float64(values[1])
					if u >= low && u <= high && v >= low && v <= high {
						us = append(us, u)
						vs = append(vs, v)
					}
				}
				if sampled == 0 || len(us) == 0 {
					continue
				}
				inRange := float64(len(us)) / float64(sampled)
				if inRange < .95 {
					continue
				}
				minU, maxU, minV, maxV := us[0], us[0], vs[0], vs[0]
				for i := range us {
					minU = min(minU, us[i])
					maxU = max(maxU, us[i])
					minV = min(minV, vs[i])
					maxV = max(maxV, vs[i])
				}
				du, dv := maxU-minU, maxV-minV
				scores = append(
					scores,
					score{
						live:    du >= 1e-4 && dv >= 1e-4,
						inRange: inRange,
						spread:  du + dv,
						offset:  baseOffset + relative,
						format:  format,
					},
				)
			}
		}
		return scores
	}
	scores := collect(-.01, 2)
	if len(scores) == 0 {
		scores = collect(-modelViewerTiledUVLimit, modelViewerTiledUVLimit)
	}
	sort.SliceStable(scores, func(i, j int) bool {
		if scores[i].live != scores[j].live {
			return scores[i].live
		}
		if scores[i].inRange != scores[j].inRange {
			return scores[i].inRange > scores[j].inRange
		}
		return scores[i].spread > scores[j].spread
	})
	if len(scores) > 0 {
		return scores[0].offset, scores[0].format
	}
	if texcoordStride >= 8 {
		return baseOffset + 4, "DXGI_FORMAT_R16G16_FLOAT"
	}
	return baseOffset, "DXGI_FORMAT_R16G16_FLOAT"
}

// Some ZZMI exports expand the four UNORM8 color channels to floats before UV0.
func modelViewerFloatColorTexcoords(data []byte, stride, offset, vertices int) bool {
	if offset < 0 || offset+24 > stride {
		return false
	}
	sampled, matching, hasColor := 0, 0, false
	for index := 0; index < vertices; index += max(1, vertices/512) {
		row := data[index*stride+offset : index*stride+offset+24]
		sampled++
		color := true
		meaningful := false
		for channel := range 4 {
			value := float64(math.Float32frombits(binary.LittleEndian.Uint32(row[channel*4:])))
			channel8 := value * 255
			quantized := math.Round(channel8)
			if !(value == 0 || value > 0 && value <= 1 && quantized > 0 && math.Abs(channel8-quantized) < 0.0001) {
				color = false
				break
			}
			meaningful = meaningful || value > 0
		}
		u := math.Float32frombits(binary.LittleEndian.Uint32(row[16:]))
		v := math.Float32frombits(binary.LittleEndian.Uint32(row[20:]))
		if color && u >= -0.01 && u <= 2 && v >= -0.01 && v <= 2 {
			matching++
			hasColor = hasColor || meaningful
		}
	}
	return hasColor && matching*100 >= sampled*95
}
