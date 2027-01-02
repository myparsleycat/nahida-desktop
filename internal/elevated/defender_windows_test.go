package elevated

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/platform"
)

func TestDefenderPreferencePowerShellLoadsModuleAndPreservesErrorText(t *testing.T) {
	t.Parallel()
	const fileName = "제외 확인.dll"
	path := filepath.Join(t.TempDir(), fileName)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd, err := defenderPreferenceCommand(
		t.Context(),
		path,
		`throw (Get-Item -LiteralPath $env:NAHIDA_DEFENDER_ENTRY).Name`,
	)
	if err != nil {
		t.Fatal(err)
	}
	module := filepath.Join(
		filepath.Dir(cmd.Path),
		"Modules",
		"Microsoft.PowerShell.Management",
		"Microsoft.PowerShell.Management.psd1",
	)
	cmd.Env = append(cmd.Env, "NAHIDA_DEFENDER_MODULE="+module)
	output, err := cmd.CombinedOutput()
	if _, exited := errors.AsType[*exec.ExitError](err); !exited || !strings.Contains(string(output), fileName) {
		t.Fatalf("PowerShell error = %v, output = %s, want the loaded module to return %q", err, output, fileName)
	}
}

func TestDefenderCleanupLimitsImporterDLLName(t *testing.T) {
	t.Parallel()
	folder, err := platform.FinalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	request := XXMIDLLExclusion{
		ImporterFolder: folder, Staging: ".nahida-write-" + strings.Repeat("a", 32), File: "d3d11.dll",
	}
	final, staging, err := xxmiImporterExclusionPaths(request)
	if err != nil || final != filepath.Join(folder, request.File) || staging != filepath.Join(folder, request.Staging) {
		t.Fatalf("final = %q, staging = %q, error = %v", final, staging, err)
	}
	unrelated := request
	unrelated.File = "other.dll"
	if _, _, err := xxmiImporterExclusionPaths(unrelated); err == nil {
		t.Error("accepted a different importer DLL")
	}
}

func TestXXMIDLLExclusionRejectsPathsOutsideTheVersionCache(t *testing.T) {
	t.Parallel()
	profile, err := platform.FinalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	request := XXMIDLLExclusion{
		Package: "xxmi-libs", Version: "1.2.3", Staging: "1.2.3.tmp-123", File: "d3d11.dll",
	}
	cache := filepath.Join(profile, appdata.RootDirName, appdata.XXMIDir, "packages", request.Package)
	if err := os.MkdirAll(filepath.Join(cache, request.Staging), 0o700); err != nil {
		t.Fatal(err)
	}
	final, staging, err := xxmiCacheExclusionPaths(profile, request)
	if err != nil || final != filepath.Join(cache, request.Version, request.File) ||
		staging != filepath.Join(cache, request.Staging, request.File) {
		t.Fatalf("final = %q, staging = %q, error = %v", final, staging, err)
	}
	for _, file := range []string{`..\d3d11.dll`, "*.dll", "%windir%.dll", "d3d11.dll:stream", "cmd.exe"} {
		requestWithFile := request
		requestWithFile.File = file
		if _, _, err := xxmiCacheExclusionPaths(profile, requestWithFile); err == nil {
			t.Errorf("accepted %q as a DLL exclusion", file)
		}
	}
}
