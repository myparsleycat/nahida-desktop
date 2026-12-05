package xxmi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/xxmi/inject"
)

func TestFilterImporterAccessPaths(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	importer := filepath.Join(root, "Importer")
	mods := filepath.Join(root, "Configured Mods")
	outside := filepath.Join(root, "Importer sibling")
	for _, folder := range []string{filepath.Join(importer, "Core"), mods, outside} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(root, "Importer alias")
	createXXMIJunction(t, importer, alias)
	createXXMIJunction(t, mods, filepath.Join(importer, "Mods"))
	createXXMIJunction(t, outside, filepath.Join(importer, "Core", "Escape"))
	createXXMIJunction(t, outside, filepath.Join(mods, "Escape"))

	paths := []string{
		filepath.Join(alias, "Core", "library.ini"),
		filepath.Join(alias, "Mods", "mod.ini"),
		filepath.Join(alias, "Core", "Escape", "external.ini"),
		filepath.Join(alias, "Mods", "Escape", "external.ini"),
		filepath.Join(outside, "external.ini"),
		filepath.Join(alias, "missing", "unresolved.ini"),
	}
	allowed, excluded := filterImporterAccessPaths(alias, paths)
	physicalImporter, err := platform.FinalPath(importer)
	if err != nil {
		t.Fatal(err)
	}
	physicalMods, err := platform.FinalPath(mods)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(physicalImporter, "Core", "library.ini"),
		filepath.Join(physicalMods, "mod.ini"),
	}
	if !slices.Equal(allowed, want) || !slices.Equal(excluded, paths[2:]) {
		t.Fatalf("allowed = %v, excluded = %v; want %v, %v", allowed, excluded, want, paths[2:])
	}

	allowed, excluded = filterImporterAccessPaths(filepath.Join(root, "missing"), paths)
	if len(allowed) != 0 || !slices.Equal(excluded, paths) {
		t.Fatalf("unresolved roots: allowed = %v, excluded = %v; want all paths excluded", allowed, excluded)
	}
}

type stubLaunchHelper struct{}

func (stubLaunchHelper) Acquire(context.Context) (func(), error) { return func() {}, nil }

func (stubLaunchHelper) LaunchXXMI(context.Context, inject.LaunchSpec) (inject.LaunchResult, error) {
	return inject.LaunchResult{}, nil
}

func (stubLaunchHelper) ApplyFiles(context.Context, []elevated.FileOp) error { return nil }

func (stubLaunchHelper) HelperImageName() string { return "nahida-elevated-helper-test.exe" }

func TestElevationDeniedCodesOnlyAnUnavailableHelper(t *testing.T) {
	t.Parallel()

	declined := errors.New("the operation was canceled by the user")
	err := elevationDenied(&elevated.AcquireError{Err: declined})
	if !errors.Is(err, declined) || !strings.HasPrefix(err.Error(), "XXMI_ELEVATION_DENIED: ") {
		t.Fatalf("declined consent = %v, want the elevation code", err)
	}

	refused := errors.New("elevated helper: target is not a regular file")
	err = elevationDenied(refused)
	if !errors.Is(err, refused) || strings.Contains(err.Error(), "XXMI_ELEVATION_DENIED") {
		t.Fatalf("refused request = %v, want it left as it is", err)
	}
	if err := elevationDenied(nil); err != nil {
		t.Fatalf("no failure = %v", err)
	}
}

func TestImporterLaunchLockAllowsOtherImporters(t *testing.T) {
	t.Parallel()
	service := New()
	if !service.acquireImporter("GIMI") {
		t.Fatal("first GIMI launch was rejected")
	}
	if service.acquireImporter("GIMI") {
		t.Fatal("second GIMI launch was accepted")
	}
	if err := service.StartGame(
		context.Background(),
		"GIMI",
	); err == nil ||
		!strings.Contains(err.Error(), "XXMI_BUSY") {
		t.Fatalf("public GIMI launch did not respect the importer lock: %v", err)
	}
	if !service.acquireImporter("SRMI") {
		t.Fatal("SRMI launch was blocked by GIMI")
	}
	service.releaseImporter("GIMI")
	if !service.acquireImporter("GIMI") {
		t.Fatal("GIMI remained locked after release")
	}
	service.releaseImporter("GIMI")
	service.releaseImporter("SRMI")
}

func TestImporterInjectionDefaults(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		key  string
		mode string
	}{
		{"GIMI", "Hook"}, {"SRMI", "Hook"}, {"HIMI", "Hook"}, {"ZZMI", "Hook"},
		{"WWMI", "Inject"}, {"EFMI", "Inject"},
	} {
		cfg, err := DefaultImporterConfig(tc.key, t.TempDir())
		if err != nil || cfg.XXMIDLLInjectMode != tc.mode {
			t.Errorf("%s: inject mode = %q, %v", tc.key, cfg.XXMIDLLInjectMode, err)
		}
	}
}

func TestLaunchReportsGameResolutionFailure(t *testing.T) {
	root := t.TempDir()
	cfg, err := DefaultImporterConfig("GIMI", root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = true
	if err := os.MkdirAll(cfg.ImporterFolder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.ImporterFolder, "d3dx.ini"), []byte("[Loader]"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stages []string
	var output bytes.Buffer
	log := infra.NewLogWithOptions(infra.LogOptions{Writer: &output, DisableFile: true})
	service := NewWithOptions(Options{Log: log, EventEmit: func(name string, data ...any) {
		if name == "xxmi:launch-progress" {
			stages = append(stages, data[0].(LaunchProgress).Stage)
		}
	}})
	err = service.launchBuiltinGameLocked(context.Background(), "GIMI", cfg, LaunchOptions{}, nil)
	if err == nil || !strings.Contains(err.Error(), "XXMI_GAME_FOLDER_NOT_CONFIGURED") {
		t.Fatalf("launch error = %v", err)
	}
	if !slices.Equal(stages, []string{"pre-launch", "resolve-game", "failed"}) {
		t.Fatalf("launch stages = %v", stages)
	}
	for _, expected := range []string{
		`"stage":"resolve-game"`, `"source":"xxmi-libs@latest"`, `"rollback":"not-started"`,
		`"gameFolder":""`,
	} {
		if !strings.Contains(output.String(), expected) {
			t.Fatalf("launch diagnostic is missing %s: %s", expected, output.String())
		}
	}
}

func TestUpdateLaunchINIPreservesUserContentAndSetsHelper(t *testing.T) {
	folder := t.TempDir()
	path := filepath.Join(folder, "d3dx.ini")
	original := []byte("\xef\xbb\xbf; user comment\r\n[Loader]\r\ntarget = old.exe\r\nlaunch = \r\ncustom = keep\r\n")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	service := NewWithOptions(Options{Elevated: stubLaunchHelper{}})
	cfg := ImporterConfig{ImporterFolder: folder, Mode: RuntimeXXMI,
		Migoto: MigotoOptions{LogLevel: "Info", EnforceRendering: true, EnableHunting: true, MuteWarnings: true}}
	if err := service.updateLaunchINI(context.Background(), "GIMI", cfg, "Game.exe", nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"; user comment\r\n", "target = Game.exe\r\n", "custom = keep\r\n",
		"loader = nahida-elevated-helper-test.exe\r\n",
		"texture_hash = 0\r\n", "hunting = 2\r\n", "show_warnings = 0\r\n",
		"calls = 1\r\n", "debug = 0\r\n"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("updated INI is missing %q: %q", want, data)
		}
	}
	if strings.Contains(string(data), "launch =") {
		t.Errorf("updated INI keeps an empty launch option: %q", data)
	}

	// Without a deployed XXMI libraries manifest the runtime is treated as one that predates log_level.
	if strings.Contains(string(data), "log_level") || strings.Contains(string(data), "[Input]") {
		t.Errorf("updated INI gained options the runtime does not read: %q", data)
	}
}

func TestUpdateLaunchINIFollowsDeployedLibsVersion(t *testing.T) {
	t.Parallel()
	// A DLL holds the names of the options it reads as UTF-16.
	wide := func(options ...string) string {
		var image []byte
		for _, option := range options {
			for _, char := range []byte(option) {
				image = append(image, char, 0)
			}
			image = append(image, 0, 0)
		}
		return string(image)
	}
	for name, tc := range map[string]struct {
		mode   RuntimeMode
		source string
		// userDLL is the image of a d3d11.dll the manifest lists as user-managed; "" deploys the signed one.
		userDLL        string
		system, modern bool
	}{
		"libs 1.1.6":  {RuntimeXXMI, "xxmi-libs@1.1.6", "", true, false},
		"libs 1.1.7":  {RuntimeXXMI, "xxmi-libs@1.1.7", "", true, true},
		"libs 1.2.0":  {RuntimeXXMI, "xxmi-libs@1.2.0", "", true, true},
		"libs 1.10.0": {RuntimeXXMI, "xxmi-libs@1.10.0", "", true, true},
		"libs custom": {RuntimeXXMI, "xxmi-libs@custom", "", true, false},
		"user DLL reading log_level": {
			RuntimeXXMI, "xxmi-libs@1.1.6", wide("dll_initialization_delay", "log_level"), true, true,
		},
		"user DLL of an old XXMI build": {
			RuntimeXXMI, "xxmi-libs@1.2.0", wide("dll_initialization_delay"), true, false,
		},
		"user DLL of stock 3DMigoto": {RuntimeXXMI, "xxmi-libs@1.2.0", wide("calls"), false, false},
		"legacy runtime":             {RuntimeLegacy, "legacy@0123456789ab", wide("calls"), false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			folder := filepath.Join(t.TempDir(), "Importer with spaces")
			if err := os.MkdirAll(folder, 0o700); err != nil {
				t.Fatal(err)
			}
			manifest := fmt.Sprintf(`{"mode":%q,"source":%q}`, tc.mode, tc.source)
			if tc.userDLL != "" {
				if tc.mode == RuntimeXXMI {
					manifest = fmt.Sprintf(
						`{"mode":%q,"source":%q,"userManaged":{"d3d11.dll":"hash"}}`, tc.mode, tc.source,
					)
				}
				if err := os.WriteFile(filepath.Join(folder, "d3d11.dll"), []byte(tc.userDLL), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for name, content := range map[string]string{
				"d3dx.ini": "[Logging]\ncalls = 0\n[Input]\ntoggle_input = VK_F9\n", runtimeManifestName: manifest,
			} {
				if err := os.WriteFile(filepath.Join(folder, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			cfg.ImporterFolder, cfg.Migoto.LogLevel, cfg.Migoto.Input = folder, "Debug", false
			cfg.Migoto.InputDisableMode, cfg.Mode = "All", tc.mode
			service := NewWithOptions(Options{Elevated: stubLaunchHelper{}})
			if err := service.updateLaunchINI(context.Background(), "GIMI", cfg, "Game.exe", nil); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(folder, "d3dx.ini"))
			if err != nil {
				t.Fatal(err)
			}
			modern := []string{
				"log_level = debug", "clear_unknown_settings = 1", "input = 0", "input_disable_mode = all",
				"toggle_input = VK_F9", "calls = 0",
			}
			legacy := []string{"calls = 1", "debug = 1", "toggle_input = VK_F9"}
			want, unwanted := legacy, []string{"log_level", "clear_unknown_settings", "input_disable_mode"}
			if tc.modern {
				want, unwanted = modern, []string{"debug = 1", "ctrl alt shift VK_END"}
			}
			system := []string{"dll_initialization_delay = ", "screen_width = ", "screen_height = "}
			if tc.system {
				want = append(want, system...)
			} else {
				unwanted = append(unwanted, system...)
			}
			for _, option := range want {
				if !strings.Contains(string(data), option) {
					t.Errorf("INI is missing %q: %s", option, data)
				}
			}
			for _, option := range unwanted {
				if strings.Contains(string(data), option) {
					t.Errorf("INI unexpectedly contains %q: %s", option, data)
				}
			}
		})
	}
}

func TestApplyMigotoINIUsesImporterRenderingProfile(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		want    []string
		missing []string
	}{
		{
			name: "GIMI",
			want: []string{
				"texture_hash = 0",
				"track_texture_updates = 0",
				"track_region_hashes = 0",
				"allow_buffer_resize = 1",
			},
			missing: []string{"track_implicit_index_buffers"},
		},
		{
			name: "SRMI",
			want: []string{
				"texture_hash = 0",
				"track_texture_updates = 0",
				"track_region_hashes = 0",
				"track_implicit_index_buffers = 1",
				"allow_buffer_resize = 1",
			},
		},
		{
			name: "ZZMI",
			want: []string{
				"texture_hash = 0",
				"track_texture_updates = 0",
				"track_region_hashes = 0",
				"allow_buffer_resize = 1",
			},
			missing: []string{"track_implicit_index_buffers"},
		},
		{
			name: "HIMI",
			want: []string{
				"texture_hash = 0",
				"track_texture_updates = 0",
				"track_region_hashes = 0",
				"allow_buffer_resize = 1",
			},
			missing: []string{"track_implicit_index_buffers"},
		},
		{
			name: "WWMI",
			want: []string{
				"texture_hash = 1",
				"track_texture_updates = 1",
				"track_region_hashes = 0",
				"allow_buffer_resize = 1",
			},
			missing: []string{"track_implicit_index_buffers"},
		},
		{
			name: "EFMI",
			want: []string{
				"texture_hash = 0",
				"track_texture_updates = 0",
				"track_region_hashes = 1",
				"track_implicit_index_buffers = 1",
				"allow_buffer_resize = 0",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc, _ := importerINIInput{
				key: tc.name,
				cfg: ImporterConfig{Migoto: MigotoOptions{EnforceRendering: true}},
			}.
				render(
					nil,
				)
			data := string(doc.Bytes())
			for _, option := range tc.want {
				if !strings.Contains(data, option) {
					t.Errorf("%s INI is missing %q: %q", tc.name, option, data)
				}
			}
			for _, option := range tc.missing {
				if strings.Contains(data, option) {
					t.Errorf("%s INI unexpectedly contains %q: %q", tc.name, option, data)
				}
			}
		})
	}
}

func TestSplitLaunchOptionsKeepsQuotedArgument(t *testing.T) {
	t.Parallel()
	args, err := splitLaunchOptions(`-screen-width 1920 -data "folder with spaces"`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-screen-width", "1920", "-data", "folder with spaces"}
	if len(args) != len(want) {
		t.Fatalf("args = %#v", args)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Fatalf("args = %#v", args)
		}
	}
}

func TestWWMILaunchTargetFollowsLaunchOptions(t *testing.T) {
	folder := t.TempDir()
	game := filepath.Join(folder, "Wuthering Waves")
	wrapper := filepath.Join(game, "Wuthering Waves.exe")
	client := filepath.Join(game, "Client", "Binaries", "Win64", "Client-Win64-Shipping.exe")
	if err := os.MkdirAll(filepath.Dir(client), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{wrapper, client, filepath.Join(folder, "3DMigoto Loader.exe")} {
		if err := os.WriteFile(path, []byte("test"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(folder, runtimeManifestName), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		direct  bool
		options string
		launch  string
		want    []string
	}{
		{"wrapper adds the resource tier", false, "-SkipSplash", "Direct", []string{"-dx11", "-krqlv=uhd"}},
		{"launch options keep their order", true, "-SkipSplash", "Direct", []string{"-dx11", "-SkipSplash", "-krqlv=uhd"}},
		{"launch options naming a tier win", true, "-krqlv=sd", "Direct", []string{"-dx11", "-krqlv=sd"}},
		{"ignored launch options do not suppress the tier", false, "-krqlv=sd", "Direct", []string{"-dx11", "-krqlv=uhd"}},
		{"manual launch passes no tier", false, "", "Manual", []string{"-dx11"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ImporterConfig{
				ImporterFolder: folder, Mode: RuntimeLegacy, UseLaunchOptions: tc.direct, LaunchOptions: tc.options,
				GameLaunch: tc.launch, ProcessStartMethod: "Native", XXMIDLLInjectMode: "Inject",
				WWMI: &WWMIOptions{ResourceTier: "UHD"},
			}
			spec, err := New().builtinLaunchSpec(context.Background(), "WWMI", cfg, wrapper, "Client-Win64-Shipping.exe", "", "", true, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := wrapper
			if tc.direct {
				want = client
			}
			if spec.StartExe != want || spec.WorkDir != filepath.Dir(want) || !slices.Equal(spec.StartArgs, tc.want) ||
				spec.UseHook || spec.InjectMode != "Inject" {
				t.Fatalf("spec = %+v", spec)
			}
		})
	}
}

func TestLaunchProcessNameResolution(t *testing.T) {
	t.Parallel()
	wwmi, _ := lookupImporterPackage("WWMI")
	gimi, _ := lookupImporterPackage("GIMI")
	for _, tc := range []struct {
		name    string
		cfg     ImporterConfig
		spec    importerPackageSpec
		gameExe string
		want    string
	}{
		{"override without a located game", ImporterConfig{GameProcessExe: "Custom.exe"}, wwmi, "", "Custom.exe"},
		{
			"located game ignores the override", ImporterConfig{GameProcessExe: "Custom.exe"}, wwmi,
			`C:\Game\Wuthering Waves.exe`, "Client-Win64-Shipping.exe",
		},
		{"importer process executable", ImporterConfig{}, wwmi, `C:\Game\Wuthering Waves.exe`, "Client-Win64-Shipping.exe"},
		{"executable found in the game folder", ImporterConfig{}, gimi, `C:\Game\YuanShen.exe`, "YuanShen.exe"},
		{"first game executable without a game folder", ImporterConfig{}, gimi, "", "GenshinImpact.exe"},
	} {
		if got := launchProcessName(tc.cfg, tc.spec, tc.gameExe); got != tc.want {
			t.Errorf("%s: process name = %q; want %q", tc.name, got, tc.want)
		}
	}
}

// writeLegacyLaunchFixture writes the files a legacy unsafe-mode GIMI launch reads from the importer folder, with or
// without the importer package.
func writeLegacyLaunchFixture(t *testing.T, folder string, withPackage bool) {
	t.Helper()
	files := map[string]string{
		"d3dx.ini": "[Loader]\n", "d3d11.dll": "dll", "3DMigoto Loader.exe": "loader",
		runtimeManifestName: fmt.Sprintf(`{"mode":%q,"source":"legacy@abcdef123456"}`, RuntimeLegacy),
	}
	if withPackage {
		files[filepath.Join("Core", "GIMI", "main.ini")] = "global $version = 1.23\n"
	}
	for name, content := range files {
		path := filepath.Join(folder, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLaunchRequiresImporterPackageWhenFollowingLatest(t *testing.T) {
	t.Parallel()
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.Mode, cfg.GameLaunch = true, RuntimeLegacy, "Manual"
	cfg.Migoto.UnsafeMode = true
	if cfg.PackageVersion.Pinned != "" {
		t.Fatalf("default package pin = %q; want the latest followed", cfg.PackageVersion.Pinned)
	}
	writeLegacyLaunchFixture(t, cfg.ImporterFolder, false)

	service := New()
	useTestAppData(t, service)
	service.UseClient(newXXMITestClient(t))
	service.findProcess = func(context.Context, string) (int, error) { return 0, nil }
	settings := fakeLaunch{dcr: true}
	service.launchSettings = &settings
	err = service.launchBuiltinGameLocked(t.Context(), "GIMI", cfg, LaunchOptions{}, nil)
	if err == nil || !strings.Contains(err.Error(), "XXMI_IMPORTER_NOT_INSTALLED") {
		t.Fatalf("launch error = %v; want XXMI_IMPORTER_NOT_INSTALLED", err)
	}
	if settings.dcrDisabled != 0 || settings.dcrReads != 0 || settings.smoothReads != 0 {
		t.Fatalf("host settings were changed before the package check: %+v", settings)
	}
}

func TestLaunchWithoutGameFolder(t *testing.T) {
	t.Parallel()
	registryMissing := fmt.Errorf("%w: genshin impact registry key is not found", errGimiDCRUnreadable)
	registryDenied := errors.New("registry write denied")
	states := []struct {
		name               string
		settings           fakeLaunch
		guardOff           bool
		ignoreSmoothMotion bool
		want               string
		wantErr            error
	}{
		{name: "settings off", want: "XXMI_ELEVATION_DENIED"},
		{name: "DCR enabled", settings: fakeLaunch{dcr: true}, want: "XXMI_ELEVATION_DENIED"},
		{
			name: "registry missing", settings: fakeLaunch{disableDCRErr: registryMissing},
			want: "XXMI_ELEVATION_DENIED",
		},
		{
			name: "registry write denied", settings: fakeLaunch{dcr: true, disableDCRErr: registryDenied},
			want: registryDenied.Error(), wantErr: registryDenied,
		},
		{
			name: "driver unavailable", settings: fakeLaunch{smoothErr: errNVIDIAUnavailable},
			want: "XXMI_ELEVATION_DENIED",
		},
		{
			name: "smooth motion enabled", settings: fakeLaunch{smooth: true},
			want: errSmoothMotionEnabled.Error(), wantErr: errSmoothMotionEnabled,
		},
		{
			name: "ignore smooth motion", settings: fakeLaunch{smooth: true, dcr: true},
			ignoreSmoothMotion: true, want: "XXMI_ELEVATION_DENIED",
		},
		{
			name:               "ignore smooth motion preserves DCR failure",
			settings:           fakeLaunch{smooth: true, dcr: true, disableDCRErr: registryDenied},
			ignoreSmoothMotion: true, want: registryDenied.Error(), wantErr: registryDenied,
		},
		{
			name: "DCR guard off", settings: fakeLaunch{dcr: true}, guardOff: true,
			want: "XXMI_ELEVATION_DENIED",
		},
	}
	for _, launch := range []string{"Direct", "Custom", "Manual"} {
		for _, state := range states {
			t.Run(launch+"/"+state.name, func(t *testing.T) {
				t.Parallel()
				cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				cfg.Enabled, cfg.Mode, cfg.GameLaunch = true, RuntimeLegacy, launch
				cfg.CustomLaunch.Command = "start game"
				cfg.Migoto.UnsafeMode = true
				if err := os.MkdirAll(cfg.ImporterFolder, 0o700); err != nil {
					t.Fatal(err)
				}
				writeLegacyLaunchFixture(t, cfg.ImporterFolder, true)
				client := newXXMITestClient(t)
				if state.guardOff {
					off := "false"
					if err := client.Settings.Upsert(t.Context(), launchGuardDCRKey, &off); err != nil {
						t.Fatal(err)
					}
				}
				service := New()
				useTestAppData(t, service)
				service.UseClient(client)
				service.findProcess = func(context.Context, string) (int, error) { return 0, nil }
				settings := state.settings
				service.launchSettings = &settings
				err = service.launchBuiltinGameLocked(
					t.Context(),
					"GIMI",
					cfg,
					LaunchOptions{IgnoreSmoothMotion: state.ignoreSmoothMotion},
					nil,
				)
				want := state.want
				if launch == "Direct" {
					want = "XXMI_GAME_FOLDER_NOT_CONFIGURED"
				}
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("launch error = %v; want %s", err, want)
				}
				if launch == "Direct" {
					if settings.dcrDisabled != 0 || settings.dcrReads != 0 || settings.smoothReads != 0 {
						t.Fatalf("host settings were accessed before game folder validation: %+v", settings)
					}
					return
				}
				if state.wantErr != nil && !errors.Is(err, state.wantErr) {
					t.Fatalf("launch error = %v; want original error %v", err, state.wantErr)
				}
				if state.guardOff {
					if settings.dcrDisabled != 0 || settings.dcrReads != 0 || settings.smoothReads != 1 {
						t.Fatalf("launch settings = %+v; want DCR left alone with its guard off", settings)
					}
					return
				}
				if settings.dcrDisabled != 1 {
					t.Fatalf("DCR disable calls = %d; want 1 even without a game folder", settings.dcrDisabled)
				}
				if errors.Is(state.settings.disableDCRErr, errGimiDCRUnreadable) {
					if settings.dcrReads != 0 || settings.smoothReads != 1 {
						t.Fatalf("launch settings = %+v; want the remaining checks without a second DCR read", settings)
					}
					return
				}
				if state.settings.disableDCRErr != nil {
					if settings.dcrReads != 0 || settings.smoothReads != 0 {
						t.Fatalf("launch continued after DCR failure: %+v", settings)
					}
					return
				}
				if state.ignoreSmoothMotion {
					if settings.dcrReads != 1 || settings.smoothReads != 0 || settings.smoothDisabled != 0 {
						t.Fatalf("launch settings = %+v; want DCR checked and Smooth Motion unchanged", settings)
					}
					return
				}
				if settings.dcrReads != 1 || settings.smoothReads != 1 || settings.smoothDisabled != 0 {
					t.Fatalf("launch settings = %+v; want blocker checks without disabling smooth motion", settings)
				}
			})
		}
	}
}

func TestWWMIDirectLaunchAsksForResourceTierOnce(t *testing.T) {
	t.Parallel()
	cfg, err := DefaultImporterConfig("WWMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := wwmiResourceTierArgument("WWMI", cfg); got != "-krqlv=hd" {
		t.Fatalf("default tier argument = %q", got)
	}
	cfg.Enabled, cfg.GameFolder = true, filepath.Join(t.TempDir(), "Wuthering Waves Game")
	client := filepath.Join(cfg.GameFolder, "Client", "Binaries", "Win64", "Client-Win64-Shipping.exe")
	for _, path := range []string{
		filepath.Join(cfg.ImporterFolder, "d3dx.ini"), filepath.Join(cfg.GameFolder, "Wuthering Waves.exe"), client,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("[Loader]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(cfg.GameFolder, "Engine"), 0o700); err != nil {
		t.Fatal(err)
	}
	err = New().launchBuiltinGameLocked(context.Background(), "WWMI", cfg, LaunchOptions{}, nil)
	if !errors.Is(err, errWWMIResourceTierUndecided) {
		t.Fatalf("launch error = %v", err)
	}
	cfg.WWMI.ResourceTierDecided = true
	err = New().launchBuiltinGameLocked(context.Background(), "WWMI", cfg, LaunchOptions{}, nil)
	if err == nil || errors.Is(err, errWWMIResourceTierUndecided) {
		t.Fatalf("launch after the decision = %v", err)
	}
}

func TestLegacyBypassLaunchSpecDoesNotRequireLoader(t *testing.T) {
	root := t.TempDir()
	gameExe := filepath.Join(root, "game.exe")
	if err := os.WriteFile(gameExe, []byte("test"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, runtimeManifestName), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := ImporterConfig{
		ImporterFolder: root, Mode: RuntimeLegacy, GameLaunch: "Custom", XXMIDLLInjectMode: "Bypass",
		CustomLaunch: CustomLaunch{Command: "start game"},
	}
	spec, err := New().builtinLaunchSpec(context.Background(), "GIMI", cfg, gameExe, "game.exe", "", "", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if spec.InjectMode != "Bypass" || spec.LegacyLoader.Path != "" || spec.CustomLaunchCmd != "start game" {
		t.Fatalf("legacy bypass spec = %+v", spec)
	}

	// A bypass that leaves the XXMI DLL out reads no importer files at all.
	cfg.ImporterFolder = filepath.Join(root, "not installed")
	for _, mode := range []RuntimeMode{RuntimeLegacy, RuntimeXXMI} {
		cfg.Mode = mode
		spec, err = New().builtinLaunchSpec(context.Background(), "GIMI", cfg, gameExe, "game.exe", "", "", false, nil)
		if err != nil || spec.ModuleDLL != "" || spec.LoaderDLL.Path != "" || spec.LegacyLoader.Path != "" {
			t.Fatalf("%s bypass spec without an importer = %+v, %v", mode, spec, err)
		}
	}
}

func TestSRMIDirectLaunchLeavesGameFolderOfEpicInstall(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mark, content string
		launch        string
		epic          bool
	}{
		"epic launcher":     {mark: "launcher_epic.exe", launch: "Direct", epic: true},
		"epic channel":      {mark: `games\game\config.ini`, content: "[General]\ncps=epic_global\n", launch: "Direct", epic: true},
		"own launcher":      {mark: `games\game\config.ini`, content: "[General]\ncps=hoyoverse\n", launch: "Direct"},
		"not started by us": {mark: "launcher_epic.exe", launch: "Custom"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			gameFolder := filepath.Join(root, "games", "game")
			if err := os.MkdirAll(gameFolder, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, file := range []string{`games\game\StarRail.exe`, runtimeManifestName, tc.mark} {
				content := "{}"
				if file == tc.mark {
					content = tc.content
				}
				if err := os.WriteFile(filepath.Join(root, file), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg := ImporterConfig{
				ImporterFolder: root, Mode: RuntimeLegacy, GameLaunch: tc.launch, XXMIDLLInjectMode: "Bypass",
			}
			spec, err := New().builtinLaunchSpec(
				context.Background(),
				"SRMI", cfg, filepath.Join(gameFolder, "StarRail.exe"), "StarRail.exe", "", "", true, nil,
			)
			want := gameFolder
			if tc.epic {
				want = root
			}
			if err != nil || spec.WorkDir != want {
				t.Fatalf("work dir = %q, err = %v; want %q", spec.WorkDir, err, want)
			}
		})
	}
}

func TestInjectionModeControlsLaunchAndDLLUsage(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"Hook", "Inject", "Bypass"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			for _, name := range []string{runtimeManifestName, "game.exe", "3DMigoto Loader.exe"} {
				if err := os.WriteFile(filepath.Join(root, name), []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := DefaultImporterConfig("WWMI", root)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Mode, cfg.ImporterFolder, cfg.XXMIDLLInjectMode = RuntimeLegacy, root, mode
			x := New()
			spec, err := x.builtinLaunchSpec(
				context.Background(),
				"WWMI",
				cfg,
				filepath.Join(root, "game.exe"),
				"game.exe",
				"",
				"",
				true,
				nil,
			)
			if err != nil || spec.InjectMode != mode || spec.UseHook != (mode == "Hook") {
				t.Fatalf("launch spec = %+v, %v", spec, err)
			}
			used, err := x.migotoDLLUsed(context.Background(), cfg)
			if err != nil || used != (mode != "Bypass") {
				t.Fatalf("DLL used = %t, %v", used, err)
			}
			if mode == "Bypass" {
				cfg.ExtraLibraries = ExtraLibraries{Enabled: true, Paths: []string{filepath.Join(root, "d3d11.dll")}}
				used, err = x.migotoDLLUsed(context.Background(), cfg)
				if err != nil || !used {
					t.Fatalf("extra XXMI DLL used = %t, %v", used, err)
				}
			}
		})
	}
}

func TestLogLevelReachesINI(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		level string
		calls string
		debug string
	}{
		{"Disabled", "0", "0"}, {"Warning", "0", "0"}, {"Info", "1", "0"}, {"Debug", "1", "1"},
	} {
		t.Run(tc.level, func(t *testing.T) {
			t.Parallel()
			original := []byte("[Logging]\nshow_warnings = 1\n")
			legacy, _ := importerINIInput{key: "GIMI", cfg: ImporterConfig{Migoto: MigotoOptions{LogLevel: tc.level}}}.
				render(original)
			data := string(legacy.Bytes())
			for _, want := range []string{"calls = " + tc.calls, "debug = " + tc.debug, "show_warnings = 1"} {
				if !strings.Contains(data, want) {
					t.Fatalf("legacy INI is missing %q: %s", want, data)
				}
			}
			if strings.Contains(data, "log_level") {
				t.Fatalf("legacy INI gained log_level: %s", data)
			}

			modern, _ := importerINIInput{key: "GIMI", support: migotoSupport{logLevel: true}, cfg: ImporterConfig{
				Migoto: MigotoOptions{LogLevel: tc.level, Input: true, InputDisableMode: "Mods", ToggleInput: "VK_F8"},
			}}.render(original)
			data = string(modern.Bytes())
			for _, want := range []string{
				"log_level = " + strings.ToLower(tc.level), "input = 1", "input_disable_mode = mods",
				"toggle_input = VK_F8", "clear_unknown_settings = 0",
			} {
				if !strings.Contains(data, want) {
					t.Fatalf("INI is missing %q: %s", want, data)
				}
			}
			if strings.Contains(data, "calls =") || strings.Contains(data, "debug =") {
				t.Fatalf("INI gained superseded logging switches: %s", data)
			}
		})
	}
}

func TestDesktopChannelFollowsDLLSupport(t *testing.T) {
	t.Parallel()
	spec, _ := lookupLibsProvider(defaultLibsProvider)
	for version, want := range map[string]bool{"1.2.2-nhd.29": false, "1.2.2-nhd.30": true, "1.2.3-nhd.1": true} {
		manifest := runtimeManifest{Provider: spec.overlayPackage + "@" + version}
		if got := deployedDesktopChannel(manifest); got != want {
			t.Errorf("deployedDesktopChannel(%s) = %v, want %v", version, got, want)
		}
	}

	served, _ := importerINIInput{key: "GIMI", support: migotoSupport{desktopChannel: true}}.render(nil)
	if !strings.Contains(string(served.Bytes()), "channel = 1") {
		t.Fatalf("INI is missing the desktop channel: %s", served.Bytes())
	}

	// A DLL without the channel warns about the option, so a switch to one takes it out.
	unserved, _ := importerINIInput{key: "GIMI"}.render([]byte("[Desktop]\nchannel = 1\n"))
	if data := string(unserved.Bytes()); strings.Contains(data, "channel") {
		t.Fatalf("INI kept the desktop channel: %s", data)
	}
}

func TestGameLaunchSelectsStartMethodAndCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		launch  string
		method  string
		command string
	}{
		{"Direct", "Shell", ""}, {"Custom", "Shell", "start game"}, {"Manual", "Manual", ""},
	} {
		t.Run(tc.launch, func(t *testing.T) {
			t.Parallel()
			root := filepath.Join(t.TempDir(), "Importer with spaces")
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{runtimeManifestName, "game.exe", "3DMigoto Loader.exe"} {
				if err := os.WriteFile(filepath.Join(root, name), []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := DefaultImporterConfig("GIMI", root)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "d3d11.dll"), []byte("test"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg.Mode, cfg.ImporterFolder, cfg.GameLaunch = RuntimeLegacy, root, tc.launch
			cfg.CustomLaunch.Command = "start game"
			spec, err := New().builtinLaunchSpec(
				context.Background(), "GIMI", cfg, filepath.Join(root, "game.exe"), "game.exe", "", "", true, nil,
			)
			if err != nil || spec.StartMethod != tc.method || spec.CustomLaunchCmd != tc.command {
				t.Fatalf("launch spec = %+v, %v", spec, err)
			}
			if err := inject.ValidateLaunchSpec(spec); err != nil {
				t.Fatal(err)
			}

			// A custom command or a manual start works without a located game.
			spec, err = New().builtinLaunchSpec(context.Background(), "GIMI", cfg, "", "GenshinImpact.exe", "", "", true, nil)
			if err != nil || spec.WorkDir != root {
				t.Fatalf("launch spec without a game = %+v, %v", spec, err)
			}
			if err := inject.ValidateLaunchSpec(spec); (err != nil) != (tc.launch == "Direct") {
				t.Fatalf("validation without a game = %v", err)
			}
		})
	}
}

func TestNativeLaunchSpecDoesNotRequireLoader(t *testing.T) {
	t.Parallel()
	for _, mode := range []RuntimeMode{RuntimeXXMI, RuntimeLegacy} {
		for _, bypass := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/bypass=%t", mode, bypass), func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				for _, name := range []string{"game.exe", "d3d11.dll", "extra.dll"} {
					if err := os.WriteFile(filepath.Join(root, name), []byte("test"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(root, runtimeManifestName), []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
				cfg, err := DefaultImporterConfig("GIMI", root)
				if err != nil {
					t.Fatal(err)
				}
				cfg.ImporterFolder, cfg.Mode, cfg.InjectionMethod = root, mode, "Native"
				cfg.ExtraLibraries = ExtraLibraries{Enabled: true, Paths: []string{filepath.Join(root, "extra.dll")}}
				cfg.GameLaunch, cfg.CustomLaunch = "Custom", CustomLaunch{Command: "start game"}
				if bypass {
					cfg.XXMIDLLInjectMode = "Bypass"
				}
				spec, err := New().builtinLaunchSpec(context.Background(), "GIMI", cfg, filepath.Join(root, "game.exe"), "game.exe", "", "", true, nil)
				if err != nil {
					t.Fatal(err)
				}
				wantMode := "Inject"
				if bypass {
					wantMode = "Bypass"
				}
				if spec.InjectionMethod != "Native" || spec.UseHook || spec.InjectMode != wantMode ||
					spec.LoaderDLL.Path != "" || spec.LegacyLoader.Path != "" || len(spec.ExtraDLLs) != 1 {
					t.Fatalf("native launch spec = %+v", spec)
				}
				if err := inject.ValidateLaunchSpec(spec); err != nil {
					t.Fatal(err)
				}
				if legacyUsesXXMIInjector(cfg) {
					t.Fatal("native extra DLLs unexpectedly require cached XXMI injector")
				}
			})
		}
	}
}

func TestResolveExtraDLLPathsUsesConfiguredRoot(t *testing.T) {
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
	x.UseClient(client)
	useBuiltinLauncher(t, x)
	root := t.TempDir()
	if err := x.SetRoot(ctx, root); err != nil {
		t.Fatal(err)
	}
	absolute := filepath.Join(t.TempDir(), "absolute.dll")
	paths, err := x.resolveExtraDLLPaths(ctx, []string{filepath.Join("dlls", "extra.dll"), absolute})
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 || paths[0] != filepath.Join(root, "dlls", "extra.dll") || paths[1] != absolute {
		t.Fatalf("extra DLLs = %q", paths)
	}
}

func TestMigotoDLLUsedBypassExtraLibraries(t *testing.T) {
	ctx := context.Background()
	x := New()
	cfg := ImporterConfig{ImporterFolder: filepath.Join(t.TempDir(), "GIMI")}
	used, err := x.migotoDLLUsed(ctx, cfg)
	if err != nil || !used {
		t.Fatalf("default DLL use = %t, error = %v", used, err)
	}
	cfg.XXMIDLLInjectMode = "Bypass"
	used, err = x.migotoDLLUsed(ctx, cfg)
	if err != nil || used {
		t.Fatalf("bypass DLL use = %t, error = %v", used, err)
	}
	cfg.ExtraLibraries = ExtraLibraries{Enabled: true, Paths: []string{filepath.Join(cfg.ImporterFolder, "D3D11.DLL")}}
	used, err = x.migotoDLLUsed(ctx, cfg)
	if err != nil || !used {
		t.Fatalf("extra DLL use = %t, error = %v", used, err)
	}
	cfg.ExtraLibraries.Enabled = false
	used, err = x.migotoDLLUsed(ctx, cfg)
	if err != nil || used {
		t.Fatalf("disabled extra DLL use = %t, error = %v", used, err)
	}
}
