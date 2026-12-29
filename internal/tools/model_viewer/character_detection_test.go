package modelviewer

import (
	"slices"
	"strings"
	"testing"

	"nahida.live/desktop/internal/mod/character"
)

func TestCharacterIndexesMatchOriginals(t *testing.T) {
	t.Parallel()
	for _, game := range character.Games() {
		load := characterIndexes[ModelViewerMaterialProfile(strings.ToLower(game))]
		if load == nil {
			t.Fatalf("no character index for %s", game)
		}
		index, err := load()
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range index.ids {
			if _, ok := character.Lookup(game, id); !ok {
				t.Errorf("%s/%s is not selectable", game, id)
			}
		}
	}
}

func TestDetectCharacterRequiresDistinctMatchingFeatures(t *testing.T) {
	t.Parallel()

	index := characterFeatureIndex{
		ids:       []string{"first", "second"},
		positions: make(map[[3]int16]int),
		vertices:  make(map[[5]int16]int),
	}
	for i := range 12 {
		x := int16(i)
		index.positions[[3]int16{x, 0, 0}] = i
		index.vertices[[5]int16{x, 0, 0, 0, 0}] = i
		index.vertices[[5]int16{x, 0, 0, 512, 0}] = characterSampleSize + i
	}

	for _, tc := range []struct {
		name   string
		points int
		other  int
		want   string
	}{
		{"repeated vertices", 9, 0, ""},
		{"fivefold lead", 12, 2, "first"},
		{"ambiguous UVs", 12, 3, ""},
		{"different winners", 12, 12, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mesh := &modelViewerMeshPayload{}
			for i := range tc.points {
				mesh.Positions = append(mesh.Positions, float32(i)/1000, 0, 0)
				u := float32(0)
				if i < tc.other {
					u = 0.5
				}
				mesh.UVs = append(mesh.UVs, u, 0)
				mesh.Indices = append(mesh.Indices, uint32(i))
			}
			scene := ModelViewerTransport{Meshes: make([]ModelViewerMeshTransport, 2)}
			repeated := *mesh
			repeated.Positions = slices.Clone(mesh.Positions)
			detector := characterDetector{index: &index, scale: 1000, matches: make(map[string]characterMatches)}
			got, err := detector.match(t.Context(), &scene, []modelViewerMeshPayload{*mesh, repeated})
			if err != nil || got != tc.want {
				t.Fatalf("detected %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestCharacterConflictAcrossForms(t *testing.T) {
	t.Parallel()
	index := characterFeatureIndex{
		ids:       []string{"first", "second", "third"},
		positions: make(map[[3]int16]int),
		vertices:  make(map[[5]int16]int),
	}
	mesh := func(owner, start, count int) *modelViewerMeshPayload {
		g := &modelViewerMeshPayload{}
		for i := range count {
			feature := owner*characterSampleSize + start + i
			x := int16(feature)
			index.positions[[3]int16{x, 0, 0}] = feature
			index.vertices[[5]int16{x, 0, 0, 0, 0}] = feature
			g.Positions = append(g.Positions, float32(x)/1000, 0, 0)
			g.UVs = append(g.UVs, 0, 0)
			g.Indices = append(g.Indices, uint32(i))
		}
		return g
	}
	main := mesh(0, 0, 60)
	parent := mesh(1, 0, 6)
	other := mesh(1, 0, 12)
	equal := mesh(1, 0, 60)
	shared := mesh(0, 0, 6)
	for _, tc := range []struct {
		name     string
		geometry *modelViewerMeshPayload
		shared   modelViewerMeshPayload
		grouped  bool
		siblings bool
		want     string
	}{
		{name: "unidentified accessory", geometry: parent, want: "first"},
		{name: "same character", geometry: main, want: "first"},
		{name: "conflicting character", geometry: other},
		{name: "conflict with parent geometry", geometry: mesh(1, 6, 6)},
		{name: "shared geometry masks a conflict", geometry: other, shared: *shared},
		{name: "catalog forms", geometry: other, grouped: true, want: "group"},
		{name: "tied catalog forms", geometry: equal, grouped: true, want: "group"},
		{name: "tied unrelated forms", geometry: equal},
		{name: "shared draw alone cannot confirm a form", geometry: parent, shared: *equal, grouped: true},
		{name: "shared draw cannot promote a clear winner", geometry: parent, shared: *other, grouped: true, want: "first"},
		{name: "shared winner conflicts with a specific form", geometry: parent, shared: *mesh(1, 0, 300), grouped: true},
		{name: "shared parent cannot resolve a tie", geometry: parent, shared: *equal, grouped: true, siblings: true},
		{name: "siblings with independent matches", geometry: equal, grouped: true, siblings: true, want: "group"},
		{name: "branch with parent geometry", geometry: mesh(1, 6, 7), grouped: true, want: "group"},
		{name: "catalog forms without a lead", geometry: equal, shared: *mesh(2, 0, 13), grouped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			scene := ModelViewerTransport{
				Forms:  []ModelViewerForm{{ID: "A"}, {ID: "B::alt"}},
				Meshes: []ModelViewerMeshTransport{{Form: "A"}, {Form: "B"}, {Form: "B::alt"}, {}},
			}
			if tc.siblings {
				scene.Forms[0].ID = "B::main"
				scene.Meshes[0].Form = "B::main"
				scene.Meshes[3].Form = "B"
			}
			features := index
			if tc.grouped {
				features.groups = map[string]string{"first": "group", "second": "group"}
			}
			detector := characterDetector{index: &features, scale: 1000, matches: make(map[string]characterMatches)}
			got, err := detector.match(
				t.Context(),
				&scene,
				[]modelViewerMeshPayload{*main, *parent, *tc.geometry, tc.shared},
			)
			if err != nil || got != tc.want {
				t.Fatalf("detected %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestCharacterVertexReuseAcrossBuffersAndForms(t *testing.T) {
	t.Parallel()
	const count = 50_000
	body := modelViewerMeshPayload{
		SourceIndices: make([]uint32, count),
		Positions:     make([]float32, 3*count),
		UVs:           make([]float32, 2*count),
		Indices:       []uint32{0, 1, 2},
	}
	for i := range body.SourceIndices {
		body.SourceIndices[i] = uint32(i)
	}
	index := characterFeatureIndex{
		ids:       []string{"first"},
		positions: make(map[[3]int16]int),
		vertices:  make(map[[5]int16]int),
	}
	// The face reuses the body's indices. Half of the vertices differ only in UV, the rest only in position.
	face := modelViewerMeshPayload{
		SourceIndices: body.SourceIndices[:12],
		Positions:     make([]float32, 36),
		UVs:           make([]float32, 24),
		Indices:       []uint32{0, 1, 2},
	}
	for i := range face.SourceIndices {
		x := int16(i + 1)
		face.Positions[3*i] = float32(x) / 1000
		var u int16
		if i < 6 {
			body.Positions[3*i] = face.Positions[3*i]
			face.UVs[2*i] = 0.5
			u = 512
		}
		index.positions[[3]int16{x, 0, 0}] = i
		index.vertices[[5]int16{x, 0, 0, u, 0}] = i
	}
	scene := ModelViewerTransport{
		Forms:  []ModelViewerForm{{ID: "A"}, {ID: "B"}},
		Meshes: []ModelViewerMeshTransport{{Form: "A"}, {Form: "A"}, {Form: "A"}, {Form: "B"}},
	}
	payloads := []modelViewerMeshPayload{body, body, face, face}
	if shouldCacheCharacterVertices(t.Context(), characterDraws(&scene, payloads)) {
		t.Fatal("drawing the same buffer twice enabled caching")
	}
	payloads[1].Positions = slices.Clone(body.Positions)
	if !shouldCacheCharacterVertices(t.Context(), characterDraws(&scene, payloads)) {
		t.Fatal("identical vertices did not enable caching")
	}
	detector := characterDetector{index: &index, scale: 1000, matches: make(map[string]characterMatches)}
	if _, err := detector.match(t.Context(), &scene, payloads); err != nil {
		t.Fatal(err)
	}
	for _, form := range scene.Forms {
		if detector.matches[form.ID].winner() != 0 {
			t.Errorf("missing face matches in form %s", form.ID)
		}
	}

	payloads[1].UVs = nil
	if shouldCacheCharacterVertices(t.Context(), characterDraws(&scene, payloads)) {
		t.Fatal("missing UVs counted as identical to zero UVs")
	}
}
