package modelviewer

import (
	"errors"
	"math"
	"slices"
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
	FPS     float32
	Wrapped bool
}

type characterParticleTrack struct {
	from, to float32
	keys     []float32
}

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

func readParticleTracks(values []float32, loop CharacterEffectLoop) ([]characterParticleTrack, error) {
	var tracks []characterParticleTrack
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
		tracks = append(tracks, characterParticleTrack{from: values[0], to: values[1], keys: values[4:end]})
		values = values[end:]
	}
	if legacy && continuousStaticParticle(tracks) {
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
	// Tracks that began in the start part do not repeat with the loop section after playback wraps.
	skipBefore := float32(math.Inf(-1))
	if loop.Wrapped {
		skipBefore = particleLoopCutoff(loop)
	}
	for _, track := range e.particles[clip] {
		if track.from < skipBefore {
			continue
		}
		if !(seconds >= track.from && seconds < track.to) {
			continue
		}
		last := len(track.keys)/16 - 1
		u := (seconds - track.from) / (track.to - track.from) * float32(last)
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
