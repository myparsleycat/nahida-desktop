package ui

import (
	"image"
	"image/draw"
	"math"
	"testing"

	"nahida.live/desktop/internal/platform"
)

func TestWallpaperLayersUseModelHeight(t *testing.T) {
	const aspect = 2.0
	for _, silhouette := range []image.Rectangle{
		image.Rect(240, 80, 280, 160),
		image.Rect(64, 50, 140, 200),
	} {
		frame := image.NewNRGBA(image.Rect(0, 0, 400, 200))
		draw.Draw(frame, silhouette, image.White, image.Point{}, draw.Src)
		bounds := wallpaperAlphaBounds(frame)
		layer := newWallpaperLayer("Model", ViewerWallpaper{}, bounds, aspect)
		modelCenter := func(layer WallpaperLayer) [2]float64 {
			return [2]float64{
				layer.Center[0] + float64(silhouette.Min.X+silhouette.Max.X-400)/800*layer.Scale,
				layer.Center[1] + float64(silhouette.Min.Y+silhouette.Max.Y-200)/400*layer.Scale,
			}
		}
		if height := float64(silhouette.Dy()) / 200 * layer.Scale; math.Abs(height-0.6) > 1e-9 {
			t.Errorf("model %v starts at height %g, want 0.6", silhouette, height)
		}
		if center := modelCenter(layer); math.Abs(center[0]-0.5) > 1e-9 || math.Abs(center[1]-0.5) > 1e-9 {
			t.Errorf("model %v starts at %v, want [0.5 0.5]", silhouette, center)
		}

		layer.Center = [2]float64{0.35, 0.7}
		before := modelCenter(layer)
		resized := bounds.resize(layer, aspect, 0.42)
		if height := float64(silhouette.Dy()) / 200 * resized.Scale; math.Abs(height-0.42) > 1e-9 {
			t.Errorf("model %v resized to height %g, want 0.42", silhouette, height)
		}
		if center := modelCenter(
			resized,
		); math.Abs(center[0]-before[0]) > 1e-9 ||
			math.Abs(center[1]-before[1]) > 1e-9 {
			t.Errorf("model %v moved from %v to %v during resize", silhouette, before, center)
		}
	}
}

func TestWallpaperPanoramaProjectionKeepsScreenCoordinates(t *testing.T) {
	target := NewWallpaperTarget([]platform.Monitor{
		{ID: "left", Bounds: image.Rect(-1080, -440, 0, 1480)},
		{ID: "right", Bounds: image.Rect(0, 0, 2560, 1440)},
	}, true)
	layout := target.Bounds()
	if layout != image.Rect(-1080, -440, 2560, 1480) {
		t.Fatalf("panorama bounds = %v", layout)
	}
	for _, screen := range target.Screens {
		crop := screen.Bounds.Sub(layout.Min)
		clip := cropWallpaperProjection(float64(layout.Dx()), float64(layout.Dy()),
			float64(crop.Min.X), float64(crop.Min.Y), float64(crop.Dx()), float64(crop.Dy()))
		globalX, globalY := 1080.0, 700.0
		ndcX, ndcY := 2*globalX/float64(layout.Dx())-1, 1-2*globalY/float64(layout.Dy())
		point := applyWallpaperCrop(identity4(), clip).point(vec3{ndcX, ndcY, 0})
		x := (point[0]+1)*float64(crop.Dx())/2 + float64(crop.Min.X)
		y := (1-point[1])*float64(crop.Dy())/2 + float64(crop.Min.Y)
		if math.Abs(x-globalX) > 1 || math.Abs(y-globalY) > 1 {
			t.Errorf("%s projected to (%f, %f), want (%f, %f)", screen.ID, x, y, globalX, globalY)
		}
	}
}
