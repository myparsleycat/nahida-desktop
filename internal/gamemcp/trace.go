package gamemcp

import (
	"context"
	"errors"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
)

type traceQuery struct {
	target
	gamecontrol.DrawRef
	frameanalysis.TraceOptions
	Compare *gamecontrol.DrawRef `json:"compare,omitempty"`
}

func (r *resources) traceOverride(ctx context.Context, owner string, in traceQuery) (frameanalysis.Trace, error) {
	if in.View == "first_difference" && in.Compare == nil {
		return frameanalysis.Trace{}, errors.New("INVALID_ARGUMENT: first_difference requires compare")
	}
	trace, err := r.monitor.TraceOverride(ctx, owner, in.Session, in.DrawRef, in.TraceOptions)
	if err != nil {
		return frameanalysis.Trace{}, err
	}
	if in.Compare != nil {
		other, err := r.monitor.TraceOverride(ctx, owner, in.Session, *in.Compare, in.TraceOptions)
		if err != nil {
			return frameanalysis.Trace{}, err
		}
		trace.Compare(other)
	} else {
		trace.Page(in.TraceOptions)
	}
	return trace, nil
}
