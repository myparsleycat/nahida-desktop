//go:build windows

package fixer4001

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"nahida.live/desktop/internal/platform"
)

var errIncompatibleBuildTools = errors.New("no compatible Visual Studio build tools")

type d3dBuildEnvironment struct {
	vcvarsPath string
	sdkVersion string
	useV143    bool
	variables  []string
}

func (env d3dBuildEnvironment) vcvarsCommand() (string, error) {
	command, err := cmdQuotedLocalPath(env.vcvarsPath)
	if err != nil {
		return "", fmt.Errorf("quote vcvars path %q: %w", env.vcvarsPath, err)
	}
	if env.sdkVersion != "" {
		command += " " + env.sdkVersion
	}
	if env.useV143 {
		// VS 2026 provides the v143 toolset as the MSVC 14.44 component.
		command += " -vcvars_ver=14.44"
	}
	return command, nil
}

func (t *Service) locateD3DBuildEnvironment(
	ctx context.Context,
	required BuildRequirements,
) (d3dBuildEnvironment, error) {
	saved, err := t.FourThousandOneFixerGetBuildToolsPath(ctx)
	if err != nil {
		return d3dBuildEnvironment{}, err
	}
	if saved != "" && (!isLocalFilesystemPath(saved) || !regularFile(saved)) {
		return d3dBuildEnvironment{}, nil
	}
	if required.Toolset == "" {
		if saved == "" {
			saved = findVSDevCmd()
		}
		return d3dBuildEnvironment{vcvarsPath: saved}, nil
	}

	candidates := []string{saved}
	if saved == "" {
		candidates = installedVSDevCmds(ctx)
	}

	variables := append(os.Environ(), "VCToolsVersion=", "WindowsSDKVersion=", "WindowsSdkDir=",
		"UniversalCRTSdkDir=", "UCRTVersion=")
	var diagnostics []error
	for _, path := range candidates {
		env := d3dBuildEnvironment{vcvarsPath: path, sdkVersion: required.WindowsSDKVersion, variables: variables}
		err := env.check(ctx, required)
		if err == nil {
			return env, nil
		}
		diagnostics = append(diagnostics, err)
		if required.Toolset == "v143" && ctx.Err() == nil {
			env.useV143 = true
			err = env.check(ctx, required)
			if err == nil {
				return env, nil
			}
			diagnostics = append(diagnostics, err)
		}
		if ctx.Err() != nil {
			return d3dBuildEnvironment{}, ctx.Err()
		}
	}
	requirement := fmt.Errorf("%w for MSVC %s (MSVC %s+, MSBuild %s+, Windows SDK %s)",
		errIncompatibleBuildTools, required.Toolset, required.MinimumMSVC, required.MinimumMSBuild,
		cmp.Or(required.WindowsSDKVersion, "10.0"))
	return d3dBuildEnvironment{}, errors.Join(append([]error{requirement}, diagnostics...)...)
}

func installedVSDevCmds(ctx context.Context) []string {
	candidates := defaultVSDevCmds()
	vswhere := filepath.Join(defaultVSInstallRoots()[1], "Installer", "vswhere.exe")
	if !regularFile(vswhere) {
		return candidates
	}
	cmd := exec.CommandContext(ctx, vswhere, "-products", "*", "-format", "json", "-utf8")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	output, err := cmd.Output()
	if err != nil {
		return candidates
	}
	var installations []struct {
		Path string `json:"installationPath"`
	}
	if json.Unmarshal(output, &installations) != nil {
		return candidates
	}
	for _, installation := range installations {
		path := filepath.Join(installation.Path, "VC", "Auxiliary", "Build", vsDevCmdFileName)
		known := slices.ContainsFunc(candidates, func(candidate string) bool {
			return platform.SamePathFold(candidate, path)
		})
		if !known && isLocalFilesystemPath(path) && regularFile(path) {
			candidates = append(candidates, path)
		}
	}
	return candidates
}

func (env d3dBuildEnvironment) check(ctx context.Context, required BuildRequirements) error {
	vcvars, err := env.vcvarsCommand()
	if err != nil {
		return err
	}
	// vcvars can report the requested SDK version even when the SDK is absent.
	const sdkFiles = `cmd.exe /d /v:on /s /c "if defined WindowsSdkDir if defined WindowsSDKVersion ` +
		`if exist "!WindowsSdkDir!\Include\!WindowsSDKVersion!\um\Windows.h" ` +
		`if exist "!WindowsSdkDir!\Lib\!WindowsSDKVersion!\um\x64\kernel32.lib" echo WINDOWS_SDK_PRESENT & ` +
		`if defined UniversalCRTSdkDir if defined UCRTVersion ` +
		`if exist "!UniversalCRTSdkDir!\Include\!UCRTVersion!\ucrt\crtdbg.h" ` +
		`if exist "!UniversalCRTSdkDir!\Lib\!UCRTVersion!\ucrt\x64\libucrt.lib" ` +
		`if exist "!UniversalCRTSdkDir!\Lib\!UCRTVersion!\ucrt\x64\ucrt.lib" echo WINDOWS_UCRT_PRESENT"`
	cmd := cmdScript(
		ctx,
		vcvars+` & set VCToolsVersion & set WindowsSDKVersion & `+sdkFiles+` & msbuild /nologo /version`,
	)
	cmd.Env = env.variables
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("check %s: %w\n%s", vcvars, err, tailBuildOutput(string(output), 12))
	}
	var compiler, sdk, msbuild string
	var sdkPresent, ucrtPresent bool
	for line := range strings.SplitSeq(string(output), "\n") {
		line = strings.TrimSpace(line)
		switch name, value, _ := strings.Cut(line, "="); name {
		case "VCToolsVersion":
			compiler = strings.TrimSpace(value)
		case "WindowsSDKVersion":
			sdk = strings.TrimRight(strings.TrimSpace(value), `\/`)
		case "WINDOWS_SDK_PRESENT":
			sdkPresent = true
		case "WINDOWS_UCRT_PRESENT":
			ucrtPresent = true
		default:
			if toolVersion(line) != 0 {
				msbuild = line
			}
		}
	}
	compilerVersion := toolVersion(compiler)
	compilerMatches := compilerVersion >= toolVersion(required.MinimumMSVC) &&
		(required.Toolset != "v143" || compilerVersion < toolVersion("14.50"))
	sdkMatches := strings.HasPrefix(sdk, "10.0.") &&
		(required.WindowsSDKVersion == "" || sdk == required.WindowsSDKVersion)
	if compilerMatches && sdkMatches && toolVersion(msbuild) >= toolVersion(required.MinimumMSBuild) {
		if !sdkPresent {
			return fmt.Errorf("%s: Windows SDK %s is missing Windows.h or the x64 kernel32.lib", vcvars, sdk)
		}
		if !ucrtPresent {
			return fmt.Errorf("%s: Universal CRT is missing crtdbg.h, x64 libucrt.lib, or x64 ucrt.lib", vcvars)
		}
		return nil
	}
	return fmt.Errorf("%s selected MSVC %q, MSBuild %q and Windows SDK %q", vcvars, compiler, msbuild, sdk)
}

func toolVersion(version string) int {
	major, tail, _ := strings.Cut(version, ".")
	minor, _, _ := strings.Cut(tail, ".")
	majorNumber, majorErr := strconv.Atoi(major)
	minorNumber, minorErr := strconv.Atoi(minor)
	if majorErr != nil || minorErr != nil || majorNumber < 0 || minorNumber < 0 || minorNumber >= 100 {
		return 0
	}
	return majorNumber*100 + minorNumber
}
