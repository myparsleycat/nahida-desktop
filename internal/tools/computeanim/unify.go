package computeanim

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/tools/frameswap"
)

// unified is a track's mesh in one vertex order for every frame.
type unified struct {
	count     int
	reordered bool
	// ids holds the unified vertex of every corner of the index parts in
	// order, and frameIdx the vertex of each frame behind every unified
	// vertex. Both are nil when the track keeps its vertex order.
	ids      []uint32
	corners  []int
	frameIdx [][]uint32
	// animated lists vertices that differ between the initial pose and a reachable pose.
	animated  []uint32
	normalize bool
}

func (u *unified) vertex(frame int, v uint32) uint32 {
	if u.frameIdx == nil {
		return v
	}
	return u.frameIdx[frame][v]
}

type progressFunc func(stage string, done, total int)

// reportFunc reports a stage of the track-th of tracks candidate tracks; both
// are 0 for a stage over the whole mod.
type reportFunc func(track, tracks int, stage string, done, total int)

func (r reportFunc) track(track, tracks int) progressFunc {
	if r == nil {
		return nil
	}
	return func(stage string, done, total int) { r(track, tracks, stage, done, total) }
}

func readFile(ctx context.Context, path string) ([]byte, error) {
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return nil, err
	}
	defer release()
	return os.ReadFile(path)
}

func readSourceRecords(read func(string) ([]byte, error), path string, count, stride int) ([]byte, error) {
	data, err := read(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			err = infra.WithCause(infra.ContractError(ErrorSourceChanged+":"+path), err)
		}
		return nil, err
	}
	if len(data)%stride != 0 || len(data)/stride != count {
		return nil, infra.ContractError(ErrorSourceChanged + ":" + path)
	}
	return data, nil
}

func decodeIndices(data []byte, size int) []uint32 {
	out := make([]uint32, len(data)/size)
	for index := range out {
		if size == 2 {
			out[index] = uint32(binary.LittleEndian.Uint16(data[2*index:]))
		} else {
			out[index] = binary.LittleEndian.Uint32(data[4*index:])
		}
	}
	return out
}

// frameIndices reads the corners of every index part of one frame in order.
func (t *track) frameIndices(ctx context.Context, frame int) ([]uint32, error) {
	read := func(path string) ([]byte, error) { return readFile(ctx, path) }
	var out []uint32
	for _, p := range t.indices {
		data, err := readSourceRecords(read, p.path(frame), p.elements, p.stride)
		if err != nil {
			return nil, err
		}
		out = append(out, decodeIndices(data, p.stride)...)
	}
	return out, nil
}

// A reason leaves the track on its original frame selection.
func (t *track) analyze(ctx context.Context, progress progressFunc) (string, string, error) {
	if t.clock.Accumulator != nil {
		return t.analyzeMotion(ctx, progress)
	}
	u := &unified{}
	t.unify = u
	frames := len(t.counts)
	if t.identity {
		u.count = t.counts[0]
	} else if reason, detail, err := t.refine(ctx, progress); reason != "" || err != nil {
		return reason, detail, err
	}

	t.attrs = slices.DeleteFunc(t.attrs, func(p *part) bool {
		return !u.reordered && p.family != nil && p.family.sharedTexcoord != ""
	})
	for _, p := range t.attrs {
		if p.family != nil && p.family.sharedTexcoord != "" {
			return ReasonUnsupportedReference, p.family.sharedTexcoord, nil
		}
		if reason, detail, err := t.verifyAttribute(ctx, p); reason != "" || err != nil {
			return reason, detail, err
		}
	}
	if progress != nil {
		progress(StageVerify, 1, 1)
	}

	stride := t.layout.stride
	read := func(path string) ([]byte, error) { return readFile(ctx, path) }
	used := make([]bool, frames)
	used[t.clock.InitialFrame] = true
	for slot := range frames {
		used[t.clock.SourceFrame(slot)] = true
	}
	first := slices.Index(used, true)
	var base []byte
	moving := make([]bool, u.count)
	for frame, path := range t.position.paths {
		if !used[frame] {
			continue
		}
		data, err := readSourceRecords(read, path, t.counts[frame], stride)
		if err != nil {
			return "", "", err
		}
		if frame == first {
			if t.layout.kind == layoutRecords && stride == 24 && packedPositionRecords(data) {
				t.layout.packed = true
				t.layout.normal = -1
			}
			base = data
			continue
		}
		if t.layout.packed && !packedPositionRecords(data) {
			return ReasonLayoutUnknown, fmt.Sprintf("%s frame %d", path, t.clock.Start+frame), nil
		}

		for v := range u.count {
			if moving[v] {
				continue
			}
			a := int(u.vertex(first, uint32(v))) * stride
			b := int(u.vertex(frame, uint32(v))) * stride
			if !bytes.Equal(base[a:a+stride], data[b:b+stride]) {
				moving[v] = true
			}
		}
		if progress != nil {
			progress(StageRead, frame, frames-1)
		}
	}
	for v, m := range moving {
		if m {
			u.animated = append(u.animated, uint32(v))
		}
	}
	u.normalize = t.layout.kind == layoutRecords && !t.layout.packed && unitNormals(base, first, t.layout, u)

	if reason, detail := t.checkShaderLimits(); reason != "" {
		return reason, detail, nil
	}
	if largest := maxInt(t.counts); float64(u.count) > 1.5*float64(largest) {
		t.warnings = append(t.warnings, WarningUnifiedGrowth)
	}
	reason, detail := t.checkCounts()
	return reason, detail, nil
}

func (t *track) checkShaderLimits() (string, string) {
	if groups := t.dispatchGroups(); groups > maxDispatchGroups {
		return ReasonTrackTooLarge, fmt.Sprintf("%d dispatch groups", groups)
	}
	moving := len(t.unify.animated)
	if int64(moving)*int64(t.layout.stride)*int64(len(t.counts)) > maxFramesBytes {
		return ReasonTrackTooLarge, fmt.Sprintf("%d moving vertices", moving)
	}
	return "", ""
}

// checkCounts fails when the unified mesh outgrows its index format, or
// outgrows every frame and a vertex count cannot be raised safely, or a
// partial draw cannot be remapped.
func (t *track) checkCounts() (string, string) {
	u := t.unify
	for _, p := range t.indices {
		if p.stride == 2 && u.count > 1<<16 {
			return ReasonIndexFormatUnsupported, fmt.Sprintf("%s: %d vertices", p.name, u.count)
		}
	}
	inScope, untied, short := t.countCandidates()
	if len(short) > 0 {
		if len(inScope) != 0 || len(untied) != 0 || !t.fixedSkinningCounts(short) {
			return ReasonVertexCountAmbiguous, fmt.Sprintf("line %d holds a smaller frame's count", short[0]+1)
		}
		inScope = short
	}
	sensitive := true
	if u.reordered {
		file, line, countSensitive := t.partialDraw(inScope)
		sensitive = countSensitive
		if file != nil {
			return ReasonVertexCountAmbiguous, fmt.Sprintf("%s line %d uses an unmapped vertex range", file.Rel, line+1)
		}
	}
	largest := maxInt(t.counts)
	if u.count <= largest && len(short) == 0 {
		return "", ""
	}
	if len(untied) > 0 {
		return ReasonVertexCountAmbiguous, fmt.Sprintf("line %d", untied[0]+1)
	}
	t.countLines = inScope
	if len(t.countLines) > 0 || len(t.overrides) > 0 || t.hasCountSlot() ||
		!sensitive && t.layout.kind == layoutRecords && !t.skinsPositions() {
		return "", ""
	}
	return ReasonVertexCountGrows, fmt.Sprintf("%d to %d vertices", largest, u.count)
}

func (t *track) skinsPositions() bool {
	for _, g := range t.position.groups {
		for _, s := range g.Slots {
			if s.Key == `resource\srmi\positionbuffer` {
				return true
			}
		}
	}
	return false
}

// hasCountSlot reports a vertex count that differs between the frames of a
// group of the track, which the rewrite sets to the unified count.
func (t *track) hasCountSlot() bool {
	want := make([]string, len(t.counts))
	for frame, count := range t.counts {
		want[frame] = strconv.Itoa(count)
	}
	for _, g := range t.position.groups {
		for _, s := range g.Slots {
			if s.Kind == frameswap.SlotLiteral && slices.Equal(s.Values, want) {
				return true
			}
		}
	}
	return false
}

func maxInt(values []int) int {
	out := 0
	for _, v := range values {
		out = max(out, v)
	}
	return out
}

// refine numbers the unified vertices: two corners share one exactly when
// they index the same vertex in every frame. Numbers follow the first corner
// of each vertex, so the order is the same on every run.
func (t *track) refine(ctx context.Context, progress progressFunc) (string, string, error) {
	u := t.unify
	frames := len(t.counts)
	first, err := t.frameIndices(ctx, 0)
	if err != nil {
		return "", "", err
	}
	for _, p := range t.indices {
		u.corners = append(u.corners, p.elements)
	}
	if reason, detail := checkBounds(first, t.counts[0], t.clock.Start); reason != "" {
		return reason, detail, nil
	}
	ids := first
	for frame := 1; frame < frames; frame++ {
		indices, err := t.frameIndices(ctx, frame)
		if err != nil {
			return "", "", err
		}
		if len(indices) != len(ids) {
			return ReasonTopologyVaries, fmt.Sprintf("frame %d", t.clock.Start+frame), nil
		}
		if reason, detail := checkBounds(indices, t.counts[frame], t.clock.Start+frame); reason != "" {
			return reason, detail, nil
		}
		dense := make(map[uint64]uint32, len(ids)/2)
		next := make([]uint32, len(ids))
		for c, id := range ids {
			key := uint64(id)<<32 | uint64(indices[c])
			v, ok := dense[key]
			if !ok {
				v = uint32(len(dense))
				dense[key] = v
			}
			next[c] = v
		}
		ids = next
		u.count = len(dense)
		if progress != nil {
			progress(StageUnify, frame, frames-1)
		}
	}
	u.ids = ids

	rep := make([]int, u.count)
	for v := range rep {
		rep[v] = -1
	}
	for c, v := range ids {
		if rep[v] < 0 {
			rep[v] = c
		}
	}
	u.frameIdx = make([][]uint32, frames)
	for frame := range frames {
		indices := first
		if frame > 0 {
			if indices, err = t.frameIndices(ctx, frame); err != nil {
				return "", "", err
			}
			if _, detail := checkBounds(indices, t.counts[frame], t.clock.Start+frame); detail != "" {
				return "", "", infra.ContractError(ErrorSourceChanged + ":" + detail)
			}
		}
		column := make([]uint32, u.count)
		seen := make([]bool, t.counts[frame])
		covered := 0
		for v, c := range rep {
			column[v] = indices[c]
			if column[v] != uint32(v) {
				u.reordered = true
			}
			if !seen[indices[c]] {
				seen[indices[c]] = true
				covered++
			}
		}
		if covered != t.counts[frame] {
			return ReasonUnreferencedVertices, fmt.Sprintf(
				"frame %d: %d of %d vertices", t.clock.Start+frame, covered, t.counts[frame],
			), nil
		}
		u.frameIdx[frame] = column
	}
	return "", "", nil
}

func checkBounds(indices []uint32, count, frame int) (string, string) {
	for c, index := range indices {
		if int(index) >= count {
			return ReasonIndexOutOfRange, fmt.Sprintf("frame %d corner %d: %d of %d", frame, c, index, count)
		}
	}
	return "", ""
}

func (t *track) frameTexcoords(p *part) bool {
	// Remap whole vb1 records so packed attributes stay with their frame.
	if p.family == nil || !supportsFrameTexcoords(t.importer) {
		return false
	}
	for _, variant := range p.family.variants {
		for _, name := range variant {
			r := t.file.Resources[frameswap.ResourceKey(name)]
			if r.Stride != p.stride || !texcoordNameRE.MatchString(name) {
				return false
			}
		}
	}
	for _, g := range p.family.groups {
		for _, s := range g.Slots {
			if s.Kind == frameswap.SlotResource && p.family.member(s.Values[0]) && s.Key != "vb1" {
				return false
			}
		}
	}
	return true
}

func (u *unified) remapRecords(data []byte, stride, frame int) []byte {
	if u.frameIdx == nil {
		return data
	}
	out := make([]byte, u.count*stride)
	for v, source := range u.frameIdx[frame] {
		offset := int(source) * stride
		copy(out[v*stride:(v+1)*stride], data[offset:offset+stride])
	}
	return out
}

func (t *track) analyzeTexcoords(ctx context.Context, p *part) (string, string, error) {
	read := func(path string) ([]byte, error) { return readFile(ctx, path) }
	representatives := make([]int, len(t.counts))
	seen := make(map[[sha256.Size]byte]int)
	bindings := make(map[string]int)
	var data []byte
	for frame, count := range t.counts {
		if frame == 0 || p.family != nil {
			var err error
			data, err = readSourceRecords(read, p.path(frame), p.sourceCount(count), p.stride)
			if err != nil {
				return "", "", err
			}
		}
		digest := sha256.Sum256(t.unify.remapRecords(data, p.stride, frame))
		first, ok := seen[digest]
		if !ok {
			first = frame
			seen[digest] = frame
		}
		representatives[frame] = first
		if p.static != nil {
			continue
		}
		for _, variant := range p.family.variants {
			key := frameswap.ResourceKey(variant[frame])
			if previous, ok := bindings[key]; ok && previous != first {
				return ReasonAttributeVaries, fmt.Sprintf(
					"%s frame %d reuses a resource with different vertex order",
					p.name,
					t.clock.Start+frame,
				), nil
			}
			bindings[key] = first
		}
	}
	if len(seen) > 1 {
		p.attributeFrames = representatives
	}
	return "", "", nil
}

func (t *track) verifyAttribute(ctx context.Context, p *part) (string, string, error) {
	if p.texcoordBinding != nil || t.frameTexcoords(p) {
		return t.analyzeTexcoords(ctx, p)
	}
	u := t.unify
	read := func(path string) ([]byte, error) { return readFile(ctx, path) }
	ref, err := readSourceRecords(read, p.path(0), t.counts[0], p.stride)
	if err != nil {
		return "", "", err
	}
	if p.static != nil {
		if t.identity {
			return "", "", nil
		}
		for v := range t.counts[0] {
			a := v * p.stride
			b := int(u.vertex(0, uint32(v))) * p.stride
			if !bytes.Equal(ref[a:a+p.stride], ref[b:b+p.stride]) {
				p.changesStaticOrder = true
				break
			}
		}
	}
	for frame := 1; frame < len(t.counts); frame++ {
		data := ref
		if p.family != nil {
			if data, err = readSourceRecords(read, p.path(frame), t.counts[frame], p.stride); err != nil {
				return "", "", err
			}
		}
		for v := range u.count {
			a := int(u.vertex(0, uint32(v))) * p.stride
			b := int(u.vertex(frame, uint32(v))) * p.stride
			if !bytes.Equal(ref[a:a+p.stride], data[b:b+p.stride]) {
				return ReasonAttributeVaries, fmt.Sprintf(
					"%s frame %d vertex %d", p.name, t.clock.Start+frame, b/p.stride,
				), nil
			}
		}
	}
	return "", "", nil
}

// unitNormals reports normals of unit length in nearly every vertex of the
// reference frame, which the shader then normalizes after blending.
func unitNormals(base []byte, frame int, layout recordLayout, u *unified) bool {
	if layout.normal < 0 || u.count == 0 {
		return false
	}
	unit := 0
	for v := range u.count {
		offset := int(u.vertex(frame, uint32(v)))*layout.stride + 4*layout.normal
		var length float64
		for axis := range 3 {
			value := float64(math.Float32frombits(binary.LittleEndian.Uint32(base[offset+4*axis:])))
			length += value * value
		}
		if length = math.Sqrt(length); length > 0.9 && length < 1.1 {
			unit++
		}
	}
	return unit*1000 >= u.count*999
}
