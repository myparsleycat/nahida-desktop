package modelviewer

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
)

const modelViewerPackedFloatEncoding ModelViewerComputeSourceEncoding = "packed_f32_v1"

func (t *Service) prepareModelViewerComputeSources(
	ctx context.Context,
	sessionID string,
	transport *ModelViewerTransport,
	meshes []modelViewerMeshPayload,
	cache *modelViewerPositionCache,
) error {
	if len(meshes) != len(transport.Meshes) {
		return fmt.Errorf("model viewer payload mesh count mismatch")
	}
	byID := make(map[string]modelViewerMeshPayload, len(meshes))
	for index, mesh := range transport.Meshes {
		byID[mesh.ID] = meshes[index]
	}
	for index := range transport.ComputeDeformers {
		if err := ctx.Err(); err != nil {
			return err
		}
		deformer := &transport.ComputeDeformers[index]
		if deformer.VertexCount <= 0 {
			return fmt.Errorf("invalid compute vertex count")
		}
		used := make([]bool, deformer.VertexCount)
		usedCount := 0
		for _, id := range deformer.MeshIDs {
			mesh, ok := byID[id]
			if !ok {
				return fmt.Errorf("compute deformer %s references missing mesh %s", deformer.ID, id)
			}
			for vertex := range len(mesh.Positions) / 3 {
				source := uint32(vertex)
				if mesh.SourceIndices != nil {
					if len(mesh.SourceIndices) != len(mesh.Positions)/3 {
						return fmt.Errorf("compute mesh %s source index count mismatch", id)
					}
					source = mesh.SourceIndices[vertex]
				}
				source += deformer.meshSourceOffsets[id]
				if uint64(source) >= uint64(deformer.VertexCount) {
					return fmt.Errorf("compute mesh %s index %d exceeds %d vertices", id, source, deformer.VertexCount)
				}
				if !used[source] {
					used[source] = true
					usedCount++
				}
			}
		}
		sources := make([]uint32, 0, usedCount)
		for source, included := range used {
			if included {
				sources = append(sources, uint32(source))
			}
		}
		originalCount := deformer.VertexCount
		var lookup []uint32
		if len(sources) < originalCount || len(deformer.meshSourceOffsets) > 0 {
			lookup = make([]uint32, originalCount)
			for vertex, source := range sources {
				lookup[source] = uint32(vertex)
			}
			deformer.MeshSourceIndices = make(map[string]string, len(deformer.MeshIDs))
			for _, id := range deformer.MeshIDs {
				mesh := byID[id]
				remapped := make([]uint32, len(mesh.Positions)/3)
				for vertex := range remapped {
					source := uint32(vertex)
					if mesh.SourceIndices != nil {
						source = mesh.SourceIndices[vertex]
					}
					remapped[vertex] = lookup[source+deformer.meshSourceOffsets[id]]
				}
				url, err := t.protocol.StoreMemoryBuffer(
					sessionID,
					deformer.ID+".indices."+id,
					modelViewerUint32Bytes(remapped),
					"application/octet-stream",
				)
				if err != nil {
					return err
				}
				deformer.MeshSourceIndices[id] = url
			}
			deformer.VertexCount = len(sources)
		} else {
			sources = nil
		}
		storeLoader := func(
			bufferID string,
			original ModelViewerComputeBinarySource,
			read func(context.Context) ([]byte, error),
		) (string, error) {
			return t.protocol.StoreMemoryLoader(
				sessionID,
				bufferID,
				func(ctx context.Context) (data []byte, err error) {
					defer func() {
						if err != nil && ctx.Err() == nil {
							err = infra.ReportError(
								t.log,
								err,
								"Tools.ModelViewerComputeSource",
								infra.Diagnostic{
									Operation: "prepare-compute-source",
									Stage:     "decode",
									Fields: map[string]any{
										"memorySessionId": sessionID,
										"sourcePath":      original.sourcePath,
										"sourceBytes":     original.ByteLength,
										"bufferId":        bufferID,
									},
								},
							)
						}
					}()
					return cache.load(ctx, bufferID, read)
				},
			)
		}
		if deformer.Kind == modelViewerFrameRecordsKind {
			first := 0
			for i := range deformer.RecordTracks {
				track := &deformer.RecordTracks[i]
				base := track.Base
				end := first + int(base.ByteLength)/base.Stride
				var selected []uint32
				if sources != nil {
					lo, _ := slices.BinarySearch(sources, uint32(first))
					hi, _ := slices.BinarySearch(sources, uint32(end))
					selected = make([]uint32, hi-lo)
					for j, original := range sources[lo:hi] {
						selected[j] = original - uint32(first)
					}
					track.Base.ByteLength = int64(len(selected)) * int64(base.Stride)
				}
				key := fmt.Sprintf("%s.track.%d", deformer.ID, i)
				baseCount := int(track.Base.ByteLength) / base.Stride
				if baseCount == end-first {
					selected = nil
				}
				url, err := storeLoader(key+".base", base, func(ctx context.Context) ([]byte, error) {
					return readModelViewerComputeRecords(ctx, base, selected, baseCount, false)
				})
				if err != nil {
					return err
				}
				track.Base.URL = url
				for j := 0; j < len(track.mapData); j += 4 {
					vertex := binary.LittleEndian.Uint32(track.mapData[j:]) + uint32(first)
					dest := vertex
					if lookup != nil {
						dest = math.MaxUint32
						if used[vertex] {
							dest = lookup[vertex]
						}
					}
					binary.LittleEndian.PutUint32(track.mapData[j:], dest)
				}
				url, err = t.protocol.StoreMemoryBuffer(
					sessionID,
					key+".map",
					track.mapData,
					"application/octet-stream",
				)
				if err != nil {
					return err
				}
				track.Map.URL = url
				track.mapData = nil
				frames := track.Frames
				track.Frames.URL, err = storeLoader(key+".frames", frames, func(ctx context.Context) ([]byte, error) {
					return readModelViewerComputeRecords(ctx, frames, nil, int(frames.ByteLength)/frames.Stride, false)
				})
				if err != nil {
					return err
				}
				first = end
			}
			continue
		}
		registered := make(map[string]ModelViewerComputeBinarySource)
		register := func(source *ModelViewerComputeBinarySource, packed bool) error {
			original := *source
			packed = packed && original.load == nil
			if original.Stride <= 0 || original.ByteLength != int64(originalCount)*int64(original.Stride) {
				return fmt.Errorf("compute source dimensions changed: %s", original.sourcePath)
			}
			key := fmt.Sprintf("%s|%d|%t", original.sourcePath, original.Stride, packed)
			if hit, ok := registered[key]; ok {
				*source = hit
				return nil
			}
			if sources == nil && !packed && original.load == nil &&
				!modelViewerIsZstdPath(original.sourcePath) {
				source.URL = t.protocol.LocalFileURL(original.sourcePath, true)
				registered[key] = *source
				return nil
			}
			stride := original.Stride
			if packed {
				stride = 28
				source.Encoding = modelViewerPackedFloatEncoding
			}
			source.Stride, source.ByteLength = stride, int64(deformer.VertexCount)*int64(stride)
			bufferID := fmt.Sprintf("%s.source.%d", deformer.ID, len(registered))
			vertexCount := deformer.VertexCount
			url, err := storeLoader(bufferID, original, func(ctx context.Context) ([]byte, error) {
				return readModelViewerComputeRecords(ctx, original, sources, vertexCount, packed)
			})
			if err != nil {
				return err
			}
			source.URL = url
			registered[key] = *source
			return nil
		}
		packed := deformer.Kind != modelViewerGIMIShapePoseKind && deformer.Kind != modelViewerMergedDeltaKind
		if err := register(&deformer.Base, packed); err != nil {
			return err
		}
		if merged := deformer.MergedDeltas; merged != nil {
			remap := func(vertex uint32) (uint32, bool) {
				if lookup == nil {
					return vertex, true
				}
				return lookup[vertex], used[vertex]
			}
			url, err := storeLoader(
				deformer.ID+".deltas",
				ModelViewerComputeBinarySource{sourcePath: deformer.ID + ":deltas"},
				func(ctx context.Context) ([]byte, error) { return merged.build(ctx, remap) },
			)
			if err != nil {
				return err
			}
			merged.URL = url
		}
		for pass := range deformer.ShapePasses {
			if err := register(&deformer.ShapePasses[pass].Target, false); err != nil {
				return err
			}
		}
		for stage := range deformer.ShapeStages {
			if err := register(&deformer.ShapeStages[stage].Base, true); err != nil {
				return err
			}
			if err := register(&deformer.ShapeStages[stage].Target, true); err != nil {
				return err
			}
		}
		if deformer.Pose != nil {
			if err := register(&deformer.Pose.Blend, false); err != nil {
				return err
			}
			frames := &deformer.Pose.Frames
			if frames.load == nil && !modelViewerIsZstdPath(frames.sourcePath) {
				frames.URL = t.protocol.LocalFileURL(frames.sourcePath, true)
			} else {
				frameSource := *frames
				readFrames := frames.load
				if readFrames == nil {
					readFrames = func(ctx context.Context) ([]byte, error) {
						return readModelViewerComputeRecords(
							ctx, frameSource, nil, int(frameSource.ByteLength)/frameSource.Stride, false,
						)
					}
				}
				url, err := storeLoader(deformer.ID+".frames", *frames, readFrames)
				if err != nil {
					return err
				}
				frames.URL = url
			}
		}
		t.log.Info(
			fmt.Sprintf(
				"Prepared compute inputs: deformer=%s vertices=%d compactVertices=%d packedDecoded=%t",
				deformer.ID,
				originalCount,
				deformer.VertexCount,
				packed,
			),
			"Tools.ModelViewerComputeSource",
		)
	}
	return ctx.Err()
}

func selectModelViewerComputeRecords(
	ctx context.Context,
	source ModelViewerComputeBinarySource,
	sources []uint32,
	vertexCount int,
) ([]byte, error) {
	raw, err := source.load(ctx)
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) != source.ByteLength {
		return nil, fmt.Errorf("compute records size changed: expected %d, received %d", source.ByteLength, len(raw))
	}
	if sources == nil || len(sources) == vertexCount && int64(vertexCount)*int64(source.Stride) == source.ByteLength {
		return raw, nil
	}
	output := make([]byte, 0, vertexCount*source.Stride)
	for _, index := range sources {
		output = append(output, raw[int(index)*source.Stride:(int(index)+1)*source.Stride]...)
	}
	return output, nil
}

func readModelViewerComputeRecords(
	ctx context.Context,
	source ModelViewerComputeBinarySource,
	sources []uint32,
	vertexCount int,
	packed bool,
) ([]byte, error) {
	if source.Stride <= 0 || source.Stride > 64<<10 ||
		(packed && !isModelViewerPackedObjectStride(source.Stride)) || vertexCount < 0 {
		return nil, fmt.Errorf("invalid compute source stride")
	}
	if source.load != nil {
		return selectModelViewerComputeRecords(ctx, source, sources, vertexCount)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	release, err := diskio.Acquire(ctx, source.sourcePath)
	if err != nil {
		return nil, err
	}
	defer release()

	file, err := openModelViewerResource(ctx, source.sourcePath, maxModelViewerBufferFileBytes)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	if file.size != source.ByteLength {
		return nil, fmt.Errorf(
			"compute source size changed: expected %d, received %d", source.ByteLength, file.size,
		)
	}
	stride := source.Stride
	if packed {
		stride = 28
	}
	if sources == nil && int64(vertexCount) > file.size/int64(source.Stride) {
		return nil, io.ErrUnexpectedEOF
	}
	output := make([]byte, vertexCount*stride)
	if sources == nil && !packed {
		for at := 0; at < len(output); {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			end := min(at+(1<<20), len(output))
			if _, err := io.ReadFull(file, output[at:end]); err != nil {
				return nil, err
			}
			at = end
		}
		return output, ctx.Err()
	}
	chunk := make([]byte, 64<<10)
	start, end := int64(-1), int64(-1)
	for vertex := range vertexCount {
		if vertex%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		index := uint64(vertex)
		if sources != nil {
			index = uint64(sources[vertex])
		}
		if index >= uint64(source.ByteLength/int64(source.Stride)) {
			return nil, fmt.Errorf("compute source index %d exceeds available records", index)
		}
		offset := int64(index) * int64(source.Stride)
		if offset < start || offset+int64(source.Stride) > end {
			n, readErr := file.ReadAt(chunk, offset)
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				return nil, readErr
			}
			start, end = offset, offset+int64(n)
			if n < source.Stride {
				return nil, io.ErrUnexpectedEOF
			}
		}
		record := chunk[int(offset-start) : int(offset-start)+source.Stride]
		if !packed {
			copy(output[vertex*stride:], record)
			continue
		}
		for axis := range 7 {
			var value float32
			if axis < 4 {
				value = modelViewerHalfToFloat(binary.LittleEndian.Uint16(record[axis*2:]))
			} else {
				value = float32(int8(record[8+axis-4]))
			}
			binary.LittleEndian.PutUint32(output[vertex*stride+axis*4:], math.Float32bits(value))
		}
	}
	return output, ctx.Err()
}
