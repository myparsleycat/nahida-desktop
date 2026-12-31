package togglepersist

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modini"
)

func (e *persistEngine) saveViewerValues(
	importer persistImporter,
	path string,
	written persistWrite,
	updates map[string]string,
) error {
	keys := userKeys(importer.Folder, path, written.doc)
	userPath := filepath.Join(importer.Folder, "d3dx_user.ini")
	user, userInfo, err := readPersistINI(userPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	doc := modini.Parse(user)
	saved := parseD3dxUserINI(doc, userInfo)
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
	if _, err := writeUserINI(userPath, doc, userInfo, values); err != nil {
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
	return writeUserINI(path, modini.Parse(raw), info, values)
}

func writeUserINI(path string, doc *modini.Document, info os.FileInfo, values map[string]string) (int, error) {
	changed := 0
	for index, line := range constantEntries(doc) {
		if !strings.HasPrefix(line.Key, "$") {
			continue
		}
		next, ok := values[strings.ToLower(line.Key)]
		if !ok || line.Value == strings.TrimSpace(next) {
			continue
		}
		doc.SetLine(index, modini.LineIndent(doc.Lines[index])+line.Key+" = "+strings.TrimSpace(next))
		changed++
	}
	if changed == 0 {
		return 0, nil
	}

	if _, err := replacePersistINI(path, doc, info); err != nil {
		return 0, infra.AnnotateError(err, infra.Diagnostic{
			Stage:  "user-ini",
			Fields: map[string]any{"userIniPath": path, "entries": changed},
		})
	}
	return changed, nil
}

// A variable can be saved under both its declared namespace and its path.
// 3DMigoto runs [Constants] in order, so the later assignment wins.
func (saved parsedD3dx) lastValue(keys []string) (string, bool) {
	var last savedAssignment
	for _, key := range keys {
		if entry := saved.values[key]; entry.Position > last.Position {
			last = entry
		}
	}
	return last.Value, last.Position != 0
}
