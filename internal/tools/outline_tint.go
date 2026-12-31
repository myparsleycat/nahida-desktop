package tools

import (
	"context"

	outlinetint "nahida.live/desktop/internal/tools/outline_tint"
)

type (
	OutlineTintInspection = outlinetint.Inspection
	OutlineTintApplyInput = outlinetint.ApplyInput
)

func (t *Tools) OutlineTintInspect(ctx context.Context, modPath string) (OutlineTintInspection, error) {
	return t.outlineTint.Inspect(ctx, modPath)
}

func (t *Tools) OutlineTintApply(ctx context.Context, input OutlineTintApplyInput) (OutlineTintInspection, error) {
	if t.modFilesChanged != nil {
		defer t.modFilesChanged()
	}
	return t.outlineTint.Apply(ctx, input)
}

func (t *Tools) OutlineTintColors(ctx context.Context, modPath, file, partID string) ([][3]uint8, error) {
	return t.outlineTint.Colors(ctx, modPath, file, partID)
}
