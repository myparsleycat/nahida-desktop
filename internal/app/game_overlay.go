package app

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/shortcut"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/ui"
)

const (
	// gameOverlayReloadSettle lets the DLL end input capture before F10 arrives, since it keeps captured keys
	// from the game.
	gameOverlayReloadSettle = 200 * time.Millisecond
	// gameOverlayModifierWait bounds the wait for the modifiers of the panel shortcut to be released, since
	// 3DMigoto ignores F10 pressed with them.
	gameOverlayModifierWait = 2 * time.Second
	gameOverlayModifierPoll = 25 * time.Millisecond
	gameOverlayReloadKey    = "vk_f10"

	// gameOverlayHUDCheck is how often a shown HUD is checked for notices that expired, so the game stops
	// drawing an empty overlay.
	gameOverlayHUDCheck = 250 * time.Millisecond
	// gameOverlaySectionHeader is the size of the shared-memory header: u64 seq, u32 width, height, stride.
	gameOverlaySectionHeader = 20
)

var gameOverlayReloadModifiers = []string{"ctrl", "alt", "shift", "win"}

var gameOverlaySectionSeq atomic.Uint64

type settingReader interface {
	Get(ctx context.Context, key string) (any, error)
}

type gameLinks interface {
	States() []gamelink.State
	Subscribe(gamelink.Subscriber) func()
	Request(ctx context.Context, pid uint32, msg gamelink.Message) (gamelink.Message, error)
	Send(ctx context.Context, pid uint32, msg gamelink.Message) error
}

type foregroundInput interface {
	AcquireForeground(ctx context.Context, target platform.WindowTarget) (platform.ForegroundController, error)
}

type gameOverlayOptions struct {
	Shell    *ui.Shell
	Settings settingReader
	Links    gameLinks
	Input    foregroundInput
	Log      *infra.Log
	Font     string
	// Ready waits until the registered games can be read.
	Ready func(context.Context) error
	// OpenApp shows the main window.
	OpenApp func()
}

// gameOverlay draws the overlay inside a running game through the desktop channel of the forked 3DMigoto DLL:
// a headless window renders it into a shared texture that the DLL composites at Present, and the DLL forwards
// the game window's input while the panel is open. It follows the first linked game whose DLL reports the overlay
// capability. Its methods other than follow, linkMessage and input run on the UI thread.
type gameOverlay struct {
	opts     gameOverlayOptions
	ctx      context.Context
	throttle infra.DiagnosticThrottle
	wake     chan struct{}

	enabled  bool
	surfaces map[uint32]gamelink.OverlaySurface // the latest surface of each game by PID
	session  *overlaySession
	// failedPID is the game whose overlay window could not be created; it is not tried again until the game
	// leaves or the overlay is turned off.
	failedPID uint32
	// target is the session that receives input from the connections' read goroutines.
	target atomic.Pointer[overlaySession]

	reloadOnClose bool
	notices       bool

	hotkey string // the stored chord
	// hotkeyGen counts shortcuts recorded in the settings, so a state read before the recorded one was saved
	// does not bring back the previous chord.
	hotkeyGen      atomic.Uint64
	shortcutID     shortcut.ID
	shortcutSet    string // the registered chord; empty when none
	shortcutFailed string // the chord another program held; not retried until the game or the chord changes
	// foregroundPID owns the foreground window. Until foregroundKnown, the shortcut stays registered for the
	// whole session, as it does when the foreground cannot be watched.
	foregroundPID   uint32
	foregroundKnown bool
}

// overlaySession is the overlay of one game process. Its fields belong to the UI thread; window is set before
// the session becomes the input target and does not change afterwards.
type overlaySession struct {
	pid      uint32
	importer string
	surface  gamelink.OverlaySurface
	window   *fairy.Window
	view     *ui.GameOverlay
	out      *overlayOutput
	closing  bool
	panel    bool
	hudCheck bool // a HUD check is scheduled
	// reloadOwed is an F10 a closed panel owes the game; it waits until the game has the foreground, so a panel
	// closed by switching to another window does not pull the game back.
	reloadOwed bool
	reloading  bool // an F10 is being sent

	// useSection sends the pixels through shared memory, for a desktop whose device is on another adapter than
	// the game's.
	useSection  bool
	section     *platform.SharedSection
	sectionFail bool // the last section frame failed; reported once until one succeeds
}

func newGameOverlay(opts gameOverlayOptions) *gameOverlay {
	return &gameOverlay{
		opts: opts, wake: make(chan struct{}, 1), surfaces: map[uint32]gamelink.OverlaySurface{},
		reloadOnClose: true, notices: true,
	}
}

// Start subscribes to link and setting changes until ctx ends.
func (o *gameOverlay) Start(ctx context.Context, events *ui.Events) {
	o.ctx = ctx
	o.opts.Shell.UseGameOverlayShortcut(o.changeShortcut)
	events.On("setting:update", func(data []any) {
		if len(data) == 0 {
			return
		}
		payload, _ := data[0].(map[string]any)
		key, _ := payload["key"].(string)
		switch key {
		case setting.KeyGeneralGameOverlay, setting.KeyGeneralGameOverlayHotkey,
			setting.KeyGeneralGameOverlayReloadOnClose, setting.KeyGeneralGameOverlayNotices:
			o.refresh()
		}
	})
	// ui.Events has no way to remove a handler, so these forward to whichever session runs.
	events.On(gamelink.EventState, func([]any) { o.reconcile() })
	events.On("mod:update-mods", func([]any) { o.withView((*ui.GameOverlay).ModsChanged) })
	events.On("mod:update-game", func([]any) { o.withView((*ui.GameOverlay).ModsChanged) })
	events.On("download:completed", func(data []any) {
		name := downloadName(data)
		o.withView(func(view *ui.GameOverlay) { view.Downloaded(name) })
	})
	if o.opts.Links != nil {
		unsubscribe := o.opts.Links.Subscribe(gamelink.Subscriber{OnMessage: o.linkMessage})
		context.AfterFunc(ctx, unsubscribe)
	}
	// The shortcut is registered only while the game has the foreground, so other programs get the chord.
	err := platform.WatchForeground(ctx, func(pid uint32) { fairy.Go(func() { o.foregroundChanged(pid) }) })
	if err != nil {
		_ = infra.ReportError(o.opts.Log, err, "GameOverlay", infra.Diagnostic{
			Severity: infra.DiagnosticWarn, Operation: "watch-foreground",
		})
	}
	go o.follow(ctx)
}

func (o *gameOverlay) foregroundChanged(pid uint32) {
	o.foregroundPID, o.foregroundKnown = pid, true
	o.syncShortcut()
	if s := o.session; s != nil {
		o.flushReload(s)
	}
}

func downloadName(data []any) string {
	if len(data) == 0 {
		return ""
	}
	switch info := data[0].(type) {
	case map[string]string:
		return info["name"]
	case map[string]any:
		name, _ := info["name"].(string)
		return name
	}
	return ""
}

func (o *gameOverlay) withView(f func(*ui.GameOverlay)) {
	if s := o.session; s != nil {
		f(s.view)
	}
}

// linkMessage runs on the connection's read goroutine.
func (o *gameOverlay) linkMessage(_ string, pid uint32, msg gamelink.Message) {
	switch m := msg.(type) {
	case gamelink.Event:
		if m.Kind != gamelink.EventReloaded {
			return
		}
		fairy.Go(func() {
			if s := o.session; s != nil && s.pid == pid {
				s.view.GameReloaded()
			}
		})
	case gamelink.OverlaySurface:
		fairy.Go(func() { o.surfaceChanged(pid, m) })
	case gamelink.OverlayInput:
		o.input(pid, m)
	}
}

func (o *gameOverlay) refresh() {
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

type gameOverlayState struct {
	enabled       bool
	hotkey        string
	reloadOnClose bool
	notices       bool
}

// follow reads the settings off the UI thread and hands the UI thread only states that changed.
func (o *gameOverlay) follow(ctx context.Context) {
	if o.opts.Ready != nil {
		if err := o.opts.Ready(ctx); err != nil {
			return
		}
	}
	var last gameOverlayState
	first := true
	for {
		gen := o.hotkeyGen.Load()
		state, err := o.read(ctx)
		if ctx.Err() != nil {
			return
		}
		o.throttle.Report(o.opts.Log, err, "GameOverlay.Follow", infra.Diagnostic{
			Severity: infra.DiagnosticWarn, Operation: "read-overlay-settings", Stage: "read",
		})
		if err == nil && (first || state != last) {
			first, last = false, state
			fairy.Go(func() { o.apply(state, gen) })
		}
		select {
		case <-ctx.Done():
			return
		case <-o.wake:
		}
	}
}

func (o *gameOverlay) read(ctx context.Context) (gameOverlayState, error) {
	state := gameOverlayState{}
	for key, value := range map[string]any{
		setting.KeyGeneralGameOverlay:              &state.enabled,
		setting.KeyGeneralGameOverlayHotkey:        &state.hotkey,
		setting.KeyGeneralGameOverlayReloadOnClose: &state.reloadOnClose,
		setting.KeyGeneralGameOverlayNotices:       &state.notices,
	} {
		stored, err := o.opts.Settings.Get(ctx, key)
		if err != nil {
			return gameOverlayState{}, fmt.Errorf("read %s: %w", key, err)
		}
		switch target := value.(type) {
		case *bool:
			*target, _ = stored.(bool)
		case *string:
			*target, _ = stored.(string)
		}
	}
	return state, nil
}

func (o *gameOverlay) apply(state gameOverlayState, gen uint64) {
	if gen == o.hotkeyGen.Load() {
		o.hotkey = state.hotkey
	}
	o.enabled, o.reloadOnClose, o.notices = state.enabled, state.reloadOnClose, state.notices
	if s := o.session; s != nil {
		s.view.SetSettings(o.reloadOnClose, o.notices)
	}
	o.reconcile()
}

func (o *gameOverlay) surfaceChanged(pid uint32, surface gamelink.OverlaySurface) {
	if surface.Width == 0 || surface.Height == 0 {
		delete(o.surfaces, pid)
	} else {
		o.surfaces[pid] = surface
	}
	if s := o.session; s != nil && s.pid == pid && surface.Width != 0 && surface.Height != 0 {
		s.surface = surface
		s.window.SetHeadlessSize(int(surface.Width), int(surface.Height), surface.DPI)
	}
	o.reconcile()
}

// reconcile starts the overlay for a game that can draw it and ends the one whose game can no longer.
func (o *gameOverlay) reconcile() {
	linked := map[uint32]gamelink.State{}
	present := map[uint32]bool{}
	if o.opts.Links != nil {
		for _, state := range o.opts.Links.States() {
			present[state.PID] = true
			if overlayCapable(state) {
				linked[state.PID] = state
			}
		}
	}
	// A surface can arrive just before its link reports connected, so only a game that left keeps none.
	for pid := range o.surfaces {
		if !present[pid] {
			delete(o.surfaces, pid)
		}
	}
	if !o.enabled || !present[o.failedPID] {
		o.failedPID = 0
	}

	if s := o.session; s != nil {
		_, hasSurface := o.surfaces[s.pid]
		state, ok := linked[s.pid]
		if !o.enabled || !ok || !hasSurface {
			o.end()
		} else {
			s.view.SetLink(state, true)
		}
	}
	if o.session == nil && o.enabled {
		pids := make([]uint32, 0, len(o.surfaces))
		for pid := range o.surfaces {
			if _, ok := linked[pid]; ok && pid != o.failedPID {
				pids = append(pids, pid)
			}
		}
		if len(pids) > 0 {
			pid := slices.Min(pids)
			o.begin(linked[pid], o.surfaces[pid])
		}
	}
	o.syncShortcut()
}

func overlayCapable(state gamelink.State) bool {
	return state.Status == gamelink.StatusConnected && state.Info.RenderAPI == gamelink.RenderD3D11 &&
		state.Info.Capabilities&gamelink.CapabilityOverlay != 0
}

func (o *gameOverlay) begin(state gamelink.State, surface gamelink.OverlaySurface) {
	s := &overlaySession{pid: state.PID, importer: state.Importer, surface: surface}
	s.view = o.opts.Shell.NewGameOverlay(ui.GameOverlayOptions{
		ClosePanel: func() { o.setPanel(false, "panel") },
		OpenApp:    o.opts.OpenApp,
	})
	s.view.SetSettings(o.reloadOnClose, o.notices)
	s.view.SetGame(ui.GameOverlayTarget{PID: s.pid, Importer: s.importer})
	s.view.SetLink(state, true)
	s.out = newOverlayOutput(o.opts.Links, s.pid, func(err error, stage string, fields map[string]any) {
		o.reportOutput(s, err, stage, fields)
	}, func() {
		fairy.Go(func() {
			if o.session == s && !s.useSection {
				s.useSection = true
				s.window.Update()
			}
		})
	})
	go s.out.run(o.ctx)

	scale := float32(surface.DPI) / 96
	if scale <= 0 {
		scale = 1
	}
	window, err := fairy.NewWindow(fairy.Options{
		Title:    "Nahida Overlay",
		Headless: true,
		Width:    float32(surface.Width) / scale,
		Height:   float32(surface.Height) / scale,
		Font:     o.opts.Font,
		View:     s.view.View,
		OnClose:  func() bool { return s.closing },
		OnFrame:  func(f fairy.Frame) { o.frame(s, f) },
		OnCursor: func(c fairy.Cursor) { s.out.setCursor(overlayCursor(c)) },
	})
	if err != nil {
		s.out.finish()
		o.failedPID = s.pid
		_ = infra.ReportError(o.opts.Log, err, "GameOverlay", infra.Diagnostic{
			Operation: "create-window", Fields: map[string]any{"pid": s.pid, "importer": s.importer},
		})
		return
	}
	s.window = window
	window.SetHeadlessSize(int(surface.Width), int(surface.Height), surface.DPI)
	o.session = s
	o.target.Store(s)
}

func (o *gameOverlay) end() {
	s := o.session
	o.session = nil
	o.target.Store(nil)
	o.unregisterShortcut()
	o.shortcutFailed = ""
	s.closing = true
	s.out.finish()
	s.window.Close()
	if err := s.section.Close(); err != nil {
		o.opts.Log.Warn(map[string]any{"action": "close-section", "pid": s.pid, "error": err.Error()}, "GameOverlay")
	}
	s.section = nil
}

// frame hands a drawn frame to the DLL, or asks it to draw nothing while the overlay has nothing to show.
func (o *gameOverlay) frame(s *overlaySession, f fairy.Frame) {
	if s.closing {
		return
	}
	texture := overlayTexture{}
	if s.panel || s.view.HasHUD() {
		texture = o.frameTexture(s, f)
		if !s.panel && texture.kind != gamelink.OverlayTextureNone {
			s.view.Presented(time.Now())
			o.scheduleHUDCheck(s)
		}
	}
	s.out.setFrame(texture, f.Seq)
}

func (o *gameOverlay) frameTexture(s *overlaySession, f fairy.Frame) overlayTexture {
	sameAdapter := f.AdapterLUID.LowPart == s.surface.LUIDLow && f.AdapterLUID.HighPart == s.surface.LUIDHigh
	if !s.useSection && f.Handle != 0 && sameAdapter {
		return overlayTexture{
			kind:   gamelink.OverlayTextureKMT,
			handle: uint32(f.Handle),
			width:  uint32(f.Width),
			height: uint32(f.Height),
		}
	}
	// A frame without a handle failed to reach the shared texture; only another adapter needs the section for good.
	if !sameAdapter {
		s.useSection = true
	}
	if s.window == nil {
		// The first frame arrives inside NewWindow, before ReadFrame can be called.
		return overlayTexture{}
	}
	name, err := o.writeSection(s, f)
	if err != nil {
		if !s.sectionFail {
			s.sectionFail = true
			o.reportOutput(s, err, "write-section", map[string]any{"width": f.Width, "height": f.Height})
		}
		return overlayTexture{}
	}
	s.sectionFail = false
	return overlayTexture{
		kind: gamelink.OverlayTextureSection, section: name, width: uint32(f.Width), height: uint32(f.Height),
	}
}

// writeSection copies the frame into the shared memory the DLL reads; the header's seq is written last.
func (o *gameOverlay) writeSection(s *overlaySession, f fairy.Frame) (string, error) {
	stride := f.Width * 4
	size := gameOverlaySectionHeader + stride*f.Height
	if s.section == nil || len(s.section.Bytes()) != size {
		// Close unmaps the view even when it fails, so the section is dropped before the error is returned.
		err := s.section.Close()
		s.section = nil
		if err != nil {
			return "", fmt.Errorf("close section: %w", err)
		}
		// Numbered across sessions: the DLL may still hold the previous session's section open.
		name := fmt.Sprintf(`Local\nahida-overlay-%d-%d`, s.pid, gameOverlaySectionSeq.Add(1))
		section, err := platform.NewSharedSection(name, size)
		if err != nil {
			return "", err
		}
		s.section = section
	}
	view := s.section.Bytes()
	// The view starts on a page boundary, so the seq is aligned for an atomic store. Seq 0 tells the DLL the
	// pixels are being written, so a copy it makes meanwhile is dropped.
	seq := (*uint64)(unsafe.Pointer(&view[0]))
	atomic.StoreUint64(seq, 0)
	if err := s.window.ReadFrame(view[gameOverlaySectionHeader:]); err != nil {
		return "", fmt.Errorf("read frame: %w", err)
	}
	binary.LittleEndian.PutUint32(view[8:], uint32(f.Width))
	binary.LittleEndian.PutUint32(view[12:], uint32(f.Height))
	binary.LittleEndian.PutUint32(view[16:], uint32(stride))
	atomic.StoreUint64(seq, f.Seq)
	return s.section.Name, nil
}

// scheduleHUDCheck rebuilds the overlay shortly after a frame that shows the HUD, so the frame after its last
// notice expires asks the DLL to draw nothing.
func (o *gameOverlay) scheduleHUDCheck(s *overlaySession) {
	window := s.window
	if s.hudCheck || window == nil {
		return
	}
	s.hudCheck = true
	time.AfterFunc(gameOverlayHUDCheck, func() { window.Post(func() { s.hudCheck = false }) })
}

func (o *gameOverlay) reportOutput(s *overlaySession, err error, stage string, fields map[string]any) {
	if infra.IsCancellationError(err) || errors.Is(err, gamelink.ErrNotConnected) ||
		errors.Is(err, gamelink.ErrClosed) {
		return
	}
	if fields == nil {
		fields = map[string]any{}
	}
	fields["pid"], fields["importer"] = s.pid, s.importer
	fields["surfaceWidth"], fields["surfaceHeight"] = s.surface.Width, s.surface.Height
	fields["gameAdapter"] = fmt.Sprintf("%08x:%08x", uint32(s.surface.LUIDHigh), s.surface.LUIDLow)
	o.throttle.Report(o.opts.Log, err, "GameOverlay.Output", infra.Diagnostic{
		Severity: infra.DiagnosticWarn, Operation: "game-overlay.output", Stage: stage, Fields: fields,
	})
}

// input runs on the connection's read goroutine; the inject methods queue the input for the UI thread.
func (o *gameOverlay) input(pid uint32, in gamelink.OverlayInput) {
	s := o.target.Load()
	if s == nil || s.pid != pid {
		return
	}
	w := s.window
	x, y := float32(in.X), float32(in.Y)
	switch in.Kind {
	case gamelink.OverlayInputMove:
		w.InjectPointerMove(x, y)
	case gamelink.OverlayInputButton:
		if in.Button >= 1 && in.Button <= 5 {
			w.InjectButton(int(in.Button)-1, in.Down, x, y)
		}
	case gamelink.OverlayInputWheel:
		axis := fairy.WheelVertical
		if in.Button == 1 {
			axis = fairy.WheelHorizontal
		}
		w.InjectWheel(axis, float32(in.Delta)/120, x, y)
	case gamelink.OverlayInputKey:
		w.InjectKey(keyboard.Key(in.VK), in.Down, overlayMods(in.Mods), "")
	case gamelink.OverlayInputChar:
		w.InjectChar(rune(in.Rune))
	case gamelink.OverlayInputCaptureEnded:
		w.Post(func() {
			if o.session == s {
				o.setPanel(false, "capture-ended")
			}
		})
	}
}

func overlayMods(mods uint32) keyboard.Mods {
	var out keyboard.Mods
	if mods&gamelink.OverlayModShift != 0 {
		out |= keyboard.ModShift
	}
	if mods&gamelink.OverlayModCtrl != 0 {
		out |= keyboard.ModCtrl
	}
	if mods&gamelink.OverlayModAlt != 0 {
		out |= keyboard.ModAlt
	}
	if mods&gamelink.OverlayModWin != 0 {
		out |= keyboard.ModSuper
	}
	return out
}

func overlayCursor(c fairy.Cursor) gamelink.OverlayCursor {
	switch c {
	case fairy.CursorPointer:
		return gamelink.OverlayCursorHand
	case fairy.CursorText:
		return gamelink.OverlayCursorIBeam
	case fairy.CursorResizeEW:
		return gamelink.OverlayCursorResizeH
	case fairy.CursorResizeNS:
		return gamelink.OverlayCursorResizeV
	case fairy.CursorNotAllowed:
		return gamelink.OverlayCursorNotAllowed
	case fairy.CursorWait:
		return gamelink.OverlayCursorWait
	default:
		return gamelink.OverlayCursorArrow
	}
}

// togglePanel runs for the global shortcut, so it opens the panel only while the game has the foreground.
func (o *gameOverlay) togglePanel() {
	s := o.session
	if s == nil {
		return
	}
	if !s.panel && platform.ForegroundPID() != s.pid {
		return
	}
	o.setPanel(!s.panel, "shortcut")
}

// setPanel opens or closes the panel. While it is open the DLL keeps the game's input from the game and
// forwards it here. Closing also sends F10 when the panel changed the mod folders; reason names the close in
// the log.
func (o *gameOverlay) setPanel(open bool, reason string) {
	s := o.session
	if s == nil || open == s.panel {
		return
	}
	s.panel = open
	s.view.SetPanel(open)
	s.out.setCapture(open)
	s.window.SetFocused(open)
	if !open {
		s.window.InjectPointerLeave()
	}
	s.window.Update()
	if open {
		return
	}
	o.opts.Log.Info(map[string]any{"action": "close-panel", "reason": reason, "pid": s.pid}, "GameOverlay")
	if s.view.CloseReload() {
		s.reloadOwed = true
	}
	o.flushReload(s)
}

// flushReload sends the F10 a closed panel owes once the game has the foreground; foregroundChanged calls it
// again when the game comes back.
func (o *gameOverlay) flushReload(s *overlaySession) {
	if !s.reloadOwed || s.reloading || s.panel || o.opts.Input == nil {
		return
	}
	if platform.ForegroundPID() != s.pid {
		o.opts.Log.Info(map[string]any{"action": "reload-wait-foreground", "pid": s.pid}, "GameOverlay")
		return
	}
	s.reloadOwed, s.reloading = false, true
	go o.sendReload(o.ctx, s)
}

// sendReload presses F10 in the game, as the reload key of 3DMigoto.
func (o *gameOverlay) sendReload(ctx context.Context, s *overlaySession) {
	err := o.pressReload(ctx, s.pid)
	if ctx.Err() != nil {
		return
	}
	fairy.Go(func() {
		s.reloading = false
		s.view.ReloadSent(err)
	})
}

func (o *gameOverlay) pressReload(ctx context.Context, pid uint32) error {
	timer := time.NewTimer(gameOverlayReloadSettle)
	select {
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	case <-timer.C:
	}

	lease, err := o.opts.Input.AcquireForeground(ctx, platform.WindowTarget{PID: pid})
	if err != nil {
		return o.reportReload(err, pid, "acquire-foreground")
	}
	defer func() { _ = lease.Close() }()
	deadline := time.Now().Add(gameOverlayModifierWait)
	for {
		pressed, err := lease.PressedKeys(gameOverlayReloadModifiers)
		if err != nil {
			return o.reportReload(err, pid, "read-modifiers")
		}
		if len(pressed) == 0 {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("modifier keys held: %s", strings.Join(pressed, ", "))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(gameOverlayModifierPoll):
		}
	}
	// Input logs the failures of SendKeys itself.
	_, err = lease.SendKeys(ctx, []string{gameOverlayReloadKey})
	return err
}

func (o *gameOverlay) reportReload(err error, pid uint32, stage string) error {
	if infra.IsCancellationError(err) || errors.Is(err, platform.ErrWindowNotForeground) {
		return err
	}
	return infra.ReportError(o.opts.Log, err, "GameOverlay", infra.Diagnostic{
		Severity: infra.DiagnosticWarn, Operation: "game-overlay.reload", Stage: stage,
		Fields: map[string]any{"pid": pid},
	})
}

// changeShortcut checks a shortcut recorded in the settings. While the overlay's game has the foreground it
// registers the new chord before releasing the old one; otherwise it only checks that no other program holds it.
func (o *gameOverlay) changeShortcut(chord keyboard.Chord) error {
	if chord.Key == 0 {
		o.unregisterShortcut()
		o.hotkeyGen.Add(1)
		o.hotkey = ""
		return nil
	}
	// RegisterHotKey refuses a chord this process already holds, as it would one held by another program.
	if chord.String() == o.shortcutSet {
		o.hotkeyGen.Add(1)
		o.hotkey, o.shortcutFailed = chord.String(), ""
		return nil
	}
	id, err := shortcut.Register(chord, o.togglePanel)
	if err != nil {
		return err
	}
	o.hotkeyGen.Add(1)
	o.hotkey, o.shortcutFailed = chord.String(), ""
	if !o.shortcutWanted() {
		shortcut.Unregister(id)
		return nil
	}
	o.unregisterShortcut()
	o.shortcutID, o.shortcutSet = id, chord.String()
	return nil
}

func (o *gameOverlay) shortcutWanted() bool {
	s := o.session
	return s != nil && (!o.foregroundKnown || o.foregroundPID == s.pid)
}

func (o *gameOverlay) syncShortcut() {
	if o.shortcutWanted() {
		o.registerShortcut()
	} else {
		o.unregisterShortcut()
	}
}

// registerShortcut registers the stored chord for the overlay's game unless it is already registered or
// another program held it on the last attempt.
func (o *gameOverlay) registerShortcut() {
	chord, err := keyboard.ParseChord(o.hotkey)
	if err != nil {
		// A cleared shortcut is stored empty.
		o.unregisterShortcut()
		return
	}
	if chord.String() == o.shortcutSet || chord.String() == o.shortcutFailed {
		return
	}
	o.unregisterShortcut()
	id, err := shortcut.Register(chord, o.togglePanel)
	if errors.Is(err, shortcut.ErrTaken) {
		o.shortcutFailed = chord.String()
		o.opts.Shell.GameOverlayShortcutTaken(chord.String())
		return
	}
	if err != nil {
		_ = infra.ReportError(o.opts.Log, err, "GameOverlay", infra.Diagnostic{
			Operation: "register-shortcut", Fields: map[string]any{"chord": chord.String()},
		})
		return
	}
	o.shortcutID, o.shortcutSet = id, chord.String()
}

func (o *gameOverlay) unregisterShortcut() {
	if o.shortcutSet == "" {
		return
	}
	shortcut.Unregister(o.shortcutID)
	o.shortcutID, o.shortcutSet = 0, ""
}
