package ui

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

func TestBlinkOverDefaultExpression(t *testing.T) {
	now := time.Unix(100, 0)
	for _, test := range []struct {
		name        string
		left, right float32
		openLeft    float32
		preset      string
		want        [3]float32
	}{
		{"closed at rest", 0.96, 1.04, 0, "", [3]float32{0.96, 1.04, 0}},
		{"smile keeps closed eyes", 1, 1, 0, "smile", [3]float32{1, 1, 1}},
		{"close only the open eye", 1, 0, 0, "closed", [3]float32{1, 1, 0}},
		{"wink keeps the smile", 1, 1, 0, "wink", [3]float32{1, 1, 1}},
		{"close after open offsets default", 1, 1, 1, "closed", [3]float32{1, 1, 0}},
		{"wink after partial opening", 1, 0, 0.5, "wink", [3]float32{1, 0, 1}},
		{"close after slight opening", 1, 1, 0.125, "closed", [3]float32{1, 1, 0}},
		{"preserve preset on a squint without resting closure", 0, 0, -0.05, "closed", [3]float32{1.05, 1, 0}},
		{"small unrelated rest offsets", 0.03, -0.02, 0, "", [3]float32{1.03, 0.98, 0}},
	} {
		t.Run(test.name, func(t *testing.T) {
			part := &viewerOriginalPart{
				shown: true,
				mesh:  &viewerMesh{positions: make([]float32, 6), current: make([]float32, 12)},
			}
			o := &viewerOriginal{
				parts: []*viewerOriginalPart{part},
				data: &modelviewer.CharacterOriginal{Parts: []modelviewer.CharacterOriginalPart{{
					Positions: part.mesh.positions, Blink: []string{"Eye_WinkB_L", "Eye_WinkB_R"},
					Targets: []modelviewer.CharacterOriginalTarget{
						{Name: "Eye_Default", Default: 1, Positions: []float32{test.left, 0, 0, test.right, 0, 0}},
						{Name: "Eye_Open_L", Default: test.openLeft, Positions: []float32{-1, 0, 0, 0, 0, 0}},
						{Name: "Eye_WinkB_L", Positions: []float32{1, 0, 0, 0, 0, 0}},
						{Name: "Eye_WinkB_R", Positions: []float32{0, 0, 0, 1, 0, 0}},
						{Name: "Mouth_Smile01", Positions: []float32{0, 1, 0, 0, 0, 0}},
					},
				}}},
			}
			o.prepareMorphs()
			v := &ModelViewer{scene: &viewerScene{original: o}}
			v.expression = viewerExpression{preset: test.preset, blink: viewerBlink{start: now, armed: true}}
			v.expressOriginal(now.Add(blinkClose))
			vertices := part.mesh.current
			if got := [3]float32{vertices[0], vertices[6], vertices[1]}; got != test.want {
				t.Errorf("left eye, right eye, smile = %v, want %v", got, test.want)
			}
		})
	}
}

func TestBlinkAfterMotionOpensRestingEyes(t *testing.T) {
	part := &viewerOriginalPart{shown: true, mesh: &viewerMesh{
		positions: make([]float32, 6), current: make([]float32, 12),
	}}
	original := &viewerOriginal{
		parts: []*viewerOriginalPart{part},
		data: &modelviewer.CharacterOriginal{Parts: []modelviewer.CharacterOriginalPart{{
			Mesh: "face", Positions: part.mesh.positions, Blink: []string{"Fac_Eye_Close"},
			Targets: []modelviewer.CharacterOriginalTarget{
				{Name: "Neutral", Default: 1, Positions: []float32{1, 0, 0, 0, 1, 0}},
				{Name: "Fac_Eye_Close", Positions: []float32{1, 0, 0, 0, 0, 0}},
			},
		}}},
	}
	original.prepareMorphs()
	scene := &viewerScene{original: original}
	motion := &viewerMotion{
		scene: scene, motion: loadEyelidAtPartBoundary(t, "Neutral", [3]float32{1, 0.125, 0}),
		clips:   []modelviewer.ModelViewerAnimationClip{{ID: "fixture"}},
		posedAt: viewerMotionPoseAt{frame: 4, next: 4},
	}
	now := time.Unix(100, 0)
	v := &ModelViewer{scene: scene, charMotion: motion}
	v.expression.blink = viewerBlink{start: now, armed: true}
	if v.expressOriginal(now.Add(blinkClose)) || part.mesh.current[0] != 1 {
		t.Fatal("blink over the closed pose")
	}

	motion.posedAt.frame, motion.posedAt.next = 5, 5
	v.expressOriginal(now.Add(blinkClose + time.Millisecond))
	if got := part.mesh.current[0]; got != 0.125 {
		t.Fatalf("eye reopened into a pending blink at %g", got)
	}
	v.expressOriginal(v.expression.blink.start.Add(blinkClose))
	if eye, mouth := part.mesh.current[0], part.mesh.current[7]; eye != 1 || mouth != 0.125 {
		t.Errorf("next blink: eye = %g, mouth = %g, want 1 and 0.125", eye, mouth)
	}
}

func TestMotionEyeClosureSuppressesAutoBlink(t *testing.T) {
	part := &viewerOriginalPart{
		shown: true,
		mesh:  &viewerMesh{positions: make([]float32, 3), current: make([]float32, 6)},
	}
	o := &viewerOriginal{
		parts: []*viewerOriginalPart{part},
		data: &modelviewer.CharacterOriginal{Parts: []modelviewer.CharacterOriginalPart{{
			Mesh:      "face",
			Positions: part.mesh.positions,
			Blink:     []string{"Fac_Eye_Close"},
			Targets: []modelviewer.CharacterOriginalTarget{
				{Name: "Fac_Eye_Close", Positions: []float32{1, 0, 0}},
				{Name: "Fac_Eye_L_Wink", Positions: []float32{0, 1, 0}},
				{Name: "Fac_Eye_R_Wink", Positions: []float32{0, 0, 1}},
				{Name: "Fac_Eye_L_Open", Positions: []float32{0, -1, 0}},
				{Name: "Fac_Eye_R_Open", Positions: []float32{0, 0, -1}},
			},
		}}},
	}
	o.prepareMorphs()
	scene := &viewerScene{original: o}
	motion := &viewerMotion{
		scene: scene,
		clips: []modelviewer.ModelViewerAnimationClip{{ID: "happy"}},
		motion: &modelviewer.CharacterMotion{
			Clips: []modelviewer.CharacterMotionClip{{Name: "Happy", Frames: 2}},
			Morphs: []modelviewer.CharacterMotionMorph{{
				Mesh: "face",
				Targets: []string{
					"Fac_Eye_Close", "Fac_Eye_L_Wink", "Fac_Eye_R_Wink", "Fac_Eye_L_Open", "Fac_Eye_R_Open",
				},
			}},
		},
	}
	v := &ModelViewer{scene: scene, charMotion: motion}
	now := time.Unix(100, 0)

	o.morph = viewerOriginalMorph{motion: motion, valid: true}
	o.mapMotionMorphs(motion)
	o.morph.driven[0] = true
	weights := o.morph.weights[0]
	for _, test := range []struct {
		name    string
		weights []float32
		want    float32
	}{
		{name: "Happy wink", weights: []float32{0.0001, 0.2896, 0.2896, -0.2896, -0.2896}, want: 0.0001},
		{name: "open eyes with a residual close weight", weights: []float32{0.0872, 0, 0, 0, 0}, want: 1},
		{name: "open keys offset close weight", weights: []float32{0.35, 0, 0, 0.4, 0.4}, want: 1},
		{name: "one open eye does not cancel a wink", weights: []float32{0, 0.4, 0, 0, 0.4}, want: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			v.expression.blink = viewerBlink{start: now.Add(-blinkClose)}
			copy(weights, test.weights)
			v.expressOriginal(now)
			if got := part.mesh.current[0]; got != test.want {
				t.Errorf("blink contribution = %g, want %g", got, test.want)
			}
		})
	}

	t.Run("skip a blink that started while eyes were closed", func(t *testing.T) {
		start := now.Add(30 * time.Millisecond)
		// The redraw timer is already armed. Drive successive frames without posting to the UI thread.
		v.expression.blink = viewerBlink{start: start, armed: true}
		copy(weights, []float32{0, 0.2896, 0.2896, -0.2896, -0.2896})
		v.expressOriginal(now)
		clear(weights)
		v.expressOriginal(start.Add(blinkClose))
		if got := part.mesh.current[0]; got != 0 {
			t.Fatalf("first open frame = %g, want no blink contribution", got)
		}

		v.expressOriginal(v.expression.blink.start.Add(blinkClose))
		if got := part.mesh.current[0]; got != 1 {
			t.Errorf("next scheduled blink = %g, want full blink", got)
		}
	})

	t.Run("blink over the baseline of a segmented ZZMI loop", func(t *testing.T) {
		motion.motion.Game = "ZZMI"
		clip := &motion.motion.Clips[0]
		clip.Loop, clip.LoopStart, clip.LoopEnd, clip.Frames = true, 1, 3, 4
		motion.posedAt.frame, motion.posedAt.next = 1, 1
		o.morph.at = motion.posedAt
		baseline := []float32{0, 0.25, 0.25, -0.25, -0.25}
		copy(weights, baseline)
		v.expression.blink = viewerBlink{start: now, armed: true}

		for _, step := range []struct {
			at   time.Duration
			want []float32
		}{
			{at: blinkClose / 2, want: []float32{0.25, 0.1875, 0.1875, -0.1875, -0.1875}},
			{at: blinkClose, want: []float32{1, 0, 0, 0, 0}},
			{at: blinkSpan, want: baseline},
		} {
			v.expressOriginal(now.Add(step.at))
			if !slices.Equal(part.weights, step.want) {
				t.Errorf("eyelid weights at %v = %v, want %v", step.at, part.weights, step.want)
			}
		}

		for _, test := range []struct {
			name    string
			weights []float32
		}{
			{name: "one-sided wink", weights: []float32{0, 0.75, 0, -0.75, 0}},
			{name: "eyes held shut", weights: []float32{0, 1, 1, -1, -1}},
		} {
			t.Run(test.name, func(t *testing.T) {
				copy(weights, test.weights)
				v.expression.blink = viewerBlink{start: now, armed: true}
				v.expressOriginal(now.Add(blinkClose))
				if !slices.Equal(part.weights, test.weights) {
					t.Errorf("eyelid weights = %v, want %v", part.weights, test.weights)
				}
			})
		}
	})

	for _, ending := range []struct {
		name    string
		weights [3]float32
	}{
		{name: "ending with its own blink", weights: [3]float32{0.5, 1, 0.5}},
		{name: "ending with eyes held closed", weights: [3]float32{0.5, 0.5, 0.5}},
	} {
		t.Run(ending.name, func(t *testing.T) {
			v.charMotion = &viewerMotion{
				scene: scene, motion: loadEyelidAtPartBoundary(t, "Fac_Eye_Close", ending.weights),
				clips: []modelviewer.ModelViewerAnimationClip{{ID: "fixture"}},
			}
			for _, test := range []struct {
				name string
				at   viewerMotionPoseAt
				want float32
			}{
				{name: "still in loop", at: viewerMotionPoseAt{frame: 3, next: 4}, want: 1},
				{name: "from loop into ending", at: viewerMotionPoseAt{frame: 3, next: 4, t: 0.25}, want: 0.125},
				{name: "from ending to loop", at: viewerMotionPoseAt{frame: 6, next: 2, t: 0.75}, want: 0.125},
				{name: "ending no longer contributes", at: viewerMotionPoseAt{frame: 6, next: 2, t: 1}, want: 1},
				{name: "back in loop", at: viewerMotionPoseAt{frame: 2, next: 3}, want: 1},
			} {
				t.Run(test.name, func(t *testing.T) {
					v.charMotion.posedAt = test.at
					v.expression.blink = viewerBlink{start: now.Add(-blinkClose), armed: true}
					v.expressOriginal(now)
					if got := part.mesh.current[0]; got != test.want {
						t.Errorf("eyelid closure = %g, want %g", got, test.want)
					}
				})
			}
		})
	}

	for _, test := range []struct {
		name   string
		target string
		ending [3]float32
		at     viewerMotionPoseAt
		want   [2]float32
	}{
		{
			name: "positive Wink closes the eye", target: "Fac_Eye_L_Wink", ending: [3]float32{0.08, 0.7, 0.08},
			at: viewerMotionPoseAt{frame: 4, next: 4}, want: [2]float32{0, 0.08},
		},
		{
			name: "negative Wink opens the eye", target: "Fac_Eye_L_Wink", ending: [3]float32{0, -0.7, 0},
			at: viewerMotionPoseAt{frame: 4, next: 4}, want: [2]float32{1, 0},
		},
		{
			name: "negative Open closes the eye", target: "Fac_Eye_L_Open", ending: [3]float32{-0.08, -0.7, -0.08},
			at: viewerMotionPoseAt{frame: 4, next: 4}, want: [2]float32{0, 0.08},
		},
		{
			name: "negative Open closes the eye across parts", target: "Fac_Eye_L_Open",
			ending: [3]float32{-0.5, -0.5, -0.5},
			at:     viewerMotionPoseAt{frame: 3, next: 4, t: 0.25}, want: [2]float32{0, 0.125},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			v.charMotion = &viewerMotion{
				scene: scene, motion: loadEyelidAtPartBoundary(t, test.target, test.ending),
				clips: []modelviewer.ModelViewerAnimationClip{{ID: "fixture"}},
			}
			v.charMotion.posedAt = test.at
			v.expression.blink = viewerBlink{start: now.Add(-blinkClose), armed: true}
			v.expressOriginal(now)
			if got := [2]float32(part.mesh.current[:2]); got != test.want {
				t.Errorf("bilateral blink and left eyelid contributions = %v, want %v", got, test.want)
			}
		})
	}

	for _, test := range []struct {
		name string
		wink [3]float32
		open [3]float32
		at   viewerMotionPoseAt
		want [2]float32
	}{
		{
			name: "paired keys close the same eye", wink: [3]float32{0.04, 0.2, 0.04}, open: [3]float32{-0.04, -0.2, -0.04},
			at: viewerMotionPoseAt{frame: 4, next: 4}, want: [2]float32{0, 0.08},
		},
		{
			name: "paired keys close the same eye across parts",
			wink: [3]float32{0.2, 0.2, 0.2}, open: [3]float32{-0.2, -0.2, -0.2},
			at: viewerMotionPoseAt{frame: 3, next: 4, t: 0.25}, want: [2]float32{0, 0.1},
		},
		{
			name: "one key offsets the other", wink: [3]float32{0.04, 0.2, 0.04}, open: [3]float32{0.04, 0.2, 0.04},
			at: viewerMotionPoseAt{frame: 4, next: 4}, want: [2]float32{1, 0},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			v.charMotion = &viewerMotion{
				scene: scene,
				motion: loadEyelidsAtPartBoundary(t, []string{"Fac_Eye_L_Wink", "Fac_Eye_L_Open"}, [][3]float32{
					test.wink, test.open,
				}),
				clips: []modelviewer.ModelViewerAnimationClip{{ID: "fixture"}},
			}
			v.charMotion.posedAt = test.at
			v.expression.blink = viewerBlink{start: now.Add(-blinkClose), armed: true}
			v.expressOriginal(now)
			if got := [2]float32(part.mesh.current[:2]); got != test.want {
				t.Errorf("bilateral blink and left eyelid contributions = %v, want %v", got, test.want)
			}
		})
	}
}

func TestWinkOnSeparateMeshSuppressesAutoBlink(t *testing.T) {
	const open = "Fac_Eye_Open_L"
	motion := loadEyelidAtPartBoundary(t, open, [3]float32{-0.08, -0.7, -0.08})
	motion.Morphs[0].Mesh = "eyelashes"
	parts := []*viewerOriginalPart{
		{index: 0, shown: true, mesh: &viewerMesh{positions: make([]float32, 3), current: make([]float32, 6)}},
		{index: 1, shown: true, mesh: &viewerMesh{positions: make([]float32, 3), current: make([]float32, 6)}},
	}
	original := &viewerOriginal{
		parts: parts,
		data: &modelviewer.CharacterOriginal{Parts: []modelviewer.CharacterOriginalPart{
			{
				Mesh: "face", Positions: parts[0].mesh.positions, Blink: []string{"Fac_Eye_Close"},
				Targets: []modelviewer.CharacterOriginalTarget{{Name: "Fac_Eye_Close", Positions: []float32{1, 0, 0}}},
			},
			{
				Mesh: "eyelashes", Positions: parts[1].mesh.positions,
				Targets: []modelviewer.CharacterOriginalTarget{{Name: open, Positions: []float32{-1, 0, 0}}},
			},
		}},
	}
	original.prepareMorphs()
	scene := &viewerScene{original: original}
	now := time.Unix(100, 0)
	viewer := &ModelViewer{
		scene: scene,
		charMotion: &viewerMotion{
			scene: scene, motion: motion, posedAt: viewerMotionPoseAt{frame: 4, next: 4},
			clips: []modelviewer.ModelViewerAnimationClip{{ID: "fixture"}},
		},
		expression: viewerExpression{blink: viewerBlink{start: now.Add(-blinkClose), armed: true}},
	}
	viewer.expressOriginal(now)
	if got := parts[0].weights[0]; got != 0 {
		t.Errorf("bilateral auto blink over the separate wink = %g, want 0", got)
	}
	if got := parts[1].weights[0]; got != -0.08 {
		t.Errorf("authored wink = %g, want -0.08", got)
	}
}

func loadEyelidAtPartBoundary(t *testing.T, target string, ending [3]float32) *modelviewer.CharacterMotion {
	t.Helper()
	return loadEyelidsAtPartBoundary(t, []string{target}, [][3]float32{ending})
}

func loadEyelidsAtPartBoundary(t *testing.T, names []string, ending [][3]float32) *modelviewer.CharacterMotion {
	t.Helper()
	targets, err := json.Marshal(names)
	if err != nil {
		t.Fatal(err)
	}
	document := fmt.Appendf(nil, `{
		"extras":{"format":2,"character":"fixture","fps":10,"clips":[{
			"name":"Fixture","mode":"loop","segments":[
				{"part":"start","from":0,"to":0.2},{"part":"loop","from":0.2,"to":0.4},
				{"part":"end","from":0.4,"to":0.7}
			]
		}]},
		"nodes":[{"extras":{"morph":{"mesh":"face","targets":%s}}}],
		"skins":[{"joints":[0],"inverseBindMatrices":0}],
		"animations":[{"name":"Fixture","channels":[{"sampler":0,"target":{"node":0,"path":"weights"}}],
			"samplers":[{"output":1}]}],
		"accessors":[{"bufferView":0,"componentType":5126,"count":1,"type":"MAT4"},
			{"bufferView":1,"componentType":5126,"count":%d,"type":"SCALAR"}],
		"bufferViews":[{"byteLength":64},{"byteOffset":64,"byteLength":%d}]
	}`, targets, 7*len(names), 28*len(names))
	for len(document)%4 != 0 {
		document = append(document, ' ')
	}
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	bind := [16]float32{0: 1, 5: 1, 10: 1, 15: 1}
	weights := make([]float32, 7*len(names))
	for key, samples := range ending {
		for offset, weight := range samples {
			weights[(4+offset)*len(names)+key] = weight
		}
	}
	binarySize := uint32(binary.Size(bind) + binary.Size(weights))
	header := [5]uint32{0x46546c67, 2, 28 + uint32(len(document)) + binarySize, uint32(len(document)), 0x4e4f534a}
	if err := binary.Write(writer, binary.LittleEndian, header); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(document); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(
		binary.Write(writer, binary.LittleEndian, [2]uint32{binarySize, 0x004e4942}),
		binary.Write(writer, binary.LittleEndian, bind),
		binary.Write(writer, binary.LittleEndian, weights),
		writer.Close(),
	); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	name := fmt.Sprintf("%x.asset", sha256.Sum256(compressed.Bytes()))
	if err := os.WriteFile(filepath.Join(dir, name), compressed.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := modelviewer.WithWallpaperCharacterFiles(t.Context(), dir, "ZZMI", modelviewer.WallpaperCharacterAssets{
		{ID: "fixture", Motion: name},
	})
	motion, err := modelviewer.New().LoadCharacterMotion(ctx, "ZZMI", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	return motion
}
