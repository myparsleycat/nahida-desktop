package ui

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/myparsleycat/fairy"
	"golang.org/x/sync/errgroup"

	"nahida.live/desktop/internal/infra"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

// viewerLoadConcurrency overlaps transfers and decoding without starting every request at once, as the React
// viewer's MODEL_PAYLOAD_LOAD_CONCURRENCY did.
const viewerLoadConcurrency = 8

type viewerReader func(context.Context, string) ([]byte, error)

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
	}

	// The original model loads the face textures with itself, since only its face shows them.
	entries := maps.Clone(transport.Textures)
	faceOnly := viewerFaceOnlyTextures(&transport)
	maps.DeleteFunc(entries, func(key string, _ modelviewer.ModelViewerTextureTransport) bool { return faceOnly[key] })
	textures, textureGenerations, err := uploadViewerTextures(
		ctx,
		read,
		encode,
		log,
		entries,
		colorKeys,
		transport.NormalXYReconstruct,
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
