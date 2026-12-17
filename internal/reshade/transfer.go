package reshade

import "context"

func (r *ReShade) runTransfer(
	ctx context.Context, name, destination, url string, run func(context.Context, func(int64, int64)) error,
) error {
	return r.transfer.RunDownload(ctx, name, destination, url, run, func(err error) error {
		if err == nil {
			r.emitStatus()
		}
		return r.report(err, "Download", "transfer", map[string]any{"name": name, "path": destination})
	})
}
