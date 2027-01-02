package xxmi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"nahida.live/desktop/internal/platform"
)

type runtimeRestore struct {
	folder       string
	folderInfo   os.FileInfo
	backupFolder string
	changes      []runtimeFileChange
}

type runtimeFileChange struct {
	name         string
	previous     []byte
	deployedHash string
}

type RuntimeRestoreRollbackError struct {
	BackupFolder string
	Err          error
}

func (e *RuntimeRestoreRollbackError) Error() string {
	if e.BackupFolder == "" {
		return fmt.Sprintf("recover previous XXMI runtime: %v", e.Err)
	}
	return fmt.Sprintf("recover previous XXMI runtime (backup at %s): %v", e.BackupFolder, e.Err)
}

func (e *RuntimeRestoreRollbackError) Unwrap() error { return e.Err }

func (r *runtimeRestore) record(name string, previous []byte, deployedHash string) {
	if r != nil {
		r.changes = append(r.changes, runtimeFileChange{name: name, previous: previous, deployedHash: deployedHash})
	}
}

func (r *runtimeRestore) rollback(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	root, err := openInstallRoot(r.folder)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	info, err := root.root.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(info, r.folderInfo) {
		return fmt.Errorf("importer folder changed during DLL restoration: %s", r.folder)
	}

	var rollbackErr error
	for _, change := range slices.Backward(r.changes) {
		if err := change.undo(ctx, root); err != nil {
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("recover %s: %w", change.name, err))
		}
	}
	return rollbackErr
}

func (c runtimeFileChange) undo(ctx context.Context, root *installRoot) error {
	current, snapshot, err := root.readFile(c.name)
	if c.name == customDLLName && platform.IsAntivirusBlockedFile(err) {
		if err := waitForImporterDLL(ctx, filepath.Join(root.path, c.name)); err != nil {
			return err
		}
		current, snapshot, err = root.readFile(c.name)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if snapshot != nil {
		if bytes.Equal(current, c.previous) && c.previous != nil {
			return nil
		}
		if snapshot.hash != c.deployedHash {
			return errors.New("file changed after deployment")
		}
	}
	if c.previous == nil {
		if snapshot == nil {
			return nil
		}
		err := root.root.Remove(c.name)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return root.writeFileAtomic(ctx, c.name, bytes.NewReader(c.previous), 0o600, snapshot)
}

func waitForImporterDLL(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		_, err := os.Lstat(path)
		if !platform.IsAntivirusBlockedFile(err) {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return ctx.Err()
			}
			return fmt.Errorf("wait for Defender to release the previous importer DLL: %w", err)
		case <-ticker.C:
		}
	}
}
