package ui

import (
	"context"
	"errors"
	"image"
	"math"
	"testing"
	"time"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

func TestWallpaperTexturesCoverLoopAndSharedBindings(t *testing.T) {
	always := modelviewer.ModelViewerDNF{{}}
	transport := modelviewer.ModelViewerTransport{
		DefaultState: map[string]any{"coat": 0, "color": 0},
		Textures:     map[string]modelviewer.ModelViewerTextureTransport{},
		FaceTextures: []modelviewer.ModelViewerFaceTexture{{TexKey: new("face")}},
		Meshes: []modelviewer.ModelViewerMeshTransport{
			{
				Component:  "coat",
				Conditions: modelviewer.ModelViewerDNF{{{Var: "coat", Value: "1"}}},
				TextureChoices: []modelviewer.ModelViewerTextureChoice{{
					Source: "saved", TexKey: new("red"), TextureVariants: []modelviewer.ModelViewerTextureVariant{{
						Conditions: modelviewer.ModelViewerDNF{{{Var: "color", Value: "1"}}}, TexKey: "blue",
					}},
				}},
				MatCaps: [modelviewer.MatCapLayers]modelviewer.ModelViewerMatCap{
					{TextureKey: new("metal"), MaskKey: new("mask")},
				},
			},
			{
				Form: "indoor", Conditions: modelviewer.ModelViewerDNF{{{Var: "coat", Value: "1"}}},
				TexKey: new("indoor-coat"),
			},
			{
				TexKey: new("hidden"),
				ZZMISkinTextures: &modelviewer.ModelViewerZZMISkinTextures{
					Overrides: []modelviewer.ModelViewerZZMITextureOverride{{
						Variants: []modelviewer.ModelViewerTextureVariant{{Conditions: always, TexKey: "shared"}},
					}},
				},
			},
		},
	}
	want := []string{"red", "blue", "metal", "mask", "face", "shared", "indoor-coat"}
	for _, key := range append(want, "hidden") {
		transport.Textures[key] = modelviewer.ModelViewerTextureTransport{}
	}
	view := ViewerWallpaper{
		Form:     "outdoor",
		Textures: map[string]string{"coat": "saved"},
		Shots: []WallpaperShot{
			{Form: "outdoor", State: map[string]any{"coat": 1}},
			{Form: "indoor", State: map[string]any{"coat": 0, "color": 1}},
		},
	}
	got, err := view.playbackTextures(t.Context(), transport)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range want {
		if _, ok := got[key]; !ok {
			t.Errorf("missing playback texture %q", key)
		}
	}
	if _, ok := got["hidden"]; ok {
		t.Error("loaded the hidden alternative")
	}
	transport.Animations = []modelviewer.ModelViewerAnimationClip{{ID: "toggle"}}
	got, err = view.playbackTextures(t.Context(), transport)
	if _, ok := got["hidden"]; err != nil || !ok {
		t.Fatalf("animation could not select the hidden alternative: %v", err)
	}
}

func TestWallpaperWaitsForQualityBeforeFirstSurface(t *testing.T) {
	app := &App{preferences: newSettingValues()}
	key := setting.KeyToolsWallpaperQuality
	app.preferences.loading[key] = true
	viewer := &ModelViewer{
		app: app, wallpaper: &ViewerWallpaper{Appearance: &WallpaperAppearance{}},
		wallpaperReady: true, wallpaperFrame: wallpaperFrame{generation: 1},
	}
	scene := WallpaperScene{
		Size:   image.Pt(2560, 1440),
		Camera: newWallpaperSceneCamera(),
		Layers: []WallpaperLayer{{Scale: 1}},
	}
	canvas := wallpaperCanvas{playback: &WallpaperPlayback{frames: viewerFrameClock{shared: true}}}
	window := new(fairy.Window)
	surface := func() *fairy.El {
		return canvas.sceneSurface(
			window,
			scene,
			[]*ModelViewer{viewer},
			[4]float32{0, 0, 2560, 1440},
			2560,
			1440,
			time.Now(),
		)
	}
	if surface() != nil {
		t.Fatal("created a surface before loading the saved quality")
	}
	delete(app.preferences.loading, key)
	app.preferences.values[key] = "powerSaver"
	if surface() == nil || canvas.playback.frames.interval != time.Second/30 {
		t.Fatal("first surface did not use the saved power saver setting")
	}

	delete(app.preferences.values, key)
	app.preferences.loading[key] = true
	if surface() == nil || canvas.playback.frames.interval != time.Second/30 {
		t.Fatal("lost the current quality while reloading settings")
	}
	delete(app.preferences.loading, key)
	app.preferences.loadErr = errors.New("unavailable")
	if surface() == nil || canvas.playback.frames.interval != viewerFrameInterval {
		t.Fatal("failed to render at default quality after a settings error")
	}
}

func TestWallpaperFrameUsesOneCameraForBothCrops(t *testing.T) {
	start := time.Unix(100, 0)
	clock := &viewerFrameClock{shared: true}
	viewer := ModelViewer{
		scene: &viewerScene{},
		sequence: &sequencer{
			shots: []WallpaperShot{{}}, start: start, ease: time.Second,
			from: orbitCamera{distance: 2}, to: orbitCamera{distance: 4},
		},
	}
	first := viewerViewport{frames: clock, options: viewerDrawOptions{crop: [4]float64{2, 1, 1}}}
	second := viewerViewport{frames: clock, options: viewerDrawOptions{crop: [4]float64{2, 1, -1}}}

	now := start.Add(time.Second / 2)
	clock.beginFrame(now)
	viewer.updateWallpaperFrame(&first, 1, now)
	a := viewer.wallpaperDrawFrame(&first, 1, now)
	viewer.updateWallpaperFrame(&second, 1, start.Add(time.Second))
	b := viewer.wallpaperDrawFrame(&second, 1, start.Add(time.Second))
	if a.options.camera.distance != 3 || b.options.camera != a.options.camera {
		t.Fatalf("camera distances for one frame = (%g, %g), want (3, 3)",
			a.options.camera.distance, b.options.camera.distance)
	}
	if a.options.crop != first.options.crop || b.options.crop != second.options.crop {
		t.Fatal("a shared frame lost a window's crop")
	}

	clock.beginFrame(start.Add(time.Second))
	viewer.updateWallpaperFrame(&second, 1, start.Add(time.Second))
	next := viewer.wallpaperDrawFrame(&second, 1, start.Add(time.Second))
	if next.options.camera.distance != 4 {
		t.Errorf("camera distance for next frame = %g, want 4", next.options.camera.distance)
	}
}

func TestShadowMapSizeForPixels(t *testing.T) {
	for _, test := range []struct {
		pixels float32
		want   uint32
	}{{0, 4096}, {1024, 1024}, {1024.5, 2048}, {2048, 2048}, {2048.5, 4096}} {
		if got := shadowMapSizeForPixels(test.pixels); got != test.want {
			t.Errorf("shadow size for %g pixels = %d, want %d", test.pixels, got, test.want)
		}
	}
}

func TestWallpaperShadowMapUsesModelBounds(t *testing.T) {
	for _, test := range []struct {
		name          string
		bounds        wallpaperModelBounds
		width, height float32
		want          uint32
	}{
		{"narrow model in a wide layer", wallpaperModelBounds{-0.2, -0.45, 0.2, 0.45}, 2560, 1440, 2048},
		{"wide model", wallpaperModelBounds{-0.7, -0.2, 0.7, 0.2}, 2560, 1440, 4096},
		{"small model", wallpaperModelBounds{-0.2, -0.2, 0.2, 0.2}, 2560, 1440, 1024},
		{"large output", wallpaperModelBounds{-0.2, -0.45, 0.2, 0.45}, 3840, 2160, 4096},
		{"legacy layer", wallpaperModelBounds{}, 2560, 1440, 4096},
		{"clipped vertically", wallpaperModelBounds{-0.2, -0.5, 0.2, 0.5}, 1600, 900, 4096},
		{"clipped horizontally", wallpaperModelBounds{-0.25, -0.2, 0.1, 0.2}, 540, 1080, 4096},
	} {
		t.Run(test.name, func(t *testing.T) {
			size := shadowMapSizeForPixels(test.bounds.shadowPixels(test.width, test.height))
			if size != test.want {
				t.Errorf("shadow map size = %d, want %d", size, test.want)
			}
		})
	}
}

func TestWallpaperShadowMapFollowsShotZoom(t *testing.T) {
	start := time.Unix(100, 0)
	far := orbitCamera{distance: 4, radius: 0.5}
	near := orbitCamera{distance: 1.5, radius: 0.5}
	viewer := ModelViewer{
		scene:     &viewerScene{},
		camera:    far,
		wallpaper: &ViewerWallpaper{Camera: cameraSnapshot(far)},
		sequence: &sequencer{
			shots: []WallpaperShot{{}}, start: start, ease: time.Second, from: far, to: near,
		},
	}
	output := viewerViewport{
		frames: &viewerFrameClock{shared: true},
		shadow: wallpaperShadowFootprint{pixels: 545, measured: true},
	}
	for _, step := range []struct {
		elapsed time.Duration
		size    uint32
	}{{0, 1024}, {time.Second, 2048}} {
		now := start.Add(step.elapsed)
		output.frames.beginFrame(now)
		viewer.updateWallpaperFrame(&output, 1, now)
		if size := viewer.wallpaperDrawFrame(&output, 1, now).options.shadowMapSize; size != step.size {
			t.Errorf("shadow map at %v = %d, want %d", step.elapsed, size, step.size)
		}
	}
}

func TestWallpaperPaintBeforePreparation(t *testing.T) {
	start := time.Unix(100, 0)
	clock := &viewerFrameClock{shared: true}
	viewer := &ModelViewer{
		scene: &viewerScene{},
		sequence: &sequencer{
			shots: []WallpaperShot{{}}, start: start, ease: time.Second,
			from: orbitCamera{distance: 2}, to: orbitCamera{distance: 4},
		},
	}
	viewport := &viewerViewport{frames: clock}
	clock.beginFrame(start)
	viewer.updateWallpaperFrame(viewport, 1, start)
	now := start.Add(time.Second / 2)
	clock.beginFrame(now)
	if frame := viewer.wallpaperDrawFrame(viewport, 1, now); frame.options.camera.distance != 2 {
		t.Fatal("another layer advancing the clock discarded this layer's prepared frame")
	}
	prepared := viewer.wallpaperFrame
	viewer.revision++
	if fallback := viewer.wallpaperDrawFrame(viewport, 2, now); fallback.options.camera.distance != 2 {
		t.Fatal("the early paint lost the current camera")
	}
	if got := viewer.wallpaperFrame; got.id != prepared.id || got.revision != prepared.revision ||
		got.generation != prepared.generation {
		t.Fatal("an early paint replaced the prepared frame")
	}
	viewer.updateWallpaperFrame(viewport, 2, now)
	if got := viewer.wallpaperDrawFrame(viewport, 2, now).options.camera.distance; got != 3 {
		t.Fatalf("camera after preparing the new frame = %g, want 3", got)
	}
}

func TestWallpaperLegacyOriginalDataChangeInvalidatesFrame(t *testing.T) {
	shell := &Shell{App: &App{}}
	shell.preferences.values = map[string]any{
		setting.KeyModelViewerToneMapping:  viewerToneNeutral,
		setting.KeyModelViewerEnvironment:  viewerEnvironmentStudio,
		setting.KeyModelViewerExposure:     viewerDefaultExposure,
		setting.KeyModelViewerToonShadows:  true,
		setting.KeyModelViewerOriginalData: true,
	}
	viewer := &ModelViewer{app: shell.App, wallpaper: &ViewerWallpaper{}}
	viewer.syncWallpaperRenderSettings()
	revision := viewer.revision

	shell.preferences.values[setting.KeyModelViewerOriginalData] = false
	viewer.syncWallpaperRenderSettings()
	if viewer.revision == revision {
		t.Fatal("changing Original Data did not invalidate the legacy wallpaper frame")
	}
}

func TestWallpaperCancelFrameClearsInvalidation(t *testing.T) {
	viewport := &viewerViewport{frames: &viewerFrameClock{shared: true}, invalidated: true}
	viewport.cancelFrame()
	if viewport.invalidated {
		t.Fatal("a viewport still expects a paint after its frame was canceled")
	}
}

func TestWallpaperMotionUpdateKeepsClipIdentity(t *testing.T) {
	previous := &modelviewer.CharacterMotion{FPS: 30, Clips: []modelviewer.CharacterMotionClip{
		{Name: "Idle", Group: "idle", Frames: 60},
		{Name: "Attack", Group: "combat", Frames: 30},
	}}
	current := &modelviewer.CharacterMotion{FPS: 60, Clips: []modelviewer.CharacterMotionClip{
		{Name: "Walk", Group: "move", Frames: 60},
		{Name: "Idle", Group: "idle", Frames: 120},
	}}
	view := ViewerWallpaper{
		Motion: &wallpaperTrack{Clip: "0", Paused: true, Frame: 15, Speed: 0.5},
		Shots:  []WallpaperShot{{Motion: &wallpaperTrack{Clip: "1"}, Seconds: 5}},
	}
	reset := view.RemapMotionTracks([]WallpaperMotionChange{{Previous: previous, Current: current}})
	if want := (wallpaperTrack{Clip: "1", Frame: 30, Paused: true, Speed: 0.5}); view.Motion == nil ||
		*view.Motion != want {
		t.Fatalf("preview selected the wrong clip or frame after reindexing: %+v", view.Motion)
	}
	if reset != 1 || view.Shots[0].Motion != nil {
		t.Fatalf("removed clip still selected or not reported: %+v, reset %d", view.Shots[0].Motion, reset)
	}
}

func TestWallpaperMotionUpdateResetsMirroredFirstShotOnce(t *testing.T) {
	previous := &modelviewer.CharacterMotion{FPS: 30, Clips: []modelviewer.CharacterMotionClip{{Name: "Removed"}}}
	current := &modelviewer.CharacterMotion{FPS: 30}
	loop := true
	shotLoop := loop
	view := ViewerWallpaper{
		Motion: &wallpaperTrack{Clip: "0", Loop: &loop},
		Shots:  []WallpaperShot{{Motion: &wallpaperTrack{Clip: "0", Loop: &shotLoop}}},
	}
	reset := view.RemapMotionTracks([]WallpaperMotionChange{{Previous: previous, Current: current}})
	if reset != 1 || view.Motion != nil || view.Shots[0].Motion != nil {
		t.Fatalf("removed first-shot motion: preview %+v, shot %+v, reset %d", view.Motion, view.Shots[0].Motion, reset)
	}
}

func TestWallpaperMotionUpdateClampsFramesBeforeComparingForms(t *testing.T) {
	motion := &modelviewer.CharacterMotion{
		FPS:   30,
		Clips: []modelviewer.CharacterMotionClip{{Name: "Idle", Frames: 60}},
	}
	view := ViewerWallpaper{Motion: &wallpaperTrack{Clip: "0", Frame: -1, Paused: true}}
	reset := view.RemapMotionTracks([]WallpaperMotionChange{
		{Previous: motion, Current: motion},
		{Previous: motion, Current: motion},
	})
	if reset != 0 || view.Motion == nil || view.Motion.Frame != 0 {
		t.Fatalf("expected a motion paused at frame zero, got %+v, reset %d", view.Motion, reset)
	}
}

func TestWallpaperMotionVisibilityIsLocalToLayer(t *testing.T) {
	app := &App{preferences: newSettingValues()}
	viewer := &ModelViewer{app: app}
	app.preferences.loading[setting.KeyModelViewerShowProps] = true
	app.preferences.loading[setting.KeyModelViewerShowEffects] = true
	if props, effects, _ := viewer.motionVisibility(); props || effects {
		t.Errorf("visible before preferences loaded: props=%t effects=%t", props, effects)
	}
	app.preferences.loadErr = errors.New("other settings unavailable")
	var batch wallpaperLayerBatch
	if batch.loadVisibility(app) {
		t.Error("an unrelated settings failure allowed adding a layer before visibility loaded")
	}

	clear(app.preferences.loading)
	app.preferences.values[setting.KeyModelViewerShowProps] = false
	app.preferences.values[setting.KeyModelViewerShowEffects] = true
	if !batch.loadVisibility(app) {
		t.Fatal("layer batch still waiting after preferences loaded")
	}
	layer := viewer.wallpaperSnapshot("")
	if !layer.PropsOff || layer.EffectsOff {
		t.Fatalf("new layer did not inherit viewer settings: %+v", layer)
	}

	app.preferences.values[setting.KeyModelViewerShowProps] = true
	if !batch.loadVisibility(app) || batch.showProps || !batch.showEffects {
		t.Fatal("later layers did not keep the visibility from the start of the batch")
	}
	editor := &ModelViewer{app: app, wallpaper: &layer, editAppearance: layer.Appearance}
	editor.setRenderSetting(setting.KeyModelViewerShowEffects, false)
	saved := editor.sequenceWallpaper(WallpaperSequence{Shots: []WallpaperShot{{}}}, "")
	if !saved.PropsOff || !saved.EffectsOff {
		t.Fatalf("sequence lost layer visibility: %+v", saved)
	}
	if props, effects, _ := viewer.motionVisibility(); !props || !effects {
		t.Fatal("editing the layer changed the viewer settings")
	}
}

func TestWallpaperEditorDistinguishesPlaybackEndFromPause(t *testing.T) {
	t.Parallel()
	v := &ModelViewer{scene: &viewerScene{}}
	v.anim.clipID, v.anim.playing = "once", true
	clean := v.wallpaperSnapshot("")
	p := &liveWallpaperTool{editor: v, editorClean: &clean}
	v.anim.frame, v.anim.playing, v.anim.ended = 5, false, true
	if p.editorDirty() {
		t.Fatal("natural playback completion changed the editor")
	}
	v.setTrackPlaying(trackMod, false)
	if !p.editorDirty() {
		t.Fatal("explicit pause did not change the editor")
	}
}

func TestWallpaperSnapshotKeepsArchivedTexturesForMissingCharacter(t *testing.T) {
	view := ViewerWallpaper{
		AssetDir:   t.TempDir(),
		Character:  &mod.CharacterAssignment{Game: "GIMI", ID: "removed-character"},
		Appearance: &WallpaperAppearance{Textures: [5]string{"archived-ramp.asset"}},
	}
	v := ModelViewer{wallpaper: &view}
	v.character = v.resolveCharacter(t.Context(), "").next
	snapshot := v.wallpaperSnapshot("")
	if snapshot.AssetDir != view.AssetDir || snapshot.Appearance.Textures != view.Appearance.Textures {
		t.Fatalf("snapshot lost the archived textures or their directory: %+v", snapshot)
	}
}

func TestWallpaperPlaybackWaitsForAllVisibleLayers(t *testing.T) {
	playback := WallpaperPlayback{
		scene: WallpaperScene{Layers: []WallpaperLayer{{}, {}, {Hidden: true}}},
		viewers: []*ModelViewer{
			{wallpaperReady: true, wallpaperPaused: true},
			{wallpaperPaused: true},
			nil,
		},
	}
	playback.SetPaused(false)
	if !playback.viewers[0].wallpaperPaused {
		t.Fatal("the ready layer resumed while another visible layer was preparing")
	}
	if playback.scene.layersSettled(playback.viewers[:1]) {
		t.Fatal("a missing visible layer was treated as settled")
	}
	playback.viewers[1].wallpaperReady = true
	playback.SetPaused(false)
	if playback.viewers[0].wallpaperPaused || playback.viewers[1].wallpaperPaused {
		t.Fatal("playback did not resume after all visible layers were ready")
	}
}

func TestWallpaperPreviewKeepsBackgroundWhenShowingUnreadyLayer(t *testing.T) {
	background := image.NewNRGBA(image.Rect(0, 0, 100, 100))
	scene := WallpaperScene{
		Size: image.Pt(100, 100), Background: "image", Image: background,
		Layers: []WallpaperLayer{{Scale: 1}},
	}
	canvas := wallpaperCanvas{width: 100, height: 100}
	canvas.view(nil, scene, []*ModelViewer{nil}, image.Point{}, image.Rectangle{}, nil)
	if canvas.image == nil {
		t.Fatal("the editor background disappeared while a newly visible layer loaded")
	}
}

func TestWallpaperPreviewStartsQueuedLayersAfterReadyOrFailed(t *testing.T) {
	p := liveWallpaperTool{preset: WallpaperPreset{Scene: WallpaperScene{Layers: []WallpaperLayer{
		{View: ViewerWallpaper{Path: "first"}},
		{View: ViewerWallpaper{Path: "hidden"}, Hidden: true},
		{View: ViewerWallpaper{Path: "second"}},
		{View: ViewerWallpaper{Path: "third"}},
		{View: ViewerWallpaper{Path: "fourth"}},
	}}}}
	start := func(view ViewerWallpaper) *ModelViewer {
		t.Helper()
		if view.Path == "hidden" {
			t.Fatal("started a hidden layer")
		}
		return &ModelViewer{wallpaper: &view, loading: true}
	}
	if p.syncPreview(start) || p.viewers[0] == nil || p.viewers[2] == nil ||
		p.viewers[3] != nil || p.viewers[4] != nil {
		t.Fatal("expected only the first two visible layers to start")
	}
	first, second := p.viewers[0], p.viewers[2]
	first.loading = false
	if p.syncPreview(start) || p.viewers[3] != nil {
		t.Fatal("a layer waiting for its assets released its slot after mesh upload")
	}
	first.wallpaperReady = true
	if p.syncPreview(start) || p.viewers[3] == nil || p.viewers[4] != nil {
		t.Fatal("a ready layer did not free exactly one slot")
	}
	second.finishLoad(t.Context(), nil, errors.New("missing wallpaper asset"))
	if p.syncPreview(start) || p.viewers[4] == nil || p.viewers[2] != second {
		t.Fatal("a failed layer blocked the queue or was retried")
	}
}

func TestWallpaperPreviewWaitsForReplacedLayersToStop(t *testing.T) {
	old := WallpaperLayer{View: ViewerWallpaper{Path: "old"}}
	reused := WallpaperLayer{View: ViewerWallpaper{Path: "reused"}}
	newLayer := WallpaperLayer{View: ViewerWallpaper{Path: "new"}}
	p := liveWallpaperTool{preset: WallpaperPreset{Scene: WallpaperScene{Layers: []WallpaperLayer{old, reused}}}}
	start := func(view ViewerWallpaper) *ModelViewer {
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		return &ModelViewer{wallpaper: &view, wallpaperPreview: true, loading: true, ctx: ctx, cancel: cancel}
	}
	p.syncPreview(start)
	retired, retained := p.viewers[0], p.viewers[1]
	retired.loading = false
	retired.wallpaperLoaded = func(error) { t.Error("a replaced layer reported a result") }
	post := retired.previewJob(func(f func()) { f() })
	postCleanup := retired.previewJob(func(f func()) { f() })

	p.preset.Scene.Layers = []WallpaperLayer{reused, newLayer}
	if p.syncPreview(start) || p.viewers[0] != retained || p.viewers[1] != nil || retired.ctx.Err() == nil {
		t.Fatal("scene replacement lost its reused viewer or started before the old load stopped")
	}
	post(func() { retired.finishWallpaperLoad(nil) })
	post(func() {})
	if p.syncPreview(start) || p.viewers[1] != nil {
		t.Fatal("a duplicate completion released the queue while another job was running")
	}
	postCleanup(func() {})
	p.syncPreview(start)
	if p.viewers[1] == nil || p.viewers[1].wallpaper.Path != "new" {
		t.Fatal("the replaced layer's completion did not release the queue")
	}

	loading := p.viewers[1]
	p.closePreview()
	retained.finishLoad(retained.ctx, nil, retained.ctx.Err())
	p.syncPreview(start)
	if p.viewers[0] != nil || p.viewers[1] != nil {
		t.Fatal("reopening the preview started layers while the previous load was still running")
	}
	loading.finishLoad(loading.ctx, nil, loading.ctx.Err())
	if p.viewers[0] != nil || p.viewers[1] != nil {
		t.Fatal("a completion attached a viewer outside the active preview build")
	}
	p.syncPreview(start)
	if p.viewers[0] == nil || p.viewers[0] == retained || p.viewers[1] == nil || p.viewers[1] == loading {
		t.Fatal("reopening the preview did not start fresh viewers after the previous loads stopped")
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

func TestReplaceWallpaperLayer(t *testing.T) {
	loop := false
	archivedDir := t.TempDir()
	baseCamera := wallpaperCamera{
		Target:   [3]float64{0.1, 0.8, 0},
		Distance: 2.0,
		Yaw:      0.4,
		Pitch:    -0.1,
		Radius:   0.5,
		Center:   [3]float64{0, 0.5, 0},
		FOV:      0.6,
	}
	shotCamera := wallpaperCamera{
		Target:   [3]float64{0, 0.6, 0},
		Distance: 1.5,
		Yaw:      1.2,
		Pitch:    0.2,
		Radius:   0.5,
		Center:   [3]float64{0, 0.5, 0},
		FOV:      0.7,
	}
	baseLayer := WallpaperLayer{
		Name:        "Old Outfit",
		Asset:       "deadbeef.scene",
		Center:      [2]float64{0.35, 0.6},
		Scale:       0.85,
		Hidden:      true,
		ModelBounds: wallpaperModelBounds{-0.2, -0.3, 0.2, 0.3},
		View: ViewerWallpaper{
			Scene:       &modelviewer.WallpaperScene{},
			Camera:      baseCamera,
			Orientation: [3]float64{0.1, 0.2, 0.3},
			Form:        "ousia",
			State:       map[string]any{"dress": 2},
			NormalMaps:  true,
			DoubleSided: false,
			PropsOff:    true,
			EffectsOff:  true,
			Character:   &mod.CharacterAssignment{Game: "GIMI", ID: "raiden"},
			Textures:    map[string]string{"body": "alt"},
			Animation:   &wallpaperTrack{Clip: "mod-clip", Frame: 4},
			Motion:      &wallpaperTrack{Clip: "3", Frame: 18, Paused: true, Speed: 0.75, Loop: &loop},
			Sequence:    "Loop",
			Shots: []WallpaperShot{
				{
					Camera:     baseCamera,
					Form:       "ousia",
					State:      map[string]any{"dress": 1},
					Animation:  &wallpaperTrack{Clip: "mod-clip"},
					Motion:     &wallpaperTrack{Clip: "3", Frame: 18, Paused: true, Speed: 0.75, Loop: &loop},
					Loops:      2,
					Seconds:    4,
					Transition: 0.5,
					Thumbnail:  "base64",
				},
				{
					Camera:     shotCamera,
					Motion:     &wallpaperTrack{Clip: "5", Speed: 1.2},
					Seconds:    6,
					Transition: 0.8,
				},
			},
			Appearance: &WallpaperAppearance{
				Original:         true,
				Toon:             true,
				Style:            viewerToonStyle{Ramp: "custom-ramp"},
				CharacterShading: toonShading{"shadowRampWidth": {0.2}},
				Textures:         [5]string{"archived-ramp.asset"},
				Tone:             "neutral",
				Environment:      "studio",
				Exposure:         1.25,
			},
			CharacterAssets: modelviewer.WallpaperCharacterAssets{
				{ID: "raiden", Original: "orig.asset", Motion: "motion.asset", Textures: []string{"tex.asset"}},
			},
			AssetDir: archivedDir,
		},
	}

	t.Run("same character keeps placement, camera, motion, shots, and frozen character assets", func(t *testing.T) {
		fresh := ViewerWallpaper{
			Path:      `C:\Mods\Raiden\NewOutfit`,
			Character: &mod.CharacterAssignment{Game: "GIMI", ID: "raiden"},
			Camera:    wallpaperCamera{Center: [3]float64{0, 0.9, 0}, Radius: 0.9, Distance: 3.0},
		}
		got, reset := replaceWallpaperLayer(baseLayer, "New Outfit", fresh, "GIMI")
		if reset != 0 {
			t.Fatalf("reset tracks = %d, want 0", reset)
		}
		if got.Name != "New Outfit" || got.Asset != "" || got.ModelBounds != (wallpaperModelBounds{}) {
			t.Fatalf("mod identity was not reset: %+v", got)
		}
		if got.Center != baseLayer.Center || got.Scale != baseLayer.Scale || got.Hidden != baseLayer.Hidden {
			t.Fatalf("placement changed: got %+v, want %+v", got, baseLayer)
		}
		if got.View.Path != fresh.Path || got.View.Scene != nil || got.View.Form != "" ||
			got.View.State != nil || got.View.Textures != nil || got.View.Animation != nil {
			t.Fatalf("mod-specific view fields were not cleared: %+v", got.View)
		}
		if got.View.Camera != baseCamera || got.View.Orientation != baseLayer.View.Orientation {
			t.Fatalf("camera or orientation changed: %+v", got.View)
		}
		if !got.View.PropsOff || !got.View.EffectsOff {
			t.Fatal("replacing the mod reset prop or effect visibility")
		}
		if got.View.Motion == nil || got.View.Motion.Clip != "3" || got.View.Motion.Frame != 18 ||
			!got.View.Motion.Paused || got.View.Motion.Loop == nil || *got.View.Motion.Loop {
			t.Fatalf("motion track was not preserved: %+v", got.View.Motion)
		}
		if len(got.View.Shots) != 2 || got.View.Shots[0].Motion == nil || got.View.Shots[0].Motion.Clip != "3" ||
			got.View.Shots[0].State != nil || got.View.Shots[0].Form != "" || got.View.Shots[0].Animation != nil ||
			got.View.Shots[0].Thumbnail != "" || got.View.Shots[1].Motion == nil || got.View.Shots[1].Motion.Clip != "5" {
			t.Fatalf("shots were not preserved cleanly: %+v", got.View.Shots)
		}
		if got.View.AssetDir != archivedDir || len(got.View.CharacterAssets) != 1 ||
			got.View.CharacterAssets[0].Motion != "motion.asset" {
			t.Fatalf("character assets were not preserved: %+v", got.View)
		}
	})

	t.Run("unassigned folder from same game inherits character and motion", func(t *testing.T) {
		fresh := ViewerWallpaper{Path: `C:\Downloads\UnpackedSkin`}
		got, reset := replaceWallpaperLayer(baseLayer, "UnpackedSkin", fresh, "GIMI")
		if reset != 0 || got.View.Character == nil || *got.View.Character != *baseLayer.View.Character ||
			got.View.Motion == nil || got.View.Motion.Clip != "3" {
			t.Fatalf("compatible unassigned folder lost character or motion: %+v (reset=%d)", got.View, reset)
		}
	})

	t.Run(
		"different character in same game adapts camera, resets motion once for mirrored shot, and keeps archived toon textures",
		func(t *testing.T) {
			fresh := ViewerWallpaper{
				Path:      `C:\Mods\Neuvillette\Suit`,
				Character: &mod.CharacterAssignment{Game: "GIMI", ID: "neuvillette"},
				Camera:    wallpaperCamera{Center: [3]float64{0, 1.0, 0}, Radius: 1.0, Distance: 3.0},
				Appearance: &WallpaperAppearance{
					CharacterShading: toonShading{"shadowRampWidth": {0.5}},
				},
			}
			got, reset := replaceWallpaperLayer(baseLayer, "Suit", fresh, "GIMI")
			if reset != 2 {
				t.Fatalf("reset tracks = %d, want 2 (mirrored first shot counted once)", reset)
			}
			if got.View.Character == nil || got.View.Character.ID != "neuvillette" ||
				len(got.View.CharacterAssets) != 0 {
				t.Fatalf("character was not switched cleanly: %+v", got.View)
			}
			if got.View.Motion != nil || got.View.Shots[0].Motion != nil || got.View.Shots[1].Motion != nil {
				t.Fatalf("motion tracks were not reset: %+v", got.View)
			}
			if got.View.AssetDir != archivedDir || got.View.Appearance == nil ||
				got.View.Appearance.Textures[0] != "archived-ramp.asset" ||
				got.View.Appearance.CharacterShading["shadowRampWidth"][0] != 0.5 {
				t.Fatalf("same-game appearance was not preserved properly: %+v", got.View.Appearance)
			}
			if updates := got.View.CharacterAssetUpdates(); len(updates) != 0 {
				t.Fatalf("unfrozen replacement reported character asset updates: %+v", updates)
			}
			wantTarget := [3]float64{0.2, 1.6, 0}
			for axis := range 3 {
				if math.Abs(got.View.Camera.Target[axis]-wantTarget[axis]) > 1e-9 {
					t.Fatalf("adapted camera target = %v, want %v", got.View.Camera.Target, wantTarget)
				}
			}
			if math.Abs(got.View.Camera.Distance-4.0) > 1e-9 || got.View.Camera.Yaw != baseCamera.Yaw ||
				got.View.Camera.Pitch != baseCamera.Pitch || got.View.Camera.FOV != baseCamera.FOV {
				t.Fatalf("adapted camera = %+v", got.View.Camera)
			}
		},
	)

	t.Run("different game drops incompatible toon textures and keeps rendering preferences", func(t *testing.T) {
		fresh := ViewerWallpaper{
			Path:      `C:\Mods\WWMI\Jinhsi`,
			Character: &mod.CharacterAssignment{Game: "WWMI", ID: "jinhsi"},
			Camera:    wallpaperCamera{Center: [3]float64{0, 0.8, 0}, Radius: 0.8, Distance: 2.4},
			Appearance: &WallpaperAppearance{
				Style: viewerToonStyle{Ramp: "wwmi-default"},
			},
		}
		got, reset := replaceWallpaperLayer(baseLayer, "Jinhsi", fresh, "WWMI")
		if reset != 2 {
			t.Fatalf("reset tracks = %d, want 2", reset)
		}
		if got.View.AssetDir != "" || got.View.Appearance == nil || got.View.Appearance.Textures != ([5]string{}) {
			t.Fatalf("cross-game replacement kept old game's archived textures: %+v", got.View)
		}
		if got.View.Appearance.Style.Ramp != "wwmi-default" || !got.View.Appearance.Original ||
			!got.View.Appearance.Toon || got.View.Appearance.Exposure != 1.25 {
			t.Fatalf("cross-game appearance preferences were lost: %+v", got.View.Appearance)
		}
	})
}
