package togglepersist

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/platform"
)

// A nil set of roots syncs all enabled importers when the setting is turned on.
// Backups pass the folders they will scan, which may be linked to Mods.
func (t *Service) SyncPersistToggles(ctx context.Context, roots []string) error {
	t.watchMu.Lock()
	defer t.watchMu.Unlock()
	importers, err := t.persistImporters(ctx)
	if err != nil || len(importers) == 0 {
		return err
	}

	t.persistMu.Lock()
	defer t.persistMu.Unlock()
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

	e.workMu.Lock()
	defer e.workMu.Unlock()
	raw, info, err := readPersistINIContext(ctx, filepath.Join(importer.Folder, "d3dx_user.ini"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	saved := parseD3dxUserINI(string(raw), info)
	if len(saved.order) == 0 {
		return nil
	}
	index, err := indexPersistTargets(ctx, importer.Folder)
	if err != nil {
		return err
	}

	cached := e.cached[importer]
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
				updates[name] = entry.saved.value
			}
		}
		if len(updates) == 0 {
			continue
		}
		if err := e.writeUpdates(path, updates, expected); err != nil {
			return fmt.Errorf("update mod INI %q: %w", path, err)
		}
		if cached != nil {
			for _, entry := range targets {
				target := entry.target
				if _, ok := updates[strings.ToLower(target.varName)]; !ok {
					continue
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
		}
	}
	return nil
}

func (entry persistAssignment) needsSync(pending map[string]persistTarget) bool {
	target, saved := entry.target, entry.saved
	if target.timeDriven {
		return false
	}
	name := strings.ToLower(target.varName)
	if previous, queued := pending[name]; queued {
		if !previous.sameRevision(target) {
			return false
		}
	} else if target.value == saved.value || target.info.ModTime().After(saved.changedAt) {
		return false
	}
	return parseFiniteNumber(saved.value) != nil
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
	physical, err := platform.FinalPath(mods)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, root := range roots {
		folder, err := platform.FinalPath(root)
		if err != nil {
			return nil, err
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
