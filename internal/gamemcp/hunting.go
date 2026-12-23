package gamemcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/gamelink"
)

var huntKinds = []string{"", "vs", "hs", "ds", "gs", "ps", "cs", "ib", "vb", "rt"}
var markingModes = []string{"skip", "original", "pink", "mono"}

type huntQuery struct {
	target
	Kind   string `json:"kind,omitempty" jsonschema:"List targets for vs, hs, ds, gs, ps, cs, ib, vb or rt. Omit for the summary."`
	Offset uint32 `json:"offset,omitempty" jsonschema:"Zero-based offset into the current target set"`
	Limit  uint16 `json:"limit,omitempty" jsonschema:"Page size from 1 to 256, default 64"`
}

type huntAction struct {
	huntQuery
	Hunt     string `json:"hunt,omitempty" jsonschema:"Private handle from begin. Required for subsequent changes."`
	Action   string `json:"action" jsonschema:"begin, enable, disable, next, previous, select, mark, mode, clear or end"`
	Mode     string `json:"mode,omitempty" jsonschema:"For mode choose skip, original or pink"`
	TargetID string `json:"target_id,omitempty" jsonschema:"For select use the hexadecimal ID of a visited target of the requested kind"`
}

type huntTarget struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type huntResult struct {
	Frame     string           `json:"frame"`
	Hunt      string           `json:"hunt,omitempty"`
	Enabled   bool             `json:"enabled"`
	Reserved  bool             `json:"reserved"`
	Mode      string           `json:"mode"`
	Supported []string         `json:"supported"`
	Selected  []huntTarget     `json:"selected"`
	Visited   page[huntTarget] `json:"visited"`
	Related   []huntTarget     `json:"related"`
	Truncated bool             `json:"related_truncated"`
}

func parseHash(s string) (uint64, error) {
	s = strings.TrimPrefix(s, "0x")
	v, err := strconv.ParseUint(s, 16, 64)
	if err != nil || len(s) > 16 || v == 0 {
		return 0, errors.New("INVALID_ARGUMENT: expected a nonzero hexadecimal ID of up to 16 digits")
	}
	return v, nil
}

func huntTargets(input []gamelink.HuntTarget) ([]huntTarget, error) {
	out := make([]huntTarget, 0, len(input))
	for _, v := range input {
		if v.Kind == 0 || int(v.Kind) >= len(huntKinds) {
			return nil, errors.New("PROTOCOL_ERROR: unknown target kind")
		}
		digits := 16
		if v.Kind == 7 || v.Kind == 8 {
			digits = 8
		}
		out = append(out, huntTarget{huntKinds[v.Kind], fmt.Sprintf("%0*x", digits, v.Value)})
	}
	return out, nil
}

func (r *resources) hunting(ctx context.Context, owner string, in huntQuery) (huntResult, error) {
	return r.runHunt(ctx, owner, in, "", gamelink.Hunt{})
}

func (r *resources) hunt(ctx context.Context, owner string, in huntAction) (huntResult, error) {
	var cmd gamelink.Hunt
	switch in.Action {
	case "begin":
		cmd.Action = gamelink.HuntBegin
	case "enable":
		cmd.Action = gamelink.HuntEnable
	case "disable":
		cmd.Action = gamelink.HuntDisable
	case "next":
		cmd.Action = gamelink.HuntNext
	case "previous":
		cmd.Action = gamelink.HuntPrevious
	case "mark":
		cmd.Action = gamelink.HuntMark
	case "clear":
		cmd.Action = gamelink.HuntClear
	case "end":
		cmd.Action = gamelink.HuntEnd
	case "select":
		cmd.Action = gamelink.HuntSelect
		hash, err := parseHash(in.TargetID)
		if err != nil {
			return huntResult{}, err
		}
		cmd.Target = hash
	case "mode":
		cmd.Action = gamelink.HuntMode
		mode := slices.Index(markingModes[:3], in.Mode)
		if mode < 0 {
			return huntResult{}, errors.New("INVALID_ARGUMENT: expected skip, original or pink")
		}
		cmd.Mode = uint8(mode)
	default:
		return huntResult{}, errors.New("INVALID_ARGUMENT: unknown hunting action")
	}
	if (in.Action == "begin") != (in.Hunt == "") || in.Action != "mode" && in.Mode != "" ||
		in.Action != "select" && in.TargetID != "" {
		return huntResult{}, errors.New("INVALID_ARGUMENT: check hunt, mode and target_id for this action")
	}
	return r.runHunt(ctx, owner, in.huntQuery, in.Hunt, cmd)
}

func (r *resources) runHunt(
	ctx context.Context,
	owner string,
	in huntQuery,
	handle string,
	cmd gamelink.Hunt,
) (huntResult, error) {
	var out huntResult
	kind := slices.Index(huntKinds, in.Kind)
	if kind < 0 || in.Limit > 256 ||
		kind == 0 &&
			(cmd.Action >= gamelink.HuntNext && cmd.Action <= gamelink.HuntMark || cmd.Action == gamelink.HuntClear) {
		return out, errors.New("INVALID_ARGUMENT: check target kind and page size")
	}
	cmd.Kind, cmd.Offset, cmd.Limit = uint8(kind), in.Offset, in.Limit
	if cmd.Limit == 0 {
		cmd.Limit = 64
	}
	id, state, err := r.monitor.Hunt(ctx, owner, in.Session, handle, cmd)
	if err != nil {
		return out, err
	}
	out.Hunt, out.Enabled, out.Reserved, out.Frame = id, state.Enabled, state.Busy, frame(state.Frame)
	out.Mode = "unset"
	if int(state.Mode) < len(markingModes) {
		out.Mode = markingModes[state.Mode]
	}
	for i, k := range huntKinds {
		if state.Supported&(1<<i) != 0 {
			out.Supported = append(out.Supported, k)
		}
	}
	out.Selected, err = huntTargets(state.Selected)
	if err != nil {
		return out, err
	}
	out.Related, err = huntTargets(state.Related)
	if err != nil {
		return out, err
	}
	out.Truncated = state.Truncated
	out.Visited.Items, err = huntTargets(state.Visited)
	out.Visited.Total = int(state.Total)
	if next := int(in.Offset) + len(state.Visited); next < int(state.Total) {
		out.Visited.Next = &next
	}
	return out, err
}
