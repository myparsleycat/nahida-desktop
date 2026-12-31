package modelviewer

import (
	"math"
	"strings"
	"testing"
)

func TestNormalizeModelViewerAnimationFPS(t *testing.T) {
	tests := []struct {
		name string
		fps  float64
		want float64
	}{
		{name: "zero", fps: 0, want: 0},
		{name: "negative", fps: -1, want: 0},
		{name: "nan", fps: math.NaN(), want: 0},
		{name: "positive infinity", fps: math.Inf(1), want: 0},
		{name: "negative infinity", fps: math.Inf(-1), want: 0},
		{name: "fractional", fps: 0.5, want: 0.5},
		{name: "thirty", fps: 30, want: 30},
		{name: "sixty", fps: 60, want: 60},
		{name: "high", fps: 120, want: 120},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := normalizeModelViewerAnimationFPS(test.fps); got != test.want {
				t.Fatalf("normalizeModelViewerAnimationFPS(%v) = %v, want %v", test.fps, got, test.want)
			}
		})
	}
}

func TestDetectModelViewerPresentAnimation(t *testing.T) {
	sections := parseModINI(`[Constants]
global $fps = 30
[Present]
$frame = (time * $fps) // 1
[TextureOverrideFrame]
if $frame == 0
drawindexed = 3, 0, 0
elif $frame == 1
drawindexed = 3, 3, 0
endif`)
	clips := detectModelViewerPresentAnimations(sections, collectModelViewerDefaultVariables(sections), nil)
	if len(clips) != 1 || clips[0].FPS != 30 || len(clips[0].Frames) != 2 ||
		clips[0].Frames[1].Values["frame"] != float64(1) {
		t.Fatalf("clips = %#v", clips)
	}
}

func TestDetectModelViewerPresentAnimationRejectsExcessiveFrameSpan(t *testing.T) {
	sections := parseModINI(`[Constants]
global $fps = 30
[Present]
post $frame = time * $fps
[TextureOverrideFrame]
if $frame == 0
drawindexed = 3, 0, 0
elif $frame == 100000
drawindexed = 3, 3, 0
endif`)
	clips := detectModelViewerPresentAnimations(sections, collectModelViewerDefaultVariables(sections), nil)
	if len(clips) != 0 {
		t.Fatalf("clips = %#v", clips)
	}
}

func TestDetectModelViewerPresentAnimationTimeStartsAtZero(t *testing.T) {
	sections := parseModINI(`[Constants]
global $fps = 20
[Present]
$frame = time * $fps
[TextureOverrideFrame]
if $frame == 10
drawindexed = 3, 0, 0
elif $frame == 11
drawindexed = 3, 3, 0
endif`)
	clips := detectModelViewerPresentAnimations(sections, collectModelViewerDefaultVariables(sections), nil)
	if len(clips) != 1 || clips[0].Frames[0].Time != 0 || clips[0].Frames[1].Time != 0.05 ||
		clips[0].Frames[0].Values["frame"] != float64(10) {
		t.Fatalf("clips = %#v", clips)
	}
}

func TestDetectModelViewerPresentAccumulatorAnimation(t *testing.T) {
	sections := parseModINI(`[Constants]
global $speed = 2
global $elapsed = 0
global $frame = 0
[Present]
if ($elapsed + (1 / $speed)) < 3
$elapsed = $elapsed + (1 / $speed)
else
$elapsed = 0
endif
$frame = $elapsed // 1
[TextureOverrideFrame]
if $frame == 0
drawindexed = 3, 0, 0
elif $frame == 2
drawindexed = 3, 3, 0
endif`)
	clips := detectModelViewerPresentAnimations(sections, collectModelViewerDefaultVariables(sections), nil)
	if len(clips) != 1 || clips[0].ID != "frame" || clips[0].FPS != 30 || clips[0].FrameStart != 0 ||
		clips[0].FrameEnd != 2 ||
		len(clips[0].Frames) != 3 {
		t.Fatalf("clips = %#v", clips)
	}
}

func TestPresentAccumulatorHoldsResetFrameUntilTimerExpires(t *testing.T) {
	t.Parallel()
	const ini = `[Constants]
global $paused = 0
global $progress = 0
global $last = 0
global $wait = 0.5
global $step = 2
[KeyStep]
type = cycle
$step = 2, 4
[KeyWait]
type = cycle
$wait = 0.5, 1
[Present]
if $paused == 0
if ($progress + (1 / $step)) < 3
$progress = $progress + (1 / $step)
$last = time
else
$progress = 0
$paused = 1
endif
else if time - $last > $wait
$paused = 0
endif
$part = $progress // 1
[TextureOverridePart]
vb0 = ResourcePos
vb1 = ResourceTc
ib = ResourceBodyIB
if $part == 0
drawindexed = 3, 0, 0
else if $part == 1
drawindexed = 3, 0, 0
else if $part == 2
drawindexed = 3, 0, 0
endif`
	result := loadViewerMod(t, t.TempDir(), ini+"\n"+viewerBodyResources)
	if len(result.Animations) != 1 {
		t.Fatalf("got %d clips, want a timed loop", len(result.Animations))
	}
	clip := result.Animations[0]
	inclusive := loadViewerMod(t, t.TempDir(), strings.Replace(ini, "> $wait", ">= $wait", 1)+"\n"+viewerBodyResources)
	if got := len(inclusive.Animations[0].Frames); got != 35 {
		t.Errorf("inclusive timer: got %d frames, want 35", got)
	}
	if !clip.Loop || float64(len(clip.Frames))/clip.FPS != 0.6 {
		t.Fatalf("want a 0.6 second loop, got %d frames at %v fps, loop=%t", len(clip.Frames), clip.FPS, clip.Loop)
	}
	for i, frame := range clip.Frames {
		want := math.Floor(frame.Time * 30)
		if want >= 3 {
			want = 0
		}
		if got := frame.Values["part"]; got != want {
			t.Fatalf("frame %d: part = %v, want %v", i, got, want)
		}
	}
	for _, test := range []struct {
		step, wait float64
		frames     int
	}{
		{4, 0.5, 42},
		{2, 1, 66},
		{4, 1, 72},
	} {
		state := result.ResolveState(map[string]any{"step": test.step, "wait": test.wait})
		active := clip.ForState(state)
		if len(active.Frames) != test.frames || active.PlaybackFPS(state) != 60 {
			t.Errorf("step %v wait %v: got %d frames at %v fps, want %d at 60", test.step, test.wait,
				len(active.Frames), active.PlaybackFPS(state), test.frames)
		}
		if active.Frames[int(test.step)-1].Values["part"] != float64(0) ||
			active.Frames[int(test.step)].Values["part"] != float64(1) {
			t.Errorf("step %v: wrong transition to part 1", test.step)
		}
	}
}

func TestDetectModelViewerPresentAccumulatorStages(t *testing.T) {
	t.Parallel()
	sections := parseModINI(`[Constants]
global $mode = 1
global $rate = 1
global $speed = 1
global $elapsed = 0
global $frame = 0
global $repeat = 4
global $limit = 7
[KeyRate]
type = cycle
$rate = 0, 1
[KeyMode]
type = cycle
$mode = 0, 1, 2, 3
[Present]
if $rate == 0
$speed = 1
else
$speed = 2
endif
if $mode == 0
$elapsed = 9
elif $mode == 1
if $frame == 9 && $elapsed == 9
$elapsed = 0
else if ($elapsed + (1/$speed)) < 3
$elapsed = $elapsed + (1/$speed)
else if ($elapsed + (1/$speed)) >= 3
$mode = 2
endif
elif $mode == 2
if ($elapsed + (1/$speed)) < $limit
$elapsed = $elapsed + (1/$speed)
elif ($elapsed + (1/$speed)) >= $limit
$elapsed = $repeat
endif
elif $mode == 3
if ($elapsed + (1/$speed)) < 9
$elapsed = $elapsed + (1/$speed)
else
$mode = 0
endif
endif
$frame = $elapsed // 1
[TextureOverrideBody]
if $frame == 0
drawindexed = 3, 0, 0
elif $frame == 9
drawindexed = 3, 3, 0
endif`)
	defaults := collectModelViewerDefaultVariables(sections)
	clips := detectModelViewerPresentAnimations(sections, defaults, nil)
	if len(clips) != 1 || clips[0].Selector != "mode" {
		t.Fatalf("clips = %+v", clips)
	}
	clip := clips[0]
	want := map[string]ModelViewerAnimationSegment{
		"0": {Start: 9, End: 9},
		"1": {Start: 0, End: 6, Loop: true, LoopStart: 4},
		"2": {Start: 4, End: 6, Loop: true, LoopStart: 4},
		"3": {Start: 0, End: 9},
	}
	for mode, segment := range want {
		if got := clip.Segments[mode]; got != segment {
			t.Errorf("mode %s: segment = %+v, want %+v", mode, got, segment)
		}
	}
	transport := ModelViewerTransport{
		DefaultState: defaults,
		StateRules:   extractModelViewerDirectStateRules(sections, defaults),
	}
	playback := ModelViewerAnimationClip{
		Rate:     clip.Rate,
		FPS:      clip.FPS,
		Selector: clip.Selector,
		Segments: clip.Segments,
	}
	for rate, fps := range []float64{60, 30} {
		if got := playback.PlaybackFPS(transport.ResolveState(map[string]any{"rate": rate})); got != fps {
			t.Errorf("rate %d: fps = %v, want %v", rate, got, fps)
		}
	}
	transport.Animations = []ModelViewerAnimationClip{playback}
	transport.Variables = []ModelViewerVariable{
		{ID: "mode", Values: []ModelViewerVariableValue{{Value: 1}, {Value: 2}}},
	}
	ineffective, err := newModelViewerEvaluator(t.Context(), transport).evaluate(t.Context(), "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(ineffective) != 0 {
		t.Errorf("changing playback range marked ineffective: %v", ineffective)
	}
}

func TestDetectModelViewerIncrementalAnimationUsesFirstReset(t *testing.T) {
	sections := parseModINI(`[Constants]
global $speed = 2
global $tick = 0
global $frame = 0
[Present]
post $tick = $tick + 1
if $tick % $speed == 0
if $frame < 5
$frame = $frame + 1
$frame = 2
$frame = 0
endif
endif
[TextureOverrideFrame]
if $frame == 0
drawindexed = 3, 0, 0
elif $frame == 5
drawindexed = 3, 3, 0
endif`)
	clips := detectModelViewerIncrementalAnimations(sections, collectModelViewerDefaultVariables(sections), nil)
	if len(clips) != 1 || clips[0].FrameStart != 2 || clips[0].FrameEnd != 5 {
		t.Fatalf("clips = %#v", clips)
	}
}

func TestDetectModelViewerPresentAnimationKeepsFirstClipForID(t *testing.T) {
	sections := parseModINI(`[Constants]
global $fps = 20
global $speed = 2
global $tick = 0
global $frame = 0
[Present]
post $frame = time * $fps
post $tick = $tick + 1
if $tick % $speed == 0
if $frame < 5
$frame = $frame + 1
$frame = 2
endif
endif
[TextureOverrideFrame]
if $frame == 0
drawindexed = 3, 0, 0
elif $frame == 4
drawindexed = 3, 3, 0
endif`)
	clips := detectModelViewerPresentAnimations(sections, collectModelViewerDefaultVariables(sections), nil)
	if len(clips) != 1 || clips[0].FPS != 20 || clips[0].FrameStart != 0 || clips[0].FrameEnd != 4 {
		t.Fatalf("clips = %#v", clips)
	}
}

func TestModelViewerAnimationDomainExpandsFrameComparisonGates(t *testing.T) {
	sections := parseModINI(`[Constants]
global $fps = 30
global $frame = 0
[Present]
$frame = time * $fps
[TextureOverrideFrameGate]
if $frame < 3
drawindexed = 3, 0, 0
endif
[TextureOverrideFrameRange]
if $frame == 0
drawindexed = 3, 0, 0
elif $frame == 3
drawindexed = 3, 3, 0
endif`)
	variables := buildModelViewerConditionVariables(sections, modelViewerConditionVariables{
		defaults: collectModelViewerDefaultVariables(sections),
	})

	dnf := parseModelViewerConditionDNF("$frame < 3", nil, variables.domains)
	if len(dnf) != 3 {
		t.Fatalf("frame gate DNF = %#v", dnf)
	}
	for index, group := range dnf {
		if len(group) != 1 || group[0].Var != "frame" || group[0].Value != modelViewerString(float64(index)) ||
			group[0].Negate {
			t.Fatalf("frame gate DNF[%d] = %#v", index, group)
		}
	}
	if impossible := parseModelViewerConditionDNF("$frame > 3", nil, variables.domains); len(impossible) != 0 {
		t.Fatalf("out-of-range frame gate = %#v", impossible)
	}
}
