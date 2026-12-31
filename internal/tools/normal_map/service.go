// Package normalmap gives old Genshin Impact characters a normal map. Their
// shaders do not read one, which the NormalFX runtime changes for the draws
// that bind a texture to its slot.
package normalmap

import (
	"context"
	"errors"
	"image"
	"io/fs"
	"os"
	"strings"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modruntime"
	"nahida.live/desktop/internal/platform"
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
		inspection, err = inspect(ctx, m)
		return err
	})
	return inspection, err
}

func (s *Service) Preview(ctx context.Context, modPath, file, partID string, settings Settings) (*image.NRGBA, error) {
	var normal *image.NRGBA
	err := s.workspace.Run(ctx, gimifx.Request{
		Tool: diagnosticWhere, Operation: "preview-normal-map", ModPath: modPath,
	}, func(m *gimifx.Mod) error {
		m.At("generate", "file", file)
		ini, err := m.LoadINI(ctx, file)
		if err != nil {
			return err
		}
		part, ok := ini.Doc.Part(partID)
		if !ok {
			return infra.ContractError(gimifx.ErrorStale + ":" + file)
		}
		normal, err = fromPart(ctx, ini, part, settings, previewSide)
		return err
	})
	return normal, err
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
		if err := m.Commit(ctx, writes); err != nil {
			return err
		}
		inspection, err = inspect(ctx, m)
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
		key := platform.PathFoldKey(change.Path)
		ini := inis[key]
		if ini == nil {
			var err error
			if ini, err = m.LoadINI(ctx, change.Path); err != nil {
				return nil, err
			}
			inis[key] = ini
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
		path, err := gimifx.ResourcePath(ini.Dir, info.Map)
		if err != nil {
			return nil, err
		}
		outputKey := platform.PathFoldKey(path)
		if (!info.Exists || input.Regenerate) && !made[outputKey] {
			write, err := m.Snapshot(ctx, path)
			if err != nil {
				return nil, err
			}
			if !info.Exists && write.Before != nil {
				return nil, infra.ContractError(gimifx.ErrorStale + ":" + path)
			}
			m.At("generate", "part", part.Name)
			normal, err := fromPart(ctx, ini, part, input.Settings, 0)
			if err != nil {
				return nil, err
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			data, err := gimifx.EncodeDDS(gimifx.FormatBC5, levels(normal))
			if err != nil {
				return nil, err
			}
			write.Data = data
			writes = append(writes, write)
			made[outputKey] = true
		}
		connect(ini.Doc, change.PartID, info.Map)
	}
	for _, ini := range order {
		writes = append(writes, gimifx.WriteINI(ini, ini.Doc))
	}
	return writes, nil
}

func inspect(ctx context.Context, m *gimifx.Mod) (Inspection, error) {
	inspection := Inspection{ModPath: m.Root, Runtime: m.Runtime, Files: []File{}}
	inis, err := m.LoadINIs(ctx)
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
		path, err := gimifx.ResourcePath(ini.Dir, out.Map)
		if err == nil {
			_, err = os.Stat(path)
		}
		out.Exists = err == nil
	}
	return out
}

// fromPart generates the part's normal map, no larger than side when it is set.
func fromPart(
	ctx context.Context,
	ini *gimifx.INI,
	part gimifx.Part,
	settings Settings,
	side int,
) (*image.NRGBA, error) {
	resources := ini.Doc.Resources()
	path, err := gimifx.ResourcePath(ini.Dir, resources[strings.ToLower(part.Diffuse)].Values["filename"])
	if err != nil {
		return nil, infra.ContractError(ErrorNoDiffuse + ":" + part.Name)
	}
	diffuse, err := gimifx.ReadTexture(ctx, path, 0)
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
	if path, err := gimifx.ResourcePath(
		ini.Dir,
		resources[strings.ToLower(part.LightMap)].Values["filename"],
	); err == nil {
		if lightmap, err = gimifx.ReadTexture(ctx, path, 0); err == nil {
			lightmap = gimifx.Resize(lightmap, width, height)
		}
	}
	used := usedTexels(ctx, ini.Dir, ini.Doc, part, width, height)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return generate(diffuse, lightmap, used, settings), nil
}
