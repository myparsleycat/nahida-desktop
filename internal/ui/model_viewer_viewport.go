package ui

import (
	"image"
	"time"

	"github.com/myparsleycat/fairy"
)

const viewerFrameInterval = time.Second / 60

type viewerViewport struct {
	window      *fairy.Window
	frames      *viewerFrameClock
	options     viewerDrawOptions
	shadow      wallpaperShadowFootprint
	targets     viewerTargetLease
	version     uint64
	retain      uint64
	drawn       bool
	invalidated bool
	wallpaper   bool
	composite   bool
}

type viewerFrameClock struct {
	next      time.Time
	timer     *time.Timer
	pending   map[*viewerViewport]*ModelViewer
	shared    bool
	frame     uint64
	frameTime time.Time
}

func (v *ModelViewer) viewport(window *fairy.Window, frames *viewerFrameClock) *viewerViewport {
	if viewport := v.viewports[window]; viewport != nil {
		return viewport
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
	p.invalidated = false
	frames := p.frames
	delete(frames.pending, p)
	if len(frames.pending) == 0 && frames.timer != nil {
		frames.timer.Stop()
		frames.timer = nil
	}
}

func (p *viewerViewport) didDraw(now time.Time) {
	if p.frames.shared {
		if !p.frames.frameTime.IsZero() {
			now = p.frames.frameTime
		}
	} else {
		p.cancelFrame()
	}
	p.drawn = true
	p.invalidated = false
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
	missed := now.Sub(c.next) / viewerFrameInterval
	c.next = c.next.Add((missed + 1) * viewerFrameInterval)
}

func (c *viewerFrameClock) beginFrame() {
	c.frame++
	c.frameTime = time.Time{}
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
			frames.timer = nil
			frames.beginFrame()
			now := time.Now()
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
	return v.prepareDrawFrame(viewport.options, now)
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
