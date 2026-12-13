package ui

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/myparsleycat/fairy"

	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

func TestViewerFrameClockSkipsMissedSlots(t *testing.T) {
	t.Parallel()
	start := time.Unix(0, 0)
	clock := viewerFrameClock{}
	clock.advance(start)
	if got := clock.next.Sub(start); got != time.Second/60 {
		t.Fatalf("first frame interval = %v, want %v", got, time.Second/60)
	}

	clock.advance(start.Add(3*viewerFrameInterval + 5*time.Millisecond))
	if got := clock.next.Sub(start); got != 4*viewerFrameInterval {
		t.Errorf("next deadline after a stall = %v, want %v", got, 4*viewerFrameInterval)
	}
	next := clock.next
	clock.advance(next.Add(-2 * viewerFrameInterval))
	if !clock.next.Equal(next) {
		t.Errorf("next deadline after an early paint = %v, want %v", clock.next, next)
	}
}

func TestWallpaperFrameClockAdvancesBeforeOutputsPaint(t *testing.T) {
	t.Parallel()
	start := time.Unix(0, 0)
	clock := viewerFrameClock{shared: true, next: start}
	now := start.Add(3*viewerFrameInterval + time.Millisecond)

	clock.beginFrame(now)
	if want := start.Add(4 * viewerFrameInterval); !clock.next.Equal(want) {
		t.Fatalf("next request before any output paints = %v, want %v", clock.next, want)
	}
}

func TestViewerViewportsShareFrameSlot(t *testing.T) {
	t.Parallel()
	next := time.Now().Add(time.Hour)
	clock := viewerFrameClock{next: next}
	viewer := &ModelViewer{}
	first := &viewerViewport{frames: &clock, drawn: true}
	second := &viewerViewport{frames: &clock, drawn: true}
	newLayer := &viewerViewport{frames: &clock}
	for _, viewport := range []*viewerViewport{first, second, newLayer} {
		t.Cleanup(viewport.cancelFrame)
		viewer.updateViewportOptions(viewport, viewerDrawOptions{}, next)
	}
	if first.retain != 1 || second.retain != 1 || newLayer.retain != 0 || clock.timer != nil {
		t.Fatalf("retain versions = (%d, %d, %d), pending timer = %t, want (1, 1, 0) and no timer",
			first.retain, second.retain, newLayer.retain, clock.timer != nil)
	}
	first.didDraw(next)
	second.didDraw(next)
	if want := next.Add(viewerFrameInterval); !clock.next.Equal(want) {
		t.Errorf("next deadline after both layers draw = %v, want %v", clock.next, want)
	}

	viewer.revision++
	viewer.updateViewportOptions(first, viewerDrawOptions{}, next)
	viewer.updateViewportOptions(second, viewerDrawOptions{}, next)
	timer := clock.timer
	if timer == nil || first.retain != 1 || second.retain != 1 {
		t.Fatal("changes before the next slot must wait for the timer")
	}
	first.didDraw(next)
	if clock.timer != timer {
		t.Fatal("painting one layer early stopped the timer for the other layer")
	}
	second.didDraw(next)
	if clock.timer != nil {
		t.Fatal("painting the last pending layer did not stop the timer")
	}
}

func TestViewerViewportShadowMapFollowsZoomAndSurfaceSize(t *testing.T) {
	t.Parallel()
	viewer := &ModelViewer{scene: &viewerScene{}}
	viewport := &viewerViewport{
		frames: &viewerFrameClock{},
		options: viewerDrawOptions{
			camera:  orbitCamera{radius: 0.5},
			toon:    &viewerToonDraw{style: viewerToonStyle{SelfShadow: true}},
			minimum: vec3{-0.25, -0.5, -0.1},
			maximum: vec3{0.25, 0.5, 0.1},
		},
	}
	for _, test := range []struct {
		name     string
		size     image.Point
		distance float64
		yaw      float64
		want     uint32
	}{
		{"small model in a wide viewport", image.Pt(3840, 1080), 4, 0, 1024},
		{"orbit past the 1024 threshold", image.Pt(3840, 1080), 1.7, 0.08, 2048},
		{"orbit just below the 1024 threshold", image.Pt(3840, 1080), 1.7, 0, 2048},
		{"zoom out beyond the 1024 margin", image.Pt(3840, 1080), 2, 0, 1024},
		{"zoom in", image.Pt(3840, 1080), 1.1, 0, 2048},
		{"larger surface", image.Pt(3840, 2160), 1.1, 0, 4096},
		{"zoom out just below the 2048 threshold", image.Pt(3840, 2160), 1.7, 0, 4096},
		{"orbit back above the 2048 threshold", image.Pt(3840, 2160), 1.7, 0.08, 4096},
		{"zoom out beyond the 2048 margin", image.Pt(3840, 2160), 2, 0, 2048},
		{"bounds cross the camera plane", image.Pt(3840, 1080), 0.1, 0, 4096},
		{"zoom out by two tiers", image.Pt(3840, 1080), 4, 0, 1024},
	} {
		viewport.options.camera.distance = test.distance
		viewport.options.camera.yaw = test.yaw
		frame := viewer.startViewportDraw(viewport, 1, test.size, time.Unix(0, 0))
		if got := frame.options.shadowMapSize; got != test.want {
			t.Errorf("%s: shadow map size = %d, want %d", test.name, got, test.want)
		}
	}
}

func TestViewerPNGCaptureKeepsViewportShadowMap(t *testing.T) {
	viewer := &ModelViewer{
		camera: orbitCamera{distance: 3, radius: 1},
		scene: &viewerScene{
			transport: modelviewer.ModelViewerTransport{MaterialProfile: gimiProfile},
			gpu:       &viewerGPUSet{},
			world:     identity4(),
		},
		surfaceSize: [2]int{320, 180},
	}
	defer viewer.renderer.release()
	if err := fairy.UseDevice(func(g fairy.GPU) error {
		viewer.scene.gpu.generation = g.Generation
		viewer.renderer.generation = g.Generation
		return viewer.renderer.shadowTargets(g.Device, 1024)
	}); err != nil {
		t.Fatal(err)
	}
	shadow := viewer.renderer.shadow

	shot, err := viewer.capture(1)
	if err != nil {
		t.Fatal(err)
	}
	defer shot.Release()
	if _, err := shot.NRGBA(); err != nil {
		t.Fatal(err)
	}
	if viewer.renderer.shadow != shadow {
		t.Fatalf("PNG capture replaced the viewport's 1024 shadow map with size %d", viewer.renderer.shadowSize)
	}
}

func TestViewerMotionVisibility(t *testing.T) {
	props := &viewerOriginal{data: &modelviewer.CharacterOriginal{}, effects: []int{1}}
	defer props.release()
	for i, x := range []float32{-0.5, 0.5} {
		part := modelviewer.CharacterOriginalPart{
			Positions: []float32{x - 0.4, -0.5, 0, x + 0.4, -0.5, 0, x, 0.5, 0},
			Indices:   []uint32{0, 1, 2}, Nodes: make([]int32, 12), Weights: []float32{0: 1, 4: 1, 8: 1, 11: 0},
		}
		if i == 1 {
			part.Effect = &modelviewer.CharacterEffect{}
			part.Effect.Tint = [4]float32{1, 1, 1, 1}
		}
		mesh := originalViewerMesh(part, "")
		mesh.state.TexKey = "white"
		gpu, generation, err := uploadViewerMesh(mesh.upload())
		if err != nil {
			t.Fatal(err)
		}
		props.generation = generation
		props.data.Parts = append(props.data.Parts, part)
		props.parts = append(props.parts, &viewerOriginalPart{index: i, shown: true, mesh: mesh, gpu: gpu})
	}
	white, err := rawViewerImage([]byte{255, 255, 255, 255}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := fairy.UseDevice(func(g fairy.GPU) error {
		texture, err := white.uploadAsset(g, white.assetKey())
		props.textures = map[string]viewerTextureGPU{"white": texture}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	scene := &viewerScene{world: identity4(), gpu: &viewerGPUSet{generation: props.generation}}
	motion := &viewerMotion{
		scene: scene, props: props, bones: [][12]float32{viewerMotionIdentity}, posed: 1,
		motion: &modelviewer.CharacterMotion{FPS: 30, Clips: []modelviewer.CharacterMotionClip{{Name: "Idle"}}},
	}
	defer func() {
		if motion.gpu != nil {
			motion.gpu.release()
		}
	}()
	viewer := ModelViewer{scene: scene, charMotion: motion, doubleSided: true,
		camera: orbitCamera{distance: 3, radius: 1, fov: 2 * math.Atan(1.0/3)}}
	for _, test := range []struct {
		view         string
		prop, effect bool
	}{
		{`{"propsOff":true}`, false, true},
		{`{"effectsOff":true}`, true, false},
		{`{"propsOff":true,"effectsOff":true}`, false, false},
		{`{}`, true, true},
	} {
		var layer ViewerWallpaper
		if err := json.Unmarshal([]byte(test.view), &layer); err != nil {
			t.Fatal(err)
		}
		viewer.wallpaper = &layer
		shot, err := viewer.captureImage(64, 64, viewer.drawOptions([4]float32{}))
		if err != nil {
			t.Fatal(err)
		}
		pixels, err := shot.NRGBA()
		shot.Release()
		if err != nil {
			t.Fatal(err)
		}
		left, right := pixels.NRGBAAt(16, 32), pixels.NRGBAAt(48, 32)
		if (left.A > 127) != test.prop || (right.A > 127) != test.effect {
			t.Errorf("%s: prop pixel %v, effect pixel %v", test.view, left, right)
		}
	}
}

func TestModelViewerOpeningKeepsTheLastSelection(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	a, b := filepath.Join(root, "A"), filepath.Join(root, "B")
	first := &ModelViewer{path: a, loading: true}
	if !first.blocksOpen(a, nil) || first.blocksOpen(b, nil) {
		t.Fatal("a second click on A should reuse its load, while B should replace it")
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	first.openFailed = func(err error) { t.Errorf("the old viewer reported a late error: %v", err) }
	first.finishLoad(ctx, nil, errors.New("late failure"))
	first.finishLoad(ctx, &viewerScene{}, nil)
	if first.opened || first.scene != nil {
		t.Fatal("the cancelled viewer installed its late result")
	}

	second := &ModelViewer{path: b, opened: true}
	if !second.blocksOpen(a, nil) {
		t.Fatal("an open dialog allowed a background request to replace it")
	}
	first.blender = &viewerBlenderSource{link: 1}
	if !first.blocksOpen(b, &viewerBlenderSource{link: 1}) || first.blocksOpen(a, &viewerBlenderSource{link: 2}) ||
		first.blocksOpen(a, nil) {
		t.Fatal("Blender load identity should depend on the connection, independently of mod paths")
	}
}

func TestCaptureMenuOnlyOffersModPreviewForModFolders(t *testing.T) {
	t.Parallel()
	previewLabel := T("page.tools.model_viewer.menu.capture_set_preview")
	pngLabel := T("page.tools.model_viewer.menu.save_png")
	for _, tc := range []struct {
		name    string
		blender *viewerBlenderSource
	}{
		{name: "mod"},
		{name: "Blender", blender: &viewerBlenderSource{link: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := &ModelViewer{scene: &viewerScene{}, blender: tc.blender}
			hasPreview, hasPNG := false, false
			for _, item := range v.captureMenuItems() {
				switch item.Label {
				case previewLabel:
					hasPreview = true
					if item.Disabled || item.OnClick == nil {
						t.Error("the mod preview action should be available")
					}
				case pngLabel:
					hasPNG = !item.Disabled && len(item.Submenu) > 0
				}
			}
			if hasPreview != (tc.blender == nil) {
				t.Error("only mod viewers should offer capture to the mod preview")
			}
			if !hasPNG {
				t.Error("PNG export should be available")
			}
		})
	}
}
