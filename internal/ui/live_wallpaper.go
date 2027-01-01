package ui

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/kit"
	"github.com/myparsleycat/fairy/svg"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
)

const wallpaperText = "page.tools.live_wallpaper."

const wallpaperPreviewLoadLimit = 2

var wallpaperFileFilters = []platform.FileFilter{{
	Name: "Nahida Live Wallpaper", Extensions: []string{platform.WallpaperPresetExtension},
}}

type liveWallpaperTool struct {
	sceneGeneration  uint64
	preset           WallpaperPreset
	presets          []WallpaperPreset
	previous         []WallpaperScene
	next             []WallpaperScene
	selection        []int
	drag             *WallpaperScene
	dragPanning      bool
	scenePress       fairy.PointerEvent
	transformMode    wallpaperTransformMode
	axisDrag         wallpaperAxisDrag
	axisHover        string
	cameraShot       int
	cameraMenuOpen   bool
	cameraTimeDraft  *string
	lastCameraZoom   time.Time
	pendingFile      string
	fileConfirmation int

	monitors       []platform.Monitor
	targets        map[string]bool
	panorama       bool
	canvas         wallpaperCanvas
	viewers        []*ModelViewer
	closingViewers int
	editor         *ModelViewer
	editorClean    *ViewerWallpaper
	busy           bool
	loaded         bool
	cancel         context.CancelFunc
	clean          WallpaperPreset

	characterUpdate *wallpaperCharacterProgress
	modSourceOpen   bool
	pickingMod      bool
	pickedMods      []string
	replacingLayer  bool
	replaceIndex    int
	layerBatch      *wallpaperLayerBatch
}

type wallpaperCharacterProgress struct {
	completed int
	total     int
}

type wallpaperLayerBatch struct {
	paths           []string
	layers          []WallpaperLayer
	showProps       bool
	showEffects     bool
	visibilityReady bool
	replace         bool
	replaceIndex    int
	minimum         vec3
	maximum         vec3
}

func (b *wallpaperLayerBatch) loadVisibility(app *App) bool {
	if b.replace || b.visibilityReady {
		return true
	}
	b.showProps, b.showEffects, b.visibilityReady = app.defaultMotionVisibility()
	return b.visibilityReady
}

func (s *Shell) OpenWallpaperFile(filename string) {
	if (s.router.Current() != RouteTools || s.tools.active != toolWallpaper) &&
		s.leaveCurrentView(RouteTools, func() { s.OpenWallpaperFile(filename) }) {
		return
	}
	s.NavigatePath(string(RouteTools) + "/" + string(toolWallpaper))
	s.tools.wallpaper.pendingFile = filename
}

func (s *Shell) liveWallpaperPage(cx *fairy.Cx) *fairy.El {
	p := &s.tools.wallpaper
	host := s.deps.Wallpaper
	if host == nil {
		return fairy.Text(T(wallpaperText + "unavailable"))
	}
	if !p.loaded {
		p.loaded = true
		p.refreshMonitors(s)
		p.newScene()
		p.run(s, func(ctx context.Context) (func(), error) {
			presets, err := host.Presets(ctx)
			return func() { p.presets = presets }, err
		})
	}
	p.openPendingFile(s)
	settled := p.syncPreview(func(view ViewerWallpaper) *ModelViewer {
		viewer := s.NewWallpaperViewer(view, func(err error) { p.report(s, err) })
		viewer.wallpaperPreview = true
		return viewer
	})
	t := kit.T()
	scene := p.preset.Scene
	if p.canvas.cameraPreviewStarted.IsZero() {
		scene.Camera = p.selectedSceneCamera()
	}
	view := p.canvas.view(
		cx,
		scene,
		p.viewers,
		p.previewSize(),
		image.Rectangle{},
		func(w, h float32) *fairy.El {
			return p.canvasControls(t, w, h)
		},
	)
	if !settled {
		view.Child(fairy.Box(kit.Spinner(24).PassThrough()).Absolute().Inset(0).Center().PassThrough())
	} else if scene.NeedsConversion() {
		view.Child(fairy.Box(kit.Button(T(wallpaperText+"convert_scene"), p.convertScene,
			kit.Default, kit.Disabled(p.busy))).Absolute().Inset(0).Center())
	} else if len(scene.Layers) == 0 {
		view.Child(fairy.Col(
			fairy.Text(T(wallpaperText+"empty_scene")).FontSize(13).LineHeight(18).Color(t.MutedForeground).
				TextAlign(fairy.TextCenter),
			kit.Button(T(wallpaperText+"add"), func() { p.openModSource(false, 0) },
				kit.Default, kit.Small, kit.Icon(lucide.Plus), kit.Disabled(p.busy)),
		).Absolute().Inset(0).Center().Gap(10).Pad(16))
	}
	if !scene.NeedsConversion() && !p.canApply() {
		view.Child(fairy.Box(fairy.Row(
			fairy.Text(T(wallpaperText+"save_conversion")),
			kit.Button(T(wallpaperText+"cancel_conversion"), func() { p.cancelConversion(s) },
				kit.Ghost, kit.Small, kit.Disabled(p.busy)),
		).Gap(8).Align(fairy.Center)).Left(8).Bottom(8).Pad(8).Radius(t.Radius).Fill(t.Popover).
			Color(t.PopoverForeground).Ring(1, t.Foreground.Alpha(0.1)))
	}
	if !p.canvas.cameraPreviewStarted.IsZero() {
		label := T(wallpaperText + "stop_camera_preview")
		view.Child(t.Surface(fairy.Row(
			fairy.Text(T(wallpaperText+"camera_preview_playing")).FontSize(12),
			kit.IconButton(lucide.Square, p.stopCameraPreview, kit.Small, kit.Tooltip(label+" (Esc)")).Label(label),
		).Gap(8).Align(fairy.Center).Pad(6), t.Popover).Absolute().Top(8).Left(8).Radius(t.Radius).
			Color(t.PopoverForeground).Ring(1, t.Foreground.Alpha(0.1)))
	} else if scene.Camera != nil {
		camera, _ := scene.Camera.orbit()
		view.Child(viewerAxisGizmo("wallpaper.orientation", camera, false, t.Foreground, &p.axisHover, p.viewAlongAxis))
	}
	layout := fairy.Col(
		p.toolbar(s),
		fairy.Row(
			fairy.Box(view).Fill(t.Muted).Radius(t.Radius).Grow(1).MinW(0).HFull().Clip(),
			p.layers(s),
		).Gap(12).Grow(1).MinH(0),
		p.monitorBar(s),
	).Pad(12).Gap(12).WFull().HFull()
	p.showModSource(cx, s)
	p.layerDialog(s, cx)
	return layout
}

func (p *liveWallpaperTool) refreshMonitors(s *Shell) {
	monitors, err := platform.Monitors()
	if err != nil {
		p.report(s, err)
		return
	}
	p.monitors = monitors
	if p.targets == nil {
		p.targets = map[string]bool{}
		for _, monitor := range monitors {
			if monitor.Primary {
				p.targets[monitor.ID] = true
				break
			}
		}
	}
}

func (p *liveWallpaperTool) target() WallpaperTarget {
	var selected []platform.Monitor
	for _, monitor := range p.monitors {
		if p.targets[monitor.ID] {
			selected = append(selected, monitor)
		}
	}
	return NewWallpaperTarget(selected, p.panorama)
}

func (p *liveWallpaperTool) previewSize() image.Point {
	target := p.target()
	if len(target.Screens) == 0 {
		return p.preset.Scene.Size
	}
	if target.Panorama {
		return target.Bounds().Size()
	}
	return target.Screens[0].Bounds.Size()
}

func (p *liveWallpaperTool) newScene() {
	target := p.target()
	size := target.Bounds().Size()
	if len(target.Screens) > 0 && !target.Panorama {
		size = target.Screens[0].Bounds.Size()
	}
	if size.X < 1 || size.Y < 1 {
		size = image.Pt(1920, 1080)
	}
	p.open(WallpaperPreset{
		Name: T(wallpaperText + "untitled"), Scene: WallpaperScene{Size: size, Camera: newWallpaperSceneCamera()},
	})
}

func (p *liveWallpaperTool) open(preset WallpaperPreset) {
	p.sceneGeneration++
	p.clean = preset
	preset.Scene.Layers = slices.Clone(preset.Scene.Layers)
	p.preset = preset
	p.previous, p.next, p.drag = nil, nil, nil
	p.axisDrag = wallpaperAxisDrag{}
	p.axisHover = ""
	p.cameraShot = -1
	p.cameraMenuOpen, p.cameraTimeDraft = false, nil
	p.lastCameraZoom = time.Time{}
	p.stopCameraPreview()
	p.selectModel(len(preset.Scene.Layers)-1, false)
}

func (p *liveWallpaperTool) remember() {
	p.rememberScene(p.preset.Scene)
}

func (p *liveWallpaperTool) rememberScene(scene WallpaperScene) {
	p.lastCameraZoom = time.Time{}
	scene.Layers = slices.Clone(scene.Layers)
	p.previous = append(p.previous, scene)
	if len(p.previous) > 64 {
		p.previous = p.previous[1:]
	}
	p.next = nil
}

func (p *liveWallpaperTool) step(undo bool) {
	if p.busy || p.drag != nil {
		return
	}
	from, to := &p.next, &p.previous
	if undo {
		from, to = &p.previous, &p.next
	}
	i := len(*from) - 1
	if i < 0 {
		return
	}
	p.lastCameraZoom = time.Time{}
	p.stopCameraPreview()
	count := len(p.preset.Scene.Layers)
	*to = append(*to, p.preset.Scene)
	p.preset.Scene = (*from)[i]
	*from = slices.Delete(*from, i, i+1)
	if count != len(p.preset.Scene.Layers) {
		p.selectModel(min(p.activeModel(), len(p.preset.Scene.Layers)-1), false)
	}
	p.cameraShot = min(p.cameraShot, len(p.preset.Scene.CameraShots)-1)
}

func (p *liveWallpaperTool) syncPreview(start func(ViewerWallpaper) *ModelViewer) bool {
	layers := p.preset.Scene.Layers
	previous := p.viewers
	p.viewers = make([]*ModelViewer, len(layers))
	for i, layer := range layers {
		if layer.Hidden {
			continue
		}
		for j, viewer := range previous {
			if viewer != nil && reflect.DeepEqual(*viewer.wallpaper, layer.View) {
				p.viewers[i], previous[j] = viewer, nil
				break
			}
		}
	}
	for _, viewer := range previous {
		if viewer != nil {
			p.closePreviewViewer(viewer)
		}
	}

	if p.closingViewers == 0 {
		slots := wallpaperPreviewLoadLimit
		for _, viewer := range p.viewers {
			if viewer != nil && !viewer.wallpaperReady && (!viewer.wallpaperSettled() || viewer.previewJobs != 0) {
				slots--
			}
		}
		for i, layer := range layers {
			if slots <= 0 {
				break
			}
			if !layer.Hidden && p.viewers[i] == nil {
				p.viewers[i] = start(layer.View)
				slots--
			}
		}
	}
	for _, viewer := range p.viewers {
		if viewer != nil {
			viewer.SetPaused(!viewer.wallpaperReady)
		}
	}
	return p.preset.Scene.layersSettled(p.viewers)
}

func (p *liveWallpaperTool) closePreview() {
	p.cameraMenuOpen, p.cameraTimeDraft = false, nil
	for _, viewer := range p.viewers {
		if viewer != nil {
			p.closePreviewViewer(viewer)
		}
	}
	p.viewers = nil
	p.canvas.releaseTargets()
	p.canvas.sceneDraw = wallpaperSceneDraw{}
	p.stopCameraPreview()
}

func (p *liveWallpaperTool) closePreviewViewer(viewer *ModelViewer) {
	viewer.wallpaperLoaded = nil
	viewer.Close()
	if viewer.loading || viewer.previewJobs != 0 {
		p.closingViewers++
		viewer.previewClosed = func() { p.closingViewers-- }
	}
}

func (p *liveWallpaperTool) report(s *Shell, err error) {
	if err != nil && !infra.IsCancellationError(err) {
		err = infra.ReportError(s.deps.Log, err, "Wallpaper", infra.Diagnostic{Operation: "edit"})
		detail := err.Error()
		if errors.Is(err, ErrWallpaperPresetExtension) {
			detail = T(wallpaperText+"invalid_preset_extension", "extension", platform.WallpaperPresetExtension)
		} else if errors.Is(err, ErrWallpaperConversionRequired) {
			detail = T(wallpaperText + "conversion_required")
		}
		s.toasts.Show(kit.ToastError, T(wallpaperText+"error"), detail)
	}
}

func (p *liveWallpaperTool) run(s *Shell, work func(context.Context) (func(), error)) {
	if p.busy {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.busy, p.cancel = true, cancel
	p.lastCameraZoom = time.Time{}
	go func() {
		defer cancel()
		var complete func()
		var err error
		if ready := s.deps.Ready; ready != nil {
			err = ready(ctx)
		}
		if err == nil {
			complete, err = work(ctx)
		}
		canceled := ctx.Err() != nil
		fairy.Go(func() {
			p.busy, p.cancel = false, nil
			p.characterUpdate = nil
			if err == nil {
				if complete != nil && !canceled {
					complete()
				}
			} else {
				p.report(s, err)
			}
		})
	}()
}

func (p *liveWallpaperTool) dirty() bool {
	return !reflect.DeepEqual(p.preset, p.clean)
}

func (p *liveWallpaperTool) openPendingFile(s *Shell) {
	if p.pendingFile == "" || p.busy || p.layerBatch != nil || s.confirms.len() != 0 {
		return
	}
	filename := p.pendingFile
	p.pendingFile = ""
	open := func(confirmed bool) {
		p.fileConfirmation = 0
		if confirmed {
			p.closeModSource()
			p.closeEditor()
			p.importPreset(s, filename)
		}
	}
	if p.dirty() || p.editor != nil {
		p.fileConfirmation = s.confirms.enqueue(wallpaperDiscardConfirmation(open))
		return
	}
	open(true)
}

func (s *Shell) leaveWallpaper() {
	p := &s.tools.wallpaper
	p.pendingFile = ""
	if p.fileConfirmation != 0 {
		s.confirms.remove(p.fileConfirmation)
		p.fileConfirmation = 0
	}
	p.closeModSource()
	p.closePreview()
	p.closeEditor()
}

func (p *liveWallpaperTool) replaceDraft(s *Shell, next func()) {
	if !p.dirty() && p.editor == nil {
		next()
		return
	}
	s.Confirm(wallpaperDiscardConfirmation(func(confirmed bool) {
		if confirmed {
			next()
		}
	}))
}

func wallpaperDiscardConfirmation(onResult func(bool)) Confirmation {
	return Confirmation{
		Title:        T(wallpaperText + "discard"),
		Description:  T(wallpaperText + "discard_detail"),
		ConfirmLabel: T(wallpaperText + "discard"),
		Danger:       true,
		OnResult:     onResult,
	}
}

func (p *liveWallpaperTool) toolbar(s *Shell) *fairy.El {
	host := s.deps.Wallpaper
	legacy := p.preset.Scene.NeedsConversion()
	saveVariant, applyVariant := kit.Ghost, kit.Default
	if !legacy && !p.canApply() {
		saveVariant, applyVariant = kit.Default, kit.Ghost
	}
	button := func(key string, icon *svg.Vector, onClick func(), disabled bool) *fairy.El {
		label := T(wallpaperText + key)
		return kit.IconButton(icon, onClick, kit.Small, kit.Tooltip(label), kit.Disabled(disabled)).Label(label)
	}
	var cancel *fairy.El
	if stop := p.cancel; stop != nil {
		cancel = kit.Button(T(wallpaperText+"cancel"), stop, kit.Ghost, kit.Small)
	}
	backLabel := T("g.back")
	return fairy.Row(
		kit.IconButton(lucide.ArrowLeft, func() { s.openTool("") }, kit.Small,
			kit.Tooltip(backLabel)).Label(backLabel),
		p.presetMenu(s),
		kit.TextField(p.preset.Name, func(name string) { p.preset.Name = name }, kit.Small,
			kit.InputKey("wallpaper.name"), kit.Label(T(wallpaperText+"name")), kit.Disabled(legacy || p.busy)).W(160),
		fairy.Row(
			button("undo", lucide.Undo2, func() { p.step(true) }, p.busy || p.drag != nil || len(p.previous) == 0),
			button("redo", lucide.Redo2, func() { p.step(false) }, p.busy || p.drag != nil || len(p.next) == 0),
		).Gap(4),
		p.characterUpdateButton(s),
		p.sceneTools(),
		p.sceneCameraTools(s),
		fairy.Box().Grow(1),
		kit.Button(T("g.save"), func() { p.savePreset(s) }, saveVariant, kit.Small,
			kit.Disabled(legacy || p.busy || strings.TrimSpace(p.preset.Name) == "" || !p.dirty())),
		cancel,
		kit.Button(T(wallpaperText+"apply"), func() { p.apply(s) }, applyVariant, kit.Small,
			kit.Disabled(!p.canApply() || p.busy || host.Busy() || !p.validTarget())),
	).Align(fairy.Center).Gap(12).RowGap(8).Wrap()
}

func (p *liveWallpaperTool) savePreset(s *Shell) {
	if p.preset.Scene.NeedsConversion() || p.busy || strings.TrimSpace(p.preset.Name) == "" || !p.dirty() {
		return
	}
	host := s.deps.Wallpaper
	preset := p.preset
	generation := p.sceneGeneration
	p.run(s, func(ctx context.Context) (func(), error) {
		saved, err := host.SavePreset(ctx, preset)
		return func() {
			p.upsert(saved)
			if generation != p.sceneGeneration {
				return
			}
			p.clean, p.preset = saved, saved
			p.preset.Scene.Layers = slices.Clone(saved.Scene.Layers)
			s.toasts.Show(kit.ToastSuccess, T(wallpaperText+"saved"), "")
		}, err
	})
}

func (p *liveWallpaperTool) characterUpdateButton(s *Shell) *fairy.El {
	if p.preset.Scene.NeedsConversion() {
		return nil
	}
	if progress := p.characterUpdate; progress != nil {
		label := T(wallpaperText+"character_updating", "current", progress.completed, "total", progress.total)
		var frac float64
		if progress.total > 0 {
			frac = min(float64(progress.completed)/float64(progress.total), 1)
		}
		return kit.LatticeStatus(kit.LatticeStatusProps{
			ID:       "wallpaper.character-update",
			Status:   kit.LatticeDownloading,
			Label:    label,
			Grid:     5,
			Progress: frac,
			Size:     16,
			FontSize: 13,
		})
	}
	var layers []string
	for _, layer := range p.preset.Scene.Layers {
		if len(layer.View.CharacterAssetUpdates()) != 0 {
			layers = append(layers, layer.Name)
		}
	}
	if len(layers) == 0 {
		return nil
	}
	label := T(wallpaperText + "character_update_available")
	return kit.Button(label, func() {
		s.Confirm(Confirmation{
			Title:        label,
			Description:  T(wallpaperText + "character_update_detail"),
			ConfirmLabel: T(wallpaperText + "character_update_confirm"),
			Body: func() *fairy.El {
				list := fairy.Col().Gap(4).MaxH(144).ScrollY()
				for _, name := range layers {
					list.Child(fairy.Text(name).Ellipsis())
				}
				return list
			},
			OnResult: func(confirmed bool) {
				if !confirmed || p.busy {
					return
				}
				scene := p.preset.Scene
				generation := p.sceneGeneration
				progress := &wallpaperCharacterProgress{total: len(layers)}
				p.characterUpdate = progress
				p.run(s, func(ctx context.Context) (func(), error) {
					update, err := s.deps.Wallpaper.UpdateCharacterAssets(ctx, scene, func(completed int) {
						fairy.Go(func() { progress.completed = completed })
					})
					return func() {
						if generation != p.sceneGeneration {
							return
						}
						p.remember()
						p.preset.Scene = update.Scene
						title := T(wallpaperText + "character_update_ready")
						if update.ResetTracks != 0 {
							detail := T(
								wallpaperText+"character_update_reset",
								"count",
								update.ResetTracks,
							)
							s.toasts.Show(kit.ToastWarning, title, detail)
						} else {
							s.toasts.Show(kit.ToastSuccess, title, "")
						}
					}, err
				})
			},
		})
	}, kit.Ghost, kit.Small, kit.Disabled(p.busy))
}

func (p *liveWallpaperTool) presetMenu(s *Shell) *fairy.El {
	const key = "wallpaper.presets"
	var name string
	if index := slices.IndexFunc(
		p.presets,
		func(preset WallpaperPreset) bool { return preset.ID == p.preset.ID },
	); index >= 0 {
		name = p.presets[index].Name
	}
	open := fairy.Local[bool](key)
	trigger := kit.SelectTrigger(name, kit.Small, kit.Placeholder(T(wallpaperText+"presets")),
		kit.Disabled(p.busy)).Key(key).W(168).Expanded(*open).
		OnClick(func() { *open = !*open })
	if !*open {
		return trigger
	}

	t := kit.T()
	presets := sortedByName(p.presets, func(preset WallpaperPreset) string { return preset.Name }, s.nameCompare())
	list := fairy.Col().Pad(4).W(216).ScrollY().FocusGroup().Role(fairy.RoleMenu)
	deleteLabel := T(wallpaperText + "delete_preset")
	for i, preset := range presets {
		selected := preset.ID == p.preset.ID
		label := preset.Name
		if preset.Scene.NeedsConversion() {
			label += " · " + T(wallpaperText+"conversion_required")
		}
		choose := kit.Button("", func() {
			*open = false
			if preset.ID != p.preset.ID {
				p.replaceDraft(s, func() {
					generation := p.sceneGeneration
					p.run(s, func(ctx context.Context) (func(), error) {
						opened, err := s.deps.Wallpaper.OpenPreset(ctx, preset.ID)
						return func() {
							if generation == p.sceneGeneration {
								p.open(opened)
							}
						}, err
					})
				})
			}
		}, kit.Ghost, kit.Small).Grow(1).MinW(0).Role(fairy.RoleMenuItem).Label(label).
			Selected(selected).FocusReturn(key).
			Child(fairy.Text(label).Grow(1).MinW(0).Ellipsis().TooltipWhenTruncated())
		if selected {
			choose.Child(fairy.Icon(lucide.Check).Size(14, 14).Shrink(0))
		}
		if selected || name == "" && i == 0 {
			choose.AutoFocus()
		}
		remove := kit.IconButton(lucide.Trash2, func() {
			*open = false
			p.confirmDeletePreset(s, preset)
		}, kit.Small, kit.Tooltip(deleteLabel)).Role(fairy.RoleMenuItem).
			Label(deleteLabel + " · " + preset.Name).HoverColor(t.Destructive).FocusReturn(key)
		list.Child(fairy.Row(choose, remove).Gap(4).Align(fairy.Center).Key(key + "." + preset.ID))
	}
	if len(presets) > 0 {
		list.Child(fairy.Box().H(1).WFull().MarginEdges(4, 0, 4, 0).Fill(t.Border))
	}
	actionItem := func(id, labelKey string, icon *svg.Vector, disabled bool, onClick func()) *fairy.El {
		label := T(wallpaperText + labelKey)
		item := kit.Button(label, func() {
			*open = false
			onClick()
		}, kit.Ghost, kit.Small, kit.Icon(icon), kit.Disabled(disabled)).
			Key(key + ".action." + id).WFull().Justify(fairy.JustifyStart).
			Role(fairy.RoleMenuItem).FocusReturn(key)
		return item
	}
	newItem := actionItem("new", "new", lucide.FilePlus, p.busy, func() { p.replaceDraft(s, p.newScene) })
	if len(presets) == 0 {
		newItem.AutoFocus()
	}
	list.Child(
		newItem,
		actionItem("import", "import", lucide.FileUp, p.busy, func() {
			p.replaceDraft(s, func() { p.importPreset(s, "") })
		}),
		actionItem("export", "export", lucide.FileDown, p.busy || strings.TrimSpace(p.preset.Name) == "", func() {
			p.exportPreset(s)
		}),
	)
	panel := t.Surface(list, t.Popover).Radius(t.RadiusLg()).Color(t.PopoverForeground).
		Ring(1, t.Foreground.Alpha(0.1))
	return trigger.Popover(panel, fairy.PopoverOptions{OnDismiss: func() { *open = false }})
}

func (p *liveWallpaperTool) confirmDeletePreset(s *Shell, preset WallpaperPreset) {
	s.Confirm(Confirmation{
		Title:        T(wallpaperText + "delete_preset"),
		Description:  T(wallpaperText+"delete_preset_detail", "name", preset.Name),
		ConfirmLabel: T("g.delete"),
		Failed:       T(wallpaperText + "delete_preset_failed"),
		Danger:       true,
		Run: func() error {
			ctx := context.Background()
			if ready := s.deps.Ready; ready != nil {
				if err := ready(ctx); err != nil {
					return err
				}
			}
			err := s.deps.Wallpaper.DeletePreset(ctx, preset.ID)
			return infra.ReportError(s.deps.Log, err, "Wallpaper", infra.Diagnostic{
				Operation: "delete-preset", Fields: map[string]any{"presetId": preset.ID, "presetName": preset.Name},
			})
		},
		OnResult: func(confirmed bool) {
			if !confirmed {
				return
			}
			p.presets = slices.DeleteFunc(p.presets, func(item WallpaperPreset) bool { return item.ID == preset.ID })
			if p.preset.ID == preset.ID {
				if reflect.DeepEqual(p.preset, p.clean) {
					p.newScene()
				} else {
					p.preset.ID, p.clean = "", WallpaperPreset{}
				}
			}
			s.toasts.Show(kit.ToastSuccess, T(wallpaperText+"preset_deleted"), "")
		},
	})
}

func (p *liveWallpaperTool) upsert(preset WallpaperPreset) {
	preset.Scene = WallpaperScene{Camera: preset.Scene.Camera}
	for i := range p.presets {
		if p.presets[i].ID == preset.ID {
			p.presets[i] = preset
			return
		}
	}
	p.presets = append(p.presets, preset)
}

func (p *liveWallpaperTool) validTarget() bool {
	target := p.target()
	return len(target.Screens) >= 1 && (!target.Panorama || len(target.Screens) >= 2)
}

func (p *liveWallpaperTool) monitorBar(s *Shell) *fairy.El {
	loaded := s.settingsLoaded(setting.KeyToolsWallpaperQuality)
	target := p.target()
	targets := fairy.Row().Gap(4).Wrap().Align(fairy.Center)
	monitors := p.monitors
	for i, monitor := range monitors {
		key := "page.tools.model_viewer.menu.wallpaper_monitor"
		if monitor.Primary {
			key += "_primary"
		}
		label := T(key, "index", strconv.Itoa(i+1), "width", strconv.Itoa(monitor.Bounds.Dx()),
			"height", strconv.Itoa(monitor.Bounds.Dy()))
		targets.Child(kit.Checkbox(p.targets[monitor.ID], func(checked bool) {
			p.targets[monitor.ID] = checked
		}, kit.Label(label), kit.Disabled(p.busy)))
	}
	targets.Child(kit.IconButton(lucide.RefreshCw, func() { p.refreshMonitors(s) }, kit.Small,
		kit.Tooltip(T(wallpaperText+"refresh")), kit.Disabled(p.busy)).Label(T(wallpaperText + "refresh")))
	if p.panorama && len(target.Screens) > 1 {
		bounds := target.Bounds()
		scale := min(160/float32(bounds.Dx()), 56/float32(bounds.Dy()))
		layout := fairy.Box().Size(float32(bounds.Dx())*scale, float32(bounds.Dy())*scale)
		for i, monitor := range monitors {
			if !p.targets[monitor.ID] {
				continue
			}
			r := monitor.Bounds.Sub(bounds.Min)
			layout.Child(fairy.Box(fairy.Text(strconv.Itoa(i+1)).FontSize(11)).
				Center().Fill(kit.T().Muted).Radius(3).Left(float32(r.Min.X)*scale).Top(float32(r.Min.Y)*scale).
				Size(float32(r.Dx())*scale, float32(r.Dy())*scale))
		}
		targets.Child(layout)
	}
	host := s.deps.Wallpaper
	return fairy.Row(
		targets,
		kit.Checkbox(p.panorama, func(on bool) { p.panorama = on }, kit.Label(T(wallpaperText+"panorama")),
			kit.Disabled(p.busy)),
		kit.Button(T(wallpaperText+"fit_canvas"), func() {
			size := target.Bounds().Size()
			if !target.Panorama {
				size = target.Screens[0].Bounds.Size()
			}
			if size != p.preset.Scene.Size && size.X <= maxWallpaperDimension && size.Y <= maxWallpaperDimension {
				p.remember()
				p.preset.Scene.Size = size
			}
		}, kit.Ghost, kit.Small, kit.Disabled(p.preset.Scene.NeedsConversion() || !p.validTarget() || p.busy)),
		s.settingSelect(setting.KeyToolsWallpaperQuality, []kit.Item{
			{Value: "high", Label: T(wallpaperText + "quality_high")},
			{Value: "balanced", Label: T(wallpaperText + "quality_balanced")},
			{Value: "powerSaver", Label: T(wallpaperText + "quality_power_saver")},
		}, 180, kit.Small, kit.Label(T(wallpaperText+"quality")), kit.Tooltip(T(wallpaperText+"quality_hint")), kit.Disabled(!loaded)),
		fairy.Box().Grow(1),
		kit.Button(T(wallpaperText+"clear_selected"), func() {
			p.confirmTargetChange(s, target, true, func() {
				host.ClearTargets(target, func(err error) { p.report(s, err) })
			})
		}, kit.Destructive, kit.Small,
			kit.Disabled(!host.Active() || host.Busy() || p.busy || len(target.Screens) == 0)),
	).Align(fairy.Center).Gap(12).Wrap()
}

func (p *liveWallpaperTool) apply(s *Shell) {
	if !p.canApply() {
		return
	}
	p.refreshMonitors(s)
	target := p.target()
	if !p.validTarget() {
		return
	}
	apply := func() {
		p.busy, p.cancel = true, s.deps.Wallpaper.CancelApply
		s.deps.Wallpaper.Apply(p.preset.Scene, target, func(err error) {
			p.busy, p.cancel = false, nil
			if err == nil {
				s.toasts.Show(kit.ToastSuccess, T(wallpaperText+"applied"), "")
			} else {
				p.report(s, err)
			}
		})
	}
	p.confirmTargetChange(s, target, false, apply)
}

func (p *liveWallpaperTool) confirmTargetChange(s *Shell, target WallpaperTarget, remove bool, change func()) {
	if count := s.deps.Wallpaper.ConflictingScreens(target); count > 0 {
		key := "replace"
		if remove {
			key = "remove_panorama"
		}
		s.Confirm(Confirmation{
			Title:       T(wallpaperText + key),
			Description: T(wallpaperText+key+"_detail", "count", strconv.Itoa(count)),
			Danger:      remove,
			OnResult: func(yes bool) {
				if yes {
					change()
				}
			},
		})
		return
	}
	change()
}

func (p *liveWallpaperTool) layers(s *Shell) *fairy.El {
	t := kit.T()
	scene := &p.preset.Scene
	legacy := scene.NeedsConversion()
	list := fairy.Col().Gap(4).Grow(1).MinH(0).ScrollY()
	for i := len(scene.Layers) - 1; i >= 0; i-- {
		layer := scene.Layers[i]
		selected := slices.Contains(p.selection, i)
		icon := lucide.Eye
		if layer.Hidden {
			icon = lucide.EyeOff
		}
		label := T(wallpaperText + "visibility")
		name := layer.Name
		reference := len(p.selection) > 1 && p.activeModel() == i
		content := fairy.Row(
			fairy.Text(name).Grow(1).MinW(0).Ellipsis().TooltipWhenTruncated(),
		).Grow(1).MinW(0).Gap(4).Align(fairy.Center)
		if reference {
			badge := T(wallpaperText + "reference_marker")
			content.Child(fairy.Text(badge).FontSize(11).SemiBold().NoWrap())
			name = T(wallpaperText+"reference_model_label", "name", name)
		}
		row := fairy.Row(
			kit.Button("", func() {
				p.selectModel(i, !legacy && s.win.Mods()&keyboard.ModCtrl != 0)
			}, kit.Ghost, kit.Small).Grow(1).Shrink(1).MinW(0).
				Label(name).Selected(selected).Child(content),
			kit.IconButton(icon, func() {
				p.remember()
				scene.Layers[i].Hidden = !layer.Hidden
			}, kit.Small, kit.Tooltip(label), kit.Disabled(legacy || p.busy)).Label(label),
		).Gap(4).Align(fairy.Center).Radius(t.Radius)
		if selected {
			row.Fill(t.Muted)
		}
		if reference {
			row.Ring(1, t.Accent)
		}
		list.Child(row)
	}
	menu := fairy.Row().Gap(4)
	var placement *fairy.El
	i := p.activeModel()
	if !legacy && i >= 0 && i < len(scene.Layers) {
		button := func(icon *svg.Vector, label string, action func(), disabled bool) *fairy.El {
			return kit.IconButton(icon, action, kit.Small, kit.Tooltip(label), kit.Disabled(disabled || p.busy)).
				Label(label)
		}
		menu.Child(p.alignmentMenu(s, i))
		if len(p.selection) == 1 {
			menu.Child(
				button(lucide.Settings2, T(wallpaperText+"edit"), func() { p.editLayer(s, i, "") }, false),
				button(
					lucide.ArrowLeftRight,
					T(wallpaperText+"replace_mod"),
					func() { p.openModSource(true, i) },
					false,
				),
				button(lucide.Copy, T(wallpaperText+"duplicate"), func() {
					p.remember()
					scene.Layers = slices.Insert(scene.Layers, i+1, scene.Layers[i])
					p.selectModel(i+1, false)
				}, len(scene.Layers) >= maxWallpaperLayers),
				button(lucide.Trash2, T("g.delete"), func() {
					p.deleteSelectedModels()
				}, false),
			)
			placement = p.transformFields(s, i)
		} else {
			hide := slices.ContainsFunc(p.selection, func(index int) bool { return !scene.Layers[index].Hidden })
			icon, visibility := lucide.Eye, T(wallpaperText+"show_selected_models")
			if hide {
				icon, visibility = lucide.EyeOff, T(wallpaperText+"hide_selected_models")
			}
			menu.Child(
				button(icon, visibility, func() {
					p.remember()
					for _, index := range p.selection {
						scene.Layers[index].Hidden = hide
					}
				}, false),
				button(lucide.Trash2, T(wallpaperText+"delete_selected_models"), p.deleteSelectedModels, false),
				button(lucide.X, T(wallpaperText+"clear_model_selection"), func() { p.selectModel(-1, false) }, false),
			)
		}
	}
	background := scene.Background
	if background == "" {
		background = "transparent"
	}
	control := fairy.Col(kit.Select("wallpaper.background", background, []kit.Item{
		{Value: "transparent", Label: T(wallpaperText + "transparent")},
		{Value: "color", Label: T(wallpaperText + "color")},
		{Value: "image", Label: T(wallpaperText + "image")},
	}, func(mode string) {
		if mode == "image" {
			p.pickBackground(s)
			return
		}
		p.remember()
		scene.Background = mode
	}, kit.Small, kit.Label(T(wallpaperText+"background")), kit.Disabled(legacy || p.busy))).Gap(4)
	switch background {
	case "color":
		control.Child(kit.ColorPicker("wallpaper.color", fairy.Hex(scene.Color), func(color fairy.Color, final bool) {
			if p.drag == nil {
				before := *scene
				p.drag = &before
			}
			scene.Color = uint32(math.Round(float64(color.R)*255))<<16 |
				uint32(math.Round(float64(color.G)*255))<<8 | uint32(math.Round(float64(color.B)*255))
			if final {
				p.rememberScene(*p.drag)
				p.drag = nil
			}
		}, kit.Small, kit.Label(T(wallpaperText+"color")), kit.Disabled(legacy || p.busy)))
	case "image":
		control.Child(kit.Button(T(wallpaperText+"image"), func() { p.pickBackground(s) },
			kit.Ghost, kit.Small, kit.Disabled(legacy || p.busy)))
	}
	title := T(wallpaperText + "layers")
	if len(p.selection) > 1 {
		title = T(wallpaperText+"selected_models", "count", len(p.selection))
	}
	return fairy.Col(
		fairy.Row(fairy.Text(title).SemiBold().Grow(1),
			kit.IconButton(lucide.Plus, func() { p.openModSource(false, 0) }, kit.Small,
				kit.Tooltip(T(wallpaperText+"add")),
				kit.Disabled(legacy || p.busy || len(scene.Layers) >= maxWallpaperLayers)).
				Label(T(wallpaperText+"add")),
		).Align(fairy.Center),
		list, menu, placement, control,
	).W(246).MinW(180).HFull().Gap(8)
}

func (p *liveWallpaperTool) deleteSelectedModels() {
	p.remember()
	scene := &p.preset.Scene
	layers := make([]WallpaperLayer, 0, len(scene.Layers)-len(p.selection))
	active := p.activeModel()
	next := 0
	for i, layer := range scene.Layers {
		if !slices.Contains(p.selection, i) {
			layers = append(layers, layer)
			if i < active {
				next++
			}
		}
	}
	scene.Layers = layers
	p.selectModel(min(next, len(layers)-1), false)
}

func (p *liveWallpaperTool) canvasControls(t *kit.Theme, w, h float32) *fairy.El {
	el := fairy.Box().Left(0).Top(0).WFull().HFull()
	target := p.target()
	if target.Panorama && len(target.Screens) > 1 {
		bounds := target.Bounds()
		scale := max(w/float32(bounds.Dx()), h/float32(bounds.Dy()))
		left := (w - float32(bounds.Dx())*scale) / 2
		top := (h - float32(bounds.Dy())*scale) / 2
		for _, screen := range target.Screens {
			r := screen.Bounds.Sub(bounds.Min)
			el.Child(fairy.Box().Left(left+float32(r.Min.X)*scale).Top(top+float32(r.Min.Y)*scale).
				Size(float32(r.Dx())*scale, float32(r.Dy())*scale).
				Border(1, t.MutedForeground.Alpha(0.6)).PassThrough())
		}
	}

	p.sceneInput(el, w, h)
	return el
}

func (p *liveWallpaperTool) pickModFolder(s *Shell, replace bool, index int) {
	generation := p.sceneGeneration
	p.run(s, func(ctx context.Context) (func(), error) {
		result, err := s.deps.Dialog.SelectDirectory("wallpaper-mod")
		if err != nil || result.Canceled {
			return nil, err
		}
		return func() {
			if generation == p.sceneGeneration && s.router.Current() == RouteTools && s.tools.active == toolWallpaper {
				if replace {
					p.replaceLayerMod(s, index, result.FilePath)
				} else {
					p.addLayers(s, []string{result.FilePath})
				}
			}
		}, nil
	})
}

func (p *liveWallpaperTool) addLayers(s *Shell, paths []string) {
	if p.editor != nil || p.busy || p.preset.Scene.NeedsConversion() || len(paths) == 0 {
		return
	}
	if len(paths) > maxWallpaperLayers-len(p.preset.Scene.Layers) {
		p.report(s, errors.New(T(wallpaperText+"pick_limit", "limit", maxWallpaperLayers)))
		return
	}
	p.layerBatch = &wallpaperLayerBatch{paths: paths, layers: make([]WallpaperLayer, 0, len(paths))}
	p.layerBatch.loadVisibility(s.App)
	p.layerBatch.minimum, p.layerBatch.maximum = p.sceneBounds()
	p.editLayer(s, -1, paths[0])
}

func (p *liveWallpaperTool) replaceLayerMod(s *Shell, index int, path string) {
	if p.editor != nil || p.busy || path == "" || index < 0 || index >= len(p.preset.Scene.Layers) {
		return
	}
	p.layerBatch = &wallpaperLayerBatch{
		paths:        []string{path},
		replace:      true,
		replaceIndex: index,
	}
	p.editLayer(s, -1, path)
}

func (p *liveWallpaperTool) editLayer(s *Shell, index int, path string) {
	if p.editor != nil {
		return
	}
	var v *ModelViewer
	if index >= 0 {
		layer := p.preset.Scene.Layers[index]
		v = s.createWallpaperViewer(layer.View, nil)
		v.toasts = &s.toasts
	} else {
		v = s.createModViewer(path)
	}
	v.editingWallpaper = true
	v.motionSuppressed = p.layerBatch != nil
	v.suppressLoadProgress = p.layerBatch != nil
	v.wallpaperAspect = float64(p.preset.Scene.Size.X) / float64(p.preset.Scene.Size.Y)
	v.openFailed = func(err error) {
		if p.layerBatch != nil {
			err = fmt.Errorf("%s: %w", modname.DisplayName(v.path), err)
		}
		p.closeEditor()
		p.report(s, err)
	}
	v.wallpaperLoaded = func(err error) {
		if err != nil || v.closed {
			return
		}
		assetDir := v.toonStyle().AssetDir
		view := v.wallpaperSnapshot("")
		v.editAppearance, v.motionDismissed = view.Appearance, view.MotionOff
		v.editAppearance.Style.AssetDir = assetDir
		if p.layerBatch == nil {
			v.openWallpaperMaker()
			clean := v.wallpaperEditorSnapshot()
			p.editorClean = &clean
		}
	}
	v.commitWallpaperEdit = func() {
		v.stopPreview()
		v.syncFieldOfView()
		v.syncSelectedShot()
		name := v.scene.transport.Name
		view := v.wallpaperSnapshot("")
		if v.maker != nil && len(v.maker.draft.Shots) > 0 {
			view = v.sequenceWallpaper(v.maker.draft, "")
		}

		if batch := p.layerBatch; batch != nil {
			if name == "" {
				name = modname.DisplayName(v.path)
			}
			if batch.replace {
				if batch.replaceIndex >= 0 && batch.replaceIndex < len(p.preset.Scene.Layers) {
					importer := viewerToonProfiles[v.toonProfile()].importer
					replaced, resetTracks := replaceWallpaperLayer(
						p.preset.Scene.Layers[batch.replaceIndex], name, view, importer,
					)
					p.remember()
					p.preset.Scene.Layers[batch.replaceIndex] = replaced
					p.selectModel(batch.replaceIndex, false)
					if resetTracks > 0 {
						s.toasts.Show(
							kit.ToastWarning,
							T(wallpaperText+"replace_mod_done"),
							T(wallpaperText+"character_update_reset", "count", resetTracks),
						)
					}
				}
			} else {
				view.PropsOff, view.EffectsOff = !batch.showProps, !batch.showEffects
				minimum, maximum := v.modelBounds(nil, v.world())
				positionX := -(minimum[0] + maximum[0]) * 0.5
				if !math.IsInf(batch.maximum[0], -1) {
					positionX = batch.maximum[0] - minimum[0] + max((maximum[0]-minimum[0])*0.2, 0.01)
				}
				position := vec3{positionX, 0, 0}
				extendBounds(&batch.minimum, &batch.maximum, minimum.add(position), maximum.add(position), identity4())
				layer := WallpaperLayer{Name: name, View: view, Scale: 1, Position: position}
				batch.layers = append(batch.layers, layer)
				if next := len(batch.layers); next < len(batch.paths) {
					v.Close()
					p.editor = nil
					p.editLayer(s, -1, batch.paths[next])
					return
				}
				p.remember()
				p.stopCameraPreview()
				camera, _ := p.selectedSceneCamera().orbit()
				if len(p.preset.Scene.Layers) == 0 ||
					camera.distance < p.frameDistance(camera, batch.minimum, batch.maximum) {
					p.setSceneCamera(p.frameScene(batch.minimum, batch.maximum))
				}
				p.preset.Scene.Layers = append(p.preset.Scene.Layers, batch.layers...)
				p.selectModel(len(p.preset.Scene.Layers)-1, false)
			}
		} else {
			layer := p.preset.Scene.Layers[index]
			if name != "" {
				layer.Name = name
			}
			layer.View = view
			p.remember()
			p.preset.Scene.Layers[index] = layer
			p.selectModel(index, false)
		}
		p.closeEditor()
	}
	p.editor = v
	v.load()
}

func (v *ModelViewer) wallpaperEditorSnapshot() ViewerWallpaper {
	w := v.wallpaperSnapshot("")
	if w.Animation != nil && (!w.Animation.Paused || v.anim.ended) {
		w.Animation.Frame, w.Animation.Paused = 0, false
	}
	if w.Motion != nil && (!w.Motion.Paused || v.playback(trackMotion).ended) {
		w.Motion.Frame, w.Motion.Paused = 0, false
		w.Motion.Wrapped, w.Motion.WrappedFrames = false, 0
	}
	return w
}

func (p *liveWallpaperTool) editorDirty() bool {
	v := p.editor
	if v == nil || v.scene == nil || p.editorClean == nil {
		return false
	}
	current := v.wallpaperEditorSnapshot()
	return !reflect.DeepEqual(current, *p.editorClean)
}

func (p *liveWallpaperTool) closeEditor() {
	p.layerBatch = nil
	p.editorClean = nil
	if p.editor != nil {
		p.editor.Close()
		p.editor = nil
	}
}

func (p *liveWallpaperTool) layerDialog(s *Shell, cx *fairy.Cx) {
	v := p.editor
	if v == nil {
		return
	}
	if batch := p.layerBatch; batch != nil {
		if batch.loadVisibility(v.app) && v.scene != nil {
			v.syncToonAssets(v.toonStyle(), fairy.DeviceGeneration())
			v.syncCharacterForm()
			v.syncOriginal()
			if v.toonAssets.listing == nil && !v.scene.waiting && !v.characterFormPending() && v.originalCancel == nil {
				v.commitWallpaperEdit()
				cx.Window().Update()
				if p.layerBatch == nil {
					return
				}
			}
		}
		title := T(wallpaperText + "add")
		progress := T(wallpaperText+"pick_loading", "current", len(batch.layers)+1, "total", len(batch.paths))
		if batch.replace {
			title = T(wallpaperText + "replace_mod")
			progress = T(wallpaperText + "replace_loading")
		}
		var frac float64
		if !batch.replace && len(batch.paths) > 1 {
			frac = min(float64(len(batch.layers))/float64(len(batch.paths)), 1)
		}
		kit.ShowDialog(cx, kit.DialogProps{
			Title: title,
			Body: kit.LatticeStatus(kit.LatticeStatusProps{
				ID:       "wallpaper.layer.loading",
				Status:   kit.LatticeWorking,
				Label:    progress,
				Grid:     5,
				Progress: frac,
				Size:     18,
				FontSize: 14,
			}),
			Actions: []*fairy.El{kit.Button(T("g.cancel"), p.closeEditor, kit.Ghost)},
			OnClose: p.closeEditor,
			Key:     "wallpaper.layer.loading",
		})
		return
	}

	t := kit.T()
	closeAfterSequence := func() {
		if !p.editorDirty() {
			p.closeEditor()
			return
		}
		s.confirms.enqueue(wallpaperDiscardConfirmation(func(confirmed bool) {
			if confirmed {
				p.closeEditor()
			}
		}))
	}
	closeEditor := func() {
		if v.ConfirmClose(closeAfterSequence) {
			closeAfterSequence()
		}
	}
	header := fairy.Row(
		fairy.Text(T(wallpaperText+"edit")).SemiBold().Grow(1),
		kit.Button(
			T("g.save"),
			v.commitWallpaperEdit,
			kit.Default,
			kit.Small,
			kit.Disabled(v.scene == nil || v.toonAssets.listing != nil),
		),
		kit.IconButton(lucide.X, closeEditor, kit.Small, kit.Tooltip(T("g.close"))).Label(T("g.close")),
	).Align(fairy.Center).Gap(12)
	panel := v.content(cx, *t, header).Pad(12).Radius(t.RadiusXl()).Clip().
		Fill(t.Background).Role(fairy.RoleDialog).Label(T(wallpaperText + "edit"))
	showWindowDialog(cx, "wallpaper.layer.editor", panel, closeEditor)
	v.dialogs(cx)
}

func (p *liveWallpaperTool) pickBackground(s *Shell) {
	generation := p.sceneGeneration
	p.run(s, func(ctx context.Context) (func(), error) {
		result, err := s.deps.Dialog.ShowOpenDialog(platform.OpenDialogOptions{
			Role:       "wallpaper-background",
			Properties: []string{"openFile"},
			Filters: []platform.FileFilter{
				{Name: T(wallpaperText + "image"), Extensions: []string{"png", "jpg", "jpeg", "webp"}},
			},
		})
		if err != nil || len(result.FilePaths) == 0 {
			return nil, err
		}
		path := result.FilePaths[0]
		release, err := diskio.Acquire(ctx, path)
		if err != nil {
			return nil, err
		}
		defer release()
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer func() { _ = file.Close() }()
		cfg, _, err := image.DecodeConfig(io.LimitReader(file, 128<<20))
		if err != nil || cfg.Width < 1 || cfg.Height < 1 || int64(cfg.Width)*int64(cfg.Height) > 32<<20 {
			return nil, errors.New(T(wallpaperText + "invalid_image"))
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		img, _, err := infra.DecodeImage(io.LimitReader(file, 128<<20))
		return func() {
			if generation != p.sceneGeneration {
				return
			}
			p.remember()
			p.preset.Scene.Background, p.preset.Scene.ImageAsset, p.preset.Scene.Image = "image", "", img
		}, err
	})
}

func (p *liveWallpaperTool) importPreset(s *Shell, filename string) {
	generation := p.sceneGeneration
	p.run(s, func(ctx context.Context) (func(), error) {
		path := filename
		open := s.deps.Wallpaper.OpenPresetFile
		if path == "" {
			result, err := s.deps.Dialog.ShowOpenDialog(platform.OpenDialogOptions{
				Role: "wallpaper-import", Filters: wallpaperFileFilters, Properties: []string{"openFile"},
			})
			if err != nil || len(result.FilePaths) == 0 {
				return nil, err
			}
			path, open = result.FilePaths[0], s.deps.Wallpaper.ImportPreset
		}
		preset, err := open(ctx, path)
		if err != nil {
			return nil, infra.AnnotateError(err, infra.Diagnostic{
				Operation: "open-preset-file", Fields: map[string]any{"path": path},
			})
		}
		return func() {
			p.upsert(preset)
			if generation == p.sceneGeneration {
				p.open(preset)
			}
		}, nil
	})
}

func (p *liveWallpaperTool) exportPreset(s *Shell) {
	preset := p.preset
	name := s.deps.FS.SanitizeWindowsFilename(preset.Name, "_")
	extension := "." + platform.WallpaperPresetExtension
	if !strings.EqualFold(filepath.Ext(name), extension) {
		name += extension
	}
	if !s.deps.FS.IsValidWindowsFilename(name) || !filepath.IsLocal(name) {
		name = "wallpaper" + extension
	}
	p.run(s, func(ctx context.Context) (func(), error) {
		result, err := s.deps.Dialog.SaveFile(platform.SaveFileOptions{
			SuggestedName: name,
			DefaultExt:    platform.WallpaperPresetExtension,
			Filters:       wallpaperFileFilters,
			Role:          "wallpaper-export",
		})
		if err != nil || result.Canceled {
			return nil, err
		}
		err = s.deps.Wallpaper.ExportPreset(ctx, preset, result.FilePath)
		return func() { s.toasts.Show(kit.ToastSuccess, T(wallpaperText+"exported"), "") }, err
	})
}
