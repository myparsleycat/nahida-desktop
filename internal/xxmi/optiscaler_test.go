package xxmi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/optiscaler"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/reshade"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/transfer"
)

type testReShade string

func (r testReShade) PrepareLaunch(context.Context, string) (string, error) { return string(r), nil }

func (testReShade) LaunchPresetEffects(context.Context, string) (reshade.PresetEffects, error) {
	return reshade.PresetEffects{}, nil
}

func TestOptiScalerLaunch(t *testing.T) {
	ctx := t.Context()
	stableSelection := optiscaler.Selection{Channel: optiscaler.Stable}
	dll := testCustomDLLImage("official")
	x, client, helper, cfg := newProviderLaunchTest(t, []providerTestRelease{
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
	files := map[string]string{
		optiINI:         "[Upscalers]\nDx12Upscaler=auto\n[Libraries]\nOptiDllPath=auto\nNvapiPath=auto\n",
		"fakenvapi.ini": "[fakenvapi]\nforce_reflex=0\n",
	}
	for _, name := range []string{
		optiModule, "fakenvapi.dll", "libxess.dll", "libxess_fg.dll", "libxell.dll",
		"amd_fidelityfx_upscaler_dx12.dll", "amd_fidelityfx_framegeneration_dx12.dll",
	} {
		files[name] = string(testCustomDLLImage(name))
	}
	archive := writeXXMITestZip(t, files)
	settings := setting.New(client)
	queue := transfer.New()
	if err := queue.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = queue.ServiceShutdown() })
	var onDownload func()
	connect := func(version, digest string) {
		tag, name := "v"+version, "Optiscaler_"+version+"-final.7z"
		nightly := strings.HasPrefix(version, "nightly-")
		if nightly {
			tag, name = version, "OptiScaler_v10.0.1-pre1_"+strings.TrimPrefix(version, "nightly-")+"_7e008081.7z"
		}
		t.Helper()
		releases, err := json.Marshal(
			[]github.Release{
				{
					TagName: tag, Prerelease: nightly,
					Assets: []github.Asset{
						{
							Name:   name,
							Size:   int64(len(archive)),
							Digest: "sha256:" + digest,
						},
					},
				},
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			body := archive
			if req.URL.Host == "api.github.com" {
				body = releases
				if version == "" {
					body = []byte("[]")
				}
			} else if onDownload != nil {
				onDownload()
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(body)),
				Header:     make(http.Header),
				Request:    req,
			}, nil
		})
		network := infra.NewClientWithOptions(
			infra.ClientOptions{HTTPClient: &http.Client{Transport: transport}, Status: infra.BackendOnline},
		)
		x.optiscaler = optiscaler.New(
			optiscaler.Options{
				GitHub:   github.New(github.Options{HTTP: network}),
				Archive:  infra.NewArchive(),
				Settings: settings,
				Transfer: queue,
			},
		)
		x.optiscaler.UseAppData(x.appData.Load())
	}
	connect("0.9.4", hashBytes(archive))
	root, err := x.GetXXMIPath(ctx)
	if err != nil {
		t.Fatal(err)
	}
	shader := filepath.Join(*root, "ReShade", "APMI", "ReShade64.asi")
	x.reshade = testReShade(shader)
	writeTestFile(t, shader, dll)
	extra := filepath.Join(*root, "extra.dll")
	writeTestFile(t, extra, dll)
	cfg.ReShade.Enabled = true
	cfg.OptiScaler.Enabled = true
	cfg.XXMIDLLInjectMode = "Hook"
	cfg.ExtraLibraries = ExtraLibraries{Enabled: true, Paths: []string{filepath.Join(*root, "OPTISCALER.DLL"), extra}}
	if err := x.SaveImporterConfig(ctx, "APMI", cfg); err != nil {
		t.Fatal(err)
	}
	if err := x.StartGame(ctx, "APMI"); err != nil {
		t.Fatal(err)
	}
	module := filepath.Join(*root, "OptiScaler", "APMI", optiModule)
	if !slices.Equal(helper.spec.PreloadDLLs, []string{module, shader}) ||
		!slices.Equal(helper.spec.ExtraDLLs, []string{extra}) ||
		helper.spec.InjectMode != "Inject" ||
		helper.spec.UseHook {
		t.Fatalf("unexpected launch: %+v", helper.spec)
	}
	assertFileContent(t, module, files[optiModule])
	if entries, err := os.ReadDir(
		cfg.GameFolder,
	); err != nil || len(entries) != 1 ||
		entries[0].Name() != "AzurPromiliaJP.exe" {
		t.Fatalf("game folder = %v, %v", entries, err)
	}
	active, err := x.optiscaler.Installed(ctx, stableSelection)
	if err != nil {
		t.Fatal(err)
	}
	ini := filepath.Join(filepath.Dir(module), optiINI)
	data, err := os.ReadFile(ini)
	if err != nil {
		t.Fatal(err)
	}
	if path, _ := modini.Parse(data).Option("Libraries", "OptiDllPath"); !platform.SamePathFold(path, active) {
		t.Fatalf("library folder = %s", path)
	}
	nvapi, _ := modini.Parse(data).Option("Libraries", "NvapiPath")
	if !platform.SamePathFold(nvapi, filepath.Join(filepath.Dir(module), "fakenvapi.dll")) {
		t.Fatalf("FakeNVAPI path = %s", nvapi)
	}
	assertFileContent(t, nvapi, files["fakenvapi.dll"])
	nvapiINI := filepath.Join(filepath.Dir(nvapi), "fakenvapi.ini")
	const userSettings = "[fakenvapi]\nforce_reflex=2\n"
	writeTestFile(t, nvapiINI, []byte(userSettings))
	connect("", "")
	if _, err := x.prepareOptiScaler(ctx, "APMI", cfg, "", true); err != nil {
		t.Fatalf("offline launch after overlay save: %v", err)
	}
	other, err := x.prepareOptiScaler(ctx, "WWMI", ImporterConfig{}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, filepath.Join(filepath.Dir(other), "fakenvapi.ini"), files["fakenvapi.ini"])
	assertFileContent(t, nvapiINI, userSettings)

	before, err := x.OptiScalerSettings(ctx, "APMI")
	if err != nil {
		t.Fatal(err)
	}
	after := before.Values
	after[OptiDX12] = "dlss"
	writeTestFile(t, ini, append(data, []byte("; keep\n[Other]\nValue=42\n")...))
	if _, err = x.SaveOptiScalerSettings(ctx, "APMI", before, after); err != nil {
		t.Fatal(err)
	}
	updated, err := os.ReadFile(ini)
	if err != nil || !bytes.Contains(updated, []byte("Dx12Upscaler=dlss")) ||
		!bytes.Contains(updated, []byte("; keep\n[Other]\nValue=42")) {
		t.Fatalf("updated settings = %s, %v", updated, err)
	}
	after[OptiDX12] = "fsr31"
	if _, err = x.SaveOptiScalerSettings(ctx, "APMI", before, after); !errors.Is(err, ErrOptiScalerChanged) {
		t.Fatalf("stale save = %v", err)
	}
	x.processSnapshot = func(context.Context) (map[string]bool, error) {
		return map[string]bool{"azurpromiliajp.exe": true}, nil
	}
	if _, err = x.SaveOptiScalerSettings(ctx, "APMI", before, after); err == nil || err.Error() != "XXMI_GAME_RUNNING" {
		t.Fatalf("save while running = %v", err)
	}
	assertFileContent(t, ini, string(updated))

	manual := filepath.Join(t.TempDir(), "Wuthering Waves")
	manualINI := filepath.Join(manual, "Client", "Binaries", "Win64", optiINI)
	writeTestFile(t, manualINI, []byte("user settings"))
	_, err = x.prepareOptiScaler(ctx, "WWMI", ImporterConfig{GameFolder: manual}, "", false)
	if err == nil || !strings.Contains(err.Error(), "OPTISCALER_CONFLICT") {
		t.Fatalf("manual install = %v", err)
	}
	assertFileContent(t, manualINI, "user settings")

	pinned := stableSelection
	connect("0.9.5", strings.Repeat("0", 64))
	if err = x.optiscaler.SetVersion(
		ctx,
		optiscaler.Selection{Channel: optiscaler.Stable, Pinned: "0.9.5"},
	); err == nil {
		t.Fatal("accepted release with incorrect digest")
	}
	if path, err := x.optiscaler.PrepareLaunch(ctx, pinned); err != nil || !platform.SamePathFold(active, path) {
		t.Fatalf("fallback after failed update = %s, %v", path, err)
	}
	connect("", "")
	if path, err := x.optiscaler.PrepareLaunch(ctx, pinned); err != nil || !platform.SamePathFold(active, path) {
		t.Fatalf("offline fallback = %s, %v", path, err)
	}

	connect("0.9.5", hashBytes(archive))
	if err := x.optiscaler.Install(ctx, stableSelection); err != nil {
		t.Fatal(err)
	}
	if _, err := x.prepareOptiScaler(ctx, "APMI", cfg, "", true); err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, nvapiINI, userSettings)

	x.processSnapshot = func(context.Context) (map[string]bool, error) { return map[string]bool{}, nil }
	t.Run("relocated root", func(t *testing.T) {
		t.Cleanup(func() {
			if err := x.SetRoot(ctx, *root); err != nil {
				t.Fatal(err)
			}
		})
		moved := filepath.Join(t.TempDir(), "New XXMI")
		folder := filepath.Join(moved, "OptiScaler", "APMI")
		preview, err := x.OptiScalerSettings(ctx, "APMI")
		if err != nil {
			t.Fatal(err)
		}
		if err := x.SetRoot(ctx, moved); err != nil {
			t.Fatal(err)
		}
		if _, err := x.OptiScalerSettings(ctx, "APMI"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(moved); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("settings read created root: %v", err)
		}
		if err := os.CopyFS(folder, os.DirFS(filepath.Dir(module))); err != nil {
			t.Fatal(err)
		}
		edited := preview.Values
		edited[OptiDX12] = "xess"
		if _, err := x.SaveOptiScalerSettings(ctx, "APMI", preview, edited); !errors.Is(err, ErrOptiScalerChanged) {
			t.Errorf("saved draft to a different XXMI root: %v", err)
		}
		prepare := func() *modini.Document {
			t.Helper()
			if _, err := x.prepareOptiScaler(ctx, "APMI", cfg, "", true); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(folder, optiINI))
			if err != nil {
				t.Fatal(err)
			}
			return modini.Parse(data)
		}
		doc := prepare()
		path, _ := doc.Option("Libraries", "NvapiPath")
		if !platform.SamePathFold(path, filepath.Join(folder, fakeNVAPIModule)) {
			t.Errorf("FakeNVAPI path after move = %q", path)
		}
		assertFileContent(t, filepath.Join(folder, fakeNVAPIINI), userSettings)

		custom := filepath.Join(t.TempDir(), "OptiScaler", "APMI", fakeNVAPIModule)
		doc.SetOption("Libraries", "NvapiPath", custom, false)
		writeTestFile(t, filepath.Join(folder, optiINI), doc.Bytes())
		if path, _ := prepare().Option("Libraries", "NvapiPath"); !platform.SamePathFold(path, custom) {
			t.Errorf("custom FakeNVAPI path changed to %q", path)
		}
	})

	pinned.Pinned = "0.9.4"
	if err := x.optiscaler.SetVersion(ctx, pinned); err != nil {
		t.Fatal(err)
	}
	if path, err := x.optiscaler.PrepareLaunch(ctx, pinned); err != nil || !platform.SamePathFold(active, path) {
		t.Fatalf("pinned launch = %s, %v", path, err)
	}
	writeTestFile(t, filepath.Join(active, "libxess.dll"), testCustomDLLImage("tampered"))
	if _, err := x.optiscaler.PrepareLaunch(ctx, pinned); err == nil {
		t.Fatal("accepted modified companion library")
	}

	t.Run("nightly selection", func(t *testing.T) {
		stable := archive
		defer func() { archive = stable }()
		nightly := map[string]string{
			optiModule: string(testCustomDLLImage("nightly")),
			optiINI:    "[FrameGen]\nFGOutput=auto\n",
		}
		for _, name := range []string{"libxess.dll", "libxess_fg.dll", "libxell.dll", "amd_fidelityfx_upscaler_dx12.dll", "amd_fidelityfx_framegeneration_dx12.dll"} {
			nightly["OptiScaler/"+name] = files[name]
		}
		nightly["OptiScaler/optional.dll"] = string(testCustomDLLImage("optional"))
		archive = writeXXMITestZip(t, nightly)
		connect("nightly-20261227", hashBytes(archive))
		selection := optiscaler.Selection{Channel: optiscaler.Nightly, Pinned: "nightly-20261227"}
		if err := x.SetOptiScalerVersion(ctx, "APMI", selection); err != nil {
			t.Fatal(err)
		}
		common, err := x.optiscaler.Selection(ctx, optiscaler.Selection{})
		if err != nil || common != pinned {
			t.Fatalf("common selection changed: %+v %v", common, err)
		}
		cfg, err := x.GetImporterConfig(ctx, "APMI")
		if err != nil || cfg.OptiScaler.Version != selection {
			t.Fatalf("game selection: %+v %v", cfg.OptiScaler, err)
		}
		if err := client.XXMIImporters.RemoveConfigValue(ctx, "APMI", "$.optiscaler.version"); err != nil {
			t.Fatal(err)
		}
		if edited, err := x.GetImporterConfig(ctx, "APMI"); err != nil || edited.OptiScaler.Version != selection {
			t.Errorf("override after legacy config rewrite = %v, %v", edited.OptiScaler.Version, err)
		}
		profile, err := x.OptiScalerSettings(ctx, "APMI")
		if err != nil {
			t.Fatal(err)
		}
		if profile.Values[OptiDX12] != "dlss" || profile.Values[OptiLoadASI] != "false" {
			t.Fatalf("nightly defaults: %v", profile.Values)
		}
		values := profile.Values
		values[OptiFGOutput], values[OptiDLSSCount], values[OptiProvider] = "dlssg", "2", "mfgunlocker"
		saved, err := x.SaveOptiScalerSettings(ctx, "APMI", profile, values)
		if err != nil {
			t.Fatal(err)
		}
		config, err := os.ReadFile(saved)
		if err != nil {
			t.Fatal(err)
		}
		if count, _ := modini.Parse(config).Option("DLSSG", "InterpolationCount"); count != "2" {
			t.Fatalf("3x DLSSG override: %s", config)
		}
		plugin := filepath.Join(profile.Plugins.Path, "custom.asi")
		stream := filepath.Join(filepath.Dir(profile.Plugins.Path), "streamline", "sl.interposer.dll")
		existing := filepath.Join(filepath.Dir(profile.Plugins.Path), "optional.dll")
		optional := nightly["OptiScaler/optional.dll"]
		writeTestFile(t, existing, []byte(optional))
		writeTestFile(t, plugin, []byte("user"))
		writeTestFile(t, stream, []byte("manual"))

		// The installer stopped after the first copy, before finalizing ownership.
		pending, err := json.Marshal(libraryManifest{Owned: map[string]string{}, Pending: map[string]string{
			optiModule: hashBytes([]byte(nightly[optiModule])),
		}})
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(filepath.Dir(saved), ".nahida-libraries.json"), pending)
		writeTestFile(t, filepath.Join(filepath.Dir(saved), optiModule), []byte(nightly[optiModule]))
		connect("", "")
		path, err := x.prepareOptiScaler(ctx, "APMI", cfg, "", false)
		if err != nil {
			t.Fatal(err)
		}
		assertFileContent(t, path, nightly[optiModule])
		delete(nightly, "OptiScaler/optional.dll")
		nightly[optiModule] = string(testCustomDLLImage("other build"))
		// An interrupted update copied the new module before committing the manifest.
		writeTestFile(t, path, []byte(nightly[optiModule]))
		archive = writeXXMITestZip(t, nightly)
		cfg.OptiScaler.Version.Pinned = "nightly-20261226"
		connect(cfg.OptiScaler.Version.Pinned, hashBytes(archive))
		if _, err := x.prepareOptiScaler(ctx, "APMI", cfg, "", false); err != nil {
			t.Fatal(err)
		}
		assertFileContent(t, path, nightly[optiModule])
		assertFileContent(t, existing, optional)
		if _, err := x.prepareOptiScaler(
			ctx,
			"APMI",
			ImporterConfig{OptiScaler: OptiScalerOptions{Version: selection}},
			"",
			false,
		); err != nil {
			t.Errorf("switch after interrupted deployment: %v", err)
		}
		lib := filepath.Join(filepath.Dir(path), "OptiScaler", "libxess.dll")
		assertFileContent(t, lib, files["libxess.dll"])
		profile, err = x.OptiScalerSettings(ctx, "APMI")
		if err != nil || !slices.Equal(profile.Plugins.Files, []string{"custom.asi"}) ||
			slices.Contains(profile.Plugins.MissingStreamline, "sl.interposer.dll") {
			t.Fatalf("plugin inventory: %+v %v", profile, err)
		}
		writeTestFile(t, lib, []byte("user-edited"))
		if _, err := x.prepareOptiScaler(
			ctx,
			"APMI",
			cfg,
			"",
			false,
		); err == nil ||
			!strings.Contains(err.Error(), "OPTISCALER_CONFLICT") {
			t.Fatalf("edited library conflict: %v", err)
		}
		assertFileContent(t, lib, "user-edited")
		assertFileContent(t, plugin, "user")
		assertFileContent(t, stream, "manual")
		if err := x.SetOptiScalerVersion(ctx, "APMI", optiscaler.Selection{}); err != nil {
			t.Fatal(err)
		}
		restored, err := x.OptiScalerSettings(ctx, "APMI")
		if err != nil || restored.Selection != pinned || restored.Values[OptiDX12] != "dlss" {
			t.Fatalf("stable profile: %+v %v", restored, err)
		}
		if _, err := x.SaveOptiScalerSettings(ctx, "APMI", profile, values); !errors.Is(err, ErrOptiScalerChanged) {
			t.Fatalf("stale channel save: %v", err)
		}

		if err := x.optiscaler.SetVersion(ctx, selection); err != nil {
			t.Fatal(err)
		}
		if legacy, err := settings.Get(ctx, setting.KeyXXMIOptiScalerVersion); err != nil || legacy != pinned.Pinned {
			t.Errorf("stable pin read by older launcher = %v, %v", legacy, err)
		}
		if active, err := x.optiscaler.Selection(ctx, optiscaler.Selection{}); err != nil || active != selection {
			t.Fatalf("nightly default = %v, %v", active, err)
		}
		if err := x.optiscaler.SetVersion(ctx, stableSelection); err != nil {
			t.Fatal(err)
		}
		if active, err := x.optiscaler.Selection(ctx, optiscaler.Selection{}); err != nil || active != stableSelection {
			t.Fatalf("stable default = %v, %v", active, err)
		}
	})

	t.Run("reset during version change", func(t *testing.T) {
		connect("0.9.3", hashBytes(archive))
		var resetErr error
		onDownload = func() { resetErr = x.ResetBuiltinRuntime(ctx) }
		if err := x.optiscaler.SetVersion(
			ctx,
			optiscaler.Selection{Channel: optiscaler.Stable, Pinned: "0.9.3"},
		); err != nil {
			t.Fatal(err)
		}
		if resetErr == nil || resetErr.Error() != "XXMI_BUSY" {
			t.Fatalf("reset during download = %v", resetErr)
		}
		if err := x.ResetBuiltinRuntime(ctx); err != nil {
			t.Fatal(err)
		}
		if pin, err := settings.Get(ctx, setting.KeyXXMIOptiScalerVersion); err != nil || pin != "" {
			t.Fatalf("version after reset = %v, err = %v", pin, err)
		}
	})
}

func TestMFGPluginOwnership(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := t.TempDir()
	root, err := openInstallRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	const folder = "OptiScaler"
	plugin := filepath.Join(base, folder, "nightly", "OptiScaler", "plugins", mfgPlugin)
	ini := filepath.Join(base, folder, "nightly", optiINI)
	writeTestFile(t, ini, []byte("[Plugins]\nLoadAsiPlugins=false\n"))
	load := func() *optiProfile {
		t.Helper()
		p, err := root.readOptiProfile(folder, optiscaler.Nightly, "")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	change := func(data []byte, version string) (err error) {
		t.Helper()
		changes := optiChanges{root: root}
		defer changes.rollback(ctx, &err)
		return load().changeMFG(ctx, &changes, data, version)
	}
	v1 := testCustomDLLImage("v1")
	v2 := testCustomDLLImage("v2")
	if err := change(v1, "1.8.1"); err != nil {
		t.Fatal(err)
	}
	if enabled, _ := load().doc.Option("Plugins", "LoadAsiPlugins"); enabled != "true" {
		t.Fatalf("load after install: %s", enabled)
	}
	writeTestFile(t, ini, []byte("[Plugins]\nLoadAsiPlugins=false\n"))
	stale := load()
	writeTestFile(t, ini, append(stale.original, []byte("; external edit\n")...))
	changes := optiChanges{root: root}
	err = stale.changeMFG(ctx, &changes, v2, "1.8.2")
	if err == nil {
		t.Fatal("expected concurrent INI edit to abort upgrade")
	}
	changes.rollback(ctx, &err)
	assertFileContent(t, plugin, string(v1))
	state, err := load().plugins(ctx)
	if err != nil || state.MFGVersion != "1.8.1" {
		t.Fatalf("rollback state = %+v %v", state, err)
	}
	// Resume an upgrade with the new marker on disk and the original plugin still in place.
	staged, err := json.Marshal(
		mfgInstall{
			Version:          "1.8.2",
			Digest:           hashBytes(v2),
			ReplacingVersion: "1.8.1",
			ReplacingDigest:  hashBytes(v1),
			PreviousLoad:     "false",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(filepath.Dir(ini), mfgRecord), staged)
	if err := change(v2, "1.8.2"); err != nil {
		t.Fatal(err)
	}
	profile := load()
	profile.doc.SetOption("FrameGen", "FGNvngxReplacement", "MFGUnlocker", false)
	if err := profile.save(ctx); err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, plugin, string(v2))
	writeTestFile(t, plugin, []byte("user replacement"))
	if err := change(nil, ""); !errors.Is(err, ErrPluginConflict) {
		t.Fatalf("replaced plugin removal = %v", err)
	}
	assertFileContent(t, plugin, "user replacement")
	writeTestFile(t, plugin, v2)
	if err := change(nil, ""); err != nil {
		t.Fatal(err)
	}
	if enabled, _ := load().doc.Option("Plugins", "LoadAsiPlugins"); enabled != "false" || fileExists(plugin) {
		t.Fatalf("removal did not restore original settings: %s", enabled)
	}
	if provider, _ := load().doc.Option("FrameGen", "FGNvngxReplacement"); provider != "auto" {
		t.Errorf("provider after plugin removal = %s", provider)
	}
	if err := change(v1, "1.8.1"); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(plugin), "another.asi")
	writeTestFile(t, other, []byte("manual"))
	if err := change(nil, ""); err != nil {
		t.Fatal(err)
	}
	if enabled, _ := load().doc.Option("Plugins", "LoadAsiPlugins"); enabled != "true" {
		t.Fatal("disabled another plugin")
	}
	assertFileContent(t, other, "manual")
	writeTestFile(t, plugin, []byte("user file"))
	if err := change(v2, "1.8.2"); !errors.Is(err, ErrPluginConflict) {
		t.Fatalf("manual install = %v", err)
	}
	if err := change(nil, ""); !errors.Is(err, ErrPluginConflict) {
		t.Fatalf("manual removal = %v", err)
	}
	assertFileContent(t, plugin, "user file")
	if err := os.Remove(plugin); err != nil {
		t.Fatal(err)
	}
	if err := change(v2, "1.8.2"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(plugin); err != nil {
		t.Fatal(err)
	}
	state, err = load().plugins(ctx)
	if err != nil || !state.MFGIncomplete {
		t.Fatalf("missing managed plugin = %+v, %v", state, err)
	}
	if err := change(nil, ""); err != nil {
		t.Errorf("resume removal after interrupted deletion: %v", err)
	}
	if fileExists(filepath.Join(filepath.Dir(ini), mfgRecord)) {
		t.Error("left a stale plugin record")
	}
	assertFileContent(t, other, "manual")
}

func TestOptiScalerConcurrentFirstSave(t *testing.T) {
	t.Parallel()
	root, err := openInstallRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	profile, err := root.readOptiProfile("game", optiscaler.Nightly, "")
	if err != nil {
		t.Fatal(err)
	}
	ini := filepath.Join(root.path, profile.folder, optiINI)
	writeTestFile(t, ini, []byte("[Plugins]\nPath=custom\n"))
	if err := profile.save(t.Context()); !errors.Is(err, ErrOptiScalerChanged) {
		t.Errorf("save after external INI creation = %v", err)
	}
	assertFileContent(t, ini, "[Plugins]\nPath=custom\n")
}

func TestOptiScalerGameMultiplier(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ input, output, section string }{
		{"xefg", "xefg", "XeFG"},
		{"nvngxfg", "dlssg", "DLSSG"},
	} {
		t.Run(tt.input, func(t *testing.T) {
			t.Parallel()
			ini := "[FrameGen]\nFGInput=" + tt.input + "\nFGOutput=" + tt.output +
				"\n[" + tt.section + "]\nInterpolationCount=1\nOverrideInterpolationCount=auto\n"
			doc := modini.Parse([]byte(ini))
			before := readOptiSettings(doc)
			after := before
			field, ok := before.Multiplier(optiscaler.Nightly)
			if !ok {
				t.Fatal("missing multiplier")
			}
			after[field] = "2"
			if err := mergeOptiSettings(doc, before, after, optiscaler.Nightly); err != nil {
				t.Fatal(err)
			}
			override, _ := doc.Option(tt.section, "OverrideInterpolationCount")
			output, _ := doc.Option(tt.section, "InterpolationCount")
			if override != "2" || output != "1" {
				t.Fatalf("game 3x override = %q, output = %q", override, output)
			}
		})
	}
}
