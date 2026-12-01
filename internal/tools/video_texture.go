package tools

import (
	"context"

	videotexture "nahida.live/desktop/internal/tools/video_texture"
)

const (
	VideoTextureProgressEvent        = videotexture.ProgressEvent
	VideoTextureEncoderProgressEvent = videotexture.EncoderProgressEvent
)

type (
	VideoTextureAnalysis        = videotexture.Analysis
	VideoTextureApplyInput      = videotexture.ApplyInput
	VideoTextureResult          = videotexture.Result
	VideoTextureProgress        = videotexture.Progress
	VideoTextureSummary         = videotexture.VideoSummary
	VideoTextureKept            = videotexture.Kept
	VideoTextureEncoderStatus   = videotexture.EncoderStatus
	VideoTextureEncoderProgress = videotexture.EncoderProgress
)

func (t *Tools) VideoTextureAnalyze(ctx context.Context, modPath string) (VideoTextureAnalysis, error) {
	return t.videoTexture.Analyze(ctx, modPath)
}

func (t *Tools) VideoTextureApply(ctx context.Context, input VideoTextureApplyInput) (VideoTextureResult, error) {
	return t.videoTexture.Apply(ctx, input)
}

func (t *Tools) VideoTextureRestore(ctx context.Context, modPath string) (VideoTextureResult, error) {
	return t.videoTexture.Restore(ctx, modPath)
}

func (t *Tools) VideoTextureForget(modPath string) {
	t.videoTexture.Forget(modPath)
}

func (t *Tools) VideoTextureEncoderStatus(ctx context.Context) (VideoTextureEncoderStatus, error) {
	return t.videoTexture.EncoderStatus(ctx)
}

func (t *Tools) VideoTextureInstallEncoder(ctx context.Context) (VideoTextureEncoderStatus, error) {
	return t.videoTexture.InstallEncoder(ctx)
}
