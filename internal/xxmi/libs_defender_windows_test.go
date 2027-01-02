package xxmi

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

func TestLegacyDefenderCleanupRetry(t *testing.T) {
	ctx := t.Context()
	service, client, _ := newProviderTestService(t, nil)

	key := defenderImporterPrefix + "SRMI"
	unconfirmed := pendingDLLExclusion{Ownership: elevated.XXMIDLLExclusionOwnership{Final: true}}
	if err := unconfirmed.persist(ctx, client, defenderPendingPrefix+key+":planned"); err != nil {
		t.Fatal(err)
	}
	if overview, err := service.GetOverview(ctx); err != nil || overview.DefenderCleanupPending {
		t.Fatalf(
			"an unconfirmed plan offered to remove an exclusion: pending=%v, err=%v",
			overview.DefenderCleanupPending,
			err,
		)
	}
	if err := client.AppState.Upsert(ctx, key, t.TempDir(), ""); err != nil {
		t.Fatal(err)
	}
	service.defender.removeImporter = func(context.Context, string) error { return elevated.ErrDefenderUnavailable }
	if err := service.RemoveDefenderExclusions(ctx); !errors.Is(err, elevated.ErrDefenderUnavailable) {
		t.Fatalf("disable: %v", err)
	}
	overview, err := service.GetOverview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !overview.DefenderCleanupPending {
		t.Fatal("unremoved exclusion is not visible")
	}
	service.defender.removeImporter = func(context.Context, string) error { return nil }
	if err := service.RemoveDefenderExclusions(ctx); err != nil {
		t.Fatal(err)
	}
	overview, err = service.GetOverview(ctx)
	if err != nil || overview.DefenderCleanupPending {
		t.Fatalf("retry: pending %v, %v", overview.DefenderCleanupPending, err)
	}
}

func TestLegacyDefenderCleanupStopsAfterCancellation(t *testing.T) {
	ctx := t.Context()
	service, client, _ := newProviderTestService(t, nil)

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
	err := service.RemoveDefenderExclusions(ctx)
	if !errors.Is(err, windows.ERROR_CANCELLED) || calls != 0 || !infra.IsCancellationError(err) {
		t.Fatalf("additional calls after cancel=%d err=%v", calls, err)
	}
	overview, err := service.GetOverview(ctx)
	if err != nil || !overview.DefenderCleanupPending {
		t.Fatalf("pending=%t err=%v", overview.DefenderCleanupPending, err)
	}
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

func TestProviderUpdateStopsForBlockedCache(t *testing.T) {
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
	original, err := os.Stat(dllPath)
	if err != nil {
		t.Fatal(err)
	}
	service.readProviderCache = func(string, libsProviderSpec, string) (*providerRelease, error) {
		return nil, &os.PathError{Op: "open", Path: dllPath, Err: windows.ERROR_VIRUS_INFECTED}
	}
	installed, err := service.InstallUpdates(ctx, "", []string{providerTestPackage})
	if !errors.Is(err, windows.ERROR_VIRUS_INFECTED) || len(installed) != 0 {
		t.Fatalf("blocked update: %v, %v", installed, err)
	}
	if after, err := os.Stat(dllPath); err != nil || !os.SameFile(original, after) {
		t.Fatalf("blocked cache was replaced: %v", err)
	}
	service.readProviderCache = readProviderRelease
	installed, err = service.InstallUpdates(ctx, "", []string{providerTestPackage})
	if err != nil || !slices.Equal(installed, []string{providerTestPackage}) {
		t.Fatalf("update = %v, error = %v", installed, err)
	}
	assertFileContent(t, dllPath, string(dll))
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
	if _, err := service.deployRuntime(ctx, "EFMI", cfg, runtimeDeploy); err != nil {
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
	cache := request
	cache.Staging = ""
	value, err := json.Marshal(cache)
	if err != nil {
		t.Fatal(err)
	}
	final := db.AppStateRow{
		Key:   defenderCachePrefix + cache.Package + ":" + cache.Version + ":" + cache.File,
		Value: string(value),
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

func TestRestoreOfficialDLLPreservesRuntimeOnFailure(t *testing.T) {
	const importer = "EFMI"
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

	spec, _ := lookupImporterPackage(importer)
	service.findProcess = func(context.Context, string) (int, error) {
		return 0, os.Remove(filepath.Join(folder, spec.versionFile))
	}

	_, err = service.RestoreOfficialDLL(ctx, importer)
	if err == nil || !strings.Contains(err.Error(), "selected package 1.5.1 is not installed") {
		t.Fatalf("restore error = %v, want a settings validation error after deployment", err)
	}
	assertFileContent(t, filepath.Join(folder, customDLLName), string(userDLL))
	for _, file := range []string{runtimeManifestName, providerCompilerName} {
		if _, err := os.Lstat(filepath.Join(folder, file)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("file %s after failed restore: %v", file, err)
		}
	}
	current, err := service.GetImporterConfig(ctx, importer)
	if err != nil || !current.Migoto.UnsafeMode || current.PackageVersion != cfg.PackageVersion {
		t.Fatalf("saved configuration after failed restore: %+v, %v", current, err)
	}
}

func TestDefenderFolderExclusionRecordsOnlyAppChanges(t *testing.T) {
	ctx := t.Context()
	service, client, _ := newProviderTestService(t, nil)
	store, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service.UseAppData(store)
	folder, err := store.EnsureDir(appdata.XXMIDir)
	if err != nil {
		t.Fatal(err)
	}
	blocked := &os.PathError{
		Op:   "write",
		Path: filepath.Join(folder, "pending", "d3d11.dll"),
		Err:  windows.ERROR_VIRUS_DELETED,
	}
	calls := 0
	added := false
	service.defender.addFolder = func(_ context.Context, target string) (bool, error) {
		calls++
		if !platform.SamePathFold(folder, target) {
			t.Fatalf("registration target = %q", target)
		}
		return added, nil
	}
	removed := 0
	service.defender.removeFolder = func(_ context.Context, target string) error {
		removed++
		if !platform.SamePathFold(folder, target) {
			t.Fatalf("removal target = %q", target)
		}
		return nil
	}
	if err := service.AddDefenderFolderExclusion(ctx, t.TempDir(), blocked); err == nil || calls != 0 {
		t.Fatalf("unapproved path reached Defender: calls=%d, err=%v", calls, err)
	}
	if err := service.AddDefenderFolderExclusion(ctx, folder, blocked); err != nil {
		t.Fatal(err)
	}
	if err := service.RemoveDefenderExclusions(ctx); err != nil || removed != 0 {
		t.Fatalf("preexisting folder exclusion removed: calls=%d, err=%v", removed, err)
	}

	added = true
	if err := service.AddDefenderFolderExclusion(ctx, folder, blocked); err != nil {
		t.Fatal(err)
	}
	overview, err := service.GetOverview(ctx)
	if err != nil || !overview.DefenderCleanupPending {
		t.Fatalf("confirmed exclusion hidden: %v, err=%v", overview.DefenderCleanupPending, err)
	}
	if err := service.RemoveDefenderExclusions(ctx); err != nil || removed != 1 {
		t.Fatalf("owned exclusion not removed: calls=%d, err=%v", removed, err)
	}
	if row, err := client.AppState.Get(ctx, defenderFolderKey); err != nil || row != nil {
		t.Fatalf("record after removal = %v, err=%v", row, err)
	}
}

func TestDefenderFolderLostResponse(t *testing.T) {
	ctx := t.Context()
	service, _, _ := newProviderTestService(t, nil)
	folder, err := service.appData.Load().EnsureDir(appdata.XXMIDir)
	if err != nil {
		t.Fatal(err)
	}
	blocked := &os.PathError{Path: filepath.Join(folder, "runtime.dll"), Err: windows.ERROR_VIRUS_DELETED}
	present := false
	service.defender.addFolder = func(context.Context, string) (bool, error) {
		if present {
			return false, nil
		}
		present = true
		return false, context.DeadlineExceeded
	}
	service.defender.removeFolder = func(context.Context, string) error {
		t.Fatal("an unconfirmed exclusion was removed")
		return nil
	}
	if err := service.AddDefenderFolderExclusion(ctx, folder, blocked); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if err := service.AddDefenderFolderExclusion(ctx, folder, blocked); err != nil {
		t.Fatal(err)
	}
	if err := service.RemoveDefenderExclusions(ctx); err != nil {
		t.Fatal(err)
	}
	overview, err := service.GetOverview(ctx)
	review := overview.DefenderReview
	if err != nil || review == nil || !platform.SamePathFold(review.Folder, folder) || overview.DefenderCleanupPending {
		t.Fatalf(
			"unconfirmed folder after retry: %+v, cleanup=%v, err=%v",
			review,
			overview.DefenderCleanupPending,
			err,
		)
	}
	if err := service.AcknowledgeDefenderReview(ctx, *review); err != nil {
		t.Fatal(err)
	}
	if overview, err := service.GetOverview(ctx); err != nil || overview.DefenderReview != nil {
		t.Fatalf("acknowledged review = %v, err=%v", overview.DefenderReview, err)
	}
}

func TestDefenderReviewSurvivesFailedSaveAndRollback(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "settings.db")
	client, err := db.New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	service := New()
	service.UseClient(client)
	folder := useTestAppData(t, service)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	service.defender.addFolder = func(context.Context, string) (bool, error) {
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
		return true, nil
	}
	rollbackErr := errors.New("rollback failed")
	service.defender.removeFolder = func(context.Context, string) error { return rollbackErr }
	blocked := &os.PathError{Path: filepath.Join(folder, "runtime.dll"), Err: windows.ERROR_VIRUS_DELETED}
	if err := service.AddDefenderFolderExclusion(ctx, folder, blocked); !errors.Is(err, rollbackErr) {
		t.Fatalf("missing rollback error: %v", err)
	}

	reopened, err := db.New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	review, err := reopened.AppState.Get(ctx, defenderReviewKey)
	if err != nil || review == nil || !platform.SamePathFold(review.Value, folder) {
		t.Fatalf("review after reopening database = %+v, err=%v", review, err)
	}
}
