package tools

import (
	"context"
	"image"

	"nahida.live/desktop/internal/tools/texture"
)

func (t *Tools) CachedModelPreview(ctx context.Context, key string, size int) image.Image {
	return t.texture.CachedModelPreview(ctx, key, size)
}

func (t *Tools) SaveModelPreview(ctx context.Context, key string, pixels func() (*image.NRGBA, error)) error {
	return t.texture.SaveModelPreview(ctx, key, pixels)
}

func (t *Tools) ViewerTextureDDS(
	ctx context.Context, key [32]byte, width, height uint32, pixels func() ([]byte, error),
) ([]byte, error) {
	return t.texture.ViewerTextureDDS(ctx, key, width, height, pixels)
}

type (
	TextureResizeSettings         = texture.TextureResizeSettings
	TextureResizeSettingsPatch    = texture.TextureResizeSettingsPatch
	TextureResizeListItem         = texture.TextureResizeListItem
	TextureResizeRunInput         = texture.TextureResizeRunInput
	TextureResizeModInput         = texture.TextureResizeModInput
	TextureResizeFileRunInput     = texture.TextureResizeFileRunInput
	TextureResizeFileResult       = texture.TextureResizeFileResult
	TextureResizeResult           = texture.TextureResizeResult
	TextureResizeProgressEvent    = texture.TextureResizeProgressEvent
	TextureUpscaleProgressEvent   = texture.TextureUpscaleProgressEvent
	TextureUpscaleRuntimeStatus   = texture.TextureUpscaleRuntimeStatus
	TextureUpscaleRuntimeStatuses = texture.TextureUpscaleRuntimeStatuses
)

func (t *Tools) GetTextureResizeSettings(ctx context.Context) (TextureResizeSettings, error) {
	return t.texture.GetTextureResizeSettings(ctx)
}

func (t *Tools) SaveTextureResizeSettings(
	ctx context.Context,
	patch TextureResizeSettingsPatch,
) (TextureResizeSettings, error) {
	return t.texture.SaveTextureResizeSettings(ctx, patch)
}

func (t *Tools) ListTextureMod(
	ctx context.Context,
	modPath string,
	patch *TextureResizeSettingsPatch,
) ([]TextureResizeListItem, error) {
	return t.texture.ListTextureMod(ctx, modPath, patch)
}

func (t *Tools) GetTextureResizeState() TextureResizeProgressEvent {
	return t.texture.GetTextureResizeState()
}

func (t *Tools) ResizeTextureMod(
	ctx context.Context,
	modPath string,
	input TextureResizeModInput,
) (TextureResizeResult, error) {
	return t.texture.ResizeTextureMod(ctx, modPath, input)
}

func (t *Tools) ResizeTextureFile(ctx context.Context, input TextureResizeFileRunInput) (TextureResizeResult, error) {
	return t.texture.ResizeTextureFile(ctx, input)
}

func (t *Tools) GetTextureUpscaleRuntimeStatus(ctx context.Context) (TextureUpscaleRuntimeStatuses, error) {
	return t.texture.GetTextureUpscaleRuntimeStatus(ctx)
}
