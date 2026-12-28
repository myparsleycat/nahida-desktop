package wuwafixer

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/platform"
)

type BackupOverview struct {
	Groups   []WuwaBackupGroup
	Packages []PackageBackup
	Size     WuwaBackupSize
	entries  []backupEntry
}

type backupEntry struct {
	path     string
	size     int64
	modified int64
}

type PackageBackup struct {
	Path   string
	Latest WuwaBackupGroup
}

func (t *Service) Backups(ctx context.Context, target platform.DirectoryRef) (BackupOverview, error) {
	release, err := t.holdBackupTarget(ctx, target)
	if err != nil {
		return BackupOverview{}, err
	}
	defer release()
	free, err := diskio.AcquireDir(ctx, target.Path)
	if err != nil {
		return BackupOverview{}, err
	}
	defer free()
	return scanBackups(ctx, target.Path)
}

func (t *Service) WuwaFixerScanBackups(ctx context.Context, target platform.DirectoryRef) ([]WuwaBackupGroup, error) {
	overview, err := t.Backups(ctx, target)
	return overview.Groups, err
}

func (t *Service) WuwaFixerGetBackupSize(ctx context.Context, target platform.DirectoryRef) (WuwaBackupSize, error) {
	overview, err := t.Backups(ctx, target)
	return overview.Size, err
}

func targetINI(name string) bool {
	name = strings.ToLower(name)
	return strings.HasSuffix(name, ".ini") && !strings.Contains(name, "disabled") &&
		!strings.Contains(name, "desktop") &&
		!strings.Contains(name, "ntuser")
}

func scanBackups(ctx context.Context, root string) (BackupOverview, error) {
	var overview BackupOverview
	groups := make(map[string][]WuwaBackupFile)
	dirs := make(map[string]bool)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.EqualFold(filepath.Ext(name), ".bak") {
			if d.Type().IsRegular() && targetINI(name) {
				dirs[filepath.Dir(path)] = true
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		overview.entries = append(
			overview.entries,
			backupEntry{path: path, size: info.Size(), modified: info.ModTime().UnixNano()},
		)
		overview.Size.Count++
		overview.Size.Bytes += info.Size()
		match := wuwaBackupRE.FindStringSubmatch(name)
		if match == nil || !info.Mode().IsRegular() || !filepath.IsLocal(match[1]) || match[1] == "." ||
			platform.IsUnaddressableName(match[1]) {
			return nil
		}
		dir := filepath.Dir(path)
		original := filepath.Join(dir, match[1])
		if targetINI(match[1]) {
			dirs[dir] = true
		}
		if info.Size() == 0 {
			if file, err := os.Lstat(original); err == nil && file.Mode().IsRegular() {
				overview.Size.Bytes += file.Size()
			}
		}
		key := match[2]
		groups[key] = append(
			groups[key],
			WuwaBackupFile{CurrentPath: path, OriginalPath: original, Timestamp: key, GroupKey: key},
		)
		return nil
	})
	if err != nil {
		return BackupOverview{}, err
	}
	for key, files := range groups {
		overview.Groups = append(overview.Groups, WuwaBackupGroup{GroupKey: key, Files: files})
	}
	sort.Slice(
		overview.Groups,
		func(i, j int) bool { return overview.Groups[i].GroupKey > overview.Groups[j].GroupKey },
	)

	// Fixer groups nested INIs under the shallowest ancestor containing a target INI.
	packages := make(map[string]WuwaBackupGroup)
	for _, group := range overview.Groups {
		for _, file := range group.Files {
			dir := filepath.Dir(file.OriginalPath)
			pkg := dir
			for {
				if dirs[dir] {
					pkg = dir
				}
				if platform.SamePathFold(dir, root) || platform.SamePathFold(dir, filepath.Dir(dir)) {
					break
				}
				dir = filepath.Dir(dir)
			}
			latest, ok := packages[pkg]
			if ok && latest.GroupKey != group.GroupKey {
				continue
			}
			latest.GroupKey = group.GroupKey
			latest.Files = append(latest.Files, file)
			packages[pkg] = latest
		}
	}
	for path, latest := range packages {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return BackupOverview{}, err
		}
		overview.Packages = append(overview.Packages, PackageBackup{Path: rel, Latest: latest})
	}
	sort.Slice(overview.Packages, func(i, j int) bool { return overview.Packages[i].Path < overview.Packages[j].Path })
	return overview, nil
}

// FilesToRestore picks the earliest snapshot of each file from the selected
// run and all later runs. Groups are listed newest first.
func FilesToRestore(groups []WuwaBackupGroup) []WuwaBackupFile {
	seen := make(map[string]bool)
	var files []WuwaBackupFile
	for _, group := range slices.Backward(groups) {
		for _, file := range group.Files {
			key := platform.PathFoldKey(file.OriginalPath)
			if !seen[key] {
				seen[key] = true
				files = append(files, file)
			}
		}
	}
	return files
}

type Restore struct {
	Overview *BackupOverview
	GroupKey string
	Package  string
	Clean    bool
}

func (t *Service) WuwaFixerRollbackToGroup(ctx context.Context, target platform.DirectoryRef, key string) error {
	return t.ChangeBackups(ctx, target, Restore{GroupKey: key})
}

func (t *Service) WuwaFixerCleanBackups(ctx context.Context, target platform.DirectoryRef) error {
	return t.ChangeBackups(ctx, target, Restore{Clean: true})
}

func (t *Service) ChangeBackups(ctx context.Context, target platform.DirectoryRef, req Restore) error {
	if err := t.wuwaRequireModPath(ctx, target.Path); err != nil {
		return err
	}
	if target.ID == "" {
		var err error
		target.Path, target.ID, err = platform.RegularDirectoryIdentity(target.Path)
		if err != nil {
			return err
		}
	}
	run, err := t.runner.Begin(ctx)
	if err != nil {
		return err
	}
	defer t.runner.Finish(run)
	ctx = run.Context()
	release, err := t.reserveTarget(ctx, target)
	if err != nil {
		return err
	}
	defer release()
	var restoring bool
	defer func() {
		if restoring && t.onModChanged != nil {
			t.onModChanged(target.Path)
		}
	}()
	free, err := diskio.AcquireDir(ctx, target.Path)
	if err != nil {
		return err
	}
	defer free()
	current, err := scanBackups(ctx, target.Path)
	if err != nil {
		return err
	}
	if req.Overview != nil && !reflect.DeepEqual(*req.Overview, current) {
		return ErrChanged
	}
	if req.Clean {
		for _, entry := range current.entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := os.Remove(entry.path); err != nil {
				return err
			}
		}
		return nil
	}
	if len(current.Groups) == 0 {
		return ErrChanged
	}
	if req.Package == "" && (req.Overview == nil || req.GroupKey != current.Groups[0].GroupKey) {
		restoring = true
		return restoreGroups(current.Groups, req.GroupKey)
	}

	t.files.RLock()
	defer t.files.RUnlock()
	tool, err := t.executable(ctx)
	if err != nil {
		if !errors.Is(err, ErrUpdateRequired) && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if req.Package != "" {
			return ErrUpdateRequired
		}
		restoring = true
		return restoreGroups(current.Groups, req.GroupKey)
	}
	selected := current.Groups[0]
	args := []string{"--cli", "--path", target.Path, "--rollback"}
	if req.Package != "" {
		idx := slices.IndexFunc(
			current.Packages,
			func(p PackageBackup) bool { return platform.SamePathFold(p.Path, req.Package) },
		)
		if idx < 0 || current.Packages[idx].Latest.GroupKey != req.GroupKey {
			return ErrChanged
		}
		selected = current.Packages[idx].Latest
		pkg := filepath.Join(target.Path, current.Packages[idx].Path)
		for i, other := range current.Packages {
			if i != idx && platform.SameOrChildPath(pkg, filepath.Join(target.Path, other.Path)) {
				return errors.New("cannot restore a Wuwa package containing another package")
			}
		}
		args = append(args, "--package", pkg)
	}

	// The CLI copies over existing files and only recognizes upper-case .BAK.
	// Restore the exact selection atomically when copying would modify a second link.
	for _, file := range selected.Files {
		if err := checkRestoreDestination(file.OriginalPath); err != nil {
			return err
		}
		shared, err := platform.HasMultipleLinks(file.OriginalPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if shared || !strings.HasSuffix(file.CurrentPath, ".BAK") {
			restoring = true
			return restoreGroups([]WuwaBackupGroup{selected}, selected.GroupKey)
		}
	}
	restoring = true
	if _, err = runCommand(run, tool.binary, target.Path, RollbackMode, args, nil); err != nil {
		return err
	}
	for _, file := range selected.Files {
		if _, err := os.Lstat(file.CurrentPath); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("backup still present after Wuwa rollback: %s", file.CurrentPath)
		}
	}
	return nil
}

func checkRestoreDestination(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("invalid rollback destination: %s", path)
	}
	return nil
}
