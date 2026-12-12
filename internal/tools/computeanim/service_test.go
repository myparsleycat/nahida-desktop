package computeanim

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod/appliedtool"
	"nahida.live/desktop/internal/mod/metadata"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/derivedmod"
	"nahida.live/desktop/internal/tools/frameswap"
)

type fakeGamePaths []db.GamePathRow

func (f fakeGamePaths) List(context.Context) ([]db.GamePathRow, error) { return f, nil }

// renamingMods renames like the mod service, leaving a folder already in the
// requested state alone, and records the paths it was asked to toggle.
type renamingMods struct {
	failEnable        func(path string) bool
	afterEnable       func(path string)
	failDisable       error
	enabled, disabled []string
}

func (m *renamingMods) Disable(_ context.Context, path string) (string, error) {
	m.disabled = append(m.disabled, path)
	if m.failDisable != nil {
		return "", m.failDisable
	}
	if strings.HasPrefix(filepath.Base(path), "DISABLED") {
		return path, nil
	}
	disabled := filepath.Join(filepath.Dir(path), "DISABLED "+filepath.Base(path))
	return disabled, os.Rename(path, disabled)
}

func (m *renamingMods) Enable(_ context.Context, path string) (string, error) {
	m.enabled = append(m.enabled, path)
	if m.failEnable != nil && m.failEnable(path) {
		return "", errors.New("enable failed")
	}
	enabled := filepath.Join(filepath.Dir(path), strings.TrimPrefix(filepath.Base(path), "DISABLED "))
	if err := os.Rename(path, enabled); err != nil {
		return enabled, err
	}
	if m.afterEnable != nil {
		m.afterEnable(enabled)
	}
	return enabled, nil
}

// holdingMods also holds folders from compression, counting the holds
// still open.
type holdingMods struct {
	renamingMods
	holds     map[string]int
	scheduled []string
}

func (m *holdingMods) ScheduleCompression(path string) {
	m.scheduled = append(m.scheduled, path)
}

func (m *holdingMods) HoldCompression(_ context.Context, path string) (func(), error) {
	if m.holds == nil {
		m.holds = map[string]int{}
	}
	m.holds[path]++
	released := false
	return func() {
		if !released {
			released = true
			m.holds[path]--
		}
	}, nil
}

func (m *holdingMods) openHolds() int {
	open := 0
	for _, count := range m.holds {
		open += count
	}
	return open
}

const serviceModName = "Body Anim"

var serviceModINI = clockINI + `
[TextureOverrideBody]
hash = 11111111
handling = skip
run = CommandListBody
drawindexed = auto
$\SRMI\vertcount = 4

[TextureOverrideBodyVertexLimitRaise]
hash = 22222222
override_vertex_count = 4
` + meshINI("Body", "ResourceBodyPosition", "")

type serviceFixture struct {
	service  *Service
	mods     *holdingMods
	modsRoot string
	source   string
	ini      []byte
}

func newServiceFixture(t *testing.T) *serviceFixture {
	t.Helper()
	modsRoot := t.TempDir()
	source := filepath.Join(modsRoot, serviceModName)
	files := meshFiles("Body")
	files["mod.ini"] = []byte(serviceModINI)
	for name, data := range files {
		if err := os.MkdirAll(source, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(source, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	importer := "SRMI"
	mods := &holdingMods{}
	service := NewWithOptions(Options{
		GamePaths: fakeGamePaths{{Game: "srmi", ModFolderPath: modsRoot, Importer: &importer}},
		Mod:       mods,
	})
	return &serviceFixture{service: service, mods: mods, modsRoot: modsRoot, source: source, ini: files["mod.ini"]}
}

func (f *serviceFixture) analyze(t *testing.T) Analysis {
	t.Helper()
	analysis, err := f.service.Analyze(context.Background(), f.source)
	if err != nil {
		t.Fatal(err)
	}
	if !analysis.CanApply || len(analysis.Tracks) != 1 {
		t.Fatalf("analysis %+v", analysis)
	}
	return analysis
}

// assertUntouched checks that the Mods folder holds only the source, enabled
// and unchanged.
func (f *serviceFixture) assertUntouched(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(f.modsRoot)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !slices.Equal(names, []string{serviceModName}) {
		t.Fatalf("Mods folder holds %q", names)
	}
	data, err := os.ReadFile(filepath.Join(f.source, "mod.ini"))
	if err != nil || string(data) != string(f.ini) {
		t.Fatalf("source INI changed: %v", err)
	}
}

// stagingFolder returns the folder a conversion is writing in modsRoot.
func stagingFolder(modsRoot string) string {
	entries, _ := os.ReadDir(modsRoot)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "DISABLED .nhd-ca-") {
			return filepath.Join(modsRoot, entry.Name())
		}
	}
	return ""
}

func hasCode(err error, code string) bool {
	var contract infra.ContractError
	return errors.As(err, &contract) && strings.HasPrefix(string(contract), code)
}

func TestServiceApplyAndRestore(t *testing.T) {
	f := newServiceFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(
		filepath.Join(f.source, shaderFixesMarker),
		[]byte(`{"modKey":"source"}`),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	const sourceMetadata = `{"preview": "shot.png"}`
	if err := os.WriteFile(filepath.Join(f.source, metadata.FileName), []byte(sourceMetadata), 0o600); err != nil {
		t.Fatal(err)
	}
	analysis := f.analyze(t)

	result, err := f.service.Apply(ctx, ApplyInput{ModPath: f.source, Digest: analysis.Digest})
	if err != nil {
		t.Fatal(err)
	}
	disabled := filepath.Join(f.modsRoot, "DISABLED "+serviceModName)
	if result.ModPath != filepath.Join(f.modsRoot, serviceModName+generatedSuffix) || result.SourcePath != disabled {
		t.Fatalf("result %+v", result)
	}
	committed, err := platform.FinalPath(result.ModPath)
	if err != nil || !slices.Equal(f.mods.scheduled, []string{committed}) {
		t.Fatalf("compression scopes = %q, committed path = %q, %v", f.mods.scheduled, committed, err)
	}
	// The output installs its ShaderFixes through the mod service under its
	// own key; sharing the source's would lose them when the source is
	// disabled.
	if _, err := os.Stat(filepath.Join(result.ModPath, shaderFixesMarker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("output kept the source's ShaderFixes record: %v", err)
	}
	if want := []string{filepath.Join(f.modsRoot, "DISABLED "+filepath.Base(result.ModPath))}; !slices.Equal(
		f.mods.enabled,
		want,
	) {
		t.Fatalf("enabled %q, want %q", f.mods.enabled, want)
	}
	if data, err := os.ReadFile(filepath.Join(disabled, "mod.ini")); err != nil || string(data) != string(f.ini) {
		t.Fatalf("original changed: %v", err)
	}
	output, err := metadata.Read(result.ModPath)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(output, &document); err != nil || string(document["preview"]) != `"shot.png"` ||
		document[appliedtool.ComputeAnimKey] == nil {
		t.Fatalf("output metadata %s, %v", output, err)
	}
	if data, err := os.ReadFile(filepath.Join(disabled, metadata.FileName)); err != nil ||
		string(data) != sourceMetadata {
		t.Fatalf("original metadata %q, %v", data, err)
	}
	if tools, err := appliedtool.Detect(result.ModPath, output); err != nil ||
		!slices.Contains(tools, appliedtool.ComputeAnim) {
		t.Fatalf("detected %v, %v", tools, err)
	}
	generated, err := f.service.Analyze(ctx, result.ModPath)
	if err != nil || generated.Generated == nil || !generated.Generated.Restorable ||
		generated.Generated.Source != disabled || len(generated.Tracks) != 1 || generated.Generated.Outdated {
		t.Fatalf("generated analysis %+v, %v", generated, err)
	}
	m, _, err := readManifest(result.ModPath)
	if err != nil {
		t.Fatal(err)
	}
	m.Converter = "1.2.0"
	if m.Version != 2 {
		t.Fatalf("manifest version %d, want 2", m.Version)
	}
	if err := writeManifest(result.ModPath, m, false); err != nil {
		t.Fatal(err)
	}
	if earlier, err := f.service.Analyze(ctx, result.ModPath); err != nil || !earlier.Generated.Outdated {
		t.Fatalf("analysis of an earlier conversion %+v, %v", earlier.Generated, err)
	}
	if _, err := f.service.Apply(ctx, ApplyInput{ModPath: result.ModPath, Digest: generated.Digest}); !hasCode(
		err,
		ErrorGeneratedMod,
	) {
		t.Fatalf("apply to the converted mod: %v", err)
	}

	restored, err := f.service.Restore(ctx, result.ModPath)
	if err != nil {
		t.Fatal(err)
	}
	if restored.ModPath != f.source {
		t.Fatalf("restored %+v", restored)
	}
	if !slices.Contains(f.mods.disabled, result.ModPath) {
		t.Fatalf("restore deleted the output without disabling it: %q", f.mods.disabled)
	}
	f.assertUntouched(t)
}

func TestServiceApplyRefusesChangedSource(t *testing.T) {
	f := newServiceFixture(t)
	analysis := f.analyze(t)
	if err := os.WriteFile(filepath.Join(f.source, "Body0.buf"), positionRecords(3), 0o600); err != nil {
		t.Fatal(err)
	}
	f.ini, _ = os.ReadFile(filepath.Join(f.source, "mod.ini"))

	_, err := f.service.Apply(context.Background(), ApplyInput{ModPath: f.source, Digest: analysis.Digest})
	if !hasCode(err, ErrorSourceChanged) {
		t.Fatalf("apply: %v", err)
	}
	f.assertUntouched(t)
}

// A conversion that fails or is cancelled at any stage leaves the Mods
// folder as it was, with the original enabled.
func TestServiceApplyRollsBack(t *testing.T) {
	stages := []string{StageWrite, StageSelfCheck, derivedmod.StageCommit, StageDisable, derivedmod.StageManifest}
	for _, stage := range stages {
		t.Run(stage, func(t *testing.T) {
			f := newServiceFixture(t)
			analysis := f.analyze(t)
			failure := errors.New("injected failure")
			f.service.lifecycle.SetCheckpoint(func(reached string) error {
				if reached == StageWrite || reached == StageSelfCheck {
					if staging := stagingFolder(f.modsRoot); f.mods.holds[staging] != 1 {
						t.Errorf("staging %q not held at %s: %v", staging, reached, f.mods.holds)
					}
				}
				if reached == stage {
					return failure
				}
				return nil
			})
			_, err := f.service.Apply(
				context.Background(),
				ApplyInput{ModPath: f.source, Digest: analysis.Digest},
			)
			if !errors.Is(err, failure) {
				t.Fatalf("apply: %v", err)
			}
			output := filepath.Join(f.modsRoot, serviceModName+generatedSuffix)
			if released := slices.Contains(f.mods.disabled, output); released != (stage == StageDisable ||
				stage == derivedmod.StageManifest) {
				t.Fatalf("enabled output disabled before removal: %v (%q)", released, f.mods.disabled)
			}
			f.assertUntouched(t)
			if open := f.mods.openHolds(); open != 0 {
				t.Fatalf("%d compression holds left open", open)
			}
		})
	}

	t.Run("cancelled while writing", func(t *testing.T) {
		f := newServiceFixture(t)
		analysis := f.analyze(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f.service.lifecycle.SetCheckpoint(func(reached string) error {
			if reached == StageWrite {
				cancel()
			}
			return nil
		})
		_, err := f.service.Apply(ctx, ApplyInput{ModPath: f.source, Digest: analysis.Digest})
		if !infra.IsCancellationError(err) {
			t.Fatalf("apply: %v", err)
		}
		f.assertUntouched(t)
	})
}

func TestServiceRollbackKeepsOutputWhenRetireFails(t *testing.T) {
	f := newServiceFixture(t)
	a := f.analyze(t)
	manifestFailure := errors.New("manifest update failed")
	retireFailure := errors.New("shader cleanup failed")
	f.service.lifecycle.SetCheckpoint(func(stage string) error {
		if stage == derivedmod.StageManifest {
			f.mods.failDisable = retireFailure
			return manifestFailure
		}
		return nil
	})
	_, err := f.service.Apply(t.Context(), ApplyInput{ModPath: f.source, Digest: a.Digest})
	output := filepath.Join(f.modsRoot, serviceModName+generatedSuffix)
	if !errors.Is(err, manifestFailure) || !errors.Is(err, retireFailure) ||
		!strings.HasPrefix(err.Error(), ErrorRollbackPending+":"+output) {
		t.Fatalf("apply: %v", err)
	}
	if _, generated, err := readManifest(output); err != nil || !generated {
		t.Fatalf("converted manifest was not retained: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(f.source, "mod.ini")); err != nil || string(data) != string(f.ini) {
		t.Fatalf("original was not restored: %q, %v", data, err)
	}
	if open := f.mods.openHolds(); open != 0 {
		t.Fatalf("%d compression holds left open", open)
	}
}

func TestServiceRestoreFailures(t *testing.T) {
	t.Run("enable fails", func(t *testing.T) {
		f := newServiceFixture(t)
		analysis := f.analyze(t)
		result, err := f.service.Apply(context.Background(), ApplyInput{ModPath: f.source, Digest: analysis.Digest})
		if err != nil {
			t.Fatal(err)
		}
		f.mods.failEnable = func(path string) bool { return path == result.SourcePath }
		if _, err := f.service.Restore(context.Background(), result.ModPath); err == nil {
			t.Fatal("restore succeeded")
		}
		if _, generated, err := readManifest(result.ModPath); err != nil || !generated {
			t.Fatalf("converted mod not enabled again: %v", err)
		}
		if _, err := os.Stat(result.SourcePath); err != nil {
			t.Fatalf("original moved: %v", err)
		}
	})

	t.Run("original missing", func(t *testing.T) {
		f := newServiceFixture(t)
		analysis := f.analyze(t)
		result, err := f.service.Apply(context.Background(), ApplyInput{ModPath: f.source, Digest: analysis.Digest})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(result.SourcePath); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.Restore(context.Background(), result.ModPath); !hasCode(err, ErrorSourceMissing) {
			t.Fatalf("restore: %v", err)
		}
	})
}

// The converted folder stays restorable after the mod list disables it, and
// a folder the user enabled again by hand counts as the original.
func TestServiceRestoreFollowsRenames(t *testing.T) {
	f := newServiceFixture(t)
	ctx := context.Background()
	analysis := f.analyze(t)
	result, err := f.service.Apply(ctx, ApplyInput{ModPath: f.source, Digest: analysis.Digest})
	if err != nil {
		t.Fatal(err)
	}

	copied := filepath.Join(f.modsRoot, "Copy")
	if err := derivedmod.CopyTree(ctx, result.ModPath, copied, func(string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if copy, err := f.service.Analyze(ctx, copied); err != nil || copy.Generated == nil || copy.Generated.Restorable {
		t.Fatalf("copy analysis %+v, %v", copy, err)
	}
	disabled, err := f.mods.Disable(ctx, result.ModPath)
	if err != nil {
		t.Fatal(err)
	}
	if copy, err := f.service.Analyze(ctx, copied); err != nil || copy.Generated == nil || copy.Generated.Restorable {
		t.Fatalf("copy after original rename %+v, %v", copy, err)
	}
	if err := os.RemoveAll(copied); err != nil {
		t.Fatal(err)
	}
	renamed := filepath.Join(f.modsRoot, "Renamed source")
	if err := os.Rename(result.SourcePath, renamed); err != nil {
		t.Fatal(err)
	}
	generated, err := f.service.Analyze(ctx, disabled)
	if err != nil || generated.Generated == nil || !generated.Generated.Restorable ||
		generated.Generated.Source != renamed {
		t.Fatalf("renamed analysis %+v, %v", generated, err)
	}
	f.mods.enabled = nil
	restored, err := f.service.Restore(ctx, disabled)
	if err != nil {
		t.Fatal(err)
	}
	if restored.ModPath != renamed || !restored.SourceEnabled || len(f.mods.enabled) != 0 {
		t.Fatalf("restored %+v after enabling %q", restored, f.mods.enabled)
	}
	if err := os.Rename(renamed, f.source); err != nil {
		t.Fatal(err)
	}
	f.assertUntouched(t)
	if open := f.mods.openHolds(); open != 0 {
		t.Fatalf("%d compression holds left open", open)
	}
}

func TestServiceRejectsModOutsideModsFolder(t *testing.T) {
	f := newServiceFixture(t)
	if _, err := f.service.Analyze(context.Background(), t.TempDir()); !hasCode(err, ErrorUnbound) {
		t.Fatalf("analyze: %v", err)
	}
}

// A conversion stopped after disabling the original but before rewriting the
// manifest leaves Source naming the enabled folder.
func TestServiceRestoreFindsOriginalDisabledBeforeManifest(t *testing.T) {
	f := newServiceFixture(t)
	ctx := context.Background()
	analysis := f.analyze(t)
	result, err := f.service.Apply(ctx, ApplyInput{ModPath: f.source, Digest: analysis.Digest})
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := readManifest(result.ModPath)
	if err != nil {
		t.Fatal(err)
	}
	m.Source = f.source
	if err := writeManifest(result.ModPath, m, false); err != nil {
		t.Fatal(err)
	}

	generated, err := f.service.Analyze(ctx, result.ModPath)
	if err != nil || generated.Generated == nil || !generated.Generated.Restorable ||
		generated.Generated.Source != result.SourcePath {
		t.Fatalf("generated analysis %+v, %v", generated, err)
	}
	restored, err := f.service.Restore(ctx, result.ModPath)
	if err != nil {
		t.Fatal(err)
	}
	if restored.ModPath != f.source || !restored.SourceEnabled {
		t.Fatalf("restored %+v", restored)
	}
	f.assertUntouched(t)
}

func TestServiceRefusesCompressedSource(t *testing.T) {
	f := newServiceFixture(t)
	if err := os.WriteFile(filepath.Join(f.source, "Diffuse.dds.nzst"), []byte("zstd"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Analyze(context.Background(), f.source); !hasCode(err, ErrorSourceCompressed) {
		t.Fatalf("analyze: %v", err)
	}
}

func TestAccumulatorRejectsReplacedBuffer(t *testing.T) {
	f := newServiceFixture(t)
	importer := "GIMI"
	f.service = NewWithOptions(Options{
		GamePaths: fakeGamePaths{{Game: "gimi", ModFolderPath: f.modsRoot, Importer: &importer}},
		Mod:       f.mods,
	})
	f.ini = []byte(
		accumulatorINI + "$swapvar = $cursor//1\n" + meshINI("Body", "ResourceBodyPosition", "drawindexed = auto"),
	)
	if err := os.WriteFile(filepath.Join(f.source, "mod.ini"), f.ini, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.source, "Body1.ib"), indices16(0, 1, 2, 0, 2, 3), 0o600); err != nil {
		t.Fatal(err)
	}
	a := f.analyze(t)
	path := filepath.Join(f.source, "Body1.buf")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, positionRecords(4), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"cached", "reanalyzed"} {
		_, err = f.service.Apply(t.Context(), ApplyInput{ModPath: f.source, Digest: a.Digest})
		if !hasCode(err, ErrorSourceChanged) {
			t.Fatalf("%s apply: %v", phase, err)
		}
		f.assertUntouched(t)
	}
}

func TestServiceApplyRejectsChangedBuffers(t *testing.T) {
	for _, tc := range []struct {
		stage  string
		name   string
		change func(string) error
	}{
		{StageWrite, "Body0.buf", func(path string) error { return os.Truncate(path, 0) }},
		{StageSelfCheck, "Body0.ib", func(path string) error {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return os.WriteFile(path, append(data, 0, 0), 0o600)
		}},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			f := newServiceFixture(t)
			a := f.analyze(t)
			f.service.lifecycle.SetCheckpoint(func(stage string) error {
				if stage == tc.stage {
					return tc.change(filepath.Join(f.source, tc.name))
				}
				return nil
			})
			_, err := f.service.Apply(t.Context(), ApplyInput{ModPath: f.source, Digest: a.Digest})
			if !hasCode(err, ErrorSourceChanged) {
				t.Fatalf("apply: %v", err)
			}
			f.assertUntouched(t)
		})
	}
}

func TestServiceApplyPreservesExistingOutputResource(t *testing.T) {
	f := newServiceFixture(t)
	resource := filepath.Join(f.source, "ComputeAnim", "Body_base.buf")
	if err := os.Mkdir(filepath.Dir(resource), 0o755); err != nil {
		t.Fatal(err)
	}
	data := []byte("existing unconverted resource")
	if err := os.WriteFile(resource, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.ini = append(f.ini, []byte("\n[ResourceExisting]\ntype = Buffer\nfilename = ComputeAnim/Body_base.buf\n")...)
	if err := os.WriteFile(filepath.Join(f.source, "mod.ini"), f.ini, 0o600); err != nil {
		t.Fatal(err)
	}
	a := f.analyze(t)
	if _, err := f.service.Apply(
		t.Context(),
		ApplyInput{ModPath: f.source, Digest: a.Digest},
	); !hasCode(
		err,
		ErrorOutputConflict,
	) {
		t.Fatalf("apply: %v", err)
	}
	f.assertUntouched(t)
	if got, err := os.ReadFile(resource); err != nil || string(got) != string(data) {
		t.Fatalf("existing resource changed: %q, %v", got, err)
	}
}

func TestServiceRestoreRejectsReplacementSource(t *testing.T) {
	f := newServiceFixture(t)
	a := f.analyze(t)
	result, err := f.service.Apply(t.Context(), ApplyInput{ModPath: f.source, Digest: a.Digest})
	if err != nil {
		t.Fatal(err)
	}
	movedParent := filepath.Join(f.modsRoot, "Archive")
	if err := os.Mkdir(movedParent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(result.SourcePath, filepath.Join(movedParent, serviceModName)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(result.SourcePath, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Restore(t.Context(), result.ModPath); !hasCode(err, ErrorSourceMissing) {
		t.Fatalf("restore: %v", err)
	}
	if _, err := os.Stat(result.ModPath); err != nil {
		t.Fatalf("converted mod was affected: %v", err)
	}
	if _, err := os.Stat(result.SourcePath); err != nil {
		t.Fatalf("replacement mod was affected: %v", err)
	}
}

func TestServiceRestoreReportsDeleteFailure(t *testing.T) {
	f := newServiceFixture(t)
	a := f.analyze(t)
	result, err := f.service.Apply(t.Context(), ApplyInput{ModPath: f.source, Digest: a.Digest})
	if err != nil {
		t.Fatal(err)
	}
	retired := filepath.Join(f.modsRoot, "DISABLED "+filepath.Base(result.ModPath))
	var locked *os.File
	f.mods.failEnable = func(path string) bool {
		if path == result.SourcePath {
			locked, err = os.Open(filepath.Join(retired, outputDir, "Body_base.buf"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = locked.Close() })
		}
		return false
	}
	restored, err := f.service.Restore(t.Context(), result.ModPath)
	if err == nil || restored.ModPath != f.source || !restored.SourceEnabled || restored.CleanupPendingPath != retired {
		t.Fatalf("restore: %+v, %v", restored, err)
	}
}

func TestServiceRestoreReportsDirectorySharingViolation(t *testing.T) {
	for _, lockParent := range []bool{false, true} {
		name := "original"
		if lockParent {
			name = "parent"
		}
		t.Run(name, func(t *testing.T) {
			f := newServiceFixture(t)
			a := f.analyze(t)
			result, err := f.service.Apply(t.Context(), ApplyInput{ModPath: f.source, Digest: a.Digest})
			if err != nil {
				t.Fatal(err)
			}
			retired := filepath.Join(f.modsRoot, "DISABLED "+filepath.Base(result.ModPath))
			f.mods.afterEnable = func(path string) {
				if lockParent {
					path = filepath.Dir(path)
				}
				name, err := windows.UTF16PtrFromString(path)
				if err != nil {
					t.Fatal(err)
				}
				handle, err := windows.CreateFile(name, windows.DELETE,
					windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
					nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = windows.CloseHandle(handle) })
			}
			restored, err := f.service.Restore(t.Context(), result.ModPath)
			if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || restored.ModPath != f.source ||
				!restored.SourceEnabled || restored.CleanupPendingPath != retired {
				t.Fatalf("restore: %+v, %v", restored, err)
			}
			if _, generated, err := readManifest(retired); err != nil || !generated {
				t.Fatalf("converted mod manifest: %v", err)
			}
		})
	}
}

func TestServiceApplyPreservesConditionalFrameSelection(t *testing.T) {
	f := newServiceFixture(t)
	ini := strings.ReplaceAll(
		serviceModINI,
		"global $fps = 2",
		"global $fps = 2\nglobal $swapvar = 0\nglobal $enabled = 0",
	)
	ini = strings.ReplaceAll(
		ini,
		"$swapvar = (time * $fps % 2) // 1",
		"if $enabled == 1\n  $swapvar = (time * $fps % 2 + 1) // 1\nendif",
	)
	ini = strings.ReplaceAll(ini, "$swapvar == 1", "$swapvar == 2")
	ini = strings.ReplaceAll(ini, "$swapvar == 0", "$swapvar == 1")
	ini = strings.ReplaceAll(ini, "IB.0\nelse", "IB.0\n  handling = skip\n  draw = 3, 0\nelse")
	ini = strings.ReplaceAll(ini, "IB.1\nendif", "IB.1\n  handling = skip\n  draw = 3, 0\nendif")
	if err := os.WriteFile(filepath.Join(f.source, "mod.ini"), []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	a := f.analyze(t)
	result, err := f.service.Apply(t.Context(), ApplyInput{ModPath: f.source, Digest: a.Digest})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(result.ModPath, "mod.ini"))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := frameswap.ParseText(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, section := range frameswap.ParseSections(parsed) {
		if section.Name != "CommandListBody" {
			continue
		}
		for _, statement := range section.Body {
			if strings.HasPrefix(statement.Text, "handling") || strings.HasPrefix(statement.Text, "draw") {
				t.Fatalf("unguarded draw command: %q", statement.Text)
			}
		}
		for _, statement := range section.Body {
			for _, b := range statement.Branches {
				if b.Cond != "($swapvar >= 1 && $swapvar <= 2 && ($swapvar // 1) == $swapvar)" {
					continue
				}
				for _, cmd := range b.Body {
					if cmd.Text == "handling = skip" {
						return
					}
				}
			}
		}
		t.Fatal("draw skip is missing from the valid-frame branch")
	}
	t.Fatal("CommandListBody is missing")
}

func TestServiceApplyRejectsEditedINI(t *testing.T) {
	for _, stage := range []string{"before apply", StageWrite, StageDisable} {
		t.Run(stage, func(t *testing.T) {
			f := newServiceFixture(t)
			a := f.analyze(t)
			edited := strings.Replace(string(f.ini), "hash = 11111111", "hash = 22221111", 1)
			path := filepath.Join(f.source, "mod.ini")
			change := func() error {
				info, err := os.Stat(path)
				if err != nil {
					return err
				}
				if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
					return err
				}
				return os.Chtimes(path, info.ModTime(), info.ModTime())
			}
			if stage == "before apply" {
				if err := change(); err != nil {
					t.Fatal(err)
				}
			} else {
				f.service.lifecycle.SetCheckpoint(func(reached string) error {
					if reached == stage {
						return change()
					}
					return nil
				})
			}
			_, err := f.service.Apply(t.Context(), ApplyInput{ModPath: f.source, Digest: a.Digest})
			if !hasCode(err, ErrorSourceChanged) {
				t.Fatalf("apply: %v", err)
			}
			f.ini = []byte(edited)
			f.assertUntouched(t)
		})
	}
}

func TestServiceRollbackPreservesReplacementOutput(t *testing.T) {
	for _, canLocate := range []bool{true, false} {
		name := "moved beside target"
		if !canLocate {
			name = "moved outside target parent"
		}
		t.Run(name, func(t *testing.T) {
			f := newServiceFixture(t)
			a := f.analyze(t)
			target := filepath.Join(f.modsRoot, serviceModName+generatedSuffix)
			parent := f.modsRoot
			if !canLocate {
				parent = filepath.Join(parent, "Archive")
				if err := os.Mkdir(parent, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			moved := filepath.Join(parent, "Moved conversion")
			marker := filepath.Join(target, "unrelated.txt")
			f.mods.afterEnable = func(path string) {
				if !platform.SamePathFold(path, target) {
					return
				}
				if err := os.Rename(target, moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(target, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(marker, []byte("unrelated"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := f.service.Apply(t.Context(), ApplyInput{ModPath: f.source, Digest: a.Digest})
			if !errors.Is(err, platform.ErrDirectoryIdentity) {
				t.Fatalf("apply: %v", err)
			}
			if data, err := os.ReadFile(marker); err != nil || string(data) != "unrelated" {
				t.Fatalf("replacement output changed: %q, %v", data, err)
			}
			if canLocate {
				if !slices.Equal(f.mods.disabled, []string{moved}) || hasCode(err, ErrorRollbackPending) {
					t.Fatalf("rollback disabled %q, apply error: %v", f.mods.disabled, err)
				}
				retired := filepath.Join(parent, "DISABLED "+filepath.Base(moved))
				for _, path := range []string{moved, retired} {
					if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("output remains at %q: %v", path, err)
					}
				}
			} else {
				if !strings.HasPrefix(err.Error(), ErrorRollbackPending+":"+target) || len(f.mods.disabled) != 0 {
					t.Fatalf("rollback disabled %q, apply error: %v", f.mods.disabled, err)
				}
				if _, generated, err := readManifest(moved); err != nil || !generated {
					t.Fatalf("moved output manifest: %v", err)
				}
			}
			if len(f.mods.scheduled) != 0 || f.mods.openHolds() != 0 {
				t.Fatalf("scheduled %q, holds %v", f.mods.scheduled, f.mods.holds)
			}
		})
	}
}

func TestServiceRestoreRejectsOverlappingFolders(t *testing.T) {
	rename := func(t *testing.T, from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	for _, sourceInside := range []bool{true, false} {
		name := "copy within source"
		if sourceInside {
			name = "source within copy"
		}
		t.Run(name, func(t *testing.T) {
			f := newServiceFixture(t)
			parent := filepath.Join(f.modsRoot, "DISABLED Archive")
			if err := os.Mkdir(parent, 0o755); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(parent, serviceModName)
			rename(t, f.source, source)
			f.source = source
			a := f.analyze(t)
			r, err := f.service.Apply(t.Context(), ApplyInput{ModPath: f.source, Digest: a.Digest})
			if err != nil {
				t.Fatal(err)
			}
			copyPath := filepath.Join(r.SourcePath, "Moved copy")
			originalPath := r.SourcePath
			if sourceInside {
				parkedCopy := filepath.Join(f.modsRoot, "Parked copy")
				parkedSource := filepath.Join(f.modsRoot, "Parked source")
				rename(t, r.ModPath, parkedCopy)
				rename(t, r.SourcePath, parkedSource)
				if err := os.Remove(parent); err != nil {
					t.Fatal(err)
				}
				rename(t, parkedCopy, parent)
				rename(t, parkedSource, originalPath)
				copyPath = parent
			} else {
				rename(t, r.ModPath, copyPath)
			}
			analysis, err := f.service.Analyze(t.Context(), copyPath)
			if err != nil || analysis.Generated == nil || analysis.Generated.Restorable || !analysis.Generated.Overlap {
				t.Fatalf("analyze: %+v, %v", analysis, err)
			}
			f.mods.disabled, f.mods.enabled = nil, nil
			if _, err := f.service.Restore(t.Context(), copyPath); !hasCode(err, ErrorRestoreOverlap) {
				t.Fatalf("restore: %v", err)
			}
			if len(f.mods.disabled) != 0 || len(f.mods.enabled) != 0 {
				t.Fatalf("restore toggled folders: %q, %q", f.mods.disabled, f.mods.enabled)
			}
			if data, err := os.ReadFile(
				filepath.Join(originalPath, "mod.ini"),
			); err != nil ||
				string(data) != string(f.ini) {
				t.Fatalf("original INI changed: %v", err)
			}
		})
	}
}

// The converter could not record its output in an nhd.json that is not a JSON
// object, so the analysis names that file before any work.
func TestServiceAnalyzeRejectsInvalidMetadata(t *testing.T) {
	f := newServiceFixture(t)
	if err := os.WriteFile(filepath.Join(f.source, metadata.FileName), []byte(`[1]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Analyze(t.Context(), f.source); !hasCode(err, ErrorInvalidMetadata) {
		t.Fatalf("analyze: %v", err)
	}
}
