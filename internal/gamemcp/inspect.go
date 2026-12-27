package gamemcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamelink"
)

type listing struct {
	target
	Offset int    `json:"offset,omitempty" jsonschema:"Zero-based offset after filtering"`
	Limit  int    `json:"limit,omitempty" jsonschema:"Page size (1 to 200; default 50)"`
	Filter string `json:"filter,omitempty" jsonschema:"Case-insensitive substring of a path, section, message or hash"`
}

type recent struct {
	listing
	Window uint32 `json:"window_frames,omitempty" jsonschema:"Recent frames to inspect (1 to 600; default 60)"`
}

type bindingQuery struct {
	recent
	ActiveOnly bool `json:"active_only,omitempty"`
}

type page[T any] struct {
	Items []T  `json:"items"`
	Total int  `json:"total"`
	Next  *int `json:"next_offset,omitempty"`
}

func (in listing) matches(fields ...string) bool {
	if in.Filter == "" {
		return true
	}
	filter := strings.ToLower(in.Filter)
	for _, field := range fields {
		if strings.Contains(strings.ToLower(field), filter) {
			return true
		}
	}
	return false
}

func paginate[T any](in listing, rows []T, match func(T) bool) (page[T], error) {
	if in.Offset < 0 || in.Limit < 0 || in.Limit > 200 || len(in.Filter) > 512 {
		return page[T]{}, errors.New("INVALID_ARGUMENT: invalid page or filter")
	}
	if in.Limit == 0 {
		in.Limit = 50
	}
	out := page[T]{Items: make([]T, 0, min(in.Limit, len(rows)))}
	budget := 256 << 10
	for _, row := range rows {
		if !match(row) {
			continue
		}
		out.Total++
		if out.Total <= in.Offset || out.Next != nil {
			continue
		}
		data, err := json.Marshal(row)
		if err != nil {
			return page[T]{}, fmt.Errorf("INVALID_DATA: %w", err)
		}
		if len(out.Items) == in.Limit || len(data) > budget {
			if len(out.Items) == 0 {
				return page[T]{}, errors.New("RESPONSE_TOO_LARGE: one record exceeds the page budget")
			}
			next := out.Total - 1
			out.Next = &next
			continue
		}
		budget -= len(data)
		out.Items = append(out.Items, row)
	}
	return out, nil
}

type activeMod struct {
	Path      string `json:"ini_path"`
	LastFrame string `json:"last_frame"`
	Hits      uint32 `json:"hit_count"`
}

type conflict struct {
	Kind      string   `json:"kind"`
	Hash      string   `json:"hash"`
	LastFrame string   `json:"last_frame"`
	Paths     []string `json:"ini_paths"`
}

type activeResult struct {
	Frame     string          `json:"frame"`
	Mods      page[activeMod] `json:"mods"`
	Conflicts page[conflict]  `json:"conflicts"`
}

func (t gameTools) active(ctx context.Context, in recent) (activeResult, error) {
	if in.Window > 600 {
		return activeResult{}, errors.New("INVALID_ARGUMENT: window_frames exceeds 600")
	}
	reply, err := t.games.ActiveMods(ctx, in.Session, in.Window)
	if err != nil {
		return activeResult{}, err
	}
	mods := make([]activeMod, len(reply.Mods))
	for i, m := range reply.Mods {
		mods[i] = activeMod{m.IniPath, frame(m.LastFrame), m.HitCount}
	}
	conflicts := make([]conflict, len(reply.Conflicts))
	for i, c := range reply.Conflicts {
		kind := "unknown"
		hash := fmt.Sprintf("%016x", c.Hash)
		switch c.Kind {
		case gamelink.OverrideShader:
			kind = "ShaderOverride"
		case gamelink.OverrideTexture:
			kind = "TextureOverride"
			hash = fmt.Sprintf("%08x", c.Hash)
		}
		conflicts[i] = conflict{kind, hash, frame(c.LastFrame), c.IniPaths}
	}
	out := activeResult{Frame: frame(reply.Frame)}
	out.Mods, err = paginate(in.listing, mods, func(m activeMod) bool { return in.matches(m.Path) })
	if err != nil {
		return activeResult{}, err
	}
	out.Conflicts, err = paginate(
		in.listing,
		conflicts,
		func(c conflict) bool { return in.matches(c.Kind, c.Hash) || in.matches(c.Paths...) },
	)
	return out, err
}

type boundVar struct {
	Name    string     `json:"name"`
	Current *float32   `json:"current_value" jsonschema:"Null for a non-finite value"`
	Cycle   []*float32 `json:"cycle_values" jsonschema:"Non-finite values are null at their original indices"`
}

type binding struct {
	ID            string     `json:"binding_id,omitempty"`
	Transitioning bool       `json:"transition_pending"`
	Section       string     `json:"section"`
	Path          string     `json:"ini_path"`
	Kind          string     `json:"kind"`
	Active        bool       `json:"active"`
	ConditionMet  bool       `json:"condition_met"`
	Conditional   *bool      `json:"conditional,omitempty"`
	ToggleLocked  bool       `json:"toggle_locked"`
	Keys          []string   `json:"keys"`
	BackKeys      []string   `json:"back_keys"`
	Index         int32      `json:"current_index"`
	Vars          []boundVar `json:"variables"`
}

type bindings struct {
	Frame    string        `json:"frame"`
	Bindings page[binding] `json:"bindings"`
}

func (t gameTools) bindings(ctx context.Context, in bindingQuery) (bindings, error) {
	if in.Window > 600 {
		return bindings{}, errors.New("INVALID_ARGUMENT: window_frames exceeds 600")
	}
	reply, err := t.games.Bindings(
		ctx,
		in.Session,
		gamelink.GetKeyBindings{ActiveOnly: in.ActiveOnly, WindowFrames: in.Window},
	)
	if err != nil {
		return bindings{}, err
	}
	rows := make([]binding, len(reply.Bindings))
	for i, b := range reply.Bindings {
		kind := "unknown"
		switch b.Kind {
		case gamelink.KeyBindingActivate:
			kind = "activate"
		case gamelink.KeyBindingHold:
			kind = "hold"
		case gamelink.KeyBindingToggle:
			kind = "toggle"
		case gamelink.KeyBindingCycle:
			kind = "cycle"
		}
		row := binding{
			ID:            gamecontrol.BindingID(in.Session, b.ID),
			Transitioning: b.Transitioning,
			Section:       b.Section,
			Path:          b.IniPath,
			Kind:          kind,
			Active:        b.Active,
			ConditionMet:  b.ConditionMet,
			Conditional:   b.Conditional,
			ToggleLocked:  b.ToggleLocked,
			Keys:          b.Keys,
			BackKeys:      b.BackKeys,
			Index:         b.CurrentIndex,
			Vars:          make([]boundVar, len(b.Vars)),
		}
		for j, v := range b.Vars {
			cycle := make([]*float32, len(v.CycleValues))
			for k, value := range v.CycleValues {
				cycle[k] = gamecontrol.FiniteValue(value)
			}
			row.Vars[j] = boundVar{v.Name, gamecontrol.FiniteValue(v.CurrentValue), cycle}
		}
		rows[i] = row
	}
	result, err := paginate(in.listing, rows, func(b binding) bool { return in.matches(b.Path, b.Section) })
	return bindings{frame(reply.Frame), result}, err
}

func (t gameTools) locks(ctx context.Context, in listing) (page[string], error) {
	r, err := t.games.Locks(ctx, in.Session)
	if err != nil {
		return page[string]{}, err
	}
	return paginate(in, r.Directories, func(dir string) bool { return in.matches(dir) })
}

type diagnostic struct {
	Level   string `json:"level"`
	Path    string `json:"ini_path"`
	Line    uint32 `json:"line"`
	Section string `json:"section"`
	Message string `json:"message"`
}

type loadResult struct {
	QueuedFrame string `json:"queued_frame,omitempty"`
	ReloadFrame string `json:"reload_frame"`
	LoadMS      uint32 `json:"load_duration_ms"`
	Loaded      uint32 `json:"loaded_inis"`
	Warnings    int    `json:"warnings"`
	Errors      int    `json:"errors"`
}

type diagnostics struct {
	loadResult
	Diagnostics page[diagnostic] `json:"diagnostics"`
}

func loadSummary(r gamelink.DiagnosticsReply) loadResult {
	out := loadResult{ReloadFrame: frame(r.ReloadFrame), LoadMS: r.LoadDurationMs, Loaded: r.LoadedInis}
	for _, d := range r.Diagnostics {
		switch d.Level {
		case gamelink.DiagnosticInfo, gamelink.DiagnosticNotice:
			continue
		case gamelink.DiagnosticWarning:
			out.Warnings++
		case gamelink.DiagnosticError:
			out.Errors++
		}
	}
	return out
}

func (t gameTools) diagnostics(ctx context.Context, in listing) (diagnostics, error) {
	reply, err := t.games.Diagnostics(ctx, in.Session)
	if err != nil {
		return diagnostics{}, err
	}
	rows := make([]diagnostic, len(reply.Diagnostics))
	for i, d := range reply.Diagnostics {
		rows[i] = diagnostic{gamecontrol.DiagnosticLevel(d.Level), d.IniPath, d.Line, d.Section, d.Message}
	}
	result, err := paginate(
		in,
		rows,
		func(d diagnostic) bool { return in.matches(d.Path, d.Section, d.Level, d.Message) },
	)
	return diagnostics{loadSummary(reply), result}, err
}

func (t gameTools) reload(ctx context.Context, in target) (loadResult, error) {
	queued, d, err := t.games.Reload(ctx, in.Session)
	if err != nil {
		return loadResult{}, err
	}
	result := loadSummary(d)
	result.QueuedFrame = frame(queued.Frame)
	return result, nil
}
