package modelviewer

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nahida.live/desktop/internal/infra"
)

type solidImage struct {
	w, h int
	c    color.NRGBA
}

func (s solidImage) ColorModel() color.Model { return color.NRGBAModel }

func (s solidImage) Bounds() image.Rectangle { return image.Rect(0, 0, s.w, s.h) }

func (s solidImage) At(int, int) color.Color { return s.c }

func writeViewerGeometry(t *testing.T, dir string) {
	t.Helper()
	writeViewerGeometryN(t, dir, 8)
}

func writeViewerGeometryN(t *testing.T, dir string, vertexCount int) {
	t.Helper()
	position := make([]byte, vertexCount*40)
	texcoord := make([]byte, vertexCount*20)
	for vertex := range vertexCount {
		binary.LittleEndian.PutUint32(position[vertex*40:], math.Float32bits(float32(vertex)))
		binary.LittleEndian.PutUint32(position[vertex*40+4:], math.Float32bits(float32(vertex)))
		binary.LittleEndian.PutUint32(position[vertex*40+8:], math.Float32bits(float32(vertex)))
	}
	for name, data := range map[string][]byte{
		"pos.buf":  position,
		"tc.buf":   texcoord,
		"body.ib":  modelViewerUint32Bytes([]uint32{0, 1, 2}),
		"bodyb.ib": modelViewerUint32Bytes([]uint32{0, 1, 2}),
		"bodyc.ib": modelViewerUint32Bytes([]uint32{0, 1, 2}),
		"fire.ib":  modelViewerUint32Bytes([]uint32{0, 1, 2}),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func encodeColorPNG(width, height int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			r := uint8(0)
			g := uint8(0)
			if width > 1 {
				r = uint8(math.Round(float64(x) / float64(width-1) * 255))
			}
			if height > 1 {
				g = uint8(math.Round(float64(y) / float64(height-1) * 255))
			}
			img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func encodeFlatPNG(width, height int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.SetNRGBA(x, y, color.NRGBA{R: 240, G: 240, B: 240, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func encodeOversizedPNG(width, height int) []byte {
	var buf bytes.Buffer
	if err := png.Encode(
		&buf,
		solidImage{w: width, h: height, c: color.NRGBA{R: 32, G: 64, B: 96, A: 255}},
	); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func encodeTinyPNG() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	img.SetNRGBA(0, 0, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func encodeTinyPNG2x2() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	img.SetNRGBA(0, 0, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	img.SetNRGBA(1, 0, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	img.SetNRGBA(0, 1, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	img.SetNRGBA(1, 1, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func makeDdsHeader(width, height int) []byte {
	header := make([]byte, 128)
	copy(header[:4], "DDS ")
	binary.LittleEndian.PutUint32(header[4:8], 124)
	binary.LittleEndian.PutUint32(header[12:16], uint32(height))
	binary.LittleEndian.PutUint32(header[16:20], uint32(width))
	return header
}

func loadViewerMod(t *testing.T, dir, ini string) ModelViewerTransport {
	t.Helper()
	return loadViewerFixture(t, dir, ini).result
}

type viewerLoadFixture struct {
	result   ModelViewerTransport
	protocol *infra.Protocol
	service  *Service
}

func loadViewerFixture(t *testing.T, dir, ini string) viewerLoadFixture {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometry(t, dir)
	return loadViewerDir(t, dir)
}

func loadViewerDir(t *testing.T, dir string) viewerLoadFixture {
	t.Helper()
	protocol := infra.NewProtocol()
	service := NewWithOptions(Options{Protocol: protocol})
	result, err := service.LoadModViewer(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = service.CleanupModelViewer(context.Background(), result.MemorySessionID)
	})
	return viewerLoadFixture{result: result, protocol: protocol, service: service}
}

func texKey(mesh ModelViewerMeshTransport) string {
	if mesh.TexKey == nil {
		return ""
	}
	return *mesh.TexKey
}

func lightMapKey(mesh ModelViewerMeshTransport) string {
	if mesh.LightMapKey == nil {
		return ""
	}
	return *mesh.LightMapKey
}

func meshesNamed(result ModelViewerTransport, name string) []ModelViewerMeshTransport {
	var output []ModelViewerMeshTransport
	for _, mesh := range result.Meshes {
		if mesh.Component == name {
			output = append(output, mesh)
		}
	}
	return output
}

func meshesContaining(result ModelViewerTransport, fragment string) []ModelViewerMeshTransport {
	var output []ModelViewerMeshTransport
	for _, mesh := range result.Meshes {
		if strings.Contains(mesh.Component, fragment) {
			output = append(output, mesh)
		}
	}
	return output
}

func writeTextureFile(t *testing.T, dir, relative string, data []byte) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInspectWwmiTextureHintSkipsOversizedPNGUsingIHDRArea(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "huge.png")
	header := make([]byte, 24)
	copy(header[:8], pngSignature)
	copy(header[12:16], "IHDR")
	binary.BigEndian.PutUint32(header[16:20], 8192)
	binary.BigEndian.PutUint32(header[20:24], 8192)
	if err := os.WriteFile(path, header, 0o600); err != nil {
		t.Fatal(err)
	}
	hint := goDDS.inspectWwmiTextureHint(path)
	if hint == nil || hint.Area != 8192*8192 || hint.IsLikelyFlat || hint.ColorSpace != "srgb" {
		t.Fatalf("hint = %#v", hint)
	}
}

func TestInspectWwmiTextureHintSkipsOversizedDDSUsingHeaderArea(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "huge.dds")
	if err := os.WriteFile(path, makeDdsHeader(8192, 8192), 0o600); err != nil {
		t.Fatal(err)
	}
	hint := goDDS.inspectWwmiTextureHint(path)
	if hint == nil || hint.Area != 8192*8192 || hint.IsLikelyFlat {
		t.Fatalf("hint = %#v", hint)
	}
}

func TestLoadModViewerBindsWWMIComponentDumpTextures(t *testing.T) {
	dir := t.TempDir()
	writeViewerGeometry(t, dir)
	writeTextureFile(t, dir, "body.ib", modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5}))
	writeTextureFile(t, dir, "Textures/Components-2 t=beef001d.png", encodeColorPNG(16, 16))
	writeTextureFile(t, dir, "Textures/Components-3 t=beef0010.jpg", encodeTinyPNG())
	writeTextureFile(t, dir, "Textures/Components-3 t=beef001b.png", encodeColorPNG(32, 32))
	writeTextureFile(t, dir, "Textures/Components-3 t=beef001c.png", encodeColorPNG(64, 64))
	writeTextureFile(t, dir, "mod.ini", []byte(`[TextureOverrideComponent2]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
drawindexed = 3, 0, 0
[TextureOverrideComponent3]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
drawindexed = 3, 0, 0
Resource\WWMI\Diffuse = ref ResourceLaterAtlas
drawindexed = 3, 3, 0
[ResourcePositionBuffer]
filename = pos.buf
stride = 40
[ResourceTexCoordBuffer]
filename = tc.buf
stride = 20
[ResourceIndexBuffer]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceTexture0]
filename = Textures/Components-2 t=beef001d.png
[TextureOverrideTexture0]
hash = beef000f
this = ResourceTexture0
[ResourceTexture1]
filename = Textures/Components-3 t=beef0010.jpg
[TextureOverrideTexture1]
hash = beef0010
this = ResourceTexture1
[ResourceTexture4]
filename = Textures/Components-3 t=beef001b.png
[TextureOverrideTexture4]
hash = beef0011
this = ResourceTexture4
[ResourceLaterAtlas]
filename = Textures/Components-3 t=beef001c.png
`))
	result := loadViewerDir(t, dir).result
	component2 := meshesNamed(result, "Component2")
	component3 := meshesNamed(result, "Component3")
	if len(component2) != 1 || len(component3) != 2 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range component2 {
		if !strings.Contains(texKey(mesh), "Components-2") {
			t.Fatalf("component2 texKey = %q", texKey(mesh))
		}
	}
	for index, want := range []string{"beef001b.png", "beef001c.png"} {
		if got := texKey(component3[index]); !strings.HasSuffix(got, want) {
			t.Errorf("component3 draw %d diffuse = %q, want %s", index, got, want)
		}
	}
}

func TestLoadModViewerDoesNotReplaceRabbitFXDiffuseWithWWMIDump(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "keep.png", encodeTinyPNG())
	writeTextureFile(t, dir, "Textures/Components-3 t=beef001b.png", encodeTinyPNG2x2())
	result := loadViewerMod(t, dir, `[TextureOverrideComponent3]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
Resource\RabbitFX\Diffuse = ref ResourceTextureKeep
drawindexed = 3, 0, 0
[ResourcePositionBuffer]
filename = pos.buf
stride = 40
[ResourceTexCoordBuffer]
filename = tc.buf
stride = 20
[ResourceIndexBuffer]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceTextureKeep]
filename = keep.png
[ResourceTexture0]
filename = Textures/Components-3 t=beef001b.png
[TextureOverrideTexture0]
hash = beef0011
this = ResourceTexture0
`)
	if len(result.Meshes) < 1 {
		t.Fatal(result.Meshes)
	}
	for _, mesh := range result.Meshes {
		if !strings.Contains(texKey(mesh), "keep.png") {
			t.Fatalf("texKey = %q", texKey(mesh))
		}
	}
}

func TestLoadModViewerResolvesTextureSelectorPerDraw(t *testing.T) {
	dir := t.TempDir()
	const skin, cloth = "Textures/Components-3 t=aaaa0001.png", "Textures/Components-3 t=aaaa0002.png"
	writeTextureFile(t, dir, skin, encodeColorPNG(16, 16))
	writeTextureFile(t, dir, cloth, encodeColorPNG(16, 16))
	writeTextureFile(t, dir, "parts.ib", modelViewerUint32Bytes([]uint32{0, 1, 2, 1, 2, 3, 2, 3, 4}))
	result := loadViewerMod(t, dir, `[Constants]
global $texture_id = -1
[CommandListTextures]
if $texture_id == 1
Resource\RabbitFX\Diffuse = ref ResourceSkin
else if $texture_id == 2
Resource\RabbitFX\Diffuse = ref ResourceCloth
endif
run = CommandList\RabbitFX\SetTextures
[TextureOverrideComponent3]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
$texture_id = 2
run = CommandListTextures
drawindexed = 3, 0, 0
$texture_id = 0
run = CommandListTextures
drawindexed = 3, 3, 0
$texture_id = 1
run = CommandListTextures
drawindexed = 3, 6, 0
[ResourcePositionBuffer]
filename = pos.buf
stride = 40
[ResourceTexCoordBuffer]
filename = tc.buf
stride = 20
[ResourceIndexBuffer]
filename = parts.ib
format = DXGI_FORMAT_R32_UINT
[ResourceSkin]
filename = `+skin+`
[ResourceCloth]
filename = `+cloth+`
`)
	if len(result.Meshes) != 3 {
		t.Fatalf("meshes = %+v", result.Meshes)
	}
	if !strings.Contains(texKey(result.Meshes[0]), cloth) {
		t.Fatalf("selector 2 texKey = %q", texKey(result.Meshes[0]))
	}
	if got := texKey(result.Meshes[1]); got != "" || len(result.Meshes[1].TextureVariants) != 0 {
		t.Fatalf("selector without a branch texKey = %q, variants = %+v", got, result.Meshes[1].TextureVariants)
	}
	if !strings.Contains(texKey(result.Meshes[2]), skin) {
		t.Fatalf("selector 1 texKey = %q", texKey(result.Meshes[2]))
	}
}

func TestLoadModViewerEvaluatesZZMIPersistedDrawAndMatCap(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"base", "gloss", "mask"} {
		writeTextureFile(t, dir, name+".png", encodeTinyPNG())
	}
	writeTextureFile(t, dir, "parts.ib", modelViewerUint32Bytes([]uint32{0, 1, 2, 1, 2, 3, 2, 3, 4}))
	result := loadViewerMod(t, dir, `[Constants]
global persist $active = 0
global persist $expression = 0
global persist $gloss = 1
[Present]
post $active = $seen
post $seen = 0
[TextureOverrideBodyA]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
$seen = 1
Resource\ZZMI\Diffuse = ref ResourceBase
run = CommandList\ZZMI\SetTextures
local $strength = 0.5
ps-t125 = ResourceGloss
ps-t126 = ResourceMask
if $gloss
$\KatMatcapFX\matcap1_opacity = $strength
else
$\KatMatcapFX\matcap1_opacity = 0
endif
run = CommandList\KatMatcapFX\SetParams
drawindexed = 3, 0, 0
run = CommandList\KatMatcapFX\Clear
drawindexed = 3, 3, 0
if $active && $expression
drawindexed = 3, 6, 0
endif
[ResourcePositionBuffer]
filename = pos.buf
stride = 40
[ResourceTexCoordBuffer]
filename = tc.buf
stride = 20
[ResourceIndexBuffer]
filename = parts.ib
format = DXGI_FORMAT_R32_UINT
[ResourceBase]
filename = base.png
[ResourceGloss]
filename = gloss.png
[ResourceMask]
filename = mask.png
`)
	_, defaults := EvaluateViewerState(result, nil, "")
	if len(defaults) != 3 {
		t.Fatalf("draw count = %d, want 3", len(defaults))
	}
	if !defaults[0].Visible || !defaults[1].Visible || defaults[2].Visible {
		t.Errorf("default draw visibility = %+v", defaults)
	}
	layer := defaults[0].MatCaps[0]
	if layer.Opacity != 0.5 || !strings.HasSuffix(layer.TextureKey, "gloss.png") ||
		!strings.HasSuffix(layer.MaskKey, "mask.png") || !strings.HasSuffix(defaults[0].TexKey, "base.png") {
		t.Errorf("reflected draw = %+v", defaults[0])
	}
	if defaults[1].MatCaps[0].TextureKey != "" {
		t.Errorf("MatCap leaked past Clear: %+v", defaults[1])
	}
	_, changed := EvaluateViewerState(result, map[string]any{"gloss": "0", "expression": "1"}, "")
	if changed[0].MatCaps[0].Opacity != 0 || !changed[2].Visible {
		t.Errorf("changed draw state = %+v", changed)
	}
}

func TestLoadModViewerKeepsZZMIHeadWithUnlessNullPosition(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "blend.buf", make([]byte, 8*32))
	result := loadViewerMod(t, dir, `[TextureOverrideBodyA]
hash = beef000c
ib = ResourceBodyAIB
vb0 = ResourceHeadPosition
vb1 = ResourceHeadTexcoord
drawindexed = 3, 0, 0
[TextureOverrideHeadBlend]
hash = beef000d
if DRAW_TYPE == 1
run = CommandList\ZZMI\ApplyShapeKeys
vb0 = ResourceHeadPosition
vb0 = ref ResourceHeadShapeKeyResult UNLESS_NULL
vb2 = ResourceHeadBlend
draw = 8, 0
endif
[TextureOverrideHeadTexcoord]
hash = beef0010
vb1 = ResourceHeadTexcoord
[TextureOverrideHeadA]
hash = beef0011
match_first_index = 0
ib = ResourceHeadAIB
run = CommandList\ZZMI\SetTextures
drawindexed = 3, 0, 0
[ResourceHeadPosition]
filename = pos.buf
stride = 40
[ResourceHeadShapeKeyResult]
type = RWByteAddressBuffer
filename = pos.buf
stride = 40
[ResourceHeadTexcoord]
filename = tc.buf
stride = 20
[ResourceHeadBlend]
filename = blend.buf
stride = 32
[ResourceBodyAIB]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
[ResourceHeadAIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
`)
	if result.UpAxis != ZUp {
		t.Errorf("ZZMI head with a HeadBlend override has up axis %q, want Z", result.UpAxis)
	}
	_, states := EvaluateViewerState(result, nil, "")
	if len(states) != 2 || !states[1].Visible || result.Meshes[1].Component != "HeadA" {
		t.Fatalf("expected visible HeadA, got meshes %+v states %+v", result.Meshes, states)
	}
}

func TestModelViewerSelectorAssignmentEndsWithItsBranch(t *testing.T) {
	sections := parseModINI(`[Constants]
global $selector = 1
global persist $toggle = 0
[TextureOverrideComponent3]
hash = beef000d
$selector = 2
if $toggle == 1
$selector = 1
endif
if $selector == 1
ps-t0 = ResourceFirst
else
ps-t0 = ResourceSecond
endif
drawindexed = 3, 0, 0
[ResourceFirst]
[ResourceSecond]
`)
	records, err := collectModelViewerDirectDrawRecords(sections, collectModelViewerDefaultVariables(sections))
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("records = %+v", records)
	}
	resources := make(map[string]bool)
	for _, assignment := range records[0].textureHistory {
		resources[assignment.resource] = true
	}
	if !resources["First"] || !resources["Second"] {
		t.Fatalf("textures = %+v", records[0].textureHistory)
	}
}

func TestLoadModViewerRecoversUnreferencedWWMIDiffuse(t *testing.T) {
	const (
		maskFile  = "Textures/Components-0-1-2 t=11111111.dds"
		colorFile = "Textures/Components-0-1-2 t=22222222.dds"
	)
	for _, tc := range []struct {
		name             string
		binding          string
		candidate        string
		red              bool
		recolor          bool
		nonWWMI          bool
		invalidCandidate bool
		helperCandidate  bool
		helperINI        string
		helperNamespace  string
		variants         bool
		want             string
	}{
		{name: "green channel mask", candidate: colorFile, want: colorFile},
		{name: "transparent red channel mask", candidate: colorFile, red: true, want: colorFile},
		{name: "authored diffuse", binding: `Resource\RabbitFX\Diffuse = ref ResourceTexture0`, candidate: colorFile, want: maskFile},
		{name: "explicit slot", binding: "ps-t0 = ResourceTexture0", candidate: colorFile, want: maskFile},
		{name: "conditional diffuse", binding: "if $skin == 0\nResource\\RabbitFX\\Diffuse = ref ResourceTexture0\nelse\nResource\\RabbitFX\\Diffuse = ref ResourceTexture1\nendif", candidate: colorFile, variants: true, want: maskFile},
		{name: "shaded red diffuse", candidate: colorFile, recolor: true, want: maskFile},
		{name: "no alternative", want: maskFile},
		{name: "different component", candidate: "Textures/Components-4 t=22222222.dds", want: maskFile},
		{name: "nested mod", candidate: "Textures/Other/Components-0 t=22222222.dds", want: maskFile},
		{name: "alternate variant", candidate: "Textures/Components-0 t=22222222 B.dds", want: maskFile},
		{name: "invalid DDS", candidate: colorFile, invalidCandidate: true, want: maskFile},
		{name: "declared helper", binding: "ps-t1 = ResourceBodyLightMap", candidate: colorFile, helperCandidate: true, want: maskFile},
		{name: "helper in separate INI", candidate: colorFile, helperCandidate: true, helperINI: "helper.ini", want: maskFile},
		{name: "helper in another namespace", candidate: colorFile, helperCandidate: true, helperINI: "helper.ini", helperNamespace: "Other", want: maskFile},
		{name: "helper in nested INI", candidate: colorFile, helperCandidate: true, helperINI: "Parts/helper.ini", want: maskFile},
		{name: "non WWMI", candidate: colorFile, nonWWMI: true, want: maskFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			maskPixels := make([]color.NRGBA, 16*16)
			colorPixels := make([]color.NRGBA, 16*16)
			for i := range maskPixels {
				shade := uint8(i % 128)
				maskPixels[i] = color.NRGBA{G: 255, A: 255}
				if tc.red {
					maskPixels[i] = color.NRGBA{R: 255}
				}
				if i%4 == 0 || tc.recolor {
					maskPixels[i] = color.NRGBA{R: 128 + shade, G: 10, B: 10, A: 255}
				}
				colorPixels[i] = color.NRGBA{R: 100 + shade, G: 110 + shade, B: 120 + shade, A: 255}
			}
			writeTextureFile(t, dir, maskFile, encodeWwmiUncompressedDDS(16, 16, maskPixels))
			if tc.candidate != "" {
				candidateBytes := encodeWwmiUncompressedDDS(16, 16, colorPixels)
				if tc.invalidCandidate {
					candidateBytes = []byte("invalid DDS")
				}
				writeTextureFile(t, dir, tc.candidate, candidateBytes)
			}
			variantFile := maskFile
			if tc.variants {
				variantFile = "Textures/Components-0-1-2 t=33333333.dds"
				writeTextureFile(t, dir, variantFile, encodeWwmiUncompressedDDS(16, 16, colorPixels))
			}
			helperResource := ""
			if tc.helperCandidate {
				helperResource = "[ResourceBodyLightMap]\nfilename = textures/./" + filepath.Base(colorFile)
			}
			if tc.helperINI != "" {
				helperPath := filepath.Join(dir, filepath.FromSlash(tc.helperINI))
				relative, err := filepath.Rel(
					filepath.Dir(helperPath),
					filepath.Join(dir, filepath.FromSlash(colorFile)),
				)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(helperPath), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(
					helperPath,
					[]byte(
						fmt.Sprintf(
							"namespace = %s\n[ResourceBodyLightMap]\nfilename = %s\n",
							tc.helperNamespace,
							relative,
						),
					),
					0o600,
				); err != nil {
					t.Fatal(err)
				}
				helperResource = ""
			}
			marker := "global $required_wwmi_version = 0.77"
			vertexBindings := "vb1 = ResourceVector\nvb2 = ResourceTc"
			resources := viewerBodyResources + `
[ResourceVector]
filename = vector.buf
format = DXGI_FORMAT_R8G8B8A8_SNORM
stride = 8
`
			if tc.nonWWMI {
				marker = ""
				vertexBindings = "vb1 = ResourceTc"
				resources = viewerBodyResources
			} else if err := os.WriteFile(filepath.Join(dir, "vector.buf"), make([]byte, 8*8), 0o600); err != nil {
				t.Fatal(err)
			}
			result := loadViewerMod(t, dir, fmt.Sprintf(`[Constants]
%s
global persist $skin = 0
[TextureOverrideComponent0]
ib = ResourceBodyIB
vb0 = ResourcePos
%s
%s
drawindexed = 3, 0, 0
%s
[ResourceTexture0]
filename = %s
[ResourceTexture1]
filename = %s
; [ResourceUnusedColor]
; filename = %s
%s
`, marker, vertexBindings, tc.binding, resources, maskFile, variantFile, colorFile, helperResource))
			if len(result.Meshes) != 1 {
				t.Fatalf("meshes = %d, want 1", len(result.Meshes))
			}
			mesh := result.Meshes[0]
			if key := "diffuse::" + tc.want; texKey(mesh) != key {
				t.Fatalf("diffuse = %q, want %q", texKey(mesh), key)
			}
			if tc.variants {
				if len(mesh.TextureVariants) != 2 || mesh.TextureVariants[1].TexKey != "diffuse::"+variantFile {
					t.Fatalf("texture variants = %+v, want both conditional bindings", mesh.TextureVariants)
				}
			}
		})
	}
}

func TestLoadModViewerBindsWWMIDumpDiffuseFromSiblingTextureINI(t *testing.T) {
	const (
		sharedFile    = "Textures/Components-0-1 t=11111111.dds"
		dedicatedFile = "Textures/Components-0 t=22222222.dds"
	)
	dir := t.TempDir()
	pixels := make([]color.NRGBA, 16*16)
	for i := range pixels {
		shade := uint8(i % 128)
		pixels[i] = color.NRGBA{R: 100 + shade, G: 110 + shade, B: 120 + shade, A: 255}
	}
	writeTextureFile(t, dir, sharedFile, encodeWwmiUncompressedDDS(16, 16, pixels))
	writeTextureFile(t, dir, dedicatedFile, encodeWwmiUncompressedDDS(16, 16, pixels))
	writeTextureFile(t, dir, "vector.buf", make([]byte, 8*8))

	// Both INIs declare ResourceTexture0, as 3DMigoto scopes section names per INI.
	writeTextureFile(t, dir, "tex.ini", []byte(`[ResourceTexture0]
filename = `+dedicatedFile+`
[TextureOverrideTexture0]
hash = 22222222
this = ResourceTexture0
`))
	result := loadViewerMod(t, dir, `[Constants]
global $required_wwmi_version = 0.77
[TextureOverrideComponent0]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceVector
vb2 = ResourceTc
drawindexed = 3, 0, 0
`+viewerBodyResources+`
[ResourceVector]
filename = vector.buf
format = DXGI_FORMAT_R8G8B8A8_SNORM
stride = 8
[ResourceTexture0]
filename = `+sharedFile+`
[TextureOverrideTexture0]
hash = 11111111
this = ResourceTexture0
`)
	if len(result.Meshes) != 1 {
		t.Fatalf("meshes = %d, want 1", len(result.Meshes))
	}
	if key := "diffuse::" + dedicatedFile; texKey(result.Meshes[0]) != key {
		t.Fatalf("diffuse = %q, want %q", texKey(result.Meshes[0]), key)
	}
	if _, ok := result.Textures["diffuse::"+dedicatedFile]; !ok {
		t.Fatalf("textures = %v, want the sibling dump texture", result.Textures)
	}
}

func TestLoadModViewerDoesNotBindWWMIDumpOntoNonComponentMesh(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Textures/Components-3 t=beef001b.png", encodeColorPNG(16, 16))
	result := loadViewerMod(t, dir, `[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceBodyIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceTexture0]
filename = Textures/Components-3 t=beef001b.png
[TextureOverrideTexture0]
hash = beef0011
this = ResourceTexture0
`)
	if len(result.Meshes) != 1 || texKey(result.Meshes[0]) != "" {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
}

func TestLoadModViewerBindsEFMIUnderscoreComponentDumpTextures(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Textures/Components-0 t=beef001d.png", encodeColorPNG(16, 16))
	result := loadViewerMod(t, dir, `[TextureOverride_Component0]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
drawindexed = 3, 0, 0
[ResourcePositionBuffer]
filename = pos.buf
stride = 40
[ResourceTexCoordBuffer]
filename = tc.buf
stride = 20
[ResourceIndexBuffer]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[Resource_Texture0]
filename = Textures/Components-0 t=beef001d.png
[TextureOverride_Texture0]
hash = beef000f
this = Resource_Texture0
`)
	meshes := meshesNamed(result, "_Component0")
	if len(meshes) < 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range meshes {
		if !strings.Contains(texKey(mesh), "Components-0") {
			t.Fatalf("texKey = %q", texKey(mesh))
		}
	}
}

func TestLoadModViewerBindsEFMIEntryPointComponentDumpTextures(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Textures/Components-0 t=beef001d.png", encodeColorPNG(16, 16))
	result := loadViewerMod(t, dir, `[TextureOverride_EntryPoint_Component0]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
drawindexed = 3, 0, 0
[ResourcePositionBuffer]
filename = pos.buf
stride = 40
[ResourceTexCoordBuffer]
filename = tc.buf
stride = 20
[ResourceIndexBuffer]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[Resource_Texture0]
filename = Textures/Components-0 t=beef001d.png
[TextureOverride_Texture0]
hash = beef000f
this = Resource_Texture0
`)
	meshes := meshesNamed(result, "_EntryPoint_Component0")
	if len(meshes) < 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range meshes {
		if !strings.Contains(texKey(mesh), "Components-0") {
			t.Fatalf("texKey = %q", texKey(mesh))
		}
	}
}

func TestLoadModViewerBindsDumpWhenAuthoredDiffuseHasNoFile(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Textures/Components-4 t=beef001d.png", encodeColorPNG(16, 16))
	result := loadViewerMod(t, dir, `[TextureOverride_Component4]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
ps-t18 = ResourceFaceDiffuseBlended
drawindexed = 3, 0, 0
[ResourcePositionBuffer]
filename = pos.buf
stride = 40
[ResourceTexCoordBuffer]
filename = tc.buf
stride = 20
[ResourceIndexBuffer]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceFaceDiffuseBlended]
type = Texture2D
format = R8G8B8A8_UNORM
mode = uav
[Resource_Texture0]
filename = Textures/Components-4 t=beef001d.png
`)
	meshes := meshesNamed(result, "_Component4")
	if len(meshes) < 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range meshes {
		if !strings.Contains(texKey(mesh), "Components-4") {
			t.Fatalf("texKey = %q", texKey(mesh))
		}
	}
}

func TestLoadModViewerBindsWWMIPsT0ResourcesWithoutDiffuseName(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Textures/Components-3 t=beef001e.png", encodeColorPNG(32, 32))
	writeTextureFile(t, dir, "Textures/Components-3 t=beef001c.png", encodeColorPNG(16, 16))
	writeTextureFile(t, dir, "Textures/Components-3 t=beef001cA.png", encodeColorPNG(16, 16))
	result := loadViewerMod(t, dir, `[Constants]
global persist $socks = 0
[KeySocks]
type = cycle
$socks = 0, 1
[TextureOverrideComponent3]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
if $socks == 0
ps-t0 = ResourceTexture35
ps-t3 = ResourceTexture32
endif
if $socks == 1
ps-t0 = ResourceTexture35A
ps-t3 = ResourceTexture32
endif
drawindexed = 3, 0, 0
[ResourcePositionBuffer]
filename = pos.buf
stride = 40
[ResourceTexCoordBuffer]
filename = tc.buf
stride = 20
[ResourceIndexBuffer]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceTexture32]
filename = Textures/Components-3 t=beef001e.png
[ResourceTexture35]
filename = Textures/Components-3 t=beef001c.png
[ResourceTexture35A]
filename = Textures/Components-3 t=beef001cA.png
`)
	if len(result.Meshes) < 1 {
		t.Fatal(result.Meshes)
	}
	for _, mesh := range result.Meshes {
		if !strings.Contains(texKey(mesh), "beef001c") || strings.Contains(texKey(mesh), "beef001e") {
			t.Fatalf("texKey = %q variants=%#v", texKey(mesh), mesh.TextureVariants)
		}
	}
	foundA, foundB := false, false
	for _, variant := range result.Meshes[0].TextureVariants {
		if strings.Contains(variant.TexKey, "beef001cA.png") {
			foundA = true
		}
		if strings.Contains(variant.TexKey, "beef001c.png") {
			foundB = true
		}
	}
	if !foundA || !foundB {
		t.Fatalf("variants = %#v", result.Meshes[0].TextureVariants)
	}
}

func TestLoadModViewerWWMIMaterialLayout(t *testing.T) {
	t.Parallel()
	dds := encodeWwmiBC1MipDDS(t, 4, 4, make([]color.NRGBA, 16))
	for _, test := range []struct {
		name, file string
		data       []byte
		ftm        bool
	}{
		{"packed DDS", "Body_FTM.dds", dds, true},
		{"converted image", "Body_ftm.png", encodeTinyPNG(), true},
		{"legacy material", "Body_TM.dds", dds, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeTextureFile(t, dir, test.file, test.data)
			result := loadViewerMod(t, dir, `[Constants]
global $required_wwmi_version = 1
[TextureOverrideComponent0]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
Resource\WWMI\MaterialMap = ref ResourceMask
drawindexed = 3, 0, 0
[ResourceMask]
filename = `+test.file+"\n"+viewerBodyResources)
			_, states := EvaluateViewerState(result, nil, "")
			if len(states) != 1 || states[0].MaterialMapKey == "" {
				t.Fatalf("missing material binding in %v", states)
			}
			texture, ok := result.Textures[states[0].MaterialMapKey]
			if !ok || texture.WWMIFTM != test.ftm {
				t.Errorf("%s loaded=%t FTM=%t, want FTM=%t", test.file, ok, texture.WWMIFTM, test.ftm)
			}
		})
	}
}

func TestLoadModViewerPrefersWWMISRGBSlotsOverHelperMaps(t *testing.T) {
	t.Parallel()
	colors := make([]color.NRGBA, 64)
	helper := make([]color.NRGBA, 64)
	primary := make([]color.NRGBA, 64)
	for index := range colors {
		colors[index] = color.NRGBA{R: uint8(32 + index%8*20), G: uint8(32 + index/8*20), B: 90, A: 255}
		helper[index] = color.NRGBA{R: uint8(128 + index%8*16), B: uint8(80 + index/8*10), A: 255}
		primary[index] = colors[index]
		if index%2 == 0 {
			primary[index] = color.NRGBA{G: 255, A: 255}
		}
	}
	srgb := encodeWwmiBC1MipDDS(t, 8, 8, colors)
	primarySRGB := encodeWwmiBC1MipDDS(t, 8, 8, primary)
	linear := append([]byte(nil), srgb...)
	binary.LittleEndian.PutUint32(linear[128:132], 71)
	for _, tt := range []struct {
		name        string
		ps0         string
		want        string
		onlyMask    bool
		partialSlot bool
	}{
		{name: "legacy packed hair map", ps0: "ResourceA0", want: "color"},
		{name: "linear map before shared dump", ps0: "ResourceA3", want: "color"},
		{name: "missing ps-t0 with primary mask", want: "color"},
		{name: "primary mask with unbound color dump", want: "shared", onlyMask: true},
		{name: "conditional slot preserves default dump", want: "color", partialSlot: true},
		{name: "valid legacy diffuse", ps0: "ResourceA4", want: "legacy"},
		{name: "authored diffuse", ps0: "ResourceAuthoredDiffuse", want: "helper"},
		{name: "primary mask at ps-t0", ps0: "ResourceA1", want: "color"},
		{name: "primary mask at ps-t0 without rival", ps0: "ResourceA1", want: "primary", onlyMask: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeTextureFile(t, dir, "Textures/helper.dds", encodeWwmiUncompressedDDS(8, 8, helper))
			writeTextureFile(t, dir, "Textures/legacy.dds", encodeWwmiUncompressedDDS(8, 8, colors))
			writeTextureFile(t, dir, "Textures/linear.dds", linear)
			writeTextureFile(t, dir, "Textures/primary.dds", primarySRGB)
			writeTextureFile(t, dir, "Textures/color0.dds", srgb)
			writeTextureFile(t, dir, "Textures/color1.dds", srgb)
			writeTextureFile(t, dir, "Textures/Components-2-6 t=beef0012.png", encodeColorPNG(32, 32))
			ps0 := ""
			if tt.ps0 != "" {
				ps0 = "ps-t0 = ref " + tt.ps0 + "\n"
			}
			colorSlots := `if $skin == 0
ps-t2 = ref ResourceA2
else
ps-t2 = ref ResourceB2
endif
`
			if tt.onlyMask {
				colorSlots = ""
			}
			if tt.partialSlot {
				colorSlots = "if $skin == 1\nps-t2 = ref ResourceB2\nendif\n"
			}
			result := loadViewerMod(t, dir, `[Constants]
global persist $skin = 0
[KeySkin]
type = cycle
$skin = 0, 1
[TextureOverrideComponent2]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
`+ps0+`ps-t1 = ref ResourceA1
`+colorSlots+`drawindexed = 3, 0, 0
[ResourceA0]
filename = Textures/helper.dds
[ResourceA1]
filename = Textures/primary.dds
[ResourceA2]
filename = Textures/color0.dds
[ResourceB2]
filename = Textures/color1.dds
[ResourceA3]
filename = Textures/linear.dds
[ResourceA4]
filename = Textures/legacy.dds
[ResourceAuthoredDiffuse]
filename = Textures/helper.dds
[ResourceShared]
filename = Textures/Components-2-6 t=beef0012.png
`+viewerBodyResources)
			if len(result.Meshes) != 1 {
				t.Fatalf("meshes = %d, want 1", len(result.Meshes))
			}
			mesh := result.Meshes[0]
			for _, state := range []string{"0", "1"} {
				want := "diffuse::Textures/" + tt.want + ".dds"
				if tt.want == "color" {
					want = "diffuse::Textures/color" + state + ".dds"
				}
				if tt.want == "shared" || tt.partialSlot && state == "0" {
					want = "diffuse::Textures/Components-2-6 t=beef0012.png"
				}
				got := viewerEvalResolveTexture(mesh.TextureVariants, mesh.TexKey, map[string]any{"skin": state})
				if got != want {
					t.Errorf("skin=%s texture = %q, want %q", state, got, want)
				}
			}
		})
	}
}

func TestLoadModViewerKeepsResourcesNamedOnlyByNonASCIISuffix(t *testing.T) {
	t.Parallel()
	colors := make([]color.NRGBA, 64)
	for index := range colors {
		colors[index] = color.NRGBA{R: uint8(32 + index%8*20), G: uint8(32 + index/8*20), B: 90, A: 255}
	}
	srgb := encodeWwmiBC1MipDDS(t, 8, 8, colors)
	linear := append([]byte(nil), srgb...)
	binary.LittleEndian.PutUint32(linear[128:132], 71)
	dir := t.TempDir()
	writeTextureFile(t, dir, "Textures/color.dds", srgb)
	writeTextureFile(t, dir, "Textures/metal.dds", linear)
	result := loadViewerMod(t, dir, `[TextureOverrideComponent2]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
ps-t1 = ref ResourceTexture金属
ps-t2 = ref ResourceTexture颜色
drawindexed = 3, 0, 0
[ResourceTexture颜色]
filename = Textures/color.dds
[ResourceTexture金属]
filename = Textures/metal.dds
`+viewerBodyResources)
	if len(result.Meshes) != 1 {
		t.Fatalf("meshes = %d, want 1", len(result.Meshes))
	}
	mesh := result.Meshes[0]
	got := viewerEvalResolveTexture(mesh.TextureVariants, mesh.TexKey, nil)
	if want := "diffuse::Textures/color.dds"; got != want {
		t.Errorf("texture = %q, want %q", got, want)
	}
}

func TestLoadModViewerBindsSharedWWMIComponentDumps(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Textures/Components-0-1-2-3-4-5 t=beef0012.png", encodeColorPNG(16, 16))
	result := loadViewerMod(t, dir, `[TextureOverrideComponent5]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
drawindexed = 3, 0, 0
[ResourcePositionBuffer]
filename = pos.buf
stride = 40
[ResourceTexCoordBuffer]
filename = tc.buf
stride = 20
[ResourceIndexBuffer]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceTexture11]
filename = Textures/Components-0-1-2-3-4-5 t=beef0012.png
[TextureOverrideTexture11]
hash = beef0012
this = ResourceTexture11
`)
	if len(result.Meshes) < 1 {
		t.Fatal(result.Meshes)
	}
	for _, mesh := range result.Meshes {
		if !strings.Contains(texKey(mesh), "beef0012.png") {
			t.Fatalf("texKey = %q", texKey(mesh))
		}
	}
}

const viewerZZMIFilters = `
[FilterXXMIDHash1]
match_format = BC7_UNORM_SRGB
[FilterXXMIDHash2]
match_format = R8G8B8A8_UNORM
[FilterXXMIDHash3]
match_format = BC6H_UF16
[FilterXXMIDHash4]
match_format = BC6H_UF16
`

const viewerFilterResources = `
[ResourceA]
filename = A.dds
[ResourceB]
filename = B.dds
[ResourceC]
filename = C.dds
[ResourceD]
filename = D.dds
`

const viewerFilterBindings = `ps-t[FilterXXMIDHash1] = ref ResourceA
ps-t[FilterXXMIDHash2] = ref ResourceB
ps-t[FilterXXMIDHash3] = ref ResourceC
ps-t[FilterXXMIDHash4] = ref ResourceD
`

func TestLoadModViewerFilterBindingsWithoutWWMI(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "A1.dds", encodeWwmiColorDDS(32))
	writeTextureFile(t, dir, "B1.dds", encodeWwmiColorDDS(64))
	const ini = viewerBodyResources + `
[TextureOverrideBodyVertexLimitRaise]
hash = 12345678
override_vertex_count = 8
[TextureOverrideBodyA]
hash = beef000d
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
ps-t[FilterXXMIDHash1] = ref Resourcems1
pre ps-t[FilterXXMIDHash2] = ref Resourcefx1
ps-t[FilterXXMIDHash4] = ref Resourcegg1
ps-t[FilterXXMIDHash3] = ref Resourcegz1
drawindexed = 3, 0, 0
[Resourcems1]
filename = A1.dds
[Resourcefx1]
filename = B1.dds
[FilterXXMIDHash1]
match_format = BC7_UNORM_SRGB
[FilterXXMIDHash2]
match_format = R8G8B8A8_UNORM
`
	result := loadViewerMod(t, dir, ini)
	if len(result.Meshes) != 1 {
		t.Fatalf("got %d meshes, want 1", len(result.Meshes))
	}
	if got := texKey(result.Meshes[0]); got != "diffuse::A1.dds" {
		t.Fatalf("got %q, want diffuse::A1.dds", got)
	}

	writeTextureFile(t, dir, "C1.dds", encodeWwmiColorDDS(16))
	writeTextureFile(t, dir, "D1.dds", encodeWwmiColorDDS(16))
	result = loadViewerMod(t, dir, ini+`
[Resourcegz1]
filename = C1.dds
[Resourcegg1]
filename = D1.dds
[FilterXXMIDHash3]
match_format = BC6H_UF16
[FilterXXMIDHash4]
match_format = BC6H_UF16
`)
	_, states := EvaluateViewerState(result, nil, "")
	if len(states) != 1 {
		t.Fatalf("got %d mesh states, want 1", len(states))
	}
	state := states[0]
	if state.TexKey != "diffuse::A1.dds" || state.NormalMapKey != "normal_map::B1.dds" ||
		state.LightMapKey != "light_map::C1.dds" || state.MaterialMapKey != "material_map::D1.dds" {
		t.Errorf("filtered material = %+v", state)
	}
	if result.MaterialProfile != modelViewerZZMIProfile || !result.NormalXYReconstruct {
		t.Errorf("profile = %q, reconstruct = %t", result.MaterialProfile, result.NormalXYReconstruct)
	}
}

func TestLoadModViewerFilterGroupSources(t *testing.T) {
	const body = viewerBodyResources + `
[TextureOverrideBodyVertexLimitRaise]
override_vertex_count = 8
[TextureOverrideBodyA]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
`
	const draw = "drawindexed = 3, 0, 0\n"
	const local = viewerFilterBindings + draw + viewerFilterResources + viewerZZMIFilters
	const zzmi = "[CommandListTextures]\nrun = CommandListSkinTexture\n"
	const imported = `run = CommandList\Other\Maps
` + draw
	const other = "namespace = Other\n[CommandListMaps]\n" + viewerFilterBindings + viewerFilterResources + viewerZZMIFilters
	const mixed = body + "ps-t[FilterXXMIDHash2] = ref ResourceExtra\n" + imported + viewerZZMIFilters + `
[ResourceExtra]
filename = D.dds
`
	named := body + strings.ReplaceAll(local, "ResourceA", "ResourceBodyDiffuse")
	for _, tc := range []struct{ name, ini, foreign string }{
		{"named diffuse", named, ""},
		{"known ZZMI with named diffuse", named + zzmi, ""},
		{"named normal", body + strings.ReplaceAll(local, "ResourceB", "ResourceCoatNormalMap"), ""},
		{"imported group", body + imported, other},
		{"local and imported numbers", mixed, other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.foreign != "" {
				writeTextureFile(t, dir, "other.ini", []byte(tc.foreign))
			}
			for _, name := range []string{"A.dds", "B.dds", "C.dds", "D.dds"} {
				writeTextureFile(t, dir, name, encodeWwmiColorDDS(32))
			}
			p := loadViewerMod(t, dir, tc.ini)
			if p.MaterialProfile != modelViewerZZMIProfile || p.UpAxis != ZUp || !p.NormalXYReconstruct {
				t.Errorf("profile %q axis %q reconstruct %t", p.MaterialProfile, p.UpAxis, p.NormalXYReconstruct)
			}
			_, states := EvaluateViewerState(p, nil, "")
			if len(states) != 1 {
				t.Fatalf("got %d mesh states, want 1", len(states))
			}
			s := states[0]
			if s.TexKey != "diffuse::A.dds" || s.NormalMapKey != "normal_map::B.dds" ||
				s.LightMapKey != "light_map::C.dds" || s.MaterialMapKey != "material_map::D.dds" {
				t.Errorf("maps = %q %q %q %q", s.TexKey, s.NormalMapKey, s.LightMapKey, s.MaterialMapKey)
			}
		})
	}
}

func TestLoadModViewerFilterProfile(t *testing.T) {
	const body = viewerBodyResources + viewerFilterResources + `
[Constants]
global persist $style = 0
[KeyStyle]
key = K
type = cycle
$style = 0, 1
[TextureOverrideBodyVertexLimitRaise]
override_vertex_count = 8
[TextureOverrideBodyA]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
`
	const blend = `[TextureOverrideBodyBlend]
handling = skip
vb1 = ResourceBodyBlend
`
	const split = `if $style == 0
ps-t[FilterXXMIDHash1] = ref ResourceA
ps-t[FilterXXMIDHash2] = ref ResourceB
else
ps-t[FilterXXMIDHash3] = ref ResourceC
ps-t[FilterXXMIDHash4] = ref ResourceD
endif
`
	for _, tc := range []struct {
		name, slots, markers, other string
		profile                     ModelViewerMaterialProfile
		axis                        UpAxis
	}{
		{"unused", "", "", "", modelViewerGIMIProfile, ""},
		{"mutually exclusive", split, "", "", modelViewerGIMIProfile, ""},
		{"separate blend", viewerFilterBindings, blend, "", modelViewerGIMIProfile, YUp},
		{"head blend", "", strings.ReplaceAll(blend, "Body", "Head"), "", modelViewerSRMIProfile, YUp},
		{"other INI", viewerFilterBindings, "", viewerZZMIFilters, modelViewerGIMIProfile, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"A.dds", "B.dds", "C.dds", "D.dds"} {
				writeTextureFile(t, dir, name, encodeWwmiColorDDS(16))
			}
			ini := body + tc.slots + "drawindexed = 3, 0, 0\n" + tc.markers
			if tc.other != "" {
				writeTextureFile(t, dir, "other.ini", []byte(tc.other))
			} else {
				ini += viewerZZMIFilters
			}
			p := loadViewerMod(t, dir, ini)
			if p.MaterialProfile != tc.profile || p.UpAxis != tc.axis || p.NormalXYReconstruct {
				t.Fatalf(
					"profile %q axis %q reconstruct %t, want %q %q false",
					p.MaterialProfile,
					p.UpAxis,
					p.NormalXYReconstruct,
					tc.profile,
					tc.axis,
				)
			}
		})
	}
}

func TestLoadModViewerFilterGroups(t *testing.T) {
	const ini = viewerBodyResources + viewerZZMIFilters + viewerFilterResources + `
[FilterXXMIDHash5]
match_format = BC7_UNORM_SRGB
[FilterXXMIDHash6]
match_format = R8G8B8A8_UNORM
[FilterXXMIDHash7]
match_format = BC6H_UF16
[FilterXXMIDHash8]
match_format = BC6H_UF16
[CommandListTextures]
Resource\ZZMI\Diffuse = ref ResourceA
[Constants]
global persist $style = 0
[KeyStyle]
key = K
type = cycle
$style = 0, 1
[ResourceCoatNormalMap]
filename = coat-n.dds
[TextureOverrideBodyA]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
%s
ps-t[FilterXXMIDHash2] = ref ResourceB
ps-t[FilterXXMIDHash6] = ref ResourceC
drawindexed = 3, 0, 0
`
	const primary = "ps-t[FilterXXMIDHash1] = ref ResourceA\n"
	for _, tc := range []struct {
		name, slots string
		normals     []string
	}{
		{"unrelated normal", primary, []string{"B.dds"}},
		{"explicit normal", primary + "ps-t1 = ResourceCoatNormalMap", []string{"coat-n.dds"}},
		{"competing group", primary + "ps-t[FilterXXMIDHash5] = ref ResourceD", []string{"B.dds"}},
		{"shared color", `if $style == 0
ps-t[FilterXXMIDHash1] = ref ResourceA
else
ps-t[FilterXXMIDHash5] = ref ResourceA
endif`, []string{"B.dds", "C.dds"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"B.dds", "C.dds", "D.dds", "coat-n.dds"} {
				writeTextureFile(t, dir, name, encodeWwmiColorDDS(16))
			}
			writeTextureFile(t, dir, "A.dds", encodeWwmiColorDDS(32))
			p := loadViewerMod(t, dir, fmt.Sprintf(ini, tc.slots))
			for style, normal := range tc.normals {
				_, states := EvaluateViewerState(p, map[string]any{"style": style}, "")
				if len(states) != 1 || states[0].TexKey != "diffuse::A.dds" ||
					states[0].NormalMapKey != "normal_map::"+normal {
					t.Fatalf("style %d: want A.dds with %s, got %+v", style, normal, states)
				}
			}
		})
	}
}

func TestLoadModViewerFilterPreservesDump(t *testing.T) {
	const file = "Textures/Components-2 t=11111111.dds"
	const ini = viewerBodyResources + `
[TextureOverrideBodyVertexLimitRaise]
override_vertex_count = 8
[TextureOverrideComponent2]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
ps-t[FilterMask] = ref %s
drawindexed = 3, 0, 0
[FilterMask]
match_format = %s
[ResourceAux]
filename = helper.dds
[ResourceA]
filename = ` + file
	for _, tc := range []struct{ name, resource, format string }{
		{"larger helper", "ResourceAux", "R8G8B8A8_UNORM"},
		{"larger color", "ResourceAux", "BC7_UNORM_SRGB"},
		{"same dump", "ResourceA", "R8G8B8A8_UNORM"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTextureFile(t, dir, file, encodeWwmiColorDDS(32))
			writeTextureFile(t, dir, "helper.dds", encodeWwmiColorDDS(64))
			p := loadViewerMod(t, dir, fmt.Sprintf(ini, tc.resource, tc.format))
			if len(p.Meshes) != 1 || texKey(p.Meshes[0]) != "diffuse::"+file {
				t.Fatalf("want %s, got %+v", file, p.Textures)
			}
		})
	}
}

func TestLoadModViewerWWMIFilterBindings(t *testing.T) {
	const setup = `[Constants]
global $required_wwmi_version = 1
global persist $style = 0
[KeyStyle]
key = K
type = cycle
$style = 0, 1, 2
[FilterA_B]
match_format = BC7_UNORM_SRGB
[FilterAB]
match_format = BC1_UNORM
[FilterSecond]
match_format = BC7_UNORM_SRGB
[ResourceA]
filename = Textures/Components-2 t=11111111.dds
[ResourceB]
filename = Textures/alternate.dds
[ResourceC]
filename = Textures/helper.dds
[ResourceMissing]
filename = Textures/missing.dds
[ResourcePalette]
filename = Textures/palette.dds
[CommandListChange]
if $style == 1
    ps-t[FilterA_B] = ref ResourceB
elif $style == 2
    ps-t[FilterA_B] = null
endif
[TextureOverrideComponent2]
hash = beef000d
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
`
	const draw = "\ndrawindexed = 3, 0, 0"
	const fallback = "Textures/Components-2 t=22222222.dds"
	const primary = "diffuse::Textures/Components-2 t=11111111.dds"
	const alternate = "diffuse::Textures/alternate.dds"
	const shared = "diffuse::" + fallback
	for _, tc := range []struct {
		name, bindings string
		fallback       bool
		want           []string
	}{
		{"replace and clear", `pre ps-t[filtera_b] = ref ResourceA
run = CommandListChange
ps-t[FilterAB] = ref ResourceC` + draw, true, []string{primary, alternate, shared, primary}},
		{"conditional only", `if $style == 1
    ps-t[FilterA_B] = ref ResourceA
endif` + draw, false, []string{"", primary, ""}},
		{"undefined filter", "ps-t[FilterUnknown] = ResourceB" + draw, false, []string{alternate}},
		{"inactive painted rival", `ps-t[FilterUnknown] = ResourcePalette
if $style == 1
    ps-t[FilterSecond] = ResourceB
endif` + draw, false, []string{"diffuse::Textures/palette.dds", alternate}},
		{"ambiguous", "ps-t[FilterA_B] = ResourceA\nps-t[FilterSecond] = ResourceB" + draw, true, []string{shared}},
		{"explicit", "ps-t[FilterA_B] = ResourceA\nps-t0 = ResourceB" + draw, true, []string{alternate}},
		{"helper and missing", "ps-t[FilterAB] = ResourceC\nps-t[FilterA_B] = ResourceMissing" + draw, true, []string{shared}},
		{"foreign filter", `ps-t[FilterA_B] = ResourceA
run = CommandList\Other\Maps` + draw, true, []string{primary}},
		{"merged draws", `if $style == 0
    ps-t[FilterA_B] = ResourceA
    drawindexed = 3, 0, 0
else
    ps-t[FilterA_B] = ResourceB
    drawindexed = 3, 0, 0
endif`, true, []string{primary, alternate}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTextureFile(t, dir, "Textures/Components-2 t=11111111.dds", encodeWwmiColorDDS(32))
			writeTextureFile(t, dir, "Textures/alternate.dds", encodeWwmiColorDDS(40))
			writeTextureFile(t, dir, "Textures/helper.dds", efmiSolidDDS(32, color.NRGBA{R: 255, A: 255}))
			pixels := make([]color.NRGBA, 36*36)
			for j := range pixels {
				pixels[j] = color.NRGBA{R: uint8(j % 3 * 80), G: 40, B: 40, A: 255}
			}
			writeTextureFile(t, dir, "Textures/palette.dds", efmiDX10DDS(36, efmiDXGIBGRA8SRGB, pixels))
			writeTextureFile(t, dir, "other.ini", []byte(`namespace = Other
[FilterA_B]
match_format = BC1_UNORM
[CommandListMaps]
ps-t[FilterA_B] = ResourceC
[ResourceC]
filename = Textures/helper.dds`))
			ini := viewerBodyResources + setup + tc.bindings
			if tc.fallback {
				writeTextureFile(t, dir, fallback, encodeWwmiColorDDS(64))
				ini += "\n[ResourceShared]\nfilename = " + fallback
			}
			result := loadViewerMod(t, dir, ini)
			for i, want := range tc.want {
				state := evaluateViewerTransport(result, map[string]any{"mod::style": i % 3})
				if len(state.Meshes) != 1 || !state.Meshes[0].Visible {
					t.Fatalf("style %d: meshes = %+v", i%3, state.Meshes)
				}
				if got := state.Meshes[0].TexKey; got != want {
					t.Errorf("style %d: got %q, want %q", i%3, got, want)
				}
			}
		})
	}
}

func TestLoadModViewerDoesNotPickWWMIDumpAssignedToNonDiffusePsSlot(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Textures/Components-2 t=beef001f.png", encodeColorPNG(32, 32))
	writeTextureFile(t, dir, "Textures/Components-2 t=beef0020.png", encodeColorPNG(16, 16))
	result := loadViewerMod(t, dir, `[TextureOverrideComponent2]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
ps-t1 = ResourceTexture31
drawindexed = 3, 0, 0
[ResourcePositionBuffer]
filename = pos.buf
stride = 40
[ResourceTexCoordBuffer]
filename = tc.buf
stride = 20
[ResourceIndexBuffer]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceTexture31]
filename = Textures/Components-2 t=beef001f.png
[ResourceTextureOther]
filename = Textures/Components-2 t=beef0020.png
`)
	if len(result.Meshes) < 1 {
		t.Fatal(result.Meshes)
	}
	for _, mesh := range result.Meshes {
		if !strings.Contains(texKey(mesh), "beef0020.png") || strings.Contains(texKey(mesh), "beef001f") {
			t.Fatalf("texKey = %q", texKey(mesh))
		}
	}
}

func TestLoadModViewerKeepsPsT0TextureOverSlotBoundWWMIDump(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Textures/Components-2 t=beef001f.png", encodeFlatPNG(32, 32))
	writeTextureFile(t, dir, "Textures/Components-2 t=beef0020.png", encodeColorPNG(32, 32))
	result := loadViewerMod(t, dir, `[TextureOverrideComponent2]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
ps-t0 = ResourceTexture31
ps-t1 = ResourceTexture32
drawindexed = 3, 0, 0
[ResourcePositionBuffer]
filename = pos.buf
stride = 40
[ResourceTexCoordBuffer]
filename = tc.buf
stride = 20
[ResourceIndexBuffer]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceTexture31]
filename = Textures/Components-2 t=beef001f.png
[ResourceTexture32]
filename = Textures/Components-2 t=beef0020.png
`)
	if len(result.Meshes) < 1 {
		t.Fatal(result.Meshes)
	}
	for _, mesh := range result.Meshes {
		if !strings.Contains(texKey(mesh), "beef001f.png") {
			t.Fatalf("texKey = %q", texKey(mesh))
		}
	}
}

func TestLoadModViewerDoesNotPickSlotBoundWWMIDumpWithHelperRole(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Textures/Components-2 t=beef001f.png", encodeColorPNG(32, 32))
	result := loadViewerMod(t, dir, `[TextureOverrideComponent2]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
ps-t1 = ResourceBodyLightMap
drawindexed = 3, 0, 0
[ResourcePositionBuffer]
filename = pos.buf
stride = 40
[ResourceTexCoordBuffer]
filename = tc.buf
stride = 20
[ResourceIndexBuffer]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceBodyLightMap]
filename = Textures/Components-2 t=beef001f.png
`)
	if len(result.Meshes) < 1 {
		t.Fatal(result.Meshes)
	}
	for _, mesh := range result.Meshes {
		if texKey(mesh) != "" {
			t.Fatalf("texKey = %q", texKey(mesh))
		}
	}
}

func TestLoadModViewerUnionsWWMINonDiffuseDumpExclusions(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Textures/Components-3 t=beef001f.png", encodeColorPNG(32, 32))
	writeTextureFile(t, dir, "Textures/Components-3 t=beef0020.png", encodeColorPNG(16, 16))
	result := loadViewerMod(t, dir, `[TextureOverrideComponent3]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
ps-t1 = ResourceTexture31
drawindexed = 3, 0, 0
[TextureOverridecomponent3]
hash = beef000e
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
drawindexed = 3, 0, 0
[ResourcePositionBuffer]
filename = pos.buf
stride = 40
[ResourceTexCoordBuffer]
filename = tc.buf
stride = 20
[ResourceIndexBuffer]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceTexture31]
filename = Textures/Components-3 t=beef001f.png
[ResourceTextureOther]
filename = Textures/Components-3 t=beef0020.png
`)
	// The two overrides draw the same buffers with the same textures, so one mesh draws both.
	if len(result.Meshes) != 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range result.Meshes {
		if !strings.Contains(texKey(mesh), "beef0020.png") || strings.Contains(texKey(mesh), "beef001f") {
			t.Fatalf("texKey = %q component=%q", texKey(mesh), mesh.Component)
		}
	}
}

func TestLoadModViewerSkipsDecodingOversizedPNGCandidates(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Textures/Components-3 t=beef001c.png", encodeOversizedPNG(8192, 8192))
	writeTextureFile(t, dir, "Textures/Components-3 t=beef001b.png", encodeColorPNG(16, 16))
	result := loadViewerMod(t, dir, `[TextureOverrideComponent3]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
ps-t0 = ResourceTexture35
drawindexed = 3, 0, 0
[ResourcePositionBuffer]
filename = pos.buf
stride = 40
[ResourceTexCoordBuffer]
filename = tc.buf
stride = 20
[ResourceIndexBuffer]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceTexture35]
filename = Textures/Components-3 t=beef001c.png
[ResourceTexture4]
filename = Textures/Components-3 t=beef001b.png
`)
	if len(result.Meshes) < 1 {
		t.Fatal(result.Meshes)
	}
	for _, mesh := range result.Meshes {
		if !strings.Contains(texKey(mesh), "beef001c.png") || strings.Contains(texKey(mesh), "beef001b") {
			t.Fatalf("texKey = %q", texKey(mesh))
		}
	}
}

func TestLoadModViewerSkipsDecodingOversizedDDSCandidates(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Textures/Components-3 t=beef001c.dds", makeDdsHeader(8192, 8192))
	writeTextureFile(t, dir, "Textures/Components-3 t=beef001b.png", encodeColorPNG(16, 16))
	result := loadViewerMod(t, dir, `[TextureOverrideComponent3]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
ps-t0 = ResourceTexture35
drawindexed = 3, 0, 0
[ResourcePositionBuffer]
filename = pos.buf
stride = 40
[ResourceTexCoordBuffer]
filename = tc.buf
stride = 20
[ResourceIndexBuffer]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceTexture35]
filename = Textures/Components-3 t=beef001c.dds
[ResourceTexture4]
filename = Textures/Components-3 t=beef001b.png
`)
	if len(result.Meshes) != 1 || texKey(result.Meshes[0]) != "" {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for key := range result.Textures {
		if strings.Contains(key, "beef001b") {
			t.Fatalf("textures = %#v", result.Textures)
		}
	}
}

func TestLoadModViewerReplacesUnnamedWWMIPsT0FlatColorMap(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Textures/Components-3 t=beef001c.png", encodeFlatPNG(16, 16))
	writeTextureFile(t, dir, "Textures/Components-3 t=beef001b.png", encodeColorPNG(16, 16))
	result := loadViewerMod(t, dir, `[TextureOverrideComponent3]
hash = beef000d
ib = ResourceIndexBuffer
vb0 = ResourcePositionBuffer
vb1 = ResourceTexCoordBuffer
ps-t0 = ResourceTexture35
drawindexed = 3, 0, 0
[ResourcePositionBuffer]
filename = pos.buf
stride = 40
[ResourceTexCoordBuffer]
filename = tc.buf
stride = 20
[ResourceIndexBuffer]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceTexture35]
filename = Textures/Components-3 t=beef001c.png
[ResourceTexture4]
filename = Textures/Components-3 t=beef001b.png
`)
	if len(result.Meshes) < 1 {
		t.Fatal(result.Meshes)
	}
	for _, mesh := range result.Meshes {
		if !strings.Contains(texKey(mesh), "beef001b.png") || strings.Contains(texKey(mesh), "beef001c") {
			t.Fatalf("texKey = %q", texKey(mesh))
		}
	}
}

func TestLoadModViewerBindsSRMIIBComponentDumpAtlas(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Texture/beef0006_1_beef0007_Hash_DiffuseMap.png", encodeTinyPNG())
	writeTextureFile(t, dir, "Texture/beef0006_1_beef0008_Hash_LightMap.png", encodeTinyPNG())
	result := loadViewerMod(t, dir, `[TextureOverride_VB_beef0006_Position]
hash = beef0006
vb0 = ResourcePos
[TextureOverride_VB_beef0006_Texcoord]
hash = beef0006
vb1 = ResourceTc
[TextureOverride_IB_beef0006__Component1]
hash = beef0006
match_first_index = 0
ib = Resource_beef0006_Component1
drawindexed = 3, 0, 0
[TextureOverride_IB_beef0006_Component2]
hash = beef0006
match_first_index = 14598
ib = Resource_beef0006_Component2
drawindexed = 3, 0, 0
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[Resource_beef0006_Component1]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[Resource_beef0006_Component2]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
[Resource_Texture_beef0007]
filename = Texture/beef0006_1_beef0007_Hash_DiffuseMap.png
[TextureOverride_beef0007]
hash = beef0007
this = Resource_Texture_beef0007
[Resource_Texture_beef0008]
filename = Texture/beef0006_1_beef0008_Hash_LightMap.png
[TextureOverride_beef0008]
hash = beef0008
this = Resource_Texture_beef0008
`)
	component1 := meshesNamed(result, "_IB_beef0006__Component1")
	component2 := meshesNamed(result, "_IB_beef0006_Component2")
	if len(component1) < 1 || len(component2) < 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range component1 {
		if !strings.Contains(texKey(mesh), "Hash_DiffuseMap") {
			t.Fatalf("component1 texKey = %q", texKey(mesh))
		}
	}
	for _, mesh := range component2 {
		if !strings.Contains(texKey(mesh), "Hash_DiffuseMap") || !strings.Contains(lightMapKey(mesh), "Hash_LightMap") {
			t.Fatalf("component2 texKey=%q light=%q", texKey(mesh), lightMapKey(mesh))
		}
	}
}

// DBMT mods may rename the IB override and keep the hash replacements in a texture-only INI beside it; the dump
// file names and the override's hash still tie them together.
func TestLoadModViewerBindsIBComponentDumpFromTextureINI(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Texture/beef0006_1_beef0007_Hash_DiffuseMap.png", encodeTinyPNG())
	writeTextureFile(t, dir, "Texture/beef0006_1_beef0008_Hash_LightMap.png", encodeTinyPNG())
	writeTextureFile(t, dir, "textures.ini", []byte(`[Resource_Texture_beef0007]
filename = Texture/beef0006_1_beef0007_Hash_DiffuseMap.png
[TextureOverride_beef0007]
hash = beef0007
this = Resource_Texture_beef0007
[Resource_Texture_beef0008]
filename = Texture/beef0006_1_beef0008_Hash_LightMap.png
[TextureOverride_beef0008]
hash = beef0008
this = Resource_Texture_beef0008
`))
	// An sRGB texture at a numbered slot is what the slot binder takes for a diffuse when nothing else names one.
	const bc7SRGB = 99
	writeTextureFile(t, dir, "Texture/T9.dds", encodeDX10HeaderDDS(8192, 8192, bc7SRGB))
	result := loadViewerMod(t, dir, `[TextureOverride_IB_Body_Component1]
hash = beef0006
match_first_index = 0
ib = Resource_beef0006_Component1
vb0 = ResourcePos
vb1 = ResourceTc
ps-t9 = ResourceT9
drawindexed = 3, 0, 0
[TextureOverrideHair]
hash = beef0006
match_first_index = 3
ib = ResourceHairIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceT9]
filename = Texture/T9.dds
[Resource_beef0006_Component1]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceHairIB]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
`)
	if len(result.Meshes) != 2 {
		t.Fatalf("mesh count %d, want 2", len(result.Meshes))
	}
	for _, mesh := range result.Meshes {
		// The dump index comes from the component name, so a part named otherwise is left to the other binders.
		hair := strings.Contains(mesh.ID, "hair")
		if strings.Contains(texKey(mesh), "beef0007_Hash_DiffuseMap") == hair ||
			strings.Contains(lightMapKey(mesh), "beef0008_Hash_LightMap") == hair {
			t.Errorf("%s: texKey=%q light=%q", mesh.ID, texKey(mesh), lightMapKey(mesh))
		}
	}
}

func TestLoadModViewerDoesNotShareDistinctIBComponentDumpAtlases(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Texture/beef0006_1_aaaaaaa1_Hash_DiffuseMap.png", encodeTinyPNG())
	writeTextureFile(t, dir, "Texture/beef0006_2_aaaaaaa2_Hash_DiffuseMap.png", encodeTinyPNG2x2())
	result := loadViewerMod(t, dir, `[TextureOverride_VB_beef0006_Position]
hash = beef0006
vb0 = ResourcePos
[TextureOverride_VB_beef0006_Texcoord]
hash = beef0006
vb1 = ResourceTc
[TextureOverride_IB_beef0006_Component1]
hash = beef0006
ib = Resource_beef0006_Component1
drawindexed = 3, 0, 0
[TextureOverride_IB_beef0006_Component2]
hash = beef0006
ib = Resource_beef0006_Component2
drawindexed = 3, 0, 0
[TextureOverride_IB_beef0006_Component3]
hash = beef0006
ib = Resource_beef0006_Component3
drawindexed = 3, 0, 0
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[Resource_beef0006_Component1]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[Resource_beef0006_Component2]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
[Resource_beef0006_Component3]
filename = bodyc.ib
format = DXGI_FORMAT_R32_UINT
[Resource_Texture_aaaaaaa1]
filename = Texture/beef0006_1_aaaaaaa1_Hash_DiffuseMap.png
[Resource_Texture_aaaaaaa2]
filename = Texture/beef0006_2_aaaaaaa2_Hash_DiffuseMap.png
`)
	component1 := meshesNamed(result, "_IB_beef0006_Component1")
	component2 := meshesNamed(result, "_IB_beef0006_Component2")
	component3 := meshesNamed(result, "_IB_beef0006_Component3")
	if len(component1) < 1 || len(component2) < 1 || len(component3) < 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range component1 {
		if !strings.Contains(texKey(mesh), "aaaaaaa1") {
			t.Fatalf("component1 texKey = %q", texKey(mesh))
		}
	}
	for _, mesh := range component2 {
		if !strings.Contains(texKey(mesh), "aaaaaaa2") {
			t.Fatalf("component2 texKey = %q", texKey(mesh))
		}
	}
	for _, mesh := range component3 {
		if texKey(mesh) != "" {
			t.Fatalf("component3 texKey = %q", texKey(mesh))
		}
	}
}

func TestLoadModViewerKeepsPerComponentDumpAtlasesWhenHashLeftoverExists(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Texture/beef0006_1_aaaaaaa1_Hash_DiffuseMap.png", encodeTinyPNG())
	writeTextureFile(t, dir, "Texture/beef0006_2_aaaaaaa2_Hash_DiffuseMap.png", encodeTinyPNG2x2())
	writeTextureFile(t, dir, "other.png", encodeTinyPNG())
	result := loadViewerMod(t, dir, `[TextureOverride_VB_beef0006_Position]
hash = beef0006
vb0 = ResourcePos
[TextureOverride_VB_beef0006_Texcoord]
hash = beef0006
vb1 = ResourceTc
[TextureOverride_IB_beef0006_Component1]
hash = beef0006
ib = Resource_beef0006_Component1
drawindexed = 3, 0, 0
[TextureOverride_IB_beef0006_Component2]
hash = beef0006
ib = Resource_beef0006_Component2
drawindexed = 3, 0, 0
[TextureOverride_IB_beef0006_Component3]
hash = beef0006
ib = Resource_beef0006_Component3
drawindexed = 3, 0, 0
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[Resource_beef0006_Component1]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[Resource_beef0006_Component2]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
[Resource_beef0006_Component3]
filename = bodyc.ib
format = DXGI_FORMAT_R32_UINT
[Resource_Texture_aaaaaaa1]
filename = Texture/beef0006_1_aaaaaaa1_Hash_DiffuseMap.png
[Resource_Texture_aaaaaaa2]
filename = Texture/beef0006_2_aaaaaaa2_Hash_DiffuseMap.png
[TextureOverride_deadbeef]
hash = deadbeef
this = ResourceOther
[ResourceOther]
filename = other.png
`)
	component1 := meshesNamed(result, "_IB_beef0006_Component1")
	component2 := meshesNamed(result, "_IB_beef0006_Component2")
	component3 := meshesNamed(result, "_IB_beef0006_Component3")
	if len(component1) < 1 || len(component2) < 1 || len(component3) < 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range component1 {
		if !strings.Contains(texKey(mesh), "aaaaaaa1") {
			t.Fatalf("component1 texKey = %q", texKey(mesh))
		}
	}
	for _, mesh := range component2 {
		if !strings.Contains(texKey(mesh), "aaaaaaa2") {
			t.Fatalf("component2 texKey = %q", texKey(mesh))
		}
	}
	for _, mesh := range component3 {
		if !strings.Contains(texKey(mesh), "other.png") {
			t.Fatalf("component3 texKey = %q", texKey(mesh))
		}
	}
}

func TestLoadModViewerDoesNotBindIBComponentDumpOntoBodyA(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "Texture/beef0006_1_beef0007_Hash_DiffuseMap.png", encodeTinyPNG())
	result := loadViewerMod(t, dir, `[TextureOverrideBodyA]
ib = ResourceBodyAIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceBodyAIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[Resource_Texture_beef0007]
filename = Texture/beef0006_1_beef0007_Hash_DiffuseMap.png
`)
	if len(result.Meshes) != 1 || texKey(result.Meshes[0]) != "" {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
}

func TestLoadModViewerBindsHashOnlyThisImagesToNamedComponentsOnlyWithoutOtherTextures(t *testing.T) {
	const components = `[TextureOverrideBodyA]
ib = ResourceBodyAIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[TextureOverrideHairA]
ib = ResourceHairAIB
vb0 = ResourcePos
vb1 = ResourceTc
%s
drawindexed = 3, 0, 0
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceBodyAIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceHairAIB]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
[ResourceHair]
filename = hair.png
[TextureOverride_deadbeef]
hash = deadbeef
this = ResourceReplacement
[ResourceReplacement]
filename = replacement.png
`
	for _, test := range []struct {
		name     string
		hairLine string
		bodyTex  string
	}{
		{name: "sole evidence", bodyTex: "replacement.png"},
		{name: "auxiliary filter", hairLine: "ps-t[FilterMask] = ref ResourceAux", bodyTex: "replacement.png"},
		{name: "rejected color filter", hairLine: "ps-t[FilterColor] = ref ResourceAux", bodyTex: "replacement.png"},
		{name: "other mesh textured", hairLine: "ps-t0 = ResourceHair"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTextureFile(t, dir, "hair.png", encodeTinyPNG())
			writeTextureFile(t, dir, "replacement.png", encodeTinyPNG2x2())
			writeTextureFile(t, dir, "helper.dds", efmiSolidDDS(32, color.NRGBA{R: 255, A: 255}))
			result := loadViewerMod(t, dir, fmt.Sprintf(components, test.hairLine)+`
[FilterMask]
match_format = R8G8B8A8_UNORM
[FilterColor]
match_format = BC7_UNORM_SRGB
[ResourceAux]
filename = helper.dds`)
			body := meshesNamed(result, "BodyA")
			if len(body) != 1 {
				t.Fatalf("meshes = %#v", result.Meshes)
			}
			if got := texKey(body[0]); (test.bodyTex == "") != (got == "") || !strings.Contains(got, test.bodyTex) {
				t.Fatalf("body texKey = %q, want %q", got, test.bodyTex)
			}
		})
	}
}

func TestLoadModViewerBindsHashOnlyThisImagesUsingMatchingToggleVars(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "face.png", encodeTinyPNG())
	writeTextureFile(t, dir, "bodytex.png", encodeTinyPNG2x2())
	result := loadViewerMod(t, dir, `[Constants]
global persist $eyes = 0
global persist $cloth = 0
global persist $clothcolor = 0
[KeyEyes]
type = cycle
$eyes = 0,1
[KeyCloth]
type = cycle
$cloth = 0,1
[KeyClothColor]
type = cycle
$clothcolor = 0,1
[TextureOverride_VB_aaaaaaa1_face_Position]
hash = aaaaaaa1
vb0 = ResourcePos
[TextureOverride_VB_aaaaaaa1_face_Texcoord]
hash = aaaaaaa1
vb1 = ResourceTc
[TextureOverride_VB_bbbbbbbb_body_Position]
hash = bbbbbbbb
vb0 = ResourcePos
[TextureOverride_VB_bbbbbbbb_body_Texcoord]
hash = bbbbbbbb
vb1 = ResourceTc
[TextureOverride_IB_aaaaaaa1_face_Component1]
hash = aaaaaaa1
ib = ResourceFaceIB
if $eyes == 0
drawindexed = 3, 0, 0
endif
[TextureOverride_IB_bbbbbbbb_body_Component2]
hash = bbbbbbbb
ib = ResourceBodyIB
if $cloth == 0
drawindexed = 3, 0, 0
endif
[TextureOverride_beef0009]
hash = beef0009
if $eyes == 0
this = ResourceFaceTex
endif
[TextureOverride_beef000a]
hash = beef000a
if $clothcolor == 0
this = ResourceBodyTex
endif
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceFaceIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceBodyIB]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
[ResourceFaceTex]
filename = face.png
[ResourceBodyTex]
filename = bodytex.png
`)
	face := meshesContaining(result, "face_Component1")
	body := meshesContaining(result, "body_Component2")
	if len(face) < 1 || len(body) < 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range face {
		if !strings.Contains(texKey(mesh), "face.png") {
			t.Fatalf("face texKey = %q", texKey(mesh))
		}
	}
	for _, mesh := range body {
		if !strings.Contains(texKey(mesh), "bodytex.png") {
			t.Fatalf("body texKey = %q", texKey(mesh))
		}
	}
}

func TestLoadModViewerAssignsLeftoverHashOnlyImagesToHeavierIBPartsFirst(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "weapon.png", encodeTinyPNG2x2())
	writeTextureFile(t, dir, "fire.png", encodeTinyPNG())
	result := loadViewerMod(t, dir, `[TextureOverride_VB_aaaaaaa1_weapon_Position]
hash = aaaaaaa1
vb0 = ResourcePos
[TextureOverride_VB_aaaaaaa1_weapon_Texcoord]
hash = aaaaaaa1
vb1 = ResourceTc
[TextureOverride_VB_bbbbbbbb_fire_Position]
hash = bbbbbbbb
vb0 = ResourcePos
[TextureOverride_VB_bbbbbbbb_fire_Texcoord]
hash = bbbbbbbb
vb1 = ResourceTc
[TextureOverride_IB_aaaaaaa1_weapon_Component1]
hash = aaaaaaa1
ib = ResourceWeaponIB
drawindexed = 3, 0, 0
drawindexed = 3, 0, 0
[TextureOverride_IB_bbbbbbbb_fire_Component1]
hash = bbbbbbbb
ib = ResourceFireIB
drawindexed = 3, 0, 0
[TextureOverride_beef000b]
hash = beef000b
this = ResourceWeaponTex
[TextureOverride_beef000c]
hash = beef000c
this = ResourceFireTex
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceWeaponIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceFireIB]
filename = fire.ib
format = DXGI_FORMAT_R32_UINT
[ResourceWeaponTex]
filename = weapon.png
[ResourceFireTex]
filename = fire.png
`)
	weapon := meshesContaining(result, "weapon_Component1")
	fire := meshesContaining(result, "fire_Component1")
	if len(weapon) < 1 || len(fire) < 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range weapon {
		if !strings.Contains(texKey(mesh), "weapon.png") {
			t.Fatalf("weapon texKey = %q", texKey(mesh))
		}
	}
	for _, mesh := range fire {
		if !strings.Contains(texKey(mesh), "fire.png") {
			t.Fatalf("fire texKey = %q", texKey(mesh))
		}
	}
}

func TestLoadModViewerBindsSplitZZMITextures(t *testing.T) {
	dir := t.TempDir()
	writeViewerGeometry(t, dir)
	writeTextureFile(t, dir, "body.ib", modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5}))
	for _, name := range []string{"atlas.png", "detail.png", "face.png", "alternate.png"} {
		writeTextureFile(t, dir, name, encodeTinyPNG())
	}
	writeTextureFile(t, dir, "textures.ini", []byte(`[TextureOverrideBody]
hash = 8a512b21
match_first_index = 0
Resource\ZZMI\Diffuse = ref ResourceAtlas
Resource\ZZMI\NormalMap = ref ResourceDetail
run = CommandList\ZZMI\SetTextures
[TextureOverrideOther]
hash = 8a512b21
match_first_index = 3
Resource\ZZMI\Diffuse = ref ResourceAtlas
run = CommandList\ZZMI\SetTextures
[TextureOverride0FA]
hash = b078ff22
match_first_index = 0
Resource\ZZMI\Diffuse = ref ResourceFace
run = CommandList\ZZMI\SetTextures
[ResourceAtlas]
filename = atlas.png
[ResourceDetail]
filename = detail.png
[ResourceFace]
filename = face.png
`))
	writeTextureFile(t, dir, "draws.ini", []byte(`[Constants]
global persist $color = 0
[KeyColor]
key = c
type = cycle
$color = 0,1
[TextureOverrideBody]
hash = 8a512b21
match_first_index = 0
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $color == 1
    Resource\ZZMI\Diffuse = ref ResourceAtlas
endif
run = CommandList\ZZMI\SetTextures
drawindexed = 3, 0, 0
[TextureOverrideOther]
hash = 8a512b21
match_first_index = 6
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
run = CommandList\ZZMI\SetTextures
drawindexed = 3, 3, 0
[ResourceAtlas]
filename = alternate.png
`+viewerBodyResources))

	result := loadViewerDir(t, dir).result
	for _, test := range []struct {
		name, diffuse string
		state         map[string]any
	}{
		{name: "default", diffuse: "atlas.png"},
		{name: "local override", diffuse: "alternate.png", state: map[string]any{"draws::color": 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			resolved, meshes := EvaluateViewerState(result, test.state, "")
			if face := ViewerFaceTexture(result, resolved, ""); !strings.HasSuffix(face, "face.png") {
				t.Errorf("face = %q, want face.png", face)
			}
			if len(meshes) != 2 {
				t.Fatalf("got %d meshes, want 2", len(meshes))
			}
			for index, mesh := range meshes {
				switch result.Meshes[index].Component {
				case "Body":
					if !strings.HasSuffix(mesh.TexKey, test.diffuse) ||
						!strings.HasSuffix(mesh.NormalMapKey, "detail.png") {
						t.Errorf("body textures = %q, %q, want %s, detail.png",
							mesh.TexKey, mesh.NormalMapKey, test.diffuse)
					}
				case "Other":
					if mesh.TexKey != "" {
						t.Errorf("other draw with a different first index inherited %q", mesh.TexKey)
					}
				default:
					t.Errorf("unexpected component %q", result.Meshes[index].Component)
				}
			}
		})
	}
}

const viewerSplitZZMIBody = `[TextureOverrideBody]
hash = 8a512b21
match_first_index = 0
`

const viewerSplitZZMIDraw = `ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
run = CommandList\ZZMI\SetTextures
drawindexed = 3, 0, 0
` + viewerBodyResources

const viewerSplitZZMIBodyTexture = viewerSplitZZMIBody + `Resource\ZZMI\Diffuse = ref ResourceAtlas
run = CommandList\ZZMI\SetTextures
[ResourceAtlas]
filename = atlas.png
`

func TestLoadModViewerBindsConditionalSplitZZMITextures(t *testing.T) {
	for _, test := range []struct {
		name, donorFilters, drawCount string
	}{
		{name: "exact index", donorFilters: "match_first_index = 0\n"},
		{name: "any first index"},
		{name: "any first index or count", drawCount: "match_index_count = 3\n"},
		{name: "exact first index and any count", donorFilters: "match_first_index = 0\n", drawCount: "match_index_count = 3\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			writeViewerGeometry(t, dir)
			for index, file := range []string{
				"base.png", "alternate.png", "attack.png", "local.png", "light.png", "脸A.png", "脸B.png",
			} {
				writeTextureFile(t, dir, file, encodeColorPNG(2+index, 2))
			}
			writeTextureFile(t, dir, "draw.ini", []byte(`[Constants]
global persist $color = 0
[KeyColor]
key = c
type = cycle
$color = 0,1
`+viewerSplitZZMIBody+test.drawCount+`if $color == 1
    Resource\ZZMI\Diffuse = ref ResourceAtlas
endif
`+viewerSplitZZMIDraw+`
[ResourceAtlas]
filename = local.png
`))
			writeTextureFile(t, dir, "textures.ini", []byte(`[Constants]
global persist $color = 0
global $attack = 0
[KeyColor]
key = c
type = cycle
$color = 0,1,2
[TextureOverrideBody]
hash = 8a512b21
`+test.donorFilters+`if $attack > 0
    Resource\ZZMI\Diffuse = ref ResourceAttack
else
    if $color == 0
        Resource\ZZMI\Diffuse = ref ResourceAtlas
    elif $color == 1.0 || $color == 2
        Resource\ZZMI\Diffuse = ref ResourceAlternate
    endif
endif
Resource\ZZMI\LightMap = ref ResourceLight
run = CommandList\ZZMI\SetTextures
[TextureOverride0YE脸A]
hash = b078ff22
match_first_index = 0
if $color == 0
    Resource\ZZMI\Diffuse = ref ResourceFaceA
else
    Resource\ZZMI\Diffuse = ref ResourceFaceB
endif
run = CommandList\ZZMI\SetTextures
[TextureOverride0YE脸B]
hash = b078ff23
match_first_index = 0
if $color != 0.0
    Resource\ZZMI\Diffuse = ref ResourceFaceB
else
    Resource\ZZMI\Diffuse = ref ResourceFaceA
endif
run = CommandList\ZZMI\SetTextures
[ResourceAtlas]
filename = base.png
[ResourceAlternate]
filename = alternate.png
[ResourceAttack]
filename = attack.png
[ResourceLight]
filename = light.png
[ResourceFaceA]
filename = 脸A.png
[ResourceFaceB]
filename = 脸B.png
`))

			result := loadViewerDir(t, dir).result
			for _, test := range []struct {
				drawColor, textureColor int
				diffuse                 string
				face                    string
			}{
				{0, 0, "base.png", "脸A.png"},
				{0, 1, "alternate.png", "脸B.png"},
				{0, 2, "alternate.png", "脸B.png"},
				{1, 0, "local.png", "脸A.png"},
				{1, 2, "local.png", "脸B.png"},
			} {
				resolved, states := EvaluateViewerState(result, map[string]any{
					"draw::color": test.drawColor, "textures::color": test.textureColor,
				}, "")
				if len(states) != 1 || states[0].TexKey != "diffuse::"+test.diffuse ||
					states[0].LightMapKey != "light_map::light.png" {
					t.Errorf("draw color %d, donor color %d: meshes = %+v, want %s and light.png",
						test.drawColor, test.textureColor, states, test.diffuse)
				}
				if face := ViewerFaceTexture(result, resolved, ""); face != "diffuse::"+test.face {
					t.Errorf("donor color %d: face = %q, want %s", test.textureColor, face, test.face)
				}
			}
		})
	}
}

func TestLoadModViewerBindsSplitZZMITextureViaIndirectState(t *testing.T) {
	for _, test := range []struct {
		name   string
		update string
	}{
		{"key effect", "$palette = 1\n"},
		{"present rule", `[Present]
if $mode == 1
    $palette = 1.0
else
    $palette = 0
endif
`},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			writeViewerGeometry(t, dir)
			for index, file := range []string{"base.png", "alternate.png"} {
				writeTextureFile(t, dir, file, encodeColorPNG(2+index, 2))
			}
			writeTextureFile(t, dir, "draw.ini", []byte(viewerSplitZZMIBody+viewerSplitZZMIDraw))
			writeTextureFile(t, dir, "textures.ini", []byte(`[Constants]
global persist $mode = 0
global $palette = 0
[KeyMode]
key = c
type = cycle
$mode = 0,1
`+test.update+viewerSplitZZMIBody+`if $palette == 0
    Resource\ZZMI\Diffuse = ref ResourceBase
else
    Resource\ZZMI\Diffuse = ref ResourceAlt
endif
run = CommandList\ZZMI\SetTextures
[ResourceBase]
filename = base.png
[ResourceAlt]
filename = alternate.png
`))
			result := loadViewerDir(t, dir).result
			mode := findViewerVariable(result, "textures::mode")
			if mode == nil {
				t.Fatal("missing donor mode toggle")
			}
			for _, state := range []struct {
				values map[string]any
				want   string
			}{
				{nil, "diffuse::base.png"},
				{ApplyViewerVariableSelection(result.DefaultState, *mode, 1), "diffuse::alternate.png"},
			} {
				_, meshes := EvaluateViewerState(result, state.values, "")
				if len(meshes) != 1 || meshes[0].TexKey != state.want {
					t.Errorf("meshes = %+v, want %q", meshes, state.want)
				}
			}
		})
	}
}

func TestLoadModViewerRejectsIncompleteSplitZZMITexturesInEitherINIOrder(t *testing.T) {
	const donor = `[Constants]
global persist $color = 0
[KeyColor]
type = cycle
key = c
$color = 0,1
` + viewerSplitZZMIBody + `if $color == 0
    Resource\ZZMI\Diffuse = ref ResourceSafe
else
    Resource\ZZMI\Diffuse = ref ResourceEscapes
endif
run = CommandList\ZZMI\SetTextures
[ResourceSafe]
filename = valid.png
[ResourceEscapes]
filename = ..\..\outside.png
`
	for _, files := range [][2]string{{"a-draw.ini", "b-textures.ini"}, {"b-draw.ini", "a-textures.ini"}} {
		t.Run(files[0], func(t *testing.T) {
			dir := t.TempDir()
			writeViewerGeometry(t, dir)
			writeTextureFile(t, dir, "valid.png", encodeTinyPNG())
			writeTextureFile(t, dir, files[0], []byte(viewerSplitZZMIBody+viewerSplitZZMIDraw))
			writeTextureFile(t, dir, files[1], []byte(donor))
			result := loadViewerDir(t, dir).result
			_, meshes := EvaluateViewerState(result, nil, "")
			if len(meshes) != 1 || meshes[0].TexKey != "" {
				t.Fatalf("meshes = %+v, want no diffuse from the incomplete override", meshes)
			}
		})
	}
}

func TestLoadModViewerPrefersExplicitFaceToSplitZZMIFallback(t *testing.T) {
	dir := t.TempDir()
	writeViewerGeometry(t, dir)
	for _, file := range []string{"atlas.png", "face.png", "correct.png"} {
		writeTextureFile(t, dir, file, encodeTinyPNG())
	}
	writeTextureFile(t, dir, "a-draw.ini", []byte(viewerSplitZZMIBody+viewerSplitZZMIDraw))
	writeTextureFile(t, dir, "b-textures.ini", []byte(viewerSplitZZMIBodyTexture+`[TextureOverride0FA]
hash = b078ff22
match_first_index = 0
Resource\ZZMI\Diffuse = ref ResourceFace
run = CommandList\ZZMI\SetTextures
[ResourceFace]
filename = face.png
`))
	writeTextureFile(t, dir, "z-face.ini", []byte(`[Constants]
global persist $face = 1
[KeyFace]
key = f
type = cycle
$face = 0,1
[TextureOverrideFaceDiffuse]
hash = 12345678
if $face == 1
    this = ResourceCorrect
endif
[ResourceCorrect]
filename = correct.png
`))

	result := loadViewerDir(t, dir).result
	for _, test := range []struct {
		name string
		face int
		want string
	}{
		{name: "explicit active", face: 1, want: "correct.png"},
		{name: "explicit inactive", face: 0, want: "face.png"},
	} {
		t.Run(test.name, func(t *testing.T) {
			resolved, _ := EvaluateViewerState(result, map[string]any{"z-face::face": test.face}, "")
			if got := ViewerFaceTexture(result, resolved, ""); !strings.HasSuffix(got, test.want) {
				t.Errorf("face = %q, want %s", got, test.want)
			}
		})
	}
}

func TestLoadModViewerKeepsSplitZZMIAccessoryTextureOffFace(t *testing.T) {
	dir := t.TempDir()
	writeViewerGeometry(t, dir)
	for _, file := range []string{"atlas.png", "face_cover.png"} {
		writeTextureFile(t, dir, file, encodeTinyPNG())
	}
	const accessory = `[TextureOverride0Mask]
hash = 98765432
match_first_index = 0
`
	writeTextureFile(t, dir, "a-body.ini", []byte(viewerSplitZZMIBody+viewerSplitZZMIDraw))
	writeTextureFile(t, dir, "b-accessory.ini", []byte(accessory+viewerSplitZZMIDraw))
	writeTextureFile(
		t,
		dir,
		"c-textures.ini",
		[]byte(viewerSplitZZMIBodyTexture+accessory+`Resource\ZZMI\Diffuse = ref ResourceMask
run = CommandList\ZZMI\SetTextures
[ResourceMask]
filename = face_cover.png
`),
	)

	result := loadViewerDir(t, dir).result
	accessories := meshesNamed(result, "0Mask")
	if len(accessories) != 1 || !strings.HasSuffix(texKey(accessories[0]), "face_cover.png") {
		t.Fatalf("accessory meshes = %+v, want one mesh with face_cover.png", accessories)
	}
	resolved, _ := EvaluateViewerState(result, nil, "")
	if face := ViewerFaceTexture(result, resolved, ""); face != "" {
		t.Errorf("face = %q, want original face material", face)
	}
}

func TestLoadModViewerResolvesSplitZZMITextureResourceAlias(t *testing.T) {
	dir := t.TempDir()
	writeViewerGeometry(t, dir)
	for _, file := range []string{"atlas.png", "replaced.png"} {
		writeTextureFile(t, dir, file, encodeTinyPNG())
	}
	writeTextureFile(t, dir, "a-draw.ini", []byte(viewerSplitZZMIBody+viewerSplitZZMIDraw))
	writeTextureFile(t, dir, "b-textures.ini", []byte(viewerSplitZZMIBody+`ResourceAtlas = ref ResourceReplaced
Resource\ZZMI\Diffuse = ref ResourceAtlas
run = CommandList\ZZMI\SetTextures
[ResourceAtlas]
filename = atlas.png
[ResourceReplaced]
filename = replaced.png
`))

	result := loadViewerDir(t, dir).result
	_, states := EvaluateViewerState(result, nil, "")
	if len(states) != 1 || !strings.HasSuffix(states[0].TexKey, "replaced.png") {
		t.Fatalf("mesh materials = %+v, want the diffuse texture replaced.png", states)
	}
}

func TestLoadModViewerMatchesSplitZZMIFaceDrawConditions(t *testing.T) {
	for _, test := range []struct {
		name           string
		accessoryMatch string
		wantFace       bool
	}{
		{name: "different first index", accessoryMatch: "match_first_index = 9954\n", wantFace: true},
		{name: "different index count", accessoryMatch: "match_first_index = 0\nmatch_index_count = 120\n", wantFace: true},
		{name: "same first index", accessoryMatch: "match_first_index = 0000\n"},
		{name: "any first index"},
		{name: "matching comparison", accessoryMatch: "match_first_index = >= 0\n"},
		{name: "disjoint comparison", accessoryMatch: "match_first_index = >= 1\n", wantFace: true},
		{name: "excluded first index", accessoryMatch: "match_first_index = ! 0\n", wantFace: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			writeViewerGeometry(t, dir)
			for _, file := range []string{"atlas.png", "face.png", "accessory.png"} {
				writeTextureFile(t, dir, file, encodeTinyPNG())
			}
			writeTextureFile(t, dir, "a-body.ini", []byte(viewerSplitZZMIBody+viewerSplitZZMIDraw))
			writeTextureFile(t, dir, "b-accessory.ini", []byte(`[TextureOverride0Mask]
hash = b078ff22
`+test.accessoryMatch+`Resource\ZZMI\Diffuse = ref ResourceAccessory
`+viewerSplitZZMIDraw+`
[ResourceAccessory]
filename = accessory.png
`))
			writeTextureFile(t, dir, "c-textures.ini", []byte(viewerSplitZZMIBodyTexture+`[TextureOverride0FA]
hash = b078ff22
match_first_index = 0
match_index_count = 60
Resource\ZZMI\Diffuse = ref ResourceFace
run = CommandList\ZZMI\SetTextures
[ResourceFace]
filename = face.png
`))

			result := loadViewerDir(t, dir).result
			resolved, _ := EvaluateViewerState(result, nil, "")
			want := ""
			if test.wantFace {
				want = "diffuse::face.png"
			}
			if face := ViewerFaceTexture(result, resolved, ""); face != want {
				t.Fatalf("face = %q, want %q", face, want)
			}
		})
	}
}

func TestLoadModViewerDistinguishesSplitZZMIResourceNullFromClear(t *testing.T) {
	for _, test := range []struct {
		name        string
		assignments string
		want        string
	}{
		{
			name:        "named resource",
			assignments: `Resource\ZZMI\Diffuse = ref ResourceNull`,
			want:        "diffuse::transparent.png",
		},
		{
			name:        "lowercase named resource",
			assignments: `Resource\ZZMI\Diffuse = ref resourcenull`,
			want:        "diffuse::transparent.png",
		},
		{
			name: "alias of named resource",
			assignments: `ResourceAtlas = ref resourcenull
Resource\ZZMI\Diffuse = ref ResourceAtlas`,
			want: "diffuse::transparent.png",
		},
		{
			name: "alias cleared before binding",
			assignments: `ResourceAtlas = ref resourcenull
ResourceAtlas = null
Resource\ZZMI\Diffuse = ref ResourceAtlas`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			writeViewerGeometry(t, dir)
			writeTextureFile(t, dir, "transparent.png", encodeTinyPNG())
			writeTextureFile(t, dir, "a-draw.ini", []byte(viewerSplitZZMIBody+viewerSplitZZMIDraw))
			writeTextureFile(t, dir, "b-textures.ini", []byte(viewerSplitZZMIBody+test.assignments+`
run = CommandList\ZZMI\SetTextures
[ResourceNull]
filename = transparent.png
[ResourceAtlas]
`))

			result := loadViewerDir(t, dir).result
			_, states := EvaluateViewerState(result, nil, "")
			if len(states) != 1 || states[0].TexKey != test.want {
				t.Fatalf("mesh materials = %+v, want diffuse %q", states, test.want)
			}
		})
	}
}

func TestLoadModViewerKeepsHashOnlyFaceDiffuseForTheGameFace(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"head.png", "face_a.png", "face_b.png", "other.png"} {
		writeTextureFile(t, dir, name, encodeTinyPNG())
	}
	result := loadViewerMod(t, dir, `[Constants]
global persist $swapface = 0
[KeySwapface]
key = [
type = cycle
$swapface = 0,1
[TextureOverrideHeadA]
ib = ResourceHeadIB
vb0 = ResourcePos
vb1 = ResourceTc
ps-t0 = ResourceHeadDiffuse
drawindexed = 3, 0, 0
[TextureOverrideWaterSurfaceDiffuse]
hash = 5eaf0ace
this = ResourceOther
[TextureOverrideFacelessMaskDiffuse]
hash = 5eaf0acf
this = ResourceOther
[TextureOverrideCharFaceHeadDiffuse]
hash = e6f05166
run = CommandListCharFaceHeadDiffuse
[CommandListCharFaceHeadDiffuse]
if $swapface == 0
	this = ResourceFaceA
else if $swapface == 1
	this = ResourceFaceB
endif
[TextureOverride_deadbeef]
hash = deadbeef
this = ResourceOther
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceHeadIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceHeadDiffuse]
filename = head.png
[ResourceFaceA]
filename = face_a.png
[ResourceFaceB]
filename = face_b.png
[ResourceOther]
filename = other.png
`)
	head := meshesNamed(result, "HeadA")
	if len(head) != 1 || !strings.Contains(texKey(head[0]), "head.png") {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	if len(result.FaceTextures) != 1 || result.FaceTextures[0].TexKey != nil ||
		len(result.FaceTextures[0].Variants) != 2 {
		t.Fatalf("face textures = %#v", result.FaceTextures)
	}
	for _, variant := range result.FaceTextures[0].Variants {
		if _, ok := result.Textures[variant.TexKey]; !ok || strings.Contains(variant.TexKey, "other.png") {
			t.Fatalf("face variant %q, textures %v", variant.TexKey, result.Textures)
		}
	}

	var swap ModelViewerVariable
	for _, variable := range result.Variables {
		if strings.Contains(strings.ToLower(variable.ID), "swapface") {
			swap = variable
		}
	}
	if swap.ID == "" || swap.NoPreview {
		t.Fatalf("swapface variable = %#v", swap)
	}
	resolved, _ := EvaluateViewerState(result, nil, "")
	if got := ViewerFaceTexture(result, resolved, ""); !strings.Contains(got, "face_a.png") {
		t.Fatalf("default face texture = %q", got)
	}
	resolved, _ = EvaluateViewerState(result, ApplyViewerVariableSelection(resolved, swap, "1"), "")
	if got := ViewerFaceTexture(result, resolved, ""); !strings.Contains(got, "face_b.png") {
		t.Fatalf("swapped face texture = %q", got)
	}
}

func TestLoadModViewerLeavesFaceDiffuseADrawBinds(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "head.png", encodeTinyPNG())
	writeTextureFile(t, dir, "Tex/face.png", encodeTinyPNG())
	result := loadViewerMod(t, dir, `[TextureOverrideHeadA]
ib = ResourceHeadIB
vb0 = ResourcePos
vb1 = ResourceTc
ps-t0 = ResourceHeadDiffuse
ps-t5 = ResourceFaceDrawn
drawindexed = 3, 0, 0
[TextureOverrideCharFaceHeadDiffuse]
hash = e6f05166
this = ResourceFaceHashed
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceHeadIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceHeadDiffuse]
filename = head.png
[ResourceFaceDrawn]
filename = Tex/face.png
[ResourceFaceHashed]
filename = .\Tex\face.png
`)
	if len(result.FaceTextures) != 0 {
		t.Fatalf("face textures = %#v", result.FaceTextures)
	}
}

func TestLoadModViewerKeepsPsSlotFaceDiffuseForTheGameFace(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"head.png", "face_a.png", "face_b.png", "face_mesh.png"} {
		writeTextureFile(t, dir, name, encodeTinyPNG())
	}
	result := loadViewerMod(t, dir, `[Constants]
global persist $swapvar = 0
[KeySwap]
key = [
type = cycle
$swapvar = 0,1
[TextureOverrideHeadA]
ib = ResourceHeadIB
vb0 = ResourcePos
vb1 = ResourceTc
ps-t0 = ResourceHeadDiffuse
drawindexed = 3, 0, 0
[TextureOverrideCharFace]
hash = e6f05165
match_first_index = 0
run = CommandListCharFace
[CommandListCharFace]
ib = ResourceFaceIB
ps-t0 = ResourceFaceMesh
[TextureOverrideCharFaceHeadDiffuse]
hash = e6f05166
run = CommandListCharFaceHeadDiffuse
[CommandListCharFaceHeadDiffuse]
if $swapvar == 0
	ps-t0 = ResourceFaceA
else if $swapvar == 1
	ps-t0 = ResourceFaceB
endif
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceHeadIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceFaceIB]
filename = missing.ib
format = DXGI_FORMAT_R32_UINT
[ResourceHeadDiffuse]
filename = head.png
[ResourceFaceMesh]
filename = face_mesh.png
[ResourceFaceA]
filename = face_a.png
[ResourceFaceB]
filename = face_b.png
`)
	if len(result.FaceTextures) != 1 || result.FaceTextures[0].TexKey != nil ||
		len(result.FaceTextures[0].Variants) != 2 {
		t.Fatalf("face textures = %#v", result.FaceTextures)
	}
	for _, variant := range result.FaceTextures[0].Variants {
		if strings.Contains(variant.TexKey, "face_mesh.png") {
			t.Fatalf("face variant %q comes from a section that binds an index buffer", variant.TexKey)
		}
	}

	var swap ModelViewerVariable
	for _, variable := range result.Variables {
		if strings.Contains(strings.ToLower(variable.ID), "swapvar") {
			swap = variable
		}
	}
	if swap.ID == "" {
		t.Fatalf("variables = %#v", result.Variables)
	}
	resolved, _ := EvaluateViewerState(result, nil, "")
	if got := ViewerFaceTexture(result, resolved, ""); !strings.Contains(got, "face_a.png") {
		t.Fatalf("default face texture = %q", got)
	}
	resolved, _ = EvaluateViewerState(result, ApplyViewerVariableSelection(resolved, swap, "1"), "")
	if got := ViewerFaceTexture(result, resolved, ""); !strings.Contains(got, "face_b.png") {
		t.Fatalf("swapped face texture = %q", got)
	}
}

func TestLoadModViewerFallsBackToIBStemDiffuseResources(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "bodyb.png", encodeTinyPNG())
	result := loadViewerMod(t, dir, `[TextureOverrideBodyB]
ib = ResourceBodyBIB.0
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceBodyBIB.0]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceBodyBDiffuse.0]
filename = bodyb.png
`)
	if len(result.Meshes) != 1 || !strings.Contains(texKey(result.Meshes[0]), "bodyb.png") {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	if _, ok := result.Textures[texKey(result.Meshes[0])]; !ok {
		t.Fatalf("textures = %#v", result.Textures)
	}
}

func TestLoadModViewerBindsSiblingBodyADiffuseThisOverride(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "body.png", encodeTinyPNG())
	writeTextureFile(t, dir, "womb.png", encodeTinyPNG())
	writeTextureFile(t, dir, "ult.png", encodeTinyPNG())
	writeTextureFile(t, dir, "light.png", encodeTinyPNG())
	result := loadViewerMod(t, dir, `[Constants]
global persist $nine2 = 0
global persist $zero2 = 0
[KeyNine2]
type = cycle
$nine2 = 0,1
[KeyZero2]
type = cycle
$zero2 = 0,1
[TextureOverrideBodyPosition]
vb0 = ResourcePos
[TextureOverrideBodyTexcoord]
vb1 = ResourceTc
[TextureOverrideBodyA]
hash = beef0014
match_first_index = 0
ib = ResourceBodyAIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[TextureOverrideBodyB]
hash = beef0014
match_first_index = 62376
ib = ResourceBodyBIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[TextureOverrideBodyADiffuse]
hash = beef0015
if $nine2 == 0
    if $zero2 == 0
this = ResourceBodyADiffuse
    else
this = ResourceDiffWomb
    endif
else
this = ResourceBodyUltADiffuse
endif
[TextureOverrideBodyALightMap]
hash = beef0016
this = ResourceBodyALightMap
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceBodyAIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceBodyBIB]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
[ResourceBodyADiffuse]
filename = body.png
[ResourceDiffWomb]
filename = womb.png
[ResourceBodyUltADiffuse]
filename = ult.png
[ResourceBodyALightMap]
filename = light.png
`)
	bodyB := meshesNamed(result, "BodyB")
	if len(bodyB) < 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range bodyB {
		if lightMapKey(mesh) == "" {
			t.Fatalf("bodyB lightMap missing: %#v", mesh)
		}
		keys := []string{texKey(mesh)}
		for _, variant := range mesh.TextureVariants {
			keys = append(keys, variant.TexKey)
		}
		joined := strings.Join(keys, " ")
		if !strings.Contains(joined, "body.png") || !strings.Contains(joined, "womb.png") ||
			!strings.Contains(joined, "ult.png") {
			t.Fatalf("bodyB textures = %q variants=%#v", joined, mesh.TextureVariants)
		}
	}
}

const viewerSiblingTexturesINI = `[TextureOverrideBodyPosition]
vb0 = ResourcePos
[TextureOverrideBodyTexcoord]
vb1 = ResourceTc
[TextureOverrideBodyA]
hash = beef0020
match_first_index = 0
ib = ResourceBodyAIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[TextureOverrideBodyB]
hash = beef0020
match_first_index = 300
ib = ResourceBodyBIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[TextureOverrideBodyC]
hash = beef0020
match_first_index = 600
ib = null
[TextureOverrideBodyADiffuse]
hash = beef0021
this = ResourceBodyADiffuse
[TextureOverrideBodyCDiffuse]
hash = beef0022
this = ResourceBodyCDiffuse
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceBodyAIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceBodyBIB]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
[ResourceBodyADiffuse]
filename = bodya.png
[ResourceBodyCDiffuse]
filename = bodyc.png
`

func TestLoadModViewerOffersSiblingTexturesWhenSeveralCouldApply(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "bodya.png", encodeTinyPNG())
	writeTextureFile(t, dir, "bodyc.png", encodeTinyPNG())
	result := loadViewerMod(t, dir, viewerSiblingTexturesINI)
	bodyB := meshesNamed(result, "BodyB")
	if len(bodyB) == 0 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range bodyB {
		if texKey(mesh) != "" || len(mesh.TextureVariants) != 0 {
			t.Fatalf("bodyB bound %q %#v, want no texture", texKey(mesh), mesh.TextureVariants)
		}
		var sources []string
		for _, choice := range mesh.TextureChoices {
			if choice.TexKey == nil {
				t.Fatalf("choice %s has no diffuse", choice.Source)
			}
			if _, ok := result.Textures[*choice.TexKey]; !ok {
				t.Fatalf("choice %s texture %q not loaded", choice.Source, *choice.TexKey)
			}
			sources = append(sources, choice.Source)
		}
		if strings.Join(sources, ",") != "BodyA,BodyC" {
			t.Fatalf("choices = %v", sources)
		}
	}
}

// A part keeps the sibling texture its family lends it, and offers no choice, when it has a texture resource of its
// own or only one sibling texture loads.
func TestLoadModViewerLendsSiblingTextureWithoutChoice(t *testing.T) {
	tests := []struct {
		name     string
		bodyC    []byte
		extra    string
		lightMap string
	}{
		{
			name:     "own light map resource",
			bodyC:    encodeTinyPNG(),
			extra:    "[ResourceBodyBLightMap]\nfilename = bodyblight.png\n",
			lightMap: "bodyblight.png",
		},
		{name: "one sibling texture loads", bodyC: []byte("not an image")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTextureFile(t, dir, "bodya.png", encodeTinyPNG())
			writeTextureFile(t, dir, "bodyc.png", tt.bodyC)
			writeTextureFile(t, dir, "bodyblight.png", encodeTinyPNG2x2())
			fixture := loadViewerFixture(t, dir, viewerSiblingTexturesINI+tt.extra)
			result := fixture.result
			bodyB := meshesNamed(result, "BodyB")
			if len(bodyB) == 0 {
				t.Fatalf("meshes = %#v", result.Meshes)
			}
			for _, mesh := range bodyB {
				if !strings.Contains(texKey(mesh), "bodya.png") || len(mesh.TextureChoices) != 0 {
					t.Fatalf("bodyB bound %q with %d choices, want bodya.png and none", texKey(mesh),
						len(mesh.TextureChoices))
				}
				if !strings.Contains(lightMapKey(mesh), tt.lightMap) {
					t.Fatalf("bodyB light map = %q, want %s", lightMapKey(mesh), tt.lightMap)
				}
			}
			card, err := fixture.service.LoadCardPreview(
				t.Context(),
				dir,
				func(v *ModelViewerTransport) map[string]any {
					return v.DefaultState
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _, _ = fixture.service.CleanupModelViewer(context.Background(), card.MemorySessionID) }()
			var diffuse string
			for i, mesh := range card.Meshes {
				if mesh.Component == "BodyB" {
					diffuse = card.States[i].TexKey
					break
				}
			}
			if diffuse != texKey(bodyB[0]) {
				t.Errorf("card BodyB diffuse = %q, want %q", diffuse, texKey(bodyB[0]))
			}
		})
	}
}

func TestLoadModViewerBindsSiblingBodyALightMapPsSlotOverride(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "body.png", encodeTinyPNG())
	writeTextureFile(t, dir, "light.png", encodeTinyPNG())
	result := loadViewerMod(t, dir, `[TextureOverrideBodyA]
hash = beef0024
match_first_index = 0
ib = ResourceBodyAIB
vb0 = ResourcePos
vb1 = ResourceTc
ps-t0 = ResourceBodyDiffuse
drawindexed = 3, 0, 0
[TextureOverrideBodyB]
hash = beef0024
match_first_index = 62376
ib = ResourceBodyBIB
vb0 = ResourcePos
vb1 = ResourceTc
ps-t0 = ResourceBodyDiffuse
drawindexed = 3, 0, 0
[TextureOverrideBodyALightMap]
hash = beef0025
ps-t1 = ResourceSkinLightMap
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceBodyAIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceBodyBIB]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
[ResourceBodyDiffuse]
filename = body.png
[ResourceSkinLightMap]
filename = light.png
`)
	bodyB := meshesNamed(result, "BodyB")
	if len(bodyB) < 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range bodyB {
		if !strings.Contains(lightMapKey(mesh), "light.png") {
			t.Fatalf("bodyB light map = %q", lightMapKey(mesh))
		}
	}
}

func TestLoadModViewerUsesLastSameHashDiffuseAndLightMap(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "bodya.png", encodeTinyPNG())
	writeTextureFile(t, dir, "bodyb.png", encodeTinyPNG())
	writeTextureFile(t, dir, "bodyc.png", encodeTinyPNG())
	writeTextureFile(t, dir, "bodya-light.png", encodeTinyPNG())
	writeTextureFile(t, dir, "bodyc-light.png", encodeTinyPNG())
	result := loadViewerMod(t, dir, `[TextureOverrideBodyA]
hash = beef0006
match_first_index = 0
ib = ResourceBodyAIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[TextureOverrideBodyB]
hash = beef0006
match_first_index = 14598
ib = ResourceBodyBIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[TextureOverrideBodyC]
hash = beef0006
match_first_index = 32934
ib = ResourceBodyCIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[TextureOverrideBodyADiffuse]
hash = beef0007
this = ResourceBodyADiffuse
[TextureOverrideBodyBDiffuse]
hash = beef0007
this = ResourceBodyBDiffuse
[TextureOverrideBodyCDiffuse]
hash = beef0007
this = ResourceBodyCDiffuse
[TextureOverrideBodyALightMap]
hash = beef0008
this = ResourceBodyALightMap
[TextureOverrideBodyCLightMap]
hash = beef0008
this = ResourceBodyCLightMap
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceBodyAIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceBodyBIB]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
[ResourceBodyCIB]
filename = bodyc.ib
format = DXGI_FORMAT_R32_UINT
[ResourceBodyADiffuse]
filename = bodya.png
[ResourceBodyBDiffuse]
filename = bodyb.png
[ResourceBodyCDiffuse]
filename = bodyc.png
[ResourceBodyALightMap]
filename = bodya-light.png
[ResourceBodyCLightMap]
filename = bodyc-light.png
`)
	bodyA := meshesNamed(result, "BodyA")
	bodyB := meshesNamed(result, "BodyB")
	if len(bodyA) < 1 || len(bodyB) < 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range bodyA {
		if !strings.Contains(texKey(mesh), "bodyc.png") || strings.Contains(texKey(mesh), "bodya.png") ||
			!strings.Contains(lightMapKey(mesh), "bodyc-light.png") {
			t.Fatalf("bodyA texKey=%q light=%q", texKey(mesh), lightMapKey(mesh))
		}
	}
	for _, mesh := range bodyB {
		if !strings.Contains(texKey(mesh), "bodyc.png") {
			t.Fatalf("bodyB texKey = %q", texKey(mesh))
		}
	}
}

func TestLoadModViewerKeepsNameMatchedDiffuseWhenHashesDiffer(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "bodya.png", encodeTinyPNG())
	writeTextureFile(t, dir, "bodyc.png", encodeTinyPNG())
	result := loadViewerMod(t, dir, `[TextureOverrideBodyA]
ib = ResourceBodyAIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[TextureOverrideBodyC]
ib = ResourceBodyCIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[TextureOverrideBodyADiffuse]
hash = beef0007
this = ResourceBodyADiffuse
[TextureOverrideBodyCDiffuse]
hash = beef0017
this = ResourceBodyCDiffuse
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceBodyAIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceBodyCIB]
filename = bodyc.ib
format = DXGI_FORMAT_R32_UINT
[ResourceBodyADiffuse]
filename = bodya.png
[ResourceBodyCDiffuse]
filename = bodyc.png
`)
	bodyA := meshesNamed(result, "BodyA")
	bodyC := meshesNamed(result, "BodyC")
	if len(bodyA) < 1 || len(bodyC) < 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range bodyA {
		if !strings.Contains(texKey(mesh), "bodya.png") {
			t.Fatalf("bodyA texKey = %q", texKey(mesh))
		}
	}
	for _, mesh := range bodyC {
		if !strings.Contains(texKey(mesh), "bodyc.png") {
			t.Fatalf("bodyC texKey = %q", texKey(mesh))
		}
	}
}

func TestLoadModViewerBindsSRMIThisHashTexturesFromSiblingDiffuseOverride(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "head.png", encodeTinyPNG())
	result := loadViewerMod(t, dir, `[Constants]
global persist $swapvar = 0
[KeySwap]
type = cycle
$swapvar = 0,1
[TextureOverrideHeadPosition]
vb0 = ResourceHeadPosition
[TextureOverrideHeadTexcoord]
vb1 = ResourceHeadTexcoord
[TextureOverrideHeadA]
hash = beef0018
vb0 = ResourceHeadPosition
vb1 = ResourceHeadTexcoord
run = CommandListHeadA
[TextureOverrideHeadADiffuse]
hash = beef0019
run = CommandListHeadADiffuse
[CommandListHeadA]
if $swapvar == 0
ib = ResourceHeadAIB.0
else if $swapvar == 1
ib = ResourceHeadAIB.0
endif
[CommandListHeadADiffuse]
if $swapvar == 0
this = ResourceHeadADiffuse.0
else if $swapvar == 1
this = ResourceHeadADiffuse.0
endif
[ResourceHeadPosition]
filename = pos.buf
stride = 40
[ResourceHeadTexcoord]
filename = tc.buf
stride = 20
[ResourceHeadAIB.0]
type = Buffer
format = DXGI_FORMAT_R32_UINT
filename = body.ib
[ResourceHeadADiffuse.0]
filename = head.png
`)
	if len(result.Meshes) < 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range result.Meshes {
		if texKey(mesh) == "" {
			t.Fatalf("mesh missing texKey: %#v", mesh)
		}
		if _, ok := result.Textures[texKey(mesh)]; !ok {
			t.Fatalf("textures = %#v key=%q", result.Textures, texKey(mesh))
		}
		if result.Textures[texKey(mesh)].Role != "diffuse" {
			t.Fatalf("role = %q", result.Textures[texKey(mesh)].Role)
		}
	}
}
