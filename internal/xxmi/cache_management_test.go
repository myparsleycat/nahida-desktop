package xxmi

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"nahida.live/desktop/internal/db"
)

func TestListCachedLibsSeparatesSelectedVersionFromDeployedReferences(t *testing.T) {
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
	useTestAppData(t, service)
	service.UseClient(client)
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.LibsProvider = true, signedLibsProvider
	cfg.XXMIVersion = VersionPin{Pinned: "1.2.0"}
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfg.ImporterFolder, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest, err := json.Marshal(runtimeManifest{Mode: RuntimeXXMI, Source: "xxmi-libs@1.1.7"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.ImporterFolder, runtimeManifestName), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := service.cacheRoot()
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"1.1.7", "1.2.0", "1.1.6"} {
		if err := os.MkdirAll(filepath.Join(root, "packages", "xxmi-libs", version), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	versions, err := service.ListCachedLibs(ctx)
	if err != nil || len(versions) != 3 {
		t.Fatalf("cached libraries = %+v, err = %v", versions, err)
	}
	for _, version := range versions {
		if version.InUse != (version.Version == "1.2.0") || version.Referenced != (version.Version != "1.1.6") {
			t.Fatalf("cached library usage = %+v", version)
		}
	}
	removed, err := service.PruneLibsCache(ctx)
	if err != nil || len(removed) != 1 || removed[0] != "1.1.6" {
		t.Fatalf("pruned libraries = %v, err = %v", removed, err)
	}
	for _, version := range []string{"1.1.7", "1.2.0"} {
		if _, err := os.Stat(filepath.Join(root, "packages", "xxmi-libs", version)); err != nil {
			t.Fatalf("referenced version %s was removed: %v", version, err)
		}
	}
}

func TestPruneLibsCachePreservesLegacyImportersPinnedXXMIVersion(t *testing.T) {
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
	useTestAppData(t, service)
	service.UseClient(client)
	for _, pin := range []struct {
		key     string
		mode    RuntimeMode
		version string
	}{
		{"GIMI", RuntimeLegacy, "1.2.3"},
		{"WWMI", RuntimeXXMI, "1.3.0"},
	} {
		cfg, err := DefaultImporterConfig(pin.key, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cfg.Mode = pin.mode
		cfg.XXMIVersion = VersionPin{Pinned: pin.version}
		if err := service.SaveImporterConfig(ctx, pin.key, cfg); err != nil {
			t.Fatal(err)
		}
	}
	root, err := service.cacheRoot()
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "packages", "xxmi-libs")
	for _, version := range []string{"1.2.3", "1.3.0", "9.9.9"} {
		if err := os.MkdirAll(filepath.Join(parent, version), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := service.PruneLibsCache(ctx)
	if err != nil || len(removed) != 1 || removed[0] != "9.9.9" {
		t.Fatalf("pruned versions = %v, err = %v", removed, err)
	}
	for _, version := range []string{"1.2.3", "1.3.0"} {
		if _, err := os.Stat(filepath.Join(parent, version)); err != nil {
			t.Fatalf("pinned version %s was removed: %v", version, err)
		}
	}
}

func TestLibsCacheReferencesLegacyExtraDLLInjector(t *testing.T) {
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
	useTestAppData(t, service)
	service.UseClient(client)
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Mode = RuntimeLegacy
	cfg.XXMIVersion = VersionPin{Pinned: "1.2.3"}
	cfg.ExtraLibraries.Enabled = true
	cfg.ExtraLibraries.Paths = []string{filepath.Join(t.TempDir(), "extra.dll")}
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	referenced, err := service.libsCacheReferences(ctx)
	_, protected := referenced.releases["xxmi-libs@1.2.3"]
	if err != nil || !protected {
		t.Fatalf("references = %v, err = %v", referenced, err)
	}
}

func TestPruneLibsCacheSeparatesProvidersAndKeepsForkReleases(t *testing.T) {
	ctx := t.Context()
	latest := testCustomDLLImage("2.0.2")
	companions := map[string][]byte{providerLoaderName: latest, providerCompilerName: latest}
	service, client, _ := newProviderTestService(t, []providerTestRelease{
		{tag: "v2.0.2", data: latest, digest: providerTestDigest(latest), companions: companions},
	})
	root, err := service.cacheRoot()
	if err != nil {
		t.Fatal(err)
	}
	latestVersion := "2.0.2"
	if err := client.XXMIPackages.Upsert(ctx, db.XXMIPackageRow{
		Package: providerTestPackage, LatestVersion: &latestVersion,
	}); err != nil {
		t.Fatal(err)
	}
	spec, _ := lookupLibsProvider(defaultLibsProvider)
	if _, err := service.ensureProviderDLL(ctx, spec, latestVersion); err != nil {
		t.Fatal(err)
	}
	cfg, err := DefaultImporterConfig("WWMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = true
	if err := service.SaveImporterConfig(ctx, "WWMI", cfg); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(cfg.ImporterFolder, runtimeManifestName), []byte(`{
		"mode":"xxmi","source":"xxmi-libs-myparsleycat@2.0.1","provider":"xxmi-libs-myparsleycat@2.0.1"
	}`))
	cfg, err = DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.XXMIVersion = VersionPin{Pinned: "1.3.4-nhd.39"}
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"xxmi-libs/1.3.4", "xxmi-libs/2.0.1", providerTestPackage + "/2.0.1",
		providerTestPackage + "/2.0.0", providerTestPackage + "/1.3.4-nhd.39",
	} {
		writeTestFile(t, filepath.Join(root, "packages", path, "fixture"), nil)
	}
	outside := t.TempDir()
	writeTestFile(t, filepath.Join(outside, "fixture"), nil)
	junction := filepath.Join(root, "packages", providerTestPackage, "3.0.0")
	createXXMIJunction(t, outside, junction)

	before, err := service.ListCachedLibs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []CachedLibs{
		{Provider: signedLibsProvider, Version: "2.0.1"},
		{Provider: signedLibsProvider, Version: "1.3.4", Referenced: true},
		{Provider: defaultLibsProvider, Version: "2.0.2", Referenced: true, InUse: true},
		{Provider: defaultLibsProvider, Version: "2.0.1", Referenced: true},
		{Provider: defaultLibsProvider, Version: "2.0.0"},
		{Provider: defaultLibsProvider, Version: "1.3.4-nhd.39", Referenced: true},
	}
	if !slices.Equal(before, want) {
		t.Fatalf("cached libraries = %+v, want %+v", before, want)
	}
	release, err := service.HoldImporter("WWMI")
	if err != nil {
		t.Fatal(err)
	}
	removed, err := service.PruneLibsCache(ctx)
	release()
	if err == nil || err.Error() != "XXMI_BUSY" || len(removed) != 0 {
		t.Fatalf("prune while importer is held removed %v, err = %v", removed, err)
	}
	removed, err = service.PruneLibsCache(ctx)
	if err != nil || !slices.Equal(removed, []string{"2.0.1", "2.0.0"}) {
		t.Fatalf("pruned libraries = %v, err = %v", removed, err)
	}
	after, err := service.ListCachedLibs(ctx)
	if err != nil || !slices.Equal(after, slices.DeleteFunc(want, func(entry CachedLibs) bool {
		return !entry.Referenced
	})) {
		t.Fatalf("remaining cached libraries = %+v, err = %v", after, err)
	}
	if _, err := os.Stat(filepath.Join(junction, "fixture")); err != nil {
		t.Fatalf("junction target changed during prune: %v", err)
	}
	if _, err := os.Stat(
		filepath.Join(root, "packages", providerTestPackage, "2.0.0"),
	); !errors.Is(
		err,
		os.ErrNotExist,
	) {
		t.Fatalf("old provider cache was not removed: %v", err)
	}
}

func TestListCachedLibsUsesVersionOrder(t *testing.T) {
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
	for _, version := range []string{"1.7.9", "1.7.10", "1.7.10-rc.1"} {
		if err := os.MkdirAll(filepath.Join(root, "packages", "xxmi-libs", version), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	service.UseClient(client)
	versions, err := service.ListCachedLibs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"1.7.10", "1.7.10-rc.1", "1.7.9"}
	if len(versions) != len(want) {
		t.Fatalf("cached library versions = %+v", versions)
	}
	for i, version := range versions {
		if version.Version != want[i] {
			t.Fatalf("cached library versions = %+v, want %v", versions, want)
		}
	}
}

func TestPruneLibsCacheKeepsVersionBeingSaved(t *testing.T) {
	for _, name := range []string{"version change", "importer config"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			started, proceed := make(chan struct{}), make(chan struct{})
			image, previous := testCustomDLLImage("2.0.1"), testCustomDLLImage("2.0.2")
			service, client, _ := newProviderTestService(t, []providerTestRelease{
				{
					tag: "v2.0.1", data: image, digest: providerTestDigest(image), started: started, proceed: proceed,
					companions: map[string][]byte{providerLoaderName: image, providerCompilerName: image},
				},
				{tag: "v2.0.2", data: previous, digest: providerTestDigest(previous)},
			})
			resumed := false
			defer func() {
				if !resumed {
					close(proceed)
				}
			}()
			useSignedSharedProvider(t, client)
			cfg, err := DefaultImporterConfig("WWMI", t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			cfg.Enabled, cfg.LibsProvider = true, defaultLibsProvider
			cfg.XXMIVersion = VersionPin{Pinned: "2.0.2"}
			if err := service.SaveImporterConfig(ctx, "WWMI", cfg); err != nil {
				t.Fatal(err)
			}
			cfg.XXMIVersion = VersionPin{Pinned: "2.0.1"}
			saved := make(chan error, 1)
			go func() {
				if name == "version change" {
					saved <- service.SetImporterVersions(ctx, "WWMI", ImporterVersions{XXMI: &cfg.XXMIVersion})
				} else {
					saved <- service.SaveImporterConfigWithLibraries(ctx, "WWMI", cfg, nil)
				}
			}()
			select {
			case <-started:
			case err := <-saved:
				t.Fatalf("save ended before downloading: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}

			// If pruning can start now, let it take the settings lock before releasing the download.
			pruneCanStart := service.updateMu.TryLock()
			if pruneCanStart {
				service.updateMu.Unlock()
			}
			pruned := make(chan error, 1)
			go func() {
				_, err := service.PruneLibsCache(ctx)
				pruned <- err
			}()
			if pruneCanStart {
				for service.customDLLMu.TryLock() {
					service.customDLLMu.Unlock()
					if err := ctx.Err(); err != nil {
						t.Fatal(err)
					}
					runtime.Gosched()
				}
			}
			close(proceed)
			resumed = true
			for _, result := range []chan error{saved, pruned} {
				select {
				case err := <-result:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if _, err := os.Stat(filepath.Join(providerTestCache(t, service, "2.0.1"), customDLLName)); err != nil {
				t.Fatalf("cache for the saved version is missing: %v", err)
			}
		})
	}
}

func TestListCachedLibsKeepsSpectrumQTWhenForkCacheIsDamaged(t *testing.T) {
	ctx := t.Context()
	service, client, _ := newProviderTestService(t, nil)
	useSignedSharedProvider(t, client)
	root, err := service.cacheRoot()
	if err != nil {
		t.Fatal(err)
	}
	signed := filepath.Join(root, "packages", "xxmi-libs", "1.4.4", "fixture")
	writeTestFile(t, signed, nil)
	writeTestFile(t, filepath.Join(root, "packages", providerTestPackage), nil)
	overview, err := service.GetOverview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(overview.LibsCache, func(entry CachedLibs) bool {
		return entry.Provider == signedLibsProvider && entry.Version == "1.4.4"
	}) || !overview.LibsCacheIncomplete || !slices.ContainsFunc(overview.CacheIssues, func(issue string) bool {
		return strings.Contains(issue, providerTestPackage)
	}) {
		t.Fatalf("cache overview = %+v, issues = %v", overview.LibsCache, overview.CacheIssues)
	}
	if _, err := service.PruneLibsCache(ctx); err == nil {
		t.Fatal("prune succeeded with an incomplete cache listing")
	}
	if _, err := os.Stat(signed); err != nil {
		t.Fatalf("healthy cache is missing after the failed prune: %v", err)
	}
}
