// Package facehash keeps face mods working on every screen. The game creates
// the vertex buffer of eyes, brows and mouths in two ways, so each has two
// hashes, and a mod that lists only one of them drops off on some screens.
package facehash

import (
	"context"

	"nahida.live/desktop/internal/infra"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

const diagnosticWhere = "FaceHash"

type Inspection struct {
	ModPath string `json:"modPath"`
	// Faces counts the INI files with a face section.
	Faces int    `json:"faces"`
	Files []File `json:"files"`
}

type File struct {
	Path    string    `json:"path"`
	Missing []Missing `json:"missing"`
}

type Service struct{ workspace *gimifx.Workspace }

func New(workspace *gimifx.Workspace) *Service { return &Service{workspace: workspace} }

func (s *Service) Inspect(ctx context.Context, modPath string) (Inspection, error) {
	var inspection Inspection
	err := s.workspace.Run(ctx, gimifx.Request{
		Tool: diagnosticWhere, Operation: "inspect-face-hash", ModPath: modPath,
	}, func(m *gimifx.Mod) (err error) {
		inspection, err = inspect(ctx, m)
		return err
	})
	return inspection, err
}

// Apply adds the missing pairs of the listed files.
func (s *Service) Apply(ctx context.Context, modPath string, files []string) (Inspection, error) {
	var inspection Inspection
	err := s.workspace.Run(ctx, gimifx.Request{
		Tool: diagnosticWhere, Operation: "apply-face-hash", ModPath: modPath,
	}, func(m *gimifx.Mod) error {
		var writes []gimifx.Write
		for _, rel := range files {
			m.At("edit", "file", rel)
			ini, err := m.LoadINI(ctx, rel)
			if err != nil {
				return err
			}
			missing, _ := addPairs(ini.Doc.Document)
			if len(missing) == 0 {
				return infra.ContractError(gimifx.ErrorStale + ":" + rel)
			}
			writes = append(writes, gimifx.WriteINI(ini, ini.Doc))
		}
		if err := m.Commit(ctx, writes); err != nil {
			return err
		}
		var err error
		inspection, err = inspect(ctx, m)
		return err
	})
	return inspection, err
}

func inspect(ctx context.Context, m *gimifx.Mod) (Inspection, error) {
	inspection := Inspection{ModPath: m.Root, Files: []File{}}
	inis, err := m.LoadINIs(ctx)
	if err != nil {
		return inspection, err
	}
	for _, ini := range inis {
		missing, faces := addPairs(ini.Doc.Document)
		if faces > 0 {
			inspection.Faces++
		}
		if len(missing) > 0 {
			inspection.Files = append(inspection.Files, File{Path: ini.Rel, Missing: missing})
		}
	}
	return inspection, nil
}
