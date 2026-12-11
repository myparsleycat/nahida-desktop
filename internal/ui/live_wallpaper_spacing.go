package ui

import (
	"cmp"
	"math"
	"slices"
)

type wallpaperGroupModel struct {
	index    int
	minimum  vec3
	maximum  vec3
	position vec3
}

type wallpaperSpacingRange struct {
	minimum, maximum float64
}

func wallpaperNearClipFloor(distance float64) float64 {
	return max(min(0.01, distance*0.01), 1e-5)
}

func spaceWallpaperModels(models []wallpaperGroupModel, camera orbitCamera, aspect float64) bool {
	if !(aspect > 0) || math.IsInf(aspect, 1) {
		return false
	}
	slices.SortStableFunc(models, func(a, b wallpaperGroupModel) int {
		return cmp.Compare(a.minimum[0]+a.maximum[0], b.minimum[0]+b.maximum[0])
	})
	eye := camera.eye()
	right, _, back := camera.basis()
	horizontal := back.scale(math.Tan(camera.lens()/2) * aspect)
	planes := [3]vec3{horizontal.add(right), horizontal.sub(right), back}
	near := wallpaperNearClipFloor(camera.distance)
	leftEdge, rightEdge, totalWidth := models[0].minimum[0], models[0].maximum[0], 0.0
	starts := make([]wallpaperSpacingRange, len(models))
	for i, model := range models {
		shifts := wallpaperSpacingRange{
			minimum: -maxWallpaperPosition - model.position[0],
			maximum: maxWallpaperPosition - model.position[0],
		}
		for j, plane := range planes {
			// The corner furthest along the plane normal bounds the entire model.
			corner := model.minimum
			for axis := range corner {
				if plane[axis] > 0 {
					corner[axis] = model.maximum[axis]
				}
			}
			clearance := plane.dot(eye.sub(corner))
			if j == 2 {
				clearance -= near
			}
			switch {
			case plane[0] > 0:
				shifts.maximum = min(shifts.maximum, clearance/plane[0])
			case plane[0] < 0:
				shifts.minimum = max(shifts.minimum, clearance/plane[0])
			case clearance < 0:
				return false
			}
		}
		if shifts.minimum > shifts.maximum {
			return false
		}
		// Subtract the widths preceding this model. The remaining start constraint is rowStart + i*gap.
		offset := model.minimum[0] - totalWidth
		starts[i] = wallpaperSpacingRange{shifts.minimum + offset, shifts.maximum + offset}
		leftEdge, rightEdge = min(leftEdge, model.minimum[0]), max(rightEdge, model.maximum[0])
		totalWidth += model.maximum[0] - model.minimum[0]
	}

	minimumGap, maximumGap := 0.0, math.Inf(1)
	for i, a := range starts {
		for j := i + 1; j < len(starts); j++ {
			b := starts[j]
			between := float64(j - i)
			minimumGap = max(minimumGap, (b.minimum-a.maximum)/between)
			maximumGap = min(maximumGap, (b.maximum-a.minimum)/between)
		}
	}
	if minimumGap > maximumGap {
		return false
	}
	gaps := float64(len(models) - 1)
	free := rightEdge - leftEdge - totalWidth
	gap := min(max(free/gaps, minimumGap), maximumGap)
	minimumStart, maximumStart := math.Inf(-1), math.Inf(1)
	for i, start := range starts {
		offset := float64(i) * gap
		minimumStart = max(minimumStart, start.minimum-offset)
		maximumStart = min(maximumStart, start.maximum-offset)
	}
	edge := min(max(leftEdge+(free-gap*gaps)/2, minimumStart), maximumStart)
	for i := range models {
		model := &models[i]
		model.position[0] += edge - model.minimum[0]
		edge += model.maximum[0] - model.minimum[0] + gap
	}
	return true
}
