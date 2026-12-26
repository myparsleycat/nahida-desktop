package frameanalysis

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestDeclaredConstantTypes(t *testing.T) {
	source := ConstantSource{API: "Vulkan", Slot: "vs-cb2", Scope: "bound", Shader: "ffffffffffffffff", Bytes: 16}
	r := ShaderResource{Space: 3, Slot: 9, Members: []ShaderUniform{{Offset: 0, Scalar: 1, Bits: 32, Components: 1}}}
	a := ConstantBuffer{Source: source, Data: make([]byte, 16), Declaration: &r}
	b := a
	b.Data = []byte{0, 0, 128, 63, 0, 0, 128, 63, 0, 0, 0, 0, 0, 0, 0, 0}
	var out ConstantDiff
	if err := out.Compare(
		t.Context(),
		ConstantSamples{Before: a, After: b},
		ConstantOptions{Interpretation: "auto", Count: 1, Limit: 4},
	); err != nil {
		t.Fatal(err)
	}
	if len(out.Changes) != 2 || out.Changes[0].After.Value == nil || *out.Changes[0].After.Value != 1 ||
		out.Changes[1].After.Value != nil {
		t.Fatalf("declaration coverage: %+v", out)
	}
}

func TestNativeBufferLayout(t *testing.T) {
	idx, err := Parse(t.Context(), strings.NewReader("Vulkan: commands in recording order\n000001 Draw(3, 0)\n"))
	if err != nil {
		t.Fatal(err)
	}
	idx.Attach("000001-vb0.buf", 24)
	const rows = `{"version":1,"layout":1,"elements":[{"semantic":"ATTRIBUTE","index":2,"slot":0,"format":"R16G16_FLOAT","class":"per-vertex","step":0,"offset":0}]}
{"version":1,"draw":1,"frame":0,"slot":"vb0","kind":"vb","stride":4,"dump_offset":0,"source_offset":64,"layout":1,"bytes":12,"topology":"trianglelist"}
{"version":1,"draw":1,"frame":0,"slot":"vs-cb2","kind":"cb","dump_offset":0,"source_offset":128,"bytes":64,"stride":16,"space":3,"binding":9,"dynamic_offset":64}`
	if err = idx.LoadBindings(t.Context(), strings.NewReader(rows)); err != nil {
		t.Fatal(err)
	}
	if err = idx.Finalize(); err != nil {
		t.Fatal(err)
	}
	o := BufferOptions{Draw: "000001", Overrides: []SemanticOverride{{Location: 2, Semantic: "TEXCOORD"}}}
	read := func(f File, fn func(io.ReaderAt) error) error { return fn(bytes.NewReader(make([]byte, f.Bytes))) }
	report, _, err := idx.InspectBuffer(t.Context(), o, read)
	if err != nil || len(report.Streams) != 1 || report.Streams[0].Read != 3 ||
		report.Streams[0].Attributes[0].SemanticName != "TEXCOORD" {
		t.Fatalf("native layout: %+v %v", report, err)
	}
	o.Scope, o.Slot, o.Stride = "buffer", "vb0", 4
	report, _, err = idx.InspectBuffer(t.Context(), o, read)
	if err != nil || len(report.Streams) != 1 || report.Streams[0].Read != 3 {
		t.Fatalf("explicit stride exceeded the native view: %+v %v", report.Streams, err)
	}
	b, ok := idx.Draws[0].Binding("vs-cb2")
	if !ok || b.Native == nil || *b.Native.DynamicOffset != 64 || *b.Native.Space != 3 || *b.Native.Binding != 9 {
		t.Fatalf("lost native descriptor: %+v", b)
	}
}
