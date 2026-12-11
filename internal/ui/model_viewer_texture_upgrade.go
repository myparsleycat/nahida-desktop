package ui

import (
	"context"

	"github.com/myparsleycat/fairy"
)

func (v *ModelViewer) startTextureUpgrade() {
	scene := v.scene
	if !v.textureUpgradesPending || v.textureUpgradeCancel != nil || v.closed || scene == nil || v.uploading {
		return
	}
	generation := fairy.DeviceGeneration()
	if scene.gpu.matchesGeneration(generation) && v.upgradeTexture(scene.gpu.textures, generation) {
		return
	}
	if original := scene.original; original != nil && original.generation == generation &&
		v.upgradeTexture(original.textures, generation) {
		return
	}
	v.textureUpgradesPending = false
}

func (v *ModelViewer) upgradeTexture(textures map[string]viewerTextureGPU, generation uint64) bool {
	for key, texture := range textures {
		if texture.upgrade == nil {
			continue
		}
		upgrade := *texture.upgrade
		texture.upgrade = nil
		textures[key] = texture
		ctx, cancel := context.WithCancel(v.ctx)
		v.textureUpgradeCancel = cancel
		viewerTextures.retain(texture.resource)
		resourceID := texture.resourceID
		encode, log, post := v.tools.ViewerTextureDDS, v.log, v.previewJob(fairy.Go)
		go func() {
			replacement, err := upgrade.upload(ctx, encode, texture, generation)
			texture.release()
			reportViewerTextureCompression(log, err, upgrade)
			post(func() {
				current := ctx.Err() == nil && fairy.DeviceGeneration() == generation
				cancel()
				v.textureUpgradeCancel = nil
				v.installTextureUpgrade(key, resourceID, replacement, current)
				v.startTextureUpgrade()
			})
		}()
		return true
	}
	return false
}

func (v *ModelViewer) installTextureUpgrade(key string, resourceID uint64, replacement viewerTextureGPU, current bool) {
	if replacement.resource == nil {
		return
	}
	scene := v.scene
	if current && scene != nil {
		var textures map[string]viewerTextureGPU
		switch {
		case scene.gpu != nil && scene.gpu.textures[key].resourceID == resourceID:
			textures = scene.gpu.textures
		case scene.original != nil && scene.original.textures[key].resourceID == resourceID:
			textures = scene.original.textures
		}
		if textures != nil {
			old := textures[key]
			textures[key] = replacement
			old.release()
			v.revision++
			v.redrawViewports()
			return
		}
	}
	replacement.release()
}

func (u viewerTextureUpgrade) upload(
	ctx context.Context, encode viewerTextureEncoder, source viewerTextureGPU, generation uint64,
) (viewerTextureGPU, error) {
	dds, err := encode(ctx, u.content, u.width, u.height, func() ([]byte, error) {
		var pixels []byte
		err := fairy.UseDevice(func(g fairy.GPU) error {
			if g.Generation != generation {
				return context.Canceled
			}
			target, err := blitViewerTexture(g.Device, g.Context, g.Generation, source.view, u.width, u.height, false)
			if err != nil {
				return err
			}
			defer target.Release()
			pixels, _, err = g.Context.ReadPixels(target)
			return err
		})
		return pixels, err
	})
	if err != nil {
		return viewerTextureGPU{}, err
	}
	data := viewerTextureData{
		flags:        source.flags,
		normalMode:   source.normalMode,
		sourceFormat: source.format,
		outlineMask:  source.outlineMask,
	}
	if err := data.setCompressedMips(dds); err != nil {
		return viewerTextureGPU{}, err
	}
	key := data.assetKey()
	var replacement viewerTextureGPU
	err = fairy.UseDevice(func(g fairy.GPU) error {
		if g.Generation != generation {
			return context.Canceled
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		replacement, err = data.uploadAsset(g, key)
		return err
	})
	return replacement, err
}
