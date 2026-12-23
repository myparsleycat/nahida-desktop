package gamecontrol

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"nahida.live/desktop/internal/platform"
)

type Condition struct {
	Kind    string   `json:"kind" jsonschema:"variable, active_mod, diagnostic, draw or frame_time"`
	Name    string   `json:"name,omitempty" jsonschema:"Exact variable name or active INI path, or case insensitive substring of diagnostic path, section or message"`
	Value   *float32 `json:"value,omitempty" jsonschema:"Require this new variable value"`
	Level   string   `json:"level,omitempty" jsonschema:"Diagnostic severity info, notice, warning or error"`
	NewOnly bool     `json:"new_only,omitempty" jsonschema:"For active_mod or diagnostic wait for a change before checking"`
}

func (m *Monitor) WaitForState(
	parent context.Context,
	owner, session string,
	condition Condition,
	wait time.Duration,
) (result Event, err error) {
	var empty Event
	f := EventFilter{Session: session, Kinds: []string{"disconnected"}}
	switch condition.Kind {
	case "variable":
		f.Kinds = append(f.Kinds, "variable")
		f.Names = []string{condition.Name}
		f.Value = condition.Value
	case "active_mod":
		f.Kinds = append(f.Kinds, "active_mods")
	case "diagnostic":
		f.Kinds = append(f.Kinds, "diagnostics")
	default:
		return empty, errors.New("INVALID_ARGUMENT: unknown condition")
	}

	deadline := time.Now().Add(wait)
	ctx, cancel := context.WithDeadline(parent, deadline)
	handle, err := m.Subscribe(ctx, owner, f)
	defer func() {
		if err == nil || errors.Is(err, context.DeadlineExceeded) {
			if parent.Err() != nil || !time.Now().Before(deadline) {
				result, err = empty, parent.Err()
			}
		}
		cancel()
		if handle != "" {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(parent), time.Second)
			defer stop()
			_ = m.Unsubscribe(cleanup, owner, handle)
		}
	}()
	if err != nil {
		return empty, err
	}

	var cursor uint64
	for {
		if cursor != 0 || !condition.NewOnly {
			switch condition.Kind {
			case "active_mod":
				reply, err := m.games.ActiveMods(ctx, session, 60)
				if err != nil {
					return empty, err
				}
				for _, mod := range reply.Mods {
					if platform.SamePathFold(mod.IniPath, condition.Name) {
						return Event{
							Kind:    condition.Kind,
							Session: session,
							Frame:   strconv.FormatUint(mod.LastFrame, 10),
							Name:    mod.IniPath,
							TimeMS:  time.Now().UnixMilli(),
							Source:  "last_active_frame",
						}, nil
					}
				}
			case "diagnostic":
				reply, err := m.games.Diagnostics(ctx, session)
				if err != nil {
					return empty, err
				}
				for _, d := range reply.Diagnostics {
					if condition.Level != "" && condition.Level != DiagnosticLevel(d.Level) {
						continue
					}
					for _, field := range []string{d.IniPath, d.Section, d.Message} {
						if strings.Contains(strings.ToLower(field), strings.ToLower(condition.Name)) {
							return Event{
								Kind:    condition.Kind,
								Session: session,
								Frame:   strconv.FormatUint(reply.ReloadFrame, 10),
								Name:    d.IniPath,
								Source:  DiagnosticLevel(d.Level),
								TimeMS:  time.Now().UnixMilli(),
							}, nil
						}
					}
				}
			}
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return empty, nil
		}
		batch, err := m.Read(ctx, owner, handle, cursor, 1, remaining, false)
		if err != nil {
			return empty, err
		}
		if batch.Lost {
			return empty, errors.New("EVENT_LOSS: recheck state and retry")
		}
		if len(batch.Events) == 0 {
			return empty, nil
		}
		event := batch.Events[0]
		switch event.Kind {
		case "variable":
			return event, nil
		case "disconnected":
			return empty, ErrDisconnected
		}
		cursor = batch.Cursor
	}
}
