package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/ui"
)

const (
	// The DLL gives input back through the game's window thread after acknowledging the capture release.
	gameOverlayReloadSettle = 200 * time.Millisecond
	// gameOverlayModifierWait bounds the wait for the modifiers of the panel shortcut to be released, since
	// 3DMigoto ignores F10 pressed with them.
	gameOverlayModifierWait = 2 * time.Second
	gameOverlayModifierPoll = 25 * time.Millisecond
	gameOverlayReloadKey    = "vk_f10"
)

var gameOverlayReloadModifiers = []string{"ctrl", "alt", "shift", "win"}

type overlayReload struct {
	cancel context.CancelFunc
	sent   atomic.Bool
}

func (o *gameOverlay) requestReload(s *overlaySession) {
	if s.view.CloseReload() {
		s.reloadOwed = true
	}
	o.flushReload(s)
}

// flushReload sends the F10 a closed panel owes once the game has the foreground.
func (o *gameOverlay) flushReload(s *overlaySession) {
	if !s.reloadOwed || s.reload != nil || s.panel || o.opts.Input == nil {
		return
	}
	if platform.ForegroundPID() != s.id.PID {
		o.opts.Log.Info(map[string]any{"action": "reload-wait-foreground", "pid": s.id.PID}, "GameOverlay")
		return
	}
	snapshot := s.view.ReloadSnapshot()
	if snapshot == nil {
		return
	}
	ctx, cancel := context.WithCancel(o.ctx)
	reload := &overlayReload{cancel: cancel}
	s.reloadOwed, s.reload = false, reload
	released := s.captureReleased
	o.workers.Go(func() { o.sendReload(ctx, s, reload, released, snapshot) })
}

func (o *gameOverlay) sendReload(
	ctx context.Context, s *overlaySession, reload *overlayReload, released <-chan struct{},
	snapshot func(context.Context) ui.OverlayToggleSnapshot,
) {
	select {
	case <-ctx.Done():
		return
	case <-released:
	}
	snapshotCtx, cancel := context.WithTimeout(ctx, gameOverlayRequestTimeout)
	overrides := snapshot(snapshotCtx)
	cancel()
	err := o.pressReload(ctx, s.id.PID, func() error {
		armed := make(chan struct{})
		fairy.GoQuiet(func() {
			if o.session == s && s.reload == reload && ctx.Err() == nil {
				s.view.PrepareReload(overrides)
				close(armed)
			}
		})
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-armed:
		}
		if !slices.ContainsFunc(o.opts.Links.States(), func(state gamelink.State) bool {
			return state.Session == s.id
		}) {
			return gamelink.ErrNotConnected
		}
		return nil
	})
	if err == nil {
		reload.sent.Store(true)
	}
	fairy.GoQuiet(func() {
		if o.session != s || s.reload != reload || ctx.Err() != nil {
			return
		}
		reload.cancel()
		s.reload = nil
		if errors.Is(err, platform.ErrWindowNotForeground) {
			s.view.CancelReload()
			s.reloadOwed = true
		} else {
			s.view.ReloadSent(err)
		}
		o.flushReload(s)
	})
}

func (o *gameOverlay) pressReload(ctx context.Context, pid uint32, beforeSend func() error) error {
	timer := time.NewTimer(gameOverlayReloadSettle)
	select {
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	case <-timer.C:
	}

	deadline := time.Now().Add(gameOverlayModifierWait)
	ticker := time.NewTicker(gameOverlayModifierPoll)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if platform.ForegroundPID() != pid {
			return platform.ErrWindowNotForeground
		}
		pressed, err := platform.PressedKeys(gameOverlayReloadModifiers)
		if err != nil {
			return o.reportReload(err, pid, "read-modifiers")
		}
		if len(pressed) == 0 {
			break
		}
		if time.Now().After(deadline) {
			return o.reportReload(
				fmt.Errorf("modifier keys held: %s", strings.Join(pressed, ", ")),
				pid,
				"wait-modifiers",
			)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	if err := beforeSend(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Input logs the failures of SendKeys itself.
	_, err := o.opts.Input.SendKeys(ctx, platform.KeyRequest{
		Target: platform.WindowTarget{PID: pid}, Keys: []string{gameOverlayReloadKey}, RequireForeground: true,
	})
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
