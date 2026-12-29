package xxmi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

func TestDefenderInstallationPolicy(t *testing.T) {
	for _, tc := range []struct {
		name         string
		set, enabled bool
		wantAttempts int
	}{
		{name: "default"},
		{name: "explicitly disabled", set: true},
		{name: "unavailable", set: true, enabled: true, wantAttempts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			dll := testCustomDLLImage("official")
			service, client, _ := newProviderTestService(t, []providerTestRelease{
				{
					tag:    "v2.0.0",
					data:   dll,
					digest: providerTestDigest(dll),
					companions: map[string][]byte{
						providerLoaderName:   testCustomDLLImage("loader"),
						providerCompilerName: testCustomDLLImage("compiler"),
					},
				},
			})
			if tc.set {
				if err := service.SetDefenderAutoExclusions(ctx, tc.enabled); err != nil {
					t.Fatal(err)
				}
			}
			attempts := 0
			service.defender.exclude = func(context.Context, elevated.XXMIDLLExclusion, elevated.RecordXXMIDLLExclusion) (
				elevated.FinishXXMIDLLExclusion, error,
			) {
				attempts++
				return nil, elevated.ErrDefenderUnavailable
			}
			if err := service.SetSharedLibsProvider(ctx, "myparsleycat"); err != nil {
				t.Fatal(err)
			}
			assertFileContent(t, filepath.Join(providerTestCache(t, service, "2.0.0"), customDLLName), string(dll))
			if attempts != tc.wantAttempts {
				t.Fatalf("helper calls = %d, want %d", attempts, tc.wantAttempts)
			}
			rows, err := client.AppState.ListByPrefix(ctx, "xxmi:defender-")
			if err != nil || len(rows) != 0 {
				t.Fatalf("unexpected ownership: %v, %v", rows, err)
			}
		})
	}
}

func TestDefenderDisableRetriesCleanup(t *testing.T) {
	ctx := t.Context()
	service, client, _ := newProviderTestService(t, nil)
	enableDefenderForTest(t, service)
	key := defenderImporterPrefix + "SRMI"
	if err := client.AppState.Upsert(ctx, key, t.TempDir(), ""); err != nil {
		t.Fatal(err)
	}
	service.defender.removeImporter = func(context.Context, string) error { return elevated.ErrDefenderUnavailable }
	if err := service.SetDefenderAutoExclusions(ctx, false); !errors.Is(err, elevated.ErrDefenderUnavailable) {
		t.Fatalf("disable: %v", err)
	}
	overview, err := service.GetOverview(ctx)
	if err != nil || overview.DefenderAutoExclusions {
		t.Fatalf("automatic exclusions after failed cleanup = %v, %v", overview.DefenderAutoExclusions, err)
	}
	if !overview.DefenderCleanupPending {
		t.Fatal("unremoved exclusion is not visible")
	}
	service.defender.removeImporter = func(context.Context, string) error { return nil }
	if err := service.SetDefenderAutoExclusions(ctx, false); err != nil {
		t.Fatal(err)
	}
	overview, err = service.GetOverview(ctx)
	if err != nil || overview.DefenderCleanupPending || overview.DefenderAutoExclusions {
		t.Fatalf(
			"retry: pending %v, enabled %v, %v",
			overview.DefenderCleanupPending,
			overview.DefenderAutoExclusions,
			err,
		)
	}
}

func TestDefenderDeclineStopsSharedDownload(t *testing.T) {
	ctx := t.Context()
	var releases []providerTestRelease
	for _, version := range []string{"2.0.1", "2.0.0"} {
		dll := testCustomDLLImage(version)
		releases = append(releases, providerTestRelease{
			tag: "v" + version, data: dll, digest: providerTestDigest(dll),
			companions: map[string][]byte{
				providerLoaderName:   testCustomDLLImage("loader"),
				providerCompilerName: testCustomDLLImage("compiler"),
			},
		})
	}
	service, _, _ := newProviderTestService(t, releases)
	enableDefenderForTest(t, service)
	cfg, err := DefaultImporterConfig("ZZMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.Mode, cfg.XXMIVersion = true, RuntimeXXMI, VersionPin{Pinned: "2.0.0"}
	if err := service.SaveImporterConfig(ctx, "ZZMI", cfg); err != nil {
		t.Fatal(err)
	}

	var calls []string
	service.defender.exclude = func(_ context.Context, request elevated.XXMIDLLExclusion,
		_ elevated.RecordXXMIDLLExclusion,
	) (elevated.FinishXXMIDLLExclusion, error) {
		calls = append(calls, request.Version)
		return nil, windows.ERROR_CANCELLED
	}
	err = service.SetSharedLibsProvider(ctx, "myparsleycat")
	if !errors.Is(err, windows.ERROR_CANCELLED) || !infra.IsCancellationError(err) || len(calls) != 1 {
		t.Fatalf("requested versions %v, err=%v", calls, err)
	}
}

func TestDefenderDisableStopsAfterCancellation(t *testing.T) {
	ctx := t.Context()
	service, client, _ := newProviderTestService(t, nil)
	enableDefenderForTest(t, service)
	key := defenderImporterPrefix + "SRMI"
	folder := t.TempDir()
	if err := client.AppState.Upsert(ctx, key, folder, ""); err != nil {
		t.Fatal(err)
	}
	prior := pendingDLLExclusion{
		Target: elevated.XXMIDLLExclusion{
			ImporterFolder: folder, File: customDLLName, Staging: installTemporaryName(installWriteTempPrefix),
		},
		Ownership: elevated.XXMIDLLExclusionOwnership{Staging: true},
		Confirmed: true,
	}
	if err := prior.persist(ctx, client, defenderPendingPrefix+key+":test"); err != nil {
		t.Fatal(err)
	}

	service.defender.removePending = func(context.Context, elevated.XXMIDLLExclusion, elevated.XXMIDLLExclusionOwnership) (
		*elevated.XXMIDLLExclusionOwnership, error,
	) {
		return nil, windows.ERROR_CANCELLED
	}
	calls := 0
	service.defender.removeImporter = func(context.Context, string) error {
		calls++
		return windows.ERROR_CANCELLED
	}
	err := service.SetDefenderAutoExclusions(ctx, false)
	if !errors.Is(err, windows.ERROR_CANCELLED) || calls != 0 || !infra.IsCancellationError(err) {
		t.Fatalf("additional calls after cancel=%d err=%v", calls, err)
	}
	overview, err := service.GetOverview(ctx)
	if err != nil || !overview.DefenderCleanupPending || overview.DefenderAutoExclusions {
		t.Fatalf("pending=%t enabled=%t err=%v", overview.DefenderCleanupPending, overview.DefenderAutoExclusions, err)
	}
}

func TestDefenderUnavailableKeepsPriorCleanupRequired(t *testing.T) {
	ctx := t.Context()
	dll := testCustomDLLImage("official")
	service, client, _ := newProviderTestService(t, []providerTestRelease{{
		tag: "v2.0.0", data: dll, digest: providerTestDigest(dll),
		companions: map[string][]byte{
			providerLoaderName: testCustomDLLImage("loader"), providerCompilerName: testCustomDLLImage("compiler"),
		},
	}})
	enableDefenderForTest(t, service)
	prior := pendingDLLExclusion{
		Target:    elevated.XXMIDLLExclusion{Package: providerTestPackage, Version: "2.0.0", File: providerLoaderName},
		Ownership: elevated.XXMIDLLExclusionOwnership{Final: true},
		Confirmed: true,
	}
	row, err := defenderCacheExclusion(prior.Target)
	if err != nil {
		t.Fatal(err)
	}
	if err := prior.persist(ctx, client, defenderPendingPrefix+row.Key+":test"); err != nil {
		t.Fatal(err)
	}
	service.defender.exclude = func(context.Context, elevated.XXMIDLLExclusion, elevated.RecordXXMIDLLExclusion) (
		elevated.FinishXXMIDLLExclusion, error,
	) {
		return nil, elevated.ErrDefenderUnavailable
	}
	removals := 0
	service.defender.removePending = func(context.Context, elevated.XXMIDLLExclusion, elevated.XXMIDLLExclusionOwnership) (
		*elevated.XXMIDLLExclusionOwnership, error,
	) {
		removals++
		return nil, errors.New("prior cleanup failed")
	}

	err = service.SetSharedLibsProvider(ctx, "myparsleycat")
	if !errors.Is(err, ErrDefenderOperation) || removals != 1 {
		t.Errorf("install=%v, cleanup calls=%d", err, removals)
	}
	overview, err := service.GetOverview(ctx)
	if err != nil || !overview.DefenderCleanupPending || !overview.DefenderAutoExclusions {
		t.Fatalf("pending=%t enabled=%t err=%v", overview.DefenderCleanupPending, overview.DefenderAutoExclusions, err)
	}
}

func enableDefenderForTest(t *testing.T, service *XXMI) {
	t.Helper()
	if err := service.SetDefenderAutoExclusions(t.Context(), true); err != nil {
		t.Fatal(err)
	}
}

func TestProviderVerifiesAndProtectsDLLBeforeFirstWrite(t *testing.T) {
	for _, tc := range []struct {
		name       string
		unattested string
	}{
		{name: "enabled"},
		{name: "unverified DLL", unattested: customDLLName},
		{name: "unverified companion", unattested: "dxil.dll"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dll := testCustomDLLImage("official")
			next := testCustomDLLImage("next official")
			service, _, _ := newProviderTestService(t, []providerTestRelease{
				{tag: "v0.2.0", data: dll, digest: providerTestDigest(dll),
					companions: map[string][]byte{"dxil.dll": testCustomDLLImage("companion")},
					unattested: tc.unattested == customDLLName, unattestedFile: tc.unattested},
				{tag: "v0.2.1", data: next, digest: providerTestDigest(next)},
			})
			ctx := t.Context()
			cache := providerTestCache(t, service, "0.2.0")
			assertNoDLL := func() {
				matches, err := filepath.Glob(filepath.Join(filepath.Dir(cache), "*.tmp-*", "*.dll*"))
				if err != nil || len(matches) != 0 {
					t.Fatalf("DLL reached the disk before verification: %v, error = %v", matches, err)
				}
			}
			service.eventEmit = func(name string, values ...any) {
				if name == "xxmi:package-progress" && values[0].(map[string]any)["stage"] == "downloaded" {
					assertNoDLL()
				}
			}
			var applied, removed []string
			enableDefenderForTest(t, service)
			service.defender.exclude = func(_ context.Context, request elevated.XXMIDLLExclusion,
				reserve elevated.RecordXXMIDLLExclusion,
			) (elevated.FinishXXMIDLLExclusion, error) {
				parent := filepath.Dir(cache)
				staged := emptyDefenderStage(t, filepath.Join(parent, request.Staging, request.File))
				assertFileContent(t, filepath.Join(parent, request.Version, request.File), "")
				applied = append(applied, request.Version+":"+request.File)
				if err := reserve(elevated.XXMIDLLExclusionOwnership{Final: true, Staging: true}, true); err != nil {
					return nil, err
				}
				return func(keep bool) (*elevated.XXMIDLLExclusionSettlement, error) {
					if !keep {
						t.Fatal("successful installation did not retain the cache exclusion")
					}
					installed, err := os.Stat(filepath.Join(parent, request.Version, request.File))
					if err != nil || !os.SameFile(staged, installed) {
						t.Fatalf("installed DLL did not reuse the verified staging file: %v, %v", installed, err)
					}
					return &elevated.XXMIDLLExclusionSettlement{Retained: true}, nil
				}, nil
			}
			service.defender.removeCache = func(_ context.Context, request elevated.XXMIDLLExclusion) error {
				removed = append(removed, request.Version+":"+request.File)
				return nil
			}

			err := service.EnsureLibsProvider(ctx, "myparsleycat", "0.2.0")
			if tc.unattested != "" {
				if err == nil || len(applied) != 0 {
					t.Fatalf("install error = %v, exclusions = %v", err, applied)
				}
				if _, err := os.Stat(cache); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("failed installation committed a cache: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertFileContent(t, filepath.Join(cache, customDLLName), string(dll))
			if err := service.EnsureLibsProvider(ctx, "myparsleycat", "0.2.1"); err != nil {
				t.Fatal(err)
			}
			assertFileContent(t, filepath.Join(providerTestCache(t, service, "0.2.1"), customDLLName), string(next))
			want := []string{"0.2.0:d3d11.dll", "0.2.0:dxil.dll", "0.2.1:d3d11.dll"}
			if !slices.Equal(applied, want) {
				t.Fatalf("exclusions = %v", applied)
			}
			if err := service.SetDefenderAutoExclusions(ctx, false); err != nil || !slices.Equal(removed, want) {
				t.Fatalf("remove automatic exclusions: %v, removed = %v", err, removed)
			}
		})
	}
}

func emptyDefenderStage(t *testing.T, path string) os.FileInfo {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	info, statErr := file.Stat()
	if err := errors.Join(statErr, file.Close()); err != nil || info.Size() != 0 {
		t.Fatalf("expected empty staging file before exclusion: %v, %v", info, err)
	}
	return info
}

func TestSpectrumArchiveIsVerifiedWithoutWritingItToDisk(t *testing.T) {
	const version = "1.1.7"
	service, _, _ := newProviderTestService(t, []providerTestRelease{{
		tag: "v" + version, signed: true, data: []byte("package with a bad signature"),
	}})
	root, err := service.cacheRoot()
	if err != nil {
		t.Fatal(err)
	}
	downloaded := false
	service.eventEmit = func(name string, values ...any) {
		if name != "xxmi:package-progress" || values[0].(map[string]any)["stage"] != "downloaded" {
			return
		}
		downloaded = true
		files, err := filepath.Glob(filepath.Join(root, "packages", "xxmi-libs", version+".tmp-*", "package.zip*"))
		if err != nil || len(files) != 0 {
			t.Fatalf("unverified SpectrumQT archive reached the disk: %v, error = %v", files, err)
		}
	}
	err = service.EnsureLibsVersion(t.Context(), version)
	if !downloaded || err == nil || !strings.Contains(err.Error(), "signature verification failed") {
		t.Fatalf("downloaded = %v, error = %v", downloaded, err)
	}
}

func TestProviderUpdateReplacesBlockedCacheWithoutDefenderEvents(t *testing.T) {
	ctx := t.Context()
	dll := testCustomDLLImage("cached official release")
	service, _, _ := newProviderTestService(t, []providerTestRelease{{
		tag: "v2.3.0", data: dll, digest: providerTestDigest(dll),
		companions: map[string][]byte{
			providerLoaderName: testCustomDLLImage("loader"), providerCompilerName: testCustomDLLImage("compiler"),
		},
	}})
	spec, _ := lookupOverlayPackage(providerTestPackage)
	if _, err := service.ensureProviderDLL(ctx, spec, "2.3.0"); err != nil {
		t.Fatal(err)
	}
	cfg, err := DefaultImporterConfig("SRMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.LibsProvider = true, spec.id
	if err := service.SaveImporterConfig(ctx, "SRMI", cfg); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(cfg.ImporterFolder, runtimeManifestName), []byte(
		`{"mode":"xxmi","source":"xxmi-libs-myparsleycat@3.0.0","provider":"xxmi-libs-myparsleycat@3.0.0"}`,
	))
	dllPath := filepath.Join(providerTestCache(t, service, "2.3.0"), customDLLName)
	service.readProviderCache = func(string, libsProviderSpec, string) (*providerRelease, error) {
		return nil, &os.PathError{Op: "open", Path: dllPath, Err: windows.ERROR_VIRUS_INFECTED}
	}
	kept := 0
	enableDefenderForTest(t, service)
	service.defender.exclude = func(_ context.Context, files elevated.XXMIDLLExclusion,
		reserve elevated.RecordXXMIDLLExclusion,
	) (elevated.FinishXXMIDLLExclusion, error) {
		service.readProviderCache = readProviderRelease
		if err := reserve(elevated.XXMIDLLExclusionOwnership{Final: true, Staging: true}, true); err != nil {
			return nil, err
		}
		return func(keep bool) (*elevated.XXMIDLLExclusionSettlement, error) {
			if keep {
				kept++
			}
			return &elevated.XXMIDLLExclusionSettlement{Retained: keep}, nil
		}, nil
	}
	installed, err := service.InstallUpdates(ctx, "", []string{providerTestPackage})
	if err != nil || !slices.Equal(installed, []string{providerTestPackage}) || kept != 3 {
		t.Fatalf("update = %v, error = %v, exclusions kept = %d", installed, err, kept)
	}
	assertFileContent(t, dllPath, string(dll))
}

func TestUnsafeModeRetainsOnlyOfficialImporterExclusion(t *testing.T) {
	ctx := t.Context()
	dll := testCustomDLLImage("official")
	service, _, _ := newProviderTestService(t, []providerTestRelease{{
		tag: "v2.0.0", data: dll, digest: providerTestDigest(dll),
		companions: map[string][]byte{
			providerLoaderName: testCustomDLLImage("loader"), providerCompilerName: testCustomDLLImage("compiler"),
		},
	}})
	service.findProcess = noGameProcess
	folder, err := platform.FinalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dllPath := filepath.Join(folder, customDLLName)
	writeTestFile(t, filepath.Join(folder, "d3dx.ini"), []byte("[Loader]"))
	if err := service.EnableImporter(ctx, "SRMI", folder); err != nil {
		t.Fatal(err)
	}
	cfg, err := service.GetImporterConfig(ctx, "SRMI")
	if err != nil {
		t.Fatal(err)
	}
	var kept []bool
	removed := 0
	enableDefenderForTest(t, service)
	service.defender.exclude = func(_ context.Context, target elevated.XXMIDLLExclusion,
		reserve elevated.RecordXXMIDLLExclusion,
	) (elevated.FinishXXMIDLLExclusion, error) {
		if target.ImporterFolder == "" {
			return func(bool) (*elevated.XXMIDLLExclusionSettlement, error) {
				return &elevated.XXMIDLLExclusionSettlement{}, nil
			}, nil
		}
		if target.ImporterFolder != folder || target.File != customDLLName {
			t.Fatalf("unexpected importer exclusion %+v", target)
		}
		for _, name := range []string{target.File, target.Staging} {
			assertFileContent(t, filepath.Join(folder, name), "")
		}
		if err := reserve(elevated.XXMIDLLExclusionOwnership{Final: true, Staging: true}, true); err != nil {
			return nil, err
		}
		return func(keep bool) (*elevated.XXMIDLLExclusionSettlement, error) {
			kept = append(kept, keep)
			assertFileContent(t, dllPath, string(dll))
			return &elevated.XXMIDLLExclusionSettlement{Retained: keep}, nil
		}, nil
	}
	service.defender.removeImporter = func(_ context.Context, path string) error {
		if path != folder {
			t.Fatalf("unexpected importer removal path %q", path)
		}
		removed++
		return nil
	}
	deployment, err := service.deployRuntime(ctx, "SRMI", cfg, runtimeDeploy, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateLaunchRuntime(cfg, deployment); err != nil {
		t.Fatal(err)
	}
	cfg.Migoto.UnsafeMode = true
	if err := service.SaveImporterConfig(ctx, "SRMI", cfg); err != nil {
		t.Fatal(err)
	}
	if removed != 0 {
		t.Fatalf("switching to UnsafeMode removed %d exclusions", removed)
	}
	if err := os.Remove(dllPath); err != nil {
		t.Fatal(err)
	}
	repair := cfg
	repair.Migoto.UnsafeMode = false
	if _, err := service.deployRuntime(ctx, "SRMI", repair, runtimeRepair, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dllPath); err != nil {
		t.Fatal(err)
	}
	if _, err := service.deployRuntime(ctx, "SRMI", cfg, runtimeDeploy, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kept, []bool{true, true, true}) {
		t.Fatalf("kept importer exclusions after safe deploy, unsafe repair and unsafe deploy = %v", kept)
	}
	userDLL := testCustomDLLImage("user managed")
	writeTestFile(t, dllPath, userDLL)
	if _, err := service.deployRuntime(ctx, "SRMI", cfg, runtimeDeploy, nil); err != nil {
		t.Fatal(err)
	}
	if len(kept) != 3 || removed != 1 {
		t.Fatalf("user DLL inherited an app exclusion: finalized = %v, removed = %d", kept, removed)
	}
	assertFileContent(t, dllPath, string(userDLL))
}

func TestDefenderWatcherRevokesReplacedImporterDLL(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service := New()
	client := newXXMITestClient(t)
	service.UseClient(client)
	folder, err := platform.FinalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	official := testCustomDLLImage("official DLL")
	dll := filepath.Join(folder, customDLLName)
	writeTestFile(t, dll, official)
	row, err := newDefenderImporterExclusion("APMI", folder, hashBytes(official))
	if err != nil {
		t.Fatal(err)
	}
	if err := client.AppState.ApplyBatch(ctx, []db.AppStateRow{row}, nil); err != nil {
		t.Fatal(err)
	}
	removed := make(chan string, 1)
	service.defender.removeImporter = func(_ context.Context, path string) error {
		removed <- path
		return nil
	}
	folders, err := service.checkDefenderImporterExclusions(ctx)
	if err != nil || len(folders) != 1 || len(removed) != 0 {
		t.Fatalf("verified DLL was not retained: %v, %v", folders, err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.watchDefenderImporterExclusions(ctx)
	}()
	defer func() { cancel(); <-done }()
	writeTestFile(t, dll, testCustomDLLImage("user DLL"))
	select {
	case path := <-removed:
		if !platform.SamePathFold(path, folder) {
			t.Fatalf("removed a different exception: %q", path)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("externally replaced DLL retained its Defender exception")
	}
	service.defenderMu.Lock()
	stored, err := client.AppState.Get(ctx, row.Key)
	service.defenderMu.Unlock()
	if err != nil || stored != nil {
		t.Fatalf("removed exception still recorded: %+v, %v", stored, err)
	}
}

func TestDefenderWatcherDetectsReplacedImporterFolder(t *testing.T) {
	ctx := t.Context()
	service := New()
	client := newXXMITestClient(t)
	service.UseClient(client)
	parent, err := platform.FinalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(parent, "Importer")
	official := testCustomDLLImage("official DLL")
	writeTestFile(t, filepath.Join(folder, customDLLName), official)
	row, err := newDefenderImporterExclusion("APMI", folder, hashBytes(official))
	if err != nil {
		t.Fatal(err)
	}
	if err := client.AppState.ApplyBatch(ctx, []db.AppStateRow{row}, nil); err != nil {
		t.Fatal(err)
	}
	removed := ""
	service.defender.removeImporter = func(_ context.Context, path string) error {
		removed = path
		return nil
	}

	reopen := make(chan struct{}, 1)
	watch, err := watchDefenderImporterFolders([]string{folder}, func(replaced bool) {
		if replaced {
			select {
			case reopen <- struct{}{}:
			default:
			}
		}
	}, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = watch.Close() })
	if err := os.Rename(folder, filepath.Join(parent, "Previous")); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(folder, customDLLName), testCustomDLLImage("different DLL"))
	select {
	case <-reopen:
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher missed the importer folder replacement")
	}
	if _, err := service.checkDefenderImporterExclusions(ctx); err != nil || !platform.SamePathFold(removed, folder) {
		t.Fatalf("replacement exclusion removal = %q, %v", removed, err)
	}
}

func TestDefenderWatcherReconcilesLegacyImporterExclusions(t *testing.T) {
	ctx := t.Context()
	official := testCustomDLLImage("official DLL")
	service, client, _ := newProviderTestService(t, []providerTestRelease{{
		tag: "v2.0.0", data: official, digest: providerTestDigest(official),
		companions: map[string][]byte{
			providerLoaderName: testCustomDLLImage("loader"), providerCompilerName: testCustomDLLImage("compiler"),
		},
	}})
	service.findProcess = noGameProcess
	parent, err := platform.FinalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder, missing := filepath.Join(parent, "EFMI"), filepath.Join(parent, "SRMI")
	writeTestFile(t, filepath.Join(folder, "d3dx.ini"), []byte("[Loader]"))
	writeTestFile(t, filepath.Join(missing, "d3dx.ini"), []byte("[Loader]"))
	if err := service.EnableImporter(ctx, "EFMI", folder); err != nil {
		t.Fatal(err)
	}
	if err := service.EnableImporter(ctx, "SRMI", missing); err != nil {
		t.Fatal(err)
	}
	cfg, err := service.GetImporterConfig(ctx, "EFMI")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.deployRuntime(ctx, "EFMI", cfg, runtimeDeploy, nil); err != nil {
		t.Fatal(err)
	}
	row := db.AppStateRow{Key: defenderImporterPrefix + "EFMI", Value: folder}
	stale := db.AppStateRow{Key: defenderImporterPrefix + "SRMI", Value: missing}
	if err := client.AppState.ApplyBatch(ctx, []db.AppStateRow{row, stale}, nil); err != nil {
		t.Fatal(err)
	}
	var removed []string
	service.defender.removeImporter = func(_ context.Context, path string) error {
		removed = append(removed, path)
		return nil
	}

	if _, err := service.checkDefenderImporterExclusions(ctx); err != nil || !slices.Equal(removed, []string{missing}) {
		t.Fatalf("legacy exclusions removed = %v, %v", removed, err)
	}
	if old, err := client.AppState.Get(ctx, stale.Key); err != nil || old != nil {
		t.Fatalf("stale ownership = %+v, %v", old, err)
	}
	saved, err := client.AppState.Get(ctx, row.Key)
	if err != nil || saved == nil {
		t.Fatalf("verified ownership = %+v, %v", saved, err)
	}
	entry, err := readDefenderImporterExclusion(*saved)
	if err != nil || entry.SHA256 != hashBytes(official) {
		t.Fatalf("migrated ownership = %+v, %v", entry, err)
	}

	writeTestFile(t, filepath.Join(folder, customDLLName), testCustomDLLImage("user DLL"))
	if _, err := service.checkDefenderImporterExclusions(
		ctx,
	); err != nil ||
		!slices.Equal(removed, []string{missing, folder}) {
		t.Fatalf("migrated exclusion removal = %v, %v", removed, err)
	}
}

func TestFailedDefenderApplyPreventsCacheInstallAndRemainsRecoverable(t *testing.T) {
	for _, test := range []struct {
		name      string
		confirmed bool
	}{
		{name: "no apply response"},
		{name: "apply response confirms remaining ownership", confirmed: true},
	} {
		t.Run(test.name, func(t *testing.T) { testFailedDefenderApply(t, test.confirmed) })
	}
}

func TestDefenderPartialRollbackPreservesReplacementFinalRule(t *testing.T) {
	ctx, client, service, _ := newImportTest(t)
	request := elevated.XXMIDLLExclusion{ImporterFolder: t.TempDir(), File: customDLLName,
		Staging: installTemporaryName(installWriteTempPrefix)}
	final := db.AppStateRow{Key: defenderImporterPrefix + "SRMI", Value: request.ImporterFolder}
	stagingErr := errors.New("staging cleanup failed")
	stage := elevated.XXMIDLLExclusionOwnership{Staging: true}
	service.defender.exclude = func(_ context.Context, _ elevated.XXMIDLLExclusion,
		record elevated.RecordXXMIDLLExclusion,
	) (elevated.FinishXXMIDLLExclusion, error) {
		if err := record(elevated.XXMIDLLExclusionOwnership{Final: true, Staging: true}, true); err != nil {
			return nil, err
		}
		return func(keep bool) (*elevated.XXMIDLLExclusionSettlement, error) {
			if keep {
				t.Fatal("rollback requested retention")
			}
			return &elevated.XXMIDLLExclusionSettlement{Remaining: stage}, stagingErr
		}, nil
	}
	finish, err := service.beginTrackedDLLExclusion(ctx, client, request, final)
	if err != nil {
		t.Fatal(err)
	}
	if err := finish(false); !errors.Is(err, stagingErr) {
		t.Fatalf("rollback error = %v", err)
	}
	removedStaging := false
	service.defender.removePending = func(_ context.Context, target elevated.XXMIDLLExclusion,
		owned elevated.XXMIDLLExclusionOwnership,
	) (*elevated.XXMIDLLExclusionOwnership, error) {
		if target != request || owned != stage {
			t.Fatalf("retry would remove a replacement final rule: %+v %+v", target, owned)
		}
		removedStaging = true
		return &elevated.XXMIDLLExclusionOwnership{}, nil
	}
	if err := service.SetDefenderAutoExclusions(ctx, false); err != nil || !removedStaging {
		t.Fatalf("explicit cleanup removed staging = %v, error = %v", removedStaging, err)
	}
}

func testFailedDefenderApply(t *testing.T, confirmed bool) {
	t.Helper()
	ctx := t.Context()
	dll := testCustomDLLImage("official")
	service, client, _ := newProviderTestService(t, []providerTestRelease{{
		tag: "v0.2.0", data: dll, digest: providerTestDigest(dll),
	}})
	ownership := elevated.XXMIDLLExclusionOwnership{Final: true, Staging: true}
	var reserved elevated.XXMIDLLExclusion
	applyErr := errors.New("Defender apply and immediate cleanup failed")
	enableDefenderForTest(t, service)
	service.defender.exclude = func(ctx context.Context, target elevated.XXMIDLLExclusion,
		reserve elevated.RecordXXMIDLLExclusion,
	) (elevated.FinishXXMIDLLExclusion, error) {
		reserved = target
		if err := reserve(ownership, false); err != nil {
			return nil, err
		}
		rows, err := client.AppState.ListByPrefix(ctx, defenderPendingPrefix+defenderCachePrefix)
		if err != nil || len(rows) != 1 {
			t.Fatalf("exclusion must be recorded before applying it: %v, %v", rows, err)
		}
		if confirmed {
			if err := reserve(ownership, true); err != nil {
				return nil, err
			}
		}
		return nil, applyErr
	}
	if err := service.EnsureLibsProvider(ctx, "myparsleycat", "0.2.0"); !errors.Is(err, applyErr) {
		t.Fatalf("install returned %v, want %v", err, applyErr)
	}
	cache := providerTestCache(t, service, "0.2.0")
	for _, path := range []string{cache, filepath.Join(filepath.Dir(cache), reserved.Staging)} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("failed install left %s: %v", path, err)
		}
	}
	var removed elevated.XXMIDLLExclusionOwnership
	restarted := New()
	restarted.UseClient(client)
	restarted.defender.removePending = func(_ context.Context, target elevated.XXMIDLLExclusion,
		owned elevated.XXMIDLLExclusionOwnership,
	) (*elevated.XXMIDLLExclusionOwnership, error) {
		if target != reserved || owned.Final == owned.Staging {
			t.Fatalf("wrong cleanup target or ownership: %+v %+v", target, owned)
		}
		removed.Final = removed.Final || owned.Final
		removed.Staging = removed.Staging || owned.Staging
		return &elevated.XXMIDLLExclusionOwnership{}, nil
	}
	if err := restarted.SetDefenderAutoExclusions(ctx, false); err != nil ||
		removed != (elevated.XXMIDLLExclusionOwnership{Final: confirmed, Staging: confirmed}) {
		t.Fatalf("disable removed pending exclusion = %v, confirmed = %v, error = %v", removed, confirmed, err)
	}
	rows, err := client.AppState.ListByPrefix(ctx, defenderPendingPrefix)
	if err != nil || len(rows) != 0 {
		t.Fatalf("successful cleanup left pending state: %v, %v", rows, err)
	}
}

func TestVerifiedProviderCacheReconcilesLostDefenderFinish(t *testing.T) {
	for _, test := range []struct {
		name         string
		stillPresent bool
	}{
		{name: "helper rolled back"},
		{name: "helper retained final rule", stillPresent: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			const version = "0.2.0"
			ctx := t.Context()
			dll := testCustomDLLImage("official")
			service, client, downloads := newProviderTestService(t, []providerTestRelease{{
				tag: "v" + version, data: dll, digest: providerTestDigest(dll),
			}})
			attempts := 0
			enableDefenderForTest(t, service)
			service.defender.exclude = func(_ context.Context, target elevated.XXMIDLLExclusion,
				record elevated.RecordXXMIDLLExclusion,
			) (elevated.FinishXXMIDLLExclusion, error) {
				attempts++
				initial := attempts == 1
				if target.File != customDLLName || (target.Staging != "") != initial {
					t.Fatalf("attempt %d used the wrong target: %+v", attempts, target)
				}
				owned := elevated.XXMIDLLExclusionOwnership{Final: initial || !test.stillPresent, Staging: initial}
				if err := record(owned, false); err != nil {
					return nil, err
				}
				if err := record(owned, true); err != nil {
					return nil, err
				}
				return func(keep bool) (*elevated.XXMIDLLExclusionSettlement, error) {
					if !keep {
						t.Fatal("verified cache did not commit its exclusion")
					}
					if initial {
						return nil, errors.New("helper disconnected while settling")
					}
					return &elevated.XXMIDLLExclusionSettlement{Retained: owned.Final}, nil
				}, nil
			}
			stagingCleanups := 0
			service.defender.removePending = func(_ context.Context, _ elevated.XXMIDLLExclusion,
				owned elevated.XXMIDLLExclusionOwnership,
			) (*elevated.XXMIDLLExclusionOwnership, error) {
				if owned.Final || !owned.Staging || attempts != 2 {
					t.Fatalf("verified cache removed a final rule or cleaned staging before reconciliation: %+v", owned)
				}
				stagingCleanups++
				return &elevated.XXMIDLLExclusionOwnership{}, nil
			}
			if err := service.EnsureLibsProvider(ctx, "myparsleycat", version); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(providerTestCache(t, service, version), customDLLName)
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := service.EnsureLibsProvider(ctx, "myparsleycat", version); err != nil {
					t.Fatal(err)
				}
			}
			after, err := os.Stat(path)
			if err != nil || !os.SameFile(before, after) || downloads.Load() != 1 || attempts != 2 {
				t.Fatalf(
					"verified cache reuse: downloads = %d, exclusions = %d, stat error = %v",
					downloads.Load(),
					attempts,
					err,
				)
			}
			rows, err := pendingDefenderExclusions(ctx, client, defenderCachePrefix, false)
			if err != nil || len(rows) != 1 || rows[0].Ownership.Final || !rows[0].Ownership.Staging ||
				stagingCleanups != 0 {
				t.Fatalf("cache reuse must leave only staging cleanup for explicit removal: %v, %v", rows, err)
			}
			removed := false
			service.defender.removeCache = func(_ context.Context, target elevated.XXMIDLLExclusion) error {
				removed = target.File == customDLLName && target.Version == version
				return nil
			}
			if err := service.SetDefenderAutoExclusions(ctx, false); err != nil || !removed || stagingCleanups != 1 {
				t.Fatalf(
					"disable did not clear reconciled ownership: final = %v, staging = %d, %v",
					removed,
					stagingCleanups,
					err,
				)
			}
		})
	}
}

func TestStagingOnlyCacheStateDoesNotPromptBeforeImporterDeployment(t *testing.T) {
	const version = "2.0.0"
	ctx := withDLLExclusionAttempt(t.Context())
	dll := testCustomDLLImage("official")
	service, client, _ := newProviderTestService(t, []providerTestRelease{{
		tag: "v" + version, data: dll, digest: providerTestDigest(dll),
		companions: map[string][]byte{
			providerLoaderName: testCustomDLLImage("loader"), providerCompilerName: testCustomDLLImage("compiler"),
		},
	}})
	service.findProcess = noGameProcess
	folder := filepath.Join(t.TempDir(), "GIMI")
	writeTestFile(t, filepath.Join(folder, "d3dx.ini"), []byte("[Loader]"))
	if err := service.EnableImporter(ctx, "GIMI", folder); err != nil {
		t.Fatal(err)
	}
	if err := service.EnsureLibsProvider(ctx, "myparsleycat", version); err != nil {
		t.Fatal(err)
	}
	request := elevated.XXMIDLLExclusion{Package: providerTestPackage, Version: version, File: customDLLName,
		Staging: version + ".tmp-123"}
	final, err := defenderCacheExclusion(request)
	if err != nil {
		t.Fatal(err)
	}
	pending := pendingDLLExclusion{
		Target:    request,
		Confirmed: true,
		Ownership: elevated.XXMIDLLExclusionOwnership{Staging: true},
	}
	if err := pending.persist(ctx, client, defenderPendingPrefix+final.Key); err != nil {
		t.Fatal(err)
	}
	cleanup, importer := 0, 0
	service.defender.removePending = func(context.Context, elevated.XXMIDLLExclusion, elevated.XXMIDLLExclusionOwnership) (
		*elevated.XXMIDLLExclusionOwnership, error,
	) {
		cleanup++
		return nil, windows.ERROR_CANCELLED
	}
	enableDefenderForTest(t, service)
	service.defender.exclude = func(_ context.Context, target elevated.XXMIDLLExclusion,
		record elevated.RecordXXMIDLLExclusion,
	) (elevated.FinishXXMIDLLExclusion, error) {
		if target.ImporterFolder == "" {
			t.Fatalf("unexpected cache exclusion: %+v", target)
		}
		importer++
		if err := record(elevated.XXMIDLLExclusionOwnership{Final: true, Staging: true}, true); err != nil {
			return nil, err
		}
		return func(keep bool) (*elevated.XXMIDLLExclusionSettlement, error) {
			return &elevated.XXMIDLLExclusionSettlement{Retained: keep}, nil
		}, nil
	}
	if _, err := service.DeployRuntime(ctx, "GIMI"); err != nil || cleanup != 0 || importer != 1 {
		t.Fatalf(
			"pending cache staging interfered with deployment: cleanup = %d, importer = %d, error = %v",
			cleanup,
			importer,
			err,
		)
	}
	assertFileContent(t, filepath.Join(folder, customDLLName), string(dll))
}

func TestCachePruneKeepsFinalRulesWhenStagingCleanupFails(t *testing.T) {
	ctx := t.Context()
	service, client, _ := newProviderTestService(t, []providerTestRelease{
		{tag: "v1.1.7", signed: true}, {tag: "v1.2.0", signed: true},
	})
	useSignedSharedProvider(t, client)
	latest := "1.2.0"
	if err := client.Settings.Upsert(ctx, sharedLibsVersionKey, &latest); err != nil {
		t.Fatal(err)
	}
	if err := client.XXMIPackages.Upsert(
		ctx,
		db.XXMIPackageRow{Package: "xxmi-libs", LatestVersion: &latest},
	); err != nil {
		t.Fatal(err)
	}
	root, err := service.cacheRoot()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "packages", "xxmi-libs", "1.1.7", customDLLName)
	writeTestFile(t, path, []byte("cached runtime"))
	if err := os.MkdirAll(filepath.Join(root, "packages", "xxmi-libs", latest), 0o700); err != nil {
		t.Fatal(err)
	}
	request := elevated.XXMIDLLExclusion{
		Package: "xxmi-libs",
		Version: "1.1.7",
		File:    customDLLName,
		Staging: "1.1.7.tmp-123",
	}
	final, err := defenderCacheExclusion(request)
	if err != nil {
		t.Fatal(err)
	}
	pending := pendingDLLExclusion{
		Target:    request,
		Confirmed: true,
		Ownership: elevated.XXMIDLLExclusionOwnership{Staging: true},
	}
	if err := pending.persist(ctx, client, defenderPendingPrefix+final.Key); err != nil {
		t.Fatal(err)
	}
	if err := client.AppState.ApplyBatch(ctx, []db.AppStateRow{final}, nil); err != nil {
		t.Fatal(err)
	}
	stageErr := errors.New("old staging removal failed")
	service.defender.removePending = func(context.Context, elevated.XXMIDLLExclusion, elevated.XXMIDLLExclusionOwnership) (
		*elevated.XXMIDLLExclusionOwnership, error,
	) {
		return &pending.Ownership, stageErr
	}
	removedFinal := false
	service.defender.removeCache = func(context.Context, elevated.XXMIDLLExclusion) error {
		removedFinal = true
		return nil
	}
	if _, err := service.PruneLibsCache(ctx); !errors.Is(err, stageErr) {
		t.Fatalf("cache prune error = %v", err)
	}
	assertFileContent(t, path, "cached runtime")
	row, err := client.AppState.Get(ctx, final.Key)
	if err != nil || removedFinal || row == nil {
		t.Fatalf(
			"failed prune removed protection for the retained cache: removed = %v, row = %v, error = %v",
			removedFinal,
			row,
			err,
		)
	}
}

func TestRuntimeRepairProceedsWhenPriorDefenderStagingCleanupFails(t *testing.T) {
	ctx, client, service, _ := newImportTest(t)
	folder, err := platform.FinalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := service.EnableImporter(ctx, "SRMI", folder); err != nil {
		t.Fatal(err)
	}
	cfg, err := service.GetImporterConfig(ctx, "SRMI")
	if err != nil {
		t.Fatal(err)
	}
	dll := testCustomDLLImage("official")
	key := defenderImporterPrefix + "SRMI"
	prior := pendingDLLExclusion{
		Target: elevated.XXMIDLLExclusion{ImporterFolder: folder, File: customDLLName,
			Staging: installTemporaryName(installWriteTempPrefix)},
		Ownership: elevated.XXMIDLLExclusionOwnership{Staging: true}, Confirmed: true,
	}
	row, err := prior.row(defenderPendingPrefix + key)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.AppState.Upsert(ctx, row.Key, row.Value, row.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	service.defender.removePending = func(_ context.Context, target elevated.XXMIDLLExclusion,
		ownership elevated.XXMIDLLExclusionOwnership,
	) (*elevated.XXMIDLLExclusionOwnership, error) {
		t.Fatalf("repair attempted unrelated staging cleanup: %+v, %+v", target, ownership)
		return nil, windows.ERROR_CANCELLED
	}
	var fresh elevated.XXMIDLLExclusion
	enableDefenderForTest(t, service)
	service.defender.exclude = func(_ context.Context, target elevated.XXMIDLLExclusion,
		record elevated.RecordXXMIDLLExclusion,
	) (elevated.FinishXXMIDLLExclusion, error) {
		fresh = target
		if target.ImporterFolder != folder || target.Staging == prior.Target.Staging || target.Staging == "" {
			t.Fatalf("repair did not request a fresh exclusion: %+v", target)
		}
		if err := record(elevated.XXMIDLLExclusionOwnership{Final: true, Staging: true}, true); err != nil {
			return nil, err
		}
		return func(keep bool) (*elevated.XXMIDLLExclusionSettlement, error) {
			return &elevated.XXMIDLLExclusionSettlement{Retained: keep}, nil
		}, nil
	}
	dllPath := filepath.Join(folder, customDLLName)
	_, err = service.deployOfficialImporterDLL(ctx, "SRMI", cfg,
		runtimeFileSource{id: providerTestPackage + "@2.0.0", officialDLL: dll}, runtimeManifest{}, runtimeRepair, nil,
		func(staging *installTempFile) ([]string, error) {
			if staging == nil || staging.name != fresh.Staging {
				return nil, windows.ERROR_VIRUS_INFECTED
			}
			writeTestFile(t, dllPath, dll)
			return nil, nil
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, dllPath, string(dll))
	final, err := client.AppState.Get(ctx, key)
	if err != nil || final == nil {
		t.Fatalf("repair did not retain its final exclusion: %v, %v", final, err)
	}
	exclusion, err := readDefenderImporterExclusion(*final)
	if err != nil || !platform.SamePathFold(exclusion.Folder, folder) || exclusion.SHA256 != hashBytes(dll) {
		t.Fatalf("wrong retained exclusion: %+v, %v", exclusion, err)
	}
	remaining, err := client.AppState.Get(ctx, row.Key)
	if err != nil || remaining == nil || remaining.Value != row.Value {
		t.Fatalf("repair lost the prior staging cleanup record: %v, %v", remaining, err)
	}
}

func TestRestoreOfficialDLLKeepsExclusionAfterSavingSafeMode(t *testing.T) {
	for _, dropReply := range []bool{false, true} {
		name := "confirmed retention"
		if dropReply {
			name = "lost retention response"
		}
		t.Run(name, func(t *testing.T) { testRestoreOfficialDLLExclusion(t, dropReply) })
	}
}

func testRestoreOfficialDLLExclusion(t *testing.T, dropReply bool) {
	t.Helper()
	const importer = "EFMI"
	ctx := t.Context()
	dll := testCustomDLLImage("official")
	service, client, _ := newProviderTestService(t, []providerTestRelease{{
		tag: "v2.0.0", data: dll, digest: providerTestDigest(dll),
		companions: map[string][]byte{
			providerLoaderName: testCustomDLLImage("loader"), providerCompilerName: testCustomDLLImage("compiler"),
		},
	}})
	service.findProcess = noGameProcess
	folder := t.TempDir()
	userDLL := testCustomDLLImage("user")
	writeTestFile(t, filepath.Join(folder, "d3dx.ini"), []byte("[Loader]"))
	writeTestFile(t, filepath.Join(folder, customDLLName), userDLL)
	if err := service.EnableImporter(ctx, importer, folder); err != nil {
		t.Fatal(err)
	}
	cfg, err := service.GetImporterConfig(ctx, importer)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Migoto.UnsafeMode = true
	cfg.XXMIVersion = VersionPin{Follow: followShared}
	if err := service.SaveImporterConfig(ctx, importer, cfg); err != nil {
		t.Fatal(err)
	}
	var attempts, recovered int
	var stageInfo os.FileInfo
	active := false
	enableDefenderForTest(t, service)
	service.defender.exclude = func(_ context.Context, target elevated.XXMIDLLExclusion,
		reserve elevated.RecordXXMIDLLExclusion,
	) (elevated.FinishXXMIDLLExclusion, error) {
		if target.ImporterFolder == "" {
			return func(bool) (*elevated.XXMIDLLExclusionSettlement, error) {
				return &elevated.XXMIDLLExclusionSettlement{}, nil
			}, nil
		}
		attempts++
		if attempts == 1 {
			stageInfo = emptyDefenderStage(t, filepath.Join(folder, target.Staging))
			assertFileContent(t, filepath.Join(folder, target.File), string(userDLL))
		} else if target.Staging != "" {
			t.Fatalf("rechecking the existing DLL prepared a staging file: %q", target.Staging)
		}
		ownership := elevated.XXMIDLLExclusionOwnership{Final: !active, Staging: target.Staging != ""}
		active = true
		if err := reserve(ownership, true); err != nil {
			return nil, err
		}
		return func(keep bool) (*elevated.XXMIDLLExclusionSettlement, error) {
			final, err := os.Stat(filepath.Join(folder, target.File))
			if err != nil || !os.SameFile(stageInfo, final) {
				t.Fatalf("restore did not reuse the verified staging file: %v, %v", final, err)
			}
			current, err := service.GetImporterConfig(ctx, importer)
			if err != nil || current.Migoto.UnsafeMode || !keep || current.LibsProvider != "" ||
				current.XXMIVersion.Follow != followShared {
				t.Fatalf("restore settled before committing safe mode: kept = %v, unsafe = %v, %v", keep,
					current.Migoto.UnsafeMode, err)
			}
			if dropReply && attempts == 1 {
				return nil, errors.New("connection lost before retention was confirmed")
			}
			return &elevated.XXMIDLLExclusionSettlement{Retained: ownership.Final}, nil
		}, nil
	}
	service.defender.removePending = func(_ context.Context, target elevated.XXMIDLLExclusion,
		ownership elevated.XXMIDLLExclusionOwnership,
	) (*elevated.XXMIDLLExclusionOwnership, error) {
		if target.ImporterFolder == "" || !ownership.Final || ownership.Staging {
			t.Fatalf("incorrect retry target: %+v, %+v", target, ownership)
		}
		recovered++
		active = false
		return &elevated.XXMIDLLExclusionOwnership{}, nil
	}
	if _, err := service.RestoreOfficialDLL(ctx, importer); err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, filepath.Join(folder, customDLLName), string(dll))
	key := defenderImporterPrefix + importer
	row, err := client.AppState.Get(ctx, key)
	if err != nil || (row == nil) != dropReply {
		t.Fatalf("unexpected final record before recovery: %v, %v", row, err)
	}
	if _, err := service.DeployRuntime(ctx, importer); err != nil {
		t.Fatal(err)
	}
	wantRecovered := 0
	if dropReply {
		wantRecovered = 1
	}
	if attempts != 2 || recovered != wantRecovered || !active {
		t.Fatalf("deploy reconciliation: %d checks, %d removals, active = %v", attempts, recovered, active)
	}
	row, err = client.AppState.Get(ctx, key)
	if err != nil || row == nil {
		t.Fatalf("safe-mode exclusion was not retained: %v, %v", row, err)
	}
}

func TestRestoreOfficialDLLPreservesRuntimeOnFailure(t *testing.T) {
	const importer = "EFMI"
	for _, test := range []struct {
		name        string
		prepareFail bool
		quarantine  bool
	}{
		{name: "staging exclusion is inactive", prepareFail: true},
		{name: "save fails after deployment"},
		{name: "replacement is quarantined during cleanup", quarantine: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			dll := testCustomDLLImage("official")
			service, _, _ := newProviderTestService(t, []providerTestRelease{{
				tag: "v2.0.0", data: dll, digest: providerTestDigest(dll),
				companions: map[string][]byte{
					providerLoaderName:   testCustomDLLImage("loader"),
					providerCompilerName: testCustomDLLImage("compiler"),
				},
			}})
			folder := t.TempDir()
			userDLL := testCustomDLLImage("user")
			writeTestFile(t, filepath.Join(folder, "d3dx.ini"), []byte("[Loader]"))
			writeTestFile(t, filepath.Join(folder, customDLLName), userDLL)
			writeInstalledImporterPackage(t, importer, folder, "1.5.1")
			if err := service.EnableImporter(ctx, importer, folder); err != nil {
				t.Fatal(err)
			}
			cfg, err := service.GetImporterConfig(ctx, importer)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Migoto.UnsafeMode = true
			cfg.PackageSource = "spectrumqt"
			cfg.PackageVersion = VersionPin{Pinned: "1.5.1"}
			if err := service.SaveImporterConfig(ctx, importer, cfg); err != nil {
				t.Fatal(err)
			}

			inactive := errors.New("staging exclusion is inactive")
			service.findProcess = noGameProcess
			var staged string
			enableDefenderForTest(t, service)
			service.defender.exclude = func(_ context.Context, target elevated.XXMIDLLExclusion,
				_ elevated.RecordXXMIDLLExclusion,
			) (elevated.FinishXXMIDLLExclusion, error) {
				if target.ImporterFolder == "" {
					return func(bool) (*elevated.XXMIDLLExclusionSettlement, error) {
						return &elevated.XXMIDLLExclusionSettlement{}, nil
					}, nil
				}
				staged = target.Staging
				assertFileContent(t, filepath.Join(folder, staged), "")
				if test.prepareFail {
					return nil, inactive
				}
				return func(bool) (*elevated.XXMIDLLExclusionSettlement, error) {
					if test.quarantine {
						assertFileContent(t, filepath.Join(folder, customDLLName), string(dll))
						if err := os.Remove(filepath.Join(folder, customDLLName)); err != nil {
							t.Fatal(err)
						}
					}
					return &elevated.XXMIDLLExclusionSettlement{}, nil
				}, nil
			}
			if !test.prepareFail {
				spec, _ := lookupImporterPackage(importer)
				service.findProcess = func(context.Context, string) (int, error) {
					return 0, os.Remove(filepath.Join(folder, spec.versionFile))
				}
			}

			_, err = service.RestoreOfficialDLL(ctx, importer)
			if test.prepareFail {
				if !errors.Is(err, inactive) {
					t.Fatalf("restore error = %v, want %v", err, inactive)
				}
			} else if err == nil || !strings.Contains(err.Error(), "selected package 1.5.1 is not installed") {
				t.Fatalf("restore error = %v, want a settings validation error after deployment", err)
			}
			assertFileContent(t, filepath.Join(folder, customDLLName), string(userDLL))
			for _, file := range []string{staged, runtimeManifestName, providerCompilerName} {
				if _, err := os.Lstat(filepath.Join(folder, file)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("file %s after failed restore: %v", file, err)
				}
			}
			current, err := service.GetImporterConfig(ctx, importer)
			if err != nil || !current.Migoto.UnsafeMode || current.PackageVersion != cfg.PackageVersion {
				t.Fatalf("saved configuration after failed restore: %+v, %v", current, err)
			}
		})
	}
}

func TestProviderUpdateHandlesDeclinedElevationAndPendingStagingCleanup(t *testing.T) {
	for _, decline := range []bool{false, true} {
		name := "staging cleanup fails"
		if decline {
			name = "elevation declined once"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			dll := testCustomDLLImage("official")
			service, _, _ := newProviderTestService(t, []providerTestRelease{{
				tag: "v2.0.0", data: dll, digest: providerTestDigest(dll),
				companions: map[string][]byte{
					providerLoaderName: testCustomDLLImage(
						"loader",
					),
					providerCompilerName: testCustomDLLImage("compiler"),
				},
			}})
			if err := service.EnableImporter(ctx, "SRMI", t.TempDir()); err != nil {
				t.Fatal(err)
			}
			cfg, err := service.GetImporterConfig(ctx, "SRMI")
			if err != nil {
				t.Fatal(err)
			}
			cfg.XXMIVersion = VersionPin{Pinned: "1.9.0"}
			if err := service.SaveImporterConfig(ctx, "SRMI", cfg); err != nil {
				t.Fatal(err)
			}
			attempts := 0
			enableDefenderForTest(t, service)
			service.defender.exclude = func(_ context.Context, target elevated.XXMIDLLExclusion,
				record elevated.RecordXXMIDLLExclusion,
			) (elevated.FinishXXMIDLLExclusion, error) {
				attempts++
				if decline {
					return nil, windows.ERROR_CANCELLED
				}
				ownership := elevated.XXMIDLLExclusionOwnership{Final: true, Staging: true}
				if err := record(ownership, true); err != nil {
					return nil, err
				}
				if target.File == customDLLName {
					ownership.Final = false
					if err := record(ownership, true); err != nil {
						return nil, err
					}
				}
				return func(keep bool) (*elevated.XXMIDLLExclusionSettlement, error) {
					if !keep {
						t.Fatal("verified cache was not committed")
					}
					return &elevated.XXMIDLLExclusionSettlement{
						Retained:  ownership.Final,
						Remaining: elevated.XXMIDLLExclusionOwnership{Staging: true},
					}, errors.New(
						"staging cleanup failed",
					)
				}, nil
			}
			spec, _ := lookupOverlayPackage(providerTestPackage)
			updateErr := service.installProviderUpdate(ctx, "SRMI", spec, "2.0.0")
			cfg, err = service.GetImporterConfig(ctx, "SRMI")
			if err != nil {
				t.Fatal(err)
			}
			if decline {
				if !errors.Is(updateErr, windows.ERROR_CANCELLED) || attempts != 1 ||
					cfg.XXMIVersion.Pinned != "1.9.0" {
					t.Fatalf(
						"declined update changed selection: %v, attempts = %d, %v",
						cfg.XXMIVersion,
						attempts,
						updateErr,
					)
				}
				return
			}
			if updateErr != nil || cfg.XXMIVersion.Pinned != "2.0.0" {
				t.Fatalf("verified update did not move the pin: %v, %v", cfg.XXMIVersion, updateErr)
			}
			assertFileContent(t, filepath.Join(providerTestCache(t, service, "2.0.0"), customDLLName), string(dll))
			pending, permanent := 0, 0
			service.defender.removePending = func(_ context.Context, _ elevated.XXMIDLLExclusion,
				ownership elevated.XXMIDLLExclusionOwnership,
			) (*elevated.XXMIDLLExclusionOwnership, error) {
				if ownership.Final || !ownership.Staging {
					t.Fatalf("retry attempted to remove a final exclusion: %+v", ownership)
				}
				pending++
				return &elevated.XXMIDLLExclusionOwnership{}, nil
			}
			service.defender.removeCache = func(_ context.Context, target elevated.XXMIDLLExclusion) error {
				if target.File == customDLLName {
					t.Fatal("the update claimed ownership of the existing d3d11.dll exclusion")
				}
				permanent++
				return nil
			}
			if err := service.SetDefenderAutoExclusions(ctx, false); err != nil || pending != 3 || permanent != 2 {
				t.Fatalf("unexpected cleanup: staging = %d, final = %d, %v", pending, permanent, err)
			}
		})
	}
}
