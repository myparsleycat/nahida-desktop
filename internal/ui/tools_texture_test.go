package ui

import (
	"testing"

	"nahida.live/desktop/internal/tools"
)

func TestTextureBatchProgress(t *testing.T) {
	run := textureRun{current: 1, total: 1}
	if got := run.batchProgress(); got != 0 {
		t.Errorf("first file started: got %v, want 0", got)
	}

	percent := 100.0
	run = textureRun{
		current: 2,
		total:   4,
		upscale: &tools.TextureUpscaleProgressEvent{Phase: "download", Percent: &percent},
	}
	if got := run.batchProgress(); got != 0.25 {
		t.Errorf("runtime downloaded: got %v, want 0.25", got)
	}
	run.upscale.Phase = "done"
	if got := run.batchProgress(); got != 0.5 {
		t.Errorf("second file finished: got %v, want 0.5", got)
	}
}
