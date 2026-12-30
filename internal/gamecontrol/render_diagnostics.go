package gamecontrol

import (
	"context"
	"errors"
	"fmt"
	"time"

	"nahida.live/desktop/internal/gamelink"
)

func (m *Monitor) RenderDiagnostics(
	ctx context.Context, owner, session, handle, trial string, cmd gamelink.RenderDiagnostics,
) (string, gamelink.RenderDiagnosticState, error) {
	var empty gamelink.RenderDiagnosticState
	begin := cmd.Action == gamelink.DiagnosticsBegin
	var job lease
	var capability gamelink.Capability
	if begin {
		capability = gamelink.CapabilityRenderDiagnostics
		if cmd.Mode == gamelink.DiagnosticsLOD {
			capability = gamelink.CapabilityLODDiagnostics
		}
		if _, err := m.games.resolve(session, capability); err != nil {
			return "", empty, err
		}
		release, err := m.acquireTrial(ctx, owner, session, trial)
		if err != nil {
			return "", empty, err
		}
		defer release()
		job = newLease(owner)
	} else {
		m.mu.Lock()
		job = m.diagnostics[session]
		m.mu.Unlock()
		if !job.owned(owner, handle) || !time.Now().Before(job.expires) {
			return "", empty, errors.New("UNKNOWN_DIAGNOSTICS")
		}
	}
	cmd.ID = job.id
	state, err := request[gamelink.RenderDiagnosticState](
		ctx,
		m.games,
		session,
		capability,
		cmd,
	)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && (state.Mode < gamelink.DiagnosticsFailures || state.Mode > gamelink.DiagnosticsLOD ||
		begin && (!state.Recording || state.Mode != cmd.Mode) || cmd.Action == gamelink.DiagnosticsEnd && state.Recording ||
		len(state.Events) > int(cmd.Limit) || state.ElapsedMS > 120000 ||
		state.More && (len(state.Events) != int(cmd.Limit) || state.NextAfter <= cmd.After) ||
		state.NextAfter < cmd.After || cmd.Limit == 0 && state.NextAfter != 0 ||
		state.Mode == gamelink.DiagnosticsFailures && state.Dependencies != 0) {
		err = errors.New("PROTOCOL_ERROR: inconsistent render diagnostics")
	}
	if err != nil {
		var remote *gamelink.RemoteError
		if begin && !errors.As(err, &remote) {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			if !m.stop(cleanup, stopRequest{session, job.id, gamelink.TypeRenderDiagnostics}) {
				return "", empty, fmt.Errorf("CANCEL_UNCONFIRMED: %w", err)
			}
		}
		return "", empty, err
	}
	if begin {
		job.expires = time.Now().Add(time.Duration(cmd.DurationMS)*time.Millisecond + 5*time.Minute)
		m.mu.Lock()
		m.diagnostics[session] = job
		m.mu.Unlock()
	}
	return job.handle, state, nil
}
