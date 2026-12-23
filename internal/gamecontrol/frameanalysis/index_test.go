package frameanalysis

import (
	"bytes"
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
	changes := draws[0].BindingChanges(next)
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
}

func TestUniformTextureSignature(t *testing.T) {
	texture := Texture{Width: 2, Height: 2, Pixels: bytes.Repeat([]byte{255}, 16)}
	texture.sampleHashes()
	if texture.DHash != "ffffffffffffffff" || texture.Fingerprint != "v1:"+strings.Repeat("ff", 64) {
		t.Fatalf("white texture must use the dHash color fallback: %v", texture)
	}
}
