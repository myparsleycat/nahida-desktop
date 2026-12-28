package modelviewer

import (
	"math"
	"slices"
	"testing"
)

func originalTestPart(role string, x float32, uv float32) CharacterOriginalPart {
	var part CharacterOriginalPart
	part.Role = role
	for i := range 20 {
		y := float32(i) * 0.01
		part.Positions = append(part.Positions, x, y, 0)
		part.UVs = append(part.UVs, uv, y)
	}
	return part
}

func TestMatchCharacterOriginal(t *testing.T) {
	original := &CharacterOriginal{
		Game: "GIMI",
		Parts: []CharacterOriginalPart{
			originalTestPart(OriginalRoleFace, 0, 0.1),
			originalTestPart(OriginalRoleBody, 1, 0.2),
			originalTestPart(OriginalRoleBody, 2, 0.3),
			originalTestPart(OriginalRoleBrow, 3, 0.4),
		},
	}
	body := original.Parts[1]
	brow := original.Parts[3]
	remodel := original.Parts[1]
	remodel.UVs = slices.Clone(remodel.UVs)
	for i := 0; i < len(remodel.UVs); i += 2 {
		remodel.UVs[i] = 0.9
	}

	irises := slices.Clone(original.Parts[0].Positions)
	for i := 2; i < len(irises); i += 3 {
		irises[i] -= 0.008
	}
	meshes := []OriginalMatchMesh{
		{Positions: body.Positions, UVs: body.UVs},
		{Positions: brow.Positions, UVs: brow.UVs},
		{Positions: remodel.Positions, UVs: remodel.UVs},
		{Positions: irises},
	}
	match, err := MatchCharacterOriginal(t.Context(), original, meshes)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(match.HeadParts, []int{0}) {
		t.Errorf("HeadParts = %v, want the face behind the irises only", match.HeadParts)
	}
	if !slices.Equal(match.AbsentParts, []int{2}) {
		t.Errorf("AbsentParts = %v, want the removed body part", match.AbsentParts)
	}
	if want := []int{1, 3, 1, 0}; !slices.Equal(match.Sources, want) {
		t.Errorf("Sources = %v, want %v", match.Sources, want)
	}

	original.Game = "EFMI"
	match, err = MatchCharacterOriginal(t.Context(), original, meshes)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{1, 3, -1, -1}; !slices.Equal(match.Sources, want) {
		t.Errorf("EFMI Sources = %v, want %v without the remodelled UVs", match.Sources, want)
	}
}

func TestOriginalMatchCellOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		far  float32
	}{
		{"dense", 0.1}, {"sparse", 1000000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The first UV match in cell order wins, even when the next cell has a closer vertex.
			parts := []CharacterOriginalPart{
				originalTestPart(OriginalRoleBody, 0.0001, 0.4),
				originalTestPart(OriginalRoleBody, -0.001, 0.4),
				originalTestPart(OriginalRoleBody, tc.far, 0.8),
			}
			original := &CharacterOriginal{Game: "ZZMI", Parts: parts}
			match, err := MatchCharacterOriginal(t.Context(), original, []OriginalMatchMesh{
				{Positions: parts[0].Positions, UVs: parts[0].UVs},
				{Positions: parts[0].Positions},
				{Positions: parts[2].Positions, UVs: parts[2].UVs},
			})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(match.Sources, []int{1, 0, 2}) {
				t.Fatalf("match sources = %v", match.Sources)
			}
		})
	}
}

// A mod that draws its own eye hides the eyelid shadow split from the original eye too, though it covers only the
// iris.
func TestMatchCharacterOriginalSplitEyeCoveredTogether(t *testing.T) {
	iris := originalTestPart(OriginalRoleEye, 0, 0.1)
	iris.splitFrom = 1
	shadow := originalTestPart(OriginalRoleEye, 0.5, 0.2)
	shadow.Positions = shadow.Positions[:15]
	shadow.splitFrom = 1
	original := &CharacterOriginal{Game: "ZZMI", Parts: []CharacterOriginalPart{iris, shadow}}

	match, err := MatchCharacterOriginal(t.Context(), original, []OriginalMatchMesh{{Positions: iris.Positions}})
	if err != nil {
		t.Fatal(err)
	}
	if len(match.HeadParts) != 0 {
		t.Errorf("HeadParts = %v, want neither piece of the covered eye", match.HeadParts)
	}

	conditions := ModelViewerDNF{{{Var: "expression", Value: "1"}}}
	match, err = MatchCharacterOriginal(t.Context(), original, []OriginalMatchMesh{
		{Positions: iris.Positions[:27], UVs: iris.UVs[:18], Conditions: conditions},
		{Positions: iris.Positions[27:], UVs: iris.UVs[18:], Conditions: conditions},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(match.HeadParts, []int{0, 1}) ||
		!slices.Equal(match.HeadReplacements[0], []int{0, 1}) ||
		!slices.Equal(match.HeadReplacements[1], []int{0, 1}) {
		t.Errorf("conditional eye coverage: heads %v, replacements %v", match.HeadParts, match.HeadReplacements)
	}

	original.Parts = append(original.Parts, originalTestPart(OriginalRoleBrow, 1, 0.3))
	match, err = MatchCharacterOriginal(t.Context(), original, []OriginalMatchMesh{{
		Positions:  slices.Concat(iris.Positions[:30], shadow.Positions, original.Parts[2].Positions[:24]),
		Conditions: conditions,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(match.HeadParts, []int{0, 1, 2}) ||
		!slices.Equal(match.HeadReplacements[0], []int{0}) ||
		!slices.Equal(match.HeadReplacements[1], []int{0}) {
		t.Errorf(
			"conditional draw spanning eye layers: heads %v, replacements %v",
			match.HeadParts,
			match.HeadReplacements,
		)
	}
}

func TestEFMIFaceBrowCoverage(t *testing.T) {
	face := originalTestPart(OriginalRoleFace, 0, 0.3)
	brow := originalTestPart(OriginalRoleBrow, 0.003, 0.6)
	brow.Positions = brow.Positions[:15]
	brow.UVs = brow.UVs[:10]
	face.Mesh, brow.Mesh = "head", "head"
	original := &CharacterOriginal{Game: "EFMI", Parts: []CharacterOriginalPart{face, brow}}
	meshes := []OriginalMatchMesh{{Positions: face.Positions, UVs: face.UVs}}
	match, err := MatchCharacterOriginal(t.Context(), original, meshes)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(match.HeadParts, []int{1}) {
		t.Fatalf("head parts = %v, want the brows", match.HeadParts)
	}

	original.Parts[1].Mesh = "brow"
	meshes[0].Positions = slices.Concat(face.Positions, brow.Positions)
	meshes[0].UVs = slices.Concat(face.UVs, brow.UVs)
	match, err = MatchCharacterOriginal(t.Context(), original, meshes)
	if err != nil {
		t.Fatal(err)
	}
	if len(match.HeadParts) != 0 {
		t.Fatalf("original parts %v duplicate the merged face and brows", match.HeadParts)
	}

	meshes = []OriginalMatchMesh{
		{Positions: face.Positions, UVs: face.UVs},
		{Positions: brow.Positions[:6], UVs: brow.UVs[:4]},
	}
	match, err = MatchCharacterOriginal(t.Context(), original, meshes)
	if err != nil {
		t.Fatal(err)
	}
	if len(match.HeadParts) != 0 {
		t.Fatalf("original parts %v duplicate a separate, simplified brow draw", match.HeadParts)
	}
}

func TestCharacterOriginalEFMISkinLUT(t *testing.T) {
	skin := CharacterOriginalTexture{Name: "T_actor_common_femaleskincolor01_lut_D"}
	clothLUT := CharacterOriginalTexture{Name: "T_actor_common_cloth_lut_01_D"}
	colour := CharacterOriginalTexture{Name: "T_actor_x_cloth_01_D"}
	parts := []CharacterOriginalPart{
		{Role: OriginalRoleBody, Shader: "Qebg", Textures: map[string]CharacterOriginalTexture{"Qtvf": skin}},
		{Role: OriginalRoleFace, Shader: "Qebg", Textures: map[string]CharacterOriginalTexture{"Qtvf": skin}},
		{Role: OriginalRoleBody, Shader: "Qpgh", Textures: map[string]CharacterOriginalTexture{
			"Qy3l": colour, "Qtvf": clothLUT,
		}},
		// Brows and fur carry LUTs that do not give their colour.
		{Role: OriginalRoleBrow, Shader: "Qxkp", Textures: map[string]CharacterOriginalTexture{"Qtvf": skin}},
		{Role: OriginalRoleHair, Shader: "Qpgh", Textures: map[string]CharacterOriginalTexture{"Qtvf": clothLUT}},
	}
	original := &CharacterOriginal{Game: "EFMI", Parts: parts}
	for i, want := range []CharacterOriginalTexture{
		{Name: skin.Name, LUT: true}, {Name: skin.Name, LUT: true}, colour, {}, {},
	} {
		got, ok := original.Texture(i, OriginalTextureDiffuse)
		if ok != (want.Name != "") || got.Name != want.Name || got.LUT != want.LUT {
			t.Errorf("part %d diffuse = %+v, %v; want %+v", i, got, ok, want)
		}
	}
	original.Game = "SRMI"
	if got, ok := original.Texture(0, OriginalTextureDiffuse); ok {
		t.Errorf("SRMI diffuse = %+v, want none", got)
	}
}

func TestCharacterOriginalEFMIFaceColors(t *testing.T) {
	original := &CharacterOriginal{Game: "EFMI", Parts: []CharacterOriginalPart{
		{
			Role:     OriginalRoleFace,
			Material: "M_actor_pelica_face_01",
			Shader:   "Qebg",
			Textures: map[string]CharacterOriginalTexture{"Qtvf": {Name: "skin"}},
		},
		{Role: OriginalRoleBrow, Material: "M_actor_pelica_brow_01"},
		{Role: OriginalRoleEye, Material: "M_actor_pelica_iris_01"},
	}}
	for i, want := range []string{"T_actor_pelica_face_01_D", "T_actor_pelica_face_01_D", "T_actor_pelica_iris_01_D"} {
		texture, ok := original.Texture(i, OriginalTextureDiffuse)
		if !ok || texture.Name != want || texture.LUT {
			t.Fatalf("part %d diffuse = %q, want %q", i, texture.Name, want)
		}
		if _, err := (&Service{}).LoadCharacterOriginalTexture(t.Context(), texture, nil); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCharacterOriginalEFMISharedMaterialName(t *testing.T) {
	original := &CharacterOriginal{Game: "EFMI", Parts: []CharacterOriginalPart{{
		Material: "M_actor_chen_body_01", Role: OriginalRoleBody, Shader: efmiSkinShader,
	}}}
	for character, want := range map[string]string{
		"chen-qianyu": "T_actor_chen_body_01_D",
		"fluorite":    "T_actor_bounda_body_01_D",
	} {
		original.Character = character
		texture, ok := original.Texture(0, OriginalTextureDiffuse)
		if !ok || texture.Name != want {
			t.Errorf("%s diffuse = %q, want %q", character, texture.Name, want)
		}
	}
}

func TestCharacterOriginalWWMIShadingMaps(t *testing.T) {
	t.Parallel()
	original := CharacterOriginal{Game: "WWMI", Parts: []CharacterOriginalPart{
		{Role: OriginalRoleFace, Textures: map[string]CharacterOriginalTexture{
			"MaskTex": {Name: "Face_SDF"}, "TypeMask": {Name: "Face_ID"}, "Ramp": {Name: "Skin"},
		}},
		{Role: OriginalRoleHair, Textures: map[string]CharacterOriginalTexture{"MaskTex": {Name: "Hair_HM"}}},
	}}
	for role, want := range map[string]string{
		OriginalTextureLight: "Face_SDF", OriginalTextureMaterial: "Face_ID", OriginalTextureRamp: "Skin",
	} {
		if texture, ok := original.Texture(0, role); !ok || texture.Name != want {
			t.Errorf("face %s = %q, want %q", role, texture.Name, want)
		}
	}
	if texture, ok := original.Texture(1, OriginalTextureLight); !ok || texture.Name != "Hair_HM" {
		t.Errorf("hair mask = %q, want Hair_HM", texture.Name)
	}
}

func TestCharacterOriginalEFMIPackedMaps(t *testing.T) {
	original := &CharacterOriginal{Game: "EFMI", Parts: []CharacterOriginalPart{
		{Role: OriginalRoleBody, Shader: "Qpgh", Textures: map[string]CharacterOriginalTexture{
			"Qy3l": {Name: "T_actor_x_cloth_01_P"},
		}},
		{Role: OriginalRoleHair, Shader: "Qktu", Textures: map[string]CharacterOriginalTexture{
			"baseColorTexture": {Name: "T_actor_x_hair_01_D"},
			"Qy3l":             {Name: "T_actor_x_hair_01_M"},
		}},
	}}
	for i, part := range original.Parts {
		color, ok := original.Texture(i, OriginalTextureDiffuse)
		wantColor, hasColor := part.Textures["baseColorTexture"]
		if ok != hasColor || color.Name != wantColor.Name {
			t.Errorf("part %d diffuse = %q, want %q", i, color.Name, wantColor.Name)
		}
		if light, ok := original.Texture(i, OriginalTextureLight); !ok || light.Name != part.Textures["Qy3l"].Name {
			t.Errorf("part %d light map = %q, want %q", i, light.Name, part.Textures["Qy3l"].Name)
		}
	}
}

func TestCharacterOriginalFaceShaded(t *testing.T) {
	faceMap := CharacterOriginalTexture{Name: "FaceLightmap", Color: characterFileEntry{SHA256: "a"}}
	shadow := CharacterOriginalTexture{Name: "Face01_Shadow", Color: characterFileEntry{SHA256: "b"}}
	hair := CharacterOriginalTexture{Name: "Hair_Lightmap", Color: characterFileEntry{SHA256: "c"}}
	original := &CharacterOriginal{Game: "GIMI", Parts: []CharacterOriginalPart{
		{Role: OriginalRoleFace, Material: "Mat_Face", Textures: map[string]CharacterOriginalTexture{
			"_FaceMapTex": faceMap, "_LightMapTex": shadow,
		}},
		// Nicole's eye area has a material of its own that samples the face's maps.
		{Role: OriginalRoleEye, Material: "Mat_Eye", Textures: map[string]CharacterOriginalTexture{
			"_FaceMapTex": faceMap, "_LightMapTex": shadow,
		}},
		{Role: OriginalRoleEye, Material: "Mat_Pupil", Textures: map[string]CharacterOriginalTexture{
			"_LightMapTex": hair,
		}},
		{Role: OriginalRoleBrow, Material: "Mat_Face"},
	}}

	for i, want := range []bool{true, true, false, true} {
		if got := original.FaceShaded(i); got != want {
			t.Errorf("part %d FaceShaded = %v, want %v", i, got, want)
		}
	}
	for i, want := range []string{"", "", hair.Name, ""} {
		got, ok := original.Texture(i, OriginalTextureLight)
		if ok != (want != "") || got.Name != want {
			t.Errorf("part %d light = %q, %v; want %q", i, got.Name, ok, want)
		}
	}
}

func TestMatchCharacterOriginalKeptHair(t *testing.T) {
	body := originalTestPart(OriginalRoleBody, 0, 0.2)
	body.Mesh = "Body"
	hair := originalTestPart(OriginalRoleHair, 1, 0.4)
	hair.Mesh = "Hair"
	secondHair := originalTestPart(OriginalRoleHair, 2, 0.5)
	secondHair.Mesh = hair.Mesh
	near := func(part CharacterOriginalPart, uv float32) OriginalMatchMesh {
		var mesh OriginalMatchMesh
		for v := range len(part.Positions) / 3 {
			mesh.Positions = append(mesh.Positions, part.Positions[v*3], part.Positions[v*3+1], 0.012)
			mesh.UVs = append(mesh.UVs, uv, part.UVs[v*2+1])
		}
		return mesh
	}
	join := func(a, b OriginalMatchMesh) OriginalMatchMesh {
		return OriginalMatchMesh{
			Positions: slices.Concat(a.Positions, b.Positions),
			UVs:       slices.Concat(a.UVs, b.UVs),
		}
	}
	// The hood lies within the cover distance of the hair but belongs to the body mesh, as in a mod that replaces
	// only the body draw.
	hooded := join(OriginalMatchMesh{Positions: body.Positions, UVs: body.UVs}, near(hair, 0.9))
	// Seven vertices cover 35% of one primitive and 17.5% of the two-primitive mesh.
	partial := func(mesh OriginalMatchMesh) OriginalMatchMesh {
		const vertices = 7
		return OriginalMatchMesh{Positions: mesh.Positions[:vertices*3], UVs: mesh.UVs[:vertices*2]}
	}
	accessory := partial(near(hair, 0.9))
	secondDraw := partial(near(secondHair, 0.9))
	bodyDraw := near(body, 0.9)
	partialBody := partial(bodyDraw)

	tests := []struct {
		name         string
		game         string
		bangs        bool
		twoHairParts bool
		sharedMesh   bool
		meshes       []OriginalMatchMesh
		want         []int
		wantSources  []int
	}{
		{name: "body only", game: "SRMI", meshes: []OriginalMatchMesh{hooded}, want: []int{1}},
		{
			name:   "hair replaced",
			game:   "SRMI",
			meshes: []OriginalMatchMesh{hooded, {Positions: hair.Positions, UVs: hair.UVs}},
		},
		{
			name:   "unmatched mesh over the hair",
			game:   "SRMI",
			meshes: []OriginalMatchMesh{hooded, join(near(hair, 0.9), near(body, 0.9))},
		},
		{
			name:         "accessory near one of two hair parts",
			game:         "ZZMI",
			twoHairParts: true,
			meshes:       []OriginalMatchMesh{hooded, accessory},
			want:         []int{1, 2},
			wantSources:  []int{0, 1},
		},
		{
			name:         "draws with different UVs together replace the hair",
			game:         "ZZMI",
			twoHairParts: true,
			meshes:       []OriginalMatchMesh{hooded, accessory, secondDraw},
			wantSources:  []int{0, 1, 2},
		},
		{
			name:         "position match and unmatched draw together replace the hair",
			game:         "ZZMI",
			twoHairParts: true,
			meshes:       []OriginalMatchMesh{hooded, accessory, join(secondDraw, partialBody)},
			wantSources:  []int{0, 1, -1},
		},
		{
			name:         "overlapping draws keep both hair parts",
			game:         "SRMI",
			twoHairParts: true,
			meshes:       []OriginalMatchMesh{hooded, accessory, join(accessory, partialBody)},
			want:         []int{1, 2},
			wantSources:  []int{0, 1, -1},
		},
		{
			name:        "non-hair position match replaces a shared draw",
			game:        "ZZMI",
			sharedMesh:  true,
			meshes:      []OriginalMatchMesh{bodyDraw},
			wantSources: []int{0},
		},
		{name: "one draw for the whole body", game: "GIMI", meshes: []OriginalMatchMesh{hooded}},
		{
			name:   "GIMI keeps separate bangs",
			game:   "GIMI",
			bangs:  true,
			meshes: []OriginalMatchMesh{hooded},
			want:   []int{1},
		},
		{
			name:        "GIMI bangs replaced by a position match",
			game:        "GIMI",
			bangs:       true,
			meshes:      []OriginalMatchMesh{hooded, accessory},
			wantSources: []int{0, 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bodyPart := body
			hairPart := hair
			if tt.bangs {
				hairPart.Mesh = "Bang"
			}
			if tt.sharedMesh {
				bodyPart.Mesh = hairPart.Mesh
			}
			original := &CharacterOriginal{Game: tt.game, Parts: []CharacterOriginalPart{bodyPart, hairPart}}
			if tt.twoHairParts {
				original.Parts = append(original.Parts, secondHair)
			}
			match, err := MatchCharacterOriginal(t.Context(), original, tt.meshes)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(match.KeptParts, tt.want) {
				t.Errorf("KeptParts = %v, want %v (Sources %v)", match.KeptParts, tt.want, match.Sources)
			}
			if tt.wantSources != nil && !slices.Equal(match.Sources, tt.wantSources) {
				t.Errorf("Sources = %v, want %v", match.Sources, tt.wantSources)
			}
		})
	}
}

// Auto character forms pick the form whose original covers the most of a mod, so the score must separate forms and
// ignore overlay cards that sit over another form's geometry.
func TestOriginalCoverage(t *testing.T) {
	adult := &CharacterOriginal{Game: "ZZMI", Parts: []CharacterOriginalPart{originalTestPart(OriginalRoleBody, 0, 0)}}
	child := &CharacterOriginal{Game: "ZZMI", Parts: []CharacterOriginalPart{
		originalTestPart(OriginalRoleBody, 0.1, 0),
		originalTestPart(OriginalRoleOverlay, 0, 0),
	}}
	accessory := originalTestPart(OriginalRoleBody, 1, 0).Positions[:30]
	meshes := []OriginalMatchMesh{{Positions: adult.Parts[0].Positions}, {Positions: accessory}}

	if got, want := OriginalCoverage(adult, meshes), 2.0/3; math.Abs(got-want) > 1e-9 {
		t.Errorf("adult coverage = %v, want %v", got, want)
	}
	if got := OriginalCoverage(child, meshes); got != 0 {
		t.Errorf("child coverage = %v, want 0", got)
	}
}
