package ui

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
)

const (
	gameOverlayActiveRefresh = 250 * time.Millisecond
	gameOverlayKeysRefresh   = 500 * time.Millisecond
	gameOverlayLiveRetry     = time.Second
)

type overlayLiveRefresh struct {
	listings   [2]*mod.FolderGroup
	post       func(func())
	timer      *time.Timer
	generation uint64
	inFlight   bool
	failures   infra.DiagnosticThrottle
}

type overlayLiveResult struct {
	owners   map[string]mod.INIOwner
	snapshot *activeModsSnapshot
	active   resolvedActiveMods
	bindings []gamelink.KeyBinding
}

func (o *GameOverlay) resetLiveResults() {
	o.live.listings = [2]*mod.FolderGroup{}
	o.active = overlayActive{}
	o.keys.loaded, o.keys.loading, o.keys.bindings, o.keys.owners = false, false, nil, nil
}

func (o *GameOverlay) activeModsChanged() {
	o.active.snapshot = nil
	o.keys.owners = nil
	o.refreshLive()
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

func (o *GameOverlay) currentListings() [2]*mod.FolderGroup {
	var listings [2]*mod.FolderGroup
	if group := o.mods.listing; group != nil &&
		(o.mods.group == gameOverlayOnScreenGroup || platform.SamePathFold(group.Path, o.mods.group)) {
		listings[0] = group
	}
	if main := o.app.main; main != nil && main.mods.gameID == o.game.ID && main.mods.group != nil &&
		main.mods.listing != nil && platform.SamePathFold(main.mods.listing.Path, main.mods.group.Path) {
		listings[1] = main.mods.listing
	}
	return listings
}

func (o *GameOverlay) startLiveRead() {
	live := &o.live
	if live.inFlight || o.liveInterval() == 0 {
		return
	}
	live.inFlight = true
	generation, tab, post := live.generation, o.tab, live.post
	listings := o.currentListings()
	if live.listings != listings {
		live.listings = listings
		o.active.snapshot = nil
		o.keys.owners = nil
	}
	previous := o.active.snapshot
	importerFolder, modRoot := o.link.Info.ImporterFolder, o.game.ModFolderPath
	request, canLock := o.opts.Request, o.supportsToggleLock()
	locks := o.link.ToggleLocks
	owners := o.keys.owners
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
						result.active, err = o.resolveActiveMods(o.ctx, importerFolder, modRoot, active, listings)
					}
				case tab == gameOverlayTabKeys && isKeys:
					result.bindings = keys.Bindings
					if canLock && bindingsNeedLocks(keys, locks) {
						_, err = request(ctx, gamelink.GetToggleLocks{})
					}
					if canLock && err == nil && modRoot != "" {
						var missing []string
						for _, b := range keys.Bindings {
							if _, ok := owners[b.IniPath]; !ok && b.IniPath != "" {
								missing = append(missing, b.IniPath)
							}
						}
						if len(missing) > 0 {
							library := o.app.deps.Mod
							result.owners, err = library.INIOwners(
								o.ctx,
								importerFolder,
								modRoot,
								missing,
								listings[:]...)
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

func bindingsNeedLocks(keys gamelink.KeyBindingsReply, locks *gamelink.ToggleLockSnapshot) bool {
	if locks == nil {
		return slices.ContainsFunc(keys.Bindings, func(b gamelink.KeyBinding) bool { return b.ToggleLocked })
	}
	if keys.ReceiveSequence < locks.ReceiveSequence {
		return false
	}
	if locks.Failed {
		return true
	}
	if len(locks.Directories) == 0 {
		return slices.ContainsFunc(keys.Bindings, func(b gamelink.KeyBinding) bool { return b.ToggleLocked })
	}
	directories := make(map[string]bool, len(locks.Directories))
	for _, path := range locks.Directories {
		directories[platform.PathFoldKey(path)] = true
	}
	for _, b := range keys.Bindings {
		locked := false
		for dir := filepath.Dir(b.IniPath); dir != "." && filepath.IsLocal(dir); dir = filepath.Dir(dir) {
			if directories[platform.PathFoldKey(dir)] {
				locked = true
				break
			}
		}
		if locked != b.ToggleLocked {
			return true
		}
	}
	return false
}

func (o *GameOverlay) finishLiveRead(generation uint64, result overlayLiveResult, err error) {
	live := &o.live
	live.inFlight = false
	if generation != live.generation || live.listings != o.currentListings() {
		o.startLiveRead()
		return
	}
	interval := o.liveInterval()
	operation := "read-active-mods"
	if o.tab == gameOverlayTabKeys {
		operation = "read-key-bindings"
	}
	live.failures.Report(o.app.deps.Log, err, "GameOverlay", infra.Diagnostic{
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
		if result.owners != nil {
			if o.keys.owners == nil {
				o.keys.owners = result.owners
			} else {
				maps.Copy(o.keys.owners, result.owners)
			}
			changed = true
		}
		if err != nil && changed {
			o.toasts.Show(kit.ToastError, T("gameOverlay.keys.readFailed"), "")
		}
		if err == nil && (!o.keys.loaded || !equalKeyBindings(o.keys.bindings, result.bindings)) {
			o.keys.loaded, o.keys.bindings = true, result.bindings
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
