package ui

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/agent"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
)

const (
	gameOverlayTabMods    = "mods"
	gameOverlayTabPresets = "presets"

	// gameOverlayRefreshDelay batches the file watcher events that arrive while the panel is open.
	gameOverlayRefreshDelay = 300 * time.Millisecond
	// gameOverlayReloadTimeout is how long to wait before warning that a reload remains unconfirmed.
	gameOverlayReloadTimeout = 5 * time.Second
	// gameOverlayReloadOwnWindow allows 3DMigoto more time to finish reloading a large mod library.
	gameOverlayReloadOwnWindow = time.Minute
	// gameOverlaySnapshotTimeout bounds the reload snapshot's read of one INI, so a slow INI does not drop the
	// INIs after it.
	gameOverlaySnapshotTimeout = 5 * time.Second
	// gameOverlayGameRetryDelay is the wait before a failed game read is tried again while the panel is open.
	gameOverlayGameRetryDelay = 2 * time.Second
	// gameOverlayGameRetries bounds those retries; opening the panel reads the game again.
	gameOverlayGameRetries = 3
)

// GameOverlayTarget is the game process the overlay is drawn in.
type GameOverlayTarget struct {
	PID      uint32
	Importer string
	ExePath  string
}

type GameOverlayOptions struct {
	// ClosePanel asks the window owner to close the panel, which also gives the keyboard back to the game.
	ClosePanel func()
	// OpenApp shows the main window.
	OpenApp          func()
	OpenAgent        func(agent.AgentScope, string)
	RequestFrame     func()
	RequestReload    func()
	RequestReloadNow func()
	Request          func(context.Context, gamelink.Message) (gamelink.Message, error)
}

// GameOverlay is the view drawn inside a running game. The HUD leaves input to the game; the panel opens with the
// overlay shortcut and receives the game's input while open. Its state belongs to the UI thread.
type GameOverlay struct {
	app          *App
	opts         GameOverlayOptions
	win          *fairy.Window
	ctx          context.Context
	cancel       context.CancelFunc
	workers      sync.WaitGroup
	panel        bool
	panelSeq     uint64
	searchTimer  *time.Timer
	refreshTimer *time.Timer
	reloadTimer  *time.Timer
	reloadExpiry *time.Timer

	toasts   kit.Toaster
	confirms confirmQueue

	target GameOverlayTarget
	// game is the registered game of the target's importer; nil while gameKnown is false or when none is.
	game      *mod.GameConfig
	gameKnown bool
	// gameSeq is the generation that invalidates state read for an earlier game.
	gameSeq int
	// gameReadSeq identifies the newest game read, so a result of an older read is dropped.
	gameReadSeq uint64
	gameRetry   *time.Timer
	// gameRetries counts the reads tried again after a failure; a successful read or opening the panel resets it.
	gameRetries    int
	gameReadFailed bool

	link      gamelink.State
	linkFound bool

	tab     string
	prefs   overlayPrefs
	mods    overlayMods
	presets overlayPresets
	toggles overlayToggles
	active  overlayActive
	keys    overlayKeys
	live    overlayLiveRefresh
	diag    overlayDiagnostics

	reloadOnClose bool
	// reloadPending is set after a change to the mod folders, which the game loads on its next reload.
	reloadPending   bool
	nativeReloading bool
	// awaitingReload is the F10 sent most recently until the game reports the reload or
	// gameOverlayReloadOwnWindow passes; 0 when none.
	awaitingReload uint64
	reloadSeq      uint64
	// A reload resets non-persist variables to their INI values.
	liveOverrides    map[string]map[string]struct{}
	pendingOverrides OverlayToggleSnapshot
	toggleWrites     int

	notices             bool
	toggleChangeNotices bool
	hud                 hudNotices

	// winW and winH are the overlay window's size at the last build, in DIPs.
	winW, winH float32
	panelDrag  *overlayPanelDrag
}

func (s *App) NewGameOverlay(opts GameOverlayOptions) *GameOverlay {
	ctx, cancel := context.WithCancel(context.Background())
	return &GameOverlay{
		ctx: ctx, cancel: cancel,
		app: s, opts: opts, tab: gameOverlayTabMods, prefs: s.newOverlayPrefs(), reloadOnClose: true, notices: true,
		keys: overlayKeys{activeOnly: true}, liveOverrides: map[string]map[string]struct{}{},
	}
}

func (o *GameOverlay) SetWindow(window *fairy.Window) {
	o.win = window
	o.live.post = window.PostQuiet
}

func (o *GameOverlay) Close() {
	o.SetPanel(false)
	o.cancel()
	o.stopReloadTimers()
	o.stopGameRetry()
}

func (o *GameOverlay) Wait() { o.workers.Wait() }

func (o *GameOverlay) background(work func(context.Context)) {
	o.runAfter(o.app.deps.Ready, work)
}

func (o *GameOverlay) backgroundRead(work func(context.Context)) {
	o.runAfter(o.libraryReady, work)
}

func (o *GameOverlay) libraryReady(ctx context.Context) error {
	ready := o.app.deps.LibraryReady
	if ready == nil {
		ready = o.app.deps.Ready
	}
	if ready != nil {
		return ready(ctx)
	}
	return ctx.Err()
}

func (o *GameOverlay) runAfter(ready func(context.Context) error, work func(context.Context)) {
	if o.ctx.Err() != nil {
		return
	}
	o.workers.Go(func() {
		if ready != nil && ready(o.ctx) != nil {
			return
		}
		if o.ctx.Err() == nil {
			work(o.ctx)
		}
	})
}

func (o *GameOverlay) post(fn func()) {
	o.win.Post(func() {
		if o.ctx.Err() == nil {
			fn()
		}
	})
}

// UseGameOverlayShortcut sets how a shortcut recorded in the settings is checked: change registers it while a
// game runs and reports shortcut.ErrTaken when another program holds it.
func (s *App) UseGameOverlayShortcut(change func(keyboard.Chord) error) {
	s.gameOverlayShortcut = change
}

// GameOverlayShortcutTaken tells the user that the overlay shortcut could not be registered for a game.
func (s *App) GameOverlayShortcutTaken(chord string) {
	s.toast(nil, kit.ToastError, T("gameOverlay.shortcutTaken", "chord", chord), "")
}

// SetGame sets the game process the overlay covers and reads its registered game.
func (o *GameOverlay) SetGame(target GameOverlayTarget) {
	if target == o.target {
		return
	}
	sameGame := target.Importer == o.target.Importer && target.ExePath == o.target.ExePath
	o.target = target
	if sameGame && o.gameKnown {
		return
	}
	o.gameKnown = false
	o.resetLiveResults()
	o.refreshLive()
	// Drops state read for the previous game; readGame drops a read still running for it.
	o.gameSeq++
	o.retryGame()
}

// readGame reads the game registered for the target and shows it once it arrives.
func (o *GameOverlay) readGame() {
	o.gameReadSeq++
	target, readSeq, gameSeq, panelSeq := o.target, o.gameReadSeq, o.gameSeq, o.panelSeq
	if target.Importer == "" {
		o.finishGameRead(nil, nil)
		return
	}
	o.backgroundRead(func(ctx context.Context) {
		game, err := o.app.deps.Mod.GameForImporter(ctx, target.Importer, target.ExePath)
		o.post(func() {
			if readSeq == o.gameReadSeq && gameSeq == o.gameSeq && panelSeq == o.panelSeq {
				o.finishGameRead(game, err)
			}
		})
	})
}

func (o *GameOverlay) finishGameRead(game *mod.GameConfig, err error) {
	if err != nil {
		o.report(err, "read-game", nil)
		if !o.gameKnown {
			if o.gameRetries >= gameOverlayGameRetries {
				o.gameReadFailed = true
			} else {
				o.retryReadGame()
			}
		}
		return
	}
	o.stopGameRetry()
	o.gameRetries, o.gameReadFailed = 0, false
	o.applyGame(game)
}

func (o *GameOverlay) retryReadGame() {
	if !o.panel || o.gameRetry != nil {
		return
	}
	o.gameRetries++
	readSeq, gameSeq, panelSeq := o.gameReadSeq, o.gameSeq, o.panelSeq
	o.gameRetry = time.AfterFunc(gameOverlayGameRetryDelay, func() {
		o.post(func() {
			if readSeq != o.gameReadSeq || gameSeq != o.gameSeq || panelSeq != o.panelSeq {
				return
			}
			o.gameRetry = nil
			if !o.gameKnown {
				o.readGame()
			}
		})
	})
}

func (o *GameOverlay) stopGameRetry() {
	if o.gameRetry != nil {
		o.gameRetry.Stop()
		o.gameRetry = nil
	}
}

func (o *GameOverlay) retryGame() {
	o.stopGameRetry()
	o.gameRetries, o.gameReadFailed = 0, false
	o.readGame()
}

// applyGame keeps the state of a registered game that is already shown and otherwise resets the game-scoped state
// and reloads the open panel.
func (o *GameOverlay) applyGame(game *mod.GameConfig) {
	if game == nil && o.game == nil {
		o.gameKnown = true
		return
	}
	if game != nil && o.game != nil && game.ID == o.game.ID &&
		platform.SamePathFold(game.ModFolderPath, o.game.ModFolderPath) {
		readAgain := !o.gameKnown
		o.game, o.gameKnown = game, true
		if readAgain {
			o.refreshLive()
		}
		return
	}
	o.game, o.gameKnown = game, true
	// The sequence numbers carry on, so results read for the previous game are dropped.
	o.gameSeq++
	o.mods = overlayMods{
		seq: o.mods.seq + 1, listingSeq: o.mods.listingSeq + 1, detailSeq: o.mods.detailSeq + 1,
	}
	o.presets = overlayPresets{seq: o.presets.seq + 1}
	o.active = overlayActive{}
	o.keys = overlayKeys{activeOnly: o.keys.activeOnly}
	o.diag = overlayDiagnostics{seq: o.diag.seq + 1}
	o.resetToggles()
	if o.panel && game != nil {
		o.refresh()
	} else {
		o.refreshLive()
	}
}

// SetLink sets the desktop channel state of the covered game; found is false when the game has no link.
func (o *GameOverlay) SetLink(state gamelink.State, found bool) bool {
	previous, before := o.link, o.linkStatus()
	o.link, o.linkFound = state, found
	changed := o.linkStatus() != before
	liveChanged := changed || state.Session != previous.Session ||
		state.Info.Capabilities != previous.Info.Capabilities ||
		platform.PathFoldKey(state.Info.ImporterFolder) != platform.PathFoldKey(previous.Info.ImporterFolder)
	if liveChanged {
		o.resetLiveResults()
		if state.Session != previous.Session {
			o.keys.lockBusy = nil
			o.toggles.pending = nil
		}
		o.refreshLive()
		o.readToggleValues()
		if o.panel {
			o.loadDiagnostics()
		}
	}
	if !liveChanged && previous.ToggleLocks != state.ToggleLocks && o.tab == gameOverlayTabKeys &&
		state.ToggleLocks != nil && !state.ToggleLocks.Failed {
		o.refreshLive()
	}
	return liveChanged || previous.ToggleLocks != state.ToggleLocks
}

func (o *GameOverlay) SetSettings(reloadOnClose, notices, toggleChangeNotices bool) {
	o.reloadOnClose, o.notices, o.toggleChangeNotices = reloadOnClose, notices, toggleChangeNotices
	if !notices {
		o.hud = hudNotices{}
		return
	}
	if !toggleChangeNotices {
		o.hud.items = slices.DeleteFunc(o.hud.items, func(notice hudNotice) bool {
			return notice.slot == toggleChangeNoticeSlot
		})
	}
}

// SetPanel opens or closes the panel. Opening reads the game's mods again, since the overlay does not watch
// their folders.
func (o *GameOverlay) SetPanel(open bool) {
	if open == o.panel {
		return
	}
	o.panel = open
	o.panelSeq++
	if open {
		o.app.settingsLoaded(gameOverlayPreloadKeys...)
		o.hud = hudNotices{}
		// A game may have been registered in the main window since the session started.
		o.retryGame()
		o.refresh()
		return
	}
	o.resetLiveResults()
	o.refreshLive()
	o.stopGameRetry()
	o.confirms.items = nil
	if o.searchTimer != nil {
		o.searchTimer.Stop()
		o.searchTimer = nil
	}
	if o.refreshTimer != nil {
		o.refreshTimer.Stop()
		o.refreshTimer = nil
	}
}

// Notify tells the user about something that happened in the game: in the panel while it is open, and over the
// game otherwise.
func (o *GameOverlay) Notify(kind kit.ToastKind, title string) {
	o.notifySlot("", kind, title)
}

func (o *GameOverlay) notifySlot(slot string, kind kit.ToastKind, title string) {
	if o.opts.RequestFrame != nil {
		defer o.opts.RequestFrame()
	}
	if o.panel {
		o.toasts.Show(kind, title, "")
		return
	}
	if o.notices {
		o.hud.pushSlot(time.Now(), kind, slot, title)
	}
}

// HasHUD reports whether the HUD has anything to draw. While it has nothing and the panel is closed, the owner
// asks the game to draw no overlay.
func (o *GameOverlay) HasHUD() bool {
	o.hud.prune(time.Now())
	return o.hud.visible() || o.activeBisectBanner() != ""
}

// Presented starts the HUD notices and returns the delay before their next visible change.
func (o *GameOverlay) Presented(now time.Time) time.Duration {
	o.hud.presented(now)
	delay := hudNoticeDuration
	for _, notice := range o.hud.items {
		left := notice.until.Sub(now)
		if left > hudNoticeFade {
			delay = min(delay, left-hudNoticeFade)
		} else {
			delay = min(delay, left, time.Second/60)
		}
	}
	return delay
}

func (o *GameOverlay) modsNeedReload() {
	o.reloadPending = true
	if !o.panel {
		o.opts.RequestReload()
	}
}

// CloseReload reports whether the owner should send F10 to the game as the user closes the panel, after the mod
// folders changed. With the reload setting off it reminds the user to press F10 instead.
func (o *GameOverlay) CloseReload() bool {
	if !o.reloadPending {
		return false
	}
	o.reloadPending = false
	if !o.reloadOnClose {
		o.Notify(kit.ToastInfo, T("gameOverlay.notice.reloadManual"))
		return false
	}
	return true
}

func (o *GameOverlay) BeginNativeReload() {
	o.reloadPending = false
	o.nativeReloading = true
	if o.panel && o.opts.RequestFrame != nil {
		o.opts.RequestFrame()
	}
}

func (o *GameOverlay) FinishNativeReload(retry bool) {
	o.nativeReloading = false
	if retry {
		o.reloadPending = true
		o.Notify(kit.ToastWarning, T("gameOverlay.notice.reloadRetry"))
	} else if o.panel && o.opts.RequestFrame != nil {
		o.opts.RequestFrame()
	}
}

func (o *GameOverlay) PrepareReload(snapshot OverlayToggleSnapshot) {
	o.stopReloadTimers()
	o.reloadSeq++
	o.awaitingReload = o.reloadSeq
	o.pendingOverrides = snapshot
}

func (o *GameOverlay) CancelReload() {
	o.awaitingReload = 0
	o.pendingOverrides = nil
	o.stopReloadTimers()
}

// ReloadSent reports the request outcome and expires a reload whose completion event is missing.
func (o *GameOverlay) ReloadSent(err error, expired func()) {
	switch {
	case errors.Is(err, platform.ErrElevatedHelperRequired):
		o.CancelReload()
		o.Notify(kit.ToastWarning, T("gameOverlay.notice.reloadElevated"))
	case err != nil:
		o.CancelReload()
		o.Notify(kit.ToastWarning, T("gameOverlay.notice.reloadManual"))
	case o.nativeReloading || o.linkStatus() == overlayLinked:
		seq := o.awaitingReload
		if seq == 0 {
			return
		}
		o.reloadTimer = time.AfterFunc(gameOverlayReloadTimeout, func() {
			o.post(func() {
				if o.awaitingReload == seq {
					if o.nativeReloading {
						o.Notify(kit.ToastWarning, T("gameOverlay.notice.reloadWaiting"))
					} else {
						o.Notify(kit.ToastWarning, T("gameOverlay.notice.reloadUnconfirmed"))
					}
				}
			})
		})
		o.reloadExpiry = time.AfterFunc(gameOverlayReloadOwnWindow, func() {
			o.post(func() {
				if o.awaitingReload == seq {
					o.CancelReload()
					if expired != nil {
						expired()
					}
				}
			})
		})
	default:
		o.CancelReload()
		o.Notify(kit.ToastSuccess, T("gameOverlay.notice.reloadSent"))
	}
}

func (o *GameOverlay) stopReloadTimers() {
	if o.reloadTimer != nil {
		o.reloadTimer.Stop()
		o.reloadTimer = nil
	}
	if o.reloadExpiry != nil {
		o.reloadExpiry.Stop()
		o.reloadExpiry = nil
	}
}

// GameReloaded handles the reload the covered game reported through the desktop channel.
func (o *GameOverlay) GameReloaded(restored func()) bool {
	own, overrides := o.awaitingReload != 0, o.pendingOverrides
	o.CancelReload()
	o.gameReloaded(own, overrides, restored)
	return own
}

func (o *GameOverlay) ExternalReloaded() {
	o.gameReloaded(false, nil, nil)
}

func (o *GameOverlay) gameReloaded(own bool, overrides OverlayToggleSnapshot, restored func()) {
	o.Notify(kit.ToastSuccess, T("gameOverlay.notice.reloaded"))
	if !own {
		clear(o.liveOverrides)
	}
	if len(overrides) > 0 {
		o.restoreLiveOverrides(overrides, restored)
	} else {
		o.readToggleValues()
	}
	o.loadDiagnostics()
	o.activeModsChanged()
	if len(overrides) == 0 && restored != nil {
		restored()
	}
}

// ToggleLockBlocked shows a HUD notice when a toggle lock blocks an in-game key binding.
// It is ignored while the overlay panel is open so input in the panel cannot trigger it.
func (o *GameOverlay) ToggleLockBlocked() {
	if o.panel || !o.notices {
		return
	}
	o.Notify(kit.ToastWarning, T("gameOverlay.notice.toggleLocked"))
}

// ModsChanged reads the mods again shortly after their folders changed, while the panel is open.
func (o *GameOverlay) ModsChanged() {
	if !o.panel || o.refreshTimer != nil {
		return
	}
	panelSeq := o.panelSeq
	o.refreshTimer = time.AfterFunc(gameOverlayRefreshDelay, func() {
		o.post(func() {
			if o.panelSeq == panelSeq {
				o.refreshTimer = nil
				o.loadCharacters(true)
				o.activeModsChanged()
			}
		})
	})
}

// Downloaded tells the user that a mod download finished.
func (o *GameOverlay) Downloaded(name string) {
	if name != "" {
		o.Notify(kit.ToastSuccess, T("gameOverlay.notice.downloaded", "name", name))
	}
	o.ModsChanged()
}

func (o *GameOverlay) refresh() {
	if o.game == nil {
		return
	}
	o.mods.classificationsRead = false
	o.loadCharacters(true)
	o.refreshLive()
	o.loadDiagnostics()
	o.loadBisectState()
	if o.tab == gameOverlayTabPresets || o.presets.loaded {
		o.loadPresets()
	}
}

func (o *GameOverlay) report(err error, operation string, fields map[string]any) {
	if infra.IsCancellationError(err) {
		return
	}
	if fields == nil {
		fields = map[string]any{}
	}
	fields["pid"], fields["importer"] = o.target.PID, o.target.Importer
	if o.game != nil {
		fields["gameID"], fields["game"] = o.game.ID, o.game.Game
	}
	_ = infra.ReportError(o.app.deps.Log, err, "GameOverlay", infra.Diagnostic{
		Operation: "game-overlay." + operation, Fields: fields,
	})
}

const (
	overlayLinked      = "linked"
	overlayConnecting  = "connecting"
	overlayNotLinked   = "notLinked"
	overlayUnsupported = "unsupported"
)

func (o *GameOverlay) linkStatus() string {
	if !o.linkFound {
		return overlayNotLinked
	}
	switch o.link.Status {
	case gamelink.StatusConnected:
		if o.link.Info.Capabilities&gamelink.CapabilityVars == 0 {
			return overlayUnsupported
		}
		return overlayLinked
	case gamelink.StatusIncompatible:
		return overlayUnsupported
	case gamelink.StatusConnecting, gamelink.StatusBusy:
		return overlayConnecting
	}
	return overlayConnecting
}

func (o *GameOverlay) View(cx *fairy.Cx) *fairy.El {
	t := Theme(o.app.Dark(), false, o.app.font)
	// The overlay has no title bar, so dialogs centre on the whole game window.
	t.DialogTopInset = 0
	kit.Use(t)

	root := fairy.Box().Key("game-overlay.hud").WFull().HFull().PassThrough()
	if !o.panel {
		banner := o.activeBisectBanner()
		if o.hud.visible() || banner != "" {
			root.Child(o.hud.view(time.Now(), banner))
		}
		return root
	}
	cx.Overlay(o.panelView(cx), o.dismiss)
	o.confirms.show(cx)
	cx.Overlay(o.toasts.View(), nil)
	return root
}

// dismiss handles Escape one layer at a time: the toggles of a mod, then the mod search, then the folder search,
// then the panel.
func (o *GameOverlay) dismiss() {
	switch {
	case o.mods.detail != "":
		o.closeToggles()
	case o.tab == gameOverlayTabMods && o.mods.search != "":
		o.mods.search = ""
	case o.tab == gameOverlayTabMods && o.mods.sidebarSearch != "":
		o.mods.sidebarSearch = ""
	case o.tab == gameOverlayTabKeys && o.keys.search != "":
		o.keys.search = ""
	default:
		o.opts.ClosePanel()
	}
}

func (o *GameOverlay) panelView(cx *fairy.Cx) *fairy.El {
	t := kit.T()
	o.winW, o.winH = cx.Size()
	rect := o.panelRect(o.winW, o.winH)

	var body *fairy.El
	switch {
	case o.gameReadFailed:
		body = o.gameErrorView()
	case !o.gameKnown:
		body = fairy.Box(kit.Spinner(20)).Grow(1).Center()
	case o.game == nil:
		body = o.unregisteredView()
	case o.tab == gameOverlayTabPresets:
		body = o.presetsView()
	case o.tab == gameOverlayTabKeys:
		body = o.keysView()
	case o.tab == gameOverlayTabTools:
		body = o.toolsView()
	default:
		body = o.modsView()
	}
	col := fairy.Col(o.header())
	if o.game != nil {
		col.Child(fairy.Row(kit.Tabs(o.tab, []kit.Item{
			{Value: gameOverlayTabMods, Label: T("gameOverlay.tabs.mods")},
			{Value: gameOverlayTabPresets, Label: T("gameOverlay.tabs.presets")},
			{Value: gameOverlayTabKeys, Label: T("gameOverlay.tabs.keys")},
			{Value: gameOverlayTabTools, Label: T("gameOverlay.tabs.tools")},
		}, o.selectTab, kit.Line)).PadXY(16, 0).Shrink(0))
	}
	col.Child(body.Grow(1).MinH(0))

	// Backdrop blur has nothing to blur here: the game frame is composited under the overlay by the DLL.
	panel := col.Left(rect.x).Top(rect.y).W(rect.w).H(rect.h).Radius(t.RadiusXl()).Border(1, t.Border).
		Fill(t.Popover).Color(t.Foreground).Clip().
		Shadow(0, 20, 50, 0, shadowColor(t)).Role(fairy.RoleDialog).Label(T("gameOverlay.title")).
		Enter(fairy.SlideY(12)).OnClick(func() {})
	return fairy.Box(panel).Child(o.resizeHandles(rect)...).Key("game-overlay.panel").WFull().HFull().Fill(t.Scrim).
		Enter(fairy.Fade()).OnClick(o.opts.ClosePanel)
}

// Window shortcuts run after Fairy has offered arrow keys to focused groups such as toggle segments.
func (o *GameOverlay) OnKey(k keyboard.KeyEvent) bool {
	if !o.panel || len(o.confirms.items) != 0 {
		return false
	}
	switch {
	case (k.Is(keyboard.KeyLeft, 0) || k.Is(keyboard.KeyBackspace, 0)) &&
		o.tab == gameOverlayTabMods && o.mods.detail != "":
		o.closeToggles()
	case k.Is('F', keyboard.ModCtrl) && o.tab == gameOverlayTabMods && o.mods.detail == "":
		o.win.Focus(gameOverlaySearchKey)
	case k.Is('F', keyboard.ModCtrl) && o.tab == gameOverlayTabKeys:
		o.win.Focus(gameOverlayKeysSearchKey)
	case k.Is('1', keyboard.ModCtrl):
		o.selectTab(gameOverlayTabMods)
	case k.Is('2', keyboard.ModCtrl):
		o.selectTab(gameOverlayTabPresets)
	case k.Is('3', keyboard.ModCtrl):
		o.selectTab(gameOverlayTabKeys)
	case k.Is('4', keyboard.ModCtrl):
		o.selectTab(gameOverlayTabTools)
	default:
		return false
	}
	return true
}

func (o *GameOverlay) selectTab(tab string) {
	if tab != o.tab {
		o.tab = tab
		o.resetLiveResults()
		o.refreshLive()
	}
	switch tab {
	case gameOverlayTabPresets:
		if !o.presets.loaded {
			o.loadPresets()
		}
	case gameOverlayTabTools:
		o.loadDiagnostics()
		o.loadBisectState()
	}
}

func (o *GameOverlay) header() *fairy.El {
	t := kit.T()
	title := T("gameOverlay.title")
	if o.game != nil {
		title = o.game.Game
	}
	head := fairy.Row(fairy.Text(title).FontSize(15).SemiBold().Ellipsis().MinW(0).Shrink(1)).
		PadEdges(10, 8, 10, 16).Gap(8).Align(fairy.Center).Shrink(0)
	if o.target.Importer != "" {
		head.Child(kit.Badge(o.target.Importer, kit.Secondary))
	}
	if o.target.Importer != "" && o.target.Importer != nteImporter {
		head.Child(o.linkBadge())
	}
	head.Child(fairy.Box().Grow(1))
	if count := o.diagnosticCount(); count > 0 {
		head.Child(kit.Button(T("gameOverlay.tools.diagnosticsBadge", "count", count), func() {
			o.selectTab(gameOverlayTabTools)
		}, kit.Ghost, kit.Small, kit.Icon(lucide.TriangleAlert)))
	}
	if o.reloadPending || o.nativeReloading {
		if o.supportsNativeReload() && o.opts.RequestReloadNow != nil {
			head.Child(kit.Button(T("gameOverlay.reload.now"), o.opts.RequestReloadNow,
				kit.Default, kit.Small, kit.Icon(lucide.RefreshCw), kit.Loading(o.nativeReloading)))
		} else {
			label := T("gameOverlay.reload.pendingManual")
			if o.reloadOnClose {
				label = T("gameOverlay.reload.pending")
			}
			head.Child(kit.Badge(label, kit.Outline, kit.Icon(lucide.RefreshCw)))
		}
	}
	head.Child(kit.IconButton(lucide.X, o.opts.ClosePanel, kit.Ghost, kit.Small, kit.Tooltip(T("g.close"))).
		Label(T("g.close")))
	// The whole bar moves the panel; a press on one of its buttons that does not move still clicks it.
	return head.BorderEdges(0, 0, 1, 0, t.Border).Label(T("gameOverlay.panel.move")).
		OnDrag(func(e fairy.DragEvent) bool { return o.dragPanel(e, true, true, false, false) })
}

func (o *GameOverlay) linkBadge() *fairy.El {
	t := kit.T()
	status := o.linkStatus()
	state := kit.LatticeOffline
	switch status {
	case overlayLinked:
		state = kit.LatticeOnline
	case overlayConnecting:
		state = kit.LatticeConnecting
	case overlayUnsupported:
		state = kit.LatticeWarning
	}
	badge := kit.LatticeStatus(kit.LatticeStatusProps{
		ID:        "game-overlay.link",
		Status:    state,
		Label:     T("gameOverlay.link." + status),
		Grid:      3,
		Size:      11,
		FontSize:  12,
		HideTimer: true,
	}).PadXY(8, 3).Radius(999).Shrink(0)
	if status == overlayLinked {
		return badge.Fill(t.Secondary).Color(t.SecondaryForeground)
	}
	return badge.Border(1, t.Border).Color(t.MutedForeground)
}

// gameErrorView shows a failed game read with a manual retry, after the automatic retries ran out.
func (o *GameOverlay) gameErrorView() *fairy.El {
	t := kit.T()
	col := fairy.Col(
		fairy.Icon(lucide.TriangleAlert).Size(32, 32).Color(t.MutedForeground),
		fairy.Text(T("gameOverlay.game.readFailed")).FontSize(15).Medium(),
	).Gap(8).Align(fairy.Center)
	col.Child(kit.Button(T("gameOverlay.game.retry"), o.retryGame, kit.Default, kit.Icon(lucide.RefreshCw)))
	return fairy.Box(col).Grow(1).Center().Pad(24)
}

func (o *GameOverlay) unregisteredView() *fairy.El {
	t := kit.T()
	col := fairy.Col(
		fairy.Icon(lucide.Gamepad2).Size(32, 32).Color(t.MutedForeground),
		fairy.Text(T("gameOverlay.game.unregistered")).FontSize(15).Medium(),
		fairy.Text(T("gameOverlay.game.unregisteredDescription")).FontSize(13).LineHeight(18).
			Color(t.MutedForeground).TextAlign(fairy.TextCenter).MaxW(360),
	).Gap(8).Align(fairy.Center)
	if o.opts.OpenApp != nil {
		col.Child(kit.Button(T("gameOverlay.game.openApp"), o.opts.OpenApp, kit.Ghost,
			kit.Icon(lucide.ExternalLink)).MarginEdges(8, 0, 0, 0))
	}
	return fairy.Box(col).Grow(1).Center().Pad(24)
}

// emptyState is the placeholder of an empty list in the panel.
func emptyState(text string) *fairy.El {
	return fairy.Box(fairy.Text(text).FontSize(13).LineHeight(18).Color(kit.T().MutedForeground).
		TextAlign(fairy.TextCenter)).Grow(1).Center().Pad(24)
}
