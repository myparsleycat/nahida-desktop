// Package outlinetint colors the outline of chosen parts of a Genshin Impact
// mod after the clothes they surround. The OutlineTint runtime patches the
// game's outline shaders; a part turns it on with two values in its INI
// section, which this package adds and removes.
package outlinetint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/modruntime"
	"nahida.live/desktop/internal/platform"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

const (
	MinMix, MaxMix   = 0.05, 1.0
	MinDark, MaxDark = 0.02, 0.6

	ErrorNotGIMI     = "OUTLINE_TINT_NOT_GIMI"
	ErrorStale       = "OUTLINE_TINT_STALE"
	ErrorInvalid     = "OUTLINE_TINT_INVALID"
	diagnosticWhere  = "OutlineTint"
	operationPrefix  = "outline-tint-"
	stageResolve     = "resolve"
	stageRuntime     = "runtime"
	stageLoad        = "load"
	stageEdit        = "edit"
	stageWrite       = "write"
	stageReadTexture = "read-texture"
)

var disabledNameRE = regexp.MustCompile(`(?i)^disabled`)

type Options struct {
	Log      *infra.Log
	Runtimes *modruntime.Manager
}

type Service struct {
	log      *infra.Log
	runtimes *modruntime.Manager
	games    modruntime.GamePaths
	mu       sync.Mutex
}

func NewWithOptions(opts Options) *Service {
	return &Service{log: opts.Log, runtimes: opts.Runtimes}
}

func (s *Service) UseClient(client *db.Client) {
	if client != nil {
		s.games = client.GamePaths
	}
}

type scope struct {
	stage          string
	root, modsRoot string
	fields         map[string]any
}

func (s *Service) Inspect(ctx context.Context, modPath string) (Inspection, error) {
	sc := &scope{fields: map[string]any{"modPath": modPath}}
	inspection, err := s.withRuntime(ctx, sc, modPath, false, nil)
	return inspection, s.report(sc, "inspect", err)
}

// Apply changes the listed parts and leaves every other part as it is.
func (s *Service) Apply(ctx context.Context, input ApplyInput) (Inspection, error) {
	sc := &scope{fields: map[string]any{"modPath": input.ModPath}}
	install := slices.ContainsFunc(input.Changes, func(c Change) bool { return c.Enabled })
	inspection, err := s.withRuntime(ctx, sc, input.ModPath, install, func() error {
		return apply(sc, input.Changes)
	})
	return inspection, s.report(sc, "apply", err)
}

// Colors returns the colors a part shows most, the most used first. It is
// empty for a part without a diffuse texture in the mod.
func (s *Service) Colors(ctx context.Context, modPath, file, partID string) ([][3]uint8, error) {
	sc := &scope{fields: map[string]any{"modPath": modPath, "file": file}}
	colors, err := func() ([][3]uint8, error) {
		if err := s.resolve(ctx, sc, modPath); err != nil {
			return nil, err
		}
		release, err := diskio.AcquireDir(ctx, sc.root)
		if err != nil {
			return nil, err
		}
		defer release()
		sc.stage = stageLoad
		loaded, err := load(sc.root, file)
		if err != nil {
			return nil, err
		}
		part, ok := findPart(loaded.doc, partID)
		if !ok {
			return nil, infra.ContractError(ErrorStale + ":" + file)
		}
		sc.stage, sc.fields["part"] = stageReadTexture, part.Name
		return partColors(filepath.Dir(loaded.path), loaded.doc, part)
	}()
	return colors, s.report(sc, "colors", err)
}

func (s *Service) report(sc *scope, operation string, err error) error {
	var contract infra.ContractError
	if err == nil || infra.IsCancellationError(err) || errors.As(err, &contract) {
		return err
	}
	return infra.ReportError(s.log, err, diagnosticWhere, infra.Diagnostic{
		Operation: operationPrefix + operation,
		Stage:     sc.stage,
		Fields:    sc.fields,
	})
}

func (s *Service) resolve(ctx context.Context, sc *scope, modPath string) error {
	sc.stage = stageResolve
	if s.games == nil {
		return errors.New("outline tint is not bound to a database")
	}
	location, err := modruntime.ResolveMod(ctx, s.games, modPath)
	if err != nil {
		return err
	}
	if !strings.EqualFold(location.Importer, gimifx.Importer) {
		return infra.ContractError(ErrorNotGIMI + ":" + location.Root)
	}
	sc.root, sc.modsRoot = location.Root, location.ModsRoot
	return nil
}

// withRuntime runs action, if any, and inspects the mod inside the runtime
// manager, which holds the disk slot of the Mods folder. A copy of the runtime
// the user installed by hand serves the mod just as well, so install only adds
// the bundled one when there is none.
func (s *Service) withRuntime(
	ctx context.Context, sc *scope, modPath string, install bool, action func() error,
) (Inspection, error) {
	var inspection Inspection
	if err := s.resolve(ctx, sc, modPath); err != nil {
		return inspection, err
	}
	if s.runtimes == nil {
		return inspection, errors.New("mod runtimes are unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	sc.stage = stageRuntime
	use := func(install bool) error {
		return s.runtimes.Use(ctx, gimifx.Importer, sc.modsRoot, gimifx.RuntimeOutlineTint, install,
			func(_ string, status modruntime.Status) error {
				sc.fields["runtime"] = status.State
				if action != nil {
					if err := action(); err != nil {
						return err
					}
				}
				sc.stage = stageLoad
				var err error
				inspection, err = inspect(sc.root)
				inspection.Runtime = status
				return err
			})
	}
	err := use(install)
	if install && isForeign(err) {
		err = use(false)
	}
	return inspection, err
}

func isForeign(err error) bool {
	var contract infra.ContractError
	return errors.As(err, &contract) && strings.HasPrefix(string(contract), modruntime.ErrorForeign+":")
}

type loadedFile struct {
	rel, path string
	data      []byte
	doc       *gimifx.Document
}

func load(root, rel string) (*loadedFile, error) {
	if !filepath.IsLocal(rel) || !strings.EqualFold(filepath.Ext(rel), ".ini") {
		return nil, infra.ContractError(ErrorInvalid + ":" + rel)
	}
	path := filepath.Join(root, rel)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %q: %w", path, err)
	}
	return &loadedFile{rel: rel, path: path, data: data, doc: gimifx.ParseDocument(data)}, nil
}

func apply(sc *scope, changes []Change) error {
	sc.stage = stageLoad
	byFile := map[string]map[string]*tint{}
	var order []string
	for _, change := range changes {
		if byFile[change.Path] == nil {
			byFile[change.Path] = map[string]*tint{}
			order = append(order, change.Path)
		}
		var value *tint
		if change.Enabled {
			if !(change.Mix >= MinMix && change.Mix <= MaxMix && change.Dark >= MinDark && change.Dark <= MaxDark) {
				return infra.ContractError(fmt.Sprintf("%s:%g %g", ErrorInvalid, change.Mix, change.Dark))
			}
			value = &tint{mix: change.Mix, dark: change.Dark}
		}
		byFile[change.Path][change.PartID] = value
	}

	type plan struct {
		file   *loadedFile
		output []byte
	}
	var plans []plan
	for _, rel := range order {
		sc.stage, sc.fields["file"] = stageEdit, rel
		file, err := load(sc.root, rel)
		if err != nil {
			return err
		}
		for id := range byFile[rel] {
			if part, ok := findPart(file.doc, id); !ok || isCustom(file.doc, part) {
				return infra.ContractError(ErrorStale + ":" + rel)
			}
		}
		edited, err := edit(file.doc, byFile[rel])
		if err != nil {
			return err
		}
		if output := edited.Bytes(); !bytes.Equal(output, file.data) {
			plans = append(plans, plan{file: file, output: output})
		}
	}

	// A failed write puts back the files already changed, so the mod is never
	// left half applied.
	sc.stage = stageWrite
	for i, p := range plans {
		sc.fields["file"] = p.file.rel
		err := writeAtomic(p.file.path, p.output)
		if err == nil {
			continue
		}
		sc.fields["rollback"] = "none"
		for _, written := range slices.Backward(plans[:i]) {
			sc.fields["rollback"] = "restored"
			if rollbackErr := writeAtomic(written.file.path, written.file.data); rollbackErr != nil {
				err = errors.Join(err, fmt.Errorf("roll back %q: %w", written.file.rel, rollbackErr))
			}
		}
		return err
	}
	return nil
}

func writeAtomic(path string, data []byte) error {
	return platform.WriteFileAtomicWithOptions(path, data, 0o600, platform.AtomicWriteOptions{})
}

func inspect(root string) (Inspection, error) {
	inspection := Inspection{ModPath: root, Files: []File{}}
	files, err := iniFiles(root)
	if err != nil {
		return inspection, err
	}
	for _, rel := range files {
		loaded, err := load(root, rel)
		if err != nil {
			return inspection, err
		}
		if modini.IsUTF16(loaded.data) {
			continue
		}
		file := File{Path: rel, Parts: []Part{}}
		for _, part := range loaded.doc.Parts() {
			value, enabled := readTint(loaded.doc, part)
			if !enabled {
				value.mix = defaultMix
			}
			file.Parts = append(file.Parts, Part{
				ID: part.ID, Name: part.Name, Section: part.Section, Condition: part.Condition, Line: part.Line,
				Enabled: enabled, Mix: value.mix, Dark: value.dark, Custom: isCustom(loaded.doc, part),
			})
		}
		if len(file.Parts) > 0 {
			inspection.Files = append(inspection.Files, file)
		}
	}
	return inspection, nil
}

// iniFiles lists the INI files the loader reads, so DISABLED ones are left out.
func iniFiles(root string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if path == root {
			return err
		}
		if err != nil {
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case disabledNameRE.MatchString(entry.Name()):
			if entry.IsDir() {
				return filepath.SkipDir
			}
		case entry.Type().IsRegular() && strings.EqualFold(filepath.Ext(path), ".ini"):
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list ini files in %q: %w", root, err)
	}
	return files, nil
}
