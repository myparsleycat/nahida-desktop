package frameanalysis

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
)

type ConstantSource struct {
	API      string      `json:"api,omitempty"`
	Slot     string      `json:"slot"`
	Shader   string      `json:"shader,omitempty"`
	Native   *BufferView `json:"native,omitempty"`
	Resource string      `json:"resource,omitempty"`
	Scope    string      `json:"scope,omitempty" jsonschema:"bound is a captured CBV or UBO range; logged_window is the DX11 binding in the log; dump is file-relative only"`
	Offset   int64       `json:"dump_offset"`
	Bytes    int64       `json:"window_bytes"`
	Missing  string      `json:"missing,omitempty"`
}

type ConstantBuffer struct {
	Source      ConstantSource
	Data        []byte
	Declaration *ShaderResource
}

func (b Binding) ConstantSource(api string, f File) ConstantSource {
	s := ConstantSource{API: api, Slot: b.Slot, Resource: f.ID, Scope: "bound", Bytes: f.Bytes, Native: b.Native}
	if b.Native != nil {
		s.Offset, s.Bytes = b.Native.Offset, b.Native.Bytes
	} else if api == "D3D11" {
		s.Scope = "dump"
		if b.Constants != nil {
			s.Scope = "logged_window"
			s.Offset = int64(b.Constants.First) * 16
			s.Bytes = int64(b.Constants.Count) * 16
		}
	}
	if s.Offset+s.Bytes > f.Bytes {
		s.Missing = "INCOMPLETE_WINDOW"
	}
	return s
}

type ConstantOptions struct {
	Interpretation    string  `json:"interpretation,omitempty" jsonschema:"raw, float32, float4, int32, uint32, matrix4x4 or auto (raw when type is unknown)"`
	AbsoluteTolerance float64 `json:"absolute_tolerance,omitempty" jsonschema:"Floating point comparisons only. Defaults to zero."`
	RelativeTolerance float64 `json:"relative_tolerance,omitempty"`
	First             uint32  `json:"first,omitempty" jsonschema:"First 16-byte register relative to each window"`
	Count             uint32  `json:"count,omitempty" jsonschema:"Maximum registers per slot, default and maximum 4096"`
	DetectMatrices    bool    `json:"detect_matrices,omitempty" jsonschema:"Look for transform and projection patterns in float data"`
	ChangedOnly       bool    `json:"changed_only,omitempty" jsonschema:"Omit slots with no change and no issues"`
	Offset            int     `json:"offset,omitempty" jsonschema:"Skip this many changed components across all slots"`
	Limit             int     `json:"limit,omitempty" jsonschema:"Changed component page size, default 64 and maximum 200"`
}

type ConstantSamples struct {
	Before, After              ConstantBuffer
	Baseline, Repeat, Restored *ConstantBuffer
}

type Word struct {
	Bits    string   `json:"bits"`
	Value   *float64 `json:"value,omitempty"`
	Special string   `json:"special,omitempty"`
}

type ComponentChange struct {
	Interpretation string   `json:"interpretation,omitempty"`
	Slot           string   `json:"slot"`
	Register       uint32   `json:"register"`
	Component      string   `json:"component"`
	ByteOffset     uint64   `json:"byte_offset"`
	Before         Word     `json:"before"`
	After          Word     `json:"after"`
	Delta          *float64 `json:"delta,omitempty"`
	Classification string   `json:"classification,omitempty"`
	Restored       *bool    `json:"restored,omitempty"`
}

type MatrixCandidate struct {
	First       uint32 `json:"first"`
	Kind        string `json:"kind"`
	Orientation string `json:"orientation"`
}

type ConstantSummary struct {
	Before            ConstantSource    `json:"before"`
	After             ConstantSource    `json:"after"`
	ComparedBytes     int               `json:"compared_bytes"`
	ChangedBytes      int               `json:"changed_bytes"`
	ChangedComponents int               `json:"changed_components"`
	ChangedRegisters  int               `json:"changed_registers"`
	Ranges            []ConstantRange   `json:"ranges,omitempty"`
	Matrices          []MatrixCandidate `json:"matrix_candidates,omitempty"`
	DeclaredMatrices  []ShaderMatrix    `json:"declared_matrices,omitempty"`
	Issues            []string          `json:"issues,omitempty"`
}

type ConstantDiff struct {
	Interpretation string            `json:"interpretation"`
	First          uint32            `json:"first"`
	Buffers        []ConstantSummary `json:"buffers"`
	Changes        []ComponentChange `json:"changes"`
	Total          int               `json:"total"`
	Next           *int              `json:"next_offset,omitempty"`
}

func DecodeWord(word uint32, kind string) Word {
	result := Word{Bits: fmt.Sprintf("%08x", word)}
	switch kind {
	case "raw":
	case "uint32":
		result.Value = new(float64(word))
	case "int32":
		result.Value = new(float64(int32(word)))
	default:
		n := float64(math.Float32frombits(word))
		if math.IsNaN(n) || math.IsInf(n, 0) {
			result.Special = fmt.Sprint(n)
		} else {
			result.Value = &n
		}
	}
	return result
}

func (o ConstantOptions) equal(a, b uint32) bool {
	if a == b {
		return true
	}
	switch o.Interpretation {
	case "float32", "float4", "matrix4x4":
		x, y := float64(math.Float32frombits(a)), float64(math.Float32frombits(b))
		if math.IsInf(x, 0) || math.IsInf(y, 0) {
			return false
		}
		return math.Abs(x-y) <= max(o.AbsoluteTolerance, o.RelativeTolerance*max(math.Abs(x), math.Abs(y)))
	}
	return false
}

func (o ConstantOptions) classify(c *ComponentChange, s ConstantSamples, start int, a, b uint32, comparable bool) {
	if s.Baseline == nil && s.Repeat == nil && s.Restored == nil {
		return
	}
	c.Classification = "inconclusive"
	if !comparable {
		return
	}
	if s.Restored != nil {
		c.Restored = new(o.equal(a, binary.LittleEndian.Uint32(s.Restored.Data[start:])))
	}
	if s.Baseline != nil && !o.equal(a, binary.LittleEndian.Uint32(s.Baseline.Data[start:])) ||
		s.Repeat != nil && !o.equal(b, binary.LittleEndian.Uint32(s.Repeat.Data[start:])) {
		c.Classification = "background_variation"
	} else if s.Baseline != nil && s.Repeat != nil && (c.Restored == nil || *c.Restored) {
		c.Classification = "state_correlated"
	}
}

func (out *ConstantDiff) Compare(ctx context.Context, s ConstantSamples, o ConstantOptions) error {
	a, b := s.Before, s.After
	summary := ConstantSummary{Before: a.Source, After: b.Source}
	if a.Source.Missing != "" || b.Source.Missing != "" {
		summary.Issues = []string{"MISSING_SAMPLE"}
		out.Buffers = append(out.Buffers, summary)
		return nil
	}
	if a.Source.Bytes != b.Source.Bytes {
		summary.Issues = append(summary.Issues, "SIZE_CHANGED")
	}
	if a.Source.Shader == "" || b.Source.Shader == "" {
		summary.Issues = append(summary.Issues, "SHADER_UNKNOWN")
	} else if a.Source.Shader != b.Source.Shader {
		summary.Issues = append(summary.Issues, "SHADER_CHANGED")
	}
	if a.Source.API == "Vulkan" && b.Source.API == "Vulkan" && a.Source.Slot == b.Source.Slot &&
		(a.Source.Native == nil) != (b.Source.Native == nil) {
		summary.Issues = append(summary.Issues, "INCOMPLETE_BINDING_METADATA")
	} else if !a.Source.sameBinding(b.Source) {
		summary.Issues = append(summary.Issues, "BINDING_CHANGED")
	}
	if a.Source.Scope == "dump" || b.Source.Scope == "dump" {
		summary.Issues = append(summary.Issues, "UNVERIFIED_WINDOW")
	}
	n := min(len(a.Data), len(b.Data))
	for _, sample := range []*ConstantBuffer{s.Baseline, s.Repeat, s.Restored} {
		if sample == nil {
			continue
		}
		v := sample.Source
		if v.Missing != "" || len(sample.Data) < n || v.Shader != a.Source.Shader ||
			!a.Source.sameBinding(v) || v.Bytes != a.Source.Bytes || v.Scope == "dump" {
			summary.Issues = append(summary.Issues, "INCOMPATIBLE_SAMPLE")
			break
		}
	}
	comparable := len(summary.Issues) == 0
	var types map[uint64]string
	if comparable && a.Declaration != nil && b.Declaration != nil && a.Declaration.Space == b.Declaration.Space &&
		a.Declaration.Slot == b.Declaration.Slot {
		r := a.Declaration
		summary.DeclaredMatrices = r.Matrices[:min(len(r.Matrices), 32)]
		if o.Interpretation == "auto" {
			types = make(map[uint64]string)
			for _, field := range r.Members {
				if field.Bits != 32 || field.Components > 4 || field.Scalar > 3 || len(field.Arrays) > 0 {
					continue
				}
				for i := range field.Components {
					types[uint64(field.Offset)+uint64(i)*4] = [...]string{"raw", "float32", "int32", "uint32"}[field.Scalar]
				}
			}
			for _, matrix := range r.Matrices {
				if matrix.Bits != 32 || len(matrix.Arrays) > 0 || matrix.Rows > 4 || matrix.Columns > 4 {
					continue
				}
				rows, cols := matrix.Rows, matrix.Columns
				if !matrix.RowMajor {
					rows, cols = cols, rows
				}
				for row := range rows {
					for col := range cols {
						types[uint64(matrix.Offset)+uint64(row)*uint64(matrix.Stride)+uint64(col)*4] = "float32"
					}
				}
			}
		}
	}
	if n%4 != 0 {
		summary.Issues = append(summary.Issues, "INCOMPLETE_WORD")
	}
	if int64(o.First+o.Count)*16 < max(a.Source.Bytes, b.Source.Bytes) {
		summary.Issues = append(summary.Issues, "MORE_REGISTERS")
	}
	summary.ComparedBytes = n / 4 * 4
	last := -2
	truncated := false
	for i := 0; i < summary.ComparedBytes; i += 4 {
		if i%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		x, y := binary.LittleEndian.Uint32(a.Data[i:]), binary.LittleEndian.Uint32(b.Data[i:])
		if o.equal(x, y) {
			continue
		}
		for diff := x ^ y; diff != 0; diff >>= 8 {
			if byte(diff) != 0 {
				summary.ChangedBytes++
			}
		}
		reg := i / 16
		if reg != last {
			summary.ChangedRegisters++
			if reg == last+1 && !truncated {
				summary.Ranges[len(summary.Ranges)-1].Count++
			} else if len(summary.Ranges) < 32 {
				summary.Ranges = append(summary.Ranges, ConstantRange{First: o.First + uint32(reg), Count: 1})
			} else if !truncated {
				summary.Issues = append(summary.Issues, "RANGES_TRUNCATED")
				truncated = true
			}
			last = reg
		}
		summary.ChangedComponents++
		out.Total++
		if out.Total <= o.Offset || out.Next != nil {
			continue
		}
		if len(out.Changes) >= o.Limit {
			out.Next = new(out.Total - 1)
			continue
		}
		kind := o.Interpretation
		if kind == "auto" {
			kind = types[uint64(o.First)*16+uint64(i)]
			if kind == "" {
				kind = "raw"
			}
		}
		c := ComponentChange{
			Interpretation: kind,
			Slot:           a.Source.Slot,
			Register:       o.First + uint32(reg),
			Component:      string("xyzw"[i/4%4]),
			ByteOffset:     uint64(o.First)*16 + uint64(i),
			Before:         DecodeWord(x, kind),
			After:          DecodeWord(y, kind),
		}
		if c.Before.Value != nil && c.After.Value != nil {
			c.Delta = new(*c.After.Value - *c.Before.Value)
		}
		o.classify(&c, s, i, x, y, comparable)
		out.Changes = append(out.Changes, c)
	}
	if summary.ChangedComponents > 0 && (o.DetectMatrices || o.Interpretation == "matrix4x4") {
		summary.Matrices = matrixCandidates(a.Data[:n], b.Data[:n], o)
	}
	if !o.ChangedOnly || len(summary.Issues) != 0 || summary.ChangedComponents > 0 {
		out.Buffers = append(out.Buffers, summary)
	}
	return nil
}

func matrixCandidates(a, b []byte, o ConstantOptions) []MatrixCandidate {
	var candidates []MatrixCandidate
	for start := 0; start+64 <= len(a) && len(candidates) < 8; start += 16 {
		changed := false
		for i := start; i < start+64; i += 4 {
			if !o.equal(binary.LittleEndian.Uint32(a[i:]), binary.LittleEndian.Uint32(b[i:])) {
				changed = true
				break
			}
		}
		if !changed {
			continue
		}
		left, right := matrixShape(a[start:]), matrixShape(b[start:])
		if left.Kind == "" || right.Kind == "" || (left.Kind == "projection") != (right.Kind == "projection") {
			continue
		}
		if left.Kind == "scaled_affine" {
			right.Kind = left.Kind
		}
		if right.Orientation == "ambiguous" {
			right.Orientation = left.Orientation
		}
		if left.Orientation != "ambiguous" && left.Orientation != right.Orientation {
			continue
		}
		right.First = o.First + uint32(start/16)
		candidates = append(candidates, right)
		start += 48
	}
	return candidates
}

func matrixShape(data []byte) MatrixCandidate {
	var v [16]float64
	for i := range v {
		v[i] = float64(math.Float32frombits(binary.LittleEndian.Uint32(data[i*4:])))
		if math.IsInf(v[i], 0) || math.IsNaN(v[i]) {
			return MatrixCandidate{}
		}
	}
	const eps = 1e-4
	if math.Abs(v[15]) < eps && math.Abs(v[0]) > eps && math.Abs(v[5]) > eps &&
		(math.Abs(math.Abs(v[11])-1) < eps && math.Abs(v[14]) > eps || math.Abs(math.Abs(v[14])-1) < eps && math.Abs(v[11]) > eps) {
		for _, i := range []int{1, 2, 3, 4, 6, 7, 8, 9, 12, 13} {
			if math.Abs(v[i]) > eps {
				return MatrixCandidate{}
			}
		}
		return MatrixCandidate{Kind: "projection", Orientation: "ambiguous"}
	}
	if math.Abs(v[15]-1) > eps {
		return MatrixCandidate{}
	}
	row := math.Abs(v[3])+math.Abs(v[7])+math.Abs(v[11]) < eps
	column := math.Abs(v[12])+math.Abs(v[13])+math.Abs(v[14]) < eps
	if !row && !column {
		return MatrixCandidate{}
	}
	candidate := MatrixCandidate{Kind: "affine", Orientation: "ambiguous"}
	if row != column {
		if row {
			candidate.Orientation = "translation_last_row"
		} else {
			candidate.Orientation = "translation_last_column"
		}
	}
	for i := range 3 {
		for j := i; j < 3; j++ {
			dot := v[4*i]*v[4*j] + v[4*i+1]*v[4*j+1] + v[4*i+2]*v[4*j+2]
			if i == j && dot < eps*eps {
				return MatrixCandidate{}
			}
			if i == j && math.Abs(dot-1) > eps || i != j && math.Abs(dot) > eps {
				candidate.Kind = "scaled_affine"
			}
		}
	}
	return candidate
}
