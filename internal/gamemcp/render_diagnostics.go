package gamemcp

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nahida.live/desktop/internal/gamelink"
)

type diagnosticStart struct {
	target
	Trial      string `json:"trial,omitempty" jsonschema:"Active variable trial ID when starting during your trial"`
	Mode       string `json:"mode,omitempty" jsonschema:"failures (default), dependencies for queue decisions, or lod for automatic Blend matching"`
	DurationMS uint32 `json:"duration_ms,omitempty" jsonschema:"Recording window up to 120000 ms. Defaults to 30000."`
}

type diagnosticID struct {
	target
	Diagnostics string `json:"diagnostics" jsonschema:"Private handle from xxmi_begin_diagnostics"`
}

type diagnosticSummary struct {
	Diagnostics      string         `json:"diagnostics"`
	Mode             string         `json:"mode"`
	Recording        bool           `json:"recording"`
	ElapsedMS        uint32         `json:"elapsed_ms"`
	Failures         uint64         `json:"failure_events"`
	Dependencies     uint64         `json:"dependency_events"`
	LostFailures     uint64         `json:"overwritten_failures"`
	LostDependencies uint64         `json:"overwritten_dependencies"`
	Reasons          map[string]int `json:"retained_by_stage_and_reason"`
}

type diagnosticQuery struct {
	diagnosticID
	After uint64 `json:"after,omitempty" jsonschema:"Exclusive event sequence. Start at zero and continue with next_after."`
	Limit int    `json:"limit,omitempty" jsonschema:"1 to 128 events. Defaults to 64."`
}

type diagnosticEvent struct {
	Sequence   uint64  `json:"sequence"`
	Frame      string  `json:"frame"`
	ElapsedMS  uint32  `json:"elapsed_ms"`
	Stage      string  `json:"stage"`
	Reason     string  `json:"reason"`
	List       uint32  `json:"command_list,omitempty"`
	Producer   uint32  `json:"producer,omitempty"`
	Consumer   uint32  `json:"consumer,omitempty"`
	Fence      uint32  `json:"fence,omitempty"`
	Required   string  `json:"required,omitempty"`
	Completed  string  `json:"completed,omitempty"`
	Generation string  `json:"generation,omitempty"`
	Shader     string  `json:"shader,omitempty"`
	Index      string  `json:"index_hash,omitempty"`
	Output     string  `json:"output_hash,omitempty"`
	UV         string  `json:"uv_hash,omitempty"`
	Blend      string  `json:"blend_hash,omitempty"`
	Candidates *uint32 `json:"candidates,omitempty"`
}

type diagnosticEvents struct {
	diagnosticSummary
	Items     []diagnosticEvent `json:"items"`
	NextAfter uint64            `json:"next_after"`
	More      bool              `json:"more"`
}

func diagnosticReport(id string, state gamelink.RenderDiagnosticState) (diagnosticSummary, error) {
	out := diagnosticSummary{
		Diagnostics: id, Mode: "failures", Recording: state.Recording, ElapsedMS: state.ElapsedMS,
		Failures: state.Failures, Dependencies: state.Dependencies, Reasons: make(map[string]int),
		LostFailures: state.Failures, LostDependencies: state.Dependencies,
	}
	switch state.Mode {
	case gamelink.DiagnosticsDependencies:
		out.Mode = "dependencies"
	case gamelink.DiagnosticsLOD:
		out.Mode = "lod"
	}
	for _, reason := range state.Reasons {
		remaining := &out.LostFailures
		if reason.Stage == "dependency" || state.Mode == gamelink.DiagnosticsLOD && reason.Stage == "lod" {
			remaining = &out.LostDependencies
		}
		key := reason.Stage + "." + reason.Reason
		if reason.Count == 0 || out.Reasons[key] != 0 || uint64(reason.Count) > *remaining {
			return diagnosticSummary{}, errors.New("PROTOCOL_ERROR: inconsistent diagnostic counts")
		}
		*remaining -= uint64(reason.Count)
		out.Reasons[key] = int(reason.Count)
	}
	if state.Failures-out.LostFailures != min(state.Failures, gamelink.MaxRenderFailures) ||
		state.Dependencies-out.LostDependencies != min(state.Dependencies, gamelink.MaxRenderDependencies) {
		return diagnosticSummary{}, errors.New("PROTOCOL_ERROR: inconsistent diagnostic history")
	}
	return out, nil
}

func (r *resources) diagnosticSummary(
	ctx context.Context,
	owner string,
	in diagnosticID,
	action uint8,
) (diagnosticSummary, error) {
	id, state, err := r.monitor.RenderDiagnostics(
		ctx,
		owner,
		in.Session,
		in.Diagnostics,
		"",
		gamelink.RenderDiagnostics{Action: action},
	)
	if err != nil {
		return diagnosticSummary{}, err
	}
	return diagnosticReport(id, state)
}

func (r *resources) beginDiagnostics(ctx context.Context, owner string, in diagnosticStart) (diagnosticSummary, error) {
	cmd := gamelink.RenderDiagnostics{
		Action:     gamelink.DiagnosticsBegin,
		Mode:       gamelink.DiagnosticsFailures,
		DurationMS: in.DurationMS,
	}
	switch in.Mode {
	case "", "failures":
	case "dependencies":
		cmd.Mode = gamelink.DiagnosticsDependencies
	case "lod":
		cmd.Mode = gamelink.DiagnosticsLOD
	default:
		return diagnosticSummary{}, errors.New("INVALID_ARGUMENT: mode must be failures, dependencies or lod")
	}
	if cmd.DurationMS == 0 {
		cmd.DurationMS = 30000
	}
	if cmd.DurationMS > 120000 {
		return diagnosticSummary{}, errors.New("INVALID_ARGUMENT: duration_ms exceeds 120000")
	}
	id, state, err := r.monitor.RenderDiagnostics(ctx, owner, in.Session, "", in.Trial, cmd)
	if err != nil {
		return diagnosticSummary{}, err
	}
	return diagnosticReport(id, state)
}

func (r *resources) diagnosticEvents(
	ctx context.Context,
	owner string,
	in diagnosticQuery,
	queues bool,
) (diagnosticEvents, error) {
	if in.Limit < 0 || in.Limit > 128 {
		return diagnosticEvents{}, errors.New("INVALID_ARGUMENT: limit must be 1..128")
	}
	if in.Limit == 0 {
		in.Limit = 64
	}
	cmd := gamelink.RenderDiagnostics{After: in.After, Limit: uint16(in.Limit), Queues: queues}
	id, state, err := r.monitor.RenderDiagnostics(ctx, owner, in.Session, in.Diagnostics, "", cmd)
	if err != nil {
		return diagnosticEvents{}, err
	}
	summary, err := diagnosticReport(id, state)
	if err != nil {
		return diagnosticEvents{}, err
	}
	out := diagnosticEvents{
		diagnosticSummary: summary, NextAfter: state.NextAfter, More: state.More,
		Items: make([]diagnosticEvent, 0, len(state.Events)),
	}
	previous := in.After
	for i := range state.Events {
		e := &state.Events[i]
		if e.Sequence <= previous || e.Sequence > state.NextAfter || e.ElapsedMS > state.ElapsedMS ||
			summary.Reasons[e.Stage+"."+e.Reason] == 0 ||
			queues && e.Stage != "queue" && e.Stage != "dependency" && e.Stage != "cannot_wait" {
			return diagnosticEvents{}, errors.New("PROTOCOL_ERROR: inconsistent diagnostic page")
		}
		previous = e.Sequence
		item := diagnosticEvent{
			Sequence: e.Sequence, Frame: strconv.FormatUint(e.Frame, 10), ElapsedMS: e.ElapsedMS,
			Stage: e.Stage, Reason: e.Reason, List: e.List, Producer: e.Producer, Consumer: e.Consumer, Fence: e.Fence,
		}
		if e.Fence != 0 || e.Required != 0 || e.Completed != 0 {
			item.Required = strconv.FormatUint(e.Required, 10)
			item.Completed = strconv.FormatUint(e.Completed, 10)
		}
		if state.Mode == gamelink.DiagnosticsLOD {
			item.Generation = strconv.FormatUint(e.Generation, 10)
			item.Shader = fmt.Sprintf("%016x", e.Shader)
			item.Index = fmt.Sprintf("%08x", e.Index)
			item.Output = fmt.Sprintf("%08x", e.Output)
			item.UV = fmt.Sprintf("%08x", e.UV)
			item.Blend = fmt.Sprintf("%08x", e.Blend)
			item.Candidates = &e.Candidates
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

func (r *resources) bindRenderDiagnostics(server *mcp.Server) {
	ownedTool(
		r,
		server,
		"xxmi_begin_diagnostics",
		"Record render events before reproducing a fault. D3D12 failures and dependencies require render_diagnostics. Mode lod requires lod_diagnostics and auto_lod enabled. Recording may affect timing.",
		false,
		r.beginDiagnostics,
	)
	ownedTool(
		r,
		server,
		"xxmi_get_diagnostic_summary",
		"Read total event counts, overwrites and reasons in the retained history. One fault may produce multiple events.",
		true,
		func(ctx context.Context, owner string, in diagnosticID) (diagnosticSummary, error) {
			return r.diagnosticSummary(ctx, owner, in, gamelink.DiagnosticsQuery)
		},
	)
	ownedTool(
		r,
		server,
		"xxmi_list_diagnostic_events",
		"Read ordered render events. History holds 256 failures and up to 4096 queue or LOD decisions. LOD mode reports Blend inputs and submission separately. Submission does not establish GPU completion.",
		true,
		func(ctx context.Context, owner string, in diagnosticQuery) (diagnosticEvents, error) {
			return r.diagnosticEvents(ctx, owner, in, false)
		},
	)
	ownedTool(
		r,
		server,
		"xxmi_get_queue_dependencies",
		"Read queue failures and recorded submission decisions. IDs are local to this recording. A submitted wait does not establish GPU completion.",
		true,
		func(ctx context.Context, owner string, in diagnosticQuery) (diagnosticEvents, error) {
			return r.diagnosticEvents(ctx, owner, in, true)
		},
	)
	ownedTool(r, server, "xxmi_end_diagnostics",
		"Stop recording and freeze history for up to five minutes or until the next recording or disconnect.",
		false, func(ctx context.Context, owner string, in diagnosticID) (diagnosticSummary, error) {
			return r.diagnosticSummary(ctx, owner, in, gamelink.DiagnosticsEnd)
		})
}
