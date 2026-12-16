package modelviewer

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"sync"
)

type CharacterEffectMaterial struct {
	Tint     [4]float32 `json:"tint"`
	Alpha    uint32     `json:"alpha"`
	Scroll   [2]float32 `json:"scroll"`
	Mask     uint32     `json:"mask"`
	Smoke    bool       `json:"smoke"`
	Additive bool       `json:"additive"`
	Order    int        `json:"order"`
}

type CharacterEffect struct {
	CharacterEffectMaterial
	particles map[string][]characterParticleTrack
}

// CharacterEffectLoop describes the loop section of the clip sampling an effect and whether playback has returned to it.
type CharacterEffectLoop struct {
	Start   float32
	End     float32
	FPS     float32
	Wrapped bool
}

type characterParticleTrack struct {
	from, to   float32
	keys       []float32
	keepOnWrap bool
	skipOnWrap bool
	wrapOffset float32
}

type particleEmitter struct {
	Local        bool    `json:"local"`
	HalfTurnX    bool    `json:"halfTurnX"`
	HalfTurnY    bool    `json:"halfTurnY"`
	Continuous   bool    `json:"continuous"`
	Start        float32 `json:"start"`
	Replacement  float32 `json:"replacement"`
	MaxParticles int     `json:"maxParticles"`
	Group        int     `json:"group"`
}

type legacyEffectSettings struct {
	Emitters map[int]particleEmitter `json:"emitters"`
	Opacity  map[int]float32         `json:"opacity"`
}

//go:embed character_effect_legacy.json
var legacyEffectJSON []byte

var legacyEffects = sync.OnceValues(func() (map[string]legacyEffectSettings, error) {
	var settings map[string]legacyEffectSettings
	err := json.Unmarshal(legacyEffectJSON, &settings)
	return settings, err
})

// CharacterParticle matches Particle in model_viewer.hlsl: position and rotation, size and billboard flag,
// linear colour, then the UV scale and offset of one texture sheet cell.
type CharacterParticle [16]float32

func particleLoopCutoff(loop CharacterEffectLoop) float32 {
	if loop.FPS > 0 {
		// Exported track times can be rounded by up to half a frame.
		return loop.Start - 0.5/loop.FPS
	}
	return loop.Start
}

func (emitter particleEmitter) readParticleTracks(
	values []float32,
	loop CharacterEffectLoop,
) ([]characterParticleTrack, error) {
	var tracks []characterParticleTrack
	var longest float32
	legacy := true
	for len(values) > 0 {
		if len(values) < 4 || !(values[0] < values[1]) || math.IsInf(float64(values[1]-values[0]), 0) {
			return nil, errors.New("invalid particle interval")
		}
		count := int(values[2])
		if count < 2 || count > (len(values)-4)/16 || float32(count) != values[2] {
			return nil, errors.New("invalid particle sample count")
		}
		legacy = legacy && values[3] == 0
		end := 4 + count*16
		keys := values[4:end]
		if emitter.Local || emitter.HalfTurnX || emitter.HalfTurnY {
			for i := 0; i < len(keys); i += 16 {
				if emitter.Local {
					keys[i+7] = 0
				}
				if emitter.HalfTurnX {
					keys[i+5] = -keys[i+5]
				}
				if emitter.HalfTurnY {
					keys[i+4] = -keys[i+4]
				}

				// A single half-turn reverses the shader's Z rotation. Two preserve it.
				if emitter.HalfTurnX != emitter.HalfTurnY {
					keys[i+3] = -keys[i+3]
					keys[i+6] = -keys[i+6]
				}
			}
		}
		longest = max(longest, values[1]-values[0])
		tracks = append(tracks, characterParticleTrack{from: values[0], to: values[1], keys: keys})
		values = values[end:]
	}

	if emitter.Continuous && len(tracks) > 0 {
		// A short-lived stream can finish the previous cycle's particles at loop entry.
		// Single-slot and long-lived emitters already have the active particle baked at that time.
		period := loop.End - loop.Start
		carry := emitter.Replacement == 0 && longest <= period && emitter.Start <= loop.Start
		for i := range tracks {
			t := &tracks[i]
			t.keepOnWrap = !carry
			if carry && t.from < loop.End && t.to > loop.End {
				t.wrapOffset = period
			}

			if emitter.Replacement <= 0 {
				continue
			}

			// The last sampled frame can be one tick before the exclusive loop end.
			next := loop.End
			if i+1 < len(tracks) {
				next = tracks[i+1].from
			} else if tracks[0].from > loop.Start {
				continue
			}
			if gap := next - t.to; gap > 0 && gap <= emitter.Replacement+1e-5 {
				t.to = next
			}
		}
		if carry && emitter.Group == 0 {
			limitLoopParticles(emitter.MaxParticles, loop, tracks)
		}
	} else if legacy && continuousStaticParticle(tracks) {
		last := tracks[len(tracks)-1].to
		split := 0
		if loop.Start > 0 {
			cutoff := particleLoopCutoff(loop)
			for split < len(tracks) && tracks[split].from < cutoff {
				split++
			}
		}
		if split > 0 && split < len(tracks) {
			from, keys := tracks[split].from, tracks[0].keys
			tracks[0].to = from
			tracks[1] = characterParticleTrack{from: from, to: last, keys: keys}
			tracks = tracks[:2]
		} else {
			tracks[0].to = last
			tracks = tracks[:1]
		}
	}
	return tracks, nil
}

// Carried particles occupy slots before the baked births of the next cycle.
// Reject a birth once, so it cannot appear later when another particle expires.
func limitLoopParticles(limit int, loop CharacterEffectLoop, variants ...[]characterParticleTrack) {
	if limit <= 0 {
		return
	}

	type event struct {
		at    float32
		delta int
		track *characterParticleTrack
	}
	var events []event
	var until float32
	for _, tracks := range variants {
		for i := range tracks {
			t := &tracks[i]
			if t.wrapOffset > 0 {
				expiry := t.to - t.wrapOffset
				until = max(until, expiry)
				events = append(events, event{at: expiry, delta: -1})
			}
		}
	}
	active := len(events)
	if active == 0 {
		return
	}

	cutoff := particleLoopCutoff(loop)
	for _, tracks := range variants {
		for i := range tracks {
			t := &tracks[i]
			if t.from < cutoff || t.from >= until || t.to <= loop.Start {
				continue
			}
			events = append(events, event{at: max(loop.Start, t.from), delta: 1, track: t})
			if t.to < until {
				events = append(events, event{at: t.to, delta: -1, track: t})
			}
		}
	}

	// Expiry frees a slot for births at the same time.
	slices.SortStableFunc(events, func(a, b event) int {
		return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(a.delta, b.delta))
	})
	for _, e := range events {
		if e.delta > 0 && active >= limit {
			e.track.skipOnWrap = true
		} else if e.track == nil || !e.track.skipOnWrap {
			active += e.delta
		}
	}
}

// Older 60 Hz bakes sometimes kept an expired particle in its slot for one tick.
// Require seamless replacements in the same stream to distinguish a steady glow from regular pulses.
func continuousStaticParticle(tracks []characterParticleTrack) bool {
	if len(tracks) < 3 {
		return false
	}
	first := tracks[0]
	if !slices.Equal(first.keys[16:], first.keys[:len(first.keys)-16]) {
		return false
	}

	const tick = 1.0 / 60
	const tolerance = tick / 1000
	seamless := false
	for i, track := range tracks[1:] {
		if !slices.Equal(track.keys, first.keys) ||
			math.Abs(float64((track.to-track.from)-(first.to-first.from))) > tolerance {
			return false
		}
		gap := track.from - tracks[i].to
		if gap == 0 {
			seamless = true
		} else if math.Abs(float64(gap)-tick) > tolerance {
			return false
		}
	}
	return seamless
}

func (e *CharacterEffect) Particles(
	dst []CharacterParticle,
	clip string,
	seconds float32,
	loop CharacterEffectLoop,
) []CharacterParticle {
	if e.particles == nil {
		return append(dst, CharacterParticle{0, 0, 0, 0, 1, 1, 1, 0, 1, 1, 1, 1, 1, 1, 0, 0})
	}

	skipBefore := particleLoopCutoff(loop)
	for _, track := range e.particles[clip] {
		at := seconds
		if loop.Wrapped {
			if track.skipOnWrap || track.from < skipBefore && !track.keepOnWrap {
				continue
			}
			if at < track.from {
				at += track.wrapOffset
			}
		}
		if !(at >= track.from && at < track.to) {
			continue
		}
		last := len(track.keys)/16 - 1
		u := (at - track.from) / (track.to - track.from) * float32(last)
		i := min(int(u), last-1)
		frac := u - float32(i)
		a, b := track.keys[i*16:], track.keys[(i+1)*16:]
		var p CharacterParticle
		for k := range 12 {
			p[k] = a[k] + (b[k]-a[k])*frac
		}
		// Interpolating the cell offset would scroll across neighbouring sprites.
		copy(p[12:], a[12:16])
		dst = append(dst, p)
	}
	return dst
}
