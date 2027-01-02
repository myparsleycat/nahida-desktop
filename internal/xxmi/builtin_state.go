package xxmi

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
)

func (x *XXMI) builtinEnabledImporters(ctx context.Context) ([]EnabledImporter, error) {
	client, err := x.settingsClient()
	if err != nil {
		return nil, err
	}
	state, err := x.loadBuiltinImporters(ctx, client, false)
	return state.enabled, err
}

type builtinImporterState struct {
	root       string
	configured bool
	enabled    []EnabledImporter
}

func (x *XXMI) loadBuiltinImporters(
	ctx context.Context,
	client *db.Client,
	forOverview bool,
) (builtinImporterState, error) {
	rows, err := client.XXMIImporters.List(ctx)
	if err != nil {
		return builtinImporterState{}, err
	}
	include, err := includePrereleases(ctx, client)
	if err != nil {
		return builtinImporterState{}, err
	}
	state := builtinImporterState{
		configured: len(rows) > 0,
		enabled:    make([]EnabledImporter, 0, len(rows)),
	}
	var watched map[string][]string
	if forOverview {
		state.root, err = x.builtinRoot(ctx, client)
		if err != nil {
			return builtinImporterState{}, err
		}
		watched = make(map[string][]string, len(rows))
	}
	for _, row := range rows {
		cfg := ImporterConfig{Mode: RuntimeXXMI}
		if err := cfg.readStoredConfig(row.Key, row.Config); err != nil {
			return builtinImporterState{}, err
		}
		if !cfg.Enabled {
			continue
		}

		var installed *string
		installedSource := ""
		if spec, ok := lookupImporterPackage(row.Key); ok {
			if cfg.ImporterFolder == "" && state.root == "" {
				state.root, err = x.builtinRoot(ctx, client)
				if err != nil {
					return builtinImporterState{}, err
				}
			}
			if cfg.ImporterFolder == "" {
				cfg.ImporterFolder = filepath.Join(state.root, spec.key)
			}
			installed, installedSource = installedImporterPackage(cfg.ImporterFolder, spec)
		}

		selected, _ := PackageSource(row.Key, cfg)
		pkg, err := packageUpdateState(ctx, client, ImporterPackageID(row.Key, selected), include)
		if err != nil {
			return builtinImporterState{}, err
		}
		info := PackageInfo{}
		if pkg != nil {
			if pkg.LatestVersion != nil {
				info.LatestVersion = *pkg.LatestVersion
			}
			if pkg.LatestReleaseNotes != nil {
				info.LatestReleaseNotes = *pkg.LatestReleaseNotes
			}
			if pkg.SkippedVersion != nil {
				info.SkippedVersion = *pkg.SkippedVersion
			}
			info.UpdateCheckTime = float64(pkg.UpdateCheckTime)
		}
		if installed != nil && installedSource == selected {
			info.DeployedVersion = *installed
		}
		customDLL, err := x.launchesCustomDLL(ctx, cfg)
		if err != nil {
			return builtinImporterState{}, err
		}
		available, _ := updateDirection(info.LatestVersion, info.DeployedVersion, info.SkippedVersion)
		if forOverview {
			watched[row.Key] = cfg.gameProcessNames(row.Key)
		}
		state.enabled = append(state.enabled, EnabledImporter{
			Key:              row.Key,
			Mode:             cfg.Mode,
			ImporterFolder:   cfg.ImporterFolder,
			GameFolder:       cfg.GameFolder,
			InstalledVersion: installed,
			InstalledSource:  installedSource,
			PackageInfo:      info,
			UpdateAvailable:  available,
			CustomDLL:        customDLL,
		})
	}
	if forOverview {
		running, err := x.runningImporters(ctx, watched)
		if err != nil {
			return builtinImporterState{}, err
		}
		for i := range state.enabled {
			state.enabled[i].Running = running[state.enabled[i].Key]
		}
	}
	return state, nil
}

type Overview struct {
	RecoveryBlock          error                 `json:"-"`
	LauncherMode           LauncherMode          `json:"launcherMode"`
	Configured             bool                  `json:"configured"`
	Root                   string                `json:"root"`
	DefenderCleanupPending bool                  `json:"defenderCleanupPending"`
	DefenderReview         *DefenderFolderReview `json:"-"`
	// SharedLibsVersion is empty while importers following the shared version use the latest release.
	SharedLibsVersion string `json:"sharedLibsVersion"`
	// SharedCustomDLL is the custom d3d11.dll for importers that follow the shared provider, or empty.
	SharedCustomDLL string `json:"sharedCustomDll"`
	// SharedLibsProvider is the XXMI libraries provider of importers that do not choose their own.
	SharedLibsProvider string `json:"sharedLibsProvider"`
	// LibsProviders lists the selectable provider IDs, the signed one first.
	LibsProviders       []string            `json:"libsProviders"`
	CustomDLLs          []CustomDLL         `json:"customDlls"`
	Importers           []EnabledImporter   `json:"importers"`
	LibsCache           []CachedLibs        `json:"libsCache"`
	LibsCacheIncomplete bool                `json:"libsCacheIncomplete,omitempty"`
	LegacyRuntimes      []LegacyRuntimeInfo `json:"legacyRuntimes"`
	FPSVersions         []string            `json:"fpsVersions"`
	CacheIssues         []string            `json:"cacheIssues,omitempty"`
}

func (x *XXMI) GetOverview(ctx context.Context) (Overview, error) {
	client, err := x.settingsClient()
	if err != nil {
		return Overview{}, err
	}
	mode, err := launcherMode(ctx, client)
	if err != nil {
		return Overview{}, err
	}
	var overview Overview
	if mode == LauncherExternal {
		overview, err = x.externalOverview(ctx)
	} else {
		overview, err = x.builtinOverview(ctx, client)
	}
	if err != nil {
		return Overview{}, err
	}
	x.mu.RLock()
	overview.RecoveryBlock = x.recoveryBlock
	x.mu.RUnlock()
	x.defenderMu.Lock()
	records, err := client.AppState.ListByPrefix(ctx, defenderPrefix)
	x.defenderMu.Unlock()
	if err != nil {
		return Overview{}, err
	}
	for _, record := range records {
		if record.Key == defenderReviewKey {
			overview.DefenderReview = &DefenderFolderReview{Folder: record.Value, requestedAt: record.UpdatedAt}
			continue
		}
		if strings.HasPrefix(record.Key, defenderPendingPrefix) {
			var pending pendingDLLExclusion
			if json.Unmarshal([]byte(record.Value), &pending) != nil || !pending.Confirmed ||
				!pending.Ownership.Final && !pending.Ownership.Staging {
				continue
			}
		} else if !strings.HasPrefix(record.Key, defenderImporterPrefix) && !strings.HasPrefix(record.Key, defenderCachePrefix) && record.Key != defenderFolderKey {
			continue
		}
		overview.DefenderCleanupPending = true
	}
	return overview, nil
}

func (x *XXMI) builtinOverview(ctx context.Context, client *db.Client) (Overview, error) {
	sharedLibs, err := client.Settings.GetValue(ctx, sharedLibsVersionKey)
	if err != nil {
		return Overview{}, err
	}
	sharedCustomDLL, err := client.Settings.GetValue(ctx, sharedCustomDLLKey)
	if err != nil {
		return Overview{}, err
	}
	sharedProvider, err := x.sharedLibsProvider(ctx)
	if err != nil {
		return Overview{}, err
	}
	state, err := x.loadBuiltinImporters(ctx, client, true)
	if err != nil {
		return Overview{}, err
	}
	overview := Overview{
		LauncherMode: LauncherBuiltin,
		Configured:   state.configured,
		Root:         filepath.Clean(state.root),
		Importers:    state.enabled,

		SharedLibsProvider: sharedProvider.id,
		LibsProviders:      libsProviderIDs(),
	}
	if sharedLibs != nil {
		overview.SharedLibsVersion = normalizeVersion(*sharedLibs)
	}
	if sharedCustomDLL != nil {
		overview.SharedCustomDLL = strings.TrimSpace(*sharedCustomDLL)
	}
	cacheRoot, err := x.cacheRoot()
	if err != nil {
		return Overview{}, err
	}
	if overview.CustomDLLs, err = listCustomDLLs(cacheRoot); err != nil {
		overview.CacheIssues = append(overview.CacheIssues, "custom DLL: "+err.Error())
	}
	if overview.LibsCache, err = x.ListCachedLibs(ctx); err != nil {
		overview.LibsCacheIncomplete = true
		overview.CacheIssues = append(overview.CacheIssues, "XXMI libraries: "+err.Error())
	}
	if overview.LegacyRuntimes, err = x.GetLegacyRuntimes(ctx); err != nil {
		overview.CacheIssues = append(overview.CacheIssues, "legacy 3DMigoto: "+err.Error())
	}
	if overview.FPSVersions, err = x.ListCachedFPSUnlocker(ctx); err != nil {
		overview.CacheIssues = append(overview.CacheIssues, "GI FPS Unlocker: "+err.Error())
	}
	if err := ctx.Err(); err != nil {
		return Overview{}, err
	}
	return overview, nil
}

// builtinSettingKeys are the setting rows owned by the built-in runtime. The launcher mode is not one of them.
var builtinSettingKeys = append([]string{
	"xxmi_root",
	"xxmi_auto_update",
	"xxmi_include_prereleases",
	sharedLibsVersionKey,
	sharedCustomDLLKey,
	sharedLibsProviderKey,
	"xxmi_opti_scaler_version",
	"xxmi_opti_scaler_nightly",
	diagnosticsSessionsKey,
	"xxmi_defender_auto_recovery",
}, importerSettingKeys()...)

// importerIconSettingKey names the setting row holding the custom icon ID of an importer. It lives outside
// ImporterConfig because the icon applies at once, while a config is saved from a draft that would overwrite it.
// The row keeps its name from when the icon applied only to the shortcut, so existing selections stay.
func importerIconSettingKey(key string) string {
	return "xxmi_shortcut_icon_" + strings.ToLower(key)
}

func importerSettingKeys() []string {
	keys := make([]string, 0, 2*len(importerPackages))
	for _, key := range slices.Sorted(maps.Keys(importerPackages)) {
		keys = append(keys, importerIconSettingKey(key), optiVersionKey(key))
	}
	return keys
}

// ResetBuiltinRuntime returns the built-in runtime to its unconfigured state by forgetting importer configs,
// package update state, logging sessions, and the root and update preferences. Files stay on disk: importer
// folders hold user mods and may still belong to an external XXMI Launcher, and the shared package caches
// remain reusable. Managed dependencies and logging sessions are removed, restoring the user's files.
func (x *XXMI) ResetBuiltinRuntime(ctx context.Context) (returnErr error) {
	stage := "acquire"
	defer func() {
		returnErr = infra.ReportError(x.log, returnErr, "XXMI.resetBuiltinRuntime", infra.Diagnostic{
			Operation: "reset-builtin-runtime", Stage: stage,
			Fields: map[string]any{"setting_keys": builtinSettingKeys},
		})
	}()
	client, err := x.settingsClient()
	if err != nil {
		return err
	}

	// Holding every importer blocks launches and package installs until the reset commits.
	x.packageMu.Lock()
	defer x.packageMu.Unlock()
	if x.optiscaler != nil {
		release, err := x.optiscaler.HoldVersion()
		if err != nil {
			return err
		}
		defer release()
	}
	acquired := make([]string, 0, len(importerPackages))
	defer func() {
		for _, key := range acquired {
			x.releaseImporter(key)
		}
	}()
	for key := range importerPackages {
		if !x.acquireImporter(key) {
			return errors.New("XXMI_BUSY")
		}
		acquired = append(acquired, key)
	}

	// No session is left after the reset to take its options out of d3dx.ini, so a running one gives the file
	// its values back first.
	stage = "end-diagnostics"
	x.diagnosticsMu.Lock()
	defer x.diagnosticsMu.Unlock()
	sessions, err := x.loadDiagnostics(ctx)
	if err != nil {
		return err
	}
	for key, record := range sessions {
		if record.State != DiagnosticsArmed {
			continue
		}
		cfg, err := x.GetImporterConfig(ctx, key)
		if err != nil {
			return err
		}
		err = x.restoreDiagnosticsINI(ctx, key, record.config(cfg), *record)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}

	// The reset forgets custom importer icon selections, so shortcuts that showed one return to the importer icon.
	stage = "read-shortcut-icons"
	x.shortcutMu.Lock()
	defer x.shortcutMu.Unlock()
	customIcons := make([]string, 0, len(importerPackages))
	for key := range importerPackages {
		id, err := x.importerIconID(ctx, key)
		if err != nil {
			return err
		}
		if id != "" {
			customIcons = append(customIcons, key)
		}
	}

	stage = "restore-dependencies"
	releases, err := x.storedDependencyChanges(ctx, nil)
	if err != nil {
		return err
	}
	stage = "delete-state"
	x.defenderMu.Lock()
	err = x.withDependencyChanges(ctx, releases, func() error {
		if err := x.removeDefenderFolderExclusion(ctx, client); err != nil {
			return err
		}
		if err := x.removeDefenderImporterExclusions(ctx, client); err != nil {
			return err
		}
		if err := x.removeDefenderCacheExclusions(ctx, client, defenderCachePrefix); err != nil {
			return err
		}
		return client.XXMIImporters.Reset(ctx, builtinSettingKeys)
	})
	x.defenderMu.Unlock()
	if err != nil {
		return err
	}
	for key, record := range sessions {
		x.removeDiagnosticsBundle(record)
		x.emitDiagnosticsChanged(key)
	}
	x.reportCleanup(
		x.restoreDefaultShortcutIcons(context.WithoutCancel(ctx), customIcons),
		"restore-shortcut-icons",
	)
	x.log.Info("Reset built-in XXMI runtime state", "XXMI.resetBuiltinRuntime")
	return nil
}

func (x *XXMI) externalOverview(ctx context.Context) (Overview, error) {
	overview := Overview{LauncherMode: LauncherExternal, Importers: []EnabledImporter{}}
	launcher, err := x.loadExternalLauncher(ctx)
	if err != nil || launcher == nil {
		return overview, err
	}
	overview.Configured = true
	overview.Root = launcher.path
	overview.Importers, err = x.externalEnabledImporters(ctx)
	return overview, err
}
