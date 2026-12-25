package wuwafixer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/samber/lo"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

const (
	wuwaConfigURL       = "https://raw.githubusercontent.com/Moonholder/Wuwa_Mod_Fixer/refs/heads/main/config.json"
	wuwaFixerDirName    = "wuwa-mod-fixer"
	wuwaCheckCooldown   = 2 * time.Minute
	wuwaAutoUpdateEvery = time.Hour

	wuwaLastCheckKey        = "github:wuwa-mod-fixer:last-check"
	wuwaInstalledVersionKey = "mod_tools:wuwa-mod-fixer:installed-version"
	wuwaBinaryPathKey       = "mod_tools:wuwa-mod-fixer:binary-path"
	wuwaLatestReleaseKey    = "mod_tools:wuwa-mod-fixer:latest-release"
	wuwaMaxDownloadSize     = 512 << 20
	wuwaMaxConfigSize       = 8 << 20
)

var (
	wuwaBackupRE        = regexp.MustCompile(`(?i)^(.*)_(\d{4}-\d{2}-\d{2} \d{2}-\d{2}-\d{2}(?:\.\d{3})?)\.BAK$`)
	wuwaBinaryRE        = regexp.MustCompile(`(?i)^Wuwa_Mod_Fixer_v.+\.exe$`)
	wuwaBinaryVersionRE = regexp.MustCompile(`(?i)^Wuwa_Mod_Fixer_(v[\d.]+)\.exe$`)

	wuwaRepo = github.Repo{Owner: "Moonholder", Name: "Wuwa_Mod_Fixer"}
)

type GitHubRateState = infra.GitHubRateState

type WuwaFixerOptions struct {
	ExpectedDirectoryID string `json:"-"`
	DerivedHashes       bool   `json:"derivedHashes"`
	StableTexture       bool   `json:"stableTexture"`
	AemeathMech         bool   `json:"aemeathMech"`
	Rendering33         bool   `json:"rendering33"`
	AeroFix             string `json:"aeroFix"`
}

type WuwaBackupFile struct {
	CurrentPath  string `json:"currentPath"`
	OriginalPath string `json:"originalPath"`
	Timestamp    string `json:"timestamp"`
	GroupKey     string `json:"groupKey"`
}

type WuwaBackupGroup struct {
	GroupKey string           `json:"groupKey"`
	Files    []WuwaBackupFile `json:"files"`
}

type WuwaBackupSize struct {
	Bytes int64 `json:"bytes"`
	Count int   `json:"count"`
}

type WuwaFixerStatus struct {
	Supported        bool             `json:"supported"`
	Installed        bool             `json:"installed"`
	InstalledVersion *string          `json:"installedVersion"`
	LatestVersion    *string          `json:"latestVersion"`
	ConfigVersion    *string          `json:"configVersion"`
	BinaryPath       *string          `json:"binaryPath"`
	UpdateAvailable  bool             `json:"updateAvailable"`
	RateState        *GitHubRateState `json:"rateState"`
	RateLimited      bool             `json:"rateLimited"`
	NextCheckAt      *string          `json:"nextCheckAt"`
}

type wuwaConfigMeta struct {
	Version struct {
		CurrentVersion string `json:"current_version"`
	} `json:"version"`
}

type WuwaFixerPrepareResult struct {
	WuwaFixerStatus
	NeedsInstall    bool `json:"needsInstall"`
	CheckedRemotely bool `json:"checkedRemotely"`
}

type wuwaLatestAsset struct {
	Name               string  `json:"name"`
	BrowserDownloadURL string  `json:"browserDownloadUrl"`
	Digest             *string `json:"digest"`
}

type wuwaLatestReleaseCache struct {
	Version   string          `json:"version"`
	Asset     wuwaLatestAsset `json:"asset"`
	CheckedAt string          `json:"checkedAt"`
}

type wuwaRefreshResult struct {
	LatestRelease   *wuwaLatestReleaseCache
	RateState       *GitHubRateState
	RateLimited     bool
	CheckedRemotely bool
	NextCheckAt     *string
}

type wuwaInstalledInfo struct {
	Exists     bool
	BinaryPath *string
	Version    *string
}

func (t *Service) WuwaFixerGetRateStatus(ctx context.Context) (*GitHubRateState, error) {
	return t.github.RateState(ctx)
}

func (t *Service) WuwaFixerGetStatus(ctx context.Context, importer *string) (WuwaFixerStatus, error) {
	installed, err := t.wuwaGetInstalledBinaryInfo(ctx)
	if err != nil {
		return WuwaFixerStatus{}, err
	}
	rate, err := t.github.RateState(ctx)
	if err != nil {
		return WuwaFixerStatus{}, err
	}
	latest, err := t.wuwaGetCachedLatestRelease(ctx)
	if err != nil {
		return WuwaFixerStatus{}, err
	}
	status := WuwaFixerStatus{
		Supported: t.wuwaSupportedImporter(importer), Installed: installed.Exists,
		InstalledVersion: installed.Version, ConfigVersion: t.wuwaLocalConfigVersion(),
		BinaryPath: installed.BinaryPath, RateState: rate, RateLimited: t.github.IsRateLimited(rate),
	}
	if latest != nil {
		status.LatestVersion = &latest.Version
		next := mustRFC3339(parseRFC3339(latest.CheckedAt).Add(wuwaCheckCooldown))
		status.NextCheckAt = &next
	}
	status.UpdateAvailable = installed.Version != nil && status.LatestVersion != nil &&
		compareToolVersions(*status.LatestVersion, *installed.Version) > 0
	return status, nil
}

func (t *Service) WuwaFixerPrepareRun(ctx context.Context, importer *string) (WuwaFixerPrepareResult, error) {
	base, err := t.WuwaFixerGetStatus(ctx, importer)
	if err != nil {
		return WuwaFixerPrepareResult{}, err
	}
	result := WuwaFixerPrepareResult{WuwaFixerStatus: base, NeedsInstall: !base.Installed}
	if !base.Supported {
		return result, nil
	}
	result.ConfigVersion = t.wuwaRefreshConfigVersion(ctx)
	refresh, err := t.wuwaRefreshLatestRelease(ctx, false)
	if err != nil {
		t.logError(err, "WuwaModFixer:prepareRun")
		if !base.Installed {
			return WuwaFixerPrepareResult{}, err
		}
		return result, nil
	}
	if refresh.LatestRelease != nil {
		result.LatestVersion = &refresh.LatestRelease.Version
	}
	result.RateState = refresh.RateState
	result.RateLimited = refresh.RateLimited
	result.NextCheckAt = refresh.NextCheckAt
	result.CheckedRemotely = refresh.CheckedRemotely
	result.UpdateAvailable = result.InstalledVersion != nil && result.LatestVersion != nil &&
		compareToolVersions(*result.LatestVersion, *result.InstalledVersion) > 0
	return result, nil
}

func (t *Service) WuwaFixerInstallOrUpdate(ctx context.Context) (WuwaFixerStatus, error) {
	return t.wuwaInstallRelease(ctx, nil)
}

// A background check passes its resolved release so installation uses the same metadata.
func (t *Service) wuwaInstallRelease(
	ctx context.Context, release *wuwaLatestReleaseCache,
) (status WuwaFixerStatus, returnErr error) {
	ctx = infra.WithGitHubOperation(ctx, "wuwa-fixer-install")
	t.wuwaInstallMu.Lock()
	defer t.wuwaInstallMu.Unlock()

	stage := "release-metadata"
	defer func() {
		if returnErr != nil {
			fields := map[string]any{"repository": wuwaRepo.String()}
			if release != nil {
				fields["version"] = release.Version
				fields["asset"] = release.Asset.Name
				fields["url"] = infra.SanitizeLogURL(release.Asset.BrowserDownloadURL)
			}
			returnErr = infra.ReportError(t.log, returnErr, "Tools.WuwaFixerInstallOrUpdate", infra.Diagnostic{
				Operation: "wuwa-fixer-install", Stage: stage, Fields: fields,
			})
		}
	}()
	if release == nil {
		var err error
		release, err = t.wuwaLatestReleaseForInstall(ctx)
		if err != nil {
			return WuwaFixerStatus{}, err
		}
	}
	stage = "prepare"
	toolDir, err := t.wuwaToolDir()
	if err != nil {
		return WuwaFixerStatus{}, err
	}
	if err := os.MkdirAll(toolDir, 0o700); err != nil {
		return WuwaFixerStatus{}, fmt.Errorf("create Wuwa Mod Fixer directory: %w", err)
	}
	if filepath.Base(release.Asset.Name) != release.Asset.Name || !wuwaBinaryRE.MatchString(release.Asset.Name) {
		return WuwaFixerStatus{}, errors.New("invalid Wuwa Mod Fixer asset name")
	}
	tempPath := filepath.Join(toolDir, release.Asset.Name+".download")
	finalPath := filepath.Join(toolDir, release.Asset.Name)
	defer func() { t.reportCleanup(os.Remove(tempPath), "WuwaFixerInstallOrUpdate") }()

	expected, err := parseWuwaDigest(release.Asset.Digest)
	if err != nil {
		return WuwaFixerStatus{}, err
	}
	stage = "download"
	body, err := t.github.FetchFile(ctx, wuwaRepo, release.Asset.BrowserDownloadURL, wuwaMaxDownloadSize)
	if err != nil {
		//nolint:staticcheck // Electron contract text.
		return WuwaFixerStatus{}, fmt.Errorf("Failed to download Wuwa Mod Fixer: %w", err)
	}
	stage = "verify"
	if sum := sha256.Sum256(body); expected != nil && subtle.ConstantTimeCompare(sum[:], expected) != 1 {
		return WuwaFixerStatus{}, infra.ContractError("Wuwa Mod Fixer download digest mismatch")
	}
	stage = "install"
	t.runner.CancelPreview()
	t.files.Lock()
	defer t.files.Unlock()
	if err := os.WriteFile(tempPath, body, 0o700); err != nil {
		return WuwaFixerStatus{}, fmt.Errorf("write Wuwa Mod Fixer: %w", err)
	}
	if err := platform.ReplaceAtomic(tempPath, finalPath); err != nil {
		return WuwaFixerStatus{}, fmt.Errorf("install Wuwa Mod Fixer: %w", err)
	}
	if err := t.wuwaCleanupOldBinaries(finalPath); err != nil {
		return WuwaFixerStatus{}, err
	}
	stage = "persist"
	if err := t.setAppState(ctx, wuwaInstalledVersionKey, release.Version); err != nil {
		return WuwaFixerStatus{}, err
	}
	if err := t.setAppState(ctx, wuwaBinaryPathKey, finalPath); err != nil {
		return WuwaFixerStatus{}, err
	}
	wwmi := "WWMI"
	if t.onRulesChanged != nil {
		t.onRulesChanged(true)
	}
	return t.WuwaFixerGetStatus(ctx, &wwmi)
}

func (t *Service) WuwaFixerRun(ctx context.Context, modPath string, options WuwaFixerOptions) error {
	installed, err := t.wuwaGetInstalledBinaryInfo(ctx)
	if err != nil {
		return err
	}
	if !installed.Exists || installed.BinaryPath == nil {
		return infra.ContractError("Wuwa Mod Fixer is not installed")
	}
	if _, err := os.Stat(modPath); err != nil {
		return infra.WithCause(infra.ContractError("Destination path does not exist"), err)
	}
	configPath, err := t.wuwaEnsureLatestConfig(ctx)
	if err != nil {
		return err
	}
	args, err := buildWuwaCLIArgs(modPath, configPath, options)
	if err != nil {
		return err
	}
	run, err := t.runner.Begin(ctx)
	if err != nil {
		return err
	}
	defer t.runner.Finish(run)
	t.files.RLock()
	defer t.files.RUnlock()
	installed, err = t.wuwaGetInstalledBinaryInfo(ctx)
	if err != nil {
		return err
	}
	if installed.BinaryPath == nil {
		return infra.ContractError("Wuwa Mod Fixer is not installed")
	}
	if options.ExpectedDirectoryID != "" {
		release, err := t.transfer.ReserveDownloadPath(run.Context(), modPath)
		if err != nil {
			return err
		}
		if release == nil {
			return infra.ContractError("The selected mod is being downloaded")
		}
		defer release()

		// Close the directory before waking downloads that may replace it.
		target := platform.DirectoryRef{Path: modPath, ID: options.ExpectedDirectoryID}
		dir, err := target.Hold()
		if err != nil {
			return err
		}
		defer func() { _ = dir.Close() }()
	}
	t.runner.Log("Running Wuwa Mod Fixer...", false)
	if t.onModChanged != nil {
		defer t.onModChanged(modPath)
	}
	if err := run.Execute(*installed.BinaryPath, db.ScriptTypeExec, modPath, args); err != nil {
		return t.runner.ReportRunError(err)
	}
	t.runner.Log("Completed Wuwa Mod Fixer", false)
	return nil
}

func (t *Service) holdBackupTarget(ctx context.Context, target platform.DirectoryRef) (func(), error) {
	if err := t.wuwaRequireModPath(ctx, target.Path); err != nil {
		return nil, err
	}
	if target.ID == "" {
		return func() {}, nil
	}
	dir, err := target.Hold()
	if err != nil {
		return nil, err
	}
	return func() { _ = dir.Close() }, nil
}

func (t *Service) WuwaFixerScanBackups(ctx context.Context, target platform.DirectoryRef) ([]WuwaBackupGroup, error) {
	release, err := t.holdBackupTarget(ctx, target)
	if err != nil {
		return nil, infra.AnnotateError(err, infra.Diagnostic{
			Severity: infra.DiagnosticWarn, Operation: "wuwa-fixer-scan-backups", Stage: "validate-path",
			Fields: map[string]any{"modPath": target.Path},
		})
	}
	defer release()
	return collectWuwaBackupGroups(target.Path)
}

func (t *Service) WuwaFixerGetBackupSize(ctx context.Context, target platform.DirectoryRef) (WuwaBackupSize, error) {
	release, err := t.holdBackupTarget(ctx, target)
	if err != nil {
		return WuwaBackupSize{}, infra.AnnotateError(err, infra.Diagnostic{
			Severity: infra.DiagnosticWarn, Operation: "wuwa-fixer-backup-size", Stage: "validate-path",
			Fields: map[string]any{"modPath": target.Path},
		})
	}
	defer release()
	paths, err := listWuwaBackupFiles(target.Path)
	if err != nil {
		return WuwaBackupSize{}, err
	}
	result := WuwaBackupSize{Count: len(paths)}
	for _, bakPath := range paths {
		info, statErr := os.Stat(bakPath)
		if statErr != nil {
			continue
		}
		if info.Size() > 0 {
			result.Bytes += info.Size()
			continue
		}
		match := wuwaBackupRE.FindStringSubmatch(filepath.Base(bakPath))
		if len(match) != 3 {
			continue
		}
		if original, originalErr := os.Stat(filepath.Join(filepath.Dir(bakPath), match[1])); originalErr == nil {
			result.Bytes += original.Size()
		}
	}
	return result, nil
}

func (t *Service) WuwaFixerRollbackToGroup(ctx context.Context, target platform.DirectoryRef, groupKey string) error {
	release, err := t.holdBackupTarget(ctx, target)
	if err != nil {
		return err
	}
	defer release()
	run, err := t.runner.Begin(ctx)
	if err != nil {
		return err
	}
	defer t.runner.Finish(run)
	groups, err := collectWuwaBackupGroups(target.Path)
	if err != nil {
		return err
	}
	found := false
	earliest := make(map[string]WuwaBackupFile)
	var deletePaths []string
	for _, group := range groups {
		if group.GroupKey == groupKey {
			found = true
		}
		if group.GroupKey < groupKey {
			continue
		}
		for _, file := range group.Files {
			deletePaths = append(deletePaths, file.CurrentPath)
			previous, ok := earliest[file.OriginalPath]
			if !ok || file.Timestamp < previous.Timestamp {
				earliest[file.OriginalPath] = file
			}
		}
	}
	if !found {
		return infra.ContractError(fmt.Sprintf("Backup group not found: %s", groupKey))
	}
	if t.onModChanged != nil {
		defer t.onModChanged(target.Path)
	}
	for originalPath, backup := range earliest {
		info, statErr := os.Stat(backup.CurrentPath)
		if statErr != nil {
			return statErr
		}
		if info.Size() == 0 {
			if err := os.Remove(originalPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		if err := copyRegularFile(backup.CurrentPath, originalPath); err != nil {
			return err
		}
	}
	for _, bakPath := range deletePaths {
		if err := os.Remove(bakPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.logError(err, "WuwaModFixer:rollbackCleanup")
		}
	}
	return nil
}

func (t *Service) WuwaFixerCleanBackups(ctx context.Context, target platform.DirectoryRef) error {
	release, err := t.holdBackupTarget(ctx, target)
	if err != nil {
		return err
	}
	defer release()
	run, err := t.runner.Begin(ctx)
	if err != nil {
		return err
	}
	defer t.runner.Finish(run)
	paths, err := listWuwaBackupFiles(target.Path)
	if err != nil {
		return err
	}
	for _, bakPath := range paths {
		if err := os.Remove(bakPath); err != nil {
			return err
		}
	}
	return nil
}

// StartWuwaAutoUpdateCheck starts the Electron-compatible hourly background check.
func (t *Service) StartWuwaAutoUpdateCheck() {
	t.wuwaMu.Lock()
	if t.wuwaAutoCancel != nil {
		t.wuwaMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.wuwaAutoCancel, t.wuwaAutoDone = cancel, done
	t.wuwaMu.Unlock()
	go func() {
		defer close(done)
		t.runWuwaAutomaticUpdateCheck(ctx)
		ticker := time.NewTicker(wuwaAutoUpdateEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				t.runWuwaAutomaticUpdateCheck(ctx)
			}
		}
	}()
}

func (t *Service) stopWuwaAutoUpdateCheck() error {
	t.wuwaMu.Lock()
	cancel, done := t.wuwaAutoCancel, t.wuwaAutoDone
	t.wuwaAutoCancel, t.wuwaAutoDone = nil, nil
	t.wuwaMu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("timed out waiting for Wuwa Mod Fixer update check to stop")
	}
}

func (t *Service) runWuwaAutomaticUpdateCheck(ctx context.Context) {
	ctx = infra.WithGitHubOperation(ctx, "wuwa-fixer-auto-update")
	installed, err := t.wuwaGetInstalledBinaryInfo(ctx)
	if err != nil || !installed.Exists {
		return
	}
	refresh, err := t.wuwaCheckLatestRelease(ctx, false, wuwaAutoUpdateEvery)
	if err != nil || refresh.LatestRelease == nil || installed.Version == nil ||
		compareToolVersions(refresh.LatestRelease.Version, *installed.Version) <= 0 {
		if err != nil && !errors.Is(err, context.Canceled) {
			t.logError(err, "WuwaModFixer:autoUpdate")
		}
		return
	}
	oldVersion, newVersion := *installed.Version, refresh.LatestRelease.Version
	if _, err := t.wuwaInstallRelease(ctx, refresh.LatestRelease); err != nil {
		t.logError(err, "WuwaModFixer:autoUpdate")
		return
	}
	t.notifyWuwaAutomaticUpdate(ctx, oldVersion, newVersion)
}

func (t *Service) notifyWuwaAutomaticUpdate(ctx context.Context, oldVersion, newVersion string) {
	if provider, ok := t.settings.(interface {
		Get(context.Context, string) (any, error)
	}); ok {
		value, getErr := provider.Get(ctx, "tools.wuwaFixerUpdateNotification")
		if getErr != nil || value == false {
			return
		}
	}
	toast := platform.Toast{
		Title: "Wuwa Mod Fixer updated",
		Body:  fmt.Sprintf("v%s → v%s", oldVersion, newVersion),
	}
	if t.emit != nil {
		t.emit("fn:toast", toast)
	}
	if t.notify != nil {
		if err := t.notify(toast.Title, toast.Body); err != nil {
			t.logError(err, "WuwaModFixer:autoUpdateNotification")
		}
	}
}

func (t *Service) wuwaRefreshLatestRelease(ctx context.Context, force bool) (wuwaRefreshResult, error) {
	ctx = infra.WithGitHubOperation(ctx, "wuwa-fixer-prepare")
	maxAge := wuwaCheckCooldown
	if force {
		maxAge = time.Minute
	}
	refresh, err := t.wuwaCheckLatestRelease(ctx, force, maxAge)
	var rateErr *github.RateLimitError
	if force || !errors.As(err, &rateErr) {
		return refresh, err
	}

	// Preparing the UI may show the last known release; installation and automatic checks remain strict.
	t.logError(err, "WuwaModFixer:prepareRun")
	cached, cacheErr := t.wuwaGetCachedLatestRelease(ctx)
	if cacheErr != nil {
		return wuwaRefreshResult{}, cacheErr
	}
	next := mustRFC3339(rateErr.ResetAt())
	return wuwaRefreshResult{
		LatestRelease: cached, RateState: rateErr.State, RateLimited: true, NextCheckAt: &next,
	}, nil
}

func (t *Service) wuwaCheckLatestRelease(
	ctx context.Context, force bool, maxAge time.Duration,
) (wuwaRefreshResult, error) {
	cached, err := t.wuwaGetCachedLatestRelease(ctx)
	if err != nil {
		return wuwaRefreshResult{}, err
	}
	lastCheck, err := t.getAppState(ctx, wuwaLastCheckKey)
	if err != nil {
		return wuwaRefreshResult{}, err
	}
	rate, err := t.github.RateState(ctx)
	if err != nil {
		return wuwaRefreshResult{}, err
	}
	if !force && cached != nil && lastCheck != nil && time.Since(parseRFC3339(*lastCheck)) < maxAge {
		next := mustRFC3339(parseRFC3339(*lastCheck).Add(maxAge))
		return wuwaRefreshResult{
			LatestRelease: cached,
			RateState:     rate,
			RateLimited:   t.github.IsRateLimited(rate),
			NextCheckAt:   &next,
		}, nil
	}

	var responseInfo infra.GitHubResponseInfo
	ctx = infra.WithGitHubResponseInfo(ctx, &responseInfo)
	ctx = infra.WithGitHubMaxAge(ctx, maxAge)
	ctx = infra.WithGitHubRefresh(ctx, force)
	release, err := t.github.LatestRelease(ctx, wuwaRepo)
	if err != nil {
		//nolint:staticcheck // Electron contract text.
		return wuwaRefreshResult{}, fmt.Errorf(
			"Failed to fetch Wuwa Mod Fixer release: %w",
			err,
		)
	}
	latest, err := parseWuwaLatestRelease(release)
	if err != nil {
		return wuwaRefreshResult{}, err
	}
	rate, err = t.github.RateState(ctx)
	t.reportWuwaRecovery(err, "read-rate")

	fetchedAt := responseInfo.FetchedAt.UTC()
	if !fetchedAt.IsZero() {
		latest.CheckedAt = fetchedAt.Format(time.RFC3339Nano)
	}
	raw, _ := json.Marshal(latest)
	if err := t.setAppState(ctx, wuwaLatestReleaseKey, string(raw)); err != nil {
		return wuwaRefreshResult{}, err
	}
	if !fetchedAt.IsZero() {
		if err := t.setAppState(ctx, wuwaLastCheckKey, latest.CheckedAt); err != nil {
			return wuwaRefreshResult{}, err
		}
	}
	next := fetchedAt.Add(maxAge).Format(time.RFC3339Nano)
	return wuwaRefreshResult{
		LatestRelease:   &latest,
		RateState:       rate,
		RateLimited:     t.github.IsRateLimited(rate),
		CheckedRemotely: !responseInfo.Cached,
		NextCheckAt:     &next,
	}, nil
}

// parseWuwaDigest decodes the asset's optional GitHub "sha256:<hex>" digest
// before the download starts, so an unsupported digest fails fast.
func parseWuwaDigest(digest *string) ([]byte, error) {
	if digest == nil || *digest == "" {
		return nil, nil
	}
	algorithm, value, _ := strings.Cut(*digest, ":")
	expected, err := hex.DecodeString(value)
	if !strings.EqualFold(algorithm, "sha256") || err != nil || len(expected) != sha256.Size {
		return nil, infra.ContractError("Unsupported Wuwa Mod Fixer digest format")
	}
	return expected, nil
}

func (t *Service) wuwaLatestReleaseForInstall(ctx context.Context) (*wuwaLatestReleaseCache, error) {
	refresh, err := t.wuwaCheckLatestRelease(ctx, true, time.Minute)
	if err != nil {
		return nil, err
	}
	if refresh.LatestRelease != nil {
		return refresh.LatestRelease, nil
	}
	return nil, infra.ContractError("Unable to fetch the latest Wuwa Mod Fixer release")
}

func (t *Service) wuwaEnsureLatestConfig(ctx context.Context) (string, error) {
	for {
		value, err, shared := t.configRefresh.Do("config", func() (any, error) { return t.refreshWuwaConfig(ctx) })
		if shared && errors.Is(err, context.Canceled) && ctx.Err() == nil {
			continue
		}
		if err != nil {
			return "", err
		}
		return value.(string), ctx.Err()
	}
}

func (t *Service) refreshWuwaConfig(ctx context.Context) (string, error) {
	ctx = infra.WithGitHubOperation(ctx, "wuwa-fixer-config")
	configPath, err := t.wuwaConfigPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		return "", err
	}
	body, err := t.github.FetchFile(ctx, wuwaRepo, wuwaConfigURL, wuwaMaxConfigSize)
	if err != nil {
		//nolint:staticcheck // Electron contract text.
		return "", fmt.Errorf(
			"Failed to download Wuwa Mod Fixer config: %w",
			err,
		)
	}
	current, readErr := os.ReadFile(configPath)
	unchanged := readErr == nil && bytes.Equal(current, body)
	if unchanged {
		t.files.RLock()
		defer t.files.RUnlock()
	} else {
		t.runner.CancelPreview()
		t.files.Lock()
		defer t.files.Unlock()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	installed, err := t.wuwaGetInstalledBinaryInfo(ctx)
	if err != nil {
		return "", err
	}
	if installed.Version != nil {
		version := "v" + strings.TrimPrefix(*installed.Version, "v")
		if compareToolVersions(version, "4.0.0") >= 0 {
			if err := validatePreviewConfig(body, version); err != nil {
				if unchanged {
					return "", err
				}
				if cached, cacheErr := t.previewTool(ctx); cacheErr == nil {
					t.reportWuwaRecovery(err, "rejected-config")
					return cached.config, nil
				}
				return "", err
			}
		}
	}
	if unchanged {
		return configPath, nil
	}
	tempPath := configPath + ".download"
	defer func() { t.reportCleanup(os.Remove(tempPath), "wuwaEnsureLatestConfig") }()
	if err := os.WriteFile(tempPath, body, 0o600); err != nil {
		return "", err
	}
	if err := platform.ReplaceAtomic(tempPath, configPath); err != nil {
		return "", err
	}
	if t.onRulesChanged != nil {
		t.onRulesChanged(false)
	}
	return configPath, nil
}

func (t *Service) wuwaRefreshConfigVersion(ctx context.Context) *string {
	if _, err := t.wuwaEnsureLatestConfig(ctx); err != nil {
		t.logError(err, "WuwaModFixer:prepareConfig")
	}
	return t.wuwaLocalConfigVersion()
}

func (t *Service) wuwaLocalConfigVersion() *string {
	configPath, err := t.wuwaConfigPath()
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil
	}
	return parseWuwaConfigVersion(data)
}

func (t *Service) wuwaConfigPath() (string, error) {
	toolDir, err := t.wuwaToolDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(toolDir, "config.json"), nil
}

func (t *Service) wuwaGetInstalledBinaryInfo(ctx context.Context) (wuwaInstalledInfo, error) {
	pathValue, err := t.getAppState(ctx, wuwaBinaryPathKey)
	if err != nil {
		return wuwaInstalledInfo{}, err
	}
	version, err := t.getAppState(ctx, wuwaInstalledVersionKey)
	if err != nil {
		return wuwaInstalledInfo{}, err
	}
	if pathValue != nil {
		if _, statErr := os.Stat(*pathValue); statErr == nil {
			if version == nil {
				version = extractWuwaVersion(filepath.Base(*pathValue))
			}
			return wuwaInstalledInfo{Exists: true, BinaryPath: pathValue, Version: version}, nil
		}
	}
	toolDir, err := t.wuwaToolDir()
	if err != nil {
		return wuwaInstalledInfo{}, err
	}
	dir, err := os.Open(toolDir)
	if errors.Is(err, os.ErrNotExist) {
		return wuwaInstalledInfo{}, nil
	}
	if err != nil {
		return wuwaInstalledInfo{}, err
	}
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return wuwaInstalledInfo{}, err
	}
	var match string
	for _, name := range names {
		if wuwaBinaryRE.MatchString(name) {
			match = name
			break
		}
	}
	if match == "" {
		return wuwaInstalledInfo{}, nil
	}
	resolved := filepath.Join(toolDir, match)
	version = extractWuwaVersion(match)
	if err := t.setAppState(ctx, wuwaBinaryPathKey, resolved); err != nil {
		return wuwaInstalledInfo{}, err
	}
	if version != nil {
		if err := t.setAppState(ctx, wuwaInstalledVersionKey, *version); err != nil {
			return wuwaInstalledInfo{}, err
		}
	}
	return wuwaInstalledInfo{Exists: true, BinaryPath: &resolved, Version: version}, nil
}

func (t *Service) wuwaCleanupOldBinaries(current string) error {
	toolDir := filepath.Dir(current)
	entries, err := os.ReadDir(toolDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(toolDir, entry.Name())
		if filepath.Clean(path) != filepath.Clean(current) && wuwaBinaryRE.MatchString(entry.Name()) {
			if err := os.RemoveAll(path); err != nil {
				return err
			}
		}
	}
	return nil
}

func (t *Service) wuwaRequireModPath(ctx context.Context, modPath string) error {
	client, err := t.requireClient()
	if err != nil {
		return err
	}
	games, err := client.GamePaths.List(ctx)
	if err != nil {
		return err
	}
	resolvedTarget, err := filepath.Abs(modPath)
	if err != nil {
		return infra.WithCause(infra.ContractError("Path is outside the managed mod folder"), err)
	}
	_, statErr := os.Stat(modPath)
	if statErr == nil {
		resolvedTarget, err = platform.ResolveLinks(modPath)
		if err != nil {
			return infra.WithCause(infra.ContractError("Path is outside the managed mod folder"), err)
		}
		resolvedTarget, err = platform.FinalEntryPath(resolvedTarget)
		if err != nil {
			return infra.WithCause(infra.ContractError("Path is outside the managed mod folder"), err)
		}
	}
	for _, game := range games {
		logicalRoot, resolveErr := filepath.Abs(game.ModFolderPath)
		if statErr != nil && resolveErr == nil && platform.SameOrChildPath(logicalRoot, resolvedTarget) {
			return infra.WithCause(infra.ContractError("Destination path does not exist"), statErr)
		}
		resolvedRoot, resolveErr := platform.FinalPath(game.ModFolderPath)
		if resolveErr == nil && platform.SameOrChildPath(resolvedRoot, resolvedTarget) {
			return nil
		}
	}
	return infra.ContractError("Path is outside the managed mod folder")
}

func (t *Service) wuwaToolDir() (string, error) {
	return t.appDataPath(filepath.Join(appdata.ToolsDir, wuwaFixerDirName))
}

func (t *Service) wuwaSupportedImporter(importer *string) bool {
	return importer == nil || strings.EqualFold(*importer, "WWMI")
}

func (t *Service) wuwaGetCachedLatestRelease(ctx context.Context) (*wuwaLatestReleaseCache, error) {
	raw, err := t.getAppState(ctx, wuwaLatestReleaseKey)
	if err != nil || raw == nil {
		return nil, err
	}
	var release wuwaLatestReleaseCache
	t.reportWuwaRecovery(json.Unmarshal([]byte(*raw), &release), "decode-release-cache")
	if release.Version == "" || release.Asset.Name == "" || release.Asset.BrowserDownloadURL == "" {
		return nil, nil
	}
	return &release, nil
}

func parseWuwaLatestRelease(payload github.Release) (wuwaLatestReleaseCache, error) {
	if payload.TagName == "" {
		return wuwaLatestReleaseCache{}, infra.ContractError("Latest Wuwa Mod Fixer release is missing tag_name")
	}
	for _, asset := range payload.Assets {
		if wuwaBinaryRE.MatchString(asset.Name) && asset.BrowserDownloadURL != "" {
			return wuwaLatestReleaseCache{
				Version: payload.TagName,
				Asset: wuwaLatestAsset{
					Name:               asset.Name,
					BrowserDownloadURL: asset.BrowserDownloadURL,
					Digest:             lo.EmptyableToPtr(asset.Digest),
				},
			}, nil
		}
	}
	return wuwaLatestReleaseCache{}, infra.ContractError(
		"Latest Wuwa Mod Fixer release is missing a Windows executable asset",
	)
}

func buildWuwaCLIArgs(modPath, configPath string, options WuwaFixerOptions) ([]string, error) {
	if options.DerivedHashes && options.StableTexture {
		return nil, infra.ContractError("Derived hashes and stable texture cannot be enabled together")
	}
	if options.AeroFix == "" {
		options.AeroFix = "none"
	}
	if options.AeroFix != "none" && options.AeroFix != "1" && options.AeroFix != "2" {
		return nil, errors.New("invalid aero fix value")
	}
	args := []string{"--cli", "--path", modPath, "--config", configPath}
	if options.DerivedHashes {
		args = append(args, "--derived-hashes")
	}
	if options.StableTexture {
		args = append(args, "--stable-texture")
	}
	if options.AemeathMech {
		args = append(args, "--aemeath-mech")
	}
	if options.Rendering33 {
		args = append(args, "--rendering-33")
	}
	if options.AeroFix != "none" {
		args = append(args, "--aero-fix", options.AeroFix)
	}
	return args, nil
}

func listWuwaBackupFiles(root string) ([]string, error) {
	paths, err := doublestar.Glob(
		os.DirFS(root), "**/*.BAK",
		doublestar.WithCaseInsensitive(),
		doublestar.WithFilesOnly(),
	)
	for i, path := range paths {
		paths[i] = filepath.Join(root, path)
	}
	sort.Strings(paths)
	return paths, err
}

func collectWuwaBackupGroups(root string) ([]WuwaBackupGroup, error) {
	paths, err := listWuwaBackupFiles(root)
	if err != nil {
		return nil, err
	}
	byGroup := lo.GroupBy(
		lo.FilterMap(paths, func(bakPath string, _ int) (WuwaBackupFile, bool) {
			match := wuwaBackupRE.FindStringSubmatch(filepath.Base(bakPath))
			if len(match) != 3 {
				return WuwaBackupFile{}, false
			}
			groupKey := match[2][:16]
			return WuwaBackupFile{
				CurrentPath:  bakPath,
				OriginalPath: filepath.Join(filepath.Dir(bakPath), match[1]),
				Timestamp:    match[2],
				GroupKey:     groupKey,
			}, true
		}),
		func(file WuwaBackupFile) string { return file.GroupKey },
	)
	groups := lo.Map(lo.Entries(byGroup), func(entry lo.Entry[string, []WuwaBackupFile], _ int) WuwaBackupGroup {
		return WuwaBackupGroup{GroupKey: entry.Key, Files: entry.Value}
	})
	sort.Slice(groups, func(i, j int) bool { return groups[i].GroupKey > groups[j].GroupKey })
	return groups, nil
}

func copyRegularFile(source, target string) (returnErr error) {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	info, err := input.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return infra.WithCause(errors.New("backup is not a regular file"), err)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(target), ".wuwa-rollback-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer func() {
		cleanupErr := os.Remove(tempPath)
		if !errors.Is(cleanupErr, os.ErrNotExist) {
			returnErr = infra.WithCause(returnErr, infra.AnnotateError(cleanupErr, infra.Diagnostic{Stage: "cleanup"}))
		}
	}()
	if _, err = io.Copy(temp, input); err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return platform.ReplaceAtomic(tempPath, target)
}

func parseWuwaConfigVersion(data []byte) *string {
	var meta wuwaConfigMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil
	}
	version := strings.TrimSpace(meta.Version.CurrentVersion)
	if version == "" {
		return nil
	}
	return &version
}

func extractWuwaVersion(name string) *string {
	match := wuwaBinaryVersionRE.FindStringSubmatch(name)
	if len(match) != 2 {
		return nil
	}
	version := match[1]
	return &version
}

func compareToolVersions(left, right string) int {
	parse := func(value string) []int {
		parts := strings.Split(strings.TrimPrefix(strings.TrimPrefix(value, "v"), "V"), ".")
		out := make([]int, len(parts))
		for i, part := range parts {
			out[i], _ = strconv.Atoi(part)
		}
		return out
	}
	a, b := parse(left), parse(right)
	for i := range max(len(a), len(b)) {
		var av, bv int
		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}
		if av > bv {
			return 1
		}
		if av < bv {
			return -1
		}
	}
	return 0
}

func parseRFC3339(value string) time.Time {
	parsed, _ := time.Parse(time.RFC3339Nano, value)
	return parsed
}

func mustRFC3339(value time.Time) string { return value.UTC().Format(time.RFC3339Nano) }

func (t *Service) reportWuwaRecovery(err error, stage string) {
	t.wuwaDiagnostic.Report(
		t.log,
		err,
		"Tools",
		infra.Diagnostic{Severity: infra.DiagnosticWarn, Operation: "wuwa-cache", Stage: stage},
	)
}
