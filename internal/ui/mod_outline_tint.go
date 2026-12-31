package ui

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"
	"github.com/myparsleycat/fairy/motion"

	"nahida.live/desktop/internal/modruntime"
	"nahida.live/desktop/internal/tools"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
	outlinetint "nahida.live/desktop/internal/tools/outline_tint"
)

const (
	outlineTintPrefix = "page.tools.outline_tint."
	outlineTintStep   = 0.01
)

// outlineTintExample stands in for the game's outline color, which depends on the material and is not in the mod.
var outlineTintExample = [3]uint8{44, 38, 66}

type outlineTintID struct{ path, part string }

type outlineTintValue struct {
	enabled   bool
	mix, dark float64
}

type outlineTintColors struct {
	loading bool
	colors  [][3]uint8
}

// outlineTintDraft is the outline color tool of one mod: the inspected parts and the values the user picked.
type outlineTintDraft struct {
	modPath, modName string
	loading, busy    bool
	err              error
	inspection       *tools.OutlineTintInspection
	values           map[outlineTintID]outlineTintValue
	focus            outlineTintID
	colors           map[outlineTintID]outlineTintColors
}

func (s *Shell) isGimiGame() bool {
	game := s.gameConfig()
	return game != nil && strings.EqualFold(deref(game.Importer), "GIMI")
}

func (s *Shell) openOutlineTint(path, name string) {
	d := &outlineTintDraft{modPath: path, modName: name}
	s.mods.outlineTint = d
	s.inspectOutlineTint(d)
}

func (s *Shell) inspectOutlineTint(d *outlineTintDraft) {
	d.loading = true
	s.background(func(ctx context.Context) {
		inspection, err := s.deps.Tools.OutlineTintInspect(ctx, d.modPath)
		fairy.Go(func() {
			d.loading = false
			if err != nil {
				s.modError(err, "outline-tint-inspect", map[string]any{"path": d.modPath})
				d.err = err
				return
			}
			d.setInspection(inspection)
		})
	})
}

func (d *outlineTintDraft) setInspection(inspection tools.OutlineTintInspection) {
	d.inspection, d.err = &inspection, nil
	d.values = map[outlineTintID]outlineTintValue{}
	d.colors = map[outlineTintID]outlineTintColors{}
	for _, file := range inspection.Files {
		for _, part := range file.Parts {
			d.values[outlineTintID{file.Path, part.ID}] = savedOutlineTint(part)
		}
	}
	if _, ok := d.values[d.focus]; !ok {
		d.focus = outlineTintID{}
	}
}

func savedOutlineTint(part outlinetint.Part) outlineTintValue {
	return outlineTintValue{enabled: part.Enabled, mix: part.Mix, dark: part.Dark}
}

// changes lists the parts that differ from their files. The values of a part left off do not count.
func (d *outlineTintDraft) changes() []outlinetint.Change {
	if d.inspection == nil {
		return nil
	}
	var changes []outlinetint.Change
	for _, file := range d.inspection.Files {
		for _, part := range file.Parts {
			value, saved := d.values[outlineTintID{file.Path, part.ID}], savedOutlineTint(part)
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

func (d *outlineTintDraft) dirty() bool { return len(d.changes()) > 0 }

func (d *outlineTintDraft) focused() (outlinetint.Part, bool) {
	if d.inspection == nil {
		return outlinetint.Part{}, false
	}
	for _, file := range d.inspection.Files {
		for _, part := range file.Parts {
			if (outlineTintID{file.Path, part.ID}) == d.focus {
				return part, true
			}
		}
	}
	return outlinetint.Part{}, false
}

func (s *Shell) focusOutlineTint(d *outlineTintDraft, id outlineTintID) {
	d.focus = id
	if _, ok := d.colors[id]; ok {
		return
	}
	// An inspection replaces the map, which drops colors read from the files before it.
	colors := d.colors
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

func (s *Shell) applyOutlineTint(d *outlineTintDraft) {
	if d.busy || d.loading {
		return
	}
	d.busy = true
	input := tools.OutlineTintApplyInput{ModPath: d.modPath, Changes: d.changes()}
	s.background(func(ctx context.Context) {
		inspection, err := s.deps.Tools.OutlineTintApply(ctx, input)
		fairy.Go(func() {
			d.busy = false
			if err != nil {
				s.modError(err, "outline-tint-apply", map[string]any{"path": d.modPath})
				s.toasts.Show(kit.ToastError, outlineTintError(err), "")
				if strings.Contains(err.Error(), gimifx.ErrorStale) {
					s.inspectOutlineTint(d)
				}
				return
			}
			d.setInspection(inspection)
			if d.focus != (outlineTintID{}) {
				s.focusOutlineTint(d, d.focus)
			}
			s.toasts.Show(kit.ToastSuccess, T(outlineTintPrefix+"applied"), "")
		})
	})
}

func outlineTintError(err error) string {
	switch message := err.Error(); {
	case strings.Contains(message, gimifx.ErrorNotGIMI):
		return T(outlineTintPrefix + "error.not_gimi")
	case strings.Contains(message, gimifx.ErrorStale):
		return T(outlineTintPrefix + "error.stale")
	default:
		return message
	}
}

func (s *Shell) outlineTintDialog(cx *fairy.Cx) {
	m := &s.mods
	d := m.outlineTint
	if d == nil {
		return
	}
	t := kit.T()
	body := fairy.Col(
		fairy.Text(d.modName).FontSize(14).Color(t.MutedForeground).Ellipsis(),
	).Gap(16)
	switch {
	case d.loading && d.inspection == nil:
		body.Child(fairy.Box(kit.LatticeStatus(kit.LatticeStatusProps{
			ID:       "mod.outline-tint.loading",
			Status:   kit.LatticeScanning,
			Label:    T("g.loading"),
			Grid:     4,
			Color:    t.MutedForeground,
			Size:     16,
			FontSize: 14,
		}).Color(t.MutedForeground)).PadXY(0, 24).Center())
	case d.err != nil:
		body.Child(xxmiAlert(lucide.TriangleAlert, true, "", outlineTintError(d.err)))
	case d.inspection != nil && len(d.inspection.Files) == 0:
		body.Child(fairy.Text(T(outlineTintPrefix + "empty")).FontSize(14))
	case d.inspection != nil:
		files := fairy.Col().Gap(16)
		byPath := func(f outlinetint.File) string { return f.Path }
		for _, file := range sortedByName(d.inspection.Files, byPath, s.nameCompare()) {
			files.Child(s.outlineTintFile(d, file))
		}
		body.Child(fairy.Col(files).MaxH(240).ScrollY(), s.outlineTintPreview(d))
		state := d.inspection.Runtime.State
		if state != modruntime.StateCurrent && state != modruntime.StateForeign {
			body.Child(fairy.Text(T(outlineTintPrefix + "install")).FontSize(12).Color(t.MutedForeground).Wrap())
		}
	}

	close := func() {
		if !d.busy {
			m.outlineTint = nil
		}
	}
	kit.ShowDialog(cx, kit.DialogProps{
		Title:       T(outlineTintPrefix + "title"),
		Description: T(outlineTintPrefix + "description"),
		Body:        body,
		Width:       672,
		Actions: []*fairy.El{
			kit.Button(T("g.close"), close, kit.Ghost, kit.Disabled(d.busy)),
			kit.Button(T("g.apply"), func() { s.applyOutlineTint(d) }, kit.Loading(d.busy),
				kit.Disabled(d.loading || !d.dirty())),
		},
		OnClose:         close,
		HideCloseButton: d.busy,
		Key:             "mod.outline-tint",
	})
}

func (s *Shell) outlineTintFile(d *outlineTintDraft, file outlinetint.File) *fairy.El {
	t := kit.T()
	list := fairy.Col(fairy.Text(file.Path).FontSize(14).Medium().Ellipsis()).Gap(4)
	for _, part := range file.Parts {
		id := outlineTintID{file.Path, part.ID}
		detail := []string{part.Section, T(outlineTintPrefix+"line", "line", part.Line)}
		if part.Condition != "" {
			detail = slices.Insert(detail, 1, part.Condition)
		}
		text := fairy.Col(
			fairy.Text(part.Name).FontSize(14).Medium().Ellipsis(),
			fairy.Text(strings.Join(detail, " · ")).FontSize(12).Color(t.MutedForeground).Ellipsis(),
		).Gap(2).Grow(1).MinW(0)
		if part.Custom {
			text.Child(fairy.Text(T(outlineTintPrefix + "custom")).FontSize(12).Color(t.MutedForeground).Wrap())
		}

		toggle := func(on bool) {
			value := d.values[id]
			value.enabled = on
			d.values[id] = value
			s.focusOutlineTint(d, id)
		}
		row := fairy.Row(
			kit.Checkbox(d.values[id].enabled, toggle, kit.Disabled(d.busy || part.Custom)).Label(part.Name),
			text,
		).Gap(8).Align(fairy.Center).PadXY(12, 8).Radius(6).HoverFill(hoverFill(t)).Animate(motion.Fast)
		if d.focus == id {
			row.Fill(t.Muted)
		}
		if !part.Custom {
			row.Cursor(fairy.CursorPointer).OnClick(func() { s.focusOutlineTint(d, id) })
		}
		list.Child(row)
	}
	return list
}

// outlineTintPreview shows the focused part's colors with the outline before and after, and the values behind it.
func (s *Shell) outlineTintPreview(d *outlineTintDraft) *fairy.El {
	t := kit.T()
	part, ok := d.focused()
	if !ok {
		return fairy.Text(T(outlineTintPrefix + "preview_hint")).FontSize(12).Color(t.MutedForeground).Wrap()
	}
	id, value := d.focus, d.values[d.focus]
	panel := fairy.Col(
		fairy.Text(T(outlineTintPrefix+"preview", "name", part.Name)).FontSize(14).Medium().Ellipsis(),
	).Gap(12)

	switch found := d.colors[id]; {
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
		next := d.values[id]
		next.enabled = true
		change(&next)
		d.values[id] = next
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
			for other, v := range d.values {
				if v.enabled {
					v.mix, v.dark = value.mix, value.dark
					d.values[other] = v
				}
			}
		}, kit.Ghost, kit.Small, kit.Disabled(d.busy || !value.enabled))),
	)
}

// outlineTintColor is the outline the runtime draws around cloth. The shader mixes in linear light.
func outlineTintColor(cloth [3]uint8, mix, dark float64) [3]uint8 {
	linear := func(v uint8) float64 {
		c := float64(v) / 255
		if c <= 0.04045 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	var out [3]uint8
	for i, base := range outlineTintExample {
		c := linear(base) + (linear(cloth[i])*dark-linear(base))*mix
		if c <= 0.0031308 {
			c *= 12.92
		} else {
			c = 1.055*math.Pow(c, 1/2.4) - 0.055
		}
		out[i] = uint8(math.Round(min(max(c, 0), 1) * 255))
	}
	return out
}
