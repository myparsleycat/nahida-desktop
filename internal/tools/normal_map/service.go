// Package normalmap gives old Genshin Impact characters a normal map. Their
// shaders do not read one, which the NormalFX runtime changes for the draws
// that bind a texture to its slot.
package normalmap

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io/fs"
	"os"
	"strings"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modruntime"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

const (
	MaxStrength = 2

	// ErrorNoDiffuse reports a part whose diffuse texture cannot be read.
	ErrorNoDiffuse = "NORMAL_MAP_NO_DIFFUSE"

	diagnosticWhere = "NormalMap"
	previewSide     = 1024
)

type State string

const (
	StateAvailable State = "available"
	StateApplied   State = "applied"
	// StateNative has a normal map the game's own shader reads.
	StateNative State = "native"
	// StateNoDiffuse has nothing to make a normal map from.
	StateNoDiffuse State = "noDiffuse"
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
	State State `json:"state"`
	// Map is the file applying uses, relative to the INI, and Exists whether
	// the mod already has it.
	Map    string `json:"map"`
	Exists bool   `json:"exists"`
}

type Change struct {
	Path    string `json:"path"`
	PartID  string `json:"partId"`
	Enabled bool   `json:"enabled"`
}

type ApplyInput struct {
	ModPath  string   `json:"modPath"`
	Changes  []Change `json:"changes"`
	Settings Settings `json:"settings"`
	// Regenerate replaces normal maps the mod already has.
	Regenerate bool `json:"regenerate"`
}

type Service struct{ workspace *gimifx.Workspace }

func New(workspace *gimifx.Workspace) *Service { return &Service{workspace: workspace} }

func (s *Service) Inspect(ctx context.Context, modPath string) (Inspection, error) {
	var inspection Inspection
	err := s.workspace.Run(ctx, gimifx.Request{
		Tool: diagnosticWhere, Operation: "inspect-normal-map", ModPath: modPath, Runtime: gimifx.RuntimeNormalFX,
	}, func(m *gimifx.Mod) (err error) {
		inspection, err = inspect(m)
		return err
	})
	return inspection, err
}

// Preview returns the normal map the settings give the part as a PNG.
func (s *Service) Preview(ctx context.Context, modPath, file, partID string, settings Settings) ([]byte, error) {
	var out bytes.Buffer
	err := s.workspace.Run(ctx, gimifx.Request{
		Tool: diagnosticWhere, Operation: "preview-normal-map", ModPath: modPath,
	}, func(m *gimifx.Mod) error {
		m.At("generate", "file", file)
		ini, err := m.LoadINI(file)
		if err != nil {
			return err
		}
		part, ok := ini.Doc.Part(partID)
		if !ok {
			return infra.ContractError(gimifx.ErrorStale + ":" + file)
		}
		normal, err := fromPart(ini, part, settings, previewSide)
		if err != nil {
			return err
		}
		return png.Encode(&out, normal)
	})
	return out.Bytes(), err
}

func (s *Service) Apply(ctx context.Context, input ApplyInput) (Inspection, error) {
	if !validStrength(input.Settings.Cloth) || !validStrength(input.Settings.Metal) {
		return Inspection{}, infra.ContractError(gimifx.ErrorInvalid + ":settings")
	}
	install := false
	for _, change := range input.Changes {
		install = install || change.Enabled
	}
	var inspection Inspection
	err := s.workspace.Run(ctx, gimifx.Request{
		Tool: diagnosticWhere, Operation: "apply-normal-map", ModPath: input.ModPath,
		Runtime: gimifx.RuntimeNormalFX, Install: install,
	}, func(m *gimifx.Mod) error {
		writes, err := edit(ctx, m, input)
		if err != nil {
			return err
		}
		if err := m.Commit(writes); err != nil {
			return err
		}
		inspection, err = inspect(m)
		return err
	})
	return inspection, err
}

func validStrength(value float64) bool { return value >= 0 && value <= MaxStrength }

// edit builds the normal maps and edited INI files. The textures come first,
// so an INI never names one that could not be written.
func edit(ctx context.Context, m *gimifx.Mod, input ApplyInput) ([]gimifx.Write, error) {
	inis := map[string]*gimifx.INI{}
	var order []*gimifx.INI
	var writes []gimifx.Write
	made := map[string]bool{}
	for _, change := range input.Changes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		m.At("edit", "file", change.Path)
		ini := inis[change.Path]
		if ini == nil {
			var err error
			if ini, err = m.LoadINI(change.Path); err != nil {
				return nil, err
			}
			inis[change.Path] = ini
			order = append(order, ini)
		}
		part, ok := ini.Doc.Part(change.PartID)
		if !ok {
			return nil, infra.ContractError(gimifx.ErrorStale + ":" + change.Path)
		}
		if !change.Enabled {
			disconnect(ini.Doc, change.PartID)
			continue
		}

		info := partOf(ini, part)
		if info.State == StateNative || info.State == StateNoDiffuse {
			return nil, infra.ContractError(gimifx.ErrorStale + ":" + change.Path)
		}
		path, err := gimifx.ResourcePath(ini.Dir, gimifx.Resource{
			Name: part.Name, Values: map[string]string{"filename": info.Map},
		})
		if err != nil {
			return nil, err
		}
		if (!info.Exists || input.Regenerate) && !made[strings.ToLower(path)] {
			m.At("generate", "part", part.Name)
			normal, err := fromPart(ini, part, input.Settings, 0)
			if err != nil {
				return nil, err
			}
			data, err := gimifx.EncodeDDS(gimifx.FormatBC5, levels(normal))
			if err != nil {
				return nil, err
			}
			writes = append(writes, gimifx.Write{Path: path, Data: data})
			made[strings.ToLower(path)] = true
		}
		connect(ini.Doc, change.PartID, info.Map)
	}
	for _, ini := range order {
		writes = append(writes, gimifx.WriteINI(ini, ini.Doc))
	}
	return writes, nil
}

func inspect(m *gimifx.Mod) (Inspection, error) {
	inspection := Inspection{ModPath: m.Root, Runtime: m.Runtime, Files: []File{}}
	inis, err := m.LoadINIs()
	if err != nil {
		return inspection, err
	}
	for _, ini := range inis {
		file := File{Path: ini.Rel, Parts: []Part{}}
		for _, part := range ini.Doc.Parts() {
			file.Parts = append(file.Parts, partOf(ini, part))
		}
		if len(file.Parts) > 0 {
			inspection.Files = append(inspection.Files, file)
		}
	}
	return inspection, nil
}

func partOf(ini *gimifx.INI, part gimifx.Part) Part {
	resources := ini.Doc.Resources()
	out := Part{PartInfo: part.Info(), State: StateAvailable}
	if bound := boundMap(ini.Doc, part); bound != "" {
		out.State, out.Map, out.Exists = StateApplied, resources[strings.ToLower(bound)].Values["filename"], true
		if out.Map != "" {
			return out
		}
	}
	diffuse := resources[strings.ToLower(part.Diffuse)].Values["filename"]
	switch {
	case part.NormalMap:
		out.State = StateNative
	case diffuse == "":
		out.State = StateNoDiffuse
	default:
		out.Map = mapFile(diffuse)
		path, err := gimifx.ResourcePath(ini.Dir, gimifx.Resource{Values: map[string]string{"filename": out.Map}})
		if err == nil {
			_, err = os.Stat(path)
		}
		out.Exists = err == nil
	}
	return out
}

// fromPart generates the part's normal map, no larger than side when it is set.
func fromPart(ini *gimifx.INI, part gimifx.Part, settings Settings, side int) (*image.NRGBA, error) {
	resources := ini.Doc.Resources()
	path, err := gimifx.ResourcePath(ini.Dir, resources[strings.ToLower(part.Diffuse)])
	if err != nil {
		return nil, infra.ContractError(ErrorNoDiffuse + ":" + part.Name)
	}
	diffuse, err := gimifx.ReadTexture(path, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, infra.ContractError(ErrorNoDiffuse + ":" + part.Name)
	}
	if err != nil {
		return nil, err
	}
	width, height := diffuse.Bounds().Dx(), diffuse.Bounds().Dy()
	if longest := max(width, height); side > 0 && longest > side {
		width, height = max(width*side/longest, 4), max(height*side/longest, 4)
		diffuse = gimifx.Resize(diffuse, width, height)
	}

	// Without a lightmap there is no metal, which only costs detail.
	var lightmap *image.NRGBA
	if path, err := gimifx.ResourcePath(ini.Dir, resources[strings.ToLower(part.LightMap)]); err == nil {
		if lightmap, err = gimifx.ReadTexture(path, 0); err == nil {
			lightmap = gimifx.Resize(lightmap, width, height)
		}
	}
	return generate(diffuse, lightmap, usedTexels(ini.Dir, ini.Doc, part, width, height), settings), nil
}
