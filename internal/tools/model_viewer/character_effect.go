package modelviewer

import (
	"errors"
	"math"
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

type characterParticleTrack struct {
	from, to float32
	keys     []float32
}

// CharacterParticle matches Particle in model_viewer.hlsl: position and rotation, size and billboard flag,
// linear colour, then the UV scale and offset of one texture sheet cell.
type CharacterParticle [16]float32

func readParticleTracks(values []float32) ([]characterParticleTrack, error) {
	var tracks []characterParticleTrack
	for len(values) > 0 {
		if len(values) < 4 || !(values[0] < values[1]) || math.IsInf(float64(values[1]-values[0]), 0) {
			return nil, errors.New("invalid particle interval")
		}
		count := int(values[2])
		if count < 2 || count > (len(values)-4)/16 || float32(count) != values[2] {
			return nil, errors.New("invalid particle sample count")
		}
		end := 4 + count*16
		tracks = append(tracks, characterParticleTrack{from: values[0], to: values[1], keys: values[4:end]})
		values = values[end:]
	}
	return tracks, nil
}

func (e *CharacterEffect) Particles(dst []CharacterParticle, clip string, seconds float32) []CharacterParticle {
	if e.particles == nil {
		return append(dst, CharacterParticle{0, 0, 0, 0, 1, 1, 1, 0, 1, 1, 1, 1, 1, 1, 0, 0})
	}
	for _, track := range e.particles[clip] {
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
