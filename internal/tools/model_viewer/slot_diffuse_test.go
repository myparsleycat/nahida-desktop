package modelviewer

import (
	"encoding/binary"
	"fmt"
	"image/color"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestLoadModViewerKeepsBaseDiffuseWithEffectSlots(t *testing.T) {
	for _, tt := range []struct {
		name     string
		bindings string
		target   string
	}{
		{name: "effect last", bindings: "ps-t1 = ResourceBodyDiffuse\nps-t8 = ResourceEffectDiffuse", target: "ps-t1"},
		{name: "effect first", bindings: "ps-t6 = ResourceEffectDiffuse\nps-t1 = ResourceBodyDiffuse", target: "ps-t1"},
		{name: "semantic diffuse", bindings: "Resource\\GIMI\\Diffuse = ref ResourceBodyDiffuse\nps-t0 = ResourceEffectDiffuse", target: `Resource\GIMI\Diffuse`},
		{name: "only high slot", bindings: "ps-t8 = ResourceBodyDiffuse", target: "ps-t8"},
		{name: "same slot unnamed replacement", bindings: "ps-t0 = ResourceEffectDiffuse\nps-t0 = ResourceColor", target: "ps-t0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for index, name := range []string{"BodyDiffuse", "AlternateDiffuse", "EffectDiffuse"} {
				writeTextureFile(t, dir, name+".png", encodeColorPNG(2+index, 2))
			}
			fixture := loadViewerFixture(t, dir, `[Constants]
global persist $swap = 0
[KeySwap]
key = k
type = cycle
$swap = 0, 1
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
ps-t0 = ResourceBodyNormalMap
`+tt.bindings+`
if $swap == 1
`+tt.target+` = ref ResourceAlternateDiffuse
endif
ps-t2 = ResourceBodyLightMap
drawindexed = 3, 0, 0
[ResourceBodyDiffuse]
filename = BodyDiffuse.png
[ResourceColor]
filename = BodyDiffuse.png
[ResourceAlternateDiffuse]
filename = AlternateDiffuse.png
[ResourceEffectDiffuse]
filename = EffectDiffuse.png
`+viewerBodyResources)
			for swap, name := range []string{"BodyDiffuse", "AlternateDiffuse"} {
				state := evaluateViewerTransport(fixture.result, map[string]any{"swap": swap})
				if len(state.Meshes) != 1 || !strings.HasSuffix(state.Meshes[0].TexKey, name+".png") {
					t.Fatalf("swap %d meshes = %+v, want %s", swap, state.Meshes, name)
				}
			}
		})
	}
}

func TestLoadModViewerKeepsDiffuseBeforeUndefinedSlotResource(t *testing.T) {
	dir := t.TempDir()
	colors := []string{"Blue.png", "Black.png", "White.png"}
	for index, name := range colors {
		writeTextureFile(t, dir, name, encodeColorPNG(2+index, 2))
	}
	writeTextureFile(t, dir, "Decoy.png", encodeColorPNG(5, 2))
	fixture := loadViewerFixture(t, dir, `[Constants]
global persist $color = 0
[KeyColor]
key = k
type = cycle
$color = 0,1,2
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
run = CommandListBodyColor
ps-t1 = ResourceBodyDiffuse
drawindexed = 3, 0, 0
[CommandListBodyColor]
if $color == 0
ps-t1 = ResourceBodyDiffuse.0
else if $color == 1
ps-t1 = ResourceBodyDiffuse.1
else
ps-t1 = ResourceBodyDiffuse.2
endif
[ResourceBodyDiffuse.0]
filename = Blue.png
[ResourceBodyDiffuse.1]
filename = Black.png
[ResourceBodyDiffuse.2]
filename = White.png
[ResourceBody.Diffuse]
filename = Decoy.png
`+viewerBodyResources)

	for value, name := range colors {
		_, meshes := EvaluateViewerState(fixture.result, map[string]any{"color": value}, "")
		if len(meshes) != 1 || !meshes[0].Visible || !strings.HasSuffix(meshes[0].TexKey, name) {
			t.Errorf("color %d meshes = %+v, want %s", value, meshes, name)
		}
	}
	if !slices.ContainsFunc(fixture.result.Variables, func(variable ModelViewerVariable) bool {
		return variable.ID == "color" && !variable.NoPreview
	}) {
		t.Error("color toggle has no preview")
	}
}

func TestLoadModViewerResolvesZZMISlotDiffuse(t *testing.T) {
	for _, test := range []struct {
		name      string
		bindings  string
		colorFile string
		auxiliary string
		missing   bool
	}{
		{"missing glow with duplicate color slot",
			"if $color == 0\nps-t9 = ResourceBlue\nelif $color == 1\nps-t9 = ResourceRed\nendif\nps-t8 = ResourceAGlowMap",
			"Blue.png", "Missing.png", false},
		{"emission with character maps",
			"ps-t4 = ResourceNormalMap\nps-t5 = ResourceLightMap\nps-t11 = ResourceA",
			"Blue.png", "Emission.png", false},
		{"color filename without companion maps",
			"ps-t11 = ResourceA", "BlueDiffuse.png", "Emission.png", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			for index, file := range []string{test.colorFile, "RedDiffuse.png", "Normal.png", "Light.png"} {
				if file == test.colorFile && test.missing {
					continue
				}
				writeTextureFile(t, dir, file, encodeColorPNG(2+index, 2))
			}
			if test.auxiliary != "Missing.png" {
				writeTextureFile(t, dir, test.auxiliary, encodeColorPNG(6, 2))
			}
			result := loadViewerMod(t, dir, `[Constants]
global persist $color = 0
[KeyColor]
key = k
type = cycle
$color = 0,1,2
[TextureOverrideBody]
run = CommandListSkinTexture
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
run = CommandListSlots
drawindexed = 3, 0, 0
[CommandListSlots]
if $color == 0
ps-t3 = ResourceBlue
elif $color == 1
ps-t3 = ResourceRed
endif
`+test.bindings+`
[ResourceBlue]
filename = `+test.colorFile+`
[ResourceRed]
filename = RedDiffuse.png
[ResourceNormalMap]
filename = Normal.png
[ResourceLightMap]
filename = Light.png
[ResourceAGlowMap]
filename = `+test.auxiliary+`
[ResourceA]
filename = `+test.auxiliary+"\n"+viewerBodyResources)

			for value, file := range []string{test.colorFile, "RedDiffuse.png", ""} {
				_, meshes := EvaluateViewerState(result, map[string]any{"color": value}, "")
				if len(meshes) != 1 || !meshes[0].Visible {
					t.Fatalf("color %d meshes = %+v", value, meshes)
				}
				want := "diffuse::" + file
				if file == "" || value == 0 && test.missing {
					want = ""
				}
				if got := meshes[0].TexKey; got != want {
					t.Errorf("color %d diffuse = %q, want %q", value, got, want)
				}
			}
			for key, texture := range result.Textures {
				if texture.Role == "diffuse" && strings.HasSuffix(key, test.auxiliary) {
					t.Errorf("loaded auxiliary image %q as diffuse", key)
				}
			}
		})
	}
}

func TestLoadModViewerKeepsZZMIOutlineDiffuse(t *testing.T) {
	dir := t.TempDir()
	for index, file := range []string{"Outline.png", "NormalMap.png", "Emission.png", "Light.png"} {
		writeTextureFile(t, dir, file, encodeColorPNG(2+index, 2))
	}
	result := loadViewerMod(t, dir, `[TextureOverrideBody]
run = CommandListSkinTexture
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
ps-t2 = ResourceOutlineDiffuse
ps-t3 = ResourcePacked
ps-t4 = ResourceLightMap
ps-t11 = ResourceDetailDiffuse
drawindexed = 3, 0, 0
[ResourceOutlineDiffuse]
filename = Outline.png
[ResourcePacked]
filename = NormalMap.png
[ResourceLightMap]
filename = Light.png
[ResourceDetailDiffuse]
filename = Emission.png
`+viewerBodyResources)
	_, meshes := EvaluateViewerState(result, nil, "")
	if len(meshes) != 1 || meshes[0].TexKey != "diffuse::Outline.png" {
		t.Fatalf("meshes = %+v, want outline diffuse", meshes)
	}
	if _, loaded := result.Textures["diffuse::Emission.png"]; loaded {
		t.Error("loaded emission as diffuse")
	}
}

func TestLoadModViewerGIMINormalFirstLightMaps(t *testing.T) {
	for _, withLightMap := range []bool{true, false} {
		t.Run(fmt.Sprintf("light map=%t", withLightMap), func(t *testing.T) {
			dir := t.TempDir()
			writeTextureFile(t, dir, "BodyDiffuse.dds", efmiSolidDDS(16, color.NRGBA{R: 128, G: 128, B: 255, A: 255}))
			for _, suffix := range []string{"A", "B"} {
				writeTextureFile(t, dir, "BodyLightMap"+suffix+".dds", encodeWwmiColorDDS(16))
				writeTextureFile(t, dir, "BodyShadow"+suffix+".dds", efmiSolidDDS(16, color.NRGBA{G: 128, A: 255}))
			}
			lightA, lightB := "", ""
			if withLightMap {
				lightA = "ps-t2 = ResourceBodyShadowA"
				lightB = "ps-t2 = ResourceBodyShadowB"
			}
			fixture := loadViewerFixture(t, dir, fmt.Sprintf(`[Constants]
global persist $swap = 0
[KeySwap]
key = k
type = cycle
$swap = 0, 1
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
ps-t0 = ResourceBodyDiffuse
if $swap == 0
ps-t1 = ResourceBodyLightMapA
%s
else
ps-t1 = ResourceBodyLightMapB
%s
endif
drawindexed = 3, 0, 0
[ResourceBodyDiffuse]
filename = BodyDiffuse.dds
[ResourceBodyLightMapA]
filename = BodyLightMapA.dds
[ResourceBodyLightMapB]
filename = BodyLightMapB.dds
[ResourceBodyShadowA]
filename = BodyShadowA.dds
[ResourceBodyShadowB]
filename = BodyShadowB.dds
`, lightA, lightB)+viewerBodyResources)

			for swap, suffix := range []string{"A", "B"} {
				state := evaluateViewerTransport(fixture.result, map[string]any{"swap": swap})
				if len(state.Meshes) != 1 || !state.Meshes[0].Visible {
					t.Fatalf("swap %d meshes = %+v", swap, state.Meshes)
				}
				mesh := state.Meshes[0]
				if !strings.HasSuffix(mesh.TexKey, "BodyLightMap"+suffix+".dds") {
					t.Fatalf("swap %d diffuse = %q", swap, mesh.TexKey)
				}
				if !withLightMap {
					if mesh.LightMapKey != "" {
						t.Fatalf("color texture reused as light map: %q", mesh.LightMapKey)
					}
					continue
				}
				if !strings.HasSuffix(mesh.LightMapKey, "BodyShadow"+suffix+".dds") ||
					fixture.result.Textures[mesh.LightMapKey].Role != "light_map" {
					t.Fatalf("swap %d light map = %q", swap, mesh.LightMapKey)
				}
			}
		})
	}
}

func encodeDX10HeaderDDS(width, height, dxgi uint32) []byte {
	header := make([]byte, 148)
	copy(header[:4], "DDS ")
	binary.LittleEndian.PutUint32(header[4:8], 124)
	binary.LittleEndian.PutUint32(header[12:16], height)
	binary.LittleEndian.PutUint32(header[16:20], width)
	copy(header[84:88], "DX10")
	binary.LittleEndian.PutUint32(header[128:132], dxgi)
	return header
}

func TestEFMIBoundFaceReplacesInferredPalette(t *testing.T) {
	dir := t.TempDir()
	pixels := slices.Repeat([]color.NRGBA{{R: 180, G: 90, B: 70, A: 255}, {R: 40, G: 35, B: 30, A: 255}}, 128)
	writeTextureFile(t, dir, "Palette.dds", efmiDX10DDS(16, efmiDXGIBGRA8SRGB, pixels))
	writeTextureFile(t, dir, "Face.dds", encodeWwmiColorDDS(16))
	meshes := []modelViewerDirectMesh{
		{
			component:           "_Component6",
			textureDefaultFile:  "Palette.dds",
			textureDumpInferred: true,
			textureAssignments: []modelViewerDirectTextureAssignment{
				{role: "diffuse", file: "Palette.dds", conditions: modelViewerDNFTrue()},
			},
			slotTextureCandidates: []modelViewerDirectTextureAssignment{
				{role: "pst17", file: "Face.dds", conditions: modelViewerDNFTrue()},
			},
		},
	}
	attachSlotBoundDiffuse(nil, meshes, dir, false, true)
	if got := meshes[0].textureDefaultFile; got != "Face.dds" {
		t.Errorf("diffuse = %q, want Face.dds", got)
	}
}

func TestLoadModViewerSkipsReferenceBindingsWhenResolvingGIMITextures(t *testing.T) {
	const side = 16
	dir := t.TempDir()
	writeTextureFile(t, dir, "BodyDiffuse.dds", efmiDX10DDS(side, efmiDXGIBGRA8,
		slices.Repeat([]color.NRGBA{{R: 127, G: 127, B: 2, A: 255}}, side*side)))
	writeTextureFile(t, dir, "BodyLightMap.dds", encodeWwmiColorDDS(side))
	writeTextureFile(t, dir, "BodyShadow.dds", efmiDX10DDS(side, efmiDXGIBGRA8SRGB,
		slices.Repeat([]color.NRGBA{{R: 0, G: 128, B: 10, A: 128}}, side*side)))
	result := loadViewerFixture(t, dir, `[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
ps-t0 = ResourceBodyDiffuse
ps-t1 = ResourceBodyLightMap
ps-t2 = ResourceBodyShadow
ResourceRefBodyDiffuse = reference ps-t1
ResourceRefBodyLightMap = reference ps-t2
drawindexed = 3, 0, 0
[ResourceBodyDiffuse]
filename = BodyDiffuse.dds
[ResourceBodyLightMap]
filename = BodyLightMap.dds
[ResourceBodyShadow]
filename = BodyShadow.dds
`+viewerBodyResources).result
	if len(result.Meshes) != 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	mesh := result.Meshes[0]
	if got := texKey(mesh); got != "diffuse::BodyLightMap.dds" {
		t.Errorf("diffuse = %q, want diffuse::BodyLightMap.dds", got)
	}
	if got := lightMapKey(mesh); got != "light_map::BodyShadow.dds" {
		t.Errorf("light map = %q, want light_map::BodyShadow.dds", got)
	}
}

func TestAttachSlotBoundDiffuseReplacesGIMINormalMapNamedDiffuse(t *testing.T) {
	const side = 16
	dir := t.TempDir()
	olive := color.NRGBA{R: 127, G: 127, B: 2, A: 255}
	writeTextureFile(
		t,
		dir,
		"Normal.dds",
		efmiDX10DDS(side, efmiDXGIBGRA8, slices.Repeat([]color.NRGBA{olive}, side*side)),
	)
	writeTextureFile(t, dir, "Color.dds", encodeWwmiColorDDS(side))
	writeTextureFile(t, dir, "Skin.dds", encodeWwmiColorDDS(side))
	writeTextureFile(t, dir, "Linear.dds", efmiSolidDDS(side, efmiTestLightMap))
	rgbNormal := slices.Repeat([]color.NRGBA{{R: 128, G: 128, B: 255, A: 255}}, side*side)
	writeTextureFile(t, dir, "RGBNormal.dds", efmiDX10DDS(side, efmiDXGIBGRA8, rgbNormal))
	rgbNormal[0] = color.NRGBA{R: 0, G: 0, B: 0, A: 255}
	rgbNormal[1] = color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	writeTextureFile(t, dir, "RGBNormalOutliers.dds", efmiDX10DDS(side, efmiDXGIBGRA8, rgbNormal))
	writeTextureFile(t, dir, "SRGBNormal.dds", efmiDX10DDS(side, efmiDXGIBGRA8SRGB, rgbNormal))
	writeTextureFile(t, dir, "BlueColor.dds", efmiDX10DDS(side, efmiDXGIBGRA8,
		slices.Repeat([]color.NRGBA{{R: 128, G: 128, B: 200, A: 255}}, side*side)))
	legacy := make([]color.NRGBA, 0, side*side)
	for y := range side {
		for x := range side {
			legacy = append(legacy, color.NRGBA{R: uint8(x * 8), G: uint8(y * 3), B: uint8((x + y) * 4), A: 255})
		}
	}
	writeTextureFile(t, dir, "Legacy.dds", encodeWwmiUncompressedDDS(side, side, legacy))

	skin := ModelViewerDNF{{{Var: "skin", Value: "1"}}}
	assign := func(role, file string, conditions ModelViewerDNF) modelViewerDirectTextureAssignment {
		return modelViewerDirectTextureAssignment{role: role, resource: file, file: file, conditions: conditions}
	}
	for _, tt := range []struct {
		name          string
		diffuse       string
		lightMaps     []modelViewerDirectTextureAssignment
		slots         []modelViewerDirectTextureAssignment
		wantDiffuses  []string
		wantLightMaps []string
	}{
		{
			name:    "RGB normal map keeps texture toggles",
			diffuse: "RGBNormal.dds",
			lightMaps: []modelViewerDirectTextureAssignment{
				assign("light_map", "Color.dds", modelViewerDNFTrue()),
				assign("light_map", "Skin.dds", skin),
			},
			wantDiffuses: []string{"Color.dds", "Skin.dds"},
		},
		{
			name:         "RGB normal map with sparse channel extremes",
			diffuse:      "RGBNormalOutliers.dds",
			lightMaps:    []modelViewerDirectTextureAssignment{assign("light_map", "Color.dds", modelViewerDNFTrue())},
			wantDiffuses: []string{"Color.dds"},
		},
		{
			name:          "sRGB diffuse resembling a normal map stays",
			diffuse:       "SRGBNormal.dds",
			lightMaps:     []modelViewerDirectTextureAssignment{assign("light_map", "Color.dds", modelViewerDNFTrue())},
			wantDiffuses:  []string{"SRGBNormal.dds"},
			wantLightMaps: []string{"Color.dds"},
		},
		{
			name:          "blue color diffuse stays",
			diffuse:       "BlueColor.dds",
			lightMaps:     []modelViewerDirectTextureAssignment{assign("light_map", "Color.dds", modelViewerDNFTrue())},
			wantDiffuses:  []string{"BlueColor.dds"},
			wantLightMaps: []string{"Color.dds"},
		},
		{
			name:    "light map names keep toggles",
			diffuse: "Normal.dds",
			lightMaps: []modelViewerDirectTextureAssignment{
				assign("light_map", "Color.dds", modelViewerDNFTrue()),
				assign("light_map", "Skin.dds", skin),
			},
			wantDiffuses: []string{"Color.dds", "Skin.dds"},
		},
		{
			name:    "undeclared variant follows the sRGB map",
			diffuse: "Normal.dds",
			lightMaps: []modelViewerDirectTextureAssignment{
				assign("light_map", "Color.dds", modelViewerDNFTrue()),
				assign("light_map", "Legacy.dds", skin),
			},
			wantDiffuses: []string{"Color.dds", "Legacy.dds"},
		},
		{
			name:    "linear variant stays a light map",
			diffuse: "Normal.dds",
			lightMaps: []modelViewerDirectTextureAssignment{
				assign("light_map", "Color.dds", modelViewerDNFTrue()),
				assign("light_map", "Linear.dds", skin),
			},
			wantDiffuses:  []string{"Color.dds"},
			wantLightMaps: []string{"Linear.dds"},
		},
		{
			name:          "undeclared map alone proves nothing",
			diffuse:       "Normal.dds",
			lightMaps:     []modelViewerDirectTextureAssignment{assign("light_map", "Legacy.dds", modelViewerDNFTrue())},
			wantDiffuses:  []string{"Normal.dds"},
			wantLightMaps: []string{"Legacy.dds"},
		},
		{
			name:         "unnamed ps-t1",
			diffuse:      "Normal.dds",
			slots:        []modelViewerDirectTextureAssignment{assign(modelViewerSlotTextureRole(1), "Color.dds", modelViewerDNFTrue())},
			wantDiffuses: []string{"Color.dds"},
		},
		{
			name:          "real color diffuse stays",
			diffuse:       "Skin.dds",
			lightMaps:     []modelViewerDirectTextureAssignment{assign("light_map", "Color.dds", modelViewerDNFTrue())},
			wantDiffuses:  []string{"Skin.dds"},
			wantLightMaps: []string{"Color.dds"},
		},
		{
			name:          "linear replacement is a light map",
			diffuse:       "Normal.dds",
			lightMaps:     []modelViewerDirectTextureAssignment{assign("light_map", "Linear.dds", modelViewerDNFTrue())},
			wantDiffuses:  []string{"Normal.dds"},
			wantLightMaps: []string{"Linear.dds"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meshes := []modelViewerDirectMesh{
				{
					component:          "Body",
					textureAuthored:    true,
					textureDefaultFile: tt.diffuse,
					textureAssignments: append(
						[]modelViewerDirectTextureAssignment{assign("diffuse", tt.diffuse, modelViewerDNFTrue())},
						tt.lightMaps...),
					slotTextureCandidates: tt.slots,
				},
			}

			attachSlotBoundDiffuse(nil, meshes, dir, false, false)

			var diffuses, lightMaps []string
			for _, assignment := range meshes[0].textureAssignments {
				switch assignment.role {
				case "diffuse":
					diffuses = append(diffuses, assignment.file)
				case "light_map":
					lightMaps = append(lightMaps, assignment.file)
				}
			}
			if !slices.Equal(diffuses, tt.wantDiffuses) || !slices.Equal(lightMaps, tt.wantLightMaps) ||
				meshes[0].textureDefaultFile != tt.wantDiffuses[0] {
				t.Fatalf(
					"default = %q, diffuses = %v, light maps = %v, want %v and %v",
					meshes[0].textureDefaultFile,
					diffuses,
					lightMaps,
					tt.wantDiffuses,
					tt.wantLightMaps,
				)
			}
		})
	}
}

func TestAttachSlotBoundDiffuseReplacesLinearPsT0WithSRGBSlot(t *testing.T) {
	const (
		bc7Linear = 98
		bc7SRGB   = 99
	)
	dir := t.TempDir()
	writeTextureFile(t, dir, "Textures/C1.dds", encodeDX10HeaderDDS(8192, 8192, bc7Linear))
	writeTextureFile(t, dir, "Textures/B1.dds", encodeDX10HeaderDDS(8192, 8192, bc7Linear))
	writeTextureFile(t, dir, "Textures/A1.dds", encodeDX10HeaderDDS(8192, 8192, bc7SRGB))
	writeTextureFile(t, dir, "Textures/D1.dds", encodeDX10HeaderDDS(8192, 8192, bc7SRGB))

	mask := modelViewerDirectTextureAssignment{
		role: "diffuse", resource: "ResourceC1", file: "Textures/C1.dds", conditions: modelViewerDNFTrue(),
	}
	slot := func(slot int, name string) modelViewerDirectTextureAssignment {
		return modelViewerDirectTextureAssignment{
			role:       modelViewerSlotTextureRole(slot),
			resource:   "Resource" + name,
			file:       "Textures/" + name + ".dds",
			conditions: modelViewerDNFTrue(),
		}
	}
	for _, tt := range []struct {
		name       string
		component  string
		wwmi       bool
		authored   bool
		linearOnly bool
		want       string
	}{
		{name: "component", component: "Component7", want: "A1"},
		{name: "underscore component", component: "_Component7", want: "A1"},
		{name: "normal component", component: "NormalComponent3", wwmi: true, want: "A1"},
		{name: "UL component", component: "ULComponent3", wwmi: true, want: "A1"},
		{name: "non-WWMI prefix", component: "NormalComponent3", want: "C1"},
		{name: "authored diffuse", component: "NormalComponent3", wwmi: true, authored: true, want: "C1"},
		{name: "linear candidates", component: "NormalComponent3", wwmi: true, linearOnly: true, want: "C1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			candidates := []modelViewerDirectTextureAssignment{slot(1, "B1")}
			if !tt.linearOnly {
				candidates = append(candidates, slot(4, "D1"), slot(2, "A1"))
			}
			meshes := []modelViewerDirectMesh{{
				component:             tt.component,
				textureAuthored:       tt.authored,
				textureAssignments:    []modelViewerDirectTextureAssignment{mask},
				textureDefaultFile:    mask.file,
				slotTextureCandidates: candidates,
			}}

			attachSlotBoundDiffuse(nil, meshes, dir, tt.wwmi, false)

			mesh := meshes[0]
			want := "Textures/" + tt.want + ".dds"
			if mesh.textureDefaultFile != want || len(mesh.textureAssignments) != 1 ||
				mesh.textureAssignments[0].file != want {
				t.Fatalf(
					"default = %q, assignments = %#v, want %s",
					mesh.textureDefaultFile,
					mesh.textureAssignments,
					want,
				)
			}
		})
	}
}

func TestAttachSlotBoundDiffuseReadsWuWaSlotMaps(t *testing.T) {
	const (
		bc7Linear = 98
		bc7SRGB   = 99
	)
	dir := t.TempDir()
	writeTextureFile(t, dir, "Textures/N.dds", encodeDX10HeaderDDS(8192, 8192, bc7SRGB))
	writeTextureFile(t, dir, "Textures/L.dds", encodeDX10HeaderDDS(8192, 8192, bc7SRGB))
	writeTextureFile(t, dir, "Textures/M.dds", encodeDX10HeaderDDS(8192, 8192, bc7Linear))
	writeTextureFile(t, dir, "Textures/D.dds", encodeDX10HeaderDDS(8192, 8192, bc7SRGB))
	writeTextureFile(t, dir, "Textures/DLinear.dds", encodeDX10HeaderDDS(8192, 8192, bc7Linear))

	assignment := func(role, name string) modelViewerDirectTextureAssignment {
		return modelViewerDirectTextureAssignment{
			role:       role,
			resource:   "Resource" + name,
			file:       "Textures/" + name + ".dds",
			conditions: modelViewerDNFTrue(),
		}
	}
	fullSet := ModelViewerDNF{{{Var: "shader", Value: "1"}}}
	otherShader := ModelViewerDNF{{{Var: "shader", Value: "2"}}}
	for _, tt := range []struct {
		name    string
		diffuse string
		// A diffuse that another shader branch binds alone, which never draws with ps-t3.
		branchDiffuse string
		want          map[string]string
	}{
		{
			name:    "sRGB ps-t3",
			diffuse: "D",
			want:    map[string]string{"normal_map": "N", "light_map": "L", "material_map": "M", "diffuse": "D"},
		},
		{
			name:          "other shader branch",
			diffuse:       "D",
			branchDiffuse: "L",
			want:          map[string]string{"normal_map": "N", "light_map": "L", "material_map": "M", "diffuse": "D"},
		},
		// A linear ps-t3 is no color map, so the slots keep their generic handling.
		{name: "linear ps-t3", diffuse: "DLinear", want: map[string]string{"diffuse": "N"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			withConditions := func(assignment modelViewerDirectTextureAssignment, conditions ModelViewerDNF) modelViewerDirectTextureAssignment {
				if tt.branchDiffuse != "" {
					assignment.conditions = conditions
				}
				return assignment
			}
			normal := withConditions(assignment("diffuse", "N"), fullSet)
			assignments := []modelViewerDirectTextureAssignment{normal}
			if tt.branchDiffuse != "" {
				assignments = append(assignments, withConditions(assignment("diffuse", tt.branchDiffuse), otherShader))
			}
			meshes := []modelViewerDirectMesh{{
				component:          "Component0",
				textureAssignments: assignments,
				textureDefaultFile: normal.file,
				slotTextureCandidates: []modelViewerDirectTextureAssignment{
					withConditions(assignment(modelViewerSlotTextureRole(1), "L"), fullSet),
					withConditions(assignment(modelViewerSlotTextureRole(2), "M"), fullSet),
					withConditions(assignment(modelViewerSlotTextureRole(3), tt.diffuse), fullSet),
				},
			}}

			attachSlotBoundDiffuse(nil, meshes, dir, true, false)

			mesh := meshes[0]
			got := make(map[string]string)
			var diffuses []string
			for _, assignment := range mesh.textureAssignments {
				name := strings.TrimSuffix(strings.TrimPrefix(assignment.file, "Textures/"), ".dds")
				if assignment.role == "diffuse" {
					diffuses = append(diffuses, name)
				}
				got[assignment.role] = name
			}
			wantDiffuses := []string{tt.want["diffuse"]}
			if tt.branchDiffuse != "" {
				wantDiffuses = []string{tt.branchDiffuse, tt.want["diffuse"]}
				got["diffuse"] = tt.want["diffuse"]
			}
			slices.Sort(diffuses)
			slices.Sort(wantDiffuses)
			if !maps.Equal(got, tt.want) || !slices.Equal(diffuses, wantDiffuses) ||
				mesh.textureDefaultFile != "Textures/"+tt.want["diffuse"]+".dds" {
				t.Fatalf(
					"roles = %v, diffuses = %v, default = %q, want %v and %v",
					got,
					diffuses,
					mesh.textureDefaultFile,
					tt.want,
					wantDiffuses,
				)
			}
		})
	}
}
