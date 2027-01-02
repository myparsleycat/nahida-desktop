package ui

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"
	"github.com/myparsleycat/fairy/motion"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/reshade"
	"nahida.live/desktop/internal/tools/texture"
	"nahida.live/desktop/internal/xxmi"
)

const (
	dialogGameFolder     = "game-folder"
	dialogAPMIProcess    = "apmi-game-process"
	dialogRuntimeRepair  = "runtime-repair"
	dialogResourceTier   = "wwmi-resource-tier"
	dialogD3D11Mode      = "d3d11-mode"
	dialogLogging        = "xxmi-logging"
	dialogShaderCache    = "xxmi-shader-cache"
	dialogWWMIWounded    = "wwmi-wounded"
	dialogLaunchBlockers = "launch-blockers"
	dialogDCR            = "gimi-dcr"
	dialogSmoothMotion   = "smooth-motion"
)

// launchErrorCodes are matched in order, so a cause goes before the codes that wrap it.
var launchErrorCodes = []string{
	"ELEVATED_HELPER_BLOCKED_BY_ANTIVIRUS",
	"XXMI_BUSY",
	"XXMI_GAME_RUNNING",
	"XXMI_RUNTIME_LOCKED",
	"XXMI_ELEVATION_DENIED",
	"XXMI_LOADER_TOO_OLD",
	"XXMI_PROVIDER_UNATTESTED",
	"XXMI_INJECT_FAILED",
	"XXMI_GAME_EXITED",
	"XXMI_GAME_START_TIMEOUT",
	"XXMI_GAME_LAUNCHER_NOT_FOUND",
	"XXMI_LEGACY_LOADER_RUNNING",
	"XXMI_LEGACY_LOADER_EXITED",
	"XXMI_LEGACY_LOADER_NOT_READY",
	"XXMI_PLATFORM_NOT_FOUND",
	"XXMI_PLATFORM_GAME_NOT_FOUND",
	"XXMI_PLATFORM_OPTIONS_FAILED",
	"GIMI_FPS_UNLOCKER_RUNNING",
	"GIMI_FPS_UNLOCKER_CONFIG_FAILED",
	"GIMI_HDR_CONFIG_FAILED",
	"SRMI_FPS_UNLOCK_FAILED",
	"HIMI_FPS_UNLOCK_FAILED",
	"ZZMI_GAME_CONFIG_FAILED",
	"WWMI_GAME_CONFIG_FAILED",
	"RESHADE_NOT_INSTALLED",
	"OPTISCALER_CONFLICT",
	"OPTISCALER_NOT_INSTALLED",
}

var wwmiResourceTiers = []string{"UHD", "HD", "SD"}

type launchRequest struct {
	importer  string
	options   xxmi.LaunchOptions
	fromMod   bool
	selection uint64
}

type launchGuard struct {
	// starting marks importers whose launch is being checked or started, so their buttons wait.
	starting map[string]bool
	waits    map[string]*launchWait
	resuming bool

	// A blocker keeps the original request across retries, even if the user has navigated away.
	launchRequest
	dialog     string
	confirming bool
	// keeping marks a confirmation that keeps the wounded effect instead of applying the dialog's fix.
	keeping      bool
	runtimeError string
	gameFolder   string
	gameProcess  string
	resourceTier string
	detected     *[]xxmi.GameFolderCandidate
	// generation drops a confirmation still running when its dialog was dismissed, so it does not launch.
	generation int

	update       *pendingUpdate
	effects      *pendingEffects
	textures     *pendingTextures
	dependencies []*pendingDependencies
	effectsBusy  bool

	// declined and ignored hold the preset effects and textures the user launched without, which are not
	// asked about again until the app restarts.
	declined map[string]bool
	ignored  map[string]bool
}

type pendingUpdate struct {
	launchRequest
	updates []xxmi.UpdateStatus
	busy    bool
}

type pendingEffects struct {
	launchRequest
	effects reshade.PresetEffects
}

type pendingTextures struct {
	launchRequest
	textures []texture.UncompressedTexture
	// progress is set while the textures are compressed.
	progress *[2]int
	cancel   context.CancelFunc
}

type launchWait struct {
	cancel context.CancelFunc
}

func (w *launchWait) stop() {
	if w.cancel != nil {
		w.cancel()
		w.cancel = nil
	}
}

func (w *launchWait) tooltip() string {
	if w.cancel == nil {
		return T("page.setting.xxmi.builtin.cancelingWait")
	}
	return T("page.setting.xxmi.builtin.cancelWaitTip")
}

func (w *launchWait) iconButton(opts ...kit.Option) *fairy.El {
	label := w.tooltip()
	return kit.IconButton(lucide.X, w.stop, append(opts, kit.Loading(w.cancel == nil), kit.Tooltip(label))...).
		Label(label)
}

func (s *Shell) importerLaunchButton(key, label, tip string, disabled bool, opts ...kit.Option) *fairy.El {
	g := &s.xxmi.guard
	opts = append(opts, kit.Ghost)
	if wait := g.waits[key]; wait != nil {
		label = T("page.setting.xxmi.builtin.cancelWait")
		if wait.cancel == nil {
			label = wait.tooltip()
		}
		return kit.Button(
			label,
			wait.stop,
			append(opts, kit.Icon(lucide.X), kit.Loading(wait.cancel == nil), kit.Tooltip(wait.tooltip()))...)
	}
	return kit.Button(
		label,
		func() { s.startImporter(key) },
		append(opts, kit.Icon(lucide.Play), kit.Disabled(disabled), kit.Loading(g.starting[key]), kit.Tooltip(tip))...)
}

func newLaunchGuard() launchGuard {
	return launchGuard{
		starting:     map[string]bool{},
		waits:        map[string]*launchWait{},
		resourceTier: "HD",
		declined:     map[string]bool{},
		ignored:      map[string]bool{},
	}
}

func launchErrorCode(message string) string {
	for _, code := range launchErrorCodes {
		if strings.Contains(message, code) {
			return code
		}
	}
	return ""
}

func launchDialog(message string) string {
	switch {
	case strings.Contains(message, xxmi.LaunchBlockerGameFolder):
		return dialogGameFolder
	case strings.Contains(message, xxmi.LaunchBlockerAPMIProcess):
		return dialogAPMIProcess
	case strings.Contains(message, xxmi.LaunchBlockerRuntime):
		return dialogRuntimeRepair
	case strings.Contains(message, xxmi.LaunchBlockerResourceTier):
		return dialogResourceTier
	case strings.Contains(message, xxmi.LaunchBlockerD3D11Mode):
		return dialogD3D11Mode
	case strings.Contains(message, xxmi.LaunchBlockerLogging):
		return dialogLogging
	case strings.Contains(message, xxmi.LaunchBlockerShaderCache):
		return dialogShaderCache
	case strings.Contains(message, xxmi.LaunchBlockerWWMIWounded):
		return dialogWWMIWounded
	}
	dcr, smoothMotion := strings.Contains(
		message,
		xxmi.LaunchBlockerDCR,
	), strings.Contains(
		message,
		xxmi.LaunchBlockerSmoothMotion,
	)
	switch {
	case dcr && smoothMotion:
		return dialogLaunchBlockers
	case dcr:
		return dialogDCR
	case smoothMotion:
		return dialogSmoothMotion
	}
	return ""
}

// startImporter launches an importer through the launch guard: pending updates, missing ReShade effects and
// uncompressed textures are offered first, and a launch blocker opens the dialog that resolves it. A failed check
// never keeps the game from launching.
func (s *Shell) startImporter(key string) {
	g := &s.xxmi.guard
	if g.resuming || g.starting[key] {
		return
	}
	request := launchRequest{
		importer: key, fromMod: s.router.Current() == RouteMod, selection: s.modOperations.selection,
	}
	checkLaunch(s.App, s.ctx, key, func(ctx context.Context, key string) ([]xxmi.UpdateStatus, error) {
		return s.deps.XXMI.LaunchUpdates(ctx, key)
	}, func(updates []xxmi.UpdateStatus, err error) {
		if err == nil && len(updates) > 0 {
			g.update = &pendingUpdate{launchRequest: request, updates: updates}
			return
		}
		s.launchWithEffects(s.ctx, request)
	})
}

func checkLaunch[T any](a *App, ctx context.Context, key string, check func(context.Context, string) (T, error),
	next func(T, error),
) {
	g := &a.xxmiOperations.guard
	g.starting[key] = true
	go func() {
		readyErr := a.waitReady(ctx)
		var result T
		var err error
		if readyErr == nil && ctx.Err() == nil {
			result, err = check(ctx, key)
		}
		fairy.Go(func() {
			delete(g.starting, key)
			if readyErr != nil || ctx.Err() != nil {
				return
			}
			if xxmi.IsFileBlock(err) {
				if !a.showFileBlock(err, "check-launch", "launch", func() {
					if ctx.Err() == nil && !g.starting[key] && !g.resuming {
						checkLaunch(a, ctx, key, check, next)
					}
				}) {
					a.xxmiFail(err, "check-launch", map[string]any{"importer": key}, "")
				}
				return
			}
			next(result, err)
		})
	}()
}

func (s *App) launchWithEffects(ctx context.Context, request launchRequest) {
	g := &s.xxmiOperations.guard
	checkLaunch(
		s,
		ctx,
		request.importer,
		s.deps.XXMI.LaunchPresetEffects,
		func(effects reshade.PresetEffects, err error) {
			if err == nil && (slices.ContainsFunc(effects.Packages, func(pkg reshade.EffectPackage) bool {
				return !g.declined[pkg.ID]
			}) || slices.ContainsFunc(effects.Unknown, func(file string) bool { return !g.declined[file] })) {
				g.effects = &pendingEffects{launchRequest: request, effects: effects}
				return
			}
			s.launchWithTextures(ctx, request)
		},
	)
}

func (s *App) launchWithTextures(ctx context.Context, request launchRequest) {
	g := &s.xxmiOperations.guard
	checkLaunch(s, ctx, request.importer, s.deps.XXMI.LaunchUncompressedTextures,
		func(found []texture.UncompressedTexture, err error) {
			if err == nil {
				textures := slices.DeleteFunc(found, func(item texture.UncompressedTexture) bool {
					return g.ignored[item.Path]
				})
				if len(textures) > 0 {
					g.textures = &pendingTextures{launchRequest: request, textures: textures}
					return
				}
			}
			s.launch(request, "")
		})
}

func (s *App) confirmPackageRepair(ctx context.Context, importer, version string) error {
	approved, err := s.confirmXXMI(ctx, func() Confirmation {
		const prefix = "page.setting.xxmi.builtin."
		return Confirmation{
			key:          "ui.package-repair",
			Title:        T(prefix + "repairPackage"),
			Description:  T(prefix+"packageRepairPrompt", "importer", importer, "version", version),
			ConfirmLabel: T(prefix + "repairAndLaunch"),
			Width:        480,
		}
	})
	if err != nil {
		return err
	}
	if !approved {
		return context.Canceled
	}
	return nil
}

func (s *App) launch(request launchRequest, afterFix string) {
	g := &s.xxmiOperations.guard
	key := request.importer
	g.starting[key] = true
	s.backgroundXXMI(func(ctx context.Context) {
		options := request.options
		if options.Attempt == nil {
			options.Attempt = &xxmi.LaunchAttempt{}
		}
		options.ConfirmPackageRepair = s.confirmPackageRepair
		options.AskDependencies = func(ctx context.Context, items []xxmi.DependencyPrompt) (map[string]bool, error) {
			return s.askDependencies(ctx, key, items)
		}
		options.OnWait = func(cancel context.CancelFunc) {
			fairy.Go(func() {
				if cancel != nil {
					g.waits[key] = &launchWait{cancel: cancel}
				} else if wait := g.waits[key]; wait != nil && wait.cancel != nil {
					delete(g.waits, key)
				}
			})
		}
		err := s.deps.XXMI.StartGameWithOptions(ctx, key, options)
		fairy.Go(func() {
			delete(g.waits, key)
			delete(g.starting, key)
			if s.main != nil {
				keyed(s.main.xxmi.configs, key).invalidate()
			}
			if err != nil {
				generation := g.generation
				if s.showFileBlock(err, "start-game", "launch", func() {
					if !g.starting[key] && !g.resuming && generation == g.generation {
						request.options.Attempt = options.Attempt
						s.launch(request, afterFix)
					}
				}) {
					return
				}
				if afterFix != "" && launchErrorCode(err.Error()) != "XXMI_GAME_EXITED" {
					s.xxmiFail(err, "start-game", map[string]any{"importer": key, "after": afterFix}, "")
				} else {
					s.launchFailed(request, err)
				}
				return
			}
			if main := s.main; main != nil && !request.fromMod {
				main.selectRunningGame(request.selection)
			}
		})
	})
}

func (s *App) launchFailed(request launchRequest, err error) {
	key := request.importer
	if infra.IsCancellationError(err) {
		return
	}
	if xxmiSecurityMessageKey(err) != "" {
		s.xxmiFail(err, "start-game", map[string]any{"importer": key}, "")
		return
	}
	message := err.Error()
	if strings.Contains(message, "XXMI_NOT_CONFIGURED") || strings.Contains(message, "XXMI_IMPORTER_NOT_INSTALLED") {
		s.toast(nil, kit.ToastInfo, T("page.setting.xxmi.builtin.importerSetupRequired", "importer", key), "")
		if main := s.main; main != nil {
			main.navigate(RouteXXMI)
			main.openXXMIPage(key)
		}
		return
	}
	if kind := launchDialog(message); kind != "" {
		g := &s.xxmiOperations.guard
		g.dialog, g.launchRequest = kind, request
		g.runtimeError = ""
		if kind == dialogRuntimeRepair {
			g.runtimeError = message
		}
		return
	}
	if code := launchErrorCode(message); code != "" {
		if !infra.IsCancellationError(err) {
			_ = infra.ReportError(s.deps.Log, err, "XXMI", infra.Diagnostic{
				Operation: "start-game", Fields: map[string]any{"importer": key, "code": code},
			})
			s.toast(nil, kit.ToastError, T("page.setting.xxmi.builtin.launchErrors."+code), message)
		}
		return
	}
	s.xxmiFail(err, "start-game", map[string]any{"importer": key}, "")
}

func (g *launchGuard) closeDialog() {
	g.generation++
	g.confirming, g.keeping = false, false
	g.importer, g.runtimeError, g.gameFolder = "", "", ""
	g.gameProcess = ""
	g.resourceTier = "HD"
	g.detected = nil
}

// confirmBlocker applies the dialog's fix and launches again. The resource tier, the DirectX 11 reminder and
// logging are saved answers, and the launch may still need another question, so those go through the guard again;
// after the other fixes a rejection means the fix did not take effect, which is shown instead of looping.
func (s *App) confirmBlocker() {
	s.confirmBlockerWith(false)
}

func (s *App) confirmBlockerWith(ignoreSmoothMotion bool) {
	g := &s.xxmiOperations.guard
	if g.importer == "" || g.confirming {
		return
	}
	importer, dialog, folder, process, tier := g.importer, g.dialog, g.gameFolder, g.gameProcess, g.resourceTier
	request := g.launchRequest
	if ignoreSmoothMotion {
		request.options.IgnoreSmoothMotion = true
	}
	g.generation++
	generation := g.generation
	g.confirming, g.keeping = true, ignoreSmoothMotion
	s.backgroundXXMI(func(ctx context.Context) {
		var warnings []string
		err := s.applyBlockerFix(ctx, importer, dialog, folder, process, tier, request.options, &warnings)
		fairy.Go(func() {
			if g.generation != generation {
				return
			}
			g.confirming, g.keeping = false, false
			for _, warning := range warnings {
				s.toast(nil, kit.ToastWarning, warning, "")
			}
			if err != nil {
				if xxmi.IsFileBlock(err) {
					g.closeDialog()
					closed := g.generation
					if s.showFileBlock(err, "launch-guard."+dialog, "launch", func() {
						if g.generation != closed || g.importer != "" || g.starting[importer] {
							return
						}
						g.launchRequest, g.dialog = request, dialog
						g.gameFolder, g.gameProcess, g.resourceTier = folder, process, tier
						s.confirmBlockerWith(ignoreSmoothMotion)
					}) {
						return
					}
					s.xxmiFail(err, "launch-guard."+dialog, map[string]any{"importer": importer}, "")
					return
				}
				if xxmiSecurityMessageKey(err) != "" {
					g.closeDialog()
				} else if kind := launchDialog(err.Error()); kind != "" {
					g.dialog = kind
					g.runtimeError = ""
					if kind == dialogRuntimeRepair {
						g.runtimeError = err.Error()
					}
					return
				}
				s.xxmiFail(err, "launch-guard."+dialog, map[string]any{"importer": importer}, "")
				return
			}
			if main := s.main; main != nil {
				main.refreshXXMI()
			}
			g.importer, g.gameProcess = "", ""
			if dialog == dialogResourceTier || dialog == dialogD3D11Mode || dialog == dialogLogging ||
				dialog == dialogShaderCache || dialog == dialogAPMIProcess {
				s.launch(request, "")
				return
			}
			s.launch(request, dialog)
		})
	})
}

func (s *App) applyBlockerFix(ctx context.Context, importer, dialog, folder, process, tier string,
	options xxmi.LaunchOptions, warnings *[]string,
) error {
	x := s.deps.XXMI
	update := func(change func(*xxmi.ImporterConfig) error) error {
		config, err := x.GetImporterConfig(ctx, importer)
		if err != nil {
			return err
		}
		if err := change(&config); err != nil {
			return err
		}
		return x.SaveImporterConfig(ctx, importer, config)
	}
	errNoWWMI := errors.New("WWMI settings are unavailable")
	switch dialog {
	case dialogRuntimeRepair:
		var err error
		*warnings, err = x.RepairRuntime(ctx, importer)
		return err
	case dialogGameFolder:
		if _, err := x.ValidateGameFolder(ctx, importer, folder); err != nil {
			return err
		}
		return update(func(config *xxmi.ImporterConfig) error {
			config.GameFolder = folder
			return nil
		})
	case dialogAPMIProcess:
		if !slices.Contains(xxmi.APMIGameProcessNames(), process) {
			return xxmi.ErrAPMIGameProcessSelectionRequired
		}
		return update(func(config *xxmi.ImporterConfig) error {
			config.GameProcessExe = process
			return nil
		})
	case dialogWWMIWounded:
		return update(func(config *xxmi.ImporterConfig) error {
			if config.WWMI == nil {
				return errNoWWMI
			}
			config.WoundedFXDecided, config.WWMI.DisableWoundedFX = true, true
			return nil
		})
	case dialogResourceTier:
		return update(func(config *xxmi.ImporterConfig) error {
			if config.WWMI == nil {
				return errNoWWMI
			}
			config.WWMI.ResourceTier, config.WWMI.ResourceTierDecided = tier, true
			return nil
		})
	case dialogD3D11Mode:
		return update(func(config *xxmi.ImporterConfig) error {
			config.D3D11ModeNoticeShown = true
			return nil
		})
	case dialogLogging:
		return x.DisableLogging(ctx, importer)
	case dialogShaderCache:
		return x.EnableShaderCache(ctx, importer)
	}
	return x.ClearLaunchBlockersWithOptions(ctx, importer, options)
}

func (s *App) keepWoundedFX() {
	g := &s.xxmiOperations.guard
	if g.importer == "" || g.confirming {
		return
	}
	importer, request := g.importer, g.launchRequest
	g.generation++
	generation := g.generation
	g.confirming, g.keeping = true, true
	s.backgroundXXMI(func(ctx context.Context) {
		config, err := s.deps.XXMI.GetImporterConfig(ctx, importer)
		if err == nil && config.WWMI == nil {
			err = errors.New("WWMI settings are unavailable")
		}
		if err == nil {
			config.WoundedFXDecided, config.WWMI.DisableWoundedFX = true, false
			err = s.deps.XXMI.SaveImporterConfig(ctx, importer, config)
		}
		fairy.Go(func() {
			if g.generation != generation {
				return
			}
			g.confirming, g.keeping = false, false
			if err != nil {
				s.xxmiFail(err, "launch-guard.keep-wounded", map[string]any{"importer": importer}, "")
				return
			}
			if main := s.main; main != nil {
				main.refreshXXMI()
			}
			g.importer = ""
			s.launch(request, "")
		})
	})
}

func (s *Shell) launchGuardDialogs(cx *fairy.Cx) {
	a := s.App
	g := &a.xxmiOperations.guard
	if g.importer != "" {
		s.blockerDialog(cx)
	}
	if u := g.update; u != nil {
		s.xxmiUpdateDialog(cx, u.importer, u.updates, T("page.setting.xxmi.builtin.launchUpdateConfirm"), u.busy,
			s.installingUpdates(), func() { a.installLaunchUpdates(u) }, func() {
				if !u.busy {
					g.update = nil
				}
			})
	}
	if e := g.effects; e != nil {
		skip := "page.setting.xxmi.builtin.reshade.presetEffectsIgnoreLaunch"
		if len(e.effects.Packages) > 0 {
			skip = "page.setting.xxmi.builtin.reshade.presetEffectsSkipLaunch"
		}
		s.presetEffectsDialog(cx, e.effects, T("page.setting.xxmi.builtin.reshade.presetEffectsInstallAndLaunch"),
			T(skip), &g.effectsBusy, func() { a.launchPendingEffects(false) }, func() { a.launchPendingEffects(true) },
			func() { g.effects = nil })
	}
	if g.textures != nil {
		s.texturesDialog(cx)
	}
	if len(g.dependencies) > 0 {
		s.dependenciesDialog(cx, g.dependencies[0])
	}
}

func (s *App) installLaunchUpdates(u *pendingUpdate) {
	g := &s.xxmiOperations.guard
	if u != g.update || u.busy || s.installingUpdates() {
		return
	}
	u.busy = true
	s.backgroundXXMI(func(ctx context.Context) {
		err := s.deps.XXMI.InstallSelectedUpdates(ctx, u.importer, u.updates, &u.options)
		if err != nil && !infra.IsCancellationError(err) {
			err = infra.ReportError(s.deps.Log, err, "XXMI", infra.Diagnostic{
				Operation: "launch-updates", Fields: map[string]any{"importer": u.importer},
			})
		}
		fairy.Go(func() {
			if g.update != u {
				return
			}
			if xxmi.IsFileBlock(err) {
				g.update = nil
				u.busy = false
				if !s.showFileBlock(err, "launch-updates", "update", func() {
					if !g.starting[u.importer] && g.update == nil && !s.installingUpdates() {
						g.update = u
						s.installLaunchUpdates(u)
					}
				}) {
					s.xxmiFail(err, "launch-updates", nil, "")
				}
				return
			}
			g.update = nil
			if main := s.main; main != nil {
				main.refreshXXMI()
			}
			if s.continueAfterLaunchUpdate(u.importer, err) {
				s.launchWithEffects(s.ctx, u.launchRequest)
			}
		})
	})
}

func (s *App) continueAfterLaunchUpdate(importer string, err error) bool {
	if err == nil {
		return true
	}
	if infra.IsCancellationError(err) {
		return false
	}
	if errors.Is(err, xxmi.ErrUpdateSelectionChanged) || errors.Is(err, xxmi.ErrUpdateRollback) {
		s.xxmiFail(err, "launch-updates", nil, "")
		return false
	}
	detail := importerFolderMessage(err)
	if detail == "" {
		detail = err.Error()
	}
	s.toast(nil, kit.ToastWarning, T("page.setting.xxmi.builtin.launchUpdateFailed", "importer", importer), detail)
	return true
}

func (s *App) launchPendingEffects(declined bool) {
	g := &s.xxmiOperations.guard
	e := g.effects
	if e == nil {
		return
	}
	if declined {
		for _, pkg := range e.effects.Packages {
			g.declined[pkg.ID] = true
		}
		for _, file := range e.effects.Unknown {
			g.declined[file] = true
		}
	}
	g.effects = nil
	s.launchWithTextures(s.ctx, e.launchRequest)
}

func (s *App) launchPendingTextures(ignored []string) {
	g := &s.xxmiOperations.guard
	p := g.textures
	if p == nil {
		return
	}
	for _, path := range ignored {
		g.ignored[path] = true
	}
	g.textures = nil
	s.launch(p.launchRequest, "")
}

// compressTextures compresses the offered textures and launches. A texture that could not be compressed launches
// as it is, and asking about it again would only fail the same way.
func (s *App) compressTextures() {
	g := &s.xxmiOperations.guard
	p := g.textures
	if p == nil || p.progress != nil {
		return
	}
	paths := make([]string, 0, len(p.textures))
	for _, item := range p.textures {
		paths = append(paths, item.Path)
	}
	ctx, cancel := context.WithCancel(s.ctx)
	p.cancel = cancel
	p.progress = &[2]int{0, len(paths)}
	runAfter(ctx, s.deps.Ready, func(ctx context.Context) {
		defer cancel()
		result, err := s.deps.XXMI.CompressLaunchTextures(ctx, p.importer, paths)
		fairy.Go(func() {
			if g.textures != p {
				return
			}
			p.progress, p.cancel = nil, nil
			if err != nil {
				s.xxmiFail(err, "compress-launch-textures", map[string]any{"importer": p.importer}, "")
				return
			}
			var failed []string
			for _, file := range result.Files {
				if file.Status == "failed" {
					failed = append(failed, file.FilePath)
				}
			}
			if len(failed) > 0 {
				s.toast(nil, kit.ToastWarning,
					T("page.mod.dialog.uncompressed-textures.failed", "count", len(failed)), "")
			}
			s.launchPendingTextures(failed)
		})
	})
}

// closeTextures drops the offer. A compression in progress stops starting more files; the ones it is encoding
// are still written, and the game is not started.
func (s *App) closeTextures() {
	g := &s.xxmiOperations.guard
	if p := g.textures; p != nil && p.cancel != nil {
		p.cancel()
	}
	g.textures = nil
}

func (s *Shell) texturesDialog(cx *fairy.Cx) {
	t := kit.T()
	p := s.xxmi.guard.textures
	list := fairy.Col().Gap(4).MaxH(288).ScrollY()
	for _, item := range p.textures {
		list.Child(fairy.Col(
			fairy.Text(item.RelativePath).FontSize(12).LineHeight(16).Wrap(),
			fairy.Text(itoa(item.Width)+"×"+itoa(item.Height)+" · "+formatSize(item.FileSize)).
				FontSize(12).
				LineHeight(16).
				Color(t.MutedForeground),
		).PadXY(12, 8).Radius(8).Fill(t.Muted.Alpha(0.5)))
	}
	body := fairy.Col(list).Gap(16)
	if p.progress != nil {
		var frac float64
		if p.progress[1] > 0 {
			frac = min(float64(p.progress[0])/float64(p.progress[1]), 1)
		}
		body.Child(kit.LatticeStatus(kit.LatticeStatusProps{
			ID:     "xxmi.textures.compress:" + p.importer,
			Status: kit.LatticeWorking,
			Label: T(
				"page.mod.dialog.uncompressed-textures.progress",
				"done",
				p.progress[0],
				"total",
				p.progress[1],
			),
			Grid:     5,
			Progress: frac,
			Color:    t.MutedForeground,
			Size:     18,
			FontSize: 14,
		}).Color(t.MutedForeground))
	}
	busy := p.progress != nil
	ignore := func() {
		paths := make([]string, 0, len(p.textures))
		for _, item := range p.textures {
			paths = append(paths, item.Path)
		}
		s.launchPendingTextures(paths)
	}
	body.Child(xxmiDialogButtons(
		kit.Button(T("g.cancel"), s.closeTextures, kit.Ghost),
		kit.Button(T("page.mod.dialog.uncompressed-textures.ignore"), ignore, kit.Ghost, kit.Disabled(busy)),
		kit.Button(T("page.mod.dialog.uncompressed-textures.confirm"), s.compressTextures, kit.Disabled(busy)),
	))
	kit.ShowDialog(cx, kit.DialogProps{
		Title: T("page.mod.dialog.uncompressed-textures.title"),
		Description: T("page.mod.dialog.uncompressed-textures.description", "importer", p.importer,
			"count", len(p.textures)),
		Body:    body,
		Width:   512,
		OnClose: s.closeTextures,
		Key:     "xxmi.textures",
	})
}

// presetEffectsDialog offers the effect packages a preset needs. A failed install still runs onInstalled, so a
// launch waiting on it goes ahead with the effects already there.
func (s *Shell) presetEffectsDialog(cx *fairy.Cx, effects reshade.PresetEffects, confirmLabel, skipLabel string,
	busy *bool, onInstalled, onSkip, onClose func(),
) {
	t := kit.T()
	list := fairy.Col().Gap(12).MaxH(384).ScrollY()
	for _, pkg := range effects.Packages {
		item := fairy.Col(fairy.Text(pkg.Name).FontSize(14).LineHeight(20).Medium()).Gap(2).Pad(12).Radius(8).
			Fill(t.Muted.Alpha(0.5))
		if pkg.Description != "" {
			item.Child(fairy.Text(pkg.Description).FontSize(12).LineHeight(16).Color(t.MutedForeground).Wrap())
		}
		list.Child(item)
	}
	if len(effects.Unknown) > 0 {
		unknown := fairy.Col().Gap(4)
		if len(effects.Packages) > 0 {
			unknown.Child(
				fairy.Text(T("page.setting.xxmi.builtin.reshade.presetEffectsUnknown")).FontSize(12).LineHeight(16).
					Color(t.MutedForeground),
			)
		}
		list.Child(
			unknown.Child(
				fairy.Text(strings.Join(effects.Unknown, ", ")).Font(monoFont).FontSize(12).LineHeight(16).Wrap(),
			),
		)
	}
	description := "page.setting.xxmi.builtin.reshade.presetEffectsUnknownOnly"
	if len(effects.Packages) > 0 {
		description = "page.setting.xxmi.builtin.reshade.presetEffectsDescription"
	}
	cancel := "g.close"
	if len(effects.Packages) > 0 || onSkip != nil {
		cancel = "g.cancel"
	}
	actions := []*fairy.El{kit.Button(T(cancel), onClose, kit.Ghost, kit.Disabled(*busy))}
	if onSkip != nil {
		variant := kit.Default
		if len(effects.Packages) > 0 {
			variant = kit.Ghost
		}
		actions = append(actions, kit.Button(skipLabel, onSkip, variant, kit.Disabled(*busy)))
	}
	if len(effects.Packages) > 0 {
		ids := make([]string, 0, len(effects.Packages))
		for _, pkg := range effects.Packages {
			ids = append(ids, pkg.ID)
		}
		a := s.App
		install := func() {
			if *busy {
				return
			}
			*busy = true
			runAfter(a.ctx, a.deps.Ready, func(ctx context.Context) {
				_, err := a.deps.ReShade.InstallEffectPackages(ctx, ids)
				fairy.Go(func() {
					*busy = false
					if err != nil {
						a.xxmiFail(err, "install-effect-packages", map[string]any{"packages": ids}, "")
					}
					if main := a.main; main != nil {
						main.xxmi.effects.invalidate()
					}
					onInstalled()
				})
			})
		}
		actions = append(actions, kit.Button(confirmLabel, install, kit.Icon(lucide.Download), kit.Loading(*busy)))
	}
	kit.ShowDialog(cx, kit.DialogProps{
		Title:       T("page.setting.xxmi.builtin.reshade.presetEffectsTitle"),
		Description: T(description),
		Body:        fairy.Col(list, xxmiDialogButtons(actions...)).Gap(16),
		Width:       448,
		OnClose: func() {
			if !*busy {
				onClose()
			}
		},
		Key: "xxmi.preset-effects",
	})
}

func (s *Shell) blockerDialog(cx *fairy.Cx) {
	t := kit.T()
	g := &s.xxmi.guard
	importer, dialog := g.importer, g.dialog

	title := T("page.mod.dialog." + dialog + ".title")
	description := T("page.mod.dialog."+dialog+".description", "importer", importer)
	confirm := T("page.mod.dialog." + dialog + ".confirm")
	switch dialog {
	case dialogGameFolder:
		title = T("page.setting.xxmi.builtin.gameFolder")
		description = T("page.setting.xxmi.builtin.gameFolderDescription")
		confirm = T("page.setting.xxmi.builtin.saveAndLaunch")
	case dialogRuntimeRepair:
		title = T("page.setting.xxmi.builtin.repairRuntime")
		description = T("page.setting.xxmi.builtin.runtimeRepairPrompt")
		confirm = T("page.setting.xxmi.builtin.repairAndLaunch")
	}

	var body *fairy.El
	switch dialog {
	case dialogRuntimeRepair:
		if g.runtimeError != "" {
			body = fairy.Col(fairy.Text(g.runtimeError).FontSize(12).LineHeight(16).Color(t.MutedForeground).Wrap()).
				MaxH(96).
				ScrollY()
		}
	case dialogGameFolder:
		label := T("page.setting.xxmi.builtin.gameFolder")
		browse := T("g.browse")
		body = fairy.Col(fairy.Row(
			kit.TextField(g.gameFolder, func(value string) { g.gameFolder = value }, kit.Label(label)).Grow(1).
				MinW(0),
			kit.IconButton(lucide.FolderOpen, func() {
				s.pickFile(
					platform.OpenDialogOptions{
						Title:       label,
						DefaultPath: g.gameFolder,
						Properties:  []string{"openDirectory"},
					},
					func(paths []string) { g.gameFolder = paths[0] },
				)
			}, kit.Disabled(g.confirming), kit.Tooltip(browse)).Label(browse),
			kit.Button(T("page.setting.xxmi.builtin.detectGame"), func() {
				s.detectGameFolders(importer, func(found []xxmi.GameFolderCandidate) {
					if g.importer == importer {
						g.detected = &found
					}
				})
			}, kit.Ghost, kit.Disabled(g.confirming), kit.Loading(s.xxmi.busy["detect-game:"+importer])),
		).Gap(8).Align(fairy.Center)).Gap(8)
		if g.detected != nil {
			body.Child(gameFolderChoices(*g.detected, func(path string) { g.gameFolder = path }))
		}
	case dialogResourceTier:
		items := plainItems(wwmiResourceTiers...)
		for i := range items {
			items[i].Disabled = g.confirming
		}
		body = xxmiButtonGroup(
			g.resourceTier,
			"",
			items,
			func(value string) { g.resourceTier = value },
			kit.SizeDefault,
		).
			AlignSelf(fairy.Start)
	case dialogAPMIProcess:
		items := plainItems(xxmi.APMIGameProcessNames()...)
		for i := range items {
			items[i].Disabled = g.confirming
		}
		body = xxmiButtonGroup(g.gameProcess, "", items, func(value string) { g.gameProcess = value }, kit.SizeDefault).
			AlignSelf(fairy.Start)
	}

	actions := []*fairy.El{kit.Button(T("g.cancel"), g.closeDialog, kit.Ghost, kit.Disabled(g.confirming))}
	if dialog == dialogWWMIWounded {
		actions = append(actions, kit.Button(T("page.mod.dialog.wwmi-wounded.keep"), s.keepWoundedFX, kit.Ghost,
			kit.Disabled(g.confirming), kit.Loading(g.keeping)))
	}
	// An answer that launches without the dialog's fix, adding to those given earlier in the same launch.
	launchAnyway := func(label string, answer func(*xxmi.LaunchOptions)) *fairy.El {
		return kit.Button(label, func() {
			request := g.launchRequest
			answer(&request.options)
			g.closeDialog()
			s.launch(request, "")
		}, kit.Ghost, kit.Disabled(g.confirming))
	}
	switch dialog {
	case dialogLogging:
		actions = append(actions, launchAnyway(T("page.mod.dialog.xxmi-logging.keep"),
			func(options *xxmi.LaunchOptions) { options.KeepLogging = true }))
	case dialogShaderCache:
		actions = append(actions, launchAnyway(T("page.mod.dialog.xxmi-shader-cache.keep"),
			func(options *xxmi.LaunchOptions) { options.KeepShaderCacheOff = true }))
	case dialogSmoothMotion:
		actions = append(actions, launchAnyway(T("page.mod.dialog.smooth-motion.ignore"),
			func(options *xxmi.LaunchOptions) { options.IgnoreSmoothMotion = true }))
	case dialogLaunchBlockers:
		actions = append(actions, kit.Button(T("page.mod.dialog.launch-blockers.ignore"),
			func() { s.confirmBlockerWith(true) }, kit.Ghost,
			kit.Disabled(g.confirming), kit.Loading(g.confirming && g.keeping)))
	}
	confirmDisabled := g.keeping || dialog == dialogGameFolder && strings.TrimSpace(g.gameFolder) == "" ||
		dialog == dialogAPMIProcess && g.gameProcess == ""
	actions = append(actions, kit.Button(confirm, s.confirmBlocker, kit.Loading(g.confirming && !g.keeping),
		kit.Disabled(confirmDisabled)))

	width := float32(0)
	if dialog == dialogSmoothMotion || dialog == dialogLaunchBlockers || dialog == dialogWWMIWounded {
		width = 512
	}
	kit.ShowDialog(cx, kit.DialogProps{
		Title: title, Description: description, Body: body, Actions: actions, Width: width,
		OnClose: g.closeDialog, Alert: true, Key: "xxmi.launch-blocker",
	})
}

func (s *Shell) detectGameFolders(importer string, found func([]xxmi.GameFolderCandidate)) {
	var result []xxmi.GameFolderCandidate
	s.xxmiAction("detect-game:"+importer, func(ctx context.Context) error {
		var err error
		result, err = s.deps.XXMI.DetectGameFolders(ctx, importer)
		return err
	}, func() { found(result) }, nil)
}

func gameFolderChoices(candidates []xxmi.GameFolderCandidate, pick func(string)) *fairy.El {
	t := kit.T()
	if len(candidates) == 0 {
		return fairy.Text(T("page.setting.xxmi.builtin.noGameFolders")).
			FontSize(14).
			LineHeight(20).
			Color(t.MutedForeground)
	}
	list := fairy.Col().Gap(4).MaxH(192).ScrollY()
	for _, candidate := range candidates {
		path := candidate.Path
		border, fill, hover := t.Border, t.Background, t.Muted
		if t.Dark {
			border, fill, hover = t.Input, opacity(t.Input, 0.3), opacity(t.Input, 0.5)
		}
		list.Child(fairy.Row(fairy.Text(path).FontSize(14).LineHeight(20).Medium().Wrap().Grow(1).MinW(0)).
			Key(candidate.ExePath).PadXY(10, 4).Radius(t.RadiusLg()).Border(1, border).Fill(fill).
			HoverFill(hover).Animate(motion.Fast).Focusable().FocusVisibleBorder(t.Ring).
			FocusRing(3, t.Ring.Alpha(0.5)).Cursor(fairy.CursorPointer).Label(path).OnClick(func() { pick(path) }))
	}
	return list
}
