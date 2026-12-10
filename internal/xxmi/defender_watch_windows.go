package xxmi

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/watcher"
)

func (x *XXMI) wakeDefenderWatch() {
	select {
	case x.defenderWake <- struct{}{}:
	default:
	}
}

func (x *XXMI) watchDefenderImporterExclusions(ctx context.Context) {
	if x.defender.removeImporter == nil {
		return
	}
	var watch *watcher.Watcher
	var watched []string
	var retry <-chan time.Time
	reopen := make(chan struct{}, 1)
	defer func() { _ = watch.Close() }()
	for ctx.Err() == nil {
		folders, err := x.checkDefenderImporterExclusions(ctx)
		x.reportCleanup(err, "check-xxmi-importer-defender-exclusions")
		if err != nil && retry == nil {
			retry = time.After(time.Minute)
		}
		if !slices.Equal(folders, watched) {
			_ = watch.Close()
			watch, watched = nil, nil
			if len(folders) != 0 {
				watch, err = watchDefenderImporterFolders(folders, func(replaced bool) {
					if !replaced {
						x.wakeDefenderWatch()
						return
					}
					select {
					case reopen <- struct{}{}:
					default:
					}
				}, func(err error) { x.reportCleanup(err, "watch-xxmi-importer-dlls") })
				x.reportCleanup(err, "watch-xxmi-importer-dlls")
				if err == nil {
					watched = folders
					x.wakeDefenderWatch()
				} else if retry == nil {
					retry = time.After(time.Minute)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-retry:
			retry = nil
		case <-reopen:
			_ = watch.Close()
			watch, watched = nil, nil
		case <-x.defenderWake:
		}
	}
}

func watchDefenderImporterFolders(
	folders []string, changed func(reopen bool), reportError func(error),
) (*watcher.Watcher, error) {
	var roots []string
	rootKeys := make(map[string]bool, len(folders)*2)
	dllKeys := make(map[string]bool, len(folders))
	for _, folder := range folders {
		for _, path := range []string{folder, filepath.Dir(folder)} {
			key := platform.PathFoldKey(path)
			if !rootKeys[key] {
				rootKeys[key] = true
				roots = append(roots, path)
			}
		}
		dllKeys[platform.PathFoldKey(filepath.Join(folder, customDLLName))] = true
	}
	return watcher.WatchTree(roots, watcher.TreeConfig{
		Filter: func(ev watcher.Event) bool {
			key := platform.PathFoldKey(ev.Path)
			return rootKeys[key] || dllKeys[key]
		},
		OnError: func(err error) {
			reportError(err)
			changed(true)
		},
	}, func(ev watcher.Event) { changed(rootKeys[platform.PathFoldKey(ev.Path)]) })
}

func (x *XXMI) checkDefenderImporterExclusions(ctx context.Context) ([]string, error) {
	x.defenderMu.Lock()
	defer x.defenderMu.Unlock()
	client, err := x.settingsClient()
	if err != nil {
		return nil, err
	}
	rows, err := client.AppState.ListByPrefix(ctx, defenderImporterPrefix)
	if err != nil {
		return nil, err
	}
	var folders []string
	for _, row := range rows {
		entry, readErr := readDefenderImporterExclusion(row)
		if readErr != nil {
			err = errors.Join(err, readErr)
			continue
		}
		key := strings.TrimPrefix(row.Key, defenderImporterPrefix)
		x.mu.RLock()
		busy := x.busy[key]
		x.mu.RUnlock()
		if !busy {
			legacy := entry.SHA256 == ""
			if legacy {
				var verifyErr error
				entry.SHA256, verifyErr = x.verifiedLegacyImporterDLLHash(ctx, key, entry.Folder)
				if verifyErr != nil {
					err = errors.Join(err, verifyErr)
					continue
				}
			}
			matches := entry.SHA256 != "" && matchesDefenderImporterDLL(ctx, entry)
			if ctx.Err() != nil {
				return folders, ctx.Err()
			}
			if !matches {
				err = errors.Join(err, x.removeDefenderImporterExclusion(ctx, client, row))
				continue
			}
			if legacy {
				updated, updateErr := newDefenderImporterExclusion(key, entry.Folder, entry.SHA256)
				if updateErr == nil {
					updateErr = client.AppState.Upsert(ctx, updated.Key, updated.Value, row.UpdatedAt)
				}
				err = errors.Join(err, updateErr)
			}
		}
		if !slices.ContainsFunc(
			folders,
			func(folder string) bool { return platform.SamePathFold(folder, entry.Folder) },
		) {
			folders = append(folders, entry.Folder)
		}
	}
	slices.Sort(folders)
	return folders, err
}

func (x *XXMI) verifiedLegacyImporterDLLHash(ctx context.Context, key, folder string) (string, error) {
	path := filepath.Join(folder, customDLLName)
	resolved, _ := platform.FinalPath(path)
	if !platform.SamePathFold(resolved, path) {
		return "", nil
	}
	cfg, err := x.GetImporterConfig(ctx, key)
	if err != nil || !cfg.Enabled || cfg.Mode != RuntimeXXMI {
		return "", err
	}
	configured, _ := platform.FinalPath(cfg.ImporterFolder)
	if !platform.SamePathFold(configured, folder) {
		return "", nil
	}
	custom, err := x.customDLLID(ctx, cfg)
	if err != nil || custom != "" {
		return "", err
	}
	manifest, ok := readXXMIRuntimeManifest(folder)
	if !ok || manifest.Mode != RuntimeXXMI || manifest.Custom != "" || manifest.Files[customDLLName] == "" {
		return "", nil
	}
	root, err := x.cacheRoot()
	if err != nil {
		return "", err
	}
	return x.cachedOfficialDLLHash(ctx, root, cmp.Or(manifest.Provider, manifest.Source)), nil
}

func (x *XXMI) cachedOfficialDLLHash(ctx context.Context, root, source string) string {
	if cache, err := runtimeLibsFolder(root, source); err == nil {
		if data, err := verifiedRuntimeDLL(cache, source, nil); err == nil {
			return hashBytes(data)
		}
		return ""
	}
	provider, version, err := parseProviderSource(source)
	if err != nil {
		return ""
	}
	release, err := x.verifiedProviderRelease(ctx, root, provider, version, trustOffline)
	if err != nil {
		return ""
	}
	return hashBytes(release.dll)
}

func matchesDefenderImporterDLL(ctx context.Context, entry defenderImporterExclusion) bool {
	resolved, err := platform.FinalPath(entry.Folder)
	if err != nil || !platform.SamePathFold(resolved, entry.Folder) {
		return false
	}
	release, err := diskio.Acquire(ctx, filepath.Join(entry.Folder, customDLLName))
	if err != nil {
		return false
	}
	defer release()
	root, err := openInstallRoot(entry.Folder)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	_, snapshot, err := root.readFile(customDLLName)
	return err == nil && snapshot.hash == entry.SHA256
}
