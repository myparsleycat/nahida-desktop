package ui

import (
	"image"
	"slices"
	"testing"

	"github.com/myparsleycat/fairy/d3d"

	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

func TestOriginalBangsFollowPresentedReplacement(t *testing.T) {
	part := &viewerOriginalPart{shown: true, bang: true, mesh: &viewerMesh{}, gpu: viewerMeshGPU{indexCount: 3}}
	replacement := &viewerMesh{}
	scene := &viewerScene{meshes: []*viewerMesh{replacement}}
	original := &viewerOriginal{
		scene: scene, data: &modelviewer.CharacterOriginal{Character: "odette"},
		parts: []*viewerOriginalPart{part}, bangs: []*viewerOriginalPart{part}, bangMeshes: []int{0}, bangBlocked: true,
	}
	scene.original = original
	viewer := &ModelViewer{scene: scene}
	for _, visible := range []bool{false, true, false} {
		viewer.toggleStates = []modelviewer.ViewerMeshState{{Visible: visible, PositionVariant: -1}}
		viewer.present()
		shown := len(original.draws(d3d.Device{}, nil, 0)) > 0
		if shown == visible {
			t.Errorf("replacement visible = %t, original drawn = %t", visible, shown)
		}
	}
	viewer.toggleOriginalPart(original, part)
	viewer.toggleStates[0].Visible = true
	viewer.present()
	viewer.toggleStates[0].Visible = false
	viewer.present()
	if len(original.draws(d3d.Device{}, nil, 0)) != 0 {
		t.Error("returning to the original Bang showed it after the user hid it")
	}
}

func TestOriginalEFMIHeadFollowsSelectedForm(t *testing.T) {
	original := &modelviewer.CharacterOriginal{Game: "EFMI", Parts: []modelviewer.CharacterOriginalPart{
		{Role: modelviewer.OriginalRoleFace, Positions: []float32{0, 0, 0, 0.03, 0, 0, 0, 0.03, 0}},
		{Role: modelviewer.OriginalRoleBrow, Positions: []float32{0, 0.003, 0}},
		{Role: modelviewer.OriginalRoleEye, Positions: []float32{0, 0.02, 0}},
		{Role: modelviewer.OriginalRoleOverlay},
	}}
	var meshes []modelviewer.OriginalMatchMesh
	var transport modelviewer.ModelViewerTransport
	for i, form := range []string{"First", "Second", "Second"} {
		source := viewerOriginalSource{
			info:      modelviewer.ModelViewerMeshTransport{Form: form, Conditions: modelviewer.ModelViewerDNF{{}}},
			positions: original.Parts[i].Positions,
		}
		mesh, err := source.matchMesh(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		meshes = append(meshes, mesh)
		transport.Meshes = append(transport.Meshes, source.info)
	}
	match, err := modelviewer.MatchCharacterOriginal(t.Context(), original, meshes)
	if err != nil {
		t.Fatal(err)
	}
	scene := &viewerScene{meshes: []*viewerMesh{{}, {}, {}}}
	o := &viewerOriginal{scene: scene}
	for _, index := range slices.Concat(match.HeadParts, match.OverlayParts) {
		o.parts = append(o.parts, &viewerOriginalPart{
			index: index, head: true, shown: true, headReplacements: match.HeadReplacements[index],
			mesh: originalViewerMesh(original.Parts[index], original.Game),
		})
	}
	for _, form := range []string{"First", "Second"} {
		_, states := modelviewer.EvaluateViewerState(transport, nil, form)
		for i, state := range states {
			scene.meshes[i].state = state
		}
		var shown []int
		for _, part := range o.parts {
			if o.shows(part) {
				shown = append(shown, part.index)
			}
		}
		want := []int{1, 2}
		if form == "Second" {
			want = []int{0, 3}
		}
		if !slices.Equal(shown, want) {
			t.Errorf("form %s shows original parts %v, want %v", form, shown, want)
		}
	}
}

func TestOriginalHairFollowsIndexBufferOverride(t *testing.T) {
	t.Parallel()

	part := &viewerOriginalPart{
		shown: true, hairReplacements: []int{0},
		mesh: &viewerMesh{}, gpu: viewerMeshGPU{indexCount: 3},
	}
	scene := &viewerScene{
		meshes: []*viewerMesh{{}},
		transport: modelviewer.ModelViewerTransport{Meshes: []modelviewer.ModelViewerMeshTransport{{
			Conditions:           modelviewer.ModelViewerDNF{{{Var: "hair", Value: "1"}}},
			OriginalHairOverride: modelviewer.ModelViewerDNF{{{Var: "hair", Value: "0", Negate: true}}},
		}}},
	}
	original := &viewerOriginal{scene: scene, parts: []*viewerOriginalPart{part}}
	scene.original = original
	viewer := &ModelViewer{scene: scene}
	for _, state := range []string{"0", "1", "2", "0"} {
		viewer.resolved, viewer.toggleStates = modelviewer.EvaluateViewerState(
			scene.transport,
			map[string]any{"hair": state},
			"",
		)
		viewer.present()
		if shown := len(original.draws(d3d.Device{}, nil, 0)) != 0; shown != (state == "0") {
			t.Errorf("hair=%s: original drawn = %t", state, shown)
		}
	}
}

func TestOriginalTextureFillUsesPresentedZZMIOverride(t *testing.T) {
	t.Parallel()

	original := &viewerOriginal{
		fills: map[int]viewerTextureFill{0: {fillDiffuse: "stock"}},
		sharedOverrides: map[int][]modelviewer.ModelViewerZZMITextureOverride{0: {{
			Role: modelviewer.OriginalTextureDiffuse,
			Variants: []modelviewer.ModelViewerTextureVariant{{
				Conditions: modelviewer.ModelViewerDNF{{{Var: "swap", Value: "1"}}},
				TexKey:     "shared",
			}},
		}}},
	}
	textures := map[string]viewerTextureGPU{"explicit": {}, "shared": {}}
	scene := &viewerScene{original: original, gpu: &viewerGPUSet{textures: textures}}
	scene.gpu.generated = map[string]viewerTextureGPU{"filtered": {}}
	original.scene = scene
	viewer := &ModelViewer{scene: scene, toggleStates: []modelviewer.ViewerMeshState{{Visible: true}}}
	for _, test := range []struct {
		name, want, bound string
		swap              int
	}{
		{name: "active hash", swap: 1, want: "shared"},
		{name: "inactive hash", swap: 0, want: "stock"},
		{name: "explicit slot", swap: 1, want: "explicit", bound: "explicit"},
		{name: "generated slot", swap: 1, want: "filtered", bound: "filtered"},
	} {
		viewer.updateOriginalVisibility(original, map[string]any{"swap": test.swap}, nil, "")
		state := original.fillState(0, modelviewer.ViewerMeshState{TexKey: test.bound}, scene.gpu)
		if state.TexKey != test.want {
			t.Errorf("%s: texture = %q, want %q", test.name, state.TexKey, test.want)
		}
	}
	if count := viewer.gameTextureCount(); count != 0 {
		t.Errorf("shared diffuse loaded without stock pixels: missing texture count = %d, want 0", count)
	}
	delete(textures, "shared")
	if state := original.fillState(0, modelviewer.ViewerMeshState{}, scene.gpu); state.TexKey != "stock" {
		t.Errorf("unavailable override: texture = %q, want stock", state.TexKey)
	}
	if count := viewer.gameTextureCount(); count != 1 {
		t.Errorf("neither diffuse loaded: missing texture count = %d, want 1", count)
	}
}

func TestGameTextureCountSkipsOverlayShadows(t *testing.T) {
	untextured := modelviewer.ViewerMeshState{Visible: true}
	textured := modelviewer.ViewerMeshState{Visible: true, TexKey: "body"}
	v := &ModelViewer{
		scene: &viewerScene{meshes: []*viewerMesh{{}, {overlayShadow: true}, {}}},
		toggleStates: []modelviewer.ViewerMeshState{
			untextured, untextured, textured,
		},
	}
	if got := v.gameTextureCount(); got != 1 {
		t.Errorf("gameTextureCount = %d, want 1 without the overlay shadow", got)
	}
}

func TestOriginalLUTWhite(t *testing.T) {
	// A 2³ LUT as LoadCharacterOriginalTexture returns it: rows flipped, so the file's top row (green at its
	// maximum) comes last. Each texel holds its own red, green and blue input in the low bits.
	lut := image.NewNRGBA(image.Rect(0, 0, 4, 2))
	for y := range 2 {
		for x := range 4 {
			i := y*lut.Stride + x*4
			lut.Pix[i], lut.Pix[i+1], lut.Pix[i+2], lut.Pix[i+3] = uint8(x%2), uint8(y), uint8(x/2), 255
		}
	}
	white, err := originalLUTWhite(lut)
	if err != nil {
		t.Fatal(err)
	}
	if got := white.Pix; white.Rect.Dx() != 1 || white.Rect.Dy() != 1 || got[0] != 1 || got[1] != 1 || got[2] != 1 {
		t.Errorf("white = %v %v, want the texel of input (1, 1, 1)", white.Rect, got)
	}

	if _, err := originalLUTWhite(image.NewNRGBA(image.Rect(0, 0, 4, 4))); err == nil {
		t.Error("a 4x4 image passed as a LUT")
	}
}

func TestOriginalMotionNodeMapDuplicates(t *testing.T) {
	t.Run("different layout uses first duplicate node", func(t *testing.T) {
		motionNames := []string{"Root", "Head", "Neck", "Head"}
		originalNames := []string{"Root", "Head", "Other"}
		byName, sameLayout := originalMotionNodeMap(originalNames, len(motionNames), func(i int) string {
			return motionNames[i]
		})
		if sameLayout {
			t.Fatal("sameLayout = true for differing node lists")
		}
		target, ok := resolveOriginalMotionNode(1, originalNames, byName, sameLayout)
		if !ok || target != 1 {
			t.Errorf("resolved (%d, %v), want (1, true)", target, ok)
		}
	})

	t.Run("identical layout preserves exact node indices", func(t *testing.T) {
		names := []string{"Root", "End", "End"}
		byName, sameLayout := originalMotionNodeMap(names, len(names), func(i int) string {
			return names[i]
		})
		if !sameLayout {
			t.Fatal("sameLayout = false for identical node lists")
		}
		for _, want := range []int32{1, 2} {
			got, ok := resolveOriginalMotionNode(want, names, byName, sameLayout)
			if !ok || got != int(want) {
				t.Errorf("node %d resolved (%d, %v), want (%d, true)", want, got, ok, want)
			}
		}
	})
}

func TestAhaFaceExpressionsWithoutMorphs(t *testing.T) {
	part := modelviewer.CharacterOriginalPart{
		Role: modelviewer.OriginalRoleFace, Material: "Nihilux_10_Mat_Face",
		Textures: map[string]modelviewer.CharacterOriginalTexture{"_2DExpressionTex": {}},
		Indices:  []uint32{0, 1, 2, 3, 4, 5, 6, 7, 8}, Positions: make([]float32, 27),
		UVs1: make([]float32, 18), Colors: make([]byte, 36),
	}
	for v, tag := range []byte{143, 143, 143, 128, 128, 128, 131, 131, 131} {
		part.Colors[v*4], part.UVs1[v*2] = tag, .5
	}
	mesh := originalViewerMesh(part, "SRMI")
	upload := mesh.upload()
	gpu := viewerMeshGPU{indexCount: 9, expressionCounts: upload.expressionCounts}
	if got := upload.indices[:gpu.baseIndexCount()]; !slices.Equal(got, []uint32{3, 4, 5}) {
		t.Fatalf("default face draws vertices %v", got)
	}
	o := &viewerOriginal{expressionAtlas: "atlas", textures: map[string]viewerTextureGPU{"atlas": {}},
		parts: []*viewerOriginalPart{{shown: true, mesh: mesh, gpu: gpu}}}
	scene := &viewerScene{original: o, gpu: &viewerGPUSet{}}
	v := &ModelViewer{scene: scene}
	menu := v.expressionMenuItems(o)
	if len(menu) != 1 || len(menu[0].Submenu) != 2 {
		t.Fatalf("expression menu = %v", menu)
	}
	eyes, mouth := menu[0].Submenu[0].Submenu, menu[0].Submenu[1].Submenu
	eyes[1].OnClick()
	mouth[1].OnClick()
	eyes[0].OnClick()
	if selected, _ := scene.activeAhaExpression(); selected != [2]uint32{0, 13} {
		t.Errorf("returning eyes to default selected %v", selected)
	}
	o.parts[0].shown = false
	if selected, _ := scene.activeAhaExpression(); selected != [2]uint32{} {
		t.Errorf("hidden expression geometry still replaces the face: %v", selected)
	}
}

func TestPickAhaExpressionSurface(t *testing.T) {
	part := modelviewer.CharacterOriginalPart{
		Role: modelviewer.OriginalRoleFace, Material: "Nihilux_10_Mat_Face",
		Textures: map[string]modelviewer.CharacterOriginalTexture{"_2DExpressionTex": {}},
	}
	for i, tag := range []byte{131, 135, 129, 143} {
		x, z := float32(i%2)*2, float32(1-i/2)
		part.Positions = append(part.Positions, x, 0, z, x+1, 0, z, x, 1, z)
		for corner := range 3 {
			part.Indices = append(part.Indices, uint32(3*i+corner))
			part.Colors = append(part.Colors, tag, 0, 0, 255)
			part.UVs1 = append(part.UVs1, .5, .5)
		}
	}
	mesh := originalViewerMesh(part, "SRMI")
	scene := &viewerScene{
		meshes: []*viewerMesh{mesh},
		gpu: &viewerGPUSet{
			meshes: []viewerMeshGPU{{indexCount: 12, expressionCounts: mesh.upload().expressionCounts}},
		},
		original: &viewerOriginal{expressionAtlas: "atlas", textures: map[string]viewerTextureGPU{"atlas": {}}},
	}
	for _, tc := range []struct {
		selection [2]uint32
		faces     [2]int
	}{
		{[2]uint32{}, [2]int{2, 1}},
		{[2]uint32{1, 0}, [2]int{0, 1}},
		{[2]uint32{0, 13}, [2]int{2, 3}},
		{[2]uint32{5, 14}, [2]int{0, 3}},
	} {
		scene.ahaExpression = tc.selection
		for region, want := range tc.faces {
			hit, ok := hitScene(scene, vec3{.25 + float64(region)*2, .25, 3}, vec3{0, 0, -1})
			if !ok || hit.face != want {
				t.Errorf(
					"selection %v region %d picked face %d (%t), want %d",
					tc.selection,
					region,
					hit.face,
					ok,
					want,
				)
			}
		}
	}
}
