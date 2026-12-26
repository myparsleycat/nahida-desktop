package ui

import (
	"context"
	"fmt"
	"image"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/mod/character"
	"nahida.live/desktop/internal/setting"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

const wallpaperToonScheme = "wallpaper:"

// ViewerWallpaper describes the view to replay. Path identifies the source mod during save.
type ViewerWallpaper struct {
	playbackOnly bool
	Path         string                      `json:"path,omitempty"`
	Scene        *modelviewer.WallpaperScene `json:"-"`
	// Monitor is the device name of the display, such as \\.\DISPLAY1; empty is the primary display.
	Monitor     string                   `json:"monitor,omitempty"`
	Camera      wallpaperCamera          `json:"camera"`
	Orientation [3]float64               `json:"orientation"`
	Form        string                   `json:"form,omitempty"`
	State       map[string]any           `json:"state,omitempty"`
	NormalMaps  bool                     `json:"normalMaps"`
	DoubleSided bool                     `json:"doubleSided"`
	MotionOff   bool                     `json:"motionOff,omitempty"`
	PropsOff    bool                     `json:"propsOff,omitempty"`
	EffectsOff  bool                     `json:"effectsOff,omitempty"`
	Character   *mod.CharacterAssignment `json:"character,omitempty"`
	Textures    map[string]string        `json:"textures,omitempty"`
	// Animation is the playback of the mod's clips, and Motion that of the character's game motions.
	Animation *wallpaperTrack `json:"animation,omitempty"`
	Motion    *wallpaperTrack `json:"motion,omitempty"`
	// Shots, when set, play in a loop from the view above, which is the first shot's; Sequence is their name.
	Sequence        string                               `json:"sequence,omitempty"`
	Shots           []WallpaperShot                      `json:"shots,omitempty"`
	Appearance      *WallpaperAppearance                 `json:"appearance,omitempty"`
	LegacyAssets    []string                             `json:"assets,omitempty"`
	CharacterAssets modelviewer.WallpaperCharacterAssets `json:"characterAssets,omitempty"`
	AssetDir        string                               `json:"-"`
	ToonSources     [5]string                            `json:"-"`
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

// CharacterAssetUpdates lists the target forms in order, with hashes only for files that need updating.
func (w ViewerWallpaper) CharacterAssetUpdates() modelviewer.WallpaperCharacterAssets {
	if w.AssetDir == "" || len(w.CharacterAssets) == 0 || w.Character == nil {
		return nil
	}
	entry, ok := character.Lookup(w.Character.Game, w.Character.ID)
	if !ok {
		return nil
	}
	ids := entry.Forms
	if len(ids) == 0 {
		ids = []string{entry.ID}
	}
	changes := make(modelviewer.WallpaperCharacterAssets, len(ids))
	changed := !slices.EqualFunc(
		w.CharacterAssets,
		ids,
		func(asset modelviewer.WallpaperCharacterAsset, id string) bool {
			return asset.ID == id
		},
	)
	for i, id := range ids {
		saved := w.CharacterAssets.For(id)
		current := modelviewer.CurrentWallpaperCharacterAsset(w.Character.Game, id)
		if w.MotionOff || current.Motion == saved.Motion && current.Props == saved.Props {
			current.Motion, current.Props = "", ""
		}
		if (len(entry.Forms) == 0 && w.Appearance != nil && !w.Appearance.Original) ||
			current.Original == saved.Original {
			current.Original = ""
		}
		changes[i] = current
		changed = changed || current.Motion != "" || current.Original != ""
	}
	if !changed {
		return nil
	}
	return changes
}

type WallpaperMotionChange struct {
	Previous *modelviewer.CharacterMotion
	Current  *modelviewer.CharacterMotion
}

func (w *ViewerWallpaper) RemapMotionTracks(changes []WallpaperMotionChange) int {
	if len(changes) == 0 {
		return 0
	}
	reset := 0
	remap := func(track *wallpaperTrack) *wallpaperTrack {
		if track == nil {
			return nil
		}
		index, err := strconv.Atoi(track.Clip)
		var mapped wallpaperTrack
		found := false
		for _, change := range changes {
			old, next := change.Previous, change.Current
			if err != nil || old == nil || old.FPS <= 0 || index < 0 || index >= len(old.Clips) {
				continue
			}
			if next == nil || next.FPS <= 0 {
				found = false
				break
			}
			clip := old.Clips[index]
			match := index
			if old != next {
				match = -1
				for i, candidate := range next.Clips {
					if candidate.Name != clip.Name || candidate.Group != clip.Group {
						continue
					}
					if match != -1 {
						match = -1
						break
					}
					match = i
				}
			}
			if match == -1 {
				found = false
				break
			}
			frame := max(0, min(int(math.Round(float64(track.Frame)*next.FPS/old.FPS)), next.Clips[match].Frames-1))
			if found && (mapped.Clip != strconv.Itoa(match) || mapped.Frame != frame) {
				found = false
				break
			}
			mapped = *track
			mapped.Clip, mapped.Frame = strconv.Itoa(match), frame
			found = true
		}
		if !found {
			reset++
			return nil
		}
		return &mapped
	}
	mirrorsFirstShot := len(w.Shots) != 0 && reflect.DeepEqual(w.Motion, w.Shots[0].Motion)
	w.Shots = slices.Clone(w.Shots)
	for i := range w.Shots {
		w.Shots[i].Motion = remap(w.Shots[i].Motion)
	}
	if mirrorsFirstShot {
		w.Motion = w.Shots[0].Motion
	} else {
		w.Motion = remap(w.Motion)
	}
	return reset
}

// wallpaperTrack is the playback of one track: the clip, and the frame it stopped at when it does not play.
type wallpaperTrack struct {
	Clip    string  `json:"clip"`
	Frame   int     `json:"frame,omitempty"`
	Paused  bool    `json:"paused,omitempty"`
	Speed   float64 `json:"speed,omitempty"`
	Stepped bool    `json:"stepped,omitempty"`
	// Older snapshots only recorded whether the loop had wrapped.
	Wrapped       bool `json:"wrapped,omitempty"`
	WrappedFrames int  `json:"wrappedFrames,omitempty"`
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
	props, effects, _ := v.motionVisibility()
	w := ViewerWallpaper{
		Path:        v.path,
		Monitor:     monitor,
		Camera:      cameraSnapshot(v.camera),
		Orientation: v.orientation,
		Form:        v.form,
		NormalMaps:  v.normalMaps,
		DoubleSided: v.doubleSided,
		MotionOff:   v.motionDismissed,
		PropsOff:    !props,
		EffectsOff:  !effects,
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
	if v.wallpaper != nil {
		w.Character = v.wallpaper.Character
	} else if c := v.character; c != nil && (v.characterSelection.download == nil || v.characterSelection.download.allowed) {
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
		w.Scene, w.AssetDir = v.wallpaper.Scene, v.wallpaper.AssetDir
		w.CharacterAssets = v.wallpaper.CharacterAssets
		if v.wallpaper.Appearance != nil {
			w.Appearance.Textures = v.wallpaper.Appearance.Textures
		}
	}
	if v.editAppearance != nil {
		w.Appearance.Textures = v.editAppearance.Textures
	}

	if v.toonProfile() == gimiProfile && v.toonShadows() {
		requests, _ := v.toonTextureRequests(style)
		for i, request := range requests {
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
		if !p.playing {
			t.WrappedFrames = m.wrappedFrames
			t.Wrapped = m.wrappedFrames > 0
		}
	}
	return t
}

func (t *wallpaperTrack) loopOffset(clip *modelviewer.ModelViewerAnimationClip) int {
	if t.WrappedFrames > 0 {
		return t.WrappedFrames
	}
	if t.Wrapped && len(clip.Frames) > 0 {
		return loopWrappedFrames(clip, clip.LoopStart, 1)
	}
	return 0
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
		clip := &v.trackClips(track)[index]
		v.seekTrackFrameWrapped(track, min(max(t.Frame, 0), max(len(clip.Frames)-1, 0)), t.loopOffset(clip))
	}
}

func (w *ViewerWallpaper) playbackTextures(
	ctx context.Context, transport modelviewer.ModelViewerTransport,
) (map[string]modelviewer.ModelViewerTextureTransport, error) {
	// Mod clips and form selectors can change variables outside the saved shot states.
	if len(transport.Animations) != 0 || transport.FormVariable != "" {
		return transport.Textures, nil
	}
	applySavedTextureChoices(&transport, w.Textures)
	state := make(map[string]any, len(w.State))
	maps.Copy(state, w.State)
	used := map[string]bool{}
	form := w.Form
	collect := func() {
		resolved, meshes := modelviewer.EvaluateViewerState(transport, state, form)
		used[modelviewer.ViewerFaceTexture(transport, resolved, form)] = true
		for i, mesh := range meshes {
			if mesh.Visible {
				collectViewerTextures(used, mesh)
			}
			// A hidden ZZMI draw can supply another mesh on the same stock atlas.
			if binding := transport.Meshes[i].ZZMISkinTextures; binding != nil {
				for _, override := range binding.Overrides {
					used[override.Resolve(resolved)] = true
				}
			}
		}
	}
	collect()

	// Shots overlay the previous state. The second lap includes values inherited across the wrap.
	for range 2 {
		for _, shot := range w.Shots {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if form != shot.Form {
				// applyShot presents the new form with the previous toggles until the next meshes are ready.
				form = shot.Form
				collect()
			}
			if len(shot.State) != 0 {
				maps.Copy(state, shot.State)
				collect()
			}
		}
	}
	textures := maps.Clone(transport.Textures)
	maps.DeleteFunc(textures, func(key string, _ modelviewer.ModelViewerTextureTransport) bool { return !used[key] })
	return textures, nil
}

// NewWallpaperViewer makes a viewer that draws the mod of w with its view, for a window behind the desktop icons.
// Call it on the UI thread.
func (s *App) NewWallpaperViewer(w ViewerWallpaper, loaded func(error)) *ModelViewer {
	v := s.createWallpaperViewer(w, loaded)
	v.load()
	return v
}

func (s *App) createWallpaperViewer(w ViewerWallpaper, loaded func(error)) *ModelViewer {
	v := s.createModelViewer(w.Path, nil, &w, nil, noImporter, nil)
	v.wallpaperLoaded = loaded
	v.wallpaperKey = fmt.Sprintf("wallpaper.%p", v)
	return v
}

func wallpaperReferenceSize(aspect float64) image.Point {
	const referenceSize = 512
	aspect = min(max(aspect, 1/maxWallpaperReferenceAspect), maxWallpaperReferenceAspect)
	return image.Pt(
		int(math.Round(referenceSize*min(aspect, 1))),
		int(math.Round(referenceSize/max(aspect, 1))),
	)
}

type wallpaperShadowFootprint struct {
	pixels   float32
	measured bool
}

func (v *ModelViewer) wallpaperViewport(
	window *fairy.Window,
	frames *viewerFrameClock,
	aspect float64,
	projection [4]float64,
	shadow wallpaperShadowFootprint,
	now time.Time,
) *viewerViewport {
	v.syncWallpaperRenderSettings()
	viewport := v.viewport(window, frames)
	changed := viewport.options.aspect != aspect || viewport.options.crop != projection ||
		viewport.shadow != shadow
	viewport.options.aspect, viewport.options.crop, viewport.shadow = aspect, projection, shadow
	generation := fairy.DeviceGeneration()
	if v.wallpaperFrame.generation == 0 {
		v.updateWallpaperFrame(viewport, generation, now)
	}
	if changed || v.wallpaperFrame.revision != v.revision || v.wallpaperFrame.generation != generation {
		v.requestViewportFrame(viewport)
	}
	return viewport
}

type wallpaperRenderSettings struct {
	tone, environment, styles, characterStyles string
	exposure                                   float64
	toon, original                             bool
}

func (v *ModelViewer) syncWallpaperRenderSettings() {
	s := v.app
	if s == nil || v.wallpaperAppearance() != nil {
		return
	}
	tone, environment, exposure := v.renderSettings()
	settings := wallpaperRenderSettings{
		tone: tone, environment: environment, exposure: exposure, toon: v.toonShadows(),
		original:        v.originalDataEnabled(),
		styles:          s.stringSetting(setting.KeyModelViewerToonStyles),
		characterStyles: s.stringSetting(setting.KeyModelViewerCharacterToonStyles),
	}
	if settings != v.wallpaperSettings {
		v.wallpaperSettings = settings
		v.revision++
	}
}

type wallpaperFrame struct {
	id, revision, generation uint64
	frame                    viewerPreparedFrame
}

func (v *ModelViewer) updateWallpaperFrame(viewport *viewerViewport, generation uint64, now time.Time) {
	if frame := v.wallpaperFrame; frame.id == viewport.frames.frame && frame.revision == v.revision &&
		frame.generation == generation {
		return
	}
	now = viewport.frames.timeForFrame(now)
	style := v.prepareWallpaperFrame(now)
	frame := v.prepareDrawFrame(v.drawOptionsWithToon([4]float32{}, style), now)
	v.wallpaperFrame = wallpaperFrame{
		id: viewport.frames.frame, revision: v.revision, generation: generation, frame: frame,
	}
}

func (v *ModelViewer) wallpaperDrawFrame(
	viewport *viewerViewport, generation uint64, now time.Time,
) viewerPreparedFrame {
	frame := v.wallpaperFrame
	result := frame.frame
	// The clock also advances for other layers. Reuse this layer's prepared state while it is still valid.
	if frame.revision != v.revision || frame.generation != generation {
		// This paint can precede the shared frame callback. Synchronize all outputs on the next slot.
		v.requestViewportFrame(viewport)
		var style viewerToonStyle
		if v.toonActive() {
			style = v.toonStyle()
		}
		result = v.prepareDrawFrame(v.drawOptionsWithToon([4]float32{}, style), viewport.frames.timeForFrame(now))
	}
	result.options.aspect, result.options.crop = viewport.options.aspect, viewport.options.crop
	pixels := viewport.shadow.pixels
	for window, output := range v.viewports {
		if output.frames == viewport.frames && window.HWND() != 0 && window.IsVisible() {
			pixels = max(pixels, output.shadow.pixels)
		}
	}
	if v.wallpaper != nil {
		if reference, ok := v.wallpaper.Camera.orbit(); ok {
			scale := wallpaperShadowScale(reference, result.options.camera)
			if !viewport.shadow.measured {
				scale = max(scale, 1)
			}
			pixels *= float32(scale)
		}
	}
	result.options.shadowMapSize = shadowMapSizeForPixels(pixels)
	return result
}

func wallpaperShadowScale(reference, camera orbitCamera) float64 {
	// Project both cameras at the depth of the character center used to measure the footprint.
	referenceDepth := reference.center.sub(reference.eye()).dot(reference.forward())
	depth := reference.center.sub(camera.eye()).dot(camera.forward())
	if referenceDepth <= 0 || depth <= 0 {
		return math.Inf(1)
	}
	return (referenceDepth * math.Tan(reference.lens()/2)) / (depth * math.Tan(camera.lens()/2))
}

func (v *ModelViewer) isWallpaperPlayback() bool {
	return v.wallpaper != nil && !v.editingWallpaper
}

func (v *ModelViewer) usesWallpaperClock() bool {
	return v.isWallpaperPlayback() && !v.wallpaperPreview
}

func (v *ModelViewer) finishWallpaperLoad(err error) {
	if loaded := v.wallpaperLoaded; loaded != nil {
		v.wallpaperLoaded = nil
		loaded(err)
	}
}

func (v *ModelViewer) wallpaperSettled() bool {
	return v != nil && (v.wallpaperReady || v.loadErr != "" || v.uploadErr != "")
}

// previewJob keeps a closing preview's slot until the result has been handled on the UI thread.
func (v *ModelViewer) previewJob(post func(func())) func(func()) {
	if !v.wallpaperPreview {
		return post
	}
	v.previewJobs++
	var received bool
	return func(complete func()) {
		post(func() {
			if !received {
				received = true
				defer func() {
					v.previewJobs--
					v.finishPreviewClose()
				}()
			}
			complete()
		})
	}
}

func (v *ModelViewer) finishPreviewClose() {
	if v.previewClosed != nil && !v.loading && v.previewJobs == 0 {
		done := v.previewClosed
		v.previewClosed = nil
		done()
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

func (v *ModelViewer) prepareWallpaperFrame(now time.Time) viewerToonStyle {
	v.syncFieldOfView()
	v.runSequence(now)
	v.syncCharacterForm()
	v.syncOriginal()
	v.syncMotion()
	style := v.toonStyle()
	v.syncToonAssets(style, fairy.DeviceGeneration())
	return style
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
	if m := v.activeMotion(); m.fading() {
		if paused {
			m.fadePausedAt = now
		} else {
			m.fadeStart = m.fadeStart.Add(now.Sub(m.fadePausedAt))
			m.fadePausedAt = time.Time{}
		}
	}
	for _, track := range [...]viewerTrack{trackMod, trackMotion} {
		p, clip := v.playback(track), v.trackClip(track)
		if p == nil || !p.playing || clip == nil {
			continue
		}
		phase := p.heldPhase
		if paused {
			phase = p.phase(clip, now)
		}
		v.retimeTrack(track, p, clip, now, phase)
	}
	for window, viewport := range v.viewports {
		viewport.cancelFrame()
		if window.HWND() == 0 {
			v.removeViewport(window)
		} else if !paused && !viewport.frames.shared {
			v.invalidateViewport(viewport, now)
		}
	}
	if !paused && v.usesWallpaperClock() {
		v.redrawViewports()
	}
}
