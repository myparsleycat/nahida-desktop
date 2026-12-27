package frameanalysis

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestDrawBindings(t *testing.T) {
	log := `analyse_options: 0004033f
1.000001 PSSetShader(pPixelShader:0x123) hash=abcd123400001234
1.000001 PSSetShaderResources(StartSlot:2, NumViews:1)
       2: resource=0x1 hash=89abcdef dhash=0000000000000001
1.000001 DrawIndexed(IndexCount:3, StartIndexLocation:12, BaseVertexLocation:0)
1.000001 3DMigoto  [TextureOverrideBody] DrawIndexed(10, 23, -5)
1.000002 PSSetShaderResources(StartSlot:2, NumViews:1)
1.000002 DrawIndexed(IndexCount:3, StartIndexLocation:15, BaseVertexLocation:0)
`
	index, err := Parse(t.Context(), strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	index.Attach("1.000001-ps-t2=89abcdef(00000001)-ps=abcd123400001234.dds", 512)
	if err := index.Finalize(); err != nil {
		t.Fatal(err)
	}
	q := Query{Slot: "ps-t2", Shader: "abcd123400001234"}
	draws, err := index.Search(t.Context(), q)
	if err != nil || len(draws) != 1 || draws[0].ID != "1.000001" {
		t.Fatalf("unbound resource leaked: %+v %v", draws, err)
	}
	next, ok := index.Draw("1.000002")
	if !ok {
		t.Fatal("missing next draw")
	}
	changes, _ := draws[0].BindingChanges(next)
	if len(changes) != 1 || changes[0].Before == nil || changes[0].Before.Slot != "ps-t2" || changes[0].After != nil {
		t.Fatalf("lost unbinding or counted unchanged inherited shader: %+v", changes)
	}
	draws, err = index.Search(t.Context(), Query{Hash: "00000001", Index: new(uint32(14))})
	if err != nil || len(draws) != 1 || len(draws[0].Sections) != 1 {
		t.Fatalf("missing original hash or override: %+v %v", draws, err)
	}
	mod, err := index.Search(t.Context(), Query{Origin: "mod", Index: new(uint32(23))})
	if err != nil || len(mod) != 1 || *mod[0].BaseVertex != -5 || len(mod[0].Bindings) != 0 {
		t.Fatalf("mod draw inherited game bindings: %+v %v", mod, err)
	}
}

func TestRecordedComputeAndGraphics(t *testing.T) {
	log := `Vulkan: commands in recording order
000001 Dispatch(ThreadGroupCountX:3, ThreadGroupCountY:2, ThreadGroupCountZ:1) list=0x20
       cs=1234000000000000
000002 mod DrawIndexedInstanced(IndexCountPerInstance:3, InstanceCount:1, StartIndexLocation:1, BaseVertexLocation:-3, StartInstanceLocation:0) list=0x20
       vs=1234000000000000-ps=1234000000000001
       ps-t0 format=28 fingerprint=v1:` + strings.Repeat("0f", 64) + ` fp_mip=03
`
	idx, err := Parse(t.Context(), strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	idx.Attach("000002-ps-t0=00112233-vs=1234000000000000-ps=1234000000000001.dds", 2048)
	if err := idx.Finalize(); err != nil {
		t.Fatal(err)
	}
	found, err := idx.Search(t.Context(), Query{Shader: "1234000000000001", Hash: "00112233"})
	if err != nil || len(found) != 1 || found[0].Origin != "mod" {
		t.Fatalf("reverse lookup: %+v %v", found, err)
	}
	b := found[0].Bindings[1]
	if b.Slot != "ps-t0" || b.Mip == nil || *b.Mip != 3 || b.Fingerprint == "" || len(b.Files) != 1 {
		t.Fatalf("lost runtime signature when attaching dump: %+v", b)
	}
	if d, ok := idx.Draw("000001"); !ok || len(d.Groups) != 3 || d.Groups[0] != 3 || len(d.Bindings) != 1 {
		t.Fatalf("wrong dispatch: %+v", d)
	}
	if d, ok := idx.RecordDraw(0, 2); !ok || d.ID != "000002" || idx.API != "Vulkan" {
		t.Fatalf("unresolved single-frame shader record: %+v", d)
	}
}

func TestSkinningHashSearch(t *testing.T) {
	log := `D3D12: commands in recording order
1.000001 Dispatch(5, 1, 1)
       cs=ba1adcd097858878
       skinning vertex_count=300 vertex_stride=40 virtual_vlr_hash=d0c85681 virtual_blend_hash=69bfccb7 virtual_position_hash=0badf00d original_position_hash=b96ad156
       cs-t0=11223344 buffer of 12000 bytes
       cs-t1=55667788 buffer of 9600 bytes
2.000001 Dispatch(5, 1, 1)
       cs=ba1adcd097858878
       skinning vertex_count=300 vertex_stride=40 virtual_vlr_hash=d0c85681
`
	idx, err := Parse(t.Context(), strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.Finalize(); err != nil {
		t.Fatal(err)
	}
	for _, hash := range []string{"69BFCCB7", "0badf00d", "b96ad156"} {
		found, err := idx.Search(t.Context(), Query{Shader: "ba1adcd097858878", Hash: hash})
		if err != nil || len(found) != 1 || found[0].ID != "1.000001" {
			t.Fatalf("skinning lookup %s: %+v, %v", hash, found, err)
		}
	}
	found, err := idx.Search(t.Context(), Query{Hash: "d0c85681"})
	if err != nil || len(found) != 2 {
		t.Fatalf("shared VLR: %+v, %v", found, err)
	}
	first, second := found[0].Skinning, found[1].Skinning
	if first.VertexCount != 300 || first.VertexStride != 40 || first.VirtualPositionHash != "0badf00d" ||
		first.OriginalPositionHash != "b96ad156" || second.VirtualBlendHash != "" || second.VirtualPositionHash != "" {
		t.Fatalf("incorrect per-dispatch skinning metadata: %+v, %+v", first, second)
	}
	found, err = idx.Search(t.Context(), Query{Slot: "cs-t1", Hash: "69bfccb7"})
	if err != nil || len(found) != 0 {
		t.Fatalf("virtual hash matched a native slot: %+v, %v", found, err)
	}
}

func TestConstantBufferWindow(t *testing.T) {
	log := `000001 VSSetConstantBuffers1(StartSlot:0, NumBuffers:1)
       0: resource=0x1 hash=12345678 first_constant=16 num_constants=16
000001 Draw(3, 0)
000002 VSSetConstantBuffers1(StartSlot:0, NumBuffers:1)
       0: resource=0x1 hash=12345678 first_constant=32 num_constants=16
000002 Draw(3, 0)
`
	idx, err := Parse(t.Context(), strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	if changes, _ := idx.Draws[0].BindingChanges(idx.Draws[1]); len(changes) != 1 {
		t.Fatalf("missed a different window into the same constant buffer: %+v", changes)
	}
	if window := idx.Draws[1].Bindings[0].Constants; window == nil || window.First != 32 || window.Count != 16 {
		t.Fatalf("wrong shader-visible range: %+v", window)
	}
	data := make([]byte, 768)
	data[256] = 42
	idx.Attach("000001-vs-cb0=12345678.buf", int64(len(data)))
	if err := idx.Finalize(); err != nil {
		t.Fatal(err)
	}
	o := BufferOptions{Draw: "000001", Slot: "vs-cb0", Interpretation: "uint32", Count: 32}
	read := func(_ File, fn func(io.ReaderAt) error) error { return fn(bytes.NewReader(data)) }
	report, _, err := idx.InspectBuffer(t.Context(), o, read)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Records) != 16 || *report.Records[0][0].Value != 42 {
		t.Fatalf("ignored logged CB range: %+v", report.Streams)
	}
	o.Mode, o.Count = "raw", 1
	report, _, err = idx.InspectBuffer(t.Context(), o, read)
	if err != nil || *report.Records[0][0].Value != 0 {
		t.Fatalf("raw dump must retain file coordinates: %+v %v", report.Streams, err)
	}
}

func TestCaptureReferences(t *testing.T) {
	const commands = "2.000001 3DMigoto pre {\r\n2.000001 3DMigoto  [Body] Draw(3, 0)\r\n2.000001 3DMigoto }\r\n"
	log := "1.000001 Draw(2, 0)\r\n2.000001 Draw(3, 0)\r\n" + commands + "2.000002 Draw(5, 0)"
	idx, err := Parse(t.Context(), strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	d, ok := idx.RecordDraw(2, 1)
	if !ok || d.ID != "2.000001" || idx.LogBytes != int64(len(log)) {
		t.Fatalf("wrong capture coordinates: %+v, %d", d, idx.LogBytes)
	}
	span, ok := idx.TraceRange("2.000001/mod1")
	if !ok || log[span.Start:span.End] != commands {
		t.Fatalf("wrong parent trace: %+v", span)
	}
}

func TestBufferHeader(t *testing.T) {
	const layout = "stride: 8\nelement[0]:\n  SemanticName: TEXCOORD\n"
	got, err := BufferHeader(strings.NewReader(layout + "\nvertex-data:\n" + strings.Repeat("x", 1<<20)))
	if err != nil || got != layout {
		t.Fatalf("layout %q: %v", got, err)
	}
}

func TestUniformTextureSignature(t *testing.T) {
	texture := Texture{Width: 2, Height: 2, Pixels: bytes.Repeat([]byte{255}, 16)}
	texture.sampleHashes()
	if texture.DHash != "ffffffffffffffff" || texture.Fingerprint != "v1:"+strings.Repeat("ff", 64) {
		t.Fatalf("white texture must use the dHash color fallback: %v", texture)
	}
}
