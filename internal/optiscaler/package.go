package optiscaler

import (
	"context"
	"crypto/sha256"
	"debug/pe"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

const manifestName = "manifest.json"

type manifest struct {
	Version string            `json:"version"`
	Files   map[string]string `json:"files"`
}

func hashFile(ctx context.Context, path string) (string, error) {
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return "", err
	}
	defer release()
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err = io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func inventory(ctx context.Context, folder string) (map[string]string, error) {
	files := make(map[string]string)
	err := filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("unexpected entry %s", path)
		}
		name, err := filepath.Rel(folder, path)
		if err != nil {
			return err
		}
		if name == manifestName {
			return nil
		}
		if strings.EqualFold(filepath.Ext(name), ".dll") {
			dll, err := pe.Open(path)
			if err != nil {
				return err
			}
			_ = dll.Close()
			if dll.Machine != pe.IMAGE_FILE_MACHINE_AMD64 || dll.Characteristics&pe.IMAGE_FILE_DLL == 0 {
				return fmt.Errorf("expected x64 DLL: %s", name)
			}
		}
		digest, err := hashFile(ctx, path)
		if err != nil {
			return err
		}
		files[name] = digest
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, name := range []string{
		"OptiScaler.dll", "OptiScaler.ini", "fakenvapi.dll", "fakenvapi.ini", "libxess.dll", "libxess_fg.dll", "libxell.dll",
		"amd_fidelityfx_upscaler_dx12.dll", "amd_fidelityfx_framegeneration_dx12.dll",
	} {
		if files[name] == "" {
			return nil, fmt.Errorf("missing OptiScaler component %s", name)
		}
	}
	return files, nil
}

func readManifest(dir string) (manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		return manifest{}, err
	}
	var record manifest
	err = json.Unmarshal(data, &record)
	return record, err
}

func ModuleCurrent(ctx context.Context, dir, dest string) (bool, error) {
	record, err := readManifest(dir)
	if err != nil {
		return false, err
	}
	digest, err := hashFile(ctx, dest)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return record.Files[filepath.Base(dest)] == digest, nil
}

func verify(ctx context.Context, dir, version string) error {
	record, err := readManifest(dir)
	if err != nil {
		return err
	}
	if record.Version != version {
		return errors.New("OptiScaler version mismatch")
	}
	files, err := inventory(ctx, dir)
	if err != nil {
		return err
	}
	if !maps.Equal(files, record.Files) {
		return errors.New("OptiScaler cache integrity check failed")
	}
	return nil
}

func (o *OptiScaler) download(
	ctx context.Context,
	root, dir string,
	r release,
	url string,
	progress func(int64, int64),
) (returnErr error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	temp, err := os.MkdirTemp(root, ".optiscaler-")
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, os.RemoveAll(temp)) }()
	if emit := o.opts.EventEmit; emit != nil {
		defer emit("optiscaler:progress", Progress{Version: r.version, Done: true})
		update := progress
		progress = func(n, total int64) {
			update(n, total)
			emit("optiscaler:progress", Progress{Version: r.version, Downloaded: n, Total: total})
		}
	}
	archive := filepath.Join(temp, "package.bin")
	if err = o.opts.GitHub.DownloadFile(
		ctx,
		github.FileRequest{Repo: repo, URL: url, Destination: archive, MaxSize: r.size, Progress: progress},
	); err != nil {
		return err
	}
	info, err := os.Stat(archive)
	if err != nil {
		return err
	}
	digest, err := hashFile(ctx, archive)
	if err != nil {
		return err
	}
	if info.Size() != r.size || digest != r.digest {
		return errors.New("OptiScaler archive integrity check failed")
	}
	releaseDisk, err := diskio.AcquireDir(ctx, temp)
	if err != nil {
		return err
	}
	folder, err := o.opts.Archive.Extract(ctx, archive, temp, infra.ExtractOptions{}, nil)
	releaseDisk()
	if err != nil {
		return err
	}
	files, err := inventory(ctx, folder)
	if err != nil {
		return err
	}
	data, err := json.Marshal(manifest{Version: r.version, Files: files})
	if err != nil {
		return err
	}
	if err = platform.WriteFileAtomic(filepath.Join(folder, manifestName), data, 0600); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}

	old := filepath.Join(root, ".invalid-"+filepath.Base(temp))
	err = os.Rename(dir, old)
	if errors.Is(err, os.ErrNotExist) {
		return os.Rename(folder, dir)
	}
	if err != nil {
		return err
	}
	if err = os.Rename(folder, dir); err != nil {
		return errors.Join(err, os.Rename(old, dir))
	}
	return os.RemoveAll(old)
}
