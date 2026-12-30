package gamemcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
	"nahida.live/desktop/internal/gamelink"
)

type matchQuery struct {
	Action          string   `json:"action" jsonschema:"save_baseline, list_baselines, delete_baseline, match or match_shaders"`
	Session         string   `json:"session,omitempty"`
	Capture         string   `json:"capture,omitempty"`
	BeforeCapture   string   `json:"before_capture,omitempty" jsonschema:"Same-session capture instead of a saved baseline"`
	Baseline        string   `json:"baseline,omitempty"`
	Label           string   `json:"label,omitempty"`
	Include         []string `json:"include,omitempty" jsonschema:"Resource types for a new reference: textures, buffers or shaders"`
	Hashes          []string `json:"hashes,omitempty" jsonschema:"match_shaders requires one old hash. With save_baseline and no capture, supply up to 64 live shader hashes."`
	Stage           string   `json:"stage,omitempty" jsonschema:"Optional stage for match_shaders"`
	Mod             string   `json:"mod,omitempty" jsonschema:"Group/card folder or group/card ID relative to Mods. Requires read permission."`
	TopK            int      `json:"top_k,omitempty" jsonschema:"1 to 10, default 3"`
	IncludeEvidence *bool    `json:"include_evidence,omitempty"`
	Offset          int      `json:"offset,omitempty"`
	Limit           int      `json:"limit,omitempty"`
}

type matchResult struct {
	ShaderMatches   *shaderResults                 `json:"shader_matches,omitempty"`
	ShaderReference string                         `json:"shader_reference,omitempty"`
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
	case "match_shaders":
		return r.matchShaders(ctx, owner, in)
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
		var meta gamecontrol.Baseline
		if in.Capture == "" && len(in.Hashes) > 0 {
			if !r.permissions.Read {
				return out, errors.New("PERMISSION_DENIED: read required for runtime shaders")
			}
			hashes := make([]uint64, len(in.Hashes))
			for i, value := range in.Hashes {
				hashes[i], err = parseHash(value)
				if err != nil {
					return out, err
				}
			}
			meta, err = r.monitor.SaveShaderBaseline(ctx, owner, in.Session, in.Label, hashes)
		} else {
			meta, err = r.monitor.SaveBaseline(ctx, owner, in.Session, in.Capture, in.Label, in.Include)
		}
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

func (r *resources) matchShaders(ctx context.Context, owner string, in matchQuery) (matchResult, error) {
	var out matchResult
	if !r.permissions.Read {
		return out, errors.New("PERMISSION_DENIED: read required for shader matching")
	}
	if len(in.Hashes) != 1 || (in.Baseline == "") == (in.BeforeCapture == "") || in.Offset < 0 || in.Offset > 131072 ||
		in.Limit < 0 ||
		in.Limit > 200 {
		return out, errors.New("INVALID_ARGUMENT: specify one old hash and a baseline or before_capture")
	}
	hash, err := parseHash(in.Hashes[0])
	if err != nil {
		return out, err
	}
	var ref frameanalysis.Inventory
	if in.Baseline != "" {
		ref, err = r.monitor.LoadBaseline(ctx, in.Session, in.Baseline)
	} else {
		ref, err = r.monitor.Reference(ctx, owner, in.Session, in.BeforeCapture, []string{"shaders"})
	}
	if err != nil {
		return out, err
	}
	out.ReferenceIssues = ref.Issues
	canonical := fmt.Sprintf("%016x", hash)
	var record []byte
	for _, item := range ref.Resources {
		if item.Kind != "shader" || !strings.EqualFold(item.Hash, canonical) ||
			in.Stage != "" && in.Stage != item.Slot {
			continue
		}
		if record != nil {
			return out, errors.New("AMBIGUOUS_SHADER: select the stage")
		}
		if len(item.ShaderRecord) == 0 {
			return out, errors.New("NO_SHADER_RECORD: recapture the reference before matching")
		}
		record = item.ShaderRecord
	}
	if record == nil {
		return out, errors.New("NO_SHADER_RECORD: old shader not found")
	}
	batch, err := r.monitor.Shaders(owner, in.Session)
	if err != nil {
		return out, err
	}
	defer batch.Close()
	id, err := batch.Import(record)
	if err != nil {
		return out, err
	}
	scope, partial, err := batch.Scope(ctx, in.Capture)
	if err != nil {
		return out, err
	}
	if in.Limit == 0 {
		in.Limit = 50
	}
	reply, _, err := batch.Query(
		ctx,
		gamelink.ShaderQuery{Reference: id, Mode: 1, Limit: uint16(in.Limit), Offset: uint32(in.Offset), Scope: scope},
	)
	if err != nil {
		return out, err
	}
	out.ShaderReference, err = batch.Handle(id)
	if err != nil {
		return out, err
	}
	results, err := shaderResultsPage(batch, reply, uint32(in.Offset), partial)
	out.ShaderMatches = &results
	return out, err
}
