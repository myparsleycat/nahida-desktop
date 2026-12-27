package gamemcp

import (
	"context"
	"errors"
	"slices"
	"strings"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
)

type matchQuery struct {
	Action          string   `json:"action" jsonschema:"save_baseline, list_baselines, delete_baseline or match"`
	Session         string   `json:"session,omitempty"`
	Capture         string   `json:"capture,omitempty"`
	BeforeCapture   string   `json:"before_capture,omitempty" jsonschema:"Same-session capture instead of a saved baseline"`
	Baseline        string   `json:"baseline,omitempty"`
	Label           string   `json:"label,omitempty"`
	Include         []string `json:"include,omitempty" jsonschema:"Resource types for a new reference: textures, buffers or shaders"`
	Hashes          []string `json:"hashes,omitempty"`
	Mod             string   `json:"mod,omitempty" jsonschema:"Group/card folder or group/card ID relative to Mods. Requires read permission."`
	TopK            int      `json:"top_k,omitempty" jsonschema:"1 to 10, default 3"`
	IncludeEvidence *bool    `json:"include_evidence,omitempty"`
	Offset          int      `json:"offset,omitempty"`
	Limit           int      `json:"limit,omitempty"`
}

type matchResult struct {
	Baselines       []gamecontrol.Baseline         `json:"baselines,omitempty"`
	Deleted         string                         `json:"deleted,omitempty"`
	Matches         *page[frameanalysis.HashMatch] `json:"matches,omitempty"`
	ReferenceIssues []string                       `json:"reference_issues,omitempty"`
	Issues          []string                       `json:"issues,omitempty"`
}

func (r *resources) matchHashes(ctx context.Context, owner string, in matchQuery) (matchResult, error) {
	var out matchResult
	var err error
	switch in.Action {
	case "list_baselines":
		out.Baselines, err = r.monitor.ListBaselines(ctx)
		return out, err
	case "delete_baseline", "save_baseline":
		if !r.permissions.Control {
			return out, errors.New("PERMISSION_DENIED: control required for baseline changes")
		}
		if in.Action == "delete_baseline" {
			if err = r.monitor.DeleteBaseline(ctx, in.Baseline); err == nil {
				out.Deleted = in.Baseline
			}
			return out, err
		}
		meta, err := r.monitor.SaveBaseline(ctx, owner, in.Session, in.Capture, in.Label, in.Include)
		if err == nil {
			out.Baselines = []gamecontrol.Baseline{meta}
		}
		return out, err
	case "match":
	default:
		return out, errors.New("INVALID_ARGUMENT: unknown matching action")
	}
	if (in.BeforeCapture == "") == (in.Baseline == "") || in.Capture == "" || in.TopK < 0 || in.TopK > 10 ||
		in.Mod != "" && len(in.Hashes) > 0 ||
		in.Baseline != "" && len(in.Include) > 0 {
		return out, errors.New("INVALID_ARGUMENT: select a capture and one reference, and check filters")
	}
	if in.Mod != "" && !r.permissions.Read {
		return out, errors.New("PERMISSION_DENIED: read required for mod inventory")
	}
	if in.TopK == 0 {
		in.TopK = 3
	}
	var ref frameanalysis.Inventory
	if in.Baseline != "" {
		ref, err = r.monitor.LoadBaseline(ctx, in.Session, in.Baseline)
	} else {
		ref, err = r.monitor.Reference(ctx, owner, in.Session, in.BeforeCapture, in.Include)
	}
	if err != nil {
		return out, err
	}
	out.ReferenceIssues = ref.Issues
	hashes := in.Hashes
	if in.Mod != "" {
		hashes, err = r.monitor.OverrideHashes(ctx, in.Session, in.Mod)
		if err != nil {
			return out, err
		}
	} else if len(hashes) == 0 {
		hashes = ref.Hashes()
	} else {
		for i, h := range hashes {
			hashes[i] = strings.ToLower(h)
		}
		slices.Sort(hashes)
		hashes = slices.Compact(hashes)
	}
	window, err := paginate(listing{Offset: in.Offset, Limit: in.Limit}, hashes, func(string) bool { return true })
	if err != nil {
		return out, err
	}
	matches, issues, err := r.monitor.MatchHashes(
		ctx,
		owner,
		in.Session,
		in.Capture,
		ref,
		window.Items,
		in.TopK,
		in.IncludeEvidence == nil || *in.IncludeEvidence,
	)
	if err != nil {
		return out, err
	}
	out.Issues = issues
	result, err := paginate(listing{Limit: len(matches)}, matches, func(frameanalysis.HashMatch) bool { return true })
	if err != nil {
		return out, err
	}
	result.Total = window.Total
	if result.Next != nil {
		*result.Next += in.Offset
	} else {
		result.Next = window.Next
	}
	out.Matches = &result
	return out, nil
}
