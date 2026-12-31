package ui

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/kit"
	"github.com/samber/lo"

	"nahida.live/desktop/internal/modruntime"
	glossmask "nahida.live/desktop/internal/tools/gloss_mask"
)

// glossPairWidth is the window width from which the model and the texture fit side by side.
const glossPairWidth = 1200

func (s *Shell) glossMaskDialog(cx *fairy.Cx) {
	e := s.mods.glossMask
	if e == nil {
		return
	}
	t := kit.T()
	title := T(glossMaskPrefix + "title")
	header := fairy.Row(
		fairy.Text(title).SemiBold().FontSize(16).LineHeight(24).Shrink(0),
		fairy.Text(e.modName).FontSize(14).Color(t.MutedForeground).Grow(1).MinW(0).Ellipsis(),
		kit.IconButton(lucide.X, s.requestCloseGlossMask, kit.Small, kit.Tooltip(T("g.close")), kit.Disabled(e.busy)).
			Label(T("g.close")),
	).Gap(12).Align(fairy.Center).Shrink(0)
	width, _ := cx.Size()
	views := fairy.Row(e.modelView(t), e.textureView(t)).Gap(12)
	if width < glossPairWidth {
		views = fairy.Col(e.modelView(t), e.textureView(t)).Gap(12)
	}
	panel := fairy.Col(header, toolsViewportSplit(views.MinH(0), e.sidePanel(t), width < toolsWideViewport)).
		Gap(12).Pad(12).Radius(t.RadiusXl()).Border(1, t.Border).Fill(t.Background).Clip().
		Shadow(0, 20, 50, 0, shadowColor(t)).Role(fairy.RoleDialog).Label(title).Focusable().
		OnKey(func(k keyboard.KeyEvent) bool {
			if k.Mods&keyboard.ModCtrl == 0 {
				return false
			}
			switch k.Key {
			case keyboard.KeyZ:
				if k.Mods&keyboard.ModShift != 0 {
					e.redo()
				} else {
					e.undo()
				}
			case keyboard.KeyY:
				e.redo()
			default:
				return false
			}
			return true
		})
	showWindowDialog(cx, "mod.gloss-mask", panel, s.requestCloseGlossMask)
}

func (e *glossMaskEditor) emptyView(t *kit.Theme) *fairy.El {
	box := fairy.Box().Grow(1).Basis(0).MinW(0).MinH(0).Radius(6).Clip().Fill(t.Muted.Alpha(0.3)).Center()
	switch {
	case e.err != nil:
		return box.Child(fairy.Text(gimiError(e.err)).FontSize(14).Color(t.MutedForeground).
			TextAlign(fairy.TextCenter).Wrap().Pad(24))
	case e.loading || e.target.PartID != "":
		return box.Child(gimiLoading("mod.gloss-mask.loading"))
	}
	return box.Child(fairy.Text(T(glossMaskPrefix + "choose_part")).FontSize(14).Color(t.MutedForeground).
		TextAlign(fairy.TextCenter).Wrap().Pad(24))
}

// lassoCanvas draws the outline over a view.
func (e *glossMaskEditor) lassoCanvas(onModel bool) *fairy.El {
	return fairy.Canvas(func(p *fairy.Painter) {
		if e.lassoOnModel != onModel || len(e.lasso) < 2 {
			return
		}
		color := fairy.RGBA(255, 255, 255, 1)
		if e.lassoRemove {
			color = fairy.RGBA(255, 80, 80, 1)
		}
		p.Polyline(e.lasso, 2, color)
	}).Absolute().Inset(0).PassThrough()
}

// dragLasso follows the outline and reports whether the drag draws one.
func (e *glossMaskEditor) dragLasso(d fairy.DragEvent, onModel bool) bool {
	if d.Phase == fairy.DragStart && (e.tool != glossLasso || d.Button != 0 || e.busy) || d.Phase != fairy.DragStart &&
		(e.lasso == nil || e.lassoOnModel != onModel) {
		return false
	}
	if d.Phase == fairy.DragStart {
		e.lassoOnModel, e.lassoRemove = onModel, d.Mods&keyboard.ModAlt != 0
		e.lasso = []fairy.Point{{X: d.LocalX - d.DX, Y: d.LocalY - d.DY}}
	}
	if d.Canceled {
		e.lasso = nil
		return true
	}
	e.lasso = append(e.lasso, fairy.Point{X: d.LocalX, Y: d.LocalY})
	if d.Phase == fairy.DragEnd {
		e.finishLasso()
	}
	return true
}

func (e *glossMaskEditor) modelView(t *kit.Theme) *fairy.El {
	if e.sheet == nil {
		return e.emptyView(t)
	}
	background := t.Background.Mix(t.Muted, 0.5)
	surface := e.view.surface([4]float32{background.R, background.G, background.B, 1}, e.shell.deps.Log,
		map[string]any{"modPath": e.modPath}).Key("gloss-mask.model").WFull().HFull().
		DragButtons(fairy.MouseLeft | fairy.MouseRight | fairy.MouseMiddle).
		OnPointerDown(e.press).
		OnDrag(func(d fairy.DragEvent) bool {
			if !e.dragLasso(d, true) {
				e.view.drag(d)
			}
			return true
		}).
		OnClick(func() { e.click(e.pickOnModel) }).
		OnWheel(func(w fairy.WheelEvent) bool {
			e.view.camera.zoom(float64(w.DY))
			return true
		})
	return fairy.Box(surface, e.lassoCanvas(true)).Grow(1).Basis(0).MinW(0).MinH(0).Radius(6).Clip().
		Fill(t.Muted.Alpha(0.3))
}

// press keeps where a click began, since OnClick does not tell.
func (e *glossMaskEditor) press(p fairy.PointerEvent) {
	e.pressed, e.pressedRemove = fairy.Point{X: p.LocalX, Y: p.LocalY}, p.Mods&keyboard.ModAlt != 0
}

func (e *glossMaskEditor) click(pick func(x, y float32, remove bool)) {
	if e.tool != glossLasso && !e.busy {
		pick(e.pressed.X, e.pressed.Y, e.pressedRemove)
	}
}

// toTexel maps a point of the texture's panel to the texture.
func (e *glossMaskEditor) toTexel(p fairy.Point) glossmask.Point {
	left, top, scale := e.texturePlace()
	return glossmask.Point{X: float64((p.X - left) / scale), Y: float64((p.Y - top) / scale)}
}

// texturePlace is where the texture's corner lies in its panel and the size of a texel.
func (e *glossMaskEditor) texturePlace() (left, top, scale float32) {
	width, height := float32(e.sheet.Width), float32(e.sheet.Height)
	scale = max(min(e.panelW/width, e.panelH/height), 1e-3) * e.zoom
	return e.panelW/2 + e.panX - width*scale/2, e.panelH/2 + e.panY - height*scale/2, scale
}

func (e *glossMaskEditor) textureView(t *kit.Theme) *fairy.El {
	if e.sheet == nil {
		return nil
	}
	left, top, scale := e.texturePlace()
	return fairy.Box(
		fairy.ImageEl(e.texture).Fit(fairy.FitFill).Left(left).Top(top).
			Size(float32(e.sheet.Width)*scale, float32(e.sheet.Height)*scale).PassThrough(),
		e.lassoCanvas(false),
	).Key("gloss-mask.texture").Grow(1).Basis(0).MinW(0).MinH(0).Radius(6).Clip().Fill(t.Muted.Alpha(0.3)).
		OnLayout(func(w, h float32) bool {
			changed := e.panelW != w || e.panelH != h
			e.panelW, e.panelH = w, h
			return changed
		}).
		DragButtons(fairy.MouseLeft | fairy.MouseRight | fairy.MouseMiddle).
		OnPointerDown(e.press).
		OnDrag(func(d fairy.DragEvent) bool {
			if e.dragLasso(d, false) {
				return true
			}
			if d.Phase == fairy.DragStart {
				e.panFrom = [2]float32{e.panX, e.panY}
			}
			e.panX, e.panY = e.panFrom[0]+d.DX, e.panFrom[1]+d.DY
			return true
		}).
		OnClick(func() { e.click(e.pickOnTexture) }).
		OnWheel(func(w fairy.WheelEvent) bool {
			before := e.zoom
			e.zoom = min(max(e.zoom*float32(math.Pow(1.15, -float64(w.DY))), glossMinZoom), glossMaxZoom)
			grown := e.zoom / before
			x, y := w.LocalX-e.panelW/2, w.LocalY-e.panelH/2
			e.panX, e.panY = x-(x-e.panX)*grown, y-(y-e.panY)*grown
			return true
		})
}

func (e *glossMaskEditor) sidePanel(t *kit.Theme) *fairy.El {
	body := fairy.Col().Gap(16).Pad(16)
	if e.inspection != nil {
		if len(e.inspection.Files) == 0 {
			body.Child(fairy.Text(T(glossMaskPrefix + "empty")).FontSize(14).Wrap())
		} else {
			body.Child(e.partPicker())
		}
	}
	panel := fairy.Col(fairy.Col(body).Grow(1).MinH(0).ScrollY()).MinH(0).Radius(6).Fill(t.Muted.Alpha(0.3)).Clip()
	if e.sheet == nil {
		return panel
	}
	if e.sheet.Saved != nil {
		body.Child(xxmiAlert(lucide.TriangleAlert, false, "", T(glossMaskPrefix+"edited"),
			kit.Button(T(glossMaskPrefix+"load_saved"), func() {
				e.change(func() { e.layers = cloneGlossLayers(e.sheet.Saved) })
				e.sheet.Saved = nil
			}, kit.Ghost, kit.Small, kit.Disabled(e.busy))))
	}
	body.Child(e.toolControls(t), e.layerList(t))
	if layer := e.layer(); layer != nil && layer.Fixed == nil {
		body.Child(e.layerControls(layer))
	}

	footer := fairy.Col().Gap(8).Pad(12).Shrink(0).BorderEdges(1, 0, 0, 0, t.Border)
	if e.part.Twins > 0 {
		footer.Child(liquidCheck(e.share, e.busy, T(glossMaskPrefix+"share", "count", e.part.Twins), "",
			func(on bool) { e.share = on }))
	}
	if state := e.inspection.Runtime.State; state != modruntime.StateCurrent && state != modruntime.StateForeign {
		footer.Child(liquidHint(T(gimiPrefix + "install")))
	}
	selected := slices.ContainsFunc(e.layers, func(l *glossmask.Layer) bool { return slices.Contains(l.Area, true) })
	return panel.Child(footer.Child(fairy.Row(
		kit.Button(T(glossMaskPrefix+"remove"), e.remove, kit.Ghost, kit.Disabled(e.busy || !e.part.Applied)),
		kit.Button(T("g.apply"), e.apply, kit.Loading(e.busy), kit.Disabled(!e.changed || !selected)).Grow(1),
	).Gap(8)))
}

func (e *glossMaskEditor) partPicker() *fairy.El {
	const separator = "\x01"
	items := []kit.Item{}
	parts := map[string]func(){}
	byPath := func(f glossmask.File) string { return f.Path }
	for _, file := range sortedByName(e.inspection.Files, byPath, e.shell.nameCompare()) {
		for _, part := range file.Parts {
			label := part.Name
			for _, extra := range []string{part.Label, part.Condition} {
				if extra != "" {
					label += " · " + strings.Join(strings.Fields(extra), " ")
				}
			}
			if part.Label == "" && part.Condition == "" {
				label += " · " + T(gimiPrefix+"line", "line", part.Line)
			}
			if len(e.inspection.Files) > 1 {
				label += " (" + file.Path + ")"
			}
			if part.Applied {
				label = "✓ " + label
			}
			value := file.Path + separator + part.ID
			items = append(items, kit.Item{Value: value, Label: label})
			parts[value] = func() { e.open(file.Path, part) }
		}
	}
	return kit.Field(T(glossMaskPrefix+"part"), kit.Combobox("gloss-mask.part", e.target.Path+separator+e.target.PartID,
		items, func(value string) {
			if open := parts[value]; open != nil && !e.busy {
				e.discard(open)
			}
		}, kit.Placeholder(T(glossMaskPrefix+"choose_part")), kit.Disabled(e.busy)))
}

func (e *glossMaskEditor) toolControls(t *kit.Theme) *fairy.El {
	modes := []string{string(glossIsland), string(glossColor), string(glossLasso)}
	box := fairy.Col(
		fairy.Text(T(glossMaskPrefix+"tool")).FontSize(14).Medium(),
		liquidChoice(modes, string(e.tool), func(value string) string { return T(glossMaskPrefix + "tools." + value) },
			false, func(value string) { e.tool = glossTool(value) }),
		liquidHint(T(glossMaskPrefix+"tool_hint."+string(e.tool))),
	).Gap(8)
	if e.tool == glossColor {
		source := "diffuse"
		if e.pick.Material {
			source = "material"
		}
		if e.sheet.LightMap != nil {
			box.Child(liquidChoice([]string{"diffuse", "material"}, source,
				func(value string) string { return T(glossMaskPrefix + "source." + value) }, false,
				func(value string) { e.pick.Material = value == "material" }))
		}
		box.Child(
			liquidRange(
				T(glossMaskPrefix+"tolerance"),
				fmt.Sprintf("%.0f", e.pick.Tolerance),
				e.pick.Tolerance,
				0,
				80,
				1,
				false,
				func(v float64) { e.pick.Tolerance = v },
			),
			liquidCheck(e.pick.Connected, false, T(glossMaskPrefix+"connected"), "",
				func(on bool) { e.pick.Connected = on }),
			liquidCheck(e.pick.InIsland, false, T(glossMaskPrefix+"in_island"), "",
				func(on bool) { e.pick.InIsland = on }),
		)
	}
	layer := e.layer()
	small := []kit.Option{kit.Ghost, kit.Small}
	button := func(label string, onClick func(), disabled bool) *fairy.El {
		return kit.Button(label, onClick, append(slices.Clone(small), kit.Disabled(e.busy || disabled))...).
			Grow(1).Basis(0).MinW(0)
	}
	return box.Child(
		liquidHint(T(glossMaskPrefix+"remove_hint")),
		fairy.Row(
			button(T(glossMaskPrefix+"select_all"), func() { e.selectArea(e.sheet.All(), false) },
				layer == nil || layer.Fixed != nil),
			button(T(glossMaskPrefix+"select_none"), func() { e.selectArea(e.sheet.All(), true) }, layer == nil),
		).Gap(4),
		fairy.Row(
			button(T(bodyShapePrefix+"undo_selection"), e.undo, len(e.undos) == 0),
			button(T(bodyShapePrefix+"redo_selection"), e.redo, len(e.redos) == 0),
		).Gap(4),
	)
}

func (e *glossMaskEditor) layerList(t *kit.Theme) *fairy.El {
	list := fairy.Col().Gap(2)
	// The last layer covers the others, so it is shown on top.
	for n, layer := range slices.Backward(e.layers) {
		color := glossColorOf(n)
		icon, label := lucide.Eye, T(glossMaskPrefix+"hide")
		if layer.Hidden {
			icon, label = lucide.EyeOff, T(glossMaskPrefix+"show")
		}
		row := fairy.Row(
			fairy.Box().Size(10, 10).Radius(3).Shrink(0).
				Fill(fairy.RGBA(uint8(color[0]), uint8(color[1]), uint8(color[2]), 1)),
			fairy.Text(layer.Name).FontSize(14).Grow(1).MinW(0).Ellipsis(),
			kit.IconButton(icon, func() {
				layer.Hidden = !layer.Hidden
				e.paint(nil)
			}, kit.XS, kit.Tooltip(label)).Label(label),
		).Gap(8).Align(fairy.Center).PadXY(8, 4).Radius(6).HoverFill(hoverFill(t)).Cursor(fairy.CursorPointer).
			OnClick(func() {
				e.current = n
				e.paint(nil)
			})
		if n == e.current {
			row.Fill(t.Muted)
		}
		list.Child(row)
	}
	move := func(by int) func() {
		return func() {
			e.change(func() {
				e.layers[e.current], e.layers[e.current+by] = e.layers[e.current+by], e.layers[e.current]
				e.current += by
			})
		}
	}
	last := len(e.layers) - 1
	tools := fairy.Row(
		fairy.Text(T(glossMaskPrefix+"layers")).FontSize(14).Medium().Grow(1).MinW(0),
		kit.IconButton(lucide.Plus, func() {
			e.change(func() {
				e.layers = append(e.layers, e.sheet.NewLayer(e.layerName(), glossmask.PresetSkin))
				e.current = len(e.layers) - 1
			})
		}, kit.Small, kit.Tooltip(T(glossMaskPrefix+"add_layer")), kit.Disabled(e.busy)).Label(T(glossMaskPrefix+"add_layer")),
		kit.IconButton(lucide.ArrowUp, move(1), kit.Small, kit.Tooltip(T(glossMaskPrefix+"move_up")),
			kit.Disabled(e.busy || e.current >= last)).Label(T(glossMaskPrefix+"move_up")),
		kit.IconButton(lucide.ArrowDown, move(-1), kit.Small, kit.Tooltip(T(glossMaskPrefix+"move_down")),
			kit.Disabled(e.busy || e.current == 0)).Label(T(glossMaskPrefix+"move_down")),
		kit.IconButton(lucide.Trash, func() {
			e.change(func() { e.layers = slices.Delete(slices.Clone(e.layers), e.current, e.current+1) })
		}, kit.Small, kit.Tooltip(T("g.delete")), kit.Disabled(e.busy || last == 0)).Label(T("g.delete")),
	).Gap(4).Align(fairy.Center)
	return fairy.Col(tools, list).Gap(4)
}

func (e *glossMaskEditor) layerControls(layer *glossmask.Layer) *fairy.El {
	edit := func(change func(*glossmask.Layer)) {
		change(layer)
		e.changed = true
	}
	presets := lo.Map(glossmask.Presets(), func(p glossmask.Preset, _ int) kit.Item {
		return kit.Item{Value: string(p), Label: T(glossMaskPrefix + "presets." + string(p))}
	})
	shape := "line"
	if layer.Round {
		shape = "round"
	}
	slider := func(key string, value *float64) *fairy.El {
		return liquidRange(T(glossMaskPrefix+"settings."+key), fmt.Sprintf("%.0f%%", *value*100), *value, 0, 1, 0.01,
			e.busy, func(next float64) { edit(func(*glossmask.Layer) { *value = next }) })
	}
	p := &layer.Settings
	return fairy.Col(
		kit.Field(T(glossMaskPrefix+"name"), kit.TextField(layer.Name, func(name string) {
			edit(func(l *glossmask.Layer) { l.Name = name })
		}, kit.Disabled(e.busy))),
		kit.Field(T(glossMaskPrefix+"preset"), kit.Select("gloss-mask.preset", string(layer.Preset), presets,
			func(value string) {
				edit(func(l *glossmask.Layer) {
					l.Preset = glossmask.Preset(value)
					l.Settings, l.Round = l.Preset.Settings()
				})
			}, kit.Disabled(e.busy))),
		slider("skin", &p.Skin),
		slider("edge", &p.Edge),
		fairy.Col(
			fairy.Text(T(glossMaskPrefix+"shape")).FontSize(14).Medium(),
			liquidChoice([]string{"line", "round"}, shape,
				func(value string) string { return T(glossMaskPrefix + "shapes." + value) }, e.busy,
				func(value string) { edit(func(l *glossmask.Layer) { l.Round = value == "round" }) }),
		).Gap(6),
		slider("top", &p.Top),
		slider("bottom", &p.Bottom),
		slider("start", &p.Start),
		slider("end", &p.End),
		slider("wet", &p.Wet),
		liquidHint(T(glossMaskPrefix+"height_hint")),
	).Gap(14)
}
