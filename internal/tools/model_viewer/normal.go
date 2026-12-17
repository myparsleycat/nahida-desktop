package modelviewer

import "math"

type normalWorkspace struct {
	proc   uintptr
	keys   [][3]int64
	slots  []int32
	groups []int32
	sums   [][3]float64
	output []float32
}

// Vertices split along UV seams need a shared outline direction to keep the hull closed.
func AveragedNormals(positions, normals []float32) []float32 {
	var w normalWorkspace
	return w.average(positions, normals, 3)
}

// AverageRecordNormals takes interleaved XYZ positions and normals. The next call reuses the result.
func (d *ComputeDeformer) AverageRecordNormals(current []float32) []float32 {
	if len(current) < 6 {
		return nil
	}
	return d.normals.average(current, current[3:], 6)
}

func (w *normalWorkspace) average(positions, normals []float32, stride int) []float32 {
	vertices := len(positions) / stride
	size := 1
	for size < vertices*2 {
		size <<= 1
	}
	if size > len(w.slots) {
		w.keys = make([][3]int64, size)
		w.slots = make([]int32, size)
	}
	if vertices > len(w.groups) {
		w.groups = make([]int32, vertices)
		w.sums = make([][3]float64, vertices)
		w.output = make([]float32, vertices*3)
	}
	output := w.output[:vertices*3]
	if w.proc != 0 && w.nativeAverage(positions, vertices, size) {
		return output
	}

	slots := w.slots[:size]
	for i := range slots {
		slots[i] = -1
	}
	sums := w.sums[:0]
	for v := range vertices {
		var k [3]int64
		for i := range 3 {
			k[i] = int64(math.Round(float64(positions[v*stride+i]) * 1e5))
		}
		hash := uint64(k[0])*0x9e3779b97f4a7c15 ^ uint64(k[1])*0xc2b2ae3d27d4eb4f ^ uint64(k[2])*0x165667b19e3779f9
		slot := int((hash ^ hash>>29) & uint64(size-1))
		for slots[slot] >= 0 && w.keys[slot] != k {
			slot = (slot + 1) & (size - 1)
		}
		group := slots[slot]
		if group < 0 {
			group = int32(len(sums))
			w.keys[slot], slots[slot] = k, group
			sums = append(sums, [3]float64{})
		}
		w.groups[v] = group
		for i := range 3 {
			sums[group][i] += float64(normals[v*stride+i])
		}
	}
	for i, n := range sums {
		if length := math.Sqrt(n[0]*n[0] + n[1]*n[1] + n[2]*n[2]); length > 0 {
			scale := 1 / length
			for axis := range 3 {
				sums[i][axis] *= scale
			}
		}
	}
	for v, group := range w.groups[:vertices] {
		n := sums[group]
		output[v*3], output[v*3+1], output[v*3+2] = float32(n[0]), float32(n[1]), float32(n[2])
	}
	return output
}
