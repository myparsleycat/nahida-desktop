package tools

import (
	"context"
	"image"

	facehash "nahida.live/desktop/internal/tools/face_hash"
	glossmask "nahida.live/desktop/internal/tools/gloss_mask"
	lightmapblend "nahida.live/desktop/internal/tools/lightmap_blend"
	"nahida.live/desktop/internal/tools/mipmaps"
	normalmap "nahida.live/desktop/internal/tools/normal_map"
	outlinetint "nahida.live/desktop/internal/tools/outline_tint"
	stfixlink "nahida.live/desktop/internal/tools/stfix_link"
)

func (t *Tools) FaceHashInspect(ctx context.Context, modPath string) (facehash.Inspection, error) {
	return t.faceHash.Inspect(ctx, modPath)
}

func (t *Tools) FaceHashApply(ctx context.Context, modPath string, files []string) (facehash.Inspection, error) {
	defer t.changedModFiles()
	return t.faceHash.Apply(ctx, modPath, files)
}

func (t *Tools) MipmapsInspect(ctx context.Context, modPath string) (mipmaps.Inspection, error) {
	return t.mipmaps.Inspect(ctx, modPath)
}

func (t *Tools) MipmapsApply(ctx context.Context, modPath string, files []string, undo bool,
	progress func(done, total int),
) (mipmaps.Inspection, error) {
	defer t.changedModFiles()
	return t.mipmaps.Apply(ctx, modPath, files, undo, progress)
}

func (t *Tools) NormalMapInspect(ctx context.Context, modPath string) (normalmap.Inspection, error) {
	return t.normalMap.Inspect(ctx, modPath)
}

func (t *Tools) NormalMapPreview(ctx context.Context, modPath, file, partID string, settings normalmap.Settings,
) (*image.NRGBA, error) {
	return t.normalMap.Preview(ctx, modPath, file, partID, settings)
}

func (t *Tools) NormalMapApply(ctx context.Context, input normalmap.ApplyInput) (normalmap.Inspection, error) {
	defer t.changedModFiles()
	return t.normalMap.Apply(ctx, input)
}

func (t *Tools) OutlineTintInspect(ctx context.Context, modPath string) (outlinetint.Inspection, error) {
	return t.outlineTint.Inspect(ctx, modPath)
}

func (t *Tools) OutlineTintApply(ctx context.Context, input outlinetint.ApplyInput) (outlinetint.Inspection, error) {
	defer t.changedModFiles()
	return t.outlineTint.Apply(ctx, input)
}

func (t *Tools) OutlineTintColors(ctx context.Context, modPath, file, partID string) ([][3]uint8, error) {
	return t.outlineTint.Colors(ctx, modPath, file, partID)
}

func (t *Tools) STFixLinkInspect(ctx context.Context, modPath string) (stfixlink.Inspection, error) {
	return t.stfixLink.Inspect(ctx, modPath)
}

func (t *Tools) STFixLinkApply(ctx context.Context, modPath string, action stfixlink.Action, files []string,
) (stfixlink.Inspection, error) {
	defer t.changedModFiles()
	return t.stfixLink.Apply(ctx, modPath, action, files)
}

func (t *Tools) LightmapBlendInspect(ctx context.Context, modPath string) (lightmapblend.Inspection, error) {
	return t.lightmapBlend.Inspect(ctx, modPath)
}

func (t *Tools) LightmapBlendOpen(ctx context.Context, input lightmapblend.ApplyInput) (lightmapblend.Sheet, error) {
	return t.lightmapBlend.Open(ctx, input)
}

func (t *Tools) LightmapBlendApply(ctx context.Context, input lightmapblend.ApplyInput,
) (lightmapblend.Inspection, error) {
	defer t.changedModFiles()
	return t.lightmapBlend.Apply(ctx, input)
}

func (t *Tools) LightmapBlendRestore(ctx context.Context, modPath, lightmap string) (lightmapblend.Inspection, error) {
	defer t.changedModFiles()
	return t.lightmapBlend.Restore(ctx, modPath, lightmap)
}

func (t *Tools) GlossMaskInspect(ctx context.Context, modPath string) (glossmask.Inspection, error) {
	return t.glossMask.Inspect(ctx, modPath)
}

func (t *Tools) GlossMaskOpen(ctx context.Context, target glossmask.Target) (*glossmask.Sheet, error) {
	return t.glossMask.Open(ctx, target)
}

func (t *Tools) GlossMaskApply(ctx context.Context, target glossmask.Target, sheet *glossmask.Sheet,
	layers []*glossmask.Layer, share bool,
) (glossmask.Inspection, error) {
	defer t.changedModFiles()
	return t.glossMask.Apply(ctx, target, sheet, layers, share)
}

func (t *Tools) GlossMaskRemove(
	ctx context.Context,
	target glossmask.Target,
	sheet *glossmask.Sheet,
) (glossmask.Inspection, error) {
	defer t.changedModFiles()
	return t.glossMask.Remove(ctx, target, sheet)
}

func (t *Tools) changedModFiles() {
	if t.modFilesChanged != nil {
		t.modFilesChanged()
	}
}
