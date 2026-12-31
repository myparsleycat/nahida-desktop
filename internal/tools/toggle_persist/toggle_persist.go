package togglepersist

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/platform"
)

var errPersistTargetChanged = errors.New("persist target changed before write")

type PersistModelViewerResult struct {
	UserINISyncFailed bool     `json:"userIniSyncFailed,omitempty"`
	UpdatedVariables  []string `json:"updatedVariables"`
	RepairedVariables []string `json:"repairedVariables"`
}

func (t *Service) PersistModelViewerToggleState(
	iniPath string,
	state map[string]any,
) (PersistModelViewerResult, error) {
	_ = t.persistMu.Acquire(context.Background(), 1)
	defer t.persistMu.Release(1)
	return t.persist.PersistStateToINI(iniPath, state)
}

func (t *Service) GetPersistLogs() []string {
	return t.persist.GetLogs()
}

func (t *Service) StartPersistWatcher(ctx context.Context) error {
	if err := t.watchMu.Acquire(ctx, 1); err != nil {
		return err
	}
	defer t.watchMu.Release(1)
	return t.startPersistWatcher(ctx)
}

func (t *Service) startPersistWatcher(ctx context.Context) error {
	importers, err := t.persistImporters(ctx)
	if err != nil || len(importers) == 0 {
		t.persist.Stop()
		return err
	}
	return t.persist.Start(importers, watchPersistFile)
}

func (t *Service) persistImporters(ctx context.Context) ([]persistImporter, error) {
	getter, ok := t.settings.(interface {
		GetPersistToggles(context.Context) (bool, error)
	})
	if !ok || t.xxmi == nil {
		return nil, nil
	}
	enabled, err := getter.GetPersistToggles(ctx)
	if err != nil || !enabled {
		return nil, err
	}
	importers, err := t.xxmi.GetEnabledImporters(ctx)
	if err != nil {
		return nil, err
	}
	converted := make([]persistImporter, len(importers))
	for i, importer := range importers {
		converted[i] = persistImporter{Key: importer.Key, Folder: importer.ImporterFolder}
	}
	return converted, nil
}

func (t *Service) StopPersistWatcher() bool {
	_ = t.watchMu.Acquire(context.Background(), 1)
	defer t.watchMu.Release(1)
	t.persist.Stop()
	return true
}

// SuspendImporterWatcher drains persist writes and prevents watcher restarts during importer maintenance.
func (t *Service) SuspendImporterWatcher(ctx context.Context) (func() error, error) {
	_ = t.watchMu.Acquire(context.Background(), 1)
	if err := ctx.Err(); err != nil {
		t.watchMu.Release(1)
		return nil, err
	}
	t.persist.Stop()
	_ = t.persistMu.Acquire(context.Background(), 1)
	return func() error {
		defer t.watchMu.Release(1)
		defer t.persistMu.Release(1)
		return t.startPersistWatcher(context.WithoutCancel(ctx))
	}, nil
}

func (t *Service) shutdownPersistWatcher() error {
	t.StopPersistWatcher()
	return nil
}

func persistUpdatesFromState(state map[string]any) map[string]string {
	updates := make(map[string]string, len(state))
	for name, value := range state {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" {
			continue
		}
		switch typed := value.(type) {
		case string:
			updates[key] = typed
		case float64, float32, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
			updates[key] = fmt.Sprint(typed)
		}
	}
	return updates
}

type persistWrite struct {
	PersistModelViewerResult
	doc  *modini.Document
	info os.FileInfo
}

// With repairSpelling, "global persis $x" becomes "global persist $x". 3DMigoto rejects the misspelling, leaving $x
// undeclared and the mod's toggles dead in game. Only an explicit save may repair it, because declaring those
// variables changes how the mod behaves in game. The background watcher must not.
func applyPersistUpdates(
	iniPath string,
	updates map[string]string,
	expected *persistTarget,
	repairSpelling bool,
) (persistWrite, error) {
	raw, info, err := readPersistINI(iniPath)
	if err != nil {
		return persistWrite{}, err
	}
	if !info.Mode().IsRegular() {
		return persistWrite{}, errors.New("target INI path is not a regular file")
	}
	doc := modini.Parse(raw)
	if expected != nil && (!sameFileRevision(info, expected.info) ||
		fingerprintTogglePersistINI(doc) != expected.fingerprint) {
		return persistWrite{}, errPersistTargetChanged
	}

	declared := map[string]bool{}
	if repairSpelling {
		for _, line := range constantEntries(doc) {
			name, kind := globalDeclaration(line)
			if kind != notDeclared && kind != misspelledPersist {
				declared[strings.ToLower(name)] = true
			}
		}
	}

	changed, repaired := []string{}, []string{}
	for index, line := range constantEntries(doc) {
		name, kind := globalDeclaration(line)
		if kind == notDeclared || kind == globalOnly {
			continue
		}
		key := strings.ToLower(name)
		misspelled := kind == misspelledPersist
		if misspelled {
			// Repairing a name that is already declared would make 3DMigoto report a redeclaration.
			if !repairSpelling || declared[key] {
				continue
			}
			declared[key] = true
		}
		value := line.Value
		next, exists := updates[key]
		valueChanged := exists && value != strings.TrimSpace(next)
		if !valueChanged && !misspelled {
			continue
		}
		if valueChanged {
			value = strings.TrimSpace(next)
			changed = append(changed, name)
		} else {
			repaired = append(repaired, name)
		}
		if kind == globalPersist && line.Kind == modini.Assignment && value != "" {
			doc.SetValue(index, value)
			continue
		}
		declaration := modini.LineIndent(doc.Lines[index]) + "global persist $" + name
		if value != "" {
			declaration += " = " + value
		}
		doc.SetLine(index, declaration)
	}
	result := persistWrite{
		PersistModelViewerResult: PersistModelViewerResult{UpdatedVariables: changed, RepairedVariables: repaired},
		doc:                      doc, info: info,
	}
	if doc.Changed() {
		result.info, err = replacePersistINI(iniPath, doc, info)
		if err != nil {
			return persistWrite{}, err
		}
	}
	return result, nil
}

func sameFileRevision(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
}

func replacePersistINI(path string, doc *modini.Document, source os.FileInfo) (os.FileInfo, error) {
	var staged os.FileInfo
	options := platform.AtomicWriteOptions{
		BeforeReplace: func(temp string) error {
			file, err := os.Open(temp)
			if err != nil {
				return err
			}
			staged, err = file.Stat()
			if err := errors.Join(err, file.Close()); err != nil {
				return err
			}

			// MoveFileEx requires closing the destination before the rename.
			guard, err := openPersistRevision(path, source)
			if err != nil {
				return err
			}
			return guard.Close()
		},
	}
	err := modini.SaveWithOptions(context.Background(), path, doc.Bytes(), source.Mode().Perm(), options)
	return staged, err
}

func openPersistRevision(path string, expected os.FileInfo) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ,
		nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(handle), path)
	current, err := file.Stat()
	if err == nil && !sameFileRevision(current, expected) {
		err = errPersistTargetChanged
	}
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}
