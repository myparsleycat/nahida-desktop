package xxmi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/xxmi/inject"
)

// newTestAppData opens a temporary app data root and returns it with its XXMI cache root.
func newTestAppData(t *testing.T) (*appdata.Store, string) {
	t.Helper()
	data, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := data.Resolve(appdata.XXMIDir)
	if err != nil {
		t.Fatal(err)
	}
	return data, root
}

// useTestAppData points service at a temporary app data root and returns its XXMI cache root.
func useTestAppData(t *testing.T, service *XXMI) string {
	t.Helper()
	data, root := newTestAppData(t)
	service.UseAppData(data)
	return root
}

func newXXMITestClient(t *testing.T) *db.Client {
	t.Helper()
	client, err := db.New(filepath.Join(t.TempDir(), "settings.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	return client
}

func useBuiltinLauncher(t *testing.T, service *XXMI) {
	t.Helper()
	if err := service.SetLauncherMode(context.Background(), LauncherBuiltin); err != nil {
		t.Fatal(err)
	}
}

func useExternalLauncher(t *testing.T, service *XXMI, root string) {
	t.Helper()
	if err := service.SaveXXMIPath(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	if err := service.SetLauncherMode(context.Background(), LauncherExternal); err != nil {
		t.Fatal(err)
	}
}

func TestLauncherModeDefaultsToBuiltinRuntime(t *testing.T) {
	ctx := context.Background()
	client := newXXMITestClient(t)
	service := New()
	service.UseClient(client)

	mode, err := service.GetLauncherMode(ctx)
	if err != nil || mode != LauncherBuiltin {
		t.Fatalf("fresh mode = %q, %v", mode, err)
	}

	if err := service.SetLauncherMode(ctx, LauncherExternal); err != nil {
		t.Fatal(err)
	}
	mode, err = service.GetLauncherMode(ctx)
	if err != nil || mode != LauncherExternal {
		t.Fatalf("selected mode = %q, %v", mode, err)
	}
	if err := service.SetLauncherMode(ctx, LauncherBuiltin); err != nil {
		t.Fatal(err)
	}
	mode, err = service.GetLauncherMode(ctx)
	if err != nil || mode != LauncherBuiltin {
		t.Fatalf("mode after switching back = %q, %v", mode, err)
	}
}

func TestLauncherModeKeepsExternalLauncherWithSavedPathAndNoStoredChoice(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeXXMITestConfig(t, root)
	client := newXXMITestClient(t)
	service := New()
	service.UseClient(client)

	if err := service.SaveXXMIPath(ctx, root); err != nil {
		t.Fatal(err)
	}
	mode, err := service.GetLauncherMode(ctx)
	if err != nil || mode != LauncherExternal {
		t.Fatalf("mode with saved launcher path = %q, %v", mode, err)
	}

	if err := service.SetLauncherMode(ctx, LauncherBuiltin); err != nil {
		t.Fatal(err)
	}
	mode, err = service.GetLauncherMode(ctx)
	if err != nil || mode != LauncherBuiltin {
		t.Fatalf("selected mode with saved launcher path = %q, %v", mode, err)
	}
}

func TestSetLauncherModeRejectsUnknownModeAndActiveLaunch(t *testing.T) {
	ctx := context.Background()
	service := New()
	service.UseClient(newXXMITestClient(t))

	if err := service.SetLauncherMode(ctx, "portable"); err == nil {
		t.Fatal("unknown mode was accepted")
	}
	if !service.acquireImporter("GIMI") {
		t.Fatal("acquire importer")
	}
	defer service.releaseImporter("GIMI")
	if err := service.SetLauncherMode(ctx, LauncherExternal); err == nil || err.Error() != "XXMI_BUSY" {
		t.Fatalf("error = %v, want XXMI_BUSY", err)
	}
}

func TestExternalModeServesLauncherConfigToConsumers(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeXXMITestConfig(t, root)
	manifestDir := filepath.Join(root, "Resources", "Packages", "XXMI")
	if err := os.MkdirAll(manifestDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(manifestDir, "Manifest.json"),
		[]byte(`{"version":"v1.2.3"}`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	var events []string
	service := NewWithOptions(Options{EventEmit: func(name string, _ ...any) {
		events = append(events, name)
	}})
	service.UseClient(newXXMITestClient(t))
	useExternalLauncher(t, service, root)

	if len(events) != 1 || events[0] != "renderer:reload" {
		t.Fatalf("events = %v, want one reload for the saved path", events)
	}
	data, err := service.GetXXMIData(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if data.Mode != LauncherExternal || data.XXMIPath == nil || *data.XXMIPath != root ||
		data.DLLVersion == nil || *data.DLLVersion != "v1.2.3" {
		t.Fatalf("data = %+v", data)
	}
	if len(data.EnabledImporters) != 1 || data.EnabledImporters[0].Key != "GIMI" ||
		data.EnabledImporters[0].ImporterFolder != filepath.Join(root, "GIMI") {
		t.Fatalf("enabled importers = %+v", data.EnabledImporters)
	}

	runtime, err := service.ResolveHuntingRuntime(ctx, "gimi")
	if err != nil || runtime.INIPath != filepath.Join(root, "GIMI", "d3dx.ini") {
		t.Fatalf("hunting runtime = %+v, %v", runtime, err)
	}
	overview, err := service.GetOverview(ctx)
	if err != nil || !overview.Configured || overview.LauncherMode != LauncherExternal ||
		overview.Root != root || len(overview.Importers) != 1 {
		t.Fatalf("overview = %+v, %v", overview, err)
	}
	version, ok := service.DeployedLibsVersion(ctx, "GIMI")
	if !ok || version != "v1.2.3" {
		t.Fatalf("deployed libs = %q, %v", version, ok)
	}
	updates, err := service.CheckUpdates(ctx, false)
	if err != nil || len(updates) != 0 {
		t.Fatalf("updates = %+v, %v", updates, err)
	}
}

func TestExternalModeTreatsCorruptConfigAsUnconfigured(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeXXMITestConfig(t, root)
	service := New()
	service.UseClient(newXXMITestClient(t))
	useExternalLauncher(t, service, root)
	if err := os.WriteFile(filepath.Join(root, xxmiConfigName), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}

	importers, err := service.GetEnabledImporters(ctx)
	if err != nil || len(importers) != 0 {
		t.Fatalf("importers = %+v, %v", importers, err)
	}
	overview, err := service.GetOverview(ctx)
	if err != nil || overview.Configured {
		t.Fatalf("overview = %+v, %v", overview, err)
	}
	if err := service.StartGame(ctx, "GIMI"); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("start error = %v", err)
	}
}

func TestSetExternalImporterEnabledHidesImporterFromConsumers(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeXXMITestConfig(t, root)
	service := New()
	service.UseClient(newXXMITestClient(t))
	useExternalLauncher(t, service, root)
	var changes []int
	service.UseImportersChanged(func(ctx context.Context) {
		importers, err := service.GetEnabledImporters(ctx)
		if err != nil {
			t.Fatal(err)
		}
		changes = append(changes, len(importers))
	})

	if err := service.SetExternalImporterEnabled(ctx, "unknown", false); err == nil {
		t.Fatal("unknown importer was accepted")
	}
	if !service.acquireImporter("GIMI") {
		t.Fatal("acquire importer")
	}
	if err := service.SetExternalImporterEnabled(ctx, "GIMI", false); err == nil || err.Error() != "XXMI_BUSY" {
		t.Fatalf("error = %v, want XXMI_BUSY", err)
	}
	service.releaseImporter("GIMI")
	if len(changes) != 0 {
		t.Fatalf("failed changes notified consumers: %v", changes)
	}

	if err := service.SetExternalImporterEnabled(ctx, "gimi", false); err != nil {
		t.Fatal(err)
	}
	if err := service.SetExternalImporterEnabled(ctx, "GIMI", false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(changes, []int{0}) {
		t.Fatalf("disable notifications = %v, want [0]", changes)
	}
	data, err := service.GetXXMIData(ctx)
	if err != nil || len(data.EnabledImporters) != 0 ||
		len(data.DisabledImporters) != 1 || data.DisabledImporters[0].Key != "GIMI" {
		t.Fatalf("data after disable = %+v, %v", data, err)
	}
	if _, err := service.ResolveHuntingRuntime(ctx, "GIMI"); err == nil {
		t.Fatal("hunting runtime resolved for a disabled importer")
	}
	if err := service.StartGame(ctx, "GIMI"); err == nil || !strings.Contains(err.Error(), "is disabled") {
		t.Fatalf("start error = %v", err)
	}
	detected, err := service.DetectExternalLauncher(ctx)
	if err != nil || len(detected.Importers) != 1 || detected.Importers[0] != "GIMI" {
		t.Fatalf("detected = %+v, %v", detected, err)
	}

	if err := service.SetExternalImporterEnabled(ctx, "GIMI", true); err != nil {
		t.Fatal(err)
	}
	if err := service.SetExternalImporterEnabled(ctx, "GIMI", true); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(changes, []int{0, 1}) {
		t.Fatalf("enable notifications = %v, want [0 1]", changes)
	}
	data, err = service.GetXXMIData(ctx)
	if err != nil || len(data.EnabledImporters) != 1 || len(data.DisabledImporters) != 0 {
		t.Fatalf("data after enable = %+v, %v", data, err)
	}
}

// fakeLauncherProcess stands in for the host process list so no real launcher is found or terminated.
type fakeLauncherProcess struct {
	mu      sync.Mutex
	pid     int
	killErr error
	found   []string
	killed  []string
}

func (p *fakeLauncherProcess) find(_ context.Context, executable string) (int, error) {
	if filepath.Base(executable) != launcherImageName {
		return 0, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.found = append(p.found, executable)
	return p.pid, nil
}

func (p *fakeLauncherProcess) kill(executable string) func(int) error {
	return func(pid int) error {
		p.mu.Lock()
		defer p.mu.Unlock()
		if pid == 0 || pid != p.pid {
			return fmt.Errorf("unexpected pid %d", pid)
		}
		p.killed = append(p.killed, executable)
		if p.killErr != nil {
			return p.killErr
		}
		p.pid = 0
		return nil
	}
}

type externalImporterInstall struct {
	service  *XXMI
	root     string
	gimi     string
	requests *atomic.Int32
}

func newExternalImporterInstall(t *testing.T, process *fakeLauncherProcess) externalImporterInstall {
	t.Helper()
	root := t.TempDir()
	writeXXMITestConfig(t, root)
	gimi := filepath.Join(root, "GIMI")
	for _, directory := range []string{
		filepath.Join(gimi, "Mods"), filepath.Join(gimi, "Core"), filepath.Join(gimi, "ShaderFixes"),
	} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range map[string]string{
		filepath.Join(gimi, "Mods", "user-mod.ini"):    "keep-mod",
		filepath.Join(gimi, "d3dx.ini"):                "user-ini",
		filepath.Join(gimi, "Core", "obsolete.ini"):    "gone",
		filepath.Join(gimi, "Core", "keep.ini"):        "old-keep",
		filepath.Join(gimi, "ShaderFixes", "old.hlsl"): "gone",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	zipBody := writeXXMITestZip(t, map[string]string{
		"Core/GIMI/main.ini": "global $version = 1.23\n",
		"Core/auto_update.xcmd": "[PreInstall]\ndelete = Core/obsolete.ini\n\n" +
			"[PostInstall]\ndelete = ShaderFixes/old.hlsl\n",
		"Core/keep.ini":            "new-keep",
		"d3dx.ini":                 "package-ini",
		"ShaderFixes/new.hlsl":     "new-shader",
		"Mods/should-not-copy.ini": "from-zip",
	})
	requests := &atomic.Int32{}
	httpClient := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requests.Add(1)
		if !strings.Contains(request.URL.Path, "/SilentNightSound/GIMI-Package/releases/download/") ||
			!strings.HasSuffix(request.URL.Path, "/GIMI-PACKAGE-v1.2.3.zip") {
			return nil, fmt.Errorf("unexpected URL %s", request.URL)
		}
		return &http.Response{
			StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header),
			Body: io.NopCloser(bytes.NewReader(zipBody)), Request: request,
		}, nil
	})}
	infraClient := infra.NewClientWithOptions(infra.ClientOptions{HTTPClient: httpClient, Status: infra.BackendOnline})
	download := infra.NewDownload()
	download.UseClient(infraClient)
	service := NewWithOptions(Options{HTTP: infraClient, Download: download, Archive: infra.NewArchive()})
	service.UseClient(newXXMITestClient(t))
	service.findProcess = process.find
	service.killExecutableProcess = process.kill
	useExternalLauncher(t, service, root)
	return externalImporterInstall{service: service, root: root, gimi: gimi, requests: requests}
}

func TestExternalInstallImporterPackageOverlaysAndPreservesMods(t *testing.T) {
	for name, pid := range map[string]int{"launcher absent": 0, "launcher running": 4242} {
		t.Run(name, func(t *testing.T) {
			process := &fakeLauncherProcess{pid: pid}
			install := newExternalImporterInstall(t, process)
			root, gimi, service := install.root, install.gimi, install.service

			if err := service.InstallImporterPackage(
				context.Background(), InstallImporterPackageInput{Importer: "GIMI", Version: "v1.2.3"},
			); err != nil {
				t.Fatal(err)
			}

			launcherExecutable := filepath.Join(root, "Resources", "Bin", launcherImageName)
			if len(process.found) == 0 {
				t.Fatal("launcher process was not queried")
			}
			for _, executable := range append(slices.Clone(process.found), process.killed...) {
				if !platform.SamePathFold(executable, launcherExecutable) {
					t.Fatalf("launcher executable = %q, want %q", executable, launcherExecutable)
				}
			}
			if wantKills := min(pid, 1); len(process.killed) != wantKills {
				t.Fatalf("terminated launchers = %v, want %d", process.killed, wantKills)
			}

			assertFile(t, filepath.Join(gimi, "Mods", "user-mod.ini"), "keep-mod")
			assertFile(t, filepath.Join(gimi, "d3dx.ini"), "user-ini")
			assertFile(t, filepath.Join(gimi, "Core", "keep.ini"), "new-keep")
			assertFile(t, filepath.Join(gimi, "ShaderFixes", "new.hlsl"), "new-shader")
			for _, removed := range []string{
				filepath.Join(gimi, "Core", "obsolete.ini"),
				filepath.Join(gimi, "ShaderFixes", "old.hlsl"),
				filepath.Join(gimi, "Mods", "should-not-copy.ini"),
			} {
				if _, err := os.Stat(removed); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("%s still present: %v", removed, err)
				}
			}
			rawConfig, err := os.ReadFile(filepath.Join(root, xxmiConfigName))
			if err != nil || !bytes.Contains(rawConfig, []byte(`"auto_update": false`)) ||
				!bytes.Contains(rawConfig, []byte(`"deployed_version": "1.2.3"`)) {
				t.Fatalf("config = %q, error = %v", rawConfig, err)
			}
			data, err := service.GetXXMIData(context.Background())
			if err != nil || len(data.EnabledImporters) != 1 || data.EnabledImporters[0].InstalledVersion == nil ||
				*data.EnabledImporters[0].InstalledVersion != "1.2.3" {
				t.Fatalf("data = %+v, err = %v", data, err)
			}
		})
	}
}

func TestExternalInstallImporterPackageStopsWhenLauncherStaysOpen(t *testing.T) {
	process := &fakeLauncherProcess{pid: 4242, killErr: errors.New("access denied")}
	install := newExternalImporterInstall(t, process)

	err := install.service.InstallImporterPackage(
		context.Background(), InstallImporterPackageInput{Importer: "GIMI", Version: "v1.2.3"},
	)
	if err == nil || !strings.Contains(err.Error(), "failed to close XXMI Launcher") {
		t.Fatalf("error = %v, want launcher close failure", err)
	}

	if len(process.killed) != 1 {
		t.Fatalf("terminated launchers = %v, want one attempt", process.killed)
	}
	if requests := install.requests.Load(); requests != 0 {
		t.Fatalf("package requests = %d, want none before the launcher closes", requests)
	}
	assertFile(t, filepath.Join(install.gimi, "Core", "obsolete.ini"), "gone")
	assertFile(t, filepath.Join(install.gimi, "Core", "keep.ini"), "old-keep")
	assertFile(t, filepath.Join(install.gimi, "ShaderFixes", "old.hlsl"), "gone")
}

func TestInstallDLLVersionStagesAndValidatesBeforeCopy(t *testing.T) {
	root := t.TempDir()
	writeXXMITestConfig(t, root)
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	entry, err := writer.Create("package/d3d11.dll")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte("dll")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body := []byte(`{"version":"v1.2.3"}`)
		if strings.HasSuffix(request.URL.Path, ".zip") {
			body = archive.Bytes()
		}
		return &http.Response{
			StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header),
			Body: io.NopCloser(bytes.NewReader(body)), Request: request,
		}, nil
	})}
	infraClient := infra.NewClientWithOptions(infra.ClientOptions{HTTPClient: httpClient, Status: infra.BackendOnline})
	download := infra.NewDownload()
	download.UseClient(infraClient)
	service := NewWithOptions(Options{HTTP: infraClient, Download: download, Archive: infra.NewArchive()})
	service.UseClient(newXXMITestClient(t))
	service.findProcess = noGameProcess
	useExternalLauncher(t, service, root)

	if err := service.InstallDLLVersion(context.Background(), InstallDLLVersionInput{Version: "v1.2.3"}); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(root, "Resources", "Packages", "XXMI", "d3d11.dll"), "dll")
	manifest, err := os.ReadFile(filepath.Join(root, "Resources", "Packages", "XXMI", "Manifest.json"))
	if err != nil || !bytes.Contains(manifest, []byte("v1.2.3")) {
		t.Fatalf("manifest = %q, error = %v", manifest, err)
	}
	rawConfig, err := os.ReadFile(filepath.Join(root, xxmiConfigName))
	if err != nil || !bytes.Contains(rawConfig, []byte(`"auto_update": false`)) {
		t.Fatalf("config = %q, error = %v", rawConfig, err)
	}
}

func TestWaitForVisibleProcessRejectsHeadlessProcessUntilWindowAppears(t *testing.T) {
	t.Parallel()
	windowChecks := 0
	pid, err := waitForVisibleProcessWith(
		context.Background(),
		"Game.exe",
		time.Second,
		time.Millisecond,
		func(context.Context, string) (int, error) { return 4242, nil },
		func(gotPID int) bool {
			if gotPID != 4242 {
				t.Fatalf("window check pid = %d", gotPID)
			}
			windowChecks++
			return windowChecks >= 2
		},
	)
	if err != nil || pid != 4242 {
		t.Fatalf("waitForVisibleProcessWith = %d, %v", pid, err)
	}
	if windowChecks != 2 {
		t.Fatalf("window checks = %d, want 2", windowChecks)
	}
}

func TestExternalCancelAndRetry(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeXXMITestConfig(t, root)
	writeTestFile(t, filepath.Join(root, "Resources", "Bin", launcherImageName), nil)
	service := New()
	service.UseClient(newXXMITestClient(t))
	useExternalLauncher(t, service, root)
	service.launchSettings = &fakeLaunch{}
	service.findProcess = noGameProcess
	launches := 0
	service.startLauncher = func(string, string) error {
		launches++
		return nil
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var previous context.CancelFunc
	var waiting bool
	err := service.StartGameWithOptions(ctx, "GIMI", LaunchOptions{
		KeepLogging: true,
		OnWait: func(stop context.CancelFunc) {
			waiting = stop != nil
			if waiting {
				previous = stop
				stop()
			}
		},
	})
	if !errors.Is(err, context.Canceled) || waiting || launches != 1 {
		t.Fatalf("cancel: err %v, waiting %t, launches %d", err, waiting, launches)
	}

	lookupErr := errors.New("snapshot failed")
	service.findProcess = func(context.Context, string) (int, error) {
		if launches == 2 {
			return 0, lookupErr
		}
		return 0, nil
	}
	err = service.StartGameWithOptions(ctx, "GIMI", LaunchOptions{
		KeepLogging: true,
		OnWait: func(stop context.CancelFunc) {
			if stop != nil {
				previous()
			}
		},
	})
	if !errors.Is(err, lookupErr) {
		t.Fatalf("retry after stale cancel: got %v, want process lookup error", err)
	}

	service.findProcess = func(context.Context, string) (int, error) { return 42, nil }
	err = service.StartGameUnattended(ctx, "GIMI")
	if err == nil || err.Error() != "XXMI_GAME_RUNNING" || launches != 2 {
		t.Fatalf("retry with running game: err %v, launches %d", err, launches)
	}
}

func TestExternalGameExitBeforeWindow(t *testing.T) {
	for _, tc := range []struct {
		name        string
		seen        bool
		replacement time.Duration
		wantPID     int
		wantTime    time.Duration
	}{
		{"exited", true, 0, 0, 1100 * time.Millisecond},
		{"replacement", true, 900 * time.Millisecond, 84, 900 * time.Millisecond},
		{"late replacement", true, 2 * time.Second, 0, 1100 * time.Millisecond},
		{"slow start", false, 2 * time.Second, 84, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				find := func(context.Context, string) (int, error) {
					elapsed := time.Since(start)
					if tc.seen && elapsed == 0 {
						return 42, nil
					}
					if tc.replacement > 0 && elapsed >= tc.replacement {
						return 84, nil
					}
					return 0, nil
				}
				pid, err := waitForVisibleProcessWith(t.Context(), "Game.exe", time.Minute, 100*time.Millisecond,
					find, func(pid int) bool { return pid == 84 })
				if tc.wantPID == 0 {
					if !errors.Is(err, inject.ErrGameExited) {
						t.Fatalf("expected early exit, got pid %d, err %v", pid, err)
					}
				} else if pid != tc.wantPID || err != nil {
					t.Fatalf("want pid %d, got %d, err %v", tc.wantPID, pid, err)
				}
				if elapsed := time.Since(start); elapsed != tc.wantTime {
					t.Fatalf("waited %v, want %v", elapsed, tc.wantTime)
				}
			})
		})
	}
}

func TestExternalProcessReplacementDoesNotExtendDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const timeout = 350 * time.Millisecond
		start := time.Now()
		_, err := waitForVisibleProcessWith(t.Context(), "Game.exe", timeout, 100*time.Millisecond,
			func(context.Context, string) (int, error) {
				if time.Now().Equal(start) {
					return 42, nil
				}
				return 0, nil
			}, func(int) bool { return false })
		if err == nil || errors.Is(err, inject.ErrGameExited) || time.Since(start) != timeout {
			t.Fatalf("waited %v, error %v, want timeout at %v", time.Since(start), err, timeout)
		}
	})
}

func TestWaitForVisibleProcessHonorsContextCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := waitForVisibleProcessWith(
		ctx,
		"Game.exe",
		time.Second,
		time.Millisecond,
		func(context.Context, string) (int, error) { return 0, nil },
		func(int) bool { return false },
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("waitForVisibleProcessWith error = %v, want context.Canceled", err)
	}
}

func TestUnsafeModeSignatureSupportsXXMIKeyTypes(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecdsaKey, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	username := current.Username
	if index := strings.LastIndexAny(username, `\/`); index >= 0 {
		username = username[index+1:]
	}
	digest := sha256.Sum256([]byte(username))

	for _, test := range []struct {
		name string
		key  crypto.Signer
	}{
		{name: "RSA", key: rsaKey},
		{name: "ECDSA P-384", key: ecdsaKey},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			security := filepath.Join(root, "Resources", "Security")
			if err := os.MkdirAll(security, 0o700); err != nil {
				t.Fatal(err)
			}
			der, err := x509.MarshalPKCS8PrivateKey(test.key)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(security, "private_key.der"),
				[]byte(base64.StdEncoding.EncodeToString(der)), 0o600); err != nil {
				t.Fatal(err)
			}

			encoded, err := unsafeModeSignature(root)
			if err != nil {
				t.Fatal(err)
			}
			signature, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				t.Fatal(err)
			}
			switch key := test.key.Public().(type) {
			case *rsa.PublicKey:
				if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature); err != nil {
					t.Fatal(err)
				}
			case *ecdsa.PublicKey:
				if !ecdsa.VerifyASN1(key, digest[:], signature) {
					t.Fatal("invalid ECDSA SHA-256 signature")
				}
			}
		})
	}
}
