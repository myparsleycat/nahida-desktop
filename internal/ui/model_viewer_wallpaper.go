package ui

import (
	"errors"
	"fmt"
	"image"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

const wallpaperToonScheme = "wallpaper:"

// wallpaperPausedTick is how often a paused wallpaper's mod animation checks whether it may play again.
const wallpaperPausedTick = 250 * time.Millisecond

// ViewerWallpaper describes the view to replay. Path identifies the source mod during save.
type ViewerWallpaper struct {
	Path  string                      `json:"path,omitempty"`
	Scene *modelviewer.WallpaperScene `json:"-"`
	// Monitor is the device name of the display, such as \\.\DISPLAY1; empty is the primary display.
	Monitor     string                   `json:"monitor,omitempty"`
	Camera      wallpaperCamera          `json:"camera"`
	Orientation [3]float64               `json:"orientation"`
	Form        string                   `json:"form,omitempty"`
	State       map[string]any           `json:"state,omitempty"`
	NormalMaps  bool                     `json:"normalMaps"`
	DoubleSided bool                     `json:"doubleSided"`
	MotionOff   bool                     `json:"motionOff,omitempty"`
	Character   *mod.CharacterAssignment `json:"character,omitempty"`
	Textures    map[string]string        `json:"textures,omitempty"`
	// Animation is the playback of the mod's clips, and Motion that of the character's game motions.
	Animation *wallpaperTrack `json:"animation,omitempty"`
	Motion    *wallpaperTrack `json:"motion,omitempty"`
	// Shots, when set, play in a loop from the view above, which is the first shot's; Sequence is their name.
	Sequence    string               `json:"sequence,omitempty"`
	Shots       []WallpaperShot      `json:"shots,omitempty"`
	Appearance  *WallpaperAppearance `json:"appearance,omitempty"`
	Assets      []string             `json:"assets,omitempty"`
	AssetDir    string               `json:"-"`
	ToonSources [5]string            `json:"-"`
}

type WallpaperAppearance struct {
	Original         bool            `json:"original"`
	Toon             bool            `json:"toon"`
	Style            viewerToonStyle `json:"style"`
	CharacterShading toonShading     `json:"characterShading,omitempty"`
	Textures         [5]string       `json:"textures"`
	Tone             string          `json:"tone"`
	Environment      string          `json:"environment"`
	Exposure         float64         `json:"exposure"`
}

// wallpaperTrack is the playback of one track: the clip, and the frame it stopped at when it does not play.
type wallpaperTrack struct {
	Clip    string  `json:"clip"`
	Frame   int     `json:"frame,omitempty"`
	Paused  bool    `json:"paused,omitempty"`
	Speed   float64 `json:"speed,omitempty"`
	Stepped bool    `json:"stepped,omitempty"`
	// Loop is whether a motion clip repeats, set only where the user changed it from the clip's own.
	Loop *bool `json:"loop,omitempty"`
}

type wallpaperCamera struct {
	Target   [3]float64 `json:"target"`
	Distance float64    `json:"distance"`
	Yaw      float64    `json:"yaw"`
	Pitch    float64    `json:"pitch"`
	Radius   float64    `json:"radius"`
	Center   [3]float64 `json:"center"`
	FOV      float64    `json:"fov,omitempty"`
}

// WallpaperHost shows a model viewer behind the desktop icons. The app implements it; call its methods on the UI
// thread.
type WallpaperHost interface {
	WallpaperLibrary
	Clear(func(error))
	Active() bool
	Busy() bool
}

func (v *ModelViewer) wallpaperAppearance() *WallpaperAppearance {
	if v.editAppearance != nil {
		return v.editAppearance
	}
	if v.wallpaper != nil {
		return v.wallpaper.Appearance
	}
	return nil
}

func (v *ModelViewer) wallpaperSnapshot(monitor string) ViewerWallpaper {
	w := ViewerWallpaper{
		Path:        v.path,
		Monitor:     monitor,
		Camera:      cameraSnapshot(v.camera),
		Orientation: v.orientation,
		Form:        v.form,
		NormalMaps:  v.normalMaps,
		DoubleSided: v.doubleSided,
		MotionOff:   v.motionDismissed,
		Animation:   v.wallpaperTrack(trackMod),
		Motion:      v.wallpaperTrack(trackMotion),
	}
	if v.scene != nil {
		w.State = toggleState(v.state, &v.scene.transport)
		for _, group := range v.scene.textureChoices {
			if group.chosen != "" {
				if w.Textures == nil {
					w.Textures = make(map[string]string)
				}
				w.Textures[group.component] = group.chosen
			}
		}
	}
	if c := v.character; c != nil {
		id := c.ID
		if c.auto != nil {
			id = c.auto.ID
		}
		w.Character = &mod.CharacterAssignment{Game: c.game, ID: id}
	}
	wanted, known := v.motionWanted()
	if known && !wanted {
		w.MotionOff = true
	}
	tone, environment, exposure := v.renderSettings()
	style := v.toonStyle()
	w.Appearance = &WallpaperAppearance{
		Original: v.originalDataEnabled(), Toon: v.toonShadows(), Style: style,
		CharacterShading: style.characterShading, Tone: tone, Environment: environment, Exposure: exposure,
	}
	w.Appearance.Style.AssetDir = ""
	if v.wallpaper != nil {
		w.Scene, w.Assets, w.AssetDir = v.wallpaper.Scene, v.wallpaper.Assets, v.wallpaper.AssetDir
		if v.wallpaper.Appearance != nil {
			w.Appearance.Textures = v.wallpaper.Appearance.Textures
		}
	}
	if v.editAppearance != nil {
		w.Appearance.Textures = v.editAppearance.Textures
	}

	if v.toonProfile() == gimiProfile && v.toonShadows() {
		for i, request := range v.toonTextureRequests(style) {
			if request.url != "" && !strings.HasPrefix(request.url, bundledToonScheme) &&
				!strings.HasPrefix(request.url, wallpaperToonScheme) {
				w.ToonSources[i] = request.url
			}
		}
	}

	return w
}

// restoreWallpaper shows the view of w over the scene being installed, before its state is evaluated.
func (v *ModelViewer) restoreWallpaper(w ViewerWallpaper) {
	maps.Copy(v.state, w.State)
	v.form = w.Form
	v.orientation = w.Orientation
	if camera, ok := w.Camera.orbit(); ok {
		v.camera = camera
	}
}

func (v *ModelViewer) wallpaperTrack(track viewerTrack) *wallpaperTrack {
	p := v.playback(track)
	if p == nil || p.clipID == "" {
		return nil
	}
	t := &wallpaperTrack{Clip: p.clipID, Frame: p.frame, Paused: !p.playing, Speed: p.speed, Stepped: p.stepped}
	if m := v.activeMotion(); track == trackMotion && m != nil {
		if n := m.clipNumber(p.clipID); m.clips[n].Loop != m.motion.Clips[n].Repeats() {
			t.Loop = new(m.clips[n].Loop)
		}
	}
	return t
}

// restoreWallpaperTrack plays the clip of t on track, once the track's clips are loaded. A clip the mod or the
// motions no longer have leaves the track as it started.
func (v *ModelViewer) restoreWallpaperTrack(track viewerTrack, t *wallpaperTrack) {
	if t == nil {
		return
	}
	index := slices.IndexFunc(v.trackClips(track), func(clip modelviewer.ModelViewerAnimationClip) bool {
		return clip.ID == t.Clip
	})
	if index < 0 {
		return
	}
	if p := v.playback(track); p == nil || p.clipID != t.Clip {
		v.startTrack(track, t.Clip)
	}
	if t.Speed > 0 {
		v.setTrackSpeed(track, t.Speed)
	}
	v.setTrackStepped(track, t.Stepped)
	if m := v.activeMotion(); track == trackMotion && m != nil {
		m.loopClip(index, t.Loop)
	}
	if t.Paused {
		v.setTrackPlaying(track, false)
		frames := len(v.trackClips(track)[index].Frames)
		v.seekTrackFrame(track, min(max(t.Frame, 0), max(frames-1, 0)))
	}
}

// NewWallpaperViewer makes a viewer that draws the mod of w with its view, for a window behind the desktop icons.
// Call it on the UI thread.
func (s *Shell) NewWallpaperViewer(w ViewerWallpaper, loaded func(error)) *ModelViewer {
	v := s.newModelViewer(w.Path, nil, &w)
	v.wallpaperLoaded = loaded
	v.wallpaperKey = fmt.Sprintf("wallpaper.%p", v)
	return v
}

func (v *ModelViewer) measureWallpaperModel(aspect float64, camera orbitCamera) (wallpaperModelBounds, bool) {
	const referenceSize = 512
	aspect = min(max(aspect, 1/maxWallpaperReferenceAspect), maxWallpaperReferenceAspect)
	width := int(math.Round(referenceSize * min(aspect, 1)))
	height := int(math.Round(referenceSize / max(aspect, 1)))
	opts := v.drawOptions([4]float32{})
	opts.aspect, opts.camera = float64(width)/float64(height), camera
	opts.singleSample = true
	shot, err := v.captureImage(width, height, opts)
	if errors.Is(err, errViewerCaptureNotReady) {
		return wallpaperModelBounds{}, false
	}
	if err == nil {
		defer shot.Release()
		var frame *image.NRGBA
		frame, err = shot.NRGBA()
		if err == nil {
			return wallpaperAlphaBounds(frame), true
		}
	}
	_ = infra.ReportError(v.log, err, "Wallpaper", infra.Diagnostic{
		Operation: "measure-model", Fields: map[string]any{"modPath": v.path},
	})
	return wallpaperModelBounds{}, true
}

func wallpaperAlphaBounds(frame *image.NRGBA) wallpaperModelBounds {
	rect := frame.Bounds()
	left, top, right, bottom := rect.Max.X, rect.Max.Y, rect.Min.X, rect.Min.Y
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		alpha := frame.PixOffset(rect.Min.X, y) + 3
		for x := rect.Min.X; x < rect.Max.X; x++ {
			if frame.Pix[alpha] > 0 {
				left, top, right, bottom = min(left, x), min(top, y), max(right, x+1), y+1
			}
			alpha += 4
		}
	}
	if right <= left || bottom <= top {
		return wallpaperModelBounds{}
	}
	halfWidth, halfHeight := float64(rect.Dx())/2, float64(rect.Dy())/2
	return wallpaperModelBounds{
		(float64(left-rect.Min.X) - halfWidth) / float64(rect.Dy()),
		(float64(top-rect.Min.Y) - halfHeight) / float64(rect.Dy()),
		(float64(right-rect.Min.X) - halfWidth) / float64(rect.Dy()),
		(float64(bottom-rect.Min.Y) - halfHeight) / float64(rect.Dy()),
	}
}

func (v *ModelViewer) wallpaperSurface(
	cx *fairy.Cx, frames *viewerFrameClock, aspect float64, projection [4]float64, now time.Time,
) *fairy.El {
	v.prepareWallpaperFrame(now)
	opts := v.drawOptions([4]float32{})
	opts.aspect, opts.crop = aspect, projection
	return v.viewportSurface(cx, opts, frames, now)
}

func (v *ModelViewer) isWallpaperPlayback() bool {
	return v.wallpaper != nil && !v.editingWallpaper
}

func (v *ModelViewer) finishWallpaperLoad(err error) {
	if loaded := v.wallpaperLoaded; loaded != nil {
		v.wallpaperLoaded = nil
		loaded(err)
	}
}

func (v *ModelViewer) prepareWallpaper() {
	v.prepareWallpaperWithGPU(fairy.DeviceGeneration, v.reupload)
}

func (v *ModelViewer) prepareWallpaperWithGPU(deviceGeneration func() uint64, reupload func()) {
	scene := v.scene
	if !v.isWallpaperPlayback() || v.closed || v.wallpaperReady || scene == nil || v.uploadErr != "" {
		return
	}
	generation := deviceGeneration()
	if !scene.gpu.matchesGeneration(generation) {
		reupload()
		return
	}
	if scene.waiting {
		return
	}
	v.prepareWallpaperFrame(time.Now())
	if deviceGeneration() != generation {
		reupload()
		return
	}
	if !v.wallpaperAssetsPending() {
		v.wallpaperReady = true
		v.finishWallpaperLoad(nil)
	}
}

func (v *ModelViewer) wallpaperAssetsPending() bool {
	scene := v.scene
	return scene == nil || scene.waiting || v.characterFormPending() ||
		v.originalCancel != nil || v.motionCancel != nil || v.toonAssets.listing != nil ||
		len(v.toonAssets.loading) != 0 || (scene.original != nil && len(scene.original.inflight) != 0)
}

func (v *ModelViewer) prepareWallpaperFrame(now time.Time) {
	v.syncFieldOfView()
	v.runSequence(now)
	v.syncCharacterForm()
	v.syncOriginal()
	v.syncMotion()
	v.syncToonAssets(v.toonStyle(), fairy.DeviceGeneration())
}

// SetPaused stops or resumes the wallpaper's animation.
func (v *ModelViewer) SetPaused(paused bool) {
	if v.wallpaperPaused == paused {
		return
	}
	v.wallpaperPaused = paused
	v.revision++
	v.pauseSequence(paused)
	now := time.Now()
	for window, viewport := range v.viewports {
		viewport.cancelFrame()
		if window.HWND() == 0 {
			delete(v.viewports, window)
		} else if !paused {
			v.invalidateViewport(window, viewport, now)
		}
	}
}
