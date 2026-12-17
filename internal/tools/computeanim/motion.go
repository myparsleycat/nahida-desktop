package computeanim

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/tools/frameswap"
)

const motionStride = 16 // uint vertex, float3 displacement

type motionStep struct {
	frame  int
	data   []byte
	shared bool
}

func (t *track) motionName(frame int) string {
	return fmt.Sprintf("%s_motion%d.buf", t.id, frame)
}

func (t *track) motionResource(frame int) string {
	return t.resourceName(fmt.Sprintf("Motion%d", frame))
}

type motionFrame struct {
	points   [][3]float32
	indices  [][]uint32
	blend    []byte
	texcoord []byte
}

func (t *track) motionFrame(ctx context.Context, frame int) (motionFrame, error) {
	read := func(path string) ([]byte, error) {
		data, err := readFile(ctx, path)
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(t.mod.Root, path)
		if err != nil || !filepath.IsLocal(rel) {
			return nil, infra.ContractError(ErrorSourceChanged + ":" + path)
		}
		sum := sha256.Sum256(data)
		if previous, ok := t.motionSources[rel]; ok && sum != previous {
			return nil, infra.ContractError(ErrorSourceChanged + ":" + path)
		}
		t.motionSources[rel] = sum
		return data, nil
	}
	data, err := readSourceRecords(read, t.position.paths[frame], t.counts[frame], t.layout.stride)
	if err != nil {
		return motionFrame{}, err
	}
	f := motionFrame{points: make([][3]float32, t.counts[frame])}
	for i := range f.points {
		for axis := range 3 {
			value := math.Float32frombits(binary.LittleEndian.Uint32(data[i*t.layout.stride+axis*4:]))

			// Leave room for squared differences between two displacements.
			if !(math.Abs(float64(value)) <= math.Sqrt(math.MaxFloat32/64)) {
				return motionFrame{}, nil
			}
			f.points[i][axis] = value
		}
	}
	for _, p := range t.attrs {
		records, err := readSourceRecords(read, p.path(frame), t.counts[frame], p.stride)
		if err != nil {
			return motionFrame{}, err
		}
		if texcoordNameRE.MatchString(p.name) {
			f.texcoord = records
		} else {
			f.blend = records
		}
	}
	for _, p := range t.indices {
		data, err := read(p.path(frame))
		if err != nil {
			return motionFrame{}, err
		}
		if len(data)%(3*p.stride) != 0 {
			return motionFrame{}, nil
		}
		corners := decodeIndices(data, p.stride)
		if reason, _ := checkBounds(corners, len(f.points), frame); reason != "" {
			return motionFrame{}, nil
		}
		f.indices = append(f.indices, corners)
	}
	return f, nil
}

func (t *track) analyzeMotion(ctx context.Context, progress progressFunc) (string, string, error) {
	if t.layout.stride != 40 && t.layout.stride != 56 || len(t.position.variants) != 1 {
		return ReasonLayoutUnknown, t.label, nil
	}
	if len(t.indices) == 0 {
		return ReasonNoIndexBuffer, t.label, nil
	}
	if detail := t.offsetDraw(); detail != "" {
		return ReasonVertexCountAmbiguous, detail, nil
	}
	for _, name := range t.position.variants[0] {
		r := t.file.Resources[frameswap.ResourceKey(name)]
		if !strings.EqualFold(r.Typ, "Buffer") || r.Stride != t.layout.stride || r.Section.Body == nil {
			return ReasonLayoutUnknown, r.Name, nil
		}
		for _, s := range r.Section.Body {
			switch s.Key() {
			case "type", "stride", "filename", "format":
			default:
				return ReasonLayoutUnknown, r.Name, nil
			}
		}
	}
	for _, g := range t.position.groups {
		for _, s := range g.Slots {
			if s.Kind == frameswap.SlotResource && t.position.member(s.Values[0]) && s.Key != "vb0" {
				return ReasonUnsupportedReference, s.Key, nil
			}
		}
	}
	var blend, texcoord bool
	for _, p := range t.attrs {
		if texcoordNameRE.MatchString(p.name) {
			if texcoord {
				return ReasonLayoutUnknown, p.name, nil
			}
			texcoord = true
		} else {
			if blend || p.stride != 32 {
				return ReasonLayoutUnknown, p.name, nil
			}
			blend = true
		}
	}
	if maxInt(t.counts) > threadsPerGroup*maxDispatchGroups {
		return ReasonTrackTooLarge, t.label, nil
	}
	t.motionSources = make(map[string][sha256.Size]byte)
	var previous motionFrame
	var workspace motionWorkspace
	total := 0
	for i := range t.counts {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		if progress != nil {
			progress(StageRead, i+1, len(t.counts))
		}
		current, err := t.motionFrame(ctx, i)
		if err != nil {
			return "", "", err
		}
		frame := i - 1
		if previous.points != nil && current.points != nil && !t.clock.Accumulator.Stops[t.clock.Start+frame] {
			step := workspace.between(previous, current)
			if len(step.data) > 0 {
				total += len(step.data)
				if total > maxFramesBytes {
					return ReasonTrackTooLarge, t.label, nil
				}
				step.frame = frame
				t.motion = append(t.motion, step)
			}
		}
		previous = current
	}
	if len(t.motion) == 0 {
		return ReasonNoMotion, "", nil
	}
	if slices.ContainsFunc(t.motion, func(step motionStep) bool { return step.shared }) {
		t.warnings = append(t.warnings, WarningSharedMotion)
	}
	return "", "", nil
}

func (t *track) offsetDraw() string {
	var peers map[*frameswap.Section]overrideBindings
	for _, file := range t.mod.files {
		for _, section := range file.Sections {
			var detail string
			eachStatement(file, section, func(s *frameswap.Statement) {
				key := unstagedKey(s.Key())
				switch key {
				case "drawindexed", "drawindexedinstanced", "drawindexedinstancedindirect":
					if zeroBaseVertex(key, s.Value()) {
						return
					}
				default:
					return
				}
				if peers == nil {
					peers = t.overridePeers(false)
				}
				flow := file.bindingFlow()
				flow.evaluate()
				for state := range flow.observed[s.Line] {
					peer := peers[state.root]
					if peer.position || peer.index || file == t.file &&
						(t.position.member(state.buffers[posSlot]) || t.ownsIndex(state.buffers[ibSlot])) {
						detail = fmt.Sprintf("%s line %d", file.Rel, s.Line+1)
						return
					}
				}
			})
			if detail != "" {
				return detail
			}
		}
	}
	return ""
}

// Join triangle corners across both frames, including coincident vertices
// at UV seams, to choose a consistent translation for a changing surface.
type motionComponents []int

func (c motionComponents) root(i int) int {
	for c[i] != i {
		c[i] = c[c[i]]
		i = c[i]
	}
	return i
}

func (c motionComponents) join(i, j int) {
	i, j = c.root(i), c.root(j)
	c[max(i, j)] = min(i, j)
}

type motionFit struct {
	ambiguous  bool
	reordered  bool
	confidence int
	matches    int
	reduction  float64
}

func (f motionFit) shared() bool {
	return f.ambiguous && f.matches >= 3 && f.reduction > 0
}

type motionPoint struct {
	// Both indices refer to the source frame, one for each end of the correspondence.
	from, to int32
	fixed    bool
}

type motionWorkspace struct {
	owner    []int
	vertices motionComponents
	targets  []int
	fits     []motionFit
	from, to []uint32
	points   []motionPoint
	ids      map[[3]float32]uint32
}

func resetMotionSlice[T any](s []T, n int) []T {
	if cap(s) < n {
		return make([]T, n)
	}
	s = s[:n]
	clear(s)
	return s
}

func (w *motionWorkspace) reset(n, m, corners int) {
	w.vertices = slices.Grow(w.vertices[:0], n)[:n]
	w.targets = slices.Grow(w.targets[:0], n)[:n]
	w.fits = resetMotionSlice(w.fits, n)
	w.from = resetMotionSlice(w.from, n)
	w.to = resetMotionSlice(w.to, m)

	if w.ids == nil {
		w.ids = make(map[[3]float32]uint32, min(n, corners))
	} else {
		clear(w.ids)
	}
	w.points = slices.Grow(w.points[:0], min(n, corners)+min(m, corners)+1)[:1]
}

// Cache the coordinate ID per vertex. Split vertices at a seam share an ID
// even when their vertex indices differ between frames.
func (w *motionWorkspace) point(cache []uint32, index int, position [3]float32) *motionPoint {
	id := cache[index]
	if id == 0 {
		id = w.ids[position]
		if id == 0 {
			id = uint32(len(w.points))
			w.ids[position] = id
			w.points = append(w.points, motionPoint{from: -1, to: -1})
		}
		cache[index] = id
	}
	return &w.points[id]
}

func (w *motionWorkspace) between(a, b motionFrame) motionStep {
	for i, indices := range a.indices {
		if len(indices) != len(b.indices[i]) {
			return motionStep{}
		}
	}
	var step motionStep
	n := len(a.points)
	w.owner = resetMotionSlice(w.owner, n)
	for part, indices := range a.indices {
		next := b.indices[part]
		static := true
		for k, v := range indices {
			if w.owner[v] != 0 && w.owner[v] != part+1 {
				return motionStep{}
			}
			w.owner[v] = part + 1
			if a.points[v] != b.points[next[k]] {
				static = false
			}
		}
		if static {
			continue
		}

		w.reset(n, len(b.points), len(indices))
		vertices, targets := w.vertices, w.targets
		for i := range targets {
			targets[i] = -1
			vertices[i] = i
		}

		for k, v := range indices {
			i, j := int(v), int(next[k])
			if len(a.blend) != 0 && !bytes.Equal(a.blend[i*32:i*32+32], b.blend[j*32:j*32+32]) {
				return motionStep{}
			}
			other := k - k%3 + (k+1)%3
			vertices.join(i, int(indices[other]))
			edge := displacement(a.points[i], a.points[indices[other]])
			end := displacement(b.points[j], b.points[next[other]])

			source := w.point(w.from, i, a.points[i])
			if prev := int(source.from); prev >= 0 {
				vertices.join(i, prev)
				if b.points[targets[prev]] != b.points[j] {
					source.fixed = true
				}
			} else {
				source.from = int32(i)
			}

			target := w.point(w.to, j, b.points[j])
			if prev := int(target.to); prev >= 0 {
				vertices.join(i, prev)
				if a.points[prev] != a.points[i] {
					w.points[w.from[prev]].fixed = true
					source.fixed = true
				}
			} else {
				target.to = int32(i)
			}
			if edge[0]*end[0]+edge[1]*end[1]+edge[2]*end[2] < 0 {
				source.fixed = true
			}
			targets[i] = j
		}

		shift, tolerance := sharedTranslation(a.points, b.points, indices, next)

		// A majority elsewhere in this index buffer cannot justify moving
		// a disconnected surface. It must support the shift locally and
		// the shift must reduce its squared position error.
		fits := w.fits
		changed := !slices.Equal(indices, next)
		uvStride := len(a.texcoord) / len(a.points)
		for k, v := range indices {
			i, j := int(v), int(next[k])
			f := &fits[vertices.root(i)]
			f.ambiguous = f.ambiguous || w.points[w.from[i]].fixed ||
				k%3 == 0 && mayFold(a.points, b.points, indices[k:k+3], next[k:k+3])

			// A triangle permutation can preserve every edge and blend weight.
			// Require a majority of matching UV records or stable vertex IDs.
			match := i == j
			if changed && uvStride > 0 {
				match = bytes.Equal(a.texcoord[i*uvStride:(i+1)*uvStride], b.texcoord[j*uvStride:(j+1)*uvStride])
			}
			if match {
				f.confidence++
			} else {
				f.confidence--
			}
			if a.points[i] != b.points[j] {
				f.reordered = f.reordered || w.points[w.from[i]].to >= 0 && w.points[w.to[j]].from >= 0
			}
			if shift != [3]float32{} {
				delta := displacement(a.points[v], b.points[next[k]])
				error2 := lengthSquared(displacement(shift, delta))
				if error2 <= tolerance {
					f.matches++
				}
				f.reduction += float64(lengthSquared(delta) - error2)
			}
		}

		// In a component without a reliable translation, move only vertices
		// with a unique target. Keeping each displacement below a quarter
		// of every incident altitude bounds the triangle's displacement
		// gradient below one, even if its other corners stay fixed.
		for k, v := range indices {
			f := &fits[vertices.root(int(v))]
			if !f.ambiguous || f.shared() {
				continue
			}
			point := a.points[v]
			source := &w.points[w.from[v]]
			if source.fixed {
				continue
			}
			first := k - k%3
			left := a.points[indices[first+(k+1)%3]]
			right := a.points[indices[first+(k+2)%3]]
			if !smallMotion(point, b.points[next[k]], left, right) {
				source.fixed = true
			}
		}
		for i, j := range targets {
			if j < 0 {
				continue
			}
			f := &fits[vertices.root(i)]
			if f.confidence <= 0 || f.reordered {
				continue
			}
			delta := displacement(a.points[i], b.points[j])
			if f.shared() {
				delta = shift
				step.shared = true
			} else if f.ambiguous && w.points[w.from[i]].fixed {
				continue
			}
			if delta == [3]float32{} {
				continue
			}
			step.data = binary.LittleEndian.AppendUint32(step.data, uint32(i))
			for _, d := range delta {
				step.data = binary.LittleEndian.AppendUint32(step.data, math.Float32bits(d))
			}
		}
	}
	return step
}

func crossProduct(base, side [3]float32) [3]float64 {
	var result [3]float64
	for axis := range 3 {
		i, j := (axis+1)%3, (axis+2)%3
		result[axis] = float64(base[i])*float64(side[j]) - float64(base[j])*float64(side[i])
	}
	return result
}

func dotProduct(a, b [3]float64) float64 {
	return a[0]*b[0] + a[1]*b[1] + a[2]*b[2]
}

// Project the interpolated triangle's normal onto its original normal.
// Positive coefficients of (1-t)², t(1-t) and t² keep the winding for all t.
func mayFold(a, b [][3]float32, before, after []uint32) bool {
	u := displacement(a[before[0]], a[before[1]])
	v := displacement(a[before[0]], a[before[2]])
	x := displacement(b[after[0]], b[after[1]])
	y := displacement(b[after[0]], b[after[2]])
	n := crossProduct(u, v)
	return n != [3]float64{} && (dotProduct(n, crossProduct(x, y)) <= 0 ||
		dotProduct(n, crossProduct(u, y))+dotProduct(n, crossProduct(x, v)) <= 0)
}

func smallMotion(point, target, left, right [3]float32) bool {
	base := displacement(left, right)
	n := crossProduct(base, displacement(left, point))
	return 16*float64(lengthSquared(displacement(point, target)))*float64(lengthSquared(base)) < dotProduct(n, n)
}

func displacement(a, b [3]float32) [3]float32 {
	return [3]float32{b[0] - a[0], b[1] - a[1], b[2] - a[2]}
}

func lengthSquared(v [3]float32) float32 { return v[0]*v[0] + v[1]*v[1] + v[2]*v[2] }

// A changing triangulation can still have a common translation. Require
// a strict majority of corner displacements within float rounding error.
func sharedTranslation(a, b [][3]float32, indices, next []uint32) (shift [3]float32, tolerance float32) {
	var candidate [3]float32
	var scale float32
	for _, i := range indices {
		scale = max(scale, lengthSquared(a[i]))
	}
	tolerance = scale * 1e-12
	votes := 0
	for k, i := range indices {
		v := displacement(a[i], b[next[k]])
		if votes == 0 {
			candidate = v
		}
		if lengthSquared(displacement(candidate, v)) <= tolerance {
			votes++
		} else {
			votes--
		}
	}
	if lengthSquared(candidate) <= tolerance {
		return shift, tolerance
	}
	support := 0
	for k, i := range indices {
		v := displacement(a[i], b[next[k]])
		if lengthSquared(displacement(candidate, v)) <= tolerance {
			support++
		}
	}
	if support > len(indices)/2 {
		shift = candidate
	}
	return shift, tolerance
}
