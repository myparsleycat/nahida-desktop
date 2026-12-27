package frameanalysis

import (
	"encoding/binary"
	"math"
	"testing"
)

func TestConstantSamples(t *testing.T) {
	source := ConstantSource{API: "Vulkan", Slot: "vs-cb0", Shader: "0123456789abcdef", Scope: "bound", Bytes: 64}
	sample := func(x, y float32) ConstantBuffer {
		data := make([]byte, 64)
		for _, i := range []int{0, 5, 10, 15} {
			binary.LittleEndian.PutUint32(data[4*i:], math.Float32bits(1))
		}
		binary.LittleEndian.PutUint32(data[48:], math.Float32bits(x))
		binary.LittleEndian.PutUint32(data[52:], math.Float32bits(y))
		return ConstantBuffer{Source: source, Data: data}
	}
	a, b, a2 := sample(0, 0), sample(2, 1), sample(0, 0.5)
	s := ConstantSamples{Before: a, After: b, Baseline: &a2, Repeat: &b, Restored: &a}
	o := ConstantOptions{Interpretation: "matrix4x4", Count: 4, Limit: 1}
	compare := func() ConstantDiff {
		var out ConstantDiff
		if err := out.Compare(t.Context(), s, o); err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := compare()
	if first.Total != 2 || len(first.Changes) != 1 || first.Changes[0].Classification != "state_correlated" ||
		first.Next == nil || *first.Next != 1 || len(first.Buffers[0].Matrices) != 1 || first.Buffers[0].Matrices[0].Orientation != "translation_last_row" {
		t.Fatalf("first page: %+v", first)
	}
	o.Offset = *first.Next
	if next := compare(); next.Changes[0].Classification != "background_variation" || next.Next != nil {
		t.Fatalf("second page: %+v", next)
	}
	o.Offset = 0
	a2.Source.Shader = "fedcba9876543210"
	if out := compare(); out.Changes[0].Classification != "inconclusive" || len(out.Buffers[0].Issues) == 0 {
		t.Fatalf("different shader in baseline: %+v", out)
	}
}

func TestConstantPrecision(t *testing.T) {
	a, b := make([]byte, 16), make([]byte, 16)
	binary.LittleEndian.PutUint32(b, 1<<31)
	binary.LittleEndian.PutUint32(b[4:], math.Float32bits(1e-6))
	binary.LittleEndian.PutUint32(b[8:], 0x7fc00000)
	binary.LittleEndian.PutUint32(b[12:], 0x7f800000)
	s := ConstantSamples{Before: ConstantBuffer{Data: a}, After: ConstantBuffer{Data: b}}
	var floats, raw ConstantDiff
	if err := floats.Compare(
		t.Context(),
		s,
		ConstantOptions{Interpretation: "float4", AbsoluteTolerance: 1e-5, Limit: 4},
	); err != nil {
		t.Fatal(err)
	}
	if err := raw.Compare(t.Context(), s, ConstantOptions{Interpretation: "raw", Limit: 4}); err != nil {
		t.Fatal(err)
	}
	if floats.Total != 2 || floats.Changes[0].After.Special != "NaN" || floats.Changes[1].After.Special != "+Inf" ||
		raw.Total != 4 || raw.Changes[0].After.Bits != "80000000" {
		t.Fatalf("float: %+v raw: %+v", floats, raw)
	}
}
