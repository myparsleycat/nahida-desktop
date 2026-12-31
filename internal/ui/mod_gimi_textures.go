package ui

import (
	"context"
	"image"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/kit"
	"github.com/samber/lo"

	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools"
	lightmapblend "nahida.live/desktop/internal/tools/lightmap_blend"
	normalmap "nahida.live/desktop/internal/tools/normal_map"
)

const (
	normalMapPrefix     = "page.tools.normal_map."
	lightmapBlendPrefix = "page.tools.lightmap_blend."

	gimiPreviewSide = 360
)

// normalMapTool gives parts of old characters a normal map.
type normalMapTool struct {
	inspection normalmap.Inspection
	enabled    map[gimiPartID]bool
	settings   normalmap.Settings
	regenerate bool

	focus gimiPartID
	// preview shows shown; another request starts when wanted differs once the running one ends.
	preview       *fairy.Image
	previewErr    error
	shown, wanted normalMapPreview
	previewing    bool
}

type normalMapPreview struct {
	id       gimiPartID
	settings normalmap.Settings
}

func newNormalMapTool() *normalMapTool {
	return &normalMapTool{settings: normalmap.Settings{Cloth: 1, Metal: 1, FlatSkin: true}}
}

func (*normalMapTool) name() string { return "normal_map" }

func (*normalMapTool) width() float32 { return 860 }

func (n *normalMapTool) runtime() string { return n.inspection.Runtime.State }

func (n *normalMapTool) empty() bool { return len(n.inspection.Files) == 0 }

func (n *normalMapTool) dirty() bool { return len(n.changes()) > 0 }

func (n *normalMapTool) inspect(ctx context.Context, t *tools.Tools, modPath string) (func(), error) {
	inspection, err := t.NormalMapInspect(ctx, modPath)
	return func() { n.show(inspection) }, err
}

func (n *normalMapTool) show(inspection normalmap.Inspection) {
	n.inspection, n.enabled = inspection, map[gimiPartID]bool{}
	for _, file := range inspection.Files {
		for _, part := range file.Parts {
			n.enabled[gimiPartID{file.Path, part.ID}] = part.State == normalmap.StateApplied
		}
	}
}

func (n *normalMapTool) changes() (changes []normalmap.Change) {
	for _, file := range n.inspection.Files {
		for _, part := range file.Parts {
			on := n.enabled[gimiPartID{file.Path, part.ID}]
			if on != (part.State == normalmap.StateApplied) || on && n.regenerate {
				changes = append(changes, normalmap.Change{Path: file.Path, PartID: part.ID, Enabled: on})
			}
		}
	}
	return changes
}

func (n *normalMapTool) request(s *Shell, d *gimiDraft) {
	n.wanted = normalMapPreview{n.focus, n.settings}
	if n.previewing || n.wanted == n.shown || n.focus == (gimiPartID{}) {
		return
	}
	n.previewing = true
	wanted := n.wanted
	s.background(func(ctx context.Context) {
		normal, err := s.deps.Tools.NormalMapPreview(ctx, d.modPath, wanted.id.path, wanted.id.part, wanted.settings)
		var preview *fairy.Image
		if err == nil {
			preview = fairy.NewImage(normal)
		}
		fairy.Go(func() {
			if err != nil {
				s.modError(err, "normal_map-preview", map[string]any{"path": d.modPath, "file": wanted.id.path})
			}
			n.previewing, n.shown, n.preview, n.previewErr = false, wanted, preview, err
			n.request(s, d)
		})
	})
}

func (n *normalMapTool) body(s *Shell, d *gimiDraft) *fairy.El {
	t := kit.T()
	list := fairy.Col().Gap(12)
	byPath := func(f normalmap.File) string { return f.Path }
	for _, file := range sortedByName(n.inspection.Files, byPath, s.nameCompare()) {
		rows := fairy.Col(fairy.Text(file.Path).FontSize(14).Medium().Ellipsis()).Gap(4)
		for _, part := range file.Parts {
			id := gimiPartID{file.Path, part.ID}
			usable := part.State == normalmap.StateAvailable || part.State == normalmap.StateApplied
			status := ""
			if !usable {
				status = T(normalMapPrefix + "state." + string(part.State))
			}
			focus := func() {
				n.focus = id
				n.request(s, d)
			}
			if !usable {
				focus = nil
			}
			rows.Child(
				gimiRow(n.enabled[id], d.busy || !usable, n.focus == id, part.Name, gimiPartDetail(part.PartInfo),
					status, func(on bool) {
						n.enabled[id] = on
						focus()
					}, focus),
			)
		}
		list.Child(rows)
	}

	slider := func(key string, value float64, set func(float64)) *fairy.El {
		return liquidRange(T(normalMapPrefix+key), strconv.Itoa(int(value*100+0.5))+"%", value, 0,
			normalmap.MaxStrength, 0.05, d.busy, func(next float64) {
				set(next)
				n.request(s, d)
			})
	}
	controls := fairy.Col(
		slider("cloth", n.settings.Cloth, func(v float64) { n.settings.Cloth = v }),
		slider("metal", n.settings.Metal, func(v float64) { n.settings.Metal = v }),
		liquidCheck(n.settings.FlatSkin, d.busy, T(normalMapPrefix+"flat_skin"), "", func(on bool) {
			n.settings.FlatSkin = on
			n.request(s, d)
		}),
		liquidCheck(n.regenerate, d.busy, T(normalMapPrefix+"regenerate"), T(normalMapPrefix+"regenerate_hint"),
			func(on bool) { n.regenerate = on }),
	).Gap(16)

	preview := fairy.Box().Size(gimiPreviewSide, gimiPreviewSide).Radius(6).Clip().Fill(t.Muted.Alpha(0.3)).Center()
	switch {
	case n.previewErr != nil:
		preview.Child(fairy.Text(gimiError(n.previewErr)).FontSize(12).Color(t.MutedForeground).
			TextAlign(fairy.TextCenter).Wrap().Pad(16))
	case n.preview != nil:
		preview.Child(fairy.ImageEl(n.preview).Fit(fairy.FitContain).WFull().HFull())
	case n.previewing:
		preview.Child(gimiLoading("mod.gimi.normal-map.preview"))
	default:
		preview.Child(fairy.Text(T(normalMapPrefix + "preview_hint")).FontSize(12).Color(t.MutedForeground).
			TextAlign(fairy.TextCenter).Wrap().Pad(16))
	}
	return fairy.Row(
		fairy.Col(fairy.Col(list).MaxH(260).ScrollY(), controls).Gap(16).Grow(1).MinW(0),
		preview.Shrink(0),
	).Gap(20).Align(fairy.Start)
}

func (n *normalMapTool) actions(s *Shell, d *gimiDraft) []*fairy.El {
	return []*fairy.El{kit.Button(T("g.apply"), func() {
		input := normalmap.ApplyInput{
			ModPath: d.modPath, Changes: n.changes(), Settings: n.settings, Regenerate: n.regenerate,
		}
		s.runGimi(d, "apply", T(gimiPrefix+"applied"), func(ctx context.Context, t *tools.Tools) (func(), error) {
			inspection, err := t.NormalMapApply(ctx, input)
			return func() {
				n.regenerate = false
				n.show(inspection)
			}, err
		})
	}, kit.Loading(d.busy), kit.Disabled(d.loading || !n.dirty()))}
}

// lightmapBlendTool mixes a material into the painted area of a lightmap.
type lightmapBlendTool struct {
	inspection lightmapblend.Inspection
	input      lightmapblend.ApplyInput
	sheet      *lightmapblend.Sheet
	sheetErr   error
	opening    int
	picked     bool
	preview    *fairy.Image
}

func newLightmapBlendTool() *lightmapBlendTool {
	return &lightmapBlendTool{input: lightmapblend.ApplyInput{Pattern: lightmapblend.PatternSmooth, UseEdited: true}}
}

func (*lightmapBlendTool) name() string { return "lightmap_blend" }

func (*lightmapBlendTool) width() float32 { return 860 }

func (*lightmapBlendTool) runtime() string { return "" }

func (b *lightmapBlendTool) empty() bool { return len(b.inspection.Lightmaps) == 0 }

func (b *lightmapBlendTool) dirty() bool { return b.input.Mask != "" }

func (b *lightmapBlendTool) inspect(ctx context.Context, t *tools.Tools, modPath string) (func(), error) {
	inspection, err := t.LightmapBlendInspect(ctx, modPath)
	return func() { b.input.ModPath, b.inspection = modPath, inspection }, err
}

func (b *lightmapBlendTool) lightmap() (lightmapblend.Lightmap, bool) {
	return lo.Find(
		b.inspection.Lightmaps,
		func(l lightmapblend.Lightmap) bool { return platform.SamePathFold(l.Path, b.input.Lightmap) },
	)
}

// open reads the chosen lightmap and mask again. Only the latest request shows.
func (b *lightmapBlendTool) open(s *Shell, d *gimiDraft) {
	b.opening++
	request, input := b.opening, b.input
	s.background(func(ctx context.Context) {
		sheet, err := s.deps.Tools.LightmapBlendOpen(ctx, input)
		fairy.Go(func() {
			if request != b.opening {
				return
			}
			b.sheet, b.sheetErr = nil, err
			if err != nil {
				s.modError(err, "lightmap_blend-open", map[string]any{"path": d.modPath, "lightmap": input.Lightmap})
				return
			}
			b.sheet = &sheet
			if sheet.Skin != nil && !b.picked {
				b.input.Material = *sheet.Skin
			}
			b.paint()
		})
	})
}

// paint tints the material to mix in red, the one under the mask blue and the mask green.
func (b *lightmapBlendTool) paint() {
	img := image.NewNRGBA(b.sheet.Diffuse.Bounds())
	copy(img.Pix, b.sheet.Diffuse.Pix)
	near := func(a, b uint8) bool { return max(a, b)-min(a, b) <= lightmapblend.Tolerance }
	for i, material := range b.sheet.Alpha {
		if near(material, b.input.Material) {
			tintPixel(img.Pix[i*4:], [3]float32{255, 40, 40}, 0.4)
		} else if b.sheet.Base != nil && near(material, *b.sheet.Base) {
			tintPixel(img.Pix[i*4:], [3]float32{40, 90, 255}, 0.25)
		}
		if b.sheet.Share != nil {
			tintPixel(img.Pix[i*4:], [3]float32{40, 230, 80}, b.sheet.Share[i]*0.6)
		}
	}
	b.preview = fairy.NewImage(img)
}

func tintPixel(pixel []byte, color [3]float32, share float32) {
	for c, value := range color {
		pixel[c] = uint8(float32(pixel[c])*(1-share) + value*share)
	}
}

func (b *lightmapBlendTool) chooseMask(s *Shell, d *gimiDraft) {
	go func() {
		result, err := s.deps.Dialog.ShowOpenDialog(platform.OpenDialogOptions{
			Title: T(lightmapBlendPrefix + "choose_mask"),
			Filters: []platform.FileFilter{
				{Name: "Image", Extensions: []string{"png", "dds", "jpg", "bmp", "webp"}},
			},
			Properties: []string{"openFile"},
			Role:       "lightmap-blend-mask",
		})
		s.post(func() {
			if err != nil {
				s.modError(err, "lightmap_blend-choose-mask", nil)
				return
			}
			if !result.Canceled && len(result.FilePaths) > 0 {
				b.input.Mask = result.FilePaths[0]
				if b.input.Lightmap != "" {
					b.open(s, d)
				}
			}
		})
	}()
}

func (b *lightmapBlendTool) setMaterial(material uint8) {
	b.input.Material, b.picked = material, true
	b.paint()
}

func (b *lightmapBlendTool) body(s *Shell, d *gimiDraft) *fairy.El {
	t := kit.T()
	byPath := func(l lightmapblend.Lightmap) string { return l.Path }
	items := lo.Map(
		sortedByName(b.inspection.Lightmaps, byPath, s.nameCompare()),
		func(l lightmapblend.Lightmap, _ int) kit.Item {
			label := l.Path
			if l.Blended {
				label += " (" + T(lightmapBlendPrefix+"blended") + ")"
			}
			return kit.Item{Value: l.Path, Label: label}
		},
	)
	maskLabel := T(lightmapBlendPrefix + "choose_mask")
	if b.input.Mask != "" {
		maskLabel = filepath.Base(b.input.Mask)
	}
	patterns := []lightmapblend.Pattern{
		lightmapblend.PatternSmooth, lightmapblend.PatternNoise, lightmapblend.PatternGrid, lightmapblend.PatternWeave,
	}
	controls := fairy.Col(
		kit.Field(T(lightmapBlendPrefix+"lightmap"), kit.Select("mod.gimi.lightmap", b.input.Lightmap, items,
			func(value string) {
				b.input.Lightmap, b.picked = value, false
				b.open(s, d)
			}, kit.Placeholder(T(lightmapBlendPrefix+"choose_lightmap")), kit.Disabled(d.busy))),
		kit.Field(T(lightmapBlendPrefix+"mask"), kit.Button(maskLabel, func() { b.chooseMask(s, d) }, kit.Ghost,
			kit.Disabled(d.busy)), kit.Description(T(lightmapBlendPrefix+"mask_hint"))),
		kit.Field(T(lightmapBlendPrefix+"pattern"), kit.Select("mod.gimi.pattern", string(b.input.Pattern),
			lo.Map(patterns, func(p lightmapblend.Pattern, _ int) kit.Item {
				return kit.Item{Value: string(p), Label: T(lightmapBlendPrefix + "patterns." + string(p))}
			}), func(value string) { b.input.Pattern = lightmapblend.Pattern(value) }, kit.Disabled(d.busy)),
			kit.Description(T(lightmapBlendPrefix+"pattern_hint."+lo.Ternary(
				b.input.Pattern == lightmapblend.PatternSmooth, "smooth", "dots")))),
	).Gap(16).Grow(1).MinW(0)
	if b.input.Pattern != lightmapblend.PatternSmooth {
		controls.Child(liquidCheck(b.input.Double, d.busy, T(lightmapBlendPrefix+"double"), "",
			func(on bool) { b.input.Double = on }))
	}
	if lightmap, ok := b.lightmap(); ok && lightmap.Edited {
		controls.Child(liquidCheck(b.input.UseEdited, d.busy, T(lightmapBlendPrefix+"use_edited"),
			T(lightmapBlendPrefix+"use_edited_hint"), func(on bool) {
				b.input.UseEdited = on
				b.open(s, d)
			}))
	}

	preview := fairy.Box().Size(gimiPreviewSide, gimiPreviewSide).Radius(6).Clip().Fill(t.Muted.Alpha(0.3)).Center()
	side := fairy.Col(preview).Gap(8).W(gimiPreviewSide).Shrink(0)
	switch {
	case b.sheetErr != nil:
		preview.Child(fairy.Text(gimiError(b.sheetErr)).FontSize(12).Color(t.MutedForeground).
			TextAlign(fairy.TextCenter).Wrap().Pad(16))
	case b.sheet != nil:
		bounds := b.sheet.Diffuse.Bounds()
		scale := gimiPreviewSide / float32(max(bounds.Dx(), bounds.Dy()))
		preview.Child(fairy.ImageEl(b.preview).Fit(fairy.FitFill).
			Size(float32(bounds.Dx())*scale, float32(bounds.Dy())*scale).Cursor(fairy.CursorCrosshair).
			OnPointerDown(func(p fairy.PointerEvent) {
				x, y := int(p.LocalX/scale), int(p.LocalY/scale)
				if !d.busy && p.Button == 0 && image.Pt(x, y).In(bounds) {
					b.setMaterial(b.sheet.Alpha[y*bounds.Dx()+x])
				}
			}))
		side.Child(liquidHint(T(lightmapBlendPrefix+"material_hint")), b.materialRow(d))
	default:
		preview.Child(fairy.Text(T(lightmapBlendPrefix + "preview_hint")).FontSize(12).Color(t.MutedForeground).
			TextAlign(fairy.TextCenter).Wrap().Pad(16))
	}
	return fairy.Row(controls, side).Gap(20).Align(fairy.Start)
}

func (b *lightmapBlendTool) materialRow(d *gimiDraft) *fairy.El {
	items := lo.Map(b.sheet.Materials, func(m lightmapblend.Material, _ int) kit.Item {
		label := strconv.Itoa(int(m.Value))
		if b.sheet.Skin != nil && *b.sheet.Skin == m.Value {
			label += " (" + T(lightmapBlendPrefix+"skin") + ")"
		}
		return kit.Item{Value: strconv.Itoa(int(m.Value)), Label: label}
	})
	current := strconv.Itoa(int(b.input.Material))
	if !slices.ContainsFunc(items, func(i kit.Item) bool { return i.Value == current }) {
		items = append(items, kit.Item{Value: current, Label: current})
	}
	return kit.Field(
		T(lightmapBlendPrefix+"material"),
		kit.Select("mod.gimi.material", current, items, func(value string) {
			if number, err := strconv.ParseUint(value, 10, 8); err == nil {
				b.setMaterial(uint8(number))
			}
		}, kit.Disabled(d.busy)),
	)
}

func (b *lightmapBlendTool) actions(s *Shell, d *gimiDraft) []*fairy.El {
	lightmap, chosen := b.lightmap()
	ready := chosen && b.sheet != nil && b.sheet.Base != nil && *b.sheet.Base != b.input.Material
	run := func(operation, done string,
		change func(context.Context, *tools.Tools) (lightmapblend.Inspection, error),
	) func() {
		return func() {
			s.runGimi(d, operation, done, func(ctx context.Context, t *tools.Tools) (func(), error) {
				inspection, err := change(ctx, t)
				return func() {
					b.inspection = inspection
					b.open(s, d)
				}, err
			})
		}
	}
	input := b.input
	return []*fairy.El{
		kit.Button(T(gimiPrefix+"restore"), run("restore", T(gimiPrefix+"restored"),
			func(ctx context.Context, t *tools.Tools) (lightmapblend.Inspection, error) {
				return t.LightmapBlendRestore(ctx, d.modPath, input.Lightmap)
			}), kit.Ghost, kit.Disabled(d.busy || !lightmap.Blended)),
		kit.Button(T("g.apply"), run("apply", T(gimiPrefix+"applied"),
			func(ctx context.Context, t *tools.Tools) (lightmapblend.Inspection, error) {
				return t.LightmapBlendApply(ctx, input)
			}), kit.Loading(d.busy), kit.Disabled(!ready)),
	}
}
