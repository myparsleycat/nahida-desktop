package togglepersist

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"nahida.live/desktop/internal/infra"
)

func (e *persistEngine) saveViewerValues(
	importer persistImporter,
	path string,
	written persistWrite,
	updates map[string]string,
) error {
	keys := userKeys(importer.Folder, path, written.content)
	userPath := filepath.Join(importer.Folder, "d3dx_user.ini")
	user, userInfo, err := readPersistINI(userPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	saved := parseD3dxUserINI(string(user), userInfo)
	values := make(map[string]string)
	for name, value := range updates {
		if parseFiniteNumber(value) == nil {
			continue
		}
		for _, key := range keys[name] {
			if _, ok := saved.values[key]; ok {
				values[key] = strings.TrimSpace(value)
			}
		}
	}
	if len(values) == 0 {
		return nil
	}

	// A namespace or a path alias may belong to several installed copies.
	index, err := indexPersistTargets(context.Background(), importer.Folder)
	if err != nil {
		return err
	}
	for key := range values {
		target, err := index.resolve(key)
		if err != nil || target == nil || !sameFileRevision(written.info, target.info) {
			delete(values, key)
		}
	}
	guard, err := openPersistRevision(path, written.info)
	if err != nil {
		return err
	}
	defer func() { _ = guard.Close() }()
	if _, err := writeUserINI(userPath, user, userInfo, values); err != nil {
		return err
	}
	cached := e.cached[importer]
	for key, value := range values {
		target := index[key][0]
		delete(e.pendingTargets[fileKey(target.iniPath)], strings.ToLower(target.varName))
		entry := saved.values[key]
		entry.Value = value
		cached[key] = entry
	}
	return nil
}

// updateUserINI sets the [Constants] entries d3dx_user.ini already has for the lowercase keys in values and
// reports how many lines changed. It never adds an entry: without one, 3DMigoto keeps the value the mod INI
// declares, which the caller writes first. Every other byte of the file is kept.
func updateUserINI(path string, values map[string]string) (int, error) {
	if len(values) == 0 {
		return 0, nil
	}
	raw, info, err := readPersistINI(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return writeUserINI(path, raw, info, values)
}

func writeUserINI(path string, raw []byte, info os.FileInfo, values map[string]string) (int, error) {
	content := string(raw)
	lineEnding := "\n"
	if strings.Contains(content, "\r\n") {
		lineEnding = "\r\n"
	}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	inConstants := false
	changed := 0
	for index, line := range lines {
		trimmed := strings.TrimSpace(strings.TrimPrefix(line, "\uFEFF"))
		if strings.HasPrefix(trimmed, "[") {
			inConstants = strings.EqualFold(trimmed, "[Constants]")
			continue
		}
		if !inConstants || !strings.HasPrefix(trimmed, "$") {
			continue
		}
		keyPart, current, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		next, ok := values[strings.ToLower(strings.TrimSpace(strings.TrimPrefix(keyPart, "\uFEFF")))]
		if !ok || strings.TrimSpace(current) == strings.TrimSpace(next) {
			continue
		}
		lines[index] = strings.TrimRight(keyPart, " \t") + " = " + strings.TrimSpace(next)
		changed++
	}
	if changed == 0 {
		return 0, nil
	}

	if _, err := replacePersistINI(path, strings.Join(lines, lineEnding), info); err != nil {
		return 0, infra.AnnotateError(err, infra.Diagnostic{
			Stage:  "user-ini",
			Fields: map[string]any{"userIniPath": path, "entries": changed},
		})
	}
	return changed, nil
}

// lastUserValue returns the value of the last [Constants] line in d3dx_user.ini that sets one of the lowercase
// keys. 3DMigoto runs the section top to bottom, so when a variable is saved under both its declared namespace
// and its path, the later line is the one the game ends up with.
func lastUserValue(content string, keys []string) (string, bool) {
	if content == "" || len(keys) == 0 {
		return "", false
	}
	value, found := "", false
	inConstants := false
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(strings.TrimPrefix(line, "\uFEFF"))
		if strings.HasPrefix(trimmed, "[") {
			inConstants = strings.EqualFold(trimmed, "[Constants]")
			continue
		}
		if !inConstants || !strings.HasPrefix(trimmed, "$") {
			continue
		}
		key, current, ok := strings.Cut(trimmed, "=")
		if ok && containsFold(keys, strings.TrimSpace(key)) {
			value, found = strings.TrimSpace(current), true
		}
	}
	return value, found
}

func containsFold(values []string, value string) bool {
	for _, candidate := range values {
		if strings.EqualFold(candidate, value) {
			return true
		}
	}
	return false
}
