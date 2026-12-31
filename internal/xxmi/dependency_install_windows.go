package xxmi

import (
	"bytes"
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

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/xxmi/optimizer"
)

const dependencyFolder = "nhd-deps"
const dependencyTemp = "DISABLED-nhd-deps-"

type dependencyMove struct {
	From, To, Identity string
}

type disabledCopy struct {
	Package string
	dependencyMove
}

type dependencyState struct {
	Importer  string
	Root      string
	Applied   map[string]string
	Blocked   map[string]string
	Copies    []disabledCopy
	Shared    map[string][]string `json:"shared,omitempty"`
	Pending   []dependencyMove
	Cleanup   string
	CleanupID string
	Retired   []dependencyMove `json:"retired,omitempty"`
}

func (x *XXMI) dependencyStatePath(root string) (string, error) {
	base, err := x.cacheRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "dependency-state", hashBytes([]byte(platform.PathFoldKey(root)))+".json"), nil
}

func readDependencyState(path, root, key string) (dependencyState, error) {
	state := dependencyState{Importer: key, Root: root}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err = json.Unmarshal(data, &state); err != nil {
		return state, err
	}
	if state.Importer != key || !platform.SamePathFold(state.Root, root) {
		return state, fmt.Errorf("dependency state belongs to a different importer: %s", root)
	}
	return state, nil
}

func (s dependencyState) save(path string) error {
	if len(s.Pending)+len(s.Retired)+len(s.Applied)+len(s.Copies)+len(s.Blocked) == 0 && s.Cleanup == "" {
		err := os.Remove(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return platform.WriteFileAtomic(path, data, 0600)
}

func dependencyFileID(root *installRoot, rel string) (string, error) {
	var id string
	err := root.withParent(rel, false, 0, func(parent *os.Root, name string) error {
		info, err := parent.Lstat(name)
		if err != nil {
			return err
		}
		if isInstallReparsePoint(info) {
			return errInstallReparsePoint
		}
		f, err := parent.Open(name)
		if err != nil {
			return err
		}
		id, err = platform.FileIdentity(f)
		return errors.Join(err, f.Close())
	})
	return id, err
}

func (m dependencyMove) reverse() dependencyMove {
	return dependencyMove{From: m.To, To: m.From, Identity: m.Identity}
}

func (m dependencyMove) apply(root *installRoot, inis []dependencyINI) error {
	if filepath.Dir(m.From) != filepath.Dir(m.To) || m.Identity == "" {
		return errors.New("invalid dependency rename")
	}
	id, err := dependencyFileID(root, m.From)
	if err != nil {
		return err
	}
	if id != m.Identity {
		return fmt.Errorf("dependency changed %q", m.From)
	}
	if !new(platform.FS).IsValidWindowsFilename(filepath.Base(m.To)) {
		return errors.New("invalid dependency destination")
	}
	for _, ini := range inis {
		_, current, err := root.readFile(ini.path)
		if err != nil {
			return err
		}
		if current.hash != ini.hash {
			return fmt.Errorf("dependency changed %q", ini.path)
		}
	}
	return platform.MoveNoReplace(filepath.Join(root.path, m.From), filepath.Join(root.path, m.To))
}

func (s *dependencyState) recover(root *installRoot, path string) error {
	if len(s.Pending)+len(s.Retired) == 0 && s.Cleanup == "" {
		return nil
	}
	// Intent is persisted before the first rename. A crash can leave any prefix applied.
	for _, move := range slices.Backward(s.Pending) {
		id, fromErr := dependencyFileID(root, move.From)
		if fromErr == nil && id == move.Identity {
			continue
		}
		if fromErr != nil && !errors.Is(fromErr, fs.ErrNotExist) {
			return fromErr
		}
		if err := move.reverse().apply(root, nil); err != nil {
			if errors.Is(fromErr, fs.ErrNotExist) && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return err
		}
	}
	if len(s.Pending) > 0 && s.Cleanup != "" {
		s.Pending = nil
		if err := s.save(path); err != nil {
			return err
		}
	}
	cleanup := s.Retired
	if s.Cleanup != "" {
		cleanup = append(cleanup, dependencyMove{To: s.Cleanup, Identity: s.CleanupID})
	}
	for _, item := range cleanup {
		parent, name := filepath.Dir(item.To), filepath.Base(item.To)
		if !strings.HasPrefix(name, dependencyTemp) || (parent != "." && parent != dependencyFolder) ||
			filepath.Join(parent, name) != item.To {
			return errors.New("invalid dependency staging folder")
		}
		id, err := dependencyFileID(root, item.To)
		if err == nil {
			if id != item.Identity {
				return fmt.Errorf("dependency staging folder replaced: %s", item.To)
			}
			if err := root.removeAll(item.To); err != nil {
				return err
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	s.Pending = nil
	s.Cleanup, s.CleanupID = "", ""
	s.Retired = nil
	return s.save(path)
}

func dependencyTreeMatches(ctx context.Context, root *installRoot, files map[string][]byte) (bool, error) {
	dirs := map[string]bool{}
	for name := range files {
		for dir := filepath.Dir(name); dir != "." && !dirs[dir]; dir = filepath.Dir(dir) {
			dirs[dir] = true
		}
	}
	count := 0
	matches := true
	err := fs.WalkDir(root.root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if isInstallReparsePoint(info) {
			return fmt.Errorf("%s: %w", path, errInstallReparsePoint)
		}
		rel := filepath.FromSlash(path)
		if d.IsDir() {
			if !dirs[rel] {
				matches = false
			}
			return nil
		}
		expected, ok := files[rel]
		count++
		if !ok || info.Size() != int64(len(expected)) {
			matches = false
			return nil
		}
		_, actual, err := root.readFile(rel)
		if err != nil {
			return err
		}
		if actual.hash != hashBytes(expected) {
			matches = false
		}
		return nil
	})
	return matches && count == len(files), err
}

func (s *dependencyState) beginReconcile(
	ctx context.Context,
	root *installRoot,
	path, prefix string,
	scan dependencyScan,
	packages []DependencyPackage,
	choices map[string]bool,
) (dependencyState, error) {
	release, err := diskio.AcquireDir(ctx, root.path)
	if err != nil {
		return *s, err
	}
	defer release()
	next := dependencyState{
		Importer: s.Importer,
		Root:     s.Root,
		Applied:  map[string]string{},
		Blocked:  map[string]string{},
	}
	wanted := map[string][]byte{}
	var disable []dependencyMove
	disabled := map[string][]dependencyINI{}
	// Moving a folder would hide disabled files whose original paths are still in the journal.
	keepDirs := map[string]bool{}
	for _, copy := range s.Copies {
		keepDirs[platform.PathFoldKey(filepath.Dir(copy.To))] = true
	}
	for _, p := range packages {
		if !choices[p.ID] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return *s, err
		}
		matches, err := scan.copies(root, p.ID, keepDirs)
		if err != nil {
			return *s, err
		}
		blocked := matches.blocked
		var copies []dependencyMove
		for _, rel := range matches.paths() {
			if disabled[rel] != nil {
				continue
			}
			to := filepath.Join(filepath.Dir(rel), prefix+filepath.Base(rel))
			if !optimizer.ExcludedININame(filepath.Base(to), scan.patterns) {
				blocked = rel
				break
			}
			if _, err := dependencyFileID(root, to); !errors.Is(err, fs.ErrNotExist) {
				blocked = to
				break
			}
			identity, err := dependencyFileID(root, rel)
			if err != nil {
				return *s, err
			}
			copies = append(copies, dependencyMove{rel, to, identity})
		}
		if blocked != "" {
			next.Blocked[p.ID] = blocked
			continue
		}
		disable = append(disable, copies...)
		for _, move := range copies {
			disabled[move.From] = matches.inis[move.From]
			owners := matches.shared[move.From]
			if len(owners) == 0 {
				owners = []string{p.ID}
			}
			for _, owner := range owners {
				next.Copies = append(next.Copies, disabledCopy{owner, move})
			}
		}
		next.Applied[p.ID] = p.Name
		maps.Copy(wanted, scan.index.libraries[p.ID].files)
	}
	if err := next.groupSharedINIs(scan.index, wanted); err != nil {
		return *s, err
	}
	restore, err := s.restores(root, &next, false)
	if err != nil {
		return *s, err
	}
	active, err := root.openChild(dependencyFolder)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return *s, err
	}
	matches := len(wanted) == 0
	if active != nil {
		if len(s.Applied) == 0 {
			_ = active.Close()
			return *s, fmt.Errorf("unmanaged folder already exists: %s", active.path)
		}
		matches, err = dependencyTreeMatches(ctx, active, wanted)
		err = errors.Join(err, active.Close())
		if err != nil {
			return *s, err
		}
		matches = matches && len(wanted) > 0
	}
	var moves []dependencyMove
	if active != nil && !matches {
		id, err := dependencyFileID(root, dependencyFolder)
		if err != nil {
			return *s, err
		}
		next.Retired = []dependencyMove{{dependencyFolder, installTemporaryName(dependencyTemp), id}}
		moves = append(moves, next.Retired...)
	}
	moves = append(moves, restore...)
	moves = append(moves, disable...)
	if !matches && len(wanted) > 0 {
		stage := installTemporaryName(dependencyTemp)
		if err := root.root.Mkdir(stage, 0700); err != nil {
			return *s, err
		}
		id, err := dependencyFileID(root, stage)
		if err != nil {
			return *s, errors.Join(err, root.root.Remove(stage))
		}
		s.Cleanup, s.CleanupID = stage, id
		if err := s.save(path); err != nil {
			return *s, errors.Join(err, root.removeAll(stage))
		}
		for rel, data := range wanted {
			if err := root.writeFileAtomic(
				ctx,
				filepath.Join(stage, rel),
				bytes.NewReader(data),
				0600,
				&installFileSnapshot{},
			); err != nil {
				return *s, errors.Join(err, s.recover(root, path))
			}
		}
		moves = append(moves, dependencyMove{stage, dependencyFolder, id})
	}
	if err := s.begin(ctx, root, path, moves, disabled); err != nil {
		return *s, err
	}
	return next, nil
}

const inactiveINISuffix = ".nhd-disabled"

// Keep the other copies beside their own resources so a toggle can activate one offline.
func (s *dependencyState) groupSharedINIs(index dependencyIndex, wanted map[string][]byte) error {
	if len(s.Applied) < 2 {
		return nil
	}
	for digest, owners := range index.owners {
		if len(owners) < 2 {
			continue
		}
		var paths []string
		for _, id := range owners {
			if s.Applied[id] != "" {
				paths = append(paths, index.libraries[id].hashes[digest])
			}
		}
		if len(paths) < 2 {
			continue
		}
		if s.Shared == nil {
			s.Shared = map[string][]string{}
		}
		s.Shared[digest] = paths
		for _, rel := range paths[1:] {
			inactive := rel + inactiveINISuffix
			if _, exists := wanted[inactive]; exists {
				return fmt.Errorf("conflicting dependency file %q", inactive)
			}
			wanted[inactive] = wanted[rel]
			delete(wanted, rel)
		}
	}
	return nil
}

func (s dependencyState) restores(root *installRoot, next *dependencyState, strict bool) ([]dependencyMove, error) {
	var restore []dependencyMove
	// Shared INIs have one journal entry per owner but only one physical move.
	kept := map[string]bool{}
	for _, copy := range s.Copies {
		if next.Applied[copy.Package] != "" {
			kept[copy.To] = true
		}
	}
	restored := map[string]bool{}
	for _, copy := range s.Copies {
		if restored[copy.To] {
			continue
		}
		id, err := dependencyFileID(root, copy.To)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if kept[copy.To] {
			next.Copies = append(next.Copies, copy)
			continue
		}
		if _, err := dependencyFileID(root, copy.From); !errors.Is(err, fs.ErrNotExist) || id != copy.Identity {
			if strict {
				return nil, fmt.Errorf("dependency restore conflict: %s", copy.From)
			}
			next.Blocked[copy.Package] = copy.From
			next.Copies = append(next.Copies, copy)
			continue
		}
		restored[copy.To] = true
		restore = append(restore, copy.reverse())
	}
	return restore, nil
}

// Releasing a selection uses only the journal. Kept packages are verified at launch.
func (s *dependencyState) beginRelease(
	ctx context.Context,
	root *installRoot,
	path string,
	keep map[string]bool,
) (dependencyState, error) {
	release, err := diskio.AcquireDir(ctx, root.path)
	if err != nil {
		return dependencyState{}, err
	}
	defer release()
	next := dependencyState{
		Importer: s.Importer,
		Root:     s.Root,
		Applied:  maps.Clone(s.Applied),
		Blocked:  maps.Clone(s.Blocked),
	}
	maps.DeleteFunc(next.Applied, func(id, _ string) bool { return !keep[id] })
	maps.DeleteFunc(next.Blocked, func(id, _ string) bool { return !keep[id] })
	restore, err := s.restores(root, &next, true)
	if err != nil {
		return dependencyState{}, err
	}
	var remove []string
	if len(next.Applied) == 0 && len(s.Applied) > 0 {
		remove = []string{dependencyFolder}
	} else {
		for id, name := range s.Applied {
			if !keep[id] {
				if err := validateInstallComponent(name); err != nil {
					return dependencyState{}, err
				}
				remove = append(remove, filepath.Join(dependencyFolder, name))
			}
		}
	}
	var moves []dependencyMove
	for _, rel := range remove {
		id, err := dependencyFileID(root, rel)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return dependencyState{}, err
		}
		target := filepath.Join(filepath.Dir(rel), installTemporaryName(dependencyTemp))
		moves = append(moves, dependencyMove{rel, target, id})
	}
	next.Retired = moves
	promote, err := s.sharedPromotions(root, &next)
	if err != nil {
		return dependencyState{}, err
	}
	return next, s.begin(ctx, root, path, slices.Concat(moves, promote, restore), nil)
}

func (s dependencyState) sharedPromotions(root *installRoot, next *dependencyState) ([]dependencyMove, error) {
	var moves []dependencyMove
	if len(next.Applied) == 0 || len(s.Shared) == 0 {
		return nil, nil
	}
	keepFolder := map[string]bool{}
	for _, folder := range next.Applied {
		keepFolder[folder] = true
	}
	next.Shared = map[string][]string{}
	for digest, paths := range s.Shared {
		var retained []string
		for _, rel := range paths {
			folder, _, _ := strings.Cut(rel, string(filepath.Separator))
			if keepFolder[folder] {
				retained = append(retained, rel)
			}
		}
		if len(retained) == 0 {
			continue
		}
		if len(retained) > 1 {
			next.Shared[digest] = retained
		}
		if paths[0] == retained[0] {
			continue
		}
		to := filepath.Join(dependencyFolder, retained[0])
		from := to + inactiveINISuffix
		data, _, err := root.readFile(from)
		if err != nil {
			return nil, err
		}
		if hashBytes(normalizedDependencyINI(data)) != digest {
			return nil, fmt.Errorf("shared dependency changed: %s", from)
		}
		identity, err := dependencyFileID(root, from)
		if err != nil {
			return nil, err
		}
		moves = append(moves, dependencyMove{from, to, identity})
	}
	return moves, nil
}

func (s *dependencyState) begin(
	ctx context.Context,
	root *installRoot,
	path string,
	moves []dependencyMove,
	disabled map[string][]dependencyINI,
) error {
	if len(moves) > 0 {
		s.Pending = moves
		if err := s.save(path); err != nil {
			s.Pending = nil
			return errors.Join(err, s.recover(root, path))
		}
		for _, move := range moves {
			if err := ctx.Err(); err != nil {
				return errors.Join(err, s.recover(root, path))
			}
			if err := move.apply(root, disabled[move.From]); err != nil {
				return errors.Join(err, s.recover(root, path))
			}
		}
	}
	return nil
}

func (s dependencyState) finish(root *installRoot, path string, next dependencyState) error {
	if err := next.save(path); err != nil {
		return errors.Join(err, s.recover(root, path))
	}
	return next.recover(root, path)
}
