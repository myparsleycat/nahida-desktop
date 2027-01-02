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
		"",
		`throw (Get-Item -LiteralPath $env:NAHIDA_DEFENDER_PATH).Name`,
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

func TestXXMIFolderExclusionMatchesCurrentUser(t *testing.T) {
	t.Parallel()
	profile := t.TempDir()
	store, err := appdata.Open(profile)
	if err != nil {
		t.Fatal(err)
	}
	folder, err := store.EnsureDir(appdata.XXMIDir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := xxmiDefenderFolder(profile, xxmiFolderExclusion{Path: folder})
	if err != nil || !platform.SamePathFold(folder, got) {
		t.Fatalf("target = %q, err = %v", got, err)
	}
	for _, path := range []string{store.Root(), profile, t.TempDir(), filepath.Join(folder, "packages"), folder + "*"} {
		if got, err := xxmiDefenderFolder(profile, xxmiFolderExclusion{Path: path}); err == nil {
			t.Errorf("unrelated path accepted as %q", got)
		}
	}
	if err := os.Remove(folder); err != nil {
		t.Fatal(err)
	}
	if _, err := xxmiDefenderFolder(profile, xxmiFolderExclusion{Path: folder, Remove: true}); err != nil {
		t.Fatalf("recorded exclusion could not be removed after the directory was deleted: %v", err)
	}
}

func TestDefenderFolderExclusionRequiresReadback(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, paths, add, want string
	}{
		{"new", "$null", "$script:paths = $ExclusionPath", "added"},
		{"preexisting", "$env:NAHIDA_DEFENDER_ENTRY", "throw 'unexpected write'", "present"},
		{"ignored by policy", "$null", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			script := "$script:paths = " + tc.paths + "\n" +
				"function Get-MpPreference { @{ExclusionPath = $script:paths} }\n" +
				"function Add-MpPreference([string]$ExclusionPath) { " + tc.add + " }\n" +
				addDefenderFolderExclusionScript
			cmd, err := defenderPreferenceCommand(t.Context(), "", t.TempDir(), script)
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
			got, err := defenderPreferenceOutput(cmd)
			if tc.want == "" {
				if err == nil || !strings.Contains(got, "did not register the folder exclusion") {
					t.Fatalf("unconfirmed exclusion reported success: %q, %v", got, err)
				}
			} else if err != nil || strings.TrimSpace(got) != tc.want {
				t.Fatalf("output = %q, want %q, error = %v", got, tc.want, err)
			}
		})
	}
}
