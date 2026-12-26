package frameanalysis

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/meshfmt"
)

type BufferOptions struct {
	Draw           string             `json:"draw,omitempty"`
	Resource       string             `json:"resource,omitempty" jsonschema:"A .buf ID instead of a draw and slot"`
	Slot           string             `json:"slot,omitempty" jsonschema:"vb0, ib, vs-cb0 or another captured buffer. Omit for all mesh streams."`
	Mode           string             `json:"mode,omitempty" jsonschema:"mesh, structured, constant, or raw. Defaults to mesh for VB and IB."`
	Scope          string             `json:"scope,omitempty" jsonschema:"draw (mesh default) or buffer. Constant mode uses the bound range when known."`
	First          uint32             `json:"first,omitempty" jsonschema:"Skip indices, vertices or records within scope. Set byte_offset to 0 for dump-relative constant records."`
	Count          uint32             `json:"count,omitempty" jsonschema:"Maximum records. Mesh defaults to full scope. Other modes default to 16."`
	Stride         int                `json:"stride,omitempty" jsonschema:"Explicit byte stride of selected slot"`
	ByteOffset     *uint32            `json:"byte_offset,omitempty" jsonschema:"Explicit byte offset in the selected dump"`
	Elements       []meshfmt.Element  `json:"elements,omitempty" jsonschema:"Explicit format elements replacing the selected VB layout"`
	IndexFormat    string             `json:"index_format,omitempty" jsonschema:"R16_UINT or R32_UINT"`
	Topology       string             `json:"topology,omitempty" jsonschema:"trianglelist or trianglestrip"`
	Restart        *uint32            `json:"restart,omitempty" jsonschema:"Known strip restart index, before base vertex"`
	Overrides      []SemanticOverride `json:"semantic_overrides,omitempty" jsonschema:"Explicit Vulkan ATTRIBUTE location mappings"`
	Interpretation string             `json:"interpretation,omitempty" jsonschema:"raw, float32, uint32 or int32 for 4-byte words"`
	Preview        string             `json:"preview,omitempty" jsonschema:"uv, front, side, top, normals, bone_weights or anomalies"`
	MaxEdge        int                `json:"max_edge,omitempty" jsonschema:"PNG size, 64 to 2048"`
	MaxExamples    int                `json:"max_examples,omitempty"`
}
type SemanticOverride struct {
	Slot     int    `json:"slot"`
	Location int    `json:"location"`
	Semantic string `json:"semantic"`
	Index    int    `json:"index,omitempty"`
}
type BufferStream struct {
	Resource    string      `json:"resource"`
	Slot        string      `json:"slot"`
	Layout      string      `json:"layout"`
	Offset      int         `json:"dump_offset"`
	Stride      int         `json:"stride"`
	Available   int64       `json:"available_records"`
	Read        int         `json:"read"`
	OutOfBounds int         `json:"out_of_bounds,omitempty"`
	Instance    bool        `json:"instance,omitempty"`
	Step        int         `json:"step,omitempty"`
	Attributes  []Attribute `json:"attributes,omitempty"`
}
type BufferReport struct {
	API            string         `json:"api"`
	Draw           string         `json:"draw"`
	Scope          string         `json:"scope"`
	Mode           string         `json:"mode"`
	Streams        []BufferStream `json:"streams"`
	Topology       string         `json:"topology,omitempty"`
	IndexFormat    string         `json:"index_format,omitempty"`
	BaseVertex     int32          `json:"base_vertex,omitempty"`
	UniqueVertices int            `json:"unique_vertices,omitempty"`
	Triangles      int            `json:"triangles,omitempty"`
	Degenerate     int            `json:"degenerate,omitempty"`
	NonOrthogonal  int            `json:"non_orthogonal_tangents,omitempty"`
	InvalidIndices int            `json:"invalid_indices,omitempty"`
	Restarts       int            `json:"restarts,omitempty"`
	Records        [][]Word       `json:"records,omitempty"`
	Issues         []string       `json:"issues,omitempty"`
}
type ReadBuffer func(File, func(io.ReaderAt) error) error

func (o *BufferOptions) normalize(index *Index) error {
	if o.Resource != "" {
		if _, ok := index.File(
			o.Resource,
		); !ok || !strings.HasSuffix(o.Resource, ".buf") || o.Draw != "" ||
			o.Slot != "" {
			return errors.New("INVALID_ARGUMENT: expected a .buf resource or draw and slot")
		}
		o.Draw, o.Slot, _ = strings.Cut(strings.TrimSuffix(o.Resource, ".buf"), ":")
	}
	if o.Stride < 0 || o.Stride > 65536 || len(o.Elements) > 64 || len(o.Overrides) > 64 || o.MaxExamples < 0 ||
		o.MaxExamples > 32 ||
		o.Count > 1<<20 {
		return errors.New("INVALID_ARGUMENT: buffer request exceeds limits")
	}
	if o.MaxExamples == 0 {
		o.MaxExamples = 5
	}
	if o.MaxEdge == 0 {
		o.MaxEdge = 768
	}
	if o.MaxEdge < 64 || o.MaxEdge > 2048 ||
		!slices.Contains(
			[]string{"", "uv", "front", "side", "top", "normals", "bone_weights", "anomalies"},
			o.Preview,
		) {
		return errors.New("INVALID_ARGUMENT: invalid preview or max_edge")
	}
	if o.Mode == "" {
		switch {
		case o.Slot == "" || o.Slot == "ib" || strings.HasPrefix(o.Slot, "vb"):
			o.Mode = "mesh"
		case strings.Contains(o.Slot, "-cb"):
			o.Mode = "constant"
		default:
			o.Mode = "raw"
		}
	}
	if o.Mode == "mesh" {
		if o.Scope == "buffer" && o.Slot == "" {
			return errors.New("INVALID_ARGUMENT: select one slot for whole-buffer statistics")
		}
		if o.Restart != nil && o.Slot != "ib" && o.Scope == "buffer" {
			return errors.New("INVALID_ARGUMENT: restart requires an index buffer")
		}
		if o.Scope == "" {
			o.Scope = "draw"
		}
		if o.Scope != "draw" && o.Scope != "buffer" ||
			o.Slot != "" && o.Slot != "ib" && !strings.HasPrefix(o.Slot, "vb") ||
			o.Slot == "" && (o.Stride != 0 || len(o.Elements) > 0 || o.ByteOffset != nil) {
			return errors.New("INVALID_ARGUMENT: select a mesh slot for an explicit layout")
		}
	} else {
		if !slices.Contains([]string{"structured", "raw", "constant"}, o.Mode) || o.Slot == "" || o.Preview != "" ||
			o.Scope != "" && o.Scope != "buffer" {
			return errors.New("INVALID_ARGUMENT: select one buffer slot for record mode")
		}
		o.Scope = "buffer"
		if o.Interpretation == "" {
			o.Interpretation = "raw"
			if o.Mode == "constant" {
				o.Interpretation = "float32"
			}
		}
		if !slices.Contains([]string{"float32", "int32", "uint32", "raw"}, o.Interpretation) {
			return errors.New("INVALID_ARGUMENT: unsupported word type")
		}
	}
	return nil
}

func (o BufferOptions) layout(api string, b Binding, read ReadBuffer) (meshfmt.Layout, BufferStream, File, error) {
	f, ok := b.File("buf")
	s := BufferStream{Slot: b.Slot, Resource: f.ID, Layout: "dump"}
	var l meshfmt.Layout
	if !ok {
		return l, s, f, errors.New("BUFFER_NOT_DUMPED: capture buf and txt for " + b.Slot)
	}
	if o.Mode == "constant" && o.ByteOffset == nil {
		source := b.ConstantSource(api, f)
		if source.Missing != "" {
			return l, s, f, errors.New(source.Missing)
		}
		s.Layout = source.Scope
		if source.Native != nil {
			s.Layout = "bindings"
		}
		s.Stride, s.Offset, s.Available = 16, int(source.Offset), source.Bytes/16
		return l, s, f, nil
	}
	if v := b.Native; v != nil && o.Mode != "raw" {
		l = meshfmt.Layout{
			ByteOffset:  int(v.Offset),
			Stride:      v.Stride,
			IndexFormat: v.Format,
			Topology:    v.Topology,
			Elements:    v.elements,
		}
		s.Layout = "bindings"
	} else if txt, ok := b.File("txt"); ok && o.Mode != "raw" && o.Mode != "constant" {
		err := read(txt, func(r io.ReaderAt) error {
			header, err := BufferHeader(io.NewSectionReader(r, 0, txt.Bytes))
			if err != nil {
				return err
			}
			l, err = meshfmt.Parse(header, l, meshfmt.AppendAligned)
			return err
		})
		if err != nil {
			return l, s, f, err
		}
		s.Layout = "txt"
	}
	if api != "D3D11" && s.Layout != "bindings" {
		l.ByteOffset = 0
	}
	if o.Slot == b.Slot {
		if o.Stride != 0 {
			l.Stride = o.Stride
			s.Layout = "explicit"
		}
		if o.ByteOffset != nil {
			l.ByteOffset = int(*o.ByteOffset)
			s.Layout = "explicit"
		}
		if len(o.Elements) > 0 {
			l.Elements = o.Elements
			s.Layout = "explicit"
		}
	}
	if b.Slot == "ib" && o.Mode == "mesh" {
		if o.IndexFormat != "" {
			l.IndexFormat = o.IndexFormat
			s.Layout = "explicit"
		}
		l.IndexFormat = strings.TrimPrefix(strings.ToUpper(l.IndexFormat), "DXGI_FORMAT_")
		switch l.IndexFormat {
		case "R16_UINT":
			l.Stride = 2
		case "R32_UINT":
			l.Stride = 4
		default:
			return l, s, f, errors.New("MISSING_FORMAT: specify index_format or capture ib with buf and txt")
		}
	}
	if o.Mode == "constant" {
		l.Stride = 16
	}
	if o.Mode == "raw" && l.Stride == 0 {
		l.Stride = 4
	}
	if l.Stride <= 0 || l.Stride > 65536 || l.ByteOffset < 0 || int64(l.ByteOffset) > f.Bytes {
		return l, s, f, errors.New("INVALID_LAYOUT: missing stride or invalid dump offset for " + b.Slot)
	}
	s.Stride, s.Offset = l.Stride, l.ByteOffset
	s.Available = (f.Bytes - int64(s.Offset)) / int64(s.Stride)
	if v := b.Native; v != nil && o.Mode != "raw" && (o.Slot != b.Slot || o.ByteOffset == nil) {
		s.Available = min(s.Available, v.Bytes/int64(s.Stride))
	}
	return l, s, f, nil
}

func (o BufferOptions) records(b Binding, read ReadBuffer, out *BufferReport) error {
	_, s, f, err := o.layout(out.API, b, read)
	if err != nil {
		return err
	}
	n := o.Count
	if n == 0 {
		n = 16
	}
	if s.Stride%4 != 0 || uint64(n)*uint64(s.Stride) > 4096 {
		return errors.New("INVALID_ARGUMENT: records must use whole 4-byte words, maximum 4096 bytes")
	}
	n = uint32(min(int64(n), max(0, s.Available-int64(o.First))))
	if n == 0 {
		return errors.New("OUTSIDE_BUFFER")
	}
	s.Read = int(n)
	out.Streams = append(out.Streams, s)
	return read(f, func(r io.ReaderAt) error {
		data := make([]byte, s.Read*s.Stride)
		if _, err := r.ReadAt(data, int64(s.Offset)+int64(o.First)*int64(s.Stride)); err != nil {
			return err
		}
		for row := range slices.Chunk(data, s.Stride) {
			var values []Word
			for i := 0; i < len(row); i += 4 {
				values = append(values, DecodeWord(binary.LittleEndian.Uint32(row[i:]), o.Interpretation))
			}
			out.Records = append(out.Records, values)
		}
		return nil
	})
}

func (index *Index) InspectBuffer(ctx context.Context, o BufferOptions, read ReadBuffer) (BufferReport, []byte, error) {
	var out BufferReport
	if err := o.normalize(index); err != nil {
		return out, nil, err
	}
	d, ok := index.Draw(o.Draw)
	if !ok {
		return out, nil, errors.New("UNKNOWN_DRAW")
	}
	out = BufferReport{API: index.API, Draw: d.ID, Mode: o.Mode, Scope: o.Scope, Topology: o.Topology}
	out.Issues = slices.Clone(index.BindingIssues)
	if o.Mode != "mesh" {
		b, ok := d.Binding(o.Slot)
		if !ok {
			return out, nil, errors.New("UNKNOWN_SLOT")
		}
		err := o.records(b, read, &out)
		return out, nil, err
	}
	var m meshSample
	if o.Slot == "ib" || o.Scope == "draw" && d.IndexCount != nil {
		b, ok := d.Binding("ib")
		if !ok {
			return out, nil, errors.New("MISSING_IB: capture ib or inspect buffer scope")
		}
		l, s, f, err := o.layout(index.API, b, read)
		if err != nil {
			return out, nil, err
		}
		if out.Topology == "" {
			out.Topology = l.Topology
		}
		out.IndexFormat = l.IndexFormat
		if err = m.indices(d, &s, f, o, read, &out); err != nil {
			return out, nil, err
		}
		out.Streams = append(out.Streams, s)
	}
	for _, b := range d.Bindings {
		if !strings.HasPrefix(b.Slot, "vb") || o.Slot != "" && o.Slot != b.Slot {
			continue
		}
		if _, ok := b.File("buf"); !ok && o.Slot == "" {
			out.Issues = append(out.Issues, "NOT_DUMPED:"+b.Slot)
			continue
		}
		slot, err := strconv.Atoi(b.Slot[2:])
		if err != nil {
			return out, nil, err
		}
		l, s, f, err := o.layout(index.API, b, read)
		if err != nil {
			return out, nil, err
		}
		if out.Topology == "" {
			out.Topology = l.Topology
		}
		if err = m.vertices(ctx, d, slot, l, &s, f, o, read, &out); err != nil {
			return out, nil, fmt.Errorf("%s: %w", b.Slot, err)
		}
		out.Streams = append(out.Streams, s)
	}
	if len(out.Streams) == 0 || o.Slot != "" && out.Streams[len(out.Streams)-1].Slot != o.Slot {
		return out, nil, errors.New("BUFFER_NOT_DUMPED")
	}
	png, err := m.finish(ctx, o, &out)
	return out, png, err
}
