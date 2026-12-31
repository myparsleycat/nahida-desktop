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

	"nahida.live/desktop/internal/infra"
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
		inspection, _, err = inspect(m)
		return err
	})
	return inspection, err
}

// Open reads a lightmap for the screen, with the mask when it is set.
func (s *Service) Open(ctx context.Context, input ApplyInput) (Sheet, error) {
	var sheet Sheet
	err := s.run(ctx, "open-lightmap-blend", input.ModPath, func(m *gimifx.Mod) error {
		lightmap, _, err := find(m, input.Lightmap)
		if err != nil {
			return err
		}
		m.At("read", "lightmap", lightmap.Path)
		texture, _, err := readSource(m, lightmap, input.UseEdited)
		if err != nil {
			return err
		}
		sheet, err = newSheet(m, lightmap, texture, input.Mask)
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
		lightmap, inis, err := find(m, input.Lightmap)
		if err != nil {
			return err
		}
		m.At("blend", "lightmap", lightmap.Path, "pattern", input.Pattern)
		output, original, base, err := build(m, lightmap, input)
		if err != nil {
			return err
		}
		path := filepath.Join(m.Root, lightmap.Path)
		writes := []gimifx.Write{{Path: backupPath(path), Data: original}, {Path: path, Data: output}}

		var materials *[2]uint8
		if input.Pattern == PatternSmooth {
			materials = &[2]uint8{input.Material, base}
		}
		if err := m.Commit(append(writes, connect(inis, path, materials)...)); err != nil {
			return err
		}
		inspection, _, err = inspect(m)
		return err
	})
	return inspection, err
}

// Restore puts the original lightmap back.
func (s *Service) Restore(ctx context.Context, modPath, lightmapPath string) (Inspection, error) {
	var inspection Inspection
	err := s.run(ctx, "restore-lightmap-blend", modPath, func(m *gimifx.Mod) error {
		lightmap, inis, err := find(m, lightmapPath)
		if err != nil {
			return err
		}
		m.At("restore", "lightmap", lightmap.Path)
		path := filepath.Join(m.Root, lightmap.Path)
		original, err := os.ReadFile(backupPath(path))
		if errors.Is(err, fs.ErrNotExist) {
			return infra.ContractError(gimifx.ErrorStale + ":" + lightmap.Path)
		}
		if err != nil {
			return err
		}
		writes := append([]gimifx.Write{{Path: path, Data: original}}, connect(inis, path, nil)...)
		if err := m.Commit(append(writes, gimifx.Write{Path: backupPath(path)})); err != nil {
			return err
		}
		inspection, _, err = inspect(m)
		return err
	})
	return inspection, err
}

func backupPath(path string) string {
	dir, name := filepath.Split(path)
	return filepath.Join(dir, backupPrefix+name)
}

func find(m *gimifx.Mod, path string) (Lightmap, []*gimifx.INI, error) {
	inspection, inis, err := inspect(m)
	if err != nil {
		return Lightmap{}, nil, err
	}
	for _, lightmap := range inspection.Lightmaps {
		if strings.EqualFold(lightmap.Path, path) {
			return lightmap, inis, nil
		}
	}
	return Lightmap{}, nil, infra.ContractError(gimifx.ErrorStale + ":" + path)
}

func inspect(m *gimifx.Mod) (Inspection, []*gimifx.INI, error) {
	inspection := Inspection{ModPath: m.Root, Lightmaps: []Lightmap{}}
	inis, err := m.LoadINIs()
	if err != nil {
		return inspection, nil, err
	}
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
			at := slices.IndexFunc(inspection.Lightmaps, func(l Lightmap) bool { return strings.EqualFold(l.Path, rel) })
			if at < 0 {
				lightmap, err := stateOf(path)
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err != nil {
					return inspection, nil, err
				}
				lightmap.Path = rel
				at = len(inspection.Lightmaps)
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
	path, err := gimifx.ResourcePath(ini.Dir, resources[strings.ToLower(name)])
	return path, err == nil && strings.EqualFold(filepath.Ext(path), ".dds")
}

func stateOf(path string) (Lightmap, error) {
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

// readSource reads the lightmap as it was before any blending.
func readSource(m *gimifx.Mod, lightmap Lightmap, useEdited bool) (*image.NRGBA, []byte, error) {
	path := filepath.Join(m.Root, lightmap.Path)
	if lightmap.Blended && (!lightmap.Edited || !useEdited) {
		path = backupPath(path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	texture, err := gimifx.DecodeTexture(data, 0)
	if err != nil {
		return nil, nil, infra.ContractError(ErrorTexture + ":" + lightmap.Path)
	}
	return texture, data, nil
}

func loadMask(path string, width, height int) (mask, error) {
	painted, err := gimifx.ReadTexture(path, 0)
	if err != nil {
		return mask{}, infra.ContractError(ErrorMask + ":" + filepath.Base(path))
	}
	m := readMask(painted, width, height)
	if !m.any {
		return mask{}, infra.ContractError(ErrorEmptyMask + ":" + filepath.Base(path))
	}
	return m, nil
}

func newSheet(m *gimifx.Mod, lightmap Lightmap, texture *image.NRGBA, maskPath string) (Sheet, error) {
	alpha := alphaOf(texture)
	width, height := texture.Bounds().Dx(), texture.Bounds().Dy()
	scale := max((max(width, height)+previewSide-1)/previewSide, 1)
	side := image.Rect(0, 0, max(width/scale, 1), max(height/scale, 1))
	sheet := Sheet{Materials: materials(alpha), Alpha: make([]uint8, side.Dx()*side.Dy())}

	diffuse := texture
	if lightmap.diffuse != "" {
		m.At("read", "diffuse", lightmap.diffuse)
		if read, err := gimifx.ReadTexture(lightmap.diffuse, 0); err == nil {
			diffuse = read
			sheet.Skin = skinMaterial(diffuse, alpha, width, height)
		}
	}
	sheet.Diffuse = image.NewNRGBA(side)
	var painted mask
	if maskPath != "" {
		var err error
		if painted, err = loadMask(maskPath, width, height); err != nil {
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

// build returns the blended lightmap with the original it was made from and
// the material under the mask.
func build(m *gimifx.Mod, lightmap Lightmap, input ApplyInput) (output, original []byte, base uint8, err error) {
	texture, original, err := readSource(m, lightmap, input.UseEdited)
	if err != nil {
		return nil, nil, 0, err
	}
	width, height := texture.Bounds().Dx(), texture.Bounds().Dy()
	if input.Double && input.Pattern != PatternSmooth && max(width, height)*2 <= maxSide {
		texture = double(texture)
		width, height = width*2, height*2
	}
	if width%4 != 0 || height%4 != 0 {
		return nil, nil, 0, infra.ContractError(ErrorTexture + ":" + lightmap.Path)
	}
	painted, err := loadMask(input.Mask, width, height)
	if err != nil {
		return nil, nil, 0, err
	}
	alpha := alphaOf(texture)
	base = baseMaterial(alpha, painted)
	for i, value := range mix(alpha, width, painted, input.Material, input.Pattern) {
		texture.Pix[i*4+3] = value
	}

	output, err = gimifx.EncodeMaterialsDDS(texture, gimifx.IsSRGB(original))
	if err != nil {
		return nil, nil, 0, err
	}
	copy(output[markerAt:], marker)
	const levelsAt = 28
	if len(original) > levelsAt+4 && binary.LittleEndian.Uint32(original[levelsAt:]) > 1 {
		if output, err = mipmaps.Add(lightmap.Path, output); err != nil {
			return nil, nil, 0, fmt.Errorf("add mipmaps to %q: %w", lightmap.Path, err)
		}
	}
	return output, original, base, nil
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
	for _, ini := range inis {
		if strings.EqualFold(filepath.Base(ini.Rel), patchName) {
			continue
		}
		before := ini.Doc.Bytes()
		resources := ini.Doc.Resources()
		for _, part := range ini.Doc.Parts() {
			if used, ok := texturePath(ini, resources, part.LightMap); !ok || !strings.EqualFold(used, path) {
				continue
			}
			if current, ok := ini.Doc.Part(part.ID); ok {
				ini.Doc.SetRampBlend(current, materials)
			}
		}
		if !slices.Contains(dirs, ini.Dir) {
			dirs = append(dirs, ini.Dir)
		}
		needed[ini.Dir] = needed[ini.Dir] || ini.Doc.UsesRampBlend()
		if !bytes.Equal(before, ini.Doc.Bytes()) {
			writes = append(writes, gimifx.WriteINI(ini, ini.Doc))
		}
	}
	for _, dir := range dirs {
		patch := filepath.Join(dir, patchName)
		installed, err := os.ReadFile(patch)
		same := err == nil && bytes.Equal(bytes.ReplaceAll(installed, []byte("\r\n"), []byte("\n")), rampPatch)
		switch {
		case needed[dir] && materials != nil && !same:
			writes = append(writes, gimifx.Write{Path: patch, Data: rampPatch})
		case !needed[dir] && same:
			writes = append(writes, gimifx.Write{Path: patch})
		}
	}
	return writes
}
