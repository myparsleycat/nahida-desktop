package ui

import (
	"context"
	"errors"
	"fmt"
	"image"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

type WallpaperScene struct {
	Version     int                   `json:"version,omitempty"`
	Size        image.Point           `json:"size"`
	Background  string                `json:"background,omitempty"`
	Color       uint32                `json:"color,omitempty"`
	ImageAsset  string                `json:"image,omitempty"`
	Layers      []WallpaperLayer      `json:"layers"`
	Image       image.Image           `json:"-"`
	Camera      *wallpaperCamera      `json:"sceneCamera,omitempty"`
	CameraShots []wallpaperCameraShot `json:"sceneCameraShots,omitempty"`
}

type WallpaperLayer struct {
	Name        string               `json:"name"`
	Asset       string               `json:"asset"`
	Center      [2]float64           `json:"center"`
	Scale       float64              `json:"scale"`
	Hidden      bool                 `json:"hidden,omitempty"`
	View        ViewerWallpaper      `json:"view"`
	ModelBounds wallpaperModelBounds `json:"modelBounds,omitzero"`
	Position    vec3                 `json:"position,omitzero"`
	Rotation    vec3                 `json:"rotation,omitzero"`
}

func (s WallpaperScene) NeedsConversion() bool { return s.Camera == nil }

// wallpaperModelBounds stores left, top, right and bottom relative to the camera frame's center, in units of its height.
type wallpaperModelBounds [4]float64

const (
	maxWallpaperReferenceAspect = 8.0
	minWallpaperLayerScale      = 0.05
	maxWallpaperLayerScale      = 4.0
)

func (b wallpaperModelBounds) valid() bool {
	return b[0] >= -maxWallpaperReferenceAspect/2 && b[2] <= maxWallpaperReferenceAspect/2 &&
		b[1] >= -0.5 && b[3] <= 0.5 && b[0] < b[2] && b[1] < b[3]
}

func (b wallpaperModelBounds) height() float64 { return b[3] - b[1] }

func (b wallpaperModelBounds) center(aspect float64) [2]float64 {
	return [2]float64{(b[0] + b[2]) / (2 * aspect), (b[1] + b[3]) / 2}
}

func (b wallpaperModelBounds) shadowPixels(width, height float32) float32 {
	if !b.valid() {
		return max(width, height)
	}
	reference := wallpaperReferenceSize(float64(width) / float64(height))
	halfWidth := float64(reference.X) / (2 * float64(reference.Y))
	// The alpha readback cannot measure how far a silhouette touching the frame extends beyond it.
	if b[1] <= -0.5 || b[3] >= 0.5 || b[0] <= -halfWidth || b[2] >= halfWidth {
		return float32(math.Inf(1))
	}
	// The stored silhouette describes one pose. Leave room for motion and for the shadow camera's wider frustum.
	return height * float32(max(b[2]-b[0], b.height())*shadowFootprintPadding)
}

func replaceWallpaperLayer(
	old WallpaperLayer, name string, fresh ViewerWallpaper, nextImporter string,
) (WallpaperLayer, int) {
	nextChar := fresh.Character
	if nextChar == nil && old.View.Character != nil &&
		(nextImporter == "" || strings.EqualFold(nextImporter, old.View.Character.Game)) {
		nextChar = old.View.Character
	}
	keepCharacter := old.View.Character != nil && nextChar != nil &&
		strings.EqualFold(old.View.Character.Game, nextChar.Game) &&
		old.View.Character.ID == nextChar.ID

	oldGame := ""
	if old.View.Character != nil {
		oldGame = old.View.Character.Game
	}
	newGame := nextImporter
	if newGame == "" && nextChar != nil {
		newGame = nextChar.Game
	}
	sameGame := keepCharacter || (oldGame != "" && newGame != "" && strings.EqualFold(oldGame, newGame))

	view := ViewerWallpaper{
		Path:        fresh.Path,
		Camera:      old.View.Camera,
		Orientation: old.View.Orientation,
		NormalMaps:  old.View.NormalMaps,
		DoubleSided: old.View.DoubleSided,
		MotionOff:   old.View.MotionOff,
		PropsOff:    old.View.PropsOff,
		EffectsOff:  old.View.EffectsOff,
		Sequence:    old.View.Sequence,
	}
	if !keepCharacter {
		view.Camera = adaptWallpaperCamera(old.View.Camera, fresh.Camera)
	}
	if nextChar != nil {
		copied := *nextChar
		view.Character = &copied
	}
	if keepCharacter {
		view.CharacterAssets = cloneWallpaperCharacterAssets(old.View.CharacterAssets)
		view.AssetDir = old.View.AssetDir
	}

	if old.View.Appearance != nil {
		if sameGame {
			appearance := cloneWallpaperAppearance(old.View.Appearance)
			if !keepCharacter && fresh.Appearance != nil {
				appearance.CharacterShading = maps.Clone(fresh.Appearance.CharacterShading)
			}
			view.Appearance = appearance
			view.ToonSources = old.View.ToonSources
			if !keepCharacter && hasWallpaperTextures(appearance.Textures) {
				view.AssetDir = old.View.AssetDir
			}
		} else if fresh.Appearance != nil {
			appearance := cloneWallpaperAppearance(fresh.Appearance)
			appearance.Original = old.View.Appearance.Original
			appearance.Toon = old.View.Appearance.Toon
			appearance.Tone = old.View.Appearance.Tone
			appearance.Environment = old.View.Appearance.Environment
			appearance.Exposure = old.View.Appearance.Exposure
			view.Appearance = appearance
			view.ToonSources = fresh.ToonSources
		}
	} else if fresh.Appearance != nil {
		view.Appearance = cloneWallpaperAppearance(fresh.Appearance)
		view.ToonSources = fresh.ToonSources
	}

	var resetTracks int
	if keepCharacter {
		view.Motion = cloneWallpaperTrack(old.View.Motion)
		if len(old.View.Shots) > 0 {
			view.Shots = cloneShots(old.View.Shots)
			for i := range view.Shots {
				view.Shots[i].Form = ""
				view.Shots[i].State = nil
				view.Shots[i].Animation = nil
				view.Shots[i].Thumbnail = ""
				view.Shots[i].thumb = nil
			}
		}
	} else {
		mirrorsFirstShot := len(old.View.Shots) > 0 && reflect.DeepEqual(old.View.Motion, old.View.Shots[0].Motion)
		if old.View.Motion != nil && !mirrorsFirstShot {
			resetTracks++
		}
		if len(old.View.Shots) > 0 {
			view.Shots = cloneShots(old.View.Shots)
			for i := range view.Shots {
				if view.Shots[i].Motion != nil {
					resetTracks++
				}
				view.Shots[i].Camera = adaptWallpaperCamera(view.Shots[i].Camera, fresh.Camera)
				view.Shots[i].Form = ""
				view.Shots[i].State = nil
				view.Shots[i].Animation = nil
				view.Shots[i].Motion = nil
				view.Shots[i].Thumbnail = ""
				view.Shots[i].thumb = nil
			}
		}
	}

	replaced := WallpaperLayer{
		Name:     old.Name,
		Center:   old.Center,
		Scale:    old.Scale,
		Position: old.Position,
		Rotation: old.Rotation,
		Hidden:   old.Hidden,
		View:     view,
	}
	if name != "" {
		replaced.Name = name
	}
	return replaced, resetTracks
}

func adaptWallpaperCamera(old, fresh wallpaperCamera) wallpaperCamera {
	if old.Distance <= 0 || old.Radius <= 0 || fresh.Radius <= 0 {
		return old
	}
	scale := fresh.Radius / old.Radius
	return wallpaperCamera{
		Target: [3]float64{
			fresh.Center[0] + (old.Target[0]-old.Center[0])*scale,
			fresh.Center[1] + (old.Target[1]-old.Center[1])*scale,
			fresh.Center[2] + (old.Target[2]-old.Center[2])*scale,
		},
		Distance: old.Distance * scale,
		Yaw:      old.Yaw,
		Pitch:    old.Pitch,
		Radius:   fresh.Radius,
		Center:   fresh.Center,
		FOV:      old.FOV,
	}
}

func cloneWallpaperTrack(track *wallpaperTrack) *wallpaperTrack {
	if track == nil {
		return nil
	}
	copied := *track
	if track.Loop != nil {
		loop := *track.Loop
		copied.Loop = &loop
	}
	return &copied
}

func cloneWallpaperCharacterAssets(assets modelviewer.WallpaperCharacterAssets) modelviewer.WallpaperCharacterAssets {
	if len(assets) == 0 {
		return nil
	}
	copied := slices.Clone(assets)
	for i := range copied {
		copied[i].Textures = slices.Clone(copied[i].Textures)
	}
	return copied
}

func cloneWallpaperAppearance(appearance *WallpaperAppearance) *WallpaperAppearance {
	if appearance == nil {
		return nil
	}
	copied := *appearance
	copied.Style.Shading = maps.Clone(appearance.Style.Shading)
	copied.Style.characterShading = maps.Clone(appearance.Style.characterShading)
	copied.CharacterShading = maps.Clone(appearance.CharacterShading)
	return &copied
}

func hasWallpaperTextures(textures [5]string) bool {
	for _, name := range textures {
		if name != "" {
			return true
		}
	}
	return false
}

type WallpaperPreset struct {
	ID    string         `json:"id"`
	Name  string         `json:"name"`
	Scene WallpaperScene `json:"scene"`
}

type WallpaperCharacterUpdate struct {
	Scene       WallpaperScene
	ResetTracks int
}

var ErrWallpaperPresetExtension = errors.New("unsupported wallpaper scene file extension")

var ErrWallpaperConversionRequired = errors.New("wallpaper scene requires 3D conversion")

type WallpaperTarget struct {
	Panorama bool              `json:"panorama,omitempty"`
	Screens  []WallpaperScreen `json:"screens"`
}

type WallpaperScreen struct {
	ID     string          `json:"id"`
	Bounds image.Rectangle `json:"bounds"`
	device string
}

type WallpaperLibrary interface {
	Presets(context.Context) ([]WallpaperPreset, error)
	OpenPreset(context.Context, string) (WallpaperPreset, error)
	SavePreset(context.Context, WallpaperPreset) (WallpaperPreset, error)
	DeletePreset(context.Context, string) error
	ImportPreset(context.Context, string) (WallpaperPreset, error)
	OpenPresetFile(context.Context, string) (WallpaperPreset, error)
	ExportPreset(context.Context, WallpaperPreset, string) error
	UpdateCharacterAssets(context.Context, WallpaperScene, func(completed int)) (WallpaperCharacterUpdate, error)
	Apply(WallpaperScene, WallpaperTarget, func(error))
	CancelApply()
	ClearTargets(WallpaperTarget, func(error))
	ConflictingScreens(WallpaperTarget) int
}

const maxWallpaperDimension = 16384
const maxWallpaperLayers = 64
const maxWallpaperPosition = 1e7

func (s WallpaperScene) Validate() error {
	if s.Size.X < 1 || s.Size.Y < 1 || s.Size.X > maxWallpaperDimension || s.Size.Y > maxWallpaperDimension {
		return errors.New("invalid wallpaper canvas size")
	}
	switch s.Background {
	case "", "transparent", "color":
	case "image":
		if s.ImageAsset == "" && s.Image == nil {
			return errors.New("missing wallpaper background image")
		}
	default:
		return errors.New("invalid wallpaper background")
	}
	if len(s.Layers) > maxWallpaperLayers {
		return errors.New("too many wallpaper layers")
	}
	if s.Camera != nil && !validWallpaperSceneCamera(*s.Camera) {
		return errors.New("invalid wallpaper scene camera")
	}
	if len(s.CameraShots) > maxWallpaperCameraShots || len(s.CameraShots) > 0 && s.Camera == nil {
		return errors.New("invalid wallpaper scene camera sequence")
	}
	for i, shot := range s.CameraShots {
		if !validWallpaperSceneCamera(shot.Camera) || !(shot.Seconds >= minWallpaperCameraShotSeconds &&
			shot.Seconds <= maxWallpaperCameraShotSeconds) {
			return fmt.Errorf("invalid wallpaper scene camera shot %d", i+1)
		}
	}
	for i, layer := range s.Layers {
		if !(layer.Scale >= minWallpaperLayerScale && layer.Scale <= maxWallpaperLayerScale) ||
			!(math.Abs(layer.Center[0]) <= 4 && math.Abs(layer.Center[1]) <= 4) ||
			!validWallpaperPosition(layer.Position) || !validWallpaperPosition(layer.Rotation) {
			return fmt.Errorf("invalid placement for wallpaper layer %d", i+1)
		}
		if layer.ModelBounds != (wallpaperModelBounds{}) && !layer.ModelBounds.valid() {
			return fmt.Errorf("invalid model bounds for wallpaper layer %d", i+1)
		}
	}
	return nil
}

func validWallpaperPosition(position vec3) bool {
	return math.Abs(position[0]) <= maxWallpaperPosition &&
		math.Abs(position[1]) <= maxWallpaperPosition && math.Abs(position[2]) <= maxWallpaperPosition
}

func (s WallpaperScene) layersSettled(viewers []*ModelViewer) bool {
	for i, layer := range s.Layers {
		if layer.Hidden {
			continue
		}
		if i >= len(viewers) || !viewers[i].wallpaperSettled() {
			return false
		}
	}
	return true
}

func (t WallpaperTarget) Bounds() image.Rectangle {
	var bounds image.Rectangle
	for _, screen := range t.Screens {
		bounds = bounds.Union(screen.Bounds)
	}
	return bounds
}

func (t WallpaperTarget) Overlaps(other WallpaperTarget) bool {
	return slices.ContainsFunc(t.Screens, func(screen WallpaperScreen) bool {
		return slices.ContainsFunc(other.Screens, func(candidate WallpaperScreen) bool {
			return strings.EqualFold(candidate.ID, screen.ID) ||
				strings.EqualFold(candidate.ID, screen.device) || strings.EqualFold(screen.ID, candidate.device)
		})
	})
}

func NewWallpaperTarget(monitors []platform.Monitor, panorama bool) WallpaperTarget {
	target := WallpaperTarget{Panorama: panorama}
	for _, monitor := range monitors {
		target.Screens = append(
			target.Screens,
			WallpaperScreen{ID: monitor.ID, Bounds: monitor.Bounds, device: monitor.Device},
		)
	}
	return target
}

type wallpaperCanvas struct {
	width, height        float32
	image                *fairy.Image
	background           image.Image
	frames               viewerFrameClock
	legacyBudget         wallpaperRenderBudget
	playback             *WallpaperPlayback
	window               *fairy.Window
	plan                 wallpaperOutputPlan
	outputSize           image.Point
	composite            bool
	hidden               bool
	layers               []wallpaperLayerDraw
	prepared             []wallpaperPreparedLayer
	targets              [2]viewerTargetLease
	images               map[*viewerViewport]wallpaperLayerImage
	imageDevice          uint64
	sampleDevice         uint64
	samples              [2]uint32
	version              uint64
	drawErrors           infra.DiagnosticThrottle
	sceneFrames          viewerFrameClock
	sceneDraw            wallpaperSceneDraw
	scenePrepared        []wallpaperSceneFrame
	sceneTarget          viewerTargetLease
	cameraPreviewStarted time.Time
}

func (c *wallpaperCanvas) view(
	cx *fairy.Cx, scene WallpaperScene, viewers []*ModelViewer, outputSize image.Point, crop image.Rectangle,
	overlay func(float32, float32) *fairy.El,
) *fairy.El {
	root := fairy.Box().WFull().HFull().Clip().OnLayout(func(w, h float32) bool {
		changed := c.width != w || c.height != h
		c.width, c.height = w, h
		return changed
	})
	if scene.Size.X == 0 || scene.Size.Y == 0 || c.width <= 0 || c.height <= 0 {
		return root
	}
	width, height := c.width, c.height
	var left, top float32
	if outputSize.X > 0 && outputSize.Y > 0 {
		if crop.Empty() {
			crop = image.Rectangle{Max: outputSize}
		}
		scale := min(c.width/float32(crop.Dx()), c.height/float32(crop.Dy()))
		width, height = float32(outputSize.X)*scale, float32(outputSize.Y)*scale
		left = (c.width-float32(crop.Dx())*scale)/2 - float32(crop.Min.X)*scale
		top = (c.height-float32(crop.Dy())*scale)/2 - float32(crop.Min.Y)*scale
	}
	scale := min(width/float32(scene.Size.X), height/float32(scene.Size.Y))
	w, h := float32(scene.Size.X)*scale, float32(scene.Size.Y)*scale
	left, top = left+(width-w)/2, top+(height-h)/2
	canvas := fairy.Box().Left(left).Top(top).Size(w, h).Clip()
	switch scene.Background {
	case "color":
		root.Fill(fairy.Hex(scene.Color))
	case "image":
		if c.background != scene.Image {
			c.background, c.image = scene.Image, nil
			if scene.Image != nil {
				c.image = fairy.NewImage(scene.Image)
			}
		}
		if c.image != nil {
			canvas.Child(fairy.ImageEl(c.image).Fit(fairy.FitCover).WFull().HFull())
		}
	}
	aspect := float64(scene.Size.X) / float64(scene.Size.Y)
	now := time.Now()
	if !slices.ContainsFunc(viewers, func(viewer *ModelViewer) bool {
		return viewer != nil && viewer.wallpaperReady && viewer.scene != nil
	}) {
		c.releaseTargets()
		c.layers, c.sceneDraw = nil, wallpaperSceneDraw{}
		c.legacyBudget.update(c, false)
		if overlay != nil {
			canvas.Child(overlay(w, h))
		}
		return root.Child(canvas)
	}
	if scene.Camera != nil {
		if len(c.layers) != 0 {
			c.releaseTargets()
			c.layers = nil
			c.legacyBudget.update(c, false)
		}
		x, y := max(0, -left), max(0, -top)
		right, bottom := min(w, c.width-left), min(h, c.height-top)
		if right > x && bottom > y {
			rect := [4]float32{x, y, right - x, bottom - y}
			canvas.Child(c.sceneSurface(cx.Window(), scene, viewers, rect, w, h, now))
		} else {
			c.outputSize = image.Point{}
			if c.sceneTarget.targets != nil {
				c.sceneTarget.release()
			}
		}
		if overlay != nil {
			canvas.Child(overlay(w, h))
		}
		return root.Child(canvas)
	}
	if c.sceneTarget.targets != nil {
		c.sceneTarget.release()
		c.sceneDraw = wallpaperSceneDraw{}
	}
	window := cx.Window()
	frames, budget := &c.frames, &c.legacyBudget
	frames.shared = true
	if c.playback != nil {
		frames, budget = &c.playback.frames, c.playback.budget
	}
	pixelScale := window.Scale()
	var layers []wallpaperLayerDraw
	for i, layer := range scene.Layers {
		if layer.Hidden || i >= len(viewers) || viewers[i] == nil || !viewers[i].wallpaperReady {
			continue
		}
		lw, lh := w*float32(layer.Scale), h*float32(layer.Scale)
		x, y := w*float32(layer.Center[0])-lw/2, h*float32(layer.Center[1])-lh/2
		x0, y0 := max(x, 0, -left), max(y, 0, -top)
		x1, y1 := min(x+lw, w, c.width-left), min(y+lh, h, c.height-top)
		viewer := viewers[i]
		rect := wallpaperPixelRect(left+x0, top+y0, left+x1, top+y1, pixelScale)
		if x1 <= x0 || y1 <= y0 || rect.Empty() {
			viewer.removeViewport(window)
			continue
		}
		projection := cropWallpaperProjection(
			float64(lw), float64(lh), float64(x0-x), float64(y0-y), float64(x1-x0), float64(y1-y0),
		)
		shadow := wallpaperShadowFootprint{
			pixels: layer.ModelBounds.shadowPixels(lw*pixelScale, lh*pixelScale), measured: layer.ModelBounds.valid(),
		}
		viewport := viewer.wallpaperViewport(window, frames, aspect, projection, shadow, now)
		layers = append(layers, wallpaperLayerDraw{
			viewer: viewer, viewport: viewport, rect: rect,
			stencil: viewer.toonActive() && viewer.toonProfile() == efmiProfile,
			bloom:   !layer.View.EffectsOff && viewer.activeMotion().hasEffects(),
		})
	}
	changed := !slices.Equal(layers, c.layers)
	if changed {
		c.layers = layers
		c.version++
		c.releaseMissingImages()
	}
	root.Child(canvas)
	output := wallpaperPixelRect(0, 0, c.width, c.height, pixelScale).Size()
	if changed || c.outputSize != output || c.sampleDevice != fairy.DeviceGeneration() || c.samples[0] == 0 {
		c.outputSize = output
		c.plan = c.planOutput(output)
		budget.update(c, !c.hidden)
	}
	if c.composite {
		for _, layer := range c.layers {
			if !layer.viewport.composite {
				layer.viewport.targets.release()
				layer.viewport.composite = true
			}
		}
		root.Child(
			viewerSurface(
				c.prepareLayers,
				c.render,
			).Key(wallpaperCompositeKey).
				Retain(c.version).
				Left(0).
				Top(0).
				WFull().
				HFull(),
		)
	} else {
		c.releaseTargets()
		for _, layer := range c.layers {
			layer.viewport.composite = false
			rect := layer.rect
			surface := layer.viewer.viewportSurface(cx, viewerDrawOptions{}, frames, now)
			root.Child(fairy.Box(surface).Key(layer.viewer.wallpaperKey+".layer").
				Left(float32(rect.Min.X)/pixelScale).Top(float32(rect.Min.Y)/pixelScale).
				Size(float32(rect.Dx())/pixelScale, float32(rect.Dy())/pixelScale))
		}
	}
	if overlay != nil {
		root.Child(fairy.Box(overlay(w, h)).Left(left).Top(top).Size(w, h).PassThrough())
	}
	return root
}

func cropWallpaperProjection(fullWidth, fullHeight, x, y, width, height float64) [4]float64 {
	return [4]float64{
		fullWidth / width, fullHeight / height,
		(fullWidth - 2*x - width) / width, (2*y + height - fullHeight) / height,
	}
}

func applyWallpaperCrop(projection mat4, crop [4]float64) mat4 {
	clip := mat4{crop[0], 0, 0, crop[2], 0, crop[1], 0, crop[3], 0, 0, 1, 0, 0, 0, 0, 1}
	return clip.mul(projection)
}

type WallpaperPlayback struct {
	scene          WallpaperScene
	viewers        []*ModelViewer
	paused         bool
	frames         viewerFrameClock
	outputs        map[*fairy.Window]*wallpaperCanvas
	budget         *wallpaperRenderBudget
	cameraStarted  time.Time
	cameraPausedAt time.Time
	shadowTimer    *time.Timer
}

func (s *App) NewWallpaperPlayback(scene WallpaperScene, done func(error)) *WallpaperPlayback {
	playback := &WallpaperPlayback{
		scene: scene, viewers: make([]*ModelViewer, len(scene.Layers)), frames: viewerFrameClock{shared: true},
		budget:        &s.wallpaperBudget,
		cameraStarted: time.Now(),
	}
	remaining := 0
	for _, layer := range scene.Layers {
		if !layer.Hidden {
			remaining++
		}
	}
	if remaining == 0 && done != nil {
		fairy.GoQuiet(func() { done(nil) })
	}
	if remaining > 0 && scene.Camera != nil {
		s.settingsLoaded(setting.KeyToolsWallpaperQuality)
	}
	for i, layer := range scene.Layers {
		if layer.Hidden {
			continue
		}
		layer.View.playbackOnly = true
		playback.viewers[i] = s.NewWallpaperViewer(layer.View, func(err error) {
			remaining--
			if remaining == 0 {
				playback.SetPaused(playback.paused)
			}
			if done != nil && (err != nil || remaining == 0) {
				callback := done
				done = nil
				callback(err)
			}
		})
		playback.viewers[i].SetPaused(true)
	}
	return playback
}

func (p *WallpaperPlayback) OutputView(size image.Point, crop image.Rectangle) func(*fairy.Cx) *fairy.El {
	if p.budget == nil {
		p.budget = &wallpaperRenderBudget{}
	}
	canvas := &wallpaperCanvas{playback: p}
	return func(cx *fairy.Cx) *fairy.El {
		if !p.scene.layersSettled(p.viewers) {
			return fairy.Box().WFull().HFull()
		}
		if p.outputs == nil {
			p.outputs = make(map[*fairy.Window]*wallpaperCanvas)
		}
		if canvas.window != cx.Window() {
			canvas.window = cx.Window()
			canvas.hidden = !canvas.window.IsVisible()
			p.outputs[canvas.window] = canvas
			p.updateShadowTimer()
		}
		return canvas.view(cx, p.scene, p.viewers, size, crop, nil)
	}
}

func (p *WallpaperPlayback) WindowVisibilityChanged(window *fairy.Window) {
	visible := window.IsVisible()
	if canvas := p.outputs[window]; canvas != nil && canvas.hidden == visible {
		canvas.hidden = !visible
		if p.scene.NeedsConversion() {
			p.budget.update(canvas, visible)
		}
		if visible {
			window.Update()
		} else {
			canvas.releaseTargets()
		}
	}
	p.updateShadowTimer()
	for _, viewer := range p.viewers {
		if viewer == nil {
			continue
		}
		if viewport := viewer.viewports[window]; viewport != nil && !visible {
			viewport.cancelFrame()
			viewport.targets.release()
		}
		if visible || !p.paused {
			viewer.redrawViewports()
		}
	}
}

func (p *WallpaperPlayback) RemoveWindow(window *fairy.Window) {
	if canvas := p.outputs[window]; canvas != nil {
		canvas.releaseTargets()
		p.budget.update(canvas, false)
		delete(p.outputs, window)
		p.updateShadowTimer()
	}
	for _, viewer := range p.viewers {
		if viewer != nil {
			viewer.removeViewport(window)
			if !p.paused {
				viewer.redrawViewports()
			}
		}
	}
}

func (p *WallpaperPlayback) updateShadowTimer() {
	for _, canvas := range p.outputs {
		if !canvas.hidden {
			if p.shadowTimer != nil {
				p.shadowTimer.Stop()
				p.shadowTimer = nil
			}
			return
		}
	}
	if p.shadowTimer != nil {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(3*time.Second, func() {
		fairy.GoQuiet(func() {
			if p.shadowTimer != timer {
				return
			}
			p.shadowTimer = nil
			for _, viewer := range p.viewers {
				if viewer != nil {
					viewer.renderer.releaseShadow()
				}
			}
		})
	})
	p.shadowTimer = timer
}

func (p *WallpaperPlayback) SetPaused(paused bool) {
	if paused != p.paused {
		now := time.Now()
		if paused {
			p.cameraPausedAt = now
		} else {
			p.cameraStarted = p.cameraStarted.Add(now.Sub(p.cameraPausedAt))
			p.cameraPausedAt = time.Time{}
		}
	}
	p.paused = paused
	if !p.scene.layersSettled(p.viewers) {
		return
	}
	for _, viewer := range p.viewers {
		if viewer != nil && viewer.wallpaperReady {
			viewer.SetPaused(paused)
		}
	}
}

func (p *WallpaperPlayback) Close() {
	if p.shadowTimer != nil {
		p.shadowTimer.Stop()
		p.shadowTimer = nil
	}
	for _, canvas := range p.outputs {
		canvas.releaseTargets()
		p.budget.update(canvas, false)
	}
	clear(p.outputs)
	for _, viewer := range p.viewers {
		if viewer != nil {
			viewer.Close()
		}
	}
}
