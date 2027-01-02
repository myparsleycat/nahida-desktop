package xxmi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/compatibility"
	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/xxmi/inject"
)

type recordingLaunchHelper struct {
	spec       inject.LaunchSpec
	calls      int
	warnings   []string
	leases     int
	released   int
	applyFiles func(context.Context, []elevated.FileOp) error
	launch     func(inject.LaunchSpec) error
}

func (h *recordingLaunchHelper) Acquire(context.Context) (func(), error) {
	h.leases++
	return func() { h.released++ }, nil
}

func (h *recordingLaunchHelper) LaunchXXMI(_ context.Context, spec inject.LaunchSpec) (inject.LaunchResult, error) {
	h.spec = spec
	h.calls++
	if h.launch != nil {
		if err := h.launch(spec); err != nil {
			return inject.LaunchResult{}, err
		}
	}
	return inject.LaunchResult{PID: 42, InjectionVerified: true, Warnings: h.warnings}, nil
}

func (h *recordingLaunchHelper) ApplyFiles(ctx context.Context, ops []elevated.FileOp) error {
	if h.applyFiles != nil {
		return h.applyFiles(ctx, ops)
	}
	return nil
}

func (*recordingLaunchHelper) HelperImageName() string { return "nahida-elevated-helper-test.exe" }

func newProviderLaunchTest(t *testing.T, releases []providerTestRelease) (
	*XXMI, *db.Client, *recordingLaunchHelper, ImporterConfig,
) {
	t.Helper()
	ctx := t.Context()
	service, client, _ := newProviderTestService(t, releases)
	helper := &recordingLaunchHelper{}
	service.elevated = helper
	service.findProcess = noGameProcess
	service.processSnapshot = func(context.Context) (map[string]bool, error) { return nil, nil }
	service.registryGameExecutables = func(context.Context, []string) ([]string, error) { return nil, nil }
	service.launchSettings = &fakeLaunch{}
	disabled := "false"
	if err := client.Settings.Upsert(ctx, "xxmi_auto_update", &disabled); err != nil {
		t.Fatal(err)
	}
	cfg, err := DefaultImporterConfig("APMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.ConfigureGame, cfg.Migoto.UnsafeMode = true, false, true
	cfg.LibsProvider = "myparsleycat"
	cfg.XXMIVersion = VersionPin{Pinned: "2.0.0"}
	cfg.GameFolder = t.TempDir()
	writeTestFile(t, filepath.Join(cfg.GameFolder, "AzurPromiliaJP.exe"), nil)
	writeTestFile(t, filepath.Join(cfg.ImporterFolder, "Core", "APMI", "main.ini"), []byte("global $version = 1.23\n"))
	writeTestFile(
		t,
		filepath.Join(cfg.ImporterFolder, "d3dx.ini"),
		[]byte("[Loader]\n[Rendering]\ncache_shaders = 1\n"),
	)
	if err := service.SaveImporterConfig(ctx, "APMI", cfg); err != nil {
		t.Fatal(err)
	}
	return service, client, helper, cfg
}

func TestLaunchWWMIForkWithLegacyVerification(t *testing.T) {
	ctx := t.Context()
	service, _, helper, _ := newProviderLaunchTest(t, nil)
	service.desktopUpdates = &restartTestEngine{}
	cfg, err := DefaultImporterConfig("WWMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.ConfigureGame, cfg.WWMI.ResourceTierDecided = true, false, true
	cfg.GameFolder = filepath.Join(t.TempDir(), "Wuthering Waves Game")
	writeTestFile(t, filepath.Join(cfg.GameFolder, "Wuthering Waves.exe"), nil)
	writeTestFile(t, filepath.Join(cfg.GameFolder, "Client", "Binaries", "Win64", "Client-Win64-Shipping.exe"), nil)
	if err := os.Mkdir(filepath.Join(cfg.GameFolder, "Engine"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(
		t,
		filepath.Join(cfg.ImporterFolder, "d3dx.ini"),
		[]byte("[Loader]\n[Rendering]\ncache_shaders = 1\n"),
	)
	writeTestFile(t, filepath.Join(cfg.ImporterFolder, "Core", "WWMI", "WuWa-Model-Importer.ini"),
		[]byte("global $wwmi_version = 1.222\n"))
	writeTestFile(t, filepath.Join(cfg.ImporterFolder, packageVerificationName),
		[]byte(`{"version":"1.2.2.2","method":"provenance","source":"myparsleycat"}`))
	old := filepath.Join(cfg.ImporterFolder, "Core", "old.ini")
	writeTestFile(t, old, []byte("keep until launch"))
	writeTestFile(t, filepath.Join(cfg.ImporterFolder, "Core", "auto_update.xcmd"),
		[]byte("[PreLaunch]\ndelete = Core\\old.ini\n"))
	if err := service.SaveImporterConfig(ctx, "WWMI", cfg); err != nil {
		t.Fatal(err)
	}
	var prompted string
	err = service.StartGameWithOptions(ctx, "WWMI", LaunchOptions{
		ConfirmPackageRepair: func(_ context.Context, key, version string) error {
			prompted = key + " " + version
			return context.Canceled
		},
	})
	assertFile(t, old, "keep until launch")
	if !errors.Is(err, context.Canceled) || prompted != "WWMI 1.2.2.2" || helper.calls != 0 {
		t.Fatalf("got %v, prompted for %q, launches %d", err, prompted, helper.calls)
	}
}

const legacyAPMIRecord = `{"version":"0.5.1","method":"provenance","source":"myparsleycat"}`

func newLegacyAPMILaunch(t *testing.T) (*XXMI, *recordingLaunchHelper, ImporterConfig, map[string][]byte) {
	t.Helper()
	ctx := t.Context()
	dll := testCustomDLLImage("official")
	service, _, helper, cfg := newProviderLaunchTest(t, []providerTestRelease{{
		tag: "v2.0.0", data: dll, digest: providerTestDigest(dll),
		companions: map[string][]byte{
			providerLoaderName: testCustomDLLImage("loader"), providerCompilerName: testCustomDLLImage("compiler"),
		},
	}})
	spec, _ := lookupLibsProvider(cfg.LibsProvider)
	if _, err := service.ensureProviderDLL(ctx, spec, cfg.XXMIVersion.Pinned); err != nil {
		t.Fatal(err)
	}
	files := useAPMITestReleases(t, service)
	service.desktopUpdates = &restartTestEngine{}
	service.desktop = compatibility.Manifest{
		Component: compatibility.Desktop,
		Source:    compatibility.Fork,
		Version:   "3.69.0",
	}
	writeTestFile(t, filepath.Join(cfg.ImporterFolder, "Core", "APMI", "main.ini"), []byte("global $version = 0.51\n"))
	writeTestFile(t, filepath.Join(cfg.ImporterFolder, packageVerificationName), []byte(legacyAPMIRecord))
	return service, helper, cfg, files
}

func TestRepairRejectsReplacedImporterFolder(t *testing.T) {
	ctx := t.Context()
	service, helper, cfg, _ := newLegacyAPMILaunch(t)
	err := service.StartGameWithOptions(ctx, "APMI", LaunchOptions{
		ConfirmPackageRepair: func(context.Context, string, string) error {
			original := cfg.ImporterFolder + "-original"
			if err := os.Rename(cfg.ImporterFolder, original); err != nil {
				t.Fatal(err)
			}
			if err := copyTreeContext(ctx, original, cfg.ImporterFolder); err != nil {
				t.Fatal(err)
			}
			return nil
		},
	})
	if !errors.Is(err, ErrPackageRepairChanged) || helper.calls != 0 {
		t.Fatalf("replaced folder: %v, launches %d", err, helper.calls)
	}
	assertFile(t, filepath.Join(cfg.ImporterFolder, packageVerificationName), legacyAPMIRecord)
}

func TestRepairPreservesConcurrentINIEdit(t *testing.T) {
	service, helper, cfg, _ := newLegacyAPMILaunch(t)
	ini := filepath.Join(cfg.ImporterFolder, "d3dx.ini")
	var latest string
	var revision int
	service.eventEmit = func(name string, args ...any) {
		if name == "xxmi:launch-progress" && args[0].(LaunchProgress).Stage == "xcmd-prelaunch" {
			service.findProcess = noGameProcess
			assertFile(t, ini, latest)
		}
	}
	err := service.StartGameWithOptions(t.Context(), "APMI", LaunchOptions{
		ConfirmPackageRepair: func(context.Context, string, string) error {
			service.findProcess = func(context.Context, string) (int, error) {
				revision++
				latest = fmt.Sprintf("[Loader]\ncustom = %d\n[Rendering]\ncache_shaders = 1\n", revision)
				writeTestFile(t, ini, []byte(latest))
				return 0, nil
			}
			return nil
		},
	})
	if err != nil || helper.calls != 1 {
		t.Fatalf("repair: %v, launches %d", err, helper.calls)
	}
}

func TestCancelAfterPackageRepair(t *testing.T) {
	service, helper, cfg, _ := newLegacyAPMILaunch(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	old := filepath.Join(cfg.ImporterFolder, "Core", "old.ini")
	writeTestFile(t, old, []byte("keep"))
	writeTestFile(t, filepath.Join(cfg.ImporterFolder, "Core", "auto_update.xcmd"),
		[]byte("[PreLaunch]\ndelete = Core\\old.ini\n"))
	service.importerMaintenance = func(context.Context) (func([]ImportedImporter) error, error) {
		return func([]ImportedImporter) error {
			cancel()
			return nil
		}, nil
	}
	err := service.StartGameWithOptions(ctx, "APMI", LaunchOptions{
		ConfirmPackageRepair: func(context.Context, string, string) error { return nil },
	})
	if !errors.Is(err, context.Canceled) || helper.calls != 0 {
		t.Fatalf("cancelled launch: %v, launches %d", err, helper.calls)
	}
	assertFile(t, old, "keep")
	record, err := service.GetImporterPackageVerification(t.Context(), "APMI")
	if err != nil || record == nil || record.Digest == "" {
		t.Fatalf("committed repair lost: %+v, err = %v", record, err)
	}
}

func TestRepairRejectsVersionChangeBeforeFinalValidation(t *testing.T) {
	service, helper, cfg, _ := newLegacyAPMILaunch(t)
	service.eventEmit = func(name string, args ...any) {
		if name == "xxmi:launch-progress" && args[0].(LaunchProgress).Stage == "validate-runtime" {
			writeTestFile(
				t,
				filepath.Join(cfg.ImporterFolder, "Core", "APMI", "main.ini"),
				[]byte("global $version = 0.50\n"),
			)
			writeTestFile(t, filepath.Join(cfg.ImporterFolder, packageVerificationName),
				[]byte(`{"version":"0.5.0","method":"provenance","source":"myparsleycat"}`))
		}
	}
	err := service.StartGameWithOptions(t.Context(), "APMI", LaunchOptions{
		ConfirmPackageRepair: func(context.Context, string, string) error { return nil },
	})
	if !errors.Is(err, ErrPackageMismatch) || helper.calls != 0 {
		t.Fatalf("changed package: %v, launches %d", err, helper.calls)
	}

	service.eventEmit = nil
	if err := service.StartGameUnattended(t.Context(), "APMI"); err != nil || helper.calls != 1 {
		t.Fatalf("launch with existing 0.5.0 package: %v, launches %d", err, helper.calls)
	}
}

func TestLaunchRejectsInvalidPackageVerification(t *testing.T) {
	ctx := t.Context()
	service, helper, cfg, _ := newLegacyAPMILaunch(t)
	recordPath := filepath.Join(cfg.ImporterFolder, packageVerificationName)

	err := service.StartGameUnattended(ctx, "APMI")
	if !errors.Is(err, ErrPackageRepairRequired) || helper.calls != 0 {
		t.Fatalf("unattended launch should require manual package repair, got %v, launches %d", err, helper.calls)
	}
	assertFile(t, recordPath, legacyAPMIRecord)

	const mismatch = `{"version":"0.5.1","method":"provenance","source":"myparsleycat","digest":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`
	options := LaunchOptions{ConfirmPackageRepair: func(context.Context, string, string) error {
		writeTestFile(t, recordPath, []byte(mismatch))
		return nil
	}}
	if err := service.StartGameWithOptions(ctx, "APMI", options); !errors.Is(err, ErrPackageRepairChanged) {
		t.Fatalf("record changed during confirmation: %v", err)
	}
	assertFile(t, recordPath, mismatch)

	old := filepath.Join(cfg.ImporterFolder, "Core", "old.ini")
	writeTestFile(t, filepath.Join(cfg.ImporterFolder, "Core", "auto_update.xcmd"),
		[]byte("[PreLaunch]\ndelete = Core\\old.ini\n"))
	for _, tc := range []struct {
		name, record string
		want         error
	}{
		{"mismatch", mismatch, ErrPackageMismatch},
		{"missing", "", ErrPackageRecordMissing},
		{"malformed", "{", ErrPackageRecordInvalid},
		{"other source", `{"version":"0.5.1","method":"provenance","source":"other"}`, ErrPackageMismatch},
		{"other version", `{"version":"0.5.0","method":"provenance","source":"myparsleycat"}`, ErrPackageMismatch},
		{"unverified", `{"version":"0.5.1","method":"none","source":"myparsleycat"}`, ErrPackageRecordInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := LaunchOptions{ConfirmPackageRepair: func(context.Context, string, string) error {
				t.Fatal("unexpected repair prompt")
				return context.Canceled
			}}
			writeTestFile(t, old, []byte("keep until verified"))
			if tc.record == "" {
				if err := os.Remove(recordPath); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
			} else {
				writeTestFile(t, recordPath, []byte(tc.record))
			}
			err := service.StartGameWithOptions(ctx, "APMI", options)
			assertFile(t, old, "keep until verified")
			if !errors.Is(err, tc.want) || helper.calls != 0 {
				t.Fatalf("got %v, launches %d", err, helper.calls)
			}
		})
	}
}

func TestRepairStopsForConfiguredProcess(t *testing.T) {
	ctx := t.Context()
	service, helper, cfg, _ := newLegacyAPMILaunch(t)
	cfg.GameProcessExe = "CustomClient.exe"
	writeTestFile(t, filepath.Join(cfg.GameFolder, cfg.GameProcessExe), nil)
	if err := service.SaveImporterConfig(ctx, "APMI", cfg); err != nil {
		t.Fatal(err)
	}
	err := service.StartGameWithOptions(
		ctx,
		"APMI",
		LaunchOptions{ConfirmPackageRepair: func(context.Context, string, string) error {
			service.findProcess = func(_ context.Context, name string) (int, error) {
				if name == cfg.GameProcessExe {
					return 123, nil
				}
				return 0, nil
			}
			return nil
		}},
	)
	if err == nil || !strings.Contains(err.Error(), "XXMI_GAME_RUNNING") || helper.calls != 0 {
		t.Fatalf("running game: %v, launches %d", err, helper.calls)
	}
	assertFile(t, filepath.Join(cfg.ImporterFolder, packageVerificationName), legacyAPMIRecord)
}

func TestLaunchWithLegacyPackageVerification(t *testing.T) {
	ctx := t.Context()
	service, helper, cfg, files := newLegacyAPMILaunch(t)
	recordPath := filepath.Join(cfg.ImporterFolder, packageVerificationName)
	prompts := 0
	options := LaunchOptions{ConfirmPackageRepair: func(_ context.Context, key, version string) error {
		if key != "APMI" || version != "0.5.1" {
			t.Fatalf("prompted for %s %s", key, version)
		}
		prompts++
		return nil
	}}
	const asset = "https://github.com/myparsleycat/APMI-Package/releases/download/v0.5.1/APMI-PACKAGE-v0.5.1-nhd.zip"
	archive := files[asset]
	files[asset] = []byte("damaged package")
	if err := service.StartGameWithOptions(ctx, "APMI", options); err == nil || helper.calls != 0 || prompts != 1 {
		t.Fatalf("bad package: %v, launches %d, prompts %d", err, helper.calls, prompts)
	}
	assertFile(t, recordPath, legacyAPMIRecord)
	files[asset] = archive

	ini := filepath.Join(cfg.ImporterFolder, "d3dx.ini")
	const userINI = "[Loader]\ncustom = keep\n[Rendering]\ncache_shaders = 1\n"
	mod := filepath.Join(cfg.ImporterFolder, "Mods", "my mod", "mod.ini")
	writeTestFile(t, mod, []byte("my mod"))
	for _, overwrite := range []bool{true, false} {
		cfg.OverwriteINI = overwrite
		if err := service.SaveImporterConfig(ctx, "APMI", cfg); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, recordPath, []byte(legacyAPMIRecord))
		writeTestFile(t, ini, []byte(userINI))
		prompts, helper.calls = 0, 0
		preLaunch := 0
		service.eventEmit = func(name string, args ...any) {
			if name != "xxmi:launch-progress" {
				return
			}
			switch args[0].(LaunchProgress).Stage {
			case "pre-launch":
				preLaunch++
			case "xcmd-prelaunch":
				if preLaunch == 1 {
					assertFile(t, ini, userINI)
				}
			}
		}
		if err := service.StartGameWithOptions(ctx, "APMI", options); err != nil {
			t.Fatal(err)
		}
		if preLaunch != 1 || helper.calls != 1 || prompts != 1 {
			t.Fatalf("pre-launch %d, launches %d, prompts %d", preLaunch, helper.calls, prompts)
		}
		assertFile(t, mod, "my mod")
		record, err := service.GetImporterPackageVerification(ctx, "APMI")
		if err != nil || record == nil || record.Digest != hashBytes(archive) {
			t.Fatalf("repaired record = %+v, err = %v", record, err)
		}
		saved, err := service.GetImporterConfig(ctx, "APMI")
		if err != nil || saved.OverwriteINI != cfg.OverwriteINI {
			t.Fatalf("overwrite option changed: %t, err = %v", saved.OverwriteINI, err)
		}
		if err := service.StartGameUnattended(ctx, "APMI"); err != nil || helper.calls != 2 {
			t.Fatalf("next launch: %v, launches %d", err, helper.calls)
		}
	}
}

func TestLaunchStopsForBlockedRuntimeUpdate(t *testing.T) {
	official := testCustomDLLImage("official")
	service, client, helper, cfg := newProviderLaunchTest(t, []providerTestRelease{
		{
			tag:    "v2.0.0",
			data:   official,
			digest: providerTestDigest(official),
			companions: map[string][]byte{
				providerLoaderName:   testCustomDLLImage("loader"),
				providerCompilerName: testCustomDLLImage("compiler"),
			},
		},
	})
	ctx := t.Context()
	enabled := "true"
	if err := client.Settings.Upsert(ctx, "xxmi_defender_auto_recovery", &enabled); err != nil {
		t.Fatal(err)
	}
	cfg.GameFolder, cfg.GameLaunch, cfg.GameProcessExe = "", "Manual", "AzurPromiliaJP.exe"
	if err := service.SaveImporterConfig(ctx, "APMI", cfg); err != nil {
		t.Fatal(err)
	}
	options := LaunchOptions{Attempt: &LaunchAttempt{}}
	service.UseModRuntimeUpdate(func(context.Context, string) error {
		return &os.PathError{
			Op:   "open",
			Path: filepath.Join(cfg.ImporterFolder, customDLLName),
			Err:  windows.ERROR_VIRUS_DELETED,
		}
	})
	if err := service.StartGameWithOptions(
		ctx,
		"APMI",
		options,
	); !errors.Is(err, windows.ERROR_VIRUS_DELETED) ||
		helper.calls != 0 {
		t.Fatalf("blocked update: err=%v launches=%d", err, helper.calls)
	}
	service.UseModRuntimeUpdate(func(context.Context, string) error { return nil })
	code, _ := inject.HelperHandler().Classify(fmt.Errorf("open runtime: %w", windows.ERROR_VIRUS_INFECTED))
	if code != "XXMI_FILE_BLOCKED" {
		t.Fatalf("launch helper lost the security error: %s", code)
	}
	helper.launch = func(inject.LaunchSpec) error { return windows.ERROR_VIRUS_INFECTED }
	err := service.StartGameWithOptions(ctx, "APMI", options)
	_, sent := errors.AsType[*LaunchDispatchedError](err)
	if !sent || !errors.Is(err, windows.ERROR_VIRUS_INFECTED) || helper.calls != 1 {
		t.Fatalf("dispatch: err=%v launches=%d", err, helper.calls)
	}
	helper.launch = nil
	if err := service.StartGame(ctx, "APMI"); err != nil || helper.calls != 2 {
		t.Fatalf("fresh launch: err=%v launches=%d", err, helper.calls)
	}
	assertFileContent(t, filepath.Join(cfg.ImporterFolder, customDLLName), string(official))
	rows, err := client.AppState.ListByPrefix(ctx, defenderPrefix)
	if err != nil || len(rows) != 0 {
		t.Fatalf("legacy setting created records: %v, err=%v", rows, err)
	}
}

func TestAPMIManualLaunchUsesJapaneseExecutable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	cfg, err := DefaultImporterConfig("APMI", root)
	if err != nil {
		t.Fatal(err)
	}
	const process = "AzurPromiliaJP.exe"
	cfg.Enabled = true
	cfg.Mode, cfg.LegacyRuntime = RuntimeLegacy, "abcdef123456"
	cfg.GameFolder = filepath.Join(root, "Game Install")
	ini := filepath.Join(cfg.ImporterFolder, "d3dx.ini")
	writeTestFile(
		t,
		ini,
		[]byte("[Loader]\ntarget = AzurPromilia.exe\ncustom = keep\n[Rendering]\ncache_shaders = 1\n"),
	)
	writeTestFile(t, filepath.Join(cfg.ImporterFolder, "Core", "APMI", "main.ini"), []byte("global $version = 1.23\n"))
	game := filepath.Join(cfg.GameFolder, process)
	writeTestFile(t, game, nil)

	helper := &recordingLaunchHelper{}
	var stagesMu sync.Mutex
	var stages []string
	service := NewWithOptions(Options{Elevated: helper, EventEmit: func(name string, data ...any) {
		if name != "xxmi:launch-progress" || len(data) == 0 {
			return
		}
		if progress := data[0].(LaunchProgress); progress.Stage != "" {
			stagesMu.Lock()
			stages = append(stages, progress.Stage)
			stagesMu.Unlock()
		}
	}})
	cacheRoot := useTestAppData(t, service)
	client := newXXMITestClient(t)
	service.UseClient(client)
	useBuiltinLauncher(t, service)
	service.findProcess = noGameProcess
	service.processSnapshot = func(context.Context) (map[string]bool, error) { return nil, nil }
	service.registryGameExecutables = func(context.Context, []string) ([]string, error) { return nil, nil }
	service.launchSettings = &fakeLaunch{}
	disabled := "false"
	if err := client.Settings.Upsert(ctx, "xxmi_auto_update", &disabled); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(cacheRoot, "packages", "legacy-3dmigoto", cfg.LegacyRuntime)
	source := LegacyRuntimeSource{ZipSHA256: "test zip", Files: map[string]string{}}
	for name, content := range map[string]string{"3DMigoto Loader.exe": "loader", "d3d11.dll": "legacy DLL"} {
		writeTestFile(t, filepath.Join(legacy, name), []byte(content))
		source.Files[name] = hashBytes([]byte(content))
	}
	data, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(legacy, "source.json"), data)
	if err := service.SaveImporterConfig(ctx, "APMI", cfg); err != nil {
		t.Fatal(err)
	}
	if err := service.StartGame(ctx, "APMI"); err != nil {
		t.Fatal(err)
	}
	if helper.calls != 1 || helper.spec.StartMethod != "Manual" || helper.spec.ProcessName != process ||
		!platform.SamePathFold(helper.spec.StartExe, game) {
		t.Fatalf("launch calls = %d, spec = %+v; want manual launch for %s", helper.calls, helper.spec, game)
	}
	updated, err := os.ReadFile(ini)
	if err != nil {
		t.Fatal(err)
	}
	doc := modini.Parse(updated)
	if target, _ := doc.Option("Loader", "target"); target != process {
		t.Fatalf("INI target = %q; want %s", target, process)
	}
	if custom, _ := doc.Option("Loader", "custom"); custom != "keep" {
		t.Fatalf("INI custom option = %q; want keep", custom)
	}

	writeTestFile(t, filepath.Join(cfg.GameFolder, "AzurPromilia.exe"), nil)
	stagesMu.Lock()
	stages = nil
	stagesMu.Unlock()
	if err := service.StartGame(ctx, "APMI"); !errors.Is(err, ErrAPMIGameProcessSelectionRequired) {
		t.Fatalf("ambiguous launch error = %v; want client selection", err)
	}
	// Answering the question relaunches, so asking it after the pre-launch command would run that command twice.
	stagesMu.Lock()
	ranPreLaunch := slices.Contains(stages, "pre-launch")
	stagesMu.Unlock()
	if ranPreLaunch {
		t.Fatal("client selection was required after the pre-launch stage")
	}
	for _, name := range []string{"azurpromilia.exe", "azurpromiliajp.exe"} {
		service.processSnapshot = func(context.Context) (map[string]bool, error) {
			return map[string]bool{name: true}, nil
		}
		if err := service.StartGame(ctx, "APMI"); err == nil || err.Error() != "XXMI_GAME_RUNNING" {
			t.Fatalf("launch with %s running: %v; want XXMI_GAME_RUNNING", name, err)
		}
	}
	afterRejectedLaunches, err := os.ReadFile(ini)
	if err != nil {
		t.Fatal(err)
	}
	if helper.calls != 1 || !bytes.Equal(afterRejectedLaunches, updated) {
		t.Fatalf("rejected launch changed the INI or reached the helper, calls = %d", helper.calls)
	}

	// A direct launch starts the client chosen in the folder holding both, with the Yostar argument and no launch options.
	service.processSnapshot = func(context.Context) (map[string]bool, error) { return nil, nil }
	cfg.GameLaunch, cfg.GameProcessExe = "Direct", process
	if err := service.SaveImporterConfig(ctx, "APMI", cfg); err != nil {
		t.Fatal(err)
	}
	if err := service.StartGame(ctx, "APMI"); err != nil {
		t.Fatal(err)
	}
	if helper.calls != 2 || helper.spec.StartMethod == "Manual" || helper.spec.ProcessName != process ||
		!platform.SamePathFold(helper.spec.StartExe, game) ||
		!slices.Equal(helper.spec.StartArgs, []string{"-start=azurpromilia_launcher"}) {
		t.Fatalf("direct launch calls = %d, spec = %+v", helper.calls, helper.spec)
	}
}

func TestLegacyLaunchPipelineWithTemporaryRuntime(t *testing.T) {
	for _, restore := range []string{"unused", "restored", "failed"} {
		t.Run(restore, func(t *testing.T) { testLegacyLaunchPipeline(t, restore, "") })
	}
	for _, logging := range []string{"settings", "session"} {
		t.Run("logging-"+logging, func(t *testing.T) { testLegacyLaunchPipeline(t, "unused", logging) })
	}
}

func testLegacyLaunchPipeline(t *testing.T, restore, logging string) {
	t.Helper()
	data, cacheRoot := newTestAppData(t)
	ctx := context.Background()
	client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	cfg, err := DefaultImporterConfig("EFMI", root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = true
	cfg.PackageSource = "spectrumqt"
	cfg.Mode = RuntimeLegacy
	cfg.LegacyRuntime = "abcdef123456"
	cfg.GameFolder = filepath.Join(root, "game")
	cfg.ConfigureGame = false
	cfg.IniOptimizer.Enabled = true
	if logging == "settings" {
		cfg.Migoto.LogLevel = "Debug"
	}
	for _, folder := range []string{cfg.ImporterFolder, cfg.GameFolder} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	d3dx := []byte("[Loader]\n[Rendering]\ncache_shaders = 1\n")
	if err := os.WriteFile(filepath.Join(cfg.ImporterFolder, "d3dx.ini"), d3dx, 0o600); err != nil {
		t.Fatal(err)
	}
	packageFile := filepath.Join(cfg.ImporterFolder, "Core", "EFMI", "main.ini")
	if err := os.MkdirAll(filepath.Dir(packageFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(packageFile, []byte("global $version = 1.4.9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gameExe := filepath.Join(cfg.GameFolder, "Endfield.exe")
	if err := os.WriteFile(gameExe, []byte("test game"), 0o600); err != nil {
		t.Fatal(err)
	}
	gamesExe := filepath.Join(root, "1.6.0", "Games.exe")
	if err := os.MkdirAll(filepath.Dir(gamesExe), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{filepath.Join(root, "Launcher.exe"), gamesExe} {
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	legacy := filepath.Join(cacheRoot, "packages", "legacy-3dmigoto", cfg.LegacyRuntime)
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	contents := map[string]string{"3DMigoto Loader.exe": "loader", "d3d11.dll": "legacy DLL"}
	source := LegacyRuntimeSource{ZipSHA256: "test zip", Files: map[string]string{}}
	for name, content := range contents {
		if err := os.WriteFile(filepath.Join(legacy, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		source.Files[name] = hashBytes([]byte(content))
	}
	sourceData, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "source.json"), sourceData, 0o600); err != nil {
		t.Fatal(err)
	}
	helper := &recordingLaunchHelper{warnings: []string{"Could not verify legacy DLL in game process"}}
	locked := filepath.Join(cfg.ImporterFolder, "Mods", "locked.ini")
	if restore != "unused" {
		if err := os.MkdirAll(filepath.Dir(locked), 0o700); err != nil {
			t.Fatal(err)
		}
		for name, content := range map[string]string{"locked.ini": "[TextureOverrideTest]\n", "rogue.ini": "[Loader]\n"} {
			if err := os.WriteFile(filepath.Join(filepath.Dir(locked), name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		user, err := windows.GetCurrentProcessToken().GetTokenUser()
		if err != nil {
			t.Fatal(err)
		}
		sid := "*" + user.User.Sid.String()
		if output, err := exec.Command("icacls", locked, "/deny", sid+":(RD)").CombinedOutput(); err != nil {
			t.Fatalf("deny fixture access: %v (%s)", err, output)
		}
		t.Cleanup(func() { _ = exec.Command("icacls", locked, "/remove:d", sid).Run() })
		helper.applyFiles = func(_ context.Context, ops []elevated.FileOp) error {
			if len(ops) != 1 || ops[0].Kind != elevated.FileOpResetAccess {
				t.Fatalf("unexpected restore operations: %v", ops)
			}
			if restore == "failed" {
				return errors.New("fixture access restore rejected")
			}
			output, err := exec.Command("icacls", locked, "/remove:d", sid).CombinedOutput()
			if err != nil {
				t.Fatalf("restore fixture access: %v (%s)", err, output)
			}
			return nil
		}
	}
	var logs bytes.Buffer
	log := infra.NewLogWithOptions(infra.LogOptions{Writer: &logs, DisableFile: true})
	optimized := 0
	var failedStages, stages []string
	var warnings []string
	service := NewWithOptions(Options{Elevated: helper, Log: log, EventEmit: func(name string, data ...any) {
		if name == "xxmi:launch-progress" {
			progress := data[0].(LaunchProgress)
			stages = append(stages, progress.Stage)
			if progress.StepFailed {
				failedStages = append(failedStages, progress.Stage)
			}
			if progress.Warning != "" {
				warnings = append(warnings, progress.Warning)
			}
			if progress.Optimized > 0 {
				optimized = progress.Optimized
			}
		}
	}})
	service.UseAppData(data)
	service.UseClient(client)
	service.launchSettings = &fakeLaunch{}
	service.findProcess = noGameProcess
	service.gryphlinkFolders = func() []string { return nil }
	useBuiltinLauncher(t, service)
	var runtimeUpdates []string
	service.UseModRuntimeUpdate(func(_ context.Context, importer string) error {
		runtimeUpdates = append(runtimeUpdates, importer)
		return errors.New("fixture mod runtime update failed")
	})
	if err := service.SaveImporterConfig(ctx, "EFMI", cfg); err != nil {
		t.Fatal(err)
	}
	disabled := "false"
	if err := client.Settings.Upsert(ctx, "xxmi_auto_update", &disabled); err != nil {
		t.Fatal(err)
	}
	if logging == "session" {
		session := map[string]*diagnosticsRecord{"EFMI": {
			State: DiagnosticsArmed, Level: DiagnosticsDebug, ImporterFolder: cfg.ImporterFolder,
		}}
		if err := service.storeDiagnostics(ctx, session); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.StartGameWithOptions(ctx, "EFMI", LaunchOptions{KeepLogging: logging != ""}); err != nil {
		t.Fatal(err)
	}
	want := []string{"pre-launch", "resolve-game", "auto-update", "launch-guard", "xcmd-prelaunch",
		"ensure-runtime", "deploy-runtime", "validate-runtime", "update-ini", "mod-runtimes", "mod-runtimes",
		"ini-optimizer", "ini-optimizer", "game-tweaks", "elevate", "inject-launch", "inject-launch", "post-load",
		"finish"}
	if restore == "failed" {
		want = slices.Insert(want, 13, "ini-optimizer")
	}
	if !slices.Equal(stages, want) {
		t.Fatalf("launch stages = %v; want %v", stages, want)
	}
	if !slices.Equal(failedStages, []string{"mod-runtimes"}) {
		t.Fatalf("recoverable launch failures = %v, want mod-runtimes", failedStages)
	}
	if !slices.Equal(runtimeUpdates, []string{"EFMI"}) {
		t.Fatalf("mod runtime updates = %v, want one for EFMI that does not stop the launch", runtimeUpdates)
	}
	if restore == "failed" {
		if len(warnings) != 2 || !strings.Contains(warnings[0], locked) || warnings[1] != helper.warnings[0] {
			t.Fatalf("launch warnings = %v, want skipped file and helper warning", warnings)
		}
		if !strings.Contains(logs.String(), "fixture access restore rejected") ||
			!strings.Contains(logs.String(), "restore-importer-access") {
			t.Fatalf("restore failure lost its cause: %s", logs.String())
		}
	} else if !slices.Equal(warnings, helper.warnings) {
		t.Fatalf("launch warnings = %v; want %v", warnings, helper.warnings)
	}
	if restore != "unused" && optimized != 1 {
		t.Fatalf("optimized = %d, want the change applied before the access restore", optimized)
	}
	if helper.calls != 1 || helper.spec.Mode != inject.ModeLegacy || helper.spec.StartExe != gameExe ||
		helper.spec.ParentExe != gamesExe || helper.spec.LegacyLoader.Path != filepath.Join(cfg.ImporterFolder, "3DMigoto Loader.exe") {
		t.Fatalf("helper calls = %d, spec = %+v", helper.calls, helper.spec)
	}
	wantWindow := 0
	if logging != "" {
		wantWindow = loggingWindowTimeoutSeconds
	}
	if helper.spec.WindowTimeoutSeconds != wantWindow {
		t.Fatalf("window timeout = %d, want %d with logging %q", helper.spec.WindowTimeoutSeconds, wantWindow, logging)
	}
	if helper.leases != 1 || helper.released != 1 {
		t.Fatalf(
			"helper leases = %d, released = %d; want one lease held for the launch",
			helper.leases,
			helper.released,
		)
	}
	stored, err := service.GetImporterConfig(ctx, "EFMI")
	if err != nil || stored.LaunchCount != 1 {
		t.Fatalf("stored launch count = %d, err = %v", stored.LaunchCount, err)
	}
}
