package modelviewer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"runtime"
	"sort"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"nahida.live/desktop/internal/infra"
)

func prepareModelViewerPayload(
	ctx context.Context,
	prepared *modelViewerPreparedGeometry,
	transport *ModelViewerTransport,
	diagnostics *infra.DiagnosticBatch,
	options modelViewerPayloadOptions,
) ([]modelViewerMeshPayload, map[string]modelViewerTexturePayload, modelViewerTextureRunStats, error) {
	settings := modelViewerTextureSettings{
		decoder:         prepared.cache.modFiles().dds(),
		TextureFormat:   "jpeg-safe",
		JPEGQuality:     85,
		MaterialProfile: transport.MaterialProfile,
		diagnostics:     diagnostics,
		progress:        options.Progress,
	}
	meshPayloads := make([]modelViewerMeshPayload, 0)
	texturePayloads := make(map[string]modelViewerTexturePayload)
	var texturesByBatch []map[string]modelViewerTexturePayload
	var textureStats modelViewerTextureRunStats
	if options.card != nil {
		for _, work := range prepared.textures {
			// A part automatically uses its only readable sibling diffuse. Resolve that ambiguity before posing.
			candidates := make(map[string]bool)
			for _, mesh := range work.meshes {
				for _, choice := range mesh.textureChoices {
					for _, assignment := range choice.assignments {
						if assignment.role == "diffuse" {
							candidates[modelViewerAssignmentTextureKey(assignment)] = true
						}
					}
				}
			}
			refs := make(map[string]modelViewerTexturePayload)
			for _, job := range work.jobs {
				if candidates[job.canonicalKey] {
					data := options.card.loadTexture(ctx, options.files, job.path, diagnostics)
					if ctx.Err() != nil {
						return nil, nil, textureStats, ctx.Err()
					}
					if len(data.Bytes) == 0 {
						continue
					}
				}
				for _, key := range job.keys {
					refs[key] = modelViewerTexturePayload{
						Key:          job.canonicalKey,
						Role:         job.role,
						Path:         job.path,
						ResourceName: job.resourceName,
					}
				}
			}
			texturesByBatch = append(texturesByBatch, refs)
		}
	} else {
		var jobs []modelViewerTextureJob
		for _, work := range prepared.textures {
			for _, job := range work.jobs {
				path, err := prepared.cache.modFiles().path(job.path)
				if err != nil {
					continue
				}
				job.path = path
				jobs = append(jobs, job)
			}
		}
		var err error
		texturesByBatch, textureStats, err = runModelViewerTextureJobs(ctx, settings, len(prepared.textures), jobs)
		if err != nil {
			return nil, nil, textureStats, err
		}
	}
	var fallbackFaces []ModelViewerFaceTexture
	for batchIndex, work := range prepared.textures {
		if err := ctx.Err(); err != nil {
			return nil, nil, textureStats, err
		}
		textures := texturesByBatch[batchIndex]
		for _, value := range textures {
			if value.Key != "" {
				texturePayloads[value.Key] = value
			}
		}
		groups := modelViewerBufferGroups(len(work.meshes), func(i int) string {
			if source := work.meshes[i].blend; source != nil {
				return source.path
			}
			return ""
		})
		items := make([]ModelViewerMeshTransport, len(work.meshes))
		payloads := make([]modelViewerMeshPayload, len(work.meshes))
		for _, group := range groups {
			for _, i := range group {
				if err := ctx.Err(); err != nil {
					return nil, nil, textureStats, err
				}
				mesh := work.meshes[i]
				if options.card != nil {
					mesh.blend = nil
				}
				item, payload := buildModelViewerDirectMeshPayload(
					mesh,
					work.bindings,
					textures,
					work.shapes,
					prepared.cache,
				)
				if transport.MaterialProfile == modelViewerZZMIProfile && mesh.zzmiSkinTexture {
					item.ZZMISkinTextures = buildZZMISkinTextures(&mesh, &item, batchIndex+1, textures)
				}
				items[i], payloads[i] = item, payload
				if mesh.drawSource != nil {
					if prepared.drawSources == nil {
						prepared.drawSources = make(map[string]DrawSource)
					}
					source := *mesh.drawSource
					source.vertexBuffer = mesh.positionFile
					source.sourceFaces = mesh.geometry.sourceFaces
					source.surfaceFiles = mesh.geometry.surfaceFiles
					prepared.drawSources[item.ID] = source
				}
			}
			if source := work.meshes[group[0]].blend; source != nil {
				prepared.cache.release(source.path)
			}
		}
		transport.Meshes = append(transport.Meshes, items...)
		meshPayloads = append(meshPayloads, payloads...)
		if face, ok := buildModelViewerFaceTexture(work.form, work.face, textures); ok {
			transport.FaceTextures = append(transport.FaceTextures, face)
		}
		if face, ok := buildModelViewerFaceTexture(work.form, work.fallbackFace, textures); ok {
			fallbackFaces = append(fallbackFaces, face)
		}
	}
	transport.FaceTextures = append(transport.FaceTextures, fallbackFaces...)
	linkModelViewerDrawSources(transport, prepared.drawSources)
	return meshPayloads, texturePayloads, textureStats, ctx.Err()
}

const modelViewerEffectCardUVArea = 2

type modelViewerTexturePayload struct {
	Key          string
	Role         string
	Bytes        []byte
	MIMEType     string
	Path         string
	ResourceName string
	DDS          *modelViewerDDSMetadata
	InvertAlpha  bool
	CoverageMask bool
	OutlineMask  bool
	// Width and Height are set when Bytes holds RGBA8 rows from the top rather than an encoded image.
	Width  uint32
	Height uint32
}

type modelViewerMeshPayload struct {
	Positions         []float32
	Normals           []float32
	Tangents          []float32
	UVs               []float32
	UVs1              []float32
	Colors            []uint8
	Indices           []uint32
	ShapePositions    [][]float32
	ShapeLowPositions [][]float32
	SourceIndices     []uint32
	// Blend holds four bone groups and four UNORM16 weights per vertex, or nil.
	Blend           []uint16
	PositionSources []modelViewerDirectPositionAssignment
	// Frames holds the geometry of each position variant of a folded frame animation, in variant order.
	Frames []modelViewerFrameGeometry
}

type modelViewerPayloadOptions struct {
	LoadOptions
	card                   *cardPlan
	files                  *modFiles
	ddsPreviewMaxDimension uint32
	// Smaller target reached through a stored mip, or else by decoding and
	// scaling the texture into the fallback image.
	ddsPreviewPreferredDimension uint32
	includeAllStateVariables     bool
	// spoolGeometry asks for mesh buffers in a spool file, for a viewer that stays open; spool is that file.
	spoolGeometry bool
	spool         *modelViewerSpool
}

// modelViewerEffectCardTextures returns the textures of meshes whose triangles
// cover the texture at least twice over. An unwrapped surface stays near one
// even with mirrored parts such as eyes, while effect cards reuse the whole map.
func modelViewerEffectCardTextures(
	transportMeshes []ModelViewerMeshTransport,
	meshes []modelViewerMeshPayload,
) map[string]bool {
	result := make(map[string]bool)
	for index := range min(len(transportMeshes), len(meshes)) {
		if modelViewerMeshUVArea(meshes[index]) < modelViewerEffectCardUVArea {
			continue
		}
		mesh := &transportMeshes[index]
		if mesh.TexKey != nil {
			result[*mesh.TexKey] = true
		}
		for _, variant := range mesh.TextureVariants {
			result[variant.TexKey] = true
		}
	}
	return result
}

func modelViewerMeshUVArea(mesh modelViewerMeshPayload) float64 {
	vertices := uint32(len(mesh.UVs) / 2)
	area := 0.0
	for offset := 0; offset+2 < len(mesh.Indices); offset += 3 {
		a, b, c := mesh.Indices[offset], mesh.Indices[offset+1], mesh.Indices[offset+2]
		if a >= vertices || b >= vertices || c >= vertices {
			continue
		}
		edgeU1, edgeV1 := mesh.UVs[b*2]-mesh.UVs[a*2], mesh.UVs[b*2+1]-mesh.UVs[a*2+1]
		edgeU2, edgeV2 := mesh.UVs[c*2]-mesh.UVs[a*2], mesh.UVs[c*2+1]-mesh.UVs[a*2+1]
		area += math.Abs(float64(edgeU1*edgeV2-edgeU2*edgeV1)) / 2
	}
	return area
}

// storeModelViewerTexture stores one texture under the session's buffer ID id and returns its transport entry
// and the IDs of the buffers it stored. coverage allows the texture's coverage mask, which only effect cards use.
func (t *Service) storeModelViewerTexture(
	sessionID, id string,
	profile ModelViewerMaterialProfile,
	texture modelViewerTexturePayload,
	options modelViewerPayloadOptions,
	coverage bool,
) (ModelViewerTextureTransport, []string, error) {
	var ids []string
	ftm := profile.isWWMI() && texture.Role == "material_map" &&
		(IsWWMIFTM(texture.Path) || IsWWMIFTM(texture.ResourceName))
	if options.card != nil && texture.DDS != nil {
		bufferID := "tex-dds:" + id
		url, err := t.protocol.StoreMemoryBuffer(sessionID, bufferID, texture.Bytes, "image/vnd-ms.dds")
		if err != nil {
			return ModelViewerTextureTransport{}, nil, err
		}
		return ModelViewerTextureTransport{
			URL:          url,
			Encoding:     "dds",
			Role:         texture.Role,
			Format:       texture.DDS.Format,
			Width:        texture.DDS.Width,
			Height:       texture.DDS.Height,
			MipCount:     texture.DDS.MipCount,
			InvertAlpha:  texture.InvertAlpha,
			CoverageMask: texture.CoverageMask && coverage,
		}, []string{bufferID}, nil
	}
	if texture.DDS == nil {
		bufferID, mimeType, encoding := "tex:"+id, texture.MIMEType, "image"
		if texture.Width > 0 {
			mimeType, encoding = "application/octet-stream", "rgba8"
		}
		url, err := t.protocol.StoreMemoryBuffer(sessionID, bufferID, texture.Bytes, mimeType)
		if err != nil {
			return ModelViewerTextureTransport{}, nil, err
		}
		return ModelViewerTextureTransport{
			URL:          url,
			Role:         texture.Role,
			Encoding:     encoding,
			Width:        texture.Width,
			Height:       texture.Height,
			WWMIFTM:      ftm,
			InvertAlpha:  texture.InvertAlpha,
			CoverageMask: texture.CoverageMask && coverage,
		}, []string{bufferID}, nil
	}

	traits := profile.traits()
	var directURL string
	directMetadata := *texture.DDS
	previewLimit, resample := modelViewerDDSPreviewLimit(*texture.DDS, options)

	// Compressed uploads cannot generate mipmaps, and minified normal and light
	// maps without them turn toon shading into speckles. Dumped EFMI textures are
	// usually mipless, so they take the decoded fallback, which does.
	if texture.DDS.Format == "r8-unorm" {
		previewLimit, resample = 0, false
	} else if traits.resampleMiplessDDS && texture.DDS.MipCount == 1 {
		resample = true
	}
	if plan, needed := modelViewerDDSPreviewPlanFor(
		*texture.DDS,
		previewLimit,
	); needed && texture.DDS.Format != "" && !resample {
		previewID := "tex-dds-preview:" + id
		previewURL, previewErr := t.protocol.StoreMemoryLoader(
			sessionID,
			previewID,
			options.files.guard(func(loadCtx context.Context) ([]byte, error) {
				startedAt := time.Now()
				data, loadErr := prepareModelViewerDDSPreviewWithLimit(
					loadCtx,
					texture.Path,
					*texture.DDS,
					previewLimit,
				)
				if loadErr != nil {
					if infra.IsCancellationError(loadErr) {
						return nil, loadErr
					}
					t.log.Warn(
						fmt.Sprintf(
							"DDS preview failed path=%q role=%q format=%q elapsed=%dms error=%v",
							texture.Path,
							texture.Role,
							texture.DDS.Format,
							time.Since(startedAt).Milliseconds(),
							loadErr,
						),
						"StaticGlb.loadForViewer",
					)
					return nil, fmt.Errorf(
						"prepare DDS preview path=%q role=%q format=%q: %w",
						texture.Path,
						texture.Role,
						texture.DDS.Format,
						loadErr,
					)
				}
				t.log.Info(
					fmt.Sprintf(
						"DDS preview prepared path=%q role=%q format=%q dimensions=%dx%d elapsed=%dms",
						texture.Path,
						texture.Role,
						texture.DDS.Format,
						plan.width,
						plan.height,
						time.Since(startedAt).Milliseconds(),
					),
					"StaticGlb.loadForViewer",
				)
				return data, nil
			}),
		)
		if previewErr != nil {
			return ModelViewerTextureTransport{}, ids, previewErr
		}
		ids = append(ids, previewID)
		directURL = previewURL
		directMetadata.Width = plan.width
		directMetadata.Height = plan.height
		directMetadata.MipCount = 1
	}
	fallbackID := "tex-fallback:" + id
	fallbackURL, err := t.protocol.StoreMemoryLoaderWithContentType(
		sessionID,
		fallbackID,
		"image/png",
		options.files.guard(func(loadCtx context.Context) ([]byte, error) {
			startedAt := time.Now()
			data, loadErr := options.files.dds().prepareFallback(
				loadCtx,
				texture.Path,
				options.ddsPreviewPreferredDimension,
			)
			if loadErr != nil {
				if infra.IsCancellationError(loadErr) {
					return nil, loadErr
				}
				t.log.Warn(
					fmt.Sprintf(
						"DDS fallback failed path=%q role=%q format=%q materialProfile=%q elapsed=%dms error=%v",
						texture.Path,
						texture.Role,
						texture.DDS.Format,
						profile,
						time.Since(startedAt).Milliseconds(),
						loadErr,
					),
					"StaticGlb.loadForViewer",
				)
				return nil, fmt.Errorf(
					"prepare DDS fallback path=%q role=%q format=%q: %w",
					texture.Path,
					texture.Role,
					texture.DDS.Format,
					loadErr,
				)
			}
			t.log.Info(
				fmt.Sprintf(
					"DDS fallback prepared path=%q role=%q format=%q materialProfile=%q elapsed=%dms",
					texture.Path,
					texture.Role,
					texture.DDS.Format,
					profile,
					time.Since(startedAt).Milliseconds(),
				),
				"StaticGlb.loadForViewer",
			)
			return data, nil
		}),
	)
	if err != nil {
		return ModelViewerTextureTransport{}, ids, err
	}
	ids = append(ids, fallbackID)
	if resample {
		// Without dimensions the renderer skips the compressed upload and
		// loads the scaled fallback, while Format still drives its shader.
		directURL = fallbackURL
		directMetadata.Width, directMetadata.Height, directMetadata.MipCount = 0, 0, 0
	}
	if directURL == "" {
		if options.files.staged(texture.Path) {
			bufferID := "tex-dds:" + id
			directURL, err = t.protocol.StoreMemoryLoader(
				sessionID,
				bufferID,
				options.files.guard(func(ctx context.Context) ([]byte, error) {
					return readModFile(ctx, texture.Path)
				}),
			)
			if err != nil {
				return ModelViewerTextureTransport{}, ids, err
			}
			ids = append(ids, bufferID)
		} else {
			directURL = t.protocol.LocalFileURL(texture.Path, true)
		}
	}
	return ModelViewerTextureTransport{
		URL:          directURL,
		FallbackURL:  fallbackURL,
		Role:         texture.Role,
		Encoding:     "dds",
		Format:       directMetadata.Format,
		Width:        directMetadata.Width,
		Height:       directMetadata.Height,
		MipCount:     directMetadata.MipCount,
		InvertAlpha:  texture.InvertAlpha,
		CoverageMask: texture.CoverageMask && coverage,
		OutlineMask:  texture.OutlineMask && traits.outlineMasks,
		WWMIFTM:      ftm,
	}, ids, nil
}

func writeModelViewerPayload(
	ctx context.Context,
	t *Service,
	sessionID string,
	transport *ModelViewerTransport,
	meshes []modelViewerMeshPayload,
	textures map[string]modelViewerTexturePayload,
	options modelViewerPayloadOptions,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	textureKeys := make([]string, 0, len(textures))
	for key := range textures {
		textureKeys = append(textureKeys, key)
	}
	sort.Strings(textureKeys)
	effectCardTextures := modelViewerEffectCardTextures(transport.Meshes, meshes)
	for _, key := range textureKeys {
		if err := ctx.Err(); err != nil {
			return err
		}
		entry, _, err := t.storeModelViewerTexture(
			sessionID, key, transport.MaterialProfile, textures[key], options, effectCardTextures[key],
		)
		if err != nil {
			return err
		}
		transport.Textures[key] = entry
	}
	positionCache := &modelViewerPositionCache{limit: modelViewerPositionCacheBytes, files: options.files}
	if err := t.prepareModelViewerComputeSources(ctx, sessionID, transport, meshes, positionCache); err != nil {
		return err
	}

	if len(meshes) != len(transport.Meshes) {
		return fmt.Errorf("model viewer payload mesh count mismatch")
	}
	group, meshCtx := errgroup.WithContext(ctx)
	group.SetLimit(runtime.GOMAXPROCS(0))
	writeMesh := func(mesh *ModelViewerMeshTransport, payload modelViewerMeshPayload) error {
		if err := meshCtx.Err(); err != nil {
			return err
		}
		// write encodes straight into the spool, so a mesh never exists twice in memory; without a spool the
		// session keeps the encoded bytes.
		write := func(suffix string, length int, encode func(io.Writer) error) (string, error) {
			if err := meshCtx.Err(); err != nil {
				return "", err
			}
			spool := options.spool
			if spool == nil {
				data := bytes.NewBuffer(make([]byte, 0, length))
				if err := encode(data); err != nil {
					return "", err
				}
				return t.protocol.StoreMemoryBuffer(sessionID, mesh.ID+suffix, data.Bytes(), "application/octet-stream")
			}
			offset, err := spool.appendStream(meshCtx, length, encode)
			if err != nil {
				return "", err
			}
			return t.protocol.StoreMemoryLoaderWithContentType(
				sessionID,
				mesh.ID+suffix,
				"application/octet-stream",
				func(ctx context.Context) ([]byte, error) { return spool.read(ctx, offset, length) },
			)
		}
		var err error
		mesh.VertexCount, mesh.IndexCount = len(payload.Positions)/3, len(payload.Indices)
		mesh.Bounds, err = modelViewerGeometryBounds(meshCtx, payload.Positions)
		if err != nil {
			return fmt.Errorf("mesh %s bounds: %w", mesh.ID, err)
		}
		if payload.Normals == nil {
			payload.Normals, err = modelViewerVertexNormals(meshCtx, payload.Positions, payload.Indices)
			if err != nil {
				return fmt.Errorf("mesh %s normals: %w", mesh.ID, err)
			}
		}
		mesh.GeometryURL, err = write(
			".geometry",
			modelViewerMeshByteLength(payload),
			func(w io.Writer) error { return writeModelViewerMeshBytes(w, payload) },
		)
		if err != nil {
			return err
		}
		float32s := func(values []float32) (int, func(io.Writer) error) {
			return len(values) * 4, func(w io.Writer) error { return writeModelViewerFloat32s(w, values) }
		}
		if options.card == nil && !modelViewerSourceIndicesAreIdentity(payload.SourceIndices) {
			mesh.SourceIndicesURL, err = write(
				".source-idx",
				len(payload.SourceIndices)*4,
				func(w io.Writer) error { return writeModelViewerUint32s(w, payload.SourceIndices) },
			)
			if err != nil {
				return err
			}
		}
		if len(payload.Blend) == mesh.VertexCount*8 && mesh.VertexCount > 0 {
			mesh.BlendURL, err = write(
				".blend",
				len(payload.Blend)*2,
				func(w io.Writer) error { return writeModelViewerUint16s(w, payload.Blend) },
			)
			if err != nil {
				return err
			}
		} else {
			mesh.BlendPalette = ""
		}
		if len(payload.ShapePositions) != len(mesh.ShapeTargets) ||
			len(payload.ShapeLowPositions) != len(mesh.ShapeTargets) {
			return fmt.Errorf("model viewer shape payload count mismatch for %s", mesh.ID)
		}
		for targetIndex := range mesh.ShapeTargets {
			target := &mesh.ShapeTargets[targetIndex]
			length, encode := float32s(payload.ShapePositions[targetIndex])
			target.PositionsURL, err = write(fmt.Sprintf(".shape.%d", targetIndex), length, encode)
			if err != nil {
				return err
			}
			if target.Mode != modelViewerMidpointPairMode {
				continue
			}
			length, encode = float32s(payload.ShapeLowPositions[targetIndex])
			target.LowPositionsURL, err = write(fmt.Sprintf(".shape.%d.low", targetIndex), length, encode)
			if err != nil {
				return err
			}
		}
		if len(payload.Frames) > 0 {
			if len(payload.Frames) != len(mesh.PositionVariants) {
				return fmt.Errorf("model viewer frame payload count mismatch for %s", mesh.ID)
			}
			for frameIndex, frame := range payload.Frames {
				bounds, err := modelViewerGeometryBounds(meshCtx, frame.Positions)
				if err != nil {
					return fmt.Errorf("mesh %s frame %d bounds: %w", mesh.ID, frameIndex, err)
				}
				mesh.Bounds = unionModelViewerBounds(mesh.Bounds, bounds)
				if frame.Normals == nil {
					frame.Normals, err = modelViewerVertexNormals(meshCtx, frame.Positions, payload.Indices)
					if err != nil {
						return fmt.Errorf("mesh %s frame %d normals: %w", mesh.ID, frameIndex, err)
					}
				}
				tangents := frame.Tangents
				if len(tangents) != len(frame.Positions)/3*4 {
					tangents = nil
				}
				mesh.PositionVariants[frameIndex].GeometryURL, err = write(
					fmt.Sprintf(".frame.%d", frameIndex),
					modelViewerVariantByteLength(frame.Positions, frame.Normals, tangents),
					func(w io.Writer) error {
						return writeModelViewerVariantBytes(w, bounds, frame.Positions, frame.Normals, tangents)
					},
				)
				if err != nil {
					return err
				}
			}
			return nil
		}
		if len(payload.PositionSources) != len(mesh.PositionVariants) {
			return fmt.Errorf("model viewer position variant payload count mismatch for %s", mesh.ID)
		}
		for variantIndex := range mesh.PositionVariants {
			mesh.PositionVariants[variantIndex].GeometryURL, err = t.registerModelViewerPosition(
				sessionID,
				mesh.ID,
				variantIndex,
				payload.PositionSources[variantIndex],
				payload.Indices,
				payload.SourceIndices,
				len(payload.Positions)/3,
				positionCache,
			)
			if err != nil {
				return err
			}
		}
		return nil
	}
	meshErrors := make([]error, len(transport.Meshes))
	totalMeshes := len(transport.Meshes)
	var completed atomic.Int64
	reportLoadProgress(options.Progress, LoadStageWritePayload, 0, totalMeshes)
	for meshIndex := range transport.Meshes {
		group.Go(func() error {
			mesh := &transport.Meshes[meshIndex]
			meshErrors[meshIndex] = writeMesh(mesh, meshes[meshIndex])
			if b := mesh.Bounds; b != nil && (mesh.OffsetY != 0 || len(mesh.OffsetVariants) > 0) {
				low, high := float64(mesh.OffsetY), float64(mesh.OffsetY)
				for _, variant := range mesh.OffsetVariants {
					low, high = min(low, float64(variant.OffsetY)), max(high, float64(variant.OffsetY))
				}
				b.Min[1] += low
				b.Max[1] += high
				b.Center[1] += (low + high) / 2
				b.Radius += (high - low) / 2
			}
			// The session now owns the mesh, so the attributes need not outlive the remaining writes.
			meshes[meshIndex] = modelViewerMeshPayload{}
			if meshErrors[meshIndex] == nil {
				reportLoadProgress(options.Progress, LoadStageWritePayload, int(completed.Add(1)), totalMeshes)
			}
			return meshErrors[meshIndex]
		})
	}
	waitErr := group.Wait()
	if waitErr == nil {
		return nil
	}
	// The first failure cancels the other meshes; report the lowest failing
	// mesh rather than whichever failed first or a cancellation it caused.
	for _, err := range meshErrors {
		if err != nil && (ctx.Err() != nil || !errors.Is(err, context.Canceled)) {
			return err
		}
	}
	return waitErr
}
