package xxmi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/compatibility"
	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/optiscaler"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/provenance"
	"nahida.live/desktop/internal/reshade"
	"nahida.live/desktop/internal/xxmi/gameplatform"
	"nahida.live/desktop/internal/xxmi/inject"
)

const (
	xxmiPathKey    = "xxmi.path"
	xxmiConfigName = "XXMI Launcher Config.json"
)

var libsRepo = github.Repo{Owner: "SpectrumQT", Name: "XXMI-Libs-Package"}

type Options struct {
	HTTP        *infra.Client
	Log         *infra.Log
	Download    *infra.Download
	Archive     *infra.Archive
	EventEmit   func(name string, data ...any)
	SearchRoots func() ([]string, error)
	// GitHub serves release lists and files; nil builds one from HTTP and Download.
	GitHub                        *github.Client
	Elevated                      elevatedLauncher
	AddDefenderFolderExclusion    func(context.Context, string) (bool, error)
	RemoveDefenderFolderExclusion func(context.Context, string) error
	RemovePendingDLLExclusion     func(context.Context, elevated.XXMIDLLExclusion, elevated.XXMIDLLExclusionOwnership) (
		*elevated.XXMIDLLExclusionOwnership, error,
	)
	RemoveCacheDLLExclusion      func(context.Context, elevated.XXMIDLLExclusion) error
	RemoveImporterDLLExclusion   func(context.Context, string) error
	FindImporterLockingProcesses func(context.Context, string) []platform.ProcessInfo
	// ReShade prepares the module a launch injects for importers that turn ReShade on.
	ReShade    reshadeProvider
	OptiScaler *optiscaler.OptiScaler
}

type reshadeProvider interface {
	PrepareLaunch(ctx context.Context, importer string) (string, error)
	LaunchPresetEffects(ctx context.Context, importer string) (reshade.PresetEffects, error)
}

type elevatedLauncher interface {
	Acquire(context.Context) (func(), error)
	LaunchXXMI(context.Context, inject.LaunchSpec) (inject.LaunchResult, error)
	ApplyFiles(context.Context, []elevated.FileOp) error
	HelperImageName() string
}

type PackageInfo struct {
	LatestVersion        string  `json:"latest_version"`
	SkippedVersion       string  `json:"skipped_version"`
	DeployedVersion      string  `json:"deployed_version"`
	UpdateCheckTime      float64 `json:"update_check_time"`
	LatestReleaseNotes   string  `json:"latest_release_notes"`
	DeployedReleaseNotes string  `json:"deployed_release_notes"`
}

type EnabledImporter struct {
	Key              string      `json:"key"`
	Mode             RuntimeMode `json:"mode"`
	ImporterFolder   string      `json:"importerFolder"`
	GameFolder       string      `json:"gameFolder"`
	Running          bool        `json:"running"`
	UpdateAvailable  bool        `json:"updateAvailable"`
	InstalledVersion *string     `json:"installedVersion"`
	// InstalledSource is the package source of InstalledVersion under the built-in launcher.
	InstalledSource string      `json:"installedSource,omitempty"`
	PackageInfo     PackageInfo `json:"packageInfo"`
	// CustomDLL reports that the built-in runtime launches with a user-provided d3d11.dll instead of the signed one.
	CustomDLL bool `json:"customDll"`
}

type Data struct {
	Mode             LauncherMode      `json:"mode"`
	XXMIPath         *string           `json:"xxmiPath"`
	DLLVersion       *string           `json:"dllVersion"`
	EnabledImporters []EnabledImporter `json:"enabledImporters"`
	// DisabledImporters lists external launcher importers the user turned off for this app.
	DisabledImporters []EnabledImporter `json:"disabledImporters"`
}

// HuntingRuntime is the resolved on-disk and process metadata a high-level
// hunting session needs. It is deliberately not part of the Wails surface.
type HuntingRuntime struct {
	ImporterKey    string
	ImporterFolder string
	INIPath        string
	GameEXENames   []string
}

func (r HuntingRuntime) AnalysisDirectory() (string, error) {
	data, err := readImporterINI(r.ImporterFolder)
	if err != nil {
		return "", err
	}
	dir, _ := modini.Parse(data).Option("Hunting", "analyse_directory")
	if dir == "" {
		dir = "FrameAnalysis"
	}
	if filepath.IsAbs(dir) {
		return filepath.Clean(dir), nil
	}
	if filepath.VolumeName(dir) != "" || os.IsPathSeparator(dir[0]) {
		return "", errors.New("invalid analyse_directory")
	}
	return filepath.Join(r.ImporterFolder, dir), nil
}

type parsedConfig struct {
	Launcher struct {
		StartTimeout float64 `json:"start_timeout"`
	} `json:"Launcher"`
	Packages struct {
		Packages map[string]PackageInfo `json:"packages"`
	} `json:"Packages"`
	Importers map[string]struct {
		Importer externalImporter `json:"Importer"`
	} `json:"Importers"`
	Security map[string]any `json:"Security"`
}

// externalImporter holds the external launcher importer settings this app reads.
// The process and launch fields exist only in XXMI Launcher 2.3 and later configs.
type externalImporter struct {
	GameEXENames          []string `json:"game_exe_names"`
	ProcessEXENames       []string `json:"process_exe_names"`
	GameProcessEXEEnabled bool     `json:"game_process_exe_enabled"`
	GameProcessEXE        string   `json:"game_process_exe"`
	GameLaunch            string   `json:"game_launch"`
	GameFolder            string   `json:"game_folder"`
	ImporterFolder        string   `json:"importer_folder"`
	OverwriteINI          bool     `json:"overwrite_ini"`
}

type XXMI struct {
	desktop        compatibility.Manifest
	desktopUpdates DesktopUpdates
	resumeToken    string
	pendingResume  atomic.Bool
	resumeOptions  LaunchOptions
	recoveryBlock  error

	compatibilityPrompt          func(context.Context, CompatibilityPlan) (CompatibilityChoice, error)
	defender                     libsDefender
	defenderMu                   sync.Mutex
	defenderWake                 chan struct{}
	compressUncompressedTextures launchTextureCompressor
	findImporterLockingProcesses func(context.Context, string) []platform.ProcessInfo
	mu                           sync.RWMutex
	packageMu                    sync.Mutex
	// updateMu runs update installs, and the package operations that change what they install (package versions,
	// the shared libraries choice, the libraries cache), one at a time. An update install holds it from its update
	// check on, so one waiting for another picks its packages from the other's result. It is taken before
	// libsProviderMu, customDLLMu and packageMu.
	updateMu     sync.Mutex
	dependencyMu sync.Mutex
	// disabledMu serializes read-modify-write updates of the disabled external importer list.
	disabledMu sync.Mutex
	// externalConfigMu serializes read-modify-write updates of the external launcher's Config.json.
	externalConfigMu sync.Mutex
	// customDLLMu serializes imports, selection writes, and cleanup of the custom DLL cache.
	customDLLMu sync.Mutex
	// shortcutMu serializes writes of Quick Start shortcuts and their icon files.
	shortcutMu sync.Mutex
	// iconDiagnostic keeps a damaged custom icon from being logged on every icon list refresh.
	iconDiagnostic infra.DiagnosticThrottle
	// signedLibsDiagnostic keeps a withdrawn signed release from being logged on every resolution.
	signedLibsDiagnostic infra.DiagnosticThrottle
	// withdrawnSignedLibs holds, by signed release, the release that replaces one a refreshed list no longer has.
	signedLibsMu        sync.Mutex
	withdrawnSignedLibs map[string]signedLibsWithdrawal
	// libsDownloadFailures holds, by "<package>@<version>", the error of the last download of a libraries release
	// that failed and has not succeeded since. A cached release that fails to download again is left out, as its
	// cached entry still deploys.
	libsDownloadMu       sync.Mutex
	libsDownloadFailures map[string]error
	// libsProviderMu keeps shared provider selections in the order they were made.
	libsProviderMu sync.Mutex
	// settingsINIMu orders the d3dx.ini writes that follow saved configs, so the last one writes the latest config.
	settingsINIMu sync.Mutex
	// diagnosticsMu orders the reads and writes of the stored logging sessions.
	diagnosticsMu sync.Mutex
	// launcherScanMu guards the remembered result of the drive-wide search for an external launcher.
	launcherScanMu  sync.Mutex
	launcherScanned bool
	launcherScan    *string
	// importedCustomDLLs protects this session's imports, including drafts that have not been saved yet.
	importedCustomDLLs map[string]bool
	updateRunSeq       atomic.Int64
	updateInstall      atomic.Pointer[UpdateInstallState]

	// appData is atomic so cache path lookups never take x.mu.
	appData     atomic.Pointer[appdata.Store]
	client      *db.Client
	log         *infra.Log
	github      *github.Client
	archive     *infra.Archive
	elevated    elevatedLauncher
	reshade     reshadeProvider
	optiscaler  *optiscaler.OptiScaler
	eventEmit   func(string, ...any)
	searchRoots func() ([]string, error)
	busy        map[string]bool
	// launching holds importers whose game is being started; unlike busy, it is reported as running.
	launching           map[string]bool
	runningWatchMu      sync.Mutex
	runningCancel       context.CancelFunc
	runningDone         chan struct{}
	runningWake         chan struct{}
	processSnapshot     func(context.Context) (map[string]bool, error)
	importersChanged    func(context.Context)
	runningChanged      func()
	dllChanged          func(context.Context, string)
	modRuntimeUpdate    func(context.Context, string) error
	importerMaintenance func(context.Context) (func([]ImportedImporter) error, error)
	// findProcess queries running games; tests replace it to stay independent of the host process list.
	findProcess   func(context.Context, string) (int, error)
	startLauncher func(string, string) error
	// registryGameExecutables reads Windows shell records for game executables.
	registryGameExecutables func(context.Context, []string) ([]string, error)
	// crashEvents reads the Windows crash records of the game since a session started; tests replace it so
	// the host event log is not read.
	crashEvents func(ctx context.Context, since time.Time, executables []string) (string, int, error)
	// killExecutableProcess returns a terminator for processes running from one executable; tests
	// replace it so no host process is opened or terminated.
	killExecutableProcess func(executable string) func(pid int) error
	// launchSettings accesses registry and driver settings; tests replace it to isolate host state.
	launchSettings launchFixer
	// installImporter installs an importer package; tests replace it to avoid signed GitHub releases.
	installImporter func(context.Context, importerPackageSpec, ImporterConfig, InstallImporterPackageInput) error
	// provenanceTrust is the Sigstore trust importer package provenance is verified against.
	provenanceTrust   *provenance.Trust
	readProviderCache func(root string, spec libsProviderSpec, version string) (*providerRelease, error)
	// verifyProvenance verifies build provenance and returns the bundle that attests claim; tests replace it so no
	// Sigstore trust is loaded.
	verifyProvenance func(
		ctx context.Context, claim provenanceClaim, bundles []json.RawMessage, source trustSource,
	) (json.RawMessage, error)
	// prepareImportLibraries prepares a verified cache; tests replace it to avoid signed GitHub releases.
	prepareImportLibraries func(context.Context, string, string, string) (runtimeFileSource, error)
	// renameUserData moves imported user data; tests replace it to simulate folders on different volumes.
	renameUserData func(from, to string) error
	// findSteam, epicManifest, nexonInstalled, runPlatformClient, and openLaunchURI reach the store clients;
	// tests replace them with fixtures so no installed client is read or started.
	findSteam         func() (gameplatform.Steam, bool)
	epicManifest      func() string
	nexonInstalled    func() bool
	runPlatformClient func(exe string, args ...string) error
	openLaunchURI     func(uri string) error
	// gryphlinkFolders lists installed GRYPHLINK launcher folders from the registry and known paths; tests
	// replace it so the host installation is not read.
	gryphlinkFolders func() []string
	// closeAfterCtx bounds the watches startCloseAfterLaunch runs after a launch; closeAfterMu orders their start
	// against ServiceShutdown cancelling the context and waiting on closeAfterWG. closeAfterIdle is closed when
	// the last of closeAfterActive watches ends, and is nil while none runs.
	closeAfterMu     sync.Mutex
	closeAfterCtx    context.Context
	closeAfterCancel context.CancelFunc
	closeAfterWG     sync.WaitGroup
	closeAfterActive int
	closeAfterIdle   chan struct{}
	// listProcesses and terminateProcess reach the host processes for those watches; tests replace them so no
	// host process is read or terminated.
	listProcesses    func(context.Context) ([]processEntry, error)
	terminateProcess func(processEntry) error
}

func New() *XXMI {
	return NewWithOptions(Options{})
}

func NewWithOptions(opts Options) *XXMI {
	searchRoots := opts.SearchRoots
	if searchRoots == nil {
		searchRoots = xxmiSearchRoots
	}
	githubClient := opts.GitHub
	if githubClient == nil {
		githubClient = github.New(github.Options{HTTP: opts.HTTP, Download: opts.Download, Log: opts.Log})
	}
	x := &XXMI{
		log:                          opts.Log,
		github:                       githubClient,
		archive:                      opts.Archive,
		eventEmit:                    opts.EventEmit,
		searchRoots:                  searchRoots,
		elevated:                     opts.Elevated,
		reshade:                      opts.ReShade,
		optiscaler:                   opts.OptiScaler,
		runningWake:                  make(chan struct{}, 1),
		defenderWake:                 make(chan struct{}, 1),
		processSnapshot:              snapshotProcessNames,
		findImporterLockingProcesses: opts.FindImporterLockingProcesses,
		defender: libsDefender{
			addFolder:      opts.AddDefenderFolderExclusion,
			removeFolder:   opts.RemoveDefenderFolderExclusion,
			removePending:  opts.RemovePendingDLLExclusion,
			removeCache:    opts.RemoveCacheDLLExclusion,
			removeImporter: opts.RemoveImporterDLLExclusion,
		},
	}
	x.installImporter = func(ctx context.Context, spec importerPackageSpec, cfg ImporterConfig, input InstallImporterPackageInput) error {
		return x.installBuiltinImporterPackage(ctx, spec, cfg, input, nil, nil)
	}
	x.verifyProvenance = x.verifyBuildProvenance
	x.readProviderCache = readProviderRelease
	x.prepareImportLibraries = x.cacheImportLibraries
	x.findProcess = findProcessPID
	x.startLauncher = startLauncher
	x.registryGameExecutables = registryGameExecutablePaths
	x.crashEvents = queryCrashEvents
	x.killExecutableProcess = killProcessForExecutable
	x.launchSettings = x
	x.renameUserData = os.Rename
	x.findSteam = gameplatform.FindSteam
	x.epicManifest = gameplatform.EpicManifestPath
	x.nexonInstalled = gameplatform.NexonInstalled
	x.runPlatformClient = startPlatformClient
	x.openLaunchURI = openShellURI
	x.gryphlinkFolders = installedGryphlinkFolders
	x.closeAfterCtx, x.closeAfterCancel = context.WithCancel(context.Background())
	x.listProcesses = snapshotProcessEntries
	x.terminateProcess = terminateProcessEntry
	return x
}

func (x *XXMI) UseAppData(data *appdata.Store) {
	x.appData.Store(data)
}

func (x *XXMI) UseClient(client *db.Client) {
	x.mu.Lock()
	x.client = client
	x.mu.Unlock()
}

// UseImportersChanged registers a backend consumer of changes to the enabled importers or their folders.
// Changes made during importer maintenance are not reported, because resuming restarts the consumers.
func (x *XXMI) UseImportersChanged(changed func(context.Context)) {
	x.mu.Lock()
	x.importersChanged = changed
	x.mu.Unlock()
}

// UseRunningChanged registers the hook the running-games watcher calls after a game starts or stops.
func (x *XXMI) UseRunningChanged(changed func()) {
	x.mu.Lock()
	x.runningChanged = changed
	x.mu.Unlock()
}

// notifyImportersChanged must run without importer locks held so consumers can read the saved selection.
func (x *XXMI) notifyImportersChanged(ctx context.Context) {
	x.mu.RLock()
	notify := x.importersChanged
	x.mu.RUnlock()
	if notify != nil {
		notify(ctx)
	}
}

// UseDLLChanged registers a backend consumer of changes to where an importer's d3d11.dll comes from: its own
// provider or custom DLL, or the shared selections it follows.
func (x *XXMI) UseDLLChanged(changed func(ctx context.Context, importer string)) {
	x.mu.Lock()
	x.dllChanged = changed
	x.mu.Unlock()
}

// notifyDLLChanged must run without importer locks held so consumers can read the saved selection.
func (x *XXMI) notifyDLLChanged(ctx context.Context, importers ...string) {
	x.mu.RLock()
	notify := x.dllChanged
	x.mu.RUnlock()
	if notify == nil {
		return
	}
	for _, importer := range importers {
		notify(ctx, importer)
	}
}

// UseModRuntimeUpdate registers what updates an importer's outdated mod runtimes before a launch loads its mods.
func (x *XXMI) UseModRuntimeUpdate(update func(ctx context.Context, importer string) error) {
	x.mu.Lock()
	x.modRuntimeUpdate = update
	x.mu.Unlock()
}

// UseImporterMaintenance registers the backend pause/resume boundary for importer filesystem changes.
func (x *XXMI) UseImporterMaintenance(begin func(context.Context) (func([]ImportedImporter) error, error)) {
	x.mu.Lock()
	x.importerMaintenance = begin
	x.mu.Unlock()
}

// GetXXMIPath returns the external launcher folder in external mode and the built-in root otherwise.
func (x *XXMI) GetXXMIPath(ctx context.Context) (*string, error) {
	client, err := x.settingsClient()
	if err != nil {
		return nil, err
	}
	mode, err := launcherMode(ctx, client)
	if err != nil {
		return nil, err
	}
	if mode == LauncherExternal {
		return x.externalLauncherPath(ctx)
	}
	root, err := client.Settings.GetValue(ctx, "xxmi_root")
	if err != nil {
		return nil, err
	}
	if root != nil && *root != "" {
		return root, nil
	}
	fallback, err := x.cacheRoot()
	return &fallback, err
}

func (x *XXMI) externalLauncherPath(ctx context.Context) (*string, error) {
	client, err := x.settingsClient()
	if err != nil {
		return nil, err
	}
	value, err := client.Settings.GetValue(ctx, xxmiPathKey)
	if err != nil || value == nil || strings.TrimSpace(*value) == "" {
		return nil, err
	}
	cleaned := filepath.Clean(*value)
	return &cleaned, nil
}

func (x *XXMI) GetXXMIData(ctx context.Context) (Data, error) {
	mode, err := x.GetLauncherMode(ctx)
	if err != nil {
		return Data{}, err
	}
	importers, err := x.GetEnabledImporters(ctx)
	if err != nil {
		return Data{}, err
	}
	root, err := x.GetXXMIPath(ctx)
	if err != nil {
		return Data{}, err
	}
	data := Data{Mode: mode, XXMIPath: root, EnabledImporters: importers}
	if mode == LauncherExternal {
		data.DLLVersion = dllVersion(root)
		launcher, err := x.loadExternalLauncher(ctx)
		if err != nil {
			return Data{}, err
		}
		if launcher != nil {
			data.DisabledImporters = launcher.importers(func(key string) bool {
				return launcher.available(key) && !launcher.enabled(key)
			})
		}
	}
	return data, nil
}

func (x *XXMI) GetEnabledImporters(ctx context.Context) ([]EnabledImporter, error) {
	external, err := x.usesExternalLauncher(ctx)
	if err != nil {
		return nil, err
	}
	if external {
		return x.externalEnabledImporters(ctx)
	}
	return x.builtinEnabledImporters(ctx)
}

// ResolveHuntingRuntime returns the active importer's game and INI metadata.
func (x *XXMI) ResolveHuntingRuntime(ctx context.Context, importerKey string) (HuntingRuntime, error) {
	external, err := x.usesExternalLauncher(ctx)
	if err != nil {
		return HuntingRuntime{}, err
	}
	if external {
		return x.externalHuntingRuntime(ctx, importerKey)
	}
	builtin, err := x.builtinEnabledImporters(ctx)
	if err != nil {
		return HuntingRuntime{}, err
	}
	for _, importer := range builtin {
		if !strings.EqualFold(importer.Key, importerKey) {
			continue
		}
		spec, ok := lookupImporterPackage(importer.Key)
		if !ok {
			return HuntingRuntime{}, fmt.Errorf("unknown importer %q", importerKey)
		}
		names := spec.processNames
		if len(names) == 0 {
			names = spec.gameExeNames
		}
		return HuntingRuntime{ImporterKey: importer.Key, ImporterFolder: importer.ImporterFolder,
			INIPath: filepath.Join(importer.ImporterFolder, "d3dx.ini"), GameEXENames: slices.Clone(names)}, nil
	}
	return HuntingRuntime{}, fmt.Errorf("unknown importer %q", importerKey)
}

func (x *XXMI) GetLibsReleases(ctx context.Context) ([]ReleaseInfo, error) {
	return x.ListReleases(ctx, "xxmi-libs")
}

func (x *XXMI) GetImporterReleases(ctx context.Context, importer string) ([]ReleaseInfo, error) {
	spec, ok := lookupImporterPackage(importer)
	if !ok {
		return nil, errors.New("unknown importer")
	}
	return x.ListReleases(ctx, "importer:"+spec.key)
}

func readAndValidateConfig(path string) (map[string]any, parsedConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, parsedConfig{}, err
	}
	return parseAndValidateConfig(raw)
}

func parseAndValidateConfig(raw []byte) (map[string]any, parsedConfig, error) {
	var config map[string]any
	if err := json.Unmarshal(raw, &config); err != nil {
		return nil, parsedConfig{}, err
	}
	if err := validateXXMIConfig(config); err != nil {
		return nil, parsedConfig{}, err
	}
	var parsed parsedConfig
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, parsedConfig{}, err
	}
	return config, parsed, nil
}

func dllVersion(path *string) *string {
	if path == nil {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(*path, "Resources", "Packages", "XXMI", "Manifest.json"))
	if err != nil {
		return nil
	}
	var manifest struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(raw, &manifest) != nil || strings.TrimSpace(manifest.Version) == "" {
		return nil
	}
	return &manifest.Version
}

func (x *XXMI) reportCleanup(err error, operation string) {
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return
	}
	_ = infra.ReportError(x.log, err, "XXMI", infra.Diagnostic{Operation: operation, Stage: "cleanup"})
}
