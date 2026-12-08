package app

import (
	"context"
	"testing"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/ui"
)

type staticGameLinks struct {
	states []gamelink.State
}

func (l staticGameLinks) States() []gamelink.State             { return l.states }
func (l staticGameLinks) Subscribe(gamelink.Subscriber) func() { return func() {} }

func (l staticGameLinks) RequestSession(
	context.Context,
	gamelink.SessionID,
	gamelink.Message,
) (gamelink.Message, error) {
	return nil, gamelink.ErrNotConnected
}
func (l staticGameLinks) SendSession(context.Context, gamelink.SessionID, gamelink.Message) error {
	return gamelink.ErrNotConnected
}

func TestGameOverlayShortcutWantedRequiresModManager(t *testing.T) {
	t.Parallel()

	session := &overlaySession{id: gamelink.SessionID{PID: 42, Generation: 1}}
	tests := []struct {
		name            string
		modManager      bool
		session         *overlaySession
		foregroundKnown bool
		foregroundPID   uint32
		want            bool
	}{
		{
			name:            "disabled with active foreground session",
			modManager:      false,
			session:         session,
			foregroundKnown: true,
			foregroundPID:   42,
			want:            false,
		},
		{
			name:            "enabled without session",
			modManager:      true,
			session:         nil,
			foregroundKnown: true,
			foregroundPID:   42,
			want:            false,
		},
		{
			name:            "enabled with background game",
			modManager:      true,
			session:         session,
			foregroundKnown: true,
			foregroundPID:   99,
			want:            false,
		},
		{
			name:            "enabled with foreground game",
			modManager:      true,
			session:         session,
			foregroundKnown: true,
			foregroundPID:   42,
			want:            true,
		},
		{
			name:            "enabled before foreground known",
			modManager:      true,
			session:         session,
			foregroundKnown: false,
			want:            true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			o := &gameOverlay{
				modManager:      tt.modManager,
				session:         tt.session,
				foregroundKnown: tt.foregroundKnown,
				foregroundPID:   tt.foregroundPID,
			}
			if got := o.shortcutWanted(); got != tt.want {
				t.Fatalf("shortcutWanted() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGameOverlayCanTogglePanel(t *testing.T) {
	t.Parallel()

	closedSession := &overlaySession{id: gamelink.SessionID{PID: 42, Generation: 1}}
	openSession := &overlaySession{id: gamelink.SessionID{PID: 42, Generation: 1}, panel: true}
	tests := []struct {
		name          string
		modManager    bool
		session       *overlaySession
		foregroundPID uint32
		want          bool
	}{
		{
			name:          "without session",
			modManager:    true,
			session:       nil,
			foregroundPID: 42,
			want:          false,
		},
		{
			name:          "modManager disabled with foreground game",
			modManager:    false,
			session:       closedSession,
			foregroundPID: 42,
			want:          false,
		},
		{
			name:          "modManager enabled with background game",
			modManager:    true,
			session:       closedSession,
			foregroundPID: 99,
			want:          false,
		},
		{
			name:          "modManager enabled with foreground game",
			modManager:    true,
			session:       closedSession,
			foregroundPID: 42,
			want:          true,
		},
		{
			name:          "open panel closes even while modManager disabled",
			modManager:    false,
			session:       openSession,
			foregroundPID: 99,
			want:          true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			o := &gameOverlay{
				session:    tt.session,
				modManager: tt.modManager,
				foreground: func() uint32 { return tt.foregroundPID },
			}
			if got := o.canTogglePanel(); got != tt.want {
				t.Fatalf("canTogglePanel() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGameOverlayCanNativeReload(t *testing.T) {
	t.Parallel()

	o := &gameOverlay{opts: gameOverlayOptions{Links: staticGameLinks{}}}
	withCap := &overlaySession{capabilities: gamelink.CapabilityReload}
	withoutCap := &overlaySession{capabilities: gamelink.CapabilityVars | gamelink.CapabilityOverlay}

	if !o.canNativeReload(withCap) {
		t.Fatal("expected canNativeReload true when CapabilityReload is advertised")
	}
	if o.canNativeReload(withoutCap) {
		t.Fatal("expected canNativeReload false without CapabilityReload")
	}
	if o.canNativeReload(nil) {
		t.Fatal("expected canNativeReload false for nil session")
	}
}

func TestGameOverlayNativeReloadWaitsForItsCompletion(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	view := (&ui.Shell{}).NewGameOverlay(ui.GameOverlayOptions{})
	t.Cleanup(view.Close)
	view.SetLink(gamelink.State{
		Status: gamelink.StatusConnected,
		Info:   gamelink.HelloReply{Capabilities: gamelink.CapabilityVars | gamelink.CapabilityReload},
	}, true)
	reload := &overlayReload{cancel: cancel, native: &nativeOverlayReload{}}
	session := &overlaySession{view: view, reload: reload}
	overlay := &gameOverlay{session: session}

	// A reload may have completed in the same Present before the DLL queued this request.
	overlay.gameReloaded(session, 1)
	overlay.nativeReloadAcknowledged(session, reload, gamelink.ReloadQueued{Frame: 15, ReceiveSequence: 2}, nil)
	if session.reload != reload || ctx.Err() != nil {
		t.Fatal("the queued request was cleared by an earlier reload")
	}

	overlay.gameReloaded(session, 3)
	if session.reload != nil || ctx.Err() == nil {
		t.Fatal("the matching completion did not release the reload")
	}
}

func TestGameOverlayRejectedNativeReloadStaysPending(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	view := (&ui.Shell{}).NewGameOverlay(ui.GameOverlayOptions{})
	t.Cleanup(view.Close)
	view.BeginNativeReload()
	reload := &overlayReload{cancel: cancel, native: &nativeOverlayReload{}}
	session := &overlaySession{view: view, reload: reload, panel: true}
	overlay := &gameOverlay{session: session}

	overlay.nativeReloadAcknowledged(session, reload, gamelink.ReloadQueued{}, &gamelink.RemoteError{
		Code: gamelink.ErrorBusy,
	})
	if session.reload != nil || ctx.Err() == nil {
		t.Fatal("the rejected reload stayed in flight")
	}
	if !view.CloseReload() {
		t.Fatal("closing the panel cannot retry the unapplied change")
	}
}

func TestGameOverlayReconcileKeepsSessionWhenModManagerDisabled(t *testing.T) {
	t.Parallel()

	id := gamelink.SessionID{PID: 42, Generation: 1}
	state := gamelink.State{
		PID:      42,
		Session:  id,
		Importer: "GIMI",
		Status:   gamelink.StatusConnected,
		Info: gamelink.HelloReply{
			RenderAPI:    gamelink.RenderD3D11,
			Capabilities: gamelink.CapabilityOverlay,
		},
	}
	surface := gamelink.OverlaySurface{Width: 1920, Height: 1080}

	o := newGameOverlay(gameOverlayOptions{Links: staticGameLinks{states: []gamelink.State{state}}})
	o.ctx = t.Context()
	o.settingsReady = true
	o.modManager = false
	o.hotkey = "Ctrl+Shift+F12"
	o.surfaces[id.PID] = overlaySurface{session: id, surface: surface}
	s := &overlaySession{
		id:      id,
		surface: surface,
		view:    (&ui.Shell{}).NewGameOverlay(ui.GameOverlayOptions{}),
	}
	o.session = s

	o.reconcile()
	if o.session != s {
		t.Fatal("reconcile ended the overlay session while modManager is disabled")
	}
	if o.shortcutSet != "" {
		t.Fatalf("reconcile registered shortcut %q while modManager is disabled", o.shortcutSet)
	}
}

func TestGameOverlayReconcileWaitsForSettingsBeforeBegin(t *testing.T) {
	t.Parallel()

	id := gamelink.SessionID{PID: 42, Generation: 1}
	state := gamelink.State{
		PID:      42,
		Session:  id,
		Importer: "GIMI",
		Status:   gamelink.StatusConnected,
		Info: gamelink.HelloReply{
			RenderAPI:    gamelink.RenderD3D11,
			Capabilities: gamelink.CapabilityOverlay,
		},
	}

	o := newGameOverlay(gameOverlayOptions{Links: staticGameLinks{states: []gamelink.State{state}}})
	o.ctx = t.Context()
	o.surfaces[id.PID] = overlaySurface{session: id, surface: gamelink.OverlaySurface{Width: 1920, Height: 1080}}

	o.reconcile()
	if o.session != nil {
		t.Fatal("reconcile started an overlay session before settings were read")
	}
	if _, ok := o.surfaces[id.PID]; !ok {
		t.Fatal("reconcile dropped the observed surface while waiting for settings")
	}
}

func TestGameOverlayReconcileSkipsSessionWhenAllFeaturesDisabled(t *testing.T) {
	t.Parallel()

	id := gamelink.SessionID{PID: 42, Generation: 1}
	state := gamelink.State{
		PID:      42,
		Session:  id,
		Importer: "GIMI",
		Status:   gamelink.StatusConnected,
		Info: gamelink.HelloReply{
			RenderAPI:    gamelink.RenderD3D11,
			Capabilities: gamelink.CapabilityOverlay,
		},
	}

	o := newGameOverlay(gameOverlayOptions{Links: staticGameLinks{states: []gamelink.State{state}}})
	o.ctx = t.Context()
	o.settingsReady = true
	o.modManager = false
	o.notices = false
	o.failedSession = id
	o.surfaces[id.PID] = overlaySurface{session: id, surface: gamelink.OverlaySurface{Width: 1920, Height: 1080}}

	o.reconcile()
	if o.failedSession != (gamelink.SessionID{}) {
		t.Fatalf("reconcile kept failedSession %+v while all overlay features are disabled", o.failedSession)
	}
	if o.session != nil {
		t.Fatal("reconcile started an overlay session while all overlay features are disabled")
	}
	if _, ok := o.surfaces[id.PID]; !ok {
		t.Fatal("reconcile dropped the observed surface while all overlay features are disabled")
	}
}
