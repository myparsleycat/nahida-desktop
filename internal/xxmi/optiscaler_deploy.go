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
	var previous map[string]string
	if snapshot != nil {
		if err = json.Unmarshal(old, &previous); err != nil {
			return err
		}
	}

	changes := optiChanges{root: p.root}
	defer changes.rollback(ctx, &err)
	owned := make(map[string]string)
	for name, digest := range files {
		if !nightlyLibrary(name) {
			continue
		}
		managed, err := p.syncLibrary(ctx, &changes, dir, name, previous[name], digest)
		if err != nil {
			return err
		}
		if managed {
			owned[name] = digest
		}
	}
	for name, digest := range previous {
		if _, ok := files[name]; !ok && nightlyLibrary(name) {
			if _, err := p.syncLibrary(ctx, &changes, dir, name, digest, ""); err != nil {
				return err
			}
		}
	}
	if !maps.Equal(previous, owned) {
		data, err := json.Marshal(owned)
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

func (p *optiProfile) syncLibrary(
	ctx context.Context,
	changes *optiChanges,
	dir, name, previous, digest string,
) (bool, error) {
	src, dst := filepath.Join(dir, name), filepath.Join(p.folder, name)
	release, err := diskio.Acquire(ctx, src, filepath.Join(p.root.path, dst))
	if err != nil {
		return false, err
	}
	defer release()
	current, err := p.root.optiHash(dst)
	if err != nil || current == digest {
		return current == previous, err
	}
	if current != "" && current != previous {
		return false, fmt.Errorf("OPTISCALER_CONFLICT: %s", dst)
	}
	var original, data []byte
	var snapshot *installFileSnapshot
	if current != "" {
		original, snapshot, err = p.root.readFile(dst)
		if err != nil {
			return false, err
		}
		if snapshot.hash != previous {
			return false, ErrOptiScalerChanged
		}
	}
	if digest != "" {
		data, err = os.ReadFile(src)
		if err != nil {
			return false, err
		}
		if hashBytes(data) != digest {
			return false, fmt.Errorf("OptiScaler library integrity check failed: %s", name)
		}
	}
	return true, changes.replace(ctx, dst, data, original, snapshot)
}
