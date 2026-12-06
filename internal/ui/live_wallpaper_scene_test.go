package ui

import (
	"context"
	"image"
	"image/draw"
	"math"
	"testing"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/platform"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

func TestWallpaperCanvasWaitsForAllVisibleLayers(t *testing.T) {
	// The layers are outside the crop, so composing the canvas does not require a native viewport.
	layer := WallpaperLayer{Center: [2]float64{2, 2}, Scale: 1}
	scene := WallpaperScene{
		Size:   image.Pt(100, 100),
		Layers: []WallpaperLayer{layer, layer, {Hidden: true}},
	}
	viewers := []*ModelViewer{
		{wallpaperReady: true},
		{scene: &viewerScene{}},
		nil,
	}
	canvas := wallpaperCanvas{width: 100, height: 100}
	showsCanvas := func() bool {
		shown := false
		canvas.view(nil, scene, viewers, image.Point{}, image.Rectangle{}, func(float32, float32) *fairy.El {
			shown = true
			return fairy.Box()
		})
		return shown
	}
	if showsCanvas() {
		t.Fatal("canvas was shown while one visible layer was still preparing")
	}
	if scene.layersSettled(viewers[:1]) {
		t.Fatal("a missing visible layer was treated as settled")
	}
	viewers[1].wallpaperReady = true
	if !showsCanvas() {
		t.Fatal("canvas was held back after both visible layers were ready")
	}
}

func TestWallpaperCanvasAndPlaybackRecoverFromLayerFailure(t *testing.T) {
	for _, failure := range []struct {
		name string
		fail func(*ModelViewer)
	}{
		{"load", func(v *ModelViewer) { v.loadErr = "missing mod" }},
		{"upload", func(v *ModelViewer) { v.uploadErr = "upload failed" }},
	} {
		t.Run(failure.name, func(t *testing.T) {
			background := image.NewNRGBA(image.Rect(0, 0, 100, 100))
			playback := WallpaperPlayback{
				scene: WallpaperScene{
					Size: image.Pt(100, 100), Background: "image", Image: background,
					Layers: []WallpaperLayer{
						{Center: [2]float64{2, 2}, Scale: 1},
						{Center: [2]float64{0.5, 0.5}, Scale: 1},
					},
				},
				viewers: []*ModelViewer{{wallpaperReady: true, wallpaperPaused: true}, {wallpaperPaused: true}},
			}
			playback.SetPaused(false)
			if !playback.viewers[0].wallpaperPaused {
				t.Fatal("the ready layer resumed while another layer was still preparing")
			}

			failure.fail(playback.viewers[1])
			playback.SetPaused(false)
			canvas := wallpaperCanvas{width: 100, height: 100}
			controlsShown := false
			canvas.view(
				nil,
				playback.scene,
				playback.viewers,
				image.Point{},
				image.Rectangle{},
				func(float32, float32) *fairy.El {
					controlsShown = true
					return fairy.Box()
				},
			)
			if !controlsShown || canvas.image == nil {
				t.Error("the background and controls were hidden after the other layer failed")
			}
			if playback.viewers[0].wallpaperPaused {
				t.Error("the ready layer stayed paused after the other layer failed")
			}
		})
	}
}

func TestWallpaperAssetsWaitForMotionAndOriginalData(t *testing.T) {
	v := &ModelViewer{
		scene:        &viewerScene{},
		motionCancel: func() {},
	}
	if !v.wallpaperAssetsPending() {
		t.Fatal("layer was ready while character motion was still loading")
	}
	v.motionCancel = nil
	v.originalCancel = func() {}
	if !v.wallpaperAssetsPending() {
		t.Fatal("layer was ready while original data was still loading")
	}
	v.originalCancel = nil
	v.scene.original = &viewerOriginal{inflight: map[string]bool{"bang-texture": true}}
	if !v.wallpaperAssetsPending() {
		t.Fatal("layer was ready while a newly visible original texture was still loading")
	}
	clear(v.scene.original.inflight)
	if v.wallpaperAssetsPending() {
		t.Fatal("layer was held back after its motion and original data were ready")
	}
}

func TestWallpaperRecoversDeviceWhileWaitingForGeometry(t *testing.T) {
	v := &ModelViewer{
		wallpaper: &ViewerWallpaper{},
		scene:     &viewerScene{waiting: true, gpu: &viewerGPUSet{generation: 1}},
	}
	var completed int
	v.wallpaperLoaded = func(err error) {
		if err != nil {
			t.Errorf("wallpaper preparation failed: %v", err)
		}
		completed++
	}
	var generation uint64
	var recoveries int
	prepare := func() {
		v.prepareWallpaperWithGPU(func() uint64 { return generation }, func() { recoveries++ })
	}

	prepare()
	generation = 2
	prepare()
	if recoveries != 2 || completed != 0 {
		t.Fatalf("device loss requested %d recoveries and completed %d times, want 2 recoveries and no completion",
			recoveries, completed)
	}
	v.scene.gpu.generation = generation
	prepare()
	if recoveries != 2 || completed != 0 {
		t.Fatal("the recovered device should wait for the missing geometry")
	}

	v.scene.waiting = false
	prepare()
	prepare()
	if recoveries != 2 || completed != 1 {
		t.Fatalf(
			"after recovery and geometry load, recoveries = %d, completions = %d, want 2 and 1",
			recoveries,
			completed,
		)
	}
}

func TestWallpaperToonAssetsDoNotBlockWithoutDevice(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	v := &ModelViewer{
		ctx: ctx,
		wallpaper: &ViewerWallpaper{
			Appearance: &WallpaperAppearance{Toon: true, Textures: [5]string{"missing.png"}},
		},
		scene: &viewerScene{transport: modelviewer.ModelViewerTransport{MaterialProfile: gimiProfile}},
	}

	v.syncToonAssets(viewerToonStyle{}, 0)
	if v.wallpaperAssetsPending() {
		t.Fatal("a texture that had no device to upload to was left pending")
	}
}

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
