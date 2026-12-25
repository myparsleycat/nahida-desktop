package ui

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/d3d"
	"github.com/myparsleycat/fairy/kit"
	"github.com/samber/lo"
	"golang.org/x/sync/errgroup"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/setting"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

var errMotionNoBlend = errors.New("no mesh has bone weights")

// viewerMotionNoNode is the node index of a bone weight that moves with no node of the skeleton.
const viewerMotionNoNode = 0xffff

// viewerMotion plays the game motions of the mod's character. The vertex shaders skin whatever geometry the mod's
// own animation shows with the meshes' bone weights and the pose of the motion's frame, as the game skins the mod's
// buffers. Everything belongs to the UI thread.
type viewerMotion struct {
	props  *viewerOriginal
	scene  *viewerScene
	motion *modelviewer.CharacterMotion
	clips  []modelviewer.ModelViewerAnimationClip
	play   viewerPlayback
	meshes []viewerMotionMesh
	cancel context.CancelFunc
	pose   *modelviewer.CharacterMotionPose
	// bones holds the pose shown, and posed numbers it for the GPU copy and the shadow map. posedAt is where in
	// the clips bones was evaluated.
	bones   [][12]float32
	posed   uint64
	posedAt viewerMotionPoseAt
	parents []int32
	// boxes bounds the rest positions each node moves, the last one those that move with no node. clipBoxes bounds
	// them over every pose of each clip and clipBox over the clip playing, so the shadow volume stays still while it
	// plays, widened to the poses shown while it fades in; restBox bounds the meshes the motion does not pose. All
	// are in the mod's space.
	boxes            []viewerMotionBox
	clipBoxes        []viewerMotionBox
	clipBoxesValid   []bool
	clipBox, restBox viewerMotionBox
	// fadeStart is when the pose shown at the last change of clip began fading into the new clip, or zero once the
	// fade is over. fadeLength is how long the fade takes at the clip's own rate. fadeStowed marks the nodes the
	// clips faded from put out of sight, hidden until the fade ends.
	fadeStart    time.Time
	fadePausedAt time.Time
	fadeLength   time.Duration
	fadeStowed   []bool
	// seams are the last two jumps playback made into the clip's loop section since the last seek, newest first,
	// and seamClock counts the clip's frames played. Clips join their parts and loops without blending, so the pose
	// carries what the keys jump there and eases it out over viewerMotionFade of the clip's frames.
	seams     [2]viewerMotionSeamMark
	seamClock int
	// Scrolling textures use elapsed clip time across jumps back to the loop start.
	wrappedFrames int
	// palettes maps each blend palette's groups to skeleton nodes, as packMotionBlend takes them; a negative entry
	// maps a group to no node. paletteEvidence counts, by palette and group, the most weighted vertices MapPalettes has
	// seen for the group.
	palettes          map[string][]int32
	paletteEvidence   map[string][]int32
	paletteReferences map[string]modelviewer.MotionReference
	// blendLoads cancels, by scene mesh, the bone weight read or palette mapping still running for it.
	blendLoads map[int]context.CancelFunc
	// anchorNodes holds, by scene mesh, the node that turns the mesh's face direction, or -1.
	anchorNodes []int32
	// gpu is the motion's buffers on the device the scene draws on, made by the first draw, and gpuErr why they
	// could not be made or written, at gpuStage.
	gpu      *viewerSkinGPU
	gpuErr   error
	gpuStage string
}

// viewerMotionNodeBox holds a mesh's bounding box for one skeleton node, or -1 for vertices weighted to no node.
type viewerMotionNodeBox struct {
	node int32
	box  viewerMotionBox
}

// viewerMotionMesh is a mesh the motion poses: its bone weights as the shaders read them, four uint32 per vertex
// (see skinBlend in model_viewer.hlsl), and its per-node rest boxes.
type viewerMotionMesh struct {
	index    int
	vertices int
	blend    []uint32
	boxes    []viewerMotionNodeBox
}

// viewerMotionBox is an axis-aligned box; ok is false while it holds no point.
type viewerMotionBox struct {
	minimum, maximum vec3
	ok               bool
}

func (b *viewerMotionBox) add(p vec3) {
	if !b.ok {
		b.minimum, b.maximum, b.ok = p, p, true
		return
	}
	for axis := range 3 {
		b.minimum[axis] = min(b.minimum[axis], p[axis])
		b.maximum[axis] = max(b.maximum[axis], p[axis])
	}
}

func (b *viewerMotionBox) merge(other viewerMotionBox) {
	if !other.ok {
		return
	}
	b.add(other.minimum)
	b.add(other.maximum)
}

var viewerMotionIdentity = [12]float32{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0}

// viewerMotionHidden is the bone matrix of a node put out of sight; the shaders drop the vertices it mostly carries
// (see skin in model_viewer.hlsl).
var viewerMotionHidden [12]float32

// hideStowed sets the bones of the nodes stowed marks to viewerMotionHidden.
func hideStowed(bones [][12]float32, stowed []bool) {
	for i, hidden := range stowed {
		if hidden && i < len(bones) {
			bones[i] = viewerMotionHidden
		}
	}
}

// motionNode is the skeleton node palette maps a bone weight's group to, or viewerMotionNoNode.
func motionNode(group uint16, palette []int32) uint32 {
	if int(group) < len(palette) && palette[group] >= 0 && palette[group] < viewerMotionNoNode {
		return uint32(palette[group])
	}
	return viewerMotionNoNode
}

// packMotionBlend lays out a mesh's bone weights, eight uint16 per vertex (four palette groups, then their four
// weights), for the shaders: each group becomes the skeleton node palette maps it to, or viewerMotionNoNode.
func packMotionBlend(blend []uint16, palette []int32) []uint32 {
	vertices := len(blend) / 8
	packed := make([]uint32, vertices*4)
	for vertex := range vertices {
		var nodes [4]uint32
		for k := range 4 {
			nodes[k] = motionNode(blend[vertex*8+k], palette)
		}
		weights := blend[vertex*8+4 : vertex*8+8]
		packed[vertex*4] = nodes[0] | nodes[1]<<16
		packed[vertex*4+1] = nodes[2] | nodes[3]<<16
		packed[vertex*4+2] = uint32(weights[0]) | uint32(weights[1])<<16
		packed[vertex*4+3] = uint32(weights[2]) | uint32(weights[3])<<16
	}
	return packed
}

// decodeMotionBlend reads a mesh's bone weights file, eight little-endian uint16 per vertex.
func decodeMotionBlend(id string, data []byte, vertices int) ([]uint16, error) {
	if len(data) != vertices*16 {
		return nil, fmt.Errorf("mesh %s bone weights do not match its %d vertices", id, vertices)
	}
	blend := make([]uint16, len(data)/2)
	for i := range blend {
		blend[i] = binary.LittleEndian.Uint16(data[i*2:])
	}
	return blend, nil
}

// motionGroupVertices counts, by palette group, the vertices blend weights to the group.
func motionGroupVertices(blend []uint16) []int32 {
	var counts []int32
	for vertex := range len(blend) / 8 {
		slots := blend[vertex*8 : vertex*8+8]
		for k := range 4 {
			group := int(slots[k])
			if slots[4+k] == 0 || group >= viewerMotionNoNode {
				continue
			}
			repeated := false
			for j := range k {
				repeated = repeated || slots[4+j] != 0 && int(slots[j]) == group
			}
			if repeated {
				continue
			}
			for len(counts) <= group {
				counts = append(counts, 0)
			}
			counts[group]++
		}
	}
	return counts
}

// recordMappingEvidence notes that one MapPalettes call has seen the vertices blends weight to each group of palette,
// so that a group it could not place is mapped again only once more vertices are weighted to it.
func (m *viewerMotion) recordMappingEvidence(palette string, blends ...[]uint16) {
	var seen []int32
	for _, blend := range blends {
		for group, count := range motionGroupVertices(blend) {
			for len(seen) <= group {
				seen = append(seen, 0)
			}
			seen[group] += count
		}
	}

	if m.paletteEvidence == nil {
		m.paletteEvidence = map[string][]int32{}
	}
	evidence := m.paletteEvidence[palette]
	for group, count := range seen {
		for len(evidence) <= group {
			evidence = append(evidence, 0)
		}
		evidence[group] = max(evidence[group], count)
	}
	m.paletteEvidence[palette] = evidence
}

// beginBlendLoad cancels the bone weight work still running for scene mesh i and returns the context of the next.
func (m *viewerMotion) beginBlendLoad(parent context.Context, i int) context.Context {
	m.cancelBlendLoad(i)
	ctx, cancel := context.WithCancel(parent)
	if m.blendLoads == nil {
		m.blendLoads = map[int]context.CancelFunc{}
	}
	m.blendLoads[i] = cancel
	return ctx
}

func (m *viewerMotion) cancelBlendLoad(i int) {
	if cancel, ok := m.blendLoads[i]; ok {
		cancel()
		delete(m.blendLoads, i)
	}
}

// characterMotionAvailable reports whether game motions exist for the mod's character and a mesh of the scene has
// bone weights to play them with. A tool edits and picks the geometry the mod shows, so a viewer with one plays none.
func (v *ModelViewer) characterMotionAvailable() bool {
	c := v.character
	if c == nil || v.scene == nil || v.tools == nil || v.tool != nil ||
		!modelviewer.HasCharacterMotion(v.ctx, c.game, c.ID) {
		return false
	}
	return slices.ContainsFunc(v.scene.transport.Meshes, func(mesh modelviewer.ModelViewerMeshTransport) bool {
		return mesh.BlendURL != "" && mesh.BlendPalette != ""
	})
}

// motionWanted reports whether the viewer plays the character's motions: the setting, unless they were dismissed
// in this viewer. known is false while the setting loads. Settings that cannot be read leave the motions on.
func (v *ModelViewer) motionWanted() (wanted, known bool) {
	if v.wallpaper != nil || v.editAppearance != nil {
		return !v.motionDismissed, true
	}

	if v.motionDismissed {
		return false, true
	}
	s := v.app
	if s == nil {
		return true, true
	}
	if s.settingsLoaded(setting.KeyModelViewerCharacterMotion) {
		return s.boolSetting(setting.KeyModelViewerCharacterMotion), true
	}
	return s.preferences.loadErr != nil, s.preferences.loadErr != nil
}

func (s *App) defaultMotionVisibility() (props, effects, ready bool) {
	if s == nil {
		return true, true, true
	}
	s.settingsLoaded(setting.KeyModelViewerShowProps, setting.KeyModelViewerShowEffects)
	st := &s.preferences
	props, propsKnown := st.values[setting.KeyModelViewerShowProps].(bool)
	effects, effectsKnown := st.values[setting.KeyModelViewerShowEffects].(bool)
	if st.loading[setting.KeyModelViewerShowProps] || st.loading[setting.KeyModelViewerShowEffects] {
		return props, effects, false
	}
	return !propsKnown || props, !effectsKnown || effects, true
}

func (v *ModelViewer) motionVisibility() (props, effects, ready bool) {
	if w := v.wallpaper; w != nil {
		return !w.PropsOff, !w.EffectsOff, true
	}
	return v.app.defaultMotionVisibility()
}

func (m *viewerMotion) hasProps() bool {
	return m != nil && m.props != nil && len(m.props.parts) > len(m.props.effects)
}

// motionKey names the motions of the character shown for the scene shown. Call it while both are set.
func (v *ModelViewer) motionKey() viewerCharacterKey {
	return viewerCharacterKey{scene: v.scene, character: v.character.styleKey()}
}

// setCharacterMotion turns the character's motions on or off for every viewer. Turning them on also retries
// motions that failed and shows them again where they were dismissed.
func (v *ModelViewer) setCharacterMotion(enabled bool) {
	v.motionFailed, v.motionDismissed = viewerCharacterKey{}, false
	v.setRenderSetting(setting.KeyModelViewerCharacterMotion, enabled)
	if !enabled {
		v.stopMotion()
	}
}

// setMotionLoop sets whether the motion clip playing repeats. Turning it on plays again a clip that stopped at its
// end.
func (v *ModelViewer) setMotionLoop(on bool) {
	p, clip := v.playback(trackMotion), v.trackClip(trackMotion)
	if p == nil || clip == nil {
		return
	}
	clip.Loop = on
	if on && p.ended {
		v.setTrackPlaying(trackMotion, true)
	}
	v.revision++
}

// syncMotion starts the character's motions for the scene shown when they are wanted, or stops them when they are
// not or no longer apply. Call it on each build.
func (v *ModelViewer) syncMotion() {
	if v.motionSuppressed {
		v.stopMotion()
		return
	}
	wanted, known := v.motionWanted()
	if !known {
		return
	}
	if !wanted || !v.characterMotionAvailable() {
		v.stopMotion()
		return
	}
	if m := v.charMotion; m != nil && m.props != nil && m.props.generation != fairy.DeviceGeneration() {
		v.stopMotion()
	}
	if v.charMotion != nil || v.motionCancel != nil || v.motionFailed == v.motionKey() || v.characterFormPending() {
		return
	}
	if _, _, ready := v.motionVisibility(); !ready {
		return
	}
	v.startCharacterMotion(v.motionKey())
}

// viewerMotionSource is a UI-thread snapshot of a scene mesh used when loading character motions off-thread.
type viewerMotionSource struct {
	info      modelviewer.ModelViewerMeshTransport
	positions []float32
}

// changedMotionSources lists the meshes whose geometry or bone weights differ from sources; ok is false when the
// scene has another number of meshes.
func changedMotionSources(meshes []*viewerMesh, sources []viewerMotionSource) (changed []int, ok bool) {
	if len(meshes) != len(sources) {
		return nil, false
	}
	for i, mesh := range meshes {
		if mesh.info.GeometryURL != sources[i].info.GeometryURL ||
			mesh.info.BlendURL != sources[i].info.BlendURL ||
			mesh.info.BlendPalette != sources[i].info.BlendPalette {
			changed = append(changed, i)
		}
	}
	return changed, true
}

// startCharacterMotion loads the character's motions into their own lane of the playback controller. A load that
// fails marks key so that it does not load again by itself.
func (v *ModelViewer) startCharacterMotion(key viewerCharacterKey) {
	scene, c := v.scene, v.character
	sources := make([]viewerMotionSource, len(scene.meshes))
	for i, mesh := range scene.meshes {
		sources[i] = viewerMotionSource{info: mesh.info}
		if mesh.info.BlendURL != "" && !mesh.unloaded && !mesh.cpuDropped && mesh.positions != nil {
			sources[i].positions = mesh.positions
		}
	}
	ctx, cancel := context.WithCancel(v.characterDataContext())
	v.motionCancel = cancel
	v.revision++
	run := v.downloads.begin(downloadMotion, v.poster())
	post := v.previewJob(fairy.Go)
	input := viewerOriginalInput{
		profile:     string(scene.transport.MaterialProfile),
		reconstruct: scene.transport.NormalXYReconstruct,
	}
	log := v.log
	tools, read := v.tools, v.read
	go func() {
		m, err := loadViewerMotion(ctx, tools, read, sources, c.game, c.ID, run.report)
		if err == nil && m.motion.Props != nil {
			input.data = m.motion.Props
			input.props = true
			var propErr error
			m.props, _, propErr = buildViewerOriginal(ctx, tools, read, log, input, c, viewerDownloadRun{})
			if propErr != nil && ctx.Err() == nil && !infra.IsCancellationError(propErr) {
				log.Warn(fmt.Errorf("upload props for %s: %w", c.styleKey(), propErr), "ModelViewer.characterMotion")
			}
		}
		post(func() {
			run.end()
			if v.motionCancel == nil || ctx.Err() != nil || v.scene != scene {
				if m != nil {
					m.props.release()
				}
				cancel()
				return
			}
			defer v.prepareWallpaper()
			v.motionCancel = nil
			v.revision++
			changed, sameMeshes := changedMotionSources(scene.meshes, sources)
			if err != nil || !sameMeshes {
				if m != nil {
					m.props.release()
				}
				cancel()
				if (len(changed) > 0 || !sameMeshes) && v.characterMotionAvailable() {
					v.startCharacterMotion(key)
					return
				}
				if err != nil {
					v.motionFailed = key
					v.reportMotionError(err, c)
				}
				return
			}
			m.scene = scene
			m.cancel = cancel
			v.charMotion = m
			v.startMotion(m.defaultClip())
			if v.sequence != nil {
				v.restartShot()
			} else if v.wallpaper != nil {
				v.restoreWallpaperTrack(trackMotion, v.wallpaper.Motion)
			}
			// A Blender live link replaced these meshes while the motion loaded.
			for _, i := range changed {
				m.replaceBlend(i, "", nil, nil)
				v.reloadMotionBlend(scene, m, i)
			}
		})
	}()
}

// defaultClipIndex is the index of the first idle clip. Star Rail motions have no groups, so their idle clip is
// found by name.
func (m *viewerMotion) defaultClipIndex() int {
	clips := m.motion.Clips
	index := slices.IndexFunc(clips, func(clip modelviewer.CharacterMotionClip) bool { return clip.Group == "idle" })
	if index < 0 {
		index = max(slices.IndexFunc(clips, func(clip modelviewer.CharacterMotionClip) bool {
			return strings.EqualFold(clip.Name, "idle")
		}), 0)
	}
	return index
}

// defaultClip is the first idle clip.
func (m *viewerMotion) defaultClip() string {
	return m.clips[m.defaultClipIndex()].ID
}

// loopClip sets whether clip n repeats as a wallpaper or shot has it.
func (m *viewerMotion) loopClip(n int, loop *bool) {
	m.clips[n].Loop = m.shotLoop(n, loop)
}

// shotLoop is whether clip n repeats as a wallpaper or shot has it: loop, or when that is nil, the repeat its motion
// data sets.
func (m *viewerMotion) shotLoop(n int, loop *bool) bool {
	return lo.FromPtrOr(loop, m.motion.Clips[n].Repeats())
}

func (v *ModelViewer) reportMotionError(err error, c *viewerCharacter) {
	if infra.IsCancellationError(err) {
		return
	}
	if errors.Is(err, errMotionNoBlend) {
		v.toasts.Show(kit.ToastError, T("page.tools.model_viewer.toast.motion_no_blend"), "")
		return
	}
	err = infra.ReportError(v.log, err, "ModelViewer.characterMotion", infra.Diagnostic{
		Operation: "load-character-motion",
		Fields:    map[string]any{"modPath": v.path, "game": c.game, "character": c.ID},
	})
	v.toasts.Show(kit.ToastError, T("page.tools.model_viewer.toast.motion_error"), err.Error())
}

// loadViewerMotion reads the character's motion and the bone weights of every mesh that has them, and maps each
// bone palette onto the skeleton by the meshes' base positions from sources. progress receives the motion file's
// download progress.
func loadViewerMotion(
	ctx context.Context,
	tools interface {
		LoadCharacterMotion(
			context.Context, string, string, modelviewer.CharacterFileProgress,
		) (*modelviewer.CharacterMotion, error)
	},
	read viewerReader,
	sources []viewerMotionSource,
	game, id string,
	progress modelviewer.CharacterFileProgress,
) (*viewerMotion, error) {
	type weighted struct {
		index     int
		positions []float32
		blend     []uint16
	}
	var motion *modelviewer.CharacterMotion
	loaded := make([]weighted, len(sources))
	hasBlend := make([]bool, len(sources))

	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(viewerLoadConcurrency + 1)
	group.Go(func() error {
		var err error
		motion, err = tools.LoadCharacterMotion(groupCtx, game, id, progress)
		if err != nil {
			return err
		}
		if len(motion.Clips) == 0 {
			return fmt.Errorf("character motion %s/%s has no clips", game, id)
		}
		return nil
	})
	for index, source := range sources {
		info := source.info
		if info.BlendURL == "" || info.BlendPalette == "" {
			continue
		}
		hasBlend[index] = true
		positions := source.positions
		group.Go(func() error {
			data, err := read(groupCtx, info.BlendURL)
			if err != nil {
				return fmt.Errorf("mesh %s bone weights: %w", info.ID, err)
			}
			if positions == nil {
				if positions, err = readViewerMeshPositions(groupCtx, read, info); err != nil {
					return fmt.Errorf("mesh %s: %w", info.ID, err)
				}
			}
			blend, err := decodeMotionBlend(info.ID, data, len(positions)/3)
			if err != nil {
				return err
			}
			loaded[index] = weighted{index: index, positions: positions, blend: blend}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}

	palettes := map[string][]weighted{}
	var order []string
	for index, source := range sources {
		if !hasBlend[index] {
			continue
		}
		palette := source.info.BlendPalette
		if _, ok := palettes[palette]; !ok {
			order = append(order, palette)
		}
		palettes[palette] = append(palettes[palette], loaded[index])
	}
	if len(order) == 0 {
		return nil, errMotionNoBlend
	}

	nodes := motion.NodeCount()
	parents := make([]int32, nodes)
	for i := range parents {
		parents[i] = int32(motion.NodeParent(i))
	}
	m := &viewerMotion{
		motion: motion, pose: motion.NewPose(), bones: make([][12]float32, motion.BoneCount()), parents: parents,
		boxes: make([]viewerMotionBox, nodes+1), clipBoxes: make([]viewerMotionBox, len(motion.Clips)),
		clipBoxesValid: make([]bool, len(motion.Clips)), anchorNodes: make([]int32, len(sources)),
	}
	for i := range m.bones {
		m.bones[i] = viewerMotionIdentity
	}
	for i := range m.anchorNodes {
		m.anchorNodes[i] = -1
	}
	paletteSources := make([]modelviewer.MotionPalette, len(order))
	m.paletteReferences = make(map[string]modelviewer.MotionReference, len(order))
	for i, name := range order {
		var reference modelviewer.MotionReference
		palette := &paletteSources[i]
		var vertices int
		for _, mesh := range palettes[name] {
			vertices += len(mesh.positions) / 3
		}
		palette.Positions = make([]float32, 0, vertices*3)
		palette.Blend = make([]uint16, 0, vertices*8)
		for j := range palettes[name] {
			mesh := &palettes[name][j]
			info := sources[mesh.index].info
			positionStart, blendStart := len(palette.Positions), len(palette.Blend)
			palette.Positions = append(palette.Positions, mesh.positions...)
			palette.Blend = append(palette.Blend, mesh.blend...)
			mesh.positions = palette.Positions[positionStart:]
			mesh.blend = palette.Blend[blendStart:]
			if len(info.Conditions) == 0 {
				palette.Conditions = append(palette.Conditions, nil)
			} else {
				palette.Conditions = append(palette.Conditions, info.Conditions...)
			}
			drawReference := motion.ReferenceForDraws(info.MotionDraws)
			if j == 0 {
				reference = drawReference
			} else if reference != drawReference {
				reference = modelviewer.MotionReference{}
			}
		}
		palette.Reference = reference
		m.paletteReferences[name] = reference
	}
	mapped, err := motion.MapPalettes(ctx, paletteSources)
	if err != nil {
		return nil, err
	}

	totals := make([]float64, nodes)
	m.palettes = make(map[string][]int32, len(order))
	for i, name := range order {
		palette := mapped[i]
		m.palettes[name] = palette
		blends := make([][]uint16, len(palettes[name]))
		for k, mesh := range palettes[name] {
			blends[k] = mesh.blend
		}
		m.recordMappingEvidence(name, blends...)
		for _, mesh := range palettes[name] {
			clear(totals)
			meshBoxes := buildMotionMeshBoxes(nodes, totals, mesh.positions, mesh.blend, palette)
			mergeMotionBoxes(m.boxes, nodes, meshBoxes)
			m.meshes = append(m.meshes, viewerMotionMesh{
				index: mesh.index, vertices: len(mesh.blend) / 8, blend: packMotionBlend(mesh.blend, palette),
				boxes: meshBoxes,
			})
			m.anchorNodes[mesh.index] = anchorNode(totals, parents)
		}
	}

	for i, source := range sources {
		posed := slices.ContainsFunc(m.meshes, func(posed viewerMotionMesh) bool { return posed.index == i })
		if !posed && source.info.Bounds != nil {
			m.restBox.add(source.info.Bounds.Min)
			m.restBox.add(source.info.Bounds.Max)
		}
	}

	m.clips = make([]modelviewer.ModelViewerAnimationClip, len(motion.Clips))
	for i, clip := range motion.Clips {
		frames := make([]modelviewer.ModelViewerAnimationFrame, clip.Frames)
		for f := range frames {
			frames[f] = modelviewer.ModelViewerAnimationFrame{
				Index: f,
				Time:  float64(f) / motion.FPS,
			}
		}
		m.clips[i] = modelviewer.ModelViewerAnimationClip{
			ID: strconv.Itoa(i), Label: clip.Name, FPS: motion.FPS,
			FrameStart: 0, FrameEnd: clip.Frames - 1, Loop: clip.Repeats(), LoopStart: clip.LoopStart,
			LoopEnd:   clip.LoopEnd,
			LoopEntry: clip.LoopEntry,
			Frames:    frames,
		}
	}

	// Precompute only the initial clip's bounds off-thread; other clips compute on demand in clipBoxFor.
	defaultIndex := m.defaultClipIndex()
	clip := motion.Clips[defaultIndex]
	pose, bones := motion.NewPose(), make([][12]float32, nodes)
	box, err := clipBox(pose, m.boxes, bones, defaultIndex, clip.Frames, func(frame int) []bool {
		return motion.StowedNodesAt(defaultIndex, frame)
	})
	if err != nil {
		return nil, fmt.Errorf("clip %q: %w", clip.Name, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.clipBoxes[defaultIndex], m.clipBoxesValid[defaultIndex] = box, true
	return m, nil
}

// addMotionBoxes adds each finite vertex of a mesh to the box of every node that moves it and sums the weights of
// each node into totals. Vertices with no valid mapped node go into the last box.
func addMotionBoxes(boxes []viewerMotionBox, totals []float64, positions []float32, blend []uint16, palette []int32) {
	for vertex := range min(len(positions)/3, len(blend)/8) {
		x, y, z := positions[vertex*3], positions[vertex*3+1], positions[vertex*3+2]
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) ||
			math.IsNaN(float64(y)) || math.IsInf(float64(y), 0) ||
			math.IsNaN(float64(z)) || math.IsInf(float64(z), 0) {
			continue
		}
		p := vec3{float64(x), float64(y), float64(z)}
		mapped := false
		for k := range 4 {
			weight := blend[vertex*8+4+k]
			if weight == 0 {
				continue
			}
			node := motionNode(blend[vertex*8+k], palette)
			if node == viewerMotionNoNode || int(node) >= len(totals) {
				continue
			}
			boxes[node].add(p)
			totals[node] += float64(weight)
			mapped = true
		}
		if !mapped {
			boxes[len(boxes)-1].add(p)
		}
	}
}

func buildMotionMeshBoxes(
	nodes int,
	totals []float64,
	positions []float32,
	blend []uint16,
	palette []int32,
) []viewerMotionNodeBox {
	local := make([]viewerMotionBox, nodes+1)
	addMotionBoxes(local, totals, positions, blend, palette)
	var out []viewerMotionNodeBox
	for i, box := range local {
		if !box.ok {
			continue
		}
		node := int32(i)
		if i == nodes {
			node = -1
		}
		out = append(out, viewerMotionNodeBox{node: node, box: box})
	}
	return out
}

func mergeMotionBoxes(dst []viewerMotionBox, nodes int, entries []viewerMotionNodeBox) {
	for _, entry := range entries {
		index := len(dst) - 1
		if entry.node >= 0 && int(entry.node) < nodes {
			index = int(entry.node)
		}
		dst[index].merge(entry.box)
	}
}

// anchorNode is the deepest node whose subtree carries at least half of a mesh's bone weight, by the weight totals
// of each node and its parent (-1 for a root), the larger subtree breaking a tie, or -1 for a mesh with no weight. A
// face weighted to the neck, head, jaw and eyes anchors on the head.
func anchorNode(totals []float64, parents []int32) int32 {
	depths := make([]int, len(totals))
	order := make([]int, len(totals))
	var all float64
	for i, total := range totals {
		all += total
		order[i] = i
		for p := parents[i]; p >= 0 && depths[i] <= len(totals); p = parents[p] {
			depths[i]++
		}
	}
	if all <= 0 {
		return -1
	}

	slices.SortFunc(order, func(a, b int) int { return depths[b] - depths[a] })
	subtree := slices.Clone(totals)
	for _, i := range order {
		if p := parents[i]; p >= 0 {
			subtree[p] += subtree[i]
		}
	}
	anchor := int32(-1)
	for _, i := range order {
		if subtree[i]*2 < all {
			continue
		}
		if anchor < 0 || depths[i] > depths[anchor] || depths[i] == depths[anchor] && subtree[i] > subtree[anchor] {
			anchor = int32(i)
		}
	}
	return anchor
}

// motionBounds bounds the boxes as bones moves them, boxes[i] by bones[i] and the last box as it is, leaving out
// the boxes of hidden nodes. A vertex skins to a weighted mean of its nodes' moves, so it lies within the box around
// all the moved boxes this returns.
func motionBounds(boxes []viewerMotionBox, bones [][12]float32) (minimum, maximum vec3, ok bool) {
	var all viewerMotionBox
	for i, box := range boxes {
		if !box.ok {
			continue
		}
		bone := &viewerMotionIdentity
		if i < len(boxes)-1 && i < len(bones) {
			bone = &bones[i]
		}
		if *bone == viewerMotionHidden {
			continue
		}
		for corner := range 8 {
			p := box.minimum
			for axis := range 3 {
				if corner&(1<<axis) != 0 {
					p[axis] = box.maximum[axis]
				}
			}
			var moved vec3
			for row := range 3 {
				moved[row] = float64(bone[row*4])*p[0] + float64(bone[row*4+1])*p[1] + float64(bone[row*4+2])*p[2] +
					float64(bone[row*4+3])
			}
			all.add(moved)
		}
	}
	return all.minimum, all.maximum, all.ok
}

// anchor is the node that turns the face direction of scene mesh i, or -1.
func (m *viewerMotion) anchor(i int) int32 {
	if m == nil || i < 0 || i >= len(m.anchorNodes) {
		return -1
	}
	return m.anchorNodes[i]
}

// turnBy turns forward, a direction in the mod's space, by node, or leaves it for -1.
func (m *viewerMotion) turnBy(node int32, forward vec3) vec3 {
	if node < 0 || int(node) >= len(m.bones) {
		return forward
	}
	bone := &m.bones[node]
	var turned vec3
	for row := range 3 {
		turned[row] = float64(bone[row*4])*forward[0] + float64(bone[row*4+1])*forward[1] +
			float64(bone[row*4+2])*forward[2]
	}
	if turned.dot(turned) == 0 {
		return forward
	}
	return turned.normalize()
}

// activeMotion is the loaded motion of the scene shown, or nil.
func (v *ModelViewer) activeMotion() *viewerMotion {
	if m := v.charMotion; m != nil && m.scene == v.scene {
		return m
	}
	return nil
}

// viewerMotionFade is how long the pose shown takes to blend into a newly selected clip played at its own rate.
const viewerMotionFade = 250 * time.Millisecond

// startMotion selects a motion clip and plays it from its first frame when it has more than one, blending into it
// from the pose shown.
func (v *ModelViewer) startMotion(clipID string) { v.startMotionFade(clipID, viewerMotionFade) }

// startMotionFade starts a motion clip as startMotion does, blending into it over fade, or showing it at once when
// fade is zero.
func (v *ModelViewer) startMotionFade(clipID string, fade time.Duration) {
	m := v.activeMotion()
	if m == nil {
		return
	}
	m.play.clipID = clipID
	m.play.frame, m.play.resume, m.play.ended = 0, nil, false
	clip := v.trackClip(trackMotion)
	m.play.playing = clip != nil && len(clip.Frames) > 1
	m.clipBox = viewerMotionBox{}
	if clip != nil {
		m.clipBox = m.clipBoxFor(m.clipNumber(clip.ID))
	}
	held := m.fadeStowed
	if !m.fading() {
		held = nil
	}
	m.fadeStart, m.fadePausedAt, m.fadeStowed = time.Time{}, time.Time{}, nil
	m.seams = [2]viewerMotionSeamMark{}
	m.wrappedFrames = 0
	if fade > 0 && m.posed != 0 && m.pose.Hold() {
		m.fadeStart, m.fadeLength = time.Now(), fade
		if v.wallpaperPaused {
			m.fadePausedAt = m.fadeStart
		}
		m.fadeStowed = modelviewer.UnionStowed(
			held,
			m.motion.StowedNodesBetween(m.posedAt.clip, m.posedAt.frame, m.posedAt.next),
		)
	}
	v.runTrackClock(trackMotion)
	v.setMotionFrame(0)
}

// motionHold is the share of the pose held at the last change of clip that the pose at now keeps, easing from 1 to
// 0 over the fade, and ends the fade once it reaches 0.
func (m *viewerMotion) motionHold(now time.Time) float64 {
	if m.fadeStart.IsZero() {
		return 0
	}
	length := cmp.Or(m.fadeLength, viewerMotionFade)
	elapsed := cmp.Or(m.fadePausedAt, now).Sub(m.fadeStart).Seconds() * m.play.rate() / length.Seconds()
	if elapsed >= 1 {
		m.fadeStart = time.Time{}
		return 0
	}
	elapsed = max(elapsed, 0)
	return 1 - elapsed*elapsed*(3-2*elapsed)
}

// fading reports whether the pose is still blending into the clip selected last.
func (m *viewerMotion) fading() bool {
	return m != nil && !m.fadeStart.IsZero()
}

// clipBox bounds boxes over every pose of the motion's clip with frames frames, evaluated with pose into bones
// without the nodes stowed marks, or over the rest pose for a clip with no frames.
func clipBox(
	pose *modelviewer.CharacterMotionPose,
	boxes []viewerMotionBox,
	bones [][12]float32,
	clip, frames int,
	stowedAt func(frame int) []bool,
) (viewerMotionBox, error) {
	for i := range bones {
		bones[i] = viewerMotionIdentity
	}

	var box viewerMotionBox
	for frame := range max(frames, 1) {
		if frames > 0 {
			if err := pose.Evaluate(clip, frame, bones); err != nil {
				return box, fmt.Errorf("frame %d: %w", frame, err)
			}
			hideStowed(bones, stowedAt(frame))
		}
		if minimum, maximum, ok := motionBounds(boxes, bones); ok {
			box.add(minimum)
			box.add(maximum)
		}
	}
	return box, nil
}

// clipBoxFor returns the cached clip bounds of index, computing them on demand without disturbing m.pose.
func (m *viewerMotion) clipBoxFor(index int) viewerMotionBox {
	if m.motion == nil || index < 0 || index >= len(m.motion.Clips) {
		return viewerMotionBox{}
	}
	if index < len(m.clipBoxesValid) && m.clipBoxesValid[index] {
		return m.clipBoxes[index]
	}
	if len(m.clipBoxes) != len(m.motion.Clips) {
		m.clipBoxes = make([]viewerMotionBox, len(m.motion.Clips))
	}
	if len(m.clipBoxesValid) != len(m.motion.Clips) {
		m.clipBoxesValid = make([]bool, len(m.motion.Clips))
	}
	clip := m.motion.Clips[index]
	pose, bones := m.motion.NewPose(), make([][12]float32, m.motion.NodeCount())
	box, err := clipBox(pose, m.boxes, bones, index, clip.Frames, func(frame int) []bool {
		return m.motion.StowedNodesAt(index, frame)
	})
	if err != nil {
		return viewerMotionBox{}
	}
	m.clipBoxes[index], m.clipBoxesValid[index] = box, true
	return box
}

// rebuildBoxes recomputes m.boxes and m.restBox after mesh blend weights change, and the clip bounds only when
// m.boxes changed, since evaluating a clip's every pose is the costly part.
func (m *viewerMotion) rebuildBoxes() {
	nodes := len(m.bones)
	if m.motion != nil {
		nodes = m.motion.NodeCount()
	}
	boxes := make([]viewerMotionBox, nodes+1)
	for _, mesh := range m.meshes {
		mergeMotionBoxes(boxes, nodes, mesh.boxes)
	}
	boxesChanged := !slices.Equal(boxes, m.boxes)
	m.boxes = boxes

	m.restBox = viewerMotionBox{}
	if m.scene != nil {
		for i, mesh := range m.scene.meshes {
			posed := slices.ContainsFunc(m.meshes, func(posed viewerMotionMesh) bool { return posed.index == i })
			if !posed && mesh.info.Bounds != nil {
				m.restBox.add(mesh.info.Bounds.Min)
				m.restBox.add(mesh.info.Bounds.Max)
			}
		}
	}

	if !boxesChanged {
		return
	}
	clear(m.clipBoxesValid)
	m.clipBox = viewerMotionBox{}
	if len(m.clips) > 0 {
		m.clipBox = m.clipBoxFor(m.clipNumber(m.play.clipID))
	}
}

// clipNumber is the index in the motion of the clip with id.
func (m *viewerMotion) clipNumber(id string) int {
	return max(slices.IndexFunc(m.clips, func(c modelviewer.ModelViewerAnimationClip) bool { return c.ID == id }), 0)
}

// viewerMotionPoseAt is a pose a share t of the way from frame to next of clip, carrying seam, mixed with the share
// hold of the pose held at the last change of clip.
type viewerMotionPoseAt struct {
	clip, frame, next int
	t, hold           float64
	wrappedFrames     int
	seams             [2]modelviewer.CharacterMotionSeam
}

// viewerMotionSeamMark is a jump playback made from frame from to frame entry, at seamClock at.
type viewerMotionSeamMark struct {
	from, entry, at int
	set             bool
}

// advanceSeams counts the steps frames a looping clip played forward from current to frame with wraps wraps, and
// records the last jump it made into its loop section on the way.
func (m *viewerMotion) advanceSeams(clip *modelviewer.ModelViewerAnimationClip, current, frame, wraps, steps int) {
	m.seamClock += steps
	m.wrappedFrames += loopWrappedFrames(clip, current, wraps)
	from, entry, ok := loopEntrySource(clip, current, frame, wraps)
	if !ok {
		return
	}
	start, end := animationLoopBounds(clip, min(max(clip.LoopStart, 0), len(clip.Frames)-1))
	along := frame - entry
	if along < 0 {
		along += end - start
	}
	m.seams[1] = m.seams[0]
	m.seams[0] = viewerMotionSeamMark{from: from, entry: entry, at: m.seamClock - along, set: true}
}

// seam returns the jumps into clip's loop section that the pose a share t of the way from frame to next carries:
// one rising to all of it on the way there, and those easing out after playback went into them.
func (m *viewerMotion) seam(
	clip *modelviewer.ModelViewerAnimationClip,
	frame, next int,
	t float64,
) [2]modelviewer.CharacterMotionSeam {
	var seams [2]modelviewer.CharacterMotionSeam
	if !clip.Loop || len(clip.Frames) == 0 {
		m.seams = [2]viewerMotionSeamMark{}
		return seams
	}
	start, end := animationLoopBounds(clip, min(max(clip.LoopStart, 0), len(clip.Frames)-1))
	n := 0
	if t > 0 && next != frame && (next != frame+1 || next == start) {
		seams[0], n = modelviewer.CharacterMotionSeam{Last: frame, Entry: next, Weight: t}, 1
	}
	if frame < start || frame >= end {
		m.seams = [2]viewerMotionSeamMark{}
		return seams
	}

	// A fade no longer than the loop section ends by the time the section's next jump lands, so at most two seams
	// overlap.
	fade := min(viewerMotionFade.Seconds()*normalizeAnimationFPS(clip.FPS), float64(end-start))
	for i := range m.seams {
		mark := &m.seams[i]
		if !mark.set {
			continue
		}
		played := (float64(m.seamClock-mark.at) + t) / fade
		if played >= 1 {
			mark.set = false
			continue
		}
		if n < len(seams) {
			seams[n] = modelviewer.CharacterMotionSeam{
				Last: mark.from, Entry: mark.entry, Weight: 1 - played*played*(3-2*played),
			}
			n++
		}
	}
	return seams
}

func (v *ModelViewer) setMotionFrame(index int) {
	m, clip := v.activeMotion(), v.trackClip(trackMotion)
	if m == nil || clip == nil || len(clip.Frames) == 0 {
		return
	}
	m.play.frame = min(max(index, 0), len(clip.Frames)-1)
	if v.usesWallpaperClock() {
		v.revision++
		return
	}
	if err := v.poseMotion(time.Now()); err != nil {
		v.failMotionPlay(err, "evaluate-pose")
	}
}

// poseMotion poses the skeleton as playback has it at now, between the frame shown and the next and blending from
// the pose held at the last change of clip, unless it is posed there.
func (v *ModelViewer) poseMotion(now time.Time) error {
	m, clip := v.activeMotion(), v.trackClip(trackMotion)
	if m == nil || clip == nil || len(clip.Frames) == 0 {
		return nil
	}
	at := viewerMotionPoseAt{
		clip: m.clipNumber(clip.ID), frame: m.play.frame, next: m.play.frame, hold: m.motionHold(now),
		wrappedFrames: m.wrappedFrames,
	}
	if next, ok := v.nextFrame(trackMotion); ok {
		if t := v.interpolation(trackMotion, now); t > 0 {
			at.next, at.t = next, t
		}
	}
	at.seams = m.seam(clip, at.frame, at.next, at.t)
	if m.posed != 0 && at == m.posedAt {
		return nil
	}
	if err := m.pose.EvaluateFrom(at.hold, at.seams[:], at.clip, at.frame, at.next, at.t, m.bones); err != nil {
		return err
	}
	hideStowed(m.bones, m.motion.StowedNodesBetween(at.clip, at.frame, at.next))
	if at.hold > 0 {
		hideStowed(m.bones, m.fadeStowed)
	}
	m.posedAt = at
	v.revision++
	m.posed = v.revision
	return nil
}

// stopMotion ends the motion and its loading, and frees the motion's buffers.
func (v *ModelViewer) stopMotion() {
	if v.motionCancel != nil {
		v.motionCancel()
		v.motionCancel = nil
		v.revision++
	}
	m := v.charMotion
	if m == nil {
		return
	}
	v.charMotion = nil
	m.props.release()
	m.cancel()
	for i := range m.blendLoads {
		m.cancelBlendLoad(i)
	}
	if m.gpu != nil {
		_ = fairy.UseDevice(func(fairy.GPU) error {
			m.gpu.release()
			return nil
		})
		m.gpu = nil
	}
	v.revision++
}

// failMotionPlay reports a motion that could not be posed or drawn at stage and ends it.
func (v *ModelViewer) failMotionPlay(err error, stage string) {
	fields := map[string]any{"modPath": v.path}
	if c := v.character; c != nil {
		fields["game"], fields["character"] = c.game, c.ID
	}
	if m := v.activeMotion(); m != nil {
		fields["frame"], fields["meshes"], fields["nodes"] = m.play.frame, len(m.meshes), len(m.bones)
		if clip := v.trackClip(trackMotion); clip != nil {
			fields["clip"] = clip.Label
		}
	}
	if v.scene != nil && v.character != nil {
		v.motionFailed = v.motionKey()
	}
	v.stopMotion()
	err = infra.ReportError(v.log, err, "ModelViewer.characterMotion", infra.Diagnostic{
		Operation: "play-character-motion", Stage: stage, Fields: fields,
	})
	v.toasts.Show(kit.ToastError, T("page.tools.model_viewer.toast.motion_play_error"), err.Error())
}

// viewerSkinGPU is a motion's buffers on one device generation: the bone weights of each mesh it poses, by scene
// mesh index, and the pose.
type viewerSkinGPU struct {
	generation uint64
	blends     []viewerSkinBlend
	bones      d3d.Buffer
	bonesView  d3d.ShaderResourceView
	// posed is the pose bones holds.
	posed uint64
}

type viewerSkinBlend struct {
	view     d3d.ShaderResourceView
	resource *viewerGPUResource[d3d.ShaderResourceView]
	vertices int
}

func (b *viewerSkinBlend) release() {
	releaseViewerGPUResource(b.resource, b.view)
	*b = viewerSkinBlend{}
}

func (g *viewerSkinGPU) release() {
	for i := range g.blends {
		g.blends[i].release()
	}
	g.bonesView.Release()
	g.bones.Release()
	*g = viewerSkinGPU{}
}

// viewerSkinBoneStride is the size of a SkinBone in model_viewer.hlsl.
const viewerSkinBoneStride = 48

// structuredView makes a shader resource view over all count elements of a structured buffer.
func structuredView(dev d3d.Device, buffer d3d.Buffer, count int) (d3d.ShaderResourceView, error) {
	return dev.CreateShaderResourceView(buffer, &d3d.SRVDesc{
		Format: d3d.FORMAT_UNKNOWN, ViewDimension: d3d.SRV_DIMENSION_BUFFER, U: [4]uint32{0, uint32(count)},
	})
}

// skinGPU returns the motion's buffers on dev of generation, with the pose shown written, making them on the first
// draw of a generation. When they cannot be made or written it returns nil and records why in gpuErr and gpuStage.
func (m *viewerMotion) skinGPU(ctx d3d.Context, dev d3d.Device, generation uint64) *viewerSkinGPU {
	if m.gpu != nil && m.gpu.generation != generation {
		m.gpu.release()
		m.gpu = nil
	}
	made := m.gpu == nil
	if made {
		g := &viewerSkinGPU{generation: generation, blends: make([]viewerSkinBlend, len(m.scene.meshes))}
		fail := func(err error) *viewerSkinGPU {
			g.release()
			m.gpuErr, m.gpuStage = fmt.Errorf("create character motion buffers: %w", err), "create-buffers"
			return nil
		}
		var err error
		for _, mesh := range m.meshes {
			if mesh.vertices == 0 {
				continue
			}
			if g.blends[mesh.index], err = uploadViewerSkinBlend(dev, generation, mesh.blend); err != nil {
				return fail(err)
			}
		}
		if g.bones, err = dev.CreateBuffer(&d3d.BufferDesc{
			ByteWidth: uint32(len(m.bones) * viewerSkinBoneStride), Usage: d3d.USAGE_DYNAMIC,
			BindFlags: d3d.BIND_SHADER_RESOURCE, CPUAccessFlags: d3d.CPU_ACCESS_WRITE,
			MiscFlags: d3d.RESOURCE_MISC_BUFFER_STRUCTURED, StructureByteStride: viewerSkinBoneStride,
		}, nil); err != nil {
			return fail(err)
		}
		if g.bonesView, err = structuredView(dev, g.bones, len(m.bones)); err != nil {
			return fail(err)
		}
		m.gpu = g
	}
	if made || m.gpu.posed != m.posed {
		if err := d3d.WriteData(ctx, m.gpu.bones, m.bones); err != nil {
			m.gpuErr, m.gpuStage = fmt.Errorf("write character motion pose: %w", err), "write-pose"
			return nil
		}
		m.gpu.posed = m.posed
	}
	return m.gpu
}

// blend returns the bone weights of scene mesh i when the motion poses it and they still fit its vertices.
func (g *viewerSkinGPU) blend(i int, vertices int) (d3d.ShaderResourceView, bool) {
	if g == nil || i >= len(g.blends) || g.blends[i].view.P == nil || g.blends[i].vertices != vertices {
		return d3d.ShaderResourceView{}, false
	}
	return g.blends[i].view, true
}
