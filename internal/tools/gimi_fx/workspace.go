package gimifx

import (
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
)

const (
	ErrorNotGIMI = "GIMI_FX_NOT_GIMI"
	// ErrorStale reports input made from files that have changed since.
	ErrorStale   = "GIMI_FX_STALE"
	ErrorInvalid = "GIMI_FX_INVALID"

	operationPrefix = "gimi-fx-"
)

var disabledNameRE = regexp.MustCompile(`(?i)^disabled`)

type WorkspaceOptions struct {
	Log      *infra.Log
	Runtimes *modruntime.Manager
	Games    modruntime.GamePaths
}

// Workspace opens Genshin Impact mods for the tools that edit them, one at a
// time.
type Workspace struct {
	log      *infra.Log
	runtimes *modruntime.Manager
	games    modruntime.GamePaths
	mu       sync.Mutex
}

func NewWorkspace(opts WorkspaceOptions) *Workspace {
	return &Workspace{log: opts.Log, runtimes: opts.Runtimes, games: opts.Games}
}

func (w *Workspace) UseClient(client *db.Client) {
	if client != nil {
		w.games = client.GamePaths
	}
}

// Request names one operation on one mod for its diagnostics.
type Request struct {
	Tool, Operation string
	ModPath         string
	// Runtime is the shader mod the operation depends on, or empty.
	Runtime string
	// Install adds the runtime when the game has none.
	Install bool
}

// Mod is a mod folder whose disk slot the workspace holds. Code working on it
// must not take another.
type Mod struct {
	Root string
	// Runtime is the state of the requested shader mod.
	Runtime modruntime.Status

	log    *infra.Log
	tool   string
	stage  string
	fields map[string]any
}

// At records what the operation is doing, for the diagnostics of a failure.
func (m *Mod) At(stage string, fields ...any) {
	m.stage = stage
	for i := 0; i+1 < len(fields); i += 2 {
		m.fields[fmt.Sprint(fields[i])] = fields[i+1]
	}
}

// Warn logs a failure the operation works around.
func (m *Mod) Warn(err error) {
	if m.log != nil {
		m.log.Warn(fmt.Sprintf("%s: %v", m.stage, err), m.tool)
	}
}

// Run opens the mod and runs action. A copy of the runtime installed by hand
// serves the mod as well, so Install only adds the bundled one without it.
func (w *Workspace) Run(ctx context.Context, req Request, action func(m *Mod) error) error {
	m := &Mod{log: w.log, tool: req.Tool, stage: "resolve", fields: map[string]any{"modPath": req.ModPath}}
	err := w.run(ctx, req, m, action)
	var contract infra.ContractError
	if err == nil || infra.IsCancellationError(err) || errors.As(err, &contract) {
		return err
	}
	return infra.ReportError(w.log, err, req.Tool, infra.Diagnostic{
		Operation: operationPrefix + req.Operation,
		Stage:     m.stage,
		Fields:    m.fields,
	})
}

func (w *Workspace) run(ctx context.Context, req Request, m *Mod, action func(m *Mod) error) error {
	if w.games == nil {
		return errors.New("gimi tools are not bound to a database")
	}
	location, err := modruntime.ResolveMod(ctx, w.games, req.ModPath)
	if err != nil {
		return err
	}
	if !strings.EqualFold(location.Importer, Importer) {
		return infra.ContractError(ErrorNotGIMI + ":" + location.Root)
	}
	m.Root = location.Root

	w.mu.Lock()
	defer w.mu.Unlock()
	if req.Runtime == "" {
		release, err := diskio.AcquireDir(ctx, m.Root)
		if err != nil {
			return err
		}
		defer release()
		return action(m)
	}

	if w.runtimes == nil {
		return errors.New("mod runtimes are unavailable")
	}
	m.At("runtime")
	use := func(install bool) error {
		return w.runtimes.Use(ctx, Importer, location.ModsRoot, req.Runtime, install,
			func(_ string, status modruntime.Status) error {
				m.Runtime = status
				m.At("load", "runtime", status.State)
				return action(m)
			})
	}
	err = use(req.Install)
	if req.Install && isForeign(err) {
		return use(false)
	}
	return err
}

func isForeign(err error) bool {
	var contract infra.ContractError
	return errors.As(err, &contract) && strings.HasPrefix(string(contract), modruntime.ErrorForeign+":")
}

// Files lists the files of the mod with the extension, relative to its folder,
// leaving out DISABLED ones as the loader does.
func (m *Mod) Files(extension string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(m.Root, func(path string, entry fs.DirEntry, err error) error {
		if path == m.Root {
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
		case entry.Type().IsRegular() && strings.EqualFold(filepath.Ext(path), extension):
			rel, err := filepath.Rel(m.Root, path)
			if err != nil {
				return err
			}
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list %s files in %q: %w", extension, m.Root, err)
	}
	return files, nil
}

// INI is one INI file of the mod.
type INI struct {
	// Rel is the path below the mod folder; Dir the absolute folder that file
	// names in the INI are relative to.
	Rel, Dir string
	Doc      *Document
}

func (m *Mod) LoadINI(rel string) (*INI, error) {
	path, err := m.path(rel, ".ini")
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %q: %w", path, err)
	}
	if modini.IsUTF16(data) {
		return nil, infra.ContractError(ErrorInvalid + ":" + rel)
	}
	return &INI{Rel: rel, Dir: filepath.Dir(path), Doc: ParseDocument(data)}, nil
}

// LoadINIs reads every INI file of the mod that the tools can edit.
func (m *Mod) LoadINIs() ([]*INI, error) {
	files, err := m.Files(".ini")
	if err != nil {
		return nil, err
	}
	var inis []*INI
	for _, rel := range files {
		ini, err := m.LoadINI(rel)
		var contract infra.ContractError
		if errors.As(err, &contract) {
			continue
		}
		if err != nil {
			return nil, err
		}
		inis = append(inis, ini)
	}
	return inis, nil
}

func (m *Mod) path(rel, extension string) (string, error) {
	if !filepath.IsLocal(rel) || !strings.EqualFold(filepath.Ext(rel), extension) {
		return "", infra.ContractError(ErrorInvalid + ":" + rel)
	}
	return filepath.Join(m.Root, rel), nil
}

// Write replaces the file at Path, or removes it when Data is nil.
type Write struct {
	Path string
	Data []byte
}

// WriteINI is the write of an edited document.
func WriteINI(ini *INI, doc *Document) Write {
	return Write{Path: filepath.Join(ini.Dir, filepath.Base(ini.Rel)), Data: doc.Bytes()}
}

// Commit makes the writes in order. When one fails, the files already written
// get their earlier content back, so a mod is never left half edited.
func (m *Mod) Commit(writes []Write) error {
	type previous struct {
		path   string
		data   []byte
		exists bool
	}
	var done []previous
	for _, write := range writes {
		m.At("write", "file", write.Path)
		data, err := os.ReadFile(write.Path)
		before := previous{path: write.Path, data: data, exists: err == nil}
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			err = replaceFile(write.Path, write.Data)
		}
		if err == nil {
			done = append(done, before)
			continue
		}

		m.fields["rollback"] = "none"
		for _, file := range slices.Backward(done) {
			m.fields["rollback"] = "restored"
			restore := file.data
			if !file.exists {
				restore = nil
			}
			if rollbackErr := replaceFile(file.path, restore); rollbackErr != nil {
				m.fields["rollback"] = "failed"
				err = errors.Join(err, fmt.Errorf("roll back %q: %w", file.path, rollbackErr))
			}
		}
		return err
	}
	return nil
}

func replaceFile(path string, data []byte) error {
	if data == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return platform.WriteFileAtomicWithOptions(path, data, 0o600, platform.AtomicWriteOptions{})
}
