package gimifx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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

type WorkspaceOptions struct {
	Log      *infra.Log
	Runtimes *modruntime.Manager
	Games    modruntime.GamePaths
}

type Workspace struct {
	log      *infra.Log
	runtimes *modruntime.Manager
	games    modruntime.GamePaths
	commitMu sync.Mutex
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

type Mod struct {
	Root string
	// Runtime is the state of the requested shader mod.
	Runtime modruntime.Status

	workspace    *Workspace
	physicalRoot string
	modsRoot     string
	install      string
	tool         string
	stage        string
	fields       map[string]any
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
	if m.workspace.log != nil && !infra.IsCancellationError(err) {
		m.workspace.log.Warn(fmt.Sprintf("%s: %v", m.stage, err), m.tool)
	}
}

// Run opens the mod and runs action. A copy of the runtime installed by hand
// serves the mod as well, so Install only adds the bundled one without it.
func (w *Workspace) Run(ctx context.Context, req Request, action func(m *Mod) error) error {
	m := &Mod{workspace: w, tool: req.Tool, stage: "resolve", fields: map[string]any{"modPath": req.ModPath}}
	err := w.run(ctx, req, m, action)
	if err == nil || infra.IsCancellationError(err) {
		return err
	}
	if _, ok := err.(infra.ContractError); ok { //nolint:errorlint // A wrapped contract can include a failed rollback.
		return err
	}
	return infra.ReportError(w.log, err, req.Tool, infra.Diagnostic{
		Operation: operationPrefix + req.Operation,
		Stage:     m.stage,
		Fields:    m.fields,
	})
}

func (w *Workspace) run(ctx context.Context, req Request, m *Mod, action func(m *Mod) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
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
	m.Root, m.modsRoot = location.Root, location.ModsRoot
	m.physicalRoot, err = platform.FinalPath(m.Root)
	if err != nil {
		return err
	}
	if req.Install {
		m.install = req.Runtime
	} else if req.Runtime != "" {
		if err := m.useRuntime(ctx, req.Runtime, false); err != nil {
			return err
		}
	}
	return action(m)
}

func (m *Mod) useRuntime(ctx context.Context, name string, install bool) error {
	if m.workspace.runtimes == nil {
		return errors.New("mod runtimes are unavailable")
	}
	m.At("runtime", "name", name)
	use := func(install bool) error {
		return m.workspace.runtimes.Use(ctx, Importer, m.modsRoot, name, install,
			func(_ string, status modruntime.Status) error {
				m.Runtime = status
				m.At("load", "runtime", status.State)
				return nil
			})
	}
	err := use(install)
	if install && isForeign(err) {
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
func (m *Mod) Files(ctx context.Context, extension string) ([]string, error) {
	release, err := diskio.AcquireDir(ctx, m.Root)
	if err != nil {
		return nil, err
	}
	defer release()

	var files []string
	err = filepath.WalkDir(m.Root, func(path string, entry fs.DirEntry, err error) error {
		if canceled := ctx.Err(); canceled != nil {
			return canceled
		}
		if err != nil {
			if platform.SamePathFold(path, m.Root) {
				return err
			}
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case strings.HasPrefix(strings.ToLower(entry.Name()), "disabled"):
			if entry.IsDir() && !platform.SamePathFold(path, m.Root) {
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
	original []byte
}

func (m *Mod) LoadINI(ctx context.Context, rel string) (*INI, error) {
	if !filepath.IsLocal(rel) || !strings.EqualFold(filepath.Ext(rel), ".ini") {
		return nil, infra.ContractError(ErrorInvalid + ":" + rel)
	}
	path := filepath.Join(m.Root, rel)
	if err := validateFile(m.Root, m.physicalRoot, path); err != nil {
		return nil, err
	}

	data, err := modini.Read(ctx, path)
	if errors.Is(err, modini.ErrUTF16) {
		return nil, infra.ContractError(ErrorInvalid + ":" + rel)
	}
	if err != nil {
		return nil, err
	}
	return &INI{Rel: rel, Dir: filepath.Dir(path), Doc: ParseDocument(data), original: data}, nil
}

// LoadINIs reads every INI file of the mod that the tools can edit.
func (m *Mod) LoadINIs(ctx context.Context) ([]*INI, error) {
	files, err := m.Files(ctx, ".ini")
	if err != nil {
		return nil, err
	}
	var inis []*INI
	for _, rel := range files {
		ini, err := m.LoadINI(ctx, rel)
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

func readFile(ctx context.Context, path string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return nil, err
	}
	defer release()
	return os.ReadFile(path)
}

func ResourcePath(dir, name string) (string, error) {
	if !filepath.IsLocal(name) {
		return "", infra.ContractError(ErrorInvalid + ":" + name)
	}
	root, err := platform.FinalPath(dir)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	return path, validateFile(dir, root, path)
}

func validateFile(root, physicalRoot, path string) error {
	if !platform.SameOrChildPath(root, path) || platform.SamePathFold(root, path) {
		return infra.ContractError(ErrorInvalid + ":" + path)
	}

	// Replacement acts on the parent entry even if the file itself links back into the mod.
	for i, target := range []string{path, filepath.Dir(path)} {
		physical, err := platform.PhysicalPath(target)
		if err != nil {
			return err
		}
		if !platform.SameOrChildPath(physicalRoot, physical) ||
			i == 0 && platform.SamePathFold(physicalRoot, physical) {
			return infra.AnnotateError(infra.ContractError(ErrorInvalid+":"+path), infra.Diagnostic{
				Fields: map[string]any{"root": root, "file": path, "resolvedPath": physical},
			})
		}
	}
	return nil
}

// A nil Before means the file must be absent. A nil Data removes it.
// An existing empty file has a non-nil, zero-length slice.
type Write struct {
	Path         string
	Before, Data []byte
}

func WriteINI(ini *INI, doc *Document) Write {
	return Write{Path: filepath.Join(ini.Dir, filepath.Base(ini.Rel)), Before: ini.original, Data: doc.Bytes()}
}

// Snapshot captures a destination before preparing its replacement.
func (m *Mod) Snapshot(ctx context.Context, path string) (Write, error) {
	if err := validateFile(m.Root, m.physicalRoot, path); err != nil {
		return Write{}, err
	}
	data, err := readFile(ctx, path)
	if errors.Is(err, fs.ErrNotExist) {
		return Write{Path: path}, nil
	}
	return Write{Path: path, Before: data}, err
}

// Commit serializes publication, leaving generation and encoding outside the lock.
// Cancellation or a stale destination rolls back earlier changes in this batch.
func (m *Mod) Commit(ctx context.Context, writes []Write) error {
	m.workspace.commitMu.Lock()
	defer m.workspace.commitMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.install != "" && len(writes) > 0 {
		if err := m.useRuntime(ctx, m.install, true); err != nil {
			return err
		}
	}

	for i, write := range writes {
		m.At("write", "file", write.Path)
		err := m.replace(ctx, write)
		if err == nil {
			continue
		}

		rollbackCtx := context.WithoutCancel(ctx)
		var failed []error
		restored := 0
		for j := i - 1; j >= 0; j-- {
			undo := writes[j]
			if undo.unchanged() {
				continue
			}
			undo.Before, undo.Data = undo.Data, undo.Before
			if rollbackErr := m.replace(rollbackCtx, undo); rollbackErr != nil {
				failed = append(failed, fmt.Errorf("roll back %q: %w", undo.Path, rollbackErr))
			} else {
				restored++
			}
		}
		m.fields["restoredFiles"] = restored
		if len(failed) > 0 {
			m.fields["rollback"] = "failed"
			return errors.Join(append([]error{err}, failed...)...)
		}
		return err
	}
	return nil
}

func (w Write) unchanged() bool {
	return (w.Before == nil) == (w.Data == nil) && bytes.Equal(w.Before, w.Data)
}

func (m *Mod) replace(ctx context.Context, write Write) error {
	check := func(string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := validateFile(m.Root, m.physicalRoot, write.Path); err != nil {
			return err
		}
		current, err := os.ReadFile(write.Path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if (err == nil) != (write.Before != nil) || !bytes.Equal(current, write.Before) {
			return infra.ContractError(ErrorStale + ":" + write.Path)
		}
		return ctx.Err()
	}

	unchanged := write.unchanged()
	staging := write.Data != nil && !unchanged
	if staging {
		// Check before creating a temporary file, then recheck after staging.
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := validateFile(m.Root, m.physicalRoot, write.Path); err != nil {
			return err
		}
	}
	opts := platform.AtomicWriteOptions{BeforeReplace: check, IncludeReplacePath: true}
	if staging && strings.EqualFold(filepath.Ext(write.Path), ".ini") {
		return modini.SaveWithOptions(ctx, write.Path, write.Data, 0o600, opts)
	}
	release, err := diskio.Acquire(ctx, write.Path)
	if err != nil {
		return err
	}
	defer release()
	if staging {
		return platform.WriteFileAtomicWithOptions(write.Path, write.Data, 0o600, opts)
	}
	if err := check(""); err != nil || unchanged {
		return err
	}
	return os.Remove(write.Path)
}
