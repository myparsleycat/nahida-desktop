package gamecontrol

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/platform"
)

type SweepTarget struct {
	BindingID string `json:"binding_id,omitempty"`
	IniPath   string `json:"ini_path,omitempty"`
	Section   string `json:"section,omitempty"`
}

type SweepOptions struct {
	Targets       []SweepTarget `json:"targets" jsonschema:"One to four cycles or toggles by binding_id or exact ini_path and section"`
	Mode          string        `json:"mode,omitempty" jsonschema:"trial (default) or binding to run actual INI commands"`
	Strategy      string        `json:"strategy,omitempty" jsonschema:"one_at_a_time (default), cartesian or explicit"`
	Variants      [][]int       `json:"variants,omitempty" jsonschema:"Explicit index rows in target order. Toggles use 0 off and 1 on."`
	MaxVariants   int           `json:"max_variants,omitempty"`
	SettleFrames  int           `json:"settle_frames,omitempty"`
	SettleMS      int           `json:"settle_ms,omitempty"`
	MaxSettleMS   int           `json:"max_settle_ms,omitempty"`
	ThumbnailEdge int           `json:"thumbnail_edge,omitempty"`
	Individual    bool          `json:"individual,omitempty"`
}

type sweepAxis struct {
	off     []float32
	key     gamelink.KeyBinding
	initial int
	count   int
}

func (o *SweepOptions) validate() error {
	if o.Mode == "" {
		o.Mode = "trial"
	}
	if o.Strategy == "" {
		o.Strategy = "one_at_a_time"
	}
	if o.MaxVariants == 0 {
		o.MaxVariants = 12
	}
	if o.SettleMS == 0 {
		o.SettleMS = 200
	}
	if o.SettleFrames == 0 {
		o.SettleFrames = 3
	}
	if o.MaxSettleMS == 0 {
		o.MaxSettleMS = 2000
	}
	if o.ThumbnailEdge == 0 {
		o.ThumbnailEdge = 512
	}
	if len(o.Targets) < 1 || len(o.Targets) > 4 || o.Mode != "binding" && o.Mode != "trial" {
		return errors.New("INVALID_ARGUMENT: specify 1-4 targets and trial or binding mode")
	}
	if o.MaxVariants < 1 || o.MaxVariants > 24 || len(o.Variants) > o.MaxVariants ||
		(o.Strategy == "explicit") != (len(o.Variants) > 0) {
		return errors.New("INVALID_ARGUMENT: max_variants is 1-24, supply variants only with explicit strategy")
	}
	if o.SettleFrames < 1 || o.SettleFrames > 120 || o.SettleMS < 1 || o.SettleMS >= o.MaxSettleMS ||
		o.MaxSettleMS > 5000 {
		return errors.New("INVALID_ARGUMENT: settle for 1-120 frames and less than max_settle_ms (up to 5000)")
	}
	if o.ThumbnailEdge < 160 || o.ThumbnailEdge > 768 {
		return errors.New("INVALID_ARGUMENT: thumbnail_edge must be 160-768")
	}
	return nil
}

func (t SweepTarget) find(session string, keys []gamelink.KeyBinding) (gamelink.KeyBinding, error) {
	var found gamelink.KeyBinding
	if t.BindingID != "" {
		if t.IniPath != "" || t.Section != "" {
			return found, errors.New("INVALID_ARGUMENT: select by ID or path and section")
		}
		id, err := parseBindingID(session, t.BindingID)
		if err != nil {
			return found, err
		}
		for _, k := range keys {
			if k.ID == id {
				return k, nil
			}
		}
		return found, errors.New("STALE_BINDING: refresh key bindings")
	}
	for _, k := range keys {
		if t.Section == "" || !strings.EqualFold(t.Section, k.Section) || !platform.SamePathFold(t.IniPath, k.IniPath) {
			continue
		}
		if found.Section != "" {
			return found, errors.New("AMBIGUOUS_BINDING: use binding_id")
		}
		found = k
	}
	if found.Section == "" {
		return found, errors.New("STALE_BINDING: refresh key bindings")
	}
	return found, nil
}

func (o SweepOptions) axes(session string, keys []gamelink.KeyBinding) ([]sweepAxis, error) {
	var axes []sweepAxis
	seen := make(map[string]bool)
	for _, t := range o.Targets {
		k, err := t.find(session, keys)
		if err != nil {
			return nil, err
		}
		a := sweepAxis{key: k, initial: int(k.CurrentIndex)}
		if !k.ConditionMet || k.ToggleLocked || k.Transitioning || len(k.Vars) == 0 || len(k.Vars) >= 255 ||
			o.Mode == "binding" && k.ID == 0 {
			return nil, fmt.Errorf(
				"INELIGIBLE_BINDING: %s must be unlocked, settled, enabled and observable",
				k.Section,
			)
		}
		if k.Conditional == nil && (o.Mode == "binding" || k.Kind == gamelink.KeyBindingCycle) {
			return nil, errors.New("UNSUPPORTED: update the runtime for sweep binding metadata")
		}
		if o.Mode == "binding" && *k.Conditional {
			return nil, fmt.Errorf("INELIGIBLE_BINDING: %s is conditional, use trial mode", k.Section)
		}
		size := len(k.Vars[0].CycleValues)
		switch k.Kind {
		case gamelink.KeyBindingToggle:
			if size != 1 || k.Active && o.Mode == "trial" {
				return nil, errors.New("INELIGIBLE_BINDING: trial requires an inactive toggle")
			}
			a.count = 2
			a.initial = 0
			if k.Active {
				a.initial = 1
			}
		case gamelink.KeyBindingCycle:
			a.count = size
			if size < 2 || size >= 1024 || a.initial >= size || a.initial < 0 && o.Mode == "binding" {
				return nil, errors.New("INELIGIBLE_BINDING: incomplete or uninitialized cycle")
			}
		default:
			return nil, errors.New("INELIGIBLE_BINDING: only cycles and toggles are supported")
		}
		for _, v := range k.Vars {
			name := strings.ToLower(v.Name)
			if len(v.CycleValues) != size {
				return nil, errors.New("INELIGIBLE_BINDING: incomplete cycle")
			}
			if seen[name] || name == "" || len(name) > 1024 ||
				FiniteValue(v.CurrentValue) == nil ||
				len(seen) >= 128 {
				return nil, errors.New("INVALID_ARGUMENT: overlapping or incomplete binding variables")
			}
			seen[name] = true
			for _, value := range v.CycleValues {
				if FiniteValue(value) == nil {
					return nil, errors.New("INVALID_ARGUMENT: non-finite cycle value")
				}
			}
			if k.Kind == gamelink.KeyBindingCycle && a.initial >= 0 && v.CycleValues[a.initial] != v.CurrentValue {
				if o.Mode == "binding" {
					return nil, errors.New("INELIGIBLE_BINDING: inconsistent cycle index")
				}
				a.initial = -1
			}
		}
		axes = append(axes, a)
	}
	return axes, nil
}

func (o SweepOptions) plan(axes []sweepAxis) ([][]int, error) {
	base := make([]int, len(axes))
	for i, a := range axes {
		base[i] = a.initial
	}
	var rows [][]int
	switch o.Strategy {
	case "one_at_a_time":
		rows = append(rows, base)
		for i, a := range axes {
			for n := range a.count {
				if n != a.initial {
					row := slices.Clone(base)
					row[i] = n
					rows = append(rows, row)
				}
			}
		}
	case "cartesian":
		rows = [][]int{{}}
		for _, a := range axes {
			if len(rows)*a.count > o.MaxVariants {
				return nil, errors.New("LIMIT: too many combinations")
			}
			var next [][]int
			for _, row := range rows {
				for i := range a.count {
					next = append(next, append(slices.Clone(row), i))
				}
			}
			rows = next
		}
	case "explicit":
		for _, row := range o.Variants {
			if len(row) != len(axes) {
				return nil, errors.New("INVALID_ARGUMENT: variant width must match targets")
			}
			for i, n := range row {
				if n < 0 || n >= axes[i].count {
					return nil, errors.New("INVALID_ARGUMENT: index outside binding range")
				}
			}
			rows = append(rows, row)
		}
	default:
		return nil, errors.New("INVALID_ARGUMENT: unknown strategy")
	}
	var unique [][]int
	steps := 0
	for _, row := range rows {
		if slices.ContainsFunc(unique, func(other []int) bool { return slices.Equal(other, row) }) {
			continue
		}
		unique = append(unique, row)
		if len(unique) > o.MaxVariants {
			return nil, errors.New("LIMIT: choose fewer targets or explicit variants")
		}
		if o.Mode == "binding" {
			for i, n := range row {
				steps += max(n-base[i], base[i]-n) * 2
			}
		}
	}
	if steps > 64 || len(unique)*(o.SettleMS+100)+steps*100 > 45000 {
		return nil, errors.New("LIMIT: reduce transitions or settling time")
	}
	return unique, nil
}
