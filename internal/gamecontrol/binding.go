package gamecontrol

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"nahida.live/desktop/internal/gamelink"
)

func BindingID(session string, id uint64) string {
	if id == 0 {
		return ""
	}
	return fmt.Sprintf("%s/%016x", session, id)
}

func parseBindingID(session, binding string) (uint64, error) {
	raw, ok := strings.CutPrefix(binding, session+"/")
	id, err := strconv.ParseUint(raw, 16, 64)
	if !ok || err != nil || id == 0 || len(raw) != 16 {
		return 0, errors.New("STALE_BINDING: use binding_id from this session")
	}
	return id, nil
}

func (c *Controller) bindingResult(
	ctx context.Context,
	session string,
	query gamelink.TriggerBinding,
) (gamelink.BindingTriggered, error) {
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	return request[gamelink.BindingTriggered](
		check,
		c,
		session,
		gamelink.CapabilityBindingResult,
		gamelink.TriggerBinding{
			ID: query.ID, Operation: query.Operation, Action: gamelink.BindingCheck, ExpectedIndex: -2,
		},
	)
}

func (m *Monitor) Trigger(
	ctx context.Context,
	owner, session, binding string,
	operation uint64,
	action string,
	holdMS uint32,
	expected *int32,
) (gamelink.BindingTriggered, error) {
	var empty gamelink.BindingTriggered
	id, err := parseBindingID(session, binding)
	if err != nil {
		return empty, err
	}
	query := gamelink.TriggerBinding{ID: id, Operation: operation, ExpectedIndex: -2, HoldMS: holdMS}
	if expected != nil {
		if *expected < -1 {
			return empty, errors.New("INVALID_ARGUMENT: expected_index must be at least -1")
		}
		query.ExpectedIndex = *expected
	}
	switch action {
	case "press":
		query.Action = gamelink.BindingPress
	case "next":
		query.Action = gamelink.BindingNext
	case "previous":
		query.Action = gamelink.BindingPrevious
	case "hold":
		query.Action = gamelink.BindingHold
	case "release":
		query.Action = gamelink.BindingRelease
	default:
		return empty, errors.New("INVALID_ARGUMENT: unknown binding action")
	}
	if (action == "hold") != (holdMS != 0) || holdMS > 5000 {
		return empty, errors.New("INVALID_ARGUMENT: hold_ms is required only for hold (1-5000 ms)")
	}
	release, err := m.games.acquire(ctx, session, 0)
	if err != nil {
		return empty, err
	}
	defer release()
	switch query.Action {
	case gamelink.BindingRelease:
		return m.releaseHold(ctx, owner, session, query)
	case gamelink.BindingHold:
		if err := ctx.Err(); err != nil {
			return empty, err
		}
	default:
		return request[gamelink.BindingTriggered](ctx, m.games, session, gamelink.CapabilityTriggerBinding, query)
	}

	run := context.WithoutCancel(ctx)
	result, err := request[gamelink.BindingTriggered](run, m.games, session, gamelink.CapabilityTriggerBinding, query)
	if errors.Is(err, errGameTimeout) {
		if confirmed, checkErr := m.games.bindingResult(ctx, session, query); checkErr == nil {
			result, err = confirmed, nil
		}
	}
	if err != nil {
		return empty, err
	}
	m.mu.Lock()
	m.holds[session] = lease{
		owner:   owner,
		handle:  binding,
		id:      id,
		expires: time.Now().Add(time.Duration(holdMS) * time.Millisecond),
	}
	m.mu.Unlock()
	if ctx.Err() != nil {
		cleanup, cancel := context.WithTimeout(run, 2*time.Second)
		defer cancel()
		_, undo := m.releaseHold(cleanup, owner, session, gamelink.TriggerBinding{
			ID: id, Operation: operationID(), Action: gamelink.BindingRelease, ExpectedIndex: -2,
		})
		return empty, errors.Join(ctx.Err(), undo)
	}
	return result, nil
}

// The game write gate serializes the ownership check with any replacement hold.
func (m *Monitor) releaseHold(
	ctx context.Context,
	owner, session string,
	query gamelink.TriggerBinding,
) (gamelink.BindingTriggered, error) {
	m.mu.Lock()
	hold := m.holds[session]
	m.mu.Unlock()
	if hold.owner != owner || hold.id != query.ID {
		return gamelink.BindingTriggered{}, errors.New("NOT_HELD: no matching hold for this client")
	}
	result, err := request[gamelink.BindingTriggered](ctx, m.games, session, gamelink.CapabilityTriggerBinding, query)
	var remote *gamelink.RemoteError
	if err == nil || errors.As(err, &remote) && remote.Code == "NOT_HELD" {
		m.mu.Lock()
		delete(m.holds, session)
		m.mu.Unlock()
	}
	return result, err
}
