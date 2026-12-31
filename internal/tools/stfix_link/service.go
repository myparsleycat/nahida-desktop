// Package stfixlink connects the translucent parts of Genshin Impact mods to
// STFix, which draws them without the glow TexFx adds and lets the background
// through.
package stfixlink

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modruntime"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

const (
	// ErrorUnusual reports STFix lines written by hand in a way that cannot be
	// taken out safely.
	ErrorUnusual = "STFIX_LINK_UNUSUAL"

	diagnosticWhere = "STFixLink"
)

type Action string

const (
	ActionLink   Action = "link"
	ActionUnlink Action = "unlink"
	// ActionOpaque also takes out the transparency maps. It cannot be undone,
	// so it keeps a disabled copy of the INI.
	ActionOpaque Action = "opaque"
)

// libraries are the shader mods themselves, which a pack may ship as well.
var libraries = []string{"stfix", "zzstfix", "texfx", "glowfx", "stockingfx", "outlinetint", "normalfx"}

type Inspection struct {
	ModPath string            `json:"modPath"`
	Runtime modruntime.Status `json:"runtime"`
	// Files lists the INI files with a transparency map or an STFix call.
	Files []File `json:"files"`
}

type File struct {
	Path string `json:"path"`
	// Parts names the sections with a transparency map.
	Parts  []string `json:"parts"`
	Linked bool     `json:"linked"`
	// Linkable reports that linking would change the file.
	Linkable bool `json:"linkable"`
	// Glow reports a glow that uses the transparency map and goes with it.
	Glow bool `json:"glow"`
}

type Service struct{ workspace *gimifx.Workspace }

func New(workspace *gimifx.Workspace) *Service { return &Service{workspace: workspace} }

func (s *Service) Inspect(ctx context.Context, modPath string) (Inspection, error) {
	var inspection Inspection
	err := s.workspace.Run(ctx, gimifx.Request{
		Tool: diagnosticWhere, Operation: "inspect-stfix-link", ModPath: modPath, Runtime: gimifx.RuntimeSTFix,
	}, func(m *gimifx.Mod) (err error) {
		inspection, err = inspect(ctx, m)
		return err
	})
	return inspection, err
}

func (s *Service) Apply(ctx context.Context, modPath string, action Action, files []string) (Inspection, error) {
	var inspection Inspection
	err := s.workspace.Run(ctx, gimifx.Request{
		Tool: diagnosticWhere, Operation: string(action) + "-stfix", ModPath: modPath,
		Runtime: gimifx.RuntimeSTFix, Install: action == ActionLink,
	}, func(m *gimifx.Mod) error {
		var writes []gimifx.Write
		for _, rel := range files {
			m.At("edit", "file", rel, "action", action)
			ini, err := m.LoadINI(ctx, rel)
			if err != nil {
				return err
			}
			err = edit(ini.Doc, action)
			if errors.Is(err, errUnusualCondition) || errors.Is(err, errUnbalanced) {
				return infra.ContractError(ErrorUnusual + ":" + rel)
			}
			if err != nil {
				return err
			}
			write := gimifx.WriteINI(ini, ini.Doc)
			if action == ActionOpaque {
				backup, err := backupPath(write.Path)
				if err != nil {
					return err
				}
				writes = append(writes, gimifx.Write{Path: backup, Data: write.Before})
			}
			writes = append(writes, write)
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

func edit(doc *gimifx.Document, action Action) error {
	switch action {
	case ActionLink:
		return link(doc)
	case ActionUnlink:
		return unlink(doc)
	case ActionOpaque:
		return makeOpaque(doc)
	}
	return infra.ContractError(gimifx.ErrorInvalid + ":" + string(action))
}

// backupPath names a copy the loader ignores without replacing an earlier one.
func backupPath(path string) (string, error) {
	dir, name := filepath.Split(path)
	base := "DISABLED_Backup_" + strings.TrimSuffix(name, filepath.Ext(name)) + "_before_stfix_remove"
	suffix := ""
	for {
		candidate := filepath.Join(dir, base+suffix+".ini")
		if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate, nil
		} else if err != nil {
			return "", err
		}
		suffix += "_2"
	}
}

func inspect(ctx context.Context, m *gimifx.Mod) (Inspection, error) {
	inspection := Inspection{ModPath: m.Root, Runtime: m.Runtime, Files: []File{}}
	inis, err := m.LoadINIs(ctx)
	if err != nil {
		return inspection, err
	}
	for _, ini := range inis {
		if name, _ := ini.Doc.Namespace(); slices.Contains(libraries, strings.ToLower(name)) {
			continue
		}
		lines := ini.Doc.Lines
		file := File{Path: ini.Rel, Parts: []string{}, Linked: slices.ContainsFunc(lines, references)}
		for s := range ini.Doc.Sections() {
			if slices.ContainsFunc(lines[s.Header+1:s.End], hasMap) {
				file.Parts = append(file.Parts, s.Name)
			}
		}
		if len(file.Parts) == 0 && !file.Linked {
			continue
		}
		candidate := *ini.Doc
		if err := link(&candidate); err == nil {
			file.Linkable = !slices.Equal(candidate.Lines, lines)
		} else if !errors.Is(err, errUnbalanced) {
			return inspection, err
		}
		file.Glow = slices.ContainsFunc(lines, usesGlow)
		inspection.Files = append(inspection.Files, file)
	}
	return inspection, nil
}

func usesGlow(text string) bool {
	text = strings.ToLower(text)
	return !strings.HasPrefix(strings.TrimSpace(text), ";") &&
		(strings.Contains(text, `\glowfx\`) || strings.Contains(text, `\texfx\glow`) || strings.Contains(text, `\texfx\bloom`))
}
