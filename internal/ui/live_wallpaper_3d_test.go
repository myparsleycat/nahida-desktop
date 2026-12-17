package ui

import (
	"errors"
	"image"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/d3d"
	"github.com/myparsleycat/fairy/keyboard"

	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

func TestWallpaperSceneSharesDepthAcrossModels(t *testing.T) {
	dev, ctx, _, err := d3d.CreateDeviceWithOptions(d3d.DeviceOptions{MinFeatureLevel: d3d.FEATURE_LEVEL_11_0})
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Release()
	defer ctx.Release()
	defer ctx.ClearState()
	const size = 48
	output, err := dev.CreateTexture2D(&d3d.Texture2DDesc{
		Width: size, Height: size, MipLevels: 1, ArraySize: 1, SampleDesc: d3d.SampleDesc{Count: 1},
		Format: d3d.FORMAT_B8G8R8A8_UNORM, BindFlags: d3d.BIND_RENDER_TARGET,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Release()
	rtv, err := dev.CreateRenderTargetView(output, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rtv.Release()

	const generation = 1
	frame := fairy.SurfaceFrame{
		Device: dev.P, Context: ctx.P, Texture: output.P, Target: rtv.P, Generation: generation,
		Width: size, Height: size,
	}
	resources := viewerDeviceResources{}
	defer resources.release()
	camera := orbitCamera{distance: 4, radius: 2}
	canvas := wallpaperCanvas{sceneDraw: wallpaperSceneDraw{camera: camera, aspect: 1}}
	for _, surface := range []struct {
		left, right float32
		color       [3]float32
	}{
		{left: 0.7, right: -0.7, color: [3]float32{1, 0, 0}},
		{left: -0.7, right: 0.7, color: [3]float32{0, 0, 1}},
	} {
		vertices := []float32{
			-1, -1, surface.left, 0, 0, 1,
			-1, 1, surface.left, 0, 0, 1,
			1, -1, surface.right, 0, 0, 1,
			1, 1, surface.right, 0, 0, 1,
		}
		gpu, err := newViewerMeshGPU(dev, generation, viewerMeshUpload{
			current: vertices, uvs: make([]float32, 4*4), extra: make([]byte, 4*viewerVertexExtraStride),
			indices: []uint32{0, 1, 2, 2, 1, 3},
		})
		if err != nil {
			t.Fatal(err)
		}
		model := &ModelViewer{
			scene: &viewerScene{
				meshes: []*viewerMesh{{state: modelviewer.ViewerMeshState{Visible: true}}},
				gpu:    &viewerGPUSet{generation: generation, meshes: []viewerMeshGPU{gpu}},
			},
			wallpaperPaused: true,
		}
		defer model.scene.gpu.release()
		defer model.renderer.release()
		viewport := &viewerViewport{
			wallpaper: true,
			frames:    &viewerFrameClock{},
			options: viewerDrawOptions{
				world: identity4(), minimum: vec3{-1, -1, -0.7}, maximum: vec3{1, 1, 0.7},
				untextured: &surface.color, doubleSided: true, environment: viewerEnvironmentSoft, exposure: 1,
			},
		}
		canvas.sceneDraw.models = append(canvas.sceneDraw.models, wallpaperSceneModel{
			viewer: model, viewport: viewport, placement: identity4(),
		})
	}
	prepared := canvas.prepareScene(image.Pt(size, size), generation)
	if err := canvas.drawScene(frame, &resources, prepared); err != nil {
		t.Fatal(err)
	}
	pixels, _, err := ctx.ReadPixels(output)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		pixel   image.Point
		channel int
	}{
		{pixel: image.Pt(16, 24), channel: 2},
		{pixel: image.Pt(32, 24), channel: 0},
	} {
		offset := (check.pixel.Y*size + check.pixel.X) * 4
		pixel := pixels[offset : offset+4]
		if pixel[3] != 255 || pixel[check.channel] <= pixel[2-check.channel] {
			t.Errorf("pixel %v = %v, expected the nearer model's color", check.pixel, pixel)
		}
	}

	model := canvas.sceneDraw.models[0]
	model.viewport.options.toon = &viewerToonDraw{profile: zzmiProfile, style: viewerToonStyle{SelfShadow: true}}
	other := &wallpaperCanvas{outputSize: image.Pt(2048, 2048)}
	canvas.playback = &WallpaperPlayback{outputs: map[*fairy.Window]*wallpaperCanvas{nil: other}}
	for _, test := range []struct {
		quality string
		hidden  bool
		want    uint32
	}{{"high", false, 2048}, {"powerSaver", false, 1024}, {"balanced", false, 2048}, {"high", true, 1024}} {
		canvas.sceneDraw.quality = test.quality
		other.hidden = test.hidden
		prepared = canvas.prepareScene(image.Pt(size, size), generation)
		if err := canvas.drawScene(frame, &resources, prepared); err != nil {
			t.Fatal(err)
		}
		if got := model.viewer.renderer.shadowSize; got != test.want {
			t.Fatalf(
				"quality=%s, larger output hidden=%v, shadow size = %d, want %d",
				test.quality,
				test.hidden,
				got,
				test.want,
			)
		}
		if test.quality == "powerSaver" && canvas.sceneTarget.key.samples > 2 {
			t.Fatalf("power saver uses %d samples", canvas.sceneTarget.key.samples)
		}
	}
}

func TestWallpaperConversionRequiresSavingBeforeApply(t *testing.T) {
	p := liveWallpaperTool{}
	legacy := WallpaperPreset{ID: "legacy", Name: "Legacy", Scene: WallpaperScene{
		Size: image.Pt(1280, 720),
		Layers: []WallpaperLayer{
			{Name: "Small", Center: [2]float64{0.25, 0.35}, Scale: 1.5},
			{Name: "Large", Center: [2]float64{0.75, 0.65}, Scale: 0.6},
		},
	}}
	p.open(legacy)
	p.convertScene()
	scene := p.preset.Scene
	if scene.NeedsConversion() || p.canApply() {
		t.Fatal("conversion must make a 3D draft and require saving before applying")
	}
	if scene.Layers[0].Scale != 1 || scene.Layers[1].Scale != 1 ||
		scene.Layers[0].Position[0] >= scene.Layers[1].Position[0] {
		t.Fatalf("conversion did not restore authored scale and approximate placement: %+v", scene.Layers)
	}
	for _, layer := range scene.Layers {
		if layer.Position[1] != 0 || layer.Position[2] != 0 {
			t.Errorf("%s position = %v, want Y and Z to be zero", layer.Name, layer.Position)
		}
	}
	if legacy.Scene.Layers[0].Scale != 1.5 || legacy.Scene.Layers[1].Scale != 0.6 || !p.clean.Scene.NeedsConversion() {
		t.Fatal("conversion changed the saved legacy snapshot")
	}
	p.clean = p.preset
	if !p.canApply() {
		t.Fatal("saved 3D scene cannot be applied")
	}
}

func TestWallpaperAlignmentUsesWorldBounds(t *testing.T) {
	moving := WallpaperLayer{Position: vec3{9, 5, 6}, Rotation: vec3{0, 90, 0}, Scale: 2}
	anchor := WallpaperLayer{Position: vec3{2, 4, 10}, Scale: 1}
	for _, test := range []struct {
		name      string
		alignment wallpaperAlignment
		want      vec3
	}{
		{name: "floor under scaled model", alignment: wallpaperAlignFloor, want: vec3{9, 4, 6}},
		{name: "depth of rotated model", alignment: wallpaperAlignDepth, want: vec3{9, 5, 14}},
		{name: "next to reference model", alignment: wallpaperAlignRight, want: vec3{7, 8, 14}},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := liveWallpaperTool{
				preset: WallpaperPreset{Scene: WallpaperScene{
					Camera: newWallpaperSceneCamera(),
					Layers: []WallpaperLayer{moving, anchor},
				}},
				viewers: []*ModelViewer{
					wallpaperAlignmentViewer(vec3{1, -2, -1}, vec3{3, 4, 2}),
					wallpaperAlignmentViewer(vec3{-2, 0, -2}, vec3{3, 1, 2}),
				},
			}
			p.alignModel(0, 1, test.alignment)
			layers := p.preset.Scene.Layers
			for axis, want := range test.want {
				if got := layers[0].Position[axis]; math.Abs(got-want) > 1e-9 {
					t.Errorf("axis %d position = %g, want %g", axis, got, want)
				}
			}
			if layers[0].Rotation != moving.Rotation || layers[0].Scale != moving.Scale ||
				layers[1].Position != anchor.Position {
				t.Fatal("alignment changed the reference model or the selected model's rotation or scale")
			}
			p.step(true)
			if got := p.preset.Scene.Layers[0].Position; got != moving.Position {
				t.Fatalf("undo position = %v, want %v", got, moving.Position)
			}
		})
	}
}

func wallpaperAlignmentViewer(minimum, maximum vec3) *ModelViewer {
	return &ModelViewer{wallpaperReady: true, scene: &viewerScene{
		world: identity4(),
		meshes: []*viewerMesh{
			{
				info: modelviewer.ModelViewerMeshTransport{
					Bounds: &modelviewer.ModelViewerBounds{Min: minimum, Max: maximum},
				},
				state: modelviewer.ViewerMeshState{Visible: true},
				positions: []float32{
					float32(minimum[0]), float32(minimum[1]), float32(minimum[2]),
					float32(maximum[0]), float32(maximum[1]), float32(maximum[2]),
				},
			},
			{info: modelviewer.ModelViewerMeshTransport{
				Bounds: &modelviewer.ModelViewerBounds{Min: vec3{-50, -50, -50}, Max: vec3{50, 50, 50}},
			}},
		},
	}}
}

func TestWallpaperGroupAlignmentUsesEdgeGapsAndActiveDepth(t *testing.T) {
	camera := cameraSnapshot(orbitCamera{distance: 30, radius: 2})
	layers := []WallpaperLayer{
		{Position: vec3{0, 2, 1}, Scale: 1},
		{Position: vec3{12, 3, -3}, Scale: 1},
		{Position: vec3{3, 4, 6}, Scale: 1},
		{Position: vec3{4, 5, 11}, Scale: 1},
	}
	p := liveWallpaperTool{
		preset: WallpaperPreset{Scene: WallpaperScene{
			Size:   image.Pt(1600, 900),
			Camera: &camera,
			Layers: slices.Clone(layers),
		}},
		viewers: []*ModelViewer{
			wallpaperAlignmentViewer(vec3{-1, 0, -1}, vec3{1, 1, 1}),
			wallpaperAlignmentViewer(vec3{-2, 0, -1}, vec3{2, 1, 1}),
			wallpaperAlignmentViewer(vec3{-0.5, 0, -1}, vec3{0.5, 1, 1}),
			wallpaperAlignmentViewer(vec3{-4, 0, -1}, vec3{4, 1, 1}),
		},
	}
	p.selectModel(1, false)
	p.selectModel(0, true)
	p.selectModel(2, true)
	if err := p.alignModels(wallpaperGroupAlignment{depth: true, spacing: true}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []vec3{{0, 2, 6}, {12, 3, 6}, {5.5, 4, 6}, layers[3].Position} {
		if got := p.preset.Scene.Layers[i].Position; got != want {
			t.Errorf("model %d position = %v, want %v", i, got, want)
		}
	}
	p.step(true)
	for i, layer := range layers {
		if got := p.preset.Scene.Layers[i].Position; got != layer.Position {
			t.Errorf("model %d after one undo = %v, want %v", i, got, layer.Position)
		}
	}
}

func TestWallpaperResetSelectedModelYZ(t *testing.T) {
	layers := []WallpaperLayer{
		{Position: vec3{-2, 3, 4}, Hidden: true},
		{Position: vec3{5, 6, 7}},
		{Position: vec3{8, 0, -9}},
	}
	p := liveWallpaperTool{}
	p.open(WallpaperPreset{Scene: WallpaperScene{Camera: newWallpaperSceneCamera(), Layers: layers}})
	p.selectModel(0, true)

	p.resetSelectedModelYZ()
	for i, want := range []vec3{{-2, 0, 0}, {5, 6, 7}, {8, 0, 0}} {
		if got := p.preset.Scene.Layers[i].Position; got != want {
			t.Errorf("layer %d position = %v, want %v", i, got, want)
		}
	}
	p.resetSelectedModelYZ()
	p.step(true)
	for i, layer := range layers {
		if got := p.preset.Scene.Layers[i].Position; got != layer.Position {
			t.Errorf("layer %d position after one undo = %v, want %v", i, got, layer.Position)
		}
	}
}

func TestWallpaperGroupSpacingExpandsOverlappingRow(t *testing.T) {
	camera := cameraSnapshot(orbitCamera{distance: 10, radius: 2})
	p := liveWallpaperTool{
		preset: WallpaperPreset{Scene: WallpaperScene{
			Size:   image.Pt(1600, 900),
			Camera: &camera,
			Layers: []WallpaperLayer{
				{Scale: 1},
				{Position: vec3{1, 0, 0}, Scale: 1},
				{Position: vec3{2, 0, 0}, Scale: 1},
			},
		}},
		selection: []int{0, 1, 2},
	}
	for range p.selection {
		p.viewers = append(p.viewers, wallpaperAlignmentViewer(vec3{-1, 0, -1}, vec3{1, 1, 1}))
	}
	if err := p.alignModels(wallpaperGroupAlignment{spacing: true}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []float64{-1, 1, 3} {
		if got := p.preset.Scene.Layers[i].Position[0]; got != want {
			t.Errorf("model %d horizontal position = %g, want %g", i, got, want)
		}
	}
}

func TestWallpaperSpacingFitsCurrentViewport(t *testing.T) {
	for _, test := range []struct {
		name       string
		camera     orbitCamera
		size       image.Point
		alignDepth bool
		fits       bool
	}{
		{
			name: "compress and recenter a row", camera: orbitCamera{distance: 7, radius: 2},
			size: image.Pt(1600, 900), fits: true,
		},
		{
			name:   "oblique camera after depth alignment",
			camera: orbitCamera{distance: 12, radius: 2, yaw: 0.35, pitch: 0.12},
			size:   image.Pt(1600, 900), alignDepth: true, fits: true,
		},
		{
			name:   "row wider than a portrait viewport at the same zoom",
			camera: orbitCamera{distance: 7, radius: 2}, size: image.Pt(900, 1600), alignDepth: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			camera := cameraSnapshot(test.camera)
			layers := []WallpaperLayer{
				{Position: vec3{5, 0, 0}, Scale: 1},
				{Position: vec3{8, 0, -0.5}, Scale: 1},
				{Position: vec3{15, 0, 0.5}, Scale: 1},
			}
			p := liveWallpaperTool{
				preset: WallpaperPreset{Scene: WallpaperScene{
					Size: test.size, Camera: &camera, Layers: slices.Clone(layers),
				}},
				selection: []int{0, 1, 2},
				viewers: []*ModelViewer{
					wallpaperAlignmentViewer(vec3{-1, 0, -0.5}, vec3{1, 1, 0.5}),
					wallpaperAlignmentViewer(vec3{-2, 0, -0.5}, vec3{2, 1, 0.5}),
					wallpaperAlignmentViewer(vec3{-0.5, 0, -0.5}, vec3{0.5, 1, 0.5}),
				},
			}
			err := p.alignModels(wallpaperGroupAlignment{depth: test.alignDepth, spacing: true})
			if !test.fits {
				if !errors.Is(err, errWallpaperSpacingDoesNotFit) {
					t.Fatalf("spacing a row wider than the viewport returned %v", err)
				}
				for i, layer := range layers {
					if p.preset.Scene.Layers[i].Position != layer.Position {
						t.Errorf("model %d moved even though the row could not fit", i)
					}
				}
				if len(p.previous) != 0 {
					t.Fatal("a placement that cannot fit created an undo step")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if *p.preset.Scene.Camera != cameraSnapshot(test.camera) {
				t.Fatal("spacing changed the current camera")
			}
			view := test.camera.view()
			slope := math.Tan(test.camera.lens()/2) * (float64(test.size.X) / float64(test.size.Y))
			var left, right [3]float64
			for i := range layers {
				lo, hi, _ := p.alignmentBounds(i)
				left[i], right[i] = lo[0], hi[0]
				if p.preset.Scene.Layers[i].Scale != layers[i].Scale {
					t.Errorf("spacing changed model %d's scale", i)
				}
				for _, x := range [...]float64{lo[0], hi[0]} {
					for _, y := range [...]float64{lo[1], hi[1]} {
						for _, z := range [...]float64{lo[2], hi[2]} {
							clip := view.point(vec3{x, y, z})
							if clip[2] >= 0 || math.Abs(clip[0]/(-clip[2]*slope)) > 1+1e-9 {
								t.Fatalf("model %d extends beyond the horizontal viewport", i)
							}
						}
					}
				}
				if test.alignDepth && p.preset.Scene.Layers[i].Position[2] != 0.5 {
					t.Errorf("model %d did not retain the common depth", i)
				}
			}
			if a, b := left[1]-right[0], left[2]-right[1]; a < -1e-9 || math.Abs(a-b) > 1e-9 {
				t.Errorf("gaps = %g and %g, want equal nonnegative gaps", a, b)
			}
		})
	}
}

func TestWallpaperAxisViewUpdatesSelectedCameraShot(t *testing.T) {
	base := newWallpaperSceneCamera()
	shot := *base
	shot.Target, shot.Distance = vec3{1, 2, 3}, 8
	p := liveWallpaperTool{
		preset: WallpaperPreset{Scene: WallpaperScene{
			Camera:      base,
			CameraShots: []wallpaperCameraShot{{Camera: shot, Seconds: 3}},
		}},
		cameraShot: 0,
	}
	alongX := viewerAxes[0].positive
	p.viewAlongAxis(alongX)
	want := shot
	want.Yaw, want.Pitch = alongX[0], alongX[1]
	if got := p.preset.Scene.CameraShots[0].Camera; got != want || *p.preset.Scene.Camera != *base {
		t.Fatalf("axis view changed the wrong camera parameters: got %+v, want %+v", got, want)
	}
	p.step(true)
	if got := p.preset.Scene.CameraShots[0].Camera; got != shot {
		t.Fatalf("axis view undo = %+v, want %+v", got, shot)
	}
}

func TestWallpaperCameraDragUsesViewerControls(t *testing.T) {
	for _, test := range []struct {
		name    string
		button  int
		mods    keyboard.Mods
		panning bool
		cancel  bool
	}{
		{name: "left drag orbits"},
		{name: "shift left drag pans", mods: keyboard.ModShift, panning: true},
		{name: "right drag pans", button: 1, panning: true},
		{name: "middle drag pans", button: 2, panning: true},
		{name: "cancel restores camera", cancel: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			start := orbitCamera{distance: 4, radius: 1, yaw: 0.3, pitch: 0.2}
			camera := cameraSnapshot(start)
			p := liveWallpaperTool{preset: WallpaperPreset{Scene: WallpaperScene{Camera: &camera}}}
			event := fairy.DragEvent{Phase: fairy.DragStart, Button: test.button, Mods: test.mods, H: 400}
			p.dragSceneCamera(event)
			event.Phase, event.DX, event.DY = fairy.DragMove, 50, 20
			p.dragSceneCamera(event)
			event.Phase, event.Mods, event.Canceled = fairy.DragEnd, 0, test.cancel
			p.dragSceneCamera(event)

			want := start
			switch {
			case test.cancel:
				if len(p.previous) != 0 {
					t.Fatal("canceled camera drag created an undo step")
				}
			case test.panning:
				want.pan(50, 20, 400)
			default:
				want.yaw -= 2 * math.Pi * 50 / 400
				want.pitch += 2 * math.Pi * 20 / 400
			}
			got, _ := p.selectedSceneCamera().orbit()
			if math.Abs(got.yaw-want.yaw) > 1e-12 || math.Abs(got.pitch-want.pitch) > 1e-12 ||
				got.target.sub(want.target).length() > 1e-12 {
				t.Fatalf("scene camera = %+v, want %+v", got, want)
			}

			p.step(true)
			if got := p.selectedSceneCamera(); *got != camera {
				t.Fatalf("scene camera after undo = %+v, want %+v", got, camera)
			}
		})
	}
}

func TestWallpaperShiftWheelUsesViewerZoomStep(t *testing.T) {
	start := orbitCamera{distance: 4, radius: 1}
	camera := cameraSnapshot(start)
	p := liveWallpaperTool{preset: WallpaperPreset{Scene: WallpaperScene{Camera: &camera}}}
	p.zoomSceneCamera(fairy.WheelEvent{DY: 1, Mods: keyboard.ModShift}, time.Now())
	want := start.distance * math.Exp(zoomPerNotch*fineZoomScale)
	if got := p.selectedSceneCamera().Distance; math.Abs(got-want) > 1e-12 {
		t.Errorf("camera distance after fine zoom = %g, want %g", got, want)
	}
}

func TestWallpaperZoomUndoSeparatesBurstsAndModelEdits(t *testing.T) {
	camera := cameraSnapshot(orbitCamera{distance: 4, radius: 1})
	p := liveWallpaperTool{preset: WallpaperPreset{Scene: WallpaperScene{
		Camera: &camera, Layers: []WallpaperLayer{{Scale: 1}},
	}}}
	now := time.Unix(1, 0)
	wheel := fairy.WheelEvent{DY: 1}
	p.zoomSceneCamera(wheel, now)
	p.zoomSceneCamera(wheel, now.Add(100*time.Millisecond))
	firstBurst := *p.selectedSceneCamera()
	p.zoomSceneCamera(wheel, now.Add(time.Second))
	secondBurst := *p.selectedSceneCamera()
	p.remember()
	p.preset.Scene.Layers[0].Position[0] = 2
	p.zoomSceneCamera(wheel, now.Add(1100*time.Millisecond))

	for _, want := range []struct {
		camera wallpaperCamera
		x      float64
	}{
		{camera: secondBurst, x: 2},
		{camera: secondBurst},
		{camera: firstBurst},
		{camera: camera},
	} {
		p.step(true)
		if got, x := *p.selectedSceneCamera(), p.preset.Scene.Layers[0].Position[0]; got != want.camera || x != want.x {
			t.Fatalf(
				"after undo: camera distance = %v, model X = %v; want %v, %v",
				got.Distance,
				x,
				want.camera.Distance,
				want.x,
			)
		}
	}
}
