package lightmapblend

import (
	"cmp"
	"image"
	"slices"
)

const (
	// Tolerance is how far block compression moves a material number.
	Tolerance = 3

	maxMaterials = 12
	// minSkin is how many skin-colored texels a guess needs.
	minSkin = 2000
)

// Material is a material number with how many texels use it.
type Material struct {
	Value uint8 `json:"value"`
	Count int   `json:"count"`
}

// materials groups the numbers that compression spread apart.
func materials(alpha []uint8) []Material {
	var counts [256]int
	for _, value := range alpha {
		counts[value]++
	}
	order := make([]int, len(counts))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(counts[b], counts[a]) })
	var used [256]bool
	var out []Material
	for _, value := range order {
		if counts[value] == 0 || used[value] || len(out) == maxMaterials {
			continue
		}
		material := Material{Value: uint8(value)} //nolint:gosec // An index of 256 entries.
		for near := max(value-Tolerance, 0); near <= min(value+Tolerance, 255); near++ {
			if !used[near] {
				material.Count += counts[near]
				used[near] = true
			}
		}
		out = append(out, material)
	}
	return out
}

func skinMaterial(diffuse *image.NRGBA, alpha []uint8, width, height int) *uint8 {
	var counts [256]int
	total := 0
	for i, value := range alpha {
		x, y := i%width*diffuse.Bounds().Dx()/width, i/width*diffuse.Bounds().Dy()/height
		at := diffuse.PixOffset(x, y)
		r, g, b := int(diffuse.Pix[at]), int(diffuse.Pix[at+1]), int(diffuse.Pix[at+2])
		if r > 215 && r-b > 18 && g > 170 && r-g > 10 {
			counts[value]++
			total++
		}
	}
	if total < minSkin {
		return nil
	}
	skin := mostCommon(counts)
	return &skin
}
