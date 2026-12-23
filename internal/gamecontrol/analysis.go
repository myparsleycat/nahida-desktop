package gamecontrol

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"time"

	"nahida.live/desktop/internal/gamelink"
)

type lease struct {
	owner   string
	handle  string
	id      uint64
	expires time.Time
}

func (l lease) owned(owner, handle string) bool {
	return handle != "" && l.handle == handle && l.owner == owner
}

func newLease(owner string) lease {
	return lease{owner: owner, handle: rand.Text(), id: operationID(), expires: time.Now().Add(2 * time.Minute)}
}

func (m *Monitor) Hunt(
	ctx context.Context,
	owner, session, handle string,
	cmd gamelink.Hunt,
) (string, gamelink.HuntState, error) {
	var empty gamelink.HuntState
	if _, err := m.games.resolve(session, gamelink.CapabilityHunting); err != nil {
		return "", empty, err
	}
	if cmd.Action == gamelink.HuntQuery {
		reply, err := request[gamelink.HuntState](ctx, m.games, session, gamelink.CapabilityHunting, cmd)
		return "", reply, err
	}
	release, err := m.games.acquire(ctx, session, 0)
	if err != nil {
		return "", empty, err
	}
	defer release()
	m.mu.Lock()
	h := m.hunts[session]
	m.mu.Unlock()
	if cmd.Action == gamelink.HuntBegin {
		h = newLease(owner)
	} else if !h.owned(owner, handle) {
		return "", empty, errors.New("UNKNOWN_HUNT")
	}
	cmd.ID = h.id
	reply, err := request[gamelink.HuntState](ctx, m.games, session, gamelink.CapabilityHunting, cmd)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		var remote *gamelink.RemoteError
		if errors.As(err, &remote) {
			if remote.Code == "UNKNOWN_HUNT" {
				m.mu.Lock()
				delete(m.hunts, session)
				m.mu.Unlock()
			}
		} else if cmd.Action != gamelink.HuntEnd {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, endErr := request[gamelink.HuntState](
				cleanup,
				m.games,
				session,
				gamelink.CapabilityHunting,
				gamelink.Hunt{Action: gamelink.HuntEnd, ID: h.id},
			)
			if endErr != nil {
				return "", empty, fmt.Errorf("RESTORE_UNCONFIRMED: %w", err)
			}
			m.mu.Lock()
			delete(m.hunts, session)
			m.mu.Unlock()
		}
		return "", empty, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if cmd.Action == gamelink.HuntEnd {
		delete(m.hunts, session)
		return "", reply, nil
	}
	h.expires = time.Now().Add(2 * time.Minute)
	m.hunts[session] = h
	return h.handle, reply, nil
}

type AnalysisRequest struct {
	Session string
	Capture string
	Hunt    string
	Trial   string
	Command gamelink.Analyse
}

func (m *Monitor) Analyse(
	ctx context.Context,
	owner string,
	in AnalysisRequest,
) (string, gamelink.AnalysisState, error) {
	var empty gamelink.AnalysisState
	session, cmd := in.Session, in.Command
	if _, err := m.games.resolve(session, gamelink.CapabilityAnalysis); err != nil {
		return "", empty, err
	}
	if cmd.Action == gamelink.AnalysisQuery && in.Capture == "" {
		reply, err := request[gamelink.AnalysisState](
			ctx,
			m.games,
			session,
			gamelink.CapabilityAnalysis,
			gamelink.Analyse{},
		)
		return "", reply, err
	}
	if cmd.Action == gamelink.AnalysisBegin {
		m.mu.Lock()
		t, ok := m.trials[in.Trial]
		m.mu.Unlock()
		if in.Trial != "" && (!ok || t.owner != owner || t.session != session || time.Now().After(t.until)) {
			return "", empty, errors.New("UNKNOWN_TRIAL")
		}
		release, err := m.games.acquire(ctx, session, t.id)
		if err != nil {
			return "", empty, err
		}
		defer release()
	}
	m.mu.Lock()
	h := m.hunts[session]
	capture := m.captures[session]
	record := m.history[in.Capture]
	_, saved := m.history[capture.handle]
	m.mu.Unlock()
	if cmd.Action == gamelink.AnalysisBegin {
		if h.id != 0 && time.Now().Before(h.expires) && !h.owned(owner, in.Hunt) {
			return "", empty, errors.New("BUSY: supply the active hunting handle")
		}
		if in.Hunt != "" && !h.owned(owner, in.Hunt) {
			return "", empty, errors.New("UNKNOWN_HUNT")
		}
		if capture.id != 0 && !saved {
			previous, err := request[gamelink.AnalysisState](
				ctx,
				m.games,
				session,
				gamelink.CapabilityAnalysis,
				gamelink.Analyse{ID: capture.id},
			)
			if err != nil {
				return "", empty, err
			}
			if previous.Phase < gamelink.AnalysisComplete || previous.Phase > gamelink.AnalysisCancelled {
				return "", empty, errors.New("BUSY: previous capture is not finalized")
			}
			m.rememberCapture(session, capture, previous)
		}
		capture = newLease(owner)
	} else if cmd.Action == gamelink.AnalysisQuery && record.session == session && record.owned(owner, in.Capture) && time.Now().Before(record.expires) {
		return in.Capture, record.state, nil
	} else if !capture.owned(owner, in.Capture) || time.Now().After(capture.expires) {
		return "", empty, errors.New("UNKNOWN_CAPTURE")
	}
	cmd.ID = capture.id
	reply, err := request[gamelink.AnalysisState](ctx, m.games, session, gamelink.CapabilityAnalysis, cmd)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		var remote *gamelink.RemoteError
		if cmd.Action == gamelink.AnalysisBegin && !errors.As(err, &remote) {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, cancelErr := request[gamelink.AnalysisState](
				cleanup,
				m.games,
				session,
				gamelink.CapabilityAnalysis,
				gamelink.Analyse{ID: capture.id, Action: gamelink.AnalysisCancel},
			)
			if cancelErr != nil {
				return "", empty, fmt.Errorf("CANCEL_UNCONFIRMED: %w", err)
			}
		}
		return "", empty, err
	}
	if cmd.Action == gamelink.AnalysisBegin {
		m.mu.Lock()
		capture.expires = time.Now().Add(captureLifetime)
		m.captures[session] = capture
		m.mu.Unlock()
	} else if reply.Phase >= gamelink.AnalysisComplete && reply.Phase <= gamelink.AnalysisCancelled {
		m.rememberCapture(session, capture, reply)
	}
	return capture.handle, reply, nil
}

func (m *Monitor) releaseAnalysis(ctx context.Context, owner string, all bool) {
	m.mu.Lock()
	hunts, captures := maps.Clone(m.hunts), maps.Clone(m.captures)
	for id, record := range m.history {
		if all || owner != "" && owner == record.owner || time.Now().After(record.expires) {
			delete(m.history, id)
		}
	}
	m.mu.Unlock()
	for session, job := range captures {
		stop := all || owner != "" && job.owner == owner || time.Now().After(job.expires)
		_, err := m.games.resolve(session, 0)
		if err == nil && !stop {
			continue
		}
		if err == nil {
			_, _ = request[gamelink.AnalysisState](
				ctx,
				m.games,
				session,
				gamelink.CapabilityAnalysis,
				gamelink.Analyse{ID: job.id, Action: gamelink.AnalysisCancel},
			)
		}
		m.mu.Lock()
		if m.captures[session] == job {
			delete(m.captures, session)
		}
		if err != nil {
			for id, record := range m.history {
				if record.session == session {
					delete(m.history, id)
				}
			}
		}
		m.mu.Unlock()
	}

	for session, job := range hunts {
		stop := all || owner != "" && job.owner == owner
		_, err := m.games.resolve(session, 0)
		if err == nil && !stop && time.Now().Before(job.expires) {
			continue
		}
		if err == nil && stop {
			_, _ = request[gamelink.HuntState](
				ctx,
				m.games,
				session,
				gamelink.CapabilityHunting,
				gamelink.Hunt{ID: job.id, Action: gamelink.HuntEnd},
			)
		}
		m.mu.Lock()
		if m.hunts[session] == job {
			delete(m.hunts, session)
		}
		m.mu.Unlock()
	}
}
