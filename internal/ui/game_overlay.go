package ui

import (
	"context"
	"errors"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/kit"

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
	// gameOverlayReloadTimeout is how long a sent F10 waits for the linked game to report the reload.
	gameOverlayReloadTimeout = 5 * time.Second
	// gameOverlayReloadOwnWindow is how long a reload the game reports still counts as the sent F10, since
	// 3DMigoto can take longer than gameOverlayReloadTimeout to reload many mods.
	gameOverlayReloadOwnWindow = time.Minute
)

// GameOverlayTarget is the game process the overlay is drawn in.
type GameOverlayTarget struct {
	PID      uint32
	Importer string
}

type GameOverlayOptions struct {
	// ClosePanel asks the window owner to close the panel, which also gives the keyboard back to the game.
	ClosePanel func()
	// OpenApp shows the main window.
	OpenApp func()
}

// GameOverlay is the view drawn inside a running game. The HUD leaves input to the game; the panel opens with the
// overlay shortcut and receives the game's input while open. Its state belongs to the UI thread.
type GameOverlay struct {
	shell *Shell
	opts  GameOverlayOptions
	win   *fairy.Window
	panel bool

	toasts   kit.Toaster
	confirms confirmQueue

	target GameOverlayTarget
	// game is the registered game of the target's importer; nil while gameKnown is false or when none is.
	game      *mod.GameConfig
	gameKnown bool
	gameSeq   int

	link      gamelink.State
	linkFound bool

	tab     string
	prefs   overlayPrefs
	mods    overlayMods
	presets overlayPresets
	toggles overlayToggles

	reloadOnClose bool
	// reloadPending is set after a change to the mod folders, which the game loads on its next reload.
	reloadPending bool
	// awaitingReload is the F10 sent most recently until the game reports the reload or
	// gameOverlayReloadOwnWindow passes; 0 when none.
	awaitingReload uint64
	reloadSeq      uint64
	// liveOverrides are the variables set in the game this session, by INI path and declared name. A reload
	// returns variables that are not persist to their INI values, so they are set again after an F10 sent here.
	liveOverrides map[string]map[string]any

	notices bool
	hud     hudNotices

	// winW and winH are the overlay window's size at the last build, in DIPs.
	winW, winH float32
	panelDrag  *overlayPanelDrag
}

func (s *Shell) NewGameOverlay(opts GameOverlayOptions) *GameOverlay {
	return &GameOverlay{
		shell: s, opts: opts, tab: gameOverlayTabMods, prefs: s.newOverlayPrefs(), reloadOnClose: true, notices: true,
		liveOverrides: map[string]map[string]any{},
	}
}

// UseGameOverlayShortcut sets how a shortcut recorded in the settings is checked: change registers it while a
// game runs and reports shortcut.ErrTaken when another program holds it.
func (s *Shell) UseGameOverlayShortcut(change func(keyboard.Chord) error) {
	s.gameOverlayShortcut = change
}

// GameOverlayShortcutTaken tells the user that the overlay shortcut could not be registered for a game.
func (s *Shell) GameOverlayShortcutTaken(chord string) {
	s.toasts.Show(kit.ToastError, T("gameOverlay.shortcutTaken", "chord", chord), "")
}

// SetGame sets the game process the overlay covers and reads its registered game.
func (o *GameOverlay) SetGame(target GameOverlayTarget) {
	if target == o.target {
		return
	}
	sameGame := target.Importer == o.target.Importer
	o.target = target
	if sameGame && o.gameKnown {
		return
	}
	o.game, o.gameKnown = nil, false
	// The sequence numbers carry on, so results read for the previous game are dropped.
	o.mods = overlayMods{seq: o.mods.seq + 1, listingSeq: o.mods.listingSeq + 1}
	o.presets = overlayPresets{seq: o.presets.seq + 1}
	o.resetToggles()
	o.gameSeq++
	seq := o.gameSeq
	if target.Importer == "" {
		o.gameKnown = true
		return
	}
	o.shell.backgroundRead(func(ctx context.Context) {
		game, err := o.shell.deps.Mod.GameForImporter(ctx, target.Importer)
		fairy.Go(func() {
			if seq != o.gameSeq {
				return
			}
			if err != nil {
				o.report(err, "read-game", nil)
			}
			o.game, o.gameKnown = game, true
			if o.panel {
				o.refresh()
			}
		})
	})
}

// SetLink sets the desktop channel state of the covered game; found is false when the game has no link.
func (o *GameOverlay) SetLink(state gamelink.State, found bool) {
	before := o.linkStatus()
	o.link, o.linkFound = state, found
	if o.linkStatus() != before {
		o.readToggleValues()
	}
}

func (o *GameOverlay) SetSettings(reloadOnClose, notices bool) {
	o.reloadOnClose, o.notices = reloadOnClose, notices
	if !notices {
		o.hud = hudNotices{}
	}
}

// SetPanel opens or closes the panel. Opening reads the game's mods again, since the overlay does not watch
// their folders.
func (o *GameOverlay) SetPanel(open bool) {
	if open == o.panel {
		return
	}
	o.panel = open
	if open {
		o.shell.settingsLoaded(gameOverlayPreloadKeys...)
		o.hud = hudNotices{}
		o.refresh()
	}
}

// Notify tells the user about something that happened in the game: in the panel while it is open, and over the
// game otherwise.
func (o *GameOverlay) Notify(kind kit.ToastKind, title string) {
	if o.panel {
		o.toasts.Show(kind, title, "")
		return
	}
	if o.notices {
		o.hud.push(time.Now(), kind, title)
	}
}

// HasHUD reports whether the HUD has anything to draw. While it has nothing and the panel is closed, the owner
// asks the game to draw no overlay.
func (o *GameOverlay) HasHUD() bool {
	o.hud.prune(time.Now())
	return o.hud.visible()
}

// Presented tells the view that the HUD is on screen, which starts the time of its notices.
func (o *GameOverlay) Presented(now time.Time) { o.hud.presented(now) }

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

// ReloadSent reports the F10 the owner sent to the game with the error SendKeys returned.
func (o *GameOverlay) ReloadSent(err error) {
	switch {
	case errors.Is(err, platform.ErrElevatedHelperRequired):
		o.Notify(kit.ToastWarning, T("gameOverlay.notice.reloadElevated"))
	case err != nil:
		o.Notify(kit.ToastWarning, T("gameOverlay.notice.reloadManual"))
	case o.linkStatus() == overlayLinked:
		o.reloadSeq++
		seq := o.reloadSeq
		o.awaitingReload = seq
		time.AfterFunc(gameOverlayReloadTimeout, func() {
			fairy.Go(func() {
				if o.awaitingReload == seq {
					o.Notify(kit.ToastWarning, T("gameOverlay.notice.reloadUnconfirmed"))
				}
			})
		})
		time.AfterFunc(gameOverlayReloadOwnWindow, func() {
			fairy.Go(func() {
				if o.awaitingReload == seq {
					o.awaitingReload = 0
				}
			})
		})
	default:
		o.Notify(kit.ToastSuccess, T("gameOverlay.notice.reloadSent"))
	}
}

// GameReloaded handles the reload the covered game reported through the desktop channel.
func (o *GameOverlay) GameReloaded() {
	own := o.awaitingReload != 0
	o.awaitingReload = 0
	o.Notify(kit.ToastSuccess, T("gameOverlay.notice.reloaded"))
	if own && len(o.liveOverrides) > 0 {
		o.restoreLiveOverrides()
		return
	}
	o.readToggleValues()
}

// ModsChanged reads the mods again shortly after their folders changed, while the panel is open.
func (o *GameOverlay) ModsChanged() {
	if !o.panel || o.mods.refreshPending {
		return
	}
	o.mods.refreshPending = true
	time.AfterFunc(gameOverlayRefreshDelay, func() {
		fairy.Go(func() {
			o.mods.refreshPending = false
			if o.panel {
				o.loadCharacters(true)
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
	_ = infra.ReportError(o.shell.deps.Log, err, "GameOverlay", infra.Diagnostic{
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
	t := Theme(o.shell.Dark(), false, o.shell.font)
	// The overlay has no title bar, so dialogs centre on the whole game window.
	t.DialogTopInset = 0
	kit.Use(t)
	o.win = cx.Window()

	root := fairy.Box().Key("game-overlay.hud").WFull().HFull().PassThrough()
	if !o.panel {
		if o.hud.visible() {
			root.Child(o.hud.view(time.Now()))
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
	case !o.gameKnown:
		body = fairy.Box(kit.Spinner(20)).Grow(1).Center()
	case o.game == nil:
		body = o.unregisteredView()
	case o.tab == gameOverlayTabPresets:
		body = o.presetsView()
	default:
		body = o.modsView()
	}
	col := fairy.Col(o.header())
	if o.game != nil {
		col.Child(fairy.Row(kit.Tabs(o.tab, []kit.Item{
			{Value: gameOverlayTabMods, Label: T("gameOverlay.tabs.mods")},
			{Value: gameOverlayTabPresets, Label: T("gameOverlay.tabs.presets")},
		}, o.selectTab, kit.Line)).PadXY(16, 0).Shrink(0))
	}
	col.Child(body.Grow(1).MinH(0))

	// Backdrop blur has nothing to blur here: the game frame is composited under the overlay by the DLL.
	panel := col.Left(rect.x).Top(rect.y).W(rect.w).H(rect.h).Radius(t.RadiusXl()).Border(1, t.Border).
		Fill(t.Popover).Color(t.Foreground).Clip().
		Shadow(0, 20, 50, 0, shadowColor(t)).Role(fairy.RoleDialog).Label(T("gameOverlay.title")).
		Enter(fairy.SlideY(12)).OnClick(func() {}).OnKey(o.panelKey)
	return fairy.Box(panel).Child(o.resizeHandles(rect)...).Key("game-overlay.panel").WFull().HFull().Fill(t.Scrim).
		Enter(fairy.Fade()).OnClick(o.opts.ClosePanel)
}

func (o *GameOverlay) panelKey(k keyboard.KeyEvent) bool {
	switch {
	case k.Is('F', keyboard.ModCtrl) && o.tab == gameOverlayTabMods && o.mods.detail == "":
		o.win.Focus(gameOverlaySearchKey)
	case k.Is('1', keyboard.ModCtrl):
		o.selectTab(gameOverlayTabMods)
	case k.Is('2', keyboard.ModCtrl):
		o.selectTab(gameOverlayTabPresets)
	default:
		return false
	}
	return true
}

func (o *GameOverlay) selectTab(tab string) {
	o.tab = tab
	if tab == gameOverlayTabPresets && !o.presets.loaded {
		o.loadPresets()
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
	if o.reloadPending {
		label := T("gameOverlay.reload.pendingManual")
		if o.reloadOnClose {
			label = T("gameOverlay.reload.pending")
		}
		head.Child(kit.Badge(label, kit.Outline, kit.Icon(lucide.RefreshCw)))
	}
	head.Child(kit.IconButton(lucide.X, o.opts.ClosePanel, kit.Ghost, kit.Small, kit.Tooltip(T("g.close"))).
		Label(T("g.close")))
	// The whole bar moves the panel; a press on one of its buttons that does not move still clicks it.
	return head.BorderEdges(0, 0, 1, 0, t.Border).Label(T("gameOverlay.panel.move")).
		OnDrag(func(e fairy.DragEvent) bool { return o.dragPanel(e, true, true, false, false) })
}

func (o *GameOverlay) linkBadge() *fairy.El {
	status := o.linkStatus()
	icon := lucide.Unlink
	opts := []kit.Option{kit.Outline}
	switch status {
	case overlayLinked:
		icon, opts = lucide.Link2, []kit.Option{kit.Secondary}
	case overlayConnecting:
		icon = lucide.RefreshCw
	}
	return kit.Badge(T("gameOverlay.link."+status), append(opts, kit.Icon(icon))...)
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
