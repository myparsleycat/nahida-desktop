package togglepersist

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/platform"
)

// A nil set of roots syncs all enabled importers when the setting is turned on.
// Backups pass the folders they will scan, which may be linked to Mods.
func (t *Service) SyncPersistToggles(ctx context.Context, roots []string) error {
	if err := t.watchMu.Acquire(ctx, 1); err != nil {
		return err
	}
	defer t.watchMu.Release(1)
	if err := ctx.Err(); err != nil {
		return err
	}
	importers, err := t.persistImporters(ctx)
	if err != nil || len(importers) == 0 {
		return err
	}

	if err := t.persistMu.Acquire(ctx, 1); err != nil {
		return err
	}
	defer t.persistMu.Release(1)
	for _, importer := range importers {
		if err := t.persist.syncImporter(ctx, importer, roots); err != nil {
			return fmt.Errorf("sync persist toggles for %s in %q: %w", importer.Key, importer.Folder, err)
		}
	}
	return nil
}

func (e *persistEngine) syncImporter(ctx context.Context, importer persistImporter, roots []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	paths, err := syncModFolders(filepath.Join(importer.Folder, "Mods"), roots)
	if err != nil || len(paths) == 0 {
		return err
	}

	if err := e.workMu.Acquire(ctx, 1); err != nil {
		return err
	}
	defer e.workMu.Release(1)
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, info, err := readPersistINIContext(ctx, filepath.Join(importer.Folder, "d3dx_user.ini"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	saved := parseD3dxUserINI(modini.Parse(raw), info)
	if len(saved.order) == 0 {
		return nil
	}
	var selected []string
	if roots != nil {
		selected = slices.Concat(paths, roots)
	}
	index, err := indexPersistTargets(ctx, importer.Folder, selected...)
	if err != nil {
		return err
	}

	cached := e.cached[importer]
	var revision int
	var at int64
	for path, targets := range e.assignments(index, saved, cached) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !slices.ContainsFunc(paths, func(root string) bool { return platform.SameOrChildPath(root, path) }) {
			continue
		}
		file := fileKey(path)
		updates := make(map[string]string)
		var expected *persistTarget
		for _, entry := range targets {
			if !entry.needsSync(e.pendingTargets[file]) {
				continue
			}
			if expected == nil {
				expected = entry.target
				e.loadPersistProfile(path, expected.fingerprint)
			}
			name := strings.ToLower(entry.target.varName)
			if !e.runtimeVariable(file, name) {
				updates[name] = entry.saved.Value
			}
		}
		if len(updates) == 0 {
			continue
		}
		if err := e.writeUpdates(path, updates, expected); err != nil {
			return fmt.Errorf("update mod INI %q: %w", path, err)
		}
		if cached != nil {
			var learned []TogglePersistLearnedVariable
			for _, entry := range targets {
				target := entry.target
				if _, ok := updates[strings.ToLower(target.varName)]; !ok {
					continue
				}
				// The delayed callback will see this value as unchanged. Record it
				// once here without queuing another write to the mod.
				if entry.changed {
					if revision == 0 {
						revision, at = e.nextRevision(importer)
					}
					result := e.observe(entry, revision, at, true)
					learned = append(learned, result.NewlyLearned...)
				}
				cached[target.key] = saved.values[target.key]
				if target.alias != "" && len(index[target.alias]) == 1 {
					if alias, ok := saved.values[target.alias]; ok {
						cached[target.alias] = alias
					} else {
						delete(cached, target.alias)
					}
				}
			}
			e.savePersistProfile(path, expected.fingerprint, learned, e.generation)
		}
	}
	return nil
}

func (entry persistAssignment) needsSync(pending map[string]persistTarget) bool {
	target, saved := entry.target, entry.saved
	name := strings.ToLower(target.varName)
	previous, queued := pending[name]
	if queued && !previous.sameRevision(target) {
		delete(pending, name)
		queued = false
	}
	if target.timeDriven || !queued && (target.value == saved.Value || target.info.ModTime().After(saved.ChangedAt)) {
		return false
	}
	return parseFiniteNumber(saved.Value) != nil
}

func (e *persistEngine) runtimeVariable(file, name string) bool {
	learned := e.learner.files[file]
	if learned == nil {
		return false
	}
	state := learned.variables[name]
	return state != nil && (state.status != "observing" || state.learnedProfile != nil)
}

func syncModFolders(mods string, roots []string) ([]string, error) {
	if roots == nil {
		return []string{mods}, nil
	}
	physical, resolveErr := platform.FinalPath(mods)
	if resolveErr != nil {
		info, err := os.Lstat(mods)
		if errors.Is(err, os.ErrNotExist) && errors.Is(resolveErr, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, resolveErr
		}
		candidate := mods
		if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			candidate, err = os.Readlink(mods)
			if err != nil {
				return nil, resolveErr
			}
			if !filepath.IsAbs(candidate) {
				candidate = filepath.Join(filepath.Dir(mods), candidate)
			}
			target, err := os.Lstat(candidate)
			if err != nil && !errors.Is(err, os.ErrNotExist) || err == nil && !target.IsDir() {
				return nil, resolveErr
			}
		}
		physical, err = platform.FinalEntryPath(candidate)
		if err != nil {
			return nil, resolveErr
		}
	}
	var paths []string
	for _, root := range roots {
		if resolveErr != nil && (platform.SameOrChildPath(root, mods) || platform.SameOrChildPath(mods, root)) {
			return nil, resolveErr
		}
		folder, err := platform.FinalPath(root)
		if err != nil {
			return nil, err
		}
		if resolveErr != nil {
			if platform.SameOrChildPath(folder, physical) || platform.SameOrChildPath(physical, folder) {
				return nil, resolveErr
			}
			continue
		}
		if platform.SameOrChildPath(folder, physical) {
			return []string{mods}, nil
		}
		if platform.SameOrChildPath(physical, folder) {
			rel, err := filepath.Rel(physical, folder)
			if err != nil {
				return nil, err
			}
			paths = append(paths, filepath.Join(mods, rel))
		}
	}
	return paths, nil
}
