package togglepersist

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/platform"
)

func TestPersistModelViewerToggleStateOnlyUpdatesConstantsPersistVariables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mod.ini")
	input := "\ufeff[Constants] ; toggles\r\n\tglobal persist $Toggle=0\nglobal $Ignored = 1\r\n\r\n[Other]\r\nglobal persist $Toggle = 5"
	if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	service := New()
	result, err := service.PersistModelViewerToggleState(path, map[string]any{"toggle": float64(2), "missing": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.UpdatedVariables, []string{"Toggle"}) {
		t.Fatalf("updated variables = %#v", result.UpdatedVariables)
	}
	want := "\ufeff[Constants] ; toggles\r\n\tglobal persist $Toggle=2\nglobal $Ignored = 1\r\n\r\n[Other]\r\nglobal persist $Toggle = 5"
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != want {
		t.Fatalf("updated INI = %q, %v; want %q", raw, err, want)
	}
}

func TestPersistModelViewerToggleStateHandlesDeclarationVariants(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mod.ini")
	input := "[Constants]\nglobal persis $Toggle = 0\nglobal persis $Unlisted = 1\npersist global $Reversed = 0\n" +
		"global persist $Dup = 0\nglobal persis $Dup = 1\n"
	if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	service := New()
	result, err := service.PersistModelViewerToggleState(
		path,
		map[string]any{"toggle": float64(0), "reversed": float64(2)},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.UpdatedVariables, []string{"Reversed"}) ||
		!reflect.DeepEqual(result.RepairedVariables, []string{"Toggle", "Unlisted"}) {
		t.Fatalf("result = %#v", result)
	}
	want := "[Constants]\nglobal persist $Toggle = 0\nglobal persist $Unlisted = 1\nglobal persist $Reversed = 2\n" +
		"global persist $Dup = 0\nglobal persis $Dup = 1\n"
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != want {
		t.Fatalf("updated INI = %q, %v; want %q", raw, err, want)
	}
}

func TestPersistModelViewerToggleStateRepairsWithoutViewerState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mod.ini")
	if err := os.WriteFile(path, []byte("[Constants]\nglobal persis $Toggle = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := New().PersistModelViewerToggleState(path, map[string]any{})
	if err != nil || !reflect.DeepEqual(result.RepairedVariables, []string{"Toggle"}) {
		t.Fatalf("result = %#v, %v", result, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "[Constants]\nglobal persist $Toggle = 1\n" {
		t.Fatalf("updated INI = %q, %v", raw, err)
	}
}

func TestParsePersistTargetsReadsDeclarationVariants(t *testing.T) {
	content := "[Constants]\npersist global $Reversed = 1\nglobal persist $Plain = 0\nglobal $Local = 0\n" +
		"global persis $Typo = 0\n"
	targets, _ := parsePersistTargets(modini.ParseString(content), "")
	got := map[string]bool{}
	for _, target := range targets {
		got[target.varName] = target.persistent
	}
	want := map[string]bool{"Reversed": true, "Plain": true, "Local": false}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("targets = %#v; want %#v", got, want)
	}
}

func TestFingerprintIgnoresWhatASaveRewrites(t *testing.T) {
	want := fingerprintTogglePersistINI(modini.ParseString("[Constants]\nglobal persist $Toggle = 2\n"))
	for _, input := range []string{
		"[Constants]\npersist global $Toggle = 0\n",
		"[Constants]\nglobal persis $Toggle = 1\n",
		"[Constants]\n  persist global $Toggle=0\n",
		"[Constants]\nglobal persist $Toggle\n",
	} {
		if got := fingerprintTogglePersistINI(modini.ParseString(input)); got != want {
			t.Fatalf("fingerprint of %q differs from the rewritten declaration", input)
		}
	}
}

func TestPersistModelViewerToggleStateDoesNotRewriteUnchangedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mod.ini")
	input := "[Constants]\nglobal persist $Toggle = 2\n"
	if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	service := New()
	result, err := service.PersistModelViewerToggleState(path, map[string]any{"Toggle": " 2 "})
	if err != nil || len(result.UpdatedVariables) != 0 {
		t.Fatalf("result = %#v, %v", result, err)
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != input {
		t.Fatalf("unchanged file was rewritten: %q", raw)
	}
}

func TestTogglePersistBatchesWatcherChangesAndWritesThemAfterTheQuietWindow(t *testing.T) {
	harness := createPersistHarness(t, [][2]string{{"Toggle", "0"}, {"Amount", "0"}})
	if err := harness.start(); err != nil {
		t.Fatal(err)
	}
	defer harness.engine.Stop()

	harness.trigger([][2]string{{"Toggle", "1"}, {"Amount", "0.75"}})
	if got := harness.engine.cachedValue("test", `$\Mods\Example\mod.ini\Toggle`); got != "1" {
		t.Fatalf("cached Toggle = %q", got)
	}
	if due := harness.engine.nextDueAt(harness.targetINIPath); due == nil || *due != 3000 {
		t.Fatalf("nextDueAt = %v", due)
	}
	harness.engine.Advance(2999)
	raw, _ := os.ReadFile(harness.targetINIPath)
	if !strings.Contains(string(raw), "$Toggle = 0") {
		t.Fatalf("INI changed too early: %s", raw)
	}

	harness.engine.Advance(1)
	raw, _ = os.ReadFile(harness.targetINIPath)
	if !strings.Contains(string(raw), "$Toggle = 1") {
		t.Fatalf("info=%v error=%v INI=%s", harness.info, harness.errors, raw)
	}
	if !strings.Contains(string(raw), "$Amount = 0.75") {
		t.Fatalf("Amount not updated: %s", raw)
	}
	if due := harness.engine.nextDueAt(harness.targetINIPath); due != nil {
		t.Fatalf("nextDueAt after flush = %v", *due)
	}
}

func TestTogglePersistWatcherLeavesMisspelledDeclarationsAlone(t *testing.T) {
	harness := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	input := "[Constants]\nglobal persist $Toggle = 0\nglobal persis $Typo = 0\n"
	if err := os.WriteFile(harness.targetINIPath, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := harness.start(); err != nil {
		t.Fatal(err)
	}
	defer harness.engine.Stop()

	harness.trigger([][2]string{{"Toggle", "1"}})
	harness.engine.Advance(3000)
	want := "[Constants]\nglobal persist $Toggle = 1\nglobal persis $Typo = 0\n"
	raw, err := os.ReadFile(harness.targetINIPath)
	if err != nil || string(raw) != want {
		t.Fatalf("INI = %q, %v; want %q (info=%v errors=%v)", raw, err, want, harness.info, harness.errors)
	}
}

func TestTogglePersistIgnoresDuplicateWatcherContent(t *testing.T) {
	harness := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	if err := harness.start(); err != nil {
		t.Fatal(err)
	}
	defer harness.engine.Stop()

	harness.trigger([][2]string{{"Toggle", "0"}})
	if revision := harness.revision(); revision != 0 {
		t.Fatalf("revision after identical content = %d; want 0", revision)
	}

	harness.trigger([][2]string{{"Toggle", "1"}})
	if revision := harness.revision(); revision != 1 {
		t.Fatalf("revision after changed content = %d; want 1", revision)
	}

	harness.trigger([][2]string{{"Toggle", "1"}})
	if revision := harness.revision(); revision != 1 {
		t.Fatalf("revision after repeated content = %d; want 1", revision)
	}
}

func TestPersistWatcherWritesFirstSaveAndAtomicReplacementToMod(t *testing.T) {
	h := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	if err := os.Remove(h.d3dxPath); err != nil {
		t.Fatal(err)
	}
	observed := make(chan struct{}, 1)
	err := h.engine.Start(
		[]persistImporter{{Key: "test", Folder: filepath.Dir(h.d3dxPath)}},
		func(path string, onModify func()) (func(), error) {
			return watchPersistFile(path, func() {
				onModify()
				select {
				case observed <- struct{}{}:
				default:
				}
			})
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer h.engine.Stop()

	for _, value := range []string{"1", "2"} {
		state := [][2]string{{"Toggle", value}}
		if err := platform.WriteFileAtomic(h.d3dxPath, []byte(renderPersistD3dxUserINI(state)), 0o600); err != nil {
			t.Fatal(err)
		}
		select {
		case <-observed:
			h.engine.Advance(maximumQuietMs)
		case <-time.After(5 * time.Second):
			t.Fatalf("d3dx_user.ini save with Toggle = %s was not observed", value)
		}
		if raw, err := os.ReadFile(h.targetINIPath); err != nil || string(raw) != renderPersistTargetINI(state) {
			t.Fatalf("mod INI after saving Toggle = %s was %q, %v", value, raw, err)
		}
	}
}

func TestTogglePersistRevalidatesAMatchingLearnedProfileBeforeSuppressingWrites(t *testing.T) {
	harness := createPersistHarness(t, [][2]string{{"Phase", "0"}})
	target, err := os.ReadFile(harness.targetINIPath)
	if err != nil {
		t.Fatal(err)
	}
	writeJSON(t, togglePersistProfilePath(harness.targetINIPath), map[string]any{
		"version": 1,
		"files": map[string]any{
			"mod.ini": map[string]any{
				"fingerprint": fingerprintTogglePersistINI(modini.Parse(target)),
				"variables": map[string]any{
					"phase": map[string]any{
						"name": "Phase", "medianIntervalMs": 2000, "learnedAt": "1970-01-01T00:00:00.000Z",
					},
				},
			},
		},
	})
	if err := harness.start(); err != nil {
		t.Fatal(err)
	}
	defer harness.engine.Stop()

	for _, value := range []string{"0.1", "0.2", "0.3"} {
		harness.trigger([][2]string{{"Phase", value}})
		harness.engine.Advance(2000)
	}
	harness.engine.Advance(10000)
	raw, _ := os.ReadFile(harness.targetINIPath)
	if !strings.Contains(string(raw), "$Phase = 0") {
		t.Fatalf("suppressed variable was written: %s", raw)
	}
}

func TestTogglePersistIgnoresAMalformedProfileAndContinuesNormalPersistence(t *testing.T) {
	harness := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	if err := os.WriteFile(togglePersistProfilePath(harness.targetINIPath), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := harness.start(); err != nil {
		t.Fatal(err)
	}
	defer harness.engine.Stop()

	harness.trigger([][2]string{{"Toggle", "1"}})
	harness.engine.Advance(3000)
	raw, _ := os.ReadFile(harness.targetINIPath)
	if !strings.Contains(string(raw), "$Toggle = 1") {
		t.Fatalf("INI = %s", raw)
	}
	if countContains(harness.errors, "stage=load") != 1 {
		t.Fatalf("load errors = %v", harness.errors)
	}
}

func TestTogglePersistIgnoresLearnedVariablesWhenTheTargetINIFingerprintChanges(t *testing.T) {
	harness := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	writeJSON(t, togglePersistProfilePath(harness.targetINIPath), map[string]any{
		"version": 1,
		"files": map[string]any{
			"mod.ini": map[string]any{
				"fingerprint": "stale-fingerprint",
				"variables": map[string]any{
					"toggle": map[string]any{
						"name": "Toggle", "medianIntervalMs": 1000, "learnedAt": "1970-01-01T00:00:00.000Z",
					},
				},
			},
		},
	})
	if err := harness.start(); err != nil {
		t.Fatal(err)
	}
	defer harness.engine.Stop()

	harness.trigger([][2]string{{"Toggle", "1"}})
	harness.engine.Advance(3000)
	raw, _ := os.ReadFile(harness.targetINIPath)
	if !strings.Contains(string(raw), "$Toggle = 1") {
		t.Fatalf("INI = %s", raw)
	}
}

func TestTogglePersistCancelsPendingWritesWhenTheWatcherStops(t *testing.T) {
	harness := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	if err := harness.start(); err != nil {
		t.Fatal(err)
	}

	harness.trigger([][2]string{{"Toggle", "1"}})
	harness.engine.Stop()
	harness.engine.Advance(10000)
	raw, _ := os.ReadFile(harness.targetINIPath)
	if !strings.Contains(string(raw), "$Toggle = 0") {
		t.Fatalf("pending write was not cancelled: %s", raw)
	}
}

func TestTogglePersistKeepsExplicitSaveToINICallsOutsideAutomaticLearning(t *testing.T) {
	harness := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	result, err := harness.engine.PersistStateToINI(harness.targetINIPath, map[string]any{"Toggle": 1})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.UpdatedVariables, []string{"Toggle"}) {
		t.Fatalf("updated = %#v", result.UpdatedVariables)
	}
	raw, _ := os.ReadFile(harness.targetINIPath)
	if !strings.Contains(string(raw), "$Toggle = 1") {
		t.Fatalf("INI = %s", raw)
	}
	if _, err := os.Stat(togglePersistProfilePath(harness.targetINIPath)); !os.IsNotExist(err) {
		t.Fatalf("profile should not exist, stat err = %v", err)
	}
}

func TestTogglePersistLearnsAcrossPeriodicFlushesAndSavesAReusableModProfile(t *testing.T) {
	harness := createPersistHarness(t, [][2]string{{"Phase", "0"}})
	if err := harness.start(); err != nil {
		t.Fatal(err)
	}
	defer harness.engine.Stop()

	for index := 1; index <= 12; index++ {
		harness.trigger([][2]string{{"Phase", strconv.FormatFloat(float64(index)/12, 'g', -1, 64)}})
		harness.engine.Advance(10000)
		harness.engine.Advance(5000)
	}

	rawProfile, err := os.ReadFile(togglePersistProfilePath(harness.targetINIPath))
	if err != nil {
		t.Fatal(err)
	}
	var parsed any
	if err := json.Unmarshal(rawProfile, &parsed); err != nil {
		t.Fatal(err)
	}
	profile, err := parseTogglePersistProfile(parsed)
	if err != nil {
		t.Fatal(err)
	}
	if profile.Files["mod.ini"].Variables["phase"].Name != "Phase" {
		t.Fatalf("profile = %#v", profile.Files["mod.ini"].Variables)
	}
	raw, _ := os.ReadFile(harness.targetINIPath)
	if !strings.Contains(string(raw), "$Phase = 0.5833333333333334") {
		t.Fatalf("INI = %s", raw)
	}
	if err := harness.start(); err != nil {
		t.Fatal(err)
	}
	importer := persistImporter{Key: "test", Folder: filepath.Dir(harness.d3dxPath)}
	if err := harness.engine.syncImporter(t.Context(), importer, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(harness.targetINIPath); err != nil || string(got) != string(raw) {
		t.Fatalf("sync restored a learned runtime value: %q, %v", got, err)
	}
	writePersistFixture(t, harness, "Mods/Example/mod.ini", "; replacement\n"+string(raw))
	writePersistFixture(t, harness, "d3dx_user.ini", renderPersistD3dxUserINI([][2]string{{"Phase", "2"}}))
	if err := harness.engine.syncImporter(t.Context(), importer, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(harness.targetINIPath); err != nil || !strings.Contains(string(got), "$Phase = 2") {
		t.Fatalf("old runtime classification affected a different mod: %q, %v", got, err)
	}
}

func TestSyncBeforeWatcherStillLearnsRuntimeVariable(t *testing.T) {
	t.Parallel()
	h := createPersistHarness(t, [][2]string{{"Phase", "0"}})
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.engine.Stop)
	importer := persistImporter{Key: "test", Folder: filepath.Dir(h.d3dxPath)}
	for i := 1; i <= 12; i++ {
		writePersistFixture(t, h, "d3dx_user.ini", renderPersistD3dxUserINI([][2]string{{"Phase", strconv.Itoa(i)}}))
		if err := h.engine.syncImporter(t.Context(), importer, nil); err != nil {
			t.Fatal(err)
		}
		h.onModify()
		h.engine.Advance(3000)
	}
	if _, err := os.Stat(togglePersistProfilePath(h.targetINIPath)); err != nil {
		t.Fatalf("runtime profile after interleaved sync and watcher events: %v", err)
	}
}

type persistHarness struct {
	engine        *persistEngine
	targetINIPath string
	d3dxPath      string
	onModify      func()
	info          []string
	errors        []string
}

func TestTogglePersistDropsQueuedUpdateAfterModIsRemoved(t *testing.T) {
	harness := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	if err := harness.start(); err != nil {
		t.Fatal(err)
	}
	harness.trigger([][2]string{{"Toggle", "1"}})
	if err := os.RemoveAll(filepath.Dir(harness.targetINIPath)); err != nil {
		t.Fatal(err)
	}

	harness.engine.Advance(3_000)
	if len(harness.errors) != 0 {
		t.Fatalf("stale queued update logged errors: %v", harness.errors)
	}
}

func createPersistHarness(t *testing.T, initial [][2]string) *persistHarness {
	t.Helper()
	importerFolder := t.TempDir()
	targetINIPath := filepath.Join(importerFolder, "Mods", "Example", "mod.ini")
	d3dxPath := filepath.Join(importerFolder, "d3dx_user.ini")
	if err := os.MkdirAll(filepath.Dir(targetINIPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetINIPath, []byte(renderPersistTargetINI(initial)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d3dxPath, []byte(renderPersistD3dxUserINI(initial)), 0o600); err != nil {
		t.Fatal(err)
	}
	engine := newPersistEngine()
	engine.useFakeClock()
	harness := &persistHarness{engine: engine, targetINIPath: targetINIPath, d3dxPath: d3dxPath}
	engine.infoFn = func(message string) { harness.info = append(harness.info, message) }
	engine.errorFn = func(message string) { harness.errors = append(harness.errors, message) }
	return harness
}

func (h *persistHarness) start() error {
	return h.engine.Start(
		[]persistImporter{{Key: "test", Folder: filepath.Dir(h.d3dxPath)}},
		func(_ string, onModify func()) (func(), error) {
			h.onModify = onModify
			return func() {}, nil
		},
	)
}

func (h *persistHarness) trigger(state [][2]string) {
	if err := os.WriteFile(h.d3dxPath, []byte(renderPersistD3dxUserINI(state)), 0o600); err != nil {
		panic(err)
	}
	if h.onModify == nil {
		panic("watcher callback is missing")
	}
	h.onModify()
}

func (h *persistHarness) revision() int {
	h.engine.mu.Lock()
	defer h.engine.mu.Unlock()
	return h.engine.revisions["test"]
}

func renderPersistTargetINI(state [][2]string) string {
	var builder strings.Builder
	builder.WriteString("[Constants]\n")
	for _, pair := range state {
		builder.WriteString("global persist $" + pair[0] + " = " + pair[1] + "\n")
	}
	return builder.String()
}

func renderPersistD3dxUserINI(state [][2]string) string {
	var builder strings.Builder
	builder.WriteString("[Constants]\n")
	for _, pair := range state {
		builder.WriteString(`$\Mods\Example\mod.ini\` + pair[0] + " = " + pair[1] + "\n")
	}
	return builder.String()
}

func writeJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func countContains(messages []string, needle string) int {
	count := 0
	for _, message := range messages {
		if strings.Contains(message, needle) {
			count++
		}
	}
	return count
}
