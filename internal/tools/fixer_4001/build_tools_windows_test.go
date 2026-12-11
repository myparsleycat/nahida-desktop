//go:build windows

package fixer4001

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nahida.live/desktop/internal/platform"
)

func TestRequirementsForRelease(t *testing.T) {
	t.Parallel()
	tests := []struct {
		provider string
		tag      string
		toolset  string
	}{
		{provider: "myparsleycat", tag: "v1.3.3-nhd.33", toolset: "v143"},
		{provider: "myparsleycat", tag: "v1.3.4-nhd.34", toolset: "v145"},
		{provider: "myparsleycat", tag: "v3.0.1", toolset: "v145"},
		{provider: "myparsleycat", tag: "v3.0.2"},
		{provider: "SpectrumQT", tag: "v1.4.6", toolset: "v143"},
		{provider: "SpectrumQT", tag: "v1.4.7"},
		{provider: "other", tag: "v1.4.6"},
	}
	for _, test := range tests {
		got := RequirementsForRelease(test.provider, test.tag)
		if got.Toolset != test.toolset {
			t.Errorf("%s %s toolset = %q, want %q", test.provider, test.tag, got.Toolset, test.toolset)
		}
	}
}

func TestD3DBuildPicksCompatibleToolsAndHonorsSavedPath(t *testing.T) {
	programFiles := t.TempDir()
	t.Setenv("ProgramFiles", programFiles)
	t.Setenv("ProgramFiles(x86)", t.TempDir())
	sdkDir := filepath.Join(t.TempDir(), "Windows SDK 한글!")
	ucrtDir := filepath.Join(t.TempDir(), "Universal CRT")
	t.Setenv("FIXER_TEST_SDK_DIR", sdkDir)
	t.Setenv("FIXER_TEST_UCRT_DIR", ucrtDir)
	t.Setenv("VCToolsVersion", "14.44.35207")
	t.Setenv("WindowsSDKVersion", "10.0.22621.0\\")
	header := filepath.Join(sdkDir, "Include", "10.0.26100.0", "um", "Windows.h")
	library := filepath.Join(sdkDir, "Lib", "10.0.26100.0", "um", "x64", "kernel32.lib")
	ucrtHeader := filepath.Join(ucrtDir, "Include", "10.0.22621.0", "ucrt", "crtdbg.h")
	ucrtStaticLibrary := filepath.Join(ucrtDir, "Lib", "10.0.22621.0", "ucrt", "x64", "libucrt.lib")
	ucrtImportLibrary := filepath.Join(ucrtDir, "Lib", "10.0.22621.0", "ucrt", "x64", "ucrt.lib")
	for _, path := range []string{header, library, ucrtHeader, ucrtStaticLibrary, ucrtImportLibrary} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	root := filepath.Join(programFiles, "Microsoft Visual Studio")
	older := writeVSDevCmd(t, filepath.Join(root, "2022", "BuildTools", "VC", "Auxiliary", "Build", vsDevCmdFileName))
	newer := writeVSDevCmd(t, filepath.Join(root, "18", "BuildTools", "VC", "Auxiliary", "Build", vsDevCmdFileName))
	for _, installation := range []struct {
		path, compiler, msbuild string
		offersV143              bool
	}{
		{path: older, compiler: "14.44.35207", msbuild: "17.14.60.43110"},
		{path: newer, compiler: "14.52.37025", msbuild: "18.12.3.55912", offersV143: true},
	} {
		batch := "@echo off\r\nset \"PATH=%~dp0;%PATH%\"\r\n" +
			"if defined VCToolsVersion exit /b 1\r\nif defined WindowsSDKVersion exit /b 1\r\n" +
			"set VCToolsVersion=" + installation.compiler + "\r\n" +
			"set \"WindowsSdkDir=%FIXER_TEST_SDK_DIR%\"\r\nset WindowsSDKVersion=10.0.26100.0\\\r\n" +
			"set \"UniversalCRTSdkDir=%FIXER_TEST_UCRT_DIR%\"\r\nset UCRTVersion=10.0.22621.0\r\n"
		if installation.offersV143 {
			batch += "if \"%*\"==\"-vcvars_ver=14.44\" set VCToolsVersion=14.44.35207\r\n"
		}
		if err := os.WriteFile(installation.path, []byte(batch), 0o600); err != nil {
			t.Fatal(err)
		}
		msbuild := "@echo off\r\nif \"%~1\"==\"/nologo\" goto version\r\n" +
			"> toolchain.txt echo %VCToolsVersion% %WindowsSDKVersion%\r\nexit /b 0\r\n" +
			":version\r\necho " + installation.msbuild + "\r\n"
		if err := os.WriteFile(
			filepath.Join(filepath.Dir(installation.path), "msbuild.cmd"),
			[]byte(msbuild),
			0o600,
		); err != nil {
			t.Fatal(err)
		}
	}

	ctx := t.Context()
	service := New()
	service.UseClient(openToolsTestDB(t))
	requirements := RequirementsForRelease("myparsleycat", "v1.3.4-nhd.34")
	env, err := service.locateD3DBuildEnvironment(ctx, requirements)
	if err != nil || !platform.SamePathFold(env.vcvarsPath, newer) || env.sdkVersion != "10.0.26100.0" {
		t.Fatalf("automatic selection = %q (SDK %q), %v, want VS 2026 with SDK 10.0.26100.0",
			env.vcvarsPath, env.sdkVersion, err)
	}
	t.Run("build with inherited tool versions", func(t *testing.T) {
		project := t.TempDir()
		if err := executeD3DBuild(t.Context(), env, project, ""); err != nil {
			t.Fatalf("build with the selected toolchain: %v", err)
		}
		toolchain, err := os.ReadFile(filepath.Join(project, "toolchain.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(toolchain)); got != `14.52.37025 10.0.26100.0\` {
			t.Fatalf("build used %q, want selected MSVC 14.52.37025 and Windows SDK 10.0.26100.0", got)
		}
	})

	if _, err := service.FourThousandOneFixerSetBuildToolsPath(ctx, older); err != nil {
		t.Fatal(err)
	}
	importer := t.TempDir()
	result := service.FourThousandOneFixerBuildDll(ctx, Fixer4001BuildInput{
		Provider: "myparsleycat", Version: "v1.3.4-nhd.34", ImporterPath: &importer,
	})
	state := service.FourThousandOneFixerGetState()
	if result.Success || state.Progress != "XXMI_ERR_BUILD_TOOLS_INCOMPATIBLE" {
		t.Fatalf("build with saved VS 2022 = %+v, progress %q", result, state.Progress)
	}

	requirements = RequirementsForRelease("SpectrumQT", "v1.4.6")
	env, err = service.locateD3DBuildEnvironment(ctx, requirements)
	if err != nil || !platform.SamePathFold(env.vcvarsPath, older) {
		t.Fatalf("v143 selection = %q, %v, want saved VS 2022", env.vcvarsPath, err)
	}
	if _, err := service.FourThousandOneFixerSetBuildToolsPath(ctx, newer); err != nil {
		t.Fatal(err)
	}
	env, err = service.locateD3DBuildEnvironment(ctx, requirements)
	if err != nil || !platform.SamePathFold(env.vcvarsPath, newer) || !env.useV143 {
		t.Fatalf("v143 selection = %q, %v, want v143 component in saved VS 2026", env.vcvarsPath, err)
	}

	required := RequirementsForRelease("myparsleycat", "v1.3.4-nhd.34")
	for _, path := range []string{library, ucrtHeader, ucrtStaticLibrary, ucrtImportLibrary} {
		t.Run("missing "+filepath.Base(path), func(t *testing.T) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Error(err)
				}
			})
			_, err := service.locateD3DBuildEnvironment(t.Context(), required)
			if !errors.Is(err, errIncompatibleBuildTools) {
				t.Fatalf("preflight with missing %s = %v, want incompatible build tools", filepath.Base(path), err)
			}
		})
	}
}
