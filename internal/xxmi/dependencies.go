package xxmi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

type DependencyListing struct {
	Version  string
	Packages []DependencyPackage
	Applied  map[string]string
	Blocked  map[string]string
}

func (s dependencySource) supported(renderer string) []DependencyPackage {
	return slices.DeleteFunc(slices.Clone(s.Packages), func(pkg DependencyPackage) bool {
		if renderer == "default" {
			return !slices.Contains(pkg.APIs, "dx12") && !slices.Contains(pkg.APIs, "vulkan")
		}
		return !slices.Contains(pkg.APIs, renderer)
	})
}

func (x *XXMI) ListDependencies(ctx context.Context, key string) (DependencyListing, error) {
	cfg, err := x.GetImporterConfig(ctx, key)
	if err != nil {
		return DependencyListing{}, err
	}
	source, err := x.dependencySource(ctx, dependencyIdentity(key, cfg))
	if err != nil {
		return DependencyListing{}, infra.ReportError(x.log, err, "XXMI.ListDependencies", infra.Diagnostic{
			Operation: "list-dependencies", Stage: "verify-release", Fields: map[string]any{"importer": key},
		})
	}
	result := DependencyListing{Version: source.Version, Packages: source.supported(cfg.DependencyRenderer(key))}
	root, err := platform.FinalPath(filepath.Join(cfg.ImporterFolder, "Mods"))
	if errors.Is(err, fs.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	path, err := x.dependencyStatePath(root)
	if err != nil {
		return result, err
	}
	state, err := readDependencyState(path, root, key)
	result.Applied, result.Blocked = state.Applied, state.Blocked
	return result, err
}

type dependencyQuestion func(context.Context, []DependencyPrompt) (map[string]bool, error)

func hasEnabledDependency(choices map[string]bool) bool {
	for _, enabled := range choices {
		if enabled {
			return true
		}
	}
	return false
}

func (x *XXMI) saveDependencyAnswers(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	id releaseIdentity,
	answers map[string]bool,
) error {
	client, err := x.settingsClient()
	if err != nil {
		return err
	}
	x.updateMu.Lock()
	defer x.updateMu.Unlock()
	x.customDLLMu.Lock()
	defer x.customDLLMu.Unlock()
	row, err := client.XXMIImporters.Get(ctx, key)
	if err != nil {
		return err
	}
	if row == nil {
		return errors.New("importer removed during dependency selection")
	}
	var current ImporterConfig
	if err := json.Unmarshal([]byte(row.Config), &current); err != nil {
		return err
	}
	renderer := cfg.DependencyRenderer(key)
	if !current.Enabled || current.Mode != cfg.Mode ||
		!platform.SamePathFold(cfg.ImporterFolder, current.ImporterFolder) ||
		current.DependencyRenderer(key) != renderer ||
		!maps.Equal(cfg.Dependencies[renderer], current.Dependencies[renderer]) ||
		dependencyIdentity(key, current) != id {
		return errors.New("importer changed during dependency selection")
	}
	if len(answers) == 0 {
		return nil
	}
	for name, enabled := range answers {
		current.SetDependency(key, name, enabled)
	}
	return client.XXMIImporters.SetDependencies(ctx, *row, current.Dependencies)
}

func (x *XXMI) SetImporterDependency(ctx context.Context, key, renderer, name string, enabled bool) (returnErr error) {
	if !dependencyID.MatchString(name) {
		return fmt.Errorf("invalid dependency id %q", name)
	}
	key = strings.ToUpper(strings.TrimSpace(key))
	defer func() {
		if returnErr == nil {
			x.notifyImportersChanged(ctx)
		}
	}()
	x.updateMu.Lock()
	defer x.updateMu.Unlock()
	if !x.acquireImporter(key) {
		return errors.New("XXMI_BUSY")
	}
	defer x.releaseImporter(key)
	client, err := x.settingsClient()
	if err != nil {
		return err
	}
	mode, err := launcherMode(ctx, client)
	if err != nil {
		return err
	}
	row, err := client.XXMIImporters.Get(ctx, key)
	if err != nil {
		return err
	}
	if mode != LauncherBuiltin || row == nil {
		return errors.New("XXMI_NOT_CONFIGURED")
	}
	cfg, err := decodeImporterConfig(key, "", row.Config)
	if err != nil {
		return err
	}
	if !cfg.Enabled || !filepath.IsAbs(cfg.ImporterFolder) || cfg.DependencyRenderer(key) != renderer {
		return errors.New("importer changed during dependency selection")
	}
	cfg.SetDependency(key, name, enabled)
	write := func() error { return client.XXMIImporters.SetDependencies(ctx, *row, cfg.Dependencies) }
	if enabled {
		return x.syncDependencies(ctx, key, cfg, dependencyRequest{enable: name, write: write})
	}
	change := dependencyChange{key: key, previous: cfg, keep: cfg.Dependencies[renderer]}
	return x.withDependencyChanges(ctx, []dependencyChange{change}, write)
}

type dependencyRequest struct {
	ask    dependencyQuestion
	warn   func(string)
	enable string
	write  func() error
}

func (x *XXMI) prepareDependencies(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	ask dependencyQuestion,
	warn func(string),
) error {
	return x.syncDependencies(ctx, key, cfg, dependencyRequest{ask: ask, warn: warn})
}

func (x *XXMI) syncDependencies(ctx context.Context, key string, cfg ImporterConfig, request dependencyRequest) error {
	ask, warn := request.ask, request.warn
	renderer := cfg.DependencyRenderer(key)
	choices := maps.Clone(cfg.Dependencies[renderer])
	prompt := ask != nil && renderer != "dx11"
	enabled := hasEnabledDependency(choices)
	mods := filepath.Join(cfg.ImporterFolder, "Mods")
	if !enabled && !prompt {
		if len(cfg.Dependencies) == 0 {
			return nil
		}
		return x.releaseDependencies(ctx, key, cfg)
	}
	root, err := platform.FinalPath(mods)
	if request.enable != "" && errors.Is(err, fs.ErrNotExist) {
		if err := os.Mkdir(mods, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		root, err = platform.FinalPath(mods)
	}
	if err != nil {
		return err
	}
	path, err := x.dependencyStatePath(root)
	if err != nil {
		return err
	}
	if err = x.recoverDependencies(root, key, path); err != nil {
		return err
	}
	id := dependencyIdentity(key, cfg)
	source, err := x.dependencySource(ctx, id)
	if err != nil {
		if enabled || ctx.Err() != nil {
			return err
		}
		warn(err.Error())
		return nil
	}
	var packages, undecided []DependencyPackage
	for _, p := range source.supported(renderer) {
		on, decided := choices[p.ID]
		if !decided && prompt {
			undecided = append(undecided, p)
		} else if !on {
			continue
		}
		packages = append(packages, p)
	}
	if request.enable != "" && !slices.ContainsFunc(packages, func(p DependencyPackage) bool {
		return p.ID == request.enable
	}) {
		return fmt.Errorf("dependency %q unavailable for %s", request.enable, renderer)
	}
	if len(packages) == 0 {
		return x.releaseDependencies(ctx, key, cfg)
	}
	files, err := x.dependencyFiles(ctx, source)
	if err != nil {
		if enabled || ctx.Err() != nil {
			return err
		}
		warn(err.Error())
		return nil
	}

	index, err := indexDependencyFiles(files)
	if err != nil {
		return err
	}
	scan, err := scanDependencies(ctx, cfg.ImporterFolder, index)
	if err != nil {
		if !enabled && ctx.Err() == nil {
			warn(err.Error())
			return nil
		}
		return err
	}
	var prompts []DependencyPrompt
	if len(undecided) > 0 {
		opened, err := openInstallRoot(root)
		if err != nil {
			return err
		}
		prompts, err = scan.prompts(ctx, opened, undecided)
		_ = opened.Close()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			warn(err.Error())
		}
	}
	if len(prompts) > 0 {
		answers, err := ask(ctx, prompts)
		if err != nil {
			return err
		}
		if err := x.saveDependencyAnswers(ctx, key, cfg, id, answers); err != nil {
			return err
		}
		if choices == nil {
			choices = map[string]bool{}
		}
		maps.Copy(choices, answers)
		enabled = hasEnabledDependency(choices)
	}
	if !enabled {
		return x.releaseDependencies(ctx, key, cfg)
	}
	if len(prompts) > 0 {
		// Explorer can change the set of providers while the dialog is open.
		scan, err = scanDependencies(ctx, cfg.ImporterFolder, index)
		if err != nil {
			return err
		}
	}
	prefix, err := x.disabledPrefix(ctx)
	if err != nil {
		return err
	}
	changed := false
	defer func() {
		if changed {
			x.notifyImportersChanged(ctx)
		}
	}()
	x.dependencyMu.Lock()
	defer x.dependencyMu.Unlock()
	actual, err := platform.FinalPath(mods)
	if err != nil {
		return err
	}
	if !platform.SamePathFold(actual, root) {
		return errors.New("mod folder changed during dependency preparation")
	}
	state, err := readDependencyState(path, root, key)
	if err != nil {
		return err
	}
	opened, err := openInstallRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = opened.Close() }()
	next, err := state.beginReconcile(ctx, opened, path, prefix, scan, packages, choices)
	if err != nil {
		return err
	}
	if request.write != nil {
		if err := request.write(); err != nil {
			return errors.Join(err, state.recover(opened, path))
		}
		return x.commitDependencyState(opened, path, next)
	}
	for name, rel := range next.Blocked {
		warn(fmt.Sprintf("%s: %s", name, filepath.Join(root, rel)))
	}
	changed = !maps.Equal(state.Applied, next.Applied) || !slices.Equal(state.Copies, next.Copies) ||
		!maps.EqualFunc(state.Shared, next.Shared, slices.Equal[[]string])
	if !changed && len(state.Pending) == 0 && maps.Equal(state.Blocked, next.Blocked) {
		return nil
	}
	return state.finish(opened, path, next)
}

func (x *XXMI) recoverDependencies(root, key, path string) error {
	x.dependencyMu.Lock()
	defer x.dependencyMu.Unlock()
	state, err := readDependencyState(path, root, key)
	if err != nil || len(state.Pending)+len(state.Retired) == 0 && state.Cleanup == "" {
		return err
	}
	opened, err := openInstallRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = opened.Close() }()
	return state.recover(opened, path)
}

func (x *XXMI) releaseDependencies(ctx context.Context, key string, cfg ImporterConfig) error {
	return x.withDependencyChanges(ctx, []dependencyChange{{key: key, previous: cfg}}, nil)
}

type dependencyChange struct {
	key             string
	previous        ImporterConfig
	keep            map[string]bool
	importerChanged bool
}

func changedDependencies(key string, old, cfg ImporterConfig) *dependencyChange {
	renderer := old.DependencyRenderer(key)
	if !hasEnabledDependency(old.Dependencies[renderer]) {
		return nil
	}
	importerChanged := old.Enabled && !cfg.Enabled || !platform.SamePathFold(old.ImporterFolder, cfg.ImporterFolder) ||
		old.PackageSource != cfg.PackageSource
	if importerChanged || renderer != cfg.DependencyRenderer(key) {
		return &dependencyChange{key: key, previous: old, importerChanged: importerChanged}
	}
	choices := cfg.Dependencies[renderer]
	for id, on := range old.Dependencies[renderer] {
		if on && !choices[id] {
			return &dependencyChange{key: key, previous: old, keep: choices}
		}
	}
	return nil
}

// The caller holds each importer. Keep the rename journals reversible until the settings write succeeds.
func (x *XXMI) withDependencyChanges(ctx context.Context, changes []dependencyChange, write func() error) (err error) {
	if len(changes) == 0 && write != nil {
		return write()
	}
	if write != nil {
		processes := make(map[string][]string, len(changes))
		for _, c := range changes {
			// Only a full importer release needs the game to stop. A toggle just changes reloadable mods.
			if c.keep == nil {
				processes[c.key] = c.previous.gameProcessNames(c.key)
			}
		}
		running, err := x.runningImporters(ctx, processes)
		if err != nil {
			return err
		}
		for _, busy := range running {
			if busy {
				return errors.New("XXMI_GAME_RUNNING")
			}
		}
	}
	x.dependencyMu.Lock()
	defer x.dependencyMu.Unlock()
	committed := false
	for _, change := range changes {
		root, e := platform.FinalPath(filepath.Join(change.previous.ImporterFolder, "Mods"))
		if errors.Is(e, fs.ErrNotExist) {
			continue
		}
		if e != nil {
			return e
		}
		path, e := x.dependencyStatePath(root)
		if e != nil {
			return e
		}
		state, e := readDependencyState(path, root, change.key)
		if e != nil {
			return e
		}
		if len(state.Pending)+len(state.Retired)+len(state.Applied)+len(state.Copies)+len(state.Blocked) == 0 &&
			state.Cleanup == "" {
			continue
		}
		opened, e := openInstallRoot(root)
		if e != nil {
			return e
		}
		defer func() { _ = opened.Close() }()
		if e := state.recover(opened, path); e != nil {
			return e
		}
		next, e := state.beginRelease(ctx, opened, path, change.keep)
		if e != nil {
			return e
		}
		defer func() {
			if !committed {
				err = errors.Join(err, state.recover(opened, path))
				return
			}
			if write == nil {
				err = errors.Join(err, state.finish(opened, path, next))
				return
			}
			err = errors.Join(err, x.commitDependencyState(opened, path, next))
		}()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if write != nil {
		if err := write(); err != nil {
			return err
		}
	}
	committed = true
	return nil
}

// After the settings commit, cleanup failures must not roll back the files.
func (x *XXMI) commitDependencyState(root *installRoot, path string, next dependencyState) error {
	if err := next.save(path); err != nil {
		return fmt.Errorf("save dependency state: %w", err)
	}
	x.reportCleanup(next.recover(root, path), "finish-dependency-change")
	return nil
}

func (x *XXMI) storedDependencyChanges(ctx context.Context, keys []string) ([]dependencyChange, error) {
	client, err := x.settingsClient()
	if err != nil {
		return nil, err
	}
	rows, err := client.XXMIImporters.List(ctx)
	if err != nil {
		return nil, err
	}
	var changes []dependencyChange
	for _, row := range rows {
		if keys != nil && !slices.Contains(keys, row.Key) {
			continue
		}
		var cfg ImporterConfig
		if json.Unmarshal([]byte(row.Config), &cfg) == nil && cfg.ImporterFolder != "" &&
			hasEnabledDependency(cfg.Dependencies[cfg.DependencyRenderer(row.Key)]) {
			changes = append(changes, dependencyChange{key: row.Key, previous: cfg})
		}
	}
	return changes, nil
}
