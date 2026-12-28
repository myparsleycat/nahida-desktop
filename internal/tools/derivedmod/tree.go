package derivedmod

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/nzst"
	"nahida.live/desktop/internal/platform"
)

// Scan is what one pass over a mod folder found.
type Scan struct {
	HasINI bool
	Bytes  int64
	// Compressed is set when the tree contains a managed zstd file.
	Compressed bool
	// Files fingerprints file metadata and the exact contents of regular INIs.
	Files string
}

type scanPolicy uint8

const (
	allFiles scanPolicy = iota
	activeFiles
	isolatedFiles
)

func ScanTree(ctx context.Context, root string) (Scan, error) {
	return scanTree(ctx, root, allFiles)
}

var ErrMixedTree = errors.New("recursive operation would include a disabled or linked entry")

func ScanActiveTree(ctx context.Context, root string) (Scan, error) {
	return scanTree(ctx, root, activeFiles)
}

// ScanIsolatedTree checks for shared files before a recursive tool writes in place.
func ScanIsolatedTree(ctx context.Context, root string) (Scan, error) {
	return scanTree(ctx, root, isolatedFiles)
}

func scanTree(ctx context.Context, root string, policy scanPolicy) (Scan, error) {
	release, err := diskio.AcquireDir(ctx, root)
	if err != nil {
		return Scan{}, err
	}
	defer release()

	var scan Scan
	var entries []string
	var buffer []byte
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if (policy != allFiles && entry.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0) ||
			(policy == activeFiles && entry.IsDir() && modname.IsDisabled(entry.Name())) {
			return fmt.Errorf("%w: %q", ErrMixedTree, path)
		}
		if entry.IsDir() {
			return nil
		}
		ini := entry.Type().IsRegular() && strings.EqualFold(filepath.Ext(entry.Name()), ".ini")
		if policy == activeFiles && ini && modname.IsDisabled(entry.Name()) {
			return nil
		}
		if policy == isolatedFiles {
			shared, err := platform.HasMultipleLinks(path)
			if err != nil {
				return err
			}
			if shared {
				return fmt.Errorf("%w: %q", ErrMixedTree, path)
			}
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		scan.Bytes += info.Size()
		if strings.EqualFold(filepath.Ext(entry.Name()), nzst.Extension) {
			scan.Compressed = true
		}
		record := fmt.Sprintf("%q %d %d", filepath.ToSlash(rel), info.Size(), info.ModTime().UnixNano())
		if ini {
			scan.HasINI = true
			if buffer == nil {
				buffer = make([]byte, 64<<10)
			}
			digest, err := hashINI(ctx, path, buffer)
			if err != nil {
				return err
			}
			record += " " + digest
		}
		entries = append(entries, record)
		return nil
	})
	if err != nil {
		return Scan{}, err
	}

	sort.Strings(entries)
	h := sha256.New()
	for _, e := range entries {
		_, _ = fmt.Fprintln(h, e)
	}
	scan.Files = hex.EncodeToString(h.Sum(nil))
	return scan, nil
}

func hashINI(ctx context.Context, path string, buffer []byte) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()

	h := sha256.New()
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := file.Read(buffer)
		_, _ = h.Write(buffer[:n])
		if err == io.EOF {
			return hex.EncodeToString(h.Sum(nil)), nil
		}
		if err != nil {
			return "", err
		}
	}
}

// CopyTree copies the regular files of source that keep accepts into
// target, creating folders as needed.
func CopyTree(ctx context.Context, source, target string, keep func(string) bool) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil || rel == "." {
			return err
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("symbolic links are not supported in converted mods: %s", path)
		}
		if entry.IsDir() || !keep(path) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported mod entry: %s", path)
		}
		return CopyFile(ctx, path, filepath.Join(target, rel))
	})
}

func CopyFile(ctx context.Context, source, target string) error {
	release, err := diskio.Acquire(ctx, source, target)
	if err != nil {
		return err
	}
	defer release()
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, input)
	return errors.Join(copyErr, output.Close())
}

func WriteNew(kind Kind, path string, write func(io.Writer) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			if info, statErr := os.Lstat(pathErr.Path); statErr == nil && !info.IsDir() {
				return infra.WithCause(infra.ContractError(kind.Code("OUTPUT_CONFLICT")+":"+pathErr.Path), err)
			}
		}
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if _, statErr := os.Lstat(path); errors.Is(err, os.ErrExist) || statErr == nil {
			return infra.WithCause(infra.ContractError(kind.Code("OUTPUT_CONFLICT")+":"+path), err)
		}
		return err
	}
	buffered := bufio.NewWriterSize(file, 1<<20)
	writeErr := write(buffered)
	if writeErr == nil {
		writeErr = buffered.Flush()
	}
	return errors.Join(writeErr, file.Close())
}
