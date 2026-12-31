package ui

import (
	"context"
	"image"
	"math"
	"slices"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
	glossmask "nahida.live/desktop/internal/tools/gloss_mask"
)

const (
	glossMaskPrefix = "page.tools.gloss_mask."

	glossUndoLimit = 30
	glossMinZoom   = 1
	glossMaxZoom   = 16
)

type glossTool string

const (
	glossIsland glossTool = "island"
	glossColor  glossTool = "color"
	glossLasso  glossTool = "lasso"
)

// glossMaskEditor picks where a part of a mod shines, on the model and on its texture.
type glossMaskEditor struct {
	shell            *Shell
	modPath, modName string
	view             sculptViewport

	loading, busy bool
	err           error
	inspection    *glossmask.Inspection

	target  glossmask.Target
	part    glossmask.Part
	opening int
	sheet   *glossmask.Sheet
	layers  []*glossmask.Layer
	current int
	changed bool
	share   bool

	undos, redos [][]*glossmask.Layer

	tool glossTool
	pick glossmask.ColorPick

	texture *fairy.Image
	// zoom and panX, panY place the texture in its panel, in logical pixels from its centre.
	zoom, panX, panY float32
	panFrom          [2]float32
	panelW, panelH   float32

	pressed       fairy.Point
	pressedRemove bool

	// lasso is the outline being drawn, on the model or on the texture.
	lasso        []fairy.Point
	lassoOnModel bool
	lassoRemove  bool
}

func (s *Shell) openGlossMask(path, name string) {
	e := &glossMaskEditor{
		shell: s, modPath: path, modName: name, tool: glossIsland, zoom: 1, share: true,
		pick: glossmask.ColorPick{Tolerance: 24, Connected: true, InIsland: true},
	}
	s.mods.glossMask = e
	e.inspect()
}

func (e *glossMaskEditor) dirty() bool { return e != nil && e.changed }

func (e *glossMaskEditor) inspect() {
	e.loading = true
	s := e.shell
	s.background(func(ctx context.Context) {
		inspection, err := s.deps.Tools.GlossMaskInspect(ctx, e.modPath)
		fairy.Go(func() {
			e.loading, e.err = false, err
			if err != nil {
				s.modError(err, "gloss_mask-inspect", map[string]any{"path": e.modPath})
				return
			}
			e.inspection = &inspection
		})
	})
}

// discard runs next once the user agrees to lose the changes, if there are any.
func (e *glossMaskEditor) discard(next func()) {
	if !e.changed {
		next()
		return
	}
	e.shell.Confirm(Confirmation{
		Title: T("shell.unsaved_title"), Description: T("shell.unsaved_description"),
		ConfirmLabel: T("shell.unsaved_discard"), Danger: true,
		OnResult: func(confirmed bool) {
			if confirmed {
				next()
			}
		},
	})
}

func (s *Shell) requestCloseGlossMask() {
	if e := s.mods.glossMask; e != nil && !e.busy {
		e.discard(func() { s.closeGlossMask() })
	}
}

func (s *Shell) closeGlossMask() {
	if e := s.mods.glossMask; e != nil {
		s.mods.glossMask = nil
		e.opening++
		e.view.close()
	}
}

func (e *glossMaskEditor) open(path string, part glossmask.Part) {
	e.target = glossmask.Target{ModPath: e.modPath, Path: path, PartID: part.ID}
	e.part, e.sheet, e.layers, e.err = part, nil, nil, nil
	e.changed, e.undos, e.redos = false, nil, nil
	e.opening++
	e.view.clear()
	s, request, target := e.shell, e.opening, e.target
	s.background(func(ctx context.Context) {
		sheet, err := s.deps.Tools.GlossMaskOpen(ctx, target)
		fairy.Go(func() {
			if request != e.opening {
				return
			}
			if err != nil {
				s.modError(err, "gloss_mask-open", map[string]any{"path": e.modPath, "file": path})
				e.err = err
				return
			}
			e.show(sheet)
		})
	})
}

func (e *glossMaskEditor) show(sheet *glossmask.Sheet) {
	e.sheet, e.layers, e.current = sheet, sheet.Layers, max(len(sheet.Layers)-1, 0)
	e.zoom, e.panX, e.panY = 1, 0, 0
	for _, layer := range e.layers {
		if layer.Fixed != nil && layer.Name == "" {
			layer.Name = T(glossMaskPrefix + "fixed_layer")
		}
	}
	if len(e.layers) == 0 {
		e.layers = []*glossmask.Layer{sheet.NewLayer(e.layerName(), glossmask.PresetBlackStocking)}
	}

	// The game's space is left-handed, so the model is mirrored to look as it does there.
	positions := make([]float32, 0, len(sheet.Mesh.Positions)*3)
	for _, p := range sheet.Mesh.Positions {
		positions = append(positions, -p[0], p[1], p[2])
	}
	uvs := make([]float32, 0, len(sheet.Mesh.Positions)*2)
	for i := range sheet.Mesh.Positions {
		uvs = append(uvs, float32(sheet.Mesh.UVs[i][0]), float32(sheet.Mesh.UVs[i][1]))
	}
	indices := make([]uint32, 0, len(sheet.Mesh.Triangles)*3)
	for _, triangle := range sheet.Mesh.Triangles {
		indices = append(indices, triangle[0], triangle[2], triangle[1])
	}
	e.view.show(e.target.Path+e.target.PartID, positions, indices)
	e.paint(uvs)
}

func (e *glossMaskEditor) layerName() string {
	return T(glossMaskPrefix+"layer", "number", len(e.layers)+1)
}

// glossColors tell the layers apart.
var glossColors = [][3]float32{
	{255, 70, 160}, {60, 200, 255}, {255, 190, 40}, {120, 230, 90}, {190, 120, 255}, {255, 120, 80},
}

func glossColorOf(index int) [3]float32 { return glossColors[index%len(glossColors)] }

// paint draws the layers over the diffuse on both views. uvs places them on a model shown for the first time.
func (e *glossMaskEditor) paint(uvs []float32) {
	sheet := e.sheet
	img := image.NewNRGBA(image.Rect(0, 0, sheet.Width, sheet.Height))
	for i := range sheet.Width * sheet.Height {
		pixel := img.Pix[i*4 : i*4+4]
		if sheet.Diffuse != nil {
			copy(pixel, sheet.Diffuse.Pix[i*4:i*4+3])
		} else {
			pixel[0], pixel[1], pixel[2] = 150, 150, 150
		}
		pixel[3] = 255
		if sheet.Triangle(i) == gimifx.NoTriangle {
			tintPixel(pixel, [3]float32{}, 0.7)
		}
	}
	for n, layer := range e.layers {
		if layer.Hidden {
			continue
		}
		color, share := glossColorOf(n), float32(0.35)
		if n == e.current {
			share = 0.6
		}
		for i, on := range layer.Area {
			if on {
				tintPixel(img.Pix[i*4:], color, share)
			}
		}
	}
	e.texture = fairy.NewImage(img)
	e.view.setTexture(img, uvs)
}

func (e *glossMaskEditor) layer() *glossmask.Layer {
	if e.current >= len(e.layers) {
		return nil
	}
	return e.layers[e.current]
}

func cloneGlossLayers(layers []*glossmask.Layer) []*glossmask.Layer {
	out := make([]*glossmask.Layer, len(layers))
	for i, layer := range layers {
		copied := *layer
		copied.Area = slices.Clone(layer.Area)
		out[i] = &copied
	}
	return out
}

// change runs an edit of the layers that can be undone.
func (e *glossMaskEditor) change(edit func()) {
	e.undos = append(e.undos, cloneGlossLayers(e.layers))
	if len(e.undos) > glossUndoLimit {
		e.undos = slices.Delete(e.undos, 0, 1)
	}
	e.redos = nil
	edit()
	e.edited()
}

func (e *glossMaskEditor) edited() {
	e.changed = true
	e.current = min(max(e.current, 0), len(e.layers)-1)
	e.paint(nil)
}

func (e *glossMaskEditor) step(from, to *[][]*glossmask.Layer) {
	if e.busy || len(*from) == 0 {
		return
	}
	*to = append(*to, e.layers)
	e.layers = (*from)[len(*from)-1]
	*from = (*from)[:len(*from)-1]
	e.edited()
}

func (e *glossMaskEditor) undo() { e.step(&e.undos, &e.redos) }

func (e *glossMaskEditor) redo() { e.step(&e.redos, &e.undos) }

// selectArea adds an area to the current layer, or takes it out.
func (e *glossMaskEditor) selectArea(area []bool, remove bool) {
	layer := e.layer()
	if e.busy || layer == nil || !slices.Contains(area, true) {
		return
	}
	if layer.Fixed != nil && !remove {
		e.shell.toasts.Show(kit.ToastInfo, T(glossMaskPrefix+"fixed_hint"), "")
		return
	}
	e.change(func() {
		layer := e.layer()
		for i, on := range area {
			if on {
				layer.Area[i] = !remove
			}
		}
	})
}

func (e *glossMaskEditor) pickAt(texel, triangle int, remove bool) {
	if triangle == gimifx.NoTriangle {
		return
	}
	if e.tool == glossColor {
		e.selectArea(e.sheet.Similar(texel, e.pick), remove)
		return
	}
	e.selectArea(e.sheet.Island(triangle), remove)
}

func (e *glossMaskEditor) pickOnTexture(x, y float32, remove bool) {
	point := e.toTexel(fairy.Point{X: x, Y: y})
	column, row := int(math.Floor(point.X)), int(math.Floor(point.Y))
	if column < 0 || row < 0 || column >= e.sheet.Width || row >= e.sheet.Height {
		return
	}
	texel := row*e.sheet.Width + column
	e.pickAt(texel, e.sheet.Triangle(texel), remove)
}

func (e *glossMaskEditor) pickOnModel(x, y float32, remove bool) {
	origin, direction := e.view.modelRay(x, y)
	triangle := e.sheet.Hit(mirrorPoint(origin), mirrorPoint(direction))
	if triangle != gimifx.NoTriangle {
		e.pickAt(e.sheet.TexelOf(triangle), triangle, remove)
	}
}

func mirrorPoint(p vec3) [3]float64 { return [3]float64{-p[0], p[1], p[2]} }

func (e *glossMaskEditor) finishLasso() {
	outline := make([]glossmask.Point, len(e.lasso))
	for i, p := range e.lasso {
		outline[i] = glossmask.Point{X: float64(p.X), Y: float64(p.Y)}
		if !e.lassoOnModel {
			outline[i] = e.toTexel(p)
		}
	}
	e.lasso = nil
	if len(outline) < 3 {
		return
	}
	if !e.lassoOnModel {
		e.selectArea(e.sheet.Lasso(outline), e.lassoRemove)
		return
	}
	width, height := int(math.Ceil(float64(e.view.width))), int(math.Ceil(float64(e.view.height)))
	e.selectArea(e.sheet.LassoModel(outline, width, height, func(p [3]float32) (x, y, depth float64, ok bool) {
		return e.view.project(vec3{-float64(p[0]), float64(p[1]), float64(p[2])})
	}), e.lassoRemove)
}

func (e *glossMaskEditor) apply() {
	if e.busy || e.sheet == nil {
		return
	}
	e.busy = true
	sheet, layers, target, share := e.sheet, cloneGlossLayers(e.layers), e.target, e.share && e.part.Twins > 0
	e.run("apply", func(ctx context.Context, t *tools.Tools) (glossmask.Inspection, error) {
		return t.GlossMaskApply(ctx, target, sheet, layers, share)
	}, func() {
		e.changed = false
		e.shell.toasts.Show(kit.ToastSuccess, T(gimiPrefix+"applied"), "")
	})
}

func (e *glossMaskEditor) remove() {
	e.shell.Confirm(Confirmation{
		Title:        T(glossMaskPrefix + "remove"),
		Description:  T(glossMaskPrefix + "remove_confirm"),
		ConfirmLabel: T(glossMaskPrefix + "remove"),
		Danger:       true,
		OnResult: func(confirmed bool) {
			if !confirmed || e.busy {
				return
			}
			e.busy = true
			target, sheet := e.target, e.sheet
			e.run("remove", func(ctx context.Context, t *tools.Tools) (glossmask.Inspection, error) {
				return t.GlossMaskRemove(ctx, target, sheet)
			}, func() {
				e.shell.toasts.Show(kit.ToastSuccess, T(gimiPrefix+"restored"), "")
				e.open(target.Path, e.part)
			})
		},
	})
}

func (e *glossMaskEditor) run(operation string,
	work func(context.Context, *tools.Tools) (glossmask.Inspection, error), done func(),
) {
	s := e.shell
	s.background(func(ctx context.Context) {
		inspection, err := work(ctx, s.deps.Tools)
		fairy.Go(func() {
			e.busy = false
			if err != nil {
				s.modError(err, "gloss_mask-"+operation, map[string]any{"path": e.modPath})
				s.toasts.Show(kit.ToastError, gimiError(err), "")
				return
			}
			e.inspection = &inspection
			for _, file := range inspection.Files {
				for _, part := range file.Parts {
					if platform.SamePathFold(file.Path, e.target.Path) && part.ID == e.target.PartID {
						e.part = part
					}
				}
			}
			done()
		})
	})
}
