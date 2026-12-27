package gamemcp

import (
	"context"
	"errors"
	"reflect"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
)

type snapshotQuery struct {
	listing
	Snapshot string `json:"snapshot" jsonschema:"Private ID from xxmi_collect"`
	Image    bool   `json:"image,omitempty" jsonschema:"Include the saved PNG in the response"`
}

type snapshotResult struct {
	gamecontrol.SnapshotInfo
	Data page[gamecontrol.StateEntry] `json:"data"`
}

func (r *resources) readSnapshot(
	_ context.Context,
	req *mcp.CallToolRequest,
	in snapshotQuery,
) (*mcp.CallToolResult, snapshotResult, error) {
	var out snapshotResult
	snapshot, err := r.monitor.Snapshot(r.sessionOwner(req.Session), in.Session, in.Snapshot)
	if err != nil {
		return nil, out, err
	}
	out.SnapshotInfo = snapshot.Info
	out.Data, err = paginate(in.listing, snapshot.Rows, func(e gamecontrol.StateEntry) bool {
		return in.matches(e.Kind, e.Name, e.Section, e.Message, e.Level)
	})
	if err != nil || !in.Image {
		return nil, out, err
	}
	if len(snapshot.PNG) == 0 {
		return nil, out, errors.New("NO_SCREEN: collect with screen=true")
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.ImageContent{MIMEType: "image/png", Data: snapshot.PNG}},
	}, out, nil
}

type snapshotPair struct {
	listing
	Before     string `json:"before"`
	After      string `json:"after"`
	Region     *crop  `json:"region,omitempty" jsonschema:"Rectangle in saved image pixels, measured from top left"`
	Channel    string `json:"channel,omitempty" jsonschema:"rgb (default), rgba, r, g, b or a"`
	SkipScreen bool   `json:"skip_screen,omitempty"`
}

type snapshotDiff struct {
	Before  gamecontrol.SnapshotInfo      `json:"before"`
	After   gamecontrol.SnapshotInfo      `json:"after"`
	Changes page[gamecontrol.StateChange] `json:"changes"`
	Screen  *frameanalysis.Difference     `json:"screen,omitempty"`
}

func (r *resources) compareSnapshots(ctx context.Context, owner string, in snapshotPair) (snapshotDiff, error) {
	var out snapshotDiff
	a, err := r.monitor.Snapshot(owner, in.Session, in.Before)
	if err != nil {
		return out, err
	}
	b, err := r.monitor.Snapshot(owner, in.Session, in.After)
	if err != nil {
		return out, err
	}
	out.Before, out.After = a.Info, b.Info
	changes, err := a.Changes(b)
	if err != nil {
		return out, err
	}
	out.Changes, err = paginate(in.listing, changes, func(c gamecontrol.StateChange) bool {
		for _, e := range []*gamecontrol.StateEntry{c.Before, c.After} {
			if e != nil && in.matches(e.Kind, e.Name, e.Section, e.Message, e.Level) {
				return true
			}
		}
		return false
	})
	if err != nil {
		return out, err
	}
	if in.SkipScreen || len(a.PNG) == 0 && len(b.PNG) == 0 {
		if in.Region != nil || in.Channel != "" {
			return out, errors.New("INVALID_ARGUMENT: screen options require two images")
		}
		return out, nil
	}
	if in.Channel == "" {
		in.Channel = "rgb"
	}
	rect, err := in.Region.rectangle()
	if err != nil {
		return out, err
	}
	diff, err := r.monitor.CompareScreens(ctx, a, b, rect, in.Channel)
	if err != nil {
		return out, err
	}
	out.Screen = &diff
	return out, nil
}

type drawPair struct {
	listing
	Before gamecontrol.DrawRef `json:"before"`
	After  gamecontrol.DrawRef `json:"after"`
}
type drawDiff struct {
	Issues      []string                          `json:"issues,omitempty"`
	Before      frameanalysis.Draw                `json:"before"`
	After       frameanalysis.Draw                `json:"after"`
	CallChanged bool                              `json:"call_changed"`
	Bindings    page[frameanalysis.BindingChange] `json:"binding_changes"`
}

func (r *resources) compareDraws(ctx context.Context, owner string, in drawPair) (drawDiff, error) {
	var out drawDiff
	var calls [2]frameanalysis.Draw
	for i, ref := range []gamecontrol.DrawRef{in.Before, in.After} {
		index, err := r.monitor.Index(ctx, owner, in.Session, ref.Capture)
		if err != nil {
			return out, err
		}
		d, ok := index.Draw(ref.Draw)
		if !ok {
			return out, errors.New("UNKNOWN_DRAW")
		}
		calls[i] = d
		if len(index.BindingIssues) != 0 {
			out.Issues = index.BindingIssues
		}
	}
	out.Before, out.After = calls[0], calls[1]
	changes, incomplete := calls[0].BindingChanges(calls[1])
	if incomplete {
		out.Issues = append(out.Issues, "INCOMPLETE_BINDING_METADATA")
	}
	for i := range calls {
		calls[i].Bindings = nil
		calls[i].Frame, calls[i].Number, calls[i].ID = 0, 0, ""
	}
	out.CallChanged = !reflect.DeepEqual(calls[0], calls[1])
	var err error
	out.Bindings, err = paginate(in.listing, changes, func(c frameanalysis.BindingChange) bool {
		for _, b := range []*frameanalysis.Binding{c.Before, c.After} {
			if b != nil && in.matches(b.Slot, b.Hash, b.Original) {
				return true
			}
		}
		return false
	})
	return out, err
}

func (r *resources) bindCollection(server *mcp.Server) {
	p := r.permissions
	if !p.Read && !p.Screen && !p.Analysis && !p.Profile {
		return
	}
	ownedTool(
		r,
		server,
		"xxmi_collect",
		"Collect an immediate or conditional snapshot. Use a variable event, recently active INI, diagnostic, draw search in a new analysis or spike in a new profile. Poll returned jobs separately. Draw and spike triggers are evaluated when their window closes. Later actions cannot recover past frames. Check status and issues.",
		!p.Analysis && !p.Profile,
		r.collect,
	)
	mcp.AddTool(
		server,
		&mcp.Tool{
			Name:        "xxmi_get_snapshot",
			Description: "Read saved values, active mods, diagnostics and optional PNG. Times are Unix milliseconds. Screen times bracket capture, not a game frame. The newest 12 snapshots expire after 15 minutes or disconnect.",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		},
		r.readSnapshot,
	)
	ownedTool(
		r,
		server,
		"xxmi_compare_snapshots",
		"Compare snapshots with the same selections. Missing before means added, missing after means removed. Screen errors are absolute channel differences in 0..255. Use skip_screen for state only.",
		true,
		r.compareSnapshots,
	)
	if p.Analysis {
		ownedTool(
			r,
			server,
			"xxmi_compare_draws",
			"Compare two logged calls and bindings by slot. Ignores capture-relative IDs, frame, draw number and dump file names. Missing before or after indicates an added or removed slot. Equal metadata does not guarantee identical pixels.",
			true,
			r.compareDraws,
		)
	}
}
