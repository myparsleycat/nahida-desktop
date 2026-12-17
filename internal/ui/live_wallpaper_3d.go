package ui

import (
	"cmp"
	"image"
	"math"
	"slices"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/d3d"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/setting"
)

func (l WallpaperLayer) placement() mat4 {
	scale := l.Scale
	x, y, z := l.Position[0], l.Position[1], l.Position[2]
	const degree = math.Pi / 180
	transform := mat4{scale, 0, 0, x, 0, scale, 0, y, 0, 0, scale, z, 0, 0, 0, 1}
	return transform.mul(rotationY(l.Rotation[1] * degree)).
		mul(rotationX(l.Rotation[0] * degree)).mul(rotationZ(l.Rotation[2] * degree))
}

func wallpaperTransformedBounds(minimum, maximum vec3, world mat4) (vec3, vec3) {
	lo := vec3{math.Inf(1), math.Inf(1), math.Inf(1)}
	hi := vec3{math.Inf(-1), math.Inf(-1), math.Inf(-1)}
	extendBounds(&lo, &hi, minimum, maximum, world)
	return lo, hi
}

func newWallpaperSceneCamera() *wallpaperCamera {
	camera := cameraSnapshot(frameOrbit(vec3{-0.5, 0, -0.5}, vec3{0.5, 1.8, 0.5}))
	return &camera
}

type wallpaperSceneModel struct {
	viewer    *ModelViewer
	viewport  *viewerViewport
	placement mat4
}

type wallpaperSceneDraw struct {
	quality string
	models  []wallpaperSceneModel
	camera  orbitCamera
	shots   []wallpaperCameraShot
	aspect  float64
	crop    [4]float64
}

func (c *wallpaperCanvas) sceneSurface(
	window *fairy.Window, scene WallpaperScene, viewers []*ModelViewer, rect [4]float32, w, h float32, now time.Time,
) *fairy.El {
	aspect := float64(scene.Size.X) / float64(scene.Size.Y)
	crop := cropWallpaperProjection(
		float64(w), float64(h), float64(rect[0]), float64(rect[1]), float64(rect[2]), float64(rect[3]),
	)
	c.outputSize = wallpaperPixelRect(0, 0, rect[2], rect[3], window.Scale()).Size()
	frames := &c.sceneFrames
	frames.shared = true
	if c.playback != nil {
		frames = &c.playback.frames
	}
	var models []wallpaperSceneModel
	for i, viewer := range viewers {
		if viewer == nil || !viewer.wallpaperReady || scene.Layers[i].Hidden {
			continue
		}
		viewport := viewer.wallpaperViewport(window, frames, aspect, crop, wallpaperShadowFootprint{}, now)
		viewport.composite = true
		models = append(models, wallpaperSceneModel{viewer, viewport, scene.Layers[i].placement()})
	}
	if len(models) == 0 {
		c.sceneDraw = wallpaperSceneDraw{}
		c.sceneTarget.release()
		return nil
	}
	quality := "high"
	if app := models[0].viewer.app; app != nil {
		if app.settingsLoaded(setting.KeyToolsWallpaperQuality) {
			quality = app.stringSetting(setting.KeyToolsWallpaperQuality)
		} else if app.preferences.loading[setting.KeyToolsWallpaperQuality] {
			quality = c.sceneDraw.quality
			if quality == "" {
				return nil
			}
		}
	}
	frames.interval = viewerFrameInterval
	if quality == "powerSaver" {
		frames.interval = time.Second / 30
	}
	camera, _ := scene.Camera.orbit()
	prev := c.sceneDraw
	if prev.quality != quality || prev.camera != camera || prev.aspect != aspect || prev.crop != crop ||
		!slices.Equal(prev.models, models) || !slices.Equal(prev.shots, scene.CameraShots) {
		c.sceneDraw = wallpaperSceneDraw{
			quality: quality, models: models, camera: camera, shots: scene.CameraShots, aspect: aspect, crop: crop,
		}
		c.version++
	}
	return viewerSurface(c.prepareScene, c.renderScene).Key(wallpaperCompositeKey).Retain(c.version).
		Left(rect[0]).Top(rect[1]).Size(rect[2], rect[3]).PassThrough()
}

func (c *wallpaperCanvas) renderScene(f fairy.SurfaceFrame, scene wallpaperPreparedScene) {
	if len(scene.models) == 0 {
		return
	}
	err := c.drawScene(f, &viewerResources, scene)
	c.drawErrors.Report(c.sceneDraw.models[0].viewer.log, err, "Wallpaper", infra.Diagnostic{
		Operation: "draw-3d-scene",
	})
}

type wallpaperPreparedScene struct {
	models                []wallpaperSceneFrame
	samples               uint32
	stencil, cameraMoving bool
}

type wallpaperSceneFrame struct {
	wallpaperSceneModel
	frame viewerPreparedFrame
	depth float64
	err   error
}

func (c *wallpaperCanvas) prepareScene(size image.Point, generation uint64) wallpaperPreparedScene {
	now, scene := time.Now(), c.sceneDraw
	if len(scene.models) == 0 {
		return wallpaperPreparedScene{}
	}
	c.outputSize = size
	shadowLimit, samples := uint32(4096), uint32(4)
	switch scene.quality {
	case "balanced":
		shadowLimit = 2048
	case "powerSaver":
		shadowLimit, samples = 1024, 2
	}
	camera := scene.camera
	start, pausedAt := c.cameraPreviewStarted, time.Time{}
	if c.playback != nil {
		start, pausedAt = c.playback.cameraStarted, c.playback.cameraPausedAt
	}
	cameraMoving := len(scene.shots) > 0 && !start.IsZero() && pausedAt.IsZero()
	if len(scene.shots) > 0 && !start.IsZero() {
		at := pausedAt
		if at.IsZero() {
			at = scene.models[0].viewport.frames.timeForFrame(now)
		}
		camera = wallpaperCameraAt(scene.camera, scene.shots, at.Sub(start).Seconds())
	}
	eye, forward := camera.eye(), camera.forward()
	nearest, farthest := math.Inf(1), camera.distance
	stencil := false
	prepared := c.scenePrepared[:0]
	for _, model := range scene.models {
		frame := model.viewer.startViewportDraw(model.viewport, generation, size, now)
		opts := &frame.options
		opts.camera, opts.aspect, opts.crop = camera, scene.aspect, scene.crop
		opts.world = model.placement.mul(opts.world)
		opts.minimum, opts.maximum = wallpaperTransformedBounds(opts.minimum, opts.maximum, model.placement)
		center := opts.minimum.add(opts.maximum).scale(0.5)
		radius := opts.maximum.sub(center).length()
		depth := center.sub(eye).dot(forward)
		nearest, farthest = min(nearest, depth-radius), max(farthest, depth+radius)
		stencil = stencil || opts.toon != nil && opts.toon.profile == efmiProfile
		prepared = append(prepared, wallpaperSceneFrame{wallpaperSceneModel: model, frame: frame, depth: depth})
	}
	c.scenePrepared = prepared
	slices.SortStableFunc(prepared, func(a, b wallpaperSceneFrame) int { return cmp.Compare(b.depth, a.depth) })
	near := max(nearest*0.5, wallpaperNearClipFloor(camera.distance))
	clip := [2]float64{near, max(farthest*1.1, near*2)}
	for i := range prepared {
		opts := &prepared[i].frame.options
		opts.clipPlanes = clip
		if opts.toon != nil && opts.toon.profile != efmiProfile && opts.toon.style.SelfShadow {
			// Each model has one shadow map shared by all crops of this pose.
			pixels := opts.projectedModelPixels(size)
			if c.playback != nil {
				for _, output := range c.playback.outputs {
					if output == c || output.hidden || output.outputSize == (image.Point{}) {
						continue
					}
					opts.crop = output.sceneDraw.crop
					pixels = max(pixels, opts.projectedModelPixels(output.outputSize))
				}
				opts.crop = scene.crop
			}
			opts.shadowMapSize = min(shadowLimit, adaptiveShadowMapSize(pixels, prepared[i].viewer.renderer.shadowSize))
		}
	}

	return wallpaperPreparedScene{models: prepared, samples: samples, stencil: stencil, cameraMoving: cameraMoving}
}

func (c *wallpaperCanvas) drawScene(
	f fairy.SurfaceFrame,
	resources *viewerDeviceResources,
	scene wallpaperPreparedScene,
) error {
	g := f.GPU()
	prepared := scene.models
	defer clear(prepared)
	resources.mu.Lock()
	defer resources.mu.Unlock()
	if err := resources.selectGeneration(g.Generation); err != nil {
		return err
	}
	if err := resources.acquireRenderTarget(
		g.Device,
		&c.sceneTarget,
		f.Width,
		f.Height,
		scene.samples,
		scene.stencil,
		false,
	); err != nil {
		return err
	}
	targets := c.sceneTarget.targets
	destination, rtv := f.RenderTarget()
	if targets.colorRTV.P != nil {
		rtv = targets.colorRTV
	}
	ctx := g.Context
	ctx.ClearState()
	ctx.ClearRenderTargetView(rtv, [4]float32{})
	ctx.ClearDepthStencilView(targets.dsv, d3d.CLEAR_DEPTH, 1, 0)
	// Blended materials test against the opaque depth of every model.
	for _, pass := range [...]viewerMaterialPass{viewerSolid, viewerBlended} {
		for i := range prepared {
			model := &prepared[i]
			if model.err != nil {
				continue
			}
			opts := model.frame.options
			opts.materialPass = pass
			ctx.ClearState()
			if pass == viewerSolid && opts.toon != nil && opts.toon.profile == efmiProfile {
				// EFMI stencil masks belong to the current character.
				ctx.ClearDepthStencilView(targets.dsv, d3d.CLEAR_STENCIL, 0, 0)
			}
			model.err = model.viewer.renderer.drawModel(f, model.viewer.scene, opts, rtv, targets, &resources.pipeline)
		}
	}
	for _, model := range prepared {
		model.viewer.finishViewportDraw(model.viewport, model.frame.animated || scene.cameraMoving, model.err)
	}
	if targets.color.P != nil {
		ctx.OMSetRenderTargets(nil, d3d.DepthStencilView{})
		ctx.ResolveSubresource(destination, 0, targets.color, 0, d3d.FORMAT_B8G8R8A8_UNORM)
	}
	return nil
}
