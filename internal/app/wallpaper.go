package app

import (
	"context"
	"fmt"
	"image"
	"path/filepath"
	"time"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
	"nahida.live/desktop/internal/ui"
)

const (
	wallpaperWatchInterval = 500 * time.Millisecond
	// wallpaperRetryDelay spaces attempts to attach again while Explorer restarts, which give up after
	// wallpaperRetryLimit.
	wallpaperRetryDelay = 2 * time.Second
	wallpaperRetryLimit = 30
)

// wallpaperHost shows a model viewer behind the desktop icons and keeps it there. Its methods run on the UI
// thread.
type wallpaperHost struct {
	shell *ui.Shell
	font  string
	log   *infra.Log
	rt    *runtime

	spec    *ui.ViewerWallpaper
	saved   bool
	request *wallpaperRequest
	wallpaperWindow
	// held is the user's pause, which outlasts reattaching; covered is set while windows cover the monitor.
	held    bool
	covered bool
	// generation identifies the shown wallpaper, so a watch or retry of a replaced one does nothing.
	generation uint64
	stopWatch  context.CancelFunc
	failures   infra.DiagnosticThrottle
}

type wallpaperWindow struct {
	viewer  *ui.ModelViewer
	window  *fairy.Window
	desktop *platform.DesktopWallpaper
}

type wallpaperRequest struct {
	cancel         context.CancelFunc
	saving         bool
	resumeReattach func()
	wallpaperWindow
}

var _ ui.WallpaperHost = (*wallpaperHost)(nil)

func newWallpaperHost(font string, rt *runtime) *wallpaperHost {
	return &wallpaperHost{font: font, log: rt.log, rt: rt}
}

func (h *wallpaperHost) Set(spec ui.ViewerWallpaper, done func(error)) {
	if !h.Busy() {
		h.start(&spec, done)
	}
}

func (h *wallpaperHost) Clear(done func(error)) {
	if h.Busy() || !h.Active() {
		return
	}
	ctx, request := h.begin(false)
	var scene *modelviewer.WallpaperScene
	if h.spec != nil {
		scene = h.spec.Scene
	}
	go func() {
		err := h.clearWallpaper(ctx, scene)
		err = infra.ReportError(h.log, err, "Wallpaper", infra.Diagnostic{Operation: "clear"})
		fairy.Go(func() {
			if h.request != request {
				return
			}
			if err == nil {
				h.closeWindow()
				h.spec, h.saved, h.held = nil, false, false
			}
			h.finish(request, err != nil && ctx.Err() == nil)
			if done != nil {
				done(err)
			}
		})
	}()
}

func (h *wallpaperHost) begin(saving bool) (context.Context, *wallpaperRequest) {
	ctx, cancel := context.WithCancel(h.rt.startup.ctx)
	request := &wallpaperRequest{cancel: cancel, saving: saving}
	h.request = request
	return ctx, request
}

func (h *wallpaperHost) finish(request *wallpaperRequest, resume bool) {
	request.cancel()
	request.close(false)
	h.request = nil
	if resume && request.resumeReattach != nil {
		request.resumeReattach()
	}
}

func (h *wallpaperHost) start(spec *ui.ViewerWallpaper, done func(error)) {
	restore := spec == nil
	ctx, request := h.begin(!restore)
	var previous *modelviewer.WallpaperScene
	if h.spec != nil {
		previous = h.spec.Scene
	}
	go func() {
		stage := "prepare"
		var source string
		var saved bool
		var prepared *preparedWallpaper
		var monitor platform.Monitor
		var filename string
		var err error
		if restore {
			filename, err = h.rt.appData.Resolve(filepath.Join(appdata.WallpaperDir, wallpaperFilename))
			if err == nil {
				source = filename
				_ = infra.ReportError(h.log, h.cleanupStaleWallpaper(ctx, filepath.Dir(filename)), "Wallpaper",
					infra.Diagnostic{Operation: "restore", Stage: "cleanup"})
				prepared, saved, err = readWallpaper(ctx, filename)
			}
		} else {
			source = spec.Path
			if err = h.rt.startup.wait(ctx); err == nil {
				var directory string
				directory, err = h.rt.appData.EnsureDir(appdata.WallpaperDir)
				if err == nil {
					filename = filepath.Join(directory, wallpaperFilename)
					prepared, err = h.prepareWallpaper(ctx, directory, *spec)
				}
			}
		}

		if err == nil && prepared != nil {
			monitor, stage, err = h.loadCandidate(ctx, request, prepared.spec)
			if err == nil && !restore {
				stage = "commit"
				err = prepared.spec.Scene.Promote(ctx, filename, previous)
			}
		}
		operation := "set"
		if restore {
			operation = "restore"
		}
		diagnostic := infra.Diagnostic{Operation: operation, Stage: stage, Fields: map[string]any{"path": source}}
		err = infra.ReportError(h.log, err, "Wallpaper", diagnostic)
		fairy.Do(func() {
			if h.request != request {
				return
			}
			if err == nil && prepared != nil {
				first := !h.saved
				h.adoptWallpaper(request, prepared, monitor)
				if !restore && first {
					h.shell.SaveSetting(setting.KeyGeneralRunInBackground, true)
				}
			} else if restore && stage == "attach" {
				h.spec = &prepared.spec
				h.retry(h.generation, 1)
			}
			h.finish(request, err != nil && ctx.Err() == nil)
			if restore {
				h.saved = h.saved || saved
			}
			if done != nil {
				done(err)
			}
		})
		if !restore && prepared != nil {
			h.removeWallpaperStaging(prepared.staging)
		}
	}()
}

type wallpaperLoadResult struct {
	monitor platform.Monitor
	stage   string
	err     error
}

func (h *wallpaperHost) loadCandidate(
	ctx context.Context, request *wallpaperRequest, spec ui.ViewerWallpaper,
) (platform.Monitor, string, error) {
	result := make(chan wallpaperLoadResult, 1)
	started := false
	fairy.Do(func() {
		if h.request != request || ctx.Err() != nil {
			return
		}
		started = true
		request.viewer = h.shell.NewWallpaperViewer(spec, func(err error) {
			if err != nil {
				result <- wallpaperLoadResult{stage: "load-scene", err: err}
				return
			}
			monitor, err := h.open(&request.wallpaperWindow, spec)
			result <- wallpaperLoadResult{monitor: monitor, stage: "attach", err: err}
		})
	})
	if !started {
		return platform.Monitor{}, "load-scene", context.Canceled
	}
	select {
	case <-ctx.Done():
		return platform.Monitor{}, "load-scene", ctx.Err()
	case loaded := <-result:
		return loaded.monitor, loaded.stage, loaded.err
	}
}

func (h *wallpaperHost) adoptWallpaper(
	request *wallpaperRequest,
	prepared *preparedWallpaper,
	monitor platform.Monitor,
) {
	h.closeWindow()
	h.spec, h.saved, h.held = &prepared.spec, true, false
	h.wallpaperWindow, request.wallpaperWindow = request.wallpaperWindow, wallpaperWindow{}
	h.shown(monitor)
}

func (h *wallpaperHost) Active() bool { return h.saved }

func (h *wallpaperHost) Busy() bool { return h.request != nil }

func (h *wallpaperHost) Saving() bool { return h.request != nil && h.request.saving }

// Shown reports whether the wallpaper's window exists, which it does not while it waits to be shown again.
func (h *wallpaperHost) Shown() bool { return h.window != nil }

// Held reports whether the user paused the wallpaper.
func (h *wallpaperHost) Held() bool { return h.held }

// SetHeld pauses or resumes the wallpaper for the rest of the session.
func (h *wallpaperHost) SetHeld(held bool) {
	h.held = held
	h.applyPause()
}

func (h *wallpaperHost) applyPause() {
	if h.viewer != nil {
		h.viewer.SetPaused(h.held || h.covered)
	}
}

func (h *wallpaperHost) showOrRetry(attempt int) {
	h.closeWindow()
	h.viewer = h.shell.NewWallpaperViewer(*h.spec, nil)
	h.applyPause()
	monitor, err := h.open(&h.wallpaperWindow, *h.spec)
	if err != nil {
		h.closeWindow()
		h.failures.Report(h.log, err, "Wallpaper", infra.Diagnostic{
			Operation: "reattach", Fields: map[string]any{"scene": wallpaperFilename, "monitor": h.spec.Monitor},
		})
		h.retry(h.generation, attempt+1)
		return
	}
	h.shown(monitor)
}

func (h *wallpaperHost) shown(monitor platform.Monitor) {
	h.desktop.Show()
	h.failures.Report(h.log, nil, "Wallpaper", infra.Diagnostic{})
	h.log.Info(fmt.Sprintf("Desktop wallpaper shown on %s %v (raised desktop %t): %s", monitor.Device, monitor.Bounds,
		h.desktop.Raised(), wallpaperFilename), "Wallpaper.show")
	h.watch(h.generation, h.spec.Monitor, monitor.Bounds)
}

func (h *wallpaperHost) open(playback *wallpaperWindow, spec ui.ViewerWallpaper) (platform.Monitor, error) {
	monitor, err := wallpaperMonitor(spec.Monitor)
	if err != nil {
		return monitor, err
	}
	dark, background, text := playback.viewer.Colors()
	window, err := fairy.NewWindow(fairy.Options{
		Title:       playback.viewer.Title(),
		Width:       640,
		Height:      360,
		Dark:        dark,
		Background:  background,
		TextColor:   text,
		Font:        h.font,
		StartHidden: true,
		Transparent: true,
		View:        playback.viewer.WallpaperView,
	})
	if err != nil {
		return monitor, fmt.Errorf("create window: %w", err)
	}
	playback.window = window
	desktop, err := platform.AttachDesktopWallpaper(window.HWND(), monitor.Bounds)
	if err != nil {
		return monitor, fmt.Errorf("attach to desktop: %w", err)
	}
	playback.desktop = desktop
	return monitor, nil
}

// Close takes the wallpaper window down and frees its viewer, keeping the wallpaper set.
func (h *wallpaperHost) Close() {
	if h.request != nil {
		h.finish(h.request, false)
	}
	h.closeWindow()
	h.spec = nil
}

func (h *wallpaperHost) closeWindow() {
	h.generation++
	if h.stopWatch != nil {
		h.stopWatch()
		h.stopWatch = nil
	}
	h.close(true)
	h.covered = false
}

func (w *wallpaperWindow) close(repaintDesktop bool) {
	if w.window != nil {
		if repaintDesktop && w.desktop != nil {
			w.window.Hide()
			w.desktop.Detach()
		}
		w.window.Close()
	}
	if w.viewer != nil {
		w.viewer.Close()
	}
	*w = wallpaperWindow{}
}

// watch pauses the wallpaper while windows cover its monitor, follows the monitor's bounds and shows the
// wallpaper again when Explorer detached it.
func (h *wallpaperHost) watch(generation uint64, device string, bounds image.Rectangle) {
	ctx, cancel := context.WithCancel(context.Background())
	h.stopWatch = cancel
	desktop, window := h.desktop, h.window
	go func() {
		ticker := time.NewTicker(wallpaperWatchInterval)
		defer ticker.Stop()
		covered := false
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}

			if window.HWND() == 0 || !desktop.Healthy() {
				fairy.GoQuiet(func() { h.reattach(generation, 0) })
				return
			}
			monitor, err := wallpaperMonitor(device)
			if err != nil {
				continue
			}
			if monitor.Bounds != bounds {
				bounds = monitor.Bounds
				fairy.GoQuiet(func() { h.place(generation, monitor.Bounds) })
			}
			if now := platform.MonitorCovered(monitor); now != covered {
				covered = now
				fairy.GoQuiet(func() { h.cover(generation, now) })
			}
		}
	}()
}

func (h *wallpaperHost) place(generation uint64, bounds image.Rectangle) {
	if generation != h.generation || h.desktop == nil {
		return
	}
	if err := h.desktop.Place(bounds); err != nil {
		h.failures.Report(h.log, err, "Wallpaper", infra.Diagnostic{
			Operation: "place", Fields: map[string]any{"bounds": bounds.String()},
		})
	}
}

func (h *wallpaperHost) cover(generation uint64, covered bool) {
	if generation == h.generation {
		h.covered = covered
		h.applyPause()
	}
}

// reattach shows the wallpaper again in a new window after Explorer destroyed or replaced the desktop window it
// was attached to.
func (h *wallpaperHost) reattach(generation uint64, attempt int) {
	if generation != h.generation || h.spec == nil {
		return
	}
	if h.request != nil {
		h.request.resumeReattach = func() { h.reattach(generation, attempt) }
		return
	}
	if attempt == 0 {
		h.log.Info("Desktop wallpaper was detached from the desktop and is shown again", "Wallpaper.watch")
	}
	h.showOrRetry(attempt)
}

// retry runs attempt of showOrRetry after a delay, unless the wallpaper was replaced or removed meanwhile.
func (h *wallpaperHost) retry(generation uint64, attempt int) {
	if attempt > wallpaperRetryLimit {
		h.log.Warn("Desktop wallpaper could not be shown and stays hidden until the next start", "Wallpaper.retry")
		return
	}
	time.AfterFunc(wallpaperRetryDelay, func() {
		fairy.GoQuiet(func() { h.reattach(generation, attempt) })
	})
}

// wallpaperMonitor finds the display named device, or the primary display when it is not attached.
func wallpaperMonitor(device string) (platform.Monitor, error) {
	monitors, err := platform.Monitors()
	if err != nil {
		return platform.Monitor{}, err
	}
	primary := monitors[0]
	for _, m := range monitors {
		if device != "" && m.Device == device {
			return m, nil
		}
		if m.Primary {
			primary = m
		}
	}
	return primary, nil
}
