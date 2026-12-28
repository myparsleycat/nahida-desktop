package ui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"image"
	"maps"
	"slices"
	"sync"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/d3d"
	"github.com/myparsleycat/fairy/kit"
	"golang.org/x/sync/errgroup"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/setting"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

// Texture slots a mesh can take from the original model, in viewerTextureFill order.
const (
	fillDiffuse = iota
	fillNormal
	fillLight
	fillMaterial
	fillFaceSDF
	fillHighlight
	fillRamp
	fillSlots
)

var fillRoles = [fillSlots]string{
	modelviewer.OriginalTextureDiffuse, modelviewer.OriginalTextureNormal,
	modelviewer.OriginalTextureLight, modelviewer.OriginalTextureMaterial,
	modelviewer.OriginalTextureFaceSDF, modelviewer.OriginalTextureHighlight, modelviewer.OriginalTextureRamp,
}

// viewerTextureFill holds the keys of the original textures a mesh takes in the slots its mod leaves empty.
type viewerTextureFill [fillSlots]string

// viewerOriginal is the character's original model shown with a mod: the face and hair parts the mod leaves to the
// game, the parts the mod lacks that the user turns on, and the original textures behind the slots the mod leaves
// empty. It belongs to the UI thread; its GPU resources belong to the device generation it was made on.
type viewerOriginal struct {
	log             *infra.Log
	bloomErrors     infra.DiagnosticThrottle
	scene           *viewerScene
	character       string
	data            *modelviewer.CharacterOriginal
	parts           []*viewerOriginalPart
	faceMorphs      []modelviewer.ViewerFaceMorph
	effects         []int
	fills           map[int]viewerTextureFill
	genshinMatches  []modelviewer.GenshinMaterialMatch
	efmiSurfaces    map[int]*efmiSurface
	sharedOverrides map[int][]modelviewer.ModelViewerZZMITextureOverride
	sharedFills     map[int]viewerTextureFill
	textures        map[string]viewerTextureGPU
	generation      uint64
	bangs           []*viewerOriginalPart
	bangMeshes      []int
	bangBlocked     bool
	// faceLight and faceShadow are the keys of the face maps of a shown face part, or "".
	faceLight, faceShadow        string
	expressionAtlas, eyeSpecular string
	// skinFor is the motion skin holds the parts' bone weights for, and anchors the node turning each part's face
	// direction.
	skinFor *viewerMotion
	skin    []viewerSkinBlend
	anchors []int32
	// morphs marks a part with shape keys, and morph holds the weights a motion gives them.
	morphs bool
	morph  viewerOriginalMorph
	// ctx bounds the texture loads of parts shown later; release cancels it. inflight holds the keys those loads
	// are fetching.
	ctx         context.Context
	cancel      context.CancelFunc
	reconstruct bool
	inflight    map[string]bool
}

// viewerOriginalPart is a part of the original model that the viewer may draw.
type viewerOriginalPart struct {
	index int
	// head marks a face part shown unless a visible mesh replaces it. kept marks a hair part the game keeps drawing,
	// shown until the user hides it. The others are parts the mod lacks, hidden until the user shows them.
	head       bool
	kept       bool
	shown      bool
	bang       bool
	label      string
	mesh       *viewerMesh
	effectMask string
	gpu        viewerMeshGPU

	hairReplacements []int
	headReplacements []int
	hairBlocked      bool
	// weights are the shape key weights the mesh's geometry has, once applied, and want those it should have.
	// targetIndex finds a shape key by name, blinkKeys are those that close the eyes, and morphKeys maps the keys
	// of the motion's morph to the part's, or -1.
	weights, want []float32
	applied       bool
	targetIndex   map[string]int
	blinkKeys     []int
	eyelids       []viewerEyelidKey
	restEyelids   []viewerEyelidChannel
	authoredBlink bool
	steadyEyelids bool
	morph         int
	morphKeys     []int
	// pending are the textures this part uses that are not loaded yet; it loads them when it shows.
	pending map[string]originalTextureRequest
}

func (o *viewerOriginal) release() {
	if o == nil {
		return
	}
	if o.cancel != nil {
		o.cancel()
	}
	for _, part := range o.parts {
		part.gpu.release()
	}
	for _, texture := range o.textures {
		texture.release()
	}
	o.releaseSkin()
	o.parts, o.textures = nil, nil
}

func (o *viewerOriginal) releaseSkin() {
	for i := range o.skin {
		o.skin[i].release()
	}
	o.skin, o.anchors, o.skinFor = nil, nil, nil
}

// originalDataEnabled reports whether the viewer fills mods with their character's original model.
func (v *ModelViewer) originalDataEnabled() bool {
	if a := v.wallpaperAppearance(); a != nil {
		return a.Original
	}

	if s := v.app; s != nil && s.settingsLoaded(setting.KeyModelViewerOriginalData) {
		return s.boolSetting(setting.KeyModelViewerOriginalData)
	}
	return true
}

// originalDataAvailable reports whether the mod's character has a hosted original model. A tool edits and picks
// the mod's own geometry, so a viewer with one shows none.
func (v *ModelViewer) originalDataAvailable() bool {
	c := v.character
	return c != nil && v.tools != nil && v.tool == nil && modelviewer.HasCharacterOriginal(v.ctx, c.game, c.ID)
}

// syncOriginal loads the original model for the scene and character shown, or drops one that no longer matches
// them. Call it on each build.
func (v *ModelViewer) syncOriginal() {
	scene := v.scene
	if scene == nil {
		v.cancelOriginal()
		return
	}
	want := ""
	if v.originalDataEnabled() && v.originalDataAvailable() {
		want = v.character.styleKey()
	}
	if o := scene.original; o != nil && (o.character != want || o.generation != fairy.DeviceGeneration()) {
		v.dropOriginal(scene)
	}
	if want == "" {
		v.cancelOriginal()
		return
	}
	if v.characterFormPending() {
		return
	}
	key := viewerCharacterKey{scene: scene, character: want}
	if v.originalLoading == key {
		return
	}
	// A stale original keeps drawing until its replacement is ready.
	if o := scene.original; o != nil {
		if scene.originalStale {
			v.loadOriginal(key, v.character, o)
		}
		return
	}
	if v.originalFailed == key {
		return
	}
	v.loadOriginal(key, v.character, nil)
}

// viewerCharacterKey names a character's data, its original model or motions, for a scene.
type viewerCharacterKey struct {
	scene     *viewerScene
	character string
}

func (v *ModelViewer) cancelOriginal() {
	if v.originalCancel != nil {
		v.originalCancel()
		v.originalCancel = nil
		v.originalLoading = viewerCharacterKey{}
		v.revision++
	}
}

func (scene *viewerScene) setOriginal(o *viewerOriginal) {
	scene.original = o
	if string(scene.transport.MaterialProfile) == gimiProfile {
		markGenshinMeshes(scene)
	}
}

// dropOriginal frees the scene's original model.
func (v *ModelViewer) dropOriginal(scene *viewerScene) {
	o := scene.original
	if o == nil {
		return
	}
	scene.setOriginal(nil)
	if len(o.sharedOverrides) > 0 {
		v.refreshIneffective()
	}
	refreshGenshinFace(scene)
	_ = fairy.UseDevice(func(fairy.GPU) error {
		o.release()
		return nil
	})
	v.revision++
}

// rematchOriginal marks the scene's original model stale after a mesh gained or lost all of its triangles, which
// changes the parts it covers, and cancels a build that read the meshes before. The next syncOriginal builds a
// replacement.
func (v *ModelViewer) rematchOriginal(scene *viewerScene) {
	v.cancelOriginal()
	scene.originalStale = true
	refreshGenshinFace(scene)
}

// refreshGenshinFace sets whether a GIMI scene draws a face: a mesh with triangles or a shown part of the original
// model marked as one.
func refreshGenshinFace(scene *viewerScene) {
	if string(scene.transport.MaterialProfile) != gimiProfile {
		return
	}
	scene.genshinFace = slices.ContainsFunc(scene.meshes, func(m *viewerMesh) bool {
		return m.toonFace && m.info.IndexCount > 0
	})
	if o := scene.original; o != nil && !scene.genshinFace {
		scene.genshinFace = slices.ContainsFunc(o.parts, func(part *viewerOriginalPart) bool {
			return part.shown && part.mesh.toonFace
		})
	}
}

// viewerOriginalSource is what the original model's match reads of a scene mesh: its base positions and UVs when
// loaded, else its transport to read them from, and which texture slots its mod leaves empty.
type viewerOriginalSource struct {
	info      modelviewer.ModelViewerMeshTransport
	averaged  bool
	positions []float32
	uvs       []float32
	empty     [fillSlots]bool
}

func newOriginalSource(mesh *viewerMesh) viewerOriginalSource {
	source := viewerOriginalSource{info: mesh.info, averaged: mesh.averagedOutline}
	if !mesh.unloaded && !mesh.cpuDropped && mesh.positions != nil {
		source.positions, source.uvs = mesh.positions, mesh.uvs
	}
	return source
}

// matchMesh is the mesh as the original model's match reads it, read from its transport when not loaded.
func (s viewerOriginalSource) matchMesh(ctx context.Context, read viewerReader) (modelviewer.OriginalMatchMesh, error) {
	positions, uvs := s.positions, s.uvs
	if positions == nil && s.info.GeometryURL != "" {
		decoded, err := readViewerMesh(ctx, read, s.info, s.averaged)
		if err != nil {
			return modelviewer.OriginalMatchMesh{}, fmt.Errorf("mesh %s: %w", s.info.ID, err)
		}
		positions, uvs = decoded.positions, decoded.uvs
	}
	mesh := modelviewer.OriginalMatchMesh{
		Positions: positions, UVs: make([]float32, len(uvs)/2), Form: s.info.Form, Conditions: s.info.Conditions,
	}
	for v := range len(uvs) / 4 {
		mesh.UVs[v*2], mesh.UVs[v*2+1] = uvs[v*4], uvs[v*4+1]
	}
	return mesh, nil
}

// loadOriginal builds the original model of key on a background goroutine. previous is the scene's stale original,
// or nil: it keeps drawing until the build replaces it, lends its model data, and the parts the user showed or hid
// stay so.
func (v *ModelViewer) loadOriginal(key viewerCharacterKey, c *viewerCharacter, previous *viewerOriginal) {
	scene := key.scene
	ctx, cancel := context.WithCancel(v.characterDataContext())
	v.cancelOriginal()
	v.originalCancel, v.originalLoading = cancel, key
	scene.originalStale = false
	v.revision++

	toggled := map[int]bool{}
	if previous != nil {
		for _, part := range previous.parts {
			if !part.head && part.shown != part.kept {
				toggled[part.index] = part.shown
			}
		}
	}

	sources := make([]viewerOriginalSource, len(scene.meshes))
	for i, mesh := range scene.meshes {
		info := mesh.info
		sources[i] = newOriginalSource(mesh)
		keys := [fillSlots]*string{
			info.TexKey, info.NormalMapKey, info.LightMapKey, info.MaterialMapKey,
			info.FaceSDFMapKey, info.HighlightMapKey, info.RampMapKey,
		}
		// A part that offers texture choices takes fills where its game textures leave a slot empty, whichever
		// choice it shows now; fillState draws a chosen texture over the fill.
		if game, ok := scene.gameTextures(i); ok {
			keys[fillDiffuse], keys[fillNormal], keys[fillLight], keys[fillMaterial] =
				game.TexKey, game.NormalMapKey, game.LightMapKey, game.MaterialMapKey
		}
		for slot, own := range keys {
			// A Blender scene names images whose pixels may not have arrived; a mod's missing texture failed to load.
			_, loaded := scene.transport.Textures[deref(own)]
			sources[i].empty[slot] = deref(own) == "" || v.blender != nil && !loaded
		}
	}
	input := viewerOriginalInput{
		sources:       sources,
		faceMorphs:    len(scene.transport.FaceMorphs) != 0,
		faces:         map[string]modelviewer.ModelViewerTextureTransport{},
		profile:       string(scene.transport.MaterialProfile),
		reconstruct:   scene.transport.NormalXYReconstruct,
		bangOverrides: c.game == "GIMI" && scene.transport.HasGenshinBangOverrides(c.ID),
	}
	if previous != nil && previous.character == key.character {
		input.data = previous.data
	}
	for key := range viewerFaceOnlyTextures(&scene.transport) {
		if entry, ok := scene.transport.Textures[key]; ok {
			input.faces[key] = entry
		}
	}
	run := v.downloads.begin(downloadOriginal, v.poster())
	tools, read, log := v.tools, v.read, v.log
	post := v.previewJob(fairy.Go)
	go func() {
		o, missing, err := buildViewerOriginal(ctx, tools, read, log, input, c, run)
		post(func() {
			run.end()
			current := v.originalLoading == key && ctx.Err() == nil && v.scene == scene && !v.closed
			if current {
				defer v.prepareWallpaper()
			}
			if !current || err != nil {
				if o != nil {
					_ = fairy.UseDevice(func(fairy.GPU) error {
						o.release()
						return nil
					})
				}
				if current {
					v.originalCancel, v.originalLoading, v.originalFailed = nil, viewerCharacterKey{}, key
					cancel()
					v.reportOriginalError(err, c)
					v.revision++
				}
				return
			}
			v.originalCancel, v.originalLoading = nil, viewerCharacterKey{}
			cancel()
			o.ctx, o.cancel = context.WithCancel(v.characterDataContext())
			o.scene = scene
			old := scene.original
			if old != nil {
				_ = fairy.UseDevice(func(fairy.GPU) error {
					old.release()
					return nil
				})
			}
			scene.setOriginal(o)
			v.textureUpgradesPending = true
			if len(o.sharedOverrides) > 0 || old != nil && len(old.sharedOverrides) > 0 {
				v.refreshIneffective()
			}
			for _, part := range o.parts {
				if shown, ok := toggled[part.index]; ok && !part.head && shown != part.shown {
					v.toggleOriginalPart(o, part)
				}
			}
			if !scene.waiting {
				form := v.shownForm()
				resolved, states := v.presentedState(form)
				v.updateOriginalVisibility(o, resolved, states, form)
			}
			refreshGenshinFace(scene)
			if missing > 0 {
				v.showOriginalTexturesMissing()
			}
			v.revision++
		})
	}()
}

func (v *ModelViewer) reportOriginalError(err error, c *viewerCharacter) {
	if err == nil || infra.IsCancellationError(err) {
		return
	}
	err = infra.ReportError(v.log, err, "ModelViewer.characterOriginal", infra.Diagnostic{
		Operation: "load-character-original",
		Fields:    map[string]any{"modPath": v.path, "game": c.game, "character": c.ID},
	})
	v.toasts.Show(kit.ToastError, T("page.tools.model_viewer.toast.original_error"), err.Error())
}

type viewerOriginalTools interface {
	LoadCharacterOriginal(
		context.Context, string, string, modelviewer.CharacterFileProgress,
	) (*modelviewer.CharacterOriginal, error)
	LoadCharacterOriginalTexture(
		context.Context, modelviewer.CharacterOriginalTexture, modelviewer.CharacterFileProgress,
	) (*image.NRGBA, error)
	ViewerTextureDDS(context.Context, [32]byte, uint32, uint32, func() ([]byte, error)) ([]byte, error)
}

// viewerOriginalInput is what building the original model reads of the scene: its meshes, the face textures only the
// original model's face shows, the material profile, and whether normal maps keep only X and Y.
type viewerOriginalInput struct {
	props         bool
	sources       []viewerOriginalSource
	faceMorphs    bool
	faces         map[string]modelviewer.ModelViewerTextureTransport
	profile       string
	reconstruct   bool
	bangOverrides bool
	// data is the character's original model when an earlier build loaded it, or nil.
	data *modelviewer.CharacterOriginal
}

// buildViewerOriginal loads the character's original model, matches it against the mod's meshes, and uploads the
// parts the viewer may draw with the textures they and the mod's empty slots take, and the mod's face textures. run
// receives the progress of the files it downloads.
func buildViewerOriginal(
	ctx context.Context,
	tools viewerOriginalTools,
	read viewerReader,
	log *infra.Log,
	input viewerOriginalInput,
	c *viewerCharacter,
	run viewerDownloadRun,
) (*viewerOriginal, int, error) {
	sources, profile, reconstruct, data := input.sources, input.profile, input.reconstruct, input.data
	if data == nil {
		var err error
		if data, err = tools.LoadCharacterOriginal(ctx, c.game, c.ID, run.report); err != nil {
			return nil, 0, err
		}
	}
	meshes := make([]modelviewer.OriginalMatchMesh, len(sources))
	for i, source := range sources {
		var err error
		if meshes[i], err = source.matchMesh(ctx, read); err != nil {
			return nil, 0, err
		}
	}
	var match modelviewer.OriginalMatch
	if input.props {
		for index := range data.Parts {
			match.KeptParts = append(match.KeptParts, index)
		}
	} else {
		var err error
		match, err = modelviewer.MatchCharacterOriginal(ctx, data, meshes)
		if err != nil {
			return nil, 0, err
		}
	}

	o := &viewerOriginal{
		log: log, character: c.styleKey(), data: data, fills: map[int]viewerTextureFill{},
		textures:       map[string]viewerTextureGPU{},
		genshinMatches: match.GenshinMaterials,
	}
	if slices.ContainsFunc(
		sources,
		func(source viewerOriginalSource) bool { return source.info.ZZMISkinTextures != nil },
	) {
		meshInfo := make([]modelviewer.ModelViewerMeshTransport, len(sources))
		for i, source := range sources {
			meshInfo[i] = source.info
		}
		o.sharedOverrides = modelviewer.MatchZZMISharedTextures(data, match.Sources, meshInfo)
	}
	isBang := func(index int) bool {
		return data.Game == "GIMI" && index >= 0 && data.Parts[index].Role == modelviewer.OriginalRoleHair &&
			data.Parts[index].Mesh == "Bang"
	}
	allHairDraws := make(map[string][]int)
	conditionalHair := make(map[string]bool)
	alwaysHiddenHair := make(map[string]bool)
	for mesh, source := range match.Sources {
		if isBang(source) {
			o.bangMeshes = append(o.bangMeshes, mesh)
		}
		if data.Game == "ZZMI" && source >= 0 && data.Parts[source].Role == modelviewer.OriginalRoleHair {
			name := data.Parts[source].Mesh
			allHairDraws[name] = append(allHairDraws[name], mesh)
			override := sources[mesh].info.OriginalHairOverride
			if len(override) > 0 {
				if len(override[0]) > 0 {
					conditionalHair[name] = true
				} else {
					alwaysHiddenHair[name] = true
				}
			}
		}
	}
	hairDraws := make(map[string][]int)
	for name, draws := range allHairDraws {
		if conditionalHair[name] && !alwaysHiddenHair[name] {
			hairDraws[name] = draws
		}
	}
	dynamicBangs := input.bangOverrides || len(o.bangMeshes) != 0
	fail := func(err error) (*viewerOriginal, int, error) {
		o.release()
		return nil, 0, err
	}
	// requests are the textures loaded now; a hidden part keeps those only it uses in its own pending requests.
	requests := map[string]originalTextureRequest{}
	request := func(into map[string]originalTextureRequest, part, role int) string {
		if role == fillRamp && efmiStockMaterials()[data.Parts[part].Material].NoRamp {
			return ""
		}
		texture, ok := data.Texture(part, fillRoles[role])
		if !ok {
			return ""
		}
		key := originalTextureKey(texture)
		if _, requested := requests[key]; requested {
			into = requests
		}
		addTextureRequest(into, key, originalTextureRequest{
			texture: texture,
			srgb:    role == fillDiffuse,
			normal:  role == fillNormal,
			lut:     texture.LUT,
			dataMap: role != fillDiffuse,
		})
		return key
	}
	requestDataMap := func(texture modelviewer.CharacterOriginalTexture) string {
		key := originalTextureKey(texture)
		addTextureRequest(requests, key, originalTextureRequest{texture: texture, dataMap: true})
		return key
	}
	for _, part := range data.Parts {
		if atlas, ok := part.AhaExpressionAtlas(); ok {
			o.expressionAtlas = requestDataMap(atlas)
		}
		if part.Material == "Nihilux_10_Mat_EyeSpecular" {
			if t, ok := part.Textures["_MainTex"]; ok {
				o.eyeSpecular = requestDataMap(t)
			}
		}
	}
	for i, part := range match.Sources {
		if part < 0 {
			continue
		}
		if surface := originalEFMISurface(data, part, requests); surface != nil {
			if o.efmiSurfaces == nil {
				o.efmiSurfaces = make(map[int]*efmiSurface)
			}
			o.efmiSurfaces[i] = surface
		}
		var fill viewerTextureFill
		for slot := range fillSlots {
			if sources[i].empty[slot] {
				fill[slot] = request(requests, part, slot)
			}
		}
		if fill != (viewerTextureFill{}) {
			o.fills[i] = fill
		}
	}

	add := func(index int, head, kept, bang bool) {
		part := data.Parts[index]
		var hairReplacements []int
		if part.Role == modelviewer.OriginalRoleHair {
			hairReplacements = hairDraws[part.Mesh]
		}
		mesh := originalViewerMesh(part, data.Game)
		shown := head || kept
		into := requests
		var pending map[string]originalTextureRequest
		if !shown || bang || len(hairReplacements) > 0 {
			pending = map[string]originalTextureRequest{}
			into = pending
		}
		mesh.efmiSurface = originalEFMISurface(data, index, into)
		for slot := range fillSlots {
			if key := request(into, index, slot); key != "" {
				*stateKey(&mesh.state, slot) = key
			}
		}
		if part.Role == modelviewer.OriginalRoleFace && head {
			if texture, ok := data.Texture(index, modelviewer.OriginalTextureFaceLight); ok {
				o.faceLight = requestDataMap(texture)
			}
			if texture, ok := data.Texture(index, modelviewer.OriginalTextureFaceShadow); ok {
				o.faceShadow = requestDataMap(texture)
			}
		}
		if len(pending) == 0 {
			pending = nil
		}
		originalPart := &viewerOriginalPart{
			index: index, head: head, kept: kept, shown: shown, bang: bang, label: originalPartLabel(part), mesh: mesh,
			pending: pending, hairReplacements: hairReplacements, hairBlocked: len(hairReplacements) > 0,
			headReplacements: match.HeadReplacements[index],
		}
		o.parts = append(o.parts, originalPart)
		if part.Effect != nil {
			if mask, ok := part.Textures["_MaskTex"]; ok {
				originalPart.effectMask = requestDataMap(mask)
			}
			o.effects = append(o.effects, len(o.parts)-1)
		}
		if bang {
			o.bangs = append(o.bangs, originalPart)
			o.bangBlocked = true
		}
	}
	for _, index := range match.HeadParts {
		add(index, true, false, false)
	}
	if slices.ContainsFunc(match.HeadParts, func(index int) bool {
		return data.Parts[index].Role == modelviewer.OriginalRoleFace
	}) {
		for _, index := range match.OverlayParts {
			add(index, true, false, false)
		}
	}
	for _, index := range match.KeptParts {
		add(index, false, true, isBang(index))
	}
	for _, index := range match.AbsentParts {
		part := data.Parts[index]
		dynamicHair := part.Role == modelviewer.OriginalRoleHair && len(hairDraws[part.Mesh]) > 0
		if (!isBang(index) || !dynamicBangs) && !dynamicHair {
			add(index, false, false, false)
		}
	}
	if dynamicBangs || len(hairDraws) > 0 {
		for index, part := range data.Parts {
			bang := dynamicBangs && isBang(index)
			hair := part.Role == modelviewer.OriginalRoleHair && len(hairDraws[part.Mesh]) > 0
			if (bang || hair) && !slices.Contains(match.KeptParts, index) {
				add(index, false, true, bang)
			}
		}
	}
	// Absent parts load their textures apart, so each pending request carries the flags of every part sharing it.
	shared := maps.Clone(requests)
	for _, part := range o.parts {
		for key, req := range part.pending {
			addTextureRequest(shared, key, req)
		}
	}
	for _, part := range o.parts {
		for key := range part.pending {
			part.pending[key] = shared[key]
		}
	}
	for key := range requests {
		requests[key] = shared[key]
	}
	slices.SortStableFunc(o.effects, func(a, b int) int {
		return cmp.Compare(data.Parts[o.parts[a].index].Effect.Order, data.Parts[o.parts[b].index].Effect.Order)
	})
	shadeWithFace(o.parts, data)
	markOriginalMeshes(o.parts, profile)
	o.prepareMorphs()

	generations := map[uint64]bool{}
	for _, part := range o.parts {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		upload := part.mesh.upload()
		upload.static = len(part.weights) == 0 && (!part.head || !input.faceMorphs)
		buffers, generation, err := uploadViewerMesh(upload)
		if err != nil {
			return fail(fmt.Errorf("upload original part %s: %w", part.label, err))
		}
		part.gpu, generations[generation] = buffers, true
	}

	var textures, faceTextures map[string]viewerTextureGPU
	var textureGenerations, faceGenerations map[uint64]bool
	var failed map[string]originalTextureRequest
	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() error {
		var err error
		textures, textureGenerations, failed, err = loadOriginalTextures(
			groupCtx,
			tools,
			log,
			requests,
			reconstruct,
			run,
		)
		return err
	})
	group.Go(func() error {
		var err error
		faceTextures, faceGenerations, err = uploadViewerTextures(
			groupCtx, read, nil, log, input.faces, nil, reconstruct, nil,
		)
		return err
	})
	if err := group.Wait(); err != nil {
		// Each load releases its own uploads when it fails, so only the one that finished holds any.
		for _, texture := range textures {
			texture.release()
		}
		for _, texture := range faceTextures {
			texture.release()
		}
		return fail(err)
	}
	o.textures, o.reconstruct = textures, reconstruct
	for key, texture := range faceTextures {
		previous := o.textures[key]
		o.textures[key] = texture
		previous.release()
	}
	maps.Copy(generations, textureGenerations)
	maps.Copy(generations, faceGenerations)
	o.generation = fairy.DeviceGeneration()
	if len(generations) == 1 {
		for generation := range generations {
			o.generation = generation
		}
	} else if len(generations) > 1 {
		o.generation = 0
	}
	return o, len(failed), nil
}

// viewerFaceOnlyTextures lists the face textures of transport that no mesh draws with. Only the original model's face
// shows them, so they load with it.
func viewerFaceOnlyTextures(transport *modelviewer.ModelViewerTransport) map[string]bool {
	faces := map[string]bool{}
	for _, face := range transport.FaceTextures {
		if face.TexKey != nil {
			faces[*face.TexKey] = true
		}
		for _, variant := range face.Variants {
			faces[variant.TexKey] = true
		}
	}
	if len(faces) == 0 {
		return nil
	}
	for _, mesh := range transport.Meshes {
		for _, key := range []*string{
			mesh.TexKey, mesh.NormalMapKey, mesh.LightMapKey, mesh.MaterialMapKey, mesh.CutoutMapKey,
			mesh.HighlightMapKey, mesh.RampMapKey, mesh.FaceSDFMapKey,
		} {
			if key != nil {
				delete(faces, *key)
			}
		}
		for _, variants := range [][]modelviewer.ModelViewerTextureVariant{
			mesh.TextureVariants, mesh.NormalMapVariants, mesh.LightMapVariants, mesh.MaterialMapVariants,
			mesh.CutoutMapVariants,
		} {
			for _, variant := range variants {
				delete(faces, variant.TexKey)
			}
		}
	}
	return faces
}

// addTextureRequest adds req to into, or widens the request already under key: a texture several slots share takes
// the flags each slot needs, and each flag acts only in its own slot.
func addTextureRequest(into map[string]originalTextureRequest, key string, req originalTextureRequest) {
	if have, ok := into[key]; ok {
		have.srgb, have.normal = have.srgb || req.srgb, have.normal || req.normal
		have.dataMap = have.dataMap || req.dataMap
		into[key] = have
		return
	}
	into[key] = req
}

// originalDecodeJobs bounds the original textures decoded at once; each holds one or two full-size images.
const originalDecodeJobs = 2

// loadOriginalTextures loads and uploads the requested textures. Those that cannot be loaded are left out, logged
// together and returned as failed; the load fails only when cancelled or the device cannot be used, and then
// releases what it uploaded. run receives the progress of the files it downloads.
func loadOriginalTextures(
	ctx context.Context,
	tools viewerOriginalTools,
	log *infra.Log,
	requests map[string]originalTextureRequest,
	reconstruct bool,
	run viewerDownloadRun,
) (textures map[string]viewerTextureGPU, generations map[uint64]bool, failed map[string]originalTextureRequest,
	err error,
) {
	textures, generations = make(map[string]viewerTextureGPU, len(requests)), map[uint64]bool{}
	failed = map[string]originalTextureRequest{}
	for _, req := range requests {
		run.expect(req.texture.Color.File, req.texture.Color.Size)
		if alpha := req.texture.Alpha; alpha != nil {
			run.expect(alpha.File, alpha.Size)
		}
	}
	var batch infra.DiagnosticBatch
	var mu sync.Mutex
	fail := func(key string, req originalTextureRequest, err error) {
		batch.Add(fmt.Errorf("texture %s (%s): %w", req.texture.Name, req.texture.Color.File, err))
		mu.Lock()
		failed[key] = req
		mu.Unlock()
	}
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(originalDecodeJobs)
	for key, req := range requests {
		group.Go(func() error {
			image, err := tools.LoadCharacterOriginalTexture(groupCtx, req.texture, run.report)
			if err != nil {
				if groupCtx.Err() != nil {
					return groupCtx.Err()
				}
				if errors.Is(err, modelviewer.ErrCharacterDownloadDeclined) {
					return nil
				}
				if infra.IsCancellationError(err) {
					return err
				}
				fail(key, req, err)
				return nil
			}
			if req.lut {
				if image, err = originalLUTWhite(image); err != nil {
					fail(key, req, err)
					return nil
				}
			}
			texture := originalTextureData(image, req, reconstruct)
			color := req.srgb && !req.dataMap && !req.lut && min(texture.width, texture.height) >= 512
			uploaded, generation, err := texture.uploadPrepared(groupCtx, tools.ViewerTextureDDS, log, color)
			if err != nil {
				if generation == 0 {
					return err
				}
				fail(key, req, fmt.Errorf("upload: %w", err))
				return nil
			}
			mu.Lock()
			defer mu.Unlock()
			generations[generation] = true
			textures[key] = uploaded
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		for _, texture := range textures {
			texture.release()
		}
		if ctx.Err() != nil {
			return nil, nil, nil, ctx.Err()
		}
		return nil, nil, nil, err
	}
	batch.Report(log, "ModelViewer.characterOriginal", "load-character-original-textures")
	return textures, generations, failed, nil
}

func (v *ModelViewer) updateOriginalVisibility(
	o *viewerOriginal,
	state map[string]any,
	meshes []modelviewer.ViewerMeshState,
	form string,
) {
	if o == nil {
		return
	}
	if o.scene != nil && len(o.scene.transport.FaceMorphs) != 0 {
		active := o.scene.transport.ResolveFaceMorphs(state, form)
		if !slices.Equal(o.faceMorphs, active) {
			o.faceMorphs = active
			for _, part := range o.parts {
				if part.head {
					source := o.data.Parts[part.index]
					part.mesh.positions, part.mesh.state.OffsetY = o.data.FacePositions(source, active)
					part.morphGeometry(source.Targets)
				}
			}
		}
	}
	if len(o.sharedOverrides) > 0 && o.sharedFills == nil {
		o.sharedFills = make(map[int]viewerTextureFill, len(o.sharedOverrides))
	}
	for mesh, overrides := range o.sharedOverrides {
		var fill viewerTextureFill
		for _, override := range overrides {
			if slot := slices.Index(fillRoles[:], override.Role); slot >= 0 {
				fill[slot] = override.Resolve(state)
			}
		}
		o.sharedFills[mesh] = fill
	}
	for _, part := range o.parts {
		blocked := slices.ContainsFunc(part.hairReplacements, func(index int) bool {
			return index < len(meshes) && (meshes[index].Visible || meshes[index].OriginalHairHidden)
		})
		if blocked != part.hairBlocked {
			part.hairBlocked = blocked
			v.loadOriginalPartTextures(o, part)
		}
	}
	if len(o.bangs) == 0 {
		return
	}
	blocked := o.scene.transport.OverridesGenshinBangs(o.data.Character, state, form) ||
		slices.ContainsFunc(o.bangMeshes, func(index int) bool {
			return index < len(meshes) && meshes[index].Visible
		})
	if blocked == o.bangBlocked {
		return
	}
	o.bangBlocked = blocked
	if !blocked {
		for _, part := range o.bangs {
			v.loadOriginalPartTextures(o, part)
		}
	}
}

func (o *viewerOriginal) shows(part *viewerOriginalPart) bool {
	if !part.shown || part.hairBlocked || part.bang && o.bangBlocked {
		return false
	}
	if part.head && part.mesh.overlayShadow {
		return slices.ContainsFunc(o.parts, func(face *viewerOriginalPart) bool {
			return face.mesh.efmiFace && o.shows(face)
		})
	}
	return o.scene == nil || !slices.ContainsFunc(part.headReplacements, func(index int) bool {
		return index < len(o.scene.meshes) && o.scene.meshes[index].state.Visible
	})
}

func (v *ModelViewer) toggleOriginalPart(o *viewerOriginal, part *viewerOriginalPart) {
	part.shown = !part.shown
	v.revision++
	v.loadOriginalPartTextures(o, part)
}

func (v *ModelViewer) loadOriginalPartTextures(o *viewerOriginal, part *viewerOriginalPart) {
	if !o.shows(part) || o.ctx == nil {
		return
	}
	requests := map[string]originalTextureRequest{}
	for key, req := range part.pending {
		if _, ok := o.textures[key]; ok {
			delete(part.pending, key)
		} else if !o.inflight[key] {
			requests[key] = req
		}
	}
	if len(requests) == 0 {
		return
	}
	if o.inflight == nil {
		o.inflight = map[string]bool{}
	}
	for key := range requests {
		o.inflight[key] = true
	}
	ctx, tools, log, reconstruct := o.ctx, v.tools, v.log, o.reconstruct
	run := v.downloads.begin(downloadOriginal, v.poster())
	post := v.previewJob(fairy.Go)
	go func() {
		textures, generations, failed, err := loadOriginalTextures(ctx, tools, log, requests, reconstruct, run)
		post(func() {
			run.end()
			defer v.prepareWallpaper()
			for key := range requests {
				delete(o.inflight, key)
			}
			current := err == nil && ctx.Err() == nil && v.scene != nil && v.scene.original == o &&
				(len(generations) == 0 || len(generations) == 1 && generations[o.generation])
			for key, texture := range textures {
				if _, ok := o.textures[key]; ok || !current {
					texture.release()
					continue
				}
				o.textures[key] = texture
				v.textureUpgradesPending = v.textureUpgradesPending || texture.upgrade != nil
			}
			if !current {
				return
			}
			for _, part := range o.parts {
				for key := range part.pending {
					if _, ok := o.textures[key]; ok {
						delete(part.pending, key)
					}
				}
			}
			if len(failed) > 0 {
				v.showOriginalTexturesMissing()
			}
			v.revision++
		})
	}()
}

func (v *ModelViewer) showOriginalTexturesMissing() {
	v.toasts.Show(kit.ToastWarning, T("page.tools.model_viewer.toast.original_textures_missing"), "")
}

type originalTextureRequest struct {
	texture           modelviewer.CharacterOriginalTexture
	srgb, normal, lut bool
	dataMap           bool
}

func originalTextureKey(texture modelviewer.CharacterOriginalTexture) string {
	key := "original:" + texture.Color.File
	if texture.Alpha != nil {
		key += "+" + texture.AlphaChannel + ":" + texture.Alpha.File
	}
	if texture.LUT {
		key += "#lut"
	}
	return key
}

// originalLUTWhite reduces a colour LUT to a one-pixel image of its output for white. The LUT file lays out n blue
// slices of n×n side by side, red rising across each slice and green toward the top row. LoadCharacterOriginalTexture
// flips the rows, so white is the last column of the last row.
func originalLUTWhite(img *image.NRGBA) (*image.NRGBA, error) {
	width, height := img.Rect.Dx(), img.Rect.Dy()
	if height < 2 || width != height*height {
		return nil, fmt.Errorf("colour LUT is %dx%d, want n²×n", width, height)
	}
	at := img.PixOffset(img.Rect.Max.X-1, img.Rect.Max.Y-1)
	out := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	copy(out.Pix, img.Pix[at:at+4])
	return out, nil
}

func originalTextureData(img *image.NRGBA, req originalTextureRequest, reconstruct bool) *viewerTextureData {
	texture := &viewerTextureData{
		format:       d3d.FORMAT_R8G8B8A8_UNORM,
		width:        uint32(img.Rect.Dx()),
		height:       uint32(img.Rect.Dy()),
		mips:         [][]byte{img.Pix},
		pitches:      []uint32{uint32(img.Stride)},
		generateMips: true,
		sourceFormat: "rgba8-unorm",
		wwmiFTM:      modelviewer.IsWWMIFTM(req.texture.Name),
	}
	if req.srgb {
		texture.flags |= viewerFlagDiffuseSRGB
	}
	if req.normal && reconstruct {
		texture.normalMode = 1
	}
	return texture
}

// originalPartLabel names a part in the menu by its material, or its mesh when the material has no name.
func originalPartLabel(part modelviewer.CharacterOriginalPart) string {
	if part.Material != "" {
		return part.Material
	}
	return part.Mesh
}

// stateKey is the field of a mesh state that holds the texture of a fill slot.
func stateKey(state *modelviewer.ViewerMeshState, slot int) *string {
	switch slot {
	case fillNormal:
		return &state.NormalMapKey
	case fillLight:
		return &state.LightMapKey
	case fillMaterial:
		return &state.MaterialMapKey
	case fillFaceSDF:
		return &state.FaceSDFMapKey
	case fillHighlight:
		return &state.HighlightMapKey
	case fillRamp:
		return &state.RampMapKey
	}
	return &state.TexKey
}

// originalViewerMesh lays out a part of the original model as a scene mesh, shown and drawn whole.
func originalViewerMesh(part modelviewer.CharacterOriginalPart, game string) *viewerMesh {
	vertices := len(part.Positions) / 3
	mesh := &viewerMesh{
		info: modelviewer.ModelViewerMeshTransport{
			ID: "original:" + part.Mesh + ":" + part.Material, Component: part.Mesh, VertexCount: vertices,
			IndexCount: len(part.Indices),
		},
		vertexCount: vertices, variants: map[int]*viewerPositionGeometry{}, averagedOutline: true,
		positions: part.Positions, normals: part.Normals, indices: part.Indices,
	}
	if len(mesh.normals) != len(mesh.positions) {
		mesh.normals = vertexNormals(mesh.positions, mesh.indices)
	}
	uv1 := part.UVs1
	mesh.hasUV1 = len(uv1) == vertices*2
	if !mesh.hasUV1 {
		uv1 = part.UVs
	}
	mesh.uvs = make([]float32, vertices*4)
	for v := range vertices {
		if len(part.UVs) == vertices*2 {
			copy(mesh.uvs[v*4:v*4+2], part.UVs[v*2:v*2+2])
		}
		if len(uv1) == vertices*2 {
			copy(mesh.uvs[v*4+2:v*4+4], uv1[v*2:v*2+2])
		}
	}
	tangents := part.Tangents
	if len(tangents) != vertices*4 {
		tangents = nil
	}
	colors := part.Colors
	if len(colors) != vertices*4 {
		colors = nil
	}
	if _, ok := part.AhaExpressionAtlas(); ok {
		mesh.info.AhaHead = modelviewer.AhaFace
	} else if part.Material == "Nihilux_10_Mat_EyeSpecular" {
		mesh.info.AhaHead = modelviewer.AhaEyeSpecular
	}
	mesh.hasTangents, mesh.hasColors = tangents != nil, colors != nil
	mesh.tangentUsable = usableTangentFrame(tangents, mesh.normals, nil)
	mesh.faceForward = meanNormal(mesh.normals)
	outline := viewerOutline(false, mesh.positions, mesh.normals, tangents)
	mesh.extra = viewerVertexExtras(tangents, outline, colors, vertices)
	mesh.baseExtra = mesh.extra
	mesh.current, mesh.geometryKey = interleaveViewerGeometry(mesh.positions, mesh.normals), baseGeometryKey
	mesh.state = modelviewer.ViewerMeshState{Visible: true, PositionVariant: -1}
	switch part.Role {
	case modelviewer.OriginalRoleFace:
		mesh.toonFace = true
	case modelviewer.OriginalRoleHair:
		mesh.toonHair = true
	case modelviewer.OriginalRoleEye:
		mesh.toonEye = true
	case modelviewer.OriginalRoleBody:
		if game == "GIMI" {
			mesh.genshinMaterial = genshinMaterialRole(part.Material)
		}
	}
	mesh.layer = part.Layer
	if game == "EFMI" {
		efmiOriginalMaterial(mesh, part)
		mesh.efmiHead, mesh.efmiFace = modelviewer.IsHeadRole(part.Role), part.Role == modelviewer.OriginalRoleFace
		if mesh.efmiFace {
			mesh.measureEFMIFace()
		}
	}
	return mesh
}

// shadeWithFace shades the parts that share a face part's material or face map, such as Genshin's eye area and
// brows, as one face facing the mean of their normals, so the face map's shadow edge runs across them without a seam.
func shadeWithFace(parts []*viewerOriginalPart, data *modelviewer.CharacterOriginal) {
	var faces []*viewerMesh
	var normals []float32
	for _, part := range parts {
		if data.FaceShaded(part.index) {
			part.mesh.toonFace, part.mesh.toonEye = true, false
			faces = append(faces, part.mesh)
			normals = append(normals, part.mesh.normals...)
		}
	}
	forward := meanNormal(normals)
	for _, mesh := range faces {
		if mesh.efmiRight.dot(mesh.efmiRight) != 0 {
			continue
		}
		mesh.faceForward = forward
	}
}

// markOriginalMeshes applies the marks a profile gives its own parts: a ZZMI face keeps its SDF where a normal map
// would be.
func markOriginalMeshes(parts []*viewerOriginalPart, profile string) {
	for _, part := range parts {
		if profile == zzmiProfile && part.mesh.toonFace {
			part.mesh.normalMapUnused = true
		}
	}
}

// originalDraw is an original part ready to draw: its mesh, the state it draws in, buffers and, under a motion, its
// bone weights and the node turning its face direction.
type originalDraw struct {
	mesh    *viewerMesh
	state   modelviewer.ViewerMeshState
	gpu     viewerMeshGPU
	blend   d3d.ShaderResourceView
	skinned bool
	anchor  int32
}

// draws lists the shown parts with their buffers, making their bone weights for skin's motion on dev when needed.
func (o *viewerOriginal) draws(dev d3d.Device, skin *viewerMotion, generation uint64) []originalDraw {
	if o == nil || o.generation != generation {
		return nil
	}
	o.ensureSkin(dev, skin)
	// A face texture that did not load leaves the face with the original one.
	face := ""
	if s := o.scene; s != nil {
		if _, ok := s.texture(s.faceTexture); ok {
			face = s.faceTexture
		}
	}
	var out []originalDraw
	for i, part := range o.parts {
		if !o.shows(part) || part.gpu.indexCount == 0 {
			continue
		}
		if skin != nil && skin.props == o {
			source := &o.data.Parts[part.index]
			if source.Effect != nil || o.skin[i].view.P == nil || skin.bones[source.PropRoot] == viewerMotionHidden {
				continue
			}
		}
		draw := originalDraw{mesh: part.mesh, state: part.mesh.state, gpu: part.gpu, anchor: -1}
		if face != "" && part.head && part.mesh.toonFace {
			draw.state.TexKey = face
		}
		if i < len(o.skin) && o.skin[i].view.P != nil {
			draw.blend, draw.skinned = o.skin[i].view, true
			draw.anchor = o.anchors[i]
		}
		out = append(out, draw)
	}
	return out
}

// originalMotionNodeMap indexes the motion skeleton's nodes by name (first node wins, matching
// import-character-motion.mjs) and reports whether originalNames matches the skeleton's node layout verbatim.
func originalMotionNodeMap(
	originalNames []string,
	nodes int,
	nodeName func(int) string,
) (map[string]int, bool) {
	byName := make(map[string]int, nodes)
	sameLayout := len(originalNames) == nodes
	for i := range nodes {
		name := nodeName(i)
		if sameLayout && name != originalNames[i] {
			sameLayout = false
		}
		if name != "" {
			if _, ok := byName[name]; !ok {
				byName[name] = i
			}
		}
	}
	return byName, sameLayout
}

func resolveOriginalMotionNode(
	node int32,
	originalNames []string,
	byName map[string]int,
	sameLayout bool,
) (int, bool) {
	if node < 0 || int(node) >= len(originalNames) {
		return -1, false
	}
	if sameLayout {
		return int(node), true
	}
	target, ok := byName[originalNames[node]]
	return target, ok
}

func (o *viewerOriginal) ensureSkin(dev d3d.Device, m *viewerMotion) {
	if o.skinFor == m {
		return
	}
	o.releaseSkin()
	if m == nil {
		return
	}

	o.skinFor = m
	nodes := m.motion.NodeCount()
	byName, sameLayout := originalMotionNodeMap(o.data.NodeNames, nodes, m.motion.NodeName)
	parents := make([]int32, nodes)
	for i := range parents {
		parents[i] = int32(m.motion.NodeParent(i))
	}
	o.skin = make([]viewerSkinBlend, len(o.parts))
	o.anchors = make([]int32, len(o.parts))
	totals := make([]float64, nodes)
	for i, part := range o.parts {
		o.anchors[i] = -1
		source := o.data.Parts[part.index]
		vertices := len(source.Positions) / 3
		if vertices == 0 || len(source.Nodes) != vertices*4 || len(source.Weights) != vertices*4 {
			continue
		}
		clear(totals)
		packed := make([]uint32, vertices*4)
		for v := range vertices {
			var ids [4]uint32
			var weights [4]uint32
			for k := range 4 {
				ids[k] = viewerMotionNoNode
				node := source.Nodes[v*4+k]
				target, ok := int(node), node >= 0
				if m.props != o {
					target, ok = resolveOriginalMotionNode(node, o.data.NodeNames, byName, sameLayout)
				}
				if ok && target < viewerMotionNoNode {
					ids[k] = uint32(target)
					weight := source.Weights[v*4+k]
					weights[k] = uint32(min(max(weight, 0), 1)*65535 + 0.5)
					if target < nodes {
						totals[target] += float64(weight)
					}
				}
			}
			packed[v*4] = ids[0] | ids[1]<<16
			packed[v*4+1] = ids[2] | ids[3]<<16
			packed[v*4+2] = weights[0] | weights[1]<<16
			packed[v*4+3] = weights[2] | weights[3]<<16
		}
		blend, err := uploadViewerSkinBlend(dev, o.generation, packed)
		if err != nil {
			continue
		}
		o.skin[i] = blend
		if m.props != o {
			o.anchors[i] = anchorNode(totals, parents)
		}
	}
}

// fillState returns the state of scene mesh i with the original textures in the slots it fills that have no scene
// texture, such as Blender pixels that have not arrived yet.
func (o *viewerOriginal) fillState(
	i int,
	state modelviewer.ViewerMeshState,
	textures map[string]viewerTextureGPU,
) modelviewer.ViewerMeshState {
	if o == nil {
		return state
	}
	shared := o.sharedFills[i]
	for slot, key := range o.fills[i] {
		if key == "" && shared[slot] == "" {
			continue
		}
		current := stateKey(&state, slot)
		if _, shown := textures[*current]; shown {
			continue
		}
		if fill := viewerFillTextureKey(key, shared[slot], textures); fill != "" {
			*current = fill
		}
	}
	return state
}

func viewerFillTextureKey(stock, shared string, textures map[string]viewerTextureGPU) string {
	if _, loaded := textures[shared]; shared != "" && loaded {
		return shared
	}
	return stock
}

// fillsDiffuse reports whether a loaded texture fills the diffuse slot scene mesh i leaves empty.
func (o *viewerOriginal) fillsDiffuse(i int) bool {
	if o == nil || o.scene == nil || o.scene.gpu == nil {
		return false
	}
	key := viewerFillTextureKey(o.fills[i][fillDiffuse], o.sharedFills[i][fillDiffuse], o.scene.gpu.textures)
	_, ok := o.scene.texture(key)
	return ok
}

// texture looks a texture up among the scene's and then the original model's, while both belong to one device.
func (s *viewerScene) texture(key string) (viewerTextureGPU, bool) {
	if key == "" {
		return viewerTextureGPU{}, false
	}
	if texture, ok := s.gpu.textures[key]; ok {
		return texture, true
	}
	if o := s.original; o != nil && o.generation == s.gpu.generation {
		texture, ok := o.textures[key]
		return texture, ok
	}
	return viewerTextureGPU{}, false
}

// originalMenuItems are the Model menu's entries for the original model: whether it fills the mod, and which of
// the parts the mod lacks it shows.
func (v *ModelViewer) originalMenuItems() []kit.MenuItem {
	if !v.originalDataAvailable() {
		return nil
	}
	enabled := v.originalDataEnabled()
	items := []kit.MenuItem{{Separator: true}, {
		Label: T("page.tools.model_viewer.menu.original_data"), Checkbox: true, Checked: enabled,
		Loading: v.originalCancel != nil,
		OnClick: func() {
			v.originalFailed = viewerCharacterKey{}
			v.characterForms.decided = false
			v.setRenderSetting(setting.KeyModelViewerOriginalData, !enabled)
		},
	}}
	o := (*viewerOriginal)(nil)
	if v.scene != nil {
		o = v.scene.original
	}
	if !enabled || o == nil {
		return items
	}
	var parts []kit.MenuItem
	for _, part := range o.parts {
		if part.head || part.hairBlocked || part.bang && o.bangBlocked {
			continue
		}
		parts = append(parts, kit.MenuItem{
			Label: part.label, Checkbox: true, Checked: part.shown,
			OnClick: func() { v.toggleOriginalPart(o, part) },
		})
	}
	if len(parts) > 0 {
		items = append(items, kit.MenuItem{Label: T("page.tools.model_viewer.menu.original_parts"), Submenu: parts})
	}
	return append(items, v.expressionMenuItems(o)...)
}
