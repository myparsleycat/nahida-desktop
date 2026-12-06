package modelviewer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
)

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
	for key, texture := range transport.Textures {
		if err := bind(&texture.URL); err != nil {
			return ModelViewerTransport{}, err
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
