package gamemcp

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamelink"
)

type resources struct {
	permissions Permissions
	monitor     *gamecontrol.Monitor
	local       bool
	mu          sync.Mutex
	owners      map[*mcp.ServerSession]string
	clients     sync.WaitGroup
}

func (r *resources) sessionOwner(session *mcp.ServerSession) string {
	// Both local streams and stateless HTTP lack SDK session IDs. Only streams
	// stay connected across requests and have a disconnect to release leases.
	if !r.local && session.ID() == "" {
		return gamecontrol.StatelessOwner
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if owner := r.owners[session]; owner != "" {
		return owner
	}
	owner := rand.Text()
	r.owners[session] = owner
	r.clients.Go(func() {
		_ = session.Wait()
		r.monitor.Release(owner)
		r.mu.Lock()
		delete(r.owners, session)
		r.mu.Unlock()
	})
	return owner
}

func ownedTool[I, O any](
	r *resources,
	server *mcp.Server,
	name, description string,
	readOnly bool,
	run func(context.Context, string, I) (O, error),
) {
	mcp.AddTool(
		server,
		&mcp.Tool{Name: name, Description: description, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnly}},
		func(ctx context.Context, req *mcp.CallToolRequest, in I) (*mcp.CallToolResult, O, error) {
			out, err := run(ctx, r.sessionOwner(req.Session), in)
			return nil, out, err
		},
	)
}

type subscriptionID struct {
	Subscription string `json:"subscription" jsonschema:"Private handle returned by xxmi_subscribe"`
}

type eventQuery struct {
	subscriptionID
	After   uint64 `json:"after,omitempty" jsonschema:"Previous cursor, exclusive. Defaults to zero."`
	Limit   int    `json:"limit,omitempty" jsonschema:"Maximum events from 1 to 128. Defaults to 64."`
	WaitMS  int    `json:"wait_ms,omitempty" jsonschema:"Wait up to 45000 ms for a match. Zero returns immediately."`
	Collect bool   `json:"collect,omitempty" jsonschema:"Wait until the deadline or limit even after the first match"`
}

type preview struct {
	assignments
	DurationMS uint32 `json:"duration_ms" jsonschema:"Runtime deadline from 100 to 300000 ms, applied on the render thread"`
}

type endTrial struct {
	target
	Trial string `json:"trial" jsonschema:"Private handle returned by xxmi_begin_trial"`
}

type trialState struct {
	Trial     string   `json:"trial"`
	Frame     string   `json:"frame"`
	Status    string   `json:"status"`
	Preserved []string `json:"preserved,omitempty" jsonschema:"Variables left untouched because a later edit or transition took priority"`
}

func (r *resources) bind(server *mcp.Server, p Permissions) {
	if p.Profile {
		r.bindProfiling(server)
		r.bindRenderDiagnostics(server)
	}
	r.permissions = p
	r.bindCollection(server)
	if p.Analysis {
		r.bindAnalysis(server)
	}
	if p.Read {
		ownedTool(
			r,
			server,
			"xxmi_subscribe",
			"Collect selected game events for five minutes after each read. Key bindings and active mods are sampled at 500 ms intervals. Diagnostics refresh on reload.",
			true,
			r.subscribe,
		)
		ownedTool(
			r,
			server,
			"xxmi_read_events",
			"Read matching events after a cursor. Use wait_ms to wait or collect. On lost=true refresh state. Time is Unix milliseconds. Frames are decimal strings.",
			true,
			r.read,
		)
		ownedTool(
			r,
			server,
			"xxmi_unsubscribe",
			"Stop collecting events and release this subscription.",
			true,
			r.unsubscribe,
		)
	}
	if p.Read && p.Control {
		ownedTool(
			r,
			server,
			"xxmi_trigger_binding",
			"Run one INI key action via its listener. Use binding_id from xxmi_get_key_bindings and a unique operation_id. Release holds from the same session. Recheck state after timeout.",
			false,
			r.triggerBinding,
		)
	}
	if p.Control {
		ownedTool(
			r,
			server,
			"xxmi_begin_trial",
			"Preview an entire variable batch without persisting it. Only one trial per game. End it explicitly. The DLL restores on expiry, reload or Desktop disconnect at the next render opportunity.",
			false,
			r.beginTrial,
		)
		ownedTool(
			r,
			server,
			"xxmi_end_trial",
			"Restore a trial and report later edits preserved by the game. If restoration is unconfirmed, check the game before continuing.",
			false,
			r.endTrial,
		)
	}
}

func (r *resources) subscribe(ctx context.Context, owner string, in gamecontrol.EventFilter) (subscriptionID, error) {
	for _, kind := range in.Kinds {
		if (kind == "analysis" || kind == "hunting") && !r.permissions.Analysis {
			return subscriptionID{}, errors.New("PERMISSION_DENIED: analysis")
		}
	}
	if len(in.Names) > 0 {
		if err := validateNames(in.Names); err != nil {
			return subscriptionID{}, err
		}
	}
	id, err := r.monitor.Subscribe(ctx, owner, in)
	return subscriptionID{id}, err
}

func (r *resources) read(ctx context.Context, owner string, in eventQuery) (gamecontrol.EventBatch, error) {
	if in.Limit == 0 {
		in.Limit = 64
	}
	if in.WaitMS < 0 || in.WaitMS > 45000 {
		return gamecontrol.EventBatch{}, errors.New("INVALID_ARGUMENT: wait_ms must be 0..45000")
	}
	return r.monitor.Read(
		ctx,
		owner,
		in.Subscription,
		in.After,
		in.Limit,
		time.Duration(in.WaitMS)*time.Millisecond,
		in.Collect,
	)
}

func (r *resources) unsubscribe(ctx context.Context, owner string, in subscriptionID) (struct{}, error) {
	return struct{}{}, r.monitor.Unsubscribe(ctx, owner, in.Subscription)
}

func (r *resources) beginTrial(ctx context.Context, owner string, in preview) (trialState, error) {
	vars, err := in.validate()
	if err != nil {
		return trialState{}, err
	}
	if in.DurationMS < 100 || in.DurationMS > 300000 {
		return trialState{}, errors.New("INVALID_ARGUMENT: duration_ms must be 100..300000")
	}
	id, reply, err := r.monitor.BeginTrial(ctx, owner, in.Session, vars, in.DurationMS)
	if err != nil {
		return trialState{}, err
	}
	return trialState{Trial: id, Frame: frame(reply.Frame), Status: "active"}, nil
}

func (r *resources) endTrial(ctx context.Context, owner string, in endTrial) (trialState, error) {
	reply, err := r.monitor.EndTrial(ctx, owner, in.Session, in.Trial)
	if err != nil {
		return trialState{}, err
	}
	var status string
	switch reply.Status {
	case gamelink.TrialActive:
		return trialState{}, errors.New("RESTORE_UNCONFIRMED: trial still active")
	case gamelink.TrialEnded:
		status = "ended"
	case gamelink.TrialExpired:
		status = "expired"
	case gamelink.TrialReloaded:
		status = "reloaded"
	}
	return trialState{in.Trial, frame(reply.Frame), status, reply.Preserved}, nil
}
