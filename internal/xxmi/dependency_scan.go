package xxmi

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/xxmi/optimizer"
)

type DependencyPrompt struct {
	ID    string
	Name  string
	Paths []string
}

type dependencyScan struct {
	index     dependencyIndex
	providers map[string][]string
	patterns  []string
}

func normalizedDependencyINI(data []byte) []byte {
	if !bytes.Contains(data, []byte("\r\n")) {
		return data
	}
	return bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
}

func dependencyHeader(r io.Reader) (namespace, firstSection string, err error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, 16<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(bytes.TrimPrefix(scanner.Bytes(), []byte("\xef\xbb\xbf")))
		if len(line) == 0 || line[0] == ';' || line[0] == '#' {
			continue
		}
		if line[0] == '[' {
			section, _ := iniSectionName(modini.Code(string(line)))
			return "", strings.ToLower(section), nil
		}
		if name, ok := modini.Namespace(string(line)); ok {
			return strings.ToLower(name), "", nil
		}
	}
	return "", "", scanner.Err()
}

type dependencyNamespace struct {
	names    map[string]bool
	sections map[string]bool
	primary  bool
	hasEntry bool
}

type dependencyLibrary struct {
	files      map[string][]byte
	namespaces map[string]*dependencyNamespace
	hashes     map[string]string
	assets     map[string]bool
}

type dependencyIndex struct {
	libraries        map[string]dependencyLibrary
	anonymousMaxSize map[string]int64
	namespaces       map[string]int
	owners           map[string][]string
}

func indexDependencyFiles(files map[string]map[string][]byte) (dependencyIndex, error) {
	index := dependencyIndex{
		libraries:        map[string]dependencyLibrary{},
		anonymousMaxSize: map[string]int64{},
		namespaces:       map[string]int{},
		owners:           map[string][]string{},
	}
	for id, members := range files {
		lib := dependencyLibrary{
			files:      members,
			namespaces: map[string]*dependencyNamespace{},
			hashes:     map[string]string{},
			assets:     map[string]bool{},
		}
		for path, data := range members {
			name := strings.ToLower(filepath.Base(path))
			if filepath.Ext(name) != ".ini" {
				lib.assets[name] = true
				continue
			}
			ns, first, err := dependencyHeader(bytes.NewReader(data))
			if err != nil {
				return index, fmt.Errorf("%s: %w", path, err)
			}
			normalized := normalizedDependencyINI(data)
			if ns == "" {
				if first == "" {
					continue
				}
				// An unnamespaced file must match exactly after CRLF normalization.
				maxSize := len(normalized) + bytes.Count(normalized, []byte("\n"))
				index.anonymousMaxSize[first] = max(index.anonymousMaxSize[first], int64(maxSize))
			}
			digest := hashBytes(normalized)
			if existing := lib.hashes[digest]; existing == "" {
				index.owners[digest] = append(index.owners[digest], id)
				lib.hashes[digest] = path
			} else if path < existing {
				lib.hashes[digest] = path
			}
			group := lib.namespaces[ns]
			if group == nil {
				group = &dependencyNamespace{names: map[string]bool{}, sections: map[string]bool{}}
				lib.namespaces[ns] = group
				index.namespaces[ns]++
			}
			group.names[name] = true
			for line := range strings.Lines(string(data)) {
				if !strings.HasPrefix(strings.TrimSpace(line), "[") {
					continue
				}
				if section, ok := iniSectionName(modini.Code(line)); ok {
					section = strings.ToLower(section)
					group.sections[section] = true
					group.hasEntry = group.hasEntry || dependencyEntryPoint(section)
				}
			}
		}
		index.libraries[id] = lib
	}
	for id, lib := range index.libraries {
		// An ID is a settings key. Only use a matching namespace as a hint to distinguish helpers.
		matched := false
		named := 0
		for ns, group := range lib.namespaces {
			if ns != "" {
				named++
			}
			group.primary = index.namespaces[ns] == 1 && (ns == id || strings.HasSuffix(ns, `\`+id))
			matched = matched || group.primary
		}
		if !matched {
			for ns, group := range lib.namespaces {
				if ns == "" {
					group.primary = named == 0
					continue
				}
				group.primary = index.namespaces[ns] == 1 && (named == 1 || group.hasEntry)
			}
		}
	}
	for _, ids := range index.owners {
		slices.Sort(ids)
	}
	return index, nil
}

func scanDependencies(ctx context.Context, folder string, index dependencyIndex) (dependencyScan, error) {
	scan := dependencyScan{index: index, providers: map[string][]string{}}
	root := filepath.Join(folder, "Mods")
	release, err := diskio.AcquireDir(ctx, root)
	if err != nil {
		return scan, err
	}
	defer release()
	ini, err := os.ReadFile(filepath.Join(folder, "d3dx.ini"))
	if err != nil {
		return scan, err
	}
	scan.patterns = iniOptimizerExclusions(ini)
	err = optimizer.WalkINI(ctx, root, scan.patterns, func(path string, info fs.FileInfo) error {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		ns, first, err := dependencyHeader(f)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if index.namespaces[ns] == 0 || ns == "" && (first == "" || info.Size() > index.anonymousMaxSize[first]) {
			return nil
		}
		if info.Size() > 16<<20 {
			return fmt.Errorf("oversize dependency INI %q", path)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		scan.providers[ns] = append(scan.providers[ns], rel)
		return nil
	})
	return scan, err
}

func (s dependencyScan) prompts(
	ctx context.Context,
	root *installRoot,
	packages []DependencyPackage,
) ([]DependencyPrompt, error) {
	release, err := diskio.AcquireDir(ctx, root.path)
	if err != nil {
		return nil, err
	}
	defer release()
	var prompts []DependencyPrompt
	for _, p := range packages {
		matches, err := s.copies(root, p.ID, nil)
		if err != nil {
			return nil, err
		}
		if len(matches.locations) > 0 {
			prompts = append(prompts, DependencyPrompt{p.ID, p.Name, matches.locations})
		}
	}
	return prompts, nil
}

type dependencyMatches struct {
	locations []string
	inis      map[string][]dependencyINI
	shared    map[string][]string
	blocked   string
}

type dependencyINI struct {
	path, hash string
}

func (m dependencyMatches) paths() []string {
	return slices.Sorted(maps.Keys(m.inis))
}

func (s dependencyScan) copies(root *installRoot, id string, keepDirs map[string]bool) (dependencyMatches, error) {
	lib := s.index.libraries[id]
	var candidates []string
	for ns := range lib.namespaces {
		candidates = append(candidates, s.providers[ns]...)
	}
	slices.Sort(candidates)
	dirs := map[string]map[string]dependencyINI{}
	anonymous := map[string]bool{}
	primary := map[string]bool{}
	result := dependencyMatches{inis: map[string][]dependencyINI{}}
	for _, rel := range candidates {
		data, snapshot, err := root.readFile(rel)
		if errors.Is(err, errInstallReparsePoint) {
			return dependencyMatches{blocked: rel}, nil
		}
		if err != nil {
			return result, err
		}
		ns, _, err := dependencyHeader(bytes.NewReader(data))
		if err != nil {
			return result, err
		}
		group := lib.namespaces[ns]
		if group == nil {
			return dependencyMatches{blocked: rel}, nil
		}
		dir, name := filepath.Dir(rel), filepath.Base(rel)
		digest := hashBytes(normalizedDependencyINI(data))
		if lib.hashes[digest] == "" {
			if ns == "" || !group.primary && !group.names[strings.ToLower(name)] {
				continue
			}
			if !group.primary || !group.matchesSections(data) {
				return dependencyMatches{blocked: rel}, nil
			}
		}
		if owners := s.index.owners[digest]; len(owners) > 1 {
			if result.shared == nil {
				result.shared = map[string][]string{}
			}
			result.shared[rel] = owners
		} else if group.primary {
			primary[dir] = true
			if dir == "." {
				result.locations = append(result.locations, rel)
			}
		}
		if dirs[dir] == nil {
			dirs[dir] = map[string]dependencyINI{}
		}
		dirs[dir][name] = dependencyINI{rel, snapshot.hash}
		if ns == "" {
			anonymous[rel] = true
		}
	}
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		matches := dirs[dir]
		if dir != "." && primary[dir] {
			result.locations = append(result.locations, dir)
		}
		standalone := dir != "." && primary[dir] && !keepDirs[platform.PathFoldKey(dir)]
		if standalone {
			err := root.withDirectory(dir, false, 0, func(parent *os.Root) error {
				entries, err := fs.ReadDir(parent.FS(), ".")
				if err != nil {
					return err
				}
				for _, entry := range entries {
					name := entry.Name()
					shared := result.shared[filepath.Join(dir, name)] != nil
					_, matched := matches[name]
					if shared || !matched && !optimizer.ExcludedININame(name, s.patterns) && !lib.isAsset(entry) {
						standalone = false
						break
					}
				}
				return nil
			})
			if err != nil {
				return result, err
			}
		}
		if standalone {
			result.inis[dir] = slices.Collect(maps.Values(matches))
			continue
		}
		for _, ini := range matches {
			rel := ini.path
			if anonymous[rel] && !primary[dir] {
				// An anonymous companion has no identity outside its library's directory tree.
				ancestor := dir
				for ancestor != "." && !primary[ancestor] {
					ancestor = filepath.Dir(ancestor)
				}
				if ancestor == "." {
					continue
				}
			}
			result.inis[rel] = []dependencyINI{ini}
		}
	}
	return result, nil
}

func (lib dependencyLibrary) isAsset(entry fs.DirEntry) bool {
	name := strings.ToLower(entry.Name())
	return entry.Type().IsRegular() && (lib.assets[name] || name == "readme.md" || name == "readme.txt")
}

func dependencyEntryPoint(name string) bool {
	return name != "" && name != "present" && name != "constants" && name != "include"
}

// Versions may split a library across INIs and rename shader patterns. Require a
// shared entry point and reject unknown overrides that may belong to a character.
func (group dependencyNamespace) matchesSections(data []byte) bool {
	identified := false
	for line := range strings.Lines(string(data)) {
		if !strings.HasPrefix(strings.TrimSpace(line), "[") {
			continue
		}
		section, ok := iniSectionName(modini.Code(line))
		if !ok {
			return false
		}
		name := strings.ToLower(section)
		shader := strings.HasPrefix(name, "shaderregex") || strings.HasPrefix(name, "fingerprintregex")
		if !group.sections[name] {
			if shader {
				continue
			}
			return false
		}
		if dependencyEntryPoint(name) {
			identified = true
		}
	}
	return identified
}
