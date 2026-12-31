package mod

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"hash"
	"hash/fnv"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod/appliedtool"
	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/nzst"
	"nahida.live/desktop/internal/platform"
)

var mediaExtensions = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
	".bmp": true, ".avif": true, ".avifs": true, ".mp4": true, ".webm": true,
	".avi": true, ".mkv": true, ".mov": true, ".ogg": true,
}

// Electron's native ordinary-mod scanner excludes OGG even though its NTE
// TypeScript preview finder and paste-preview flow accept it.
var scannerMediaExtensions = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
	".bmp": true, ".avif": true, ".avifs": true, ".mp4": true, ".webm": true,
	".avi": true, ".mkv": true, ".mov": true,
}

var excludedPreviewFragments = []string{"normal", "light", "material", "diffuse"}

type walkedMod struct {
	info     *ModInfo
	iniPaths []string
}

func listGroups(root string, fallback bool, reports ...func(error)) []FolderGroup {
	return listGroupsWhere(root, fallback, nil, reports...)
}

// listGroupsWhere skips the folders keep rejects before any of their contents are read. A nil keep lists them all.
func listGroupsWhere(root string, fallback bool, keep func(name string) bool, reports ...func(error)) []FolderGroup {
	entries, err := os.ReadDir(root)
	if err != nil {
		reportScanFailure(err, reports)
		return []FolderGroup{}
	}
	siblings := modname.EntrySiblings(entries)
	groups := make([]FolderGroup, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || (keep != nil && !keep(entry.Name())) {
			continue
		}
		path := filepath.Join(root, entry.Name())
		count, enabled := countChildMods(path, reports...)
		preview := findPreview(path, fallback, reports...)
		groups = append(groups, FolderGroup{
			Name:            siblings.Display(entry.Name()),
			Path:            path,
			IsEnabled:       !isDisabled(entry.Name()),
			Mods:            []ModInfo{},
			Preview:         preview,
			PreviewVersion:  previewFileVersion(preview, reports...),
			ModCount:        count,
			EnabledModCount: enabled,
		})
	}
	// Names without the DISABLED prefix can tie, so a stable sort keeps the directory order for them.
	sort.SliceStable(groups, func(i, j int) bool { return naturalLess(groups[i].Name, groups[j].Name) })
	return groups
}

func countChildMods(root string, reports ...func(error)) (int, int) {
	entries, err := os.ReadDir(root)
	if err != nil {
		reportScanFailure(err, reports)
		return 0, 0
	}
	total, enabled := 0, 0
	for _, entry := range entries {
		if !entry.IsDir() || !hasModContent(filepath.Join(root, entry.Name()), reports...) {
			continue
		}
		total++
		if !isDisabled(entry.Name()) {
			enabled++
		}
	}
	return total, enabled
}

// hasModContent ignores folder metadata when deciding whether a directory contains a mod.
func hasModContent(root string, reports ...func(error)) bool {
	found := false
	_ = filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			reportScanFailure(err, reports)
			return err
		}
		if entry.Type().IsRegular() && !strings.EqualFold(entry.Name(), "nhd.json") &&
			!strings.EqualFold(entry.Name(), legacyToggleLockFile) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

func scanWorkers() int {
	workers := runtime.GOMAXPROCS(0)
	if workers < 1 {
		return 1
	}
	return workers
}

// holdScanDisk takes a disk slot for one leaf scan of dir. The functions run by
// mapParallel nest, so each takes the slot around its own file work and never
// around a call that takes one again.
func holdScanDisk(dir string) func() {
	// A background context never fails the wait.
	release, _ := diskio.AcquireDir(context.Background(), dir)
	return release
}

func mapParallel[T, R any](items []T, fn func(T) R) []R {
	out := make([]R, len(items))
	if len(items) == 0 {
		return out
	}
	workers := scanWorkers()
	if workers > len(items) {
		workers = len(items)
	}
	indexes := make(chan int)
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for i := range indexes {
				out[i] = fn(items[i])
			}
		}()
	}
	for i := range items {
		indexes <- i
	}
	close(indexes)
	wg.Wait()
	return out
}

func scanGroup(groupPath string, reports ...func(error)) FolderGroup {
	groupPath = filepath.Clean(groupPath)
	result := FolderGroup{
		Name: modname.DisplayName(groupPath), Path: groupPath, IsEnabled: !isDisabled(filepath.Base(groupPath)),
		Mods: []ModInfo{},
	}
	entries, err := os.ReadDir(groupPath)
	if err != nil {
		reportScanFailure(err, reports)
		return result
	}
	modDirs := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			modDirs = append(modDirs, filepath.Join(groupPath, entry.Name()))
		}
	}

	// The group's own preview comes from GetCharacters and GetSubGroups; a mod listing leaves it empty.
	siblings := modname.EntrySiblings(entries)
	walked := mapParallel(modDirs, func(modPath string) *walkedMod {
		return walkMod(groupPath, modPath, siblings.Display(filepath.Base(modPath)), reports...)
	})

	result.Mods = collectWalkedMods(walked, reports...)
	result.ModCount = len(result.Mods)
	for _, info := range result.Mods {
		if info.IsEnabled {
			result.EnabledModCount++
		}
	}
	return result
}

func scanGroupLight(groupPath string, reports ...func(error)) FolderGroup {
	groupPath = filepath.Clean(groupPath)
	result := FolderGroup{
		Name: modname.DisplayName(groupPath), Path: groupPath, IsEnabled: !isDisabled(filepath.Base(groupPath)),
		Mods: []ModInfo{},
	}
	entries, err := os.ReadDir(groupPath)
	if err != nil {
		reportScanFailure(err, reports)
		return result
	}
	modDirs := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			modDirs = append(modDirs, filepath.Join(groupPath, entry.Name()))
		}
	}

	siblings := modname.EntrySiblings(entries)
	scanned := mapParallel(modDirs, func(modPath string) *ModInfo {
		return scanModLight(groupPath, modPath, siblings.Display(filepath.Base(modPath)), reports...)
	})
	mods := make([]ModInfo, 0, len(scanned))
	for _, info := range scanned {
		if info != nil {
			mods = append(mods, *info)
		}
	}
	sort.SliceStable(mods, func(i, j int) bool {
		return naturalLess(mods[i].Name, mods[j].Name)
	})
	result.Mods = mods
	result.ModCount = len(result.Mods)
	for _, info := range result.Mods {
		if info.IsEnabled {
			result.EnabledModCount++
		}
	}
	return result
}

// displayName is the folder name shown to the user, which depends on the other folders of groupPath.
func scanModLight(groupPath, modPath, displayName string, reports ...func(error)) *ModInfo {
	defer holdScanDisk(modPath)()
	if !hasModContent(modPath, reports...) {
		return nil
	}
	name := filepath.Base(modPath)
	buckets, images := scanPreviewWalk(modPath, previewSearchDepth, scannerMediaExtensions, true, reports...)
	info := &ModInfo{
		ID: stableID(groupPath, modPath), Name: displayName, Path: modPath,
		IsEnabled: !isDisabled(name), Inis: []IniResult{},
	}
	info.Preview = buckets.bestPath()
	info.PreviewImages = sortedPreviewImages(images)
	raw := readScanMetadata(modPath, reports...)
	applyDefaultPreview(info, modPath, raw, reports...)
	// The full scan that follows reports a version it cannot read.
	info.PreviewVersion = previewFileVersion(info.Preview)
	applyAppliedTools(info, modPath, raw, reports...)
	return info
}

func applyAppliedTools(info *ModInfo, modPath string, raw []byte, reports ...func(error)) {
	tools, err := appliedtool.Detect(modPath, raw)
	reportScanFailure(err, reports)
	info.AppliedTools = tools
}

// displayName is the folder name shown to the user, which depends on the other folders of groupPath.
func walkMod(groupPath, modPath, displayName string, reports ...func(error)) *walkedMod {
	defer holdScanDisk(modPath)()
	name := filepath.Base(modPath)
	info := &ModInfo{
		ID: stableID(groupPath, modPath), Name: displayName, Path: modPath,
		IsEnabled: !isDisabled(name), Inis: []IniResult{},
	}
	iniPaths := []string{}
	found := false
	var buckets previewBuckets
	var images []previewCandidate
	signature := fnv.New64a()
	var signatureBuffer []byte
	signatureRoot := filepath.Clean(modPath)
	_ = filepath.WalkDir(modPath, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			reportScanFailure(err, reports)
			return fs.SkipDir
		}
		if !entry.Type().IsRegular() || strings.EqualFold(entry.Name(), legacyToggleLockFile) {
			return nil
		}

		// Metadata still contributes to size and mtime, but cannot make an empty folder a mod.
		if !strings.EqualFold(entry.Name(), "nhd.json") {
			found = true
		}
		metadata, statErr := entry.Info()
		reportScanFailure(statErr, reports)
		if statErr == nil {
			info.Size += float64(metadata.Size())
			if mtime := fileMtimeMS(metadata); mtime > info.Mtime {
				info.Mtime = mtime
			}
			signatureBuffer = writeSignatureEntry(signature, signatureBuffer, signatureRoot, path, metadata)
		}
		name, compressed := nzst.OriginalName(entry.Name())
		if compressed && strings.EqualFold(filepath.Ext(name), ".ini") && !isDisabled(name) {
			info.HasCompressedINI = true
		}
		if strings.EqualFold(filepath.Ext(path), ".ini") &&
			!strings.HasPrefix(strings.ToLower(entry.Name()), "disabled") {
			iniPaths = append(iniPaths, path)
		} else if candidate := buckets.consider(modPath, path, entry.Name(), scannerMediaExtensions); candidate != nil &&
			previewImagePath(path) {
			images = append(images, *candidate)
		}
		return nil
	})
	if !found {
		return nil
	}
	if info.Mtime == 0 {
		if metadata, err := os.Stat(modPath); err == nil {
			info.Mtime = fileMtimeMS(metadata)
		}
	}
	info.Signature = strconv.FormatUint(signature.Sum64(), 16)
	info.Preview = buckets.bestPath()
	info.PreviewImages = sortedPreviewImages(images)
	raw := readScanMetadata(modPath, reports...)
	applyDefaultPreview(info, modPath, raw, reports...)
	if raw != nil {
		_, choices, err := decodeMetadataTextureChoices(raw)
		if err != nil {
			reportScanFailure(fmt.Errorf("decode texture choices for %s: %w", modPath, err), reports)
		} else if len(choices) > 0 {
			info.ViewerTextureChoices = choices
		}
	}
	info.PreviewVersion = previewFileVersion(info.Preview, reports...)
	applyAppliedTools(info, modPath, raw, reports...)
	return &walkedMod{info: info, iniPaths: iniPaths}
}

// PreviewVersion is the PreviewVersion a scan gives a mod whose preview is path.
func PreviewVersion(path string, reports ...func(error)) string {
	return previewFileVersion(&path, reports...)
}

func previewFileVersion(preview *string, reports ...func(error)) string {
	if preview == nil {
		return ""
	}
	file, err := os.Open(*preview)
	if err != nil {
		reportScanFailure(err, reports)
		return ""
	}
	defer func() { reportScanFailure(file.Close(), reports) }()
	metadata, err := file.Stat()
	if err != nil {
		reportScanFailure(err, reports)
		return ""
	}
	identity, err := platform.FileIdentity(file)
	if err != nil {
		reportScanFailure(&os.PathError{Op: "identify", Path: *preview, Err: err}, reports)
		return ""
	}
	return identity + ":" + strconv.FormatInt(metadata.Size(), 10) + ":" +
		strconv.FormatInt(metadata.ModTime().UnixNano(), 10)
}

// root must be cleaned: WalkDir joins child paths with filepath.Join, which cleans the root it was given.
func writeSignatureEntry(signature hash.Hash, buffer []byte, root, path string, metadata fs.FileInfo) []byte {
	buffer = append(buffer[:0], strings.TrimPrefix(path, root)...)
	buffer = append(buffer, 0)
	buffer = strconv.AppendInt(buffer, metadata.Size(), 10)
	buffer = append(buffer, 0)
	buffer = strconv.AppendInt(buffer, metadata.ModTime().UnixNano(), 10)
	buffer = append(buffer, 0)
	_, _ = signature.Write(buffer)
	return buffer
}

func scanMod(groupPath, modPath string, reports ...func(error)) *ModInfo {
	walked := walkMod(groupPath, modPath, modname.DisplayName(modPath), reports...)
	if walked == nil {
		return nil
	}
	walked.info.Inis = parseAndSortINIs(walked.iniPaths, reports...)
	return walked.info
}

func collectWalkedMods(walked []*walkedMod, reports ...func(error)) []ModInfo {
	items := make([]*walkedMod, 0, len(walked))
	for _, item := range walked {
		if item == nil || item.info == nil {
			continue
		}
		items = append(items, item)
	}
	parsed := mapParallel(items, func(item *walkedMod) *ModInfo {
		item.info.Inis = parseAndSortINIs(item.iniPaths, reports...)
		return item.info
	})
	mods := make([]ModInfo, 0, len(parsed))
	for _, info := range parsed {
		if info != nil {
			mods = append(mods, *info)
		}
	}
	sort.SliceStable(mods, func(i, j int) bool {
		return naturalLess(mods[i].Name, mods[j].Name)
	})
	return mods
}

func parseAndSortINIs(paths []string, reports ...func(error)) []IniResult {
	inis := make([]IniResult, len(paths))
	for i, path := range paths {
		inis[i] = parseINI(path, reports...)
	}
	return sortINIs(inis)
}

func sortINIs(inis []IniResult) []IniResult {
	sort.Slice(inis, func(i, j int) bool {
		if inis[i].HasToggleKey != inis[j].HasToggleKey {
			return inis[i].HasToggleKey
		}
		return naturalLess(inis[i].Name, inis[j].Name)
	})
	return inis
}

func parseINI(path string, reports ...func(error)) IniResult {
	result := IniResult{Name: filepath.Base(path), Path: path, ToggleKeys: []ToggleKey{}}
	defer holdScanDisk(filepath.Dir(path))()
	file, err := os.Open(path)
	if err != nil {
		reportScanFailure(err, reports)
		return result
	}
	defer func() { _ = file.Close() }()
	section := ""
	values := map[string]string{}
	flush := func() {
		if key := sectionToggle(section, filepath.Base(path), values); key != nil {
			result.ToggleKeys = append(result.ToggleKeys, *key)
			if key.Key != nil {
				result.HasToggleKey = true
			}
		}
		values = map[string]string{}
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 4*1024), 1024*1024)
	first := true
	for scanner.Scan() {
		line := scanner.Text()
		if first {
			line = strings.TrimPrefix(line, "\ufeff")
			first = false
		}
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			flush()
			section = line[1 : len(line)-1]
			continue
		}
		if strings.IndexByte(line, '\\') >= 0 {
			result.references |= referencedLibraries(strings.ToLower(modini.Code(line)))
		}
		if section != "" {
			if at := strings.IndexByte(line, '='); at >= 0 {
				values[strings.ToLower(strings.TrimSpace(line[:at]))] = strings.TrimSpace(line[at+1:])
			}
		} else if namespace, ok := modini.Namespace(line); ok {
			result.declares |= declaredLibrary(namespace)
		}
	}
	reportScanFailure(
		infra.AnnotateError(scanner.Err(), infra.Diagnostic{Stage: "read-ini", Fields: map[string]any{"path": path}}),
		reports,
	)
	flush()
	sort.SliceStable(result.ToggleKeys, func(i, j int) bool {
		return result.ToggleKeys[i].Key != nil && result.ToggleKeys[j].Key == nil
	})
	return result
}

func sectionToggle(section, fileName string, data map[string]string) *ToggleKey {
	if !strings.HasPrefix(strings.ToLower(section), "key") {
		return nil
	}
	typeValue := optionalMapValue(data, "type")
	isHold := typeValue != nil && strings.EqualFold(*typeValue, "hold")
	variables := make([]string, 0)
	for key := range data {
		if strings.HasPrefix(key, "$") {
			variables = append(variables, key)
		}
	}
	sort.Strings(variables)
	for _, variable := range variables {
		parts := strings.Split(data[variable], ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		if len(parts) < 2 && !isHold {
			continue
		}
		current := ""
		if len(parts) > 0 {
			current = parts[0]
		}
		return &ToggleKey{
			SectionName: section, IniFileName: fileName, Key: optionalMapValue(data, "key"),
			Back: optionalMapValue(data, "back"), Type: typeValue, Variable: variable,
			Values: parts, CurrentValue: lo.ToPtr(current),
		}
	}
	return nil
}

func optionalMapValue(data map[string]string, key string) *string {
	value := strings.TrimSpace(data[key])
	if value == "" {
		return nil
	}
	return lo.ToPtr(value)
}

func reportScanFailure(err error, reports []func(error)) {
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return
	}
	for _, report := range reports {
		if report != nil {
			report(err)
		}
	}
}
