package togglepersist

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

var persistDeclarationRE = regexp.MustCompile(
	`(?i)^(?:global\s+(persist?)|persist\s+global)\s+\$([^\s=\\]+)(?:\s*=\s*(.*))?$`,
)

var errPersistTargetChanged = errors.New("persist target changed before write")

type PersistModelViewerResult struct {
	UpdatedVariables  []string `json:"updatedVariables"`
	RepairedVariables []string `json:"repairedVariables"`
}

func (t *Service) PersistModelViewerToggleState(
	iniPath string,
	state map[string]any,
) (PersistModelViewerResult, error) {
	t.persistMu.Lock()
	defer t.persistMu.Unlock()
	return t.persist.PersistStateToINI(iniPath, state)
}

func (t *Service) GetPersistLogs() []string {
	return t.persist.GetLogs()
}

func (t *Service) StartPersistWatcher(ctx context.Context) error {
	t.watchMu.Lock()
	defer t.watchMu.Unlock()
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
	t.watchMu.Lock()
	defer t.watchMu.Unlock()
	t.persist.Stop()
	return true
}

// SuspendImporterWatcher drains persist writes and prevents watcher restarts during importer maintenance.
func (t *Service) SuspendImporterWatcher(ctx context.Context) (func() error, error) {
	t.watchMu.Lock()
	if err := ctx.Err(); err != nil {
		t.watchMu.Unlock()
		return nil, err
	}
	t.persist.Stop()
	t.persistMu.Lock()
	return func() error {
		defer t.watchMu.Unlock()
		defer t.persistMu.Unlock()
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

func applyPersistUpdates(iniPath string, updates map[string]string) ([]string, []string, error) {
	return applyPersistUpdatesChecked(iniPath, updates, nil, true)
}

// With repairSpelling, "global persis $x" becomes "global persist $x". 3DMigoto rejects the misspelling, leaving $x
// undeclared and the mod's toggles dead in game. Only an explicit save may repair it, because declaring those
// variables changes how the mod behaves in game. The background watcher must not.
func applyPersistUpdatesChecked(
	iniPath string,
	updates map[string]string,
	expected *persistTarget,
	repairSpelling bool,
) (changed, repaired []string, returnErr error) {
	raw, info, err := readPersistINI(iniPath)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("target INI path is not a regular file")
	}
	content := string(raw)
	if expected != nil && (!os.SameFile(info, expected.info) || !info.ModTime().Equal(expected.info.ModTime()) ||
		fingerprintTogglePersistINI(content) != expected.fingerprint) {
		return nil, nil, errPersistTargetChanged
	}
	declared := map[string]bool{}
	targets, _ := parsePersistTargets(content, "")
	for _, target := range targets {
		declared[strings.ToLower(target.varName)] = true
	}
	lineEnding := "\n"
	if strings.Contains(content, "\r\n") {
		lineEnding = "\r\n"
	}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	inConstants := false
	changed, repaired = []string{}, []string{}
	for index, line := range lines {
		trimmed := strings.TrimSpace(strings.TrimPrefix(line, "\uFEFF"))
		if strings.HasPrefix(trimmed, "[") {
			inConstants = strings.EqualFold(trimmed, "[Constants]")
			continue
		}
		if !inConstants {
			continue
		}
		match := persistDeclarationRE.FindStringSubmatch(trimmed)
		if match == nil {
			continue
		}
		name := strings.TrimSpace(match[2])
		key := strings.ToLower(name)
		misspelled := strings.EqualFold(match[1], "persis")
		if misspelled {
			// Repairing a name that is already declared would make 3DMigoto report a redeclaration.
			if !repairSpelling || declared[key] {
				continue
			}
			declared[key] = true
		}
		value := strings.TrimSpace(match[3])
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
		lines[index] = "global persist $" + name
		if value != "" {
			lines[index] += " = " + value
		}
	}
	if len(changed) == 0 && len(repaired) == 0 {
		return changed, repaired, nil
	}
	tempPath := filepath.Join(
		filepath.Dir(iniPath),
		fmt.Sprintf(".%s.%d.%d.tmp", filepath.Base(iniPath), os.Getpid(), time.Now().UnixNano()),
	)
	if err := os.WriteFile(tempPath, []byte(strings.Join(lines, lineEnding)), info.Mode().Perm()); err != nil {
		return nil, nil, err
	}
	defer func() {
		cleanupErr := os.Remove(tempPath)
		if !errors.Is(cleanupErr, os.ErrNotExist) {
			returnErr = infra.WithCause(returnErr, infra.AnnotateError(cleanupErr, infra.Diagnostic{Stage: "cleanup"}))
		}
	}()
	if expected != nil {
		current, err := os.Stat(iniPath)
		if err != nil {
			return nil, nil, err
		}
		if !os.SameFile(current, info) || !current.ModTime().Equal(info.ModTime()) {
			return nil, nil, errPersistTargetChanged
		}
	}
	if err := platform.ReplaceAtomic(tempPath, iniPath); err != nil {
		return nil, nil, err
	}
	return changed, repaired, nil
}
