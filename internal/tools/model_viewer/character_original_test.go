package modelviewer

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestCompactOriginalSharedBuffer(t *testing.T) {
	positions := []float32{0, 0, 0, 1, 1, 1, 2, 2, 2, 3, 3, 3, 4, 4, 4, 5, 5, 5}

	used, rebased, err := compactOriginalIndices([]float32{5, 3, 4}, 6)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{3, 4, 5}; !slices.Equal(used, want) {
		t.Errorf("used = %v, want %v", used, want)
	}
	if want := []uint32{2, 0, 1}; !slices.Equal(rebased, want) {
		t.Errorf("indices = %v, want %v", rebased, want)
	}
	if got, want := compactOriginalVertices(positions, 3, used), positions[9:]; !slices.Equal(got, want) {
		t.Errorf("positions = %v, want %v", got, want)
	}

	if _, _, err := compactOriginalIndices([]float32{0, 1, 6}, 6); err == nil {
		t.Error("index past the buffer was accepted")
	}
}

func TestAhaOriginalFaceKeepsExpressionTags(t *testing.T) {
	var doc characterGLTF
	err := json.Unmarshal([]byte(`{
		"extras":{"format":1},
		"meshes":[{"primitives":[{"material":0,"indices":4,"extras":{"role":"face"},
			"attributes":{"POSITION":0,"JOINTS_0":1,"WEIGHTS_0":1,"COLOR_0":2,"COLOR_1":3}}]}],
		"materials":[{"name":"Nihilux_10_Mat_Face","extras":{"textures":{
			"_2DExpressionTex":{"color":{"file":"textures/atlas.webp","size":1}}
		}}}]
	}`), &doc)
	if err != nil {
		t.Fatal(err)
	}
	accessors := [][]float32{
		{0, 0, 0, 1, 0, 0, 0, 1, 0}, make([]float32, 12),
		{1, .5, 0, 1, 1, .5, 0, 1, 1, .5, 0, 1},
		{.21586053, 0, 0, 0, .2269659, 0, 0, 0, .27467734, 0, 0, 0}, {0, 1, 2},
	}
	part, err := readOriginalPart(
		&doc,
		"SRMI",
		0,
		0,
		nil,
		motionIdentity(),
		func(i, _ int) ([]float32, error) { return accessors[i], nil },
	)
	if err != nil {
		t.Fatal(err)
	}
	if want := []uint8{128, 128, 0, 255, 131, 128, 0, 255, 143, 128, 0, 255}; !slices.Equal(part.Colors, want) {
		t.Errorf("face colours = %v, want %v", part.Colors, want)
	}
}

func TestWWMIOriginalWinding(t *testing.T) {
	var doc characterGLTF
	if err := json.Unmarshal([]byte(`{
		"meshes":[{"primitives":[{"indices":3,
			"attributes":{"POSITION":0,"JOINTS_0":1,"WEIGHTS_0":1,"NORMAL":2}}]}]
	}`), &doc); err != nil {
		t.Fatal(err)
	}
	accessors := [][]float32{
		{0, 0, 0, 1, 0, 0, 0, 1, 0}, make([]float32, 12),
		{0, 0, 1, 0, 0, 1, 0, 0, 1}, {0, 2, 1},
	}
	for _, scale := range []float64{1, -1} {
		transform := motionIdentity()
		transform[0] = scale
		part, err := readOriginalPart(&doc, "WWMI", 0, 0, nil, transform,
			func(i, _ int) ([]float32, error) { return slices.Clone(accessors[i]), nil })
		if err != nil {
			t.Fatal(err)
		}
		b, c := part.Indices[1]*3, part.Indices[2]*3
		z := part.Positions[b]*part.Positions[c+1] - part.Positions[b+1]*part.Positions[c]
		if z*part.Normals[2] <= 0 {
			t.Errorf("scale %g: face points away from vertex normals", scale)
		}
	}
}

func TestOriginalGameVertexColors(t *testing.T) {
	var doc characterGLTF
	if err := json.Unmarshal([]byte(`{
		"meshes":[{"primitives":[{"indices":4,
			"attributes":{"POSITION":0,"JOINTS_0":1,"WEIGHTS_0":1,"COLOR_0":2,"COLOR_1":3}}]}]
	}`), &doc); err != nil {
		t.Fatal(err)
	}
	accessors := [][]float32{
		{0, 0, 0, 1, 0, 0, 0, 1, 0}, make([]float32, 12),
		{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1},
		{0, 1, 3360.0 / 65535, 0, .21586053, 1, 340.0 / 65535, .5, 0, 1, 3464.0 / 65535, 1},
		{0, 1, 2},
	}
	gameColors := []uint8{0, 255, 64, 0, 128, 255, 16, 128, 0, 255, 65, 255}
	white := []uint8{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255}
	for _, tt := range []struct {
		game, role string
		format     int
		want       []uint8
	}{
		{"SRMI", OriginalRoleHair, 1, gameColors},
		{"ZZMI", OriginalRoleFace, 1, gameColors},
		{"ZZMI", OriginalRoleHair, 1, gameColors},
		{"GIMI", OriginalRoleFace, 1, gameColors},
		{"GIMI", OriginalRoleHair, 1, gameColors},
		{"GIMI", OriginalRoleBody, 3, white},
	} {
		t.Run(tt.game+"/"+tt.role, func(t *testing.T) {
			doc.Extras.Format = tt.format
			doc.Meshes[0].Primitives[0].Extras.Role = tt.role
			part, err := readOriginalPart(
				&doc,
				tt.game,
				0,
				0,
				nil,
				motionIdentity(),
				func(i, _ int) ([]float32, error) {
					return slices.Clone(accessors[i]), nil
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(part.Colors, tt.want) {
				t.Errorf("vertex colours = %v, want %v", part.Colors, tt.want)
			}
		})
	}
}
