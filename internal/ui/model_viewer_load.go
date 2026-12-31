package ui

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/myparsleycat/fairy"
	"golang.org/x/sync/errgroup"

	"nahida.live/desktop/internal/infra"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

// viewerLoadConcurrency overlaps transfers and decoding without starting every request at once, as the React
// viewer's MODEL_PAYLOAD_LOAD_CONCURRENCY did.
const viewerLoadConcurrency = 8

type viewerReader func(context.Context, string) ([]byte, error)

type viewerLoadStage string

const (
	viewerLoadStageExtract         viewerLoadStage = viewerLoadStage(modelviewer.LoadStageExtract)
	viewerLoadStageDiscover        viewerLoadStage = viewerLoadStage(modelviewer.LoadStageDiscover)
	viewerLoadStageParseINI        viewerLoadStage = viewerLoadStage(modelviewer.LoadStageParseINI)
	viewerLoadStageBuildGeometry   viewerLoadStage = viewerLoadStage(modelviewer.LoadStageBuildGeometry)
	viewerLoadStagePrepareTextures viewerLoadStage = viewerLoadStage(modelviewer.LoadStagePrepareTextures)
	viewerLoadStageWritePayload    viewerLoadStage = viewerLoadStage(modelviewer.LoadStageWritePayload)
	viewerLoadStageLoadScene       viewerLoadStage = "load-scene"
	viewerLoadStageReadMeshes      viewerLoadStage = "read-meshes"
	viewerLoadStageUpload          viewerLoadStage = "upload"
)

type viewerLoadProgress struct {
	stage    viewerLoadStage
	done     int
	total    int
	fraction float64
}

type viewerLoadStageRange struct {
	order int
	start float64
	end   float64
}

var viewerLoadStageRanges = map[viewerLoadStage]viewerLoadStageRange{
	viewerLoadStageExtract:         {order: 0, start: 0, end: 1},
	viewerLoadStageDiscover:        {order: 1, start: 0.02, end: 0.06},
	viewerLoadStageParseINI:        {order: 2, start: 0.06, end: 0.16},
	viewerLoadStageBuildGeometry:   {order: 3, start: 0.16, end: 0.42},
	viewerLoadStagePrepareTextures: {order: 4, start: 0.42, end: 0.62},
	viewerLoadStageWritePayload:    {order: 5, start: 0.62, end: 0.74},
	viewerLoadStageLoadScene:       {order: 5, start: 0.06, end: 0.50},
	viewerLoadStageReadMeshes:      {order: 6, start: 0.74, end: 0.86},
	viewerLoadStageUpload:          {order: 7, start: 0.86, end: 0.98},
}

const viewerLoadProgressInterval = 40 * time.Millisecond

// viewerLoadTracker maps stage progress from background workers onto a monotonic overall fraction
// and coalesces UI thread updates so rapid worker completions do not flood window rebuilds.
type viewerLoadTracker struct {
	mu         sync.Mutex
	hasArchive bool
	latest     viewerLoadProgress
	dirty      bool
	pending    bool
	lastPost   time.Time
	timer      *time.Timer
	timerGen   uint64
	stopped    bool
	now        func() time.Time
	afterFunc  func(time.Duration, func()) *time.Timer
	post       func(func())
	apply      func(viewerLoadProgress)
}

func newViewerLoadTracker(post func(func()), apply func(viewerLoadProgress)) *viewerLoadTracker {
	return &viewerLoadTracker{
		now:       time.Now,
		afterFunc: time.AfterFunc,
		post:      post,
		apply:     apply,
	}
}

func (t *viewerLoadTracker) stopTimerLocked() {
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	t.timerGen++
}

func (t *viewerLoadTracker) stop() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.stopped = true
	t.stopTimerLocked()
	t.mu.Unlock()
}

func (t *viewerLoadTracker) report(stage viewerLoadStage, done, total int) {
	if t == nil {
		return
	}
	spec, ok := viewerLoadStageRanges[stage]
	if !ok {
		return
	}

	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		return
	}
	prev := t.latest
	prevSpec := viewerLoadStageRanges[prev.stage]
	if spec.order < prevSpec.order {
		t.mu.Unlock()
		return
	}

	total = max(total, 0)
	if total == 0 {
		done = 0
	} else {
		done = min(max(done, 0), total)
	}

	stageChanged := stage != prev.stage
	if !stageChanged && total == prev.total && done < prev.done {
		done = prev.done
	}

	stageFraction := 0.0
	if total > 0 {
		stageFraction = float64(done) / float64(total)
	}
	fraction := spec.start + (spec.end-spec.start)*stageFraction
	const extractionShare = 0.25
	if stage == viewerLoadStageExtract {
		t.hasArchive = true
		fraction *= extractionShare
	} else if t.hasArchive {
		fraction = extractionShare + (1-extractionShare)*fraction
	}
	fraction = min(max(prev.fraction, fraction), 1)
	next := viewerLoadProgress{
		stage:    stage,
		done:     done,
		total:    total,
		fraction: fraction,
	}
	if next == prev {
		t.mu.Unlock()
		return
	}
	t.latest = next
	t.dirty = true

	if t.pending || t.post == nil {
		t.mu.Unlock()
		return
	}
	now := t.now()
	elapsed := now.Sub(t.lastPost)
	urgent := stageChanged || (total > 0 && done >= total) || t.lastPost.IsZero() ||
		elapsed >= viewerLoadProgressInterval
	if !urgent {
		if t.timer == nil {
			t.timerGen++
			gen := t.timerGen
			t.timer = t.afterFunc(viewerLoadProgressInterval-elapsed, func() { t.onTimer(gen) })
		}
		t.mu.Unlock()
		return
	}
	t.stopTimerLocked()
	t.pending = true
	t.lastPost = now
	post := t.post
	t.mu.Unlock()

	post(t.flush)
}

func (t *viewerLoadTracker) onTimer(gen uint64) {
	t.mu.Lock()
	if t.stopped || t.timerGen != gen || t.pending || !t.dirty || t.post == nil {
		t.mu.Unlock()
		return
	}
	t.timer = nil
	t.pending = true
	t.lastPost = t.now()
	post := t.post
	t.mu.Unlock()

	post(t.flush)
}

func (t *viewerLoadTracker) flush() {
	t.mu.Lock()
	snapshot := t.latest
	t.dirty = false
	t.pending = false
	stopped := t.stopped
	t.mu.Unlock()
	if !stopped && t.apply != nil {
		t.apply(snapshot)
	}
}

func collectViewerTextures(used map[string]bool, state modelviewer.ViewerMeshState) {
	for _, layer := range state.MatCaps {
		used[layer.TextureKey] = true
		used[layer.MaskKey] = true
	}
	for _, key := range [...]string{
		state.TexKey, state.NormalMapKey, state.LightMapKey, state.MaterialMapKey, state.CutoutMapKey,
		state.HighlightMapKey, state.RampMapKey, state.FaceSDFMapKey,
	} {
		used[key] = true
	}
}

// buildViewerScene reads the meshes the initial state shows and those a compute deformer reads, and evaluates
// that state, including the position variants it selects. The other meshes stay unloaded until a state shows
// them. It does not touch the GPU.
func buildViewerScene(
	ctx context.Context,
	read viewerReader,
	transport modelviewer.ModelViewerTransport,
	states []modelviewer.ViewerMeshState,
	report func(done, total int),
) (*viewerScene, error) {
	scene := &viewerScene{transport: transport, meshes: make([]*viewerMesh, len(transport.Meshes))}
	// The backend session evaluates toggles on its own goroutines over the meshes it returned; the scene changes
	// its meshes' textures on the UI thread, so it keeps its own copies.
	scene.transport.Meshes = slices.Clone(transport.Meshes)
	scene.textureChoices = viewerTextureChoiceGroups(&scene.transport)
	scene.world, scene.minimum, scene.maximum = viewerWorld(transport)
	averagedOutline := averagedOutlineProfiles[string(transport.MaterialProfile)]
	deformed := map[string]bool{}
	for _, deformer := range transport.ComputeDeformers {
		for _, id := range deformer.MeshIDs {
			deformed[id] = true
		}
	}
	for i, info := range transport.Meshes {
		scene.meshes[i] = newViewerStub(info, averagedOutline)
		scene.meshes[i].pinned = deformed[info.ID]
	}

	var visible []modelviewer.ModelViewerMeshTransport
	total := 0
	for i, mesh := range scene.meshes {
		shown := i < len(states) && states[i].Visible
		if mesh.pinned || shown {
			total++
		}
		if shown && states[i].PositionVariant >= 0 {
			total++
		}
	}
	if report != nil {
		report(0, total)
	}
	var done atomic.Int64
	decoded := make([]*viewerMesh, len(scene.meshes))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(viewerLoadConcurrency)
	for i, mesh := range scene.meshes {
		shown := i < len(states) && states[i].Visible
		if shown {
			visible = append(visible, mesh.info)
		}
		if !mesh.pinned && !shown {
			continue
		}
		group.Go(func() error {
			var err error
			if decoded[i], err = readViewerMesh(groupCtx, read, mesh.info, averagedOutline); err != nil {
				return fmt.Errorf("mesh %s: %w", mesh.info.ID, err)
			}
			if report != nil {
				report(int(done.Add(1)), total)
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	if minimum, maximum, ok := viewerBounds(visible, scene.world); ok {
		scene.minimum, scene.maximum = minimum, maximum
	}
	for i, mesh := range decoded {
		if mesh != nil {
			scene.meshes[i].fill(mesh)
		}
	}
	scene.trackLoaded()

	missing := scene.apply(states)
	if missing.empty() {
		return scene, nil
	}
	variants := make([]*viewerPositionGeometry, len(scene.meshes))
	group, groupCtx = errgroup.WithContext(ctx)
	group.SetLimit(viewerLoadConcurrency)
	for i, index := range missing.variants {
		mesh := scene.meshes[i]
		if mesh.unloaded {
			continue
		}
		info, base := mesh.info, mesh.variantBase()
		group.Go(func() error {
			variant, err := readViewerVariant(groupCtx, read, info, base, index)
			if err != nil {
				return fmt.Errorf("mesh %s position variant %d: %w", scene.meshes[i].info.ID, index, err)
			}
			variants[i] = variant
			if report != nil {
				report(int(done.Add(1)), total)
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	for i, index := range missing.variants {
		if variants[i] != nil {
			scene.storeVariant(i, index, variants[i])
		}
	}
	scene.apply(states)
	return scene, nil
}

func readViewerMesh(
	ctx context.Context,
	read viewerReader,
	info modelviewer.ModelViewerMeshTransport,
	averagedOutline bool,
) (*viewerMesh, error) {
	data, err := read(ctx, info.GeometryURL)
	if err != nil {
		return nil, err
	}
	mesh, err := decodeViewerMesh(data, averagedOutline)
	if err != nil {
		return nil, err
	}
	mesh.info = info
	for _, target := range info.ShapeTargets {
		data, err := read(ctx, target.PositionsURL)
		if err != nil {
			return nil, fmt.Errorf("shape target %s: %w", target.Var, err)
		}
		shape := viewerShapeTarget{positions: float32s(data), mode: string(target.Mode)}
		if target.LowPositionsURL != "" {
			if data, err = read(ctx, target.LowPositionsURL); err != nil {
				return nil, fmt.Errorf("shape target %s: %w", target.Var, err)
			}
			shape.lowPositions = float32s(data)
		}
		mesh.shapes = append(mesh.shapes, shape)
	}
	return mesh, nil
}

func readViewerMeshPositions(
	ctx context.Context,
	read viewerReader,
	info modelviewer.ModelViewerMeshTransport,
) ([]float32, error) {
	data, err := read(ctx, info.GeometryURL)
	if err != nil {
		return nil, err
	}
	return decodeViewerMeshPositions(data)
}

// viewerMeshUpload is what the GPU copy of a mesh is made from, taken on the UI thread.
type viewerMeshUpload struct {
	current          []float32
	uvs              []float32
	extra            []byte
	indices          []uint32
	expressionCounts [ahaGroups]uint32
	static           bool
	hashed           bool
	verticesHash     [sha256.Size]byte
	uvsHash          [sha256.Size]byte
	extraHash        [sha256.Size]byte
	indicesHash      [sha256.Size]byte
}

func (m *viewerMesh) upload() viewerMeshUpload {
	upload := viewerMeshUpload{current: m.current, uvs: m.uvs, extra: m.extra, indices: m.indices, static: m.static()}
	// A device recovery upload can outlive both compute frame buffers.
	if m.computed {
		upload.current = slices.Clone(m.current)
		upload.extra = slices.Clone(m.extra)
	}
	if m.hasAhaFaceGroups() {
		upload.indices, upload.expressionCounts = ahaFaceIndices(m)
	}
	return upload
}

func (u *viewerMeshUpload) hashBuffers() {
	if u.static {
		u.verticesHash, u.extraHash = viewerBufferHash(u.current), viewerBufferHash(u.extra)
	}
	u.uvsHash, u.indicesHash = viewerBufferHash(u.uvs), viewerBufferHash(u.indices)
	u.hashed = true
}

// viewerMeshUploads takes the uploads of a scene's meshes. An unloaded mesh, or one that dropped its arrays, gives
// an empty upload and no GPU buffers.
func viewerMeshUploads(scene *viewerScene) []viewerMeshUpload {
	uploads := make([]viewerMeshUpload, len(scene.meshes))
	for i, mesh := range scene.meshes {
		uploads[i] = mesh.upload()
	}
	return uploads
}

// uploadViewerMesh makes the GPU buffers of one mesh and reports the device generation they belong to.
func uploadViewerMesh(upload viewerMeshUpload) (viewerMeshGPU, uint64, error) {
	var buffers viewerMeshGPU
	var generation uint64
	upload.hashBuffers()
	err := fairy.UseDevice(func(g fairy.GPU) error {
		generation = g.Generation
		var err error
		buffers, err = newViewerMeshGPU(g.Device, g.Generation, upload)
		return err
	})
	return buffers, generation, err
}

// uploadViewerScene makes the GPU resources of a scene. Textures load through read and are released from
// memory once uploaded; one that fails is logged and left out, so its meshes draw untextured. Each upload
// holds the device lock only for itself, so other windows keep painting.
func uploadViewerScene(
	ctx context.Context,
	rendererReady <-chan struct{},
	read viewerReader,
	encode viewerTextureEncoder,
	log *infra.Log,
	transport modelviewer.ModelViewerTransport,
	meshes []viewerMeshUpload,
	colorKeys map[string]bool,
	report func(done, total int),
) (*viewerGPUSet, error) {
	set := &viewerGPUSet{meshes: make([]viewerMeshGPU, len(meshes)), textures: map[string]viewerTextureGPU{}}
	var mu sync.Mutex
	generations := map[uint64]bool{}
	record := func(generation uint64) {
		mu.Lock()
		generations[generation] = true
		mu.Unlock()
	}
	fail := func(err error) (*viewerGPUSet, error) {
		set.release()
		return nil, err
	}

	// The original model loads the face textures with itself, since only its face shows them.
	entries := maps.Clone(transport.Textures)
	faceOnly := viewerFaceOnlyTextures(&transport)
	maps.DeleteFunc(entries, func(key string, _ modelviewer.ModelViewerTextureTransport) bool { return faceOnly[key] })

	uploadTotal := len(entries)
	for _, mesh := range meshes {
		if len(mesh.indices) > 0 {
			uploadTotal++
		}
	}
	var uploadDone atomic.Int64
	if report != nil {
		report(0, uploadTotal)
	}

	for i, mesh := range meshes {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		mesh.hashBuffers()
		err := fairy.UseDevice(func(g fairy.GPU) error {
			record(g.Generation)
			var err error
			set.meshes[i], err = newViewerMeshGPU(g.Device, g.Generation, mesh)
			return err
		})
		if err != nil {
			return fail(fmt.Errorf("upload mesh %s: %w", transport.Meshes[i].ID, err))
		}
		if report != nil && len(mesh.indices) > 0 {
			report(int(uploadDone.Add(1)), uploadTotal)
		}
	}

	var onTextureDone func()
	if report != nil {
		onTextureDone = func() { report(int(uploadDone.Add(1)), uploadTotal) }
	}
	textures, textureGenerations, err := uploadViewerTextures(
		ctx,
		read,
		encode,
		log,
		entries,
		colorKeys,
		transport.NormalXYReconstruct,
		onTextureDone,
	)
	if err != nil {
		return fail(err)
	}
	set.textures = textures
	maps.Copy(generations, textureGenerations)
	// A set that spans a lost device matches no generation, so the viewer uploads it again.
	switch len(generations) {
	case 0:
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		if err := fairy.UseDevice(func(g fairy.GPU) error {
			set.generation = g.Generation
			return nil
		}); err != nil {
			return fail(err)
		}
	case 1:
		for generation := range generations {
			set.generation = generation
		}
	}

	// The first draw holds Fairy's device lock for all windows. Finish CPU preparation before handing it the scene.
	select {
	case <-rendererReady:
	case <-ctx.Done():
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	return set, nil
}

func uploadCachedWallpaperTexture(
	ctx context.Context,
	encode viewerTextureEncoder,
	entry modelviewer.ModelViewerTextureTransport,
	normalXY bool,
) (viewerTextureGPU, uint64) {
	if entry.WallpaperSource == nil || encode == nil || max(entry.Width, entry.Height) <= viewerMipmapMinDimension {
		return viewerTextureGPU{}, 0
	}
	key, ok := entry.WallpaperSource.CachedKey(ctx)
	if !ok {
		return viewerTextureGPU{}, 0
	}
	width, height := viewerMipmapSize(entry.Width, entry.Height)
	dds, err := encode(ctx, key, width, height, nil)
	var data viewerTextureData
	if err != nil || len(dds) == 0 || data.setCompressedMips(dds) != nil {
		return viewerTextureGPU{}, 0
	}
	data.applyMetadata(entry, normalXY)
	texture, generation, err := data.uploadPrepared(ctx, nil, nil, false)
	if err != nil {
		return viewerTextureGPU{}, 0
	}
	return texture, generation
}

// uploadViewerTextures loads entries through read and uploads them. One that fails is logged and left out; the upload
// fails only when cancelled or the device cannot be used, and then releases what it uploaded.
func uploadViewerTextures(
	ctx context.Context,
	read viewerReader,
	encode viewerTextureEncoder,
	log *infra.Log,
	entries map[string]modelviewer.ModelViewerTextureTransport,
	colorKeys map[string]bool,
	normalXYReconstruct bool,
	onDone func(),
) (map[string]viewerTextureGPU, map[uint64]bool, error) {
	textures, generations := make(map[string]viewerTextureGPU, len(entries)), map[uint64]bool{}
	var mu sync.Mutex
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(viewerLoadConcurrency)
	for _, key := range slices.Sorted(maps.Keys(entries)) {
		entry := entries[key]
		group.Go(func() error {
			var texture viewerTextureGPU
			var generation uint64
			if colorKeys[key] {
				texture, generation = uploadCachedWallpaperTexture(groupCtx, encode, entry, normalXYReconstruct)
			}
			if texture.view.P == nil {
				if groupCtx.Err() != nil {
					return groupCtx.Err()
				}
				data, err := loadViewerTexture(groupCtx, read, entry, normalXYReconstruct)
				if err != nil {
					if groupCtx.Err() != nil {
						return groupCtx.Err()
					}
					log.Warn(fmt.Sprintf("Model viewer texture %q (%s, %s) could not be loaded: %v",
						key, entry.Role, entry.Format, err), "ModelViewer.loadTexture")
					if onDone != nil {
						onDone()
					}
					return nil
				}
				texture, generation, err = data.uploadPrepared(groupCtx, encode, log, data.resample && colorKeys[key])
				if err != nil {
					if generation == 0 {
						return err
					}
					log.Warn(fmt.Sprintf("Model viewer texture %q could not be uploaded: %v", key, err),
						"ModelViewer.loadTexture")
				}
			}
			mu.Lock()
			generations[generation] = true
			if texture.view.P != nil {
				textures[key] = texture
			}
			mu.Unlock()
			if onDone != nil && groupCtx.Err() == nil {
				onDone()
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		for _, texture := range textures {
			texture.release()
		}
		return nil, nil, err
	}
	return textures, generations, nil
}
