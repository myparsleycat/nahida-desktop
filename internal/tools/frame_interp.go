package tools

import (
	"context"

	frameinterp "nahida.live/desktop/internal/tools/frame_interp"
)

const FrameInterpProgressEvent = frameinterp.ProgressEvent

type (
	FrameInterpAnalysis   = frameinterp.Analysis
	FrameInterpApplyInput = frameinterp.ApplyInput
	FrameInterpResult     = frameinterp.Result
	FrameInterpProgress   = frameinterp.Progress
	FrameInterpTrack      = frameinterp.TrackSummary
	FrameInterpKept       = frameinterp.Kept
)

func (t *Tools) FrameInterpImporters() []string {
	return frameinterp.Importers()
}

func (t *Tools) FrameInterpAnalyze(ctx context.Context, modPath string) (FrameInterpAnalysis, error) {
	return t.frameInterp.Analyze(ctx, modPath)
}

func (t *Tools) FrameInterpApply(ctx context.Context, input FrameInterpApplyInput) (FrameInterpResult, error) {
	return t.frameInterp.Apply(ctx, input)
}

func (t *Tools) FrameInterpForget(modPath string) {
	t.frameInterp.Forget(modPath)
}

func (t *Tools) FrameInterpRestore(ctx context.Context, modPath string) (FrameInterpResult, error) {
	return t.frameInterp.Restore(ctx, modPath)
}
