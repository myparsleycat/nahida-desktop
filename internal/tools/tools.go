package tools

import (
	"context"
	"errors"
	"slices"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modruntime"
	"nahida.live/desktop/internal/nativecompute"
	"nahida.live/desktop/internal/platform"
	bodyshape "nahida.live/desktop/internal/tools/body_shape"
	"nahida.live/desktop/internal/tools/computeanim"
	efmioutline "nahida.live/desktop/internal/tools/efmi_outline"
	facehash "nahida.live/desktop/internal/tools/face_hash"
	fixinspection "nahida.live/desktop/internal/tools/fix_inspection"
	fixtool "nahida.live/desktop/internal/tools/fix_tool"
	fixer4001 "nahida.live/desktop/internal/tools/fixer_4001"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
	glossmask "nahida.live/desktop/internal/tools/gloss_mask"
	lightmapblend "nahida.live/desktop/internal/tools/lightmap_blend"
	liquidemitter "nahida.live/desktop/internal/tools/liquid_emitter"
	"nahida.live/desktop/internal/tools/menumaker"
	"nahida.live/desktop/internal/tools/mipmaps"
	modbisect "nahida.live/desktop/internal/tools/mod_bisect"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
	normalmap "nahida.live/desktop/internal/tools/normal_map"
	outlinetint "nahida.live/desktop/internal/tools/outline_tint"
	stfixlink "nahida.live/desktop/internal/tools/stfix_link"
	"nahida.live/desktop/internal/tools/texture"
	togglepersist "nahida.live/desktop/internal/tools/toggle_persist"
	toggleviewer "nahida.live/desktop/internal/tools/toggle_viewer"
	touchprofile "nahida.live/desktop/internal/tools/touch_profile"
	videotexture "nahida.live/desktop/internal/tools/video_texture"
	wuwafixer "nahida.live/desktop/internal/tools/wuwa_fixer"
	zzmifixer "nahida.live/desktop/internal/tools/zzmi_fixer"
	"nahida.live/desktop/internal/transfer"
	"nahida.live/desktop/internal/xxmi"
)

type BisectSettings interface {
	GetBisectPreserveD3dx(context.Context) (bool, error)
	GetDisabledPrefixStyle(context.Context) (string, error)
}

type ModDisabler interface {
	Disable(context.Context, string) (string, error)
	Enable(context.Context, string) (string, error)
}

type PEDiversifier interface {
	Diversify(context.Context, string, string) (PEDiversificationReport, error)
}

type Options struct {
	Log                    *infra.Log
	EventEmit              func(string, ...any)
	Notify                 func(title, body string) error
	Settings               BisectSettings
	XXMI                   *xxmi.XXMI
	FS                     *platform.FS
	HTTP                   *infra.Client
	Download               *infra.Download
	Transfer               *transfer.Transfer
	Archive                *infra.Archive
	Protocol               *infra.Protocol
	GitHubRate             *infra.GitHubRateCoordinator
	Mod                    ModDisabler
	FindModelViewerPreview func(string) *string
	ImporterForModPath     func(context.Context, string) (string, error)
	// PEDiversifier diversifies packed executable content.
	PEDiversifier PEDiversifier
	// GitHub serves GitHub releases; nil builds one from HTTP, Download and GitHubRate.
	GitHub *github.Client
	// Elevated changes files the application cannot write to; nil fails those writes.
	Elevated elevated.FileGateway
	// Runtimes installs the global mods the tools depend on; nil gives each tool its own.
	Runtimes *modruntime.Manager
	// GameLink reaches the running games through the desktop channel; nil leaves toggle changes to the INIs.
	GameLink togglepersist.Link
}

// ModRuntimes lists the global mods the tools install through modruntime.
func ModRuntimes() []modruntime.Spec {
	return slices.Concat(liquidemitter.RuntimeSpecs(), gimifx.RuntimeSpecs())
}

// Tools is the Wails service the renderer calls. Feature behavior lives in the
// subpackages; this type keeps the binding contract and wires them together.
type Tools struct {
	githubRate      *infra.GitHubRateCoordinator
	modFilesChanged func()

	bisect        *modbisect.Service
	bodyShape     *bodyshape.Service
	efmiOutline   *efmioutline.Service
	fixInspection *fixinspection.Service
	fixTool       *fixtool.Service
	fixer4001     *fixer4001.Service
	computeAnim   *computeanim.Service
	liquidEmitter *liquidemitter.Service
	menuMaker     *menumaker.MenuMaker
	modelViewer   *modelviewer.Service
	gimi          *gimifx.Workspace
	faceHash      *facehash.Service
	mipmaps       *mipmaps.Service
	normalMap     *normalmap.Service
	outlineTint   *outlinetint.Service
	stfixLink     *stfixlink.Service
	lightmapBlend *lightmapblend.Service
	glossMask     *glossmask.Service
	texture       *texture.Service
	persist       *togglepersist.Service
	toggleViewer  *toggleviewer.Service
	touchProfile  *touchprofile.Service
	videoTexture  *videotexture.Service
	wuwa          *wuwafixer.Service
	zzmi          *zzmifixer.Service
}

func New() *Tools { return NewWithOptions(Options{}) }

func NewWithOptions(opts Options) *Tools {
	var modFilesChanged func()
	if mods, ok := opts.Mod.(interface{ InvalidateLibraries() }); ok {
		modFilesChanged = mods.InvalidateLibraries
	}
	if opts.FS == nil {
		opts.FS = platform.NewFS()
	}
	if opts.Protocol == nil {
		opts.Protocol = infra.NewProtocol()
	}
	if opts.GitHub == nil {
		opts.GitHub = github.New(github.Options{
			HTTP: opts.HTTP, Download: opts.Download, Rate: opts.GitHubRate, Log: opts.Log,
		})
	}
	fixInspection := fixinspection.NewWithOptions(fixinspection.Options{
		Log:       opts.Log,
		EventEmit: opts.EventEmit,
		Settings:  opts.Settings,
	})
	fixTool := fixtool.NewWithOptions(fixtool.Options{
		Log:       opts.Log,
		EventEmit: opts.EventEmit,
	})
	zzmi := zzmifixer.NewWithOptions(zzmifixer.Options{
		Log:       opts.Log,
		EventEmit: opts.EventEmit,
		GitHub:    opts.GitHub,
		Runner:    fixTool,
	})
	fixInspection.Register(zzmifixer.NewInspector(zzmi))
	modelViewer := modelviewer.NewWithOptions(modelviewer.Options{
		Archive:                opts.Archive,
		Log:                    opts.Log,
		Protocol:               opts.Protocol,
		FindModelViewerPreview: opts.FindModelViewerPreview,
		ImporterForModPath:     opts.ImporterForModPath,
		Download:               opts.Download,
		EventEmit:              opts.EventEmit,
	})
	toggleViewerSettings, _ := opts.Settings.(toggleviewer.Settings)
	var toggleViewerImporters toggleviewer.Importers
	var videoSupport func(context.Context, string) string
	if opts.XXMI != nil {
		toggleViewerImporters = opts.XXMI
		videoSupport = func(ctx context.Context, importer string) string {
			return string(opts.XXMI.VideoTexturesState(ctx, importer))
		}
	}
	gimi := gimifx.NewWorkspace(gimifx.WorkspaceOptions{Log: opts.Log, Runtimes: opts.Runtimes})
	return &Tools{
		modFilesChanged: modFilesChanged,
		githubRate:      opts.GitHubRate,
		bisect: modbisect.NewWithOptions(modbisect.Options{
			Log:       opts.Log,
			EventEmit: opts.EventEmit,
			Settings:  opts.Settings,
			XXMI:      opts.XXMI,
		}),
		bodyShape: bodyshape.NewWithOptions(bodyshape.Options{
			Log:      opts.Log,
			FS:       opts.FS,
			Protocol: opts.Protocol,
			Mod:      opts.Mod,
		}),
		efmiOutline:   efmioutline.NewWithOptions(efmioutline.Options{Log: opts.Log}),
		fixInspection: fixInspection,
		fixTool:       fixTool,
		fixer4001: fixer4001.NewWithOptions(fixer4001.Options{
			Log:           opts.Log,
			EventEmit:     opts.EventEmit,
			FS:            opts.FS,
			HTTP:          opts.HTTP,
			Download:      opts.Download,
			Archive:       opts.Archive,
			XXMI:          opts.XXMI,
			PEDiversifier: opts.PEDiversifier,
			GitHub:        opts.GitHub,
			Elevated:      opts.Elevated,
		}),
		computeAnim: computeanim.NewWithOptions(computeanim.Options{
			Log:       opts.Log,
			Mod:       opts.Mod,
			FS:        opts.FS,
			EventEmit: opts.EventEmit,
		}),
		videoTexture: videotexture.NewWithOptions(videotexture.Options{
			Log: opts.Log, Mod: opts.Mod, FS: opts.FS, EventEmit: opts.EventEmit,
			Download: opts.Download, Archive: opts.Archive, Support: videoSupport,
		}),
		liquidEmitter: liquidemitter.NewWithOptions(liquidemitter.Options{
			Log:      opts.Log,
			Mod:      opts.Mod,
			Viewer:   modelViewer,
			FS:       opts.FS,
			Runtimes: opts.Runtimes,
		}),
		menuMaker:     menumaker.NewWithOptions(menumaker.Options{Log: opts.Log, HTTP: opts.HTTP}),
		modelViewer:   modelViewer,
		faceHash:      facehash.New(gimi),
		mipmaps:       mipmaps.New(gimi),
		normalMap:     normalmap.New(gimi),
		outlineTint:   outlinetint.New(gimi),
		stfixLink:     stfixlink.New(gimi),
		lightmapBlend: lightmapblend.New(gimi),
		glossMask:     glossmask.New(gimi),
		gimi:          gimi,
		texture: texture.NewWithOptions(texture.Options{
			Log:       opts.Log,
			EventEmit: opts.EventEmit,
			Download:  opts.Download,
			Archive:   opts.Archive,
		}),
		persist: togglepersist.NewWithOptions(togglepersist.Options{
			Log:       opts.Log,
			EventEmit: opts.EventEmit,
			Settings:  opts.Settings,
			XXMI:      opts.XXMI,
			Link:      opts.GameLink,
		}),
		toggleViewer: toggleviewer.NewWithOptions(toggleviewer.Options{
			Log:       opts.Log,
			EventEmit: opts.EventEmit,
			Settings:  toggleViewerSettings,
			Importers: toggleViewerImporters,
		}),
		touchProfile: touchprofile.NewWithOptions(touchprofile.Options{
			Log:       opts.Log,
			EventEmit: opts.EventEmit,
			FS:        opts.FS,
			Protocol:  opts.Protocol,
			Mod:       opts.Mod,
			XXMI:      opts.XXMI,
		}),
		wuwa: wuwafixer.NewWithOptions(wuwafixer.Options{
			Transfer:       opts.Transfer,
			OnRulesChanged: fixInspection.QueueWuwaRules,
			OnModChanged:   fixInspection.QueueWuwaChange,
			Log:            opts.Log,
			EventEmit:      opts.EventEmit,
			Notify:         opts.Notify,
			Settings:       opts.Settings,
			GitHub:         opts.GitHub,
			Runner:         fixTool,
		}),
		zzmi: zzmi,
	}
}

func (t *Tools) UseClient(client *db.Client) {
	if t.githubRate != nil && client != nil {
		t.githubRate.UseAppState(client.AppState)
	}
	t.bisect.UseClient(client)
	t.efmiOutline.UseClient(client)
	t.liquidEmitter.UseClient(client)
	t.gimi.UseClient(client)
	t.computeAnim.UseClient(client)
	t.videoTexture.UseClient(client)
	t.fixInspection.UseClient(client)
	t.fixTool.UseClient(client)
	t.fixer4001.UseClient(client)
	t.texture.UseClient(client)
	t.toggleViewer.UseClient(client)
	t.wuwa.UseClient(client)
	t.zzmi.UseClient(client)
}

// UseProxyURL gives the tools that start network processes of their own the app's local proxy relay.
func (t *Tools) UseProxyURL(url string) {
	t.fixer4001.UseProxyURL(url)
}

func (t *Tools) UseAppData(data *appdata.Store) {
	t.bisect.UseAppData(data)
	t.fixer4001.UseAppData(data)
	t.modelViewer.UseAppData(data)
	t.persist.UseAppData(data)
	t.texture.UseAppData(data)
	t.touchProfile.UseAppData(data)
	t.videoTexture.UseAppData(data)
	t.wuwa.UseAppData(data)
	t.zzmi.UseAppData(data)
}

func (t *Tools) UseNativeCompute(library *nativecompute.Library) {
	t.modelViewer.UseNativeCompute(library)
	t.texture.UseNativeCompute(library)
}

func (t *Tools) CompressUncompressedTextures(
	ctx context.Context,
	textures []texture.UncompressedTexture,
	backup bool,
	progress func(done, total int, path string),
) (texture.TextureResizeResult, error) {
	return t.texture.CompressUncompressed(ctx, textures, backup, progress)
}

func (t *Tools) ServiceShutdown() error {
	return errors.Join(
		t.shutdownFixTool(),
		t.shutdownFixInspections(),
		t.shutdownBisect(),
		t.stopWuwaAutoUpdateCheck(),
		t.shutdownTouchProfiles(),
		t.shutdownBodyShape(),
		t.shutdownModelViewer(),
		t.shutdownPersistWatcher(),
		t.shutdownToggleViewer(),
	)
}
