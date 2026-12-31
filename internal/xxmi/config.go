package xxmi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/optiscaler"
	"nahida.live/desktop/internal/platform"
)

type RuntimeMode string

const (
	RuntimeXXMI   RuntimeMode = "xxmi"
	RuntimeLegacy RuntimeMode = "legacy"
)

const (
	// followShared makes an importer use the XXMI libraries version selected for the whole runtime.
	followShared         = "shared"
	sharedLibsVersionKey = "xxmi_libs_version"
)

type VersionPin struct {
	Follow string `json:"follow,omitempty"`
	Pinned string `json:"pinned,omitempty"`
	// Notify keeps announcing newer releases for a pinned XXMI libraries version; installing one moves the pin.
	Notify bool `json:"notify,omitempty"`
}

// UnmarshalJSON replaces the whole pin so a stored pin cannot merge with a default follow value.
func (p *VersionPin) UnmarshalJSON(data []byte) error {
	type rawVersionPin VersionPin
	var pin rawVersionPin
	if err := json.Unmarshal(data, &pin); err != nil {
		return err
	}
	*p = VersionPin(pin)
	return nil
}

type CommandHook struct {
	Enabled bool   `json:"enabled"`
	Command string `json:"command"`
	Wait    bool   `json:"wait"`
}

// CustomLaunch is the command that starts the game when GameLaunch is "Custom".
type CustomLaunch struct {
	Command string `json:"command"`
}

type ExtraLibraries struct {
	Enabled bool     `json:"enabled"`
	Paths   []string `json:"paths"`
}

type OptiScalerOptions struct {
	Version optiscaler.Selection `json:"-"`
	Enabled bool                 `json:"enabled"`
}

type ReShadeOptions struct {
	Enabled bool `json:"enabled"`
}

type MigotoOptions struct {
	// LogLevel is one of "Disabled", "Warning", "Info", or "Debug".
	LogLevel             string `json:"logLevel"`
	EnforceRendering     bool   `json:"enforceRendering"`
	EnableHunting        bool   `json:"enableHunting"`
	DumpShaders          bool   `json:"dumpShaders"`
	MuteWarnings         bool   `json:"muteWarnings"`
	ClearUnknownSettings bool   `json:"clearUnknownSettings"`
	Input                bool   `json:"input"`
	// InputDisableMode selects what turning Input off disables: "Mods" or "All".
	InputDisableMode string `json:"inputDisableMode"`
	ToggleInput      string `json:"toggleInput"`
	UnsafeMode       bool   `json:"unsafeMode"`
}

// verboseLogging reports whether LogLevel logs every call, which slows the game down.
func (m MigotoOptions) verboseLogging() bool {
	return m.LogLevel == "Info" || m.LogLevel == "Debug"
}

type IniOptimizerOptions struct {
	Enabled    bool `json:"enabled"`
	ResetCache bool `json:"resetCache"`
}

type GIMIOptions struct {
	UnlockFPS      bool `json:"unlockFPS"`
	UnlockFPSValue int  `json:"unlockFPSValue"`
	EnableHDR      bool `json:"enableHDR"`
}

type SRMIOptions struct {
	UnlockFPS bool `json:"unlockFPS"`
}

type HIMIOptions struct {
	UnlockFPS      bool `json:"unlockFPS"`
	UnlockFPSValue int  `json:"unlockFPSValue"`
}

type WWMIOptions struct {
	UnlockFPS              bool `json:"unlockFPS"`
	ForceMaxLODBias        bool `json:"forceMaxLODBias"`
	DisableWoundedFX       bool `json:"disableWoundedFX"`
	MeshLODDistanceBaseFOV int  `json:"meshLODDistanceBaseFOV"`
	// ResourceTier is the downloaded resource quality passed to the game: "UHD", "HD", or "SD".
	ResourceTier        string `json:"resourceTier"`
	ResourceTierDecided bool   `json:"resourceTierDecided"`
	// RetiredEngineOptionsPending marks a config whose earlier performance tweaks are still in
	// Engine.ini. The next launch that edits the game configuration removes them once.
	RetiredEngineOptionsPending bool `json:"retiredEngineOptionsPending,omitempty"`
}

type EFMIOptions struct {
	// LauncherFolder is the GRYPHLINK launcher folder a direct launch starts the game under; empty detects it.
	LauncherFolder string `json:"launcherFolder"`
}

// importerConfigSchema is the stored ImporterConfig layout. Version 2 follows XXMI Launcher 2.3.
const importerConfigSchema = 2

type ImporterConfig struct {
	SchemaVersion  int         `json:"schemaVersion"`
	Enabled        bool        `json:"enabled"`
	Mode           RuntimeMode `json:"mode"`
	PackageVersion VersionPin  `json:"packageVersion"`
	PackageSource  string      `json:"packageSource"`

	// An absent ID has not been offered. A stored false is an explicit refusal.
	Dependencies map[string]map[string]bool `json:"dependencies,omitempty"`

	// The active source uses PackageVersion. Other sources follow latest unless pinned.
	OtherPackagePins  map[string]VersionPin `json:"otherPackagePins,omitempty"`
	DX11PackageSource string                `json:"dx11PackageSource,omitempty"`
	XXMIVersion       VersionPin            `json:"xxmiVersion"`
	// CustomDLL is the cached custom d3d11.dll this importer uses in place of its provider's in unsafe mode.
	// Without one, an importer that follows the shared provider uses the shared custom DLL.
	CustomDLL string `json:"customDll"`
	// LibsProvider is the XXMI libraries provider of this importer; empty follows the shared provider.
	LibsProvider       string            `json:"libsProvider"`
	LegacyRuntime      string            `json:"legacyRuntime"`
	DeployedSignatures map[string]string `json:"deployedSignatures,omitempty"`
	ImporterFolder     string            `json:"importerFolder"`
	GameFolder         string            `json:"gameFolder"`
	// GameLaunch selects what starts the game: "Direct", "Steam", "Epic", "Nexon", "Custom", or "Manual". GameLaunches
	// lists the values an importer accepts.
	GameLaunch string `json:"gameLaunch"`
	// CloseAfterLaunch names the Nexon processes a "Nexon" launch terminates once the game runs: "NGS-X",
	// "NexonPlug", "Both", or empty for none.
	CloseAfterLaunch string `json:"closeAfterLaunch"`
	// GameProcessExe overrides the image name of the game process; empty resolves it from the game folder.
	GameProcessExe                 string `json:"gameProcessExe"`
	ConfigurePlatformLaunchOptions bool   `json:"configurePlatformLaunchOptions"`
	SkipPlatformGameLauncher       bool   `json:"skipPlatformGameLauncher"`
	UseLaunchOptions               bool   `json:"useLaunchOptions"`
	LaunchOptions                  string `json:"launchOptions"`
	// ProcessStartMethod is "Native" or "Shell".
	ProcessStartMethod string `json:"processStartMethod"`
	InjectionMethod    string `json:"injectionMethod"`
	ProcessPriority    string `json:"processPriority"`
	ProcessTimeout     int    `json:"processTimeout"`
	XXMIDLLInitDelay   int    `json:"xxmiDLLInitDelay"`
	// XXMIDLLInjectMode is "Hook", "Inject", or "Bypass" and applies to every GameLaunch.
	XXMIDLLInjectMode string              `json:"xxmiDLLInjectMode"`
	WindowMode        string              `json:"windowMode"`
	RunPreLaunch      CommandHook         `json:"runPreLaunch"`
	CustomLaunch      CustomLaunch        `json:"customLaunch"`
	RunPostLoad       CommandHook         `json:"runPostLoad"`
	ExtraLibraries    ExtraLibraries      `json:"extraLibraries"`
	ReShade           ReShadeOptions      `json:"reshade"`
	OptiScaler        OptiScalerOptions   `json:"optiscaler"`
	OverwriteINI      bool                `json:"overwriteINI"`
	ConfigureGame     bool                `json:"configureGame"`
	Migoto            MigotoOptions       `json:"migoto"`
	IniOptimizer      IniOptimizerOptions `json:"iniOptimizer"`
	// AutoUpdateModRuntimes makes a launch update the importer's installed mod runtimes that are older than the
	// versions bundled with the app.
	AutoUpdateModRuntimes bool `json:"autoUpdateModRuntimes"`
	LaunchCount           int  `json:"launchCount"`
	WoundedFXDecided      bool `json:"woundedFXDecided"`
	// D3D11ModeNoticeShown records that the user saw the reminder to turn on DirectX 11 in the
	// game's own launcher, which an Epic Games launch cannot do for them.
	D3D11ModeNoticeShown bool `json:"d3d11ModeNoticeShown"`
	// SkipD3D11Switch leaves out the DirectX 11 argument a WWMI, EFMI, or ZZMI launch otherwise passes, so the
	// game starts with the renderer it picks itself. A ZZMI launch passes the DirectX 12 argument instead.
	SkipD3D11Switch bool         `json:"skipD3D11Switch"`
	GIMI            *GIMIOptions `json:"gimi,omitempty"`
	SRMI            *SRMIOptions `json:"srmi,omitempty"`
	HIMI            *HIMIOptions `json:"himi,omitempty"`
	WWMI            *WWMIOptions `json:"wwmi,omitempty"`
	EFMI            *EFMIOptions `json:"efmi,omitempty"`
}

func (x *XXMI) cacheRoot() (string, error) {
	return x.appData.Load().Resolve(appdata.XXMIDir)
}

func (x *XXMI) builtinRoot(ctx context.Context, client *db.Client) (string, error) {
	root, err := client.Settings.GetValue(ctx, "xxmi_root")
	if err != nil {
		return "", err
	}
	if root != nil && *root != "" {
		return *root, nil
	}
	return x.cacheRoot()
}

func (x *XXMI) SetRoot(ctx context.Context, path string) error {
	path = strings.TrimSpace(path)
	if err := validateLocalFolder("xxmi root", path, true); err != nil {
		return err
	}
	x.mu.RLock()
	client := x.client
	x.mu.RUnlock()
	if client == nil {
		return errors.New("XXMI settings store is not configured")
	}
	return client.Settings.Upsert(ctx, "xxmi_root", &path)
}

func DefaultImporterConfig(key, root string) (ImporterConfig, error) {
	spec, ok := lookupImporterPackage(key)
	if !ok {
		return ImporterConfig{}, fmt.Errorf("unknown importer %q", key)
	}
	cfg := ImporterConfig{
		SchemaVersion: importerConfigSchema, Mode: RuntimeXXMI,
		PackageVersion: VersionPin{Follow: "latest"}, XXMIVersion: VersionPin{Follow: followShared},
		ImporterFolder: filepath.Join(root, key), GameLaunch: "Direct",
		ConfigurePlatformLaunchOptions: true, SkipPlatformGameLauncher: true,
		ProcessStartMethod: "Native", InjectionMethod: "Default", XXMIDLLInjectMode: "Inject",
		ProcessPriority: "Normal", ProcessTimeout: 30, WindowMode: "Borderless",
		UseLaunchOptions: true, OverwriteINI: true, ConfigureGame: true,
		RunPreLaunch: CommandHook{Wait: true}, RunPostLoad: CommandHook{Wait: true},
		Migoto: MigotoOptions{
			LogLevel: "Disabled", EnforceRendering: true, MuteWarnings: true, ClearUnknownSettings: true,
			Input: true, InputDisableMode: "Mods", ToggleInput: "ctrl alt shift VK_END",
		},
		AutoUpdateModRuntimes: true,
		LaunchCount:           -1,
	}
	if len(spec.alternatives) > 0 {
		cfg.PackageSource, _ = PackageSource(key, cfg)
	}
	if spec.useHook {
		cfg.XXMIDLLInjectMode = "Hook"
	}
	if len(spec.gameLaunches) > 0 {
		cfg.GameLaunch = spec.gameLaunches[0]
	}
	switch spec.key {
	case "GIMI":
		cfg.ProcessStartMethod = "Shell"
		cfg.GIMI = &GIMIOptions{UnlockFPSValue: 120}
	case "SRMI":
		cfg.SRMI = &SRMIOptions{}
	case "HIMI":
		cfg.HIMI = &HIMIOptions{UnlockFPSValue: 120}
	case "WWMI":
		cfg.WWMI = &WWMIOptions{MeshLODDistanceBaseFOV: 165, ResourceTier: "HD"}
		cfg.XXMIDLLInitDelay = 500
		cfg.UseLaunchOptions = false
		cfg.LaunchOptions = "-SkipSplash"
	case "EFMI":
		cfg.ProcessTimeout = 60
		cfg.EFMI = &EFMIOptions{}
	case "APMI":
		cfg.ProcessTimeout = 120
	}
	return cfg, nil
}

func (cfg *ImporterConfig) readStoredConfig(key, stored string) error {
	cfg.PackageSource = ""
	if err := json.Unmarshal([]byte(stored), cfg); err != nil {
		return fmt.Errorf("decode importer %s config: %w", key, err)
	}

	// Before source selection the launcher installed the original package, including for stored pins.
	if spec, _ := lookupImporterPackage(key); cfg.PackageSource == "" && len(spec.alternatives) > 0 {
		cfg.PackageSource = spec.id
		if spec.key == "SRMI" {
			cfg.switchPackageSource(spec.defaultSource)
		}
	}
	cfg.SetSkipD3D11Switch(key, cfg.SkipD3D11Switch)
	return nil
}

// decodeImporterConfig applies a stored config over the importer defaults and upgrades older layouts.
func decodeImporterConfig(key, root, stored string) (ImporterConfig, error) {
	cfg, err := DefaultImporterConfig(key, root)
	if err != nil {
		return ImporterConfig{}, err
	}
	defaultProcessStartMethod := cfg.ProcessStartMethod
	if err := cfg.readStoredConfig(key, stored); err != nil {
		return ImporterConfig{}, err
	}
	if cfg.SchemaVersion != 1 {
		return cfg, nil
	}

	// Schema 1 tied the injection mode to custom launches, used a "Manual" start method,
	// and stored logging as two switches. The mapping follows the launcher's own 2.3.0 config patch.
	var legacy struct {
		ProcessStartMethod string `json:"processStartMethod"`
		XXMIDLLInjectMode  string `json:"xxmiDLLInjectMode"`
		CustomLaunch       struct {
			Enabled    bool   `json:"enabled"`
			InjectMode string `json:"injectMode"`
		} `json:"customLaunch"`
		Migoto struct {
			LogLevel     string `json:"logLevel"`
			CallsLogging bool   `json:"callsLogging"`
			DebugLogging bool   `json:"debugLogging"`
		} `json:"migoto"`
		WWMI struct {
			ApplyPerfTweaks             bool  `json:"applyPerfTweaks"`
			RetiredEngineOptionsPending *bool `json:"retiredEngineOptionsPending"`
		} `json:"wwmi"`
	}
	if err := json.Unmarshal([]byte(stored), &legacy); err != nil {
		return ImporterConfig{}, fmt.Errorf("decode importer %s config: %w", key, err)
	}
	cfg.SchemaVersion = importerConfigSchema
	cfg.GameLaunch = "Direct"
	if legacy.CustomLaunch.Enabled {
		if strings.TrimSpace(cfg.CustomLaunch.Command) != "" {
			cfg.GameLaunch = "Custom"
		}
		if legacy.XXMIDLLInjectMode == "" && legacy.CustomLaunch.InjectMode != "" {
			cfg.XXMIDLLInjectMode = legacy.CustomLaunch.InjectMode
		}
	}
	if legacy.ProcessStartMethod == "Manual" {
		cfg.GameLaunch = "Manual"
		cfg.ProcessStartMethod = defaultProcessStartMethod
	}
	switch {
	case legacy.Migoto.LogLevel != "":
		cfg.Migoto.LogLevel = externalEnumValue(legacy.Migoto.LogLevel, "Disabled", "Warning", "Info", "Debug")
	case legacy.Migoto.DebugLogging:
		cfg.Migoto.LogLevel = "Debug"
	case legacy.Migoto.CallsLogging:
		cfg.Migoto.LogLevel = "Info"
	default:
		cfg.Migoto.LogLevel = "Disabled"
	}

	// Schema 1 wrote performance tweaks to Engine.ini when asked to. A launch clears the flag in
	// the stored row without upgrading it, so an explicit value wins over the old switch.
	if cfg.WWMI != nil {
		cfg.WWMI.RetiredEngineOptionsPending = legacy.WWMI.ApplyPerfTweaks
		if pending := legacy.WWMI.RetiredEngineOptionsPending; pending != nil {
			cfg.WWMI.RetiredEngineOptionsPending = *pending
		}
	}
	return cfg, nil
}

func (x *XXMI) GetImporterConfig(ctx context.Context, key string) (ImporterConfig, error) {
	key = strings.ToUpper(strings.TrimSpace(key))
	x.mu.RLock()
	client := x.client
	x.mu.RUnlock()
	if client == nil {
		return ImporterConfig{}, errors.New("XXMI settings store is not configured")
	}
	row, err := client.XXMIImporters.Get(ctx, key)
	if err != nil {
		return ImporterConfig{}, err
	}
	if batch := pendingUpdate(ctx); batch != nil {
		if draft, ok := batch.changes.Configs[key]; ok {
			row = &db.XXMIImporterRow{Key: key, Config: draft}
		}
	}
	rootPath, err := x.builtinRoot(ctx, client)
	if err != nil {
		return ImporterConfig{}, err
	}
	var cfg ImporterConfig
	if row == nil {
		cfg, err = DefaultImporterConfig(key, rootPath)
	} else {
		cfg, err = decodeImporterConfig(key, rootPath, row.Config)
	}
	if err != nil {
		return ImporterConfig{}, err
	}
	version, err := client.Settings.GetValue(ctx, optiVersionKey(key))
	if err != nil {
		return ImporterConfig{}, err
	}
	if version != nil {
		if err := json.Unmarshal([]byte(*version), &cfg.OptiScaler.Version); err != nil {
			return ImporterConfig{}, fmt.Errorf("decode %s OptiScaler selection: %w", key, err)
		}
	}
	return cfg, nil
}

func (x *XXMI) SaveImporterConfig(ctx context.Context, key string, cfg ImporterConfig) error {
	return x.saveImporterConfigIf(ctx, key, cfg, nil)
}

// SaveImporterConfigWithLibraries keeps the downloaded releases protected until the selection is saved.
func (x *XXMI) SaveImporterConfigWithLibraries(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	d3dx map[string]string,
) error {
	ctx = withDLLExclusionAttempt(ctx)
	x.updateMu.Lock()
	defer x.updateMu.Unlock()

	previous, err := x.GetImporterConfig(ctx, key)
	if err != nil {
		return err
	}
	// Dependency toggles are committed independently of the settings draft.
	cfg.Dependencies = previous.Dependencies
	previousProvider, err := x.libsProvider(ctx, previous)
	if err != nil {
		return err
	}
	provider, err := x.libsProvider(ctx, cfg)
	if err != nil {
		return err
	}
	if _, err := parseD3DXValues(d3dx); err != nil {
		return err
	}
	if handled, err := x.checkImporterSelection(ctx, key, cfg, d3dx); handled || err != nil {
		return err
	}
	if len(d3dx) > 0 {
		if err := x.SetD3DXOptions(ctx, key, d3dx); err != nil {
			return err
		}
	}
	pinChanged := cfg.XXMIVersion.Pinned != "" && cfg.XXMIVersion.Pinned != previous.XXMIVersion.Pinned
	var downloadErr error
	if pinChanged {
		downloadErr = x.EnsurePinnedLibs(ctx, cfg)
	}
	if provider.overlayPackage != "" && (pinChanged || provider.id != previousProvider.id) &&
		!infra.IsCancellationError(downloadErr) {
		pin, _, err := x.libsPin(ctx, cfg)
		if err != nil {
			return err
		}
		downloadErr = errors.Join(downloadErr, x.EnsureLibsProvider(ctx, provider.id, pin))
	}
	if infra.IsCancellationError(downloadErr) {
		return downloadErr
	}
	if downloadErr != nil {
		_ = infra.ReportError(x.log, downloadErr, "XXMI.SaveImporterConfigWithLibraries", infra.Diagnostic{
			Severity: infra.DiagnosticWarn, Operation: "save-importer", Stage: "download",
			Fields: map[string]any{"importer": key},
		})
	}
	return x.SaveImporterConfig(ctx, key, cfg)
}

// saveImporterConfigIf saves cfg only when check accepts the stored row, which is nil when none exists. check
// runs under the same lock as every other save, so nothing can change the row between the check and the write.
func (x *XXMI) saveImporterConfigIf(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	check func(previous *ImporterConfig) error,
) error {
	// Rows are stored under the canonical key so every reader and the importer locks agree on it.
	key = strings.ToUpper(strings.TrimSpace(key))
	changes, err := x.saveImporterConfig(ctx, key, cfg, check)
	if err != nil {
		return err
	}
	if pendingUpdate(ctx) != nil {
		return nil
	}
	if changes.selection {
		x.notifyImportersChanged(ctx)
	}
	if changes.dll {
		x.notifyDLLChanged(ctx, key)
	}
	x.syncSettingsINI(ctx, key, "XXMI.SaveImporterConfig")
	return nil
}

// configChanges is what a saved importer config changed that other parts of the app follow.
type configChanges struct {
	dependencies *dependencyChange
	// selection marks a change in the active importer or its visible mods.
	selection bool
	// dll is whether the d3d11.dll the importer deploys may come from somewhere else now.
	dll bool
}

func (x *XXMI) saveImporterConfig(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	check func(previous *ImporterConfig) error,
) (configChanges, error) {
	// An empty source in a stored row identifies a legacy installation of the original package.
	if cfg.PackageSource == "" {
		if spec, ok := lookupImporterPackage(key); ok && len(spec.alternatives) > 0 {
			cfg.PackageSource, _ = PackageSource(spec.key, cfg)
		}
	}
	if err := ValidateImporterSettings(key, cfg); err != nil {
		return configChanges{}, err
	}
	// A disabled importer never launches or installs, so a missing pinned package or a rejected folder must not
	// keep it from being turned off.
	if cfg.Enabled {
		if err := validateImporterFolderTarget(cfg.ImporterFolder); err != nil {
			return configChanges{}, err
		}
		if err := validateInstalledImporterPackage(key, cfg); err != nil {
			return configChanges{}, infra.ReportError(x.log, err, "XXMI.SaveImporterConfig", infra.Diagnostic{
				Operation: "save-importer-config", Stage: "validate-package",
				Fields: map[string]any{"importer": key, "version": cfg.PackageVersion.Pinned,
					"importerFolder": cfg.ImporterFolder},
			})
		}
	}
	x.mu.RLock()
	client := x.client
	x.mu.RUnlock()
	if client == nil {
		return configChanges{}, errors.New("XXMI settings store is not configured")
	}
	x.customDLLMu.Lock()
	defer x.customDLLMu.Unlock()

	previous, err := client.XXMIImporters.Get(ctx, key)
	if err != nil {
		return configChanges{}, err
	}
	previousCustomDLL := ""
	changes := configChanges{selection: cfg.Enabled, dll: true}
	if previous == nil && check != nil {
		if err := check(nil); err != nil {
			return configChanges{}, err
		}
	}
	if previous != nil {
		var old ImporterConfig
		if err := json.Unmarshal([]byte(previous.Config), &old); err != nil {
			return configChanges{}, err
		}
		if check != nil {
			if err := check(&old); err != nil {
				return configChanges{}, err
			}
		}
		previousCustomDLL = old.CustomDLL
		changes.selection = old.Enabled != cfg.Enabled ||
			(cfg.Enabled && !platform.SamePathFold(old.ImporterFolder, cfg.ImporterFolder))
		changes.dll = old.Mode != cfg.Mode || old.LibsProvider != cfg.LibsProvider ||
			old.CustomDLL != cfg.CustomDLL || old.Migoto.UnsafeMode != cfg.Migoto.UnsafeMode ||
			old.XXMIVersion != cfg.XXMIVersion
		changes.dependencies = changedDependencies(key, old, cfg)
		if changes.dependencies != nil {
			changes.selection = true
		}
		if old.Mode != cfg.Mode {
			if !x.acquireImporter(key) {
				return configChanges{}, errors.New("XXMI_GAME_RUNNING")
			}
			defer x.releaseImporter(key)
			spec, _ := lookupImporterPackage(key)
			for _, name := range append(append([]string{}, spec.gameExeNames...), spec.processNames...) {
				pid, err := x.findProcess(ctx, name)
				if err != nil {
					return configChanges{}, err
				}
				if pid != 0 {
					return configChanges{}, errors.New("XXMI_GAME_RUNNING")
				}
			}
		}
	}
	// Only a newly selected custom DLL has to exist, so a config whose cached DLL is gone can still be saved.
	if cfg.CustomDLL != "" && cfg.CustomDLL != previousCustomDLL {
		if err := x.requireCustomDLL(cfg.CustomDLL); err != nil {
			return configChanges{}, err
		}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return configChanges{}, err
	}
	if batch := pendingUpdate(ctx); batch != nil {
		if _, ok := batch.changes.Previous[key]; !ok {
			return configChanges{}, fmt.Errorf("importer %q is outside the update", key)
		}
		batch.changes.Configs[key] = string(data)
		batch.notifications[key] = changes
		batch.pruneCustom = batch.pruneCustom || cfg.CustomDLL != previousCustomDLL
		return changes, nil
	}
	var releases []dependencyChange
	if change := changes.dependencies; change != nil {
		if change.previous.Mode == cfg.Mode {
			if !x.acquireImporter(key) {
				return configChanges{}, errors.New("XXMI_BUSY")
			}
			defer x.releaseImporter(key)
		}
		releases = append(releases, *change)
	}
	x.defenderMu.Lock()
	err = x.writeImporterConfigs(ctx, releases,
		func() error { return x.reconcileConfigExclusion(ctx, client, key, cfg) },
		func() error { return client.XXMIImporters.Upsert(ctx, key, string(data)) },
	)
	x.defenderMu.Unlock()
	if err != nil {
		return configChanges{}, err
	}
	if cfg.CustomDLL != previousCustomDLL {
		x.reportCleanup(x.pruneCustomDLLsLocked(ctx), "prune-custom-dll")
	}
	x.wakeRunningWatch()
	return changes, nil
}

func (x *XXMI) reconcileConfigExclusion(ctx context.Context, client *db.Client, key string, cfg ImporterConfig) error {
	custom, err := x.customDLLID(ctx, cfg)
	if err != nil {
		return err
	}
	keep := cfg.Enabled && cfg.Mode == RuntimeXXMI && custom == ""
	return x.reconcileDefenderImporterExclusion(ctx, client, key, cfg, keep)
}

func (x *XXMI) writeImporterConfigs(
	ctx context.Context,
	releases []dependencyChange,
	reconcile, write func() error,
) error {
	for _, change := range releases {
		if change.importerChanged {
			return x.withDependencyChanges(ctx, releases, func() error {
				if err := reconcile(); err != nil {
					return err
				}
				return write()
			})
		}
	}
	if err := reconcile(); err != nil {
		return err
	}
	return x.withDependencyChanges(ctx, releases, write)
}

func (x *XXMI) EnableImporter(ctx context.Context, key, folder string) error {
	cfg, err := x.GetImporterConfig(ctx, key)
	if err != nil {
		return err
	}
	if folder != "" {
		cfg.ImporterFolder = folder
	}
	cfg.Enabled = true
	return x.SaveImporterConfig(ctx, key, cfg)
}

func (x *XXMI) DisableImporter(ctx context.Context, key string) error {
	cfg, err := x.GetImporterConfig(ctx, key)
	if err != nil {
		return err
	}
	cfg.Enabled = false
	return x.SaveImporterConfig(ctx, key, cfg)
}

func (x *XXMI) SetImporterMode(ctx context.Context, key string, mode RuntimeMode) error {
	cfg, err := x.GetImporterConfig(ctx, key)
	if err != nil {
		return err
	}
	cfg.Mode = mode
	return x.SaveImporterConfig(ctx, key, cfg)
}

type ImporterVersions struct {
	Package *VersionPin `json:"package,omitempty"`
	XXMI    *VersionPin `json:"xxmi,omitempty"`
}

// SetImporterVersions caches the libraries the importer's new libraries version deploys, then saves the versions
// it is held to. A download that fails leaves the versions saved and returns ErrLibsNotCached.
func (x *XXMI) SetImporterVersions(ctx context.Context, key string, versions ImporterVersions) error {
	x.updateMu.Lock()
	defer x.updateMu.Unlock()

	apply := func(cfg *ImporterConfig) {
		if versions.XXMI != nil {
			cfg.XXMIVersion = *versions.XXMI
		}
		if versions.Package != nil {
			cfg.PackageVersion = *versions.Package
		}
	}
	cfg, err := x.GetImporterConfig(ctx, key)
	if err != nil {
		return err
	}
	apply(&cfg)
	if handled, err := x.checkImporterSelection(ctx, key, cfg, nil); handled || err != nil {
		return err
	}

	var downloadErr error
	stage := "download"
	if versions.XXMI != nil {
		if pin := normalizeVersion(cfg.XXMIVersion.Pinned); pin != "" {
			spec, err := x.pinProvider(ctx, cfg)
			if err != nil {
				return err
			}
			if err := x.checkLibsPin(ctx, spec, pin); err != nil {
				return err
			}
		}

		// The save tells the mod runtimes, which resolve a release that is not cached yet to the one deployed
		// before, so the download goes first.
		releases, err := x.libsReleases(ctx, cfg)
		if err != nil {
			stage = "resolve"
		} else {
			err = x.downloadLibsReleases(ctx, releases)
		}
		if infra.IsCancellationError(err) {
			return err
		}
		downloadErr = err

		// The download can take a while, and the rest of the config may be saved meanwhile.
		if cfg, err = x.GetImporterConfig(ctx, key); err != nil {
			return err
		}
		apply(&cfg)
	}
	if err := x.SaveImporterConfig(ctx, key, cfg); err != nil {
		return err
	}
	return x.reportUncachedSelection(downloadErr, "set-importer-versions", stage)
}

// SetSharedLibsVersion selects the XXMI libraries version for importers that follow the shared version: a
// release of the shared provider. An empty version follows the latest release. The releases the shared selection
// deploys are cached after it is saved; a download that fails leaves it saved and returns ErrLibsNotCached.
func (x *XXMI) SetSharedLibsVersion(ctx context.Context, version string) error {
	x.updateMu.Lock()
	defer x.updateMu.Unlock()
	client, err := x.settingsClient()
	if err != nil {
		return err
	}
	version = normalizeVersion(version)
	if version != "" && x.desktopUpdates != nil {
		if handled, err := x.compatibleUpdate(ctx, updateRequest{SharedPin: version}, nil); handled || err != nil {
			return err
		}
	}
	if err := x.setSharedLibsVersion(ctx, client, version); err != nil {
		return err
	}
	// The version decides which release each following importer deploys, and so what its mod runtimes may use.
	return x.cacheSharedSelection(ctx, "set-shared-libs-version")
}

// setSharedLibsVersion saves the shared version. Each provider that deploys a pinned version must have the release
// it deploys for the version.
func (x *XXMI) setSharedLibsVersion(
	ctx context.Context,
	client *db.Client,
	version string,
) error {
	// A provider selection in progress moves the shared version too.
	x.libsProviderMu.Lock()
	defer x.libsProviderMu.Unlock()
	if version != "" {
		providers, err := x.sharedVersionProviders(ctx, client)
		if err != nil {
			return err
		}
		shared := providers[0]
		for _, spec := range providers {
			release := version
			// An importer of the signed provider deploys the signed release a release of the shared provider is
			// built on. A self-contained release is built on none, and the importer deploys the latest one.
			if spec.overlayPackage == "" && shared.overlayPackage != "" {
				if release, err = x.signedLibsToFetch(ctx, shared, version); err != nil {
					return err
				}
				if release == "" {
					continue
				}
			}
			if err := x.checkLibsPin(ctx, spec, release); err != nil {
				return err
			}
		}
	}
	if batch := pendingUpdate(ctx); batch != nil {
		batch.changes.SharedVersion = &db.SettingRow{Key: sharedLibsVersionKey, Value: &version}
		return nil
	}
	return client.Settings.Upsert(ctx, sharedLibsVersionKey, &version)
}

// sharedVersionFollowers lists the XXMI importers whose libraries version is the shared one.
func (x *XXMI) sharedVersionFollowers(ctx context.Context, client *db.Client) ([]string, error) {
	rows, err := client.XXMIImporters.List(ctx)
	if err != nil {
		return nil, err
	}
	var followers []string
	for _, row := range rows {
		cfg, err := x.GetImporterConfig(ctx, row.Key)
		if err != nil {
			return nil, err
		}
		if cfg.Mode == RuntimeXXMI && cfg.XXMIVersion.Follow == followShared {
			followers = append(followers, row.Key)
		}
	}
	return followers, nil
}

// sharedVersionProviders lists the providers that deploy the shared libraries version: the shared provider first,
// then the one of every enabled importer that follows the shared version and takes libraries.
func (x *XXMI) sharedVersionProviders(ctx context.Context, client *db.Client) ([]libsProviderSpec, error) {
	shared, err := x.sharedLibsProvider(ctx)
	if err != nil {
		return nil, err
	}
	providers := []libsProviderSpec{shared}
	rows, err := client.XXMIImporters.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		cfg, err := x.GetImporterConfig(ctx, row.Key)
		if err != nil {
			return nil, err
		}
		if !cfg.Enabled || cfg.XXMIVersion.Follow != followShared ||
			cfg.Mode != RuntimeXXMI && !legacyUsesXXMIInjector(cfg) {
			continue
		}
		provider, err := x.libsProvider(ctx, cfg)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(providers, func(spec libsProviderSpec) bool { return spec.id == provider.id }) {
			providers = append(providers, provider)
		}
	}
	return providers, nil
}

// libsPin returns the XXMI libraries version an importer is held to, or "" when it follows the latest release.
// notify reports whether newer releases are still announced for that version.
func (x *XXMI) libsPin(ctx context.Context, cfg ImporterConfig) (version string, notify bool, err error) {
	if cfg.XXMIVersion.Follow != followShared {
		return normalizeVersion(cfg.XXMIVersion.Pinned), cfg.XXMIVersion.Notify, nil
	}
	if batch := pendingUpdate(ctx); batch != nil && batch.changes.SharedVersion != nil {
		return *batch.changes.SharedVersion.Value, false, nil
	}
	client, err := x.settingsClient()
	if err != nil {
		return "", false, err
	}
	shared, err := client.Settings.GetValue(ctx, sharedLibsVersionKey)
	if err != nil || shared == nil {
		return "", false, err
	}
	return normalizeVersion(*shared), false, nil
}
