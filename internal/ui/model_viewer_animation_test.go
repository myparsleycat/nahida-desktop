package ui

import (
	"context"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"nahida.live/desktop/internal/mod/character"
	"nahida.live/desktop/internal/tools"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

func TestAdvanceAnimationFrame(t *testing.T) {
	clip := func(loop bool, loopStart int) *modelviewer.ModelViewerAnimationClip {
		return &modelviewer.ModelViewerAnimationClip{
			Loop: loop, LoopStart: loopStart, Frames: make([]modelviewer.ModelViewerAnimationFrame, 10),
		}
	}
	segmented := &modelviewer.ModelViewerAnimationClip{
		Loop: true, LoopStart: 2, LoopEnd: 6, Frames: make([]modelviewer.ModelViewerAnimationFrame, 10),
	}
	entered := &modelviewer.ModelViewerAnimationClip{
		Loop: true, LoopStart: 2, LoopEnd: 6, LoopEntry: 4, Frames: make([]modelviewer.ModelViewerAnimationFrame, 10),
	}
	tests := []struct {
		name         string
		clip         *modelviewer.ModelViewerAnimationClip
		current      int
		steps        int
		wantFrame    int
		wantEnded    int
		wantComplete bool
	}{
		{name: "loop wraps to the first frame", clip: clip(true, 0), current: 8, steps: 3, wantFrame: 1, wantEnded: 1},
		{name: "intro plays before the loop section", clip: clip(true, 6), current: 2, steps: 3, wantFrame: 5},
		{name: "loop section wraps past the intro", clip: clip(true, 6), current: 8, steps: 3, wantFrame: 7,
			wantEnded: 1},
		{name: "loop section wraps more than once", clip: clip(true, 6), current: 9, steps: 9, wantFrame: 6,
			wantEnded: 3},
		{name: "a whole loop lands on the same frame", clip: clip(true, 0), current: 4, steps: 10, wantFrame: 4,
			wantEnded: 1},
		{name: "loop section ends before the end part", clip: segmented, current: 4, steps: 3, wantFrame: 3,
			wantEnded: 1},
		{name: "end part plays out before the loop section", clip: segmented, current: 7, steps: 4, wantFrame: 3,
			wantEnded: 1},
		{name: "end part wraps into the loop section and around it", clip: segmented, current: 7, steps: 9,
			wantFrame: 4, wantEnded: 2},
		{name: "start part goes on at the loop entry", clip: entered, current: 1, steps: 2, wantFrame: 5},
		{name: "start part wraps from the loop entry", clip: entered, current: 1, steps: 4, wantFrame: 3,
			wantEnded: 1},
		{name: "loop section wraps to its start, not its entry", clip: entered, current: 5, steps: 1, wantFrame: 2,
			wantEnded: 1},
		{name: "once stops at the last frame", clip: clip(false, 0), current: 8, steps: 3, wantFrame: 9,
			wantEnded: 1, wantComplete: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			frame, steps, _, ended, complete := advanceAnimationFrame(
				tt.current, time.Duration(tt.steps)*time.Second, 1, tt.clip,
			)
			if frame != tt.wantFrame || ended != tt.wantEnded || complete != tt.wantComplete {
				t.Errorf("got %d, %d, %v; want %d, %d, %v", frame, ended, complete, tt.wantFrame, tt.wantEnded,
					tt.wantComplete)
			}
			if steps != tt.steps {
				t.Errorf("stepped %d frames, want %d", steps, tt.steps)
			}
		})
	}
}

// A shot timed in loops ends when the playback has counted them, so its length must match the frames stepped there.
func TestAnimationPlayFrames(t *testing.T) {
	frames := make([]modelviewer.ModelViewerAnimationFrame, 10)
	tests := []struct {
		name string
		clip *modelviewer.ModelViewerAnimationClip
	}{
		{name: "whole clip loops", clip: &modelviewer.ModelViewerAnimationClip{Loop: true, Frames: frames}},
		{name: "start part", clip: &modelviewer.ModelViewerAnimationClip{Loop: true, LoopStart: 3, Frames: frames}},
		{name: "start, loop and end parts with a loop entry", clip: &modelviewer.ModelViewerAnimationClip{
			Loop: true, LoopStart: 2, LoopEnd: 6, LoopEntry: 4, Frames: frames,
		}},
		{name: "once, played again at its end", clip: &modelviewer.ModelViewerAnimationClip{Frames: frames}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			frame, stepped, ended := 0, 0, 0
			for loops := 1; loops <= 3; loops++ {
				for ended < loops {
					var n int
					var complete bool
					frame, _, _, n, complete = advanceAnimationFrame(frame, time.Second, 1, tt.clip)
					stepped, ended = stepped+1, ended+n
					if complete {
						frame = 0
					}
				}
				if got := animationPlayFrames(tt.clip, loops); got != stepped {
					t.Errorf("animationPlayFrames(%d) = %d, want %d", loops, got, stepped)
				}
			}
		})
	}
}

// The frame shown last before playback goes on into the loop section is where the pose's jump there starts.
func TestLoopEntrySource(t *testing.T) {
	segmented := &modelviewer.ModelViewerAnimationClip{
		Loop: true, LoopStart: 2, LoopEnd: 6, LoopEntry: 4, Frames: make([]modelviewer.ModelViewerAnimationFrame, 10),
	}
	tests := []struct {
		name               string
		current, steps     int
		wantFrom, wantInto int
		wantOK             bool
	}{
		{name: "start part into the loop entry", current: 0, steps: 3, wantFrom: 1, wantInto: 4, wantOK: true},
		{name: "within the start part", current: 0, steps: 1},
		{name: "within the loop section", current: 2, steps: 2},
		{name: "loop section wraps", current: 5, steps: 1, wantFrom: 5, wantInto: 2, wantOK: true},
		{name: "end part wraps", current: 8, steps: 2, wantFrom: 9, wantInto: 2, wantOK: true},
		{name: "end part wraps and the loop section wraps again", current: 8, steps: 7, wantFrom: 5, wantInto: 2,
			wantOK: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			frame, wraps := loopAnimationFrame(segmented, tt.current, tt.current+tt.steps)
			from, into, ok := loopEntrySource(segmented, tt.current, frame, wraps)
			if ok != tt.wantOK || ok && (from != tt.wantFrom || into != tt.wantInto) {
				t.Errorf("got %d to %d, %v; want %d to %d, %v", from, into, ok, tt.wantFrom, tt.wantInto, tt.wantOK)
			}
		})
	}
}

// A jump into the loop section that comes while the last one still eases out carries both, and each eases out over
// the frames played since it, however the frames shown wrap.
func TestViewerMotionSeams(t *testing.T) {
	clip := &modelviewer.ModelViewerAnimationClip{
		Loop: true, LoopStart: 2, LoopEnd: 20, LoopEntry: 15, FPS: 60,
		Frames: make([]modelviewer.ModelViewerAnimationFrame, 25),
	}
	m := &viewerMotion{}
	frame := 1
	play := func(steps int) {
		t.Helper()
		next, wraps := loopAnimationFrame(clip, frame, frame+steps)
		m.advanceSeams(clip, frame, next, wraps, steps)
		frame = next
	}

	play(1)
	play(4)
	seams := m.seam(clip, frame, 2, 0.5)
	if want := (modelviewer.CharacterMotionSeam{Last: 19, Entry: 2, Weight: 0.5}); seams[0] != want {
		t.Errorf("rising seam = %+v, want %+v", seams[0], want)
	}
	if got := seams[1]; got.Last != 1 || got.Entry != 15 || got.Weight <= 0 || got.Weight >= 1 {
		t.Errorf("entry seam while the next rises = %+v, want 1 to 15 still easing out", got)
	}

	play(1)
	seams = m.seam(clip, frame, frame+1, 0)
	if want := (modelviewer.CharacterMotionSeam{Last: 19, Entry: 2, Weight: 1}); seams[0] != want {
		t.Errorf("wrap seam = %+v, want %+v", seams[0], want)
	}
	if got := seams[1]; got.Last != 1 || got.Entry != 15 || got.Weight <= 0 || got.Weight >= 1 {
		t.Errorf("entry seam after the wrap = %+v, want 1 to 15 still easing out", got)
	}

	play(16)
	if seams = m.seam(clip, frame, frame+1, 0); seams[0].Weight != 0 || seams[1].Weight != 0 {
		t.Errorf("seams most of a loop later = %+v, want none", seams)
	}
}

func TestViewerMotionLoopWrapped(t *testing.T) {
	motion := &modelviewer.CharacterMotion{
		FPS:   60,
		Clips: []modelviewer.CharacterMotionClip{{Name: "Photo 1", Frames: 4, Loop: true, LoopStart: 2}},
	}
	clip := modelviewer.ModelViewerAnimationClip{
		ID: "0", Label: "Photo 1", FPS: 60, Loop: true, LoopStart: 2, LoopEntry: 2,
		Frames: make([]modelviewer.ModelViewerAnimationFrame, 4),
	}
	scene := &viewerScene{}
	m := &viewerMotion{
		scene: scene, motion: motion, pose: motion.NewPose(),
		clips: []modelviewer.ModelViewerAnimationClip{clip},
	}
	m.play.clipID = "0"
	v := &ModelViewer{scene: scene, charMotion: m}

	m.advanceSeams(&m.clips[0], 1, 2, 0, 1)
	if m.wrappedFrames != 0 {
		t.Fatal("entering the loop section from the start part marked playback wrapped")
	}

	m.advanceSeams(&m.clips[0], 3, 2, 1, 1)
	if m.wrappedFrames != 2 {
		t.Fatal("wrapping into the loop section did not mark playback wrapped")
	}
	m.play.frame = 2
	if err := v.poseMotion(time.Now()); err != nil {
		t.Fatal(err)
	}
	if m.posedAt.wrappedFrames != 2 {
		t.Fatal("pose did not carry the wrapped state")
	}

	v.seekTrackFrame(trackMotion, 2)
	if m.wrappedFrames != 0 || m.posedAt.wrappedFrames != 0 {
		t.Errorf("seek did not reset wrapped frames: motion=%v pose=%v", m.wrappedFrames, m.posedAt.wrappedFrames)
	}

	m.advanceSeams(&m.clips[0], 2, 2, 3, 6)
	m.play.playing = false
	saved := v.wallpaperTrack(trackMotion)
	if saved == nil || !saved.Wrapped || saved.WrappedFrames != 6 {
		t.Fatalf("paused track did not record wrapped: %+v", saved)
	}
	m.play.frame, m.wrappedFrames = 0, 0
	if err := v.poseMotion(time.Now()); err != nil {
		t.Fatal(err)
	}
	v.restoreWallpaperTrack(trackMotion, saved)
	if m.play.frame != 2 || m.wrappedFrames != 6 || m.posedAt.wrappedFrames != 6 {
		t.Errorf("restore did not keep wrapped: frame=%d motion=%v pose=%v",
			m.play.frame, m.wrappedFrames, m.posedAt.wrappedFrames)
	}
}

func TestViewerMotionTrackTickUpdatesWrappedWhenFrameIsSame(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		motion := &modelviewer.CharacterMotion{
			FPS:   1,
			Clips: []modelviewer.CharacterMotionClip{{Name: "Photo 1", Frames: 2, Loop: true}},
		}
		clip := modelviewer.ModelViewerAnimationClip{
			ID: "0", Label: "Photo 1", FPS: 1, Loop: true,
			Frames: make([]modelviewer.ModelViewerAnimationFrame, 2),
		}
		scene := &viewerScene{}
		m := &viewerMotion{
			scene: scene, motion: motion, pose: motion.NewPose(),
			clips: []modelviewer.ModelViewerAnimationClip{clip},
		}
		m.play.clipID, m.play.frame, m.play.playing, m.play.stepped = "0", 0, true, true
		m.play.applied = time.Now().Add(-2500 * time.Millisecond)
		v := &ModelViewer{scene: scene, charMotion: m}
		if err := v.poseMotion(time.Now()); err != nil {
			t.Fatal(err)
		}
		revision := v.revision

		v.trackTick(trackMotion, &m.play, m.play.clock)
		if m.play.frame != 0 {
			t.Fatalf("frame = %d, want 0", m.play.frame)
		}
		if m.wrappedFrames != 2 || m.posedAt.wrappedFrames != 2 || v.revision == revision {
			t.Errorf("same-frame wrap did not update pose: motion=%v pose=%v revision=%d (was %d)",
				m.wrappedFrames, m.posedAt.wrappedFrames, v.revision, revision)
		}
		revision = v.revision
		m.play.applied = time.Now().Add(-2500 * time.Millisecond)
		v.trackTick(trackMotion, &m.play, m.play.clock)
		if m.posedAt.wrappedFrames != 4 || v.revision == revision {
			t.Fatal("second full cycle did not update the scrolling effect")
		}
	})
}

// A speed change keeps the share of the frame already played, so a clip drawn between frames goes on from where it
// is, and a mod clip waiting for frames to load keeps waiting rather than starting over.
func TestSetTrackSpeedKeepsFramePhase(t *testing.T) {
	clip := modelviewer.ModelViewerAnimationClip{
		ID: "clip", FPS: 10, Loop: true, Frames: make([]modelviewer.ModelViewerAnimationFrame, 10),
	}
	v := &ModelViewer{scene: &viewerScene{
		transport: modelviewer.ModelViewerTransport{Animations: []modelviewer.ModelViewerAnimationClip{clip}},
	}}
	warming := time.Now()
	v.anim.clipID, v.anim.playing, v.anim.warmSince = clip.ID, true, &warming
	v.anim.applied = time.Now().Add(-50 * time.Millisecond)

	v.setTrackSpeed(trackMod, 0.5)

	if phase := v.anim.phase(v.animationClip(), time.Now()); phase < 0.45 || phase > 0.6 {
		t.Errorf("phase after the speed change = %v, want about 0.5", phase)
	}
	if v.anim.warmSince != &warming {
		t.Error("the speed change restarted the wait for frames to load")
	}
}

func TestSetTrackPlayingRestartsFinishedOnceClip(t *testing.T) {
	t.Run("mod track", func(t *testing.T) {
		clip := modelviewer.ModelViewerAnimationClip{
			ID: "once", FPS: 30, Loop: false, Frames: make([]modelviewer.ModelViewerAnimationFrame, 3),
		}
		v := &ModelViewer{scene: &viewerScene{
			transport: modelviewer.ModelViewerTransport{Animations: []modelviewer.ModelViewerAnimationClip{clip}},
		}}
		v.anim.clipID, v.anim.frame, v.anim.playing = clip.ID, 2, false

		v.setTrackPlaying(trackMod, true)
		if !v.anim.playing || v.anim.frame != 0 || v.revision == 0 {
			t.Errorf("playing=%v frame=%d revision=%d; want true, 0, >0", v.anim.playing, v.anim.frame, v.revision)
		}
	})

	t.Run("motion track", func(t *testing.T) {
		motion := &modelviewer.CharacterMotion{
			FPS:   30,
			Clips: []modelviewer.CharacterMotionClip{{Name: "Skill", Frames: 4, Loop: false}},
		}
		scene := &viewerScene{}
		m := &viewerMotion{
			scene:  scene,
			motion: motion,
			pose:   motion.NewPose(),
			clips: []modelviewer.ModelViewerAnimationClip{{
				ID: "0", FPS: 30, Loop: false, Frames: make([]modelviewer.ModelViewerAnimationFrame, 4),
			}},
		}
		m.play.clipID, m.play.frame, m.play.playing = "0", 3, false
		v := &ModelViewer{scene: scene, charMotion: m}

		v.setTrackPlaying(trackMotion, true)
		if !m.play.playing || m.play.frame != 0 || v.revision == 0 {
			t.Errorf("playing=%v frame=%d revision=%d; want true, 0, >0", m.play.playing, m.play.frame, v.revision)
		}
	})
}

func TestSetTrackPlayingUpdatesPoseAndRevision(t *testing.T) {
	motion := &modelviewer.CharacterMotion{
		FPS:   1,
		Clips: []modelviewer.CharacterMotionClip{{Name: "idle", Frames: 4, Loop: true}},
	}
	scene := &viewerScene{}
	m := &viewerMotion{
		scene:  scene,
		motion: motion,
		pose:   motion.NewPose(),
		clips: []modelviewer.ModelViewerAnimationClip{{
			ID: "0", FPS: 1, Loop: true, Frames: make([]modelviewer.ModelViewerAnimationFrame, 4),
		}},
	}
	m.play.clipID, m.play.frame, m.play.playing = "0", 1, true
	m.play.applied = time.Now().Add(-500 * time.Millisecond)
	v := &ModelViewer{scene: scene, charMotion: m}

	if err := v.poseMotion(time.Now()); err != nil {
		t.Fatal(err)
	}
	if m.posedAt.t <= 0 {
		t.Fatalf("posedAt.t = %v, want mid-frame interpolation > 0 before pause", m.posedAt.t)
	}

	revBeforePause := v.revision
	v.setTrackPlaying(trackMotion, false)
	if m.play.playing || m.posedAt.t != 0 || v.revision <= revBeforePause {
		t.Errorf("after pause: playing=%v t=%v revision=%d (was %d); want false, 0, >%d",
			m.play.playing, m.posedAt.t, v.revision, revBeforePause, revBeforePause)
	}

	revBeforeResume := v.revision
	v.setTrackPlaying(trackMotion, true)
	if !m.play.playing || v.revision <= revBeforeResume {
		t.Errorf("after resume: playing=%v revision=%d (was %d); want true, >%d",
			m.play.playing, v.revision, revBeforeResume, revBeforeResume)
	}
}

func TestWallpaperPauseKeepsTrackPhase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clip := modelviewer.ModelViewerAnimationClip{
			ID: "clip", FPS: 10, Loop: true, Frames: make([]modelviewer.ModelViewerAnimationFrame, 10),
		}
		v := ModelViewer{scene: &viewerScene{
			transport: modelviewer.ModelViewerTransport{Animations: []modelviewer.ModelViewerAnimationClip{clip}},
		}}
		v.anim.clipID, v.anim.playing, v.anim.applied = clip.ID, true, time.Now()
		m := &viewerMotion{
			scene: v.scene, clips: []modelviewer.ModelViewerAnimationClip{clip},
			play: v.anim.viewerPlayback, fadeStart: time.Now(), fadeLength: 100 * time.Millisecond,
		}
		v.charMotion = m
		time.Sleep(25 * time.Millisecond)
		hold := m.motionHold(time.Now())
		v.SetPaused(true)
		time.Sleep(10 * time.Second)
		if got := m.motionHold(time.Now()); got != hold {
			t.Errorf("motion blend changed while paused from %g to %g", hold, got)
		}
		v.setTrackSpeed(trackMotion, 0.5)
		v.SetPaused(false)
		for _, track := range [...]viewerTrack{trackMod, trackMotion} {
			if got := v.interpolation(track, time.Now()); got != 0.25 {
				t.Fatalf("%s resumed at phase %g, want 0.25", track.key(), got)
			}
		}
		time.Sleep(50 * time.Millisecond)
		if got := m.motionHold(time.Now()); got != 0.5 {
			t.Fatalf("motion blend after resuming = %g, want 0.5", got)
		}
	})
}

func TestWallpaperCropsReuseMotionPoseWithinFrame(t *testing.T) {
	motion := &modelviewer.CharacterMotion{
		FPS:   1,
		Clips: []modelviewer.CharacterMotionClip{{Name: "idle", Frames: 4, Loop: true}},
	}
	scene := &viewerScene{transport: modelviewer.ModelViewerTransport{
		Meshes: []modelviewer.ModelViewerMeshTransport{{BlendURL: "weights", BlendPalette: "bones"}},
	}}
	m := &viewerMotion{
		scene: scene, motion: motion, pose: motion.NewPose(),
		clips: []modelviewer.ModelViewerAnimationClip{{
			ID: "0", FPS: 1, Loop: true, Frames: make([]modelviewer.ModelViewerAnimationFrame, 4),
		}},
	}
	start := time.Unix(100, 0)
	m.play.clipID, m.play.playing, m.play.applied = "0", true, start
	viewer := &ModelViewer{
		scene: scene, charMotion: m, tools: &tools.Tools{},
		character: &viewerCharacter{game: "fixture", Character: character.Character{ID: "actor"}},
		ctx: modelviewer.WithWallpaperCharacterFiles(context.Background(), t.TempDir(), "fixture",
			modelviewer.WallpaperCharacterAssets{{ID: "actor", Motion: "motion"}}),
	}
	clock := &viewerFrameClock{shared: true}
	left, right := &viewerViewport{frames: clock}, &viewerViewport{frames: clock}

	clock.beginFrame(start.Add(250 * time.Millisecond))
	viewer.updateWallpaperFrame(left, 1, start.Add(250*time.Millisecond))
	first := m.posed
	viewer.updateWallpaperFrame(right, 1, start.Add(500*time.Millisecond))
	if first == 0 || m.posed != first || m.posedAt.t != 0.25 {
		t.Fatalf("pose versions = (%d, %d), interpolation = %g; want one pose at 0.25", first, m.posed, m.posedAt.t)
	}

	clock.beginFrame(start.Add(750 * time.Millisecond))
	viewer.updateWallpaperFrame(right, 1, start.Add(750*time.Millisecond))
	if m.posed == first || m.posedAt.t != 0.75 {
		t.Errorf("next frame pose = %d, interpolation = %g; want a new pose at 0.75", m.posed, m.posedAt.t)
	}
}

func TestSeekTrackFrameClearsMotionFade(t *testing.T) {
	motion := &modelviewer.CharacterMotion{
		FPS:   60,
		Clips: []modelviewer.CharacterMotionClip{{Name: "idle", Frames: 4, Loop: true}},
	}
	scene := &viewerScene{}
	m := &viewerMotion{
		scene:  scene,
		motion: motion,
		pose:   motion.NewPose(),
		clips: []modelviewer.ModelViewerAnimationClip{{
			ID: "0", FPS: 60, Loop: true, Frames: make([]modelviewer.ModelViewerAnimationFrame, 4),
		}},
	}
	m.play.clipID = "0"
	v := &ModelViewer{scene: scene, charMotion: m}

	if err := v.poseMotion(time.Now()); err != nil {
		t.Fatal(err)
	}
	if !m.pose.Hold() {
		t.Fatal("Hold() returned false after pose evaluation")
	}
	m.fadeStart = time.Now()
	m.fadeStowed = []bool{true}

	v.setMotionFrame(1)
	if m.fadeStart.IsZero() || m.fadeStowed == nil || m.posedAt.hold <= 0 {
		t.Errorf("setMotionFrame cleared active clip fade: fadeStart=%v stowed=%v hold=%v",
			m.fadeStart, m.fadeStowed, m.posedAt.hold)
	}

	v.seekTrackFrame(trackMotion, 2)
	if !m.fadeStart.IsZero() || m.fadeStowed != nil || m.play.frame != 2 || m.posedAt.hold != 0 {
		t.Errorf("seekTrackFrame did not clear fade: fadeStart=%v stowed=%v frame=%d hold=%v",
			m.fadeStart, m.fadeStowed, m.play.frame, m.posedAt.hold)
	}
}

func TestViewerAnimationSelectsAccumulatorLoop(t *testing.T) {
	t.Parallel()
	clip := modelviewer.ModelViewerAnimationClip{
		ID: "frame", Selector: "mode", Loop: true,
		Frames: make([]modelviewer.ModelViewerAnimationFrame, 8),
		Segments: map[string]modelviewer.ModelViewerAnimationSegment{
			"1": {Start: 0, End: 5, Loop: true, LoopStart: 3},
			"2": {Start: 3, End: 5, Loop: true, LoopStart: 3},
			"0": {Start: 7, End: 7},
		},
	}
	for i := range clip.Frames {
		clip.Frames[i].Index = i
	}
	v := &ModelViewer{scene: &viewerScene{transport: modelviewer.ModelViewerTransport{
		Animations: []modelviewer.ModelViewerAnimationClip{clip},
	}}}
	v.resolved = map[string]any{"mode": 1}
	active := v.animationClip()
	if frame, wraps := loopAnimationFrame(active, 0, 6); frame != 3 || wraps != 1 {
		t.Fatalf("after intro and first loop: frame = %d, wraps = %d", frame, wraps)
	}
	v.resolved["mode"] = 2
	if active := v.animationClip(); len(active.Frames) != 3 || active.Frames[0].Index != 3 || active.LoopStart != 0 {
		t.Fatalf("repeat = %+v", active)
	}
	v.resolved["mode"] = 0
	if active := v.animationClip(); len(active.Frames) != 1 || active.Frames[0].Index != 7 || active.Loop {
		t.Fatalf("hold = %+v", active)
	}
	v.anim.rateState = map[string]any{"mode": 2}
	v.scene.schedule = &viewerSchedule{frames: make([][]viewerScheduleItem, 3), loop: true}
	v.syncAnimationRate(time.Now())
	if v.scene.schedule != nil {
		t.Fatal("previous segment still schedules frames after switching to hold")
	}
}

func TestShotLengthUsesTimedLoopControls(t *testing.T) {
	clip := modelviewer.ModelViewerAnimationClip{
		ID: "frame", FPS: 60, Loop: true, Frames: make([]modelviewer.ModelViewerAnimationFrame, 36),
		Timer: &modelviewer.ModelViewerAnimationTimer{
			Limit: 3, Divisor: 2, Delay: 0.5, DivisorVar: "step", DelayVar: "delay",
		},
	}
	v := &ModelViewer{scene: &viewerScene{transport: modelviewer.ModelViewerTransport{
		Animations: []modelviewer.ModelViewerAnimationClip{clip},
	}}}
	shot := WallpaperShot{
		Animation: &wallpaperTrack{Clip: clip.ID},
		State:     map[string]any{"step": 4, "delay": 1},
		Loops:     2,
	}
	if got := v.shotLength(shot); got != 2400*time.Millisecond {
		t.Errorf("shot length = %v, want two 1.2 second loops", got)
	}

	v.ctx = t.Context()
	v.anim.rateState = map[string]any{"step": 2, "delay": 0.5}
	v.anim.frame = 3
	v.resolved = shot.State
	v.syncAnimationRate(time.Now())
	if got := v.anim.values["frame"]; got != float64(0) || v.anim.playing {
		t.Errorf("paused frame 3 after slowing down: value %v, playing %v", got, v.anim.playing)
	}
}

func TestRecordClockHoldsAndResumesInterpolatedPose(t *testing.T) {
	gate := modelviewer.ModelViewerDNF{{{Var: "enabled", Value: "1"}}}
	clip := modelviewer.ModelViewerAnimationClip{
		ID:   "frame",
		FPS:  0.01,
		Loop: true,
		Rate: &modelviewer.ModelViewerAnimationRate{
			When: &gate, Scale: 1, Multipliers: []string{"fps"},
		},
		Frames: make([]modelviewer.ModelViewerAnimationFrame, 4),
	}
	meshes := []modelviewer.ModelViewerMeshTransport{{ShapeTargets: []modelviewer.ModelViewerShapeTarget{{
		Var: "wave", Wave: &modelviewer.ModelViewerShapeWave{
			When: modelviewer.ModelViewerDNF{{}}, Rate: 0.01, Amplitude: 1, AngularScale: math.Pi / 2,
		},
	}}}}
	v := &ModelViewer{
		scene: &viewerScene{
			transport: modelviewer.ModelViewerTransport{
				Meshes:     meshes,
				Animations: []modelviewer.ModelViewerAnimationClip{clip},
			},
		},
	}
	p := &v.anim.viewerPlayback
	p.clipID, p.frame, p.playing = clip.ID, 2, true
	now := time.Unix(0, 0)
	p.applied = now.Add(-50 * time.Second)
	p.rateState = map[string]any{"enabled": 1, "fps": 0.01}
	v.anim.waves = modelviewer.NewShapeWavePlayback(meshes)
	v.anim.values = v.anim.waves.Advance(clip.ID, 0, 0.01, p.rateState)
	weight := func(at time.Time) float64 {
		return v.nextAnimationStates()[0].ShapeWeights[0] * v.interpolation(trackMod, at)
	}
	if got := weight(now); math.Abs(got-0.5) > 1e-9 {
		t.Fatalf("wave weight before hold = %g, want 0.5", got)
	}
	v.resolved = map[string]any{"enabled": 0, "fps": 0.01}
	v.syncAnimationRate(now)
	assertHalf := func(now time.Time) {
		t.Helper()
		if got := v.interpolation(trackMod, now); got < 0.49 || got > 0.51 || p.frame != 2 {
			t.Fatalf("frame %d phase %g", p.frame, got)
		}
	}
	now = now.Add(time.Hour)
	assertHalf(now)
	if got := weight(now); math.Abs(got-0.5) > 1e-9 {
		t.Errorf("held wave weight = %g, want 0.5", got)
	}
	v.resolved = map[string]any{"enabled": 1, "fps": 0.01}
	v.syncAnimationRate(now)
	assertHalf(now)
	if got := v.interpolation(trackMod, now.Add(25*time.Second)); got != 0.75 {
		t.Fatalf("resumed phase %g", got)
	}
	v.resolved = map[string]any{"enabled": 1, "fps": 0}
	v.syncAnimationRate(now)
	if p.frame != 0 || v.interpolation(trackMod, now.Add(time.Hour)) != 0 {
		t.Fatalf("zero rate left frame %d", p.frame)
	}
}

func TestRecordClockStartsDisabled(t *testing.T) {
	gate := modelviewer.ModelViewerDNF{{{Var: "enabled", Value: "1"}}}
	clip := modelviewer.ModelViewerAnimationClip{
		ID:   "swapvar",
		FPS:  24,
		Loop: true,
		Rate: &modelviewer.ModelViewerAnimationRate{Scale: 24, When: &gate},
		Frames: []modelviewer.ModelViewerAnimationFrame{
			{Index: 1, Values: map[string]any{"swapvar": 1}}, {Index: 2, Values: map[string]any{"swapvar": 2}},
		},
	}
	initial := map[string]any{"enabled": 0, "swapvar": 0}
	v := &ModelViewer{
		ctx:      t.Context(),
		resolved: initial,
		scene: &viewerScene{
			transport: modelviewer.ModelViewerTransport{Animations: []modelviewer.ModelViewerAnimationClip{clip}},
		},
	}
	v.anim.rateState = initial
	v.startAnimation(clip.ID)
	assertSelection := func(want int) {
		t.Helper()
		shown, _ := v.presentedState("")
		if got := shown["swapvar"]; got != want {
			t.Fatalf("displayed selection %v, want %d", got, want)
		}
	}
	assertSelection(0)
	v.anim.playing = false
	v.resolved = map[string]any{"enabled": 1, "swapvar": 0}
	v.syncAnimationRate(time.Now())
	assertSelection(1)
	v.setAnimationFrame(1)
	v.resolved = initial
	v.syncAnimationRate(time.Now())
	assertSelection(2)
}

func TestShapeWaveWrapAfterRecordRateChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clip := modelviewer.ModelViewerAnimationClip{
			ID:     "record",
			FPS:    24,
			Loop:   true,
			Rate:   &modelviewer.ModelViewerAnimationRate{Scale: 1, Multipliers: []string{"fps"}},
			Frames: make([]modelviewer.ModelViewerAnimationFrame, 2),
		}
		for i := range clip.Frames {
			clip.Frames[i].Time = float64(i) / 24
		}
		v := &ModelViewer{
			scene: &viewerScene{
				transport: modelviewer.ModelViewerTransport{Animations: []modelviewer.ModelViewerAnimationClip{clip}},
			},
			resolved: map[string]any{"fps": 24},
		}
		v.anim.rateState = v.resolved
		v.anim.waves = modelviewer.NewShapeWavePlayback(
			[]modelviewer.ModelViewerMeshTransport{
				{
					ShapeTargets: []modelviewer.ModelViewerShapeTarget{
						{
							Var:  "wave",
							Wave: &modelviewer.ModelViewerShapeWave{When: modelviewer.ModelViewerDNF{{}}, Rate: 1},
						},
					},
				},
			},
		)
		v.setAnimationFrame(0)
		v.resolved = map[string]any{"fps": 48}
		v.syncAnimationRate(time.Now())
		p := &v.anim.viewerPlayback
		p.speed, p.playing = 2, true
		tick := func(steps int) {
			p.applied = time.Now().Add(-time.Duration(steps) * (time.Second / 96))
			v.trackTick(trackMod, p, p.clock)
		}
		check := func(wantFrames int) {
			t.Helper()
			if got := v.anim.values["wave"].(float64); math.Abs(got-float64(wantFrames)/48) > 1e-9 {
				t.Errorf("frame %d: phase %g, want %d/48", p.frame, got, wantFrames)
			}
		}
		tick(1)
		check(1)
		tick(1)
		check(2)
		tick(4)
		check(6)
		tick(1)
		v.seekTrackFrame(trackMod, 0)
		check(6)
	})
}
