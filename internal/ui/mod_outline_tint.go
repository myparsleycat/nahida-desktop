package ui

import (
	"context"
	"math"
	"strconv"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/tools"
	outlinetint "nahida.live/desktop/internal/tools/outline_tint"
)

const (
	outlineTintPrefix = "page.tools.outline_tint."
	outlineTintStep   = 0.01
)

// outlineTintExample stands in for the game's outline color, which depends on the material and is not in the mod.
var outlineTintExample = [3]uint8{44, 38, 66}

type outlineTintValue struct {
	enabled   bool
	mix, dark float64
}

type outlineTintColors struct {
	loading bool
	colors  [][3]uint8
}

type outlineTintTool struct {
	inspection outlinetint.Inspection
	values     map[gimiPartID]outlineTintValue
	focus      gimiPartID
	colors     map[gimiPartID]outlineTintColors
}

func (*outlineTintTool) name() string { return "outline_tint" }

func (o *outlineTintTool) runtime() string { return o.inspection.Runtime.State }

func (o *outlineTintTool) empty() bool { return len(o.inspection.Files) == 0 }

func (o *outlineTintTool) inspect(ctx context.Context, t *tools.Tools, modPath string) (func(), error) {
	inspection, err := t.OutlineTintInspect(ctx, modPath)
	return func() { o.show(inspection) }, err
}

func (o *outlineTintTool) show(inspection outlinetint.Inspection) {
	o.inspection = inspection
	o.values = map[gimiPartID]outlineTintValue{}
	o.colors = map[gimiPartID]outlineTintColors{}
	for _, file := range inspection.Files {
		for _, part := range file.Parts {
			o.values[gimiPartID{file.Path, part.ID}] = savedOutlineTint(part)
		}
	}
	if _, ok := o.values[o.focus]; !ok {
		o.focus = gimiPartID{}
	}
}

func savedOutlineTint(part outlinetint.Part) outlineTintValue {
	return outlineTintValue{enabled: part.Enabled, mix: part.Mix, dark: part.Dark}
}

// changes lists the parts that differ from their files. The values of a part left off do not count.
func (o *outlineTintTool) changes() []outlinetint.Change {
	var changes []outlinetint.Change
	for _, file := range o.inspection.Files {
		for _, part := range file.Parts {
			value, saved := o.values[gimiPartID{file.Path, part.ID}], savedOutlineTint(part)
			if part.Custom || value == saved || !value.enabled && !saved.enabled {
				continue
			}
			changes = append(changes, outlinetint.Change{
				Path: file.Path, PartID: part.ID, Enabled: value.enabled,
				Mix:  min(max(value.mix, outlinetint.MinMix), outlinetint.MaxMix),
				Dark: min(max(value.dark, outlinetint.MinDark), outlinetint.MaxDark),
			})
		}
	}
	return changes
}

func (o *outlineTintTool) dirty() bool { return len(o.changes()) > 0 }

func (o *outlineTintTool) focused() (outlinetint.Part, bool) {
	for _, file := range o.inspection.Files {
		for _, part := range file.Parts {
			if (gimiPartID{file.Path, part.ID}) == o.focus {
				return part, true
			}
		}
	}
	return outlinetint.Part{}, false
}

func (o *outlineTintTool) selectPart(s *Shell, d *gimiDraft, id gimiPartID) {
	o.focus = id
	if _, ok := o.colors[id]; ok {
		return
	}
	// An inspection replaces the map, which drops colors read from the files before it.
	colors := o.colors
	colors[id] = outlineTintColors{loading: true}
	s.background(func(ctx context.Context) {
		found, err := s.deps.Tools.OutlineTintColors(ctx, d.modPath, id.path, id.part)
		fairy.Go(func() {
			if err != nil {
				s.modError(err, "outline-tint-colors", map[string]any{"path": d.modPath, "file": id.path})
			}
			colors[id] = outlineTintColors{colors: found}
		})
	})
}

func (o *outlineTintTool) actions(s *Shell, d *gimiDraft) []*fairy.El {
	return []*fairy.El{kit.Button(T("g.apply"), func() {
		input := outlinetint.ApplyInput{ModPath: d.modPath, Changes: o.changes()}
		s.runGimi(d, "apply", T(gimiPrefix+"applied"), func(ctx context.Context, t *tools.Tools) (func(), error) {
			inspection, err := t.OutlineTintApply(ctx, input)
			return func() {
				o.show(inspection)
				if o.focus != (gimiPartID{}) {
					o.selectPart(s, d, o.focus)
				}
			}, err
		})
	}, kit.Loading(d.busy), kit.Disabled(d.loading || !o.dirty()))}
}

func (o *outlineTintTool) body(s *Shell, d *gimiDraft) *fairy.El {
	files := fairy.Col().Gap(12)
	byPath := func(f outlinetint.File) string { return f.Path }
	for _, file := range sortedByName(o.inspection.Files, byPath, s.nameCompare()) {
		rows := fairy.Col(fairy.Text(file.Path).FontSize(14).Medium().Ellipsis()).Gap(4)
		for _, part := range file.Parts {
			id := gimiPartID{file.Path, part.ID}
			focus := func() { o.selectPart(s, d, id) }
			if part.Custom {
				focus = nil
			}
			toggle := func(on bool) {
				value := o.values[id]
				value.enabled = on
				o.values[id] = value
				o.selectPart(s, d, id)
			}
			rows.Child(gimiRow(o.values[id].enabled, d.busy || part.Custom, o.focus == id, part.Name,
				gimiPartDetail(part.PartInfo), "", toggle, focus))
			if part.Custom {
				rows.Child(liquidHint(T(outlineTintPrefix + "custom")))
			}
		}
		files.Child(rows)
	}
	return fairy.Col(fairy.Col(files).MaxH(240).ScrollY(), o.preview(d)).Gap(16)
}

func (o *outlineTintTool) preview(d *gimiDraft) *fairy.El {
	t := kit.T()
	part, ok := o.focused()
	if !ok {
		return fairy.Text(T(outlineTintPrefix + "preview_hint")).FontSize(12).Color(t.MutedForeground).Wrap()
	}
	id, value := o.focus, o.values[o.focus]
	panel := fairy.Col(
		fairy.Text(T(outlineTintPrefix+"preview", "name", part.Name)).FontSize(14).Medium().Ellipsis(),
	).Gap(12)

	switch found := o.colors[id]; {
	case found.loading:
		panel.Child(fairy.Text(T("g.loading")).FontSize(12).Color(t.MutedForeground))
	case len(found.colors) == 0:
		panel.Child(fairy.Text(T(outlineTintPrefix + "preview_empty")).FontSize(12).Color(t.MutedForeground).Wrap())
	default:
		swatches := func(label string, mix float64) *fairy.El {
			row := fairy.Row().Gap(8)
			for _, cloth := range found.colors {
				line := outlineTintColor(cloth, mix, value.dark)
				row.Child(fairy.Box().Size(44, 44).Fill(fairy.RGB(cloth[0], cloth[1], cloth[2])).
					Border(6, fairy.RGB(line[0], line[1], line[2])))
			}
			return fairy.Col(fairy.Text(label).FontSize(12).Color(t.MutedForeground), row).Gap(4).Grow(1)
		}
		panel.Child(fairy.Row(
			swatches(T(outlineTintPrefix+"original"), 0),
			swatches(T(outlineTintPrefix+"tinted"), value.mix),
		).Gap(16))
	}

	set := func(change func(*outlineTintValue)) {
		next := o.values[id]
		next.enabled = true
		change(&next)
		o.values[id] = next
	}
	slider := func(key string, current, low, high float64, change func(v *outlineTintValue, next float64)) *fairy.El {
		return fairy.Col(
			liquidRange(T(outlineTintPrefix+key), strconv.FormatFloat(current, 'f', 2, 64), current, low, high,
				outlineTintStep, d.busy, func(next float64) {
					set(func(v *outlineTintValue) { change(v, math.Round(next*100)/100) })
				}),
			liquidHint(T(outlineTintPrefix+key+"_hint")),
		).Gap(4).Grow(1).MinW(0).Basis(0)
	}
	return panel.Child(
		fairy.Row(
			slider("mix", value.mix, outlinetint.MinMix, outlinetint.MaxMix,
				func(v *outlineTintValue, next float64) { v.mix = next }),
			slider("dark", value.dark, outlinetint.MinDark, outlinetint.MaxDark,
				func(v *outlineTintValue, next float64) { v.dark = next }),
		).Gap(16),
		fairy.Row(kit.Button(T(outlineTintPrefix+"use_for_all"), func() {
			for other, v := range o.values {
				if v.enabled {
					v.mix, v.dark = value.mix, value.dark
					o.values[other] = v
				}
			}
		}, kit.Ghost, kit.Small, kit.Disabled(d.busy || !value.enabled))),
	)
}

// outlineTintColor is the outline the runtime draws around cloth. The shader mixes in linear light.
func outlineTintColor(cloth [3]uint8, mix, dark float64) [3]uint8 {
	var out [3]uint8
	for i, base := range outlineTintExample {
		original := srgbToLinear(float64(base) / 255)
		tinted := srgbToLinear(float64(cloth[i])/255) * dark
		c := linearToSRGB(original + (tinted-original)*mix)
		out[i] = uint8(math.Round(min(max(c, 0), 1) * 255))
	}
	return out
}
