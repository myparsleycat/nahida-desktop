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

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/kit"
	"github.com/myparsleycat/fairy/svg"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/platform"
)

const wallpaperText = "page.tools.live_wallpaper."

const wallpaperPreviewLoadLimit = 2

var wallpaperFileFilters = []platform.FileFilter{{
	Name: "Nahida Live Wallpaper", Extensions: []string{platform.WallpaperPresetExtension},
}}

type liveWallpaperTool struct {
	preset           WallpaperPreset
	presets          []WallpaperPreset
	previous         []WallpaperScene
	next             []WallpaperScene
	selected         int
	drag             *WallpaperScene
	heightDraft      *string
	pendingFile      string
	fileConfirmation int

	monitors       []platform.Monitor
	targets        map[string]bool
	panorama       bool
	canvas         wallpaperCanvas
	viewers        []*ModelViewer
	closingViewers int
	editor         *ModelViewer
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
	paths        []string
	layers       []WallpaperLayer
	replace      bool
	replaceIndex int
}

func (s *Shell) OpenWallpaperFile(filename string) {
	if s.router.Current() == RouteXXMI && s.leaveImporterPage(func() { s.OpenWallpaperFile(filename) }) {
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
	view := p.canvas.view(
		cx,
		p.preset.Scene,
		p.viewers,
		p.previewSize(),
		image.Rectangle{},
		func(w, h float32) *fairy.El {
			return p.canvasControls(t, w, h)
		},
	)
	if !settled {
		view.Child(fairy.Box(kit.Spinner(24).PassThrough()).Absolute().Inset(0).Center().PassThrough())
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
	p.layerDialog(cx)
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
	p.open(WallpaperPreset{Name: T(wallpaperText + "untitled"), Scene: WallpaperScene{Size: size}})
}

func (p *liveWallpaperTool) open(preset WallpaperPreset) {
	p.clean = preset
	preset.Scene.Layers = slices.Clone(preset.Scene.Layers)
	p.preset = preset
	p.previous, p.next, p.drag = nil, nil, nil
	p.heightDraft = nil
	p.selected = len(preset.Scene.Layers) - 1
}

func (p *liveWallpaperTool) remember() {
	scene := p.preset.Scene
	scene.Layers = slices.Clone(scene.Layers)
	p.previous = append(p.previous, scene)
	if len(p.previous) > 64 {
		p.previous = p.previous[1:]
	}
	p.next = nil
}

func (p *liveWallpaperTool) step(undo bool) {
	from, to := &p.next, &p.previous
	if undo {
		from, to = &p.previous, &p.next
	}
	i := len(*from) - 1
	if i < 0 {
		return
	}
	*to = append(*to, p.preset.Scene)
	p.preset.Scene = (*from)[i]
	*from = slices.Delete(*from, i, i+1)
	p.selected = min(p.selected, len(p.preset.Scene.Layers)-1)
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
	for _, viewer := range p.viewers {
		if viewer != nil {
			p.closePreviewViewer(viewer)
		}
	}
	p.viewers = nil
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
	button := func(key string, icon *svg.Vector, onClick func(), disabled bool) *fairy.El {
		label := T(wallpaperText + key)
		return kit.IconButton(icon, onClick, kit.Small, kit.Tooltip(label), kit.Disabled(disabled)).Label(label)
	}
	return fairy.Row(
		fairy.Row(
			p.presetMenu(s),
			button("new", lucide.FilePlus, func() { p.replaceDraft(s, p.newScene) }, p.busy),
			button("import", lucide.FileUp, func() { p.replaceDraft(s, func() { p.importPreset(s, "") }) }, p.busy),
			button(
				"export",
				lucide.FileDown,
				func() { p.exportPreset(s) },
				p.busy || strings.TrimSpace(p.preset.Name) == "",
			),
		).Align(fairy.Center).Gap(4),
		kit.TextField(p.preset.Name, func(name string) { p.preset.Name = name }, kit.Small,
			kit.InputKey("wallpaper.name"), kit.Label(T(wallpaperText+"name")), kit.Disabled(p.busy)).W(160),
		fairy.Row(
			button("undo", lucide.Undo2, func() { p.step(true) }, p.busy || len(p.previous) == 0),
			button("redo", lucide.Redo2, func() { p.step(false) }, p.busy || len(p.next) == 0),
		).Gap(4),
		p.characterUpdateButton(s),
		fairy.Box().Grow(1),
		kit.Button(T("g.save"), func() {
			preset := p.preset
			p.run(s, func(ctx context.Context) (func(), error) {
				saved, err := host.SavePreset(ctx, preset)
				return func() {
					p.clean, p.preset = saved, saved
					p.preset.Scene.Layers = slices.Clone(saved.Scene.Layers)
					p.upsert(saved)
					s.toasts.Show(kit.ToastSuccess, T(wallpaperText+"saved"), "")
				}, err
			})
		}, kit.Ghost, kit.Small, kit.Disabled(p.busy || strings.TrimSpace(p.preset.Name) == "" || !p.dirty())),
		kit.Button(T(wallpaperText+"cancel"), func() {
			if p.cancel != nil {
				p.cancel()
			}
		}, kit.Ghost, kit.Small, kit.Disabled(p.cancel == nil)),
		kit.Button(T(wallpaperText+"apply"), func() { p.apply(s) }, kit.Default, kit.Small,
			kit.Disabled(p.busy || host.Busy() || !p.validTarget())),
	).Align(fairy.Center).Gap(12).Wrap()
}

func (p *liveWallpaperTool) characterUpdateButton(s *Shell) *fairy.El {
	if progress := p.characterUpdate; progress != nil {
		label := T(wallpaperText+"character_updating", "current", progress.completed, "total", progress.total)
		return kit.LatticeLoader(kit.LatticeLoaderProps{
			ID:       "wallpaper.character-update",
			Status:   kit.LoaderWorking,
			Label:    label,
			Pattern:  kit.LatticeOrbit(),
			Color:    kit.T().Foreground,
			CellSize: 3.5,
			Gap:      1.5,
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
				progress := &wallpaperCharacterProgress{total: len(layers)}
				p.characterUpdate = progress
				p.run(s, func(ctx context.Context) (func(), error) {
					update, err := s.deps.Wallpaper.UpdateCharacterAssets(ctx, scene, func(completed int) {
						fairy.Go(func() { progress.completed = completed })
					})
					return func() {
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
		kit.Disabled(p.busy || len(p.presets) == 0)).Key(key).W(168).Expanded(*open).
		OnClick(func() { *open = !*open })
	if !*open || len(p.presets) == 0 {
		return trigger
	}

	t := kit.T()
	presets := sortedByName(p.presets, func(preset WallpaperPreset) string { return preset.Name }, s.nameCompare())
	list := fairy.Col().Pad(4).W(216).ScrollY().FocusGroup().Role(fairy.RoleMenu)
	deleteLabel := T(wallpaperText + "delete_preset")
	for i, preset := range presets {
		selected := preset.ID == p.preset.ID
		choose := kit.Button("", func() {
			*open = false
			if preset.ID != p.preset.ID {
				p.replaceDraft(s, func() {
					p.run(s, func(ctx context.Context) (func(), error) {
						opened, err := s.deps.Wallpaper.OpenPreset(ctx, preset.ID)
						return func() { p.open(opened) }, err
					})
				})
			}
		}, kit.Ghost, kit.Small).Grow(1).MinW(0).Role(fairy.RoleMenuItem).Label(preset.Name).
			Selected(selected).FocusReturn(key).
			Child(fairy.Text(preset.Name).Grow(1).MinW(0).Ellipsis().TooltipWhenTruncated())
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
	preset.Scene = WallpaperScene{}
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
		}, kit.Ghost, kit.Small, kit.Disabled(!p.validTarget() || p.busy)),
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
	list := fairy.Col().Gap(4).Grow(1).MinH(0).ScrollY()
	for i := len(scene.Layers) - 1; i >= 0; i-- {
		layer := scene.Layers[i]
		icon := lucide.Eye
		if layer.Hidden {
			icon = lucide.EyeOff
		}
		label := T(wallpaperText + "visibility")
		row := fairy.Row(
			kit.Button(layer.Name, func() { p.selected = i }, kit.Ghost, kit.Small).
				Grow(1).MinW(0),
			kit.IconButton(icon, func() {
				p.remember()
				scene.Layers[i].Hidden = !layer.Hidden
			}, kit.Small, kit.Tooltip(label), kit.Disabled(p.busy)).Label(label),
		).Gap(4).Align(fairy.Center).Radius(t.Radius)
		if p.selected == i {
			row.Fill(t.Muted)
		}
		list.Child(row)
	}
	menu := fairy.Row().Gap(4)
	var placement *fairy.El
	i := p.selected
	if i >= 0 && i < len(scene.Layers) {
		button := func(icon *svg.Vector, label string, action func(), disabled bool) *fairy.El {
			return kit.IconButton(icon, action, kit.Small, kit.Tooltip(label), kit.Disabled(disabled || p.busy)).
				Label(label)
		}
		move := func(to int) {
			p.remember()
			scene.Layers[i], scene.Layers[to] = scene.Layers[to], scene.Layers[i]
			p.selected = to
		}
		menu.Child(
			button(lucide.Settings2, T(wallpaperText+"edit"), func() { p.editLayer(s, i, "") }, false),
			button(lucide.ArrowLeftRight, T(wallpaperText+"replace_mod"), func() { p.openModSource(true, i) }, false),
			button(lucide.ChevronUp, T(wallpaperText+"up"), func() { move(i + 1) }, i == len(scene.Layers)-1),
			button(lucide.ChevronDown, T(wallpaperText+"down"), func() { move(i - 1) }, i == 0),
			button(lucide.Copy, T(wallpaperText+"duplicate"), func() {
				p.remember()
				scene.Layers = slices.Insert(scene.Layers, i+1, scene.Layers[i])
				p.selected = i + 1
			}, len(scene.Layers) >= maxWallpaperLayers),
			button(lucide.Trash2, T("g.delete"), func() {
				p.remember()
				scene.Layers = slices.Delete(scene.Layers, i, i+1)
				p.selected = min(i, len(scene.Layers)-1)
			}, false),
		)
		if bounds := p.layerModelBounds(i); bounds.valid() {
			layer := scene.Layers[i]
			value := strconv.FormatFloat(100*layer.Scale*bounds.height(), 'f', 1, 64)
			if p.heightDraft != nil {
				value = *p.heightDraft
			}
			label := T(wallpaperText + "model_height")
			commit := func() {
				if p.heightDraft == nil {
					return
				}
				next, err := strconv.ParseFloat(strings.TrimSpace(*p.heightDraft), 64)
				p.heightDraft = nil
				if err != nil || !(next > 0 && next < math.Inf(1)) || i >= len(scene.Layers) {
					return
				}
				current := scene.Layers[i]
				aspect := float64(scene.Size.X) / float64(scene.Size.Y)
				updated := bounds.resize(current, aspect, next/100)
				if updated.Scale != current.Scale {
					p.remember()
					updated.ModelBounds = bounds
					scene.Layers[i] = updated
				}
			}
			placement = fairy.Col(fairy.Text(label).FontSize(12).Color(t.MutedForeground),
				kit.TextField(value, func(text string) { p.heightDraft = &text }, kit.Small,
					kit.Label(label), kit.Disabled(p.busy), kit.InputKey("wallpaper.model.height."+strconv.Itoa(i))).
					OnBlur(commit).OnSubmit(func(string) { commit() }),
			).Gap(4)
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
	}, kit.Small, kit.Label(T(wallpaperText+"background")), kit.Disabled(p.busy))).Gap(4)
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
				p.previous = append(p.previous, *p.drag)
				p.next, p.drag = nil, nil
			}
		}, kit.Small, kit.Label(T(wallpaperText+"color")), kit.Disabled(p.busy)))
	case "image":
		control.Child(kit.Button(T(wallpaperText+"image"), func() { p.pickBackground(s) },
			kit.Ghost, kit.Small, kit.Disabled(p.busy)))
	}
	return fairy.Col(
		fairy.Row(fairy.Text(T(wallpaperText+"layers")).SemiBold().Grow(1),
			kit.IconButton(lucide.Plus, func() { p.openModSource(false, 0) }, kit.Small,
				kit.Tooltip(T(wallpaperText+"add")), kit.Disabled(p.busy || len(scene.Layers) >= maxWallpaperLayers)).
				Label(T(wallpaperText+"add")),
		).Align(fairy.Center),
		list, menu, placement, control,
	).W(246).MinW(180).HFull().Gap(8)
}

func (p *liveWallpaperTool) layerModelBounds(i int) wallpaperModelBounds {
	if i < 0 || i >= len(p.viewers) {
		return wallpaperModelBounds{}
	}
	viewer := p.viewers[i]
	if viewer == nil || !viewer.wallpaperReady {
		return wallpaperModelBounds{}
	}
	if bounds := p.preset.Scene.Layers[i].ModelBounds; bounds.valid() {
		return bounds
	}
	if viewer.wallpaperBounds == nil {
		camera, ok := viewer.wallpaper.Camera.orbit()
		if !ok {
			camera = viewer.camera
		}
		size := p.preset.Scene.Size
		if bounds, ready := viewer.measureWallpaperModel(float64(size.X)/float64(size.Y), camera); ready {
			viewer.wallpaperBounds = &bounds
		}
	}
	if viewer.wallpaperBounds != nil {
		return *viewer.wallpaperBounds
	}
	return wallpaperModelBounds{}
}

func (p *liveWallpaperTool) resizeHoveredLayer(e fairy.WheelEvent) bool {
	if p.busy || p.drag != nil || e.DY == 0 {
		return false
	}
	scene := &p.preset.Scene
	notches := float64(e.DY)
	if e.Mods&keyboard.ModShift != 0 {
		notches *= fineZoomScale
	}
	for i := len(scene.Layers) - 1; i >= 0; i-- {
		layer := scene.Layers[i]
		if layer.Hidden {
			continue
		}
		bounds := p.layerModelBounds(i)
		if !bounds.valid() {
			continue
		}
		x, y, w, h := bounds.viewportRect(layer, e.W, e.H)
		if e.LocalX < x || e.LocalY < y || e.LocalX >= x+w || e.LocalY >= y+h {
			continue
		}
		height := layer.Scale * bounds.height() * math.Pow(1.1, -notches)
		updated := bounds.resize(layer, float64(e.W)/float64(e.H), height)
		if updated.Scale == layer.Scale {
			return false
		}
		p.remember()
		updated.ModelBounds = bounds
		scene.Layers[i] = updated
		return true
	}
	return false
}

func (p *liveWallpaperTool) canvasControls(t *kit.Theme, w, h float32) *fairy.El {
	el := fairy.Box().Left(0).Top(0).WFull().HFull().OnWheel(p.resizeHoveredLayer)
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

	i := p.selected
	if p.busy {
		return el
	}
	bounds := p.layerModelBounds(i)
	if !bounds.valid() {
		return el
	}
	layer := &p.preset.Scene.Layers[i]
	x, y, lw, lh := bounds.viewportRect(*layer, w, h)
	drag := func(resize bool) func(fairy.DragEvent) bool {
		return func(e fairy.DragEvent) bool {
			if e.Phase == fairy.DragStart {
				before := p.preset.Scene
				before.Layers = slices.Clone(before.Layers)
				p.drag = &before
			}
			if p.drag == nil {
				return false
			}
			original := p.drag.Layers[i]
			if resize {
				originalHeight := float64(h) * original.Scale * bounds.height()
				originalWidth := float64(h) * original.Scale * (bounds[2] - bounds[0])
				delta := (float64(e.DX)*originalWidth + float64(e.DY)*originalHeight) /
					(originalWidth*originalWidth + originalHeight*originalHeight)
				*layer = bounds.resize(original, float64(w)/float64(h), (1+2*delta)*originalHeight/float64(h))
			} else {
				layer.Center = [2]float64{
					max(-4, min(4, original.Center[0]+float64(e.DX/w))),
					max(-4, min(4, original.Center[1]+float64(e.DY/h))),
				}
			}
			if e.Phase == fairy.DragEnd {
				if e.Canceled {
					*layer = original
				} else if original.Scale != layer.Scale || original.Center != layer.Center {
					layer.ModelBounds = bounds
					p.previous = append(p.previous, *p.drag)
					p.next = nil
				}
				p.drag = nil
			}
			return true
		}
	}
	el.Child(
		fairy.Box().Key("wallpaper.move").Left(x).Top(y).Size(lw, lh).Border(1, t.Ring).
			Cursor(fairy.CursorMove).OnDrag(drag(false)),
		fairy.Box().Key("wallpaper.resize").Left(x+lw-6).Top(y+lh-6).Size(12, 12).Radius(2).
			Fill(t.Ring).OnDrag(drag(true)),
	)
	return el
}

func (p *liveWallpaperTool) pickModFolder(s *Shell, replace bool, index int) {
	p.run(s, func(ctx context.Context) (func(), error) {
		result, err := s.deps.Dialog.SelectDirectory("wallpaper-mod")
		if err != nil || result.Canceled {
			return nil, err
		}
		return func() {
			if s.router.Current() == RouteTools && s.tools.active == toolWallpaper {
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
	if p.editor != nil || p.busy || len(paths) == 0 {
		return
	}
	if len(paths) > maxWallpaperLayers-len(p.preset.Scene.Layers) {
		p.report(s, errors.New(T(wallpaperText+"pick_limit", "limit", maxWallpaperLayers)))
		return
	}
	p.layerBatch = &wallpaperLayerBatch{paths: paths, layers: make([]WallpaperLayer, 0, len(paths))}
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
	if index >= 0 {
		layer := p.preset.Scene.Layers[index]
		p.editor = s.NewWallpaperViewer(layer.View, nil)
		p.editor.toasts = &s.toasts
	} else {
		p.editor = s.NewModelViewer(path)
	}
	v := p.editor
	v.editingWallpaper = true
	v.motionSuppressed = p.layerBatch != nil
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
		}
	}
	v.commitWallpaperEdit = func() {
		v.stopPreview()
		v.syncFieldOfView()
		v.syncSelectedShot()
		name := v.scene.transport.Name
		view := v.wallpaperSnapshot("")
		var bounds wallpaperModelBounds
		if v.maker != nil && len(v.maker.draft.Shots) > 0 {
			view = v.sequenceWallpaper(v.maker.draft, "")
		} else if (p.layerBatch == nil || !p.layerBatch.replace) && v.originalCancel == nil && !v.scene.waiting {
			bounds, _ = v.measureWallpaperModel(v.wallpaperAspect, v.camera)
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
					p.selected = batch.replaceIndex
					p.heightDraft = nil
					if resetTracks > 0 {
						s.toasts.Show(
							kit.ToastWarning,
							T(wallpaperText+"replace_mod_done"),
							T(wallpaperText+"character_update_reset", "count", resetTracks),
						)
					}
				}
			} else {
				layer := newWallpaperLayer(name, view, bounds, v.wallpaperAspect)
				batch.layers = append(batch.layers, layer)
				if next := len(batch.layers); next < len(batch.paths) {
					v.Close()
					p.editor = nil
					p.editLayer(s, -1, batch.paths[next])
					return
				}
				p.remember()
				p.preset.Scene.Layers = append(p.preset.Scene.Layers, batch.layers...)
				p.selected = len(p.preset.Scene.Layers) - 1
			}
		} else {
			layer := p.preset.Scene.Layers[index]
			if !reflect.DeepEqual(layer.View, view) {
				layer.ModelBounds = bounds
			}
			if name != "" {
				layer.Name = name
			}
			layer.View = view
			p.remember()
			p.preset.Scene.Layers[index] = layer
			p.selected = index
		}
		p.closeEditor()
	}
}

func (p *liveWallpaperTool) closeEditor() {
	p.layerBatch = nil
	if p.editor != nil {
		p.editor.Close()
		p.editor = nil
	}
}

func (p *liveWallpaperTool) layerDialog(cx *fairy.Cx) {
	v := p.editor
	if v == nil {
		return
	}
	if batch := p.layerBatch; batch != nil {
		if v.scene != nil {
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
		kit.ShowDialog(cx, kit.DialogProps{
			Title: title,
			Body: kit.LatticeLoader(kit.LatticeLoaderProps{
				ID:       "wallpaper.layer.loading",
				Status:   kit.LoaderWorking,
				Label:    progress,
				Pattern:  kit.LatticeOrbit(),
				Color:    kit.T().Foreground,
				CellSize: 4,
				Gap:      2,
				FontSize: 14,
			}),
			Actions: []*fairy.El{kit.Button(T("g.cancel"), p.closeEditor, kit.Ghost)},
			OnClose: p.closeEditor,
			Key:     "wallpaper.layer.loading",
		})
		return
	}

	t := kit.T()
	closeEditor := func() {
		if v.ConfirmClose(p.closeEditor) {
			p.closeEditor()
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
			p.remember()
			p.preset.Scene.Background, p.preset.Scene.ImageAsset, p.preset.Scene.Image = "image", "", img
		}, err
	})
}

func (p *liveWallpaperTool) importPreset(s *Shell, filename string) {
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
			p.open(preset)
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
