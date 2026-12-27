package modelviewer

import (
	"encoding/binary"
	"math"

	"nahida.live/desktop/internal/meshfmt"

	"github.com/x448/float16"
)

const (
	modelViewerTiledUVLimit  = 32
	modelViewerUVMinCoverage = .95
	modelViewerUVTolerance   = .01
	modelViewerUVMinSpan     = 1e-4
	modelViewerHalfUVFormat  = "DXGI_FORMAT_R16G16_FLOAT"
	modelViewerFloatUVFormat = "DXGI_FORMAT_R32G32_FLOAT"
)

type modelViewerUVStats struct {
	count                  int
	minU, maxU, minV, maxV float64
	meanU, meanV           float64
	sumUU, sumUV, sumVV    float64
}

func (r *modelViewerUVStats) add(u, v float64) {
	if r.count == 0 {
		r.minU, r.maxU, r.minV, r.maxV = u, u, v, v
	} else {
		r.minU, r.maxU = min(r.minU, u), max(r.maxU, u)
		r.minV, r.maxV = min(r.minV, v), max(r.maxV, v)
	}

	r.count++
	du, dv := u-r.meanU, v-r.meanV
	r.meanU += du / float64(r.count)
	r.meanV += dv / float64(r.count)
	r.sumUU += du * (u - r.meanU)
	r.sumUV += du * (v - r.meanV)
	r.sumVV += dv * (v - r.meanV)
}

// The covariance determinant measures two-dimensional spread without assuming
// vertex order. Splitting one float into two halves can vary both axes while
// mapping an entire triangle onto a line.
func (r modelViewerUVStats) areaSquared() float64 {
	n := float64(r.count)
	det := r.sumUU*r.sumVV - r.sumUV*r.sumUV

	// Dividing det by the larger variance sum gives the smaller regression residual sum of squares.
	if r.count < 3 || det <= modelViewerUVMinSpan*modelViewerUVMinSpan*n*max(r.sumUU, r.sumVV) {
		return 0
	}
	return det / (n * n)
}

type modelViewerUVScore struct {
	offset          int
	format          string
	live            bool
	inRange, spread float64
	stats           modelViewerUVStats
}

func (best *modelViewerUVScore) consider(offset int, format string, stats modelViewerUVStats, inRange float64) {
	if inRange < modelViewerUVMinCoverage {
		return
	}
	du, dv := stats.maxU-stats.minU, stats.maxV-stats.minV
	live := du >= modelViewerUVMinSpan && dv >= modelViewerUVMinSpan
	if best.live && !live {
		return
	}
	if live == best.live && (inRange < best.inRange || inRange == best.inRange && du+dv <= best.spread) {
		return
	}
	*best = modelViewerUVScore{
		offset: offset, format: format, live: live,
		inRange: inRange, spread: du + dv, stats: stats,
	}
}

// Splitting one float into two halves discards the other float. Grouping by
// the retained coordinate measures how much of the float2's independent
// variation would disappear, even on a skewed grid shared by several draws.
func (s modelViewerUVScore) collapsesAxis(data []byte, stride, baseOffset, step int) bool {
	if !s.live || s.format != modelViewerFloatUVFormat {
		return false
	}
	keepU := s.offset == baseOffset+4
	retained, discarded := s.stats.sumUU, s.stats.sumVV
	if !keepU {
		retained, discarded = discarded, retained
	}
	residual := discarded - s.stats.sumUV*s.stats.sumUV/retained
	if residual <= 0 {
		return false
	}

	type group struct {
		count int
		mean  float64
	}
	groups := make(map[float32]group)
	nearZeroGroups := 0
	var lost float64
	for vertex := 0; vertex < len(data)/stride; vertex += step {
		at := vertex*stride + s.offset
		u := math.Float32frombits(binary.LittleEndian.Uint32(data[at:]))
		v := math.Float32frombits(binary.LittleEndian.Uint32(data[at+4:]))
		if !modelViewerUVInRange(float64(u), float64(v), -modelViewerUVTolerance) {
			continue
		}
		if !keepU {
			u, v = v, u
		}
		bucket := groups[u]
		if bucket.count == 0 && math.Abs(float64(u)) < modelViewerUVMinSpan {
			nearZeroGroups++
		}
		bucket.count++
		delta := float64(v) - bucket.mean
		bucket.mean += delta / float64(bucket.count)
		lost += delta * (float64(v) - bucket.mean)
		groups[u] = bucket
	}

	// A singleton has no within-group variance. Count its V residual unless
	// distinct packed half pairs are indistinguishable from zero as float U.
	if keepU && residual > modelViewerUVMinSpan*modelViewerUVMinSpan*float64(s.stats.count) {
		slope := s.stats.sumUV / retained
		for u, bucket := range groups {
			if bucket.count != 1 || nearZeroGroups > 1 && math.Abs(float64(u)) < modelViewerUVMinSpan {
				continue
			}
			delta := bucket.mean - s.stats.meanV - slope*(float64(u)-s.stats.meanU)
			lost += delta * delta
		}
	}
	return lost >= modelViewerUVMinCoverage*residual
}

func modelViewerUVInRange(u, v, low float64) bool {
	return u >= low && u <= 2 && v >= low && v <= 2
}

// A narrow or one-dimensional UV0 still takes precedence over UV1.
// Packed colors can look like a constant half2 with a few outliers.
func modelViewerHasLeadingUV(data []byte, stride, offset, step int) bool {
	counts := make(map[uint32]int)
	sampled, valid, dominant := 0, 0, 0
	for vertex := 0; vertex < len(data)/stride; vertex += step {
		at := vertex*stride + offset
		word := binary.LittleEndian.Uint32(data[at:])
		u := math.Abs(float64(meshfmt.HalfToFloat(uint16(word))))
		v := math.Abs(float64(meshfmt.HalfToFloat(uint16(word >> 16))))
		sampled++
		if !(u <= modelViewerTiledUVLimit && v <= modelViewerTiledUVLimit) {
			continue
		}
		valid++
		if u < modelViewerUVMinSpan && v < modelViewerUVMinSpan {
			word = 0
		}
		counts[word]++
		dominant = max(dominant, counts[word])
	}
	return float64(valid) >= modelViewerUVMinCoverage*float64(sampled) &&
		float64(dominant) < modelViewerUVMinCoverage*float64(valid)
}

func detectModelViewerUVBest(data []byte, vertexStride, baseOffset, texcoordStride int) (int, string) {
	total := 0
	if vertexStride > 0 && baseOffset >= 0 && baseOffset < vertexStride {
		total = len(data) / vertexStride
		texcoordStride = min(texcoordStride, vertexStride-baseOffset)
	}
	if total == 0 {
		return baseOffset + 4, modelViewerHalfUVFormat
	}
	if texcoordStride == 48 && modelViewerFloatColorTexcoords(data, vertexStride, baseOffset, total) {
		return baseOffset + 16, modelViewerFloatUVFormat
	}

	var strict, tiled modelViewerUVScore
	var halfCoverage float64
	var wrappedAreaSquared float64
	step := max(1, total/4096)
	for _, relative := range []int{0, 4} {
		for _, format := range []string{modelViewerHalfUVFormat, modelViewerFloatUVFormat} {
			decoder, err := meshfmt.Resolve(format)
			if err != nil || relative+decoder.Size > texcoordStride {
				continue
			}
			offset := baseOffset + relative
			var normal, wide, wrapped modelViewerUVStats
			negative := 0
			afterColor := format == modelViewerHalfUVFormat && relative == 4
			var values [2]float32
			sampled := 0
			for vertex := 0; vertex < total; vertex += step {
				at := vertex*vertexStride + offset
				if err := meshfmt.Decode(data, at, decoder, values[:]); err != nil {
					break
				}
				sampled++
				u, v := float64(values[0]), float64(values[1])
				if modelViewerUVInRange(u, v, -modelViewerUVTolerance) {
					normal.add(u, v)
				}
				if math.Abs(u) <= modelViewerTiledUVLimit && math.Abs(v) <= modelViewerTiledUVLimit {
					wide.add(u, v)
				}
				if afterColor && modelViewerUVInRange(u, v, -1-modelViewerUVTolerance) {
					wrapped.add(u, v)
					if min(u, v) < -modelViewerUVTolerance {
						negative++
					}
				}
			}
			if sampled == 0 {
				continue
			}

			normalCoverage := float64(normal.count) / float64(sampled)
			wideCoverage := float64(wide.count) / float64(sampled)
			strict.consider(offset, format, normal, normalCoverage)
			tiled.consider(offset, format, wide, wideCoverage)
			if afterColor {
				halfCoverage = wideCoverage
				if float64(wrapped.count)/float64(sampled) >= modelViewerUVMinCoverage &&
					float64(negative)/float64(sampled) > 1-modelViewerUVMinCoverage {
					wrappedAreaSquared = wrapped.areaSquared()
				}
			}
		}
	}

	if texcoordStride >= 16 && halfCoverage >= modelViewerUVMinCoverage &&
		(!strict.live || strict.format == modelViewerFloatUVFormat) &&
		repeatsHalfUV(data, vertexStride, baseOffset+4, step) &&
		(strict.offset == baseOffset+4 || !modelViewerHasLeadingUV(data, vertexStride, baseOffset, step)) {
		return baseOffset + 4, modelViewerHalfUVFormat
	}
	if strict.format != "" {
		if wrappedAreaSquared > strict.stats.areaSquared() &&
			!modelViewerHasLeadingUV(data, vertexStride, baseOffset, step) &&
			!strict.collapsesAxis(data, vertexStride, baseOffset, step) {
			return baseOffset + 4, modelViewerHalfUVFormat
		}
		return strict.offset, strict.format
	}
	if tiled.format != "" {
		return tiled.offset, tiled.format
	}
	if texcoordStride >= 8 {
		return baseOffset + 4, modelViewerHalfUVFormat
	}
	return baseOffset, modelViewerHalfUVFormat
}

// Some draws copy half2 UV0 into float2 UV1. Reading across both as float2 can score
// higher on range alone when other draws tile UV0. Constant padding is not a UV copy.
func repeatsHalfUV(data []byte, stride, offset, step int) bool {
	var repeated modelViewerUVStats
	sampled := 0
	for vertex := 0; vertex < len(data)/stride; vertex += step {
		sampled++
		row := data[vertex*stride+offset:]
		u := float16.Fromfloat32(math.Float32frombits(binary.LittleEndian.Uint32(row[4:])))
		v := float16.Fromfloat32(math.Float32frombits(binary.LittleEndian.Uint32(row[8:])))
		if u.Bits() != binary.LittleEndian.Uint16(row) || v.Bits() != binary.LittleEndian.Uint16(row[2:]) {
			continue
		}
		x, y := float64(u.Float32()), float64(v.Float32())
		if math.Abs(x) <= modelViewerTiledUVLimit && math.Abs(y) <= modelViewerTiledUVLimit {
			repeated.add(x, y)
		}
	}
	return repeated.count*4 >= sampled && repeated.areaSquared() > 0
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
