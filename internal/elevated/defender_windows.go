package elevated

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/platform"
)

const OperationXXMIDLLExclusion = "xxmi.dll-exclusion"

var ErrDefenderUnavailable = errors.New("DEFENDER_UNAVAILABLE")

const (
	defenderUnavailableExitCode = 0x800106ba
	defenderOperationTimeout    = 32 * time.Second
	defenderShutdownGrace       = defenderOperationTimeout + helperShutdownGrace
)

type XXMIDLLExclusion struct {
	Package, Version, Staging, File string
	ImporterFolder                  string
}

type XXMIDLLExclusionOwnership struct {
	Final, Staging bool
}

type xxmiFolderExclusion struct {
	Path   string
	Remove bool
}

type xxmiExclusionRequest struct {
	Folder         *xxmiFolderExclusion
	RemovePending  *XXMIDLLExclusion
	Ownership      XXMIDLLExclusionOwnership
	RemoveCache    *XXMIDLLExclusion
	RemoveImporter string
}

type xxmiExclusionResult struct {
	Ownership XXMIDLLExclusionOwnership
	Failure   string
}

func AddXXMIFolderExclusion(ctx context.Context, caller Caller, folder string) (bool, error) {
	data, err := callDefender(ctx, caller, xxmiExclusionRequest{Folder: &xxmiFolderExclusion{Path: folder}})
	if err != nil {
		return false, err
	}
	var added bool
	err = json.Unmarshal(data, &added)
	return added, err
}

func RemoveXXMIFolderExclusion(ctx context.Context, caller Caller, folder string) error {
	_, err := callDefender(ctx, caller, xxmiExclusionRequest{Folder: &xxmiFolderExclusion{Path: folder, Remove: true}})
	return err
}

func RemoveXXMIImporterExclusion(ctx context.Context, caller Caller, folder string) error {
	_, err := callDefender(ctx, caller, xxmiExclusionRequest{RemoveImporter: folder})
	return err
}

func RemoveXXMICacheExclusion(ctx context.Context, caller Caller, target XXMIDLLExclusion) error {
	_, err := callDefender(ctx, caller, xxmiExclusionRequest{RemoveCache: &target})
	return err
}

func RemovePendingXXMIDLLExclusion(
	ctx context.Context, caller Caller, target XXMIDLLExclusion, ownership XXMIDLLExclusionOwnership,
) (*XXMIDLLExclusionOwnership, error) {
	data, err := callDefender(ctx, caller, xxmiExclusionRequest{RemovePending: &target, Ownership: ownership})
	if err != nil {
		return nil, err
	}
	var result xxmiExclusionResult
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	if result.Failure != "" {
		return &result.Ownership, errors.New(result.Failure)
	}
	return &result.Ownership, nil
}

func callDefender(ctx context.Context, caller Caller, request xxmiExclusionRequest) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, defenderShutdownGrace)
	defer cancel()
	payload, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	result, err := caller.Call(ctx, OperationXXMIDLLExclusion, payload)
	if remote, ok := errors.AsType[*remoteError](err); ok && remote.code == ErrDefenderUnavailable.Error() {
		return nil, fmt.Errorf("%w: elevated helper: %s", ErrDefenderUnavailable, remote.message)
	}
	return result, err
}

type xxmiExclusions struct {
	final, staging string
}

func XXMIDLLExclusionHandler() Handler {
	handler := Handler{
		Timeout: defenderOperationTimeout,
		Classify: func(err error) (string, string) {
			exited, ok := errors.AsType[*exec.ExitError](err)
			if errors.Is(err, ErrDefenderUnavailable) ||
				ok && uint32(exited.ExitCode()) == defenderUnavailableExitCode {
				return ErrDefenderUnavailable.Error(), err.Error()
			}
			return "", err.Error()
		},
	}
	handler.Run = func(ctx context.Context, peer Peer, raw json.RawMessage) (json.RawMessage, error) {
		var request xxmiExclusionRequest
		if err := json.Unmarshal(raw, &request); err != nil {
			return nil, err
		}
		if request.Folder != nil {
			profile, err := defenderPeerProfile(peer)
			if err != nil {
				return nil, err
			}
			target, err := xxmiDefenderFolder(profile, *request.Folder)
			if err != nil {
				return nil, err
			}
			if request.Folder.Remove {
				_, err := runDefenderPreference(ctx, "", target, removeDefenderExclusionScript)
				return nil, err
			}
			result, err := runDefenderPreference(ctx, "", target, addDefenderFolderExclusionScript)
			if err != nil {
				return nil, err
			}
			switch strings.TrimSpace(result) {
			case "added":
				return json.Marshal(true)
			case "present":
				return json.Marshal(false)
			default:
				return nil, errors.New("unexpected Microsoft Defender exclusion result")
			}
		}
		if request.RemoveCache != nil {
			profile, err := defenderPeerProfile(peer)
			if err != nil {
				return nil, err
			}
			final, err := xxmiCacheDLLPath(profile, *request.RemoveCache)
			if err != nil {
				return nil, err
			}
			return nil, (xxmiExclusions{final: defenderFileEntry(final)}).remove(ctx)
		}
		if request.RemoveImporter != "" {
			folder, err := defenderImporterFolder(request.RemoveImporter)
			if err != nil {
				return nil, err
			}
			return nil, (xxmiExclusions{final: defenderFileEntry(filepath.Join(folder, "d3d11.dll"))}).remove(ctx)
		}
		if request.RemovePending != nil {
			paths, err := defenderPendingRemovalPaths(peer, *request.RemovePending, request.Ownership)
			if err != nil {
				return nil, err
			}
			if paths.staging == "" {
				// A final-only retry has no partial ownership result on failure.
				if err := paths.remove(ctx); err != nil {
					return nil, err
				}
				return json.Marshal(xxmiExclusionResult{})
			}
			err = paths.removeOwned(ctx)
			result := xxmiExclusionResult{Ownership: paths.ownership()}
			if err != nil {
				result.Failure = err.Error()
			}
			return json.Marshal(result)
		}
		return nil, errors.New("unknown XXMI Defender cleanup request")
	}
	return handler
}

func (p xxmiExclusions) ownership() XXMIDLLExclusionOwnership {
	return XXMIDLLExclusionOwnership{Final: p.final != "", Staging: p.staging != ""}
}

const getDefenderExclusionPathsScript = `
try {
    $paths = (Get-MpPreference).ExclusionPath
} catch {
    if ($_.FullyQualifiedErrorId -like 'HRESULT 0x800106ba,*') {
        [Console]::Error.WriteLine($_.FullyQualifiedErrorId + ': ' + $_.ToString())
        exit 0x800106ba
    }
    throw
}
`

const addDefenderFolderExclusionScript = getDefenderExclusionPathsScript + `
if ($paths -contains $env:NAHIDA_DEFENDER_ENTRY) {
    [Console]::WriteLine('present')
} else {
    Add-MpPreference -ExclusionPath $env:NAHIDA_DEFENDER_ENTRY | Out-Null
    if ((Get-MpPreference).ExclusionPath -notcontains $env:NAHIDA_DEFENDER_ENTRY) {
        throw 'Microsoft Defender did not register the folder exclusion.'
    }
    [Console]::WriteLine('added')
}`

func xxmiDefenderFolder(profile string, request xxmiFolderExclusion) (string, error) {
	store, err := appdata.Locate(profile)
	if err != nil {
		return "", err
	}
	expected, err := store.Resolve(appdata.XXMIDir)
	if err != nil {
		return "", err
	}
	folder, err := defenderImporterFolder(request.Path)
	if err != nil || !platform.SamePathFold(folder, expected) {
		return "", errors.New("exclusion requires the current user's Nahida XXMI folder")
	}
	if request.Remove {
		return folder, nil
	}
	info, err := os.Stat(folder)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("XXMI exclusion target is not a directory")
	}
	resolved, err := platform.FinalPath(folder)
	if err != nil {
		return "", err
	}
	home, err := platform.FinalPath(profile)
	if err != nil {
		return "", err
	}
	if !platform.SamePathFold(resolved, filepath.Join(home, appdata.RootDirName, appdata.XXMIDir)) {
		return "", errors.New("XXMI exclusion target is redirected")
	}
	return folder, nil
}

func xxmiImporterExclusionPaths(request XXMIDLLExclusion) (string, string, error) {
	folder, err := defenderImporterFolder(request.ImporterFolder)
	if err != nil {
		return "", "", err
	}
	if request.File != "d3d11.dll" {
		return "", "", errors.New("invalid XXMI importer DLL exclusion target")
	}
	final := filepath.Join(folder, request.File)
	if request.Staging == "" {
		return final, "", nil
	}
	suffix, ok := strings.CutPrefix(request.Staging, ".nahida-write-")
	if !ok || len(suffix) != 32 || strings.Trim(suffix, "0123456789abcdef") != "" {
		return "", "", errors.New("invalid XXMI importer DLL exclusion target")
	}
	return final, filepath.Join(folder, request.Staging), nil
}

func defenderPendingRemovalPaths(
	peer Peer, request XXMIDLLExclusion, ownership XXMIDLLExclusionOwnership,
) (xxmiExclusions, error) {
	var final, staging string
	var err error
	if request.ImporterFolder != "" {
		final, staging, err = xxmiImporterExclusionPaths(request)
	} else {
		profile, profileErr := defenderPeerProfile(peer)
		if profileErr != nil {
			return xxmiExclusions{}, profileErr
		}
		final, staging, err = xxmiCacheExclusionPaths(profile, request)
	}
	if err != nil {
		return xxmiExclusions{}, err
	}
	var entries xxmiExclusions
	if ownership.Final {
		entries.final = defenderFileEntry(final)
	}
	if ownership.Staging && staging != "" {
		entries.staging = defenderFileEntry(staging)
	}
	return entries, nil
}

func defenderPeerProfile(peer Peer) (string, error) {
	var token windows.Token
	if err := windows.OpenProcessToken(peer.process, windows.TOKEN_QUERY, &token); err != nil {
		return "", err
	}
	defer func() { _ = token.Close() }()
	return token.GetUserProfileDirectory()
}

func defenderImporterFolder(folder string) (string, error) {
	volume := filepath.VolumeName(folder)
	if !filepath.IsAbs(folder) || len(volume) != 2 || strings.ContainsAny(folder[len(volume):], ":%*?{}") {
		return "", errors.New("exclusion requires a local, literal XXMI importer folder")
	}
	folder = filepath.Clean(folder)
	system, err := windows.GetWindowsDirectory()
	if err != nil {
		return "", err
	}
	if platform.SameOrChildPath(system, folder) || platform.SamePathFold(folder, volume+`\`) {
		return "", errors.New("exclusion requires a non-system XXMI importer folder")
	}
	return folder, nil
}

func xxmiCacheDLLPath(profile string, request XXMIDLLExclusion) (string, error) {
	if request.Package != "xxmi-libs" && request.Package != "xxmi-libs-myparsleycat" {
		return "", errors.New("unsupported package for a Defender exclusion")
	}
	fs := platform.NewFS()
	for _, name := range []string{request.Version, request.File} {
		if !fs.IsValidWindowsFilename(name) || platform.IsUnaddressableName(name) ||
			strings.ContainsAny(name, "%{}") {
			return "", errors.New("invalid XXMI Defender exclusion path component")
		}
	}
	if !strings.EqualFold(filepath.Ext(request.File), ".dll") {
		return "", errors.New("invalid XXMI Defender exclusion target")
	}
	store, err := appdata.Locate(profile)
	if err != nil {
		return "", err
	}
	parent, err := store.Resolve(filepath.Join(appdata.XXMIDir, "packages", request.Package))
	if err != nil {
		return "", err
	}
	if strings.ContainsAny(parent, "%*?{}") || len(filepath.VolumeName(parent)) != 2 {
		return "", errors.New("a Defender exclusion requires a local, literal XXMI cache path")
	}
	return filepath.Join(parent, request.Version, request.File), nil
}

func xxmiCacheExclusionPaths(profile string, request XXMIDLLExclusion) (string, string, error) {
	final, err := xxmiCacheDLLPath(profile, request)
	if err != nil {
		return "", "", err
	}
	if request.Staging == "" {
		return final, "", nil
	}
	suffix, ok := strings.CutPrefix(request.Staging, request.Version+".tmp-")
	if !ok || suffix == "" || strings.Trim(suffix, "0123456789") != "" {
		return "", "", errors.New("invalid XXMI Defender exclusion staging directory")
	}
	return final, filepath.Join(filepath.Dir(filepath.Dir(final)), request.Staging, request.File), nil
}

func defenderFileEntry(path string) string { return path + `\:{PathType:file}` }

func (p xxmiExclusions) remove(ctx context.Context) error {
	return p.removeOwned(ctx)
}

const removeDefenderExclusionScript = getDefenderExclusionPathsScript + `
if ($paths -contains $env:NAHIDA_DEFENDER_ENTRY) {
    Remove-MpPreference -ExclusionPath $env:NAHIDA_DEFENDER_ENTRY
    if ((Get-MpPreference).ExclusionPath -contains $env:NAHIDA_DEFENDER_ENTRY) { throw 'Microsoft Defender did not remove the path exclusion.' }
}`

func (p *xxmiExclusions) removeOwned(ctx context.Context) error {
	var err error
	for _, entry := range []*string{&p.staging, &p.final} {
		if *entry != "" {
			_, removeErr := runDefenderPreference(ctx, "", *entry, removeDefenderExclusionScript)
			if removeErr == nil {
				*entry = ""
			}
			err = errors.Join(err, removeErr)
		}
	}
	return err
}

func runDefenderPreference(ctx context.Context, path, entry, script string) (string, error) {
	cmd, err := defenderPreferenceCommand(ctx, path, entry, script)
	if err != nil {
		return "", err
	}
	return defenderPreferenceOutput(cmd)
}

func defenderPreferenceOutput(cmd *exec.Cmd) (string, error) {
	output, err := cmd.CombinedOutput()
	result := string(output)
	if err != nil {
		return result, fmt.Errorf("configure Microsoft Defender path exclusion: %w: %s", err, strings.TrimSpace(result))
	}
	return result, nil
}

func defenderPreferenceCommand(ctx context.Context, path, entry, script string) (*exec.Cmd, error) {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	powerShell := filepath.Join(system, "WindowsPowerShell", "v1.0")
	executable := filepath.Join(powerShell, "powershell.exe")
	module := filepath.Join(powerShell, "Modules", "Defender", "Defender.psd1")
	cmd := exec.CommandContext(ctx, executable, "-NoProfile", "-NonInteractive", "-Command", `
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)
$PSModuleAutoLoadingPreference = 'None'
Import-Module -Name $env:NAHIDA_DEFENDER_MODULE
`+script)
	cmd.Dir = system
	cmd.Env = append(os.Environ(),
		"NAHIDA_DEFENDER_MODULE="+module,
		"NAHIDA_DEFENDER_PATH="+path,
		"NAHIDA_DEFENDER_ENTRY="+entry,
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	return cmd, nil
}
