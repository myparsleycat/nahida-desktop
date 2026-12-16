package togglepersist

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/watcher"
)

type persistImporter struct {
	Key    string
	Folder string
}

type persistTimer struct {
	due       int64
	fn        func()
	cancelled bool
	real      *time.Timer
}

type parsedD3dx struct {
	order  []string
	values map[string]savedAssignment
}

type savedAssignment struct {
	Value     string
	Position  int
	ChangedAt time.Time
}

type persistEngine struct {
	appData    *appdata.Store
	mu         sync.Mutex
	workMu     *semaphore.Weighted
	learner    *TogglePersistLearner
	logs       []string
	generation int
	cached     map[persistImporter]map[string]savedAssignment
	revisions  map[string]int
	now        int64
	useFake    bool
	timers     []*persistTimer
	flushDue   map[string]*persistTimer
	// pendingTargets is accessed under workMu, alongside observation and writes.
	pendingTargets map[string]map[string]persistTarget
	unwatch        []func()
	infoFn         func(string)
	errorFn        func(string)
	diagnosticFn   func(error, string)
	emit           func([]string)
}

func newPersistEngine() *persistEngine {
	return &persistEngine{
		workMu:         semaphore.NewWeighted(1),
		learner:        newTogglePersistLearner(),
		cached:         map[persistImporter]map[string]savedAssignment{},
		revisions:      map[string]int{},
		flushDue:       map[string]*persistTimer{},
		pendingTargets: map[string]map[string]persistTarget{},
	}
}

func (e *persistEngine) GetLogs() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string{}, e.logs...)
}

func (e *persistEngine) PersistStateToINI(
	targetINIPath string,
	state map[string]any,
) (PersistModelViewerResult, error) {
	_ = e.workMu.Acquire(context.Background(), 1)
	defer e.workMu.Release(1)
	updates := persistUpdatesFromState(state)
	written, err := applyPersistUpdates(targetINIPath, updates, nil, true)
	if err != nil {
		return PersistModelViewerResult{}, err
	}
	if len(updates) > 0 {
		for importer := range e.cached {
			if !loadedBy(filepath.Join(importer.Folder, "Mods"), targetINIPath) {
				continue
			}
			if err := e.saveViewerValues(importer, targetINIPath, written, updates); err != nil {
				written.UserINISyncFailed = true
				return written.PersistModelViewerResult, infra.AnnotateError(err, infra.Diagnostic{
					Stage: "sync-user-ini",
					Fields: map[string]any{
						"iniPath":      targetINIPath,
						"importer":     importer.Key,
						"importerPath": importer.Folder,
					},
				})
			}
		}
	}
	return written.PersistModelViewerResult, nil
}

func (e *persistEngine) Stop() {
	_ = e.workMu.Acquire(context.Background(), 1)
	for importer, values := range e.cached {
		e.saveHistory(importer, values)
	}
	e.mu.Lock()
	e.generation++
	unwatch := e.unwatch
	e.unwatch = nil
	clear(e.cached)
	e.learner.Clear()
	e.pendingTargets = map[string]map[string]persistTarget{}
	for _, timer := range e.timers {
		timer.cancelled = true
		if timer.real != nil {
			timer.real.Stop()
		}
	}
	e.timers = nil
	for _, timer := range e.flushDue {
		timer.cancelled = true
		if timer.real != nil {
			timer.real.Stop()
		}
	}
	e.flushDue = map[string]*persistTimer{}
	count := len(unwatch)
	e.mu.Unlock()
	e.workMu.Release(1)
	for _, stop := range unwatch {
		stop()
	}
	if count > 0 {
		e.logInfo("Stopped persist watcher (" + strconv.Itoa(count) + ")")
	}
}

func (e *persistEngine) Start(
	importers []persistImporter,
	watch func(path string, onModify func()) (func(), error),
) error {
	e.Stop()
	e.mu.Lock()
	e.generation++
	generation := e.generation
	e.mu.Unlock()
	for _, importer := range importers {
		d3dxPath := filepath.Join(importer.Folder, "d3dx_user.ini")
		raw, info, err := readPersistINI(d3dxPath)
		missing := errors.Is(err, os.ErrNotExist)
		if err != nil && !missing {
			e.logError("Error reading "+d3dxPath+": "+err.Error(), err)
			continue
		}
		values := map[string]savedAssignment{}
		if !missing {
			values = parseD3dxUserINI(string(raw), info).values
			e.restoreHistory(importer, values)
		}
		_ = e.workMu.Acquire(context.Background(), 1)
		e.cached[importer] = values
		e.workMu.Release(1)
		onModify := func() { e.handleD3dxUserINIChange(importer, d3dxPath, generation) }
		stop, err := watch(d3dxPath, onModify)
		if err != nil {
			e.logError("Error watching "+d3dxPath+": "+err.Error(), err)
			continue
		}
		e.mu.Lock()
		e.unwatch = append(e.unwatch, stop)
		e.mu.Unlock()
		// The first save may have landed between the initial read and registration.
		if missing {
			onModify()
		}
		e.logInfo("Started watching " + d3dxPath + " for persist updates")
	}
	return nil
}

func (e *persistEngine) handleD3dxUserINIChange(importer persistImporter, iniPath string, generation int) {
	_ = e.workMu.Acquire(context.Background(), 1)
	defer e.workMu.Release(1)
	if !e.active(generation) {
		return
	}

	raw, info, err := readPersistINI(iniPath)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		e.logError("Error handling d3dx_user.ini change: "+err.Error(), err)
		return
	}
	newParsed := parseD3dxUserINI(string(raw), info)
	previous := e.cached[importer]
	if maps.EqualFunc(previous, newParsed.values, func(a, b savedAssignment) bool {
		return a.Value == b.Value && a.Position == b.Position
	}) {
		return
	}
	index, err := indexPersistTargets(context.Background(), importer.Folder)
	if err != nil {
		e.logError("Error resolving persist targets for "+iniPath+": "+err.Error(), err)
		return
	}
	revision, at := e.nextRevision(importer)
	for path, targets := range e.assignments(index, newParsed, previous) {
		if !slices.ContainsFunc(targets, func(entry persistAssignment) bool { return entry.changed }) {
			continue
		}

		fileKey := fileKey(path)
		pending := e.pendingTargets[fileKey]
		if pending == nil {
			pending = map[string]persistTarget{}
			e.pendingTargets[fileKey] = pending
		}
		for _, old := range pending {
			if !old.sameRevision(targets[0].target) {
				clear(pending)
				break
			}
		}
		e.loadPersistProfile(path, targets[0].target.fingerprint)

		var suppressed []string
		var learned []TogglePersistLearnedVariable
		var due *int64
		for _, entry := range targets {
			target := entry.target
			varKey := strings.ToLower(target.varName)

			// A partial write advances the whole INI's timestamp. Include eligible
			// older declarations before that can hide their saved values from backup.
			_, queued := pending[varKey]
			if !entry.changed && (queued || !entry.needsSync(pending) || e.runtimeVariable(fileKey, varKey)) {
				continue
			}
			pending[varKey] = *target
			result := e.observe(entry, revision, at, false)
			due = result.NextDueAt
			for _, name := range result.NewlySuppressed {
				suppressed = append(suppressed, "$"+name)
			}
			learned = append(learned, result.NewlyLearned...)
		}
		e.scheduleFlush(path, due, generation)
		if len(suppressed) > 0 {
			e.logInfo(
				"Suppressed continuously changing persist variables " + strings.Join(suppressed, ", ") + " in " + path,
			)
		}
		e.savePersistProfile(path, targets[0].target.fingerprint, learned, generation)
	}
	e.cached[importer] = newParsed.values
}

func (e *persistEngine) observe(
	entry persistAssignment,
	revision int,
	at int64,
	applied bool,
) TogglePersistObservationResult {
	e.mu.Lock()
	defer e.mu.Unlock()
	target := entry.target
	e.learner.setTimeDriven(target.iniPath, target.varName, target.timeDriven)
	result := e.learner.Observe(target.iniPath, target.varName, entry.saved.Value, revision, at)
	if applied {
		state := e.learner.files[fileKey(target.iniPath)].variables[strings.ToLower(target.varName)]
		state.pendingValue, state.pendingDueAt = nil, nil
	}
	return result
}

func (e *persistEngine) nextRevision(importer persistImporter) (int, int64) {
	e.mu.Lock()
	e.revisions[importer.Key]++
	revision := e.revisions[importer.Key]
	at := e.nowMsLocked()
	e.mu.Unlock()
	return revision, at
}

func (e *persistEngine) loadPersistProfile(targetINIPath, fingerprint string) {
	e.mu.Lock()
	key := fileKey(targetINIPath)
	if file := e.learner.files[key]; file != nil && file.fingerprint != fingerprint {
		delete(e.learner.files, key)
	}
	e.learner.requireFile(targetINIPath).fingerprint = fingerprint
	e.mu.Unlock()

	profilePath := togglePersistProfilePath(targetINIPath)
	raw, _, err := readPersistINI(profilePath)
	if err != nil {
		return
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		e.logPersistProfileError("load", targetINIPath, profilePath, err)
		return
	}
	profile, err := parseTogglePersistProfile(parsed)
	if err != nil {
		e.logPersistProfileError("load", targetINIPath, profilePath, err)
		return
	}
	base := filepath.Base(targetINIPath)
	var file *TogglePersistProfileFile
	for name, entry := range profile.Files {
		if strings.EqualFold(name, base) {
			copied := entry
			file = &copied
			break
		}
	}
	if file == nil || file.Fingerprint != fingerprint {
		return
	}
	e.mu.Lock()
	e.learner.RegisterLearnedVariables(targetINIPath, file.Variables)
	e.mu.Unlock()
}

func (e *persistEngine) savePersistProfile(
	targetINIPath, fingerprint string,
	variables []TogglePersistLearnedVariable,
	generation int,
) {
	if len(variables) == 0 || !e.active(generation) {
		return
	}
	profilePath := togglePersistProfilePath(targetINIPath)
	profile := createEmptyTogglePersistProfile()
	if raw, err := os.ReadFile(profilePath); err == nil {
		var parsed any
		if json.Unmarshal(raw, &parsed) == nil {
			if loaded, err := parseTogglePersistProfile(parsed); err == nil {
				profile = loaded
			} else {
				e.logPersistProfileError("parse-before-save", targetINIPath, profilePath, err)
			}
		} else {
			e.logPersistProfileError("parse-before-save", targetINIPath, profilePath, err)
		}
	}
	actualFileName := filepath.Base(targetINIPath)
	var existingName string
	for name := range profile.Files {
		if strings.EqualFold(name, actualFileName) {
			existingName = name
			break
		}
	}
	file := TogglePersistProfileFile{Fingerprint: fingerprint, Variables: map[string]TogglePersistLearnedVariable{}}
	if existingName != "" && profile.Files[existingName].Fingerprint == fingerprint {
		file = profile.Files[existingName]
		if file.Variables == nil {
			file.Variables = map[string]TogglePersistLearnedVariable{}
		}
	}
	for _, variable := range variables {
		file.Variables[strings.ToLower(variable.Name)] = variable
	}
	if existingName != "" && existingName != actualFileName {
		delete(profile.Files, existingName)
	}
	profile.Files[actualFileName] = file
	raw, err := json.MarshalIndent(profile, "", "  ")
	if err != nil {
		e.logPersistProfileError("save", targetINIPath, profilePath, err)
		return
	}
	if !e.active(generation) {
		return
	}
	if err := platform.WriteFileAtomic(profilePath, append(raw, '\n'), 0o600); err != nil {
		e.logPersistProfileError("save", targetINIPath, profilePath, err)
	}
}

func (e *persistEngine) scheduleFlush(targetINIPath string, dueAt *int64, generation int) {
	fileKey := strings.ToLower(targetINIPath)
	e.mu.Lock()
	if existing := e.flushDue[fileKey]; existing != nil {
		existing.cancelled = true
		if existing.real != nil {
			existing.real.Stop()
		}
		delete(e.flushDue, fileKey)
	}
	e.mu.Unlock()
	if dueAt == nil || !e.active(generation) {
		return
	}
	delay := *dueAt - e.nowMs()
	if delay < 0 {
		delay = 0
	}
	e.afterFile(fileKey, delay, func() {
		e.mu.Lock()
		delete(e.flushDue, fileKey)
		e.mu.Unlock()
		e.flushReady(targetINIPath, generation)
	})
}

func (e *persistEngine) flushReady(targetINIPath string, generation int) {
	_ = e.workMu.Acquire(context.Background(), 1)
	defer e.workMu.Release(1)

	if !e.active(generation) {
		return
	}

	// A reload may change many INIs at once. Share one fresh ownership index
	// across all files whose quiet windows have ended, rather than scanning the
	// entire importer again for each file's timer.
	paths := []string{targetINIPath}
	e.mu.Lock()
	now := e.nowMsLocked()
	for key, file := range e.learner.files {
		due := nextDueAt(file)
		if key == fileKey(targetINIPath) || due == nil || *due > now {
			continue
		}
		paths = append(paths, key)
	}
	e.mu.Unlock()
	sort.Strings(paths)
	indexes := map[string]persistTargetIndex{}
	for _, path := range paths {
		e.flushReadyFile(path, generation, indexes)
	}
}

func (e *persistEngine) flushReadyFile(
	targetINIPath string,
	generation int,
	indexes map[string]persistTargetIndex,
) {
	if !e.active(generation) {
		return
	}
	e.mu.Lock()
	ready := e.learner.TakeReady(targetINIPath, e.nowMsLocked())
	e.mu.Unlock()
	e.scheduleFlush(targetINIPath, ready.NextDueAt, generation)
	if len(ready.Updates) == 0 {
		return
	}
	updates := map[string]string{}
	pending := e.pendingTargets[fileKey(targetINIPath)]
	var expected *persistTarget
	for _, pair := range ready.Updates {
		target, exists := pending[pair[0]]
		delete(pending, pair[0])
		if !exists {
			continue
		}
		index, exists := indexes[target.importer]
		if !exists {
			var err error
			index, err = indexPersistTargets(context.Background(), target.importer)
			if err != nil {
				e.logError("Error revalidating persist targets for "+targetINIPath+": "+err.Error(), err)
				return
			}
			indexes[target.importer] = index
		}
		current, err := index.resolve(target.key)
		if err != nil {
			e.logError("Skipped queued persist update: "+err.Error(), err)
			continue
		}
		if current == nil || !platform.SamePathFold(current.iniPath, target.iniPath) || !target.sameRevision(current) {
			continue
		}
		updates[pair[0]] = pair[1]
		expected = &target
		targetINIPath = target.iniPath
	}
	if len(updates) == 0 {
		return
	}
	if err := e.writeUpdates(targetINIPath, updates, expected); err != nil {
		// A mod can be renamed or removed during the learner's quiet window.
		// The queued update belongs to the old path and must not interfere with
		// the mod-manager operation or be reported as an actionable failure.
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, errPersistTargetChanged) {
			return
		}
		e.logError("Error updating mod ini "+targetINIPath+": "+err.Error(), err)
	}
}

func (e *persistEngine) writeUpdates(targetINIPath string, updates map[string]string, expected *persistTarget) error {
	written, err := applyPersistUpdates(targetINIPath, updates, expected, false)
	if err != nil {
		return err
	}
	pending := e.pendingTargets[fileKey(targetINIPath)]
	for name := range updates {
		delete(pending, name)
	}
	updated := written.UpdatedVariables
	if len(updated) > 0 && len(pending) > 0 {
		for name, target := range pending {
			if !target.sameRevision(expected) {
				delete(pending, name)
				continue
			}
			target.info = written.info
			pending[name] = target
		}
	}
	if len(updated) == 1 {
		e.logInfo("Updated persist variable $" + updated[0] + " in " + targetINIPath)
	} else if len(updated) > 1 {
		names := make([]string, len(updated))
		for i, name := range updated {
			names[i] = "$" + name
		}
		e.logInfo("Updated persist variables " + strings.Join(names, ", ") + " in " + targetINIPath)
	}
	return nil
}

func (e *persistEngine) active(generation int) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.generation == generation
}

func (e *persistEngine) nowMs() int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.nowMsLocked()
}

func (e *persistEngine) nowMsLocked() int64 {
	if e.useFake {
		return e.now
	}
	return time.Now().UnixMilli()
}

func (e *persistEngine) afterFile(fileKey string, delayMs int64, fn func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.flushDue == nil {
		e.flushDue = map[string]*persistTimer{}
	}
	if e.useFake {
		timer := &persistTimer{due: e.now + delayMs, fn: fn}
		e.timers = append(e.timers, timer)
		e.flushDue[fileKey] = timer
		return
	}
	timer := &persistTimer{fn: fn}
	timer.real = time.AfterFunc(time.Duration(delayMs)*time.Millisecond, func() {
		e.mu.Lock()
		if timer.cancelled {
			e.mu.Unlock()
			return
		}
		e.mu.Unlock()
		fn()
	})
	e.flushDue[fileKey] = timer
}

func (e *persistEngine) useFakeClock() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.useFake = true
	e.now = 0
}

func (e *persistEngine) cachedValue(importer, key string) string {
	_ = e.workMu.Acquire(context.Background(), 1)
	defer e.workMu.Release(1)
	for source, values := range e.cached {
		if source.Key == importer {
			return values[strings.ToLower(key)].Value
		}
	}
	return ""
}

func (e *persistEngine) nextDueAt(targetINIPath string) *int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.learner.GetNextDueAt(targetINIPath)
}

func (e *persistEngine) Advance(ms int64) {
	e.mu.Lock()
	e.now += ms
	now := e.now
	var due []func()
	remaining := e.timers[:0]
	for _, timer := range e.timers {
		if timer.cancelled {
			continue
		}
		if timer.due <= now {
			due = append(due, timer.fn)
			continue
		}
		remaining = append(remaining, timer)
	}
	e.timers = remaining
	e.mu.Unlock()
	for _, fn := range due {
		fn()
	}
}

func (e *persistEngine) logInfo(message string) {
	if e.infoFn != nil {
		e.infoFn(message)
	}
	e.addLog("INFO", message)
}

func (e *persistEngine) logError(message string, causes ...error) {
	if e.diagnosticFn != nil && len(causes) > 0 {
		e.diagnosticFn(errors.Join(causes...), message)
	} else if e.errorFn != nil {
		e.errorFn(message)
	}
	e.addLog("ERROR", message)
}

func (e *persistEngine) logPersistProfileError(stage, targetINIPath, profilePath string, err error) {
	e.logError(
		"Error processing toggle persist profile: stage="+stage+", targetIniPath="+targetINIPath+", profilePath="+profilePath+", error="+err.Error(),
		err,
	)
}

func (e *persistEngine) addLog(level, message string) {
	// Electron formatDate uses date-fns PPpp (locale-dependent). Go uses a
	// fixed en-US-like layout; persist log text is not covered by Electron tests.
	entry := "[" + time.Now().Format("Jan 2, 2006, 3:04:05 PM") + "] [" + level + "] " + message
	e.mu.Lock()
	e.logs = append(e.logs, entry)
	if len(e.logs) > 10 {
		e.logs = e.logs[len(e.logs)-10:]
	}
	logs := append([]string{}, e.logs...)
	emit := e.emit
	e.mu.Unlock()
	if emit != nil {
		emit(logs)
	}
}

func parseD3dxUserINI(content string, info os.FileInfo) parsedD3dx {
	result := parsedD3dx{values: map[string]savedAssignment{}}
	inConstants := false
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(strings.TrimPrefix(line, "\uFEFF"))
		if trimmed == "" || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			inConstants = strings.EqualFold(trimmed, "[Constants]")
			continue
		}
		if !inConstants || !strings.HasPrefix(trimmed, "$") {
			continue
		}
		parts := strings.SplitN(trimmed, "=", 2)
		if len(parts) < 2 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(parts[0]))
		result.order = append(result.order, key)
		result.values[key] = savedAssignment{
			Value:     strings.TrimSpace(parts[1]),
			Position:  len(result.order),
			ChangedAt: info.ModTime(),
		}
	}
	return result
}

func watchPersistFile(path string, onModify func()) (func(), error) {
	// A backup can consume a save before the debounced event. Only the engine's
	// cache sees that intermediate value if the next save reverts it.
	service, err := watcher.WatchFile(path, watcher.FileConfig{
		Ops:          watcher.Create | watcher.Write | watcher.Rename,
		SettleDelay:  200 * time.Millisecond,
		AllowMissing: true,
	}, func(watcher.Event) {
		onModify()
	})
	if err != nil {
		return nil, err
	}
	return func() {
		_ = service.Close()
	}, nil
}
