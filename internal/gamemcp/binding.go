package gamemcp

import (
	"context"
	"errors"
	"strconv"
)

type bindingAction struct {
	target
	Binding   string `json:"binding_id"`
	Operation string `json:"operation_id" jsonschema:"Unique nonzero hexadecimal number up to 16 digits. Reuse for retries of the same operation only."`
	Action    string `json:"action" jsonschema:"press for activate or toggle, next or previous for cycle, hold or release for hold"`
	HoldMS    uint32 `json:"hold_ms,omitempty" jsonschema:"1-5000 milliseconds for hold only"`
	Expected  *int32 `json:"expected_index,omitempty" jsonschema:"Check current_index before a press, cycle or hold"`
}

type bindingOutcome struct {
	Frame         string `json:"frame"`
	Before        int32  `json:"before_index"`
	After         int32  `json:"after_index"`
	Transitioning bool   `json:"transition_pending"`
}

func (r *resources) triggerBinding(ctx context.Context, owner string, in bindingAction) (bindingOutcome, error) {
	op, err := strconv.ParseUint(in.Operation, 16, 64)
	if err != nil || op == 0 || len(in.Operation) > 16 {
		return bindingOutcome{}, errors.New(
			"INVALID_ARGUMENT: supply a nonzero hexadecimal operation_id up to 16 digits",
		)
	}
	result, err := r.monitor.Trigger(ctx, owner, in.Session, in.Binding, op, in.Action, in.HoldMS, in.Expected)
	if err != nil {
		return bindingOutcome{}, err
	}
	return bindingOutcome{frame(result.Frame), result.Before, result.After, result.Transitioning}, nil
}
