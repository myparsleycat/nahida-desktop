package ui

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"image"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

const modelViewerSurfaceKey = "model-viewer.surface"

var errViewerToolReadOnly = errors.New("the mod is read-only")

// ModelViewer is the screen of one model viewer window: a mod rendered with an orbit camera beside the
// toggles its INI declares. Its state belongs to the UI thread.
type ModelViewer struct {
	app      *App
	tools    *tools.Tools
	platform *platform.Shell
	log      *infra.Log
	dark     func() bool
	font     string
	path     string

	ctx    context.Context
	cancel context.CancelFunc
	closed bool

	allowArchive         bool
	archivePrompt        *viewerArchivePrompt
	loading              bool
	loadSeq              uint64
	loadProgress         viewerLoadProgress
	loadTracker          *viewerLoadTracker
	suppressLoadProgress bool
	loadErr              string
	toolReadOnly         bool
	scene                *viewerScene
	// opened is set once a scene installs. Until then openFailed, when set, takes a load failure instead of the
	// viewer showing it, as headless flows like wallpaper layer batching do.
	opened          bool
	openFailed      func(error)
	wallpaperLoaded func(error)
	// state holds the transport's default values with the user's selections and their effects over them.
	state map[string]any
	// preview replaces state while a choice in an open list is highlighted, and previewForm the form.
	preview     map[string]any
	previewForm *string
	// resolved is the shown toggle state with the transport's state rules applied, and toggleStates the mesh
	// states it gives without an animation frame.
	resolved     map[string]any
	toggleStates []modelviewer.ViewerMeshState
	form         string
	anim         viewerAnimation
	// compute is the deformer of the clip being played, or nil for a clip without one.
	compute *viewerCompute
	// charMotion plays the character's game motions; motionCancel stops them loading. motionFailed names the last
	// motions that failed to load or play, which start again only for another scene or character, or after the
	// setting is toggled. motionDismissed turns the motions off in this viewer only. motionSuppressed skips loading
	// motions in viewers that only snapshot a scene without affecting the persisted MotionOff state.
	charMotion       *viewerMotion
	motionCancel     context.CancelFunc
	motionFailed     viewerCharacterKey
	motionDismissed  bool
	motionSuppressed bool
	// downloads holds the progress of the character data the motions and the original model download.
	downloads viewerDownloads
	// originalCancel stops the original model named by originalLoading loading; originalFailed names the last one
	// that failed, which loads again only for another scene or character, or after the setting is toggled.
	originalCancel  context.CancelFunc
	originalLoading viewerCharacterKey
	originalFailed  viewerCharacterKey
	characterForms  viewerCharacterForms
	expression      viewerExpression
	ineffective     viewerIneffective
	overlayMenus    viewerOverlayMenus
	// highlightGameTextures tints the meshes the mod binds no diffuse texture to.
	highlightGameTextures bool
	// textureInfoOpen shows the popover of the animation bar's texture chip.
	textureInfoOpen bool
	// choicePending holds the texture choices by part that wait to be written to nhd.json while choiceSaving
	// reports a write running.
	choicePending map[string]string
	choiceSaving  bool
	camera        orbitCamera
	mirrorX       bool
	home          orbitCamera
	normalMaps    bool
	// orientation is the user's turn of the model in degrees of roll, pitch and yaw.
	orientation vec3
	doubleSided bool
	showFloor   bool
	// exposureDraft is the exposure being typed, until it is committed.
	exposureDraft *string
	renderer      viewerRenderer
	viewports     map[*fairy.Window]*viewerViewport
	// surfaceSize is the device-pixel size of the last draw, which a preview capture renders at.
	surfaceSize [2]int
	// revision counts scene changes the camera does not show, for viewport invalidation.
	revision               uint64
	uploading              bool
	textureUpgradesPending bool
	textureUpgradeCancel   context.CancelFunc
	drawErr                string
	// uploadErr is set when the scene could not be uploaded again after the device was lost; it holds further
	// attempts until Retry.
	uploadErr string
	// window is the window that hosts the interactive viewer. postWindow mirrors it for background progress updates.
	window     *fairy.Window
	postWindow atomic.Pointer[fairy.Window]
	// imageFailures logs each menu or toggle picture that cannot be read once, not on every request for it.
	imageFailures infra.DiagnosticThrottle
	// liveBlendFailures logs, by mesh ID, a Blender live mesh's bone weights that cannot be read or mapped once per
	// episode, not on every update.
	liveBlendFailures map[string]*infra.DiagnosticThrottle
	dragStart         orbitCamera
	dragPanning       bool
	// dragLast is the movement of the drag already handed to motion.
	dragLast [2]float32
	motion   cameraMotion
	// axisHover is the head of the axis gizmo under the pointer.
	axisHover string
	width     float32
	height    float32
	// tool is the tool that edits the model in this viewer, or nil for the plain viewer.
	tool *viewerTool
	// pressAt is where the last primary press on the model began, which a click picks at.
	pressAt [2]float32
	// pickSeq counts surface picks, so a pick that waited for its source indices reports only while latest.
	pickSeq     uint64
	togglesOpen bool
	// splitWidth is the width the viewer and the toggles share; sideWidth is the toggles' share of it, which
	// sideClosed hides, and sideDragStart their width when a drag of the splitter began.
	splitWidth    float32
	sideWidth     float32
	sideClosed    bool
	sideDragStart float32
	// sourceIndices caches the source index buffers read for picks, by URL.
	sourceIndices map[string][]uint32
	// shownDark is the theme the window's colours were last set for.
	shownDark *bool
	// pendingVariants holds the position variants being loaded, by mesh and variant index.
	pendingVariants map[[2]int]bool
	// pendingMeshes holds the meshes being loaded, by index, and meshLoads limits how many read at once.
	pendingMeshes map[int]bool
	// blender is set for a viewer of a Blender live link scene instead of a mod folder.
	blender *viewerBlenderSource
	// liveWanted holds, by mesh index, the newest Blender live geometry still to apply.
	liveWanted map[int]string
	// liveTextureWanted holds, by texture key, the newest Blender live texture still to apply.
	liveTextureWanted map[string]string
	// pendingLive holds the Blender live updates that arrived while the scene loaded, which install applies.
	pendingLive []modelviewer.ModelViewerLiveUpdate
	meshLoads   chan struct{}
	// untrimmed is the GPU size of the meshes released since the device was last trimmed.
	untrimmed int
	// loadFailureShown is set once the scene's first unreadable mesh or position variant was shown.
	loadFailureShown bool
	toonAssets       viewerToonAssets
	// toonDraft holds the shading values being changed in the toon menu, which toonDraftTimer stores once they
	// stop changing.
	toonDraft      toonShading
	toonDraftTimer *time.Timer

	// toasts shows the viewer's notices: the main window's toasts in the dialog, its own in a window.
	toasts         *kit.Toaster
	windowToasts   kit.Toaster
	previewPath    string
	savingPreview  bool
	savingPNG      bool
	confirmPreview bool
	// gameLinked is set while a running game that loads the mod takes toggle changes through the desktop
	// channel; applyingToGame while those changes are being sent.
	gameLinked    bool
	gameLinkCheck int
	// importer is the importer of the game whose mods the viewer was opened from.
	importer       string
	applyingToGame bool
	// gamePreview shows the previewed values in the running games while gamePreviewShown is set. previewVars are
	// the variables the highlighted choice sets, which the games get even when they equal the selected values.
	gamePreview      *tools.GamePreview
	gamePreviewShown bool
	previewVars      []string
	// scenePreview is set while the scene was last evaluated from preview rather than state.
	scenePreview bool
	// togglePresets are the mod's toggle presets for the Toggle menu, presetDraft the open save dialog, and
	// applyingPreset set while a preset is being applied.
	togglePresets      []mod.TogglePreset
	togglePresetsSeq   uint64
	presetDraft        *viewerPresetDraft
	applyingPreset     bool
	character          *viewerCharacter
	characterSelection viewerCharacterSelection

	// wallpaper is the snapshot a desktop wallpaper viewer restores over each scene it installs, nil for other
	// viewers. wallpaperPaused stops its surface animating while windows cover the desktop.
	wallpaper           *ViewerWallpaper
	wallpaperReady      bool
	wallpaperPaused     bool
	wallpaperFrame      wallpaperFrame
	wallpaperSettings   wallpaperRenderSettings
	wallpaperPreview    bool
	previewJobs         int
	previewClosed       func()
	wallpaperKey        string
	wallpaperAspect     float64
	editingWallpaper    bool
	editAppearance      *WallpaperAppearance
	commitWallpaperEdit func()
	wallpaperEditSize   [2]float32
	// sequence plays a wallpaper's shots, or the Wallpaper Maker's preview; maker is the open Wallpaper Maker.
	sequence *sequencer
	maker    *wallpaperMaker
}

// NewModelViewer makes the viewer of the mod at path and starts loading it. Call it on the UI thread.
func (s *App) NewModelViewer(path string) *ModelViewer {
	v := s.createModViewer(path)
	v.allowArchive = true
	v.load()
	return v
}

func (s *App) createModViewer(path string) *ModelViewer {
	if s.deps.Mod == nil {
		return s.createModelViewer(path, nil, nil, nil, noImporter, nil)
	}
	v := s.createModelViewer(path, nil, nil, nil, "", nil)
	ready := s.deps.LibraryReady
	if ready == nil {
		ready = s.deps.Ready
	}
	runAfter(v.ctx, ready, func(ctx context.Context) {
		game, err := s.deps.Mod.GameForModPath(ctx, path)
		if err != nil {
			_ = infra.ReportError(s.deps.Log, err, "ModelViewer", infra.Diagnostic{
				Operation: "read-importer", Fields: map[string]any{"modPath": path},
			})
		}
		importer := noImporter
		if game != nil {
			importer = importerOf(*game)
		}
		fairy.Go(func() {
			if ctx.Err() == nil {
				v.importer = importer
			}
		})
	})
	return v
}

// newModelViewer opens a viewer of the mod at path, or of a Blender live link scene when blender is set; path is
// then only the viewer's name.
func (s *App) newModelViewer(
	path string, blender *viewerBlenderSource, wallpaper *ViewerWallpaper, tool *viewerTool,
	importer string, toasts *kit.Toaster,
) *ModelViewer {
	v := s.createModelViewer(path, blender, wallpaper, tool, importer, toasts)
	v.load()
	return v
}

func (s *App) createModelViewer(
	path string, blender *viewerBlenderSource, wallpaper *ViewerWallpaper, tool *viewerTool,
	importer string, toasts *kit.Toaster,
) *ModelViewer {
	parent := context.Background()
	if wallpaper != nil && wallpaper.AssetDir != "" && len(wallpaper.CharacterAssets) > 0 {
		var game string
		if wallpaper.Character != nil {
			game = wallpaper.Character.Game
		}
		parent = modelviewer.WithWallpaperCharacterFiles(parent, wallpaper.AssetDir, game, wallpaper.CharacterAssets)
	}
	ctx, cancel := context.WithCancel(parent)
	v := &ModelViewer{
		blender:     blender,
		wallpaper:   wallpaper,
		tool:        tool,
		app:         s,
		tools:       s.deps.Tools,
		platform:    s.deps.Platform,
		log:         s.deps.Log,
		dark:        s.Dark,
		font:        s.font,
		path:        path,
		ctx:         ctx,
		cancel:      cancel,
		normalMaps:  true,
		doubleSided: true,
		sideWidth:   viewerSideWidth,
		toasts:      toasts,
		importer:    importer,
	}
	if v.toasts == nil {
		v.toasts = &v.windowToasts
	}
	if s.viewers == nil {
		s.viewers = map[*ModelViewer]struct{}{}
	}
	s.viewers[v] = struct{}{}
	if wallpaper != nil {
		v.toasts = &v.windowToasts
		v.normalMaps, v.doubleSided = wallpaper.NormalMaps, wallpaper.DoubleSided
		v.motionDismissed = wallpaper.MotionOff
	}
	return v
}

// Title is the window title for the viewer.
func (v *ModelViewer) Title() string {
	title := T("page.tools.model_viewer.title")
	if v.wallpaper != nil {
		if v.scene != nil && v.scene.transport.Name != "" {
			return v.scene.transport.Name + " - " + title
		}
		return title
	}
	return modname.DisplayName(v.path) + " - " + title
}

// Colors returns the window colours of the current theme.
func (v *ModelViewer) Colors() (dark bool, background, text fairy.Color) {
	dark = v.dark()
	t := Theme(dark, v.app.blur, v.font)
	return dark, t.Background, t.Foreground
}

// Close cancels loading and frees the model. Call it on the UI thread when the window closes.
func (v *ModelViewer) Close() {
	if v.closed {
		return
	}
	v.closed = true
	v.archivePrompt = nil
	v.postWindow.Store(nil)
	v.loadTracker.stop()
	v.loadTracker = nil
	for _, viewport := range v.viewports {
		viewport.cancelFrame()
		viewport.targets.release()
	}
	clear(v.viewports)
	if v.app != nil {
		delete(v.app.viewers, v)
	}
	v.motion.stop()
	v.cancel()
	if v.gamePreview != nil {
		v.gamePreview.Close()
	}
	v.flushToonDraft()
	v.releaseScene()
	v.toonAssets.release()
	if v.renderer.generation != 0 {
		_ = fairy.UseDevice(func(fairy.GPU) error {
			v.renderer.release()
			return nil
		})
	}
	// The driver keeps the system memory of the released mesh buffers until the device is trimmed.
	if err := fairy.TrimDevice(); err != nil {
		v.log.Warn(fmt.Sprintf("Model viewer could not trim the graphics device: %v", err), "ModelViewer.Close")
	}
	if v.app != nil && len(v.app.viewers) > 0 {
		shareViewerCacheBudgets(v.app.viewers)
	}
}

func (v *ModelViewer) releaseScene() {
	v.pendingLive = nil
	v.liveWanted, v.liveTextureWanted = nil, nil
	v.uploading = false
	v.textureUpgradesPending = false
	if v.textureUpgradeCancel != nil {
		v.textureUpgradeCancel()
	}
	v.cancelSchedule()
	v.stopCompute(false)
	v.stopMotion()
	v.motionFailed = viewerCharacterKey{}
	v.cancelOriginal()
	v.originalFailed = viewerCharacterKey{}
	v.cancelCharacterForm()
	scene := v.scene
	v.scene = nil
	v.disposeScene(scene)
}

func (v *ModelViewer) disposeScene(scene *viewerScene) {
	if scene == nil {
		return
	}
	scene.gpu.release()
	scene.original.release()
	scene.original = nil
	if id := scene.transport.MemorySessionID; id != "" && v.tools != nil {
		var post func(func())
		if v.wallpaperPreview {
			post = v.previewJob(fairy.Go)
		}
		go func() {
			_, _ = v.tools.CleanupModelViewer(context.Background(), id)
			if post != nil {
				post(func() {})
			}
		}()
	}
}

func (v *ModelViewer) read(ctx context.Context, url string) ([]byte, error) {
	return v.tools.ReadModelViewerResource(ctx, url)
}

func (v *ModelViewer) tracksLoadProgress() bool {
	return !v.isWallpaperPlayback() && !v.suppressLoadProgress
}

// load reads the mod on a background goroutine and installs it on the UI thread.
func (v *ModelViewer) load() {
	var password string
	if v.archivePrompt != nil {
		password = v.archivePrompt.password
		v.archivePrompt.password = ""
		v.archivePrompt = nil
	}

	v.loading, v.loadErr, v.uploadErr = true, "", ""
	v.loadSeq++
	v.loadProgress = viewerLoadProgress{}
	v.loadTracker.stop()
	v.loadTracker = nil
	v.toolReadOnly = false
	v.wallpaperReady = false
	v.releaseScene()
	ctx, seq := v.ctx, v.loadSeq
	var tracker *viewerLoadTracker
	if v.tracksLoadProgress() {
		tracker = newViewerLoadTracker(func(fn func()) {
			if w := v.postWindow.Load(); w != nil {
				w.Post(fn)
				return
			}
			fairy.Go(fn)
		}, func(progress viewerLoadProgress) {
			if v.closed || !v.loading || v.loadSeq != seq || ctx.Err() != nil {
				return
			}
			v.loadProgress = progress
		})
		v.loadTracker = tracker
	}
	go func() {
		defer tracker.stop()
		scene, err := v.loadScene(ctx, tracker, password)
		fairy.Go(func() {
			if v.loadSeq != seq {
				v.disposeScene(scene)
				return
			}
			v.finishLoad(ctx, scene, err)
		})
	}()
}

func (v *ModelViewer) archivePreview() bool {
	return v.scene != nil && v.scene.transport.FromArchive
}

func (v *ModelViewer) modReadOnly() bool {
	return v.toolReadOnly || v.scene != nil && v.scene.transport.ReadOnly
}

func (v *ModelViewer) finishLoad(ctx context.Context, scene *viewerScene, err error) {
	v.loading = false
	defer v.finishPreviewClose()
	if v.closed || ctx.Err() != nil {
		v.disposeScene(scene)
		return
	}
	if v.allowArchive && infra.IsArchivePasswordError(err) {
		v.archivePrompt = &viewerArchivePrompt{retry: errors.Is(err, infra.ErrArchivePasswordOrCorrupt)}
		return
	}
	if errors.Is(err, errViewerToolReadOnly) {
		v.toolReadOnly = true
		return
	}
	if err != nil || !v.isWallpaperPlayback() {
		defer v.finishWallpaperLoad(err)
	}
	if err != nil {
		if !v.opened && v.openFailed != nil {
			v.openFailed(err)
			return
		}
		switch {
		case errors.Is(err, infra.ErrArchiveFormat):
			v.loadErr = T("page.tools.model_viewer.archive.format")
		case errors.Is(err, infra.ErrArchiveLimit):
			v.loadErr = T("page.tools.model_viewer.archive.limit")
		case errors.Is(err, modelviewer.ErrArchiveExtract):
			v.loadErr = T("page.tools.model_viewer.archive.extract_failed")
		case errors.Is(err, modelviewer.ErrArchiveNoINI):
			v.loadErr = T("page.tools.model_viewer.archive.no_ini")
		default:
			v.loadErr = err.Error()
		}
		return
	}
	v.opened = true
	v.install(scene)
	v.prepareWallpaper()
}

func (v *ModelViewer) loadScene(
	ctx context.Context,
	progress *viewerLoadTracker,
	password string,
) (scene *viewerScene, err error) {
	rendererReady := prepareViewerRenderer()
	stage := "wait-startup"
	defer func() {
		if err == nil || ctx.Err() != nil || infra.IsCancellationError(err) {
			return
		}
		if !infra.IsArchivePasswordError(err) && !errors.Is(err, errViewerToolReadOnly) {
			err = infra.ReportError(v.log, err, "ModelViewer.load", infra.Diagnostic{
				Operation: "load", Stage: stage, Fields: map[string]any{"modPath": v.path},
			})
		}
	}()
	if v.tools == nil {
		return nil, fmt.Errorf("%s", T("page.tools.model_viewer.model_data_unavailable"))
	}
	// A --model-viewer launch opens the viewer while startup maintenance still runs.
	if s := v.app; s != nil && s.deps.Ready != nil {
		if err := s.deps.Ready(ctx); err != nil {
			return nil, err
		}
	}
	stage = "load-transport"
	var transport modelviewer.ModelViewerTransport
	var characterLoad *viewerCharacterLoad
	if b := v.blender; b != nil {
		progress.report(viewerLoadStageLoadScene, 0, 0)
		transport, err = v.tools.BlenderLink().OpenScene(ctx, b.link, b.importer)
	} else if v.wallpaper != nil && v.wallpaper.Scene != nil {
		progress.report(viewerLoadStageLoadScene, 0, 0)
		transport, err = v.tools.LoadWallpaperScene(ctx, v.wallpaper.Scene)
	} else {
		options := modelviewer.LoadOptions{AllowArchive: v.allowArchive, ArchivePassword: password}
		if progress != nil {
			options.Progress = func(p modelviewer.LoadProgress) {
				progress.report(viewerLoadStage(p.Stage), p.Done, p.Total)
			}
		}
		if v.wallpaper == nil && v.app != nil && v.app.deps.Mod != nil {
			options.NeedsCharacter = func(ctx context.Context, opened string) bool {
				characterLoad = v.resolveCharacter(ctx, opened)
				return characterLoad.needsDetection()
			}
		}
		transport, err = v.tools.LoadModViewerWithOptions(ctx, v.path, options)
	}
	if err != nil {
		return nil, err
	}
	release := func() {
		if transport.MemorySessionID != "" {
			_, _ = v.tools.CleanupModelViewer(context.Background(), transport.MemorySessionID)
		}
	}
	if v.tool != nil && transport.ReadOnly {
		release()
		return nil, errViewerToolReadOnly
	}
	if v.wallpaper != nil {
		characterLoad = v.resolveCharacter(ctx, transport.OpenedModPath)
	} else if transport.DetectedCharacter != nil {
		if transport.FromArchive {
			characterLoad = &viewerCharacterLoad{}
		}
		v.detectCharacter(ctx, characterLoad, &transport)
	}
	stage = "read-meshes"
	var state map[string]any
	var form string
	if v.wallpaper != nil {
		state, form = v.wallpaper.State, v.wallpaper.Form
		if v.wallpaper.playbackOnly {
			transport.Textures, err = v.wallpaper.playbackTextures(ctx, transport)
			if err != nil {
				release()
				return nil, err
			}
		}
	} else {
		form = transport.InitialForm(state)
	}
	_, states := modelviewer.EvaluateViewerState(transport, state, form)
	var onRead func(done, total int)
	if progress != nil {
		onRead = func(done, total int) { progress.report(viewerLoadStageReadMeshes, done, total) }
	}
	scene, err = buildViewerScene(ctx, v.read, transport, states, onRead)
	if err != nil {
		release()
		return nil, err
	}
	scene.initialForm = form
	stage = "upload"
	var onUpload func(done, total int)
	if progress != nil {
		onUpload = func(done, total int) { progress.report(viewerLoadStageUpload, done, total) }
	}
	scene.gpu, err = uploadViewerScene(
		ctx,
		rendererReady,
		v.read,
		v.tools.ViewerTextureDDS,
		v.log,
		transport,
		viewerMeshUploads(scene),
		scene.colorTextureKeys(),
		onUpload,
	)
	if err != nil {
		release()
		return nil, err
	}
	scene.character = characterLoad
	return scene, nil
}

const (
	viewerMeshBudgetFloor, viewerMeshBudgetCeiling       = 256 << 20, 2 << 30
	viewerVariantBudgetFloor, viewerVariantBudgetCeiling = 128 << 20, 1 << 30
)

// viewerCacheBudgets sizes the caches all open viewers share: the GPU mesh cache from the adapter's memory, and
// the position variant cache, which lives in system memory, from the installed memory. held is the GPU size the
// viewers' mesh caches hold already, which the adapter reports as used.
func viewerCacheBudgets(held uint64) (mesh, variant int) {
	mesh = viewerMeshCacheBytes
	if memory, err := fairy.QueryGPUMemory(); err == nil && !memory.Info.Software {
		available := memory.Info.DedicatedVideoMemory
		if available < 512<<20 {
			// An integrated GPU draws from shared system memory.
			available = memory.Info.SharedSystemMemory / 2
		}
		if memory.VideoKnown && memory.Video.Budget+held > memory.Video.CurrentUsage {
			available = min(available, memory.Video.Budget+held-memory.Video.CurrentUsage)
		}
		mesh = int(min(max(available/4, viewerMeshBudgetFloor), viewerMeshBudgetCeiling))
	}
	variant = viewerVariantCacheBytes
	if physical := platform.PhysicalMemory(); physical > 0 {
		variant = int(min(max(physical/16, viewerVariantBudgetFloor), viewerVariantBudgetCeiling))
	}
	return mesh, variant
}

// shareViewerCacheBudgets divides the cache budgets between the open viewers, counting the ones still loading. A
// scene over its new share drops the excess the next time it stores a mesh or variant.
func shareViewerCacheBudgets(viewers map[*ModelViewer]struct{}) {
	var held uint64
	for viewer := range viewers {
		if viewer.scene != nil {
			held += uint64(viewer.scene.meshBytes)
		}
	}
	mesh, variant := viewerCacheBudgets(held)
	mesh = max(mesh/max(len(viewers), 1), viewerMeshBudgetFloor/2)
	variant = max(variant/max(len(viewers), 1), viewerVariantBudgetFloor/2)
	for viewer := range viewers {
		if viewer.scene != nil {
			viewer.scene.meshBudget, viewer.scene.variantBudget = mesh, variant
		}
	}
}

func (v *ModelViewer) install(scene *viewerScene) {
	v.scene = scene
	v.refreshGameLinked()
	v.loadTogglePresets()
	v.textureUpgradesPending = true
	if v.app != nil {
		shareViewerCacheBudgets(v.app.viewers)
	} else {
		shareViewerCacheBudgets(map[*ModelViewer]struct{}{v: {}})
	}
	markViewerMeshes(scene)
	v.state = v.defaultState()
	v.preview, v.previewForm, v.previewVars = nil, nil, nil
	v.form = scene.initialForm
	v.highlightGameTextures, v.textureInfoOpen = false, false
	v.pendingVariants, v.pendingMeshes = nil, nil
	v.liveBlendFailures = nil
	v.loadFailureShown = false
	v.sourceIndices = nil
	v.orientation = vec3{}
	v.camera = frameOrbit(scene.minimum, scene.maximum)
	v.home = v.camera
	if v.wallpaper != nil {
		v.restoreWallpaper(*v.wallpaper)
	}
	v.motion.stop()
	v.previewPath = ""
	if scene.transport.PreviewPath != nil {
		v.previewPath = *scene.transport.PreviewPath
	}
	v.overlayMenus = newViewerOverlayMenus()
	v.cancelSchedule()
	// The clock keeps counting, so a tick the previous scene scheduled never matches the new playback.
	clock := v.anim.clock
	v.anim = viewerAnimation{waves: modelviewer.NewShapeWavePlayback(scene.transport.Meshes)}
	v.anim.clock = clock
	v.evaluate()
	v.startAnimation("")
	if v.wallpaper != nil {
		v.restoreWallpaperTrack(trackMod, v.wallpaper.Animation)
	}
	v.stopSequence()
	if v.wallpaper != nil && !v.editingWallpaper && len(v.wallpaper.Shots) > 0 {
		v.startSequence(v.wallpaper.Shots, true)
	}
	v.refreshIneffective()
	v.loadTextureChoices(scene)
	v.installCharacter(scene)

	pending := v.pendingLive
	v.pendingLive = nil
	for _, update := range pending {
		v.applyLiveMeshes(update)
		if v.scene != scene {
			return
		}
	}

	// Start form detection, original fill and motion before dropCPU frees static vertex arrays so their snapshots
	// reuse the decoded positions and UVs without reading the mesh buffers again.
	v.syncCharacterForm()
	v.syncOriginal()
	v.syncMotion()
	for _, mesh := range scene.meshes {
		v.dropCPU(mesh)
	}
}

func (v *ModelViewer) defaultState() map[string]any {
	state := maps.Clone(v.scene.transport.DefaultState)
	if state == nil {
		state = map[string]any{}
	}
	return state
}

// shownForm is the form the viewer draws: the one highlighted in the open form list, or the selected one.
func (v *ModelViewer) shownForm() string {
	if v.preview != nil {
		if form, ok := v.formOfState(v.preview); ok {
			return form
		}
	}
	if v.previewForm != nil {
		return *v.previewForm
	}
	return v.form
}

// formSelector returns the variable whose values pick the forms, when the mod has one.
func (v *ModelViewer) formSelector() (modelviewer.ModelViewerVariable, bool) {
	if v.scene == nil || v.scene.transport.FormVariable == "" {
		return modelviewer.ModelViewerVariable{}, false
	}
	id := v.scene.transport.FormVariable
	at := slices.IndexFunc(v.scene.transport.Variables, func(variable modelviewer.ModelViewerVariable) bool {
		return variable.ID == id
	})
	if at < 0 {
		return modelviewer.ModelViewerVariable{}, false
	}
	return v.scene.transport.Variables[at], true
}

// formOfState returns the form the form selector variable picks in state.
func (v *ModelViewer) formOfState(state map[string]any) (string, bool) {
	selector, ok := v.formSelector()
	if !ok {
		return "", false
	}
	value, set := state[selector.ID]
	if !set {
		value = v.formSelectorDefault(selector)
	}
	at := slices.IndexFunc(v.scene.transport.Forms, func(form modelviewer.ModelViewerForm) bool {
		return fmt.Sprint(form.Value) == fmt.Sprint(value)
	})
	if at < 0 {
		return "", false
	}
	return v.scene.transport.Forms[at].ID, true
}

// formSelectorDefault is the value of selector that picks the form a scene opens on, which the loader checks is
// one of the forms.
func (v *ModelViewer) formSelectorDefault(selector modelviewer.ModelViewerVariable) any {
	if value, set := v.scene.transport.DefaultState[selector.ID]; set {
		return value
	}
	return selector.DefaultValue
}

// evaluate resolves the toggle state being shown and applies it to the scene.
func (v *ModelViewer) evaluate() {
	if v.scene == nil {
		return
	}
	// The selected form follows the form selector variable, whichever path changed the state. A value no form
	// answers to, such as one a preset kept from an earlier merge, would draw nothing, so it falls back to the
	// default.
	if selector, ok := v.formSelector(); ok {
		if _, picks := v.formOfState(v.state); !picks {
			v.state = modelviewer.ApplyViewerVariableSelection(v.state, selector, v.formSelectorDefault(selector))
		}
		v.form, _ = v.formOfState(v.state)
	}
	state := v.state
	if v.preview != nil {
		state = v.preview
	}
	v.resolved, v.toggleStates = modelviewer.EvaluateViewerState(v.scene.transport, state, v.shownForm())
	v.syncAnimationRate(time.Now())
	v.scenePreview = v.preview != nil
	v.observeCompute()
	v.present()
	v.syncSchedule()
	v.syncGamePreview()
}

// present applies the toggle state, under the values of the animation frame, to the scene and loads the
// position variants it and the next frames newly need.
func (v *ModelViewer) present() {
	scene := v.scene
	if scene == nil {
		return
	}
	form := v.shownForm()
	resolved, states := v.presentedState(form)
	v.revision++
	scene.faceTexture = modelviewer.ViewerFaceTexture(scene.transport, resolved, form)
	scene.apply(states)
	if !scene.waiting {
		v.updateOriginalVisibility(scene.original, resolved, states, form)
		if scene.gpu != nil && !v.uploading && v.anim.playing && scene.schedule != nil && scene.schedule.loopStart > 0 {
			v.releaseUnloadedMeshes(scene.dropPlayedIntro())
		}
	}
	v.syncNextFrame()
	v.refreshLoads()
}

func (v *ModelViewer) presentedState(form string) (map[string]any, []modelviewer.ViewerMeshState) {
	if len(v.anim.values) == 0 {
		return v.resolved, v.toggleStates
	}
	state := maps.Clone(v.resolved)
	maps.Copy(state, v.anim.values)
	return modelviewer.EvaluateViewerState(v.scene.transport, state, form)
}

// dropCPU frees the arrays of a static mesh once its GPU buffers are made. A tool that picks the surface reads
// them, so a viewer with one keeps them.
func (v *ModelViewer) dropCPU(mesh *viewerMesh) {
	if v.tool == nil {
		mesh.dropCPU()
	}
}

// loadMesh reads mesh i and makes its GPU buffers, unless it is loading or could not be read before. The scene is
// presented again once a mesh it waits to show arrives; meshes the cache then drops are released.
func (v *ModelViewer) loadMesh(i int) {
	scene := v.scene
	mesh := scene.meshes[i]
	if !mesh.unloaded || mesh.failed || v.pendingMeshes[i] {
		return
	}
	if v.pendingMeshes == nil {
		v.pendingMeshes = map[int]bool{}
	}
	v.pendingMeshes[i] = true
	if v.meshLoads == nil {
		v.meshLoads = make(chan struct{}, viewerLoadConcurrency)
	}
	ctx, loads, info, averagedOutline := v.ctx, v.meshLoads, mesh.info, mesh.averagedOutline
	pinned := mesh.pinned
	demand := scene.demand
	post := v.previewJob(fairy.Go)
	go func() {
		var decoded *viewerMesh
		var buffers viewerMeshGPU
		var generation uint64
		var err error
		skipped := false
		select {
		case loads <- struct{}{}:
			// Playback may have moved past the frame that wanted the mesh while it queued.
			if skipped = demand != nil && !demand.wanted(viewerScheduleItem{mesh: i, variant: -1}); !skipped {
				decoded, err = readViewerMesh(ctx, v.read, info, averagedOutline)
				if err == nil {
					decoded.pinned = pinned
					buffers, generation, err = uploadViewerMesh(decoded.upload())
				}
			}
			<-loads
		case <-ctx.Done():
			err = ctx.Err()
		}
		post(func() {
			if v.scene != scene {
				releaseViewerMeshGPU(&buffers)
				return
			}
			defer v.prepareWallpaper()
			delete(v.pendingMeshes, i)
			if !skipped && mesh.info.GeometryURL != info.GeometryURL {
				// A Blender live link replaced the mesh while it loaded.
				releaseViewerMeshGPU(&buffers)
				if mesh.unloaded {
					v.loadMesh(i)
				}
				return
			}
			if skipped {
				// A present that wanted the mesh again while it was skipped found it pending.
				v.retryWanted(viewerScheduleItem{mesh: i, variant: -1})
				return
			}
			if err != nil {
				if ctx.Err() == nil {
					v.failMesh(scene, i, err)
				}
				return
			}
			// Buffers of another device, or made while the scene uploads again, would be lost; the scene asks
			// for the mesh again once it is presented on the new buffers.
			if scene.gpu == nil || scene.gpu.generation != generation || v.uploading {
				releaseViewerMeshGPU(&buffers)
				return
			}
			waited := scene.waitsForMesh(i)
			scene.gpu.meshes[i] = buffers
			mesh.fill(decoded)
			v.dropCPU(mesh)
			v.releaseUnloadedMeshes(scene.storeMesh(i))
			if waited {
				v.present()
			} else {
				v.refreshLoads()
			}
		})
	}()
}

func (v *ModelViewer) releaseUnloadedMeshes(unloaded []int) {
	if len(unloaded) == 0 {
		return
	}
	_ = fairy.UseDevice(func(fairy.GPU) error {
		for _, i := range unloaded {
			v.scene.gpu.meshes[i].release()
			v.untrimmed += v.scene.meshes[i].gpuBytes()
		}
		return nil
	})
	if v.untrimmed >= viewerTrimBytes {
		v.trimDevice()
	}
}

// viewerTrimBytes is how much released mesh memory waits for a trim. A trim flushes the device, so trimming after
// every evicted mesh would stall a flipbook that evicts several meshes per frame.
const viewerTrimBytes = 256 << 20

// trimDevice returns the memory of released buffers to the system. The driver keeps it until a trim, which would
// let a long flipbook grow to the size of all its frames.
func (v *ModelViewer) trimDevice() {
	v.untrimmed = 0
	if err := fairy.TrimDevice(); err != nil {
		v.log.Warn(fmt.Sprintf("Model viewer could not trim the graphics device: %v", err), "ModelViewer.trimDevice")
	}
}

func releaseViewerMeshGPU(buffers *viewerMeshGPU) {
	_ = fairy.UseDevice(func(fairy.GPU) error {
		buffers.release()
		return nil
	})
}

// failMesh reports a mesh that could not be read and stops playback. The mesh is not read again: the states that
// show it draw without it, and only the scene's first failure is shown.
func (v *ModelViewer) failMesh(scene *viewerScene, i int, err error) {
	mesh := scene.meshes[i]
	mesh.failed = true
	err = infra.ReportError(v.log, err, "ModelViewer.loadMesh", infra.Diagnostic{
		Operation: "load-mesh",
		Fields:    map[string]any{"modPath": v.path, "meshId": mesh.info.ID},
	})
	v.setAnimationPlaying(false)
	if !v.loadFailureShown {
		v.loadFailureShown = true
		v.toasts.Show(kit.ToastError, T("page.tools.model_viewer.toast.load_error"), err.Error())
	}
	v.present()
}

// loadVariant reads position variant index of mesh i unless it is loading or could not be read before. A variant
// builds on its mesh's geometry, so one of an unloaded mesh waits for the mesh. The scene is presented again once a
// variant it waits to show arrives.
func (v *ModelViewer) loadVariant(i, index int) {
	scene := v.scene
	pending := [2]int{i, index}
	mesh := scene.meshes[i]
	if v.pendingVariants[pending] || mesh.unreadable[index] || mesh.unloaded {
		return
	}
	if v.pendingVariants == nil {
		v.pendingVariants = map[[2]int]bool{}
	}
	v.pendingVariants[pending] = true
	if v.meshLoads == nil {
		v.meshLoads = make(chan struct{}, viewerLoadConcurrency)
	}
	ctx, loads, demand := v.ctx, v.meshLoads, scene.demand
	info, base := mesh.info, mesh.variantBase()
	vertexCount := base.vertexCount
	post := v.previewJob(v.poster())
	go func() {
		var variant *viewerPositionGeometry
		var err error
		skipped := false
		select {
		case loads <- struct{}{}:
			if skipped = demand != nil && !demand.wanted(viewerScheduleItem{mesh: i, variant: index}); !skipped {
				variant, err = readViewerVariant(ctx, v.read, info, base, index)
			}
			<-loads
		case <-ctx.Done():
			err = ctx.Err()
		}
		post(func() {
			if v.scene != scene {
				return
			}
			defer v.prepareWallpaper()
			delete(v.pendingVariants, pending)
			if skipped {
				v.retryWanted(viewerScheduleItem{mesh: i, variant: index})
				return
			}
			// The mesh was read meanwhile with another vertex count; the next present asks for the variant again.
			if mesh.vertexCount != vertexCount {
				return
			}
			if err != nil {
				if ctx.Err() == nil {
					v.failVariant(scene, i, index, err)
				}
				return
			}
			scene.storeVariant(i, index, variant)
			if scene.waitsFor(i, index) {
				v.present()
			} else {
				v.retryNextFrame(i, index)
				v.refreshLoads()
			}
		})
	}()
}

// failVariant reports a position variant that could not be read and stops playback, as the React viewer did.
// The variant is not read again: the states that select it show without it, and only the scene's first failure
// is shown, since one cause usually fails many variants.
func (v *ModelViewer) failVariant(scene *viewerScene, i, index int, err error) {
	mesh := scene.meshes[i]
	if mesh.unreadable == nil {
		mesh.unreadable = map[int]bool{}
	}
	mesh.unreadable[index] = true
	err = infra.ReportError(v.log, err, "ModelViewer.loadPositionVariant", infra.Diagnostic{
		Operation: "load-position-variant",
		Fields:    map[string]any{"modPath": v.path, "meshId": mesh.info.ID, "variant": index},
	})
	v.setAnimationPlaying(false)
	if !v.loadFailureShown {
		v.loadFailureShown = true
		v.toasts.Show(kit.ToastError, T("page.tools.model_viewer.toast.load_error"), err.Error())
	}
	v.present()
}

func (v *ModelViewer) selectValue(variable modelviewer.ModelViewerVariable, value any) {
	v.setToggleState(modelviewer.ApplyViewerVariableSelection(v.state, variable, value))
}

// reupload makes the scene's GPU resources again after the device was lost.
func (v *ModelViewer) reupload() {
	scene := v.scene
	if scene == nil || v.uploading {
		return
	}
	v.uploading = true
	transport := scene.snapshotMeshTransport()
	transport.Textures = maps.Clone(transport.Textures)
	uploads := viewerMeshUploads(scene)
	// Meshes that dropped their arrays are read again.
	type meshRead struct {
		info     modelviewer.ModelViewerMeshTransport
		averaged bool
	}
	reread := map[int]meshRead{}
	for i, mesh := range scene.meshes {
		if mesh.cpuDropped {
			reread[i] = meshRead{info: mesh.info, averaged: mesh.averagedOutline}
		}
	}
	ctx := v.ctx
	colorKeys := scene.colorTextureKeys()
	post := v.previewJob(fairy.Go)
	go func() {
		for i, mesh := range reread {
			decoded, err := readViewerMesh(ctx, v.read, mesh.info, mesh.averaged)
			if err != nil {
				if ctx.Err() == nil {
					v.log.Warn(fmt.Sprintf("Model viewer mesh %s could not be read again: %v", mesh.info.ID, err),
						"ModelViewer.reupload")
				}
				continue
			}
			uploads[i] = decoded.upload()
		}
		set, err := uploadViewerScene(
			ctx, prepareViewerRenderer(), v.read, v.tools.ViewerTextureDDS, v.log, transport, uploads, colorKeys, nil,
		)
		post(func() {
			if v.scene != scene {
				set.release()
				return
			}
			v.uploading = false
			if err != nil {
				set.release()
				if !infra.IsCancellationError(err) {
					err = infra.ReportError(v.log, err, "ModelViewer.reupload", infra.Diagnostic{
						Operation: "reupload", Fields: map[string]any{"modPath": v.path},
					})
					v.uploadErr = err.Error()
					if v.isWallpaperPlayback() {
						v.finishWallpaperLoad(err)
					}
				}
				return
			}
			generation := fairy.DeviceGeneration()
			if !v.installRecoveredGPU(scene, set, generation, transport.Textures) {
				set.release()
				// A wallpaper waiting for its first frame has no surface draw to restart recovery.
				if generation != 0 || v.isWallpaperPlayback() && !v.wallpaperReady {
					v.reupload()
				}
			}
		})
	}()
}

func (v *ModelViewer) installRecoveredGPU(
	scene *viewerScene,
	set *viewerGPUSet,
	generation uint64,
	textures map[string]modelviewer.ModelViewerTextureTransport,
) bool {
	if !set.matchesGeneration(generation) {
		return false
	}
	scene.gpu.release()
	scene.gpu = set
	v.textureUpgradesPending = true
	for i, mesh := range scene.meshes {
		switch {
		case !mesh.unloaded && set.meshes[i].indexCount == 0 && mesh.info.IndexCount > 0:
			scene.forgetMesh(i)
		case mesh.unloaded && set.meshes[i].indexCount > 0:
			releaseViewerMeshGPU(&set.meshes[i])
		}
		mesh.dirty, mesh.nextDirty, mesh.swapped = mesh.current != nil && !set.meshes[i].static, mesh.next != nil, false
	}
	v.resumeLiveUploads(scene, textures)
	v.present()
	v.prepareWallpaper()
	return true
}

// poster returns how a goroutine started now hands a result without device objects to the UI thread. Posting to
// the viewer's window rebuilds only that window, where fairy.Go rebuilds every window; a window that closes
// meanwhile drops the call, so results that hold GPU buffers to release still go through fairy.Go.
func (v *ModelViewer) poster() func(func()) {
	if v.window != nil && !v.isWallpaperPlayback() {
		return v.window.Post
	}
	return fairy.Go
}

// retryDraw makes the renderer create its device objects again, which it otherwise does not after a failure until
// the device changes, and lets the scene upload again.
func (v *ModelViewer) retryDraw() {
	for _, viewport := range v.viewports {
		viewport.targets.release()
	}
	_ = fairy.UseDevice(func(fairy.GPU) error {
		v.renderer.release()
		return nil
	})
	v.drawErr, v.uploadErr = "", ""
	v.revision++
}

// version identifies the picture built for a viewport.
func (v *ModelViewer) version(opts viewerDrawOptions) uint64 {
	h := fnv.New64a()
	c := opts.camera
	values := []float64{
		c.target[0], c.target[1], c.target[2], c.distance, c.yaw, c.pitch, c.lens(), float64(v.revision),
		float64(opts.background[0]), float64(opts.background[1]), float64(opts.background[2]),
		opts.exposure, opts.metalness, opts.roughness, opts.aspect,
	}
	values = append(values, opts.world[:]...)
	values = append(values, opts.crop[:]...)
	for _, on := range []bool{opts.normalMaps, opts.doubleSided, opts.mirrorX, opts.showProps, opts.showEffects, opts.untextured != nil} {
		if on {
			values = append(values, 1)
		} else {
			values = append(values, 0)
		}
	}
	_ = binary.Write(h, binary.LittleEndian, values)
	_, _ = h.Write([]byte(opts.toneMapping + "|" + opts.environment))
	_ = binary.Write(h, binary.LittleEndian, opts.overlay.version())
	if toon := opts.toon; toon != nil {
		_, _ = fmt.Fprintf(h, "|toon:%v:%p:%p:%p:%p:%p", toon.style, toon.textures.bodyRamp.P,
			toon.textures.hairRamp.P, toon.textures.metalMap.P, toon.textures.faceLightMap.P,
			toon.textures.faceShadow.P)
		_, _ = fmt.Fprintf(h, "|%p", toon.materials)
		for _, ramp := range toon.textures.ramps {
			_, _ = fmt.Fprintf(h, "|%p", ramp.P)
		}
	}
	return h.Sum64()
}

// drawOptions are the settings the surface draws with over background.
func (v *ModelViewer) drawOptions(background [4]float32) viewerDrawOptions {
	var style viewerToonStyle
	if v.toonActive() {
		style = v.toonStyle()
	}
	return v.drawOptionsWithToon(background, style)
}

func (v *ModelViewer) drawOptionsWithToon(background [4]float32, style viewerToonStyle) viewerDrawOptions {
	tone, environment, exposure := v.renderSettings()
	opts := viewerDrawOptions{
		aspect:      v.wallpaperAspect,
		camera:      v.camera,
		mirrorX:     v.mirrorX,
		world:       v.world(),
		background:  background,
		normalMaps:  v.normalMaps,
		doubleSided: v.doubleSided,
		toneMapping: tone,
		environment: environment,
		exposure:    exposure,
	}
	if v.highlightGameTextures {
		opts.untextured = &[3]float32{
			float32(srgbToLinear(viewerGameTextureHighlight >> 16 & 0xff / 255.0)),
			float32(srgbToLinear(viewerGameTextureHighlight >> 8 & 0xff / 255.0)),
			float32(srgbToLinear(viewerGameTextureHighlight & 0xff / 255.0)),
		}
	}
	opts.metalness, opts.roughness = viewerBaseMaterial("")
	if v.scene == nil {
		return opts
	}
	if m := v.activeMotion(); m != nil && m.gpuErr == nil {
		opts.skin = m
		if m.props != nil {
			props, effects, _ := v.motionVisibility()
			opts.showProps = props && m.hasProps()
			opts.showEffects = effects && m.hasEffects()
		}
	}
	opts.profile = string(v.scene.transport.MaterialProfile)
	opts.metalness, opts.roughness = viewerBaseMaterial(v.scene.transport.MaterialProfile)
	if v.toonActive() {
		opts.toon = &viewerToonDraw{profile: v.toonProfile(), style: style, textures: v.toonTextures(style)}
		c := v.toonCharacter()
		if opts.toon.profile == efmiProfile {
			id := ""
			if c != nil {
				id = c.ID
			}
			opts.toon.efmi = efmiPreset(id)
		}
		if c != nil && c.materials != nil {
			opts.toon.materials = c.materials
			opts.toon.characterUse, opts.toon.characterScale = characterMaterialUse(opts.toon.profile,
				style.characterShading, style.Shading)
		}
		opts.minimum, opts.maximum = v.modelBounds(opts.skin, opts.world)
	}
	return opts
}

// modelBounds bounds the model as world places it. The meshes skin poses are bounded by every pose of its clip, and
// those whose geometry no longer fits their bone weights, which draw unposed, by their own bounds.
func (v *ModelViewer) modelBounds(skin *viewerMotion, world mat4) (vec3, vec3) {
	meshes := v.scene.transport.Meshes
	minimum, maximum, found := vec3{}, vec3{}, false
	if skin != nil {
		minimum = vec3{math.Inf(1), math.Inf(1), math.Inf(1)}
		maximum = vec3{math.Inf(-1), math.Inf(-1), math.Inf(-1)}
		clip := skin.clipBox
		var low, high float32
		for _, mesh := range skin.meshes {
			draw := v.scene.meshes[mesh.index]
			low, high = min(low, draw.state.OffsetY), max(high, draw.state.OffsetY)
			if bounds := meshes[mesh.index].Bounds; bounds != nil && draw.vertexCount != mesh.vertices {
				extendBounds(&minimum, &maximum, bounds.Min, bounds.Max, world)
				found = true
			}
		}
		clip.minimum[1] += float64(low)
		clip.maximum[1] += float64(high)
		for _, box := range []viewerMotionBox{skin.restBox, clip} {
			if box.ok {
				extendBounds(&minimum, &maximum, box.minimum, box.maximum, world)
				found = true
			}
		}
	}
	if !found {
		minimum, maximum, found = viewerBounds(meshes, world)
	}
	if !found {
		// No mesh has geometry, as in a Blender scene whose objects are all empty.
		return vec3{-1, -1, -1}, vec3{1, 1, 1}
	}
	return minimum, maximum
}

// drag orbits with the left button and pans with the others or with Shift. The camera follows with the
// damping of the React viewer's OrbitControls.
func (v *ModelViewer) drag(d fairy.DragEvent) bool {
	if m := v.maker; m != nil {
		switch d.Phase {
		case fairy.DragStart:
			m.dragging, m.cameraChange = true, false
		case fairy.DragEnd:
			m.dragging = false
		case fairy.DragMove:
		}
	}
	v.dragAt(d, time.Now())
	if d.Phase == fairy.DragMove && !d.Canceled && v.motion.running && v.maker == nil {
		// The scheduled camera frame rebuilds the view with the latest input.
		if viewport := v.viewports[v.window]; viewport != nil && !viewport.wallpaper && viewport.frames.timer != nil {
			return false
		}
	}
	return true
}

func (v *ModelViewer) dragAt(d fairy.DragEvent, now time.Time) {
	v.advanceCamera(now)
	if v.closed {
		return
	}
	if d.Phase == fairy.DragStart {
		v.stopPreview()
		v.dragStart = v.camera
		v.dragPanning = cameraDragPans(d)
		v.dragLast = [2]float32{}
		v.motion.turn = nil
	}
	if d.Canceled {
		v.camera.target, v.camera.yaw, v.camera.pitch = v.dragStart.target, v.dragStart.yaw, v.dragStart.pitch
		v.motion.yaw, v.motion.pitch, v.motion.shift = 0, 0, vec3{}
		if !v.motion.pending() {
			v.motion.stop()
		}
		return
	}

	dx, dy := float64(d.DX-v.dragLast[0]), float64(d.DY-v.dragLast[1])
	v.dragLast = [2]float32{d.DX, d.DY}
	if v.mirrorX {
		dx = -dx
	}
	if dx == 0 && dy == 0 {
		return
	}
	if v.dragPanning {
		v.motion.pan(v.camera, dx, dy, float64(v.height))
	} else {
		v.motion.rotate(dx, dy, float64(v.height))
	}
	v.motion.stepDrag(&v.camera, orbitDamping)
	v.runCamera(now)
}

// viewAlong turns the camera to the yaw and pitch of an axis view.
func (v *ModelViewer) viewAlong(view [2]float64) {
	now := time.Now()
	v.stopPreview()
	v.advanceCamera(now)
	v.motion.turn = &view
	v.runCamera(now)
}

func (v *ModelViewer) runCamera(now time.Time) {
	if v.closed || !v.motion.pending() {
		v.motion.stop()
		return
	}
	if v.motion.running {
		return
	}
	v.motion.running = true
	v.motion.last = now

	// Starting a zoom or axis turn must wake the retained surface before the camera changes.
	v.revision++
}

func (v *ModelViewer) advanceCamera(now time.Time) {
	if v.closed {
		v.motion.stop()
		return
	}
	if !v.motion.running || !now.After(v.motion.last) {
		return
	}
	elapsed := now.Sub(v.motion.last)
	v.motion.last = now
	seconds := elapsed.Seconds()

	// A restored window resumes smoothly instead of consuming the entire hidden interval.
	if elapsed > cameraResumeGap {
		seconds = cameraResumeStep
	}
	if !v.motion.step(&v.camera, seconds) {
		v.motion.stop()
	}
}

func (v *ModelViewer) viewportSurface(
	cx *fairy.Cx, opts viewerDrawOptions, frames *viewerFrameClock, now time.Time,
) *fairy.El {
	window := cx.Window()
	viewport := v.viewport(window, frames)
	if !viewport.frames.shared {
		v.updateViewportOptions(viewport, opts, now)
	}

	return viewerSurface(func(size image.Point, generation uint64) viewerPreparedFrame {
		return v.startViewportDraw(viewport, generation, size, time.Now())
	}, func(f fairy.SurfaceFrame, prepared viewerPreparedFrame) {
		err := v.renderer.draw(f, v.scene, prepared.options, &viewport.targets)
		v.finishViewportDraw(viewport, prepared.animated, err)
	}).Retain(viewport.retain).Key(v.surfaceKey()).WFull().HFull()
}

func (v *ModelViewer) finishViewportDraw(viewport *viewerViewport, animated bool, err error) {
	switch message := fmt.Sprint(err); {
	case err != nil && message != v.drawErr:
		v.drawErr = message
		_ = infra.ReportError(v.log, err, "ModelViewer.draw", infra.Diagnostic{
			Operation: "draw", Fields: map[string]any{"modPath": v.path},
		})
		viewport.window.Update()
	case err == nil && v.drawErr != "":
		v.drawErr = ""
		viewport.window.Update()
	}
	if m := v.activeMotion(); m != nil && m.gpuErr != nil {
		failed, stage := m.gpuErr, m.gpuStage
		v.poster()(func() {
			if v.charMotion == m {
				v.failMotionPlay(failed, stage)
			}
		})
	}
	if !v.wallpaperPaused && animated {
		v.requestViewportFrame(viewport)
	}
}

func (v *ModelViewer) surfaceKey() string {
	if v.wallpaperKey != "" {
		return v.wallpaperKey
	}
	return modelViewerSurfaceKey
}

type viewerArchivePrompt struct {
	password string
	retry    bool
}

// View builds the content of a viewer window of its own.
func (v *ModelViewer) View(cx *fairy.Cx) *fairy.El {
	dark := v.dark()
	t := Theme(dark, v.app.blur, v.font)
	// The viewer window keeps the system title bar, so dialogs centre on the whole window.
	t.DialogTopInset = 0
	if v.shownDark == nil || *v.shownDark != dark {
		v.shownDark = &dark
		cx.Window().SetColors(dark, t.Background, t.Foreground)
	}
	kit.Use(t)
	v.toasts = &v.windowToasts
	content := v.content(cx, t, v.header(t, nil))
	v.dialogs(cx)
	if prompt := v.archivePrompt; prompt != nil {
		const prefix = "page.tools.model_viewer.archive."
		submit := func() {
			if v.archivePrompt == prompt && prompt.password != "" {
				v.load()
			}
		}
		field := kit.TextField(prompt.password, func(password string) { prompt.password = password },
			kit.Label(T(prefix+"password")), kit.Invalid(prompt.retry))
		body := fairy.Col(field.Password().OnSubmit(func(string) { submit() }).AutoFocus()).Gap(8)
		if prompt.retry {
			body.Child(fairy.Text(T(prefix + "retry")).Color(t.Destructive).Wrap())
		}
		kit.ShowDialog(cx, kit.DialogProps{
			Key:         "model-viewer.archive",
			Title:       T(prefix + "password"),
			Description: T(prefix+"prompt", "name", filepath.Base(v.path)),
			Body:        body,
			Actions: []*fairy.El{
				kit.Button(T("g.cancel"), cx.Window().Close, kit.Ghost),
				kit.Button(T(prefix+"open"), submit, kit.Disabled(prompt.password == "")),
			},
			OnClose: cx.Window().Close,
		})
	}
	cx.Overlay(v.windowToasts.View(), nil)
	return content.Pad(12)
}

// content builds the viewer with header above its menu bar and viewport; a tool's dialog passes nil and titles
// the dialog itself, as React's ModelViewerWorkspace has no header of its own.
func (v *ModelViewer) content(cx *fairy.Cx, t kit.Theme, header *fairy.El) *fairy.El {
	w := cx.Window()
	v.window = w
	v.postWindow.Store(w)
	background := t.Background.Mix(t.Muted, 0.5)

	scene := v.scene
	v.syncFieldOfView()
	v.runSequence(time.Now())
	v.advanceCamera(time.Now())
	v.syncCharacterForm()
	v.syncOriginal()
	v.syncMotion()
	style := v.toonStyle()
	v.syncToonAssets(style, fairy.DeviceGeneration())
	v.syncSelectedShot()
	gameTextures := v.gameTextureCount()
	// The highlight's switch shows only while such parts exist, so the highlight ends with them.
	if gameTextures == 0 {
		v.highlightGameTextures = false
	}
	opts := v.drawOptionsWithToon([4]float32{background.R, background.G, background.B, 1}, style)
	opts.showFloor = v.showFloor
	if v.tool != nil && v.tool.overlay != nil {
		opts.overlay = v.tool.overlay()
	}
	surface := v.viewportSurface(cx, opts, nil, time.Now())
	surface.Cursor(fairy.CursorMove).DragButtons(cameraDragButtons).OnDragQuiet(v.drag).
		OnWheel(func(e fairy.WheelEvent) bool {
			now := time.Now()
			v.stopPreview()
			v.advanceCamera(now)
			v.motion.zoom(v.camera, cameraWheelNotches(e))
			v.runCamera(now)
			return true
		}).
		OnLayout(func(w, h float32) bool {
			// The floating overlay menu is placed by the viewer's size.
			v.width, v.height = w, h
			return true
		})
	if v.tool != nil && v.tool.pick != nil {
		surface.Cursor(fairy.CursorCrosshair).
			OnPointerDown(func(e fairy.PointerEvent) {
				if e.Button == 0 {
					v.pressAt = [2]float32{e.LocalX, e.LocalY}
				}
			}).
			OnClick(func() { v.pickAt(v.pressAt[0], v.pressAt[1]) })
	}

	surface.Focusable().OnKey(v.viewportKey)
	viewport := fairy.Box(surface).Grow(1).MinH(320).MinW(0).Radius(6).Clip()
	var bar *fairy.El
	if scene != nil && !v.loading {
		if !v.editingWallpaper {
			mirrorLabel := T("page.tools.model_viewer.mirror_x")
			mirror := kit.IconButton(lucide.FlipHorizontal2, func() {
				v.mirrorX = !v.mirrorX
			}, kit.Ghost, kit.Small, kit.Tooltip(mirrorLabel)).Label(mirrorLabel).Checked(v.mirrorX)
			if v.mirrorX {
				mirror.Fill(t.Muted).Color(t.Primary)
			}
			viewport.Child(mirror.Absolute().Top(viewerGizmoSize + 16).Right(60))
		}
		viewport.Child(
			viewerAxisGizmo("model-viewer.axis", v.camera, v.mirrorX, t.Foreground, &v.axisHover, v.viewAlong),
		)
		if v.overlayInViewer() {
			for _, index := range v.shownOverlayMenus() {
				if menu := v.floatingOverlayMenu(t, index, float64(v.width), float64(v.height)); menu != nil {
					viewport.Child(menu)
				}
			}
		}
		if len(scene.transport.Forms) > 1 {
			viewport.Child(v.formSwitcher())
		}
		floorLabel := T("page.tools.model_viewer.floor_grid")
		floor := kit.IconButton(lucide.Grid3x3, func() {
			v.showFloor = !v.showFloor
			v.revision++
		}, kit.Ghost, kit.Small, kit.Tooltip(floorLabel)).Label(floorLabel).Checked(v.showFloor)
		if v.showFloor {
			floor.Fill(t.Muted).Color(t.Primary)
		}
		viewport.Child(floor.Absolute().Top(viewerGizmoSize + 16).Right(20))
		status := viewerStatus{
			downloads: v.downloads.shown(), gameParts: gameTextures, choices: len(scene.textureChoices) > 0,
		}
		if !status.textureInfo() {
			v.textureInfoOpen = false
		}
		bar = v.animationBar(t, v.animationTracks(), status)
	}
	switch {
	case v.loading:
		viewport.Child(
			frosted(fairy.Box(v.loadingOverlay(t)).Absolute().Inset(0).Center().Radius(6).Fill(t.Muted.Alpha(0.7)), 4),
		)
	case v.loadErr != "":
		viewport.Child(fairy.Col(
			fairy.Text(T("page.tools.model_viewer.toast.load_error")).FontSize(14).LineHeight(20).SemiBold(),
			fairy.Text(v.loadErr).Color(t.Destructive).FontSize(12).LineHeight(16).MaxW(560).Wrap(),
			kit.Button(T("page.tools.model_viewer.retry"), v.load),
		).Absolute().Inset(0).Center().Gap(10).Pad(24))
	case v.drawErr != "" || v.uploadErr != "":
		viewport.Child(fairy.Col(
			fairy.Text(T("page.tools.model_viewer.draw_error")).FontSize(14).LineHeight(20).SemiBold(),
			fairy.Text(cmp.Or(v.uploadErr, v.drawErr)).
				Color(t.Destructive).
				FontSize(12).
				LineHeight(16).
				MaxW(560).
				Wrap(),
			kit.Button(T("page.tools.model_viewer.retry"), v.retryDraw),
		).Absolute().Inset(0).Center().Gap(10).Pad(24))
	case scene != nil && v.blender != nil && !slices.ContainsFunc(scene.transport.Meshes,
		func(mesh modelviewer.ModelViewerMeshTransport) bool { return mesh.IndexCount > 0 }):
		viewport.Child(fairy.Col(
			fairy.Text(T("page.tools.model_viewer.blender_no_meshes")).FontSize(14).LineHeight(20).
				Color(t.MutedForeground),
		).Absolute().Inset(0).Center().Pad(24).PassThrough())
	}
	// The bar goes over the error messages so playback stays usable while they show.
	if bar != nil {
		viewport.Child(bar)
	}

	if v.editingWallpaper && v.wallpaperAspect > 0 {
		area := fairy.Box().Grow(1).MinW(0).MinH(160).Center().Clip().OnLayout(func(w, h float32) bool {
			size := [2]float32{w, h}
			changed := v.wallpaperEditSize != size
			v.wallpaperEditSize = size
			return changed
		})
		width, height := v.wallpaperEditSize[0], v.wallpaperEditSize[1]
		if width > 0 && height > 0 {
			aspect := float32(v.wallpaperAspect)
			width = min(width, height*aspect)
			height = width / aspect
			area.Child(viewport.Size(width, height).MinH(0).Grow(0))
		}
		viewport = area
	}

	main := fairy.Col().Gap(12).WFull().HFull().Fill(t.Background).Color(t.Foreground)
	if header != nil {
		main.Child(header)
	}
	if scene == nil {
		return main.Child(fairy.Row(viewport).Grow(1).MinH(0))
	}
	main.Child(v.menuBar().Shrink(0))
	width, _ := cx.Size()
	main.Child(v.sideSplit(t, viewport, width))
	if v.maker != nil {
		main.Child(v.makerTimeline(t))
	}
	return main
}

// header names the mod and its folder. With onClose set it shows a close button, as in the main window's dialog.
func (v *ModelViewer) header(t kit.Theme, onClose func()) *fairy.El {
	name := T("page.tools.model_viewer.title")
	switch {
	case v.scene != nil && v.scene.transport.Name != "":
		name = v.scene.transport.Name
	case v.path != "":
		name = modname.DisplayName(v.path)
	}
	if onClose != nil {
		return fairy.Row(
			fairy.Text(name).FontSize(16).LineHeight(24).SemiBold().Ellipsis().Grow(1).MinW(0),
			kit.IconButton(lucide.X, onClose, kit.Small, kit.Tooltip(T("g.close"))).Label(T("g.close")),
		).Gap(12).Align(fairy.Center).Shrink(0)
	}
	row := fairy.Row(
		fairy.Col(
			fairy.Text(name).FontSize(14).LineHeight(20).SemiBold().Ellipsis().TooltipWhenTruncated(),
			fairy.Text(v.path).FontSize(12).LineHeight(16).Color(t.MutedForeground).Ellipsis().TooltipWhenTruncated(),
		).Grow(1).MinW(0),
	).Gap(12).Align(fairy.Center).Shrink(0)
	if v.archivePreview() {
		row.Child(fairy.Text(T("page.tools.model_viewer.archive.preview")).FontSize(12).Color(t.MutedForeground).
			Tooltip(T("page.tools.model_viewer.archive.read_only")))
	}
	if v.blender == nil && v.path != "" {
		row.Child(kit.Button(T("page.tools.model_viewer.open_folder"), v.openFolder,
			kit.Small, kit.Ghost).Shrink(0))
	}
	return row
}

func (v *ModelViewer) viewportKey(k keyboard.KeyEvent) bool {
	if v.scene == nil || v.loading || k.Repeat {
		return false
	}
	switch {
	case k.Is(keyboard.KeySpace, 0):
		tracks := v.animationTracks()
		if len(tracks) == 0 {
			return false
		}
		anyPlaying := false
		for _, track := range tracks {
			if v.playback(track).playing {
				anyPlaying = true
				break
			}
		}
		for _, track := range tracks {
			if clip := v.trackClip(track); clip != nil && len(clip.Frames) > 1 {
				v.setTrackPlaying(track, !anyPlaying)
			}
		}
		return true
	case k.Is('R', 0):
		v.resetView()
		return true
	}
	return false
}

func (v *ModelViewer) openFolder() {
	if v.platform == nil || v.blender != nil {
		return
	}
	path := v.path
	var err error
	if v.archivePreview() {
		path = filepath.Dir(path)
	} else if v.allowArchive && v.scene == nil {
		var info os.FileInfo
		info, err = os.Stat(path)
		if err == nil && !info.IsDir() {
			path = filepath.Dir(path)
		}
	}
	if err == nil {
		err = v.platform.OpenPath(path)
	}
	if err != nil {
		_ = infra.ReportError(v.log, err, "ModelViewer.openFolder", infra.Diagnostic{
			Operation: "open-folder", Fields: map[string]any{"modPath": v.path, "folder": path},
		})
	}
}

func hasFormPrefix(selected, form string) bool {
	return len(selected) > len(form)+2 && selected[:len(form)+2] == form+"::"
}

// openModelViewer shows the viewer of the mod at path in a dialog over the main window.
func (s *Shell) openModelViewer(path string) { s.openViewer(path, nil) }

// openBlenderViewer opens the viewer of a Blender live link scene, named name.
func (s *Shell) openBlenderViewer(name string, blender viewerBlenderSource) {
	s.openViewer(name, &blender)
}

func (v *ModelViewer) loadingOverlay(t kit.Theme) *fairy.El {
	p := v.loadProgress
	label := viewerLoadStageLabel(p.stage)
	if p.total > 1 && p.stage != viewerLoadStageExtract {
		label += " " + strconv.Itoa(min(p.done, p.total)) + "/" + strconv.Itoa(p.total)
	}
	bar := kit.Progress(p.fraction).WFull()
	if p.stage == "" {
		bar = kit.Progress(0).Pulse(2, 0.5).WFull()
	}
	status := kit.LatticeWorking
	if p.stage == viewerLoadStageDiscover {
		status = kit.LatticeScanning
	}
	var frac float64
	if p.stage != "" {
		frac = min(max(p.fraction, 0), 1)
	}
	header := fairy.Row(
		kit.LatticeStatus(kit.LatticeStatusProps{
			ID:       "model-viewer.loading",
			Status:   status,
			Label:    label,
			Grid:     6,
			Progress: frac,
			Color:    t.MutedForeground,
			Size:     20,
			Glow:     true,
			FontSize: 13,
		}).Color(t.MutedForeground).MinW(0).Grow(1),
	).Gap(12).Align(fairy.Center)
	if p.stage != "" {
		percent := strconv.Itoa(min(int(math.Round(p.fraction*100)), 99)) + "%"
		header.Child(fairy.Text(percent).FontSize(12).LineHeight(16).Color(t.MutedForeground).NoWrap())
	}
	return fairy.Col(header, bar).W(320).Gap(10)
}

func viewerLoadStageLabel(stage viewerLoadStage) string {
	switch stage {
	case viewerLoadStageExtract:
		return T("page.tools.model_viewer.loading_stage.extract")
	case viewerLoadStageDiscover:
		return T("page.tools.model_viewer.loading_stage.discover")
	case viewerLoadStageParseINI:
		return T("page.tools.model_viewer.loading_stage.parse_ini")
	case viewerLoadStageBuildGeometry:
		return T("page.tools.model_viewer.loading_stage.build_geometry")
	case viewerLoadStagePrepareTextures:
		return T("page.tools.model_viewer.loading_stage.prepare_textures")
	case viewerLoadStageWritePayload:
		return T("page.tools.model_viewer.loading_stage.write_payload")
	case viewerLoadStageLoadScene:
		return T("page.tools.model_viewer.loading_stage.load_scene")
	case viewerLoadStageReadMeshes:
		return T("page.tools.model_viewer.loading_stage.read_meshes")
	case viewerLoadStageUpload:
		return T("page.tools.model_viewer.loading_stage.upload")
	default:
		return T("page.tools.model_viewer.loading")
	}
}

func (s *Shell) openViewer(path string, blender *viewerBlenderSource) {
	if s.mods.viewer != nil {
		return
	}
	s.mods.viewer = s.newModelViewer(path, blender, nil, nil, s.currentImporter(), &s.toasts)
}

func (s *Shell) closeModelViewer() {
	if v := s.mods.viewer; v != nil {
		s.mods.viewer = nil
		v.Close()
	}
}

// requestCloseModelViewer closes the viewer dialog at the user's request, once any unsaved changes are dropped.
func (s *Shell) requestCloseModelViewer() {
	if v := s.mods.viewer; v != nil && v.ConfirmClose(s.closeModelViewer) {
		s.closeModelViewer()
	}
}

func (s *Shell) modelViewerDialog(cx *fairy.Cx) {
	v := s.mods.viewer
	if v == nil {
		return
	}
	t := kit.T()
	panel := v.content(cx, *t, v.header(*t, s.requestCloseModelViewer)).Pad(12).Radius(t.RadiusXl()).
		Border(1, t.Border).Clip().Shadow(0, 20, 50, 0, shadowColor(t)).Role(fairy.RoleDialog).Label(v.Title())
	showWindowDialog(cx, "mod.model-viewer", panel, s.requestCloseModelViewer)
	v.dialogs(cx)
}
