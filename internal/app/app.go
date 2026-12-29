package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/dialog"

	"nahida.live/desktop/internal/agent"
	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/blenderlink"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/selfupdate"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/ui"
	"nahida.live/desktop/internal/xxmi"
)

func Run(icon, compatibilityData []byte) (runErr error) {
	selfupdate.HandleHelperMode()
	waitPendingRelaunch()
	launches := &launchDispatcher{}
	// The lock comes before any database, watcher or cleanup work, so a forwarding second instance exits
	// without booting a second backend. The installer checks the mutex this ID names.
	first, err := fairy.SingleInstance("com.nahida.desktop", launches.Enqueue)
	if err != nil || !first {
		return err
	}
	// Runs after shutdown, so a launch made while main shows a startup error starts instead of waiting for this process.
	defer fairy.ReleaseSingleInstance()

	notices := &trayNotices{}
	events := ui.NewEvents()
	var window *Window
	host := newGUIHost(func() *fairy.Window { return window.native() }, notices)
	host.emit = events.Emit
	rt := newRuntime(host)
	window = rt.window
	var uiApp *ui.App
	// Runs once, when Run returns or when the Windows session ends, whichever comes first.
	shutdown := sync.OnceValue(func() error {
		watch := infra.NewStallWatch(rt.log, "Runtime", "shutdown", nil)
		return closeWithin(func() error {
			ui.ReleaseViewerDeviceResources()
			return rt.Close(watch)
		}, watch, shutdownLimit, shutdownLogWait, func() { os.Exit(1) })
	})
	defer func() {
		runErr = errors.Join(runErr, shutdown())
	}()
	in, err := livePathInput()
	if err != nil {
		return err
	}
	rt.window.SetStartHidden((shouldStartHidden(os.Args) || xxmiLaunchArgument(os.Args) != "") &&
		nahidaDeepLinkDownload(os.Args) == nil && nahidaDeepLinkRoute(os.Args) == "")
	paths, err := bootRuntime(context.Background(), rt, in)
	if err != nil {
		return err
	}
	rt.logStartupMilestone("essential-ready")
	useCrashOutput(rt.log, filepath.Join(paths.Logs, "crash.log"))
	useStdLogOutput(rt.log)
	startProfiler(rt.log)
	// Handlers run on this goroutine inside fairy.Main, so a panic in the UI reaches here before the process ends.
	defer reportPanic(rt.log)
	rt.registerShellIntegration(icon)
	rt.useSettingHooks()
	font, err := ui.RegisterFonts()
	if err != nil {
		_ = infra.ReportError(rt.log, err, "App", infra.Diagnostic{Operation: "register-fonts"})
	}
	rt.wallpaper = newWallpaperHost(font, rt)
	dark := func() bool { return uiApp.Dark() }
	turnstile := rt.browserWindowOptions(appdata.WebViewDir, icon, font, dark)
	uiApp = ui.NewApp(ui.Deps{
		ShowMain:     rt.window.show,
		Events:       events,
		Settings:     rt.setting,
		Updater:      rt.updater,
		Auth:         rt.auth,
		Agent:        rt.agent,
		GameMCP:      rt.gameMCP,
		Mod:          rt.mod,
		Feedback:     rt.feedback,
		Dialog:       rt.dialog,
		Platform:     rt.shell,
		AppStatus:    rt.shell.GetAppStatus(),
		FS:           rt.fs,
		Tools:        rt.tools,
		Transfer:     rt.transfer,
		GameBanana:   rt.gamebanana,
		ImageCache:   rt.imageCache,
		XXMI:         rt.xxmi,
		OptiScaler:   rt.optiscaler,
		ReShade:      rt.reshade,
		Drive:        rt.drive,
		Turnstile:    turnstile.verifyTurnstile,
		Backup:       rt.backup,
		ModRuntime:   rt.modRuntime,
		Input:        rt.input,
		BlenderLink:  func() *blenderlink.Manager { return rt.blenderLink },
		Log:          rt.log,
		Restart:      func() error { return restartApp(rt.log, rt.quit) },
		Ready:        rt.startup.wait,
		LibraryReady: rt.startup.waitLibrary,
		Dev:          !in.Packaged,
		CDNTrace:     rt.cdnTrace,
		Wallpaper:    rt.wallpaper,
	}, font)
	rt.ui = uiApp
	rt.wallpaper.ui = uiApp
	rt.modelViewers = newModelViewerWindows(uiApp, icon, font, rt.setting, rt.log, rt.modelViewerClosed)
	rt.gameOverlay = newGameOverlay(gameOverlayOptions{
		UI: uiApp, Settings: rt.setting, Links: rt.gameLink, Input: rt.input, Log: rt.log,
		Font: font, Ready: rt.startup.waitLibrary, OpenApp: rt.window.Focus,
		OpenAgent: func(scope agent.AgentScope, prompt string) {
			if shell := rt.window.show(); shell != nil {
				shell.OpenAgentPrompt(scope, prompt)
			}
		},
	})
	rt.gameOverlay.Start(context.Background(), events)
	defer rt.gameOverlay.Stop()
	startElevatedHelper := sync.OnceFunc(rt.startElevatedHelperIfEnabled)
	rt.window.Configure(rt.setting, rt.log, icon, uiApp, font, startElevatedHelper, func() {
		rt.quitIfBackgroundDisabled("MainWindow")
	})
	rt.gameBananaLogin.Configure(rt.browserWindowOptions(appdata.GameBananaWebViewDir, icon, font, dark), rt.log)
	engine, err := selfupdate.New(selfupdate.Options{
		CheckCompatibility:   rt.xxmi.CheckDesktopCompatibility,
		PrepareCompatibility: rt.xxmi.PrepareDesktopCompatibility,
		AbortCompatibility:   rt.xxmi.AbortDesktopCompatibility,
		GitHub:               rt.github,
		Provenance:           rt.provenance,
		Log:                  rt.log,
		Quit:                 rt.quit,
		HelperLog:            filepath.Join(paths.Logs, "update-helper.log"),
	})
	if err != nil {
		return err
	}
	if err := rt.xxmi.UseDesktopUpdates(compatibilityData, engine); err != nil {
		return err
	}
	if err := rt.updater.Configure(infra.UpdaterOptions{
		Engine:   engine,
		Settings: rt.setting,
		HTTP:     rt.http,
		Log:      rt.log,
		Emit: func(name string, data ...any) {
			rt.emit(name, data...)
			if name == "updater:status-changed" && len(data) > 0 {
				if status, ok := data[0].(infra.UpdaterStatus); ok {
					rt.observeUpdaterStatus(status)
				}
			}
		},
		Ready: rt.notifyUpdateReady,
	}); err != nil {
		return err
	}
	uiApp.Load(context.Background())

	// Windows may end the process as soon as the session-end hook returns, before Main returns.
	fairy.OnSessionEnd(func() {
		rt.gameOverlay.Stop()
		rt.window.SaveBounds()
		rt.window.closeShell()
		rt.modelViewers.releaseAll()
		rt.wallpaper.Close()
		_ = shutdown()
	})
	defer rt.window.closeShell()
	defer rt.modelViewers.releaseAll()
	return runUI(rt.log, func() error {
		if tray, err := newTray(rt, icon); err != nil {
			_ = infra.ReportError(rt.log, err, "App", infra.Diagnostic{Operation: "tray"})
		} else {
			notices.use(tray)
		}
		if err := rt.startServices(context.Background()); err != nil {
			return err
		}
		// A standalone model viewer does not need the elevated helper.
		if modelViewerArgument(os.Args, in.Cwd) == "" {
			startElevatedHelper()
		}
		rt.startup.start(rt.runStartupWork)
		rt.wallpaper.Restore()
		launches.Start(fairy.Launch{Args: os.Args, Dir: in.Cwd}, newLaunchHandler(
			rt.modelViewers.Open,
			func(path string) {
				if shell := rt.window.show(); shell != nil {
					shell.OpenWallpaperFile(path)
				}
			},
			rt.window.open,
			func([]string) { rt.window.show() },
			func(args []string) {
				rt.dispatchDeepLinkLogin(args)
				rt.dispatchDeepLinkDownload(args)
				rt.dispatchDeepLinkRoute(args)
			},
			func(key string, first bool) { go rt.quickStart(key, first) },
		))
		return nil
	})
}

// registerShellIntegration updates Windows shell registration. A failure leaves the app usable.
func (rt *runtime) registerShellIntegration(icon []byte) {
	report := func(err error, operation string) {
		_ = infra.ReportError(rt.log, err, operation, infra.Diagnostic{
			Severity: infra.DiagnosticError, Operation: operation, Stage: "background",
		})
	}
	if err := platform.SetAppUserModelID(appUserModelID); err != nil {
		report(err, "App:setAppUserModelID")
	}
	if err := rt.registerAppUserModelID(icon); err != nil {
		report(err, "App:registerAppUserModelID")
	}
	if executable, err := os.Executable(); err != nil {
		report(err, "App:registerURLProtocol")
	} else if err := platform.RegisterNahidaURLProtocol(executable); err != nil {
		report(err, "App:registerURLProtocol")
	}
	if err := platform.SyncInstalledVersion(); err != nil {
		report(err, "App:syncInstalledVersion")
	}
	if err := platform.SyncWallpaperFileAssociation(); err != nil {
		report(err, "App:syncWallpaperFileAssociation")
	}
}

// appUserModelID names the app to the taskbar and to toast notifications.
const appUserModelID = "com.nahida"

// registerAppUserModelID lets an installed app show toasts that replace each other (tray.Tray.NotifyID). A
// development build skips it and falls back to tray balloons.
func (rt *runtime) registerAppUserModelID(icon []byte) error {
	if !platform.Packaged() {
		return nil
	}
	iconPath := ""
	if len(icon) > 0 {
		current, err := rt.appData.ReadFile(appdata.NotificationIcon)
		if err != nil || !bytes.Equal(current, icon) {
			if err := rt.appData.WriteFile(appdata.NotificationIcon, icon, 0o600); err != nil {
				return err
			}
		}
		path, err := rt.appData.Resolve(appdata.NotificationIcon)
		if err != nil {
			return err
		}
		iconPath = path
	}
	return platform.RegisterAppUserModelID(appUserModelID, "Nahida Desktop", iconPath)
}

func (rt *runtime) useSettingHooks() {
	autostart := platform.NewAutostart(autostartIdentifier)
	autostartSync := func(enabled bool) error { return syncAutostart(autostart, enabled) }
	syncModelViewerMenu := modelViewerMenuSyncer(rt.log)
	hooks := runtimeSettingHooks(
		rt.log,
		rt.transfer,
		rt.updater,
		rt.tools,
		autostartSync,
		rt.emit,
		syncModelViewerMenu,
		rt.configureElevatedHelper,
	)
	hooks.AfterWindowBackdropChanged = rt.window.SetBackdropEnabled
	hooks.AfterUIScaleChanged = rt.setUIScale
	hooks.AfterWuwaDHashNotificationChanged = rt.tools.SetWuwaDHashNotification
	afterSet := hooks.AfterSet
	hooks.AfterSet = func(key string, value any) {
		afterSet(key, value)
		switch key {
		case setting.KeyToolsWuwaFixerModNotification:
			enabled, _ := value.(bool)
			rt.tools.SetWuwaInspections(context.Background(), rt.mod, enabled)
		case setting.KeyModelViewerBlenderLink:
			enabled, _ := value.(bool)
			rt.configureBlenderLink(enabled)
		case setting.KeyGeneralImageCacheSizeMib:
			mib, _ := value.(int)
			rt.imageCache.SetMaxBytes(int64(mib) << 20)
		}
	}
	rt.setting.UseHooks(rt.githubTokenHooks(hooks))

	if mib, err := rt.setting.Get(context.Background(), setting.KeyGeneralImageCacheSizeMib); err == nil {
		n, _ := mib.(int)
		rt.imageCache.SetMaxBytes(int64(n) << 20)
	} else {
		_ = infra.ReportError(rt.log, err, "App:imageCache", infra.Diagnostic{
			Operation: "App:imageCache", Stage: "read-size",
		})
	}

	if language, err := rt.setting.GetLanguage(context.Background()); err == nil {
		syncModelViewerMenu(language)
	} else {
		_ = infra.ReportError(rt.log, err, "App:syncModelViewerMenu", infra.Diagnostic{
			Operation: "App:syncModelViewerMenu", Stage: "read-language",
		})
	}
	enabled, err := rt.setting.GetRunOnStartup(context.Background())
	if err == nil {
		err = autostartSync(enabled)
	}
	if err != nil {
		_ = infra.ReportError(rt.log, err, "App:syncAutostart", infra.Diagnostic{
			Severity: infra.DiagnosticError, Operation: "App:syncAutostart", Stage: "background",
		})
	}
}

// setUIScale applies the UI scale setting to the open windows. It may be called from any goroutine.
func (rt *runtime) setUIScale(scale float32) {
	fairy.Go(func() {
		if window := rt.window.native(); window != nil {
			window.SetZoom(scale)
		}
		rt.modelViewers.SetZoom(scale)
		if rt.gameOverlay != nil {
			rt.gameOverlay.refresh()
		}
	})
}

func (rt *runtime) quitIfBackgroundDisabled(source string) {
	background, err := rt.ui.RunInBackground(context.Background())
	if err != nil {
		_ = infra.ReportError(rt.log, err, source, infra.Diagnostic{
			Operation: "close", Stage: "run-in-background",
		})
		return
	}
	if !background {
		rt.quit()
	}
}

// quit ends the message loop after saving the main window's bounds. fairy.Main destroys the windows that are
// still open without running their OnClose, so the bounds must be read on the UI thread before Quit; app calls
// run in order, so the save precedes the quit message. The desktop wallpaper is taken down the same way, so the
// static wallpaper is repainted before its window is destroyed.
func (rt *runtime) quit() {
	fairy.GoQuiet(func() {
		rt.window.SaveBounds()
		rt.window.closeShell()
		if rt.modelViewers != nil {
			rt.modelViewers.releaseAll()
		}
		if rt.wallpaper != nil {
			rt.wallpaper.Close()
		}
		if rt.gameOverlay != nil {
			rt.gameOverlay.Stop()
		}
		fairy.Quit()
	})
}

// quickStart launches a game for --xxmi-launch. A cold quick start that never showed the main window ends
// the app afterwards unless it runs in the background.
func (rt *runtime) quickStart(key string, first bool) {
	err := rt.startup.wait(context.Background())
	if err != nil && errors.Is(err, context.Canceled) {
		return
	}
	if err != nil {
		_ = infra.ReportError(rt.log, err, "XXMI.QuickStart", infra.Diagnostic{
			Operation: "launch-game", Stage: "startup", Fields: map[string]any{"importer": key},
		})
	} else {
		// A quick start has no dialog to ask about logging or the shader cache with, so it launches as configured.
		err = rt.xxmi.StartGameUnattended(context.Background(), key)
	}
	if err != nil {
		// The importer settings that a failed launch usually needs live on the XXMI screen.
		rt.window.Navigate(string(ui.RouteXXMI))
		message := err.Error()
		if errors.Is(err, xxmi.ErrAPMIGameProcessSelectionRequired) {
			message = ui.T("page.mod.dialog.apmi-game-process.quickStart",
				"processes", strings.Join(xxmi.APMIGameProcessNames(), " / "))
		}
		dialog.Message(nil, "Nahida Desktop", message, dialog.MessageError, dialog.ButtonsOK)
		return
	}
	if first {
		background, err := rt.setting.GetRunInBackground(context.Background())
		if err != nil || background || rt.window.hasShown() {
			return
		}
		// Quitting cancels the watch that closes Nexon processes after the launch. The window may be opened while
		// it runs, so whether to quit is checked again afterwards.
		rt.xxmi.WaitCloseAfterLaunch(context.Background())
		if !rt.window.hasShown() {
			rt.quit()
		}
	}
}

func shouldStartHidden(args []string) bool {
	for index, arg := range args {
		if index > 0 && arg == "--hidden" {
			return true
		}
	}
	return false
}

func livePathInput() (runtimePathInput, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return runtimePathInput{}, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return runtimePathInput{}, err
	}
	return runtimePathInput{
		HomeDir:    home,
		Cwd:        cwd,
		Packaged:   platform.Packaged(),
		DBOverride: os.Getenv("NAHIDA_DB_PATH"),
	}, nil
}

// reportPanic writes a panic on the UI thread to desktop.log with its stack, then lets it end the process.
func reportPanic(log *infra.Log) {
	r := recover()
	if r == nil {
		return
	}
	err, ok := r.(error)
	if !ok {
		err = fmt.Errorf("%v", r)
	}
	_ = infra.ReportError(log, err, "App", infra.Diagnostic{
		Severity:  infra.DiagnosticError,
		Operation: "panic",
		Fields:    map[string]any{"stackTrace": string(debug.Stack())},
	})
	panic(r)
}

// stdLogWriter passes lines of the standard log package to the application log.
type stdLogWriter struct{ log *infra.Log }

func (w stdLogWriter) Write(p []byte) (int, error) {
	w.log.Warn(strings.TrimRight(string(p), "\r\n"), "StdLog")
	return len(p), nil
}

// useStdLogOutput sends the standard log package to desktop.log. fairy reports renderer, device and image upload
// failures only through it, and a windowsgui process has no console to show them.
func useStdLogOutput(l *infra.Log) {
	log.SetFlags(0)
	log.SetOutput(stdLogWriter{log: l})
}

// useCrashOutput keeps the runtime's report of a fatal error on any goroutine in path, which desktop.log cannot
// receive once the process is dying.
func useCrashOutput(log *infra.Log, path string) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		err = debug.SetCrashOutput(file, debug.CrashOptions{})
		_ = file.Close()
	}
	if err != nil {
		_ = infra.ReportError(log, err, "App", infra.Diagnostic{
			Operation: "crash-output", Fields: map[string]any{"path": path},
		})
	}
}
