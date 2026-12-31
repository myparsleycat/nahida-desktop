package modini

import (
	"context"
	"os"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/platform"
)

func Load(ctx context.Context, path string) (*Document, error) {
	data, err := Read(ctx, path)
	if err != nil {
		return nil, err
	}
	return Parse(data), nil
}

func Read(ctx context.Context, path string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	release()
	if err != nil {
		return nil, err
	}
	if IsUTF16(data) {
		return nil, &os.PathError{Op: "read", Path: path, Err: ErrUTF16}
	}
	return data, nil
}

func (d *Document) Save(ctx context.Context, path string, mode os.FileMode) error {
	return Save(ctx, path, d.Bytes(), mode)
}

func Save(ctx context.Context, path string, data []byte, mode os.FileMode, reports ...func(error)) error {
	var opts platform.AtomicWriteOptions
	if len(reports) != 0 {
		report := func(err error) {
			for _, f := range reports {
				if f != nil {
					f(err)
				}
			}
		}
		opts.ReportCloseError, opts.ReportRemoveError = report, report
	}
	return SaveWithOptions(ctx, path, data, mode, opts)
}

// SaveWithOptions keeps revision checks at the publication boundary.
func SaveWithOptions(
	ctx context.Context,
	path string,
	data []byte,
	mode os.FileMode,
	opts platform.AtomicWriteOptions,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return err
	}
	defer release()
	before := opts.BeforeReplace
	opts.BeforeReplace = func(staged string) error {
		if before != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := before(staged); err != nil {
				return err
			}
		}
		return ctx.Err()
	}
	return platform.WriteFileAtomicWithOptions(path, data, mode, opts)
}
