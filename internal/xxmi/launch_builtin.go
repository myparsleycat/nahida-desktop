package xxmi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/xxmi/gameplatform"
	"nahida.live/desktop/internal/xxmi/inject"
)

// loggingWindowTimeoutSeconds is the least time a launch with 3DMigoto logging waits for the game window.
// The DLL then writes every call it logs straight to disk, which delays the window well past a process
// timeout tuned for normal starts.
const loggingWindowTimeoutSeconds = 300

type LaunchProgress struct {
	Importer    string
	Stage       string
	WarningCode string
	Warning     string
	Optimized   int
	StepFailed  bool
}

func (x *XXMI) emitLaunchProgress(progress LaunchProgress) {
	if x.eventEmit != nil {
		x.eventEmit("xxmi:launch-progress", progress)
	}
}

func (x *XXMI) launchBuiltinGameLocked(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	options LaunchOptions,
	watch *infra.StallWatch,
) (returnErr error) {
	stage := "validate"
	runtimeSource := "xxmi-libs@latest"
	if cfg.Mode == RuntimeLegacy {
		runtimeSource = "legacy@latest"
		if cfg.LegacyRuntime != "" {
			runtimeSource = "legacy@" + cfg.LegacyRuntime
		}
	} else if cfg.XXMIVersion.Pinned != "" {
		runtimeSource = "xxmi-libs@" + normalizeVersion(cfg.XXMIVersion.Pinned)
	}
	runtimeProvider := ""
	// provider is the verified provider release the deployment wrote files from, or nil.
	var provider *providerRelease
	var installedPackage releaseIdentity
	var repair *packageRepair
	rollbackState := "not-started"
	var game builtinGameTarget
	defer func() {
		if infra.IsCancellationError(returnErr) {
			x.emitLaunchProgress(LaunchProgress{Importer: key, Stage: "canceled"})
			return
		}
		if returnErr != nil {
			x.emitLaunchProgress(LaunchProgress{Importer: key, Stage: "failed"})
			returnErr = infra.ReportError(x.log, returnErr, "XXMI.StartGame", infra.Diagnostic{
				Operation: "launch-game", Stage: stage,
				Fields: map[string]any{
					"importer":        key,
					"mode":            cfg.Mode,
					"source":          runtimeSource,
					"provider":        runtimeProvider,
					"rollback":        rollbackState,
					"importerFolder":  cfg.ImporterFolder,
					"gameFolder":      cfg.GameFolder,
					"gameExe":         game.executable,
					"gameProcess":     game.processName,
					"gameLaunch":      cfg.GameLaunch,
					"injectionMethod": cfg.InjectionMethod,
					"packageVersion":  installedPackage.Version,
					"packageSource":   installedPackage.Source,
					"packagePin":      cfg.PackageVersion.Pinned,
					"reshade":         cfg.ReShade.Enabled,
					"optiscaler":      cfg.OptiScaler.Enabled,
				},
			})
		}
	}()
	if watch == nil {
		watch = infra.NewStallWatch(x.log, "XXMI.StartGame", "launch-game", map[string]any{"importer": key})
		defer watch.Stop()
	}
	watch.Stage(stage)
	progress := func(next string) {
		stage = next
		switch next {
		case "pre-launch", "elevate", "inject-launch", "post-load", "confirm-package-repair", "dependencies":
			watch.ExternalStage(next)
		default:
			watch.Stage(next)
		}
		x.emitLaunchProgress(LaunchProgress{Importer: key, Stage: stage})
	}
	warn := func(warning string) {
		x.log.Warn(map[string]any{"importer": key, "stage": stage, "warning": warning}, "XXMI.StartGame")
		x.emitLaunchProgress(LaunchProgress{Importer: key, Stage: stage, Warning: warning})
	}
	if err := x.CheckPendingUpdate(ctx, key); err != nil {
		return err
	}
	if err := x.checkBuiltinLaunch(ctx, key, cfg); err != nil {
		return err
	}

	// Like the reference launcher, the pre-launch command runs before any other launch step, so it can
	// prepare drives, folders, or mods that the later steps read.
	progress("pre-launch")
	hookDir := ""
	if info, err := os.Stat(cfg.GameFolder); err == nil && info.IsDir() {
		hookDir = cfg.GameFolder
	}
	attempt := options.Attempt
	if attempt != nil && attempt.importer != "" {
		bothUnset := attempt.gameFolder == "" && cfg.GameFolder == ""
		if attempt.importer != key || attempt.hook != cfg.RunPreLaunch ||
			(!bothUnset && !platform.SamePathFold(attempt.gameFolder, cfg.GameFolder)) ||
			!platform.SamePathFold(attempt.importerFolder, cfg.ImporterFolder) {
			return ErrPackageRepairChanged
		}
	} else {
		if err := runLaunchHook(ctx, cfg.RunPreLaunch, hookDir); err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				return err
			}
			warn(fmt.Sprintf("Pre-launch command exited with code %d", exit.ExitCode()))
		}
		if attempt != nil {
			*attempt = LaunchAttempt{
				importer:       key,
				hook:           cfg.RunPreLaunch,
				gameFolder:     cfg.GameFolder,
				importerFolder: cfg.ImporterFolder,
			}
		}
	}

	reshadeUsed := cfg.usesReShade()
	if cfg.ReShade.Enabled && !reshadeUsed {
		warn("ReShade needs native injection with the 3DMigoto runtime and was left out of this launch")
	}
	cfg, reshadeWarnings := withoutReplacedReShadeLibraries(cfg)
	for _, warning := range reshadeWarnings {
		warn(warning)
	}

	// One helper lease covers the launch, so importer and game files that need administrator rights
	// and the launch itself share a single UAC prompt.
	lease := elevated.NewFileLease(x.elevated)
	defer func() {
		watch.Stage("release-elevation")
		lease.Release()
	}()

	// Like the reference launcher, a launch that leaves the XXMI DLL out prepares none of the
	// importer's files, so it also does not need them installed.
	migotoDLLUsed, err := x.migotoDLLUsed(ctx, cfg)
	if err != nil {
		return err
	}
	if migotoDLLUsed {
		if _, err := os.Stat(filepath.Join(cfg.ImporterFolder, "d3dx.ini")); err != nil {
			return fmt.Errorf("XXMI_IMPORTER_NOT_INSTALLED: %w", err)
		}
	}
	if err := validateInstalledImporterPackage(key, cfg); err != nil {
		return err
	}
	packageSpec, _ := resolveImporterPackage(key, cfg)
	progress("resolve-game")
	game, err = x.resolveBuiltinGame(ctx, key, cfg, packageSpec)
	cfg.GameFolder = game.folder
	if err != nil {
		return err
	}
	if migotoDLLUsed {
		if err := os.MkdirAll(filepath.Join(cfg.ImporterFolder, "Mods"), 0o700); err != nil {
			return err
		}
	}
	progress("auto-update")
	if !options.Resumed {
		if err := x.autoUpdateForLaunch(ctx, key, lease, options); err != nil {
			if infra.IsCancellationError(err) || IsFileBlock(err) || errors.Is(err, ErrUpdateRollback) {
				return err
			}
			_ = infra.ReportError(x.log, err, "XXMI.StartGame", infra.Diagnostic{
				Severity: infra.DiagnosticWarn, Operation: "launch-game", Stage: stage,
				Fields: map[string]any{"importer": key},
			})
			x.emitLaunchProgress(LaunchProgress{Importer: key, Stage: stage, StepFailed: true})
		}
	}
	progress("launch-guard")
	if err := x.CheckPendingUpdate(ctx, key); err != nil {
		return err
	}
	if x.desktopUpdates != nil {
		current, err := x.GetImporterConfig(ctx, key)
		if err != nil {
			return err
		}
		cfg.XXMIVersion, cfg.LibsProvider, cfg.CustomDLL = current.XXMIVersion, current.LibsProvider, current.CustomDLL
		cfg.Migoto.UnsafeMode = current.Migoto.UnsafeMode
		cfg.PackageVersion = current.PackageVersion
		if err := validateInstalledImporterPackage(key, cfg); err != nil {
			return err
		}
	}
	// An importer that follows the latest package passes the pin check without one, and 3DMigoto then loads the
	// mods without the package they depend on. Checked after the auto-update, which may have installed it.
	if migotoDLLUsed {
		installedPackage, err = x.packageForLaunch(ctx, cfg, packageSpec)
		if err != nil {
			if !errors.Is(err, ErrPackageRepairRequired) || options.ConfirmPackageRepair == nil {
				stage = "verify-package"
				return err
			}
			repair, err = newPackageRepair(cfg, installedPackage)
			if err != nil {
				return err
			}
		}
	}
	guards, err := x.launchGuards(ctx)
	if err != nil {
		return err
	}
	if options.IgnoreSmoothMotion {
		guards.smoothMotion = false
	}

	// Mods do not render with DCR on, so it is turned off without asking whenever the XXMI DLL is loaded.
	// Unlike the reference launcher, this does not depend on ConfigureGame: DCR is all that option
	// would control for GIMI, and leaving it on only breaks mods silently.
	checkDCR := key == "GIMI" && migotoDLLUsed && guards.dcr
	if checkDCR {
		err := x.launchSettings.disableGIMIDCR(ctx)
		if err != nil && !errors.Is(err, errGimiDCRUnreadable) {
			return err
		}
		if err != nil {
			x.notifyLaunchWarning(key, launchWarning{code: launchWarningGimiDCRUnreadable, err: err})
			// The guard would only fail the same read again and warn twice.
			checkDCR = false
		}
	}
	blockerTarget := game.executable
	if blockerTarget == "" {
		blockerTarget = game.processName
	}
	launchSettings := x.builtinLaunchSettings(cfg, migotoDLLUsed, guards)
	if err := x.rejectLaunchBlockersFrom(ctx, key, blockerTarget, checkDCR, launchSettings); err != nil {
		return err
	}
	if migotoDLLUsed {
		if warning := x.dx12Warning(ctx, cfg); warning != nil {
			x.notifyLaunchWarning(key, *warning)
		}
	}
	if x.elevated == nil {
		return errors.New("XXMI_ELEVATION_DENIED: elevated helper is unavailable")
	}
	if migotoDLLUsed {
		if repair != nil {
			progress("confirm-package-repair")
			if err := options.ConfirmPackageRepair(ctx, key, installedPackage.Version); err != nil {
				return err
			}
			progress("repair-package")
			if err := x.repairLaunchPackage(ctx, key, repair, lease); err != nil {
				return &PackageRepairError{Err: err}
			}
		}
		if attempt == nil || !attempt.deletesDone {
			progress("xcmd-prelaunch")
			skipped, err := executeXcmdDeletes(ctx, cfg.ImporterFolder, cfg.ImporterFolder, "PreLaunch")
			if err != nil {
				return err
			}
			if len(skipped) > 0 {
				warn(
					"Skipped auto_update.xcmd deletes through a symbolic link or junction: " + strings.Join(
						skipped,
						", ",
					),
				)
			}
			if attempt != nil {
				attempt.deletesDone = true
			}
		}
		progress("ensure-runtime")
		progress("deploy-runtime")
		rollbackState = "not-attempted"
		deployment, err := x.deployRuntime(ctx, key, cfg, runtimeDeploy)
		if err != nil {
			return err
		}
		provider = deployment.provider
		if data, err := os.ReadFile(filepath.Join(cfg.ImporterFolder, runtimeManifestName)); err == nil {
			var deployed runtimeManifest
			if json.Unmarshal(data, &deployed) == nil && deployed.Source != "" {
				runtimeSource = deployed.Source
				runtimeProvider = deployed.Provider
			}
		}
		for _, warning := range deployment.warnings {
			x.log.Warn(map[string]any{"importer": key, "warning": warning}, "XXMI.StartGame")
		}
		progress("validate-runtime")
		if err := validateLaunchRuntime(cfg, deployment); err != nil {
			return fmt.Errorf(LaunchBlockerRuntime+": %w", err)
		}
		if err := x.validateDeployment(ctx, key, cfg, provider, installedPackage); err != nil {
			return err
		}
		var providerINI []byte
		if provider != nil && runtimeProvider == provider.id() {
			providerINI = provider.files[providerININame]
		}
		progress("update-ini")
		if err := x.updateLaunchINI(ctx, key, cfg, game.processName, providerINI); err != nil {
			return err
		}

		// The runtimes are updated after the d3d11.dll that picks their variant is deployed, and before the
		// optimizer reads the Mods folder. A failure leaves the installed files for this launch.
		x.mu.RLock()
		updateModRuntimes := x.modRuntimeUpdate
		x.mu.RUnlock()
		if updateModRuntimes != nil && cfg.AutoUpdateModRuntimes {
			progress("mod-runtimes")
			if err := updateModRuntimes(ctx, key); err != nil {
				if infra.IsCancellationError(err) || IsFileBlock(err) {
					return err
				}
				_ = infra.ReportError(x.log, err, "XXMI.StartGame", infra.Diagnostic{
					Severity: infra.DiagnosticWarn, Operation: "launch-game", Stage: stage,
					Fields: map[string]any{"importer": key},
				})
				x.emitLaunchProgress(LaunchProgress{Importer: key, Stage: stage, StepFailed: true})
			}
		}
		if len(cfg.Dependencies) > 0 || options.AskDependencies != nil && rendererBeyondD3D11(key, cfg) {
			progress("dependencies")
			if err := x.prepareDependencies(ctx, key, cfg, options.AskDependencies, warn); err != nil {
				return fmt.Errorf("prepare dependencies: %w", err)
			}
		}
		if cfg.IniOptimizer.Enabled {
			progress("ini-optimizer")
			input := OptimizeModsInput{Importer: key, ResetCache: cfg.IniOptimizer.ResetCache}
			var unreadable []string
			skipped := func(path string, _ error) {
				if !slices.Contains(unreadable, path) {
					unreadable = append(unreadable, path)
				}
			}
			report, err := x.optimizeMods(ctx, input, skipped)
			var restorable, excluded []string
			if err == nil && len(unreadable) > 0 {
				restorable, excluded = filterImporterAccessPaths(cfg.ImporterFolder, unreadable)
				if len(excluded) > 0 {
					x.log.Warn(map[string]any{
						"importer": key, "paths": excluded,
						"warning": "Paths could not be resolved within the importer or Mods folders",
					}, "XXMI.StartGame")
				}
			}

			// The launch asks for administrator rights anyway, so the same consent gives the files back and
			// the optimizer runs again over them. Without it they stay skipped. A restored library can add a
			// namespace that mods cached by earlier runs duplicate, so the rerun ignores the cache.
			if len(restorable) > 0 {
				restoreErr := x.restoreImporterAccess(ctx, lease, restorable)
				if restoreErr != nil && infra.IsCancellationError(restoreErr) {
					return restoreErr
				}
				if restoreErr != nil {
					_ = infra.ReportError(x.log, restoreErr, "XXMI.StartGame", infra.Diagnostic{
						Severity: infra.DiagnosticWarn, Operation: "restore-importer-access", Stage: stage,
						Fields: map[string]any{"importer": key, "paths": restorable},
					})
				} else {
					unreadable = excluded
					input.ResetCache = true
					retried, retryErr := x.optimizeMods(ctx, input, skipped)
					report.Changes = append(report.Changes, retried.Changes...)
					err = retryErr
				}
			}
			if err != nil {
				return fmt.Errorf("optimize %s INI files: %w", key, err)
			}
			if len(unreadable) > 0 {
				warn("INI optimizer skipped files this app is not allowed to read: " + strings.Join(unreadable, ", "))
			}
			x.emitLaunchProgress(LaunchProgress{Importer: key, Stage: stage, Optimized: len(report.Changes)})
		}
	}

	progress("game-tweaks")
	publish := &gameFilePublisher{
		apply: func(ctx context.Context, ops []elevated.FileOp) error {
			return elevationDenied(lease.Apply(ctx, ops))
		},
		reportCleanup: func(err error) { x.reportCleanup(err, "game-tweaks") },
	}
	if err := initializeGameLaunch(ctx, key, cfg, migotoDLLUsed, publish); err != nil {
		return err
	}
	x.mu.RLock()
	client := x.client
	x.mu.RUnlock()
	if key == "WWMI" && cfg.WWMI != nil && cfg.WWMI.RetiredEngineOptionsPending && migotoDLLUsed &&
		cfg.GameFolder != "" && cfg.GameLaunch != "Custom" && cfg.GameLaunch != "Manual" {
		// initializeGameLaunch just removed the retired Engine.ini options; later launches keep
		// whatever the user adds there.
		if err := client.XXMIImporters.SetConfigFlag(
			ctx, key, "$.wwmi.retiredEngineOptionsPending", false,
		); err != nil {
			warn("Engine.ini cleanup was not recorded: " + err.Error())
		}
	}
	fpsUnlockerFolder := ""
	if usesFPSUnlocker(cfg) {
		fpsUnlockerFolder, err = x.prepareFPSUnlocker(ctx, cfg, game.executable, warn)
		if err != nil {
			return fmt.Errorf("GIMI_FPS_UNLOCKER_CONFIG_FAILED: %w", err)
		}
	}
	var preload []string
	if cfg.OptiScaler.Enabled {
		if !cfg.SupportsPreload() {
			warn("OptiScaler needs native injection with the 3DMigoto runtime and was left out of this launch")
		} else {
			progress("optiscaler")
			module, err := x.prepareOptiScaler(ctx, key, cfg, game.executable, reshadeUsed)
			if err != nil {
				return err
			}
			preload = append(preload, module)
		}
	}
	if reshadeUsed {
		progress("reshade")
		reshadeModule, err := x.reshade.PrepareLaunch(ctx, key)
		if err != nil {
			return err
		}
		preload = append(preload, reshadeModule)
	}
	if cfg.GameLaunch == "Steam" {
		progress("platform-options")
		if cfg.ConfigurePlatformLaunchOptions && skipsPlatformGameLauncher(key, cfg) && game.executable == "" {
			x.notifyLaunchWarning(key, launchWarning{
				code: launchWarningLauncherNotSkipped,
				err:  errors.New("game executable was not found in the Steam installation"),
			})
		}
		options := platformCommandLine(key, cfg, game.executable)
		if err := x.prepareSteamLaunch(ctx, game.store, options, cfg.ConfigurePlatformLaunchOptions); err != nil {
			return err
		}
	}
	progress("elevate")
	if err := elevationDenied(lease.Hold(ctx)); err != nil {
		return err
	}
	launchSpec, err := x.builtinLaunchSpec(
		ctx, key, cfg, game.executable, game.processName, game.parentExe, fpsUnlockerFolder, migotoDLLUsed, provider,
	)
	if err != nil {
		return err
	}
	if len(preload) > 0 {
		launchSpec.PreloadDLLs = preload
		if cfg.OptiScaler.Enabled {
			launchSpec.ExtraDLLs = slices.DeleteFunc(launchSpec.ExtraDLLs, isOptiScalerModule)
		}

		// A window hook loads the XXMI DLL whenever the game first handles a message, which cannot be
		// ordered after the preloaded modules.
		if launchSpec.InjectMode == "Hook" {
			launchSpec.InjectMode, launchSpec.UseHook = "Inject", false
		}
		if err := x.useExtraDLLInjector(ctx, cfg, &launchSpec); err != nil {
			return err
		}
	}
	if game.usesPlatform {
		game.store.apply(&launchSpec, cfg)
	}
	if migotoDLLUsed {
		gameDir := ""
		if game.executable != "" {
			gameDir = filepath.Dir(game.executable)
		}
		session, err := x.recordDiagnosticsLaunch(
			ctx, key, cfg.ImporterFolder, launchSpec.WorkDir, gameDir, cfg.GameFolder, cfg.ImporterFolder,
		)
		if infra.IsCancellationError(err) {
			return err
		}
		if err != nil {
			warn("Logging session launch was not recorded: " + err.Error())
		}
		if session || cfg.Migoto.verboseLogging() {
			launchSpec.WindowTimeoutSeconds = max(launchSpec.TimeoutSeconds, loggingWindowTimeoutSeconds)
		}
	}
	progress("inject-launch")
	if options.OnWait != nil {
		stop, err := launchSpec.WatchWait(options.OnWait)
		if err != nil {
			return fmt.Errorf("watch game start: %w", err)
		}
		defer stop()
	}
	var result inject.LaunchResult
	switch cfg.GameLaunch {
	case "Epic":
		uri := game.store.epicApp.LaunchURI(platformCommandLine(key, cfg, game.executable))
		result, err = x.launchWithURI(ctx, launchSpec, uri)
	case "Nexon":
		result, err = x.launchWithURI(ctx, launchSpec, gameplatform.NexonLaunchURI(packageSpec.nexonGameID))
	default:
		result, err = x.elevated.LaunchXXMI(ctx, launchSpec)
		err = dispatchedError(err)
	}
	if err != nil {
		return err
	}
	if game.executable != "" {
		hookDir = filepath.Dir(game.executable)
	}
	x.finishBuiltinLaunch(ctx, key, cfg, result, hookDir, client, progress, warn)
	return nil
}

func (x *XXMI) checkBuiltinLaunch(ctx context.Context, key string, cfg ImporterConfig) error {
	if !cfg.Enabled {
		return errors.New("XXMI_NOT_CONFIGURED")
	}
	if err := ValidateImporterSettings(key, cfg); err != nil {
		return err
	}
	if err := validateInstalledImporterPackage(key, cfg); err != nil {
		return err
	}

	// The question is asked before the pre-launch command so answering it does not run that command twice.
	if wwmiResourceTierArgument(key, cfg) != "" && !cfg.WWMI.ResourceTierDecided {
		return errWWMIResourceTierUndecided
	}
	if d3d11ModeNoticeRequired(key, cfg) {
		return errD3D11ModeNoticeRequired
	}
	if key == "APMI" {
		processes, err := x.processSnapshot(ctx)
		if err != nil {
			return fmt.Errorf("snapshot APMI game processes: %w", err)
		}
		if slices.ContainsFunc(
			cfg.gameProcessNames(key),
			func(name string) bool { return processes[strings.ToLower(name)] },
		) {
			return errors.New("XXMI_GAME_RUNNING")
		}
		// The game is resolved again after the pre-launch command, which may change what is installed.
		if _, err := x.resolveAPMIGame(ctx, cfg); err != nil {
			return err
		}
	}
	return nil
}

type builtinGameTarget struct {
	folder       string
	executable   string
	processName  string
	parentExe    string
	usesPlatform bool
	store        platformLaunch
}

func (x *XXMI) resolveBuiltinGame(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	packageSpec importerPackageSpec,
) (builtinGameTarget, error) {
	game := builtinGameTarget{
		folder:       cfg.GameFolder,
		usesPlatform: cfg.GameLaunch == "Steam" || cfg.GameLaunch == "Epic",
	}
	if game.usesPlatform {
		// A store client knows where it installed the game, so the configured game folder is not consulted.
		resolved, err := x.resolvePlatformLaunch(key, cfg)
		if err != nil {
			return game, err
		}
		game.store, cfg.GameFolder = resolved, resolved.installDir
		game.folder = cfg.GameFolder
	}
	if cfg.GameLaunch == "Nexon" && !x.nexonInstalled() {
		return game, fmt.Errorf("%w: Nexon Game Manager is not installed", errPlatformNotFound)
	}
	findGame := validateGameFolder
	if game.usesPlatform {
		findGame = findStoreGameFolder
	}
	if key == "APMI" {
		lookup := cfg
		if cfg.GameLaunch == "Nexon" {
			lookup.GameProcessExe = packageSpec.nexonExeName
		}
		target, err := x.resolveAPMIGame(ctx, lookup)
		if err != nil {
			return game, err
		}
		game.executable, game.processName = target.executable, target.processName
		cfg.GameFolder = ""
		if game.executable != "" {
			cfg.GameFolder = filepath.Dir(game.executable)
			// Neither a manual nor a Nexon launch runs the executable from the game folder, so a game folder
			// that overlaps the importer folder only skips the steps that edit game files.
			if err := ValidateImporterSettings(key, cfg); err != nil {
				x.log.Warn(map[string]any{
					"importer":   key,
					"stage":      "resolve-game",
					"gameLaunch": cfg.GameLaunch,
					"gameFolder": cfg.GameFolder,
					"gameExe":    game.executable,
					"error":      err.Error(),
				}, "XXMI.StartGame")
				cfg.GameFolder, game.executable = "", ""
			}
		}
	} else {
		found, err := findGame(ctx, key, cfg.GameFolder, packageSpec)
		if err == nil {
			cfg.GameFolder = found.Path
			err = ValidateImporterSettings(key, cfg)
		}
		switch {
		case err == nil:
			game.executable = found.ExePath
		case cfg.GameLaunch == "Direct":
			game.folder = cfg.GameFolder
			return game, fmt.Errorf(LaunchBlockerGameFolder+": %w", err)
		default:
			// Only a direct launch runs the executable from the game folder. A store install with an
			// unexpected layout, or one that overlaps the importer folder, still launches; it just
			// skips the steps that edit game files.
			x.log.Warn(map[string]any{
				"importer": key, "stage": "resolve-game", "gameLaunch": cfg.GameLaunch, "gameFolder": cfg.GameFolder,
				"error": err.Error(),
			}, "XXMI.StartGame")
			cfg.GameFolder = ""
		}
		game.processName = launchProcessName(cfg, packageSpec, game.executable)
	}
	game.folder = cfg.GameFolder
	parentExe, err := x.efmiParentExe(key, cfg, game.executable)
	game.parentExe = parentExe
	return game, err
}

func (x *XXMI) finishBuiltinLaunch(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	result inject.LaunchResult,
	hookDir string,
	client *db.Client,
	progress, warn func(string),
) {
	if cfg.GameLaunch == "Nexon" {
		x.startCloseAfterLaunch(key, cfg.CloseAfterLaunch, result.PID)
	}
	for _, warning := range result.Warnings {
		warn(warning)
	}
	if result.LateWindow {
		x.notifyLaunchWarning(key, launchWarning{
			code: launchWarningLateWindow,
			err:  fmt.Errorf("game window did not appear within the window wait (PID %d)", result.PID),
		})
	}

	// The game is already running, so later failures are reported as warnings instead of a failed launch.
	progress("post-load")
	if err := runLaunchHook(ctx, cfg.RunPostLoad, hookDir); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			warn(fmt.Sprintf("Post-load command exited with code %d", exit.ExitCode()))
		} else {
			warn("Post-load command failed: " + err.Error())
		}
	}
	progress("finish")
	if err := client.XXMIImporters.IncrementLaunchCount(ctx, key); err != nil {
		warn("Launch count was not updated: " + err.Error())
	}
	x.log.Info(fmt.Sprintf("Started %s (PID: %d, verified: %t)", key, result.PID, result.InjectionVerified),
		"XXMI.StartGame")
}

func filterImporterAccessPaths(importerFolder string, paths []string) (allowed, excluded []string) {
	// Unresolved roots stay empty and cannot authorize a path.
	importer, _ := platform.FinalPath(importerFolder)
	mods, _ := platform.FinalPath(filepath.Join(importerFolder, "Mods"))
	for _, path := range paths {
		// Match restoreImporterAccess: the parent resolves even when the entry cannot be opened.
		// The elevated helper rejects leaf links and hard links before changing their permissions.
		folder, err := platform.FinalPath(filepath.Dir(path))
		if err != nil {
			excluded = append(excluded, path)
			continue
		}
		target := filepath.Join(folder, filepath.Base(path))
		if platform.SameOrChildPath(importer, target) || platform.SameOrChildPath(mods, target) {
			allowed = append(allowed, target)
		} else {
			excluded = append(excluded, path)
		}
	}
	return allowed, excluded
}

// elevationDenied gives a helper that could not be started the code the renderer explains, and
// leaves a file request the running helper refused as it is.
func elevationDenied(err error) error {
	var acquire *elevated.AcquireError
	if errors.As(err, &acquire) {
		return fmt.Errorf("XXMI_ELEVATION_DENIED: %w", err)
	}
	return err
}

func (x *XXMI) acquireImporter(key string) bool {
	key = strings.ToUpper(strings.TrimSpace(key))
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.busy[key] {
		return false
	}
	if x.busy == nil {
		x.busy = make(map[string]bool)
	}
	x.busy[key] = true
	return true
}

// HoldImporter keeps launches and other operations on the importer from starting until release is called.
// The holder must not call methods that take the importer themselves, such as StartGame or RestoreOfficialDLL.
// Config saves made during the hold skip writing d3dx.ini, so release writes it once the importer is free.
func (x *XXMI) HoldImporter(importer string) (release func(), err error) {
	key := strings.ToUpper(strings.TrimSpace(importer))
	if !x.acquireImporter(key) {
		return nil, errors.New("XXMI_BUSY")
	}
	return func() {
		x.releaseImporter(key)
		x.syncSettingsINI(context.Background(), key, "XXMI.HoldImporter")
	}, nil
}

func (x *XXMI) releaseImporter(key string) {
	key = strings.ToUpper(strings.TrimSpace(key))
	x.mu.Lock()
	delete(x.busy, key)
	x.mu.Unlock()
	x.wakeDefenderWatch()
}

// withoutReplacedReShadeLibraries returns cfg as a launch with the built-in ReShade runs it, along with a
// warning for each change. Whether the launch loads the XXMI DLL depends on the result.
func withoutReplacedReShadeLibraries(cfg ImporterConfig) (ImporterConfig, []string) {
	if !cfg.usesReShade() || !cfg.ExtraLibraries.Enabled {
		return cfg, nil
	}

	// Libraries left from a manual ReShade setup would load a second copy of it.
	var warnings []string
	kept := make([]string, 0, len(cfg.ExtraLibraries.Paths))
	wrapperSkipped := false
	for _, library := range cfg.ExtraLibraries.Paths {
		name := filepath.Base(library)
		wrapper := strings.EqualFold(name, "RabbitWrapper.dll")
		if !wrapper && !strings.EqualFold(name, "ReShade64.dll") {
			kept = append(kept, library)
			continue
		}
		wrapperSkipped = wrapperSkipped || wrapper
		warnings = append(warnings, "Skipped an extra library that the built-in ReShade replaces: "+library)
	}
	cfg.ExtraLibraries.Paths = kept

	// That setup bypasses XXMI DLL injection because the wrapper loads the DLL itself. Without the
	// wrapper nothing would, so this launch injects it.
	if wrapperSkipped && cfg.XXMIDLLInjectMode == "Bypass" {
		cfg.XXMIDLLInjectMode = "Inject"
		warnings = append(
			warnings, "XXMI DLL injection was switched from Bypass to Inject for this launch so mods still load",
		)
	}
	return cfg, warnings
}

func wwmiBinaryFolder(folder string) string {
	return filepath.Join(folder, "Client", "Binaries", "Win64")
}

func (x *XXMI) builtinLaunchSpec(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	gameExe, processName, parentExe, fpsUnlockerFolder string,
	migotoDLLUsed bool,
	provider *providerRelease,
) (inject.LaunchSpec, error) {
	// Nothing is deployed for a launch that leaves the XXMI DLL out, so it has no manifest to read.
	var deployed runtimeManifest
	var err error
	if migotoDLLUsed {
		data, err := os.ReadFile(filepath.Join(cfg.ImporterFolder, runtimeManifestName))
		if err != nil {
			return inject.LaunchSpec{}, err
		}
		if err := json.Unmarshal(data, &deployed); err != nil {
			return inject.LaunchSpec{}, err
		}
	}
	// The helper needs a working directory even when it starts nothing itself.
	workDir := cfg.ImporterFolder
	if gameExe != "" && key != "ZZMI" {
		// Zenless Zone Zero crashes at the login screen when started from its own folder.
		workDir = filepath.Dir(gameExe)
	}
	if key == "SRMI" && cfg.GameLaunch == "Direct" && gameExe != "" && epicHoYoPlayInstall(gameExe) {
		// The Epic Games build of Honkai: Star Rail stops at the login screen when started from its own
		// folder.
		workDir = filepath.Dir(filepath.Dir(workDir))
	}
	spec := inject.LaunchSpec{
		Mode: inject.RuntimeMode(cfg.Mode), ProcessName: processName, StartExe: gameExe,
		WorkDir: workDir, StartMethod: cfg.ProcessStartMethod, Priority: cfg.ProcessPriority,
		InjectMode: cfg.XXMIDLLInjectMode, UseHook: cfg.XXMIDLLInjectMode == "Hook",
		TimeoutSeconds:  cfg.ProcessTimeout,
		InjectionMethod: cfg.InjectionMethod,
		ParentExe:       parentExe,
	}
	if migotoDLLUsed {
		spec.ModuleDLL = filepath.Join(cfg.ImporterFolder, "d3d11.dll")
	}
	if cfg.UseLaunchOptions {
		spec.StartArgs, err = splitLaunchOptions(cfg.LaunchOptions)
		if err != nil {
			return inject.LaunchSpec{}, fmt.Errorf("parse launch options: %w", err)
		}
	}
	if key == "WWMI" && cfg.UseLaunchOptions && gameExe != "" {
		spec.StartExe = filepath.Join(
			wwmiBinaryFolder(filepath.Dir(gameExe)), "Client-Win64-Shipping.exe",
		)
		spec.WorkDir = filepath.Dir(spec.StartExe)
	}
	if tier := wwmiResourceTierArgument(key, cfg); tier != "" {
		spec.StartArgs = append(spec.StartArgs, tier)
	}
	if renderer := rendererSwitch(key, cfg); renderer != "" {
		spec.StartArgs = append([]string{renderer}, spec.StartArgs...)
	}
	if key == "APMI" && cfg.GameLaunch == "Direct" {
		// The Japanese client expects the argument the Yostar launcher starts it with, whatever the launch options.
		spec.StartArgs = append([]string{"-start=azurpromilia_launcher"}, spec.StartArgs...)
	}
	if usesFPSUnlocker(cfg) {
		// The folder prepareFPSUnlocker configured, so the unlocker started is the one its config was written to.
		if fpsUnlockerFolder == "" {
			return inject.LaunchSpec{}, errors.New("GI FPS Unlocker folder was not prepared")
		}
		spec.StartExe = filepath.Join(fpsUnlockerFolder, "unlockfps_nc.exe")
		spec.WorkDir = fpsUnlockerFolder
		spec.StartArgs = nil
	}
	switch cfg.GameLaunch {
	case "Custom":
		spec.CustomLaunchCmd = cfg.CustomLaunch.Command
	case "Nexon":
		// launchWithURI asks Nexon Game Manager for the game, so the helper starts nothing itself.
		spec.StartExe, spec.StartArgs = "", nil
	case "Manual":
		// The helper starts nothing and waits for the user to launch the game.
		spec.StartMethod = "Manual"
	}
	if spec.InjectionMethod == "Native" {
		spec.UseHook = false
		if spec.InjectMode != "Bypass" {
			spec.InjectMode = "Inject"
		}
	}
	if cfg.ExtraLibraries.Enabled {
		spec.ExtraDLLs, err = x.resolveExtraDLLPaths(ctx, cfg.ExtraLibraries.Paths)
		if err != nil {
			return inject.LaunchSpec{}, err
		}
	}
	if spec.InjectionMethod == "Native" {
		return spec, nil
	}
	if cfg.Mode == RuntimeXXMI && migotoDLLUsed {
		if provider != nil && provider.selfContained() {
			spec.LoaderDLL = provider.launchFile(providerLoaderName)
			return spec, nil
		}
		cacheRoot, err := x.cacheRoot()
		if err != nil {
			return inject.LaunchSpec{}, err
		}
		folder, err := runtimeLibsFolder(cacheRoot, deployed.Source)
		if err != nil {
			return inject.LaunchSpec{}, fmt.Errorf(LaunchBlockerRuntime+": %w", err)
		}
		spec.LoaderDLL, err = verifiedLaunchFile(filepath.Join(folder, providerLoaderName))
		if err != nil {
			return inject.LaunchSpec{}, err
		}
		return spec, nil
	}
	if cfg.Mode != RuntimeXXMI && spec.InjectMode != "Bypass" {
		spec.LegacyLoader, err = verifiedLaunchFile(filepath.Join(cfg.ImporterFolder, "3DMigoto Loader.exe"))
		if err != nil {
			return inject.LaunchSpec{}, err
		}
	}

	if err := x.useExtraDLLInjector(ctx, cfg, &spec); err != nil {
		return inject.LaunchSpec{}, err
	}
	return spec, nil
}

// epicHoYoPlayInstall reports whether the game was installed by the HoYoPlay launcher that the Epic Games
// Store ships, using the two marks the reference launcher looks for: launcher_epic.exe two folders above the
// game folder, or a config.ini beside the executable with a value naming Epic.
func epicHoYoPlayInstall(gameExe string) bool {
	folder := filepath.Dir(gameExe)
	if fileExists(filepath.Join(filepath.Dir(filepath.Dir(folder)), "launcher_epic.exe")) {
		return true
	}

	path := filepath.Join(folder, "config.ini")
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range modini.Entries(string(data)) {
		if line.Kind == modini.Assignment && !strings.Contains(line.Value, "=") &&
			strings.Contains(strings.ToLower(line.Value), "epic") {
			return true
		}
	}
	return false
}

// useExtraDLLInjector names the XXMI injector for a launch that injects extra or preloaded DLLs
// without a deployed XXMI runtime to take it from, caching its libraries first when they are missing.
func (x *XXMI) useExtraDLLInjector(ctx context.Context, cfg ImporterConfig, spec *inject.LaunchSpec) error {
	if spec.InjectionMethod == "Native" || spec.LoaderDLL.Path != "" ||
		len(spec.ExtraDLLs)+len(spec.PreloadDLLs) == 0 {
		return nil
	}
	if cfg.Mode == RuntimeXXMI {
		// Only a self-contained provider release is fetched for its injector. One that cannot be resolved here
		// falls back to the signed injector.
		if selfContained, err := x.deploysSelfContainedProvider(ctx, cfg); err == nil && selfContained {
			provider, err := x.providerRuntimeRelease(ctx, cfg)
			if err != nil {
				return err
			}
			if provider != nil {
				spec.LoaderDLL = provider.launchFile(providerLoaderName)
				return nil
			}
		}
	}
	version, err := x.legacyInjectorVersion(ctx, cfg)
	if err != nil {
		return err
	}
	cacheRoot, err := x.cacheRoot()
	if err != nil {
		return err
	}
	cacheFolder := filepath.Join(cacheRoot, "packages", "xxmi-libs", version)
	if err := x.EnsureLibsVersion(ctx, version); err != nil {
		if info, statErr := os.Stat(cacheFolder); statErr == nil && info.IsDir() {
			return fmt.Errorf(LaunchBlockerRuntime+": %w", err)
		}
		return err
	}
	spec.LoaderDLL, err = verifiedLaunchFile(filepath.Join(cacheFolder, "3dmloader.dll"))
	return err
}

// legacyInjectorVersion returns the signed libraries release whose injector useExtraDLLInjector takes for a launch
// without a deployed XXMI runtime.
func (x *XXMI) legacyInjectorVersion(ctx context.Context, cfg ImporterConfig) (string, error) {
	pin, _, err := x.libsPin(ctx, cfg)
	if err != nil {
		return "", err
	}
	if version := x.selectedLegacyInjectorVersion(ctx, cfg, pin); version != "" {
		return version, nil
	}
	// Nothing is cached until a launch deploys the XXMI runtime, which this one does not.
	return x.resolveLibsVersion(ctx, cfg)
}

// errWWMIResourceTierUndecided stops the first direct WWMI launch until the user picks the resource
// quality.
var errWWMIResourceTierUndecided = errors.New(LaunchBlockerResourceTier)

// errD3D11ModeNoticeRequired stops the first Epic Games launch of a game that needs DirectX 11
// until the user has seen how to turn it on.
var errD3D11ModeNoticeRequired = errors.New(LaunchBlockerD3D11Mode)

// d3d11ModeNoticeRequired reports whether the launch still owes the DirectX 11 reminder. The games'
// official launchers, which Epic Games opens first, pick the renderer themselves. The launcher of
// Zenless Zone Zero has no such choice, so ZZMI owes none.
func d3d11ModeNoticeRequired(key string, cfg ImporterConfig) bool {
	return cfg.GameLaunch == "Epic" && (key == "WWMI" || key == "EFMI") && !cfg.SkipD3D11Switch &&
		!cfg.D3D11ModeNoticeShown
}

// rendererSwitch returns the argument that picks the renderer of the importer's game: DirectX 11 unless
// the user turned that off, or "" when the game has no such argument or is left to pick for itself.
func rendererSwitch(key string, cfg ImporterConfig) string {
	switch {
	case key == "ZZMI" && cfg.SkipD3D11Switch:
		// Zenless Zone Zero picks DirectX 11 on its own, so leaving the argument out changes nothing.
		return "-use-d3d12"
	case cfg.SkipD3D11Switch:
		return ""
	case key == "WWMI":
		return "-dx11"
	case key == "EFMI" || key == "ZZMI":
		return "-force-d3d11"
	}
	return ""
}

// rendererBeyondD3D11 reports whether the importer's game is left to pick its renderer, or asked for DirectX 12,
// so it may render with DirectX 12 or Vulkan.
func rendererBeyondD3D11(key string, cfg ImporterConfig) bool {
	return cfg.SkipD3D11Switch && (key == "WWMI" || key == "EFMI" || key == "ZZMI")
}

// wwmiResourceTierArgument returns the resource quality argument Wuthering Waves needs to load, or ""
// when the launch does not pass one. Launch options that already name a quality are left alone.
func wwmiResourceTierArgument(key string, cfg ImporterConfig) string {
	if key != "WWMI" || cfg.WWMI == nil || cfg.GameLaunch != "Direct" {
		return ""
	}
	if cfg.UseLaunchOptions && strings.Contains(cfg.LaunchOptions, "krqlv") {
		return ""
	}
	return "-krqlv=" + strings.ToLower(cfg.WWMI.ResourceTier)
}

// usesFPSUnlocker reports whether the launch starts the game through the Genshin FPS unlocker,
// which can only wrap a game executable this app starts itself.
func usesFPSUnlocker(cfg ImporterConfig) bool {
	return cfg.GIMI != nil && cfg.GIMI.UnlockFPS && cfg.GameLaunch == "Direct"
}

// launchProcessName resolves the image name to inject into: the importer's process executable,
// the executable found in the game folder, and finally the importer's first game executable.
// Like the reference launcher, the override only applies while no game executable is located.
func launchProcessName(cfg ImporterConfig, spec importerPackageSpec, gameExe string) string {
	switch {
	case cfg.GameProcessExe != "" && gameExe == "":
		return cfg.GameProcessExe
	case len(spec.processNames) > 0:
		return spec.processNames[0]
	case gameExe != "":
		return filepath.Base(gameExe)
	case len(spec.gameExeNames) > 0:
		return spec.gameExeNames[0]
	}
	return ""
}

func (x *XXMI) resolveExtraDLLPaths(ctx context.Context, paths []string) ([]string, error) {
	resolved := append([]string(nil), paths...)
	var root *string
	for i, library := range resolved {
		if filepath.IsAbs(library) {
			continue
		}
		if root == nil {
			var err error
			root, err = x.GetXXMIPath(ctx)
			if err != nil {
				return nil, err
			}
		}
		resolved[i] = filepath.Join(*root, library)
	}
	return resolved, nil
}

func (x *XXMI) migotoDLLUsed(ctx context.Context, cfg ImporterConfig) (bool, error) {
	if cfg.XXMIDLLInjectMode != "Bypass" {
		return true, nil
	}
	if !cfg.ExtraLibraries.Enabled {
		return false, nil
	}
	paths, err := x.resolveExtraDLLPaths(ctx, cfg.ExtraLibraries.Paths)
	if err != nil {
		return false, err
	}
	moduleDLL := filepath.Join(cfg.ImporterFolder, "d3d11.dll")
	for _, path := range paths {
		if strings.EqualFold(filepath.Clean(path), moduleDLL) {
			return true, nil
		}
	}
	return false, nil
}

// builtInDLLConfig returns the importer's config and, when the built-in launcher would not load its XXMI d3d11.dll,
// the reason: diagnosticsExternalLauncher, diagnosticsNotConfigured, diagnosticsRuntime or diagnosticsDLLBypassed.
// Features served by that DLL are unavailable for any of them.
func (x *XXMI) builtInDLLConfig(ctx context.Context, key string) (ImporterConfig, string, error) {
	external, err := x.usesExternalLauncher(ctx)
	if err != nil {
		return ImporterConfig{}, "", err
	}
	if external {
		return ImporterConfig{}, diagnosticsExternalLauncher, nil
	}
	cfg, err := x.GetImporterConfig(ctx, key)
	if err != nil {
		return cfg, "", err
	}
	switch {
	case !cfg.Enabled:
		return cfg, diagnosticsNotConfigured, nil
	case cfg.Mode != RuntimeXXMI:
		return cfg, diagnosticsRuntime, nil
	}
	used, err := x.migotoDLLUsed(ctx, cfg)
	if err != nil {
		return cfg, "", err
	}
	if !used {
		return cfg, diagnosticsDLLBypassed, nil
	}
	return cfg, "", nil
}

// launchFile names a file of the release for the injector, which checks it against the verified contents.
func (r *providerRelease) launchFile(name string) inject.VerifiedFile {
	return inject.VerifiedFile{Path: filepath.Join(r.folder, name), SHA256: hashBytes(r.files[name])}
}

func verifiedLaunchFile(path string) (inject.VerifiedFile, error) {
	file, err := os.Open(path)
	if err != nil {
		return inject.VerifiedFile{}, err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return inject.VerifiedFile{}, err
	}
	return inject.VerifiedFile{Path: path, SHA256: hex.EncodeToString(hash.Sum(nil))}, nil
}
