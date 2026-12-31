package app

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/shortcut"

	"nahida.live/desktop/internal/agent"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/tools"
	"nahida.live/desktop/internal/ui"
)

// gameOverlaySectionHeader is the size of the shared-memory header: u64 seq, u32 width, height, stride.
const gameOverlaySectionHeader = 20

var gameOverlaySectionSeq atomic.Uint64

type settingReader interface {
	Get(ctx context.Context, key string) (any, error)
	GetUIScale(ctx context.Context) (float32, error)
}

type gameLinks interface {
	States() []gamelink.State
	Subscribe(gamelink.Subscriber) func()
	RequestSession(ctx context.Context, id gamelink.SessionID, msg gamelink.Message) (gamelink.Message, error)
	SendSession(ctx context.Context, id gamelink.SessionID, msg gamelink.Message) error
}

type gameOverlayInput interface {
	SendKeys(context.Context, platform.KeyRequest) (platform.KeyResult, error)
}

type gameOverlayOptions struct {
	UI       *ui.App
	Settings settingReader
	Links    gameLinks
	Input    gameOverlayInput
	Log      *infra.Log
	Font     string
	// Ready waits until the registered games can be read.
	Ready func(context.Context) error
	// OpenApp shows the main window.
	OpenApp   func()
	OpenAgent func(agent.AgentScope, string)
}

// gameOverlay draws the overlay inside a running game through the desktop channel of the forked 3DMigoto DLL:
// a headless window renders it into a shared texture that the DLL composites at Present, and the DLL forwards
// the game window's input while the panel is open. It follows the first linked game whose DLL reports the overlay
// capability. Window and session state belongs to the UI thread.
type gameOverlay struct {
	opts           gameOverlayOptions
	ctx            context.Context
	cancel         context.CancelFunc
	unsubscribe    func()
	workers        sync.WaitGroup
	foregroundDone <-chan struct{}
	followThrottle infra.DiagnosticThrottle
	outputThrottle infra.DiagnosticThrottle
	wake           chan struct{}

	settingsReady bool
	modManager    bool
	zoom          float32
	surfaces      map[uint32]overlaySurface
	session       *overlaySession
	retiring      map[gamelink.SessionID]bool
	// A failed window creation is retried when the game reconnects or all overlay features are turned off.
	failedSession gamelink.SessionID
	// target is the session that receives input from the connections' read goroutines.
	target atomic.Pointer[overlaySession]

	reloadOnClose       bool
	notices             bool
	toggleChangeNotices bool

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
	foreground      func() uint32
}

type overlaySurface struct {
	session gamelink.SessionID
	surface gamelink.OverlaySurface
}

// The session ID and window are immutable once published to the input goroutine.
type overlaySession struct {
	id           gamelink.SessionID
	importer     string
	capabilities gamelink.Capability
	surface      gamelink.OverlaySurface
	window       *fairy.Window
	view         *ui.GameOverlay
	out          *overlayOutput
	closing      bool
	panel        bool
	rendering    bool
	// textureAccepted is set once the DLL accepted the frame published after the HUD notice changed, so a notice
	// queued while the game is minimized does not expire before the game presents it.
	textureAccepted bool
	// hudVersion names the frame that carries the current HUD notices; only its acceptance starts their time.
	hudVersion      uint64
	hudTimer        *time.Timer
	captureReleased <-chan struct{}
	// A native manual reload can run with the panel open. An owed F10 waits for the game to regain focus.
	reloadOwed    bool
	reloadNowOwed bool
	reload        *overlayReload
	// releaseWatch is the capture release a closed panel waits for after the DLL did not acknowledge it in time;
	// the release then sends the owed F10 without another foreground change. releaseWatchStop ends that wait when
	// the panel reopens or the session ends.
	releaseWatch     <-chan struct{}
	releaseWatchStop chan struct{}

	// useSection sends the pixels through shared memory, for a desktop whose device is on another adapter than
	// the game's.
	useSection  bool
	section     *platform.SharedSection
	sectionFail bool // the last section frame failed; reported once until one succeeds
}

func newGameOverlay(opts gameOverlayOptions) *gameOverlay {
	return &gameOverlay{
		opts: opts, wake: make(chan struct{}, 1), surfaces: map[uint32]overlaySurface{},
		retiring: map[gamelink.SessionID]bool{}, reloadOnClose: true, notices: true, zoom: 1,
	}
}

// Start subscribes to link and setting changes until ctx ends.
func (o *gameOverlay) Start(ctx context.Context, events *ui.Events) {
	ctx, o.cancel = context.WithCancel(ctx)
	o.ctx = ctx
	o.opts.UI.UseGameOverlayShortcut(o.changeShortcut)
	events.On("setting:update", func(data []any) {
		if len(data) == 0 {
			return
		}
		payload, _ := data[0].(map[string]any)
		key, _ := payload["key"].(string)
		switch key {
		case setting.KeyGeneralGameOverlayModManager, setting.KeyGeneralGameOverlayHotkey,
			setting.KeyGeneralGameOverlayReloadOnClose, setting.KeyGeneralGameOverlayNotices,
			setting.KeyGeneralGameOverlayToggleChangeNotices:
			o.refresh()
		}
	})
	// These forward changes to whichever session runs.
	events.On("mod:update-mods", func([]any) { o.withView((*ui.GameOverlay).ModsChanged) })
	events.On(gamelink.EventToggleLocks, func([]any) { o.reconcile() })
	events.On("mod:update-game", func([]any) { o.withView((*ui.GameOverlay).ModsChanged) })
	events.On(mod.EventClassificationsChanged, func([]any) { o.withView((*ui.GameOverlay).ClassificationsChanged) })
	events.On(mod.EventExpandedGroupsChanged, func([]any) { o.withView((*ui.GameOverlay).ModsChanged) })
	events.On(mod.EventPresetsChanged, func([]any) { o.withView((*ui.GameOverlay).PresetsChanged) })
	events.On(mod.EventTogglePresetsChanged, func([]any) { o.withView((*ui.GameOverlay).TogglePresetsChanged) })
	events.On("download:completed", func(data []any) {
		name := downloadName(data)
		o.withView(func(view *ui.GameOverlay) { view.Downloaded(name) })
	})
	events.On("tools:bisectState", func(data []any) {
		if len(data) == 0 {
			return
		}
		if snapshot, ok := data[0].(tools.BisectSnapshot); ok {
			o.withView(func(view *ui.GameOverlay) { view.BisectChanged(snapshot) })
		}
	})
	if o.opts.Links != nil {
		o.unsubscribe = o.opts.Links.Subscribe(gamelink.Subscriber{
			OnMessage: o.linkMessage,
			OnChange:  func() { fairy.GoQuiet(o.reconcile) },
		})
	}
	// The shortcut is registered only while the game has the foreground, so other programs get the chord.
	done, err := platform.WatchForeground(ctx, func(pid uint32) {
		fairy.GoQuiet(func() {
			if ctx.Err() == nil {
				o.foregroundChanged(pid)
			}
		})
	})
	if err != nil {
		_ = infra.ReportError(o.opts.Log, err, "GameOverlay", infra.Diagnostic{
			Severity: infra.DiagnosticWarn, Operation: "watch-foreground",
		})
	}
	o.foregroundDone = done
	o.workers.Go(func() { o.follow(ctx) })
}

// Stop cancels the overlay and releases its windows on the UI thread.
func (o *gameOverlay) Stop() {
	if o.cancel == nil {
		return
	}
	o.cancel()
	o.cancel = nil
	if o.unsubscribe != nil {
		o.unsubscribe()
	}
	if o.session != nil {
		o.end()
	}
}

func (o *gameOverlay) wait() {
	o.workers.Wait()
	<-o.foregroundDone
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
func (o *gameOverlay) linkMessage(_ string, id gamelink.SessionID, msg gamelink.Message) {
	if o.ctx.Err() != nil {
		return
	}
	switch m := msg.(type) {
	case gamelink.Event:
		switch m.Kind {
		case gamelink.EventReloaded:
			fairy.GoQuiet(func() {
				if s := o.session; s != nil && s.id == id {
					o.gameReloaded(s, m.ReceiveSequence)
				}
			})
		case gamelink.EventToggleLockBlocked:
			fairy.GoQuiet(func() {
				if s := o.session; s != nil && s.id == id {
					s.view.ToggleLockBlocked()
				}
			})
		case gamelink.EventShutdown, gamelink.EventTrialEnded, gamelink.EventQueueOverflow,
			gamelink.EventHuntingChanged, gamelink.EventAnalysisChanged:
		}
	case gamelink.VarChanged:
		fairy.GoQuiet(func() {
			if s := o.session; s != nil && s.id == id {
				s.view.VarChanged(m)
			}
		})
	case gamelink.OverlaySurface:
		fairy.GoQuiet(func() { o.surfaceChanged(id, m) })
	case gamelink.OverlayInput:
		o.input(id, m)
	}
}

func (o *gameOverlay) refresh() {
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

type gameOverlayState struct {
	zoom                float32
	modManager          bool
	hotkey              string
	reloadOnClose       bool
	notices             bool
	toggleChangeNotices bool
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
		o.followThrottle.Report(o.opts.Log, err, "GameOverlay.Follow", infra.Diagnostic{
			Severity: infra.DiagnosticWarn, Operation: "read-overlay-settings", Stage: "read",
		})
		if err == nil && (first || state != last) {
			first, last = false, state
			fairy.GoQuiet(func() { o.apply(state, gen) })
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
		setting.KeyGeneralGameOverlayModManager:          &state.modManager,
		setting.KeyGeneralGameOverlayHotkey:              &state.hotkey,
		setting.KeyGeneralGameOverlayReloadOnClose:       &state.reloadOnClose,
		setting.KeyGeneralGameOverlayNotices:             &state.notices,
		setting.KeyGeneralGameOverlayToggleChangeNotices: &state.toggleChangeNotices,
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
	zoom, err := o.opts.Settings.GetUIScale(ctx)
	state.zoom = zoom
	return state, err
}

func (o *gameOverlay) apply(state gameOverlayState, gen uint64) {
	if o.ctx.Err() != nil {
		return
	}
	o.settingsReady = true
	o.setZoom(state.zoom)
	if gen == o.hotkeyGen.Load() {
		o.hotkey = state.hotkey
	}
	o.modManager, o.reloadOnClose, o.notices = state.modManager, state.reloadOnClose, state.notices
	o.toggleChangeNotices = state.toggleChangeNotices
	if !o.modManager {
		o.shortcutFailed = ""
	}
	if s := o.session; s != nil && (o.modManager || o.notices) {
		s.view.SetSettings(o.reloadOnClose, o.notices, o.toggleChangeNotices)
		if !o.modManager && s.panel {
			o.setPanel(false, "disabled")
		} else {
			o.updateView(s)
		}
	}
	o.reconcile()
}

func (o *gameOverlay) setZoom(zoom float32) {
	o.zoom = zoom
	if s := o.session; s != nil {
		s.window.SetZoom(zoom)
	}
}

func (o *gameOverlay) surfaceChanged(id gamelink.SessionID, surface gamelink.OverlaySurface) {
	if o.ctx.Err() != nil || o.surfaces[id.PID].session.Generation > id.Generation {
		return
	}
	o.surfaces[id.PID] = overlaySurface{id, surface}
	if s := o.session; s != nil && s.id == id && surface.Width != 0 && surface.Height != 0 {
		old := s.surface
		s.surface = surface
		s.out.resetTexture(old.Width != surface.Width || old.Height != surface.Height ||
			old.LUIDLow != surface.LUIDLow || old.LUIDHigh != surface.LUIDHigh)
		if s.rendering {
			s.window.SetHeadlessSize(int(surface.Width), int(surface.Height), surface.DPI)
		}
	}
	o.reconcile()
}

// reconcile starts the overlay for a game that can draw it and ends the one whose game can no longer.
func (o *gameOverlay) reconcile() {
	if o.ctx.Err() != nil {
		return
	}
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
	// Surface events can arrive before the handshake publishes the connected state.
	for pid, observed := range o.surfaces {
		if !present[pid] || linked[pid].Session.Generation > observed.session.Generation {
			delete(o.surfaces, pid)
		}
	}
	active := o.modManager || o.notices
	if !active || linked[o.failedSession.PID].Session != o.failedSession {
		o.failedSession = gamelink.SessionID{}
	}

	if s := o.session; s != nil {
		observed := o.surfaces[s.id.PID]
		state := linked[s.id.PID]
		if !active || state.Session != s.id || observed.session != s.id ||
			observed.surface.Width == 0 || observed.surface.Height == 0 {
			o.end()
		} else if s.view.SetLink(state, true) {
			o.updateView(s)
		}
	}
	if o.session == nil && o.settingsReady && active {
		pids := make([]uint32, 0, len(o.surfaces))
		for pid, observed := range o.surfaces {
			if state, ok := linked[pid]; ok && state.Session == observed.session && state.Session != o.failedSession &&
				!o.retiring[state.Session] && observed.surface.Width != 0 && observed.surface.Height != 0 {
				pids = append(pids, pid)
			}
		}
		if len(pids) > 0 {
			pid := slices.Min(pids)
			o.begin(linked[pid], o.surfaces[pid].surface)
		}
	}
	o.syncShortcut()
}

func overlayCapable(state gamelink.State) bool {
	return state.Status == gamelink.StatusConnected && state.Info.RenderAPI == gamelink.RenderD3D11 &&
		state.Info.Capabilities&gamelink.CapabilityOverlay != 0
}

func (o *gameOverlay) begin(state gamelink.State, surface gamelink.OverlaySurface) {
	s := &overlaySession{
		id: state.Session, importer: state.Importer, capabilities: state.Info.Capabilities, surface: surface,
	}
	s.view = o.opts.UI.NewGameOverlay(ui.GameOverlayOptions{
		ClosePanel:       func() { o.setPanel(false, "panel") },
		OpenApp:          o.opts.OpenApp,
		OpenAgent:        o.opts.OpenAgent,
		RequestFrame:     func() { o.requestFrame(s) },
		RequestReload:    func() { o.requestReload(s) },
		RequestReloadNow: func() { o.requestReloadNow(s) },
		Request: func(ctx context.Context, msg gamelink.Message) (gamelink.Message, error) {
			if o.opts.Links == nil {
				return nil, gamelink.ErrNotConnected
			}
			return o.opts.Links.RequestSession(ctx, s.id, msg)
		},
	})
	s.view.SetSettings(o.reloadOnClose, o.notices, o.toggleChangeNotices)
	s.out = newOverlayOutput(o.opts.Links, s.id, func(err error, stage string, fields map[string]any) {
		s.window.PostQuiet(func() { o.reportOutput(s, err, stage, fields) })
	}, func() {
		s.window.PostQuiet(func() {
			if o.session == s && !s.useSection {
				s.useSection = true
				s.window.Update()
			}
		})
	}, func(version uint64) {
		s.window.PostQuiet(func() { o.onTextureAccepted(s, version) })
	})

	window, err := fairy.NewWindow(fairy.Options{
		Title:    "Nahida Overlay",
		Headless: true,
		Width:    1,
		Height:   1,
		Zoom:     o.zoom,
		Font:     o.opts.Font,
		View:     s.view.View,
		OnKey:    s.view.OnKey,
		OnClose:  func() bool { return s.closing },
		OnFrame:  func(f fairy.Frame) { o.frame(s, f) },
		OnCursor: func(c fairy.Cursor) { s.out.setCursor(overlayCursor(c)) },
	})
	if err != nil {
		s.view.Close()
		o.failedSession = s.id
		_ = infra.ReportError(o.opts.Log, err, "GameOverlay", infra.Diagnostic{
			Operation: "create-window", Fields: map[string]any{"pid": s.id.PID, "importer": s.importer},
		})
		return
	}
	s.window = window
	window.SetHeadlessSize(0, 0, surface.DPI)
	o.session = s
	s.view.SetWindow(window)
	s.view.SetGame(ui.GameOverlayTarget{PID: s.id.PID, Importer: s.importer, ExePath: state.Info.ExePath})
	s.view.SetLink(state, true)
	o.initSessionLink(s)
	o.workers.Go(func() {
		s.out.run(o.ctx)
		select {
		case <-s.out.finishing:
		case <-o.ctx.Done():
		}
		fairy.GoQuiet(func() {
			delete(o.retiring, s.id)
			if o.session != s {
				o.reconcile()
			}
		})
	})
}

func (o *gameOverlay) end() {
	s := o.session
	o.session = nil
	o.target.Store(nil)
	o.unregisterShortcut()
	o.shortcutFailed = ""
	s.closing = true
	o.stopReleaseWatch(s)
	if s.reload != nil {
		s.reload.cancel()
	}
	if s.hudTimer != nil {
		s.hudTimer.Stop()
	}
	s.view.Close()
	o.workers.Go(s.view.Wait)
	o.retiring[s.id] = true
	s.out.finish()
	s.window.Close()
	if err := s.section.Close(); err != nil {
		_ = infra.ReportError(o.opts.Log, err, "GameOverlay", infra.Diagnostic{
			Severity: infra.DiagnosticWarn, Operation: "close-section", Fields: map[string]any{"pid": s.id.PID},
		})
	}
	s.section = nil
}

// stopReleaseWatch ends a wait for the capture release of a closed panel when the panel reopens or the session
// ends; the next close starts its own wait.
func (o *gameOverlay) stopReleaseWatch(s *overlaySession) {
	if s.releaseWatchStop != nil {
		close(s.releaseWatchStop)
		s.releaseWatchStop = nil
	}
	s.releaseWatch = nil
}

func (o *gameOverlay) updateView(s *overlaySession) {
	active := s.panel || s.view.HasHUD()
	if active != s.rendering {
		s.rendering = active
		if active {
			s.window.SetHeadlessSize(int(s.surface.Width), int(s.surface.Height), s.surface.DPI)
		} else {
			s.out.setFrame(overlayTexture{}, 0, s.hudVersion)
			s.window.SetHeadlessSize(0, 0, 0)
		}
	}
	if active {
		s.window.Update()
	}
}

// requestFrame redraws the overlay after a HUD notice changed. The next frame carries a new version, so only the
// DLL accepting that frame starts the notices' time; a minimized game does not present the overlay until it
// returns.
func (o *gameOverlay) requestFrame(s *overlaySession) {
	if !s.panel {
		s.textureAccepted = false
		s.hudVersion++
	}
	o.updateView(s)
}

// onTextureAccepted starts the HUD notices' time once the DLL accepts the frame carrying them, so a notice queued
// while the game was minimized still shows for its full time.
func (o *gameOverlay) onTextureAccepted(s *overlaySession, version uint64) {
	if o.session != s || version != s.hudVersion {
		return
	}
	s.textureAccepted = true
	o.updateView(s)
}

func (o *gameOverlay) frame(s *overlaySession, f fairy.Frame) {
	if s.closing || !s.rendering {
		return
	}
	if !s.panel && !s.view.HasHUD() {
		o.updateView(s)
		return
	}
	if f.Width != int(s.surface.Width) || f.Height != int(s.surface.Height) {
		return
	}
	texture := o.frameTexture(s, f)
	if !s.panel && texture.kind != gamelink.OverlayTextureNone && s.textureAccepted {
		o.scheduleHUDCheck(s, s.view.Presented(time.Now()))
	}
	s.out.setFrame(texture, f.Seq, s.hudVersion)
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
		name := fmt.Sprintf(`Local\nahida-overlay-%d-%d`, s.id.PID, gameOverlaySectionSeq.Add(1))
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

func (o *gameOverlay) scheduleHUDCheck(s *overlaySession, delay time.Duration) {
	if s.hudTimer != nil {
		return
	}
	s.hudTimer = time.AfterFunc(delay, func() {
		s.window.PostQuiet(func() {
			if o.session == s {
				s.hudTimer = nil
				o.updateView(s)
			}
		})
	})
}

func (o *gameOverlay) reportOutput(s *overlaySession, err error, stage string, fields map[string]any) {
	if infra.IsCancellationError(err) || errors.Is(err, gamelink.ErrNotConnected) ||
		errors.Is(err, gamelink.ErrClosed) {
		return
	}
	if fields == nil {
		fields = map[string]any{}
	}
	fields["pid"], fields["importer"] = s.id.PID, s.importer
	fields["surfaceWidth"], fields["surfaceHeight"] = s.surface.Width, s.surface.Height
	fields["gameAdapter"] = fmt.Sprintf("%08x:%08x", uint32(s.surface.LUIDHigh), s.surface.LUIDLow)
	o.outputThrottle.Report(o.opts.Log, err, "GameOverlay.Output", infra.Diagnostic{
		Severity: infra.DiagnosticWarn, Operation: "game-overlay.output", Stage: stage, Fields: fields,
	})
}

// input runs on the connection's read goroutine; the inject methods queue the input for the UI thread.
func (o *gameOverlay) input(id gamelink.SessionID, in gamelink.OverlayInput) {
	s := o.target.Load()
	if s == nil || s.id != id {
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

func (o *gameOverlay) currentForegroundPID() uint32 {
	if o.foreground != nil {
		return o.foreground()
	}
	return platform.ForegroundPID()
}

// togglePanel runs for the global shortcut, so it opens the panel only while the game has the foreground.
func (o *gameOverlay) togglePanel() {
	if !o.canTogglePanel() {
		return
	}
	o.setPanel(!o.session.panel, "shortcut")
}

func (o *gameOverlay) canTogglePanel() bool {
	s := o.session
	if s == nil {
		return false
	}
	if s.panel {
		return true
	}
	return o.modManager && o.currentForegroundPID() == s.id.PID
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
	if open {
		o.stopReleaseWatch(s)
		if s.reload != nil && !o.canNativeReload(s) {
			s.reload.cancel()
			if !s.reload.sent.Load() {
				s.reloadOwed = true
				s.view.CancelReload()
			}
			s.reload = nil
		}
		o.updateView(s)
		s.window.SetFocused(true)
		o.target.Store(s)
		s.out.setCapture(true)
		return
	}
	o.target.Store(nil)
	s.captureReleased = s.out.setCapture(false)
	s.window.SetFocused(false)
	s.window.InjectPointerLeave()
	o.opts.Log.Info(map[string]any{"action": "close-panel", "reason": reason, "pid": s.id.PID}, "GameOverlay")
	o.updateView(s)
	o.requestReload(s)
}
