package ui

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/platform"
)

type WallpaperScene struct {
	Version    int              `json:"version,omitempty"`
	Size       image.Point      `json:"size"`
	Background string           `json:"background,omitempty"`
	Color      uint32           `json:"color,omitempty"`
	ImageAsset string           `json:"image,omitempty"`
	Layers     []WallpaperLayer `json:"layers"`
	Image      image.Image      `json:"-"`
}

type WallpaperLayer struct {
	Name        string               `json:"name"`
	Asset       string               `json:"asset"`
	Center      [2]float64           `json:"center"`
	Scale       float64              `json:"scale"`
	Hidden      bool                 `json:"hidden,omitempty"`
	View        ViewerWallpaper      `json:"view"`
	ModelBounds wallpaperModelBounds `json:"modelBounds,omitzero"`
}

// wallpaperModelBounds stores left, top, right and bottom relative to the camera frame's center, in units of its height.
type wallpaperModelBounds [4]float64

const (
	maxWallpaperReferenceAspect = 8.0
	minWallpaperLayerScale      = 0.05
	maxWallpaperLayerScale      = 4.0
	defaultWallpaperModelHeight = 0.6
)

func (b wallpaperModelBounds) valid() bool {
	return b[0] >= -maxWallpaperReferenceAspect/2 && b[2] <= maxWallpaperReferenceAspect/2 &&
		b[1] >= -0.5 && b[3] <= 0.5 && b[0] < b[2] && b[1] < b[3]
}

func (b wallpaperModelBounds) height() float64 { return b[3] - b[1] }

func (b wallpaperModelBounds) center(aspect float64) [2]float64 {
	return [2]float64{(b[0] + b[2]) / (2 * aspect), (b[1] + b[3]) / 2}
}

func (b wallpaperModelBounds) viewportRect(layer WallpaperLayer, w, h float32) (x, y, width, height float32) {
	frameHeight := float64(h) * layer.Scale
	return w*float32(layer.Center[0]) + float32(frameHeight*b[0]),
		h*float32(layer.Center[1]) + float32(frameHeight*b[1]),
		float32(frameHeight * (b[2] - b[0])), float32(frameHeight * b.height())
}

func (b wallpaperModelBounds) resize(layer WallpaperLayer, aspect, height float64) WallpaperLayer {
	scale := min(max(height/b.height(), minWallpaperLayerScale), maxWallpaperLayerScale)
	center := b.center(aspect)
	for axis := range center {
		layer.Center[axis] = max(-4, min(4, layer.Center[axis]+center[axis]*(layer.Scale-scale)))
	}
	layer.Scale = scale
	return layer
}

func newWallpaperLayer(name string, view ViewerWallpaper, bounds wallpaperModelBounds, aspect float64) WallpaperLayer {
	layer := WallpaperLayer{Name: name, View: view, Center: [2]float64{0.5, 0.5}}
	if !bounds.valid() {
		layer.Scale = 0.75
		return layer
	}
	// Keep wider models within the canvas while giving other models the same starting height.
	height := min(defaultWallpaperModelHeight, 0.9*aspect*bounds.height()/(bounds[2]-bounds[0]))
	layer.ModelBounds = bounds
	return bounds.resize(layer, aspect, height)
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
	for i, layer := range s.Layers {
		if !(layer.Scale >= minWallpaperLayerScale && layer.Scale <= maxWallpaperLayerScale) ||
			!(math.Abs(layer.Center[0]) <= 4 && math.Abs(layer.Center[1]) <= 4) {
			return fmt.Errorf("invalid placement for wallpaper layer %d", i+1)
		}
		if layer.ModelBounds != (wallpaperModelBounds{}) && !layer.ModelBounds.valid() {
			return fmt.Errorf("invalid model bounds for wallpaper layer %d", i+1)
		}
	}
	return nil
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
	width, height float32
	image         *fairy.Image
	background    image.Image
	frames        viewerFrameClock
	playback      *WallpaperPlayback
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
	frames := &c.frames
	if c.playback != nil {
		frames = &c.playback.frames
	}
	for i, layer := range scene.Layers {
		if layer.Hidden || i >= len(viewers) || viewers[i] == nil || !viewers[i].wallpaperReady {
			continue
		}
		lw, lh := w*float32(layer.Scale), h*float32(layer.Scale)
		x, y := w*float32(layer.Center[0])-lw/2, h*float32(layer.Center[1])-lh/2
		x0, y0 := max(x, 0, -left), max(y, 0, -top)
		x1, y1 := min(x+lw, w, c.width-left), min(y+lh, h, c.height-top)
		if x1 <= x0 || y1 <= y0 {
			if c.playback != nil {
				viewers[i].removeViewport(cx.Window())
			}
			continue
		}
		projection := cropWallpaperProjection(
			float64(lw), float64(lh), float64(x0-x), float64(y0-y), float64(x1-x0), float64(y1-y0),
		)
		viewer := viewers[i]
		layerPixels := max(lw, lh) * cx.Window().Scale()
		surface := viewer.wallpaperSurface(cx, frames, aspect, projection, layerPixels, now)
		canvas.Child(fairy.Box(surface).Key(viewer.wallpaperKey+".layer").Left(x0).Top(y0).Size(x1-x0, y1-y0))
	}
	if overlay != nil {
		canvas.Child(overlay(w, h))
	}
	return root.Child(canvas)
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
	scene   WallpaperScene
	viewers []*ModelViewer
	paused  bool
	frames  viewerFrameClock
}

func (s *Shell) NewWallpaperPlayback(scene WallpaperScene, done func(error)) *WallpaperPlayback {
	playback := &WallpaperPlayback{
		scene: scene, viewers: make([]*ModelViewer, len(scene.Layers)), frames: viewerFrameClock{shared: true},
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
	for i, layer := range scene.Layers {
		if layer.Hidden {
			continue
		}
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
	canvas := &wallpaperCanvas{playback: p}
	return func(cx *fairy.Cx) *fairy.El {
		if !p.scene.layersSettled(p.viewers) {
			return fairy.Box().WFull().HFull()
		}
		return canvas.view(cx, p.scene, p.viewers, size, crop, nil)
	}
}

func (p *WallpaperPlayback) WindowVisibilityChanged(window *fairy.Window) {
	visible := window.IsVisible()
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
	for _, viewer := range p.viewers {
		if viewer != nil {
			viewer.removeViewport(window)
			if !p.paused {
				viewer.redrawViewports()
			}
		}
	}
}

func (p *WallpaperPlayback) SetPaused(paused bool) {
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
	for _, viewer := range p.viewers {
		if viewer != nil {
			viewer.Close()
		}
	}
}
