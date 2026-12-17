package ui

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"math"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/infra"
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

func TestWallpaperFrameClockKeepsLateOutputInSync(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := &viewerFrameClock{shared: true}
		viewer := &ModelViewer{}
		left := &viewerViewport{frames: clock, window: &fairy.Window{}}
		right := &viewerViewport{frames: clock, window: &fairy.Window{}}
		clock.beginFrame(time.Now())
		clock.pending = map[*viewerViewport]*ModelViewer{left: viewer, right: viewer}
		for _, action := range []string{"paint", "timeout", "remove"} {
			left.invalidated, right.invalidated = true, true
			left.didDraw(clock.timeForFrame(time.Now()))
			frame := clock.frame
			clock.timer = time.NewTimer(viewerFrameInterval)
			due := <-clock.timer.C
			clock.beginFrame(due)
			if clock.frame != frame {
				t.Fatal("the next slot replaced the pose before the second output painted")
			}
			var wait time.Duration
			switch action {
			case "paint":
				right.didDraw(due)
			case "timeout":
				wait = viewerFrameInterval
			case "remove":
				right.cancelFrame()
			}
			retry := <-clock.timer.C
			clock.beginFrame(retry)
			if clock.frame != frame+1 || retry.Sub(due) != wait {
				t.Fatalf("%s: frame %d after %v, want %d after %v", action, clock.frame, retry.Sub(due), frame+1, wait)
			}
		}
	})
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

func TestModelViewerCanceledLoadIgnoresLateResults(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "ModA")
	viewer := &ModelViewer{path: dir, loading: true}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	viewer.openFailed = func(err error) { t.Errorf("the cancelled viewer reported a late error: %v", err) }
	viewer.finishLoad(ctx, nil, errors.New("late failure"))
	viewer.finishLoad(ctx, &viewerScene{}, nil)
	if viewer.opened || viewer.scene != nil || viewer.loadErr != "" {
		t.Fatal("the cancelled viewer installed its late result")
	}

	failed := &ModelViewer{path: dir, loading: true}
	failed.finishLoad(t.Context(), nil, errors.New("broken ini"))
	if failed.loading || failed.loadErr != "broken ini" {
		t.Fatalf("failed viewer state = (loading=%v, err=%q), want (false, %q)",
			failed.loading, failed.loadErr, "broken ini")
	}
}

func TestViewerLoadTrackerIsMonotonicAndCoalesces(t *testing.T) {
	t.Parallel()
	now := time.Unix(0, 0)
	var queue []func()
	var applied []viewerLoadProgress
	var scheduled []func()
	tracker := newViewerLoadTracker(
		func(fn func()) { queue = append(queue, fn) },
		func(p viewerLoadProgress) { applied = append(applied, p) },
	)
	tracker.now = func() time.Time { return now }
	tracker.afterFunc = func(_ time.Duration, fn func()) *time.Timer {
		scheduled = append(scheduled, fn)
		return time.NewTimer(time.Hour)
	}
	t.Cleanup(tracker.stop)

	drain := func() {
		for len(queue) > 0 {
			fn := queue[0]
			queue = queue[1:]
			fn()
		}
	}
	fireTimers := func() {
		for len(scheduled) > 0 {
			fn := scheduled[0]
			scheduled = scheduled[1:]
			fn()
		}
	}

	tracker.report(viewerLoadStageDiscover, 0, 0)
	tracker.report(viewerLoadStageParseINI, 0, 4)
	if len(queue) != 1 {
		t.Fatalf("queued posts while pending = %d, want 1", len(queue))
	}
	drain()
	if len(applied) != 1 || applied[0].stage != viewerLoadStageParseINI || applied[0].total != 4 {
		t.Fatalf("coalesced update = %+v", applied)
	}

	// Out-of-order worker completion and earlier stage regressions must not move backwards.
	now = now.Add(viewerLoadProgressInterval)
	tracker.report(viewerLoadStageParseINI, 3, 4)
	drain()
	prev := applied[len(applied)-1]

	now = now.Add(viewerLoadProgressInterval)
	tracker.report(viewerLoadStageParseINI, 1, 4)
	tracker.report(viewerLoadStageDiscover, 0, 0)
	drain()
	if len(applied) != 2 {
		t.Fatalf("regressive updates should be ignored, got %+v", applied)
	}

	// Burst updates inside the throttle window must flush via the trailing timer even if the last item stalls.
	tracker.report(viewerLoadStagePrepareTextures, 0, 100)
	drain()
	for i := 1; i <= 99; i++ {
		now = now.Add(100 * time.Microsecond)
		tracker.report(viewerLoadStagePrepareTextures, i, 100)
	}
	if len(queue) != 0 {
		t.Fatalf("updates inside throttle window posted early: %d", len(queue))
	}
	if len(scheduled) != 1 {
		t.Fatalf("trailing timers armed = %d, want 1", len(scheduled))
	}
	now = now.Add(viewerLoadProgressInterval)
	fireTimers()
	drain()
	if got := applied[len(applied)-1]; got.stage != viewerLoadStagePrepareTextures || got.done != 99 ||
		got.total != 100 {
		t.Fatalf("trailing timer update = %+v, want prepare-textures 99/100", got)
	}

	// Stage completion flushes immediately even inside the throttle interval.
	now = now.Add(time.Millisecond)
	tracker.report(viewerLoadStagePrepareTextures, 100, 100)
	drain()
	if got := applied[len(applied)-1]; got.done != 100 || got.fraction <= prev.fraction {
		t.Fatalf("completion update = %+v, prev = %+v", got, prev)
	}

	// Upload stays below 100% while loading so renderer and character wait do not stall at 100%.
	tracker.report(viewerLoadStageUpload, 29, 30)
	drain()
	if got := applied[len(applied)-1]; got.fraction >= 0.99 || int(math.Round(got.fraction*100)) >= 100 {
		t.Fatalf("upload 29/30 reached %+v, want < 100%%", got)
	}
	now = now.Add(time.Millisecond)
	tracker.report(viewerLoadStageUpload, 30, 30)
	drain()
	if got := applied[len(applied)-1]; got.stage != viewerLoadStageUpload || got.fraction >= 1 {
		t.Fatalf("final upload update = %+v, want fraction < 1.0", got)
	}

	// stop prevents any armed trailing timer from posting after load completion or close.
	tracker.stop()
	beforeStop := len(applied)
	tracker.report(viewerLoadStageUpload, 30, 30)
	fireTimers()
	drain()
	if len(applied) != beforeStop {
		t.Fatalf("stopped tracker still applied updates: %+v", applied[beforeStop:])
	}
}

func TestBuildViewerSceneCountsPositionVariantsUpfront(t *testing.T) {
	t.Parallel()
	transport := modelviewer.ModelViewerTransport{
		Meshes: []modelviewer.ModelViewerMeshTransport{
			{
				ID:          "body",
				GeometryURL: "mesh:body",
				Conditions:  modelviewer.ModelViewerDNF{{}},
				PositionVariants: []modelviewer.ModelViewerPositionVariant{
					{GeometryURL: "var:body", Conditions: modelviewer.ModelViewerDNF{{}}},
				},
			},
			{
				ID:          "hair",
				GeometryURL: "mesh:hair",
				Conditions:  modelviewer.ModelViewerDNF{{}},
				PositionVariants: []modelviewer.ModelViewerPositionVariant{
					{GeometryURL: "var:hair", Conditions: modelviewer.ModelViewerDNF{{}}},
				},
			},
		},
	}
	_, states := modelviewer.EvaluateViewerState(transport, nil, "")
	meshBytes := testMVG3SingleVertex([3]float32{0, 0, 0})
	variantBytes := make([]byte, 80+24)
	read := func(_ context.Context, url string) ([]byte, error) {
		switch url {
		case "mesh:body", "mesh:hair":
			return meshBytes, nil
		case "var:body", "var:hair":
			return variantBytes, nil
		default:
			return nil, errors.New("unexpected url: " + url)
		}
	}

	var mu sync.Mutex
	var reports [][2]int
	if _, err := buildViewerScene(t.Context(), read, transport, states, func(done, total int) {
		mu.Lock()
		reports = append(reports, [2]int{done, total})
		mu.Unlock()
	}); err != nil {
		t.Fatal(err)
	}
	if len(reports) != 5 {
		t.Fatalf("report count = %d (%v), want 5 (0/4..4/4)", len(reports), reports)
	}
	for _, r := range reports {
		if r[1] != 4 {
			t.Fatalf("total changed mid-load: %v, want constant total 4", reports)
		}
	}
	if reports[len(reports)-1] != [2]int{4, 4} {
		t.Fatalf("final report = %v, want [4 4]", reports[len(reports)-1])
	}
}

func TestWallpaperEditorProgressTracking(t *testing.T) {
	t.Parallel()
	app := &App{deps: Deps{Log: infra.NewLogWithOptions(infra.LogOptions{DisableFile: true})}}
	shell := &Shell{App: app}

	playback := app.NewWallpaperViewer(ViewerWallpaper{Path: "mod"}, nil)
	t.Cleanup(playback.Close)
	if playback.tracksLoadProgress() || playback.loadTracker != nil {
		t.Fatal("desktop wallpaper playback should not track UI load progress")
	}

	tool := &liveWallpaperTool{
		preset: WallpaperPreset{
			Scene: WallpaperScene{
				Size:   image.Pt(1920, 1080),
				Layers: []WallpaperLayer{{Name: "Layer", View: ViewerWallpaper{Path: "mod"}}},
			},
		},
	}
	tool.editLayer(shell, 0, "")
	if tool.editor == nil || !tool.editor.tracksLoadProgress() || tool.editor.loadTracker == nil {
		tool.closeEditor()
		t.Fatal("editing an existing wallpaper layer should track load progress on its initial load")
	}
	tool.closeEditor()

	tool.layerBatch = &wallpaperLayerBatch{paths: []string{"mod"}}
	tool.editLayer(shell, -1, "mod")
	if tool.editor == nil || tool.editor.tracksLoadProgress() || tool.editor.loadTracker != nil {
		tool.closeEditor()
		t.Fatal("batch-adding wallpaper layers should not create a viewer load progress tracker")
	}
	tool.closeEditor()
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
