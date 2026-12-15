package modelviewer

import "testing"

func TestStaticParticleReplacement(t *testing.T) {
	t.Parallel()
	key := CharacterParticle{4: 1, 5: 1, 7: 1, 11: 1}
	load := func(version float32, loopFrame float32, births ...float32) CharacterEffect {
		t.Helper()
		var values []float32
		for _, frame := range births {
			values = append(values, frame/60, (frame+3)/60, 2, version)
			values = append(values, key[:]...)
			values = append(values, key[:]...)
		}
		loop := CharacterEffectLoop{}
		if loopFrame >= 0 {
			loop = CharacterEffectLoop{Start: loopFrame / 60, FPS: 60}
		}
		tracks, err := readParticleTracks(values, loop)
		if err != nil {
			t.Fatal(err)
		}
		return CharacterEffect{particles: map[string][]characterParticleTrack{"Idle": tracks}}
	}
	count := func(effect CharacterEffect, seconds float32, loop CharacterEffectLoop) int {
		return len(effect.Particles(nil, "Idle", seconds, loop))
	}
	at := func(loopFrame float32, wrapped bool) CharacterEffectLoop {
		return CharacterEffectLoop{Start: loopFrame / 60, FPS: 60, Wrapped: wrapped}
	}

	effect := load(0, -1, 0, 3, 7)
	for frame := range 10 {
		got := effect.Particles(nil, "Idle", float32(frame)/60, CharacterEffectLoop{})
		if len(got) != 1 || got[0] != key {
			t.Fatalf("frame %d: got %v, want a single steady particle", frame, got)
		}
	}
	if got := effect.Particles(nil, "Idle", 10.0/60, CharacterEffectLoop{}); len(got) != 0 {
		t.Fatalf("particle survived the end of the emission: %v", got)
	}

	pulses := load(0, -1, 0, 4, 8)
	if got := pulses.Particles(nil, "Idle", 3.5/60, CharacterEffectLoop{}); len(got) != 0 {
		t.Fatalf("filled a regular pause between pulses: %v", got)
	}

	// At 18 particles per second, every third replacement falls one tick after expiry.
	pulses = load(1, -1, 3, 6, 9, 13, 16, 19, 23)
	for _, frame := range []float32{12, 22} {
		if got := pulses.Particles(nil, "Idle", frame/60, CharacterEffectLoop{}); len(got) != 0 {
			t.Fatalf("filled a baked pause at frame %v: %v", frame, got)
		}
	}

	effect = load(0, 3, 0, 3, 7)
	for frame := range 10 {
		if got := count(effect, float32(frame)/60, at(3, false)); got != 1 {
			t.Fatalf("first pass frame %d: got %d particles, want 1", frame, got)
		}
		want := 0
		if frame >= 3 {
			want = 1
		}
		if got := count(effect, float32(frame)/60, at(3, true)); got != want {
			t.Fatalf("looped frame %d: got %d particles, want %d", frame, got, want)
		}
	}
	if got := count(effect, 10.0/60, at(3, true)); got != 0 {
		t.Fatalf("looped particle survived the end of the emission: %d", got)
	}

	mid := load(0, 5, 0, 3, 7)
	for frame := range 10 {
		if got := count(mid, float32(frame)/60, at(5, false)); got != 1 {
			t.Fatalf("mid-entry first pass frame %d: got %d particles, want 1", frame, got)
		}
		want := 0
		if frame >= 7 {
			want = 1
		}
		if got := count(mid, float32(frame)/60, at(5, true)); got != want {
			t.Fatalf("mid-entry looped frame %d: got %d particles, want %d", frame, got, want)
		}
	}

	startOnly := load(0, 8, 0, 3, 7)
	for frame := range 10 {
		if got := count(startOnly, float32(frame)/60, at(8, true)); got != 0 {
			t.Fatalf("start-part-only frame %d: got %d particles after wrap", frame, got)
		}
	}

	wholeLoop := load(0, 0, 0, 3, 7)
	for _, wrapped := range []bool{false, true} {
		for frame := range 10 {
			if got := count(wholeLoop, float32(frame)/60, at(0, wrapped)); got != 1 {
				t.Fatalf("whole-loop wrapped=%v frame %d: got %d particles, want 1", wrapped, frame, got)
			}
		}
	}

	times := []float32{0.63, 0.68, 0.73, 0.78}
	var values []float32
	for i := range 3 {
		values = append(values, times[i], times[i+1], 2, 0)
		values = append(values, key[:]...)
		values = append(values, key[:]...)
	}
	tracks, err := readParticleTracks(values, CharacterEffectLoop{Start: 41.0 / 60, FPS: 60})
	if err != nil {
		t.Fatal(err)
	}
	rounded := CharacterEffect{particles: map[string][]characterParticleTrack{"Idle": tracks}}
	roundedLoop := CharacterEffectLoop{Start: 41.0 / 60, FPS: 60}
	for _, seconds := range []float32{0.65, 0.70, 0.76} {
		if got := count(rounded, seconds, roundedLoop); got != 1 {
			t.Fatalf("rounded start frame %.2f: got %d particles, want 1", seconds*60, got)
		}
		roundedLoop.Wrapped = true
		want := 0
		if seconds >= 0.68 {
			want = 1
		}
		if got := count(rounded, seconds, roundedLoop); got != want {
			t.Fatalf("rounded loop frame %.2f: got %d particles, want %d", seconds*60, got, want)
		}
		roundedLoop.Wrapped = false
	}
}

func TestParticlesLoopedClipDropsStartPartTracks(t *testing.T) {
	startPart := CharacterParticle{0: 1, 4: 1, 5: 1, 7: 1, 11: 1}
	loopPart := CharacterParticle{0: 2, 4: 1, 5: 1, 7: 1, 11: 1}
	values := []float32{0.4167, 1.202, 2, 1}
	values = append(values, startPart[:]...)
	values = append(values, startPart[:]...)
	values = append(values, 0.68, 1.0, 2, 1)
	values = append(values, loopPart[:]...)
	values = append(values, loopPart[:]...)
	tracks, err := readParticleTracks(values, CharacterEffectLoop{})
	if err != nil {
		t.Fatal(err)
	}
	effect := CharacterEffect{particles: map[string][]characterParticleTrack{"Photo 1": tracks}}

	loop := CharacterEffectLoop{Start: 41.0 / 60, FPS: 60}
	if got := effect.Particles(nil, "Photo 1", 0.9, loop); len(got) != 2 {
		t.Fatalf("first pass particles = %v, want both tracks", got)
	}

	loop.Wrapped = true
	got := effect.Particles(nil, "Photo 1", 0.9, loop)
	if len(got) != 1 || got[0] != loopPart {
		t.Fatalf("looped particles = %v, want only the track starting at the loop", got)
	}
}
