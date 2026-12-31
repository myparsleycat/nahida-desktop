// Package lightmapblend mixes one material of a lightmap into another, such as
// skin into a white stocking. A lightmap's alpha is a material number, so the
// mix is a pattern of dots, or a gradient that the ramp patch understands.
package lightmapblend

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
	"nahida.live/desktop/internal/tools/mipmaps"
)

const (
	// ErrorEmptyMask reports a mask with nothing painted.
	ErrorEmptyMask = "LIGHTMAP_BLEND_EMPTY_MASK"
	// ErrorMask reports a mask that is not a readable image.
	ErrorMask = "LIGHTMAP_BLEND_MASK"
	// ErrorTexture reports a lightmap that cannot be read.
	ErrorTexture = "LIGHTMAP_BLEND_TEXTURE"

	diagnosticWhere = "LightmapBlend"
	backupPrefix    = "DISABLED_Backup_"
	patchName       = "RampBlendPatch.ini"
	previewSide     = 1024
	maxSide         = 1 << 13

	// marker tells results of this tool from textures edited elsewhere. The
	// mipmap tool moves it to movedMarkerAt.
	marker        = "LMDT"
	markerAt      = 32
	movedMarkerAt = 56
)

//go:embed RampBlendPatch.ini
var rampPatch []byte

type Inspection struct {
	ModPath   string     `json:"modPath"`
	Lightmaps []Lightmap `json:"lightmaps"`
}

type Lightmap struct {
	Path string `json:"path"`
	// Parts lists the parts that use the texture.
	Parts []gimifx.PartInfo `json:"parts"`
	// Blended has an original this tool can put back.
	Blended bool `json:"blended"`
	// Edited was changed by something else after blending, so either it or the
	// original may be the one to work from.
	Edited bool `json:"edited"`

	diffuse string
}

// Sheet is a lightmap reduced for the screen.
type Sheet struct {
	Diffuse *image.NRGBA
	// Alpha holds the material of each texel of Diffuse and Share how much of
	// the mask covers it, nil without a mask.
	Alpha []uint8
	Share []float32
	// Materials lists the numbers in use, the most common first.
	Materials []Material
	// Skin is the material of the skin-colored texels, if it can be told.
	Skin *uint8
	// Base is the material under the mask.
	Base *uint8
}

type ApplyInput struct {
	ModPath  string  `json:"modPath"`
	Lightmap string  `json:"lightmap"`
	Mask     string  `json:"mask"`
	Material uint8   `json:"material"`
	Pattern  Pattern `json:"pattern"`
	// Double doubles the resolution, which makes the dots finer.
	Double bool `json:"double"`
	// UseEdited works from an edited lightmap instead of its original.
	UseEdited bool `json:"useEdited"`
}

type Service struct{ workspace *gimifx.Workspace }

func New(workspace *gimifx.Workspace) *Service { return &Service{workspace: workspace} }

func (s *Service) run(ctx context.Context, operation, modPath string, action func(*gimifx.Mod) error) error {
	return s.workspace.Run(ctx, gimifx.Request{Tool: diagnosticWhere, Operation: operation, ModPath: modPath}, action)
}

func (s *Service) Inspect(ctx context.Context, modPath string) (Inspection, error) {
	var inspection Inspection
	err := s.run(ctx, "inspect-lightmap-blend", modPath, func(m *gimifx.Mod) (err error) {
		inspection, _, err = inspect(ctx, m)
		return err
	})
	return inspection, err
}

// Open reads a lightmap for the screen, with the mask when it is set.
func (s *Service) Open(ctx context.Context, input ApplyInput) (Sheet, error) {
	var sheet Sheet
	err := s.run(ctx, "open-lightmap-blend", input.ModPath, func(m *gimifx.Mod) error {
		lightmap, _, err := find(ctx, m, input.Lightmap)
		if err != nil {
			return err
		}
		m.At("read", "lightmap", lightmap.Path)
		path := filepath.Join(m.Root, lightmap.Path)
		if lightmap.Blended && (!lightmap.Edited || !input.UseEdited) {
			path = backupPath(path)
		}
		source, err := m.Snapshot(ctx, path)
		if err != nil {
			return err
		}
		texture, err := decodeSource(source.Before, lightmap.Path)
		if err != nil {
			return err
		}
		sheet, err = newSheet(ctx, m, lightmap, texture, input.Mask)
		return err
	})
	return sheet, err
}

func (s *Service) Apply(ctx context.Context, input ApplyInput) (Inspection, error) {
	if !slices.Contains([]Pattern{PatternSmooth, PatternNoise, PatternGrid, PatternWeave}, input.Pattern) {
		return Inspection{}, infra.ContractError(gimifx.ErrorInvalid + ":pattern")
	}
	var inspection Inspection
	err := s.run(ctx, "apply-lightmap-blend", input.ModPath, func(m *gimifx.Mod) error {
		lightmap, inis, err := find(ctx, m, input.Lightmap)
		if err != nil {
			return err
		}
		m.At("blend", "lightmap", lightmap.Path, "pattern", input.Pattern)
		path := filepath.Join(m.Root, lightmap.Path)
		current, backup, err := sources(ctx, m, path, lightmap.Blended)
		if err != nil {
			return err
		}
		backup.Data = current.Before
		if lightmap.Blended && (!lightmap.Edited || !input.UseEdited) {
			backup.Data = backup.Before
		}
		output, base, err := build(ctx, backup.Data, input)
		if err != nil {
			return err
		}
		current.Data = output
		writes := []gimifx.Write{backup, current}

		var materials *[2]uint8
		if input.Pattern == PatternSmooth {
			materials = &[2]uint8{input.Material, base}
		}
		if err := m.Commit(ctx, append(writes, connect(inis, path, materials)...)); err != nil {
			return err
		}
		inspection, _, err = inspect(ctx, m)
		return err
	})
	return inspection, err
}

// Restore puts the original lightmap back.
func (s *Service) Restore(ctx context.Context, modPath, lightmapPath string) (Inspection, error) {
	var inspection Inspection
	err := s.run(ctx, "restore-lightmap-blend", modPath, func(m *gimifx.Mod) error {
		lightmap, inis, err := find(ctx, m, lightmapPath)
		if err != nil {
			return err
		}
		m.At("restore", "lightmap", lightmap.Path)
		path := filepath.Join(m.Root, lightmap.Path)
		current, backup, err := sources(ctx, m, path, true)
		if err != nil {
			return err
		}
		current.Data = backup.Before
		writes := append([]gimifx.Write{current}, connect(inis, path, nil)...)
		if err := m.Commit(ctx, append(writes, backup)); err != nil {
			return err
		}
		inspection, _, err = inspect(ctx, m)
		return err
	})
	return inspection, err
}

func backupPath(path string) string {
	dir, name := filepath.Split(path)
	return filepath.Join(dir, backupPrefix+name)
}

func find(ctx context.Context, m *gimifx.Mod, path string) (Lightmap, []*gimifx.INI, error) {
	inspection, inis, err := inspect(ctx, m)
	if err != nil {
		return Lightmap{}, nil, err
	}
	for _, lightmap := range inspection.Lightmaps {
		if platform.SamePathFold(lightmap.Path, path) {
			return lightmap, inis, nil
		}
	}
	return Lightmap{}, nil, infra.ContractError(gimifx.ErrorStale + ":" + path)
}

func inspect(ctx context.Context, m *gimifx.Mod) (Inspection, []*gimifx.INI, error) {
	inspection := Inspection{ModPath: m.Root, Lightmaps: []Lightmap{}}
	inis, err := m.LoadINIs(ctx)
	if err != nil {
		return inspection, nil, err
	}
	byPath := map[string]int{}
	for _, ini := range inis {
		resources := ini.Doc.Resources()
		for _, part := range ini.Doc.Parts() {
			path, ok := texturePath(ini, resources, part.LightMap)
			if !ok {
				continue
			}
			rel, err := filepath.Rel(m.Root, path)
			if err != nil {
				return inspection, nil, err
			}
			key := platform.PathFoldKey(path)
			at, seen := byPath[key]
			if !seen {
				lightmap, err := stateOf(ctx, path)
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err != nil {
					return inspection, nil, err
				}
				lightmap.Path = rel
				at = len(inspection.Lightmaps)
				byPath[key] = at
				inspection.Lightmaps = append(inspection.Lightmaps, lightmap)
			}
			lightmap := &inspection.Lightmaps[at]
			lightmap.Parts = append(lightmap.Parts, part.Info())
			if diffuse, ok := texturePath(ini, resources, part.Diffuse); ok && lightmap.diffuse == "" {
				lightmap.diffuse = diffuse
			}
		}
	}
	return inspection, inis, nil
}

func texturePath(ini *gimifx.INI, resources map[string]gimifx.Resource, name string) (string, bool) {
	path, err := gimifx.ResourcePath(ini.Dir, resources[strings.ToLower(name)].Values["filename"])
	return path, err == nil && strings.EqualFold(filepath.Ext(path), ".dds")
}

func stateOf(ctx context.Context, path string) (Lightmap, error) {
	if err := ctx.Err(); err != nil {
		return Lightmap{}, err
	}
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return Lightmap{}, err
	}
	defer release()
	file, err := os.Open(path)
	if err != nil {
		return Lightmap{}, err
	}
	defer func() { _ = file.Close() }()
	var lightmap Lightmap
	if _, err := os.Stat(backupPath(path)); err == nil {
		head := make([]byte, movedMarkerAt+len(marker))
		_, err := file.ReadAt(head, 0)
		lightmap.Blended = true
		lightmap.Edited = err != nil || string(head[markerAt:markerAt+len(marker)]) != marker &&
			string(head[movedMarkerAt:]) != marker
	}
	return lightmap, nil
}

func sources(ctx context.Context, m *gimifx.Mod, path string, blended bool) (gimifx.Write, gimifx.Write, error) {
	current, err := m.Snapshot(ctx, path)
	if err != nil {
		return current, gimifx.Write{}, err
	}
	backup, err := m.Snapshot(ctx, backupPath(path))
	if err == nil && (current.Before == nil || blended != (backup.Before != nil)) {
		err = infra.ContractError(gimifx.ErrorStale + ":" + path)
	}
	return current, backup, err
}

func decodeSource(data []byte, path string) (*image.NRGBA, error) {
	texture, err := gimifx.DecodeTexture(data, 0)
	if err != nil {
		return nil, infra.WithCause(infra.ContractError(ErrorTexture+":"+path), err)
	}
	return texture, nil
}

func loadMask(ctx context.Context, path string, width, height int) (mask, error) {
	painted, err := gimifx.ReadTexture(ctx, path, 0)
	if err != nil {
		if ctx.Err() != nil {
			return mask{}, ctx.Err()
		}
		return mask{}, infra.WithCause(infra.ContractError(ErrorMask+":"+filepath.Base(path)), err)
	}
	m := readMask(painted, width, height)
	if !m.any {
		return mask{}, infra.ContractError(ErrorEmptyMask + ":" + filepath.Base(path))
	}
	return m, nil
}

func newSheet(
	ctx context.Context,
	m *gimifx.Mod,
	lightmap Lightmap,
	texture *image.NRGBA,
	maskPath string,
) (Sheet, error) {
	alpha := alphaOf(texture)
	width, height := texture.Bounds().Dx(), texture.Bounds().Dy()
	scale := max((max(width, height)+previewSide-1)/previewSide, 1)
	side := image.Rect(0, 0, max(width/scale, 1), max(height/scale, 1))
	sheet := Sheet{Materials: materials(alpha), Alpha: make([]uint8, side.Dx()*side.Dy())}

	diffuse := texture
	if lightmap.diffuse != "" {
		m.At("read", "diffuse", lightmap.diffuse)
		if read, err := gimifx.ReadTexture(ctx, lightmap.diffuse, 0); err == nil {
			diffuse = read
			sheet.Skin = skinMaterial(diffuse, alpha, width, height)
		}
	}
	sheet.Diffuse = image.NewNRGBA(side)
	var painted mask
	if maskPath != "" {
		var err error
		if painted, err = loadMask(ctx, maskPath, width, height); err != nil {
			return Sheet{}, err
		}
		base := baseMaterial(alpha, painted)
		sheet.Base, sheet.Share = &base, make([]float32, len(sheet.Alpha))
	}
	for i := range sheet.Alpha {
		x, y := i%side.Dx(), i/side.Dx()
		at := y*scale*width + x*scale
		sheet.Alpha[i] = alpha[at]
		if sheet.Share != nil {
			sheet.Share[i] = painted.share[at]
		}
		color := diffuse.NRGBAAt(x*diffuse.Bounds().Dx()/side.Dx(), y*diffuse.Bounds().Dy()/side.Dy())
		color.A = 255
		sheet.Diffuse.SetNRGBA(x, y, color)
	}
	return sheet, nil
}

func alphaOf(texture *image.NRGBA) []uint8 {
	alpha := make([]uint8, len(texture.Pix)/4)
	for i := range alpha {
		alpha[i] = texture.Pix[i*4+3]
	}
	return alpha
}

// build returns the blended lightmap and the material under the mask.
func build(ctx context.Context, original []byte, input ApplyInput) (output []byte, base uint8, err error) {
	texture, err := decodeSource(original, input.Lightmap)
	if err != nil {
		return nil, 0, err
	}
	width, height := texture.Bounds().Dx(), texture.Bounds().Dy()
	if input.Double && input.Pattern != PatternSmooth && max(width, height)*2 <= maxSide {
		texture = double(texture)
		width, height = width*2, height*2
	}
	if width%4 != 0 || height%4 != 0 {
		return nil, 0, infra.ContractError(ErrorTexture + ":" + input.Lightmap)
	}
	painted, err := loadMask(ctx, input.Mask, width, height)
	if err != nil {
		return nil, 0, err
	}
	alpha := alphaOf(texture)
	base = baseMaterial(alpha, painted)
	for i, value := range mix(alpha, width, painted, input.Material, input.Pattern) {
		texture.Pix[i*4+3] = value
	}

	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	output, err = gimifx.EncodeMaterialsDDS(texture, gimifx.IsSRGB(original))
	if err != nil {
		return nil, 0, err
	}
	copy(output[markerAt:], marker)
	const levelsAt = 28
	if len(original) > levelsAt+4 && binary.LittleEndian.Uint32(original[levelsAt:]) > 1 {
		if output, err = mipmaps.Add(ctx, input.Lightmap, output); err != nil {
			return nil, 0, fmt.Errorf("add mipmaps to %q: %w", input.Lightmap, err)
		}
	}
	return output, base, nil
}

func double(src *image.NRGBA) *image.NRGBA {
	out := image.NewNRGBA(image.Rect(0, 0, src.Bounds().Dx()*2, src.Bounds().Dy()*2))
	for y := range out.Bounds().Dy() {
		for x := range out.Bounds().Dx() {
			out.SetNRGBA(x, y, src.NRGBAAt(x/2, y/2))
		}
	}
	return out
}

// connect makes every part that uses the lightmap blend the materials, or
// stops it when they are nil. The ramp patch lives next to the INI that needs
// it, so that the mod still works where this app is not installed.
func connect(inis []*gimifx.INI, path string, materials *[2]uint8) []gimifx.Write {
	var writes []gimifx.Write
	needed, dirs := map[string]bool{}, []string{}
	patches := map[string]gimifx.Write{}
	for _, ini := range inis {
		key := platform.PathFoldKey(ini.Dir)
		if platform.SamePathFold(filepath.Base(ini.Rel), patchName) {
			patches[key] = gimifx.WriteINI(ini, ini.Doc)
			continue
		}
		resources := ini.Doc.Resources()
		for _, part := range ini.Doc.Parts() {
			if used, ok := texturePath(ini, resources, part.LightMap); !ok || !platform.SamePathFold(used, path) {
				continue
			}
			if current, ok := ini.Doc.Part(part.ID); ok {
				ini.Doc.SetRampBlend(current, materials)
			}
		}
		if _, seen := needed[key]; !seen {
			dirs = append(dirs, ini.Dir)
		}
		needed[key] = needed[key] || ini.Doc.UsesRampBlend()
		write := gimifx.WriteINI(ini, ini.Doc)
		if !bytes.Equal(write.Before, write.Data) {
			writes = append(writes, write)
		}
	}
	for _, dir := range dirs {
		key := platform.PathFoldKey(dir)
		patch, ok := patches[key]
		if !ok {
			patch.Path = filepath.Join(dir, patchName)
		}
		same := ok && bytes.Equal(bytes.ReplaceAll(patch.Before, []byte("\r\n"), []byte("\n")), rampPatch)
		switch {
		case needed[key] && materials != nil && !same:
			patch.Data = rampPatch
		case !needed[key] && same:
			patch.Data = nil
		default:
			continue
		}
		writes = append(writes, patch)
	}
	return writes
}
