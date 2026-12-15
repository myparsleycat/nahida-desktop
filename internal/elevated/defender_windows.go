package elevated

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/platform"
)

const OperationXXMIDLLExclusion = "xxmi.dll-exclusion"

// ErrDefenderUnavailable means no new exclusion remains from this attempt.
var ErrDefenderUnavailable = errors.New("DEFENDER_UNAVAILABLE")

const (
	defenderUnavailableExitCode = 0x800106ba
	defenderOperationTimeout    = 32 * time.Second
	defenderCleanupTimeout      = 20 * time.Second
	defenderResponseTimeout     = defenderOperationTimeout + defenderCleanupTimeout + helperShutdownGrace
	// An interrupted begin can roll back before the server retries pending removals on exit.
	defenderShutdownGrace = 2*defenderCleanupTimeout + helperShutdownGrace
)

type XXMIDLLExclusion struct {
	Package, Version, Staging, File string
	ImporterFolder                  string
}

type XXMIDLLExclusionOwnership struct {
	Final, Staging bool
}

type RecordXXMIDLLExclusion func(ownership XXMIDLLExclusionOwnership, confirmed bool) error

type XXMIDLLExclusionSettlement struct {
	Remaining XXMIDLLExclusionOwnership
	Retained  bool
}

// A nil settlement means the helper did not confirm the outcome.
type FinishXXMIDLLExclusion func(keep bool) (*XXMIDLLExclusionSettlement, error)

type xxmiExclusionRequest struct {
	Begin          *XXMIDLLExclusion
	RemovePending  *XXMIDLLExclusion
	Ownership      XXMIDLLExclusionOwnership
	RemoveCache    *XXMIDLLExclusion
	RemoveImporter string
	ID             int
	Apply          bool
	Keep           bool
}

type xxmiExclusionReply struct {
	ID        int
	Ownership XXMIDLLExclusionOwnership
}

type xxmiExclusionResult struct {
	Ownership  XXMIDLLExclusionOwnership
	Retained   bool
	RolledBack bool
	Failure    string
}

func (client *Client) BeginXXMIDLLExclusion(
	ctx context.Context, files XXMIDLLExclusion, record RecordXXMIDLLExclusion,
) (FinishXXMIDLLExclusion, error) {
	client.mu.Lock()
	generation := client.generation
	client.mu.Unlock()
	call := func(ctx context.Context, operation string, payload json.RawMessage) (json.RawMessage, error) {
		client.mu.Lock()
		defer client.mu.Unlock()
		if client.conn == nil || client.generation != generation {
			return nil, fmt.Errorf(
				"%w: XXMI Defender exclusion helper session ended",
				platform.ErrElevatedHelperRequired,
			)
		}
		return client.callLocked(ctx, operation, payload)
	}
	result, err := callDefender(ctx, call, xxmiExclusionRequest{Begin: &files}, defenderResponseTimeout)
	if err != nil {
		return nil, err
	}
	var reply xxmiExclusionReply
	if err := json.Unmarshal(result, &reply); err != nil {
		return nil, err
	}
	id := reply.ID
	finish := func(keep bool) (*XXMIDLLExclusionSettlement, error) {
		settled, err := settleDefenderExclusion(
			context.WithoutCancel(ctx),
			call,
			xxmiExclusionRequest{ID: id, Keep: keep},
		)
		if err != nil {
			return nil, err
		}
		return &XXMIDLLExclusionSettlement{Retained: settled.Retained, Remaining: settled.Ownership}, settled.err()
	}
	if err := record(reply.Ownership, false); err != nil {
		_, cleanupErr := finish(false)
		return nil, errors.Join(err, cleanupErr)
	}
	result, err = callDefender(ctx, call, xxmiExclusionRequest{ID: id, Apply: true}, defenderResponseTimeout)
	if err != nil {
		return nil, err
	}
	var applied xxmiExclusionResult
	if err := json.Unmarshal(result, &applied); err != nil {
		_, cleanupErr := finish(false)
		return nil, errors.Join(err, cleanupErr)
	}

	// An interrupted write can leave no acknowledgement. Keep the unconfirmed plan in that case.
	if applied.Failure != "" && !applied.RolledBack && applied.Ownership == (XXMIDLLExclusionOwnership{}) {
		return nil, errors.New(applied.Failure)
	}
	if err := record(applied.Ownership, true); err != nil {
		_, cleanupErr := finish(false)
		return nil, errors.Join(err, cleanupErr)
	}
	if applied.Failure != "" {
		if applied.RolledBack && applied.Ownership == (XXMIDLLExclusionOwnership{}) {
			return nil, fmt.Errorf("%w: %s", ErrDefenderUnavailable, applied.Failure)
		}
		return nil, errors.New(applied.Failure)
	}
	return finish, nil
}

func RemoveXXMIImporterExclusion(ctx context.Context, caller Caller, folder string) error {
	_, err := callDefender(ctx, caller.Call, xxmiExclusionRequest{RemoveImporter: folder},
		defenderOperationTimeout+helperShutdownGrace)
	return err
}

func RemoveXXMICacheExclusion(ctx context.Context, caller Caller, target XXMIDLLExclusion) error {
	_, err := callDefender(ctx, caller.Call, xxmiExclusionRequest{RemoveCache: &target},
		defenderOperationTimeout+helperShutdownGrace)
	return err
}

func RemovePendingXXMIDLLExclusion(
	ctx context.Context, caller Caller, target XXMIDLLExclusion, ownership XXMIDLLExclusionOwnership,
) (*XXMIDLLExclusionOwnership, error) {
	result, err := settleDefenderExclusion(
		ctx,
		caller.Call,
		xxmiExclusionRequest{RemovePending: &target, Ownership: ownership},
	)
	if err != nil {
		return nil, err
	}
	return &result.Ownership, result.err()
}

func settleDefenderExclusion(
	ctx context.Context,
	call func(context.Context, string, json.RawMessage) (json.RawMessage, error),
	request xxmiExclusionRequest,
) (xxmiExclusionResult, error) {
	data, err := callDefender(ctx, call, request, defenderOperationTimeout+helperShutdownGrace)
	if err != nil {
		return xxmiExclusionResult{}, err
	}
	var result xxmiExclusionResult
	err = json.Unmarshal(data, &result)
	return result, err
}

func (r xxmiExclusionResult) err() error {
	if r.Failure == "" {
		return nil
	}
	return errors.New(r.Failure)
}

func callDefender(ctx context.Context, call func(context.Context, string, json.RawMessage) (json.RawMessage, error),
	request xxmiExclusionRequest, timeout time.Duration,
) (
	json.RawMessage, error,
) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	payload, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	result, err := call(ctx, OperationXXMIDLLExclusion, payload)
	if remote, ok := errors.AsType[*remoteError](err); ok && remote.code == ErrDefenderUnavailable.Error() {
		return nil, fmt.Errorf("%w: elevated helper: %s", ErrDefenderUnavailable, remote.message)
	}
	return result, err
}

type xxmiExclusions struct {
	final, staging string
}

type xxmiExclusionTransaction struct {
	planned xxmiExclusions
	added   xxmiExclusions
	verify  xxmiExclusions
	applied bool
}

func NewXXMIDLLExclusionHandler() (Handler, func() error) {
	pending := make(map[int]*xxmiExclusionTransaction)
	var nextID int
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
			return json.Marshal(paths.settle(ctx, false))
		}
		if request.Begin == nil {
			transaction := pending[request.ID]
			if transaction == nil {
				return nil, errors.New("unknown XXMI Defender exclusion request")
			}
			if request.Apply {
				return transaction.apply(ctx)
			}
			result := transaction.added.settle(ctx, request.Keep)
			if result.Failure == "" {
				delete(pending, request.ID)
			}
			return json.Marshal(result)
		}

		final, staging, err := defenderExclusionPaths(peer, *request.Begin)
		if err != nil {
			return nil, err
		}
		cmd, err := defenderPreferenceCommand(ctx, final, staging, planDefenderExclusionsScript)
		if err != nil {
			return nil, err
		}
		planned, err := planDefenderExclusions(ctx, cmd, final, staging)
		if err != nil {
			return nil, err
		}
		nextID++
		transaction := &xxmiExclusionTransaction{
			planned: planned,
			verify:  xxmiExclusions{final: final, staging: staging},
		}
		pending[nextID] = transaction
		return json.Marshal(xxmiExclusionReply{ID: nextID, Ownership: planned.ownership()})
	}
	return handler, func() error {
		var err error
		ctx, cancel := context.WithTimeout(context.Background(), defenderCleanupTimeout)
		defer cancel()
		for _, transaction := range pending {
			err = errors.Join(err, transaction.added.remove(ctx))
		}
		return err
	}
}

func (p xxmiExclusions) ownership() XXMIDLLExclusionOwnership {
	return XXMIDLLExclusionOwnership{Final: p.final != "", Staging: p.staging != ""}
}

func (p *xxmiExclusions) settle(ctx context.Context, keep bool) xxmiExclusionResult {
	retained := keep && p.final != ""
	if retained {
		p.final = ""
	}
	err := p.removeOwned(ctx)
	result := xxmiExclusionResult{Retained: retained, Ownership: p.ownership()}
	if err != nil {
		result.Failure = err.Error()
	}
	return result
}

func (t *xxmiExclusionTransaction) apply(ctx context.Context) (json.RawMessage, error) {
	if t.applied {
		return nil, errors.New("XXMI Defender exclusion request was already applied")
	}
	t.applied = true
	var err error
	if t.planned.final != "" {
		t.added.final, err = addDefenderFileExclusion(ctx, t.planned.final)
	}
	if err == nil && t.planned.staging != "" {
		t.added.staging, err = addDefenderFileExclusion(ctx, t.planned.staging)
	}
	writesCompleted := err == nil
	if writesCompleted {
		err = verifyDefenderExclusions(ctx, t.verify)
	}
	if err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defenderCleanupTimeout)
		defer cancel()
		cleanupErr := t.added.removeOwned(cleanupCtx)
		return json.Marshal(xxmiExclusionResult{
			Ownership:  t.added.ownership(),
			RolledBack: writesCompleted && cleanupErr == nil,
			Failure:    errors.Join(err, cleanupErr).Error(),
		})
	}
	return json.Marshal(xxmiExclusionResult{Ownership: t.added.ownership()})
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

const planDefenderExclusionsScript = getDefenderExclusionPathsScript + `
if ($paths -notcontains $env:NAHIDA_DEFENDER_PATH -and
    $paths -notcontains ($env:NAHIDA_DEFENDER_PATH + '\:{PathType:file}')) { 'final' }
if ($env:NAHIDA_DEFENDER_ENTRY -and $paths -notcontains $env:NAHIDA_DEFENDER_ENTRY -and
    $paths -notcontains ($env:NAHIDA_DEFENDER_ENTRY + '\:{PathType:file}')) { 'staging' }`

func planDefenderExclusions(ctx context.Context, cmd *exec.Cmd, final, staging string) (xxmiExclusions, error) {
	result, err := defenderPreferenceOutput(cmd)
	if err != nil {
		if ctx.Err() != nil {
			return xxmiExclusions{}, ctx.Err()
		}
		return xxmiExclusions{}, fmt.Errorf("%w: %w", ErrDefenderUnavailable, err)
	}
	var planned xxmiExclusions
	for line := range strings.Lines(result) {
		switch strings.TrimSpace(line) {
		case "final":
			planned.final = final
		case "staging":
			planned.staging = staging
		}
	}
	return planned, nil
}

func defenderExclusionPaths(peer Peer, request XXMIDLLExclusion) (string, string, error) {
	if request.ImporterFolder == "" {
		profile, err := defenderPeerProfile(peer)
		if err != nil {
			return "", "", err
		}
		return xxmiExclusionPaths(profile, request)
	}
	var token windows.Token
	if err := windows.OpenProcessToken(peer.process, windows.TOKEN_QUERY|windows.TOKEN_DUPLICATE, &token); err != nil {
		return "", "", err
	}
	defer func() { _ = token.Close() }()
	final, staging, err := xxmiImporterExclusionPaths(request)
	if err != nil {
		return "", "", err
	}
	folder := filepath.Dir(final)
	resolved, err := platform.FinalPath(folder)
	if err != nil {
		return "", "", err
	}
	if !platform.SamePathFold(folder, resolved) {
		return "", "", errors.New("exclusion target crosses a redirected XXMI importer folder")
	}
	if err := checkDefenderImporterAccess(token, folder); err != nil {
		return "", "", err
	}
	for _, target := range []string{final, staging} {
		if target == "" {
			continue
		}
		attributes, err := windows.UTF16PtrFromString(target)
		if err != nil {
			return "", "", err
		}
		flags, err := windows.GetFileAttributes(attributes)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, windows.ERROR_VIRUS_INFECTED) ||
			errors.Is(err, windows.ERROR_VIRUS_DELETED) {
			if staging != "" {
				continue
			}
		}
		if err != nil {
			return "", "", err
		}
		if flags&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
			return "", "", errors.New("importer exclusion requires an ordinary file")
		}
	}
	return final, staging, nil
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

func checkDefenderImporterAccess(token windows.Token, folder string) error {
	name, err := windows.UTF16PtrFromString(folder)
	if err != nil {
		return err
	}
	var user windows.Token
	if err := windows.DuplicateTokenEx(
		token, windows.TOKEN_IMPERSONATE, nil, windows.SecurityImpersonation, windows.TokenImpersonation, &user,
	); err != nil {
		return err
	}
	defer func() { _ = user.Close() }()
	result := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		if err := windows.SetThreadToken(nil, user); err != nil {
			runtime.UnlockOSThread()
			result <- err
			return
		}
		handle, openErr := windows.CreateFile(name, windows.FILE_LIST_DIRECTORY|windows.FILE_WRITE_DATA,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		revertErr := windows.RevertToSelf()
		if revertErr == nil {
			runtime.UnlockOSThread()
		}
		if openErr != nil {
			result <- fmt.Errorf("check XXMI importer folder access: %w", errors.Join(openErr, revertErr))
			return
		}
		result <- errors.Join(revertErr, windows.CloseHandle(handle))
	}()
	return <-result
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

func xxmiExclusionPaths(profile string, request XXMIDLLExclusion) (final, staging string, err error) {
	final, staging, err = xxmiCacheExclusionPaths(profile, request)
	if err != nil {
		return "", "", err
	}
	finalDir := filepath.Dir(final)
	dirs := []string{finalDir}
	if staging != "" {
		dirs = append(dirs, filepath.Dir(staging))
	}
	for _, path := range dirs {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) && staging != "" && path == finalDir {
			continue
		}
		if err != nil {
			return "", "", err
		}
		if !info.IsDir() || defenderReparsePoint(info) {
			return "", "", errors.New("a Defender exclusion requires an ordinary XXMI cache directory")
		}
		dir, err := platform.FinalPath(path)
		if err != nil {
			return "", "", err
		}
		if !platform.SamePathFold(dir, path) {
			return "", "", errors.New("exclusion target crosses a redirected XXMI cache path")
		}
		target := filepath.Join(path, request.File)
		if info, err := os.Lstat(target); err == nil {
			if !info.Mode().IsRegular() || defenderReparsePoint(info) {
				return "", "", errors.New("exclusion target is not a regular file")
			}
		} else if staging == "" || !errors.Is(err, os.ErrNotExist) && !errors.Is(err, windows.ERROR_VIRUS_INFECTED) &&
			!errors.Is(err, windows.ERROR_VIRUS_DELETED) {
			return "", "", err
		}
	}
	return final, staging, nil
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

func defenderReparsePoint(info os.FileInfo) bool {
	stat, _ := info.Sys().(*syscall.Win32FileAttributeData)
	return stat == nil || stat.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func addDefenderFileExclusion(ctx context.Context, path string) (string, error) {
	entry := defenderFileEntry(path)
	script := `
$paths = (Get-MpPreference).ExclusionPath
if ($paths -contains $env:NAHIDA_DEFENDER_ENTRY -or $paths -contains $env:NAHIDA_DEFENDER_PATH) { exit 0 }
Add-MpPreference -ExclusionPath $env:NAHIDA_DEFENDER_ENTRY
'added'`
	result, err := runDefenderPreference(ctx, path, entry, script)
	for line := range strings.Lines(result) {
		if strings.TrimSpace(line) == "added" {
			return entry, err
		}
	}
	return "", err
}

func defenderFileEntry(path string) string { return path + `\:{PathType:file}` }

func verifyDefenderExclusions(ctx context.Context, paths xxmiExclusions) error {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows Defender`,
		registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return fmt.Errorf("locate Microsoft Defender: %w", err)
	}
	directory, _, err := key.GetStringValue("InstallLocation")
	closeErr := key.Close()
	if err := errors.Join(err, closeErr); err != nil {
		return fmt.Errorf("locate Microsoft Defender: %w", err)
	}
	if !filepath.IsAbs(directory) {
		return errors.New("invalid Microsoft Defender installation directory")
	}
	executable := filepath.Join(directory, "MpCmdRun.exe")
	return waitForDefenderExclusions(ctx, paths, func(ctx context.Context, path string) (bool, error) {
		cmd := exec.CommandContext(ctx, executable, "-CheckExclusion", "-Path", path)
		cmd.Dir = directory
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
		output, err := cmd.CombinedOutput()
		if err == nil {
			return true, nil
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return false, nil
		}
		return false, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output)))
	})
}

func waitForDefenderExclusions(
	ctx context.Context, paths xxmiExclusions, excluded func(context.Context, string) (bool, error),
) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

retry:
	for {
		for _, path := range []string{paths.final, paths.staging} {
			if path == "" {
				continue
			}
			active, err := excluded(ctx, path)
			if err != nil {
				return fmt.Errorf("check Microsoft Defender exclusion for %s: %w", path, err)
			}
			if active {
				continue
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("wait for Microsoft Defender to exclude %s: %w", path, ctx.Err())
			case <-ticker.C:
			}
			continue retry
		}
		return nil
	}
}

func (p xxmiExclusions) remove(ctx context.Context) error {
	return p.removeOwned(ctx)
}

const removeDefenderFileExclusionScript = getDefenderExclusionPathsScript + `
if ($paths -contains $env:NAHIDA_DEFENDER_ENTRY) {
    Remove-MpPreference -ExclusionPath $env:NAHIDA_DEFENDER_ENTRY
    if ((Get-MpPreference).ExclusionPath -contains $env:NAHIDA_DEFENDER_ENTRY) { throw 'Microsoft Defender did not remove the file exclusion.' }
}`

func (p *xxmiExclusions) removeOwned(ctx context.Context) error {
	var err error
	for _, entry := range []*string{&p.staging, &p.final} {
		if *entry != "" {
			_, removeErr := runDefenderPreference(ctx, "", *entry, removeDefenderFileExclusionScript)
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
		return result, fmt.Errorf("configure Microsoft Defender file exclusion: %w: %s", err, strings.TrimSpace(result))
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
