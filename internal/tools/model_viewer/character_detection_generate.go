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
		positions := make(map[[3]int16]int)
		vertices := make(map[[5]int16]int)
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

			owner := len(samples)
			samples = append(samples, characterSample{ID: id, SHA256: entry.SHA256})
			for _, part := range original.Parts {
				verticesOfPart := characterVertices{positions: part.Positions, uvs: part.UVs}
				err := verticesOfPart.visit(
					ctx,
					scale,
					nil,
					func(point [3]int16, vertex [5]int16, hasUV bool) {
						recordOwner(positions, point, owner)
						if hasUV {
							recordOwner(vertices, vertex, owner)
						}
					},
				)
				if err != nil {
					return err
				}
			}
		}

		for point, owner := range positions {
			if owner >= 0 {
				samples[owner].Positions = append(samples[owner].Positions, point)
			}
		}
		for vertex, owner := range vertices {
			if owner >= 0 {
				samples[owner].Vertices = append(samples[owner].Vertices, vertex)
			}
		}

		// Keep the two sample streams independent and reproducible across map iteration orders.
		positionRand, vertexRand := rand.New(rand.NewPCG(123, 456)), rand.New(rand.NewPCG(123, 456))
		for i, sample := range samples {
			slices.SortFunc(sample.Positions, func(a, b [3]int16) int { return slices.Compare(a[:], b[:]) })
			slices.SortFunc(sample.Vertices, func(a, b [5]int16) int { return slices.Compare(a[:], b[:]) })
			samples[i].Positions = sampleFeatures(positionRand, sample.Positions)
			samples[i].Vertices = sampleFeatures(vertexRand, sample.Vertices)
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

func recordOwner[T comparable](owners map[T]int, key T, owner int) {
	if previous, ok := owners[key]; ok && previous != owner {
		owners[key] = -1
	} else {
		owners[key] = owner
	}
}

func sampleFeatures[T any](rng *rand.Rand, features []T) []T {
	rng.Shuffle(len(features), func(i, j int) { features[i], features[j] = features[j], features[i] })
	return features[:min(characterSampleSize, len(features))]
}
