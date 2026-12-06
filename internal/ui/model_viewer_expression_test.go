package ui

import (
	"testing"
	"time"

	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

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
}
