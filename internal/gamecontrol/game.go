package gamecontrol

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"image"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/hunting"
	"nahida.live/desktop/internal/platform"
)

type Links interface {
	States() []gamelink.State
	RequestSession(context.Context, gamelink.SessionID, gamelink.Message) (gamelink.Message, error)
	Subscribe(gamelink.Subscriber) func()
}

type Screen interface {
	CaptureGameWindow(context.Context, uint32, image.Rectangle, int, int) (platform.CaptureResult, error)
}

type Controller struct {
	data       *appdata.Store
	modLibrary ModLibrary
	baselineMu sync.Mutex
	faultMu    sync.Mutex
	links      Links
	screen     Screen
	importer   hunting.ImporterResolver
	instance   string
	mu         sync.Mutex
	writers    map[string]*writer
}

func (c *Controller) UseLibrary(data *appdata.Store, mods ModLibrary) {
	c.data, c.modLibrary = data, mods
}

type writer struct {
	sweeping      bool
	gate          *semaphore.Weighted
	users         int
	trial         uint64
	trialSequence uint64
}

func (c *Controller) acquire(ctx context.Context, session string, trial uint64) (func(), error) {
	if _, err := c.resolve(session, 0); err != nil {
		return nil, err
	}
	c.mu.Lock()
	w := c.writers[session]
	if w == nil {
		w = &writer{gate: semaphore.NewWeighted(1)}
		c.writers[session] = w
	}
	if w.sweeping || w.users >= 16 {
		c.mu.Unlock()
		return nil, errors.New("BUSY: variant sweep or full game write queue")
	}
	w.users++
	c.mu.Unlock()
	err := w.gate.Acquire(ctx, 1)
	release := func() {
		c.mu.Lock()
		w.users--
		if w.users == 0 && w.trial == 0 {
			delete(c.writers, session)
		}
		c.mu.Unlock()
		if err == nil {
			w.gate.Release(1)
		}
	}
	if err != nil {
		release()
		return nil, err
	}
	c.mu.Lock()
	busy := w.trial != 0 && w.trial != trial
	c.mu.Unlock()
	if busy {
		release()
		return nil, errors.New("BUSY: temporary variable changes in progress")
	}
	return release, nil
}

func New(links Links, screen Screen, importer hunting.ImporterResolver) *Controller {
	return &Controller{
		links:    links,
		screen:   screen,
		importer: importer,
		instance: rand.Text(),
		writers:  make(map[string]*writer),
	}
}

type Session struct {
	ID             string   `json:"session,omitempty"`
	Importer       string   `json:"importer"`
	PID            uint32   `json:"pid,omitempty"`
	Status         string   `json:"status"`
	API            string   `json:"api,omitempty"`
	DLLVersion     string   `json:"dll_version,omitempty"`
	Protocol       uint16   `json:"protocol,omitempty"`
	Capabilities   []string `json:"capabilities,omitempty"`
	CapabilityBits string   `json:"capability_bits,omitempty"`
}

func (c *Controller) sessionID(id gamelink.SessionID) string {
	return fmt.Sprintf("%s-%d-%d", c.instance, id.PID, id.Generation)
}

func (c *Controller) Sessions() []Session {
	states := c.links.States()
	sessions := make([]Session, 0, len(states))
	for _, state := range states {
		s := Session{Importer: state.Importer, PID: state.PID, Status: string(state.Status)}
		if state.Status == gamelink.StatusConnected {
			s.ID = c.sessionID(state.Session)
			s.DLLVersion = state.Info.DLLVersion
			s.Protocol = state.Info.Version
			s.CapabilityBits = strconv.FormatUint(uint64(state.Info.Capabilities), 16)
			switch state.Info.RenderAPI {
			case gamelink.RenderD3D11:
				s.API = "D3D11"
			case gamelink.RenderD3D12:
				s.API = "D3D12"
			case gamelink.RenderVulkan:
				s.API = "Vulkan"
			default:
				s.API = "unknown"
			}
			for _, capability := range []struct {
				bit  gamelink.Capability
				name string
			}{
				{gamelink.CapabilityVars, "variables"},
				{gamelink.CapabilityOverlay, "overlay"},
				{gamelink.CapabilityToggleLock, "toggle_lock"},
				{gamelink.CapabilityActiveMods, "active_mods"},
				{gamelink.CapabilityKeyBindings, "key_bindings"},
				{gamelink.CapabilityTriggerBinding, "trigger_binding"},
				{gamelink.CapabilitySweepBindings, "sweep_bindings"},
				{gamelink.CapabilityBindingResult, "binding_result"},
				{gamelink.CapabilityReload, "reload"},
				{gamelink.CapabilityTrial, "variable_trials"},
				{gamelink.CapabilitySharedWatch, "shared_watch"},
				{gamelink.CapabilityHunting, "hunting"},
				{gamelink.CapabilityAnalysis, "frame_analysis"},
				{gamelink.CapabilityProfile, "profile"},
				{gamelink.CapabilityShaderAnalysis, "shader_analysis"},
				{gamelink.CapabilityRenderDiagnostics, "render_diagnostics"},
				{gamelink.CapabilityLODDiagnostics, "lod_diagnostics"},
			} {
				if state.Info.Capabilities&capability.bit != 0 {
					s.Capabilities = append(s.Capabilities, capability.name)
				}
			}
		}
		sessions = append(sessions, s)
	}
	return sessions
}

var (
	ErrDisconnected = errors.New("NOT_CONNECTED: refresh the game session list")
	errGameTimeout  = errors.New("TIMEOUT: no reply from game, check state before retrying changes")
)

func (c *Controller) resolve(session string, required gamelink.Capability) (gamelink.SessionID, error) {
	for _, state := range c.links.States() {
		if state.Status == gamelink.StatusConnected && session == c.sessionID(state.Session) {
			if state.Info.Capabilities&required != required {
				return gamelink.SessionID{}, errors.New("UNSUPPORTED: missing runtime capability")
			}
			return state.Session, nil
		}
	}
	return gamelink.SessionID{}, ErrDisconnected
}

func request[T gamelink.Message](
	ctx context.Context,
	c *Controller,
	session string,
	required gamelink.Capability,
	query gamelink.Message,
) (T, error) {
	var zero T
	id, err := c.resolve(session, required)
	if err != nil {
		return zero, err
	}
	requestCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	reply, err := c.links.RequestSession(requestCtx, id, query)
	if err != nil {
		if errors.Is(err, gamelink.ErrNotConnected) || errors.Is(err, gamelink.ErrClosed) {
			return zero, ErrDisconnected
		}
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return zero, errGameTimeout
		}
		return zero, err
	}
	result, ok := reply.(T)
	if !ok {
		return zero, fmt.Errorf("PROTOCOL_ERROR: unexpected reply %T to %T", reply, query)
	}
	return result, nil
}

func (c *Controller) ActiveMods(ctx context.Context, session string, window uint32) (gamelink.ActiveModsReply, error) {
	return request[gamelink.ActiveModsReply](
		ctx,
		c,
		session,
		gamelink.CapabilityActiveMods,
		gamelink.GetActiveMods{WindowFrames: window},
	)
}

func (c *Controller) Bindings(
	ctx context.Context,
	session string,
	query gamelink.GetKeyBindings,
) (gamelink.KeyBindingsReply, error) {
	if _, err := c.resolve(session, gamelink.CapabilitySweepBindings); err == nil {
		reply, err := request[gamelink.SweepBindingsReply](
			ctx,
			c,
			session,
			gamelink.CapabilitySweepBindings,
			gamelink.GetSweepBindings(query),
		)
		return gamelink.KeyBindingsReply(reply), err
	}
	if _, err := c.resolve(session, gamelink.CapabilityTriggerBinding); err == nil {
		reply, err := request[gamelink.TriggerBindingsReply](
			ctx,
			c,
			session,
			gamelink.CapabilityTriggerBinding,
			gamelink.GetTriggerBindings(query),
		)
		return gamelink.KeyBindingsReply(reply), err
	}
	return request[gamelink.KeyBindingsReply](ctx, c, session, gamelink.CapabilityKeyBindings, query)
}

func (c *Controller) Variables(ctx context.Context, session string, names []string) (gamelink.VarsReply, error) {
	return request[gamelink.VarsReply](ctx, c, session, gamelink.CapabilityVars, gamelink.GetVars{Names: names})
}

func (c *Controller) SetVariables(
	ctx context.Context,
	session string,
	vars []gamelink.Assign,
) (gamelink.VarsApplied, error) {
	release, err := c.acquire(ctx, session, 0)
	if err != nil {
		return gamelink.VarsApplied{}, err
	}
	defer release()
	return request[gamelink.VarsApplied](ctx, c, session, gamelink.CapabilityVars, gamelink.SetVars{Vars: vars})
}

func (c *Controller) Locks(ctx context.Context, session string) (gamelink.ToggleLocks, error) {
	return request[gamelink.ToggleLocks](ctx, c, session, gamelink.CapabilityToggleLock, gamelink.GetToggleLocks{})
}

func (c *Controller) SetLock(
	ctx context.Context,
	session string,
	lock gamelink.SetToggleLock,
) (gamelink.ToggleLockApplied, error) {
	release, err := c.acquire(ctx, session, 0)
	if err != nil {
		return gamelink.ToggleLockApplied{}, err
	}
	defer release()
	return request[gamelink.ToggleLockApplied](ctx, c, session, gamelink.CapabilityToggleLock, lock)
}

func (c *Controller) Diagnostics(ctx context.Context, session string) (gamelink.DiagnosticsReply, error) {
	return request[gamelink.DiagnosticsReply](ctx, c, session, gamelink.CapabilityReload, gamelink.GetDiagnostics{})
}

func (c *Controller) Reload(
	ctx context.Context,
	session string,
) (gamelink.ReloadQueued, gamelink.DiagnosticsReply, error) {
	var empty gamelink.DiagnosticsReply
	release, err := c.acquire(ctx, session, 0)
	if err != nil {
		return gamelink.ReloadQueued{}, empty, err
	}
	defer release()
	id, err := c.resolve(session, gamelink.CapabilityReload)
	if err != nil {
		return gamelink.ReloadQueued{}, empty, err
	}
	events := make(chan gamelink.Event, 4)
	changed := make(chan struct{}, 1)
	overflow := make(chan struct{}, 1)
	unsubscribe := c.links.Subscribe(gamelink.Subscriber{
		OnMessage: func(_ string, source gamelink.SessionID, message gamelink.Message) {
			e, ok := message.(gamelink.Event)
			if !ok || source != id || e.Kind != gamelink.EventReloaded {
				return
			}
			select {
			case events <- e:
			default:
				select {
				case overflow <- struct{}{}:
				default:
				}
			}
		},
		OnChange: func() {
			select {
			case changed <- struct{}{}:
			default:
			}
		},
	})
	defer unsubscribe()
	queued, err := request[gamelink.ReloadQueued](ctx, c, session, gamelink.CapabilityReload, gamelink.ReloadConfig{})
	if err != nil {
		return queued, empty, err
	}
	for {
		select {
		case <-ctx.Done():
			return queued, empty, fmt.Errorf("RELOAD_UNCONFIRMED: queued at frame %d: %w", queued.Frame, ctx.Err())
		case <-changed:
			if _, err := c.resolve(session, gamelink.CapabilityReload); err != nil {
				return queued, empty, err
			}
		case <-overflow:
			return queued, empty, errors.New("RELOAD_UNCONFIRMED: lost reload events")
		case e := <-events:
			if e.ReceiveSequence <= queued.ReceiveSequence {
				continue
			}
			diagnostics, err := c.Diagnostics(ctx, session)
			if err != nil {
				return queued, empty, err
			}
			if diagnostics.ReloadFrame != e.Frame {
				return queued, empty, errors.New("SUPERSEDED: diagnostics belong to another reload")
			}
			return queued, diagnostics, nil
		}
	}
}

func (c *Controller) Capture(
	ctx context.Context,
	session string,
	region image.Rectangle,
	maxEdge, maxBytes int,
) (platform.CaptureResult, error) {
	id, err := c.resolve(session, 0)
	if err != nil {
		return platform.CaptureResult{}, err
	}
	result, err := c.screen.CaptureGameWindow(ctx, id.PID, region, maxEdge, maxBytes)
	if err != nil {
		return platform.CaptureResult{}, err
	}
	if _, err := c.resolve(session, 0); err != nil || result.Window.PID != id.PID {
		return platform.CaptureResult{}, ErrDisconnected
	}
	return result, nil
}
