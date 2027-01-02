package xxmi

import (
	"errors"
	"os"
	"path/filepath"

	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/xxmi/inject"
)

type MissingWrittenFileError struct {
	Path string
	Err  error
}

func (e *MissingWrittenFileError) Error() string { return e.Err.Error() }

func (e *MissingWrittenFileError) Unwrap() error { return e.Err }

func FileBlockPath(err error) string {
	if path, ok := errors.AsType[*os.PathError](err); ok && platform.IsAntivirusBlockedFile(path.Err) {
		return path.Path
	}
	if missing, ok := errors.AsType[*MissingWrittenFileError](err); ok {
		return missing.Path
	}
	return ""
}

func IsFileBlock(err error) bool {
	if platform.IsAntivirusBlockedFile(err) || elevated.IsRemoteError(err, inject.FileBlocked) {
		return true
	}
	_, ok := errors.AsType[*MissingWrittenFileError](err)
	return ok
}

// Only the operation that completed the write can distinguish disappearance from a cache miss.
func writtenFileError(err error, folder string, written map[string]bool) error {
	path, ok := errors.AsType[*os.PathError](err)
	if !ok || !errors.Is(path.Err, os.ErrNotExist) {
		return err
	}
	for name := range written {
		full := filepath.Join(folder, name)
		if platform.SamePathFold(full, path.Path) {
			return &MissingWrittenFileError{Path: full, Err: err}
		}
	}
	return err
}

type LaunchDispatchedError struct{ Err error }

func (e *LaunchDispatchedError) Error() string { return e.Err.Error() }

func (e *LaunchDispatchedError) Unwrap() error { return e.Err }

func dispatchedError(err error) error {
	if IsFileBlock(err) {
		return &LaunchDispatchedError{Err: err}
	}
	return err
}
