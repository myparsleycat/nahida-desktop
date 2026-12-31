package modelviewer

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nahida.live/desktop/internal/infra"
)

// mirroredTestMotion is a root with a left joint at mesh +X and a right joint at mesh -X, for a game whose mods
// mirror X; the clip moves the left joint 0.1 further along mesh +X.
func mirroredTestMotion(t *testing.T) *CharacterMotion {
	t.Helper()
	rest := func(x float64) motionTRS {
		return motionTRS{t: [3]float64{x, 0, 0}, r: [4]float64{0, 0, 0, 1}, s: [3]float64{1, 1, 1}}
	}
	m := &CharacterMotion{
		Game:  "GIMI",
		nodes: []motionNode{{parent: -1, rest: rest(0)}, {parent: 0, rest: rest(0.3)}, {parent: 0, rest: rest(-0.3)}},
		skins: [][]int{{1, 2}},
		Clips: []CharacterMotionClip{{
			Name: "reach", Frames: 1,
			channels: []motionChannel{{node: 1, path: motionTranslation, values: []float32{0.4, 0, 0}}},
		}},
	}
	locals := []motionTRS{m.nodes[0].rest, m.nodes[1].rest, m.nodes[2].rest}
	worlds, err := m.worlds(locals, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range m.nodes {
		m.nodes[i].world = worlds[i]
	}
	if err := m.bindSkeleton(motionIdentity()); err != nil {
		t.Fatal(err)
	}
	// The left joint's vertices sit at mod -X, the right joint's at mod +X.
	for _, x := range []float32{-0.3, 0.3} {
		node := int32(1)
		if x > 0 {
			node = 2
		}
		for _, y := range []float32{-0.01, 0, 0.01} {
			m.refs = append(m.refs, motionReference{
				position: [3]float32{x, y, 0}, nodes: [4]int32{node, -1, -1, -1}, weights: [4]float32{1},
			})
		}
	}
	return m
}

func TestPruneCharacterMotionCache(t *testing.T) {
	dir := t.TempDir()
	write := func(name string) string {
		t.Helper()
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return file
	}
	indexed := write("gimi/amber.new.glb.gz")
	otherCase := write("srmi/Kafka.New.glb.gz")
	stale := write("gimi/amber.old.glb.gz")
	partial := write("srmi/kafka.new.glb.gz.ntmp")
	nested := write("gimi/folder/file.bin")
	outside := write("file.txt")
	keep := []string{indexed, filepath.Join(dir, "srmi", "kafka.new.glb.gz")}

	if err := pruneCharacterCache(dir, keep); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]bool{
		indexed: true, otherCase: true, nested: true, outside: true, stale: false, partial: false,
	} {
		if _, err := os.Stat(file); (err == nil) != want {
			t.Errorf("%s exists = %v, want %v", file, err == nil, want)
		}
	}
	if err := pruneCharacterCache(filepath.Join(dir, "missing"), nil); err != nil {
		t.Errorf("missing cache: %v", err)
	}
}

func TestCharacterMotionPose_Evaluate(t *testing.T) {
	m := mirroredTestMotion(t)
	out := make([][12]float32, m.NodeCount())
	for _, game := range []string{"GIMI", "EFMI"} {
		m.Game = game
		if err := m.bindSkeleton(motionIdentity()); err != nil {
			t.Fatal(err)
		}
		if err := m.NewPose().Evaluate(0, 0, out); err != nil {
			t.Fatal(err)
		}

		// Moving along mesh +X moves a mirrored mod vertex along mod -X.
		if got := out[1][3]; math.Abs(float64(got)+0.1) > 1e-6 {
			t.Errorf("%s left joint moves mod X by %v, want -0.1", game, got)
		}
		if got := out[2]; got != viewerMotionTestIdentity {
			t.Errorf("%s right joint matrix = %v, want identity", game, got)
		}
	}
}

func TestCharacterMotionPose_EvaluateBetween(t *testing.T) {
	// The second key is a quarter turn about Z stored with a negated sign, the same rotation on the far hemisphere.
	half := math.Sqrt(0.5)
	m := &CharacterMotion{
		nodes: []motionNode{{parent: -1, rest: motionTRS{r: [4]float64{0, 0, 0, 1}, s: [3]float64{1, 1, 1}}}},
		Clips: []CharacterMotionClip{{
			Name: "turn", Frames: 2,
			channels: []motionChannel{
				{node: 0, path: motionRotation, values: []float32{0, 0, 0, 1, 0, 0, float32(-half), float32(-half)}},
				{node: 0, path: motionTranslation, values: []float32{0, 0, 0, 1, 2, 3}},
			},
		}},
	}
	m.nodes[0].world = motionIdentity()
	if err := m.bindSkeleton(motionIdentity()); err != nil {
		t.Fatal(err)
	}
	pose := m.NewPose()
	evaluate := func(frame, next int, at float64) [12]float32 {
		t.Helper()
		out := make([][12]float32, 1)
		if err := pose.EvaluateBetween(0, frame, next, at, out); err != nil {
			t.Fatal(err)
		}
		return out[0]
	}
	near := func(got, want [12]float32) bool {
		for i := range got {
			if math.Abs(float64(got[i]-want[i])) > 1e-5 {
				return false
			}
		}
		return true
	}

	for _, frame := range []int{0, 1} {
		out := make([][12]float32, 1)
		if err := pose.Evaluate(0, frame, out); err != nil {
			t.Fatal(err)
		}
		if got := evaluate(0, 1, float64(frame)); !near(got, out[0]) {
			t.Errorf("EvaluateBetween at %d = %v, want Evaluate's %v", frame, got, out[0])
		}
	}
	c := float32(half)
	want := [12]float32{c, -c, 0, 0.5, c, c, 0, 1, 0, 0, 1, 1.5}
	if got := evaluate(0, 1, 0.5); !near(got, want) {
		t.Errorf("halfway = %v, want an eighth turn about Z %v", got, want)
	}
}

func TestCharacterMotionPose_EvaluateFrom(t *testing.T) {
	m := mirroredTestMotion(t)
	m.Clips = append(m.Clips, CharacterMotionClip{Name: "rest", Frames: 1})
	pose := m.NewPose()
	if pose.Hold() {
		t.Fatal("Hold before any evaluation = true")
	}
	evaluate := func(hold float64, clip int) [][12]float32 {
		t.Helper()
		out := make([][12]float32, m.NodeCount())
		if err := pose.EvaluateFrom(hold, nil, clip, 0, 0, 0, out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	near := func(got, want [][12]float32) bool {
		for i := range got {
			for k := range got[i] {
				if math.Abs(float64(got[i][k]-want[i][k])) > 1e-6 {
					return false
				}
			}
		}
		return true
	}

	reach := evaluate(0, 0)
	if !pose.Hold() {
		t.Fatal("Hold after an evaluation = false")
	}
	if got := evaluate(1, 1); !near(got, reach) {
		t.Errorf("fully held = %v, want the held pose %v", got, reach)
	}
	rest := evaluate(0, 1)
	if got := rest[1][3]; got != 0 {
		t.Errorf("unheld rest moves the left joint by %v, want 0", got)
	}

	// A change of clip mid-fade holds the blended pose shown, not the clip it was fading from.
	halfway := evaluate(0.5, 1)
	if got := halfway[1][3]; math.Abs(float64(got)+0.05) > 1e-6 {
		t.Errorf("halfway moves the left joint by %v, want -0.05", got)
	}
	pose.Hold()
	if got := evaluate(1, 0); !near(got, halfway) {
		t.Errorf("held mid-fade = %v, want the blend shown %v", got, halfway)
	}
}

// A seam carries the jump between the pose its last frame moves on into and its entry frame, so a fully carried
// entry shows that continued pose and the carry fades towards the entry's own keys.
func TestCharacterMotionPose_EvaluateFromSeam(t *testing.T) {
	// The rotation turns 30 degrees about X in one frame, then cuts to a quarter turn about Y; moving on would have
	// turned it 60 degrees about X. The translation moves 1 along X, then cuts to (2.5, 1, 0).
	x30 := []float32{float32(math.Sin(math.Pi / 12)), 0, 0, float32(math.Cos(math.Pi / 12))}
	x60 := []float32{float32(math.Sin(math.Pi / 6)), 0, 0, float32(math.Cos(math.Pi / 6))}
	y90 := []float32{0, float32(math.Sqrt(0.5)), 0, float32(math.Sqrt(0.5))}
	turn := func(angle float64) []float32 {
		return []float32{float32(math.Sin(angle / 2)), 0, 0, float32(math.Cos(angle / 2))}
	}
	m := &CharacterMotion{
		nodes: []motionNode{{parent: -1, rest: motionTRS{r: [4]float64{0, 0, 0, 1}, s: [3]float64{1, 1, 1}}}},
		Clips: []CharacterMotionClip{
			{Name: "parts", Frames: 3, channels: []motionChannel{
				{node: 0, path: motionRotation, values: slices.Concat([]float32{0, 0, 0, 1}, x30, y90), limit: 1},
				{node: 0, path: motionTranslation, values: []float32{0, 0, 0, 1, 0, 0, 2.5, 1, 0}, limit: 5},
			}},
			{Name: "continued", Frames: 1, channels: []motionChannel{
				{node: 0, path: motionRotation, values: x60},
				{node: 0, path: motionTranslation, values: []float32{2, 0, 0}},
			}},
			// A scale that hides the node at the seam, as the hosted motions do, while it turns.
			{Name: "props", Frames: 3, channels: []motionChannel{
				{node: 0, path: motionScale, values: []float32{1, 1, 1, 0.001, 0.001, 0.001, 1, 1, 1}, limit: 2},
				{node: 0, path: motionRotation, values: slices.Concat([]float32{0, 0, 0, 1}, x30, y90), limit: 1},
			}},
			{Name: "mirrored", Frames: 3, channels: []motionChannel{
				{node: 0, path: motionScale, values: []float32{-1, 1, 1, -1, 1, 1, -1, 1, 1}, limit: 1},
			}},
			// A translation that holds still for most of the clip, then moves 1 a frame into a cut to 2.5.
			{Name: "starting", Frames: 9, channels: []motionChannel{
				newMotionChannel(0, motionTranslation, []float32{
					0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 2, 0, 0, 2.5, 0, 0,
				}),
			}},
			// A rotation about X that jitters for most of the clip, as baked keys do, then turns 0.1 a frame into a cut
			// to a quarter turn about Y.
			{Name: "turning", Frames: 9, channels: []motionChannel{
				newMotionChannel(0, motionRotation, slices.Concat(
					turn(0.4), turn(0.40001), turn(0.4), turn(0.40001), turn(0.4), turn(0.4), turn(0.5), turn(0.6), y90,
				)),
			}},
			{Name: "turned", Frames: 1, channels: []motionChannel{{node: 0, path: motionRotation, values: turn(0.7)}}},
			// A rotation that holds still, then flips 2 radians in one frame into the seam, past its limit.
			{Name: "flipping", Frames: 3, channels: []motionChannel{
				{node: 0, path: motionRotation, values: slices.Concat(turn(0), turn(2), turn(2)), limit: 0.5},
			}},
			{Name: "flipped", Frames: 1, channels: []motionChannel{{node: 0, path: motionRotation, values: turn(2)}}},
			// A translation that puts the node away 4 m from its rest offset into the seam and brings it back there.
			{Name: "parking", Frames: 3, channels: []motionChannel{
				{node: 0, path: motionTranslation, values: []float32{0, 0, 0, 4, 0, 0, 0, 0, 0}, limit: 5},
			}},
		},
	}
	m.nodes[0].world = motionIdentity()
	if err := m.bindSkeleton(motionIdentity()); err != nil {
		t.Fatal(err)
	}
	pose := m.NewPose()
	evaluate := func(clip, frame int, seam CharacterMotionSeam) [12]float32 {
		t.Helper()
		out := make([][12]float32, 1)
		if err := pose.EvaluateFrom(0, []CharacterMotionSeam{seam}, clip, frame, frame, 0, out); err != nil {
			t.Fatal(err)
		}
		return out[0]
	}
	near := func(got, want [12]float32) bool {
		for i := range got {
			if math.Abs(float64(got[i]-want[i])) > 1e-5 {
				return false
			}
		}
		return true
	}

	entry, continued := evaluate(0, 2, CharacterMotionSeam{}), evaluate(1, 0, CharacterMotionSeam{})
	if got := evaluate(0, 2, CharacterMotionSeam{Last: 1, Entry: 2, Weight: 1}); !near(got, continued) {
		t.Errorf("fully carried entry = %v, want the continued pose %v", got, continued)
	}
	if got := evaluate(0, 2, CharacterMotionSeam{Last: 1, Entry: 2, Weight: 0}); !near(got, entry) {
		t.Errorf("uncarried entry = %v, want its own pose %v", got, entry)
	}
	if got := evaluate(0, 2, CharacterMotionSeam{Last: 1, Entry: 2, Weight: 0.5})[3]; math.Abs(
		float64(got)-2.25,
	) > 1e-5 {
		t.Errorf("half carried entry moves X to %v, want 2.25", got)
	}

	if got, want := evaluate(2, 2, CharacterMotionSeam{Last: 1, Entry: 2, Weight: 1}), evaluate(
		2,
		2,
		CharacterMotionSeam{},
	); !near(got, want) {
		t.Errorf("fully carried entry of a node shown there = %v, want the entry's own pose %v", got, want)
	}
	if got := evaluate(9, 2, CharacterMotionSeam{Last: 1, Entry: 2, Weight: 1})[3]; got != 0 {
		t.Errorf("fully carried entry of a node brought back moves X to %v, want the entry's 0", got)
	}
	if got := evaluate(3, 2, CharacterMotionSeam{Last: 1, Entry: 2, Weight: 1})[0]; got != -1 {
		t.Errorf("fully carried mirrored scale X = %v, want its -1", got)
	}
	if got := evaluate(4, 8, CharacterMotionSeam{Last: 7, Entry: 8, Weight: 1})[3]; math.Abs(float64(got)-3) > 1e-5 {
		t.Errorf("fully carried entry of a channel still before it moves X to %v, want 3", got)
	}
	if got, want := evaluate(
		5,
		8,
		CharacterMotionSeam{Last: 7, Entry: 8, Weight: 1},
	), evaluate(
		6,
		0,
		CharacterMotionSeam{},
	); !near(
		got,
		want,
	) {
		t.Errorf("fully carried entry of a jittering rotation that turns = %v, want the turn continued %v", got, want)
	}
	if got, want := evaluate(
		7,
		2,
		CharacterMotionSeam{Last: 1, Entry: 2, Weight: 1},
	), evaluate(
		8,
		0,
		CharacterMotionSeam{},
	); !near(
		got,
		want,
	) {
		t.Errorf("fully carried entry after a flip = %v, want its last pose %v", got, want)
	}
}

// Shape key weights carry a seam's jump like the pose does, within the range each key covers over the clip.
func TestCharacterMotion_MorphWeightsSeam(t *testing.T) {
	m := &CharacterMotion{
		Morphs: []CharacterMotionMorph{{Mesh: "face", Targets: []string{"smile"}}},
		Clips: []CharacterMotionClip{
			{
				Name:   "parts",
				Frames: 3,
				morphs: []motionMorphChannel{newMotionMorphChannel(0, 1, []float32{0.2, 0.6, 0.1})},
			},
		},
	}
	weights, driven := [][]float32{make([]float32, 1)}, make([]bool, 1)
	weight := func(carry float64) float32 {
		t.Helper()
		seam := CharacterMotionSeam{Last: 1, Entry: 2, Weight: carry}
		if err := m.MorphWeights(0, 2, 2, 0, []CharacterMotionSeam{seam}, weights, driven); err != nil {
			t.Fatal(err)
		}
		return weights[0][0]
	}

	if got := weight(0); got != 0.1 {
		t.Errorf("uncarried entry weight = %v, want its own 0.1", got)
	}
	// Moving on from 0.6 at the speed it rose would reach 1.0, past the 0.6 the clip ever shows.
	if got := weight(1); math.Abs(float64(got)-0.6) > 1e-6 {
		t.Errorf("fully carried entry weight = %v, want the clip's highest 0.6", got)
	}
	if got := weight(0.5); math.Abs(float64(got)-0.55) > 1e-6 {
		t.Errorf("half carried entry weight = %v, want 0.55", got)
	}
}

func TestCharacterMotion_MorphBoundsByPart(t *testing.T) {
	clip := CharacterMotionClip{
		Frames: 7, Loop: true, LoopStart: 2, LoopEnd: 5,
		morphs: []motionMorphChannel{newMotionMorphChannel(0, 1, []float32{0, 0.8, 0.1, 0.1, 0.1, 0.6, 0})},
	}
	motion := &CharacterMotion{Clips: []CharacterMotionClip{clip}}
	for _, test := range []struct {
		name  string
		frame int
		want  [2]float32
	}{
		{name: "start ends with a blink", frame: 1, want: [2]float32{0, 0.8}},
		{name: "loop starts with open eyes", frame: 2, want: [2]float32{0.1, 0.1}},
		{name: "loop ends with open eyes", frame: 4, want: [2]float32{0.1, 0.1}},
		{name: "end starts with a blink", frame: 5, want: [2]float32{0, 0.6}},
	} {
		t.Run(test.name, func(t *testing.T) {
			low, high := motion.MorphBounds(0, 0, 0, clip.PartFrames(test.frame))
			if got := [2]float32{low, high}; got != test.want {
				t.Errorf("eye closure bounds at frame %d = %v, want %v", test.frame, got, test.want)
			}
		})
	}
}

func TestCharacterMotionRestoresLoopBlinks(t *testing.T) {
	const loopStart, loopEnd, peak, frames = 5, 36, 20, 40
	const loopFrames = loopEnd - loopStart
	targets := []string{
		"Fac_Eye_Close", "Fac_Eye_L_Wink", "Fac_Eye_R_Wink", "Fac_Eye_L_Open", "Fac_Eye_R_Open", "Fac_Mth_Uu",
	}
	for _, tt := range []struct {
		name        string
		rotation    [2][3]float64
		peaks       []int
		baseline    []float32
		nativeBlink float32
		nativeWink  float32
		endsDown    bool
		heldGlance  bool
		implicitEnd bool
		noSections  bool
		restored    bool
		openTarget  string
		otherWink   string
		mouthAtWrap bool
	}{
		{
			name: "bilateral dip over a held squint", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}},
			baseline: []float32{0.05, 0.125, 0.125, -0.125, -0.125, 0.4}, restored: true,
		},
		{
			name: "bilateral dip over a held squint with alternate Open key", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}},
			openTarget: "Fac_Eye_Open_L", baseline: []float32{0.05, 0.125, 0.125, -0.125, -0.125, 0.4},
			restored: true,
		},
		{
			name: "loop continues to end of clip", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}},
			implicitEnd: true, restored: true,
		},
		{
			name: "dip just after loop start", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}},
			peaks: []int{loopStart + 5}, restored: true,
		},
		{
			name: "dip across loop wrap", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}},
			peaks: []int{loopStart}, restored: true,
		},
		{
			name: "dip across loop wrap with authored mouth movement", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}},
			peaks: []int{loopStart}, restored: true, mouthAtWrap: true,
		},
		{
			name: "two dips with an open frame between them", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}},
			peaks: []int{peak - 6, peak + 6}, restored: true,
		},
		{
			name: "two dips separated by the loop wrap", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}},
			peaks: []int{loopStart + 4, loopEnd - 8}, restored: true,
		},
		{
			name: "native Idle blink", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}},
			nativeBlink: 0.8, noSections: true,
		},
		{
			name: "authored blink on a segmented loop", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}},
			nativeBlink: 0.8,
		},
		{
			name: "authored wink elsewhere in the loop", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}},
			nativeWink: 0.7,
		},
		{
			name: "held wink", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}},
			baseline: []float32{0, 0.7, 0, -0.7, 0, 0.4},
		},
		{
			name: "held wink on alternate Open key", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}},
			openTarget: "Fac_Eye_Open_L", baseline: []float32{0, 0, 0, -0.7, 0, 0.4},
		},
		{
			name: "authored wink on another mesh", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}},
			otherWink: "Eye_WinkA_L",
		},
		{
			name: "held closed eyes", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}},
			baseline: []float32{0, 1, 1, -1, -1, 0.4},
		},
		{name: "sideways glance", rotation: [2][3]float64{{0, 8, 0}, {0, 8, 0}}},
		{name: "asymmetric eye motion", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -4}}},
		{name: "brief held downward glance", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}}, heldGlance: true},
		{name: "eyes stay looking down", rotation: [2][3]float64{{0, 0, -8}, {0, 0, -8}}, endsDown: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			targets := slices.Clone(targets)
			if tt.openTarget != "" {
				targets[3] = tt.openTarget
			}
			peaks := tt.peaks
			if len(peaks) == 0 {
				peaks = []int{peak}
			}
			base := tt.baseline
			if base == nil {
				base = make([]float32, len(targets))
			}
			values := slices.Clone(base)
			if tt.nativeBlink > 0 || tt.nativeWink > 0 {
				values = slices.Repeat(base, frames)
				values[peak*len(targets)] = tt.nativeBlink
				values[(peak+10)*len(targets)+1] = tt.nativeWink
			}
			if tt.mouthAtWrap {
				values = slices.Repeat(base, frames)
				for frame := loopStart + 1; frame < loopEnd-4; frame++ {
					values[frame*len(targets)+5] = float32(frame-loopStart) * 0.01
				}
				values[(loopEnd-1)*len(targets)+5] = 0.5
				values[(loopStart+12)*len(targets)+5] = 1
			}
			channels := make([]motionChannel, len(tt.rotation))
			for side, rotation := range tt.rotation {
				for frame := range frames {
					distance := float64(frames)
					for _, center := range peaks {
						offset := math.Abs(float64(frame - center))
						if frame >= loopStart && frame < loopEnd {
							offset = min(offset, loopFrames-offset)
						}
						distance = min(distance, offset)
					}
					if len(tt.peaks) > 0 && (frame < loopStart || frame >= loopEnd) {
						distance = frames
					}
					fraction := max(1-distance/5, 0)
					if len(peaks) > 1 {
						fraction = max(1-distance/4, 0)
					}
					if tt.heldGlance {
						fraction = min(max((8-distance)/2, 0), 1)
					}
					if tt.endsDown && frame >= peak {
						fraction = 1
					}
					q, _ := unitMotionQuaternion([4]float64{
						rotation[0] * fraction * math.Pi / 360,
						rotation[1] * fraction * math.Pi / 360,
						rotation[2] * fraction * math.Pi / 360,
						1,
					})
					channels[side].values = append(
						channels[side].values,
						float32(q[0]),
						float32(q[1]),
						float32(q[2]),
						float32(q[3]),
					)
				}
				channels[side].node, channels[side].path = side, motionRotation
			}
			clip := CharacterMotionClip{
				Loop: true, LoopStart: loopStart, LoopEnd: loopEnd, Frames: frames, channels: channels,
				morphs: []motionMorphChannel{newMotionMorphChannel(0, len(targets), values)},
			}
			if tt.noSections {
				clip.LoopStart, clip.LoopEnd = 0, 0
			}
			if tt.implicitEnd {
				clip.LoopEnd = 0
			}
			motion := CharacterMotion{
				Game: "ZZMI", FPS: 60, names: []string{"Skn_L_Eye", "Skn_R_Eye"},
				Morphs: []CharacterMotionMorph{{Mesh: "face", Targets: targets}},
				Clips:  []CharacterMotionClip{clip},
			}
			weights := [][]float32{make([]float32, len(targets))}
			if tt.otherWink != "" {
				wink := make([]float32, frames)
				wink[peak] = 0.7
				motion.Morphs = append(
					motion.Morphs,
					CharacterMotionMorph{Mesh: "eyelashes", Targets: []string{tt.otherWink}},
				)
				motion.Clips[0].morphs = append(motion.Clips[0].morphs, newMotionMorphChannel(1, 1, wink))
				weights = append(weights, make([]float32, 1))
			}
			driven := make([]bool, len(weights))
			mouthAtWrap := func(carry float64) float32 {
				t.Helper()
				seam := CharacterMotionSeam{Last: loopEnd - 1, Entry: loopStart, Weight: carry}
				if err := motion.MorphWeights(
					0,
					loopStart,
					loopStart,
					0,
					[]CharacterMotionSeam{seam},
					weights,
					driven,
				); err != nil {
					t.Fatal(err)
				}
				return weights[0][5]
			}
			carries := [...]float64{0, 0.25, 0.5, 1}
			var originalMouth [len(carries)]float32
			if tt.mouthAtWrap {
				for i, carry := range carries {
					originalMouth[i] = mouthAtWrap(carry)
				}
			}
			motion.restoreLoopBlinks()
			if tt.mouthAtWrap {
				for i, carry := range carries {
					if got := mouthAtWrap(carry); got != originalMouth[i] {
						t.Errorf(
							"mouth weight at loop wrap with carry %g = %g, original %g",
							carry,
							got,
							originalMouth[i],
						)
					}
				}
			}

			checkFrame := func(frame int) []float32 {
				t.Helper()
				if err := motion.MorphWeights(0, frame, frame, 0, nil, weights, driven); err != nil {
					t.Fatal(err)
				}
				return weights[0]
			}
			if tt.restored {
				for _, center := range peaks {
					for _, offset := range []int{-2, 2} {
						frame := loopStart + (center-loopStart+offset+loopFrames)%loopFrames
						if partial := checkFrame(frame)[0]; !(partial > base[0] && partial < 1) {
							t.Errorf("closure at frame %d = %g, want partial closure", frame, partial)
						}
					}
				}
			}
			checked := []int{loopStart - 1, loopEnd, frames - 1}
			if len(tt.peaks) == 0 {
				checked = append(checked, peak-6, peak+6, peak+10)
			}
			if len(peaks) == 2 {
				checked = append(checked, (peaks[0]+peaks[1])/2)
			}
			for _, frame := range append(checked, peaks...) {
				want := slices.Clone(base)
				switch {
				case tt.restored && slices.Contains(peaks, frame):
					copy(want, []float32{1, 0, 0, 0, 0})
				case frame == peak && tt.nativeBlink > 0:
					want[0] = tt.nativeBlink
				case frame == peak+10 && tt.nativeWink > 0:
					want[1] = tt.nativeWink
				}
				if got := checkFrame(frame); !slices.Equal(got, want) {
					t.Errorf("face weights at frame %d = %v, want %v", frame, got, want)
				}
			}
			if tt.otherWink != "" && weights[1][0] != 0.7 {
				t.Errorf("separate mesh wink weight = %g, want 0.7", weights[1][0])
			}
		})
	}
}

func TestCharacterMotionRestoredBlinkAtSeam(t *testing.T) {
	const start, end, frames = 12, 60, 70
	motionWithPitch := func(pitch func(int) float64) *CharacterMotion {
		motion := &CharacterMotion{
			Game: "ZZMI", FPS: 60, names: []string{"Skn_L_Eye", "Skn_R_Eye"},
			Morphs:  []CharacterMotionMorph{{Mesh: "face", Targets: []string{"Fac_Eye_Close"}}},
			toMod:   motionIdentity(),
			restInv: []motionAffine{motionIdentity(), motionIdentity()},
			Clips: []CharacterMotionClip{{
				Loop: true, LoopStart: start, LoopEnd: end, LoopEntry: start, Frames: frames,
				carry:  &motionCarryLimits{},
				morphs: []motionMorphChannel{newMotionMorphChannel(0, 1, []float32{0})},
			}},
		}
		for side := range 2 {
			motion.nodes = append(motion.nodes, motionNode{
				parent: -1,
				rest:   motionTRS{r: [4]float64{0, 0, 0, 1}, s: [3]float64{1, 1, 1}},
			})
			values := make([]float32, 0, 4*frames)
			for frame := range frames {
				angle := pitch(frame) * math.Pi / 360
				values = append(values, 0, 0, float32(math.Sin(angle)), float32(math.Cos(angle)))
			}
			motion.Clips[0].channels = append(motion.Clips[0].channels, motionChannel{
				node: side, path: motionRotation, values: values,
			})
		}
		return motion
	}
	seamAt := func(last, elapsed int) []CharacterMotionSeam {
		played := float64(elapsed) / 15
		return []CharacterMotionSeam{{Last: last, Entry: start, Weight: 1 - played*played*(3-2*played)}}
	}

	t.Run("authored wink carries into the loop", func(t *testing.T) {
		const peak = start + 5
		motion := motionWithPitch(func(frame int) float64 {
			return -8 * max(1-math.Abs(float64(frame-peak))/4, 0)
		})
		wink := make([]float32, frames)
		for i := range start {
			wink[i] = 0.75
		}
		motion.Morphs = append(motion.Morphs, CharacterMotionMorph{Mesh: "eyelashes", Targets: []string{"Eye_WinkA_L"}})
		motion.Clips[0].morphs = append(motion.Clips[0].morphs, newMotionMorphChannel(1, 1, wink))
		motion.restoreLoopBlinks()

		weights, driven := [][]float32{{0}, {0}}, make([]bool, 2)
		seams := seamAt(start-1, peak-start)
		if err := motion.MorphWeights(0, peak, peak, 0, seams, weights, driven); err != nil {
			t.Fatal(err)
		}
		wantWink := 0.75 * float32(seams[0].Weight)
		if weights[0][0] != 0 || weights[1][0] != wantWink {
			t.Errorf("bilateral blink and authored wink at loop entry = %v, want [[0] [%g]]", weights, wantWink)
		}
		if err := motion.MorphWeights(0, peak, peak, 0, nil, weights, driven); err != nil {
			t.Fatal(err)
		}
		if weights[0][0] != 1 || weights[1][0] != 0 {
			t.Errorf("bilateral blink and authored wink after transition = %v, want [[1] [0]]", weights)
		}
	})

	t.Run("eyelids follow the held rotation across the wrap", func(t *testing.T) {
		const reopened = start + 8
		motion := motionWithPitch(func(frame int) float64 {
			switch {
			case frame == end-1:
				return -8
			case frame >= start && frame < start+5:
				return -8 * (1 - float64(frame-start)/5)
			case frame >= start+12 && frame < end-10:
				return 0.1 * float64(frame%2)
			default:
				return 0
			}
		})
		if err := motion.fitLoops(); err != nil {
			t.Fatal(err)
		}
		motion.restoreLoopBlinks()

		weights, driven := [][]float32{{0}}, make([]bool, 1)
		if err := motion.MorphWeights(0, start, start, 0, seamAt(end-1, 0), weights, driven); err != nil {
			t.Fatal(err)
		}
		if got := weights[0][0]; got != 1 {
			t.Fatalf("eye closure at loop wrap = %g, want full closure", got)
		}
		seams := seamAt(end-1, reopened-start)
		pose := motion.NewPose()
		if err := pose.EvaluateFrom(0, seams, 0, reopened, reopened, 0, make([][12]float32, 2)); err != nil {
			t.Fatal(err)
		}
		for side := range 2 {
			if got := math.Abs(pose.local[side].r[2]); got > 1e-4 {
				t.Fatalf("eye %d's rotation after reopening = %g, want neutral", side, got)
			}
		}
		if err := motion.MorphWeights(0, reopened, reopened, 0, seams, weights, driven); err != nil {
			t.Fatal(err)
		}
		if got := weights[0][0]; got != 0 {
			t.Errorf("eyelid closure after the eyes return to neutral = %g, want 0", got)
		}
	})

	for _, test := range []struct {
		name             string
		peak             int
		eyelidNoise      bool
		introHasPeakPose bool
		entryMovesEye    bool
		entryClosure     float32
	}{
		{name: "eye rotation continues from the intro", peak: start, introHasPeakPose: true, entryClosure: 1},
		{name: "steady eyelid keys vary during the transition", peak: start + 5, eyelidNoise: true, entryClosure: 1},
		{name: "eye rotation is carried from an open pose", peak: start, entryMovesEye: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			motion := motionWithPitch(func(frame int) float64 {
				if frame < start || frame >= end {
					if test.introHasPeakPose && frame >= start-3 && frame < start {
						return -8
					}
					return 0
				}
				distance := math.Abs(float64(frame - test.peak))
				distance = min(distance, float64(end-start)-distance)
				return -8 * max(1-distance/5, 0)
			})
			if test.eyelidNoise {
				motion.Morphs[0].Targets = append(motion.Morphs[0].Targets, "Fac_Eye_L_Wink", "Fac_Eye_Open_L")
				values := make([]float32, 3*frames)
				values[3*test.peak+1], values[3*test.peak+2] = 0.004, -0.004
				motion.Clips[0].morphs[0] = newMotionMorphChannel(0, 3, values)
			}
			if err := motion.fitLoops(); err != nil {
				t.Fatal(err)
			}
			motion.restoreLoopBlinks()

			seams := seamAt(start-1, test.peak-start)
			pose := motion.NewPose()
			bones := make([][12]float32, 2)
			if err := pose.Evaluate(0, test.peak, bones); err != nil {
				t.Fatal(err)
			}
			rotation := pose.local[0].r
			if err := pose.EvaluateFrom(0, seams, 0, test.peak, test.peak, 0, bones); err != nil {
				t.Fatal(err)
			}
			changed := math.Abs(pose.local[0].r[2]-rotation[2]) > 1e-6
			if changed != test.entryMovesEye {
				t.Fatalf(
					"eye rotation at entry: %v to %v, expected change: %t",
					rotation,
					pose.local[0].r,
					test.entryMovesEye,
				)
			}
			weights := [][]float32{make([]float32, len(motion.Morphs[0].Targets))}
			driven := make([]bool, 1)
			for _, sample := range []struct {
				seams []CharacterMotionSeam
				want  float32
			}{{nil, 1}, {seams, test.entryClosure}} {
				if err := motion.MorphWeights(0, test.peak, test.peak, 0, sample.seams, weights, driven); err != nil {
					t.Fatal(err)
				}
				if got := weights[0][0]; got != sample.want {
					t.Errorf("restored closure with transition %v = %g, want %g", sample.seams, got, sample.want)
				}
			}
		})
	}
}

func TestCharacterMotion_MorphWeightsDirectionalMouth(t *testing.T) {
	var doc characterGLTF
	if err := json.Unmarshal([]byte(`{
		"nodes": [{"extras": {"morph": {"mesh": "face", "targets": [
			"Fac_Mth_R_Down", "Fac_Mth_L_Up", "Fac_Mth_R_Up", "Fac_Eye_R_Wink"
		]}}}],
		"animations": [{"samplers": [{"output": 0}], "channels": [
			{"sampler": 0, "target": {"node": 0, "path": "weights"}}
		]}]
	}`), &doc); err != nil {
		t.Fatal(err)
	}
	values := []float32{
		-0.25, -0.5, 0.25, -0.125,
		-0.75, -0.5, 0.75, -0.125,
		0.25, -0.5, -0.25, -0.125,
	}
	independent := slices.Clone(values)
	independent[0] = 0.125
	for _, tt := range []struct {
		name        string
		game        string
		values      []float32
		frame, next int
		fraction    float64
		seams       []CharacterMotionSeam
		want        []float32
	}{
		{
			name: "up", game: "ZZMI", values: values, frame: 1, next: 1,
			want: []float32{0, -0.5, 0.75, -0.125},
		},
		{
			name: "down", game: "ZZMI", values: values, frame: 2, next: 2,
			want: []float32{0.25, -0.5, 0, -0.125},
		},
		{
			name: "interpolated neutral", game: "ZZMI", values: values, frame: 1, next: 2, fraction: 0.75,
			want: []float32{0, -0.5, 0, -0.125},
		},
		{
			name: "seam changes direction", game: "ZZMI", values: values, frame: 2, next: 2,
			seams: []CharacterMotionSeam{{Last: 1, Entry: 2, Weight: 0.5}},
			want:  []float32{0, -0.5, 0.5, -0.125},
		},
		{
			name: "independent tracks", game: "ZZMI", values: independent, frame: 1, next: 1,
			want: values[4:8],
		},
		{
			name: "other game", game: "GIMI", values: values, frame: 1, next: 1,
			want: values[4:8],
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			motion := CharacterMotion{Game: tt.game, nodes: []motionNode{{}}}
			if err := motion.readClips(&doc, func(int, int) ([]float32, error) {
				return slices.Clone(tt.values), nil
			}); err != nil {
				t.Fatal(err)
			}
			weights := [][]float32{make([]float32, len(tt.want))}
			if err := motion.MorphWeights(
				0,
				tt.frame,
				tt.next,
				tt.fraction,
				tt.seams,
				weights,
				make([]bool, 1),
			); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(weights[0], tt.want) {
				t.Errorf("weights = %v, want %v", weights[0], tt.want)
			}
		})
	}
}

// The loop section is fitted to frames that repeat in pose and direction with the start part's cut outside it, and a
// start part that cuts into the middle of the cycle goes on at the loop frame that follows its last two poses. A clip
// that plays once is seamless when its end leads into its start the same way, leaving out a last frame that repeats
// its first.
func TestCharacterMotion_FitLoops(t *testing.T) {
	cycle := func(phases ...int) []float32 {
		xs := make([]float32, len(phases))
		for i, k := range phases {
			xs[i] = float32(math.Sin(2 * math.Pi * float64(k) / 12))
		}
		return xs
	}
	loop := cycle(0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11)
	// A cycle that moves three frames fast, a step past four times its median squared step, and the rest slowly.
	burst := []float32{0, -1.0 / 6, 1.0 / 3, 5.0 / 6, 4.0 / 3, 7.0 / 6, 1, 5.0 / 6, 2.0 / 3, 0.5, 1.0 / 3, 1.0 / 6}
	tests := []struct {
		name string
		xs   []float32
		// weights are the frames' weights of one shape key, when the clip drives one.
		weights                    []float32
		once                       bool
		loopStart, loopEnd         int
		wantStart, wantEnd, wantIn int
		wantSeamless               bool
	}{
		{
			name: "once clip ending where its cycle starts again",
			xs:   slices.Concat(loop, loop), once: true, wantSeamless: true,
		},
		{
			name: "once clip repeating its first key as its last",
			xs:   slices.Concat(loop, loop, cycle(0)), once: true, wantEnd: 24, wantSeamless: true,
		},
		{
			name: "once clip whose shape key repeats with its joints",
			xs:   slices.Concat(loop, loop), weights: slices.Concat(loop, loop), once: true, wantSeamless: true,
		},
		{
			name: "once clip ending on another shape key weight",
			xs: slices.Concat(
				loop,
				loop,
			),
			weights: slices.Concat(make([]float32, 12), slices.Repeat([]float32{1}, 12)),
			once:    true,
		},
		{
			name: "once clip ending mid-cycle",
			xs:   slices.Concat(loop, cycle(0, 1, 2, 3, 4, 5)), once: true,
		},
		{
			name:      "repeated first key and a start part cutting in mid-cycle",
			xs:        slices.Concat(cycle(6, 7, 8, 9), loop, cycle(0), []float32{3, 3}),
			loopStart: 4, loopEnd: 17, wantStart: 4, wantEnd: 16, wantIn: 14,
		},
		{
			name:      "segment time a frame after the start part's cut",
			xs:        slices.Concat(cycle(6, 7, 8, 9), loop, cycle(0), []float32{3, 3}),
			loopStart: 5, loopEnd: 17, wantStart: 4, wantEnd: 16, wantIn: 14,
		},
		{
			name:      "end part cutting in right after the loop",
			xs:        slices.Concat(cycle(8, 9, 10, 11), loop, []float32{3, 3, 3}),
			loopStart: 4, loopEnd: 16, wantStart: 4, wantEnd: 16, wantIn: 4,
		},
		{
			name: "end part swinging back through the loop's first pose",
			xs: []float32{
				0, 0, 0, 0, 0, 0.3, 0.6, 0.8, 0.9, 0.8, 0.6, 0.3, 0, -0.2, -0.3, -0.2, 0.6, 0.3, 0,
			},
			loopStart: 4, loopEnd: 17, wantStart: 4, wantEnd: 16, wantIn: 4,
		},
		{
			name:      "fast but continuous steps right after the loop start",
			xs:        slices.Concat(burst[8:], burst, burst[:4]),
			loopStart: 4, loopEnd: 16, wantStart: 4, wantEnd: 16, wantIn: 4,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := mirroredTestMotion(t)
			values := make([]float32, 0, len(tt.xs)*3)
			for _, x := range tt.xs {
				values = append(values, x, 0, 0)
			}
			m.Clips = []CharacterMotionClip{
				{
					Name:      "walk",
					Loop:      !tt.once,
					LoopStart: tt.loopStart,
					LoopEnd:   tt.loopEnd,
					LoopEntry: tt.loopStart,
					Frames:    len(tt.xs),
					channels:  []motionChannel{{node: 1, path: motionTranslation, values: values}},
				},
			}
			if tt.weights != nil {
				m.Morphs = []CharacterMotionMorph{{Mesh: "face", Targets: []string{"smile"}}}
				m.Clips[0].morphs = []motionMorphChannel{newMotionMorphChannel(0, 1, tt.weights)}
			}
			if err := m.fitLoops(); err != nil {
				t.Fatal(err)
			}
			if clip := m.Clips[0]; clip.LoopStart != tt.wantStart || clip.LoopEnd != tt.wantEnd ||
				clip.LoopEntry != tt.wantIn || clip.Seamless != tt.wantSeamless {
				t.Errorf("loop section %d-%d entered at %d, seamless %v; want %d-%d entered at %d, seamless %v",
					clip.LoopStart, clip.LoopEnd, clip.LoopEntry, clip.Seamless, tt.wantStart, tt.wantEnd, tt.wantIn,
					tt.wantSeamless)
			}
		})
	}
}

// A rotation key with no length keeps the rest rotation, at the start of a blend as in a whole frame.
func TestCharacterMotionPose_EvaluateBetweenZeroKey(t *testing.T) {
	half := math.Sqrt(0.5)
	rest := motionTRS{r: [4]float64{0, 0, half, half}, s: [3]float64{1, 1, 1}}
	m := &CharacterMotion{
		nodes: []motionNode{{parent: -1, rest: rest}},
		Clips: []CharacterMotionClip{{
			Name: "turn", Frames: 2,
			channels: []motionChannel{{node: 0, path: motionRotation, values: []float32{0, 0, 0, 0, 0, 0, 0, 1}}},
		}},
	}
	m.nodes[0].world = rest.affine()
	if err := m.bindSkeleton(motionIdentity()); err != nil {
		t.Fatal(err)
	}
	pose := m.NewPose()
	whole, blended := make([][12]float32, 1), make([][12]float32, 1)
	if err := pose.Evaluate(0, 0, whole); err != nil {
		t.Fatal(err)
	}
	if err := pose.EvaluateBetween(0, 0, 1, 0, blended); err != nil {
		t.Fatal(err)
	}
	for i := range whole[0] {
		if math.Abs(float64(whole[0][i]-blended[0][i])) > 1e-6 {
			t.Fatalf("EvaluateBetween at 0 = %v, want Evaluate's %v", blended[0], whole[0])
		}
	}
}

func TestCharacterMotion_MapPalettes(t *testing.T) {
	tests := []struct {
		name string
		// xs is the mod X of each vertex group's vertices.
		xs   []float32
		want []int32
	}{
		{name: "skin order", xs: []float32{-0.3, 0.3}, want: []int32{1, 2}},
		{name: "swapped palette", xs: []float32{0.3, -0.3}, want: []int32{2, 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := mirroredTestMotion(t)
			var palette MotionPalette
			for group, x := range tt.xs {
				addTestVertices(
					&palette,
					fullTestWeight(uint16(group)),
					[3]float32{x, -0.005, 0},
					[3]float32{x, 0.005, 0},
				)
			}
			got, err := m.MapPalettes(t.Context(), []MotionPalette{palette})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got[0], tt.want) {
				t.Errorf("MapPalettes() = %v, want %v", got[0], tt.want)
			}
		})
	}
}

// A palette weighted mostly to a joint that two skins hold at the same index keeps the order of the skin its other
// groups agree with, as a hair palette whose head group alone would also agree with the cloak skin.
func TestCharacterMotion_MapPalettesSharedJointOrder(t *testing.T) {
	m := mirroredTestMotion(t)
	m.skins = [][]int{{1, 0}, {1, 2}}

	var palette MotionPalette
	for _, y := range []float32{-0.01, -0.006, -0.002, 0.002, 0.006, 0.01} {
		addTestVertices(&palette, fullTestWeight(0), [3]float32{-0.3, y, 0})
	}
	addTestVertices(&palette, fullTestWeight(1), [3]float32{0.3, -0.005, 0}, [3]float32{0.3, 0.005, 0})
	got, err := m.MapPalettes(t.Context(), []MotionPalette{palette})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int32{1, 2}; !slices.Equal(got[0], want) {
		t.Errorf("MapPalettes() = %v, want %v", got[0], want)
	}
}

// A palette whose dominant group agrees with a skin's joint order does not keep that order when its other groups lie
// far from their joints in it, as hair bangs did with a cloak skin that also starts with the head.
func TestCharacterMotion_MapPalettesFarJointOrder(t *testing.T) {
	m := mirroredTestMotion(t)

	var palette MotionPalette
	for _, y := range []float32{-0.01, -0.006, -0.002, 0.002, 0.006, 0.01} {
		addTestVertices(&palette, fullTestWeight(0), [3]float32{-0.3, y, 0})
	}
	addTestVertices(&palette, fullTestWeight(1), [3]float32{-0.3, -0.004, 0}, [3]float32{-0.3, 0.004, 0})
	got, err := m.MapPalettes(t.Context(), []MotionPalette{palette})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int32{1, 1}; !slices.Equal(got[0], want) {
		t.Errorf("MapPalettes() = %v, want %v", got[0], want)
	}
}

// A palette whose dominant group agrees with a skin's joint order does not keep that order when the order swaps its
// left and right groups, even though each lies within reach of the joint on the other side, as some ZZMI hair and
// skirt palettes agree with their skin by the head group's votes.
func TestCharacterMotion_MapPalettesSwappedJointOrder(t *testing.T) {
	rest := func(x, y float64) motionTRS {
		return motionTRS{t: [3]float64{x, y, 0}, r: [4]float64{0, 0, 0, 1}, s: [3]float64{1, 1, 1}}
	}
	m := &CharacterMotion{
		Game: "ZZMI",
		nodes: []motionNode{
			{parent: -1, rest: rest(0, 0)},
			{parent: 0, rest: rest(0.08, 0)},
			{parent: 0, rest: rest(-0.08, 0)},
		},
		skins: [][]int{{0, 2, 1}},
	}
	locals := []motionTRS{m.nodes[0].rest, m.nodes[1].rest, m.nodes[2].rest}
	worlds, err := m.worlds(locals, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range m.nodes {
		m.nodes[i].world = worlds[i]
	}
	if err := m.bindSkeleton(motionIdentity()); err != nil {
		t.Fatal(err)
	}
	// The left joint lies at mod -X, the right joint at mod +X.
	at := map[int32][3]float32{0: {0, 0.05, 0}, 1: {-0.08, 0, 0}, 2: {0.08, 0, 0}}
	for node, p := range at {
		for _, z := range []float32{-0.01, 0, 0.01} {
			m.refs = append(m.refs, motionReference{
				position: [3]float32{p[0], p[1], z}, nodes: [4]int32{node, -1, -1, -1}, weights: [4]float32{1},
			})
		}
	}

	var palette MotionPalette
	for _, z := range []float32{-0.01, -0.006, -0.003, 0, 0.003, 0.006, 0.01} {
		addTestVertices(&palette, fullTestWeight(0), [3]float32{0, 0.05, z})
	}
	addTestVertices(&palette, fullTestWeight(1), [3]float32{-0.08, 0, -0.005}, [3]float32{-0.08, 0, 0.005})
	addTestVertices(&palette, fullTestWeight(2), [3]float32{0.08, 0, -0.005}, [3]float32{0.08, 0, 0.005})
	for _, tc := range []struct {
		name      string
		reference MotionReference
	}{
		{name: "inferred"},
		{name: "known draw", reference: MotionReference{palette: &motionDrawSkin{Skin: 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			palette.Reference = tc.reference
			got, err := m.MapPalettes(t.Context(), []MotionPalette{palette})
			if err != nil {
				t.Fatal(err)
			}
			if want := []int32{0, 1, 2}; !slices.Equal(got[0], want) {
				t.Errorf("MapPalettes() = %v, want %v", got[0], want)
			}
		})
	}
}

// A palette lying mostly on one skin follows that skin's bones where another skin's mesh lies closer, as a dress's
// back bow does under long hair.
func TestCharacterMotion_MapPalettesOwnSkin(t *testing.T) {
	m := mirroredTestMotion(t)
	m.skins = [][]int{{1}, {2}}
	for i := range m.refs {
		if m.refs[i].nodes[0] == 2 {
			m.refs[i].skin = 1
		}
	}
	overlap := [3]float32{-0.3, 0.05, 0}
	m.refs = append(m.refs,
		motionReference{position: overlap, skin: 1, nodes: [4]int32{2, -1, -1, -1}, weights: [4]float32{1}},
		motionReference{
			position: [3]float32{overlap[0], overlap[1], 0.004},
			nodes:    [4]int32{1, -1, -1, -1},
			weights:  [4]float32{1},
		},
	)

	var palette MotionPalette
	addTestVertices(&palette, fullTestWeight(0), overlap)
	for _, y := range []float32{-0.01, -0.006, -0.002, 0.002, 0.006, 0.01} {
		addTestVertices(&palette, fullTestWeight(1), [3]float32{-0.3, y, 0})
	}
	got, err := m.MapPalettes(t.Context(), []MotionPalette{palette})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int32{1, 1}; !slices.Equal(got[0], want) {
		t.Errorf("MapPalettes() = %v, want %v", got[0], want)
	}
}

func TestCharacterMotion_MapPalettesUsesOriginalDraw(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeTextureFile(t, dir, "blend.buf", viewerTestBlendWeights(4))
	fixture := loadViewerFixture(t, dir, `[TextureOverrideReplacement]
hash = 625c2692
match_first_index = 0
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
vb2 = ResourceReplacementBlend
Resource\ZZMI\Diffuse = null
run = CommandList\ZZMI\SetTextures
drawindexed = 3, 0, 0

[ResourceReplacementBlend]
filename = blend.buf
stride = 32
`+viewerBodyResources)
	if len(fixture.result.Meshes) != 1 {
		t.Fatalf("loaded %d meshes, want 1", len(fixture.result.Meshes))
	}

	m := mirroredTestMotion(t)
	m.skins = [][]int{{0, 1}, {2}}
	m.drawReferences = map[MotionDraw]MotionReference{
		{Hash: "625c2692", FirstIndex: 0}: {palette: &motionDrawSkin{Skin: 0}},
	}
	m.refs = nil
	var hinted, clothing MotionPalette
	for _, y := range []float32{-0.005, 0, 0.005} {
		leg, accessory := [3]float32{-0.3, y, 0}, [3]float32{0.3, y, 0}
		addTestVertices(&hinted, fullTestWeight(4), leg, [3]float32{leg[0], y + 0.001, 0})
		addTestVertices(&hinted, fullTestWeight(5), accessory)
		addTestVertices(&clothing, fullTestWeight(7), leg)
		m.refs = append(m.refs,
			motionReference{position: leg, skin: 1, nodes: [4]int32{2, -1, -1, -1}, weights: [4]float32{1}},
			motionReference{position: accessory, skin: 1, nodes: [4]int32{2, -1, -1, -1}, weights: [4]float32{1}},
			motionReference{
				position: [3]float32{leg[0], y, 0.009},
				nodes:    [4]int32{1, -1, -1, -1},
				weights:  [4]float32{1},
			},
			motionReference{
				position: [3]float32{accessory[0], y, 0.02},
				nodes:    [4]int32{0, -1, -1, -1},
				weights:  [4]float32{1},
			},
		)
	}
	hinted.Reference = m.ReferenceForDraws(fixture.result.Meshes[0].MotionDraws)
	mapped, err := m.MapPalettes(t.Context(), []MotionPalette{hinted, clothing})
	if err != nil {
		t.Fatal(err)
	}
	if got := mapped[0][4]; got != 1 {
		t.Errorf("leg mapped to node %d, want node 1 of the original draw", got)
	}
	if got := mapped[0][5]; got != 2 {
		t.Errorf("accessory sharing the leg palette mapped to node %d, want its own node 2", got)
	}
	if got := mapped[1][7]; got != 2 {
		t.Errorf("overlapping garment mapped to node %d, want its own node 2", got)
	}
}

func TestCharacterMotion_ZZMIDrawJointOrder(t *testing.T) {
	t.Parallel()

	m := mirroredTestMotion(t)
	m.Game = "ZZMI"
	if err := m.bindSkeleton(motionIdentity()); err != nil {
		t.Fatal(err)
	}
	m.skins = [][]int{{1, 2, 0}}
	for i := range m.refs {
		m.refs[i].nodes[0] = 0
	}
	var lower MotionPalette
	lower.Reference = MotionReference{palette: &motionDrawSkin{Skin: 0}}
	addTestVertices(&lower, fullTestWeight(0), [3]float32{-0.3, 0, 0})
	addTestVertices(&lower, fullTestWeight(1), [3]float32{0.3, 0, 0})
	mapped, err := m.MapPalettes(t.Context(), []MotionPalette{lower})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(mapped[0], []int32{1, 2}) {
		t.Errorf("overlapping skirt and legs mapped to %v, want thigh nodes [1 2]", mapped[0])
	}

	lower.Reference.palette.Missing = []int{1}
	mapped, err = m.MapPalettes(t.Context(), []MotionPalette{lower})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(mapped[0], []int32{1, 0}) {
		t.Errorf("partial draw mapped to %v, want verified joint 1 and inferred joint 0", mapped[0])
	}
}

func TestCharacterMotion_SRMIDrawJointOrder(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeTextureFile(t, dir, "blend.buf", viewerTestBlendWeights(4))
	fixture := loadViewerFixture(t, dir, `[TextureOverrideBodyVertexLimitRaise]
hash = 62d6efc5
[TextureOverrideBodyB]
hash = 6f8c993d
match_first_index = 62376
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
vb2 = ResourceBlend
drawindexed = 3, 0, 0
[ResourceBlend]
filename = blend.buf
stride = 32
`+viewerBodyResources)
	if len(fixture.result.Meshes) != 1 {
		t.Fatalf("loaded %d meshes, want 1", len(fixture.result.Meshes))
	}

	m := mirroredTestMotion(t)
	m.Game = "SRMI"
	m.skins = [][]int{{0, 2, 1}}
	for i := range m.refs {
		m.refs[i].nodes[0] = 0
	}
	skin := motionDrawSkin{Skin: 0, Joints: []int{2, -1, 1}}
	m.drawReferences = map[MotionDraw]MotionReference{
		{Hash: "6f8c993d", FirstIndex: 62376}: {palette: &skin},
	}
	palette := MotionPalette{Reference: m.ReferenceForDraws(fixture.result.Meshes[0].MotionDraws)}
	addTestVertices(&palette, fullTestWeight(0), [3]float32{-0.3, 0, 0})
	addTestVertices(&palette, fullTestWeight(1), [3]float32{0.3, 0, 0})
	addTestVertices(&palette, fullTestWeight(2), [3]float32{0.3, 0, 0})
	mapped, err := m.MapPalettes(t.Context(), []MotionPalette{palette})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(mapped[0], []int32{1, 0, 2}) {
		t.Errorf("SRMI draw mapped to %v, want remapped joints 1 and 2 with inferred node 0 between them", mapped[0])
	}
}

func TestCharacterMotion_ExtendedJointGroup(t *testing.T) {
	t.Parallel()

	m := mirroredTestMotion(t)
	m.skins = [][]int{{1, 0, 2}}
	var original, repeated, interpolated MotionPalette
	rigid := mirroredTestMotion(t)
	rigid.skins = m.skins
	for i := range m.refs {
		r := &m.refs[i]
		if r.nodes[0] != 1 {
			continue
		}

		// Three rigid vertices on one joint and one on another interpolate to 75/25.
		other := *r
		other.nodes[0] = 0
		rigid.refs = append(rigid.refs, *r, *r, other)
		addTestVertices(&interpolated, [8]uint16{0, 1, 0, 0, 49151, 16384}, r.position)

		weight := 0.75 + 15*r.position[1]
		r.nodes[1] = 0
		r.weights = [4]float32{weight, 1 - weight}
		w := uint16(math.Round(float64(weight) * 65535))
		addTestVertices(&original, [8]uint16{0, 1, 0, 0, w, 65535 - w}, r.position)
	}
	addTestVertices(&repeated, [8]uint16{0, 1, 0, 0, 49151, 16384},
		[3]float32{-0.3, -1e-6, -1e-6}, [3]float32{-0.3, 1e-6, -1e-6}, [3]float32{-0.3, -1e-6, 1e-6})
	for _, palette := range []*MotionPalette{&original, &repeated, &interpolated} {
		for i := range 16 {
			addTestVertices(palette, fullTestWeight(0), [3]float32{0.3, float32(i) * 0.001, 0})
		}
	}
	for _, tc := range []struct {
		name      string
		reference MotionReference
	}{
		{name: "known draw", reference: MotionReference{palette: &motionDrawSkin{Skin: 0}}},
		{name: "inferred skin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			for _, test := range []struct {
				name    string
				motion  *CharacterMotion
				palette MotionPalette
				want    int32
			}{
				{"original weights", m, original, 1},
				{"one original position across cell boundaries", m, repeated, 2},
				{"interpolated weights only", rigid, interpolated, 2},
			} {
				test.palette.Reference = tc.reference
				got, err := test.motion.MapPalettes(t.Context(), []MotionPalette{test.palette})
				if err != nil {
					t.Fatal(err)
				}
				if got[0][0] != test.want {
					t.Errorf("%s: group follows node %d, want %d", test.name, got[0][0], test.want)
				}
			}
		})
	}
}

func TestCharacterMotion_ReassignedDrawGroup(t *testing.T) {
	t.Parallel()

	m := mirroredTestMotion(t)
	// One vertex is just within 25 cm of joint 1, but the group has moved to a different part of the mesh.
	m.skins = [][]int{{0, 1, 2}}
	var palette MotionPalette
	palette.Reference = MotionReference{palette: &motionDrawSkin{Joints: []int{1}}}
	for _, y := range []float32{0.249, 0.27, 0.29} {
		p := [3]float32{-0.3, y, 0}
		addTestVertices(&palette, fullTestWeight(0), p)
		m.refs = append(m.refs, motionReference{position: p, nodes: [4]int32{0, -1, -1, -1}, weights: [4]float32{1}})
	}
	mapped, err := m.MapPalettes(t.Context(), []MotionPalette{palette})
	if err != nil {
		t.Fatal(err)
	}
	if got := mapped[0][0]; got != 0 {
		t.Errorf("reassigned group mapped to node %d, want node 0", got)
	}
}

func TestCharacterMotion_DistantDrawJointMatchesOriginal(t *testing.T) {
	t.Parallel()

	m := mirroredTestMotion(t)
	m.nodes = append(m.nodes, motionNode{parent: 0, world: motionIdentity()})
	m.skins = [][]int{{0, 1, 2, 3}}
	// The auxiliary joint is 30 cm from its vertices and shares them with a much stronger joint.
	for i := range m.refs {
		if m.refs[i].nodes[0] == 1 {
			m.refs[i].nodes[1] = 3
			m.refs[i].weights = [4]float32{0.9, 0.1}
		}
	}
	var palette MotionPalette
	palette.Reference = MotionReference{palette: &motionDrawSkin{Skin: 0}}
	addTestVertices(&palette, fullTestWeight(0), [3]float32{})
	addTestVertices(&palette, fullTestWeight(2), [3]float32{0.3, 0, 0})
	addTestVertices(&palette, [8]uint16{1, 3, 0, 0, 58981, 6554}, [3]float32{-0.3, 0, 0})
	mapped, err := m.MapPalettes(t.Context(), []MotionPalette{palette})
	if err != nil {
		t.Fatal(err)
	}
	if got := mapped[0][3]; got != 3 {
		t.Errorf("auxiliary group mapped to node %d, want 3", got)
	}
}

func TestCharacterMotion_MapPalettesRecoversDistantGroupOutsideDominantSkin(t *testing.T) {
	m := mirroredTestMotion(t)
	m.skins = [][]int{{1}, {2}}
	for i := range m.refs {
		if m.refs[i].nodes[0] == 2 {
			m.refs[i].skin = 1
		}
	}
	var palette MotionPalette
	for _, y := range []float32{-0.01, -0.008, -0.006, -0.004, -0.002, 0, 0.002, 0.004, 0.006, 0.008, 0.01} {
		addTestVertices(&palette, fullTestWeight(4), [3]float32{-0.3, y, 0})
	}
	addTestVertices(&palette, fullTestWeight(5), [3]float32{0.3, -0.005, 0}, [3]float32{0.3, 0.005, 0})
	got, err := m.MapPalettes(t.Context(), []MotionPalette{palette})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int32{-1, -1, -1, -1, 1, 2}; !slices.Equal(got[0], want) {
		t.Errorf("MapPalettes() = %v, want %v", got[0], want)
	}
}

// A group no reference vertex lies near follows a bone that no skin holds below a skin joint, as a tail whose mesh the
// source model lacks, but not a node outside the skinned hierarchy.
func TestCharacterMotion_MapPalettesUnskinnedBone(t *testing.T) {
	m := mirroredTestMotion(t)
	rest := func(x, y float64) motionTRS {
		return motionTRS{t: [3]float64{x, y, 0}, r: [4]float64{0, 0, 0, 1}, s: [3]float64{1, 1, 1}}
	}
	m.nodes = append(m.nodes, motionNode{parent: 2, rest: rest(0, 0.4)}, motionNode{parent: 0, rest: rest(-0.1, -0.4)})
	locals := make([]motionTRS, len(m.nodes))
	for i, node := range m.nodes {
		locals[i] = node.rest
	}
	worlds, err := m.worlds(locals, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range m.nodes {
		m.nodes[i].world = worlds[i]
	}
	if err := m.bindSkeleton(motionIdentity()); err != nil {
		t.Fatal(err)
	}

	var palette MotionPalette
	for group, node := range []int{3, 4} {
		p := m.restPosition(node)
		for _, dy := range []float64{-0.005, 0.005} {
			addTestVertices(&palette, fullTestWeight(uint16(group)), [3]float32{
				float32(p[0]), float32(p[1] + dy), float32(p[2]),
			})
		}
	}
	got, err := m.MapPalettes(t.Context(), []MotionPalette{palette})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int32{3, 2}; !slices.Equal(got[0], want) {
		t.Errorf("MapPalettes() = %v, want %v", got[0], want)
	}
}

func TestCharacterMotion_MapPalettesSeam(t *testing.T) {
	left := [][3]float32{{-0.3, -0.005, 0}, {-0.3, 0.005, 0}}
	right := [][3]float32{{0.3, -0.005, 0}, {0.3, 0.005, 0}}
	half := func(a, b uint16) [8]uint16 { return [8]uint16{a, b, 0, 0, 32768, 32767} }
	tests := []struct {
		name     string
		palettes func() []MotionPalette
		want     [][]int32
	}{
		{
			name: "seam vertices link",
			palettes: func() []MotionPalette {
				var a, b MotionPalette
				addTestVertices(&a, fullTestWeight(0), left...)
				addTestVertices(&a, fullTestWeight(0), seamTestPoints(0, 3)...)
				addTestVertices(&b, fullTestWeight(3), seamTestPoints(0, 3)...)
				return []MotionPalette{a, b}
			},
			want: [][]int32{{1}, {-1, -1, -1, 1}},
		},
		{
			name: "seams in mutually exclusive frames do not link",
			palettes: func() []MotionPalette {
				a := MotionPalette{Conditions: ModelViewerDNF{{{Var: "frame", Value: "1"}}}}
				b := MotionPalette{Conditions: ModelViewerDNF{{{Var: "frame", Value: "2"}}}}
				addTestVertices(&a, fullTestWeight(0), left...)
				addTestVertices(&a, fullTestWeight(0), seamTestPoints(0, 3)...)
				addTestVertices(&b, fullTestWeight(3), seamTestPoints(0, 3)...)
				return []MotionPalette{a, b}
			},
			want: [][]int32{{1}, {-1, -1, -1, 2}},
		},
		{
			name: "one touching vertex does not link",
			palettes: func() []MotionPalette {
				var a, b MotionPalette
				addTestVertices(&a, fullTestWeight(0), left...)
				addTestVertices(&a, fullTestWeight(0), seamTestPoints(0, 1)...)
				addTestVertices(&b, fullTestWeight(3), seamTestPoints(0, 1)...)
				return []MotionPalette{a, b}
			},
			want: [][]int32{{1}, {-1, -1, -1, 2}},
		},
		{
			name: "ambiguous weights do not link",
			palettes: func() []MotionPalette {
				// Both groups of a follow the left joint, so any link would move a group of b off the right joint.
				var a, b MotionPalette
				addTestVertices(&a, fullTestWeight(0), left[0])
				addTestVertices(&a, fullTestWeight(1), left...)
				addTestVertices(&a, half(0, 1), seamTestPoints(0, 3)...)
				addTestVertices(&b, half(3, 4), seamTestPoints(0, 3)...)
				return []MotionPalette{a, b}
			},
			want: [][]int32{{1, 1}, {-1, -1, -1, 2, 2}},
		},
		{
			name: "one vertex matching two weights links",
			palettes: func() []MotionPalette {
				var a, b MotionPalette
				addTestVertices(&a, fullTestWeight(0), left...)
				addTestVertices(&a, fullTestWeight(1), right...)
				addTestVertices(&a, [8]uint16{0, 1, 0, 0, 45875, 19660}, seamTestPoints(0, 1)...)
				addTestVertices(&b, [8]uint16{3, 4, 0, 0, 45875, 19660}, seamTestPoints(0, 1)...)
				return []MotionPalette{a, b}
			},
			want: [][]int32{{1, 2}, {-1, -1, -1, 1, 2}},
		},
		{
			name: "near duplicates at one point do not link",
			palettes: func() []MotionPalette {
				point := [3]float32{0.05005, 0.00005, 0.00005}
				near := [3]float32{0.05005, 0.00005, 0.000051}
				var a, b MotionPalette
				addTestVertices(&a, fullTestWeight(0), left...)
				addTestVertices(&a, fullTestWeight(0), point, near)
				addTestVertices(&b, fullTestWeight(3), point, near)
				return []MotionPalette{a, b}
			},
			want: [][]int32{{1}, {-1, -1, -1, 2}},
		},
		{
			name: "a negligible extra weight still links",
			palettes: func() []MotionPalette {
				var a, b MotionPalette
				addTestVertices(&a, fullTestWeight(0), left...)
				addTestVertices(&a, fullTestWeight(0), seamTestPoints(0, 3)...)
				addTestVertices(&b, [8]uint16{3, 7, 0, 0, 65534, 1}, seamTestPoints(0, 3)...)
				return []MotionPalette{a, b}
			},
			want: [][]int32{{1}, {-1, -1, -1, 1, -1, -1, -1, 2}},
		},
		{
			name: "a chain through other palettes keeps one palette's groups apart",
			palettes: func() []MotionPalette {
				var a, b, c MotionPalette
				addTestVertices(&a, fullTestWeight(0), left...)
				addTestVertices(&a, fullTestWeight(0), seamTestPoints(0, 3)...)
				addTestVertices(&a, fullTestWeight(1), right...)
				addTestVertices(&a, fullTestWeight(1), seamTestPoints(0.1, 3)...)
				addTestVertices(&b, fullTestWeight(0), seamTestPoints(0, 3)...)
				addTestVertices(&b, fullTestWeight(0), seamTestPoints(0.2, 3)...)
				addTestVertices(&c, fullTestWeight(0), seamTestPoints(0.2, 3)...)
				addTestVertices(&c, fullTestWeight(0), seamTestPoints(0.1, 3)...)
				return []MotionPalette{a, b, c}
			},
			want: [][]int32{{1, 2}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := mirroredTestMotion(t).MapPalettes(t.Context(), tt.palettes())
			if err != nil {
				t.Fatal(err)
			}
			for i, want := range tt.want {
				if !slices.Equal(got[i], want) {
					t.Errorf("palette %d = %v, want %v", i, got[i], want)
				}
			}
		})
	}
}

// addTestVertices appends points with one set of bone weights to a palette.
func addTestVertices(palette *MotionPalette, blend [8]uint16, points ...[3]float32) {
	for _, point := range points {
		palette.Positions = append(palette.Positions, point[:]...)
		palette.Blend = append(palette.Blend, blend[:]...)
	}
}

func fullTestWeight(group uint16) [8]uint16 {
	return [8]uint16{group, 0, 0, 0, 65535}
}

// seamTestPoints returns n points 1 mm apart from (0.05, y, 0): no reference vertex of mirroredTestMotion lies near
// them, and its right joint is the nearest.
func seamTestPoints(y float32, n int) [][3]float32 {
	points := make([][3]float32, n)
	for i := range points {
		points[i] = [3]float32{0.05, y, float32(i) * 0.001}
	}
	return points
}

var viewerMotionTestIdentity = [12]float32{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0}

func TestDecodeModelViewerMeshBlendSingleGroup(t *testing.T) {
	blend := decodeModelViewerMeshBlend([]byte{3, 0, 0, 0, 0, 0, 0, 0}, 4, 0, nil, 2)
	want := []uint16{3, 0, 0, 0, 65535, 0, 0, 0, 0, 0, 0, 0, 65535, 0, 0, 0}
	if !slices.Equal(blend, want) {
		t.Fatalf("blend = %v, want %v", blend, want)
	}

	dir := t.TempDir()
	position := modelViewerResource{Filename: "position.buf", Stride: 16}
	iris := modelViewerResource{Filename: "iris.buf", Stride: 8, Format: "DXGI_FORMAT_R16G16B16A16_UINT"}
	if err := os.WriteFile(filepath.Join(dir, position.Filename), make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(dir, iris.Filename),
		[]byte{0, 0, 0, 0, 0, 0, 0, 0, 40, 1, 0, 0, 0, 0, 0, 0},
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	cache := newModelViewerBufferCache(t.Context())
	source := resolveModelViewerBlendSource(dir, []string{"iris"}, position, 0, false, MotionDraw{},
		map[string]modelViewerResource{"iris": iris}, nil, cache)
	blend = readModelViewerMeshBlend(cache, source, []uint32{1, 0}, 2)
	want[0] = 296
	if !slices.Equal(blend, want) {
		t.Fatalf("rigid iris blend = %v, want %v", blend, want)
	}
}

// A WWMI draw binds its blend buffer as vb4, eight groups then eight weights per row, of which the four strongest
// are kept. Without a vb4 binding it is the BlendBuffer beside the PositionBuffer.
func TestResolveModelViewerBlendSourceWWMI(t *testing.T) {
	dir := t.TempDir()
	blendRow := []byte{5, 9, 1, 2, 3, 0, 0, 0, 10, 200, 30, 15, 0, 0, 0, 0}
	for name, data := range map[string][]byte{
		"Position.buf": make([]byte, 12),
		"TexCoord.buf": make([]byte, 16),
		"Blend.buf":    blendRow,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	resources := []modelViewerResource{
		{Name: "ResourcePositionBuffer", Filename: "Position.buf", Stride: 12},
		{Name: "ResourceTexcoordBuffer", Filename: "TexCoord.buf", Stride: 16},
		{Name: "ResourceBlendBuffer", Filename: "Blend.buf", Stride: 16},
	}
	resourceMap := map[string]modelViewerResource{}
	for _, resource := range resources {
		resourceMap[modelViewerNormalizeKey(resource.Name)] = resource
	}
	cache := newModelViewerBufferCache(context.Background())

	source := resolveModelViewerBlendSource(
		dir,
		nil,
		resources[0],
		0,
		true,
		MotionDraw{},
		resourceMap,
		newModelViewerNamedBlends(resources),
		cache,
	)
	if source == nil || filepath.Base(source.path) != "Blend.buf" {
		t.Fatalf("blend source = %+v, want Blend.buf", source)
	}
	shapeKeyed := modelViewerResource{Name: "ResourceShapeKeyedPosition", Filename: "Position.buf", Stride: 12}
	bound := resolveModelViewerBlendSource(dir, []string{"BlendBufferOverride", "ResourceBlendBuffer"}, shapeKeyed,
		0, true, MotionDraw{}, resourceMap, newModelViewerNamedBlends(resources), cache)
	if bound == nil || filepath.Base(bound.path) != "Blend.buf" {
		t.Fatalf("vb4 blend source = %+v, want Blend.buf", bound)
	}
	blend := readModelViewerMeshBlend(cache, source, nil, 1)
	sum := 10.0 + 200 + 30 + 15
	want := []uint16{
		9, 1, 2, 5,
		uint16(math.Round(200 / sum * 65535)), uint16(math.Round(30 / sum * 65535)),
		uint16(math.Round(15 / sum * 65535)), uint16(math.Round(10 / sum * 65535)),
	}
	if !slices.Equal(blend, want) {
		t.Fatalf("blend = %v, want %v", blend, want)
	}
}

func TestCharacterMotion_MapPalettesNonFiniteVertex(t *testing.T) {
	t.Run("nearestJoint fallback ignores non-finite vertices", func(t *testing.T) {
		m := mirroredTestMotion(t)
		var palette MotionPalette
		addTestVertices(
			&palette,
			fullTestWeight(0),
			[3]float32{0.3, 0.5, 0},
			[3]float32{0.3, 0.51, 0},
			[3]float32{float32(math.NaN()), 0.5, 0},
			[3]float32{float32(math.Inf(1)), 0.5, 0},
		)
		got, err := m.MapPalettes(t.Context(), []MotionPalette{palette})
		if err != nil {
			t.Fatal(err)
		}
		if want := []int32{2}; !slices.Equal(got[0], want) {
			t.Errorf("MapPalettes() = %v, want %v", got[0], want)
		}
	})

	t.Run("identitySkin rejects wrong order despite non-finite vertex", func(t *testing.T) {
		m := mirroredTestMotion(t)
		var palette MotionPalette
		for _, y := range []float32{-0.01, -0.006, -0.002, 0.002, 0.006, 0.01} {
			addTestVertices(&palette, fullTestWeight(0), [3]float32{-0.3, y, 0})
		}
		addTestVertices(
			&palette,
			fullTestWeight(1),
			[3]float32{-0.3, -0.004, 0},
			[3]float32{-0.3, 0.004, 0},
			[3]float32{float32(math.NaN()), 0, 0},
		)
		got, err := m.MapPalettes(t.Context(), []MotionPalette{palette})
		if err != nil {
			t.Fatal(err)
		}
		if want := []int32{1, 1}; !slices.Equal(got[0], want) {
			t.Errorf("MapPalettes() = %v, want %v", got[0], want)
		}
	})
}

func TestCharacterMotion_LazyCarryLimitsConcurrent(t *testing.T) {
	rest := motionTRS{r: [4]float64{0, 0, 0, 1}, s: [3]float64{1, 1, 1}}
	// Frames 5 and 6 hold at 4 so step(5,6) == 0; frame 7 moves by 1, matching the moving median of 1 (limit = 8).
	// Without the lazily computed limit (limit == 0), carrySeam clamps before=last and evaluates to 5 instead of 6.
	values := []float32{
		0, 0, 0,
		1, 0, 0,
		2, 0, 0,
		3, 0, 0,
		4, 0, 0,
		4, 0, 0,
		4, 0, 0,
		5, 0, 0,
		5.5, 0, 0,
	}
	m := &CharacterMotion{
		nodes:     []motionNode{{parent: -1, rest: rest, world: motionIdentity()}},
		nodeOrder: []int{0},
		Clips: []CharacterMotionClip{{
			Name:     "starting",
			Frames:   9,
			channels: []motionChannel{{node: 0, path: motionTranslation, values: values}},
			carry:    &motionCarryLimits{},
		}},
	}
	if err := m.bindSkeleton(motionIdentity()); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pose := m.NewPose()
			out := make([][12]float32, 1)
			seam := []CharacterMotionSeam{{Last: 7, Entry: 8, Weight: 1}}
			if err := pose.EvaluateFrom(0, seam, 0, 8, 8, 0, out); err != nil {
				errs <- err
				return
			}
			if math.Abs(float64(out[0][3])-6) > 1e-5 {
				errs <- fmt.Errorf("out[0][3] = %v, want 6", out[0][3])
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent lazy carry evaluate failed: %v", err)
	}
}

func TestCharacterDownloadApproval(t *testing.T) {
	t.Parallel()
	data := []byte("character data")
	entry := characterFileEntry{
		File:   "test.asset",
		Size:   int64(len(data)),
		SHA256: fmt.Sprintf("%x", sha256.Sum256(data)),
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write(data)
	}))
	defer server.Close()
	service := NewWithOptions(Options{Download: infra.NewDownload()})
	t.Cleanup(func() { _ = service.Shutdown() })
	file := filepath.Join(t.TempDir(), entry.File)
	load := func(ctx context.Context) error {
		_, err := service.cachedCharacterFile(ctx, service.motionFiles, server.URL+"/", entry, file, nil)
		return err
	}
	denied := WithCharacterDownloadApproval(t.Context(), func(context.Context) bool { return false })
	if err := load(denied); !errors.Is(err, context.Canceled) || requests.Load() != 0 {
		t.Fatalf("denied download: %v, requests = %d", err, requests.Load())
	}
	approved := WithCharacterDownloadApproval(t.Context(), func(context.Context) bool { return true })
	if err := load(approved); err != nil {
		t.Fatal(err)
	}
	if err := load(denied); err != nil || requests.Load() != 1 {
		t.Fatalf("cached data: %v, requests = %d", err, requests.Load())
	}
}

func TestService_CharacterMotionCache(t *testing.T) {
	service := New()
	defer func() { _ = service.Shutdown() }()

	dir := t.TempDir()
	writeFile := func(name string, size int) string {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}

	f1, f2, f3 := writeFile("a.glb.gz", 16), writeFile("b.glb.gz", 24), writeFile("c.glb.gz", 32)
	k1 := characterMotionCacheKey{game: "GIMI", id: "a", sha256: "1", path: f1}
	k2 := characterMotionCacheKey{game: "GIMI", id: "b", sha256: "2", path: f2}
	k3 := characterMotionCacheKey{game: "GIMI", id: "c", sha256: "3", path: f3}
	m1, m2, m3 := &CharacterMotion{Character: "a"}, &CharacterMotion{Character: "b"}, &CharacterMotion{Character: "c"}

	service.storeCachedMotion(k1, m1)
	service.storeCachedMotion(k2, m2)
	// Touch k1 so k2 becomes the LRU entry to be evicted when k3 arrives.
	if got, ok := service.cachedMotion(k1, 16); !ok || got != m1 {
		t.Fatalf("cachedMotion(k1) = %v, %v; want %v, true", got, ok, m1)
	}
	service.storeCachedMotion(k3, m3)
	service.motionCacheMu.Lock()
	for _, slot := range service.motionCache[len(service.motionCache):cap(service.motionCache)] {
		if slot.motion != nil {
			service.motionCacheMu.Unlock()
			t.Fatal("expected evicted cache slot to clear its motion pointer")
		}
	}
	service.motionCacheMu.Unlock()
	if _, ok := service.cachedMotion(k2, 24); ok {
		t.Error("expected LRU entry k2 to be evicted")
	}
	if got, ok := service.cachedMotion(k1, 16); !ok || got != m1 {
		t.Fatalf("cachedMotion(k1) after eviction = %v, %v; want %v, true", got, ok, m1)
	}

	// Changing the backing file's mtime with the same size invalidates the memory entry.
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(f3, future, future); err != nil {
		t.Fatal(err)
	}
	if _, ok := service.cachedMotion(k3, 32); ok {
		t.Error("expected modified backing file mtime to invalidate cache entry")
	}
	service.storeCachedMotion(k3, m3)

	// Deleting the backing file invalidates the memory entry.
	if err := os.Remove(f1); err != nil {
		t.Fatal(err)
	}
	if _, ok := service.cachedMotion(k1, 16); ok {
		t.Error("expected missing backing file to invalidate cache entry")
	}
	if got, ok := service.cachedMotion(k3, 32); !ok || got != m3 {
		t.Fatalf("cachedMotion(k3) = %v, %v; want %v, true", got, ok, m3)
	}
	if err := service.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if _, ok := service.cachedMotion(k3, 32); ok {
		t.Error("expected Shutdown to clear motion cache")
	}
}
