package fixer4001

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/xxmi"
)

const (
	targetD3D11DLL           = "d3d11.dll"
	d3dBuildStatePrefix      = "mod_tools:d3d_build:"
	d3dBuildTempDirName      = "nahida-tools-d3d-build"
	diversifierBackupPre     = targetD3D11DLL + ".pepd-backup-"
	fixer4001Event           = "tools:4001FixerProgress"
	fixer4001VSDevCmdPathKey = "mod_tools:4001-fixer:vs-devcmd-path"
	vsDevCmdFileName         = "vcvars64.bat"
)

var (
	d3dBuildIDRE     = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	backupHashRE     = regexp.MustCompile(`^d3d11\.dll\.pepd-backup-([a-f0-9]{7})-\d+\.bak$`)
	vsDevCmdEditions = []string{"Community", "Professional", "Enterprise", "Insiders", "BuildTools"}
	vsDevCmdVersions = []string{"2025", "2022", "18", "17"}
)

type Fixer4001State struct {
	IsBuilding   bool    `json:"isBuilding"`
	ActiveTask   *string `json:"activeTask"`
	Progress     string  `json:"progress"`
	ErrorMessage string  `json:"errorMessage"`
}

type Fixer4001ProgressEvent struct {
	Task         *string `json:"task"`
	Code         string  `json:"code"`
	ErrorMessage string  `json:"errorMessage,omitempty"`
}

type Fixer4001BuildInput struct {
	Provider     string  `json:"provider"`
	Version      string  `json:"version"`
	ImporterKey  string  `json:"importerKey"`
	ImporterPath *string `json:"importerPath,omitempty"`
}

type Fixer4001ImporterInput struct {
	ImporterKey  string  `json:"importerKey"`
	ImporterPath *string `json:"importerPath,omitempty"`
}

type Fixer4001PathInput struct {
	ImporterPath *string `json:"importerPath,omitempty"`
}

type Fixer4001Result struct {
	Success      bool    `json:"success"`
	ErrorMessage *string `json:"errorMessage,omitempty"`
	BackupPath   *string `json:"backupPath,omitempty"`
}

type Fixer4001BuildToolsResult struct {
	Found bool   `json:"found"`
	Path  string `json:"path"`
}

type DiversificationState struct {
	HasBackup  bool    `json:"hasBackup"`
	BackupPath *string `json:"backupPath"`
}

type PEDiversificationReport struct {
	DiscoveredRegions int                  `json:"discovered_regions"`
	ModifiedRegions   int                  `json:"modified_regions"`
	InputSHA256       string               `json:"input_sha256"`
	OutputSHA256      *string              `json:"output_sha256"`
	Patches           []PEDiversifierPatch `json:"patches"`
}

type PEDiversifierPatch struct {
	CandidateID int `json:"candidate_id"`
}

type ImporterWriteAccess struct {
	Writable          bool                   `json:"writable"`
	Locked            bool                   `json:"locked"`
	RequiresElevation bool                   `json:"requiresElevation"`
	Processes         []platform.ProcessInfo `json:"processes"`
}

func (t *Service) FourThousandOneFixerGetState() Fixer4001State {
	t.fixerMu.Lock()
	defer t.fixerMu.Unlock()
	var active *string
	if !IsTerminalProgressCode(t.fixerProgress) {
		active = cloneStringPointer(t.fixerTask)
	}
	return Fixer4001State{
		IsBuilding: active != nil, ActiveTask: active,
		Progress: t.fixerProgress, ErrorMessage: t.fixerError,
	}
}

func (t *Service) FourThousandOneFixerGetProviderReleases(ctx context.Context, provider string) ([]string, error) {
	return t.get4001ProviderReleases(ctx, provider, false)
}

func (t *Service) get4001ProviderReleases(ctx context.Context, provider string, refresh bool) ([]string, error) {
	ctx = infra.WithGitHubOperation(ctx, "4001-fixer-releases")
	repo := libsRepo(provider)
	if repo.Validate() != nil {
		return nil, errors.New("invalid GitHub provider")
	}
	versions, err := t.github.ReleaseTags(ctx, repo, refresh)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch XXMI libs releases for %s: %w", repo.Owner, err)
	}
	return versions, nil
}

// libsRepoNames lists the providers whose fork is not named after the upstream package.
var libsRepoNames = map[string]string{"myparsleycat": "XXMI-Libs-Package-Forked"}

// libsRepo is the XXMI-Libs-Package fork published by provider.
func libsRepo(provider string) github.Repo {
	owner := strings.TrimSpace(provider)
	name, ok := libsRepoNames[strings.ToLower(owner)]
	if !ok {
		name = "XXMI-Libs-Package"
	}
	return github.Repo{Owner: owner, Name: name}
}

func (t *Service) FourThousandOneFixerUpdateReleases(ctx context.Context) error {
	_, err := t.get4001ProviderReleases(ctx, "SpectrumQT", true)
	return err
}

func (t *Service) FourThousandOneFixerGetBuildToolsPath(ctx context.Context) (string, error) {
	value, err := t.getAppState(ctx, fixer4001VSDevCmdPathKey)
	if err != nil || value == nil {
		return "", err
	}
	return strings.TrimSpace(*value), nil
}

func (t *Service) FourThousandOneFixerSetBuildToolsPath(
	ctx context.Context,
	path string,
) (Fixer4001BuildToolsResult, error) {
	resolved := resolveVSDevCmd(path)
	if resolved == "" {
		return Fixer4001BuildToolsResult{}, nil
	}
	if err := t.setAppState(ctx, fixer4001VSDevCmdPathKey, resolved); err != nil {
		return Fixer4001BuildToolsResult{}, err
	}
	return Fixer4001BuildToolsResult{Found: true, Path: resolved}, nil
}

func (t *Service) FourThousandOneFixerClearBuildToolsPath(ctx context.Context) error {
	return t.deleteAppState(ctx, fixer4001VSDevCmdPathKey)
}

func (t *Service) FourThousandOneFixerGetDiversificationState(input Fixer4001PathInput) (DiversificationState, error) {
	path, ok := existingImporterPath(input.ImporterPath)
	if !ok {
		return DiversificationState{}, nil
	}
	backup, err := t.findDiversifierBackup(path)
	if err != nil {
		return DiversificationState{}, err
	}
	return DiversificationState{HasBackup: backup != nil, BackupPath: backup}, nil
}

func (t *Service) FourThousandOneFixerCheckImporterWriteAccess(input Fixer4001PathInput) ImporterWriteAccess {
	path, ok := existingImporterPath(input.ImporterPath)
	if !ok {
		return ImporterWriteAccess{Processes: []platform.ProcessInfo{}}
	}
	access := t.fs.GetFileWriteAccess(filepath.Join(path, targetD3D11DLL), path)
	return ImporterWriteAccess{
		Writable: access.Writable, Locked: access.Locked,
		RequiresElevation: !access.Writable && !access.Locked, Processes: access.Processes,
	}
}

func (t *Service) FourThousandOneFixerBuildDll(
	ctx context.Context,
	input Fixer4001BuildInput,
) (result Fixer4001Result) {
	if !t.begin4001Task("build-dll") {
		return result
	}
	defer t.end4001Task()
	t.update4001Progress("XXMI_INIT", "")
	importerPath, ok := existingImporterPath(input.ImporterPath)
	if !ok {
		t.update4001Progress("XXMI_ERR_GIMI_NOT_FOUND", "")
		return result
	}
	importerKey, err := t.ensureXXMIMode(ctx, input.ImporterKey, importerPath)
	if err != nil {
		return t.failed4001(xxmiModeFailureCode(err, "XXMI_ERR_BUILD_FAILED"), err)
	}
	finalDestination := filepath.Join(importerPath, targetD3D11DLL)
	access := t.fs.GetFileWriteAccess(finalDestination, importerPath)
	if access.Locked {
		return t.failed4001("XXMI_ERR_DLL_IN_USE", errors.New(t.fs.FormatProcessList(access.Processes)))
	}
	useElevated := !access.Writable
	lease := elevated.NewFileLease(t.elevated)
	defer lease.Release()

	if libsRepo(input.Provider).Validate() != nil || strings.TrimSpace(input.Version) == "" {
		return t.failed4001("XXMI_ERR_BUILD_FAILED", errors.New("invalid provider or version"))
	}
	t.update4001Progress("XXMI_FIND_VS", "")
	environment, err := t.locateD3DBuildEnvironment(ctx, RequirementsForRelease(input.Provider, input.Version))
	if err != nil {
		code := "XXMI_ERR_BUILD_FAILED"
		if errors.Is(err, errIncompatibleBuildTools) {
			code = "XXMI_ERR_BUILD_TOOLS_INCOMPATIBLE"
		}
		return t.failed4001(code, infra.AnnotateError(err, infra.Diagnostic{
			Operation: "4001Fixer", Stage: "select-build-tools",
			Fields: map[string]any{"provider": input.Provider, "version": input.Version},
		}))
	}
	if environment.vcvarsPath == "" {
		t.update4001Progress("XXMI_ERR_VS_NOT_FOUND", "")
		return result
	}
	gitPath, bundledGit, err := t.resolveBuildGit(ctx, pinnedMinGit)
	if err != nil {
		return t.failed4001("XXMI_ERR_BUILD_FAILED", err)
	}
	buildID := newID()
	tempDir := filepath.Join(os.TempDir(), d3dBuildTempDirName, buildID)
	defer func() {
		t.reportCleanup(os.RemoveAll(tempDir), "FourThousandOneFixerBuildDll")
		if client, clientErr := t.requireClient(); clientErr == nil {
			_ = client.AppState.Delete(context.Background(), d3dBuildStatePrefix+buildID)
		}
	}()
	if err := t.trackD3DBuild(ctx, buildID, tempDir); err != nil {
		return t.failed4001("XXMI_ERR_BUILD_FAILED", err)
	}
	if err := os.MkdirAll(tempDir, 0o700); err != nil {
		return t.failed4001("XXMI_ERR_BUILD_FAILED", err)
	}
	projectPath, err := t.prepareD3DSource(ctx, gitPath, tempDir, input.Provider, input.Version)
	if err != nil {
		return t.failed4001("XXMI_ERR_BUILD_FAILED", err)
	}
	t.update4001Progress("XXMI_BUILDING", "")
	pathGit := ""
	if bundledGit {
		pathGit = gitPath
	}
	if err := executeD3DBuild(ctx, environment, projectPath, pathGit); err != nil {
		return t.failed4001Build(err)
	}
	builtDLL := filepath.Join(projectPath, "x64", "Release", targetD3D11DLL)
	if _, err := os.Stat(builtDLL); err != nil {
		t.update4001Progress("XXMI_ERR_DLL_NOT_FOUND", "")
		return result
	}

	release, importerKey, err := t.hold4001Importer(ctx, importerKey, importerPath)
	if err != nil {
		return t.failed4001(xxmiModeFailureCode(err, "XXMI_ERR_BUILD_FAILED"), err)
	}
	defer release()
	previous := ""
	if regularFile(finalDestination) {
		previous = filepath.Join(tempDir, "previous-"+targetD3D11DLL)
		if err := copyFileOverwrite(finalDestination, previous); err != nil {
			return t.failed4001("XXMI_ERR_BUILD_FAILED", err)
		}
	}
	if err := installFileCopies(
		ctx, lease, []fileCopy{{Source: builtDLL, Target: finalDestination}}, useElevated,
	); err != nil {
		// A helper request that failed in transit may still have replaced the DLL.
		builtHash, builtErr := hashFile(builtDLL)
		if hash, hashErr := hashFile(finalDestination); builtErr == nil && hashErr == nil && hash == builtHash {
			t.reportCleanup(
				restore4001DLL(ctx, lease, finalDestination, previous, useElevated),
				"FourThousandOneFixerBuildDll",
			)
		}
		return t.failed4001Install(err, finalDestination, "XXMI_ERR_BUILD_FAILED")
	}
	if err := t.adoptUserRuntime(ctx, importerKey, importerPath); err != nil {
		_, err = t.rollback4001Install(ctx, lease, err, finalDestination, previous, useElevated)
		return t.failed4001(xxmiModeFailureCode(err, "XXMI_ERR_BUILD_FAILED"), err)
	}
	t.removeDiversifierBackups(ctx, lease, importerPath, useElevated)
	t.update4001Progress("XXMI_BUILD_SUCCESS", "")
	return Fixer4001Result{Success: true}
}

func (t *Service) FourThousandOneFixerDiversifyDllPadding(
	ctx context.Context,
	input Fixer4001ImporterInput,
) (result Fixer4001Result) {
	if !t.begin4001Task("diversify-dll") {
		return result
	}
	defer t.end4001Task()
	t.update4001Progress("XXMI_OBFUSCATE_INIT", "")
	importerPath, ok := existingImporterPath(input.ImporterPath)
	if !ok {
		t.update4001Progress("XXMI_ERR_GIMI_NOT_FOUND", "")
		return result
	}
	backup, err := t.findDiversifierBackup(importerPath)
	if err != nil {
		return t.failed4001("XXMI_ERR_OBFUSCATE_FAILED", err)
	}
	if backup != nil {
		t.update4001Progress("XXMI_OBFUSCATE_BACKUP_EXISTS", "")
		return Fixer4001Result{BackupPath: backup}
	}
	target := filepath.Join(importerPath, targetD3D11DLL)
	if !regularFile(target) {
		t.update4001Progress("XXMI_ERR_DLL_NOT_FOUND", "")
		return result
	}
	importerKey, err := t.ensureXXMIMode(ctx, input.ImporterKey, importerPath)
	if err != nil {
		return t.failed4001(xxmiModeFailureCode(err, "XXMI_ERR_OBFUSCATE_FAILED"), err)
	}
	access := t.fs.GetFileWriteAccess(target, importerPath)
	if access.Locked {
		return t.failed4001("XXMI_ERR_DLL_IN_USE", errors.New(t.fs.FormatProcessList(access.Processes)))
	}
	useElevated := !access.Writable
	lease := elevated.NewFileLease(t.elevated)
	defer lease.Release()
	tempRoot := filepath.Join(os.TempDir(), d3dBuildTempDirName)
	if err := os.MkdirAll(tempRoot, 0o700); err != nil {
		return t.failed4001("XXMI_ERR_OBFUSCATE_FAILED", err)
	}
	tempFile, err := os.CreateTemp(tempRoot, targetD3D11DLL+".*.nahida-diversified.tmp")
	if err != nil {
		return t.failed4001("XXMI_ERR_OBFUSCATE_FAILED", err)
	}
	tempPath := tempFile.Name()
	if err := tempFile.Close(); err != nil {
		t.reportCleanup(os.Remove(tempPath), "FourThousandOneFixerDiversifyDllPadding")
		return t.failed4001("XXMI_ERR_OBFUSCATE_FAILED", err)
	}
	t.reportCleanup(os.Remove(tempPath), "FourThousandOneFixerDiversifyDllPadding")
	defer func() { t.reportCleanup(os.Remove(tempPath), "FourThousandOneFixerDiversifyDllPadding") }()
	t.update4001Progress("XXMI_OBFUSCATING", "")
	report, err := t.runPEDiversifier(ctx, target, tempPath)
	if err != nil {
		return t.failed4001("XXMI_ERR_OBFUSCATE_FAILED", err)
	}
	currentHash, err := hashFile(target)
	if err != nil {
		return t.failed4001("XXMI_ERR_OBFUSCATE_FAILED", err)
	}
	diversifiedHash, err := hashFile(tempPath)
	if err != nil && report.DiscoveredRegions > 0 {
		return t.failed4001("XXMI_ERR_OBFUSCATE_FAILED", err)
	}
	if report.InputSHA256 != "" && !strings.EqualFold(report.InputSHA256, currentHash) {
		return t.failed4001("XXMI_ERR_OBFUSCATE_FAILED", errors.New("PE padding diversifier input hash mismatch"))
	}
	if report.OutputSHA256 != nil && diversifiedHash != "" &&
		!strings.EqualFold(*report.OutputSHA256, diversifiedHash) {
		return t.failed4001("XXMI_ERR_OBFUSCATE_FAILED", errors.New("PE padding diversifier output hash mismatch"))
	}
	if report.DiscoveredRegions == 0 {
		t.update4001Progress("XXMI_ERR_OBFUSCATE_NO_CANDIDATES", "")
		return result
	}
	if len(report.Patches) == 0 {
		message := fmt.Sprintf("Found %d JMP-rel8 candidate(s), but none were safe to patch.", report.DiscoveredRegions)
		return t.failed4001("XXMI_ERR_OBFUSCATE_NO_CANDIDATES", errors.New(message))
	}
	hashAfter := ""
	if report.OutputSHA256 != nil {
		hashAfter = *report.OutputSHA256
	} else {
		hashAfter = diversifiedHash
	}
	if report.ModifiedRegions == 0 || strings.EqualFold(report.InputSHA256, hashAfter) {
		t.update4001Progress("XXMI_OBFUSCATE_ALREADY_APPLIED", "")
		return result
	}

	release, importerKey, err := t.hold4001Importer(ctx, importerKey, importerPath)
	if err != nil {
		return t.failed4001(xxmiModeFailureCode(err, "XXMI_ERR_OBFUSCATE_FAILED"), err)
	}
	defer release()
	if hash, err := hashFile(target); err != nil || !strings.EqualFold(hash, currentHash) {
		changed := errors.New("d3d11.dll changed during padding diversification")
		return t.failed4001("XXMI_ERR_OBFUSCATE_FAILED", errors.Join(changed, err))
	}
	// No backup matched this unchanged DLL at the start, so every backup left in the folder is stale.
	t.removeDiversifierBackups(ctx, lease, importerPath, useElevated)

	hashPrefix := diversifiedHash[:min(7, len(diversifiedHash))]
	backupPath := filepath.Join(
		importerPath,
		fmt.Sprintf("%s%s-%d.bak", diversifierBackupPre, hashPrefix, time.Now().Unix()),
	)
	if err := installFileCopies(
		ctx,
		lease,
		[]fileCopy{{Source: target, Target: backupPath}, {Source: tempPath, Target: target}},
		useElevated,
	); err != nil {
		// A helper request that failed in transit may still have replaced the DLL, and the backup
		// is then the only copy of the original.
		if hash, hashErr := hashFile(target); hashErr == nil && strings.EqualFold(hash, currentHash) {
			_ = removeFilePaths(context.WithoutCancel(ctx), lease, []string{backupPath}, useElevated)
		}
		return t.failed4001Install(err, target, "XXMI_ERR_OBFUSCATE_FAILED")
	}
	if err := t.adoptUserRuntime(ctx, importerKey, importerPath); err != nil {
		restored, err := t.rollback4001Install(ctx, lease, err, target, backupPath, useElevated)
		failed := t.failed4001(xxmiModeFailureCode(err, "XXMI_ERR_OBFUSCATE_FAILED"), err)
		if !restored {
			// The diversified DLL stayed in place, so its backup is what the user restores from.
			failed.BackupPath = lo.ToPtr(backupPath)
			return failed
		}
		t.reportCleanup(
			removeFilePaths(context.WithoutCancel(ctx), lease, []string{backupPath}, useElevated),
			"FourThousandOneFixerDiversifyDllPadding",
		)
		return failed
	}
	t.update4001Progress("XXMI_OBFUSCATE_SUCCESS", "")
	t.log.Info(
		fmt.Sprintf(
			"Successfully diversified padding in %s; backup=%s; candidates=%d; mutations=%d; hashBefore=%s; hashAfter=%s",
			target,
			backupPath,
			report.DiscoveredRegions,
			report.ModifiedRegions,
			report.InputSHA256,
			hashAfter,
		),
		"4001Fixer:diversifyD3D11DllPadding",
	)
	return Fixer4001Result{Success: true, BackupPath: lo.ToPtr(backupPath)}
}

func (t *Service) FourThousandOneFixerRestoreDiversifiedDll(
	ctx context.Context,
	input Fixer4001PathInput,
) (result Fixer4001Result) {
	if !t.begin4001Task("restore-dll") {
		return result
	}
	defer t.end4001Task()
	t.update4001Progress("XXMI_RESTORE_INIT", "")
	importerPath, ok := existingImporterPath(input.ImporterPath)
	if !ok {
		t.update4001Progress("XXMI_ERR_GIMI_NOT_FOUND", "")
		return result
	}
	backup, err := t.findDiversifierBackup(importerPath)
	if err != nil {
		return t.failed4001("XXMI_ERR_RESTORE_FAILED", err)
	}
	if backup == nil {
		t.update4001Progress("XXMI_ERR_RESTORE_BACKUP_NOT_FOUND", "")
		return result
	}
	importerKey, err := t.ensureXXMIMode(ctx, "", importerPath)
	if err != nil {
		return t.failed4001(xxmiModeFailureCode(err, "XXMI_ERR_RESTORE_FAILED"), err)
	}
	target := filepath.Join(importerPath, targetD3D11DLL)
	access := t.fs.GetFileWriteAccess(target, importerPath)
	if access.Locked {
		return t.failed4001("XXMI_ERR_DLL_IN_USE", errors.New(t.fs.FormatProcessList(access.Processes)))
	}
	lease := elevated.NewFileLease(t.elevated)
	defer lease.Release()
	release, _, err := t.hold4001Importer(ctx, importerKey, importerPath)
	if err != nil {
		return t.failed4001(xxmiModeFailureCode(err, "XXMI_ERR_RESTORE_FAILED"), err)
	}
	defer release()
	t.update4001Progress("XXMI_RESTORING", "")
	if err := installFileCopies(
		ctx, lease, []fileCopy{{Source: *backup, Target: target}}, !access.Writable,
	); err != nil {
		return t.failed4001Install(err, target, "XXMI_ERR_RESTORE_FAILED")
	}
	t.removeDiversifierBackups(ctx, lease, importerPath, !access.Writable)
	t.update4001Progress("XXMI_RESTORE_SUCCESS", "")
	return Fixer4001Result{Success: true, BackupPath: backup}
}

func (t *Service) begin4001Task(task string) bool {
	t.fixerMu.Lock()
	defer t.fixerMu.Unlock()
	if t.fixerTask != nil {
		return false
	}
	t.fixerTask = lo.ToPtr(task)
	t.fixerProgress, t.fixerError = "", ""
	return true
}

func (t *Service) end4001Task() {
	t.fixerMu.Lock()
	t.fixerTask = nil
	t.fixerMu.Unlock()
}

// IsTerminalProgressCode reports whether a progress code ends the task that reported it.
func IsTerminalProgressCode(code string) bool {
	return strings.Contains(code, "SUCCESS") || strings.Contains(code, "ALREADY") || strings.Contains(code, "ERR") ||
		code == "XXMI_OBFUSCATE_BACKUP_EXISTS"
}

func (t *Service) update4001Progress(code, errorMessage string) {
	t.fixerMu.Lock()
	t.fixerProgress = code
	t.fixerError = errorMessage
	task := cloneStringPointer(t.fixerTask)
	t.fixerMu.Unlock()
	t.emitEvent(fixer4001Event, Fixer4001ProgressEvent{Task: task, Code: code, ErrorMessage: errorMessage})
}

func (t *Service) failed4001(code string, err error) Fixer4001Result {
	message := ""
	if err != nil {
		message = err.Error()
		t.logError(err, "4001Fixer")
	}
	t.update4001Progress(code, message)
	return Fixer4001Result{ErrorMessage: lo.ToPtr(message)}
}

func (t *Service) failed4001Install(err error, target, fallbackCode string) Fixer4001Result {
	lock := t.fs.IsLockedPathError(err, target)
	if lock.IsLocked {
		return t.failed4001("XXMI_ERR_DLL_IN_USE", errors.New(t.fs.FormatProcessList(lock.Processes)))
	}
	var elevatedErr elevatedFileCopyError
	if errors.As(err, &elevatedErr) {
		return t.failed4001("XXMI_ERR_ELEVATION_FAILED", err)
	}
	return t.failed4001(fallbackCode, err)
}

func (t *Service) failed4001Build(err error) Fixer4001Result {
	t.logError(err, "4001Fixer")
	message := extractBuildErrorMessage(err)
	code := "XXMI_ERR_BUILD_FAILED"
	if isMissingSDKHeaderError(err) {
		code = "XXMI_ERR_SDK_NOT_FOUND"
	}
	t.update4001Progress(code, message)
	return Fixer4001Result{ErrorMessage: lo.ToPtr(message)}
}

// ensureXXMIMode rejects importer folders the built-in runtime does not manage and returns the importer key the
// folder belongs to, which is "" for a folder no enabled importer uses.
func (t *Service) ensureXXMIMode(ctx context.Context, importerKey, importerPath string) (string, error) {
	if t.xxmi == nil {
		return importerKey, nil
	}
	mode, err := t.xxmi.GetLauncherMode(ctx)
	if err != nil {
		return "", err
	}
	external := mode == xxmi.LauncherExternal
	if external {
		if err := t.xxmi.EnsureLauncherClosed(ctx); err != nil {
			return "", fmt.Errorf("%w: %w", errLauncherNotClosed, err)
		}
	}

	if importerKey == "" || external {
		importers, err := t.xxmi.GetEnabledImporters(ctx)
		if err != nil {
			return "", err
		}
		resolved := ""
		for _, importer := range importers {
			if platform.SamePathFold(importer.ImporterFolder, importerPath) &&
				(importerKey == "" || strings.EqualFold(importer.Key, importerKey)) {
				resolved = importer.Key
				break
			}
		}
		if external && importerKey != "" && resolved == "" {
			return "", fmt.Errorf("%w: %s at %s", errImporterNotConfigured, importerKey, importerPath)
		}
		importerKey = resolved
	}
	if importerKey == "" || external {
		return importerKey, nil
	}
	cfg, err := t.xxmi.GetImporterConfig(ctx, importerKey)
	if err != nil {
		return "", err
	}

	// The DLL is adopted into the importer's runtime manifest after it is written, so reject targets the
	// built-in runtime does not manage before touching the file.
	if !cfg.Enabled || !platform.SamePathFold(cfg.ImporterFolder, importerPath) {
		return "", fmt.Errorf("%w: %s at %s", errImporterNotConfigured, importerKey, importerPath)
	}
	if cfg.Mode == xxmi.RuntimeLegacy {
		return "", fmt.Errorf("%w: %s", errLegacyRuntime, importerKey)
	}
	return importerKey, nil
}

// hold4001Importer keeps the importer from launching while its d3d11.dll is replaced and adopted, and checks
// again that the importer still uses importerPath, since the settings may have changed during a long build. It
// returns the importer key the folder belongs to now, which the adoption must use.
func (t *Service) hold4001Importer(ctx context.Context, importerKey, importerPath string) (func(), string, error) {
	key, err := t.ensureXXMIMode(ctx, importerKey, importerPath)
	if err != nil {
		return nil, "", err
	}
	release := func() {}
	if t.xxmi != nil && key != "" {
		held, err := t.xxmi.HoldImporter(key)
		if err != nil {
			return nil, "", fmt.Errorf("%w: %w", errImporterBusy, err)
		}
		release = held
	}
	if _, err := t.ensureXXMIMode(ctx, key, importerPath); err != nil {
		release()
		return nil, "", err
	}
	return release, key, nil
}

// restore4001DLL puts previous back at target, or removes target when previous is "" because target did not exist
// before the install.
func restore4001DLL(
	ctx context.Context,
	lease *elevated.FileLease,
	target, previous string,
	useElevated bool,
) error {
	ctx = context.WithoutCancel(ctx)
	if previous == "" {
		return removeFilePaths(ctx, lease, []string{target}, useElevated)
	}
	return installFileCopies(ctx, lease, []fileCopy{{Source: previous, Target: target}}, useElevated)
}

// rollback4001Install restores target after the runtime refused the DLL just installed there. It reports whether
// target is back to its previous state and returns cause annotated with the outcome.
func (t *Service) rollback4001Install(
	ctx context.Context,
	lease *elevated.FileLease,
	cause error,
	target, previous string,
	useElevated bool,
) (bool, error) {
	err := restore4001DLL(ctx, lease, target, previous, useElevated)
	outcome := "restored"
	if err != nil {
		outcome = "failed"
	}
	cause = infra.AnnotateError(cause, infra.Diagnostic{
		Operation: "4001Fixer", Stage: "adopt-runtime",
		Fields: map[string]any{"target": target, "previous": previous, "rollback": outcome},
	})
	if err != nil {
		return false, infra.WithCause(cause, infra.AnnotateError(err, infra.Diagnostic{Stage: "rollback-dll"}))
	}
	return true, cause
}

var (
	errLauncherNotClosed     = errors.New("close XXMI Launcher")
	errImporterNotConfigured = errors.New("importer is not enabled in the built-in XXMI runtime")
	errLegacyRuntime         = errors.New("importer uses the legacy 3DMigoto runtime")
	errImporterBusy          = errors.New("another operation is using the importer")
)

func xxmiModeFailureCode(err error, fallback string) string {
	switch {
	case errors.Is(err, errLauncherNotClosed):
		return "XXMI_ERR_LAUNCHER_CLOSE_FAILED"
	case errors.Is(err, errImporterNotConfigured), errors.Is(err, xxmi.ErrImporterChanged):
		return "XXMI_ERR_IMPORTER_NOT_CONFIGURED"
	case errors.Is(err, errLegacyRuntime):
		return "XXMI_ERR_LEGACY_RUNTIME"
	case errors.Is(err, errImporterBusy):
		return "XXMI_ERR_IMPORTER_BUSY"
	default:
		return fallback
	}
}

func existingImporterPath(input *string) (string, bool) {
	if input == nil || strings.TrimSpace(*input) == "" {
		return "", false
	}
	path, err := filepath.Abs(strings.TrimSpace(*input))
	if err != nil {
		return "", false
	}
	info, err := os.Stat(path)
	return path, err == nil && info.IsDir()
}

func (t *Service) prepareD3DSource(ctx context.Context, gitPath, tempDir, provider, version string) (string, error) {
	repo := libsRepo(provider)
	if err := repo.Validate(); err != nil {
		return "", err
	}
	t.update4001Progress("XXMI_DOWNLOAD_REPO", "")
	projectPath := filepath.Join(tempDir, "source")
	if err := checkoutD3DSource(
		ctx,
		gitPath,
		t.proxyURL,
		"https://github.com/"+repo.String()+".git",
		strings.TrimSpace(version),
		projectPath,
	); err != nil {
		return "", err
	}
	t.update4001Progress("XXMI_EXTRACT_REPO", "")
	return findStereovisionProject(projectPath)
}

func findStereovisionProject(root string) (string, error) {
	var found string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && path != root {
			rel, _ := filepath.Rel(root, path)
			if strings.Count(rel, string(filepath.Separator)) > 3 {
				return filepath.SkipDir
			}
		}
		if !entry.IsDir() && strings.EqualFold(entry.Name(), "StereovisionHacks.sln") {
			found = filepath.Dir(path)
			return errProjectFound
		}
		return nil
	})
	if errors.Is(err, errProjectFound) {
		err = nil
	}
	if err != nil {
		return "", err
	}
	if found == "" {
		return "", errors.New("StereovisionHacks.sln not found in release archive")
	}
	return found, nil
}

var errProjectFound = errors.New("project found")

func findVSDevCmd() string {
	paths := defaultVSDevCmds()
	if len(paths) > 0 {
		return paths[0]
	}
	return ""
}

func defaultVSDevCmds() []string {
	var paths []string
	for _, root := range defaultVSInstallRoots() {
		for _, version := range vsDevCmdVersions {
			for _, edition := range vsDevCmdEditions {
				candidate := filepath.Join(root, version, edition, "VC", "Auxiliary", "Build", vsDevCmdFileName)
				if regularFile(candidate) {
					paths = append(paths, candidate)
				}
			}
		}
	}
	return paths
}

func defaultVSInstallRoots() []string {
	return []string{
		filepath.Join(envOr("ProgramFiles", `C:\Program Files`), "Microsoft Visual Studio"),
		filepath.Join(envOr("ProgramFiles(x86)", `C:\Program Files (x86)`), "Microsoft Visual Studio"),
	}
}

func resolveVSDevCmd(raw string) string {
	path := strings.TrimSpace(raw)
	if path == "" {
		return ""
	}
	if filepath.IsAbs(path) && !isLocalFilesystemPath(path) {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	if !isLocalFilesystemPath(abs) {
		return ""
	}
	info, err := os.Stat(abs)
	if err != nil {
		return ""
	}
	if info.Mode().IsRegular() {
		if strings.EqualFold(info.Name(), vsDevCmdFileName) {
			return abs
		}
		return ""
	}
	if !info.IsDir() {
		return ""
	}
	for _, candidate := range vsDevCmdCandidates(abs) {
		if regularFile(candidate) {
			return candidate
		}
	}
	return ""
}

func isLocalFilesystemPath(path string) bool {
	if path == "" {
		return false
	}
	volume := filepath.VolumeName(path)
	if volume == "" {
		return filepath.IsAbs(path)
	}
	// Drive-letter volumes only (e.g. "C:"). Reject UNC and \\?\ / \\.\ namespaces.
	return len(volume) == 2 && volume[1] == ':'
}

func vsDevCmdCandidates(root string) []string {
	candidates := []string{
		filepath.Join(root, vsDevCmdFileName),
		filepath.Join(root, "VC", "Auxiliary", "Build", vsDevCmdFileName),
	}
	for _, edition := range vsDevCmdEditions {
		candidates = append(candidates, filepath.Join(root, edition, "VC", "Auxiliary", "Build", vsDevCmdFileName))
	}
	for _, version := range vsDevCmdVersions {
		for _, edition := range vsDevCmdEditions {
			candidates = append(
				candidates,
				filepath.Join(root, version, edition, "VC", "Auxiliary", "Build", vsDevCmdFileName),
			)
		}
	}
	return candidates
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func (t *Service) trackD3DBuild(ctx context.Context, id, dir string) error {
	client, err := t.requireClient()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(map[string]string{"id": id, "tempDir": dir})
	if err != nil {
		return err
	}
	return client.AppState.Upsert(ctx, d3dBuildStatePrefix+id, string(raw), time.Now().UTC().Format(time.RFC3339Nano))
}

// CleanupStaleD3DBuilds removes only validated child directories of the fixed temp root.
func (t *Service) CleanupStaleD3DBuilds(ctx context.Context) error {
	client, err := t.requireClient()
	if err != nil {
		return err
	}
	states, err := client.AppState.ListByPrefix(ctx, d3dBuildStatePrefix)
	if err != nil {
		return err
	}
	root := filepath.Join(os.TempDir(), d3dBuildTempDirName)
	for _, state := range states {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		id := strings.TrimPrefix(state.Key, d3dBuildStatePrefix)
		if d3dBuildIDRE.MatchString(id) {
			t.reportCleanup(os.RemoveAll(filepath.Join(root, id)), "CleanupStaleD3DBuilds")
		}
		if err := client.AppState.Delete(ctx, state.Key); err != nil {
			return err
		}
	}
	return nil
}

// findDiversifierBackup returns the newest backup made from the current d3d11.dll, or the newest backup when that
// DLL cannot be read. It never removes anything: a backup that does not match yet may belong to a diversification
// that has not replaced the DLL.
func (t *Service) findDiversifierBackup(importerPath string) (*string, error) {
	entries, err := os.ReadDir(importerPath)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), diversifierBackupPre) &&
			strings.HasSuffix(entry.Name(), ".bak") {
			names = append(names, entry.Name())
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))

	// An unreadable DLL cannot be matched, so any well-formed backup is offered for restore.
	currentHash, hashErr := hashFile(filepath.Join(importerPath, targetD3D11DLL))
	hasCurrentHash := hashErr == nil
	var match *string
	for _, name := range names {
		parsed := backupHashRE.FindStringSubmatch(name)
		if parsed != nil && (!hasCurrentHash || strings.HasPrefix(currentHash, parsed[1])) {
			match = lo.ToPtr(filepath.Join(importerPath, name))
			break
		}
	}
	return match, nil
}

func (t *Service) removeDiversifierBackups(
	ctx context.Context,
	lease *elevated.FileLease,
	importerPath string,
	useElevated bool,
) {
	entries, err := os.ReadDir(importerPath)
	if err != nil {
		return
	}
	var paths []string
	for _, entry := range entries {
		// The elevated helper removes regular files only and stops at anything else, which would
		// leave the real backups behind it.
		if entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), diversifierBackupPre) &&
			strings.HasSuffix(entry.Name(), ".bak") {
			paths = append(paths, filepath.Join(importerPath, entry.Name()))
		}
	}
	if err := removeFilePaths(ctx, lease, paths, useElevated); err != nil {
		t.logError(err, "4001Fixer:removeBackups")
	}
}

func hashFile(path string) (string, error) {
	input, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = input.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, input); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func (t *Service) adoptUserRuntime(ctx context.Context, importerKey, importerPath string) error {
	if t.xxmi == nil || strings.TrimSpace(importerKey) == "" {
		return nil
	}
	t.update4001Progress("XXMI_ENABLE_UNSAFE_MODE", "")
	return t.xxmi.AdoptUserRuntime(ctx, importerKey, importerPath)
}
