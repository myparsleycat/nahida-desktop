package ui

import (
	"time"

	"github.com/myparsleycat/fairy"
)

const viewerFrameInterval = time.Second / 60

type viewerViewport struct {
	frames      *viewerFrameClock
	options     viewerDrawOptions
	version     uint64
	retain      uint64
	drawn       bool
	invalidated bool
	wallpaper   bool
}

// A wallpaper canvas shares one clock across its layers so they redraw in the same window frame.
type viewerFrameClock struct {
	next    time.Time
	timer   *time.Timer
	pending map[*viewerViewport]*ModelViewer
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
			delete(v.viewports, w)
		}
	}
	viewport := &viewerViewport{frames: frames, wallpaper: frames != nil}
	if frames == nil {
		viewport.frames = &viewerFrameClock{}
	}
	v.viewports[window] = viewport
	return viewport
}

func (p *viewerViewport) cancelFrame() {
	frames := p.frames
	delete(frames.pending, p)
	if len(frames.pending) == 0 && frames.timer != nil {
		frames.timer.Stop()
		frames.timer = nil
	}
}

func (p *viewerViewport) didDraw(now time.Time) {
	p.cancelFrame()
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

func (v *ModelViewer) updateViewportOptions(
	window *fairy.Window, viewport *viewerViewport, opts viewerDrawOptions, now time.Time,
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
		v.requestViewportFrame(window, viewport)
		return
	}
	// Advance the clock during paint so every layer built for this slot can join it.
	viewport.retain++
}

func (v *ModelViewer) requestViewportFrame(window *fairy.Window, viewport *viewerViewport) {
	if v.closed || viewport.invalidated {
		return
	}
	frames := viewport.frames
	if frames.pending == nil {
		frames.pending = make(map[*viewerViewport]*ModelViewer)
	}
	frames.pending[viewport] = v
	if frames.timer != nil {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(time.Until(frames.next), func() {
		window.PostQuiet(func() {
			if frames.timer != timer {
				return
			}
			frames.timer = nil
			now := time.Now()
			for viewport, viewer := range frames.pending {
				viewer.invalidateViewport(window, viewport, now)
			}
			clear(frames.pending)
		})
	})
	frames.timer = timer
}

func (v *ModelViewer) invalidateViewport(window *fairy.Window, viewport *viewerViewport, now time.Time) {
	if viewport.wallpaper {
		v.prepareWallpaperFrame(now)
		opts := v.drawOptions([4]float32{})
		opts.aspect, opts.crop = viewport.options.aspect, viewport.options.crop
		viewport.options = opts
		viewport.version = v.version(opts)
	} else if v.motion.running || v.sequenceMoving() {
		// The viewport and the tools around it use the camera built by the view.
		window.Update()
	}
	viewport.invalidated = true
	window.InvalidateSurface(v.surfaceKey())
}

func (v *ModelViewer) redrawViewports() {
	for window, viewport := range v.viewports {
		if window.HWND() == 0 {
			viewport.cancelFrame()
			delete(v.viewports, window)
			continue
		}
		v.requestViewportFrame(window, viewport)
	}
}
