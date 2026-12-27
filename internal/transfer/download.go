package transfer

import (
	"context"
	"time"

	"github.com/google/uuid"
)

func (t *Transfer) RunDownload(
	ctx context.Context,
	name, destination, url string,
	run func(context.Context, func(int64, int64)) error,
	finish func(error) error,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	pid := uuid.NewString()
	_, err := t.Create(CreateParams{
		PID: pid, Type: "download", Name: name, Path: destination, InitialStatus: StatusPending,
		RestartData: true,
		Data:        Data{Files: []DownloadFile{{ID: pid, Name: name, URL: url}}},
	})
	if err != nil {
		return err
	}
	result := make(chan error, 1)
	err = t.RegisterRunner(pid, func(runCtx context.Context, queue *Transfer, pid string) error {
		// Each attempt owns its temporary files, so retries remain valid after the original caller returns.
		status := StatusProgress
		err := queue.ResetTransfer(pid)
		if err == nil {
			err = queue.UpdateRunning(pid, Updates{Status: &status})
		}
		if err == nil {
			err = run(runCtx, func(downloaded, total int64) {
				if runCtx.Err() == nil {
					_ = queue.UpdateRunning(pid, Updates{TransferredSize: &downloaded, TotalSize: &total})
				}
			})
		}
		if err == nil {
			err = runCtx.Err()
		}
		if err == nil {
			status = StatusCompleted
			progress, completed := float64(100), 1
			err = queue.UpdateRunning(pid, Updates{
				Status: &status, Progress: &progress, TransferredFiles: &completed,
			})
		}
		err = finish(err)
		select {
		case result <- err:
		default:
		}
		return err
	})
	if err != nil {
		_ = t.Cancel(pid)
		return err
	}

	t.mu.Lock()
	queueDone := t.queueDone
	t.mu.Unlock()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-result:
			return err
		case <-queueDone:
			// A pending runner never publishes a result if the worker stops before its turn.
			select {
			case err := <-result:
				return err
			default:
				_ = t.Cancel(pid)
				return context.Canceled
			}
		case <-ctx.Done():
			_ = t.Cancel(pid)
			return ctx.Err()
		case <-ticker.C:
			record, exists := t.Get(pid)
			if !exists || record.Status == StatusPaused || record.Status == StatusCanceled {
				return context.Canceled
			}
		}
	}
}
