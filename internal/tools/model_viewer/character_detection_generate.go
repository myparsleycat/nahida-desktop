//go:build character_index

package modelviewer

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"

	"github.com/fxamacker/cbor/v2"

	"nahida.live/desktop/internal/platform"
)

func GenerateCharacterIndex(ctx context.Context, source, destination string) error {
	games, err := characterOriginalIndex()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return err
	}

	service := New()
	defer service.Shutdown()
	for _, game := range slices.Sorted(maps.Keys(games)) {
		entries := games[game]
		samples := make([]characterSample, 0, len(entries))
		positions := make(map[[3]int16]characterFeatureOwner)
		vertices := make(map[[5]int16]characterFeatureOwner)
		scale := 1000 / modUnitsPerMetre(game)
		for _, id := range slices.Sorted(maps.Keys(entries)) {
			entry := entries[id]
			data, err := readCachedCharacterFile(ctx, filepath.Join(source, entry.File), entry.characterFileEntry)
			if err != nil {
				return err
			}
			original, err := service.parseCharacterOriginal(data, game)
			if err != nil {
				return fmt.Errorf("%s: %w", entry.File, err)
			}

			owner := int32(len(samples))
			samples = append(samples, characterSample{ID: id, SHA256: entry.SHA256})
			for _, part := range original.Parts {
				var role uint8
				switch {
				case part.Role == OriginalRoleHair:
					role = 1 << sampleHair
				case IsHeadRole(part.Role):
					role = 1 << sampleHead
				case part.Role == OriginalRoleBody:
					role = 1 << sampleBody
				}
				verticesOfPart := characterVertices{positions: part.Positions, uvs: part.UVs}
				err := verticesOfPart.visit(
					ctx,
					scale,
					nil,
					func(point [3]int16, vertex [5]int16, hasUV bool) {
						recordOwner(positions, point, owner, role)
						if hasUV {
							recordOwner(vertices, vertex, owner, role)
						}
					},
				)
				if err != nil {
					return err
				}
			}
		}

		for point, owner := range positions {
			if owner.index >= 0 {
				samples[owner.index].Positions = append(samples[owner.index].Positions, point)
			}
		}
		for vertex, owner := range vertices {
			if owner.index >= 0 {
				samples[owner.index].Vertices = append(samples[owner.index].Vertices, vertex)
			}
		}

		// Keep the two sample streams independent and reproducible across map iteration orders.
		positionRand, vertexRand := rand.New(rand.NewPCG(123, 456)), rand.New(rand.NewPCG(123, 456))
		for i, sample := range samples {
			slices.SortFunc(sample.Positions, func(a, b [3]int16) int { return slices.Compare(a[:], b[:]) })
			slices.SortFunc(sample.Vertices, func(a, b [5]int16) int { return slices.Compare(a[:], b[:]) })
			samples[i].Positions = sampleFeatures(positionRand, sample.Positions, positions)
			samples[i].Vertices = sampleFeatures(vertexRand, sample.Vertices, vertices)
		}

		data, err := cbor.Marshal(samples)
		if err != nil {
			return err
		}
		if err := platform.WriteFileAtomic(filepath.Join(destination, game+".cbor"), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

const (
	sampleHair = iota
	sampleHead
	sampleBody
	sampleRoleCount
)

type characterFeatureOwner struct {
	index int32
	roles uint8
}

func recordOwner[T comparable](owners map[T]characterFeatureOwner, key T, owner int32, role uint8) {
	previous, ok := owners[key]
	if ok && previous.index != owner {
		owner = -1
	}
	owners[key] = characterFeatureOwner{index: owner, roles: previous.roles | role}
}

func sampleFeatures[T comparable](rng *rand.Rand, features []T, owners map[T]characterFeatureOwner) []T {
	rng.Shuffle(len(features), func(i, j int) { features[i], features[j] = features[j], features[i] })
	if len(features) <= characterSampleSize {
		return features
	}

	// Reserve enough features to recognize a partial mesh even after some vertices change.
	const perRole = 16
	var counts [sampleRoleCount]int
	needed := uint8(1<<sampleRoleCount - 1)
	reserved := 0
	for i, feature := range features {
		roles := owners[feature].roles & needed
		if roles == 0 {
			continue
		}
		features[reserved], features[i] = feature, features[reserved]
		reserved++
		for role := range counts {
			if roles&(1<<role) == 0 {
				continue
			}
			counts[role]++
			if counts[role] == perRole {
				needed &^= 1 << role
			}
		}
		if needed == 0 {
			break
		}
	}
	return features[:characterSampleSize]
}
