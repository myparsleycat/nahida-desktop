//go:build windows

package inject

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateLaunchSpecRejectsUnsafePathsAndHashMismatch(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, name := range []string{"game.exe", "d3d11.dll", "3dmloader.dll", "3DMigoto Loader.exe", "extra.dll"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	digest := sha256.Sum256([]byte("3dmloader.dll"))
	spec := LaunchSpec{
		Mode: ModeXXMI, ProcessName: "game.exe", StartExe: filepath.Join(root, "game.exe"),
		WorkDir: root, StartMethod: "Native", Priority: "Normal", InjectMode: "Hook", TimeoutSeconds: 30,
		ModuleDLL: filepath.Join(root, "d3d11.dll"),
		LoaderDLL: VerifiedFile{Path: filepath.Join(root, "3dmloader.dll"), SHA256: hex.EncodeToString(digest[:])},
	}
	if err := ValidateLaunchSpec(spec); err != nil {
		t.Fatal(err)
	}
	badHash := spec
	badHash.LoaderDLL.SHA256 = hex.EncodeToString(make([]byte, sha256.Size))
	if err := ValidateLaunchSpec(badHash); err == nil {
		t.Fatal("wrong loader hash accepted")
	}
	for _, path := range []string{`relative\d3d11.dll`, `\\server\share\d3d11.dll`} {
		badPath := spec
		badPath.ModuleDLL = path
		if err := ValidateLaunchSpec(badPath); err == nil {
			t.Fatalf("unsafe path %q accepted", path)
		}
	}
	legacy := spec
	legacy.Mode = ModeLegacy
	legacy.LegacyLoader = VerifiedFile{
		Path:   filepath.Join(root, "3DMigoto Loader.exe"),
		SHA256: fileHash(t, filepath.Join(root, "3DMigoto Loader.exe")),
	}
	legacy.ExtraDLLs = []string{filepath.Join(root, "extra.dll")}
	legacy.LoaderDLL = VerifiedFile{}
	if err := ValidateLaunchSpec(legacy); err == nil {
		t.Fatal("legacy extra DLLs were accepted without a verified injector")
	}
	legacy.LoaderDLL = spec.LoaderDLL
	if err := ValidateLaunchSpec(legacy); err != nil {
		t.Fatalf("verified legacy extra DLL injector was rejected: %v", err)
	}
	bypass := spec
	bypass.InjectMode = "Bypass"
	bypass.LoaderDLL = VerifiedFile{}
	if err := ValidateLaunchSpec(bypass); err != nil {
		t.Fatalf("XXMI bypass without an injector was rejected: %v", err)
	}
	bypass.Mode = ModeLegacy
	bypass.LegacyLoader = VerifiedFile{}
	if err := ValidateLaunchSpec(bypass); err != nil {
		t.Fatalf("legacy bypass without a loader was rejected: %v", err)
	}
	bypass.ExtraDLLs = []string{filepath.Join(root, "extra.dll")}
	if err := ValidateLaunchSpec(bypass); err == nil {
		t.Fatal("bypass extra DLL was accepted without a verified injector")
	}
	bypass.LoaderDLL = spec.LoaderDLL
	if err := ValidateLaunchSpec(bypass); err != nil {
		t.Fatalf("bypass extra DLL with verified injector was rejected: %v", err)
	}

	preload := bypass
	preload.ExtraDLLs, preload.LoaderDLL = nil, VerifiedFile{}
	preload.PreloadDLLs = []string{filepath.Join(root, "extra.dll")}
	if err := ValidateLaunchSpec(preload); err == nil {
		t.Fatal("bypass preload DLL was accepted without a verified injector")
	}
	preload.LoaderDLL = spec.LoaderDLL
	preload.PreloadDLLs = []string{filepath.Join(root, "missing.dll")}
	if err := ValidateLaunchSpec(preload); err == nil {
		t.Fatal("missing preload DLL was accepted")
	}
}

func TestValidateLaunchSpecLimitsReadyEvent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	spec := LaunchSpec{
		Mode: ModeXXMI, ProcessName: "game.exe", WorkDir: root, StartMethod: "Native", Priority: "Normal",
		InjectMode: "Bypass", TimeoutSeconds: 30, ReadyEvent: ReadyEventPrefix + "0123abcd",
	}

	// A bypass launch the caller starts needs neither a start executable nor the XXMI DLL.
	if err := ValidateLaunchSpec(spec); err != nil {
		t.Fatalf("caller-started launch was rejected: %v", err)
	}
	missing := spec
	missing.ModuleDLL = filepath.Join(root, "d3d11.dll")
	if err := ValidateLaunchSpec(missing); err == nil {
		t.Error("a named module DLL that does not exist was accepted")
	}
	injected := spec
	injected.InjectMode, injected.InjectionMethod = "Inject", "Native"
	if err := ValidateLaunchSpec(injected); err == nil {
		t.Error("an injecting launch was accepted without a module DLL")
	}

	for _, name := range []string{
		`Global\nahida-xxmi-launch-0123`, ReadyEventPrefix, ReadyEventPrefix + "ABCD",
		ReadyEventPrefix + `01\23`, "0123abcd",
	} {
		other := spec
		other.ReadyEvent = name
		if err := ValidateLaunchSpec(other); err == nil {
			t.Errorf("ready event %q was accepted", name)
		}
	}
	invalid := spec
	invalid.WaitID = strings.Repeat("a", 31) + `\`
	if err := ValidateLaunchSpec(invalid); err == nil {
		t.Error("wait ID containing a path separator was accepted")
	}
	for name, change := range map[string]func(*LaunchSpec){
		"custom command": func(s *LaunchSpec) { s.CustomLaunchCmd = "start game" },
		"manual start":   func(s *LaunchSpec) { s.StartMethod = "Manual" },
	} {
		combined := spec
		change(&combined)
		if err := ValidateLaunchSpec(combined); err == nil {
			t.Errorf("ready event was accepted together with a %s", name)
		}
	}
}

func TestValidateLaunchSpecAcceptsLinkedFolders(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	realGame := filepath.Join(root, "real-game")
	if err := os.Mkdir(realGame, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"game.exe", "d3d11.dll"} {
		if err := os.WriteFile(filepath.Join(realGame, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	game := filepath.Join(root, "game")
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", game, realGame).CombinedOutput(); err != nil {
		t.Skipf("junction creation unavailable: %v (%s)", err, output)
	}

	spec := LaunchSpec{
		Mode: ModeXXMI, ProcessName: "game.exe", StartExe: filepath.Join(game, "game.exe"),
		WorkDir: game, StartMethod: "Native", Priority: "Normal", InjectMode: "Bypass", TimeoutSeconds: 30,
		ModuleDLL: filepath.Join(game, "d3d11.dll"),
	}
	if err := ValidateLaunchSpec(spec); err != nil {
		t.Fatalf("game folder relocated with a junction was rejected: %v", err)
	}
}

func fileHash(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}
