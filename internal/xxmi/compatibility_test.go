package xxmi

import (
	"bytes"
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

	"nahida.live/desktop/internal/compatibility"
	"nahida.live/desktop/internal/infra"
)

func TestCompatibilityActivePackages(t *testing.T) {
	app := compatibility.Manifest{
		Component: compatibility.Desktop,
		Version:   "3.68.0",
		Requires:  []compatibility.Requirement{{Target: "importer:ZZMI", MinVersion: "1.5.3.2"}},
	}
	dll := compatibility.Manifest{Component: compatibility.DLL, Version: "4.5.0"}
	pkg := compatibility.Manifest{Component: "importer:ZZMI"}
	if err := checkCombination(app, dll, pkg, false); err != nil {
		t.Fatalf("uninstalled game blocked desktop update: %v", err)
	}
	pkg.Version = "1.5.3.1"
	if checkCombination(app, dll, pkg, true) == nil {
		t.Fatal("custom DLL exempted package from desktop requirement")
	}
}

func TestCompatibilitySharedPin(t *testing.T) {
	x := &XXMI{}
	x.desktop = compatibility.Manifest{Component: compatibility.Desktop, Version: "3.68.0"}
	search := newReleaseSearch(t.Context(), x, false)
	dll := releaseIdentity{compatibility.DLL, compatibility.Fork, "4.4.0"}
	next := dll
	next.Version = "4.5.0"
	zz := releaseIdentity{"importer:ZZMI", compatibility.Fork, "1.5.3.2"}
	ww := releaseIdentity{"importer:WWMI", compatibility.Fork, "1.2.2.1"}
	update := zz.legacy()
	update.Requires = []compatibility.Requirement{{Target: dll.Component, MinVersion: next.Version}}
	search.known[zz] = update
	candidate := next.legacy()
	candidate.Requires = []compatibility.Requirement{{Target: ww.Component, MinVersion: "1.2.2.2"}}
	search.known[next] = candidate
	cfg := ImporterConfig{Mode: RuntimeXXMI, XXMIVersion: VersionPin{Follow: followShared}}
	games := []gameSelection{
		{key: "ZZMI", cfg: cfg, pkg: zz, dll: dll, pin: dll.Version, requestedDLL: next.Version},
		{key: "WWMI", cfg: cfg, pkg: ww, dll: dll, pin: dll.Version, requestedPackage: ww.Version},
	}
	if _, err := search.solve(games, x.desktop, CompatibilityChoice{Shared: true}); err == nil {
		t.Fatal("incompatible shared update accepted")
	}
	games[1].requestedPackage = ""
	plan, err := search.solve(games, x.desktop, CompatibilityChoice{})
	if err != nil || len(plan.games) != 1 || len(plan.SharedGames) != 2 || plan.sharedVersion != "" {
		t.Fatalf("per-game plan %#v: %v", plan, err)
	}
}

func TestCompatibilityProviderCache(t *testing.T) {
	ctx := t.Context()
	dll := testCustomDLLImage("next")
	const version = "4.5.0"
	data := []byte(
		`{"schema":1,"component":"xxmi-libs","source":"myparsleycat","version":"4.5.0","provides":["vulkan"],"requires":[{"target":"nahida-desktop","minVersion":"3.69.0"}]}`,
	)
	for _, missing := range []string{compatibility.File, ""} {
		spec, _ := lookupLibsProvider(compatibility.Fork)
		files := map[string][]byte{compatibility.File: data}
		for _, name := range spec.runtimeFiles(version) {
			files[name] = testCustomDLLImage(name)
		}
		service, _, downloads := newProviderTestService(
			t,
			[]providerTestRelease{
				{
					tag:            "v" + version,
					data:           dll,
					digest:         providerTestDigest(dll),
					companions:     files,
					unattestedFile: missing,
				},
			},
		)
		id := releaseIdentity{compatibility.DLL, spec.id, version}
		m, err := service.declaration(ctx, id, false)
		if missing != "" {
			if err == nil {
				t.Fatal("accepted unsigned declaration")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if m.Check(compatibility.Manifest{Component: compatibility.Desktop, Version: "3.68.0"}) == nil {
			t.Fatal("lost reverse constraint")
		}
		release, err := service.ensureProviderDLL(ctx, spec, version)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range release.source.Files {
			if file == compatibility.File {
				t.Fatal("declaration recorded as a deployed runtime file")
			}
		}
		count := downloads.Load()
		if _, err = service.declaration(ctx, id, true); err != nil || downloads.Load() != count {
			t.Fatalf("failed offline verification: %v", err)
		}
	}
}

type restartTestEngine struct {
	DesktopUpdates
	token string
	next  compatibility.Manifest
}

func (e *restartTestEngine) CompatibleRelease(
	ctx context.Context,
	_ bool,
	check func(context.Context, compatibility.Manifest) error,
) (compatibility.Manifest, error) {
	return e.next, check(ctx, e.next)
}

func (e *restartTestEngine) RestartForCompatibility(_ context.Context, version, token string) error {
	if version != e.next.Version {
		return errors.New("wrong desktop release")
	}
	e.token = token
	return nil
}

func TestCompatibilityResumeLaunch(t *testing.T) {
	ctx := t.Context()
	spec, _ := lookupLibsProvider(compatibility.Fork)
	dll := testCustomDLLImage("approved")
	files := map[string][]byte{
		compatibility.File: []byte(
			`{"schema":1,"component":"xxmi-libs","source":"myparsleycat","version":"4.5.0","provides":[],"requires":[{"target":"nahida-desktop","minVersion":"3.69.0"}]}`,
		),
	}
	for _, name := range spec.runtimeFiles("4.5.0") {
		files[name] = testCustomDLLImage(name)
	}
	x, client, _ := newProviderTestService(
		t,
		[]providerTestRelease{{tag: "v4.5.0", data: dll, digest: providerTestDigest(dll), companions: files}},
	)
	engine := &restartTestEngine{
		next: compatibility.Manifest{Component: compatibility.Desktop, Source: compatibility.Fork, Version: "3.69.0"},
	}
	x.desktopUpdates = engine
	x.desktop = engine.next
	x.desktop.Version = "3.68.0"
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = true
	cfg.LibsProvider = spec.id
	writeTestFile(
		t,
		filepath.Join(cfg.ImporterFolder, runtimeManifestName),
		[]byte(`{"mode":"xxmi","source":"xxmi-libs-myparsleycat@4.4.0"}`),
	)
	if err = x.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	prompts := 0
	x.UseCompatibilityPrompt(func(_ context.Context, p CompatibilityPlan) (CompatibilityChoice, error) {
		prompts++
		if !p.Restart || len(p.Changes) != 2 {
			t.Fatalf("unexpected approval: %#v", p)
		}
		return CompatibilityChoice{Approved: true}, nil
	})
	x.updateMu.Lock()
	_, err = x.compatibleUpdate(
		ctx,
		updateRequest{
			Launch:   true,
			Importer: "GIMI",
			Targets: []UpdateStatus{
				{Importer: "GIMI", Package: spec.overlayPackage, LibsProvider: spec.id, LatestVersion: "4.5.0"},
			},
		},
		nil,
	)
	x.updateMu.Unlock()
	if !errors.Is(err, context.Canceled) || engine.token == "" {
		t.Fatalf("restart failed: %v", err)
	}
	if got, err := x.resolveProviderDLLVersion(ctx, spec, "", cfg.ImporterFolder); err != nil || got != "4.4.0" {
		t.Fatalf("staged DLL activated before restart: %q, %v", got, err)
	}
	x.resumeToken = engine.token
	x.desktop = engine.next
	key, err := x.ResumeCompatibility(ctx)
	if err != nil || key != "GIMI" || prompts != 1 {
		t.Fatalf("resumed %q with %d prompts: %v", key, prompts, err)
	}
	row, err := client.XXMIPackages.Get(ctx, spec.overlayPackage)
	if err != nil || row == nil || row.SelectedVersion == nil || *row.SelectedVersion != "4.5.0" {
		t.Fatalf("release not selected: %#v, %v", row, err)
	}
	if key, err = x.ResumeCompatibility(ctx); key != "" || err != nil {
		t.Fatalf("second resume: %q, %v", key, err)
	}
}

func TestCompatibilityRetryRedownloadsOnlyApprovedArchive(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		t.Run(fmt.Sprintf("replaced=%t", replaced), func(t *testing.T) {
			cfg, err := DefaultImporterConfig("ZZMI", t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			cfg.PackageSource = "satan1c"
			spec, ok := resolveImporterPackage("ZZMI", cfg)
			if !ok {
				t.Fatal("missing fixture source")
			}
			const version = "1.6.3"
			asset := fmt.Sprintf(spec.assetFormat, version)
			assetURL := "https://github.com/Satan1c/ZZMI-Package/releases/download/v" + version + "/" + asset
			approved := writeXXMITestZip(t, map[string]string{"test.ini": "approved"})
			served := approved
			if replaced {
				served = writeXXMITestZip(t, map[string]string{"test.ini": "different"})
			}
			listing := fmt.Appendf(nil,
				`[{"tag_name":"v%s","assets":[{"name":%q,"browser_download_url":%q,"digest":%q}]}]`,
				version, asset, assetURL, providerTestDigest(served),
			)
			httpClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.String() {
				case "https://api.github.com/repos/Satan1c/ZZMI-Package/releases?per_page=100&page=1":
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewReader(listing)),
						Request:    req,
					}, nil
				case assetURL:
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewReader(served)),
						Request:    req,
					}, nil
				default:
					return nil, fmt.Errorf("unexpected URL %s", req.URL)
				}
			})}
			infraClient := infra.NewClientWithOptions(
				infra.ClientOptions{HTTPClient: httpClient, Status: infra.BackendOnline},
			)
			download := infra.NewDownload()
			download.UseClient(infraClient)
			x := NewWithOptions(Options{HTTP: infraClient, Download: download})
			useTestAppData(t, x)
			approvedRecord := PackageVerification{
				Version: version,
				Source:  spec.id,
				Method:  "digest",
				Digest:  hashBytes(approved),
			}
			plan := updateSolution{games: []gameUpdate{{
				Game:    gameSelection{key: "ZZMI", cfg: cfg},
				Package: compatibility.Manifest{Component: "importer:ZZMI", Source: spec.id, Version: version},
			}}}
			retryDir := t.TempDir()
			inputs := map[string]InstallImporterPackageInput{}
			err = x.stageSolution(t.Context(), updateRequest{}, plan, retryDir, inputs, &approvedArchives{
				records: map[string]PackageVerification{"ZZMI": approvedRecord},
			})
			if replaced {
				if err == nil || !strings.Contains(err.Error(), "differs from the approved archive") {
					t.Fatalf("retry accepted a replaced release: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			archive := inputs["ZZMI"].archive
			if archive == nil || archive.verification != approvedRecord ||
				archive.path != filepath.Join(retryDir, "ZZMI.zip") {
				t.Fatalf("retry staged %+v, want the approved archive in the retry directory", archive)
			}
			data, err := os.ReadFile(archive.path)
			if err != nil || !bytes.Equal(data, approved) {
				t.Fatalf("retry archive contents differ: %v", err)
			}
		})
	}
}

func TestCompatibilitySelectionDoesNotDowngradeAnotherImporter(t *testing.T) {
	x, client, _ := newProviderTestService(t, nil)
	x.desktopUpdates = &restartTestEngine{}
	spec, _ := lookupLibsProvider(compatibility.Fork)
	folder := t.TempDir()
	writeTestFile(
		t,
		filepath.Join(folder, runtimeManifestName),
		[]byte(`{"mode":"xxmi","source":"xxmi-libs-myparsleycat@4.4.0"}`),
	)
	ctx := t.Context()
	if err := client.XXMIPackages.SetSelectedVersion(ctx, spec.overlayPackage, "4.3.0"); err != nil {
		t.Fatal(err)
	}
	if got, err := x.resolveProviderDLLVersion(ctx, spec, "", folder); err != nil || got != "4.4.0" {
		t.Fatalf("unexpected downgrade to %q, %v", got, err)
	}
}

func TestCompatibilityIgnoresMissingInactiveDLL(t *testing.T) {
	x, _, _ := newProviderTestService(t, nil)
	x.desktopUpdates = &restartTestEngine{}
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = true
	cfg.Migoto.UnsafeMode = true
	cfg.CustomDLL = "0123456789ab"
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	client, err := x.settingsClient()
	if err != nil {
		t.Fatal(err)
	}
	if err := client.XXMIImporters.Upsert(t.Context(), "GIMI", string(data)); err != nil {
		t.Fatal(err)
	}
	if err := x.CheckDesktopCompatibility(
		t.Context(),
		compatibility.Manifest{Component: compatibility.Desktop, Version: "3.68.0"},
	); err != nil {
		t.Fatalf("uninstalled importer prevented update: %v", err)
	}
}

func TestCompatibilityResumeRejectsChangedProfile(t *testing.T) {
	ctx := t.Context()
	x, _, _ := newProviderTestService(t, nil)
	x.desktopUpdates = &restartTestEngine{}
	x.desktop = compatibility.Manifest{Component: compatibility.Desktop, Version: "3.69.0"}
	token, err := x.saveResume(
		approvedUpdate{
			Request: updateRequest{
				Launch:   true,
				Importer: "GIMI",
				Targets: []UpdateStatus{
					{
						Importer:      "GIMI",
						Package:       providerTestPackage,
						LibsProvider:  compatibility.Fork,
						LatestVersion: "4.5.0",
					},
				},
			},
			Version: x.desktop.Version,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	x.resumeToken = token
	key, err := x.ResumeCompatibility(ctx)
	if key != "" || err == nil {
		t.Fatalf("resumed launch for removed profile %q: %v", key, err)
	}
}

func TestCompatibilityTwoLocalDLLVersions(t *testing.T) {
	x, _, _ := newProviderTestService(t, nil)
	x.desktop = compatibility.Manifest{Component: compatibility.Desktop, Version: "3.68.0"}
	search := newReleaseSearch(t.Context(), x, true)
	cfg := ImporterConfig{Mode: RuntimeXXMI}
	first := gameSelection{
		key: "GIMI",
		cfg: cfg,
		pkg: releaseIdentity{"importer:GIMI", "silentnightsound", "1.0.0"},
		dll: releaseIdentity{compatibility.DLL, compatibility.Fork, "4.3.0"},
	}
	second := gameSelection{
		key: "WWMI",
		cfg: cfg,
		pkg: releaseIdentity{"importer:WWMI", compatibility.Fork, "1.2.2.1"},
		dll: releaseIdentity{compatibility.DLL, compatibility.Fork, "4.4.0"},
	}
	next := x.desktop
	next.Version = "3.69.0"
	plan, err := search.solve([]gameSelection{first, second}, next, CompatibilityChoice{})
	if err != nil || len(plan.Changes) != 1 || !plan.Restart {
		t.Fatalf("desktop update changed compatible local DLLs: %v %v", plan.Changes, err)
	}
}

func TestCompatibilityReplaceCustomWithRequiredPackageUpdate(t *testing.T) {
	x, _, _ := newProviderTestService(t, nil)
	x.desktop = compatibility.Manifest{Component: compatibility.Desktop, Version: "3.68.0"}
	search := newReleaseSearch(t.Context(), x, true)
	g := gameSelection{
		key:    "ZZMI",
		cfg:    ImporterConfig{Mode: RuntimeXXMI},
		pkg:    releaseIdentity{"importer:ZZMI", compatibility.Fork, "1.5.3.1"},
		dll:    releaseIdentity{compatibility.DLL, compatibility.Fork, "4.4.0"},
		custom: "custom",
	}
	next := g.pkg
	next.Version = "1.5.3.2"
	candidate := next.legacy()
	candidate.Requires = []compatibility.Requirement{{Target: compatibility.DLL, MinVersion: "4.4.0"}}
	search.known[next] = candidate
	search.versions[ImporterPackageID(g.key, g.pkg.Source)] = []ReleaseInfo{{Version: next.Version}}
	app := x.desktop
	app.Requires = []compatibility.Requirement{{Target: g.pkg.Component, MinVersion: next.Version}}
	plan, err := search.solve([]gameSelection{g}, app, CompatibilityChoice{ReplaceCustom: true})
	if err != nil || len(plan.games) != 1 || !plan.games[0].SwitchDLL || len(plan.CustomGames) > 0 {
		t.Fatalf("replacement still prompts for the new package: %v %v", plan.CustomGames, err)
	}
}

func TestCompatibilityDLLSourceForOneGame(t *testing.T) {
	x, _, _ := newProviderTestService(t, nil)
	x.desktop = compatibility.Manifest{Component: compatibility.Desktop, Version: "3.68.0"}
	search := newReleaseSearch(t.Context(), x, false)
	spec, _ := lookupLibsProvider(compatibility.Fork)
	search.versions[spec.packageID()] = nil
	search.versions["xxmi-libs"] = []ReleaseInfo{{Version: "1.3.4"}}
	dll := releaseIdentity{compatibility.DLL, compatibility.Fork, "4.4.0"}
	zz := releaseIdentity{"importer:ZZMI", compatibility.Fork, "1.5.3.2"}
	pkg := zz.legacy()
	pkg.Requires = []compatibility.Requirement{{Target: compatibility.DLL, Source: signedLibsProvider}}
	search.known[zz] = pkg
	cfg := ImporterConfig{Mode: RuntimeXXMI}
	games := []gameSelection{
		{key: "ZZMI", cfg: cfg, pkg: zz, dll: dll, requestedPackage: zz.Version},
		{key: "WWMI", cfg: cfg, pkg: releaseIdentity{"importer:WWMI", compatibility.Fork, "1.2.2.1"}, dll: dll},
	}
	plan, err := search.solve(games, x.desktop, CompatibilityChoice{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || plan.Changes[0].Importer != "ZZMI" || plan.Changes[0].Source != signedLibsProvider ||
		plan.Changes[0].Reason != "source" {
		t.Fatalf("unexpected source changes: %+v", plan.Changes)
	}
}
