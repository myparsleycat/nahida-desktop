package xxmi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/optiscaler"
)

type optiChanges struct {
	root  *installRoot
	files []runtimeFileChange
}

func (c *optiChanges) rollback(ctx context.Context, err *error) {
	if *err == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	for _, file := range slices.Backward(c.files) {
		release, undoErr := diskio.Acquire(ctx, filepath.Join(c.root.path, file.name))
		if undoErr == nil {
			undoErr = file.undo(ctx, c.root)
			release()
		}
		if undoErr != nil {
			*err = errors.Join(*err, fmt.Errorf("restore %s: %w", file.name, undoErr))
		}
	}
}

func (c *optiChanges) replace(
	ctx context.Context,
	name string,
	data []byte,
	previous []byte,
	snapshot *installFileSnapshot,
) error {
	if bytes.Equal(data, previous) {
		return nil
	}
	var digest string
	if data == nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := c.root.optiHash(name)
		if err != nil {
			return err
		}
		if current != snapshot.hash {
			return ErrOptiScalerChanged
		}
		if err := c.root.withParent(name, false, 0, func(parent *os.Root, leaf string) error {
			info, err := parent.Lstat(leaf)
			if err != nil {
				return err
			}
			if !os.SameFile(info, snapshot.info) {
				return ErrOptiScalerChanged
			}
			return parent.Remove(leaf)
		}); err != nil {
			return err
		}
	} else {
		if err := c.root.writeOptiFile(ctx, name, data, snapshot); err != nil {
			return err
		}
		digest = hashBytes(data)
	}
	c.files = append(c.files, runtimeFileChange{name: name, previous: previous, deployedHash: digest})
	return nil
}

func (r *installRoot) optiHash(relative string) (string, error) {
	var digest string
	err := r.withParent(relative, false, 0, func(parent *os.Root, name string) error {
		info, err := parent.Lstat(name)
		if err != nil {
			return err
		}
		if err := validateInstallFile(info, relative); err != nil {
			return err
		}
		f, err := parent.Open(name)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		h := sha256.New()
		if _, err = io.Copy(h, f); err != nil {
			return err
		}
		digest = hex.EncodeToString(h.Sum(nil))
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return digest, err
}

func nightlyLibrary(name string) bool {
	if name == optiModule {
		return true
	}
	parts := strings.Split(name, string(filepath.Separator))
	return filepath.IsLocal(name) && strings.EqualFold(filepath.Ext(name), ".dll") && parts[0] == "OptiScaler" &&
		(len(parts) == 2 || len(parts) == 3 && parts[1] == "D3D12_OptiScaler")
}

type libraryManifest struct {
	Owned   map[string]string `json:"owned"`
	Pending map[string]string `json:"pending,omitempty"`
}

// Persist both possible file hashes before replacing binaries. A restart may find either one.
func (c *optiChanges) checkpoint(
	ctx context.Context,
	name string,
	data, old []byte,
	snapshot *installFileSnapshot,
) (*installFileSnapshot, error) {
	if err := c.replace(ctx, name, data, old, snapshot); err != nil {
		return nil, err
	}
	current, updated, err := c.root.readFile(name)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(data, current) {
		return nil, ErrOptiScalerChanged
	}
	return updated, nil
}

func (p *optiProfile) deployNightly(ctx context.Context, dir string) (err error) {
	files, err := optiscaler.RuntimeFiles(dir)
	if err != nil {
		return err
	}
	manifest := filepath.Join(p.folder, ".nahida-libraries.json")
	old, snapshot, err := p.root.readFile(manifest)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var record libraryManifest
	if snapshot != nil {
		if err := json.Unmarshal(old, &record); err != nil {
			return err
		}
		if record.Owned == nil {
			if err := json.Unmarshal(old, &record.Owned); err != nil {
				return err
			}
		}
	}

	names := make(map[string]string, len(files))
	maps.Copy(names, files)
	maps.Copy(names, record.Owned)
	maps.Copy(names, record.Pending)
	current, next := make(map[string]string), make(map[string]string)
	for name := range names {
		if !nightlyLibrary(name) {
			continue
		}
		path := filepath.Join(p.folder, name)
		release, err := diskio.Acquire(ctx, filepath.Join(p.root.path, path))
		if err != nil {
			return err
		}
		hash, err := p.root.optiHash(path)
		release()
		if err != nil {
			return err
		}
		target := files[name]
		if hash != "" {
			if hash != record.Owned[name] && hash != record.Pending[name] {
				if hash != target {
					return fmt.Errorf("OPTISCALER_CONFLICT: %s", path)
				}
				if record.Owned[name] == "" {
					continue
				}
			}
			current[name] = hash
		}
		if target != "" {
			next[name] = target
		}
	}

	changes := optiChanges{root: p.root}
	defer changes.rollback(ctx, &err)
	changed := !maps.Equal(current, next)
	if changed {
		staged, err := json.Marshal(libraryManifest{Owned: current, Pending: next})
		if err != nil {
			return err
		}
		snapshot, err = changes.checkpoint(ctx, manifest, staged, old, snapshot)
		if err != nil {
			return err
		}
		old = staged
		for name := range names {
			if current[name] == next[name] {
				continue
			}
			if err := p.syncLibrary(ctx, &changes, dir, name, current[name], next[name]); err != nil {
				return err
			}
		}
	}
	if len(record.Pending) > 0 || !maps.Equal(record.Owned, next) || changed {
		data, err := json.Marshal(libraryManifest{Owned: next})
		if err != nil {
			return err
		}
		if err := changes.replace(ctx, manifest, data, old, snapshot); err != nil {
			return err
		}
	}
	p.doc.SetOption("Libraries", "OptiDllPath", filepath.Join(p.root.path, p.libraries), false)
	return p.save(ctx)
}

func (p *optiProfile) syncLibrary(ctx context.Context, changes *optiChanges, dir, name, previous, digest string) error {
	src, dst := filepath.Join(dir, name), filepath.Join(p.folder, name)
	release, err := diskio.Acquire(ctx, src, filepath.Join(p.root.path, dst))
	if err != nil {
		return err
	}
	defer release()
	var original, data []byte
	var snapshot *installFileSnapshot
	if previous != "" {
		original, snapshot, err = p.root.readFile(dst)
		if err != nil {
			return err
		}
		if snapshot.hash != previous {
			return ErrOptiScalerChanged
		}
	}
	if digest != "" {
		data, err = os.ReadFile(src)
		if err != nil {
			return err
		}
		if hashBytes(data) != digest {
			return fmt.Errorf("OptiScaler library integrity check failed: %s", name)
		}
	}
	return changes.replace(ctx, dst, data, original, snapshot)
}
