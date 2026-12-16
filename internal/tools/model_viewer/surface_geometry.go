package modelviewer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/platform"
)

type SurfaceGeometry struct {
	Draw        DrawSource `json:"-"`
	Positions   []float32
	VertexIDs   []uint32
	Indices     []uint32
	Fingerprint string
}

func readSurfaceFile(ctx context.Context, files *modFiles, name string) ([]byte, error) {
	path := name
	var err error
	if files != nil {
		files.readers.RLock()
		defer files.readers.RUnlock()
		if files.closed {
			return nil, context.Canceled
		}
		path, err = files.pathContext(ctx, path)
		if err != nil {
			return nil, err
		}
	}
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return nil, err
	}
	defer release()
	return os.ReadFile(path)
}

// Capture provenance before scratch buffers are released, using only hashes of
// the bytes read for decoding. Index hashes belong to the cached decoded format.
// A vertex file is hashed from its cached bytes when first asked for, since most
// buffers a load reads never need provenance.
// A cache that does not hash its sources has no provenance and returns nil.
func (c *modelViewerBufferCache) surfaceSourceFiles(
	root, ibPath, ibFormat string,
	positionFiles ...string,
) (map[string][32]byte, error) {
	if !c.hashSources {
		return nil, nil
	}
	type unhashed struct {
		name, key string
		data      []byte
	}
	var pending []unhashed
	c.mu.Lock()
	digest, ok := c.sourceHashes[modelViewerIndicesKey(ibPath, ibFormat)]
	if !ok {
		c.mu.Unlock()
		return nil, fmt.Errorf("surface index provenance unavailable: %s", ibPath)
	}
	files := map[string][32]byte{ibPath: digest}
	for _, name := range positionFiles {
		if name == "" {
			continue
		}
		if !filepath.IsAbs(name) {
			name = filepath.Join(root, filepath.FromSlash(name))
		}
		key := strings.ToLower(name)
		if digest, ok := c.sourceHashes[key]; ok {
			files[name] = digest
			continue
		}
		data, ok := c.files[key]
		if !ok {
			c.mu.Unlock()
			return nil, fmt.Errorf("surface vertex provenance unavailable: %s", name)
		}
		pending = append(pending, unhashed{name: name, key: key, data: data})
	}
	c.mu.Unlock()
	if len(pending) == 0 {
		return files, nil
	}

	digests := make([][32]byte, len(pending))
	for index, file := range pending {
		digests[index] = sha256.Sum256(file.data)
		files[file.name] = digests[index]
	}
	c.mu.Lock()
	for index, file := range pending {
		// A file released and read again meanwhile holds other bytes than the ones hashed.
		if current, ok := c.files[file.key]; ok && sameModelViewerBytes(current, file.data) {
			c.sourceHashes[file.key] = digests[index]
		}
	}
	c.mu.Unlock()
	return files, nil
}

func sameModelViewerBytes(left, right []byte) bool {
	return len(left) == len(right) && (len(left) == 0 || &left[0] == &right[0])
}

func prepareSurfaceSnapshots(
	ctx context.Context,
	sources map[string]DrawSource,
	meshes []ModelViewerMeshTransport,
	payloads []modelViewerMeshPayload,
	spool *modelViewerSpool,
) error {
	for i, mesh := range meshes {
		source, ok := sources[mesh.ID]
		if !ok {
			continue
		}
		payload := payloads[i]
		ids := slices.Clone(payload.SourceIndices)
		if len(ids) == 0 {
			ids = make([]uint32, len(payload.Positions)/3)
			for k := range ids {
				ids[k] = uint32(k)
			}
		}
		length := 4 + len(payload.Positions)*4 + len(ids)*4
		encode := func(w io.Writer) error {
			out := newModelViewerChunkWriter(w)
			out.uint32(uint32(len(ids)))
			out.float32s(payload.Positions)
			out.uint32s(ids)
			return out.close()
		}
		if spool == nil {
			var buffer bytes.Buffer
			if err := encode(&buffer); err != nil {
				return err
			}
			raw := buffer.Bytes()
			source.surfaceRead = func(context.Context) ([]byte, error) { return raw, nil }
		} else {
			offset, err := spool.appendStream(ctx, length, encode)
			if err != nil {
				return err
			}
			source.surfaceRead = func(ctx context.Context) ([]byte, error) { return spool.read(ctx, offset, length) }
		}
		sources[mesh.ID] = source
	}
	return ctx.Err()
}

func (t *Service) SurfaceGeometry(ctx context.Context, sessionID, meshID string) (SurfaceGeometry, error) {
	source, ok := t.DrawSource(sessionID, meshID)
	if !ok || source.surfaceRead == nil {
		return SurfaceGeometry{}, fmt.Errorf("surface mesh session is unavailable")
	}

	var ib []byte
	fingerprint := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(source.surfaceFiles)) {
		raw, err := readSurfaceFile(ctx, source.files, name)
		if err != nil {
			return SurfaceGeometry{}, err
		}
		if sha256.Sum256(raw) != source.surfaceFiles[name] {
			return SurfaceGeometry{}, fmt.Errorf("surface source changed: %s", name)
		}
		_, _ = fingerprint.Write(raw)
		if platform.SamePathFold(name, source.IBPath) {
			ib = raw
		}
	}

	raw, err := source.surfaceRead(ctx)
	if err != nil {
		return SurfaceGeometry{}, err
	}
	var geometry SurfaceGeometry
	if len(raw) < 4 {
		return geometry, fmt.Errorf("truncated surface snapshot")
	}
	vertices := int(binary.LittleEndian.Uint32(raw))
	if vertices > (len(raw)-4)/16 || len(raw) != 4+vertices*16 {
		return geometry, fmt.Errorf("invalid surface snapshot length")
	}
	geometry.Positions = make([]float32, vertices*3)
	geometry.VertexIDs = make([]uint32, vertices)
	for i := range geometry.Positions {
		geometry.Positions[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[4+i*4:]))
	}
	for i := range geometry.VertexIDs {
		geometry.VertexIDs[i] = binary.LittleEndian.Uint32(raw[4+vertices*12+i*4:])
	}

	indices, err := modelViewerDecodeIndices(ib, source.IBFormat)
	if err != nil {
		return geometry, err
	}
	faces := source.IndexCount / 3
	if source.Auto {
		faces = (len(indices) - source.StartIndex) / 3
	}
	if source.sourceFaces != nil {
		faces = len(source.sourceFaces)
	}
	if source.StartIndex < 0 || source.StartIndex > len(indices) || faces <= 0 {
		return geometry, fmt.Errorf("invalid surface draw range")
	}
	for face := range faces {
		original, err := source.SourceFaceIndex(face)
		if err != nil {
			return geometry, err
		}
		start := source.StartIndex + original*3
		if start < 0 || start+3 > len(indices) {
			return geometry, fmt.Errorf("surface triangle outside index buffer")
		}
		geometry.Indices = append(geometry.Indices, indices[start:start+3]...)
	}

	if _, ok = t.DrawSource(sessionID, meshID); !ok {
		return geometry, fmt.Errorf("surface mesh session closed")
	}
	geometry.Draw = source
	geometry.Fingerprint = fmt.Sprintf("%x", fingerprint.Sum(nil))
	return geometry, ctx.Err()
}
