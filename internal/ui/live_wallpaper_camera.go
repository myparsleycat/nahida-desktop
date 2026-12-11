package ui

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"
)

const (
	maxWallpaperCameraShots       = 64
	minWallpaperCameraShotSeconds = 0.1
	maxWallpaperCameraShotSeconds = 300
)

type wallpaperCameraShot struct {
	Camera  wallpaperCamera `json:"camera"`
	Seconds float64         `json:"seconds"`
}

func validWallpaperSceneCamera(c wallpaperCamera) bool {
	return c.Distance > 0 && c.Distance <= 1e7 && c.Radius > 0 && c.Radius <= 1e7 &&
		math.Abs(c.Yaw) <= 2*math.Pi && math.Abs(c.Pitch) < math.Pi/2 &&
		c.FOV >= 0 && c.FOV < math.Pi && validWallpaperPosition(c.Target) && validWallpaperPosition(c.Center)
}

func wallpaperCameraAt(base orbitCamera, shots []wallpaperCameraShot, seconds float64) orbitCamera {
	length := shots[0].Seconds
	for _, shot := range shots {
		length += shot.Seconds
	}
	elapsed := math.Mod(max(seconds, 0), length)
	from := base
	for _, shot := range shots {
		to, _ := shot.Camera.orbit()
		if elapsed < shot.Seconds {
			return lerpCamera(from, to, elapsed/shot.Seconds)
		}
		elapsed -= shot.Seconds
		from = to
	}
	return lerpCamera(from, base, elapsed/shots[0].Seconds)
}

func (s WallpaperScene) cameraAtIndex(index int) *wallpaperCamera {
	if index >= 0 && index < len(s.CameraShots) {
		return &s.CameraShots[index].Camera
	}
	return s.Camera
}

func (p *liveWallpaperTool) selectedSceneCamera() *wallpaperCamera {
	return p.preset.Scene.cameraAtIndex(p.cameraShot)
}

func (p *liveWallpaperTool) viewAlongAxis(angles [2]float64) {
	current := p.selectedSceneCamera()
	if current == nil || p.busy || p.drag != nil {
		return
	}
	camera, _ := current.orbit()
	if camera.yaw != angles[0] || camera.pitch != angles[1] {
		p.remember()
		camera.yaw, camera.pitch = angles[0], angles[1]
		p.setSceneCamera(camera)
	}
}

func (p *liveWallpaperTool) setSceneCamera(camera orbitCamera) {
	next := cameraSnapshot(camera)
	if !validWallpaperSceneCamera(next) {
		return
	}
	scene := &p.preset.Scene
	if p.cameraShot >= 0 && p.cameraShot < len(scene.CameraShots) {
		scene.CameraShots = slices.Clone(scene.CameraShots)
		scene.CameraShots[p.cameraShot].Camera = next
	} else {
		scene.Camera = &next
	}
}

func (p *liveWallpaperTool) stopCameraPreview() {
	if !p.canvas.cameraPreviewStarted.IsZero() {
		p.canvas.cameraPreviewStarted = time.Time{}
		p.canvas.version++
	}
}

func (p *liveWallpaperTool) sceneCameraTools(s *Shell) *fairy.El {
	if p.preset.Scene.Camera == nil {
		return nil
	}
	label := T(wallpaperText + "frame_scene")
	return fairy.Row(
		kit.IconButton(lucide.Scan, p.frameCurrentScene, kit.Small, kit.Tooltip(label+" (F)"),
			kit.Disabled(p.busy || p.drag != nil || len(p.preset.Scene.Layers) == 0)).Label(label),
		p.sceneCameraMenu(s),
	).Align(fairy.Center).Gap(4)
}

func (p *liveWallpaperTool) sceneCameraMenu(s *Shell) *fairy.El {
	scene := &p.preset.Scene
	const key = "wallpaper.scene-camera"
	index := p.cameraShot
	cameraLabel := func(i int) string {
		if i < 0 {
			return T(wallpaperText + "base_camera")
		}
		return T(wallpaperText+"camera_shot", "index", i+1)
	}
	label := T(wallpaperText + "scene_camera")
	var commitDuration func()
	closeMenu := func() {
		if commitDuration != nil {
			commitDuration()
		}
		p.cameraMenuOpen = false
	}
	playing := !p.canvas.cameraPreviewStarted.IsZero()
	active := cameraLabel(index)
	icon := lucide.Camera
	if playing {
		active = T(wallpaperText + "camera_preview_playing")
		icon = lucide.Play
	}
	trigger := kit.SelectTrigger(active, kit.Icon(icon), kit.Small, kit.Label(label+" · "+active),
		kit.Disabled(p.busy || p.drag != nil)).Tooltip(label).Key(key).Expanded(p.cameraMenuOpen).OnClick(func() {
		if p.cameraMenuOpen {
			closeMenu()
		} else {
			p.cameraMenuOpen = true
		}
	})
	if !p.cameraMenuOpen {
		return trigger
	}
	t := kit.T()
	selectCamera := func(index int) {
		if commitDuration != nil {
			commitDuration()
		}
		p.stopCameraPreview()
		p.cameraShot = index
		p.lastCameraZoom = time.Time{}
	}
	list := fairy.Col().Gap(4).MaxH(200).ScrollY()
	for i := -1; i < len(scene.CameraShots); i++ {
		row := kit.Button(cameraLabel(i), func() { selectCamera(i) }, kit.Ghost, kit.Small,
			kit.Disabled(p.busy)).Key(key + "." + strconv.Itoa(i)).Selected(index == i)
		if index == i {
			row.Fill(t.Muted).Child(fairy.Icon(lucide.Check).Size(14, 14))
		}
		list.Child(row)
	}
	panel := fairy.Col(list).Gap(8).Pad(8).W(252)
	if index >= 0 && index < len(scene.CameraShots) {
		duration := T(wallpaperText + "camera_time")
		inputKey := key + ".duration." + strconv.Itoa(index)
		value := strconv.FormatFloat(scene.CameraShots[index].Seconds, 'f', -1, 64)
		if p.cameraTimeDraft != nil {
			value = *p.cameraTimeDraft
		}
		commitDuration = func() {
			if p.cameraTimeDraft == nil || index != p.cameraShot {
				return
			}
			seconds, err := strconv.ParseFloat(strings.TrimSpace(*p.cameraTimeDraft), 64)
			p.cameraTimeDraft = nil
			if p.busy || index >= len(scene.CameraShots) {
				return
			}
			if err != nil || !(seconds >= minWallpaperCameraShotSeconds && seconds <= maxWallpaperCameraShotSeconds) {
				showWallpaperNumberRange(s, duration, minWallpaperCameraShotSeconds, maxWallpaperCameraShotSeconds)
				return
			}
			if seconds == scene.CameraShots[index].Seconds {
				return
			}
			p.remember()
			scene.CameraShots = slices.Clone(scene.CameraShots)
			scene.CameraShots[index].Seconds = seconds
		}
		panel.Child(fairy.Col(fairy.Text(duration).FontSize(12),
			kit.TextField(
				value,
				func(text string) { p.cameraTimeDraft = &text },
				kit.Small,
				kit.InputKey(inputKey),
				kit.Label(
					duration,
				),
				kit.Disabled(p.busy),
			).OnBlur(commitDuration).OnSubmit(func(string) { commitDuration() }),
		).Gap(4))
	}
	if len(scene.CameraShots) > 0 {
		panel.Child(fairy.Text(T(wallpaperText + "camera_sequence_hint")).FontSize(12).Color(t.MutedForeground).Wrap())
	}
	preview := T(wallpaperText + "preview_camera")
	if playing {
		preview = T(wallpaperText + "stop_camera_preview")
	}
	panel.Child(
		kit.Button(T(wallpaperText+"add_camera"), func() {
			if commitDuration != nil {
				commitDuration()
			}
			p.remember()
			shot := wallpaperCameraShot{Camera: *p.selectedSceneCamera(), Seconds: 3}
			scene.CameraShots = append(slices.Clone(scene.CameraShots), shot)
			selectCamera(len(scene.CameraShots) - 1)
		}, kit.Ghost, kit.Small, kit.Disabled(p.busy || len(scene.CameraShots) >= maxWallpaperCameraShots)),
		kit.Button(preview, func() {
			closeMenu()
			if playing {
				p.stopCameraPreview()
			} else {
				p.lastCameraZoom = time.Time{}
				p.canvas.cameraPreviewStarted = time.Now()
				p.canvas.version++
			}
		}, kit.Ghost, kit.Small, kit.Disabled(p.busy || len(scene.CameraShots) == 0)),
	)
	if index >= 0 {
		panel.Child(kit.Button(T(wallpaperText+"remove_camera"), func() {
			commitDuration()
			p.remember()
			scene.CameraShots = slices.Delete(slices.Clone(scene.CameraShots), index, index+1)
			selectCamera(min(index, len(scene.CameraShots)-1))
		}, kit.Destructive, kit.Small, kit.Disabled(p.busy)))
	}
	return trigger.Popover(t.Surface(panel, t.Popover).Radius(t.RadiusLg()).Color(t.PopoverForeground).
		Ring(1, t.Foreground.Alpha(0.1)), fairy.PopoverOptions{OnDismiss: closeMenu})
}
