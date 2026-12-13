package modelviewer

import "testing"

func TestStaticParticleReplacement(t *testing.T) {
	t.Parallel()
	key := CharacterParticle{4: 1, 5: 1, 7: 1, 11: 1}
	load := func(version float32, births ...float32) CharacterEffect {
		t.Helper()
		var values []float32
		for _, frame := range births {
			values = append(values, frame/60, (frame+3)/60, 2, version)
			values = append(values, key[:]...)
			values = append(values, key[:]...)
		}
		tracks, err := readParticleTracks(values)
		if err != nil {
			t.Fatal(err)
		}
		return CharacterEffect{particles: map[string][]characterParticleTrack{"Idle": tracks}}
	}

	effect := load(0, 0, 3, 7)
	for frame := range 10 {
		got := effect.Particles(nil, "Idle", float32(frame)/60)
		if len(got) != 1 || got[0] != key {
			t.Fatalf("frame %d: got %v, want a single steady particle", frame, got)
		}
	}
	if got := effect.Particles(nil, "Idle", 10.0/60); len(got) != 0 {
		t.Fatalf("particle survived the end of the emission: %v", got)
	}

	pulses := load(0, 0, 4, 8)
	if got := pulses.Particles(nil, "Idle", 3.5/60); len(got) != 0 {
		t.Fatalf("filled a regular pause between pulses: %v", got)
	}

	// At 18 particles per second, every third replacement falls one tick after expiry.
	pulses = load(1, 3, 6, 9, 13, 16, 19, 23)
	for _, frame := range []float32{12, 22} {
		if got := pulses.Particles(nil, "Idle", frame/60); len(got) != 0 {
			t.Fatalf("filled a baked pause at frame %v: %v", frame, got)
		}
	}
}
