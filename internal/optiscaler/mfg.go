package optiscaler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/pe"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

const (
	MFGVersion       = "1.8.2"
	mfgDigest        = "b61d7f8441a369b2b2c795b73ed4a17d2ca379ed26ab48f45bd31c50a442089a"
	mfgArchiveDigest = "b8cd74e4aed75478e0a93e81e66c26fcb3e4ee22ea4533e3d95df4b2f16c1a35"
	mfgArchiveSize   = 7198261
	mfgModule        = "MFGUnlocker.dll"
)

func readMFG(ctx context.Context, dir string) ([]byte, error) {
	path := filepath.Join(dir, mfgModule)
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return nil, err
	}
	defer release()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(data)
	if hex.EncodeToString(digest[:]) != mfgDigest {
		return nil, errors.New("MFG Unlocker integrity check failed")
	}
	dll, err := pe.NewFile(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if dll.Machine != pe.IMAGE_FILE_MACHINE_AMD64 || dll.Characteristics&pe.IMAGE_FILE_DLL == 0 {
		return nil, errors.New("expected MFG Unlocker x64 DLL")
	}
	return data, nil
}

func (o *OptiScaler) MFGUnlocker(ctx context.Context) ([]byte, error) {
	dir, err := o.cacheRoot(filepath.Join("mfg-unlocker", MFGVersion))
	if err != nil {
		return nil, err
	}
	if data, err := readMFG(ctx, dir); err == nil {
		return data, nil
	}
	repo := github.Repo{Owner: "dashdogy", Name: "MFG-Unlocker"}
	url := github.ReleaseFileURL(repo, "v"+MFGVersion, "MFGUnlocker-v"+MFGVersion+".zip")
	dest := filepath.Join(dir, mfgModule)
	err = o.sharedDownload(ctx, dest, func(ctx context.Context) error {
		return o.opts.Transfer.RunDownload(
			ctx,
			"MFG Unlocker "+MFGVersion,
			dest,
			url,
			func(ctx context.Context, progress func(int64, int64)) (result error) {
				if err := os.MkdirAll(dir, 0700); err != nil {
					return err
				}
				temp, err := os.MkdirTemp(dir, ".download-")
				if err != nil {
					return err
				}
				defer func() { result = errors.Join(result, os.RemoveAll(temp)) }()
				folder, err := o.extract(ctx, temp, repo, url, mfgArchiveSize, mfgArchiveDigest, progress)
				if err != nil {
					return err
				}
				data, err := readMFG(ctx, folder)
				if err != nil {
					return err
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				return platform.WriteFileAtomic(dest, data, 0600)
			},
			func(err error) error {
				if err == nil {
					return nil
				}
				return infra.ReportError(o.opts.Log, err, "OptiScaler.MFGUnlocker", infra.Diagnostic{
					Operation: "mfg-unlocker",
					Stage:     "download",
					Fields:    map[string]any{"version": MFGVersion, "path": dest, "url": infra.SanitizeLogURL(url)},
				})
			},
		)
	})
	if err != nil {
		return nil, err
	}
	return readMFG(ctx, dir)
}
