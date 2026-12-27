package gamecontrol

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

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

func (c *Controller) Trigger(
	ctx context.Context,
	session, binding string,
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
	release, err := c.acquire(ctx, session, 0)
	if err != nil {
		return empty, err
	}
	defer release()
	return request[gamelink.BindingTriggered](ctx, c, session, gamelink.CapabilityTriggerBinding, query)
}
