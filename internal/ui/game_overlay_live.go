package ui

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/infra"
)

const (
	gameOverlayActiveRefresh = 250 * time.Millisecond
	gameOverlayKeysRefresh   = 500 * time.Millisecond
	gameOverlayLiveRetry     = time.Second
)

type overlayLiveRefresh struct {
	post       func(func())
	timer      *time.Timer
	generation uint64
	inFlight   bool
	failures   infra.DiagnosticThrottle
}

type overlayLiveResult struct {
	snapshot          *activeModsSnapshot
	active            resolvedActiveMods
	bindings          []gamelink.KeyBinding
	lockedDirectories []string
}

func (o *GameOverlay) resetLiveResults() {
	o.active = overlayActive{}
	o.keys.loaded, o.keys.loading, o.keys.bindings, o.keys.lockedDirectories = false, false, nil, nil
}

func (o *GameOverlay) activeModsChanged() {
	o.active.snapshot = nil
	if o.tab == gameOverlayTabMods {
		o.refreshLive()
	}
}

func (o *GameOverlay) refreshLive() {
	live := &o.live
	live.generation++
	if live.timer != nil {
		live.timer.Stop()
		live.timer = nil
	}
	if o.liveInterval() == 0 {
		return
	}
	if o.tab == gameOverlayTabMods {
		o.active.loading = !o.active.loaded
	} else {
		o.keys.loading = !o.keys.loaded
	}
	o.startLiveRead()
}

func (o *GameOverlay) liveInterval() time.Duration {
	if !o.panel || !o.gameKnown || o.game == nil {
		return 0
	}
	switch o.tab {
	case gameOverlayTabMods:
		if o.supportsActiveMods() {
			return gameOverlayActiveRefresh
		}
	case gameOverlayTabKeys:
		if o.supportsKeyBindings() {
			return gameOverlayKeysRefresh
		}
	}
	return 0
}

func (o *GameOverlay) startLiveRead() {
	live := &o.live
	if live.inFlight || o.liveInterval() == 0 {
		return
	}
	live.inFlight = true
	generation, tab, post := live.generation, o.tab, live.post
	previous := o.active.snapshot
	importerFolder, modRoot := o.link.Info.ImporterFolder, o.game.ModFolderPath
	request, canLock := o.opts.Request, o.supportsToggleLock()
	var message gamelink.Message = gamelink.GetActiveMods{WindowFrames: gameOverlayActiveWindow}
	if tab == gameOverlayTabKeys {
		message = gamelink.GetKeyBindings{ActiveOnly: o.keys.activeOnly, WindowFrames: gameOverlayActiveWindow}
	}
	o.workers.Go(func() {
		var result overlayLiveResult
		err := o.libraryReady(o.ctx)
		if err == nil {
			ctx, cancel := context.WithTimeout(o.ctx, gameOverlayRequestDuration)
			defer cancel()
			var reply gamelink.Message
			reply, err = request(ctx, message)
			if err == nil {
				active, isActive := reply.(gamelink.ActiveModsReply)
				keys, isKeys := reply.(gamelink.KeyBindingsReply)
				switch {
				case tab == gameOverlayTabMods && isActive:
					snapshot := snapshotActiveMods(active)
					if !previous.equal(snapshot) {
						result.snapshot = snapshot
						result.active, err = o.resolveActiveMods(o.ctx, importerFolder, modRoot, active)
					}
				case tab == gameOverlayTabKeys && isKeys:
					result.bindings = keys.Bindings
					if canLock &&
						slices.ContainsFunc(keys.Bindings, func(b gamelink.KeyBinding) bool { return b.ToggleLocked }) {
						reply, err = request(ctx, gamelink.GetToggleLocks{})
						if locks, ok := reply.(gamelink.ToggleLocks); ok {
							result.lockedDirectories = locks.Directories
						} else if err == nil {
							err = fmt.Errorf("unexpected reply %T to GetToggleLocks", reply)
						}
					}
				default:
					err = fmt.Errorf("unexpected reply %T to %T", reply, message)
				}
			}
		}
		post(func() {
			if o.ctx.Err() == nil {
				o.finishLiveRead(generation, result, err)
			}
		})
	})
}

func (o *GameOverlay) finishLiveRead(generation uint64, result overlayLiveResult, err error) {
	live := &o.live
	live.inFlight = false
	if generation != live.generation {
		o.startLiveRead()
		return
	}
	interval := o.liveInterval()
	operation := "read-active-mods"
	if o.tab == gameOverlayTabKeys {
		operation = "read-key-bindings"
	}
	live.failures.Report(o.shell.deps.Log, err, "GameOverlay", infra.Diagnostic{
		Operation: "game-overlay." + operation,
		Fields: map[string]any{
			"pid": o.link.PID, "importer": o.link.Importer, "gameID": o.game.ID, "game": o.game.Game,
		},
	})
	if err != nil {
		interval = gameOverlayLiveRetry
	}

	var changed bool
	if o.tab == gameOverlayTabMods {
		changed, o.active.loading = o.active.loading, false
		if result.snapshot != nil {
			changed = o.applyActiveMods(result, err) || changed
		}
	} else {
		changed, o.keys.loading = o.keys.loading, false
		if err != nil && changed {
			o.toasts.Show(kit.ToastError, T("gameOverlay.keys.readFailed"), "")
		}
		if err == nil && (!o.keys.loaded || !equalKeyBindings(o.keys.bindings, result.bindings) ||
			!slices.Equal(o.keys.lockedDirectories, result.lockedDirectories)) {
			o.keys.loaded, o.keys.bindings, o.keys.lockedDirectories = true, result.bindings, result.lockedDirectories
			changed = true
		}
	}
	if changed && o.opts.RequestFrame != nil {
		o.opts.RequestFrame()
	}

	post := live.post
	live.timer = time.AfterFunc(interval, func() {
		post(func() {
			if generation == live.generation {
				live.timer = nil
				o.startLiveRead()
			}
		})
	})
}

func (o *GameOverlay) applyActiveMods(result overlayLiveResult, err error) bool {
	a := &o.active
	changed := !a.loaded || !reflect.DeepEqual(a.resolvedActiveMods, result.active)
	previousMods := a.mods
	a.loaded, a.resolvedActiveMods = true, result.active
	if err == nil {
		a.snapshot = result.snapshot
	} else {
		a.snapshot = nil
	}
	if o.mods.group == gameOverlayOnScreenGroup && o.mods.detail != "" {
		if _, ok := o.findMod(o.mods.detail); ok {
			if _, hadDetail := findModInfo(previousMods, o.mods.detail); !hadDetail {
				o.readToggleValues()
			}
		} else if err == nil {
			o.closeToggles()
			changed = true
		}
	}
	return changed
}
