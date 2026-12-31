// Package glossmask makes the masks StockingFX reads: where a part of a mod
// shines like a stocking, skin or satin, how strongly, and where skin shows
// through. The user picks the areas in layers.
package glossmask

import (
	"context"
	"errors"
	"image"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modruntime"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

const (
	// ErrorMesh reports a part whose model cannot be read.
	ErrorMesh = "GLOSS_MASK_MESH"
	// ErrorEmpty reports layers with nothing selected.
	ErrorEmpty = "GLOSS_MASK_EMPTY"

	diagnosticWhere = "GlossMask"

	slotMask, slotSkin, slotLine, slotRound, slotWet = 88, 89, 90, 91, 92

	maskSuffix   = "StockingMask"
	glossSuffix  = "StockingGloss"
	layersSuffix = "_layers.npz"
)

type Inspection struct {
	ModPath string            `json:"modPath"`
	Runtime modruntime.Status `json:"runtime"`
	Files   []File            `json:"files"`
}

type File struct {
	Path  string `json:"path"`
	Parts []Part `json:"parts"`
}

type Part struct {
	gimifx.PartInfo
	// Label is the name the mod gives one of several pieces of a part.
	Label   string `json:"label"`
	Applied bool   `json:"applied"`
	// Twins counts the other toggle variants with the same texture, which can
	// share the mask.
	Twins int `json:"twins"`
}

// Target names one draw of a mod.
type Target struct {
	ModPath string `json:"modPath"`
	Path    string `json:"path"`
	PartID  string `json:"partId"`
}

type Service struct{ workspace *gimifx.Workspace }

func New(workspace *gimifx.Workspace) *Service { return &Service{workspace: workspace} }

func (s *Service) Inspect(ctx context.Context, modPath string) (Inspection, error) {
	var inspection Inspection
	err := s.workspace.Run(ctx, gimifx.Request{
		Tool: diagnosticWhere, Operation: "inspect-gloss-mask", ModPath: modPath, Runtime: gimifx.RuntimeStockingFX,
	}, func(m *gimifx.Mod) (err error) {
		inspection, err = inspect(m)
		return err
	})
	return inspection, err
}

// Open reads the model and textures of a draw, with its layers if it has any.
func (s *Service) Open(ctx context.Context, target Target) (*Sheet, error) {
	var sheet *Sheet
	err := s.workspace.Run(ctx, gimifx.Request{
		Tool: diagnosticWhere, Operation: "open-gloss-mask", ModPath: target.ModPath,
	}, func(m *gimifx.Mod) error {
		ini, part, err := load(m, target)
		if err != nil {
			return err
		}
		sheet, err = open(m, ini, part)
		return err
	})
	return sheet, err
}

// Apply writes the masks of the layers and binds them to the draw, and to its
// twins when share is set.
func (s *Service) Apply(ctx context.Context, target Target, sheet *Sheet, layers []*Layer, share bool,
) (Inspection, error) {
	used := slices.DeleteFunc(slices.Clone(layers), (*Layer).empty)
	if len(used) == 0 {
		return Inspection{}, infra.ContractError(ErrorEmpty)
	}
	made := sheet.compose(used)
	saved, err := saveLayers(layers, sheet.Width, sheet.Height)
	if err != nil {
		return Inspection{}, err
	}
	return s.edit(ctx, "apply-gloss-mask", target, true, func(ini *gimifx.INI, part gimifx.Part) ([]gimifx.Write, error) {
		names := maskNames(ini.Doc, part)
		mask, err := names.path(ini.Dir, names.mask)
		if err != nil {
			return nil, err
		}
		gloss, err := names.path(ini.Dir, names.gloss)
		if err != nil {
			return nil, err
		}
		binds := []gimifx.GlossMask{{Slot: slotMask, Resource: names.maskResource}, {Slot: slotSkin, Resource: names.maskResource}}
		if made.line {
			binds = append(binds, gimifx.GlossMask{Slot: slotLine, Resource: names.maskResource})
		}
		writes := []gimifx.Write{{Path: mask, Data: encodeMask(made.main)}, {Path: layersPath(mask), Data: saved}}
		if made.gloss != nil {
			writes = append(writes, gimifx.Write{Path: gloss, Data: encodeMask(made.gloss)})
			binds = append(binds, gimifx.GlossMask{Slot: slotRound, Resource: names.glossResource})
			if made.wet {
				binds = append(binds, gimifx.GlossMask{Slot: slotWet, Resource: names.glossResource})
			}
		} else {
			writes = append(writes, gimifx.Write{Path: gloss})
		}

		targets := []string{part.ID}
		resources := ini.Doc.Resources()
		for _, other := range ini.Doc.Draws() {
			if other.ID != part.ID && (boundMask(ini.Doc, other, slotMask) != "" &&
				strings.EqualFold(boundMask(ini.Doc, other, slotMask), names.maskResource) ||
				share && isTwin(ini.Doc, resources, part, other)) {
				targets = append(targets, other.ID)
			}
		}
		note := describe(used)
		for _, id := range targets {
			ini.Doc.AddResource(names.maskResource, names.mask)
			if made.gloss != nil {
				ini.Doc.AddResource(names.glossResource, names.gloss)
			}
			if draw, ok := ini.Doc.FindDraw(id); ok {
				ini.Doc.SetGloss(draw, note, binds)
			}
		}
		return writes, nil
	})
}

// Remove unbinds the masks of a draw and deletes the ones nothing else uses.
func (s *Service) Remove(ctx context.Context, target Target) (Inspection, error) {
	return s.edit(ctx, "remove-gloss-mask", target, false, func(ini *gimifx.INI, part gimifx.Part) ([]gimifx.Write, error) {
		before := ini.Doc.Resources()
		masks := ini.Doc.GlossMasks(part)
		ini.Doc.SetGloss(part, "", nil)
		after := ini.Doc.Resources()
		var writes []gimifx.Write
		for _, mask := range masks {
			id := strings.ToLower(mask.Resource)
			if _, kept := after[id]; kept {
				continue
			}
			path, err := gimifx.ResourcePath(ini.Dir, before[id])
			if err != nil || slices.ContainsFunc(writes, func(w gimifx.Write) bool { return w.Path == path }) {
				continue
			}
			writes = append(writes, gimifx.Write{Path: path}, gimifx.Write{Path: layersPath(path)})
		}
		return writes, nil
	})
}

func (s *Service) edit(ctx context.Context, operation string, target Target, install bool,
	change func(*gimifx.INI, gimifx.Part) ([]gimifx.Write, error),
) (Inspection, error) {
	var inspection Inspection
	err := s.workspace.Run(ctx, gimifx.Request{
		Tool: diagnosticWhere, Operation: operation, ModPath: target.ModPath,
		Runtime: gimifx.RuntimeStockingFX, Install: install,
	}, func(m *gimifx.Mod) error {
		ini, part, err := load(m, target)
		if err != nil {
			return err
		}
		writes, err := change(ini, part)
		if err != nil {
			return err
		}
		// The INI comes last to be bound and first to be unbound, so it never
		// names a missing mask.
		if link := gimifx.WriteINI(ini, ini.Doc); install {
			writes = append(writes, link)
		} else {
			writes = append([]gimifx.Write{link}, writes...)
		}
		if err := m.Commit(writes); err != nil {
			return err
		}
		inspection, err = inspect(m)
		return err
	})
	return inspection, err
}

func load(m *gimifx.Mod, target Target) (*gimifx.INI, gimifx.Part, error) {
	m.At("load", "file", target.Path)
	ini, err := m.LoadINI(target.Path)
	if err != nil {
		return nil, gimifx.Part{}, err
	}
	part, ok := ini.Doc.FindDraw(target.PartID)
	if !ok {
		return nil, gimifx.Part{}, infra.ContractError(gimifx.ErrorStale + ":" + target.Path)
	}
	return ini, part, nil
}

func inspect(m *gimifx.Mod) (Inspection, error) {
	inspection := Inspection{ModPath: m.Root, Runtime: m.Runtime, Files: []File{}}
	inis, err := m.LoadINIs()
	if err != nil {
		return inspection, err
	}
	for _, ini := range inis {
		file := File{Path: ini.Rel, Parts: []Part{}}
		resources := ini.Doc.Resources()
		draws := ini.Doc.Draws()
		for _, draw := range draws {
			part := Part{
				PartInfo: draw.Info(), Label: draw.Label, Applied: boundMask(ini.Doc, draw, slotMask) != "",
			}
			for _, other := range draws {
				if other.ID != draw.ID && isTwin(ini.Doc, resources, draw, other) {
					part.Twins++
				}
			}
			file.Parts = append(file.Parts, part)
		}
		if len(file.Parts) > 0 {
			inspection.Files = append(inspection.Files, file)
		}
	}
	return inspection, nil
}

func boundMask(doc *gimifx.Document, part gimifx.Part, slot int) string {
	for _, mask := range doc.GlossMasks(part) {
		if mask.Slot == slot {
			return mask.Resource
		}
	}
	return ""
}

// isTwin reports a toggle variant of the same part with the same texture and
// so the same UV layout, which has no masks yet.
func isTwin(doc *gimifx.Document, resources map[string]gimifx.Resource, part, other gimifx.Part) bool {
	file := func(p gimifx.Part) string {
		return strings.ToLower(resources[strings.ToLower(p.Diffuse)].Values["filename"])
	}
	base := func(p gimifx.Part) string {
		return strings.ToLower(strings.TrimSuffix(p.Name, filepath.Ext(p.Name)))
	}
	return part.Condition != "" && other.Condition != "" && !strings.EqualFold(part.Index, other.Index) &&
		base(part) == base(other) && file(part) != "" && file(part) == file(other) &&
		boundMask(doc, other, slotMask) == ""
}

type names struct {
	mask, maskResource   string
	gloss, glossResource string
}

func (names) path(dir, file string) (string, error) {
	return gimifx.ResourcePath(dir, gimifx.Resource{Values: map[string]string{"filename": file}})
}

// maskNames keeps the names a draw already has. Several draws of one part
// are numbered.
func maskNames(doc *gimifx.Document, part gimifx.Part) names {
	resources := doc.Resources()
	base := part.Name
	var same []string
	for _, draw := range doc.Draws() {
		if draw.Index == part.Index {
			same = append(same, draw.ID)
		}
	}
	if len(same) > 1 {
		base += "_" + strconv.Itoa(slices.Index(same, part.ID)+1)
	}
	out := names{mask: base + maskSuffix + ".dds", maskResource: "Resource" + base + maskSuffix}
	if bound, ok := resources[strings.ToLower(boundMask(doc, part, slotMask))]; ok && bound.Values["filename"] != "" {
		out.mask, out.maskResource = bound.Values["filename"], bound.Name
	}
	stem := strings.ReplaceAll(strings.TrimSuffix(out.mask, filepath.Ext(out.mask)), maskSuffix, "")
	out.gloss = stem + glossSuffix + ".dds"
	out.glossResource = "Resource" + strings.TrimPrefix(strings.ReplaceAll(out.maskResource, maskSuffix, ""), "Resource") + glossSuffix
	if bound, ok := resources[strings.ToLower(boundMask(doc, part, slotRound))]; ok && bound.Values["filename"] != "" {
		out.gloss, out.glossResource = bound.Values["filename"], bound.Name
	}
	return out
}

func layersPath(mask string) string {
	return strings.TrimSuffix(mask, filepath.Ext(mask)) + layersSuffix
}

func describe(layers []*Layer) string {
	titles := make([]string, len(layers))
	for i, layer := range layers {
		titles[i] = strings.Join(strings.Fields(layer.Name), " ")
	}
	return "- " + strings.Join(titles, ", ")
}

func open(m *gimifx.Mod, ini *gimifx.INI, part gimifx.Part) (*Sheet, error) {
	m.At("mesh", "part", part.Name)
	mesh, err := gimifx.ReadMesh(ini.Dir, ini.Doc, part, true)
	if err != nil {
		m.Warn(err)
		return nil, infra.ContractError(ErrorMesh + ":" + part.Name)
	}
	m.At("textures")
	resources := ini.Doc.Resources()
	read := func(name string) *image.NRGBA {
		path, err := gimifx.ResourcePath(ini.Dir, resources[strings.ToLower(name)])
		if err != nil {
			return nil
		}
		texture, err := gimifx.ReadTexture(path, maxMaskSide)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				m.Warn(err)
			}
			return nil
		}
		return texture
	}

	width, height := maxMaskSide, maxMaskSide
	diffuse := read(part.Diffuse)
	if diffuse != nil {
		width, height = diffuse.Bounds().Dx(), diffuse.Bounds().Dy()
		for max(width, height) > maxMaskSide {
			width, height = width/2, height/2
		}
		width, height = max(width, 4), max(height, 4)
	}
	sheet := newSheet(mesh, width, height)
	fit := func(texture *image.NRGBA) *image.NRGBA {
		if texture == nil {
			return nil
		}
		return gimifx.Resize(texture, width, height)
	}
	sheet.Diffuse, sheet.LightMap = fit(diffuse), fit(read(part.LightMap))

	main, gloss := fit(read(boundMask(ini.Doc, part, slotMask))), fit(read(boundMask(ini.Doc, part, slotRound)))
	if main == nil {
		return sheet, nil
	}
	names := maskNames(ini.Doc, part)
	if path, err := names.path(ini.Dir, names.mask); err == nil {
		data, err := os.ReadFile(layersPath(path))
		if err == nil {
			sheet.Layers, err = loadLayers(data, width, height)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			m.Warn(err)
		}
	}
	if len(sheet.Layers) > 0 {
		if made := sheet.compose(sheet.Layers); !sheet.differs(made.main, main) && !sheet.differs(made.gloss, gloss) {
			return sheet, nil
		}
		sheet.Saved = sheet.Layers
	}
	sheet.Layers = []*Layer{{
		Area:  sheet.where(func(i int) bool { return main.Pix[i*4] > 0 }),
		Fixed: &Fixed{Main: main, Gloss: gloss},
	}}
	return sheet, nil
}
