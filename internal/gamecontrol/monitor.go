package gamecontrol

import (
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"nahida.live/desktop/internal/gamelink"
)

type watchState struct {
	names       []string
	unconfirmed bool
}

func (m *Monitor) syncWatch(ctx context.Context, session string) error {
	select {
	case m.watchGate <- struct{}{}:
		defer func() { <-m.watchGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	m.mu.Lock()
	names := make(map[string]bool)
	active := false
	for _, s := range m.subs {
		if s.filter.Session == session && slices.Contains(s.filter.Kinds, "variable") {
			active = true
			maps.Copy(names, s.names)
		}
	}
	old, exists := m.watches[session]
	m.mu.Unlock()
	if len(names) > 512 {
		return errors.New("BUSY: combined watch exceeds 512 variable names")
	}
	mode := gamelink.WatchVarsAdditional
	list := slices.Sorted(maps.Keys(names))
	if !active {
		mode = gamelink.WatchVarsClearAdditional
	}
	if !old.unconfirmed && exists == active && slices.Equal(old.names, list) {
		return nil
	}
	reply, err := request[gamelink.WatchVarsReply](
		ctx,
		m.games,
		session,
		gamelink.CapabilitySharedWatch,
		gamelink.WatchVars{Mode: mode, Names: list},
	)
	if err == nil && reply.Mode != mode {
		err = errors.New("PROTOCOL_ERROR: watch mode not applied")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case errors.Is(err, ErrDisconnected):
		delete(m.watches, session)
		if !active {
			return nil
		}
	case err != nil:
		// An unanswered request may have been applied by the time rendering resumes.
		m.watches[session] = watchState{unconfirmed: true}
	case active:
		m.watches[session] = watchState{names: list}
	default:
		delete(m.watches, session)
	}
	return err
}

type sampleKey struct{ session, kind string }

type sampler struct {
	key   sampleKey
	users int
	stop  context.CancelFunc
	ready chan struct{}
	err   error
}

type bindingState struct {
	ini, section              string
	index                     int32
	active, condition, locked bool
}

type sample struct {
	frame    uint64
	mods     []string
	bindings []bindingState
	values   []uint32
}

func (m *Monitor) snapshot(ctx context.Context, key sampleKey) (sample, error) {
	var current sample
	if key.kind == "active_mods" {
		reply, err := m.games.ActiveMods(ctx, key.session, 0)
		if err != nil {
			return current, err
		}
		current.frame = reply.Frame
		current.mods = make([]string, 0, len(reply.Mods))
		for _, mod := range reply.Mods {
			current.mods = append(current.mods, mod.IniPath)
		}
		slices.Sort(current.mods)
	} else {
		reply, err := m.games.Bindings(ctx, key.session, gamelink.GetKeyBindings{})
		if err != nil {
			return current, err
		}
		current.frame = reply.Frame
		current.bindings = make([]bindingState, 0, len(reply.Bindings))
		for _, b := range reply.Bindings {
			current.bindings = append(
				current.bindings,
				bindingState{b.IniPath, b.Section, b.CurrentIndex, b.Active, b.ConditionMet, b.ToggleLocked},
			)
			for _, v := range b.Vars {
				current.values = append(current.values, math.Float32bits(v.CurrentValue))
			}
		}
	}
	return current, nil
}

func (m *Monitor) sample(ctx context.Context, worker *sampler) {
	key := worker.key
	timer := time.NewTicker(500 * time.Millisecond)
	defer timer.Stop()
	var previous sample
	ready := false
	for {
		call, cancel := context.WithTimeout(ctx, 2*time.Second)
		next, err := m.snapshot(call, key)
		cancel()
		if !ready {
			worker.err = err
			close(worker.ready)
			if err != nil {
				return
			}
		}
		if ctx.Err() != nil {
			return
		}
		m.mu.Lock()
		if err != nil {
			m.send(Event{Kind: "gap", Session: key.session, Source: key.kind})
		} else if ready && (!slices.Equal(previous.mods, next.mods) || !slices.Equal(previous.bindings, next.bindings) || !slices.Equal(previous.values, next.values)) {
			m.send(Event{Session: key.session, Kind: key.kind, Frame: strconv.FormatUint(next.frame, 10)})
		}
		m.mu.Unlock()
		previous = next
		ready = true
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

func (m *Monitor) run(ctx context.Context) {
	defer close(m.done)
	timer := time.NewTicker(time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			m.cleanup(ctx, "", false)
		}
	}
}

type stopRequest struct {
	session string
	id      uint64
	kind    gamelink.MessageType
}

// A timed-out Begin may have reached the game. Retry by operation ID, even
// after the client handle has gone away or a newer job owns the session.
func (m *Monitor) stop(ctx context.Context, op stopRequest) bool {
	var err error
	var unknown string
	switch op.kind {
	case gamelink.TypeHunt:
		unknown = "UNKNOWN_HUNT"
		_, err = request[gamelink.HuntState](ctx, m.games, op.session, gamelink.CapabilityHunting,
			gamelink.Hunt{ID: op.id, Action: gamelink.HuntEnd})
	case gamelink.TypeAnalyse:
		unknown = "UNKNOWN_CAPTURE"
		_, err = request[gamelink.AnalysisState](ctx, m.games, op.session, gamelink.CapabilityAnalysis,
			gamelink.Analyse{ID: op.id, Action: gamelink.AnalysisCancel})
	case gamelink.TypeShaderAnalysis:
		unknown = "UNKNOWN_SHADER_ANALYSIS"
		_, err = m.games.ShaderStatus(
			ctx,
			op.session,
			gamelink.ShaderAnalysis{ID: op.id, Action: gamelink.ShaderCancel},
		)
	case gamelink.TypeRenderDiagnostics:
		unknown = "UNKNOWN_DIAGNOSTICS"
		_, err = request[gamelink.RenderDiagnosticState](ctx, m.games, op.session, gamelink.CapabilityRenderDiagnostics,
			gamelink.RenderDiagnostics{ID: op.id, Action: gamelink.DiagnosticsCancel})
	case gamelink.TypeProfile:
		unknown = "UNKNOWN_PROFILE"
		_, err = request[gamelink.ProfileState](ctx, m.games, op.session, gamelink.CapabilityProfile,
			gamelink.Profile{ID: op.id, Action: gamelink.ProfileCancel})
	default:
		return false
	}
	var remote *gamelink.RemoteError
	if err == nil || errors.Is(err, ErrDisconnected) || errors.As(err, &remote) && remote.Code == unknown {
		return true
	}
	m.mu.Lock()
	m.pendingStops = append(m.pendingStops, op)
	m.mu.Unlock()
	return false
}

func (m *Monitor) expireHunt(ctx context.Context, op stopRequest) {
	// A mutation may have renewed the hunt in the DLL before its reply reached Desktop.
	release, err := m.games.acquire(ctx, op.session, 0)
	if err != nil {
		return
	}
	defer release()

	m.mu.Lock()
	job := m.hunts[op.session]
	if job.id != op.id || time.Now().Before(job.expires) {
		m.mu.Unlock()
		return
	}
	delete(m.hunts, op.session)
	m.mu.Unlock()
	m.stop(ctx, op)
}

func (m *Monitor) cleanup(ctx context.Context, owner string, all bool) {
	m.mu.Lock()
	now := time.Now()
	revoked := func(l lease, session string) bool {
		if all || owner != "" && owner == l.owner {
			return true
		}
		if m.connected[session] {
			return false
		}

		// A new session can serve requests before its connection callback runs.
		_, err := m.games.resolve(session, 0)
		return err != nil
	}

	holds := make(map[string]lease)
	for session, hold := range m.holds {
		if !now.Before(hold.expires) {
			delete(m.holds, session)
		} else if hold.owner == "" || revoked(hold, session) {
			// Relinquish ownership before sending. A failed release stays pending
			// until the next tick, expiry or replacement by a new owner.
			hold.owner = ""
			m.holds[session] = hold
			holds[session] = hold
		}
	}
	stops := m.pendingStops
	m.pendingStops = nil
	for id, record := range m.history {
		if !now.Before(record.expires) || revoked(record.lease, record.session) {
			delete(m.history, id)
		}
	}
	for session, job := range m.captures {
		if !now.Before(job.expires) || revoked(job.lease, session) {
			stops = append(stops, stopRequest{session, job.id, gamelink.TypeAnalyse})
			delete(m.captures, session)
		}
	}
	var expiredHunts []stopRequest
	for session, job := range m.hunts {
		op := stopRequest{session, job.id, gamelink.TypeHunt}
		if revoked(job, session) {
			stops = append(stops, op)
			delete(m.hunts, session)
		} else if !now.Before(job.expires) {
			expiredHunts = append(expiredHunts, op)
		}
	}
	for session, job := range m.shaderSessions {
		if !now.Before(job.expires) || revoked(job, session) {
			stops = append(stops, stopRequest{session, job.id, gamelink.TypeShaderAnalysis})
			delete(m.shaderSessions, session)
		}
	}
	for key, store := range m.shaderStores {
		if !now.Before(store.expires) || revoked(lease{owner: key.owner}, key.session) {
			delete(m.shaderStores, key)
		}
	}
	for session, job := range m.diagnostics {
		if !now.Before(job.expires) || revoked(job, session) {
			stops = append(stops, stopRequest{session, job.id, gamelink.TypeRenderDiagnostics})
			delete(m.diagnostics, session)
		}
	}
	for handle, job := range m.profiles {
		if !now.Before(job.expires) || revoked(job.lease, job.settings.Session) {
			if job.final.Load() == nil {
				stops = append(stops, stopRequest{job.settings.Session, job.id, gamelink.TypeProfile})
			}
			delete(m.profiles, handle)
		}
	}
	for id, snapshot := range m.snapshots {
		if !now.Before(snapshot.expires) || revoked(snapshot.lease, snapshot.session) {
			delete(m.snapshots, id)
		}
	}

	trials := maps.Clone(m.trials)
	subs := make(map[string]string)
	for id, s := range m.subs {
		if all || owner != "" && owner == s.owner || now.After(s.expires) {
			subs[id] = s.owner
		}
	}
	sessions := slices.Collect(maps.Keys(m.watches))
	m.mu.Unlock()

	for id, client := range subs {
		m.remove(client, id)
	}

	stopCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	for i, op := range stops {
		if stopCtx.Err() != nil {
			// Try unsent requests first on the next tick.
			m.mu.Lock()
			m.pendingStops = append(stops[i:], m.pendingStops...)
			m.mu.Unlock()
			break
		}
		m.stop(stopCtx, op)
	}
	for _, op := range expiredHunts {
		if stopCtx.Err() != nil {
			break
		}

		m.expireHunt(stopCtx, op)
	}
	cancel()

	for handle, t := range trials {
		if all || owner != "" && owner == t.owner {
			restoreCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			_, _ = m.restore(restoreCtx, handle, t)
			cancel()
			if all {
				m.dropTrial(handle, t)
			}
		} else if now.After(t.until.Add(5 * time.Minute)) {
			m.dropTrial(handle, t)
		} else if now.After(t.until) {
			m.unlockTrial(t)
		} else if _, err := m.games.resolve(t.session, 0); err != nil {
			m.dropTrial(handle, t)
		}
	}

	watchCtx, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	for _, session := range sessions {
		_ = m.syncWatch(watchCtx, session)
	}

	if len(holds) != 0 {
		holdCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		for session, hold := range holds {
			_, _ = m.Trigger(holdCtx, hold.owner, session, hold.handle, operationID(), "release", 0, nil)
		}
	}
}

// The HTTP listener owns stateless handles until expiry or reconfiguration.
// The empty owner is reserved for periodic cleanup.
const StatelessOwner = "stateless-http"

func (m *Monitor) Release(owner string) {
	if owner != "" {
		m.cleanup(context.Background(), owner, false)
	}
}

func (m *Monitor) Close() {
	m.cancel()
	m.unsubscribe()
	<-m.done
	<-m.dispatchDone
	m.cleanup(context.Background(), "", true)
	m.workers.Wait()
}
