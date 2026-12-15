package ui

import (
	"slices"
	"strings"
	"testing"

	"nahida.live/desktop/internal/mod/character"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

// The importer and the shaders agree on each game's ramp layout only through these files, and a ramp that is
// missing or reshaped falls back to the default shading without an error the user sees.
func TestBundledCharacterRampsMatchShaderLayout(t *testing.T) {
	t.Parallel()
	// Star Rail's hair is one material, so its ramps hold a single row pair.
	shapes := map[string]struct {
		heights []uint32
		alpha   bool
	}{
		"gimi": {[]uint32{20}, false},
		"srmi": {[]uint32{16, 2}, false},
		"efmi": {[]uint32{1}, true},
	}
	for game, shape := range shapes {
		data, err := characterToonGames[game]()
		if err != nil {
			t.Fatal(err)
		}
		checked := map[string]bool{}
		for id := range data.Characters {
			if _, ok := character.Lookup(strings.ToUpper(game), id); !ok {
				t.Errorf("%s/%s is not in the character catalog", game, id)
			}
			toon, err := loadCharacterToon(game, id)
			ramps := toon.ramps
			if err != nil || ramps == nil || ramps.body == "" {
				t.Errorf("%s/%s ramps = %+v, %v; want a body ramp", game, id, ramps, err)
				continue
			}
			for _, name := range ramps.names {
				if checked[name] {
					continue
				}
				checked[name] = true
				raw, err := readBundledToonMap(ramps.url(name))
				var texture *viewerTextureData
				if err == nil {
					texture, err = decodeViewerImage(raw)
				}
				if err != nil {
					t.Errorf("%s ramp %s: %v", game, name, err)
					continue
				}
				if texture.width != 256 || !slices.Contains(shape.heights, texture.height) {
					t.Errorf("%s ramp %s is %dx%d, want 256 wide and %v high",
						game, name, texture.width, texture.height, shape.heights)
				}
				if shape.alpha && texture.mips[0][3] == texture.mips[0][len(texture.mips[0])-1] {
					t.Errorf("%s ramp %s has flat alpha, want coverage rising across the ramp", game, name)
				}
			}
		}
	}
}

func TestCharacterRampForMesh(t *testing.T) {
	t.Parallel()
	ramps := characterRampsOf("efmi", []characterToonMaterial{
		{Role: "cloth", Indices: []int{300}, Textures: map[string]string{"_RD": "small_cloth"}},
		{Role: "hair", Indices: []int{40000}, Textures: map[string]string{"_RD": "hair"}},
		{Role: "face", Indices: []int{9000}, Textures: map[string]string{"_RD": "face"}},
		{Role: "cloth", Indices: []int{90000}, Textures: map[string]string{"_RD": "cloth"}},
		{Role: "body", Indices: []int{12000}, Textures: map[string]string{"_RD": "face"}},
	})
	mesh := func(indices int, mark func(*viewerMesh)) *viewerMesh {
		m := &viewerMesh{}
		m.info = modelviewer.ModelViewerMeshTransport{IndexCount: indices}
		if mark != nil {
			mark(m)
		}
		return m
	}

	for _, test := range []struct {
		name string
		mesh *viewerMesh
		want string
	}{
		{"stock index count", mesh(300, func(m *viewerMesh) { m.efmiHead = true }), "small_cloth"},
		{"remodelled face", mesh(8100, func(m *viewerMesh) { m.efmiHead, m.efmiFace = true, true }), "face"},
		{"other head mesh", mesh(5000, func(m *viewerMesh) { m.efmiHead = true }), "hair"},
		{"eye", mesh(200, func(m *viewerMesh) { m.efmiHead, m.toonEye = true, true }), ""},
		{"rest of the model", mesh(70000, nil), "cloth"},
	} {
		if got := ramps.rampFor(test.mesh); got != test.want {
			t.Errorf("%s: ramp = %q, want %q", test.name, got, test.want)
		}
	}
}

func TestGenshinOriginalDressMaterial(t *testing.T) {
	t.Parallel()
	materials := []characterToonMaterial{
		{Role: "body", Textures: map[string]string{"_PackedShadowRampTex": "body"}},
		{
			Role:     "body01",
			Floats:   map[string]float64{"_Shininess": 30},
			Textures: map[string]string{"_PackedShadowRampTex": "second"},
		},
		{
			Role:     "dress1",
			Floats:   map[string]float64{"_Shininess": 15},
			Textures: map[string]string{"_PackedShadowRampTex": "cloth"},
		},
		{
			Role: "dress2", Floats: map[string]float64{"_Shininess": 20},
			Textures: map[string]string{"_PackedShadowRampTex": "hair"},
		},
	}
	parts, err := characterMaterialsOf(gimiProfile, materials)
	if err != nil {
		t.Fatal(err)
	}
	part := modelviewer.CharacterOriginalPart{
		Mesh: "Body", Role: modelviewer.OriginalRoleBody, Material: "Avatar_Test_Mat_Dress2",
	}
	mesh := originalViewerMesh(part, "GIMI")
	if got := parts.forMesh(mesh); got.values[0][3] != 20 || got.ramp != "hair" {
		t.Errorf("Dress2 shininess/ramp = %v/%s, want 20/hair", got.values[0][3], got.ramp)
	}
	for _, tt := range []struct {
		component string
		shininess float32
		ramp      string
	}{
		{"TestDress02", 20, "hair"},
		{"TestBody1", 30, "second"},
		{"TestDress9", 15, "cloth"},
	} {
		t.Run(tt.component, func(t *testing.T) {
			t.Parallel()
			mod := &viewerMesh{info: modelviewer.ModelViewerMeshTransport{Component: tt.component}}
			markGenshinMeshes(&viewerScene{meshes: []*viewerMesh{mod}})
			if got := parts.forMesh(mod); got.values[0][3] != tt.shininess || got.ramp != tt.ramp {
				t.Errorf("shininess/ramp = %v/%s, want %v/%s", got.values[0][3], got.ramp, tt.shininess, tt.ramp)
			}
		})
	}

	mod := &viewerMesh{info: modelviewer.ModelViewerMeshTransport{Component: "TestE"}}
	scene := &viewerScene{
		transport: modelviewer.ModelViewerTransport{MaterialProfile: gimiProfile},
		meshes:    []*viewerMesh{mod},
	}
	scene.setOriginal(&viewerOriginal{
		genshinMatches: []modelviewer.GenshinMaterialMatch{{Part: &part, ByUV: true}},
	})
	if parts.forMesh(mod) != parts.forMesh(mesh) {
		t.Error("matched mod mesh did not inherit the original dress material")
	}
	scene.setOriginal(nil)
	if parts.forMesh(mod).values != parts.body {
		t.Error("mod kept the dress material after dropping the original")
	}
}

func TestGenshinMaterialMatchConfidence(t *testing.T) {
	t.Parallel()
	part := modelviewer.CharacterOriginalPart{
		Mesh: "Body", Role: modelviewer.OriginalRoleBody, Material: "Test_Mat_Body01",
		Positions: []float32{0, 0, 0, .01, 0, 0, 0, .01, 0}, UVs: []float32{0, 0, .1, 0, 0, .1},
	}
	sparse := modelviewer.OriginalMatchMesh{
		Positions: []float32{0, 0, 0, 1, 0, 0, 0, 1, 0},
		UVs:       []float32{1, 1, 1, 1, 1, 1},
	}
	near := modelviewer.OriginalMatchMesh{Positions: part.Positions, UVs: sparse.UVs}
	exact := modelviewer.OriginalMatchMesh{Positions: part.Positions, UVs: part.UVs}
	zeroUV := modelviewer.OriginalMatchMesh{Positions: part.Positions, UVs: make([]float32, len(part.UVs))}
	for _, tt := range []struct {
		name, component string
		mesh            modelviewer.OriginalMatchMesh
		stockUVs        []float32
		want            string
	}{
		{"sparse proximity", "TestA", sparse, part.UVs, ""},
		{"named before proximity", "TestDress2", near, part.UVs, "dress2"},
		{"unnamed with proximity", "TestB", near, part.UVs, "body01"},
		{"UV before name", "TestDress2", exact, part.UVs, "body01"},
		{"missing stock UV", "TestDress2", zeroUV, nil, "dress2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			data := &modelviewer.CharacterOriginal{Game: "GIMI", Parts: []modelviewer.CharacterOriginalPart{part}}
			data.Parts[0].UVs = tt.stockUVs
			match, err := modelviewer.MatchCharacterOriginal(
				t.Context(),
				data,
				[]modelviewer.OriginalMatchMesh{tt.mesh},
			)
			if err != nil {
				t.Fatal(err)
			}
			mod := &viewerMesh{info: modelviewer.ModelViewerMeshTransport{Component: tt.component}}
			scene := &viewerScene{
				transport: modelviewer.ModelViewerTransport{MaterialProfile: gimiProfile},
				meshes:    []*viewerMesh{mod},
			}
			scene.setOriginal(&viewerOriginal{genshinMatches: match.GenshinMaterials})
			if got := mod.genshinMaterial; got != tt.want {
				t.Errorf("material = %q, want %q", got, tt.want)
			}
		})
	}
}
