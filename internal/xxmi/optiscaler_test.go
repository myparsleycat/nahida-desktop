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
		t.Helper()
		releases, err := json.Marshal(
			[]github.Release{
				{
					TagName: "v" + version,
					Assets: []github.Asset{
						{
							Name:   "Optiscaler_" + version + "-final.7z",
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
	active, err := x.optiscaler.Installed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ini := filepath.Join(filepath.Dir(module), optiINI)
	data, err := os.ReadFile(ini)
	if err != nil {
		t.Fatal(err)
	}
	if path, _ := parseINI(data).Option("Libraries", "OptiDllPath"); !platform.SamePathFold(path, active) {
		t.Fatalf("library folder = %s", path)
	}
	nvapi, _ := parseINI(data).Option("Libraries", "NvapiPath")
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
	after := before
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

	connect("0.9.5", strings.Repeat("0", 64))
	if err = x.optiscaler.SetVersion(ctx, "0.9.5"); err == nil {
		t.Fatal("accepted release with incorrect digest")
	}
	if path, err := x.optiscaler.PrepareLaunch(ctx); err != nil || !platform.SamePathFold(active, path) {
		t.Fatalf("fallback after failed update = %s, %v", path, err)
	}
	connect("", "")
	if path, err := x.optiscaler.PrepareLaunch(ctx); err != nil || !platform.SamePathFold(active, path) {
		t.Fatalf("offline fallback = %s, %v", path, err)
	}

	connect("0.9.5", hashBytes(archive))
	if err := x.optiscaler.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := x.prepareOptiScaler(ctx, "APMI", cfg, "", true); err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, nvapiINI, userSettings)

	t.Run("relocated root", func(t *testing.T) {
		moved := filepath.Join(t.TempDir(), "New XXMI")
		folder := filepath.Join(moved, "OptiScaler", "APMI")
		if err := os.CopyFS(folder, os.DirFS(filepath.Dir(module))); err != nil {
			t.Fatal(err)
		}
		if err := x.SetRoot(ctx, moved); err != nil {
			t.Fatal(err)
		}
		prepare := func() *iniDocument {
			t.Helper()
			if _, err := x.prepareOptiScaler(ctx, "APMI", cfg, "", true); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(folder, optiINI))
			if err != nil {
				t.Fatal(err)
			}
			return parseINI(data)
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

	if err := x.optiscaler.SetVersion(ctx, "0.9.4"); err != nil {
		t.Fatal(err)
	}
	if path, err := x.optiscaler.PrepareLaunch(ctx); err != nil || !platform.SamePathFold(active, path) {
		t.Fatalf("pinned launch = %s, %v", path, err)
	}
	writeTestFile(t, filepath.Join(active, "libxess.dll"), testCustomDLLImage("tampered"))
	if _, err := x.optiscaler.PrepareLaunch(ctx); err == nil {
		t.Fatal("accepted modified companion library")
	}

	t.Run("reset during version change", func(t *testing.T) {
		connect("0.9.3", hashBytes(archive))
		var resetErr error
		onDownload = func() { resetErr = x.ResetBuiltinRuntime(ctx) }
		if err := x.optiscaler.SetVersion(ctx, "0.9.3"); err != nil {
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
