package modelviewer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

// WallpaperTextureSource links an immutable archive block to the DDS content key computed on its first upload.
type WallpaperTextureSource struct {
	filename string
	log      *infra.Log
}

func (s *WallpaperTextureSource) checksum(key [32]byte) [32]byte {
	return sha256.Sum256(append(key[:], filepath.Base(s.filename)...))
}

func (s *WallpaperTextureSource) CachedKey(ctx context.Context) ([32]byte, bool) {
	release, err := diskio.Acquire(ctx, s.filename)
	if err != nil {
		return [32]byte{}, false
	}
	defer release()
	file, err := os.Open(s.filename)
	if err != nil {
		return [32]byte{}, false
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, 2*sha256.Size+1))
	if err != nil || len(data) != 2*sha256.Size {
		return [32]byte{}, false
	}
	key := [32]byte(data[:sha256.Size])
	if s.checksum(key) != [32]byte(data[sha256.Size:]) {
		return [32]byte{}, false
	}
	return key, true
}

func (s *WallpaperTextureSource) RememberKey(ctx context.Context, key [32]byte) {
	release, err := diskio.Acquire(ctx, s.filename)
	if err != nil {
		return
	}
	defer release()
	checksum := s.checksum(key)
	if err := platform.WriteFileAtomic(s.filename, append(key[:], checksum[:]...), 0o600); err != nil {
		_ = infra.ReportError(s.log, err, "ModelViewer.wallpaper", infra.Diagnostic{Operation: "cache-texture-key"})
	}
}

func (t *Service) wallpaperTexturePrefix(scene *WallpaperScene) string {
	if t.appData == nil {
		return ""
	}
	scene.mu.RLock()
	defer scene.mu.RUnlock()
	name, ok := strings.CutSuffix(filepath.Base(scene.filename), ".scene")
	if !ok || len(name) != 2*sha256.Size {
		return ""
	}
	if _, err := hex.DecodeString(name); err != nil {
		return ""
	}
	info, err := os.Stat(scene.filename)
	if err != nil || !os.SameFile(info, scene.fileInfo) || info.Size() != scene.fileInfo.Size() ||
		!info.ModTime().Equal(scene.fileInfo.ModTime()) {
		return ""
	}
	dir, err := t.appData.EnsureDir(appdata.ViewerTextureCacheDir)
	if err != nil {
		_ = infra.ReportError(t.log, err, "ModelViewer.wallpaper", infra.Diagnostic{Operation: "open-texture-cache"})
		return ""
	}
	id := sha256.Sum256([]byte(fmt.Sprintf("%s-%x-%x", name, info.Size(), info.ModTime().UnixNano())))
	return filepath.Join(dir, fmt.Sprintf("%x-", id))
}

func (t *Service) LoadWallpaperScene(ctx context.Context, scene *WallpaperScene) (ModelViewerTransport, error) {
	if scene == nil {
		return ModelViewerTransport{}, errors.New("missing wallpaper scene")
	}
	ctx, endLoad := t.beginModelViewerLoad(ctx)
	defer endLoad()
	if err := ctx.Err(); err != nil {
		return ModelViewerTransport{}, err
	}
	m := &scene.metadata
	var transport ModelViewerTransport
	if err := json.Unmarshal(m.Transport, &transport); err != nil {
		return ModelViewerTransport{}, fmt.Errorf("decode wallpaper transport: %w", err)
	}
	if len(transport.Meshes) == 0 || transport.ModPath != "" || transport.MemorySessionID != "" {
		return ModelViewerTransport{}, errors.New("invalid wallpaper scene transport")
	}
	for _, index := range m.IndirectVariables {
		if index < 0 || index >= len(transport.Variables) {
			return ModelViewerTransport{}, errors.New("invalid wallpaper scene variable index")
		}
		transport.Variables[index].indirect = true
	}
	for _, override := range m.Bangs {
		transport.bangOverrides = append(transport.bangOverrides, modelViewerBangOverride{
			character: override.Character, form: override.Form, conditions: override.Conditions,
		})
	}
	id := t.protocol.CreateMemorySession()
	keep := false
	defer func() {
		if !keep {
			t.releaseModelViewerResources(id, nil)
		}
	}()
	resources := make([]string, len(m.Resources))
	bind := func(ref *string) error {
		if *ref == "" {
			return nil
		}
		number, err := strconv.Atoi(*ref)
		if err != nil || number < 1 || number > len(resources) {
			return fmt.Errorf("invalid wallpaper scene resource reference %q", *ref)
		}
		index := number - 1
		if resources[index] == "" {
			resources[index], err = t.protocol.StoreMemoryLoader(
				id,
				strconv.Itoa(number),
				func(ctx context.Context) ([]byte, error) {
					return scene.read(ctx, index)
				},
			)
			if err != nil {
				return err
			}
		}
		*ref = resources[index]
		return nil
	}
	prefix := t.wallpaperTexturePrefix(scene)
	for key, texture := range transport.Textures {
		resource := texture.URL
		if err := bind(&texture.URL); err != nil {
			return ModelViewerTransport{}, err
		}
		if prefix != "" && resource != "" && texture.Encoding == "dds" && texture.MipCount == 1 &&
			texture.FallbackURL == "" {
			texture.WallpaperSource = &WallpaperTextureSource{filename: prefix + resource + ".key", log: t.log}
		}
		if err := bind(&texture.FallbackURL); err != nil {
			return ModelViewerTransport{}, err
		}
		transport.Textures[key] = texture
	}
	if err := rewriteWallpaperGeometryURLs(&transport, bind); err != nil {
		return ModelViewerTransport{}, err
	}
	transport.MemorySessionID = id
	if err := t.registerModelViewerSession(ctx, transport, &modelViewerSession{}); err != nil {
		return ModelViewerTransport{}, err
	}
	keep = true
	return transport, nil
}

func rewriteWallpaperGeometryURLs(transport *ModelViewerTransport, rewrite func(*string) error) error {
	var urls []*string
	for i := range transport.Meshes {
		mesh := &transport.Meshes[i]
		urls = append(urls, &mesh.GeometryURL, &mesh.SourceIndicesURL, &mesh.BlendURL)
		for i := range mesh.ShapeTargets {
			target := &mesh.ShapeTargets[i]
			urls = append(urls, &target.PositionsURL, &target.LowPositionsURL)
		}
		for i := range mesh.PositionVariants {
			urls = append(urls, &mesh.PositionVariants[i].GeometryURL)
		}
	}
	for i := range transport.ComputeDeformers {
		deformer := &transport.ComputeDeformers[i]
		for _, mesh := range slices.Sorted(maps.Keys(deformer.MeshSourceIndices)) {
			ref := deformer.MeshSourceIndices[mesh]
			if err := rewrite(&ref); err != nil {
				return fmt.Errorf("compute deformer %q mesh %q source indices: %w", deformer.ID, mesh, err)
			}
			deformer.MeshSourceIndices[mesh] = ref
		}
		urls = append(urls, &deformer.Base.URL)
		for i := range deformer.ShapePasses {
			urls = append(urls, &deformer.ShapePasses[i].Target.URL)
		}
		for i := range deformer.ShapeStages {
			stage := &deformer.ShapeStages[i]
			urls = append(urls, &stage.Base.URL, &stage.Target.URL)
		}
		for i := range deformer.RecordTracks {
			track := &deformer.RecordTracks[i]
			urls = append(urls, &track.Base.URL, &track.Frames.URL, &track.Map.URL)
		}
		if pose := deformer.Pose; pose != nil {
			urls = append(urls, &pose.Blend.URL, &pose.Frames.URL)
		}
		if deltas := deformer.MergedDeltas; deltas != nil {
			urls = append(urls, &deltas.URL)
		}
	}
	for _, ref := range urls {
		if err := rewrite(ref); err != nil {
			return err
		}
	}
	return nil
}
