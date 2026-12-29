package app

import (
	"context"
	"errors"
	"path/filepath"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/blenderlink"
	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamemcp"
	"nahida.live/desktop/internal/httpcache"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/nativecompute"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/provenance"
	"nahida.live/desktop/internal/setting"
)

type runtimePathInput struct {
	HomeDir    string
	Cwd        string
	Packaged   bool
	DBOverride string
}

type runtimePaths struct {
	Root string
	DB   string
	Logs string
}

// bootRuntime opens the shared app data root, configures the logger,
// and always opens the store. This is the path app.Run uses.
func bootRuntime(
	ctx context.Context,
	rt *runtime,
	in runtimePathInput,
) (runtimePaths, error) {
	data, err := appdata.Locate(in.HomeDir)
	if err != nil {
		return runtimePaths{}, err
	}
	rt.elevated.UseAppData(data)
	dbPath := in.DBOverride
	if dbPath == "" {
		if in.Packaged {
			dbPath, err = data.Resolve(appdata.DatabaseFile)
			if err != nil {
				return runtimePaths{Root: data.Root()}, err
			}
		} else {
			dbPath = filepath.Join(in.Cwd, "local.db")
		}
	}

	// The restore runs before the root and the logs directory are created because either may be one
	// of the denied entries; its outcome is logged once the log file is configured. Creating the logs
	// directory also creates the root.
	restored, accessErr := rt.appDataAccess.restore(ctx, startupAppDataEntries(data, dbPath))
	logs, err := data.EnsureDir(appdata.LogsDir)
	if err != nil {
		if accessErr != nil {
			return runtimePaths{Root: data.Root()}, accessErr
		}
		return runtimePaths{Root: data.Root()}, err
	}
	paths := runtimePaths{Root: data.Root(), DB: dbPath, Logs: logs}
	rt.configureLog(paths, in.Packaged)
	if accessErr != nil {
		_ = infra.ReportError(rt.log, accessErr.cause, "AppData", infra.Diagnostic{
			Operation: "restore-access", Stage: "startup", Fields: map[string]any{"paths": accessErr.paths},
		})
		return paths, accessErr
	}
	if len(restored) > 0 {
		rt.log.Warn(map[string]any{"paths": restored}, "AppData.restoreAccess")
	}

	rt.appData = data
	trustCache, err := data.Resolve(appdata.SigstoreDir)
	if err != nil {
		return paths, err
	}
	rt.provenance = provenance.NewTrust(rt.http, trustCache, rt.log)
	rt.xxmi.UseProvenance(rt.provenance)
	imageCacheDir, err := data.EnsureDir(appdata.ImageCacheDir)
	if err != nil {
		// An empty Dir makes the cache fetch every image without storing it.
		_ = infra.ReportError(rt.log, err, "AppData", infra.Diagnostic{
			Severity: infra.DiagnosticWarn, Operation: "image-cache", Stage: "ensure-dir",
		})
		imageCacheDir = ""
	}
	rt.imageCache = httpcache.New(httpcache.Options{Client: rt.http, Log: rt.log, Dir: imageCacheDir})
	rt.setting.UseAppData(data)
	rt.xxmi.UseAppData(data)
	rt.mod.UseAppData(data)
	rt.drive.UseAppData(data)
	rt.tools.UseAppData(data)
	rt.tools.UseNativeCompute(nativecompute.New(data, rt.log))
	rt.xxmi.UseTextureCompressor(rt.tools.CompressUncompressedTextures)
	rt.optiscaler.UseAppData(data)
	rt.reshade.UseAppData(data)
	rt.blenderLink = blenderlink.NewManager(blenderlink.Options{
		Log: rt.log, EventEmit: rt.emit, AppData: data, Handler: rt.tools.BlenderLink(),
	})
	if err := rt.agent.UseAppData(data); err != nil {
		return runtimePaths{Root: data.Root()}, err
	}
	if err := rt.Init(ctx, paths.DB); err != nil {
		return paths, err
	}
	return paths, nil
}

func (rt *runtime) configureLog(paths runtimePaths, packaged bool) {
	opts := infra.LogOptions{Dev: !packaged}
	if packaged {
		opts.Dest = infra.DesktopLogPath(paths.Logs)
	}
	rt.log.Configure(opts)
}

func (rt *runtime) Init(ctx context.Context, dbPath string) error {
	store, err := infra.OpenStore(ctx, dbPath)
	if err != nil {
		return err
	}
	if rt.store != nil {
		_ = infra.ReportError(
			rt.log,
			rt.store.Close(),
			"Runtime",
			infra.Diagnostic{Operation: "startup", Stage: "close-previous-store"},
		)
	}
	rt.store = store
	games := gamecontrol.New(rt.gameLink, rt.screen, rt.xxmi)
	games.UseLibrary(rt.appData, rt.mod)
	rt.gameMCP = gamemcp.New(store.DB.AppState, games)
	rt.agent.UseGameMCP(store.DB.AppState, rt.gameMCP)
	rt.updater.AttachGitHubRate(store.DB.AppState, rt.log)
	rt.setting.UseClient(store.DB)
	rt.loadGitHubToken(ctx)
	rt.setting.UseLocale(platform.SystemLocale())
	rt.transfer.UseSettings(rt.setting)
	if err := rt.setting.MigrateLegacyStorage(ctx); err != nil {
		return rt.failInit(err, "migrate-settings")
	}
	if _, err := rt.setting.Get(ctx, setting.KeyGeneralLanguage); err != nil {
		return rt.failInit(err, "read-language")
	}
	level, err := rt.setting.Get(ctx, setting.KeyGeneralLogLevel)
	if err != nil {
		return rt.failInit(err, "read-log-level")
	}
	s, _ := level.(string)
	rt.log.SetLevel(s)
	if err := rt.initProxy(ctx); err != nil {
		return rt.failInit(err, "proxy")
	}
	if err := rt.transfer.ApplyBandwidthLimitsFromSettings(ctx); err != nil {
		return rt.failInit(err, "bandwidth-settings")
	}
	rt.auth.UseClient(store.DB)
	rt.xxmi.UseClient(store.DB)
	if err := rt.xxmi.RecoverPendingUpdate(ctx); err != nil {
		_ = infra.ReportError(rt.log, err, "Runtime", infra.Diagnostic{
			Operation: "startup", Stage: "recover-xxmi-update",
		})
	}
	rt.reshade.UseClient(store.DB)
	rt.gamebanana.UseClient(store.DB)
	rt.mod.UseClient(store.DB)
	rt.mod.UseSettings(rt.setting)
	rt.modRuntime.UseClient(store.DB)
	rt.native.StartFocusTracking()
	rt.tools.UseClient(store.DB)
	rt.backup.UseClient(store.DB)
	if err := rt.agent.UseClient(ctx, store.DB); err != nil {
		return rt.failInit(err, "agent")
	}
	return nil
}

// Close stops the services in order and names each step on watch, so a step that never returns can be logged.
func (rt *runtime) Close(watch *infra.StallWatch) error {
	var err error
	step := func(stage string, stop func()) {
		watch.Stage(stage)
		stop()
	}
	shutdown := func(stage string, stop func() error) {
		watch.Stage(stage)
		err = errors.Join(err, infra.AnnotateError(stop(), infra.Diagnostic{Stage: stage}))
	}

	if rt.gameMCP != nil {
		step("game-mcp", rt.gameMCP.Close)
	}
	if rt.gameOverlay != nil {
		step("game-overlay", rt.gameOverlay.wait)
	}
	previewCtx, cancelPreviews := context.WithTimeout(context.Background(), gamePreviewShutdownTimeout)
	shutdown("game-previews", func() error { return rt.tools.CloseGamePreviews(previewCtx) })
	cancelPreviews()
	// Stopping startup also cancels the GameLink manager.
	step("startup", rt.startup.stop)
	if rt.ui != nil {
		step("ui-settings", rt.ui.Close)
	}
	step("github-rate", rt.githubRate.Close)
	if rt.imageCache != nil {
		step("image-cache", rt.imageCache.Close)
	}
	step("game-link", rt.gameLink.Shutdown)
	if rt.blenderLink != nil {
		step("blender-link", rt.blenderLink.Shutdown)
	}
	step("elevated-lifecycle", rt.elevatedLifecycle.shutdown)
	shutdown("elevated-helper", rt.elevated.Close)
	step("gamebanana-login", rt.gameBananaLogin.Close)
	watch.Stage("gamebanana")
	_ = infra.ReportError(
		rt.log,
		rt.gamebanana.ServiceShutdown(),
		"Runtime",
		infra.Diagnostic{Operation: "shutdown", Stage: "gamebanana"},
	)
	if rt.proxyRelay != nil {
		watch.Stage("proxy-relay")
		err = errors.Join(err, rt.proxyRelay.Close())
		rt.proxyRelay = nil
	}
	shutdown("updater", rt.updater.ServiceShutdown)
	shutdown("protocol", rt.protocol.ServiceShutdown)
	shutdown("transfer", rt.transfer.ServiceShutdown)
	shutdown("auth", rt.auth.ServiceShutdown)
	shutdown("backup", rt.backup.ServiceShutdown)
	shutdown("xxmi", rt.xxmi.ServiceShutdown)
	shutdown("mod", rt.mod.ServiceShutdown)
	shutdown("agent", rt.agent.ServiceShutdown)
	shutdown("tools", rt.tools.ServiceShutdown)
	shutdown("native", rt.native.Close)
	err = infra.ReportError(rt.log, err, "Runtime", infra.Diagnostic{Operation: "shutdown"})

	if rt.store != nil {
		watch.Stage("store")
		storeErr := rt.store.Close()
		_ = infra.ReportError(rt.log, storeErr, "Runtime", infra.Diagnostic{Operation: "shutdown", Stage: "store"})
		err = errors.Join(err, storeErr)
	}
	watch.Stage("log")
	err = errors.Join(err, rt.log.Close())
	watch.Stop()
	return err
}

func (rt *runtime) failInit(err error, stage string) error {
	_ = infra.ReportError(
		rt.log,
		err,
		"Runtime",
		infra.Diagnostic{Operation: "startup", Stage: stage},
	)
	return err
}
