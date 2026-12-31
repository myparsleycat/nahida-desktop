package xxmi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/compatibility"
	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/provenance"
	"nahida.live/desktop/internal/watcher"
)

func TestInstallBuiltinImporterPreservesModsAndExternalConfig(t *testing.T) {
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
	writeXXMITestConfig(t, root)
	externalConfig, err := os.ReadFile(filepath.Join(root, xxmiConfigName))
	if err != nil {
		t.Fatal(err)
	}
	importerFolder := filepath.Join(root, "GIMI")
	if err := os.MkdirAll(filepath.Join(importerFolder, "Mods"), 0o755); err != nil {
		t.Fatal(err)
	}
	mainINI := filepath.Join(importerFolder, "Core", "GIMI", "main.ini")
	if err := os.MkdirAll(filepath.Dir(mainINI), 0o755); err != nil {
		t.Fatal(err)
	}
	const oldMain = "global $version = 1.22\n"
	for name, content := range map[string]string{
		"d3dx.ini": "user ini", "Mods/user.ini": "user mod", "Core/GIMI/main.ini": oldMain,
	} {
		if err := os.WriteFile(filepath.Join(importerFolder, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	zipBody := writeXXMITestZip(t, map[string]string{
		"Core/GIMI/main.ini": "global $version = 1.23\n", "d3dx.ini": "package ini",
		"Mods/package.ini": "package mod", "ShaderFixes/new.hlsl": "shader",
	})
	digest := sha256.Sum256(zipBody)
	assetURL := "https://github.com/SilentNightSound/GIMI-Package/releases/download/v1.2.3/GIMI-PACKAGE-v1.2.3.zip"
	releases := fmt.Sprintf(
		`[ {"tag_name":"v1.2.3","body":"## Changes\nunsigned", "assets":[{"name":"GIMI-PACKAGE-v1.2.3.zip","browser_download_url":%q,"digest":"sha256:%s"}]} ]`,
		assetURL,
		hex.EncodeToString(digest[:]),
	)
	httpClient := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		var body []byte
		switch request.URL.String() {
		case "https://api.github.com/repos/SilentNightSound/GIMI-Package/releases?per_page=100&page=1":
			body = []byte(releases)
		case assetURL:
			body = zipBody
		case "https://api.github.com/repos/SpectrumQT/XXMI-Libs-Package/releases?per_page=100&page=1":
			body = []byte(`[]`)
		default:
			t.Fatalf("unexpected request %s", request.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header),
			Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
	})}
	infraClient := infra.NewClientWithOptions(infra.ClientOptions{HTTPClient: httpClient, Status: infra.BackendOnline})
	download := infra.NewDownload()
	download.UseClient(infraClient)
	var lookup func(context.Context, string) []platform.ProcessInfo
	var logOutput bytes.Buffer
	service := NewWithOptions(Options{
		HTTP: infraClient, Download: download, Archive: infra.NewArchive(),
		Log: infra.NewLogWithOptions(infra.LogOptions{Writer: &logOutput, DisableFile: true}),
		FindImporterLockingProcesses: func(ctx context.Context, path string) []platform.ProcessInfo {
			if lookup == nil {
				return nil
			}
			return lookup(ctx, path)
		},
	})
	useTestAppData(t, service)
	service.UseClient(client)
	useBuiltinLauncher(t, service)
	cfg, err := service.GetImporterConfig(ctx, "GIMI")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ImporterFolder = importerFolder
	cfg.OverwriteINI = false
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	cfg.PackageVersion = VersionPin{Pinned: "1.2.3"}
	cfg.ProcessTimeout = 40
	input := InstallImporterPackageInput{Importer: "GIMI", Version: "v1.2.3", Config: &cfg}
	watch, err := watcher.WatchTree([]string{filepath.Join(importerFolder, "Mods")},
		watcher.TreeConfig{Depth: -1, Ops: watcher.All}, func(watcher.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = watch.Close() })
	service.UseImporterMaintenance(func(context.Context) (func([]ImportedImporter) error, error) {
		if err := watch.Close(); err != nil {
			return nil, err
		}
		return func([]ImportedImporter) error {
			var err error
			watch, err = watcher.WatchTree([]string{filepath.Join(importerFolder, "Mods")},
				watcher.TreeConfig{Depth: -1, Ops: watcher.All}, func(watcher.Event) {})
			return err
		}, nil
	})
	if err := service.InstallImporterPackage(
		ctx,
		input,
	); err == nil ||
		!strings.Contains(err.Error(), "XXMI_UNSIGNED_RELEASE") {
		t.Fatalf("unsigned release accepted without confirmation: %v", err)
	}
	stored, err := service.GetImporterConfig(ctx, "GIMI")
	if err != nil || stored.PackageVersion.Pinned != "" || stored.ProcessTimeout == 40 {
		t.Fatalf("failed install persisted the draft: %+v, err = %v", stored, err)
	}
	input.AllowUnsigned = true
	for _, outcome := range []string{"found", "empty", "cancelled"} {
		t.Run(outcome, func(t *testing.T) {
			held, err := os.Open(mainINI)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = held.Close() }()
			installCtx, cancel := context.WithCancel(t.Context())
			defer cancel()

			lookups := 0
			holder := platform.ProcessInfo{Name: "Game", PID: 1234}
			lookup = func(_ context.Context, path string) []platform.ProcessInfo {
				lookups++
				if !platform.SamePathFold(path, importerFolder) {
					t.Errorf("lookup folder = %q, want %q", path, importerFolder)
				}
				if entries, globErr := filepath.Glob(filepath.Join(root, ".nahida-gimi-install.*")); globErr != nil ||
					len(entries) != 0 {
					t.Errorf("lookup ran before cleanup: %v, err = %v", entries, globErr)
				}
				if outcome == "cancelled" {
					cancel()
				}
				if outcome == "empty" {
					return nil
				}
				return []platform.ProcessInfo{holder}
			}
			t.Cleanup(func() { lookup = nil })
			logOutput.Reset()
			err = service.InstallImporterPackage(installCtx, input)
			inUse, ok := errors.AsType[*ImporterFolderInUseError](err)
			if !ok || !strings.Contains(inUse.Error(), "XXMI_IMPORTER_FOLDER_IN_USE:") {
				t.Fatalf("blocked install returned %v, want importer folder in use", err)
			}
			if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
				t.Fatalf("original Windows error missing: %v", err)
			}
			if lookups != 1 {
				t.Fatalf("lock lookups = %d, want one", lookups)
			}
			if outcome == "found" {
				if len(inUse.Processes) != 1 || inUse.Processes[0] != holder {
					t.Fatalf("locking processes = %v, want %v", inUse.Processes, holder)
				}
				logged := logOutput.String()
				if !strings.Contains(logged, `"locking_processes":[{"name":"Game","pid":1234}]`) ||
					!strings.Contains(logged, `"rollback":"rolled-back"`) {
					t.Fatalf("lock or rollback diagnostic missing: %s", logged)
				}
			} else if len(inUse.Processes) != 0 {
				t.Fatalf("%s lookup returned processes: %v", outcome, inUse.Processes)
			}
			assertFile(t, mainINI, oldMain)
			assertFile(t, filepath.Join(importerFolder, "Mods", "user.ini"), "user mod")
			assertFile(t, filepath.Join(importerFolder, "d3dx.ini"), "user ini")
			stored, err := service.GetImporterConfig(t.Context(), "GIMI")
			if err != nil || stored.PackageVersion.Pinned != "" || stored.ProcessTimeout == 40 {
				t.Fatalf("blocked install persisted the draft: %+v, err = %v", stored, err)
			}
		})
	}
	t.Run("later dependency fails", func(t *testing.T) {
		failure := errors.New("library update failed")
		err := service.withUpdateRollback(t.Context(), []string{"GIMI"}, func(ctx context.Context) error {
			if err := service.installImporterPackage(ctx, input, nil); err != nil {
				return err
			}
			if err := service.recordSelectedRelease(ctx, "xxmi-libs", "1.7.6"); err != nil {
				return err
			}
			return failure
		})
		if !errors.Is(err, failure) {
			t.Fatal(err)
		}
		assertFile(t, mainINI, oldMain)
		assertFile(t, filepath.Join(importerFolder, "Mods", "user.ini"), "user mod")
		saved, err := service.GetImporterConfig(ctx, "GIMI")
		if err != nil || saved.PackageVersion != stored.PackageVersion ||
			saved.ProcessTimeout != stored.ProcessTimeout {
			t.Fatalf("failed batch changed the importer: %+v, err = %v", saved, err)
		}
		pkg, err := client.XXMIPackages.Get(ctx, "xxmi-libs")
		if err != nil || pkg != nil && pkg.SelectedVersion != nil {
			t.Fatalf("failed batch changed the selected version: %+v, err = %v", pkg, err)
		}
	})
	cacheRoot, err := service.cacheRoot()
	if err != nil {
		t.Fatal(err)
	}
	backupPattern := filepath.Join(cacheRoot, "backups", "GIMI *", "d3dx.ini")
	failedInstallBackups, err := filepath.Glob(backupPattern)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.InstallImporterPackage(ctx, input); err != nil {
		t.Fatal(err)
	}
	assertFile(t, mainINI, "global $version = 1.23\n")
	stored, err = service.GetImporterConfig(ctx, "GIMI")
	if err != nil || stored.PackageVersion != cfg.PackageVersion || stored.ProcessTimeout != 40 {
		t.Fatalf("successful install did not persist the draft: %+v, err = %v", stored, err)
	}
	assertFile(t, filepath.Join(importerFolder, "Mods", "user.ini"), "user mod")
	assertFile(t, filepath.Join(importerFolder, "d3dx.ini"), "user ini")
	assertFile(t, filepath.Join(importerFolder, "ShaderFixes", "new.hlsl"), "shader")
	if _, err := os.Stat(filepath.Join(importerFolder, "Mods", "package.ini")); !os.IsNotExist(err) {
		t.Fatalf("package mod copied: %v", err)
	}
	if err := service.InstallImporterPackage(ctx, input); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(importerFolder, "Mods", "user.ini"), "user mod")
	assertFile(t, filepath.Join(importerFolder, "d3dx.ini"), "user ini")
	backups, err := filepath.Glob(backupPattern)
	if err != nil || len(backups)-len(failedInstallBackups) != 2 {
		t.Fatalf("consecutive INI backups = %v, err = %v", backups, err)
	}
	for _, backup := range backups {
		assertFile(t, backup, "user ini")
	}
	gotConfig, err := os.ReadFile(filepath.Join(root, xxmiConfigName))
	if err != nil || !bytes.Equal(gotConfig, externalConfig) {
		t.Fatalf("external config changed: %v", err)
	}

	// Importer installation already owns the package lock when preparing pinned libraries.
	cfg.XXMIVersion = VersionPin{Pinned: "1.7.6"}
	if err := service.InstallImporterPackage(ctx, input); err == nil ||
		!strings.Contains(err.Error(), "XXMI libraries release 1.7.6 not found") {
		t.Fatalf("library preparation failure was not returned: %v", err)
	}
	stored, err = service.GetImporterConfig(ctx, "GIMI")
	if err != nil || stored.XXMIVersion.Pinned != "" {
		t.Fatalf("library failure persisted the draft: %+v, err = %v", stored, err)
	}
	cfg.XXMIVersion = stored.XXMIVersion

	// A settings write failure must restore the installed tree and keep the previous settings.
	if _, err := client.SQL().ExecContext(ctx, `CREATE TRIGGER reject_importer_update
		BEFORE UPDATE ON xxmi_importers BEGIN SELECT RAISE(ABORT, 'settings write failed'); END`); err != nil {
		t.Fatal(err)
	}
	shader := filepath.Join(importerFolder, "ShaderFixes", "new.hlsl")
	if err := os.WriteFile(shader, []byte("previous shader"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.ProcessTimeout = 41
	if err := service.InstallImporterPackage(
		ctx,
		input,
	); err == nil ||
		!strings.Contains(err.Error(), "settings write failed") {
		t.Fatalf("settings failure was not returned: %v", err)
	}
	assertFile(t, shader, "previous shader")
	assertFile(t, filepath.Join(importerFolder, "Mods", "user.ini"), "user mod")
	stored, err = service.GetImporterConfig(ctx, "GIMI")
	if err != nil || stored.ProcessTimeout != 40 {
		t.Fatalf("settings failure changed the draft: %+v, err = %v", stored, err)
	}
}

func useAPMITestReleases(t *testing.T, service *XXMI) map[string][]byte {
	t.Helper()
	const releaseURL = "https://github.com/myparsleycat/APMI-Package/releases/download/"
	files := map[string][]byte{}
	var releases []string
	declaration := []byte(
		`{"schema":1,"component":"importer:APMI","source":"myparsleycat","version":"0.5.1","provides":[],"requires":[{"target":"nahida-desktop","minVersion":"3.69.0"}]}`,
	)
	for _, version := range []string{"0.3.1", "0.3.2", "0.3.3", "0.5.1"} {
		asset := "APMI-PACKAGE-v" + version + ".zip"
		if version == "0.5.1" {
			asset = "APMI-PACKAGE-v0.5.1-nhd.zip"
		}
		zip := writeXXMITestZip(t, map[string]string{
			"Core/APMI/main.ini": "global $version = 0." + version[2:3] + version[4:] + "\n",
			"d3dx.ini":           "package ini",
		})
		files[releaseURL+"v"+version+"/"+asset] = zip
		assets := fmt.Sprintf(`{"name":%q,"browser_download_url":%q}`, asset, releaseURL+"v"+version+"/"+asset)
		if version == "0.5.1" {
			base := releaseURL + "v0.5.1/"
			files[base+compatibility.File] = declaration
			entry, err := json.Marshal([]map[string]string{
				{"name": asset, "browser_download_url": base + asset, "digest": "sha256:" + hashBytes(zip)},
				{
					"name":                 compatibility.File,
					"browser_download_url": base + compatibility.File,
					"digest":               "sha256:" + hashBytes(declaration),
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			assets = string(entry[1 : len(entry)-1])
		}
		if version != "0.3.1" {
			bundle := "APMI-PACKAGE-v" + version + ".sigstore.json"
			attested := zip
			if version == "0.3.2" {
				attested = []byte("other build")
			}
			digest := sha256.Sum256(attested)
			files[releaseURL+"v"+version+"/"+bundle] = []byte(
				hex.EncodeToString(digest[:]) + " " + asset + " " + version,
			)
			assets += fmt.Sprintf(`,{"name":%q,"browser_download_url":%q}`, bundle, releaseURL+"v"+version+"/"+bundle)
		}
		// The signature of a release from before provenance must no longer verify it.
		releases = append(releases, fmt.Sprintf(`{"tag_name":"v%s","body":"## Signature\n- AAAA","assets":[%s]}`,
			version, assets))
	}
	httpClient := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body, ok := files[request.URL.String()]
		if request.URL.String() == "https://api.github.com/repos/myparsleycat/APMI-Package/releases?per_page=100&page=1" {
			body, ok = []byte("["+strings.Join(releases, ",")+"]"), true
		}
		if !ok {
			t.Fatalf("unexpected request %s", request.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header),
			Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
	})}
	infraClient := infra.NewClientWithOptions(infra.ClientOptions{HTTPClient: httpClient, Status: infra.BackendOnline})
	download := infra.NewDownload()
	download.UseClient(infraClient)
	service.github = github.New(github.Options{HTTP: infraClient, Download: download})
	verifyProvider := service.verifyProvenance
	service.verifyProvenance = func(
		ctx context.Context, claim provenanceClaim, bundles []json.RawMessage, trust trustSource,
	) (json.RawMessage, error) {
		if claim.asset == customDLLName {
			return verifyProvider(ctx, claim, bundles, trust)
		}
		if claim.version == "0.5.1" &&
			hex.EncodeToString(claim.subjects[compatibility.File]) != hashBytes(declaration) {
			return nil, provenance.ErrUnverified
		}
		if len(claim.signers) != 1 || claim.signers[0].versionSubject != "apmi-package-release-version" ||
			len(bundles) != 1 ||
			string(bundles[0]) != hex.EncodeToString(claim.digest)+" "+claim.asset+" "+claim.version {
			return nil, provenance.ErrUnverified
		}
		return bundles[0], nil
	}
	return files
}

func TestInstallBuiltinImporterVerifiesProvenance(t *testing.T) {
	ctx := t.Context()
	service := NewWithOptions(Options{Archive: infra.NewArchive()})
	files := useAPMITestReleases(t, service)
	useTestAppData(t, service)
	service.UseClient(newXXMITestClient(t))
	useBuiltinLauncher(t, service)
	cfg, err := service.GetImporterConfig(ctx, "APMI")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ImporterFolder = filepath.Join(t.TempDir(), "APMI")
	if err := service.SaveImporterConfig(ctx, "APMI", cfg); err != nil {
		t.Fatal(err)
	}

	err = service.InstallImporterPackage(ctx, InstallImporterPackageInput{Importer: "APMI", Version: "0.3.1"})
	if err == nil || !strings.Contains(err.Error(), "XXMI_UNSIGNED_RELEASE") {
		t.Fatalf("release without provenance installed without confirmation: %v", err)
	}
	err = service.InstallImporterPackage(ctx, InstallImporterPackageInput{
		Importer: "APMI", Version: "0.3.2", AllowUnsigned: true,
	})
	if !errors.Is(err, provenance.ErrUnverified) {
		t.Fatalf("release whose provenance attests another build: %v", err)
	}
	err = service.InstallImporterPackage(ctx, InstallImporterPackageInput{Importer: "APMI", Version: "0.3.3"})
	if err != nil {
		t.Fatalf("release with matching provenance: %v", err)
	}
	record, err := service.GetImporterPackageVerification(ctx, "APMI")
	if err != nil || record == nil ||
		*record != (PackageVerification{Version: "0.3.3", Method: "provenance", Source: "myparsleycat"}) {
		t.Fatalf("verification record = %+v, err = %v", record, err)
	}
	engine := &restartTestEngine{
		next: compatibility.Manifest{Component: compatibility.Desktop, Source: compatibility.Fork, Version: "3.69.0"},
	}
	service.desktopUpdates = engine
	service.desktop = engine.next
	service.desktop.Version = "3.68.0"
	cfg.LibsProvider = signedLibsProvider
	cfg.Enabled = true
	service.UseCompatibilityPrompt(func(_ context.Context, p CompatibilityPlan) (CompatibilityChoice, error) {
		if !p.Restart {
			t.Fatalf("missing desktop upgrade: %#v", p)
		}
		return CompatibilityChoice{Approved: true}, nil
	})
	err = service.InstallImporterPackage(
		ctx,
		InstallImporterPackageInput{Importer: "APMI", Version: "0.5.1", Config: &cfg},
	)
	if !errors.Is(err, context.Canceled) || engine.token == "" {
		t.Fatalf("restart: %v", err)
	}
	record, err = service.GetImporterPackageVerification(ctx, "APMI")
	if err != nil || record == nil || record.Version != "0.3.3" {
		t.Fatalf("package changed before restart: %+v, %v", record, err)
	}
	service.desktop = engine.next
	service.resumeToken = engine.token
	clear(files)
	if key, err := service.ResumeCompatibility(ctx); err != nil || key != "" {
		t.Fatalf("resume manual install: %q, %v", key, err)
	}
	record, err = service.GetImporterPackageVerification(ctx, "APMI")
	if err != nil || record == nil || record.Version != "0.5.1" || record.Digest == "" {
		t.Fatalf("staged package: %+v, %v", record, err)
	}
}

func TestInstallBuiltinImporterVerifiesTrustedDigest(t *testing.T) {
	ctx := context.Background()
	client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	const releaseURL = "https://github.com/Satan1c/ZZMI-Package/releases/download/"
	files := map[string][]byte{}
	var releases []string
	for _, version := range []string{"1.6.1", "1.6.2", "1.6.3"} {
		asset := "ZZMI-Package-" + version + ".zip"
		// The source's packages wrap the importer folder in a ZZMI folder.
		zip := writeXXMITestZip(t, map[string]string{
			"ZZMI/Core/ZZMI/main.ini": "global $version = 1." + version[2:3] + version[4:] + "\n",
			"ZZMI/d3dx.ini":           "package ini",
		})
		// A release without a digest is refused before its package is downloaded, so it serves none.
		digest := ""
		switch version {
		case "1.6.2":
			sum := sha256.Sum256([]byte("other build"))
			digest = "sha256:" + hex.EncodeToString(sum[:])
			files[releaseURL+"v"+version+"/"+asset] = zip
		case "1.6.3":
			sum := sha256.Sum256(zip)
			digest = "sha256:" + hex.EncodeToString(sum[:])
			files[releaseURL+"v"+version+"/"+asset] = zip
		}
		// A signature copied into the notes must not stand in for the digest.
		releases = append(releases, fmt.Sprintf(
			`{"tag_name":"v%s","body":"## Signature\n- AAAA","assets":[{"name":%q,"browser_download_url":%q,"digest":%q}]}`,
			version,
			asset,
			releaseURL+"v"+version+"/"+asset,
			digest,
		))
	}
	httpClient := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body, ok := files[request.URL.String()]
		if request.URL.String() == "https://api.github.com/repos/Satan1c/ZZMI-Package/releases?per_page=100&page=1" {
			body, ok = []byte("["+strings.Join(releases, ",")+"]"), true
		}
		if !ok {
			t.Fatalf("unexpected request %s", request.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header),
			Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
	})}
	infraClient := infra.NewClientWithOptions(infra.ClientOptions{HTTPClient: httpClient, Status: infra.BackendOnline})
	download := infra.NewDownload()
	download.UseClient(infraClient)
	service := NewWithOptions(Options{HTTP: infraClient, Download: download, Archive: infra.NewArchive()})
	useTestAppData(t, service)
	service.UseClient(client)
	useBuiltinLauncher(t, service)
	cfg, err := service.GetImporterConfig(ctx, "ZZMI")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ImporterFolder = filepath.Join(t.TempDir(), "ZZMI")
	cfg.PackageSource = "satan1c"
	if err := service.SaveImporterConfig(ctx, "ZZMI", cfg); err != nil {
		t.Fatal(err)
	}

	err = service.InstallImporterPackage(ctx, InstallImporterPackageInput{Importer: "ZZMI", Version: "1.6.1"})
	if err == nil || !strings.Contains(err.Error(), "XXMI_UNSIGNED_RELEASE") {
		t.Fatalf("release without a digest installed without confirmation: %v", err)
	}
	err = service.InstallImporterPackage(ctx, InstallImporterPackageInput{Importer: "ZZMI", Version: "1.6.2"})
	if err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("release whose digest names another build: %v", err)
	}
	if record, err := service.GetImporterPackageVerification(ctx, "ZZMI"); err != nil || record != nil {
		t.Fatalf("rejected release recorded %+v, err = %v", record, err)
	}
	err = service.InstallImporterPackage(ctx, InstallImporterPackageInput{Importer: "ZZMI", Version: "1.6.3"})
	if err != nil {
		t.Fatalf("release with a matching digest: %v", err)
	}
	record, err := service.GetImporterPackageVerification(ctx, "ZZMI")
	if err != nil || record == nil ||
		*record != (PackageVerification{Version: "1.6.3", Method: "digest", Source: "satan1c"}) {
		t.Fatalf("verification record = %+v, err = %v", record, err)
	}
}

func TestInstallBuiltinImporterKeepsLinkedUserData(t *testing.T) {
	ctx := context.Background()
	client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	external := t.TempDir()
	writeImportSourceFiles(t, external)
	importerFolder := filepath.Join(t.TempDir(), "GIMI")
	if err := os.MkdirAll(importerFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Mods", "ShaderFixes"} {
		if err := createJunction(filepath.Join(importerFolder, name), filepath.Join(external, name)); err != nil {
			t.Fatal(err)
		}
	}
	zipBody := writeXXMITestZip(t, map[string]string{
		"Core/GIMI/main.ini": "global $version = 1.23\n", "d3dx.ini": "package ini",
		"ShaderFixes/new.hlsl": "package shader",
	})
	assetURL := "https://github.com/SilentNightSound/GIMI-Package/releases/download/v1.2.3/GIMI-PACKAGE-v1.2.3.zip"
	releases := fmt.Sprintf(
		`[ {"tag_name":"v1.2.3","body":"unsigned","assets":[{"name":"GIMI-PACKAGE-v1.2.3.zip","browser_download_url":%q}]} ]`,
		assetURL,
	)
	httpClient := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body := zipBody
		if request.URL.String() == "https://api.github.com/repos/SilentNightSound/GIMI-Package/releases?per_page=100&page=1" {
			body = []byte(releases)
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header),
			Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
	})}
	infraClient := infra.NewClientWithOptions(infra.ClientOptions{HTTPClient: httpClient, Status: infra.BackendOnline})
	download := infra.NewDownload()
	download.UseClient(infraClient)
	service := NewWithOptions(Options{HTTP: infraClient, Download: download, Archive: infra.NewArchive()})
	useTestAppData(t, service)
	service.UseClient(client)
	useBuiltinLauncher(t, service)
	cfg, err := service.GetImporterConfig(ctx, "GIMI")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ImporterFolder = importerFolder
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}

	if err := service.InstallImporterPackage(ctx, InstallImporterPackageInput{
		Importer: "GIMI", Version: "v1.2.3", AllowUnsigned: true,
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Mods", "ShaderFixes"} {
		info, err := os.Lstat(filepath.Join(importerFolder, name))
		if err != nil || !isInstallReparsePoint(info) {
			t.Fatalf("%s link was replaced: info = %v, err = %v", name, info, err)
		}
	}
	assertFile(t, filepath.Join(external, "Mods", "user.ini"), "user mod")
	assertFile(t, filepath.Join(external, "ShaderFixes", "fix.hlsl"), "user shader")
	assertFile(t, filepath.Join(external, "ShaderFixes", "new.hlsl"), "package shader")
}
