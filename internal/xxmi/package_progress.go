package xxmi

import (
	"context"

	"nahida.live/desktop/internal/github"
)

func (x *XXMI) downloadPackageFile(ctx context.Context, pkg, version string, request github.FileRequest) error {
	progress, finish := x.packageDownloadProgress(ctx, pkg, version)
	request.Progress = progress
	err := x.github.DownloadFile(ctx, request)
	finish(err)
	return err
}

func (x *XXMI) packageDownloadProgress(
	ctx context.Context, pkg, version string,
) (func(downloaded, total int64), func(error)) {
	run, hasRun := updateRunOf(ctx)
	if x.eventEmit == nil && !hasRun {
		return func(int64, int64) {}, func(error) {}
	}
	payload := func(stage string) map[string]any {
		data := map[string]any{"package": pkg, "version": version, "stage": stage}
		if hasRun {
			data["run"] = run
		}
		return data
	}
	report := func(downloaded, total int64) {
		if hasRun {
			x.updateInstallDownload(run, downloaded, total, true)
		}
		if x.eventEmit != nil {
			data := payload("download")
			data["downloaded"], data["total"] = downloaded, total
			x.eventEmit("xxmi:package-progress", data)
		}
	}

	_, overlay := lookupOverlayPackage(pkg)
	peak, lastTotal := int64(-1), int64(0)
	progress := func(downloaded, total int64) {
		if overlay || pkg == "xxmi-libs" {
			// In-memory retries restart the current file at zero, even after reading all expected bytes.
			if downloaded <= peak && total == lastTotal {
				return
			}
			peak, lastTotal = max(peak, downloaded), total
			if total > 0 && peak >= total {
				return
			}
			downloaded = peak
		}
		report(downloaded, total)
	}
	return progress, func(err error) {
		if err == nil && lastTotal > 0 && peak >= lastTotal {
			report(lastTotal, lastTotal)
		}
		if hasRun {
			x.updateInstallDownload(run, 0, 0, false)
		}
		if x.eventEmit == nil {
			return
		}
		stage := "downloaded"
		if err != nil {
			stage = "failed"
		}
		x.eventEmit("xxmi:package-progress", payload(stage))
	}
}
