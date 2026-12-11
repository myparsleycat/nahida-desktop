package xxmi

import (
	"context"

	"nahida.live/desktop/internal/github"
)

func (x *XXMI) downloadPackageFile(ctx context.Context, pkg, version string, request github.FileRequest) error {
	request, finish := x.packageDownloadProgress(ctx, pkg, version, request)
	err := x.github.DownloadFile(ctx, request)
	finish(err)
	return err
}

func (x *XXMI) downloadPackageBytes(
	ctx context.Context, pkg, version string, request github.FileRequest,
) ([]byte, error) {
	request, finish := x.packageDownloadProgress(ctx, pkg, version, request)
	data, err := x.github.DownloadBytes(ctx, request)
	finish(err)
	return data, err
}

func (x *XXMI) packageDownloadProgress(
	ctx context.Context, pkg, version string, request github.FileRequest,
) (github.FileRequest, func(error)) {
	run, hasRun := updateRunOf(ctx)
	if x.eventEmit == nil && !hasRun {
		return request, func(error) {}
	}
	payload := func(stage string) map[string]any {
		data := map[string]any{"package": pkg, "version": version, "stage": stage}
		if hasRun {
			data["run"] = run
		}
		return data
	}
	request.Progress = func(downloaded, total int64) {
		if hasRun {
			x.updateInstallDownload(run, downloaded, total, true)
		}
		if x.eventEmit != nil {
			data := payload("download")
			data["downloaded"], data["total"] = downloaded, total
			x.eventEmit("xxmi:package-progress", data)
		}
	}
	return request, func(err error) {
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
