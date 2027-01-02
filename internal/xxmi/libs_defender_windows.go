package xxmi

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"nahida.live/desktop/internal/platform"

	"nahida.live/desktop/internal/elevated"
)

type libsDefender struct {
	addFolder     func(context.Context, string) (bool, error)
	removeFolder  func(context.Context, string) error
	removePending func(context.Context, elevated.XXMIDLLExclusion, elevated.XXMIDLLExclusionOwnership) (
		*elevated.XXMIDLLExclusionOwnership, error,
	)
	removeCache    func(context.Context, elevated.XXMIDLLExclusion) error
	removeImporter func(context.Context, string) error
}

func writeVerifiedDLL(ctx context.Context, staging, name string, data []byte) (returnErr error) {
	defer func() {
		if platform.IsAntivirusBlockedFile(returnErr) {
			returnErr = &os.PathError{Op: "write", Path: filepath.Join(staging, name), Err: returnErr}
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	stage, err := openInstallRoot(staging)
	if err != nil {
		return err
	}
	defer func() { _ = stage.Close() }()
	temporary, err := openInstallTempFile(stage.root, name, 0o600)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, temporary.close()) }()
	_, err = temporary.file.Write(data)
	return err
}
