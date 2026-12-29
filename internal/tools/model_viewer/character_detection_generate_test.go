//go:build character_index

package modelviewer

import (
	"math/rand/v2"
	"testing"
)

func TestCharacterSamplePreservesSmallParts(t *testing.T) {
	t.Parallel()
	features := make([]int, 4*characterSampleSize)
	owners := make(map[int]characterFeatureOwner, len(features))
	for i := range features {
		features[i] = i
		role := sampleBody
		if i < characterMinimumMatches {
			role = sampleHead
		} else if i < 3*characterMinimumMatches {
			role = sampleHair
		}
		recordOwner(owners, i, 0, 1<<role)
	}
	recordOwner(owners, 0, 0, 1<<sampleHair)

	sample := sampleFeatures(rand.New(rand.NewPCG(123, 456)), features, owners)
	if len(sample) != characterSampleSize {
		t.Fatalf("got %d samples, want %d", len(sample), characterSampleSize)
	}
	seen := make(map[int]bool)
	var head, hair int
	for _, feature := range sample {
		if seen[feature] {
			t.Fatalf("duplicate feature %d", feature)
		}
		seen[feature] = true
		if feature < characterMinimumMatches {
			head++
		}
		if feature == 0 || feature >= characterMinimumMatches && feature < 3*characterMinimumMatches {
			hair++
		}
	}
	if head < characterMinimumMatches || hair < characterMinimumMatches {
		t.Fatalf("too few distinct matches for a partial mesh: head=%d hair=%d", head, hair)
	}
}
