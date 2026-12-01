package tools

import (
	"context"

	"nahida.live/desktop/internal/tools/computeanim"
)

const ComputeAnimProgressEvent = computeanim.ProgressEvent

type (
	ComputeAnimAnalysis   = computeanim.Analysis
	ComputeAnimApplyInput = computeanim.ApplyInput
	ComputeAnimResult     = computeanim.Result
	ComputeAnimProgress   = computeanim.Progress
	ComputeAnimTrack      = computeanim.TrackSummary
	ComputeAnimKept       = computeanim.Kept
)

func (t *Tools) ComputeAnimImporters() []string {
	return computeanim.Importers()
}

func (t *Tools) ComputeAnimAnalyze(ctx context.Context, modPath string) (ComputeAnimAnalysis, error) {
	return t.computeAnim.Analyze(ctx, modPath)
}

func (t *Tools) ComputeAnimApply(ctx context.Context, input ComputeAnimApplyInput) (ComputeAnimResult, error) {
	return t.computeAnim.Apply(ctx, input)
}

func (t *Tools) ComputeAnimForget(modPath string) {
	t.computeAnim.Forget(modPath)
}

func (t *Tools) ComputeAnimRestore(ctx context.Context, modPath string) (ComputeAnimResult, error) {
	return t.computeAnim.Restore(ctx, modPath)
}
