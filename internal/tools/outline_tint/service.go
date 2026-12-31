// Package outlinetint colors the outline of chosen parts of a Genshin Impact
// mod after the clothes they surround. The OutlineTint runtime patches the
// game's outline shaders; a part turns it on with two values in its INI
// section, which this package adds and removes.
package outlinetint

import (
	"context"
	"fmt"
	"slices"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

const (
	MinMix, MaxMix   = 0.05, 1.0
	MinDark, MaxDark = 0.02, 0.6

	diagnosticWhere = "OutlineTint"
)

type Service struct{ workspace *gimifx.Workspace }

func New(workspace *gimifx.Workspace) *Service { return &Service{workspace: workspace} }

func (s *Service) Inspect(ctx context.Context, modPath string) (Inspection, error) {
	var inspection Inspection
	err := s.workspace.Run(ctx, gimifx.Request{
		Tool: diagnosticWhere, Operation: "inspect-outline-tint", ModPath: modPath, Runtime: gimifx.RuntimeOutlineTint,
	}, func(m *gimifx.Mod) (err error) {
		inspection, err = inspect(ctx, m)
		return err
	})
	return inspection, err
}

// Apply changes the listed parts and leaves every other part as it is.
func (s *Service) Apply(ctx context.Context, input ApplyInput) (Inspection, error) {
	var inspection Inspection
	err := s.workspace.Run(ctx, gimifx.Request{
		Tool: diagnosticWhere, Operation: "apply-outline-tint", ModPath: input.ModPath,
		Runtime: gimifx.RuntimeOutlineTint,
		Install: slices.ContainsFunc(input.Changes, func(c Change) bool { return c.Enabled }),
	}, func(m *gimifx.Mod) error {
		err := apply(ctx, m, input.Changes)
		if err == nil {
			inspection, err = inspect(ctx, m)
		}
		return err
	})
	return inspection, err
}

// Colors returns the colors a part shows most, the most used first. It is
// empty for a part without a diffuse texture in the mod.
func (s *Service) Colors(ctx context.Context, modPath, file, partID string) ([][3]uint8, error) {
	var colors [][3]uint8
	err := s.workspace.Run(ctx, gimifx.Request{
		Tool: diagnosticWhere, Operation: "read-outline-colors", ModPath: modPath,
	}, func(m *gimifx.Mod) error {
		m.At("read-texture", "file", file)
		ini, err := m.LoadINI(ctx, file)
		if err != nil {
			return err
		}
		part, ok := ini.Doc.Part(partID)
		if !ok {
			return infra.ContractError(gimifx.ErrorStale + ":" + file)
		}
		colors, err = partColors(ctx, ini.Dir, ini.Doc, part)
		return err
	})
	return colors, err
}

func apply(ctx context.Context, m *gimifx.Mod, changes []Change) error {
	byFile := map[string]map[string]*tint{}
	var order []string
	for _, change := range changes {
		key := platform.PathFoldKey(change.Path)
		if byFile[key] == nil {
			byFile[key] = map[string]*tint{}
			order = append(order, change.Path)
		}
		var value *tint
		if change.Enabled {
			if !(change.Mix >= MinMix && change.Mix <= MaxMix && change.Dark >= MinDark && change.Dark <= MaxDark) {
				return infra.ContractError(fmt.Sprintf("%s:%g %g", gimifx.ErrorInvalid, change.Mix, change.Dark))
			}
			value = &tint{mix: change.Mix, dark: change.Dark}
		}
		byFile[key][change.PartID] = value
	}

	var writes []gimifx.Write
	for _, rel := range order {
		m.At("edit", "file", rel)
		ini, err := m.LoadINI(ctx, rel)
		if err != nil {
			return err
		}
		selected := byFile[platform.PathFoldKey(rel)]
		for id := range selected {
			if part, ok := ini.Doc.Part(id); !ok || isCustom(ini.Doc, part) {
				return infra.ContractError(gimifx.ErrorStale + ":" + rel)
			}
		}
		edited, err := edit(ini.Doc, selected)
		if err != nil {
			return err
		}
		writes = append(writes, gimifx.WriteINI(ini, edited))
	}
	return m.Commit(ctx, writes)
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
			value, enabled := readTint(ini.Doc, part)
			if !enabled {
				value.mix = defaultMix
			}
			file.Parts = append(file.Parts, Part{
				PartInfo: part.Info(), Enabled: enabled, Mix: value.mix, Dark: value.dark,
				Custom: isCustom(ini.Doc, part),
			})
		}
		if len(file.Parts) > 0 {
			inspection.Files = append(inspection.Files, file)
		}
	}
	return inspection, nil
}
