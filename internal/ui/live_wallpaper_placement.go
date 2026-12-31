package ui

import (
	"errors"
	"math"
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
)

type wallpaperTransformMode uint8

const (
	wallpaperTranslate wallpaperTransformMode = iota
	wallpaperRotate
	wallpaperScale
)

type wallpaperAxisDrag struct {
	axis           int
	dx, dy, length float64
}

type wallpaperAlignment uint8

const (
	wallpaperAlignFloor wallpaperAlignment = iota
	wallpaperAlignHorizontal
	wallpaperAlignBottom
	wallpaperAlignDepth
	wallpaperAlignLeft
	wallpaperAlignRight
)

type wallpaperGroupAlignment struct {
	depth, spacing bool
}

var errWallpaperSpacingDoesNotFit = errors.New("even spacing does not fit in the wallpaper viewport")

func (p *liveWallpaperTool) canApply() bool {
	return !p.preset.Scene.NeedsConversion() && (p.preset.ID == "" || !p.clean.Scene.NeedsConversion())
}

func (p *liveWallpaperTool) convertScene() {
	if !p.preset.Scene.NeedsConversion() {
		return
	}
	p.remember()
	p.preset.Scene = convertWallpaperScene(p.preset.Scene)
}

func (p *liveWallpaperTool) cancelConversion(s *Shell) {
	restore := func() { p.open(p.clean) }
	if p.preset.Name == p.clean.Name && reflect.DeepEqual(p.preset.Scene, convertWallpaperScene(p.clean.Scene)) {
		restore()
		return
	}
	s.Confirm(Confirmation{
		Title:       T(wallpaperText + "cancel_conversion"),
		Description: T(wallpaperText + "cancel_conversion_detail"),
		Danger:      true,
		OnResult: func(confirmed bool) {
			if confirmed {
				restore()
			}
		},
	})
}

func convertWallpaperScene(scene WallpaperScene) WallpaperScene {
	camera, _ := newWallpaperSceneCamera().orbit()
	for _, layer := range scene.Layers {
		if source, ok := layer.View.Camera.orbit(); !layer.Hidden && ok &&
			validWallpaperPosition(source.center) && source.radius > 0 && source.radius <= 1e6 {
			delta := vec3{source.radius, source.radius, source.radius}
			camera = frameOrbit(source.center.sub(delta), source.center.add(delta))
			break
		}
	}
	snapshot := cameraSnapshot(camera)
	scene.Camera = &snapshot
	scene.Layers = slices.Clone(scene.Layers)
	aspect := float64(scene.Size.X) / float64(scene.Size.Y)
	right, up, _ := camera.basis()
	height := 2 * camera.distance * math.Tan(camera.lens()/2)
	for i, layer := range scene.Layers {
		x, y := layer.Center[0], layer.Center[1]
		if layer.ModelBounds.valid() {
			offset := layer.ModelBounds.center(aspect)
			x, y = x+offset[0]*layer.Scale, y+offset[1]*layer.Scale
		}
		center := vec3(layer.View.Camera.Center)
		if !validWallpaperPosition(center) {
			center = vec3{}
		}
		horizontal := (x - 0.5) * aspect * height
		vertical := (0.5 - y) * height
		positionX := camera.target[0] + right[0]*horizontal + up[0]*vertical - center[0]
		layer.Position = vec3{min(max(positionX, -1e7), 1e7), 0, 0}
		layer.Rotation, layer.Scale = vec3{}, 1
		layer.Center, layer.ModelBounds = [2]float64{}, wallpaperModelBounds{}
		scene.Layers[i] = layer
	}
	return scene
}

func (p *liveWallpaperTool) sceneBounds() (vec3, vec3) {
	lo := vec3{math.Inf(1), math.Inf(1), math.Inf(1)}
	hi := vec3{math.Inf(-1), math.Inf(-1), math.Inf(-1)}
	for i, layer := range p.preset.Scene.Layers {
		if layer.Hidden {
			continue
		}
		if i < len(p.viewers) && p.viewers[i] != nil && p.viewers[i].scene != nil {
			viewer := p.viewers[i]
			minimum, maximum := viewer.modelBounds(nil, layer.placement().mul(viewer.world()))
			extendBounds(&lo, &hi, minimum, maximum, identity4())
		} else {
			center := vec3(layer.View.Camera.Center)
			radius := layer.View.Camera.Radius
			if !validWallpaperPosition(center) || !(radius > 0 && radius < 1e6) {
				center, radius = vec3{}, 0.5
			}
			delta := vec3{radius, radius, radius}
			extendBounds(&lo, &hi, center.sub(delta), center.add(delta), layer.placement())
		}
	}
	return lo, hi
}

func (p *liveWallpaperTool) frameScene(lo, hi vec3) orbitCamera {
	camera := frameOrbit(lo, hi)
	camera.distance = max(camera.distance, p.frameDistance(camera, lo, hi))
	return camera
}

func (p *liveWallpaperTool) frameDistance(camera orbitCamera, lo, hi vec3) float64 {
	size := p.preset.Scene.Size
	vertical := math.Tan(camera.lens()/2) * 0.9
	horizontal := vertical * float64(size.X) / float64(size.Y)
	right, up, back := camera.basis()
	distance := 0.0
	for corner := range 8 {
		point := lo
		for axis := range point {
			if corner&(1<<axis) != 0 {
				point[axis] = hi[axis]
			}
		}
		offset := point.sub(camera.target)
		depth := max(math.Abs(offset.dot(right))/horizontal, math.Abs(offset.dot(up))/vertical, 0.01)
		distance = max(distance, offset.dot(back)+depth)
	}
	return distance
}

func (p *liveWallpaperTool) frameCurrentScene() {
	if p.busy || p.drag != nil || p.preset.Scene.NeedsConversion() {
		return
	}
	lo, hi := p.sceneBounds()
	if lo[0] > hi[0] {
		return
	}
	p.stopCameraPreview()
	camera := p.frameScene(lo, hi)
	if cameraSnapshot(camera) != *p.selectedSceneCamera() {
		p.remember()
		p.setSceneCamera(camera)
	}
}

func (p *liveWallpaperTool) sceneTools() *fairy.El {
	if p.preset.Scene.NeedsConversion() {
		return nil
	}
	t := kit.T()
	row := fairy.Row().Gap(4)
	for mode, tool := range [...]struct {
		label, shortcut string
		icon            *svg.Vector
	}{
		{"move_model", "W", lucide.Move},
		{"rotate_model", "E", lucide.RotateCw},
		{"scale_model", "R", lucide.Scaling},
	} {
		label := T(wallpaperText + tool.label)
		active := p.transformMode == wallpaperTransformMode(mode)
		button := kit.IconButton(tool.icon, func() { p.transformMode = wallpaperTransformMode(mode) }, kit.Small,
			kit.Tooltip(label+" ("+tool.shortcut+")"), kit.Disabled(p.busy || p.drag != nil)).
			Label(label).Selected(active)
		if active {
			button.Fill(t.Accent).Color(t.AccentForeground).HoverFill(t.Accent).HoverColor(t.AccentForeground)
		}
		row.Child(button)
	}
	return row
}

const maxWallpaperRotation = 3600

func (p *liveWallpaperTool) sceneKey(s *Shell, k keyboard.KeyEvent) bool {
	if p.editor != nil || p.modSourceOpen || p.cameraMenuOpen {
		return false
	}
	if k.Is(keyboard.KeyEscape, 0) && !p.canvas.cameraPreviewStarted.IsZero() {
		p.stopCameraPreview()
		return true
	}
	if p.busy || p.drag != nil || k.Repeat {
		return false
	}
	switch {
	case k.Is('S', keyboard.ModCtrl):
		p.savePreset(s)
	case k.Is(keyboard.KeyZ, keyboard.ModCtrl):
		p.step(true)
	case k.Is(keyboard.KeyY, keyboard.ModCtrl), k.Is(keyboard.KeyZ, keyboard.ModCtrl|keyboard.ModShift):
		p.step(false)
	case p.preset.Scene.NeedsConversion():
		return false
	case k.Is(keyboard.KeyDelete, 0) && len(p.selection) > 0:
		p.deleteSelectedModels()
	case k.Is('W', 0):
		p.transformMode = wallpaperTranslate
	case k.Is('E', 0):
		p.transformMode = wallpaperRotate
	case k.Is('R', 0):
		p.transformMode = wallpaperScale
	case k.Is('F', 0):
		p.frameCurrentScene()
	default:
		return false
	}
	return true
}

func (p *liveWallpaperTool) selectModel(index int, toggle bool) {
	if !toggle {
		p.selection = p.selection[:0]
	}
	if index < 0 || index >= len(p.preset.Scene.Layers) {
		return
	}
	if at := slices.Index(p.selection, index); at >= 0 {
		p.selection = slices.Delete(p.selection, at, at+1)
	} else {
		p.selection = append(p.selection, index)
	}
}

func (p *liveWallpaperTool) activeModel() int {
	if len(p.selection) == 0 {
		return -1
	}
	return p.selection[len(p.selection)-1]
}

func (p *liveWallpaperTool) alignmentMenu(s *Shell, index int) *fairy.El {
	label := T(wallpaperText + "align_model")
	if len(p.selection) > 1 {
		var reason, spacingReason string
		switch {
		case slices.ContainsFunc(p.selection, func(i int) bool { return p.preset.Scene.Layers[i].Hidden }):
			reason = T(wallpaperText + "align_show_models")
		case slices.ContainsFunc(p.selection, func(i int) bool { return p.alignmentViewer(i) == nil }):
			reason = T(wallpaperText + "align_load_models")
		}
		switch {
		case len(p.selection) < 3:
			spacingReason = T(wallpaperText + "align_three_models")
		case !p.canvas.cameraPreviewStarted.IsZero():
			spacingReason = T(wallpaperText + "align_stop_preview")
		}
		trigger := kit.IconButton(lucide.AlignHorizontalJustifyCenter, nil, kit.Small, kit.Tooltip(label),
			kit.Disabled(p.busy || p.drag != nil)).Label(label)
		action := func(key string, alignment wallpaperGroupAlignment) kit.MenuItem {
			return kit.MenuItem{
				Label:    T(wallpaperText + key),
				Disabled: reason != "" || alignment.spacing && spacingReason != "",
				OnClick: func() {
					if err := p.alignModels(alignment); err != nil {
						s.toasts.Show(kit.ToastWarning, T(wallpaperText+"spacing_does_not_fit"),
							T(wallpaperText+"spacing_wider_view"))
					}
				},
			}
		}
		items := []kit.MenuItem{
			action("align_group_depth", wallpaperGroupAlignment{depth: true}),
			action("align_group_spacing", wallpaperGroupAlignment{spacing: true}),
			action("align_group_depth_spacing", wallpaperGroupAlignment{depth: true, spacing: true}),
		}
		if reason != "" {
			items = append(items, kit.MenuItem{Label: reason, Heading: true})
		} else if spacingReason != "" {
			items = append(items, kit.MenuItem{Label: spacingReason, Heading: true})
		}
		items = append(
			items,
			kit.MenuItem{Label: T(wallpaperText + "align_group_zero_yz"), OnClick: p.resetSelectedModelYZ},
		)
		return kit.DropdownMenu("wallpaper.align.group", trigger, items, kit.AlignEnd, kit.MaxWidth(360))
	}
	trigger := kit.IconButton(lucide.AlignHorizontalJustifyCenter, nil, kit.Small, kit.Tooltip(label),
		kit.Disabled(p.busy || p.alignmentViewer(index) == nil)).Label(label)
	return kit.DropdownMenuFunc("wallpaper.align."+strconv.Itoa(index), trigger, func() []kit.MenuItem {
		items := []kit.MenuItem{{
			Label:   T(wallpaperText + "align_floor"),
			OnClick: func() { p.alignModel(index, 0, wallpaperAlignFloor) },
		}}
		layers := p.preset.Scene.Layers
		var targets []int
		for other := range layers {
			if other != index && p.alignmentViewer(other) != nil {
				targets = append(targets, other)
			}
		}
		if len(targets) == 0 {
			return items
		}
		targets = sortedByName(targets, func(i int) string { return layers[i].Name }, s.nameCompare())
		items = append(items, kit.MenuItem{Label: T(wallpaperText + "align_reference"), Heading: true})
		for _, other := range targets {
			name := layers[other].Name
			for i, layer := range layers {
				if i != other && layer.Name == name {
					name += " (" + strconv.Itoa(len(layers)-other) + ")"
					break
				}
			}
			action := func(key string, alignment wallpaperAlignment) kit.MenuItem {
				return kit.MenuItem{
					Label:   T(wallpaperText + key),
					OnClick: func() { p.alignModel(index, other, alignment) },
				}
			}
			items = append(items, kit.MenuItem{Label: name, Submenu: []kit.MenuItem{
				action("align_horizontal", wallpaperAlignHorizontal),
				action("align_bottom", wallpaperAlignBottom),
				action("align_depth", wallpaperAlignDepth),
				action("align_left", wallpaperAlignLeft),
				action("align_right", wallpaperAlignRight),
			}})
		}
		return items
	}, kit.MaxWidth(240), kit.MaxHeight(320), kit.AlignEnd)
}

func (p *liveWallpaperTool) alignmentViewer(index int) *ModelViewer {
	layers := p.preset.Scene.Layers
	if index < 0 || index >= len(layers) || index >= len(p.viewers) || layers[index].Hidden {
		return nil
	}
	viewer := p.viewers[index]
	if viewer == nil || !viewer.wallpaperReady || viewer.scene == nil {
		return nil
	}
	return viewer
}

func (p *liveWallpaperTool) alignmentBounds(index int) (vec3, vec3, bool) {
	viewer := p.alignmentViewer(index)
	if viewer == nil {
		return vec3{}, vec3{}, false
	}
	world := p.preset.Scene.Layers[index].placement().mul(viewer.world())
	lo := vec3{math.Inf(1), math.Inf(1), math.Inf(1)}
	hi := vec3{math.Inf(-1), math.Inf(-1), math.Inf(-1)}
	extend := func(mesh *viewerMesh) {
		if len(mesh.positions) == 0 {
			if bounds := mesh.info.Bounds; bounds != nil {
				extendBounds(&lo, &hi, bounds.Min, bounds.Max, world)
			}
			return
		}
		for i := 0; i+2 < len(mesh.positions); i += 3 {
			point := world.point(
				vec3{float64(mesh.positions[i]), float64(mesh.positions[i+1]), float64(mesh.positions[i+2])},
			)
			for axis := range point {
				lo[axis], hi[axis] = min(lo[axis], point[axis]), max(hi[axis], point[axis])
			}
		}
	}
	for _, mesh := range viewer.scene.meshes {
		if mesh.drawn() {
			extend(mesh)
		}
	}
	if original := viewer.scene.original; original != nil {
		for _, part := range original.parts {
			if original.shows(part) {
				extend(part.mesh)
			}
		}
	}
	return lo, hi, lo[0] <= hi[0]
}

func (p *liveWallpaperTool) alignModel(index, reference int, alignment wallpaperAlignment) {
	if p.busy || p.drag != nil || p.preset.Scene.NeedsConversion() {
		return
	}
	minimum, maximum, ok := p.alignmentBounds(index)
	if !ok {
		return
	}
	layer := &p.preset.Scene.Layers[index]
	position := layer.Position
	var lo, hi vec3
	if alignment != wallpaperAlignFloor {
		lo, hi, ok = p.alignmentBounds(reference)
		if !ok || reference == index {
			return
		}
	}
	center := lo.add(hi).sub(minimum).sub(maximum).scale(0.5)
	bottom := lo[1] - minimum[1]
	switch alignment {
	case wallpaperAlignFloor, wallpaperAlignBottom:
		position[1] += bottom
	case wallpaperAlignHorizontal:
		position[0] += center[0]
	case wallpaperAlignDepth:
		position[2] += center[2]
	case wallpaperAlignLeft:
		position = position.add(vec3{lo[0] - maximum[0], bottom, center[2]})
	case wallpaperAlignRight:
		position = position.add(vec3{hi[0] - minimum[0], bottom, center[2]})
	}
	if position != layer.Position && validWallpaperPosition(position) {
		p.remember()
		layer.Position = position
	}
}

func (p *liveWallpaperTool) alignModels(alignment wallpaperGroupAlignment) error {
	if p.busy || p.drag != nil || p.preset.Scene.NeedsConversion() ||
		len(p.selection) < 2 || alignment.spacing && (len(p.selection) < 3 || !p.canvas.cameraPreviewStarted.IsZero()) {
		return nil
	}
	scene := &p.preset.Scene
	layers := scene.Layers
	models := make([]wallpaperGroupModel, 0, len(p.selection))
	for _, index := range p.selection {
		lo, hi, ok := p.alignmentBounds(index)
		if !ok {
			return nil
		}
		models = append(
			models,
			wallpaperGroupModel{index: index, minimum: lo, maximum: hi, position: layers[index].Position},
		)
	}
	if alignment.depth {
		active := models[len(models)-1]
		depth := (active.minimum[2] + active.maximum[2]) / 2
		for i := range models[:len(models)-1] {
			model := &models[i]
			delta := depth - (model.minimum[2]+model.maximum[2])/2
			model.position[2] += delta
			model.minimum[2] += delta
			model.maximum[2] += delta
		}
	}
	if alignment.spacing {
		camera, ok := p.selectedSceneCamera().orbit()
		aspect := float64(scene.Size.X) / float64(scene.Size.Y)
		if !ok || !spaceWallpaperModels(models, camera, aspect) {
			return errWallpaperSpacingDoesNotFit
		}
	}
	changed := false
	for _, model := range models {
		if !validWallpaperPosition(model.position) {
			return nil
		}
		changed = changed || model.position != layers[model.index].Position
	}
	if changed {
		p.remember()
		for _, model := range models {
			layers[model.index].Position = model.position
		}
	}
	return nil
}

func (p *liveWallpaperTool) resetSelectedModelYZ() {
	if len(p.selection) < 2 || p.busy || p.drag != nil || p.preset.Scene.NeedsConversion() {
		return
	}
	layers := p.preset.Scene.Layers
	changed := slices.ContainsFunc(p.selection, func(i int) bool {
		return layers[i].Position[1] != 0 || layers[i].Position[2] != 0
	})
	if !changed {
		return
	}
	p.remember()
	for _, i := range p.selection {
		layers[i].Position[1], layers[i].Position[2] = 0, 0
	}
}

func showWallpaperNumberRange(s *Shell, name string, lo, hi float64) {
	s.toasts.Show(kit.ToastWarning, T(wallpaperText+"invalid_number", "field", name),
		T(wallpaperText+"number_range", "min", strconv.FormatFloat(lo, 'f', -1, 64),
			"max", strconv.FormatFloat(hi, 'f', -1, 64)))
}

func (p *liveWallpaperTool) transformFields(s *Shell, index int) *fairy.El {
	scene := &p.preset.Scene
	layer := scene.Layers[index]
	t := kit.T()
	field := func(id, name string, value, lo, hi float64, change func(*WallpaperLayer, float64)) *fairy.El {
		key := "wallpaper.transform." + strconv.Itoa(index) + "." + id
		draft := fairy.Local[*string](key)
		display := strconv.FormatFloat(value, 'f', 3, 64)
		display = strings.TrimRight(strings.TrimRight(display, "0"), ".")
		if display == "-0" {
			display = "0"
		}
		text := display
		if *draft != nil {
			text = **draft
		}
		commit := func() bool {
			if *draft == nil {
				return true
			}
			input := strings.TrimSpace(**draft)
			*draft = nil
			if p.busy || p.drag != nil || scene.NeedsConversion() || index >= len(scene.Layers) {
				return false
			}
			if input == display {
				return true
			}
			next, err := strconv.ParseFloat(input, 64)
			if err != nil || !(next >= lo && next <= hi) {
				showWallpaperNumberRange(s, name, lo, hi)
				return false
			}
			if next != value {
				p.remember()
				change(&scene.Layers[index], next)
			}
			return true
		}
		return kit.TextField(text, func(text string) { *draft = &text }, kit.Small, kit.InputKey(key), kit.Label(name),
			kit.Disabled(p.busy || p.drag != nil)).OnBlur(func() { commit() }).OnSubmit(func(string) { commit() }).
			OnKey(func(k keyboard.KeyEvent) bool {
				// Let a valid edit reach the window's save shortcut.
				return k.Is('S', keyboard.ModCtrl) && !k.Repeat && !commit()
			}).
			Grow(1).MinW(0)
	}
	position, rotation := T(wallpaperText+"position"), T(wallpaperText+"rotation")
	fields := fairy.Col(fairy.Row(
		fairy.Box().W(12),
		fairy.Text(position).FontSize(12).Grow(1).MinW(0),
		fairy.Text(rotation+" (°)").FontSize(12).Grow(1).MinW(0),
	).Gap(4)).Gap(4)
	for axis, unit := range [...]string{"X", "Y", "Z"} {
		fields.Child(fairy.Row(
			fairy.Text(unit).FontSize(11).Color(t.MutedForeground).W(12),
			field(
				"position."+unit,
				position+" "+unit,
				layer.Position[axis],
				-maxWallpaperPosition,
				maxWallpaperPosition,
				func(l *WallpaperLayer, n float64) { l.Position[axis] = n },
			),
			field(
				"rotation."+unit,
				rotation+" "+unit+" (°)",
				layer.Rotation[axis],
				-maxWallpaperRotation,
				maxWallpaperRotation,
				func(l *WallpaperLayer, n float64) { l.Rotation[axis] = n },
			),
		).Gap(4).Align(fairy.Center))
	}
	scale, reset := T(wallpaperText+"scale_model"), T(wallpaperText+"reset_transform")
	fields.Child(fairy.Row(
		fairy.Text(scale).FontSize(12),
		field("scale", scale, layer.Scale, minWallpaperLayerScale, maxWallpaperLayerScale,
			func(l *WallpaperLayer, n float64) { l.Scale = n }),
		kit.IconButton(lucide.RotateCcw, func() {
			p.remember()
			layer := &scene.Layers[index]
			layer.Position, layer.Rotation, layer.Scale = vec3{}, vec3{}, 1
		}, kit.Small, kit.Tooltip(reset), kit.Disabled(p.busy || p.drag != nil ||
			layer.Position == (vec3{}) && layer.Rotation == (vec3{}) && layer.Scale == 1)).Label(reset),
	).Gap(4).Align(fairy.Center))
	return fields
}

func (p *liveWallpaperTool) finishSceneDrag(e fairy.DragEvent) {
	if e.Phase != fairy.DragEnd {
		return
	}
	before := *p.drag
	p.drag = nil
	p.axisDrag = wallpaperAxisDrag{}
	if e.Canceled {
		p.preset.Scene = before
		return
	}
	after := p.preset.Scene
	if reflect.DeepEqual(before, after) {
		return
	}
	p.rememberScene(before)
}

func (p *liveWallpaperTool) sceneInput(el *fairy.El, w, h float32) {
	current := p.selectedSceneCamera()
	if current == nil || p.busy || !p.canvas.cameraPreviewStarted.IsZero() {
		return
	}
	camera, _ := current.orbit()
	el.DragButtons(cameraDragButtons).
		OnPointerDown(func(e fairy.PointerEvent) {
			if e.Button == 0 {
				p.scenePress = e
			}
		}).
		OnClick(func() { p.selectSceneModel(camera, p.scenePress) }).
		OnDrag(p.dragSceneCamera).
		OnWheel(func(e fairy.WheelEvent) bool { return p.zoomSceneCamera(e, time.Now()) })
	if len(p.selection) > 1 {
		el.Child(p.sceneSelectionMarkers(camera, w, h))
	} else {
		el.Child(p.sceneHandles(camera, w, h))
	}
}

func (p *liveWallpaperTool) dragSceneCamera(e fairy.DragEvent) bool {
	if e.Phase == fairy.DragStart {
		p.lastCameraZoom = time.Time{}
		before := p.preset.Scene
		p.drag = &before
		p.dragPanning = cameraDragPans(e)
	}
	if p.drag == nil || p.drag.Camera == nil {
		return false
	}
	if !e.Canceled {
		camera, _ := p.drag.cameraAtIndex(p.cameraShot).orbit()
		dx, dy, height := float64(e.DX), float64(e.DY), float64(e.H)
		if p.dragPanning {
			camera.pan(dx, dy, height)
		} else {
			var motion cameraMotion
			motion.rotate(dx, dy, height)
			motion.stepDrag(&camera, 1)
			camera.yaw = math.Remainder(camera.yaw, 2*math.Pi)
		}
		p.setSceneCamera(camera)
	}
	p.finishSceneDrag(e)
	return true
}

func (p *liveWallpaperTool) zoomSceneCamera(e fairy.WheelEvent, now time.Time) bool {
	if e.DY == 0 || p.drag != nil {
		return false
	}
	camera, _ := p.selectedSceneCamera().orbit()
	var motion cameraMotion
	motion.zoom(camera, cameraWheelNotches(e))
	if motion.distance == camera.distance {
		return true
	}
	camera.distance = motion.distance
	if !validWallpaperSceneCamera(cameraSnapshot(camera)) {
		return true
	}
	if p.lastCameraZoom.IsZero() || now.Sub(p.lastCameraZoom) > 400*time.Millisecond {
		p.remember()
	}
	p.lastCameraZoom = now
	p.setSceneCamera(camera)
	return true
}

func (p *liveWallpaperTool) selectSceneModel(camera orbitCamera, e fairy.PointerEvent) {
	origin, direction := camera.ray(float64(e.LocalX), float64(e.LocalY), float64(e.W), float64(e.H))
	nearest := math.Inf(1)
	index := -1
	for i, viewer := range p.viewers {
		layer := p.preset.Scene.Layers[i]
		if viewer == nil || !viewer.wallpaperReady || viewer.scene == nil || layer.Hidden {
			continue
		}
		inverse := layer.placement().mul(viewer.world()).inverseAffine()
		hit, ok := hitScene(viewer.scene, inverse.point(origin), inverse.direction(direction))
		if ok && hit.distance < nearest {
			nearest, index = hit.distance, i
		}
	}
	p.selectModel(index, e.Mods&keyboard.ModCtrl != 0)
}

func wallpaperViewPoint(point vec3, focal float64, w, h float32) fairy.Point {
	return fairy.Point{X: w/2 + float32(point[0]*focal/-point[2]), Y: h/2 - float32(point[1]*focal/-point[2])}
}

func (p *liveWallpaperTool) sceneSelectionMarkers(camera orbitCamera, w, h float32) *fairy.El {
	t := kit.T()
	view := camera.view()
	focal := float64(h) / (2 * math.Tan(camera.lens()/2))
	markers := fairy.Box().Absolute().Inset(0).PassThrough().Role(fairy.RoleHidden)
	for _, i := range p.selection {
		layer := p.preset.Scene.Layers[i]
		if layer.Hidden {
			continue
		}
		point := view.point(layer.placement().point(vec3(layer.View.Camera.Center)))
		if point[2] >= -1e-5 {
			continue
		}
		at := wallpaperViewPoint(point, focal, w, h)
		if at.X < 0 || at.X > w || at.Y < 0 || at.Y > h {
			continue
		}
		fill, foreground := t.Popover, t.PopoverForeground
		icon := lucide.Check
		if i == p.activeModel() {
			fill, foreground = t.Accent, t.AccentForeground
			icon = lucide.Focus
		}
		const width = 136
		markers.Child(t.Surface(fairy.Row(
			fairy.Icon(icon).Size(13, 13).Shrink(0),
			fairy.Text(layer.Name).FontSize(12).Ellipsis().MinW(0),
		).Gap(4).Align(fairy.Center).Justify(fairy.JustifyCenter).PadEdges(2, 6, 2, 6), fill).
			Left(min(max(at.X-width/2, 0), max(0, w-width))).Top(max(0, at.Y-20)).W(min(w, width)).
			Radius(t.Radius).Color(foreground).Ring(1, foreground.Alpha(0.25)).PassThrough())
	}
	return markers
}

func (p *liveWallpaperTool) sceneHandles(camera orbitCamera, w, h float32) *fairy.El {
	i := p.activeModel()
	if i < 0 || p.preset.Scene.Layers[i].Hidden {
		return nil
	}
	view := camera.view()
	pivot := view.point(p.preset.Scene.Layers[i].Position)
	if pivot[2] >= -1e-5 {
		if p.axisDrag.axis == 0 {
			return nil
		}
		pivot = view.point(p.drag.Layers[i].Position)
	}
	focal := float64(h) / (2 * math.Tan(camera.lens()/2))
	start := wallpaperViewPoint(pivot, focal, w, h)
	const (
		reach          = 54
		rotationRadius = 44
		rotationSweep  = 1.25
	)
	length := -pivot[2] * reach / focal
	mode := p.transformMode
	t := kit.T()
	el := fairy.Box().Absolute().Inset(0).PassThrough()
	for axis, name := range [...]string{"X", "Y", "Z"} {
		color := [...]fairy.Color{fairy.Hex(0xf36c73), fairy.Hex(0x7ad58e), fairy.Hex(0x78aaff)}[axis]
		foreground := fairy.Hex(0x151619)
		var end fairy.Point
		var dx, dy, pixels, arcStart float64
		var radius float32 = 4
		var content *fairy.El
		label := name
		switch mode {
		case wallpaperTranslate:
			offset := vec3{}
			offset[axis] = length
			tip := pivot.add(view.direction(offset))
			if tip[2] < -1e-5 {
				end = wallpaperViewPoint(tip, focal, w, h)
				dx, dy = float64(end.X-start.X), float64(end.Y-start.Y)
				pixels = math.Hypot(dx, dy)
			}
			if pixels < 12 {
				if p.axisDrag.axis != axis+1 {
					continue
				}
				end = start
			}
			content = fairy.Text(name).FontSize(11).SemiBold()
			label = T(wallpaperText+"move_model") + " " + name
		case wallpaperRotate:
			arcStart = 2*math.Pi*float64(axis)/3 - 1.6
			angle := arcStart + rotationSweep
			end = fairy.Point{X: start.X + rotationRadius*float32(math.Sin(angle)),
				Y: start.Y - rotationRadius*float32(math.Cos(angle))}
			dx, dy, pixels = rotationRadius*math.Cos(angle), rotationRadius*math.Sin(angle), rotationRadius
			content = fairy.Text(name).FontSize(11).SemiBold()
			radius = 10
			label = T(wallpaperText+"rotate_model") + " " + name
		case wallpaperScale:
			end = fairy.Point{X: start.X + reach*0.707, Y: start.Y - reach*0.707}
			dx, dy, pixels = float64(end.X-start.X), float64(end.Y-start.Y), reach
			color, foreground = t.Accent, t.AccentForeground
			content = fairy.Icon(lucide.Scaling).Size(14, 14)
			name, label = "scale", T(wallpaperText+"scale_model")
		}
		width := float32(2)
		if p.axisDrag.axis == axis+1 {
			width = 4
		} else if p.axisDrag.axis != 0 {
			color = color.Alpha(0.5)
		}
		el.Child(fairy.Canvas(func(painter *fairy.Painter) {
			if mode == wallpaperRotate {
				painter.Arc(start.X, start.Y, rotationRadius, float32(arcStart), rotationSweep, width, color)
			} else {
				painter.Line(start.X, start.Y, end.X, end.Y, width, color)
			}
			if mode != wallpaperScale && pixels >= 12 {
				x, y := float32(dx/pixels), float32(dy/pixels)
				tipX, tipY := end.X-12*x, end.Y-12*y
				painter.Line(tipX, tipY, tipX-7*x+4*y, tipY-7*y-4*x, width, color)
				painter.Line(tipX, tipY, tipX-7*x-4*y, tipY-7*y+4*x, width, color)
			}
		}).Absolute().Inset(0).PassThrough())
		handle := fairy.Box(content).Center().Key("wallpaper.axis."+name).Left(end.X-10).Top(end.Y-10).
			Size(20, 20).Radius(radius).Fill(color).Color(foreground).Label(label).Tooltip(label).
			Cursor(fairy.CursorMove).OnPointerDown(func(fairy.PointerEvent) {}).OnDrag(func(e fairy.DragEvent) bool {
			if e.Phase == fairy.DragStart {
				before := p.preset.Scene
				before.Layers = slices.Clone(before.Layers)
				p.drag = &before
				p.lastCameraZoom = time.Time{}
				p.axisDrag = wallpaperAxisDrag{axis: axis + 1, dx: dx / (pixels * pixels),
					dy: dy / (pixels * pixels), length: length}
			}
			if !e.Canceled {
				next := p.drag.Layers[i]
				delta := float64(e.DX)*p.axisDrag.dx + float64(e.DY)*p.axisDrag.dy
				switch mode {
				case wallpaperTranslate:
					next.Position[axis] = min(max(next.Position[axis]+delta*p.axisDrag.length,
						-maxWallpaperPosition), maxWallpaperPosition)
				case wallpaperRotate:
					next.Rotation[axis] = math.Remainder(next.Rotation[axis]+delta*180/math.Pi, 360)
				case wallpaperScale:
					next.Scale = min(max(next.Scale*math.Exp(delta), minWallpaperLayerScale), maxWallpaperLayerScale)
				}
				p.preset.Scene.Layers[i] = next
			}
			p.finishSceneDrag(e)
			return true
		})
		if p.axisDrag.axis == axis+1 {
			handle.Ring(2, t.Foreground)
		}
		el.Child(handle)
		if mode == wallpaperScale {
			break
		}
	}
	return el
}
