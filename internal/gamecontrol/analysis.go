package gamecontrol

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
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
			m.mu.Lock()
			if m.hunts[session].id == h.id {
				delete(m.hunts, session)
			}
			m.mu.Unlock()
			if !m.stop(cleanup, stopRequest{session, h.id, gamelink.TypeHunt}) {
				return "", empty, fmt.Errorf("RESTORE_UNCONFIRMED: %w", err)
			}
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

type captureLease struct {
	lease
	parent string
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
		release, err := m.acquireTrial(ctx, owner, session, in.Trial)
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
			m.rememberCapture(ctx, session, capture, previous)
			if err := ctx.Err(); err != nil {
				return "", empty, err
			}
		}
		capture = captureLease{lease: newLease(owner)}
		if cmd.Options&gamelink.AnalysisDirectory != 0 {
			runtime, _, err := m.captureRuntime(ctx, session)
			if err != nil {
				return "", empty, err
			}
			capture.parent, err = runtime.AnalysisDirectory()
			if err != nil {
				return "", empty, fmt.Errorf("UNAVAILABLE: read analyse_directory: %w", err)
			}
		}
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
	if err == nil && cmd.Action == gamelink.AnalysisBegin && capture.parent != "" &&
		!capture.validDirectory(reply.Directory) {
		err = errors.New("UNTRUSTED_CAPTURE: directory does not match analyse_directory or capture ID")
	}
	if err != nil {
		var remote *gamelink.RemoteError
		if cmd.Action == gamelink.AnalysisBegin && !errors.As(err, &remote) {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			if !m.stop(cleanup, stopRequest{session, capture.id, gamelink.TypeAnalyse}) {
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
		m.rememberCapture(ctx, session, capture, reply)
		if err := ctx.Err(); err != nil {
			return "", empty, err
		}
	}
	return capture.handle, reply, nil
}
