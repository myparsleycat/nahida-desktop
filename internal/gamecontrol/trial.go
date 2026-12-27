package gamecontrol

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"nahida.live/desktop/internal/gamelink"
)

func operationID() uint64 {
	var random [8]byte
	rand.Read(random[:])
	return binary.LittleEndian.Uint64(random[:]) | 1
}

type trial struct {
	owner   string
	session string
	id      uint64
	until   time.Time
}

func (m *Monitor) acquireTrial(ctx context.Context, owner, session, handle string) (func(), error) {
	if handle == "" {
		return m.games.acquire(ctx, session, 0)
	}
	m.mu.Lock()
	t, ok := m.trials[handle]
	m.mu.Unlock()
	if !ok || t.owner != owner || t.session != session {
		return nil, errors.New("UNKNOWN_TRIAL")
	}
	release, err := m.games.acquire(ctx, session, t.id)
	if err != nil {
		return nil, err
	}
	m.games.mu.Lock()
	active := m.games.writers[session].trial == t.id
	m.games.mu.Unlock()
	if !active || time.Now().After(t.until) {
		release()
		return nil, errors.New("UNKNOWN_TRIAL")
	}
	return release, nil
}

func (m *Monitor) BeginTrial(
	ctx context.Context,
	owner, session string,
	vars []gamelink.Assign,
	durationMS uint32,
) (string, gamelink.TrialState, error) {
	var empty gamelink.TrialState
	if _, err := m.games.resolve(session, gamelink.CapabilityTrial); err != nil {
		return "", empty, err
	}
	release, err := m.games.acquire(ctx, session, 0)
	if err != nil {
		return "", empty, err
	}
	defer release()
	result, err := m.games.startTrial(ctx, session, vars, durationMS)
	if err != nil {
		return "", empty, err
	}
	id := result.ID
	handle := rand.Text()

	// The reader can dispatch an end event before this goroutine handles the begin reply.
	m.games.mu.Lock()
	w := m.games.writers[session]
	if result.ReceiveSequence >= w.trialSequence {
		w.trial = id
		w.trialSequence = result.ReceiveSequence
	}
	m.games.mu.Unlock()

	m.mu.Lock()
	for key, previous := range m.trials {
		if previous.session == session {
			delete(m.trials, key)
		}
	}
	m.trials[handle] = trial{
		owner:   owner,
		session: session,
		id:      id,
		until:   time.Now().Add(time.Duration(durationMS) * time.Millisecond),
	}
	m.mu.Unlock()
	return handle, result, nil
}

func (m *Monitor) EndTrial(ctx context.Context, owner, session, handle string) (gamelink.TrialState, error) {
	m.mu.Lock()
	t, ok := m.trials[handle]
	m.mu.Unlock()
	if !ok || t.owner != owner || t.session != session {
		return gamelink.TrialState{}, errors.New("UNKNOWN_TRIAL")
	}
	return m.restore(ctx, handle, t)
}

func (m *Monitor) restore(ctx context.Context, handle string, t trial) (gamelink.TrialState, error) {
	var result gamelink.TrialState
	release, err := m.games.acquire(ctx, t.session, t.id)
	if err == nil {
		defer release()
		result, err = m.games.stopTrial(ctx, t.session, t.id)
	}
	if err == nil || errors.Is(err, ErrDisconnected) || time.Now().After(t.until) {
		m.dropTrial(handle, t)
	}
	if err != nil {
		return result, fmt.Errorf("RESTORE_UNCONFIRMED: %w", err)
	}
	return result, nil
}

func (m *Monitor) dropTrial(handle string, t trial) {
	m.mu.Lock()
	delete(m.trials, handle)
	m.mu.Unlock()
	m.unlockTrial(t)
}

func (m *Monitor) unlockTrial(t trial) {
	m.games.mu.Lock()
	defer m.games.mu.Unlock()
	if w := m.games.writers[t.session]; w != nil && w.trial == t.id {
		m.games.clearTrial(t.session, w)
	}
}

func (c *Controller) trialEnded(session string, sequence uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if w := c.writers[session]; w != nil && sequence > w.trialSequence {
		w.trialSequence = sequence
		c.clearTrial(session, w)
	}
}

func (c *Controller) clearTrial(session string, w *writer) {
	w.trial = 0
	if w.users == 0 {
		delete(c.writers, session)
	}
}

// The caller holds the session write gate through the runtime acknowledgement.
func (c *Controller) startTrial(
	ctx context.Context,
	session string,
	vars []gamelink.Assign,
	durationMS uint32,
) (gamelink.TrialState, error) {
	var empty gamelink.TrialState
	id := operationID()
	query := gamelink.BeginTrial{ID: id, DurationMS: durationMS, Vars: vars}
	result, err := request[gamelink.TrialState](ctx, c, session, gamelink.CapabilityTrial, query)
	if err == nil && (result.ID != id || result.Status != gamelink.TrialActive) {
		err = errors.New("PROTOCOL_ERROR: unexpected trial confirmation")
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		var remote *gamelink.RemoteError
		if !errors.As(err, &remote) && !errors.Is(err, ErrDisconnected) {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, rollback := request[gamelink.TrialState](
				cleanup,
				c,
				session,
				gamelink.CapabilityTrial,
				gamelink.EndTrial{ID: id},
			)
			if rollback != nil && (!errors.As(rollback, &remote) || remote.Code != "UNKNOWN_TRIAL") {
				return empty, fmt.Errorf("RESTORE_UNCONFIRMED: %w (runtime deadline %d ms)", err, durationMS)
			}
		}
		return empty, err
	}

	return result, nil
}

func (c *Controller) stopTrial(ctx context.Context, session string, id uint64) (gamelink.TrialState, error) {
	result, err := request[gamelink.TrialState](
		ctx,
		c,
		session,
		gamelink.CapabilityTrial,
		gamelink.EndTrial{ID: id},
	)
	if err == nil &&
		(result.ID != id || result.Status < gamelink.TrialEnded || result.Status > gamelink.TrialReloaded) {
		err = errors.New("PROTOCOL_ERROR: invalid restore confirmation")
	}
	return result, err
}
