package ui

import (
	"image"
	"math"
	"time"

	"github.com/myparsleycat/fairy"
)

const viewerFrameInterval = time.Second / 60

type viewerViewport struct {
	window        *fairy.Window
	frames        *viewerFrameClock
	options       viewerDrawOptions
	shadow        wallpaperShadowFootprint
	shadowMapSize uint32
	targets       viewerTargetLease
	version       uint64
	retain        uint64
	drawn         bool
	invalidated   bool
	wallpaper     bool
	composite     bool
}

type viewerFrameClock struct {
	interval  time.Duration
	next      time.Time
	timer     *time.Timer
	pending   map[*viewerViewport]*ModelViewer
	waiting   map[*viewerViewport]struct{}
	shared    bool
	frame     uint64
	frameTime time.Time
}

func (v *ModelViewer) viewport(window *fairy.Window, frames *viewerFrameClock) *viewerViewport {
	if viewport := v.viewports[window]; viewport != nil {
		if frames == nil || viewport.frames == frames {
			return viewport
		}
		v.removeViewport(window)
		v.wallpaperFrame = wallpaperFrame{}
	}
	if v.viewports == nil {
		v.viewports = make(map[*fairy.Window]*viewerViewport)
	}
	for w, viewport := range v.viewports {
		if w.HWND() == 0 {
			viewport.cancelFrame()
			viewport.targets.release()
			delete(v.viewports, w)
		}
	}
	viewport := &viewerViewport{window: window, frames: frames, wallpaper: frames != nil}
	if frames == nil {
		viewport.frames = &viewerFrameClock{}
	}
	v.viewports[window] = viewport
	return viewport
}

func (v *ModelViewer) removeViewport(window *fairy.Window) {
	if viewport := v.viewports[window]; viewport != nil {
		viewport.cancelFrame()
		viewport.targets.release()
		delete(v.viewports, window)
	}
}

func (p *viewerViewport) cancelFrame() {
	frames := p.frames
	delete(frames.pending, p)
	if len(frames.pending) == 0 && frames.timer != nil {
		frames.timer.Stop()
		frames.timer = nil
		frames.waiting = nil
	}
	p.finishPaint()
}

func (p *viewerViewport) finishPaint() {
	p.invalidated = false
	c := p.frames
	if _, ok := c.waiting[p]; ok {
		delete(c.waiting, p)
		if len(c.waiting) == 0 {
			c.timer.Reset(0)
		}
	}
}

func (p *viewerViewport) didDraw(now time.Time) {
	if p.frames.shared {
		p.finishPaint()
		if !p.frames.frameTime.IsZero() {
			now = p.frames.frameTime
		}
	} else {
		p.cancelFrame()
	}
	p.drawn = true
	p.frames.advance(now)
}

func (c *viewerFrameClock) advance(now time.Time) {
	if now.Before(c.next) {
		return
	}
	if c.next.IsZero() {
		c.next = now
	}
	// Drop missed slots without shifting the cadence or replaying them.
	interval := max(c.interval, viewerFrameInterval)
	missed := now.Sub(c.next) / interval
	c.next = c.next.Add((missed + 1) * interval)
}

func (c *viewerFrameClock) lateOutputs() map[*viewerViewport]struct{} {
	var first *fairy.Window
	multiple, remaining := false, 0
	for p := range c.pending {
		if first == nil {
			first = p.window
		}
		multiple = multiple || first != p.window
		if p.invalidated {
			remaining++
		}
	}
	if !multiple || remaining == 0 || remaining == len(c.pending) {
		return nil
	}
	late := make(map[*viewerViewport]struct{}, remaining)
	for p := range c.pending {
		if p.invalidated {
			late[p] = struct{}{}
		}
	}
	return late
}

func (c *viewerFrameClock) beginFrame(now time.Time) bool {
	if c.shared {
		// Separate WM_PAINT messages can straddle the next slot. Keep the
		// current pose for the other crops, bounded by one extra interval.
		if c.waiting == nil {
			c.waiting = c.lateOutputs()
			if c.waiting != nil {
				c.timer.Reset(max(c.interval, viewerFrameInterval))
				return false
			}
		}
		c.waiting = nil
		// A shared request reserves its slot before any output can paint.
		c.advance(now)
	}
	c.timer = nil
	c.frame++
	c.frameTime = time.Time{}
	return true
}

func (c *viewerFrameClock) timeForFrame(now time.Time) time.Time {
	if c.frameTime.IsZero() {
		c.frameTime = now
	}
	return c.frameTime
}

func (v *ModelViewer) updateViewportOptions(
	viewport *viewerViewport, opts viewerDrawOptions, now time.Time,
) {
	viewport.options = opts
	version := v.version(opts)
	if version == viewport.version {
		return
	}
	viewport.version = version
	if !viewport.drawn || viewport.invalidated {
		return
	}
	if now.Before(viewport.frames.next) {
		v.requestViewportFrame(viewport)
		return
	}
	// Advance the clock during paint so every layer built for this slot can join it.
	viewport.retain++
}

func (v *ModelViewer) requestViewportFrame(viewport *viewerViewport) {
	frames := viewport.frames
	if v.closed || !frames.shared && viewport.invalidated {
		return
	}
	if frames.pending == nil {
		frames.pending = make(map[*viewerViewport]*ModelViewer)
	}
	if frames.shared {
		for window, output := range v.viewports {
			if output.frames == frames && window.HWND() != 0 && window.IsVisible() {
				frames.pending[output] = v
			}
		}
		if len(frames.pending) == 0 {
			return
		}
	} else {
		frames.pending[viewport] = v
	}
	if frames.timer != nil {
		return
	}
	post := fairy.GoQuiet
	if !frames.shared && viewport.window != nil {
		post = viewport.window.PostQuiet
	}
	var timer *time.Timer
	timer = time.AfterFunc(time.Until(frames.next), func() {
		post(func() {
			if frames.timer != timer {
				return
			}
			now := time.Now()
			if !frames.beginFrame(now) {
				return
			}
			for viewport, viewer := range frames.pending {
				if !frames.shared || viewport.window.HWND() != 0 && viewport.window.IsVisible() {
					viewer.invalidateViewport(viewport, now)
				}
			}
			clear(frames.pending)
		})
	})
	frames.timer = timer
}

func (v *ModelViewer) invalidateViewport(viewport *viewerViewport, now time.Time) {
	window := viewport.window
	switch {
	case viewport.frames.shared:
		v.updateWallpaperFrame(viewport, fairy.DeviceGeneration(), now)
	case viewport.wallpaper:
		style := v.prepareWallpaperFrame(now)
		opts := v.drawOptionsWithToon([4]float32{}, style)
		opts.aspect, opts.crop = viewport.options.aspect, viewport.options.crop
		viewport.options = opts
		viewport.version = v.version(opts)
	case v.motion.running || v.sequenceMoving():
		// The viewport and the tools around it use the camera built by the view.
		window.Update()
	}
	viewport.invalidated = true
	if viewport.composite {
		window.InvalidateSurface(wallpaperCompositeKey)
	} else {
		window.InvalidateSurface(v.surfaceKey())
	}
}

func (v *ModelViewer) startViewportDraw(
	viewport *viewerViewport, generation uint64, size image.Point, now time.Time,
) viewerPreparedFrame {
	viewport.didDraw(now)
	v.surfaceSize = [2]int{size.X, size.Y}
	if scene := v.scene; scene != nil && scene.gpu != nil && scene.gpu.generation != generation && v.uploadErr == "" {
		v.reupload()
	}
	v.startTextureUpgrade()
	if viewport.frames.shared {
		return v.wallpaperDrawFrame(viewport, generation, now)
	}
	frame := v.prepareDrawFrame(viewport.options, now)
	opts := &frame.options
	if toon := opts.toon; !viewport.wallpaper && toon != nil && toon.style.SelfShadow && toon.profile != efmiProfile {
		opts.shadowMapSize = adaptiveShadowMapSize(opts.projectedModelPixels(size), viewport.shadowMapSize)
	}
	viewport.shadowMapSize = opts.shadowMapSize
	return frame
}

func adaptiveShadowMapSize(pixels float32, previous uint32) uint32 {
	size := shadowMapSizeForPixels(pixels)
	if size < previous {
		const shadowDowngradeRatio = 0.9
		return shadowMapSizeForPixels(pixels / shadowDowngradeRatio)
	}
	return size
}

func (opts *viewerDrawOptions) projectedModelPixels(size image.Point) float32 {
	aspect := opts.aspect
	if aspect <= 0 {
		aspect = float64(size.X) / float64(max(size.Y, 1))
	}
	view, projection := opts.camera.view(), opts.projection(aspect)
	left, bottom, right, top := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for corner := range 8 {
		point := opts.minimum
		for axis := range 3 {
			if corner&(1<<axis) != 0 {
				point[axis] = opts.maximum[axis]
			}
		}
		point = view.point(point)
		clip := projection.point(point)
		depth := -point[2]
		// A box crossing the near plane cannot yield a reliable projected size from its corners.
		if depth <= 0 || clip[2] < 0 {
			return 0
		}
		x, y := clip[0]/depth, clip[1]/depth
		left, bottom, right, top = min(left, x), min(bottom, y), max(right, x), max(top, y)
	}
	width := (right - left) * float64(size.X) / 2
	height := (top - bottom) * float64(size.Y) / 2
	return float32(max(width, height) * shadowFootprintPadding)
}

func (opts *viewerDrawOptions) projection(aspect float64) mat4 {
	projection := opts.camera.projection(aspect)
	if opts.clipPlanes[0] > 0 {
		projection = perspective(opts.camera.lens(), aspect, opts.clipPlanes[0], opts.clipPlanes[1])
	}
	if opts.crop[0] != 0 {
		projection = applyWallpaperCrop(projection, opts.crop)
	}
	if opts.mirrorX {
		for i := range 4 {
			projection[i] = -projection[i]
		}
	}
	return projection
}

func (v *ModelViewer) redrawViewports() {
	var shared *viewerViewport
	for window, viewport := range v.viewports {
		if window.HWND() == 0 {
			v.removeViewport(window)
			continue
		}
		if viewport.frames.shared {
			shared = viewport
		} else {
			v.requestViewportFrame(viewport)
		}
	}
	if shared != nil {
		v.requestViewportFrame(shared)
	}
}

type viewerPreparedFrame struct {
	options  viewerDrawOptions
	animated bool
}

func viewerSurface[T any](prepare func(image.Point, uint64) T, draw func(fairy.SurfaceFrame, T)) *fairy.El {
	var frame T
	return fairy.Surface(func(f fairy.SurfaceFrame) bool {
		draw(f, frame)
		var zero T
		frame = zero
		return false
	}).OnPrepareSurface(func(width, height int, generation uint64) {
		frame = prepare(image.Pt(width, height), generation)
	})
}

func (v *ModelViewer) prepareDrawFrame(opts viewerDrawOptions, now time.Time) viewerPreparedFrame {
	opts.morph = float32(v.interpolation(trackMod, now))
	interpolating := v.interpolating()
	if err := v.poseMotion(now); err != nil {
		m := v.activeMotion()
		v.poster()(func() {
			if m != nil && v.charMotion == m {
				v.failMotionPlay(err, "evaluate-pose")
			}
		})
	}
	// A blend between clips can pass through poses neither clip's bounds hold.
	if skin := opts.skin; opts.toon != nil && skin.fading() {
		if lo, hi, ok := motionBounds(skin.boxes, skin.bones); ok {
			extendBounds(&opts.minimum, &opts.maximum, lo, hi, opts.world)
		}
	}
	expressing := v.expressOriginal(now)
	overlay := opts.overlay != nil && opts.overlay.animated != nil
	return viewerPreparedFrame{
		options:  opts,
		animated: v.motion.running || v.sequenceMoving() || overlay || interpolating || expressing,
	}
}
