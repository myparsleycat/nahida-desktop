package frameanalysis

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"

	"nahida.live/desktop/internal/meshfmt"
)

type Attribute struct {
	meshfmt.Element
	Min        []float64      `json:"min,omitempty"`
	Max        []float64      `json:"max,omitempty"`
	Center     []float64      `json:"center,omitempty"`
	NonFinite  int            `json:"non_finite,omitempty"`
	Zero       int            `json:"zero_vectors,omitempty"`
	NonUnit    int            `json:"non_unit,omitempty"`
	Outside    int            `json:"outside_unit_range,omitempty"`
	BadSum     int            `json:"weight_sum_errors,omitempty"`
	Influences [5]int         `json:"influence_counts,omitempty"`
	Bones      map[string]int `json:"bone_frequency,omitempty"`
	Examples   []uint32       `json:"examples,omitempty"`
	decoder    meshfmt.Decoder
}

const maxVertices = 1 << 18

type meshSample struct {
	order                                     []int
	ids                                       []uint32
	points                                    []meshVertex
	hasPosition, hasUV, hasNormal, hasWeights bool
	reads                                     int64
	attributes                                int
}
type meshVertex struct {
	position, normal, tangent                  [3]float64
	uv                                         [2]float64
	weight                                     float64
	bad, positionOK, uvOK, normalOK, tangentOK bool
}

func (o BufferOptions) selection(first, count *uint32, available int64, limit int) (int64, int, error) {
	start, n := int64(0), available
	if o.Scope == "draw" {
		if count == nil {
			return 0, 0, errors.New("MISSING_DRAW_RANGE: use buffer scope")
		}
		n = int64(*count)
		if first != nil {
			start = int64(*first)
		}
	}
	start += int64(o.First)
	n -= int64(o.First)
	if o.Count != 0 {
		n = min(n, int64(o.Count))
	}
	if n <= 0 {
		return 0, 0, errors.New("EMPTY_RANGE")
	}
	if n > int64(limit) {
		return 0, 0, fmt.Errorf("RANGE_LIMIT: select at most %d records with first and count", limit)
	}
	return start, int(n), nil
}

func (m *meshSample) indices(
	d Draw,
	s *BufferStream,
	f File,
	o BufferOptions,
	read ReadBuffer,
	out *BufferReport,
) error {
	start, n, err := o.selection(d.FirstIndex, d.IndexCount, s.Available, 1<<20)
	if err != nil {
		return err
	}
	if start+int64(n) > s.Available {
		return errors.New("INCOMPLETE_IB: draw range exceeds index dump")
	}
	if o.Scope == "draw" && d.BaseVertex != nil {
		out.BaseVertex = *d.BaseVertex
	}
	data := make([]byte, n*s.Stride)
	if err = read(
		f,
		func(r io.ReaderAt) error { _, err := r.ReadAt(data, int64(s.Offset)+start*int64(s.Stride)); return err },
	); err != nil {
		return err
	}
	indices, err := meshfmt.DecodeIndices(data, out.IndexFormat)
	if err != nil {
		return err
	}
	s.Read = n
	m.order = make([]int, n)
	m.ids = make([]uint32, 0, n)
	for i, v := range indices {
		if o.Restart != nil && v == *o.Restart {
			out.Restarts++
			m.order[i] = -1
			continue
		}
		id := int64(v) + int64(out.BaseVertex)
		if id < 0 || id > math.MaxUint32 {
			out.InvalidIndices++
			m.order[i] = -2
			continue
		}
		m.order[i] = int(id)
		m.ids = append(m.ids, uint32(id))
	}
	slices.Sort(m.ids)
	m.ids = slices.Compact(m.ids)
	if len(m.ids) > maxVertices {
		return errors.New("RANGE_LIMIT: select fewer distinct vertices")
	}
	for i, id := range m.order {
		if id >= 0 {
			m.order[i], _ = slices.BinarySearch(m.ids, uint32(id))
		}
	}
	out.UniqueVertices = len(m.ids)
	return nil
}

func (o BufferOptions) attributesFor(api string, slot int, l meshfmt.Layout, s *BufferStream) error {
	for _, e := range l.Elements {
		if o.Slot == s.Slot && len(o.Elements) > 0 {
			e.InputSlot = slot
		}
		if e.InputSlot != slot {
			continue
		}
		e.SemanticName = strings.ToUpper(e.SemanticName)
		if api == "Vulkan" && e.SemanticName == "ATTRIBUTE" {
			for _, v := range o.Overrides {
				if v.Slot == slot && v.Location == e.SemanticIndex {
					e.SemanticName = strings.ToUpper(v.Semantic)
					e.SemanticIndex = v.Index
					break
				}
			}
		}
		if len(e.SemanticName) > 64 || e.SemanticIndex < 0 || e.SemanticName == "" || e.InstanceDataStepRate < 0 ||
			e.InstanceDataStepRate > math.MaxUint32 {
			return errors.New("INVALID_LAYOUT: invalid semantic or step rate")
		}
		if e.InputSlotClass == "" {
			e.InputSlotClass = "per-vertex"
		}
		instance := e.InputSlotClass == "per-instance"
		if !instance && e.InputSlotClass != "per-vertex" ||
			len(s.Attributes) > 0 && (s.Instance != instance || s.Step != e.InstanceDataStepRate) {
			return errors.New("INVALID_LAYOUT: inconsistent input class or step")
		}
		s.Instance, s.Step = instance, e.InstanceDataStepRate
		e.Format = strings.TrimPrefix(strings.ToUpper(e.Format), "DXGI_FORMAT_")
		channels, kind, _ := strings.Cut(e.Format, "_")
		switch channels {
		case "R8",
			"R8G8",
			"R8G8B8A8",
			"R16",
			"R16G16",
			"R16G16B16A16",
			"R32",
			"R32G32",
			"R32G32B32",
			"R32G32B32A32",
			"R10G10B10A2":
		default:
			return errors.New("INVALID_LAYOUT: unsupported channel order or width")
		}
		switch kind {
		case "FLOAT", "UNORM", "SNORM", "SINT", "UINT":
		default:
			return errors.New("INVALID_LAYOUT: unsupported encoding")
		}
		decoder, err := meshfmt.Resolve(e.Format)
		if err != nil || decoder.Components > 4 || e.AlignedByteOffset < 0 ||
			e.AlignedByteOffset > s.Stride-decoder.Size {
			return errors.New("INVALID_LAYOUT: unsupported format or attribute exceeds stride")
		}
		s.Attributes = append(s.Attributes, Attribute{Element: e, decoder: decoder})
	}
	if len(s.Attributes) == 0 {
		return errors.New("MISSING_LAYOUT: capture vb as buf and txt or specify elements")
	}
	return nil
}

func (m *meshSample) vertices(
	ctx context.Context,
	d Draw,
	slot int,
	l meshfmt.Layout,
	s *BufferStream,
	f File,
	o BufferOptions,
	read ReadBuffer,
	out *BufferReport,
) error {
	if err := o.attributesFor(out.API, slot, l, s); err != nil {
		return err
	}
	m.attributes += len(s.Attributes)
	if m.attributes > 64 {
		return errors.New("LAYOUT_LIMIT: select fewer attributes")
	}
	ids := m.ids
	if s.Instance || m.order == nil || o.Scope == "buffer" {
		first, count := d.FirstVertex, d.VertexCount
		if s.Instance && o.Scope == "draw" {
			count = d.Instances
			if count == nil {
				count = new(uint32(1))
			}
			first = d.FirstInstance
			if s.Step == 0 {
				count = new(uint32(1))
			} else {
				count = new(uint32((uint64(*count) + uint64(s.Step) - 1) / uint64(s.Step)))
			}
		}
		selection := o
		if s.Instance && o.Scope == "draw" {
			selection.First, selection.Count = 0, 0
		}
		start, n, err := selection.selection(first, count, s.Available, maxVertices)
		if err != nil {
			return err
		}
		if start+int64(n) > 1<<32 {
			return errors.New("INVALID_DRAW_RANGE")
		}
		ids = make([]uint32, n)
		for i := range ids {
			ids[i] = uint32(start + int64(i))
		}
		if !s.Instance && m.order == nil {
			m.ids = ids
			out.UniqueVertices = n
			m.order = make([]int, n)
			for i := range m.order {
				m.order[i] = i
			}
		}
	}
	if !s.Instance && len(m.points) < len(ids) {
		m.points = append(m.points, make([]meshVertex, len(ids)-len(m.points))...)
	}
	err := read(f, func(r io.ReaderAt) error {
		page := make([]byte, 64<<10)
		var begin, end int64
		for i, id := range ids {
			if i%1024 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			if int64(id) >= s.Available {
				s.OutOfBounds = len(ids) - i
				break
			}
			at := int64(s.Offset) + int64(id)*int64(s.Stride)
			if at+int64(s.Stride) > end {
				begin = at
				limit := min(s.Available, int64(ids[len(ids)-1])+1)
				end = min(at+int64(len(page)), int64(s.Offset)+limit*int64(s.Stride))
				m.reads += end - begin
				if m.reads > 128<<20 {
					return errors.New("READ_LIMIT: select fewer records")
				}
				if _, err := r.ReadAt(page[:end-begin], at); err != nil {
					return err
				}
			}
			var instance meshVertex
			v := &instance
			if !s.Instance {
				v = &m.points[i]
			}
			for j := range s.Attributes {
				a := &s.Attributes[j]
				var values [4]float32
				offset := int(at-begin) + a.AlignedByteOffset
				if err := meshfmt.Decode(page, offset, a.decoder, values[:]); err != nil {
					return err
				}
				a.add(id, values[:a.decoder.Components], v, o.MaxExamples)
			}
			s.Read++
		}
		return nil
	})
	if err != nil {
		return err
	}
	for i := range s.Attributes {
		a := &s.Attributes[i]
		if s.Instance {
			continue
		}
		switch a.SemanticName {
		case "POSITION":
			m.hasPosition = true
			for j := range a.Min {
				a.Center = append(a.Center, (a.Max[j]+a.Min[j])/2)
			}
		case "NORMAL":
			m.hasNormal = true
		case "TEXCOORD":
			m.hasUV = true
		case "BLENDWEIGHT", "BLENDWEIGHTS":
			m.hasWeights = true
		}
	}
	return nil
}

func (a *Attribute) add(id uint32, values []float32, v *meshVertex, limit int) {
	var p [4]float64
	finite := true
	for i, x := range values {
		p[i] = float64(x)
		if math.IsNaN(p[i]) || math.IsInf(p[i], 0) {
			finite = false
		}
	}
	bad := !finite
	if !finite {
		a.NonFinite++
	} else {
		if a.Min == nil {
			a.Min = slices.Clone(p[:len(values)])
			a.Max = slices.Clone(a.Min)
		}
		for i := range values {
			a.Min[i] = min(a.Min[i], p[i])
			a.Max[i] = max(a.Max[i], p[i])
		}
		switch a.SemanticName {
		case "POSITION":
			if !v.positionOK && len(values) >= 2 {
				v.position = [3]float64(p[:3])
				v.positionOK = true
			}
		case "NORMAL", "TANGENT":
			if len(values) < 3 {
				break
			}
			length := math.Sqrt(p[0]*p[0] + p[1]*p[1] + p[2]*p[2])
			if length < 1e-6 {
				a.Zero++
				bad = true
			} else if math.Abs(length-1) > 0.02 {
				a.NonUnit++
				bad = true
			}
			if a.SemanticName == "NORMAL" {
				v.normal = [3]float64(p[:3])
				v.normalOK = true
			} else {
				v.tangent = [3]float64(p[:3])
				v.tangentOK = true
			}
		case "TEXCOORD", "COLOR":
			n := len(values)
			if a.SemanticName == "TEXCOORD" {
				n = min(2, n)
				if !v.uvOK && n == 2 {
					v.uv = [2]float64(p[:2])
					v.uvOK = true
				}
			}
			for _, x := range p[:n] {
				if x < 0 || x > 1 {
					a.Outside++
					break
				}
			}
		case "BLENDWEIGHT", "BLENDWEIGHTS":
			sum, influences := 0.0, 0
			for _, x := range p[:len(values)] {
				sum += x
				v.weight = max(v.weight, x)
				if x > 0 {
					influences++
				}
				if x < 0 || x > 1 {
					bad = true
				}
			}
			a.Influences[influences]++
			if math.Abs(sum-1) > 0.01 {
				a.BadSum++
				bad = true
			}
		case "BLENDINDICES":
			if a.Bones == nil {
				a.Bones = make(map[string]int)
			}
			for _, x := range p[:len(values)] {
				key := fmt.Sprint(x)
				if len(a.Bones) >= 64 && a.Bones[key] == 0 {
					key = "other"
				}
				a.Bones[key]++
			}
		}
	}
	if bad {
		v.bad = true
		if len(a.Examples) < limit {
			a.Examples = append(a.Examples, id)
		}
	}
}
