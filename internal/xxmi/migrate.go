package xxmi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
)

type ExternalLauncher struct {
	Path      string   `json:"path"`
	Importers []string `json:"importers"`
}

type ImportExternalLauncherInput struct {
	Path        string                 `json:"path"`
	Root        string                 `json:"root"`
	UserData    ImportUserDataMode     `json:"userData"`
	VersionMode ImportVersionMode      `json:"versionMode"`
	Versions    []ImportPackageVersion `json:"versions"`
}

// ImportedImporter maps an imported importer's external launcher folder to its new built-in folder.
type ImportedImporter struct {
	Key            string `json:"key"`
	PreviousFolder string `json:"previousFolder"`
	ImporterFolder string `json:"importerFolder"`
}

type importerImportPlan struct {
	spec      importerPackageSpec
	source    string
	cfg       ImporterConfig
	installed string
}

func (x *XXMI) DetectExternalLauncher(ctx context.Context) (*ExternalLauncher, error) {
	path, err := x.externalLauncherPath(ctx)
	if err != nil {
		return nil, err
	}
	if path == nil || !isValidConfig(filepath.Join(*path, xxmiConfigName)) {
		path, err = x.detectedLauncherPath(ctx)
		if err != nil || path == nil {
			return nil, err
		}
	}
	_, parsed, err := readAndValidateConfig(filepath.Join(*path, xxmiConfigName))
	if err != nil {
		return nil, err
	}
	out := &ExternalLauncher{Path: *path}
	for _, key := range []string{"GIMI", "SRMI", "ZZMI", "WWMI", "HIMI", "EFMI"} {
		folder := parsed.Importers[key].Importer.ImporterFolder
		if !filepath.IsAbs(folder) {
			folder = filepath.Join(*path, folder)
		}
		if parsed.Packages.Packages[key].LatestVersion != "" || fileExists(filepath.Join(folder, "d3dx.ini")) {
			out.Importers = append(out.Importers, key)
		}
	}
	return out, nil
}

func (x *XXMI) findExternalLauncherPath(ctx context.Context) (*string, error) {
	if candidate := appDataLauncherPath(); candidate != nil {
		return candidate, nil
	}
	return x.scanDrivesForLauncher(ctx)
}

// detectedLauncherPath is findExternalLauncherPath for callers that ask repeatedly, such as the overview of a
// runtime without importers: the drive-wide search runs once per process, and again only after the launcher it
// found is gone.
func (x *XXMI) detectedLauncherPath(ctx context.Context) (*string, error) {
	if candidate := appDataLauncherPath(); candidate != nil {
		return candidate, nil
	}

	x.launcherScanMu.Lock()
	defer x.launcherScanMu.Unlock()
	if x.launcherScanned && (x.launcherScan == nil || fileExists(filepath.Join(*x.launcherScan, xxmiConfigName))) {
		return x.launcherScan, nil
	}
	path, err := x.scanDrivesForLauncher(ctx)
	if err != nil {
		return nil, err
	}
	x.launcherScanned, x.launcherScan = true, path
	return path, nil
}

func appDataLauncherPath() *string {
	appData := strings.TrimSpace(os.Getenv("APPDATA"))
	if appData == "" {
		return nil
	}
	candidate := filepath.Join(appData, "XXMI Launcher")
	if !isValidConfig(filepath.Join(candidate, xxmiConfigName)) {
		return nil
	}
	return &candidate
}

func (x *XXMI) scanDrivesForLauncher(ctx context.Context) (*string, error) {
	roots, err := x.searchRoots()
	if err != nil {
		return nil, err
	}
	var diagnostics infra.DiagnosticBatch
	defer diagnostics.Report(x.log, "XXMI", "find-config")
	result, err := findFileAcrossRoots(ctx, roots, xxmiConfigName, map[string]struct{}{"Backups": {}}, diagnostics.Add)
	if err != nil || result == nil {
		return nil, err
	}
	directory := filepath.Dir(*result)
	return &directory, nil
}

func isValidConfig(path string) bool {
	_, _, err := readAndValidateConfig(path)
	return err == nil
}

// ImportExternalLauncher imports an external XXMI Launcher into the built-in runtime. Each importer gets its own
// folder under root with a freshly installed package, and its user data is linked or moved there per
// input.UserData; a move to another volume copies the data and leaves the source for manual cleanup. Every
// filesystem change is undone when the import fails.
func (x *XXMI) ImportExternalLauncher(
	ctx context.Context, input ImportExternalLauncherInput,
) (imported []ImportedImporter, returnErr error) {
	ctx = withDLLExclusionAttempt(ctx)
	path := strings.TrimSpace(input.Path)
	root := strings.TrimSpace(input.Root)
	stage := "validate-input"
	rollbackState := "not-started"
	defer func() {
		if returnErr != nil {
			returnErr = infra.ReportError(x.log, returnErr, "XXMI.importExternalLauncher", infra.Diagnostic{
				Operation: "import-external-launcher", Stage: stage,
				Fields: map[string]any{
					"external_path": path, "root": root, "user_data": string(input.UserData),
					"rollback": rollbackState,
				},
			})
		}
	}()
	if input.UserData != ImportUserDataKeep && input.UserData != ImportUserDataMove {
		return nil, fmt.Errorf("invalid user data mode %q", input.UserData)
	}
	if input.VersionMode == "" {
		input.VersionMode = ImportVersionPinned
	}
	if input.VersionMode != ImportVersionLatest && input.VersionMode != ImportVersionPinned {
		return nil, fmt.Errorf("invalid import version mode %q", input.VersionMode)
	}
	if err := validateLocalFolder("external launcher", path, true); err != nil {
		return nil, err
	}
	config, parsed, err := readAndValidateConfig(filepath.Join(path, xxmiConfigName))
	if err != nil {
		return nil, err
	}
	if root == "" {
		if root, err = x.cacheRoot(); err != nil {
			return nil, err
		}
	}
	if err := validateLocalFolder("xxmi root", root, true); err != nil {
		return nil, err
	}
	x.mu.RLock()
	client := x.client
	x.mu.RUnlock()
	if client == nil {
		return nil, errors.New("XXMI settings store is not configured")
	}

	launcher, _ := config["Launcher"].(map[string]any)
	autoUpdate, _ := launcher["auto_update"].(bool)
	includePrereleases, _ := launcher["pre_release"].(bool)
	libsVersion := dllVersion(&path)
	installedLibs := ""
	if libsVersion != nil {
		installedLibs = normalizeVersion(*libsVersion)
	}
	selectedLibs, err := selectImportVersion(input, "xxmi-libs", installedLibs)
	if err != nil {
		return nil, err
	}
	packageRows := []db.XXMIPackageRow{}
	importPackageState := func(id string, pkg PackageInfo) {
		hasPreview := slices.ContainsFunc(input.Versions, func(version ImportPackageVersion) bool {
			return version.Package == id && !version.CheckFailed && version.LatestVersion != ""
		})
		if pkg.LatestVersion == "" && pkg.SkippedVersion == "" && !hasPreview {
			return
		}
		row := db.XXMIPackageRow{
			Package: id, LatestReleaseNotes: &pkg.LatestReleaseNotes,
			UpdateCheckTime: int64(pkg.UpdateCheckTime), IncludePrereleases: includePrereleases,
		}
		if pkg.LatestVersion != "" {
			latest := normalizeVersion(pkg.LatestVersion)
			row.LatestVersion = &latest
		}
		if pkg.SkippedVersion != "" {
			skipped := normalizeVersion(pkg.SkippedVersion)
			row.SkippedVersion = &skipped
		}
		for _, version := range input.Versions {
			if version.Package != id || version.CheckFailed || version.LatestVersion == "" {
				continue
			}
			latest := normalizeVersion(version.LatestVersion)
			row.LatestVersion = &latest
			row.LatestReleaseNotes = &version.LatestNotes
			row.UpdateCheckTime = time.Now().Unix()
			if input.VersionMode == ImportVersionLatest && row.SkippedVersion != nil &&
				*row.SkippedVersion == latest {
				row.SkippedVersion = nil
			}
		}
		packageRows = append(packageRows, row)
	}
	plans := []importerImportPlan{}
	for _, key := range []string{"GIMI", "SRMI", "ZZMI", "WWMI", "HIMI", "EFMI"} {
		info := parsed.Importers[key]
		folder := info.Importer.ImporterFolder
		if !filepath.IsAbs(folder) {
			folder = filepath.Join(path, folder)
		}
		if parsed.Packages.Packages[key].LatestVersion == "" && !fileExists(filepath.Join(folder, "d3dx.ini")) {
			continue
		}
		spec, _ := lookupImporterPackage(key)
		cfg, err := DefaultImporterConfig(key, root)
		if err != nil {
			return nil, err
		}
		cfg.Enabled = true
		cfg.GameFolder = info.Importer.GameFolder
		if cfg.GameFolder != "" && !filepath.IsAbs(cfg.GameFolder) {
			cfg.GameFolder = filepath.Join(path, cfg.GameFolder)
		}
		cfg.OverwriteINI = info.Importer.OverwriteINI
		cfg.Mode = RuntimeXXMI

		// The built-in folder starts empty, so an importer whose deployed version cannot be read falls back to the
		// launcher's latest known release; without either, the import would leave an enabled importer with no package.
		installed := readImporterVersion(folder, spec)
		if installed == nil && parsed.Packages.Packages[key].LatestVersion != "" {
			latest := normalizeVersion(parsed.Packages.Packages[key].LatestVersion)
			installed = &latest
		}
		if installed == nil {
			return nil, fmt.Errorf("%w: %s in %q", errImportVersionUnknown, key, folder)
		}
		selected, err := selectImportVersion(input, "importer:"+key, *installed)
		if err != nil {
			return nil, err
		}
		// The external launcher installs only the official package, even when following latest.
		cfg.PackageSource = spec.id
		if input.VersionMode == ImportVersionPinned {
			cfg.PackageVersion = VersionPin{Pinned: *installed}
		}
		wrapper, _ := config["Importers"].(map[string]any)[key].(map[string]any)
		importer, _ := wrapper["Importer"].(map[string]any)
		migoto, _ := wrapper["Migoto"].(map[string]any)
		if err := mapExternalImporterSettings(&cfg, importer, migoto); err != nil {
			return nil, fmt.Errorf("import %s config: %w", key, err)
		}
		for i, library := range cfg.ExtraLibraries.Paths {
			if !filepath.IsAbs(library) {
				cfg.ExtraLibraries.Paths[i] = filepath.Join(path, library)
			}
		}
		if cfg.EFMI != nil && cfg.EFMI.LauncherFolder != "" && !filepath.IsAbs(cfg.EFMI.LauncherFolder) {
			cfg.EFMI.LauncherFolder = filepath.Join(path, cfg.EFMI.LauncherFolder)
		}
		if err := ValidateImporterSettings(key, cfg); err != nil {
			return nil, fmt.Errorf("import %s config: %w", key, err)
		}
		plans = append(plans, importerImportPlan{
			spec: spec, source: filepath.Clean(folder), cfg: cfg, installed: selected,
		})
		importPackageState("importer:"+key, parsed.Packages.Packages[key])
	}
	importPackageState("xxmi-libs", parsed.Packages.Packages["XXMI"])
	importPackageState("gi-fps-unlocker", parsed.Packages.Packages["GI-FPS-Unlocker"])
	if len(input.Versions) > 0 {
		expected := map[string]bool{"xxmi-libs": true}
		for _, plan := range plans {
			expected["importer:"+plan.spec.key] = true
		}
		for _, version := range input.Versions {
			if !expected[version.Package] {
				return nil, fmt.Errorf("XXMI_IMPORT_SOURCE_CHANGED: %s", version.Package)
			}
			delete(expected, version.Package)
		}
		if len(expected) > 0 {
			return nil, errors.New("XXMI_IMPORT_SOURCE_CHANGED: importer list")
		}
	}

	x.packageMu.Lock()
	defer x.packageMu.Unlock()
	stage = "check-importer-folders"
	for _, plan := range plans {
		if !x.acquireImporter(plan.spec.key) {
			return nil, errors.New("XXMI_BUSY")
		}
		defer x.releaseImporter(plan.spec.key)
		if err := checkImporterFolderMigration(plan.spec.key, plan.source, plan.cfg.ImporterFolder); err != nil {
			return nil, err
		}
		for _, name := range append(slices.Clone(plan.spec.gameExeNames), plan.spec.processNames...) {
			pid, err := x.findProcess(ctx, name)
			if err != nil {
				return nil, err
			}
			if pid != 0 {
				return nil, errors.New("XXMI_GAME_RUNNING")
			}
		}
	}

	stage = "import-shared-packages"
	var cacheRoot string
	var runtimeSource runtimeFileSource
	if selectedLibs != "" {
		if err := x.prepareImportLibraries(ctx, path, installedLibs, selectedLibs); err != nil {
			return nil, fmt.Errorf("prepare XXMI libraries %s: %w", selectedLibs, err)
		}
		cacheRoot, err = x.cacheRoot()
		if err != nil {
			return nil, err
		}
		runtimeSource = runtimeFileSource{
			folder: filepath.Join(cacheRoot, "packages", "xxmi-libs", selectedLibs),
			id:     "xxmi-libs@" + selectedLibs,
		}
	}
	if fileExists(filepath.Join(path, "Resources", "Packages", "GI-FPS-Unlocker", "Manifest.json")) {
		if err := x.importExternalFPSUnlocker(path); err != nil {
			return nil, fmt.Errorf("import GI FPS Unlocker: %w", err)
		}
	}

	stage = "pause-importer-watchers"
	resume, err := x.beginImporterMaintenance(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if rollbackState == "committed" && input.UserData == ImportUserDataMove {
			resume(imported)
			return
		}
		resume(nil)
	}()

	migration := &importerFolderMigration{mode: input.UserData, rename: x.renameUserData}
	runtimeRollbacks := []func() error{}
	importExclusions := make(map[string]func(bool) error)
	if x.eventEmit != nil {
		migration.progress = func(importer, name string, copied, total int64) {
			x.eventEmit("xxmi:import-progress", map[string]any{
				"importer": importer, "name": name, "stage": "copy", "copied": copied, "total": total,
			})
		}
		defer x.eventEmit("xxmi:import-progress", map[string]any{"stage": "done"})
	}
	defer func() {
		if returnErr == nil || rollbackState != "pending" {
			return
		}
		rollbackState = "rolling-back"
		var rollbackErr error
		for _, undo := range slices.Backward(runtimeRollbacks) {
			rollbackErr = errors.Join(rollbackErr, undo())
		}
		if err := errors.Join(rollbackErr, migration.rollback()); err != nil {
			rollbackState = "rollback-failed"
			returnErr = errors.Join(returnErr, err)
			return
		}
		rollbackState = "rolled-back"
	}()
	importRows := make([]db.XXMIImporterRow, 0, len(plans))
	for _, plan := range plans {
		rollbackState = "pending"
		stage = "prepare-" + plan.spec.key
		if err := migration.prepare(
			ctx, plan.spec.key, plan.source, plan.cfg.ImporterFolder, plan.cfg.OverwriteINI,
		); err != nil {
			return nil, err
		}
		if selectedLibs != "" {
			stage = "snapshot-runtime-" + plan.spec.key
			undo, err := snapshotImportRuntime(plan.cfg.ImporterFolder)
			if err != nil {
				return nil, err
			}
			runtimeRollbacks = append(runtimeRollbacks, func() error {
				if finish := importExclusions[plan.spec.key]; finish != nil {
					if err := finish(false); err != nil {
						return err
					}
				}
				x.defenderMu.Lock()
				_, err := x.retryPendingDefenderExclusion(
					context.WithoutCancel(ctx),
					client,
					defenderImporterPrefix+plan.spec.key,
					"",
				)
				x.defenderMu.Unlock()
				if err != nil {
					return err
				}
				return undo()
			})
		}
		stage = "install-" + plan.spec.key
		if err := x.installImporter(ctx, plan.spec, plan.cfg, InstallImporterPackageInput{
			Importer: plan.spec.key, Version: plan.installed,
		}); err != nil {
			return nil, fmt.Errorf("install %s %s: %w", plan.spec.key, plan.installed, err)
		}
		if selectedLibs != "" {
			stage = "deploy-runtime-" + plan.spec.key
			before, _ := readXXMIRuntimeManifest(plan.cfg.ImporterFolder)
			var finish func(bool) error
			if _, err := x.writeImporterRuntime(
				ctx, plan.spec.key, plan.cfg, runtimeSource, cacheRoot, before, runtimeImport, nil, &finish,
			); err != nil {
				return nil, fmt.Errorf("deploy %s XXMI libraries: %w", plan.spec.key, err)
			}
			importExclusions[plan.spec.key] = finish
		}
		data, err := json.Marshal(plan.cfg)
		if err != nil {
			return nil, err
		}
		importRows = append(importRows, db.XXMIImporterRow{Key: plan.spec.key, Config: string(data)})
		imported = append(imported, ImportedImporter{
			Key: plan.spec.key, PreviousFolder: plan.source, ImporterFolder: plan.cfg.ImporterFolder,
		})
	}

	stage = "save"
	rootValue := root
	autoUpdateValue := strconv.FormatBool(autoUpdate)
	prereleasesValue := strconv.FormatBool(includePrereleases)

	sharedLibsValue := ""
	if input.VersionMode == ImportVersionPinned {
		sharedLibsValue = installedLibs
	}
	settings := map[string]*string{
		"xxmi_root":                &rootValue,
		"xxmi_auto_update":         &autoUpdateValue,
		"xxmi_include_prereleases": &prereleasesValue,
		sharedLibsVersionKey:       &sharedLibsValue,
	}
	// The launcher ran the signed libraries, and a pin names their release, which the default provider may
	// have no release built on.
	if sharedLibsValue != "" {
		provider := signedLibsProvider
		settings[sharedLibsProviderKey] = &provider
	}
	keys := make([]string, 0, len(importRows))
	for _, row := range importRows {
		keys = append(keys, row.Key)
	}
	releases, err := x.storedDependencyChanges(ctx, keys)
	if err != nil {
		return nil, err
	}
	x.defenderMu.Lock()
	err = x.withDependencyChanges(
		ctx,
		releases,
		func() error { return client.XXMIImporters.ApplyImport(ctx, importRows, packageRows, settings) },
	)
	x.defenderMu.Unlock()
	if err != nil {
		return nil, err
	}
	rollbackState = "committed"
	for _, plan := range plans {
		if finish := importExclusions[plan.spec.key]; finish != nil {
			x.reportCleanup(finish(true), "import-defender-exclusion")
			continue
		}
		x.defenderMu.Lock()
		cleanupCtx := context.WithoutCancel(ctx)
		custom, err := x.customDLLID(cleanupCtx, plan.cfg)
		if err == nil {
			keep := plan.cfg.Enabled && plan.cfg.Mode == RuntimeXXMI && custom == ""
			err = x.reconcileDefenderImporterExclusion(cleanupCtx, client, plan.spec.key, plan.cfg, keep)
		}
		x.defenderMu.Unlock()
		x.reportCleanup(err, "import-defender-exclusion")
	}
	return imported, nil
}

func mapExternalImporterSettings(cfg *ImporterConfig, importer, migoto map[string]any) error {
	getString := func(key string) string { value, _ := importer[key].(string); return value }
	getBool := func(key string, fallback bool) bool {
		value, ok := importer[key].(bool)
		if !ok {
			return fallback
		}
		return value
	}
	getInt := func(key string, fallback int) int {
		value, ok := importer[key].(float64)
		if !ok {
			return fallback
		}
		return int(value)
	}
	if value := getString("process_priority"); value != "" {
		cfg.ProcessPriority = externalEnumValue(
			value,
			"Low",
			"BelowNormal",
			"Normal",
			"AboveNormal",
			"High",
			"Realtime",
		)
	}
	if value := getString("window_mode"); value != "" {
		cfg.WindowMode = externalEnumValue(value, "Windowed", "Borderless", "Fullscreen", "Exclusive Fullscreen")
	}
	cfg.ProcessTimeout = getInt("process_timeout", cfg.ProcessTimeout)
	cfg.XXMIDLLInitDelay = getInt("xxmi_dll_init_delay", cfg.XXMIDLLInitDelay)
	cfg.UseLaunchOptions = getBool("use_launch_options", cfg.UseLaunchOptions)
	cfg.LaunchOptions = getString("launch_options")
	cfg.ConfigureGame = getBool("configure_game", cfg.ConfigureGame)
	cfg.LaunchCount = getInt("launch_count", cfg.LaunchCount)
	cfg.RunPreLaunch = CommandHook{
		Enabled: getBool("run_pre_launch_enabled", false),
		Command: getString("run_pre_launch"),
		Wait:    getBool("run_pre_launch_wait", true),
	}
	cfg.RunPostLoad = CommandHook{
		Enabled: getBool("run_post_load_enabled", false),
		Command: getString("run_post_load"),
		Wait:    getBool("run_post_load_wait", true),
	}
	cfg.CustomLaunch = CustomLaunch{Command: getString("custom_launch")}
	if hasModernLaunchConfig(importer) {
		cfg.ProcessStartMethod = externalEnumValue(getString("start_method"), "Native", "Shell")
		cfg.GameLaunch = externalEnumValue(getString("game_launch"), "Direct", "Steam", "Custom", "Manual")
		if getString("game_launch") == "EPIC_GAMES" {
			cfg.GameLaunch = "Epic"
		}
		switch getString("xxmi_dll_inject_mode") {
		case "HOOK":
			cfg.XXMIDLLInjectMode = "Hook"
		case "DIRECT":
			cfg.XXMIDLLInjectMode = "Inject"
		case "SKIP":
			cfg.XXMIDLLInjectMode = "Bypass"
		default:
			return fmt.Errorf("unsupported XXMI DLL injection mode %q", getString("xxmi_dll_inject_mode"))
		}
		if getBool("game_process_exe_enabled", false) {
			cfg.GameProcessExe = strings.TrimSpace(getString("game_process_exe"))
		}
		cfg.ConfigurePlatformLaunchOptions = getBool(
			"configure_platform_launch_options",
			cfg.ConfigurePlatformLaunchOptions,
		)
		cfg.SkipPlatformGameLauncher = getBool("skip_platform_game_launcher", cfg.SkipPlatformGameLauncher)
	} else {
		// Launchers before 2.3 picked the injection mode only for custom launches
		// and treated a manual start as a start method.
		if getBool("custom_launch_enabled", false) {
			if cfg.CustomLaunch.Command != "" {
				cfg.GameLaunch = "Custom"
			}
			if mode := getString("custom_launch_inject_mode"); mode != "" {
				cfg.XXMIDLLInjectMode = externalEnumValue(mode, "Hook", "Inject", "Bypass")
			}
		}
		switch method := externalEnumValue(getString("process_start_method"), "Native", "Shell", "Manual"); method {
		case "":
		case "Manual":
			cfg.GameLaunch = "Manual"
		default:
			cfg.ProcessStartMethod = method
		}
	}
	cfg.ExtraLibraries.Enabled = getBool("extra_libraries_enabled", false)
	if signatures, ok := importer["deployed_migoto_signatures"].(map[string]any); ok {
		cfg.DeployedSignatures = make(map[string]string, len(signatures))
		for name, value := range signatures {
			if signature, ok := value.(string); ok {
				cfg.DeployedSignatures[name] = signature
			}
		}
	}
	for _, line := range strings.Split(getString("extra_libraries"), "\n") {
		if path := strings.TrimSpace(line); path != "" {
			cfg.ExtraLibraries.Paths = append(cfg.ExtraLibraries.Paths, path)
		}
	}
	for key, target := range map[string]*bool{
		"enforce_rendering": &cfg.Migoto.EnforceRendering, "enable_hunting": &cfg.Migoto.EnableHunting,
		"dump_shaders": &cfg.Migoto.DumpShaders, "mute_warnings": &cfg.Migoto.MuteWarnings,
		"clear_unknown_settings": &cfg.Migoto.ClearUnknownSettings, "input": &cfg.Migoto.Input,
		"unsafe_mode": &cfg.Migoto.UnsafeMode,
	} {
		if value, ok := migoto[key].(bool); ok {
			*target = value
		}
	}
	if value, ok := migoto["log_level"].(string); ok {
		cfg.Migoto.LogLevel = externalEnumValue(value, "Disabled", "Warning", "Info", "Debug")
	} else if debug, _ := migoto["debug_logging"].(bool); debug {
		cfg.Migoto.LogLevel = "Debug"
	} else if calls, _ := migoto["calls_logging"].(bool); calls {
		cfg.Migoto.LogLevel = "Info"
	}
	if value, ok := migoto["input_disable_mode"].(string); ok {
		cfg.Migoto.InputDisableMode = externalEnumValue(value, "Mods", "All")
	}
	if value, ok := migoto["toggle_input"].(string); ok && strings.TrimSpace(value) != "" {
		cfg.Migoto.ToggleInput = value
	}
	if cfg.GIMI != nil {
		cfg.GIMI.UnlockFPS = getBool("unlock_fps", cfg.GIMI.UnlockFPS)
		cfg.GIMI.UnlockFPSValue = getInt("unlock_fps_value", cfg.GIMI.UnlockFPSValue)
		cfg.GIMI.EnableHDR = getBool("enable_hdr", cfg.GIMI.EnableHDR)
	}
	if cfg.SRMI != nil {
		cfg.SRMI.UnlockFPS = getBool("unlock_fps", cfg.SRMI.UnlockFPS)
	}
	if cfg.HIMI != nil {
		cfg.HIMI.UnlockFPS = getBool("unlock_fps", cfg.HIMI.UnlockFPS)
		cfg.HIMI.UnlockFPSValue = getInt("unlock_fps_value", cfg.HIMI.UnlockFPSValue)
	}
	if cfg.WWMI != nil {
		cfg.WWMI.UnlockFPS = getBool("unlock_fps", cfg.WWMI.UnlockFPS)
		cfg.WWMI.ForceMaxLODBias = getBool("force_max_lod_bias", cfg.WWMI.ForceMaxLODBias)
		cfg.WWMI.DisableWoundedFX = getBool("disable_wounded_fx", cfg.WWMI.DisableWoundedFX)
		cfg.WoundedFXDecided = getBool("disable_wounded_fx_warned", cfg.WoundedFXDecided)
		cfg.WWMI.MeshLODDistanceBaseFOV = getInt("mesh_lod_distance_lod_base_fov", cfg.WWMI.MeshLODDistanceBaseFOV)
		if value := getString("resource_tier"); value != "" {
			cfg.WWMI.ResourceTier = externalEnumValue(value, "UHD", "HD", "SD")
		}
		cfg.WWMI.ResourceTierDecided = getBool("resource_tier_warned", cfg.WWMI.ResourceTierDecided)
	}
	if cfg.EFMI != nil {
		cfg.EFMI.LauncherFolder = strings.TrimSpace(getString("launcher_folder"))
	}
	cfg.D3D11ModeNoticeShown = getBool("d3d11_mode_cmd_args_warned", cfg.D3D11ModeNoticeShown)
	return nil
}

func externalEnumValue(value string, choices ...string) string {
	normalize := func(value string) string {
		return strings.ToUpper(strings.ReplaceAll(strings.ReplaceAll(value, "_", ""), " ", ""))
	}
	normalized := normalize(value)
	for _, choice := range choices {
		if normalize(choice) == normalized {
			return choice
		}
	}
	return value
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func (x *XXMI) importExternalLibs(ctx context.Context, externalRoot, version string) error {
	version = normalizeVersion(strings.TrimSpace(version))
	if version == "" || version == "." || version == ".." || strings.ContainsAny(version, `\/:*?"<>|`) {
		return errors.New("invalid external XXMI libraries version")
	}
	cacheRoot, err := x.cacheRoot()
	if err != nil {
		return err
	}
	parent := filepath.Join(cacheRoot, "packages", "xxmi-libs")
	destination := filepath.Join(parent, version)
	if info, err := os.Lstat(destination); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("XXMI libraries cache is not a regular directory")
		}
		if verifyXXMILibsCache(destination, version) == nil {
			return x.reconcileVerifiedCacheDLLs(ctx, "xxmi-libs", version, xxmiLibraryFiles)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	source := filepath.Join(externalRoot, "Resources", "Packages", "XXMI")
	manifestBytes, err := readExternalXXMILibrary(ctx, filepath.Join(source, "Manifest.json"), 1<<20)
	if err != nil {
		return err
	}
	manifest, err := decodeXXMILibraryManifest(manifestBytes, version)
	if err != nil {
		return err
	}
	libraries := make(map[string][]byte, len(xxmiLibraryFiles))
	for _, name := range xxmiLibraryFiles {
		data, err := readExternalXXMILibrary(ctx, filepath.Join(source, name), signedLibrarySizeLimit)
		if err != nil {
			return err
		}
		if err := verifyPackageSignature(spectrumPublicKey, manifest.Signatures[name], data); err != nil {
			return fmt.Errorf("verify imported XXMI library %s: %w", name, err)
		}
		libraries[name] = data
	}
	return x.installSignedLibsCache(ctx, cacheRoot, version, manifestBytes, libraries)
}

func readExternalXXMILibrary(ctx context.Context, path string, limit int64) ([]byte, error) {
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return nil, err
	}
	defer release()
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("%s is not a regular file or exceeds size limit", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds size limit", path)
	}
	return data, nil
}
