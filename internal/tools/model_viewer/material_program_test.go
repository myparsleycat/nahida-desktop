package modelviewer

import (
	"encoding/binary"
	"strings"
	"testing"
)

func TestMaterialTilePage(t *testing.T) {
	t.Parallel()
	const src = `
 uint3 address(uint2 xy,uint j){
  return uint3((uint2(j & 1u, j >> 1u) << 3u) | (xy & 7u),0);
 }
 uint3 cell(uint2 xy,uint sheet){
  return uint3(xy.x >> 3u,(xy.y >> 3u)+(sheet << 1u),0);
 }
 Texture2D<float4> dyes : register(t25);
 Texture2D<uint> grid : register(t6);
 float4 get(uint2 xy, uint sheet) {
   return dyes.Load(address(xy,grid.Load(cell(xy,sheet))));
 }
 float4 main(float4 clip:SV_Position):SV_Target0{
   return get(uint2(clip.xy),1u);
 }`
	shader := parseMaterialShader(src, []materialTarget{{width: 16, height: 16, format: 29}})
	if shader == nil {
		t.Fatal("8x8 tile addressing not recognized")
	}
	blocks := make([]byte, 256)
	for i := range blocks {
		blocks[i] = byte(i / 16)
	}
	layout := make([]byte, 32)
	for i, id := range []uint32{3, 1, 0, 2} {
		binary.LittleEndian.PutUint32(layout[16+i*4:], id)
	}
	inputs := map[int]*GeneratedTexture{
		25: {
			Width:  16,
			Height: 16,
			Format: 99,
			Source: &DDS{Format: 98, Width: 16, Height: 16, Pitches: []uint32{64}, Mips: [][]byte{blocks}},
		},
		6: {
			Width:  2,
			Height: 4,
			Format: 42,
			Source: &DDS{Format: 42, Width: 2, Height: 4, Pitches: []uint32{8}, Mips: [][]byte{layout}},
		},
	}
	page := shader.render(shader.targets[0], inputs, nil)
	if page == nil {
		t.Fatal("valid page rejected")
	}
	pixels := page.Pixels()
	for i, want := range []byte{10, 11, 2, 3, 14, 15, 6, 7, 0, 1, 8, 9, 4, 5, 12, 13} {
		if got := pixels.Mips[0][i*16]; got != want {
			t.Fatalf("BC7 block %d = %d, want %d", i, got, want)
		}
	}
	layout[16] = 4
	if page.Pixels() != nil {
		t.Fatal("tile outside atlas accepted")
	}
	if parseMaterialShader(strings.Replace(src, "xy & 7u", "xy & 3u", 1), []materialTarget{{}}) != nil {
		t.Fatal("mismatched tile mask accepted")
	}
	for _, invalid := range []string{
		strings.Replace(src, "xy.y >> 3u", "xy.x >> 3u", 1),
		strings.Replace(src, "xy,sheet))", "xy,sheet+1u))", 1),
		strings.Replace(src, "j >> 1u", "xy.x >> 1u", 1),
	} {
		if parseMaterialShader(invalid, []materialTarget{{}}) != nil {
			t.Error("unrelated tile expression accepted")
		}
	}
	dynamic := strings.Replace(
		src,
		"Texture2D<float4> dyes : register(t25);",
		"Texture1D<float4> picker : register(t2);",
		1,
	)
	dynamic = strings.Replace(dynamic, "float4 get(", "Texture2D<float4> dyes : register(t25); float4 get(", 1)
	dynamic = strings.Replace(dynamic, "return get(uint2(clip.xy),1u);", `
	uint2 pages=uint2(picker.Load(int2(13,0)).zw+0.5);
	return get(uint2(clip.xy),pages.y);`, 1)
	s := parseMaterialShader(dynamic, []materialTarget{{width: 16, height: 16, format: 29}})
	if s == nil {
		t.Fatal("could not resolve atlas after map declaration")
	}
	layout[16] = 3
	selected := s.render(s.targets[0], inputs, map[string]any{"w13": 1, "z13": 0})
	if selected == nil || selected.Pixels().Mips[0][0] != 10 {
		t.Fatal("selected wrong page component")
	}
}

func TestMaterialFilterRequiresBoundedInputs(t *testing.T) {
	t.Parallel()
	const src = `Texture2D<float4> original : register(t7);
 Texture1D<float4> choice : register(t90);
 float4 main(float4 pixel:SV_Position):SV_Target0{
  float4 c=original.Load(int3(pixel.xy,0));
  c.rgb*=choice.Load(int2(43,0)).x;
  return c;
 }`
	for _, body := range []string{"while(true){}", "for(;;){}", "discard;", "[unroll]for(int a=0;a<4;a++)a=0;", "[unroll]for(int a=0;a<4;a++)a+=-1;", "[unroll]for(int a=0;a<4;a++)[branch]if(a==1)a=0;"} {
		if parseMaterialShader(strings.Replace(src, "return c;", body+"return c;", 1), []materialTarget{{}}) != nil {
			t.Fatalf("accepted %s", body)
		}
	}
	target := materialTarget{width: 8, height: 8, format: 29}
	s := parseMaterialShader(src, []materialTarget{target})
	if s == nil {
		t.Fatal("missing filter")
	}
	input := &GeneratedTexture{Width: 8, Height: 8, Format: 99}
	a := s.render(s.targets[0], map[int]*GeneratedTexture{7: input}, map[string]any{"x43": 1})
	b := s.render(s.targets[0], map[int]*GeneratedTexture{7: input}, map[string]any{"x43": 2})
	if a == nil || b == nil || a.Key == b.Key || a.Fallback != input {
		t.Fatalf("lost selected input or constant: %+v %+v", a, b)
	}
	if s.render(s.targets[0], map[int]*GeneratedTexture{7: input}, nil) != nil {
		t.Fatal("substituted zero for missing shader constant")
	}
	recursive := "float f(float x){return f(x);}\n" + strings.Replace(src, "return c;", "c.x=f(c.x);return c;", 1)
	if parseMaterialShader(recursive, []materialTarget{target}) != nil {
		t.Fatal("accepted recursive helper")
	}
}
