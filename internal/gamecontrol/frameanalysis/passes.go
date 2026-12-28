package frameanalysis

import (
	"cmp"
	"context"
	"slices"
	"strings"
)

type Attachment struct {
	Slot     string `json:"slot"`
	Hash     string `json:"hash,omitempty"`
	Width    uint32 `json:"width,omitempty"`
	Height   uint32 `json:"height,omitempty"`
	Format   uint32 `json:"format,omitempty"`
	Resource uint64 `json:"resource_id,omitempty"`
	Samples  uint32 `json:"samples,omitempty"`
	Mip      uint32 `json:"mip,omitempty"`
	Layer    uint32 `json:"layer,omitempty"`
	Plane    uint32 `json:"plane,omitempty"`
	view     string
}

type ShaderCount struct {
	Stage string `json:"stage"`
	Hash  string `json:"hash"`
	Count int    `json:"count"`
}

type Activity struct {
	INIs       int  `json:"matched_inis"`
	Mods       int  `json:"confirmed_mods"`
	Unresolved int  `json:"unresolved_inis"`
	Partial    bool `json:"partial,omitempty"`
}

type Pass struct {
	ID            int           `json:"id"`
	Frame         uint32        `json:"frame"`
	First         uint32        `json:"first_draw"`
	Last          uint32        `json:"last_draw"`
	Pipeline      string        `json:"pipeline"`
	Kind          string        `json:"kind"`
	Game          int           `json:"game_calls"`
	Mod           int           `json:"mod_calls"`
	Skipped       int           `json:"observed_skipped"`
	Targets       []Attachment  `json:"targets,omitempty"`
	Shaders       []ShaderCount `json:"shaders,omitempty"`
	Skinning      int           `json:"skinning_dispatches,omitempty"`
	Confidence    string        `json:"confidence"`
	Evidence      []string      `json:"evidence,omitempty"`
	Activity      *Activity     `json:"activity,omitempty"`
	Partial       bool          `json:"partial_metadata,omitempty"`
	Inputs        []Link        `json:"inputs,omitempty"`
	Consumers     []Link        `json:"consumers,omitempty"`
	InputCount    int           `json:"input_count,omitempty"`
	ConsumerCount int           `json:"consumer_count,omitempty"`
	stats         passStats
}

func (d *Draw) targets() []Attachment {
	var targets []Attachment
	if d.pass != nil {
		for _, v := range d.pass.views {
			if strings.HasPrefix(v.Slot, "o") {
				targets = append(
					targets,
					Attachment{
						Slot:     v.Slot,
						Resource: v.Resource,
						Width:    v.Width,
						Height:   v.Height,
						Format:   v.Format,
						Samples:  v.Samples,
						Mip:      v.Mip,
						Layer:    v.Layer,
						Plane:    v.Plane,
					},
				)
			}
		}
		if len(targets) > 0 || !d.pass.partial {
			return targets
		}
	}
	for _, b := range d.Bindings {
		if strings.HasPrefix(b.Slot, "o") {
			targets = append(
				targets,
				Attachment{
					Slot:   b.Slot,
					Hash:   b.Hash,
					Width:  b.Width,
					Height: b.Height,
					Format: b.Format,
					view:   b.view,
				},
			)
		}
	}
	return targets
}

func (idx *Index) Passes(ctx context.Context, frame uint32) ([]Pass, error) {
	var rows []Pass
	var current *Pass
	var graph passGraph
	var activityKnown, activityMissing bool
	inis := make(map[string]bool)
	mods := make(map[string]bool)
	var list, computeShader string
	var blended, skinning bool
	var boundary uint64
	counts := make(map[ShaderCount]int)
	finish := func() {
		if current == nil {
			return
		}
		if activityKnown {
			a := &Activity{INIs: len(inis), Partial: activityMissing}
			for path := range inis {
				if id := idx.owners[path]; id != "" {
					mods[id] = true
				} else {
					a.Unresolved++
					a.Partial = true
				}
			}
			a.Mods = len(mods)
			current.Activity = a
			clear(inis)
			clear(mods)
		}
		activityKnown, activityMissing = false, false
		for shader, n := range counts {
			shader.Count = n
			current.Shaders = append(current.Shaders, shader)
		}
		slices.SortFunc(current.Shaders, func(a, b ShaderCount) int {
			return cmp.Or(cmp.Compare(a.Stage, b.Stage), cmp.Compare(b.Count, a.Count), cmp.Compare(a.Hash, b.Hash))
		})
		var stage string
		n, kept := 0, 0
		for _, s := range current.Shaders {
			if stage != s.Stage {
				stage = s.Stage
				n = 0
			}
			if n < 3 {
				current.Shaders[kept] = s
				kept++
				n++
			}
		}
		current.Shaders = current.Shaders[:kept]
		clear(counts)
	}
	for i := range idx.Draws {
		d := &idx.Draws[i]

		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pipeline := "graphics"
		if strings.HasPrefix(d.Kind, "Dispatch") {
			pipeline = "compute"
		}
		var cs string
		if pipeline == "compute" {
			b, _ := d.Binding("cs")
			cs = b.Hash
		}
		nextBlended := d.pass != nil && d.pass.blended
		nextSkinning := d.Skinning != nil
		targets := d.targets()
		var nextBoundary uint64
		if d.pass != nil {
			nextBoundary = d.pass.boundary
		}
		// D3D11 command-list draws share their parent's searchable number.
		child := current != nil && current.Frame == d.Frame && current.Last == d.Number && strings.Contains(d.ID, "/")
		if !child &&
			(current == nil || current.Frame != d.Frame || list != d.list || boundary != nextBoundary || current.Pipeline != pipeline ||
				computeShader != cs || skinning != nextSkinning || blended != nextBlended ||
				!slices.Equal(current.Targets, targets) ||
				pipeline == "compute" && graph.readsPass(current.ID, d)) {
			finish()
			if current == nil || current.Frame != d.Frame || list != d.list || boundary>>32 != nextBoundary>>32 {
				graph = passGraph{}
			}
			rows = append(
				rows,
				Pass{
					ID:       len(rows) + 1,
					Frame:    d.Frame,
					First:    d.Number,
					Pipeline: pipeline,
					Kind:     "unknown",
					Targets:  targets,
				},
			)
			current = &rows[len(rows)-1]
			list = d.list
			computeShader, skinning, blended = cs, nextSkinning, nextBlended
			boundary = nextBoundary
		}
		current.Last = d.Number
		if !child {
			if d.pass == nil || d.pass.inis == nil {
				activityMissing = true
			} else {
				activityKnown = true
				activityMissing = activityMissing || d.pass.inisPartial
				for _, path := range d.pass.inis {
					inis[path] = true
				}
			}
			graph.observe(rows, d)
		}
		if d.Origin == "mod" {
			current.Mod++
		} else {
			current.Game++
		}
		if d.Skipped {
			current.Skipped++
		}
		if d.Skinning != nil && !d.Skipped {
			current.Skinning++
		}
		for _, b := range d.Bindings {
			if (b.Slot == "vs" || b.Slot == "ps" || b.Slot == "cs") && b.Hash != "" {
				counts[ShaderCount{Stage: b.Slot, Hash: b.Hash}]++
			}
		}
	}
	finish()
	for i := range rows {
		rows[i].classify()
	}
	if frame != 0 {
		rows = slices.DeleteFunc(rows, func(p Pass) bool { return p.Frame != frame })
	}
	return rows, nil
}
