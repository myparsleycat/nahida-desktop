package frameanalysis

import (
	"strings"
	"testing"
)

func TestPassRange(t *testing.T) {
	idx, err := Parse(t.Context(), strings.NewReader(`1.000001 OMSetRenderTargets(NumViews:1)
       0: view=0xA resource=0x1 hash=aaaaaaaa
1.000001 Draw()
1.000001 3DMigoto [TextureOverrideBody] Draw(3, 0)
1.000002 PSSetShader(pPixelShader:0x123) hash=abcd123400001234
1.000002 Draw()
1.000003 OMSetRenderTargets(NumViews:1)
       0: view=0xB resource=0x2 hash=aaaaaaaa
1.000003 Draw()
2.000001 Draw()
`))
	if err != nil {
		t.Fatal(err)
	}
	if err = idx.Finalize(); err != nil {
		t.Fatal(err)
	}
	rows, err := idx.Passes(t.Context(), 0)
	if err != nil || len(rows) != 3 || rows[0].Mod != 1 || rows[0].Last != 2 || len(rows[0].Shaders) != 1 {
		t.Fatalf("%+v %v", rows, err)
	}
	hits, err := idx.Search(t.Context(), Query{Frame: 1, FirstDraw: rows[0].First, LastDraw: rows[0].Last})
	if err != nil || len(hits) != 3 || hits[1].Origin != "mod" {
		t.Fatalf("%+v %v", hits, err)
	}
}

func TestPassDependencies(t *testing.T) {
	idx, err := Parse(t.Context(), strings.NewReader(`D3D12: commands in recording order
000001 Dispatch() list=0x10
       cs=1234567812345678
       skinning vertex_count=10 vertex_stride=16
000002 Dispatch() list=0x10
       cs=1234567812345678
       skinning vertex_count=5 vertex_stride=16
000003 DrawIndexed() list=0x10
       vs=0123456789abcdef
000004 DrawIndexed() list=0x10
000005 DrawInstanced(VertexCountPerInstance:3) list=0x10
000006 DrawIndexed() list=0x20
`))
	if err != nil {
		t.Fatal(err)
	}
	const data = `{"version":1}
{"id":1,"path":"a.ini"}
{"id":2,"path":"B.ini"}
{"id":3,"path":"other.ini"}
{"id":1,"slot":"skin","resource":7,"bytes":160}
{"id":2,"slot":"skin","resource":7,"offset":80,"bytes":80}
{"id":3,"slot":"vb0","resource":7,"offset":80,"bytes":80}
{"id":4,"slot":"oD","resource":5,"width":2048,"height":2048}
{"id":5,"slot":"ps-t0","resource":5}
{"id":6,"slot":"o0","resource":9}
{"id":7,"slot":"vb1","resource":7,"bytes":80}
{"draw":1,"views":[1],"inis":[]}
{"draw":2,"views":[2],"inis":[]}
{"draw":3,"views":[3,4],"inis":[1,2]}
{"draw":4,"views":[7,4],"inis":[2,3]}
{"draw":5,"views":[5,6]}
{"draw":6,"views":[3,4]}
`
	if err := idx.LoadPasses(
		t.Context(),
		strings.NewReader(data),
		map[string]string{"a.ini": "A", "b.ini": "A"},
	); err != nil {
		t.Fatal(err)
	}
	if err := idx.Finalize(); err != nil {
		t.Fatal(err)
	}
	rows, err := idx.Passes(t.Context(), 1)
	if err != nil || len(rows) != 4 {
		t.Fatalf("%+v %v", rows, err)
	}
	if rows[0].Kind != "skinning" || rows[1].Kind != "shadow" || rows[2].Kind != "post_process" ||
		rows[3].Kind != "unknown" ||
		len(rows[3].Inputs) > 0 {
		t.Fatalf("pass inference: %+v", rows)
	}
	edges := rows[1].Inputs
	if len(edges) != 2 || edges[0].Producer != "000002" || edges[1].Producer != "000001" ||
		edges[0].VS != "0123456789abcdef" {
		t.Fatalf("range overwrite: %+v", edges)
	}
	if a := rows[1].Activity; a == nil || a.INIs != 3 || a.Mods != 1 || a.Unresolved != 1 || !a.Partial {
		t.Fatalf("activity: %+v", a)
	}
}

func TestLightingRequiresDistinctColorInputs(t *testing.T) {
	idx, err := Parse(t.Context(), strings.NewReader(`D3D12: commands in recording order
000001 DrawIndexed() list=0x10
000002 DrawInstanced(VertexCountPerInstance:3) list=0x10
000003 DrawInstanced(VertexCountPerInstance:3) list=0x10
000004 DrawIndexed() list=0x10
000005 DrawInstanced(VertexCountPerInstance:3) list=0x10
`))
	if err != nil {
		t.Fatal(err)
	}
	const data = `{"version":1}
{"id":1,"slot":"o0","resource":1}
{"id":2,"slot":"o1","resource":2}
{"id":3,"slot":"ps-t0","resource":1}
{"id":4,"slot":"ps-t1","resource":1}
{"id":5,"slot":"ps-t1","resource":2}
{"id":6,"slot":"o0","resource":3}
{"id":7,"slot":"o0","resource":4}
{"id":8,"slot":"oD","resource":5}
{"id":9,"slot":"ps-t0","resource":5}
{"draw":1,"views":[1,2]}
{"draw":2,"views":[3,4,6]}
{"draw":3,"views":[3,5,7]}
{"draw":4,"views":[1,2,8]}
{"draw":5,"views":[9,7]}
`
	if err := idx.LoadPasses(t.Context(), strings.NewReader(data), nil); err != nil {
		t.Fatal(err)
	}
	if err := idx.Finalize(); err != nil {
		t.Fatal(err)
	}
	rows, err := idx.Passes(t.Context(), 1)
	if err != nil || len(rows) != 5 {
		t.Fatal(rows, err)
	}
	for i, kind := range []string{"gbuffer", "post_process", "lighting", "unknown", "post_process"} {
		if rows[i].Kind != kind {
			t.Errorf("pass %d: got %q, want %q", i+1, rows[i].Kind, kind)
		}
	}
}

func TestPassMetadataSearch(t *testing.T) {
	idx, err := Parse(t.Context(), strings.NewReader(`D3D12: commands in recording order
000001 Dispatch() list=0x10
       cs=1234567812345678
       skinning vertex_count=2 vertex_stride=16
000002 Dispatch() skipped list=0x10
       cs=1234567812345678
       skinning vertex_count=2 vertex_stride=16
000003 DrawIndexedInstancedIndirect list=0x10
       vs=0123456789abcdef
000004 DrawIndexedInstancedIndirect skipped list=0x10
`))
	if err != nil {
		t.Fatal(err)
	}
	const data = `{"version":1}
{"id":1,"path":"Mods\\A\\mod.ini"}
{"id":1,"slot":"skin","resource":1,"bytes":32}
{"id":2,"slot":"vs-t0","resource":1,"bytes":32}
{"id":3,"slot":"o0","resource":2,"width":800,"height":600,"format":28}
{"draw":1,"views":[1]}
{"draw":2}
{"draw":3,"views":[2,3],"inis":[1,0]}
{"draw":4}
`
	if err := idx.LoadPasses(
		t.Context(),
		strings.NewReader(data),
		map[string]string{`mods\a\mod.ini`: "a"},
	); err != nil {
		t.Fatal(err)
	}
	if err := idx.Finalize(); err != nil {
		t.Fatal(err)
	}
	rows, err := idx.Passes(t.Context(), 1)
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	if rows[0].Skinning != 1 || rows[0].Confidence != "high" || rows[1].Skipped != 1 || len(rows[1].Inputs) != 1 ||
		rows[1].Inputs[0].Producer != "000001" {
		t.Errorf("skipped writes or dispatch count: %+v", rows)
	}
	if a := rows[1].Activity; a == nil || !a.Partial || a.INIs != 1 || a.Mods != 1 {
		t.Errorf("truncated activity: %+v", a)
	}
	hits, err := idx.Search(t.Context(), Query{Frame: 1, FirstDraw: 3, LastDraw: 3, Slot: "o0"})
	if err != nil || len(hits) != 1 {
		t.Fatalf("scoped target search: %v %v", hits, err)
	}
	if b, ok := hits[0].Binding("o0"); !ok || b.Width != 800 || b.Height != 600 || b.Format != 28 {
		t.Fatalf("binding: %+v", b)
	}
}

func TestComputePassDependencies(t *testing.T) {
	idx, err := Parse(t.Context(), strings.NewReader(`Vulkan: commands in recording order
000001 Dispatch() list=0x10
       cs=1234567812345678
000002 Dispatch() list=0x10
       cs=1234567812345678
000003 DrawIndexed() list=0x10
       vs=0123456789abcdef
`))
	if err != nil {
		t.Fatal(err)
	}
	const data = `{"version":1}
{"id":1,"slot":"cs-u0","resource":1,"bytes":64}
{"id":2,"slot":"cs-t0","resource":1,"offset":32,"bytes":32}
{"id":3,"slot":"cs-u0","resource":2,"bytes":64}
{"id":4,"slot":"vb0","resource":2,"bytes":64}
{"draw":1,"views":[1]}
{"draw":2,"views":[2,3]}
{"draw":3,"views":[4]}
`
	if err := idx.LoadPasses(t.Context(), strings.NewReader(data), nil); err != nil {
		t.Fatal(err)
	}
	if err := idx.Finalize(); err != nil {
		t.Fatal(err)
	}
	rows, err := idx.Passes(t.Context(), 1)
	if err != nil || len(rows) != 3 || rows[0].Kind != "unknown" || rows[1].Kind != "skinning" ||
		len(
			rows[1].Inputs,
		) != 1 || rows[1].Inputs[0].Producer != "000001" || len(rows[2].Inputs) != 1 || rows[2].Inputs[0].Producer != "000002" {
		t.Fatalf("%+v %v", rows, err)
	}
}

func TestInvalidPassViewLeavesLogUsable(t *testing.T) {
	idx, err := Parse(t.Context(), strings.NewReader("000001 Draw()\n000002 Draw()\n"))
	if err != nil {
		t.Fatal(err)
	}
	const data = `{"version":1}
{"id":1,"slot":"o0","resource":2,"width":128,"height":128}
{"draw":1,"views":[1],"inis":[]}
{"id":2,"slot":"vs","resource":3}
{"draw":2,"views":[2]}
`
	if err := idx.LoadPasses(t.Context(), strings.NewReader(data), nil); err == nil {
		t.Error("shader name accepted as a resource view")
	}
	if err := idx.Finalize(); err != nil {
		t.Fatal(err)
	}
	rows, err := idx.Passes(t.Context(), 1)
	if err != nil || len(rows) != 1 || rows[0].Last != 2 || rows[0].Activity != nil || len(rows[0].Targets) != 0 ||
		!rows[0].Partial {
		t.Fatalf("legacy summary after invalid metadata: %+v %v", rows, err)
	}
}

func TestFallbackRestoresOriginalProducer(t *testing.T) {
	idx, err := Parse(t.Context(), strings.NewReader(`D3D12: commands in recording order
000001 DrawIndexedInstanced() skipped list=0x10
000002 mod DrawIndexedInstanced() list=0x10
000003 DrawInstanced(VertexCountPerInstance:3) list=0x10
`))
	if err != nil {
		t.Fatal(err)
	}
	const data = `{"version":1}
{"id":1,"slot":"o0","resource":1}
{"id":2,"slot":"o0","resource":2}
{"id":3,"slot":"ps-t0","resource":1}
{"draw":1,"views":[1],"fallback":true}
{"draw":2,"views":[2]}
{"draw":3,"views":[2,3],"boundary":1}
`
	if err := idx.LoadPasses(t.Context(), strings.NewReader(data), nil); err != nil {
		t.Fatal(err)
	}
	if err := idx.Finalize(); err != nil {
		t.Fatal(err)
	}
	rows, err := idx.Passes(t.Context(), 1)
	if err != nil || len(rows) != 3 || rows[0].Skipped != 0 || len(rows[2].Inputs) != 1 ||
		rows[2].Inputs[0].Producer != "000001" {
		t.Fatal(rows, err)
	}
}
