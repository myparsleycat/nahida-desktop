package mod

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/platform"
)

// Mod IDs are relative to a group, so a bare ID cannot identify a card.
func (m *Mod) OverrideHashes(ctx context.Context, importer, directory string) ([]string, error) {
	directory = filepath.Clean(directory)
	if !filepath.IsLocal(directory) || filepath.Dir(directory) == "." || strings.Contains(directory, ":") {
		return nil, errors.New("INVALID_ARGUMENT: use group/mod below Mods")
	}
	importers, err := m.enabledImporters(ctx)
	if err != nil {
		return nil, err
	}
	root, ok := importerModFolder(importers, importer)
	if !ok {
		return nil, errors.New("IMPORTER_NOT_AVAILABLE")
	}
	group := filepath.Join(root, filepath.Dir(directory))
	physicalRoot, err := platform.FinalPath(root)
	if err != nil {
		return nil, err
	}
	physicalGroup, err := platform.FinalPath(group)
	if err != nil || !platform.SameOrChildPath(physicalRoot, physicalGroup) {
		return nil, errOutsideManagedRoot
	}
	listing, err := m.GetModsLight(ctx, group)
	if err != nil {
		return nil, err
	}
	var card string
	for _, item := range listing.Mods {
		if item.ID == filepath.Base(directory) || platform.SamePathFold(item.Path, filepath.Join(root, directory)) {
			if card != "" {
				return nil, errors.New("AMBIGUOUS_MOD")
			}
			card = item.Path
		}
	}
	if card == "" {
		return nil, errors.New("UNKNOWN_MOD")
	}
	physicalCard, err := platform.FinalPath(card)
	if err != nil || !platform.SamePathFold(filepath.Dir(physicalCard), physicalGroup) {
		return nil, errOutsideManagedRoot
	}
	release, err := diskio.AcquireDir(ctx, card)
	if err != nil {
		return nil, err
	}
	defer release()
	return readOverrideHashes(ctx, physicalCard)
}

func readOverrideHashes(ctx context.Context, card string) ([]string, error) {
	root, err := os.OpenRoot(card)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	var hashes []string
	var bytesLeft int64 = 16 << 20
	entries := 0
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		entries++
		if entries > 32768 {
			return errors.New("MOD_LIMIT: too many files")
		}
		if name == "." {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if strings.HasPrefix(strings.ToLower(entry.Name()), "disabled") || isReparsePoint(info) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !info.Mode().IsRegular() || !strings.EqualFold(filepath.Ext(name), ".ini") {
			return nil
		}
		f, err := root.Open(filepath.FromSlash(name))
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		raw, err := io.ReadAll(io.LimitReader(f, bytesLeft+1))
		if err != nil {
			return err
		}
		bytesLeft -= int64(len(raw))
		if bytesLeft < 0 {
			return errors.New("MOD_LIMIT: more than 16 MiB of INI data")
		}
		for _, section := range parseMergeINI(strings.TrimPrefix(string(raw), "\ufeff")).sections {
			n := strings.ToLower(section.name)
			size := 8
			if strings.HasPrefix(n, "shaderoverride") {
				size = 16
			} else if !strings.HasPrefix(n, "textureoverride") {
				continue
			}
			value, _, _ := strings.Cut(mergeINISectionValues(section)["hash"], ";")
			value = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(value)), "0x")
			if _, err := strconv.ParseUint(value, 16, 64); err == nil && len(value) == size {
				hashes = append(hashes, value)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(hashes) == 0 {
		return nil, errors.New("NO_OVERRIDE_HASHES")
	}
	slices.Sort(hashes)
	return slices.Compact(hashes), nil
}
