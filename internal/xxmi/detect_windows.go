//go:build windows

package xxmi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sys/windows/registry"

	"nahida.live/desktop/internal/diskio"
)

type GameFolderCandidate struct {
	Path    string `json:"path"`
	ExePath string `json:"exePath"`
	ModTime int64  `json:"modTime"`
}

var detectedWindowsPath = regexp.MustCompile(`(?i)[A-Z]:[/\\][^\r\n"']+`)

func (x *XXMI) DetectGameFolders(ctx context.Context, importer string) ([]GameFolderCandidate, error) {
	spec, ok := lookupImporterPackage(importer)
	if !ok {
		return nil, errors.New("unknown XXMI importer")
	}
	paths := make(map[string]struct{})
	add := func(path string) {
		path = filepath.Clean(strings.TrimSpace(strings.ReplaceAll(path, `\\`, `\`)))
		if filepath.IsAbs(path) && filepath.VolumeName(path) != "" && !strings.HasPrefix(path, `\\`) {
			paths[path] = struct{}{}
		}
	}
	registered, err := x.registryGameExecutables(ctx, packageProcessNames(spec))
	if err != nil {
		return nil, err
	}
	for _, executable := range registered {
		add(filepath.Dir(executable))
	}
	appdata := os.Getenv("APPDATA")
	if appdata != "" {
		localLow := filepath.Join(filepath.Dir(appdata), "LocalLow")
		for _, relative := range gameDetectionLogs(importer) {
			readGamePathHints(filepath.Join(localLow, relative), add)
		}
		for _, source := range []struct{ folder, name string }{
			{filepath.Join(appdata, "Cognosphere", "HYP"), "gamedata.dat"},
			{filepath.Join(appdata, "KRLauncher"), "kr_starter_game.json"},
		} {
			_ = filepath.WalkDir(source.folder, func(path string, entry fs.DirEntry, walkErr error) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				if walkErr != nil {
					return walkErr
				}
				if entry == nil {
					return nil
				}
				if entry.Type()&os.ModeSymlink != 0 {
					return nil
				}
				if !entry.IsDir() && entry.Name() == source.name {
					readGamePathHints(path, add)
				}
				return nil
			})
		}
	}
	if importer == "EFMI" {
		add(`C:\Program Files\GRYPHLINK\games\EndField Game`)
		add(`D:\GRYPHLINK\games\EndField Game`)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	results := make([]GameFolderCandidate, 0, len(paths))
	seen := make(map[string]struct{})
	for path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		candidate, err := validateGameFolder(ctx, importer, path, spec)
		if err != nil {
			continue
		}
		id := strings.ToLower(candidate.Path)
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		results = append(results, candidate)
	}
	slices.SortFunc(results, func(a, b GameFolderCandidate) int { return int(b.ModTime - a.ModTime) })
	return results, nil
}

func registryGameExecutablePaths(ctx context.Context, executableNames []string) ([]string, error) {
	var paths []string
	for _, source := range []struct {
		hive registry.Key
		path string
	}{
		{registry.CLASSES_ROOT, `Local Settings\Software\Microsoft\Windows\Shell\MuiCache`},
		{registry.CURRENT_USER, `SOFTWARE\Microsoft\Windows\CurrentVersion\Explorer\FeatureUsage\AppSwitched`},
		{registry.CURRENT_USER, `SOFTWARE\Microsoft\Windows\CurrentVersion\Explorer\FeatureUsage\ShowJumpView`},
	} {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		key, err := registry.OpenKey(source.hive, source.path, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		names, err := key.ReadValueNames(0)
		_ = key.Close()
		if err != nil {
			continue
		}
		for _, name := range names {
			if path := registryGameExecutablePath(name, executableNames); path != "" {
				paths = append(paths, path)
			}
		}
	}
	return paths, ctx.Err()
}

func registryGameExecutablePath(value string, executableNames []string) string {
	path := filepath.Clean(strings.TrimSpace(value))
	if validateLocalFolder("game executable", path, true) != nil {
		return ""
	}
	name := filepath.Base(path)
	for _, executable := range executableNames {
		if strings.EqualFold(name, executable) || strings.EqualFold(name, executable+".FriendlyAppName") ||
			strings.EqualFold(name, executable+".ApplicationCompany") {
			return filepath.Join(filepath.Dir(path), executable)
		}
	}
	return ""
}

func (x *XXMI) ValidateGameFolder(ctx context.Context, importer, path string) (GameFolderCandidate, error) {
	if err := ctx.Err(); err != nil {
		return GameFolderCandidate{}, err
	}
	spec, ok := lookupImporterPackage(importer)
	if !ok {
		return GameFolderCandidate{}, errors.New("unknown XXMI importer")
	}
	return validateGameFolder(ctx, importer, path, spec)
}

func validateGameFolder(
	ctx context.Context,
	importer, path string,
	spec importerPackageSpec,
) (GameFolderCandidate, error) {
	if err := validateLocalFolder("game folder", path, true); err != nil {
		return GameFolderCandidate{}, err
	}
	if importer == "WWMI" {
		var err error
		path, err = normalizeWWGameFolder(ctx, path)
		if err != nil {
			return GameFolderCandidate{}, err
		}
		for _, name := range []string{"Client", "Engine"} {
			info, err := os.Stat(filepath.Join(path, name))
			if err != nil || !info.IsDir() {
				return GameFolderCandidate{}, fmt.Errorf("WWMI game folder is missing %s", name)
			}
		}
		if !fileExists(filepath.Join(path, "Client", "Binaries", "Win64", "Client-Win64-Shipping.exe")) {
			return GameFolderCandidate{}, errors.New("WWMI game folder is missing Client-Win64-Shipping.exe")
		}
	}
	executable := configuredGameExecutable(path, spec.gameExeNames)
	info, err := os.Stat(executable)
	if err != nil || !info.Mode().IsRegular() {
		return GameFolderCandidate{}, fmt.Errorf("game executable for %s was not found", importer)
	}
	return GameFolderCandidate{Path: path, ExePath: executable, ModTime: info.ModTime().Unix()}, nil
}

// storeGameSearchDepth bounds how many folders below a store install the game executable may sit.
const storeGameSearchDepth = 3

// findStoreGameFolder locates the game in a folder reported by a store client, which may put the game's own
// launcher at the top and the game in a subfolder. Like the reference launcher, an executable below the install
// folder is used only when it is the only copy of that name.
func findStoreGameFolder(
	ctx context.Context,
	importer, installDir string,
	spec importerPackageSpec,
) (GameFolderCandidate, error) {
	if err := validateLocalFolder("game folder", installDir, true); err != nil {
		return GameFolderCandidate{}, err
	}
	game, notFound := validateGameFolder(ctx, importer, installDir, spec)
	if notFound == nil {
		return game, nil
	}

	release, err := diskio.AcquireDir(ctx, installDir)
	if err != nil {
		return GameFolderCandidate{}, err
	}
	found := make(map[string][]string)
	err = filepath.WalkDir(installDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if path == installDir {
				return walkErr
			}
			return nil
		}
		if entry.IsDir() {
			if rel, _ := filepath.Rel(installDir, path); rel != "." &&
				strings.Count(rel, string(filepath.Separator)) >= storeGameSearchDepth {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		for _, name := range spec.gameExeNames {
			if strings.EqualFold(entry.Name(), name) {
				found[name] = append(found[name], path)
			}
		}
		return nil
	})
	release()
	if err != nil {
		return GameFolderCandidate{}, err
	}

	for _, name := range spec.gameExeNames {
		switch paths := found[name]; {
		case len(paths) == 1:
			return validateGameFolder(ctx, importer, filepath.Dir(paths[0]), spec)
		case len(paths) > 1:
			return GameFolderCandidate{}, fmt.Errorf("found %d copies of %s below %s", len(paths), name, installDir)
		}
	}
	return GameFolderCandidate{}, notFound
}

func gameDetectionLogs(importer string) []string {
	switch importer {
	case "GIMI":
		return []string{`miHoYo\Genshin Impact\output_log.txt`, `miHoYo\Genshin Impact\output_log.txt.last`}
	case "SRMI":
		return []string{
			`Cognosphere\Star Rail\Player.log`,
			`Cognosphere\Star Rail\Player-prev.log`,
			`Cognosphere\Star Rail\output_log.txt`,
		}
	case "ZZMI":
		return []string{
			`miHoYo\ZenlessZoneZero\Player.log`,
			`miHoYo\ZenlessZoneZero\Player-prev.log`,
			`miHoYo\ZenlessZoneZero\output_log.txt`,
		}
	case "HIMI":
		return []string{`miHoYo\Honkai Impact 3rd\output_log.txt`}
	case "EFMI":
		return []string{`Gryphline\Endfield\Player.log`}
	default:
		return nil
	}
}

func readGamePathHints(path string, add func(string)) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 8<<20 {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	switch filepath.Base(path) {
	case "kr_starter_game.json":
		var launcher struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(data, &launcher) == nil {
			add(launcher.Path)
		}
		return
	case "gamedata.dat":
		var document any
		data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
		if json.Unmarshal(data, &document) == nil {
			addHoYoPlayPathHints(document, add)
			return
		}
	}
	addTextPathHints(string(data), add)
}

func addTextPathHints(text string, add func(string)) {
	for _, match := range detectedWindowsPath.FindAllString(text, -1) {
		candidate := strings.ReplaceAll(match, `\\`, `\`)
		for _, child := range []string{"GenshinImpact_Data", "StarRail_Data", "ZenlessZoneZero_Data", "BH3_Data", "Endfield_Data", "Client"} {
			if index := strings.Index(strings.ToLower(candidate), strings.ToLower(child)); index >= 0 {
				candidate = candidate[:index]
			}
		}
		add(candidate)
	}
}

func addHoYoPlayPathHints(value any, add func(string)) {
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			if path, ok := child.(string); ok &&
				(strings.EqualFold(key, "installPath") || strings.EqualFold(key, "persistentInstallPath")) {
				if strings.TrimSpace(path) != "" {
					add(path)
				}
				continue
			}
			addHoYoPlayPathHints(child, add)
		}
	case []any:
		for _, child := range value {
			addHoYoPlayPathHints(child, add)
		}
	case string:
		addTextPathHints(value, add)
	}
}

func normalizeWWGameFolder(ctx context.Context, path string) (string, error) {
	path = filepath.Clean(path)
	if fileExists(filepath.Join(path, "Wuthering Waves.exe")) {
		return path, nil
	}
	found := ""
	err := filepath.WalkDir(path, func(candidate string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.EqualFold(entry.Name(), "Wuthering Waves.exe") {
			return nil
		}
		found = filepath.Dir(candidate)
		return fs.SkipAll
	})
	if err != nil || found != "" {
		return found, err
	}
	for current := filepath.Dir(path); filepath.IsAbs(current); current = filepath.Dir(current) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if fileExists(filepath.Join(current, "Wuthering Waves.exe")) {
			return current, nil
		}
		if parent := filepath.Dir(current); parent == current {
			break
		}
	}
	return path, nil
}
