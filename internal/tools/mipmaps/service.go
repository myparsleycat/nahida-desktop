// Package mipmaps adds the smaller levels that mod textures often lack. Without
// them thin lines and lace flicker from a distance.
package mipmaps

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

const diagnosticWhere = "Mipmaps"

type State string

const (
	StateMissing State = "missing"
	// StateAdded has levels this tool added and can remove.
	StateAdded   State = "added"
	StatePresent State = "present"
	StateOther   State = "other"
)

type Texture struct {
	Path   string `json:"path"`
	State  State  `json:"state"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type Inspection struct {
	ModPath string `json:"modPath"`
	// Textures lists the diffuse, light and normal maps the tool can read.
	Textures []Texture `json:"textures"`
}

type Service struct{ workspace *gimifx.Workspace }

func New(workspace *gimifx.Workspace) *Service { return &Service{workspace: workspace} }

func (s *Service) Inspect(ctx context.Context, modPath string) (Inspection, error) {
	var inspection Inspection
	err := s.run(ctx, "inspect-mipmaps", modPath, func(m *gimifx.Mod) (err error) {
		inspection, err = inspect(ctx, m)
		return err
	})
	return inspection, err
}

// Apply adds the missing levels of the listed textures, or removes the added
// ones when undo is set. A canceled run keeps the textures already done.
func (s *Service) Apply(ctx context.Context, modPath string, files []string, undo bool,
	progress func(done, total int),
) (Inspection, error) {
	var inspection Inspection
	err := s.run(ctx, "apply-mipmaps", modPath, func(m *gimifx.Mod) error {
		for i, rel := range files {
			if err := ctx.Err(); err != nil {
				return err
			}
			m.At("convert", "file", rel, "undo", undo)
			if err := convert(ctx, m, rel, undo); err != nil {
				return err
			}
			progress(i+1, len(files))
		}
		var err error
		inspection, err = inspect(ctx, m)
		return err
	})
	return inspection, err
}

func convert(ctx context.Context, m *gimifx.Mod, rel string, undo bool) error {
	if !filepath.IsLocal(rel) {
		return infra.ContractError(gimifx.ErrorInvalid + ":" + rel)
	}
	path := filepath.Join(m.Root, rel)
	write, err := m.Snapshot(ctx, path)
	if err != nil {
		return err
	}
	var output []byte
	if undo {
		output, err = remove(write.Before)
	} else {
		output, err = Add(ctx, rel, write.Before)
	}
	if errors.Is(err, errUnsupported) {
		return infra.ContractError(gimifx.ErrorStale + ":" + rel)
	}
	if err != nil {
		return err
	}
	write.Data = output
	return m.Commit(ctx, []gimifx.Write{write})
}

func (s *Service) run(ctx context.Context, operation, modPath string, action func(*gimifx.Mod) error) error {
	return s.workspace.Run(ctx, gimifx.Request{Tool: diagnosticWhere, Operation: operation, ModPath: modPath}, action)
}

func inspect(ctx context.Context, m *gimifx.Mod) (Inspection, error) {
	inspection := Inspection{ModPath: m.Root, Textures: []Texture{}}
	files, err := m.Files(ctx, ".dds")
	if err != nil {
		return inspection, err
	}
	for _, rel := range files {
		if kindOf(rel) == kindOther {
			continue
		}
		head, err := readHead(ctx, filepath.Join(m.Root, rel))
		if err != nil {
			return inspection, err
		}
		state := stateOf(rel, head)
		if state == StateOther {
			continue
		}
		h, _ := readHeader(head)
		inspection.Textures = append(inspection.Textures, Texture{
			Path: rel, State: state, Width: h.width, Height: h.height,
		})
	}
	return inspection, nil
}

func readHead(ctx context.Context, path string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return nil, err
	}
	defer release()
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	head := make([]byte, headerSize)
	count, err := io.ReadFull(file, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return head[:count], nil
}
