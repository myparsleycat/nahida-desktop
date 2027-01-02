package xxmi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
)

func TestUpdateDirectionOffersDowngradeOnlyFromStableReleases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, latest, installed, skipped string
		available, downgrade             bool
	}{
		{name: "newer release", latest: "1.3.0", installed: "1.2.3", available: true},
		{name: "same release", latest: "1.2.3", installed: "1.2.3"},
		{name: "withdrawn release", latest: "1.2.2", installed: "1.2.3", available: true, downgrade: true},
		{name: "skipped downgrade", latest: "1.2.2", installed: "1.2.3", skipped: "1.2.2"},
		{name: "older stable release", latest: "1.9.0", installed: "2.0.0-beta.1"},
		{name: "stable replaces prerelease", latest: "2.0.0", installed: "2.0.0-beta.1", available: true},
		{name: "not installed", latest: "1.2.3", available: true},
		{name: "newer revision", latest: "1.2.2.2", installed: "1.2.2.1", available: true},
		{name: "withdrawn revision", latest: "1.2.2.1", installed: "1.2.2.2", available: true, downgrade: true},
		{name: "revision of a newer release", latest: "1.2.3.1", installed: "1.2.2.9", available: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			available, downgrade := updateDirection(tc.latest, tc.installed, tc.skipped)
			if available != tc.available || downgrade != tc.downgrade {
				t.Fatalf("available, downgrade = %v, %v; want %v, %v", available, downgrade, tc.available, tc.downgrade)
			}
			if got := updateAvailable(tc.latest, tc.installed, tc.skipped); got != (tc.available && !tc.downgrade) {
				t.Fatalf("external update available = %v", got)
			}
		})
	}
}

func TestSkipVersionPreservesPinnedImporter(t *testing.T) {
	t.Parallel()
	client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	ctx := context.Background()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	x := New()
	useTestAppData(t, x)
	x.UseClient(client)
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.PackageVersion = VersionPin{Pinned: "1.0.0"}
	writeInstalledImporterPackage(t, "GIMI", cfg.ImporterFolder, "1.0.0")
	if err := x.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	latest := "1.1.0"
	if err := client.XXMIPackages.Upsert(
		ctx,
		db.XXMIPackageRow{Package: "importer:GIMI", LatestVersion: &latest},
	); err != nil {
		t.Fatal(err)
	}
	if !updateAvailable(latest, "1.0.0", "") {
		t.Fatal("pinned importer should still show the newer release")
	}
	if err := x.SkipVersion(ctx, "importer:GIMI", latest); err != nil {
		t.Fatal(err)
	}
	if updateAvailable(latest, "1.0.0", latest) {
		t.Fatal("skipped release should not be announced")
	}
	stored, err := x.GetImporterConfig(ctx, "GIMI")
	if err != nil || stored.PackageVersion.Pinned != "1.0.0" {
		t.Fatalf("pin changed: %+v, err = %v", stored.PackageVersion, err)
	}
}

func TestSignedLibsKeepApprovedReleaseDuringStaging(t *testing.T) {
	ctx := t.Context()
	x, client, _ := newProviderTestService(t, nil)
	x.desktopUpdates = &restartTestEngine{}
	latest := "1.5.0"
	if err := client.XXMIPackages.Upsert(
		ctx,
		db.XXMIPackageRow{Package: "xxmi-libs", LatestVersion: &latest},
	); err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	writeTestFile(t, filepath.Join(folder, runtimeManifestName), []byte(`{"mode":"xxmi","source":"xxmi-libs@1.3.0"}`))
	for _, want := range []string{"1.3.0", "1.4.0"} {
		if want == "1.4.0" {
			if err := x.recordSelectedRelease(ctx, "xxmi-libs", want); err != nil {
				t.Fatal(err)
			}
		}
		got, err := x.latestSignedLibsVersion(
			ctx,
			folder,
			func(version string) bool { return version == latest || version == "1.4.0" },
		)
		if err != nil || got != want {
			t.Fatalf("staged latest displaced %s: %s, %v", want, got, err)
		}
	}
}

func TestSignedLibsKeepInstalledDowngradeAfterPrereleaseSettingChange(t *testing.T) {
	ctx := t.Context()
	x, client, _ := newProviderTestService(t, []providerTestRelease{{tag: "v1.3.0", signed: true}})
	latest := "1.3.0"
	if err := client.XXMIPackages.Upsert(ctx, db.XXMIPackageRow{
		Package: "xxmi-libs", LatestVersion: &latest,
	}); err != nil {
		t.Fatal(err)
	}
	if err := x.recordDowngrade(ctx, "xxmi-libs", latest); err != nil {
		t.Fatal(err)
	}
	include := "true"
	if err := client.Settings.Upsert(ctx, "xxmi_include_prereleases", &include); err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	manifest, err := json.Marshal(runtimeManifest{Mode: RuntimeXXMI, Source: "xxmi-libs@1.4.0"})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(folder, runtimeManifestName), manifest)
	got, err := x.latestSignedLibsVersion(ctx, folder, func(version string) bool { return version == latest })
	if err != nil || got != latest {
		t.Fatalf("installed downgrade = %q, err = %v, want %q", got, err, latest)
	}
}

func TestPrereleaseSettingChangedDuringRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	client := newXXMITestClient(t)
	include := "true"
	if err := client.Settings.Upsert(ctx, "xxmi_include_prereleases", &include); err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		off := "false"
		if err := client.Settings.Upsert(ctx, "xxmi_include_prereleases", &off); err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Request:    request,
			Body: io.NopCloser(
				strings.NewReader(`[{"tag_name":"v2.1.0-rc.1","prerelease":true},{"tag_name":"v2.0.0"}]`),
			),
		}, nil
	})}
	var events [][]UpdateStatus
	x := NewWithOptions(Options{
		HTTP: infra.NewClientWithOptions(infra.ClientOptions{HTTPClient: httpClient, Status: infra.BackendOnline}),
		EventEmit: func(name string, args ...any) {
			if name == "xxmi:updates" {
				events = append(events, args[0].([]UpdateStatus))
			}
		},
	})
	useTestAppData(t, x)
	x.UseClient(client)
	useBuiltinLauncher(t, x)
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.Mode = true, RuntimeLegacy
	if err := x.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}

	statuses, err := x.CheckUpdates(ctx, false)
	if err != nil || len(statuses) != 1 || statuses[0].LatestVersion != "2.0.0" {
		t.Errorf("updates = %+v, err = %v", statuses, err)
	}
	if len(events) != 1 || len(events[0]) != 1 || events[0][0].LatestVersion != "2.0.0" {
		t.Errorf("update events = %+v", events)
	}

	if err := client.Settings.Upsert(ctx, "xxmi_include_prereleases", &include); err != nil {
		t.Fatal(err)
	}
	spec, _ := lookupLibsProvider(defaultLibsProvider)
	version, err := x.resolveProviderDLLVersion(ctx, spec, "", t.TempDir())
	if err != nil || version != "2.0.0" {
		t.Errorf("first provider deployment = %q, err = %v, want 2.0.0", version, err)
	}
}

func TestCheckUpdatesHonorsHourlyThrottleAndForce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	useSignedSharedProvider(t, client)
	x := New()
	useTestAppData(t, x)
	x.UseClient(client)
	useBuiltinLauncher(t, x)
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = true
	if err := x.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	for _, pkg := range []string{"importer:GIMI", "xxmi-libs"} {
		latest := "1.2.3"
		if err := client.XXMIPackages.Upsert(ctx, db.XXMIPackageRow{
			Package: pkg, LatestVersion: &latest, UpdateCheckTime: time.Now().Unix(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	statuses, err := x.CheckUpdates(ctx, false)
	if err != nil || len(statuses) != 2 {
		t.Fatalf("cached update statuses = %+v, err = %v", statuses, err)
	}
	if _, err := x.CheckUpdates(ctx, true); err == nil {
		t.Fatal("force update check did not attempt a release refresh")
	}
}

func TestCheckUpdatesRateLimitPreservesAutomaticStateAndFailsManualCheck(t *testing.T) {
	t.Parallel()
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("force=%t", force), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			if err := client.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			rate := infra.NewGitHubRateCoordinator()
			rate.UseAppState(client.AppState)
			raw, err := json.Marshal(infra.GitHubRateState{
				Limit: 60, Remaining: 0, Reset: time.Now().Add(time.Hour).Unix(), Resource: "core",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := client.AppState.Upsert(ctx, "github:core-rate", string(raw), ""); err != nil {
				t.Fatal(err)
			}
			httpClient := infra.NewClientWithOptions(infra.ClientOptions{
				HTTPClient: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
					t.Errorf("rate-limited check reached network: %s", request.URL)
					return nil, errors.New("network unavailable")
				})},
			})
			x := NewWithOptions(Options{GitHub: github.New(github.Options{HTTP: httpClient, Rate: rate})})
			useTestAppData(t, x)
			x.UseClient(client)
			useBuiltinLauncher(t, x)
			cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			cfg.Enabled, cfg.Mode = true, RuntimeLegacy
			if err := x.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
				t.Fatal(err)
			}
			latest := "1.2.3"
			checkedAt := time.Now().Add(-2 * time.Hour).Unix()
			if err := client.XXMIPackages.Upsert(ctx, db.XXMIPackageRow{
				Package: "importer:GIMI", LatestVersion: &latest, UpdateCheckTime: checkedAt,
			}); err != nil {
				t.Fatal(err)
			}

			statuses, err := x.CheckUpdates(ctx, force)
			if force {
				if !errors.Is(err, github.ErrRateLimited) {
					t.Fatalf("manual check error = %v", err)
				}
			} else if err != nil || len(statuses) != 1 || statuses[0].LatestVersion != latest {
				t.Fatalf("automatic statuses = %+v, error = %v", statuses, err)
			}
			stored, err := client.XXMIPackages.Get(ctx, "importer:GIMI")
			if err != nil || stored == nil || stored.UpdateCheckTime != checkedAt ||
				stored.LatestVersion == nil || *stored.LatestVersion != latest {
				t.Fatalf("failed check changed state: %+v, %v", stored, err)
			}
		})
	}
}

func TestCheckUpdatesReusesReleaseFetchTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	requests := 0
	store := &releaseCacheTestStore{values: make(map[string]string)}
	httpClient := infra.NewClientWithOptions(infra.ClientOptions{
		HTTPClient: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			requests++
			body := `[{"tag_name":"v1.2.3"}]`
			if strings.Contains(request.URL.Path, "XXMI-Libs-Package") {
				body = `[{"tag_name":"v1.7.7"}]`
			}
			return &http.Response{
				StatusCode: http.StatusOK, Header: make(http.Header), Request: request,
				Body: io.NopCloser(strings.NewReader(body)),
			}, nil
		})},
	})
	newGitHubClient := func() *github.Client {
		rate := infra.NewGitHubRateCoordinator()
		rate.UseAppState(store)
		return github.New(github.Options{HTTP: httpClient, Rate: rate})
	}
	x := NewWithOptions(Options{GitHub: newGitHubClient()})
	useTestAppData(t, x)
	x.UseClient(client)
	useBuiltinLauncher(t, x)
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.Mode = true, RuntimeLegacy
	cfg.XXMIVersion = VersionPin{Pinned: "1.7.6"}
	if err := x.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	spec, _ := lookupImporterPackage("GIMI")
	if _, err := x.github.CachedReleases(ctx, spec.repo, false); err != nil {
		t.Fatal(err)
	}
	if _, err := x.github.CachedReleases(ctx, libsRepo, false); err != nil {
		t.Fatal(err)
	}
	fetchedAt := map[string]time.Time{
		"importer:GIMI": time.Now().Add(-10 * time.Minute).UTC(),
		"xxmi-libs":     time.Now().Add(-25 * time.Minute).UTC(),
	}
	store.backdate(t, "v1.2.3", fetchedAt["importer:GIMI"])
	store.backdate(t, "v1.7.7", fetchedAt["xxmi-libs"])
	x.github = newGitHubClient()

	statuses, err := x.CheckUpdates(ctx, false)
	if err != nil || len(statuses) != 2 {
		t.Fatalf("statuses = %+v, err = %v", statuses, err)
	}
	for pkg, wantTime := range fetchedAt {
		stored, err := client.XXMIPackages.Get(ctx, pkg)
		if err != nil || stored == nil || stored.UpdateCheckTime != wantTime.Unix() {
			t.Fatalf("cache changed %s fetch time: %+v, %v; want %v", pkg, stored, err, wantTime)
		}
	}
	if requests != 2 {
		t.Fatalf("automatic release requests = %d, want 2 warmup requests", requests)
	}

	manualStarted := time.Now().Unix()
	for range 2 {
		statuses, err := x.CheckUpdates(ctx, true)
		if err != nil || len(statuses) != 2 {
			t.Fatalf("manual statuses = %+v, err = %v", statuses, err)
		}
		for pkg := range fetchedAt {
			stored, err := client.XXMIPackages.Get(ctx, pkg)
			if err != nil || stored == nil || stored.UpdateCheckTime < manualStarted {
				t.Fatalf("manual check did not refresh %s: %+v, %v", pkg, stored, err)
			}
		}
	}
	if requests != 4 {
		t.Fatalf("manual release requests = %d, want 4 including warmup and bounded refresh", requests)
	}
}

func TestCheckUpdatesDoesNotReportLegacyRuntimeAsInstalledLibraries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	x := New()
	useTestAppData(t, x)
	x.UseClient(client)
	useBuiltinLauncher(t, x)
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = true
	cfg.Mode = RuntimeLegacy
	cfg.XXMIVersion = VersionPin{Pinned: "1.7.6"}
	if err := x.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	manifest, err := json.Marshal(runtimeManifest{Mode: RuntimeLegacy, Source: "legacy@123456789abc"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfg.ImporterFolder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.ImporterFolder, runtimeManifestName), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, pkg := range []string{"importer:GIMI", "xxmi-libs"} {
		latest := "1.7.7"
		if err := client.XXMIPackages.Upsert(ctx, db.XXMIPackageRow{
			Package: pkg, LatestVersion: &latest, UpdateCheckTime: time.Now().Unix(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	statuses, err := x.CheckUpdates(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range statuses {
		if status.Package == "xxmi-libs" {
			if status.Installed != "" || !status.Pinned {
				t.Fatalf("legacy runtime reported as XXMI libraries: %+v", status)
			}
			return
		}
	}
	t.Fatalf("XXMI libraries status missing: %+v", statuses)
}

func TestCheckUpdatesDoesNotOfferDowngradeFromPublishedPrerelease(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, libsReleases string
		wantDowngrade      bool
	}{
		{
			name:         "deployed prerelease",
			libsReleases: `[{"tag_name":"v1.3.4","prerelease":true},{"tag_name":"v1.3.3"}]`,
		},
		{name: "withdrawn release", libsReleases: `[{"tag_name":"v1.3.3"}]`, wantDowngrade: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			if err := client.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			httpClient := infra.NewClientWithOptions(infra.ClientOptions{
				HTTPClient: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
					body := `[{"tag_name":"v1.2.3"}]`
					if strings.Contains(request.URL.Path, "XXMI-Libs-Package") {
						body = tc.libsReleases
					}
					return &http.Response{
						StatusCode: http.StatusOK, Header: make(http.Header), Request: request,
						Body: io.NopCloser(strings.NewReader(body)),
					}, nil
				})},
			})
			rate := infra.NewGitHubRateCoordinator()
			rate.UseAppState(client.AppState)
			x := NewWithOptions(Options{GitHub: github.New(github.Options{HTTP: httpClient, Rate: rate})})
			useTestAppData(t, x)
			x.UseClient(client)
			useBuiltinLauncher(t, x)

			// The signed provider makes the importer follow the SpectrumQT releases.
			cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			cfg.Enabled, cfg.Mode, cfg.LibsProvider = true, RuntimeXXMI, signedLibsProvider
			if err := x.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
				t.Fatal(err)
			}
			manifest, err := json.Marshal(runtimeManifest{Mode: RuntimeXXMI, Source: "xxmi-libs@1.3.4"})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(cfg.ImporterFolder, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(
				filepath.Join(cfg.ImporterFolder, runtimeManifestName),
				manifest,
				0o600,
			); err != nil {
				t.Fatal(err)
			}

			statuses, err := x.CheckUpdates(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			for _, status := range statuses {
				if status.Package != "xxmi-libs" {
					continue
				}
				if status.LatestVersion != "1.3.3" || status.Installed != "1.3.4" ||
					status.Downgrade != tc.wantDowngrade || status.Available != tc.wantDowngrade {
					t.Fatalf("XXMI libraries status = %+v, want downgrade %v", status, tc.wantDowngrade)
				}
				return
			}
			t.Fatalf("XXMI libraries status missing: %+v", statuses)
		})
	}
}

func TestCheckUpdatesOffersSelectedPackageSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	x := New()
	useTestAppData(t, x)
	x.UseClient(client)
	useBuiltinLauncher(t, x)
	cfg, err := DefaultImporterConfig("WWMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = true
	cfg.Mode = RuntimeLegacy
	cfg.XXMIVersion = VersionPin{Pinned: "1.7.6"}
	if err := x.SaveImporterConfig(ctx, "WWMI", cfg); err != nil {
		t.Fatal(err)
	}
	for pkg, latest := range map[string]string{
		"importer:WWMI": "1.2.2", "importer:WWMI@myparsleycat": "1.2.2.1", "xxmi-libs": "1.7.7",
	} {
		if err := client.XXMIPackages.Upsert(ctx, db.XXMIPackageRow{
			Package: pkg, LatestVersion: &latest, UpdateCheckTime: time.Now().Unix(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	status := func() UpdateStatus {
		t.Helper()
		statuses, err := x.CheckUpdates(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, status := range statuses {
			if strings.HasPrefix(status.Package, "importer:") {
				return status
			}
		}
		t.Fatalf("importer package status missing: %+v", statuses)
		return UpdateStatus{}
	}

	// The official package installed before the importer had other sources is replaced by the default source's.
	writeInstalledImporterPackage(t, "WWMI", cfg.ImporterFolder, "1.2.2")
	if got := status(); got.Package != "importer:WWMI@myparsleycat" || got.Installed != "" || !got.Available {
		t.Fatalf("status with the official package installed = %+v", got)
	}

	writeInstalledImporterPackage(t, "WWMI", cfg.ImporterFolder, "1.2.2.1")
	record, err := json.Marshal(PackageVerification{Version: "1.2.2.1", Method: "digest", Source: "myparsleycat"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.ImporterFolder, packageVerificationName), record, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := status(); got.Installed != "1.2.2.1" || got.Available {
		t.Fatalf("status with the selected package installed = %+v", got)
	}
}

func TestCheckUpdatesIncludesLegacyExtraDLLInjector(t *testing.T) {
	ctx := context.Background()
	client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	x := New()
	useTestAppData(t, x)
	x.UseClient(client)
	useBuiltinLauncher(t, x)
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = true
	cfg.Mode = RuntimeLegacy
	cfg.ExtraLibraries = ExtraLibraries{Enabled: true, Paths: []string{`C:\Mods\extra.dll`}}
	if err := x.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	cacheRoot, err := x.cacheRoot()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cacheRoot, "packages", "xxmi-libs", "1.7.6"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, pkg := range []string{"importer:GIMI", "xxmi-libs"} {
		latest := "1.7.6"
		if err := client.XXMIPackages.Upsert(ctx, db.XXMIPackageRow{
			Package: pkg, LatestVersion: &latest, UpdateCheckTime: time.Now().Unix(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	statuses, err := x.CheckUpdates(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range statuses {
		if status.Package == "xxmi-libs" {
			if status.Installed != "" || !status.Available || status.Pinned {
				t.Fatalf("legacy extra DLL injector update = %+v", status)
			}
			return
		}
	}
	t.Fatalf("XXMI libraries status missing: %+v", statuses)
}

func TestCheckUpdatesResolvesXXMILibrariesWithoutDeployedSource(t *testing.T) {
	for _, tc := range []struct {
		name      string
		manifest  *runtimeManifest
		installed string
		available bool
	}{
		{"not deployed with unverified cache", nil, "", true},
		{"adopted DLL with unverified cache", &runtimeManifest{Mode: RuntimeXXMI}, "", true},
		{"deployed source", &runtimeManifest{Mode: RuntimeXXMI, Source: "xxmi-libs@1.7.6"}, "1.7.6", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.Close() }()
			if err := client.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			useSignedSharedProvider(t, client)
			x := New()
			useTestAppData(t, x)
			x.UseClient(client)
			useBuiltinLauncher(t, x)
			cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			cfg.Enabled = true
			cfg.XXMIVersion = VersionPin{Pinned: "1.7.6"}
			if err := x.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
				t.Fatal(err)
			}

			// An unsigned cache folder must not count as installed libraries.
			cacheRoot, err := x.cacheRoot()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(cacheRoot, "packages", "xxmi-libs", "1.7.6"), 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.manifest != nil {
				data, err := json.Marshal(tc.manifest)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(cfg.ImporterFolder, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(
					filepath.Join(cfg.ImporterFolder, runtimeManifestName),
					data,
					0o600,
				); err != nil {
					t.Fatal(err)
				}
			}
			for _, pkg := range []string{"importer:GIMI", "xxmi-libs"} {
				latest := "1.7.6"
				if err := client.XXMIPackages.Upsert(ctx, db.XXMIPackageRow{
					Package: pkg, LatestVersion: &latest, UpdateCheckTime: time.Now().Unix(),
				}); err != nil {
					t.Fatal(err)
				}
			}

			statuses, err := x.CheckUpdates(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			for _, status := range statuses {
				if status.Package == "xxmi-libs" {
					if status.Installed != tc.installed || status.Available != tc.available {
						t.Fatalf("XXMI libraries status = %+v", status)
					}
					return
				}
			}
			t.Fatalf("XXMI libraries status missing: %+v", statuses)
		})
	}
}

func TestCheckUpdatesFollowsSharedAndImporterXXMILibrariesSelection(t *testing.T) {
	for _, tc := range []struct {
		name      string
		shared    string
		pin       VersionPin
		installed string
		pinned    bool
		available bool
	}{
		{"shared latest", "", VersionPin{Follow: followShared}, "", false, true},
		{"shared version", "1.7.6", VersionPin{Follow: followShared}, "", true, true},
		{"own latest ignores shared version", "1.7.6", VersionPin{Follow: "latest"}, "", false, true},
		{"own version without notice", "", VersionPin{Pinned: "1.7.6"}, "", true, true},
		{"own version with notice", "", VersionPin{Pinned: "1.7.6", Notify: true}, "1.7.6", false, true},
		{"own version with notice at latest", "", VersionPin{Pinned: "1.7.7", Notify: true}, "1.7.7", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.Close() }()
			if err := client.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			useSignedSharedProvider(t, client)
			x := New()
			useTestAppData(t, x)
			x.UseClient(client)
			useBuiltinLauncher(t, x)
			if tc.shared != "" {
				if err := client.Settings.Upsert(ctx, sharedLibsVersionKey, &tc.shared); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			cfg.Enabled = true
			cfg.XXMIVersion = tc.pin
			if err := x.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
				t.Fatal(err)
			}
			for _, pkg := range []string{"importer:GIMI", "xxmi-libs"} {
				latest := "1.7.7"
				if err := client.XXMIPackages.Upsert(ctx, db.XXMIPackageRow{
					Package: pkg, LatestVersion: &latest, UpdateCheckTime: time.Now().Unix(),
				}); err != nil {
					t.Fatal(err)
				}
			}

			statuses, err := x.CheckUpdates(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			for _, status := range statuses {
				if status.Package == "xxmi-libs" {
					if status.Installed != tc.installed || status.Pinned != tc.pinned ||
						status.Available != tc.available || status.Shared != (tc.pin.Follow == followShared) {
						t.Fatalf("XXMI libraries status = %+v", status)
					}
					return
				}
			}
			t.Fatalf("XXMI libraries status missing: %+v", statuses)
		})
	}
}

func TestAutoUpdateLeavesNotifyingXXMILibrariesPinInPlace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	useSignedSharedProvider(t, client)
	x := New()
	useTestAppData(t, x)
	x.UseClient(client)
	useBuiltinLauncher(t, x)
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = true
	cfg.PackageVersion = VersionPin{Pinned: "1.0.0"}
	writeInstalledImporterPackage(t, "GIMI", cfg.ImporterFolder, "1.0.0")
	cfg.XXMIVersion = VersionPin{Pinned: "1.7.6", Notify: true}
	if err := x.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	for pkg, latest := range map[string]string{"importer:GIMI": "1.1.0", "xxmi-libs": "1.7.7"} {
		if err := client.XXMIPackages.Upsert(ctx, db.XXMIPackageRow{
			Package: pkg, LatestVersion: &latest, UpdateCheckTime: time.Now().Unix(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	if err := x.autoUpdateForLaunch(ctx, "GIMI", nil, LaunchOptions{}); err != nil {
		t.Fatalf("notifying pin triggered auto-install: %v", err)
	}
	stored, err := x.GetImporterConfig(ctx, "GIMI")
	if err != nil || stored.XXMIVersion != cfg.XXMIVersion {
		t.Fatalf("auto-update changed the pin: %+v, err = %v", stored.XXMIVersion, err)
	}
}

func TestSelectedLegacyInjectorVersionNormalizesPin(t *testing.T) {
	t.Parallel()
	service := New()
	useTestAppData(t, service)
	if got := service.selectedLegacyInjectorVersion(context.Background(), ImporterConfig{}, "v1.7.6"); got != "1.7.6" {
		t.Fatalf("selected legacy injector version = %q", got)
	}
}

func TestCachedLibsVersionClearsInstalledUpdateBeforeDeployment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, deployed, skipped, installed string
		verified                           bool
		available                          bool
	}{
		{name: "downloaded update", deployed: "1.1.7", verified: true, installed: "1.2.0"},
		{name: "missing update", deployed: "1.1.7", installed: "1.1.7", available: true},
		{name: "skipped update", deployed: "1.1.7", skipped: "1.2.0", verified: true, installed: "1.1.7"},
		{name: "initial download", verified: true, installed: "1.2.0"},
		{name: "unverified initial cache", available: true},
		{name: "already deployed", deployed: "1.2.0", installed: "1.2.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			installed := cachedLibsVersion("1.2.0", tc.skipped, "", tc.deployed, func(version string) bool {
				if version != "1.2.0" {
					t.Fatalf("verified version = %q", version)
				}
				return tc.verified
			})
			if installed != tc.installed || updateAvailable("1.2.0", installed, tc.skipped) != tc.available {
				t.Fatalf("installed = %q, available = %v", installed, updateAvailable("1.2.0", installed, tc.skipped))
			}
		})
	}
}

func TestNewestCachedPackageVersionUsesVersionOrder(t *testing.T) {
	service := New()
	root := useTestAppData(t, service)
	for _, pkg := range []string{"xxmi-libs", "gi-fps-unlocker"} {
		parent := filepath.Join(root, "packages", pkg)
		for _, version := range []string{"1.7.6", "1.7.5", "1.7.7.tmp-abcd"} {
			if err := os.MkdirAll(filepath.Join(parent, version), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if got := service.newestCachedPackageVersion(pkg); got != "1.7.6" {
			t.Fatalf("%s newest cached version = %q", pkg, got)
		}
	}
}

func TestCachedReleaseVersionKeepsSelectedReleaseAcrossUpdateChecks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	service := New()
	root := useTestAppData(t, service)
	service.UseClient(client)
	for _, version := range []string{"1.7.5", "1.7.6"} {
		if err := os.MkdirAll(filepath.Join(root, "packages", "gi-fps-unlocker", version), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	verified := func(string) bool { return true }
	latest := "1.7.5"
	if err := client.XXMIPackages.Upsert(
		ctx,
		db.XXMIPackageRow{Package: "gi-fps-unlocker", LatestVersion: &latest},
	); err != nil {
		t.Fatal(err)
	}
	if got := service.cachedReleaseVersion(ctx, "gi-fps-unlocker", verified); got != "1.7.6" {
		t.Fatalf("version before downgrade = %q, want the newest cached 1.7.6", got)
	}

	if err := service.recordSelectedRelease(ctx, "gi-fps-unlocker", latest); err != nil {
		t.Fatal(err)
	}
	if got := service.cachedReleaseVersion(ctx, "gi-fps-unlocker", verified); got != "1.7.5" {
		t.Fatalf("version after downgrade = %q, want 1.7.5", got)
	}

	// A newer release that is not installed yet must not hand the launch back to the release the user left.
	newer := "1.7.7"
	if err := client.XXMIPackages.Upsert(
		ctx,
		db.XXMIPackageRow{Package: "gi-fps-unlocker", LatestVersion: &newer},
	); err != nil {
		t.Fatal(err)
	}
	if got := service.cachedReleaseVersion(ctx, "gi-fps-unlocker", verified); got != "1.7.5" {
		t.Fatalf("version after the latest release changed = %q, want 1.7.5", got)
	}

	if err := service.recordSelectedRelease(ctx, "gi-fps-unlocker", "1.7.6"); err != nil {
		t.Fatal(err)
	}
	if got := service.cachedReleaseVersion(ctx, "gi-fps-unlocker", verified); got != "1.7.6" {
		t.Fatalf("version after installing 1.7.6 = %q, want 1.7.6", got)
	}
}

func TestAutoUpdateUsesEnabledDefaultBeforeSettingsPageOpens(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	useSignedSharedProvider(t, client)
	checks := 0
	x := NewWithOptions(Options{EventEmit: func(name string, _ ...any) {
		if name == "xxmi:updates" {
			checks++
		}
	}})
	useTestAppData(t, x)
	x.UseClient(client)
	useBuiltinLauncher(t, x)
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = true
	if err := x.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	for _, pkg := range []string{"importer:GIMI", "xxmi-libs"} {
		if err := client.XXMIPackages.Upsert(ctx, db.XXMIPackageRow{
			Package: pkg, UpdateCheckTime: time.Now().Unix(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := x.autoUpdateForLaunch(ctx, "GIMI", nil, LaunchOptions{}); err != nil || checks != 1 {
		t.Fatalf("default auto-update: checks = %d, err = %v", checks, err)
	}
	disabled := "false"
	if err := client.Settings.Upsert(ctx, "xxmi_auto_update", &disabled); err != nil {
		t.Fatal(err)
	}
	if err := x.autoUpdateForLaunch(ctx, "GIMI", nil, LaunchOptions{}); err != nil || checks != 1 {
		t.Fatalf("disabled auto-update: checks = %d, err = %v", checks, err)
	}
	notify := "notify"
	if err := client.Settings.Upsert(ctx, "xxmi_auto_update", &notify); err != nil {
		t.Fatal(err)
	}
	if err := x.autoUpdateForLaunch(ctx, "GIMI", nil, LaunchOptions{}); err != nil || checks != 1 {
		t.Fatalf("asking auto-update: checks = %d, err = %v", checks, err)
	}
}

func TestLaunchUpdatesAsksOnlyForInstallablePackagesWhenNotifying(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	useSignedSharedProvider(t, client)
	x := New()
	useTestAppData(t, x)
	x.UseClient(client)
	useBuiltinLauncher(t, x)
	for key, pin := range map[string]VersionPin{
		"GIMI": {Pinned: "1.7.6", Notify: true},
		"SRMI": {Pinned: "1.7.6"},
	} {
		cfg, err := DefaultImporterConfig(key, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cfg.Enabled = true
		cfg.PackageVersion = VersionPin{Pinned: "1.0.0"}
		cfg.PackageSource = PackageSources(key)[0]
		writeInstalledImporterPackage(t, key, cfg.ImporterFolder, "1.0.0")
		cfg.XXMIVersion = pin
		if err := x.SaveImporterConfig(ctx, key, cfg); err != nil {
			t.Fatal(err)
		}
	}
	for _, pkg := range []string{"importer:GIMI", "importer:SRMI", "xxmi-libs"} {
		latest := "1.7.7"
		if err := client.XXMIPackages.Upsert(ctx, db.XXMIPackageRow{
			Package: pkg, LatestVersion: &latest, UpdateCheckTime: time.Now().Unix(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// The default mode installs silently, so nothing waits for confirmation.
	if pending, err := x.LaunchUpdates(ctx, "GIMI"); err != nil || len(pending) != 0 {
		t.Fatalf("automatic mode asked for %+v, err = %v", pending, err)
	}
	notify := "notify"
	if err := client.Settings.Upsert(ctx, "xxmi_auto_update", &notify); err != nil {
		t.Fatal(err)
	}
	pending, err := x.LaunchUpdates(ctx, "GIMI")
	if err != nil || len(pending) != 1 || pending[0].Package != "xxmi-libs" || pending[0].Importer != "GIMI" {
		t.Fatalf("notifying pin asked for %+v, err = %v", pending, err)
	}
	if pending, err := x.LaunchUpdates(ctx, "SRMI"); err != nil || len(pending) != 0 {
		t.Fatalf("fixed versions asked for %+v, err = %v", pending, err)
	}
}

func TestAutoUpdateLeavesPinnedPackagesUntouched(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	x := New()
	useTestAppData(t, x)
	x.UseClient(client)
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = true
	cfg.PackageVersion = VersionPin{Pinned: "1.0.0"}
	writeInstalledImporterPackage(t, "GIMI", cfg.ImporterFolder, "1.0.0")
	cfg.XXMIVersion = VersionPin{Pinned: "1.7.6"}
	if err := x.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	for pkg, latest := range map[string]string{
		"importer:GIMI": "1.1.0", "xxmi-libs": "1.7.7", providerTestPackage: "1.7.7-nhd.1",
	} {
		if err := client.XXMIPackages.Upsert(ctx, db.XXMIPackageRow{
			Package: pkg, LatestVersion: &latest, UpdateCheckTime: time.Now().Unix(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := x.autoUpdateForLaunch(ctx, "GIMI", nil, LaunchOptions{}); err != nil {
		t.Fatalf("pinned packages triggered auto-install: %v", err)
	}
	stored, err := x.GetImporterConfig(ctx, "GIMI")
	if err != nil || stored.PackageVersion.Pinned != "1.0.0" || stored.XXMIVersion.Pinned != "1.7.6" {
		t.Fatalf("auto-update changed pins: %+v, err = %v", stored, err)
	}
}

func TestSelectedUpdatePreservesNewVersionPin(t *testing.T) {
	ctx := t.Context()
	var releases []providerTestRelease
	for _, version := range []string{"2.1.0", "2.0.0"} {
		image := testCustomDLLImage(version)
		releases = append(releases, providerTestRelease{
			tag: "v" + version, data: image, digest: providerTestDigest(image),
			companions: map[string][]byte{
				providerLoaderName: testCustomDLLImage("loader"), providerCompilerName: testCustomDLLImage("compiler"),
			},
		})
	}
	service, client, _ := newProviderTestService(t, releases)
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.LibsProvider = true, "myparsleycat"
	cfg.XXMIVersion = VersionPin{Follow: "latest"}
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	provider, _ := lookupOverlayPackage(providerTestPackage)
	if _, err := service.ensureProviderDLL(ctx, provider, "2.0.0"); err != nil {
		t.Fatal(err)
	}
	latest := "2.1.0"
	if err := client.XXMIPackages.Upsert(
		ctx,
		db.XXMIPackageRow{Package: providerTestPackage, LatestVersion: &latest},
	); err != nil {
		t.Fatal(err)
	}
	statuses, err := service.CheckUpdates(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	var selected []UpdateStatus
	for _, status := range statuses {
		if status.Package == providerTestPackage && status.Available {
			selected = append(selected, status)
		}
	}
	if len(selected) != 1 {
		t.Fatalf("expected one provider update, got %+v", statuses)
	}

	cfg.XXMIVersion = VersionPin{Pinned: "2.0.0", Notify: true}
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	err = service.InstallSelectedUpdates(ctx, "GIMI", selected, nil)
	if !errors.Is(err, ErrUpdateSelectionChanged) {
		t.Errorf("stale selection: %v", err)
	}
	saved, err := service.GetImporterConfig(ctx, "GIMI")
	if err != nil || saved.XXMIVersion != cfg.XXMIVersion {
		t.Fatalf("saved pin = %+v, err = %v", saved.XXMIVersion, err)
	}
}

func TestPendingSelectionAfterPartialUpdate(t *testing.T) {
	first := UpdateStatus{Importer: "WWMI", Package: "XXMI", Installed: "1", LatestVersion: "2", Available: true}
	second := first
	second.Importer = "GIMI"
	selected := []UpdateStatus{first, second}
	first.Installed, first.Available = "2", false
	pending, err := pendingSelection(selected, []UpdateStatus{second, first})
	if err != nil || len(pending) != 1 || pending[0] != second {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
	second.LatestVersion = "3"
	if _, err := pendingSelection(selected, []UpdateStatus{first, second}); !errors.Is(err, ErrUpdateSelectionChanged) {
		t.Fatalf("changed version was not rejected: %v", err)
	}
}
