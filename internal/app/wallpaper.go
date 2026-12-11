package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/ui"
)

const wallpaperWatchInterval = 500 * time.Millisecond
const wallpaperAssignmentsFilename = "assignments.json"

type wallpaperHost struct {
	ui   *ui.App
	font string
	log  *infra.Log
	rt   *runtime

	openPresetMu sync.Mutex

	active  []*wallpaperOutput
	pending *wallpaperChange
	stop    context.CancelFunc
	held    bool
	closed  bool
}

type wallpaperAssignment struct {
	Scene  ui.WallpaperScene  `json:"scene"`
	Target ui.WallpaperTarget `json:"target"`
	Preset string             `json:"preset,omitempty"`
}

type wallpaperOutput struct {
	assignment wallpaperAssignment
	playback   *ui.WallpaperPlayback
	windows    map[string]*wallpaperWindow
	failures   infra.DiagnosticThrottle
}

type wallpaperWindow struct {
	window  *fairy.Window
	desktop *platform.DesktopWallpaper
	bounds  image.Rectangle
	hidden  bool
}

type wallpaperChange struct {
	cancel  context.CancelFunc
	outputs []*wallpaperOutput
}

var _ ui.WallpaperHost = (*wallpaperHost)(nil)

func newWallpaperHost(font string, rt *runtime) *wallpaperHost {
	return &wallpaperHost{font: font, log: rt.log, rt: rt}
}

func newWallpaperID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func validWallpaperID(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 32 && err == nil
}

func (h *wallpaperHost) Active() bool { return len(h.active) > 0 }
func (h *wallpaperHost) Busy() bool   { return h.pending != nil }
func (h *wallpaperHost) Held() bool   { return h.held }

func (h *wallpaperHost) Shown() bool {
	return slices.ContainsFunc(h.active, func(output *wallpaperOutput) bool {
		return len(output.windows) > 0
	})
}

func (h *wallpaperHost) SetHeld(held bool) {
	h.held = held
	h.refresh()
}

func (h *wallpaperHost) ConflictingScreens(target ui.WallpaperTarget) int {
	count := 0
	for _, output := range h.active {
		if output.assignment.Target.Overlaps(target) && output.assignment.Target.Panorama {
			count += len(output.assignment.Target.Screens)
		}
	}
	return count
}

func (h *wallpaperHost) begin() (context.Context, *wallpaperChange) {
	ctx, cancel := context.WithCancel(h.rt.startup.ctx)
	change := &wallpaperChange{cancel: cancel}
	h.pending = change
	return ctx, change
}

func (h *wallpaperHost) finish(change *wallpaperChange, err error, done func(error)) {
	if h.pending != change {
		return
	}
	change.cancel()
	for _, output := range change.outputs {
		output.close(false)
	}
	h.pending = nil
	if done != nil {
		done(err)
	}
}

func (h *wallpaperHost) assignmentsPath() (string, error) {
	dir, err := h.rt.appData.EnsureDir(appdata.WallpaperDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, wallpaperAssignmentsFilename), nil
}

func (h *wallpaperHost) Apply(scene ui.WallpaperScene, target ui.WallpaperTarget, done func(error)) {
	if scene.NeedsConversion() {
		done(ui.ErrWallpaperConversionRequired)
		return
	}
	if h.Busy() || h.closed {
		done(errors.New("wallpaper change already in progress"))
		return
	}
	if len(target.Screens) == 0 || (target.Panorama && len(target.Screens) < 2) {
		done(errors.New("select wallpaper monitors"))
		return
	}
	ctx, change := h.begin()
	var keep []*wallpaperOutput
	for _, output := range h.active {
		if !output.assignment.Target.Overlaps(target) {
			keep = append(keep, output)
		}
	}
	go func() {
		err := h.rt.startup.wait(ctx)
		if err == nil {
			scene, err = h.freezeScene(ctx, scene)
		}
		if err == nil {
			targets := []ui.WallpaperTarget{target}
			if !target.Panorama {
				targets = nil
				for _, screen := range target.Screens {
					targets = append(targets, ui.WallpaperTarget{Screens: []ui.WallpaperScreen{screen}})
				}
			}
			for _, target := range targets {
				if err = h.prepareOutput(ctx, change, wallpaperAssignment{Scene: scene, Target: target}); err != nil {
					break
				}
			}
		}
		if err == nil {
			err = h.commitOutputs(ctx, change, keep)
		}
		err = infra.ReportError(h.log, err, "Wallpaper", infra.Diagnostic{Operation: "apply"})
		fairy.Go(func() { h.finish(change, err, done) })
	}()
}

func (h *wallpaperHost) prepareOutput(
	ctx context.Context, change *wallpaperChange, assignment wallpaperAssignment,
) error {
	result := make(chan error, 1)
	fairy.Do(func() {
		if h.pending != change || ctx.Err() != nil {
			return
		}
		output := &wallpaperOutput{assignment: assignment}
		change.outputs = append(change.outputs, output)
		output.playback = h.ui.NewWallpaperPlayback(assignment.Scene, func(err error) {
			if err != nil || h.pending != change {
				result <- errors.Join(err, ctx.Err())
				return
			}
			monitors, err := platform.Monitors()
			if err == nil {
				err = h.updateWindows(output, monitors, true)
			}

			result <- err
		})
		output.playback.SetPaused(true)
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-result:
		return err
	}
}

func (h *wallpaperHost) commitOutputs(
	ctx context.Context, change *wallpaperChange, keep []*wallpaperOutput,
) error {
	var err error
	fairy.Do(func() {
		if err = ctx.Err(); err != nil {
			return
		}
		next := append(slices.Clone(keep), change.outputs...)
		assignments := make([]wallpaperAssignment, len(next))
		for i, output := range next {
			assignments[i] = output.assignment
		}
		filename, lookupErr := h.assignmentsPath()
		if lookupErr != nil {
			err = lookupErr
			return
		}
		if err = wallpaperJSON(filename, assignments); err != nil {
			return
		}
		for _, old := range h.active {
			if !slices.Contains(keep, old) {
				old.close(true)
			}
		}
		first := len(h.active) == 0 && len(next) > 0
		h.active, change.outputs = next, nil
		if first {
			h.ui.SaveSetting(setting.KeyGeneralRunInBackground, true)
		}
		h.refresh()
	})
	return err
}

func (h *wallpaperHost) CancelApply() {
	if h.pending != nil {
		h.pending.cancel()
	}
}

func (h *wallpaperHost) Clear(done func(error)) {
	h.clear(ui.WallpaperTarget{}, done)
}

func (h *wallpaperHost) ClearTargets(target ui.WallpaperTarget, done func(error)) {
	if len(target.Screens) != 0 {
		h.clear(target, done)
	}
}

func (h *wallpaperHost) clear(target ui.WallpaperTarget, done func(error)) {
	if h.Busy() || h.closed || !h.Active() {
		return
	}
	var keep []*wallpaperOutput
	if len(target.Screens) != 0 {
		for _, output := range h.active {
			if !output.assignment.Target.Overlaps(target) {
				keep = append(keep, output)
			}
		}
	}
	if len(keep) == len(h.active) {
		return
	}
	ctx, change := h.begin()
	go func() {
		err := h.commitOutputs(ctx, change, keep)
		err = infra.ReportError(h.log, err, "Wallpaper", infra.Diagnostic{Operation: "clear"})
		fairy.Go(func() { h.finish(change, err, done) })
	}()
}

func (h *wallpaperHost) Restore() {
	ctx, change := h.begin()
	go func() {
		var assignments []wallpaperAssignment
		filename, err := h.assignmentsPath()
		if err == nil {
			err = readWallpaperJSON(filename, &assignments)
			if errors.Is(err, os.ErrNotExist) {
				assignments, err = h.migrateWallpaper(ctx, filename)
			}
		}
		if err == nil {
			if recoverErr := h.recoverLegacyWallpaperPresets(ctx, filename, assignments); recoverErr != nil {
				_ = infra.ReportError(h.log, recoverErr, "Wallpaper", infra.Diagnostic{
					Operation: "restore", Stage: "recover-legacy-presets",
				})
			}
			restored := assignments[:0]
			for _, assignment := range assignments {
				if assignment.Scene.NeedsConversion() {
					restored = append(restored, assignment)
					continue
				}
				if err := h.resolveScene(ctx, &assignment.Scene); err != nil {
					_ = infra.ReportError(h.log, err, "Wallpaper", infra.Diagnostic{
						Operation: "restore", Stage: "load-assignment",
					})
					continue
				}
				restored = append(restored, assignment)
			}
			assignments = restored
		}

		err = infra.ReportError(h.log, err, "Wallpaper", infra.Diagnostic{Operation: "restore"})
		fairy.Go(func() {
			if h.pending != change || h.closed {
				return
			}
			if err == nil {
				for _, assignment := range assignments {
					h.active = append(h.active, &wallpaperOutput{assignment: assignment})
				}
			}
			h.finish(change, err, nil)
			h.startWatch()
		})
	}()
}

func (h *wallpaperHost) migrateWallpaper(ctx context.Context, filename string) ([]wallpaperAssignment, error) {
	legacy := filepath.Join(filepath.Dir(filename), wallpaperFilename)
	prepared, saved, err := readWallpaper(ctx, legacy)
	if err != nil || !saved {
		return nil, err
	}
	monitors, err := platform.Monitors()
	if err != nil {
		return nil, err
	}
	selected := monitors[0]
	matched := false
	for _, monitor := range monitors {
		if monitor.Primary {
			selected = monitor
		}
		if strings.EqualFold(prepared.spec.Monitor, monitor.Device) {
			selected, matched = monitor, true
			break
		}
	}
	if !matched && prepared.spec.Monitor != "" {
		selected.ID = prepared.spec.Monitor
	}
	dir, err := h.assetsDir()
	if err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(dir, wallpaperPending+"*.tmp")
	if err != nil {
		return nil, err
	}
	defer h.removeWallpaperStaging(file.Name())
	if err := copyLegacyWallpaper(ctx, legacy, file); err != nil {
		return nil, err
	}
	asset, err := putWallpaperFile(ctx, dir, file.Name(), ".scene")
	if err != nil {
		return nil, err
	}
	prepared.spec.Monitor = ""
	scene := ui.WallpaperScene{Size: selected.Bounds.Size(), Layers: []ui.WallpaperLayer{{
		Name: ui.T("page.tools.live_wallpaper.title"), Asset: asset, Center: [2]float64{0.5, 0.5},
		Scale: 1, View: prepared.spec,
	}}}
	if len(prepared.spec.LegacyAssets) == 0 {
		if err := validateWallpaperAssetVersion(scene); err != nil {
			return nil, err
		}
		scene, err = h.freezeScene(ctx, scene)
	} else {
		err = h.resolveScene(ctx, &scene)
	}
	if err != nil {
		return nil, err
	}

	preset := ui.WallpaperPreset{ID: asset[:32], Name: ui.T("page.tools.live_wallpaper.legacy"), Scene: scene}
	if _, err := h.savePreset(ctx, preset); err != nil {
		return nil, err
	}
	assignments := []wallpaperAssignment{{
		Scene: scene, Target: ui.NewWallpaperTarget([]platform.Monitor{selected}, false), Preset: preset.ID,
	}}
	return assignments, wallpaperJSON(filename, assignments)
}

func (h *wallpaperHost) startWatch() {
	ctx, stop := context.WithCancel(h.rt.startup.ctx)
	h.stop = stop
	go func() {
		ticker := time.NewTicker(wallpaperWatchInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				fairy.GoQuiet(h.refresh)
			}
		}
	}()
	h.refresh()
}

func (h *wallpaperHost) refresh() {
	if h.closed || !h.Active() {
		return
	}
	monitors, err := platform.Monitors()
	if err != nil {
		return
	}
	for _, output := range h.active {
		if !output.assignment.Scene.NeedsConversion() {
			h.refreshOutput(output, monitors)
		}
	}
}

func (h *wallpaperHost) refreshOutput(output *wallpaperOutput, monitors []platform.Monitor) {
	if output.playback == nil {
		output.playback = h.ui.NewWallpaperPlayback(output.assignment.Scene, nil)
	}
	err := h.updateWindows(output, monitors, false)
	output.failures.Report(h.log, err, "Wallpaper", infra.Diagnostic{Operation: "attach"})
}

func (h *wallpaperHost) updateWindows(output *wallpaperOutput, monitors []platform.Monitor, staging bool) error {
	if output.windows == nil {
		output.windows = make(map[string]*wallpaperWindow)
	}
	var failure error
	visible := false
	target := output.assignment.Target
	layout := target.Bounds()
	for _, screen := range target.Screens {
		index := slices.IndexFunc(monitors, func(monitor platform.Monitor) bool {
			return monitor.ID == screen.ID || strings.EqualFold(monitor.Device, screen.ID)
		})
		window := output.windows[screen.ID]
		if window != nil && (index < 0 || window.window.HWND() == 0 || !window.desktop.Healthy()) {
			output.playback.RemoveWindow(window.window)
			window.close(false)
			delete(output.windows, screen.ID)
			window = nil
		}
		if index < 0 {
			if staging {
				return errors.New("a selected monitor is disconnected")
			}
			continue
		}
		monitor := monitors[index]
		if window == nil {
			var size image.Point
			var crop image.Rectangle
			if target.Panorama {
				size, crop = layout.Size(), screen.Bounds.Sub(layout.Min)
			}
			var err error
			window, err = h.open(output.playback, monitor.Bounds, size, crop)
			if err != nil {
				failure = errors.Join(failure, err)
				continue
			}
			output.windows[screen.ID] = window
		} else if window.bounds != monitor.Bounds {
			if err := window.desktop.Place(monitor.Bounds); err != nil {
				failure = errors.Join(failure, err)
				continue
			}
			window.bounds = monitor.Bounds
		}
		if staging {
			continue
		}
		covered := platform.MonitorCovered(monitor)
		switch {
		case covered && !window.hidden:
			window.window.Hide()
			window.hidden = true
			output.playback.WindowVisibilityChanged(window.window)
		case !covered && window.hidden:
			window.desktop.Show()
			window.hidden = false
			output.playback.WindowVisibilityChanged(window.window)
		}
		visible = visible || !covered
	}
	if !staging {
		output.playback.SetPaused(h.held || !visible)
	}
	return failure
}

func (h *wallpaperHost) open(
	playback *ui.WallpaperPlayback, bounds image.Rectangle, size image.Point, crop image.Rectangle,
) (*wallpaperWindow, error) {
	dark, background, text := h.ui.WindowColors()
	window, err := fairy.NewWindow(fairy.Options{
		Title: ui.T("page.tools.live_wallpaper.title"), Width: 640, Height: 360,
		Dark: dark, Background: background, TextColor: text, Font: h.font,
		StartHidden: true, Transparent: true, View: playback.OutputView(size, crop),
	})
	if err != nil {
		return nil, fmt.Errorf("create wallpaper window: %w", err)
	}
	desktop, err := platform.AttachDesktopWallpaper(window.HWND(), bounds)
	if err != nil {
		playback.RemoveWindow(window)
		window.Close()
		return nil, fmt.Errorf("attach wallpaper window: %w", err)
	}
	return &wallpaperWindow{window: window, desktop: desktop, bounds: bounds, hidden: true}, nil
}

func (window *wallpaperWindow) close(repaint bool) {
	window.window.Hide()
	if repaint {
		window.desktop.Detach()
	}
	window.window.Close()
}

func (output *wallpaperOutput) close(repaint bool) {
	for _, window := range output.windows {
		window.close(repaint)
	}
	output.windows = nil
	if output.playback != nil {
		output.playback.Close()
		output.playback = nil
	}
}

func (h *wallpaperHost) Close() {
	h.closed = true
	if h.stop != nil {
		h.stop()
	}
	if h.pending != nil {
		h.finish(h.pending, context.Canceled, nil)
	}
	for _, output := range h.active {
		output.close(true)
	}
	h.active = nil
}
