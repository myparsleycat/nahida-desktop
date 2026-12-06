package modelviewer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/diskio"
)

type wallpaperCharacterKey struct{}

type wallpaperCharacterFiles struct {
	directory string
	names     []string
	record    func(context.Context, string, []byte) error
}

func WithWallpaperCharacterFiles(ctx context.Context, directory string, names []string) context.Context {
	return context.WithValue(ctx, wallpaperCharacterKey{}, wallpaperCharacterFiles{directory: directory, names: names})
}

func (t *Service) CollectWallpaperCharacterFiles(
	ctx context.Context, game string, ids []string, motion, original bool,
	record func(context.Context, string, []byte) error,
) error {
	ctx = context.WithValue(ctx, wallpaperCharacterKey{}, wallpaperCharacterFiles{record: record})
	for _, id := range ids {
		if motion && HasCharacterMotion(game, id) {
			if _, err := t.LoadCharacterMotion(ctx, game, id, nil); err != nil {
				return err
			}
		}
		if !original || !HasCharacterOriginal(game, id) {
			continue
		}
		model, err := t.LoadCharacterOriginal(ctx, game, id, nil)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, part := range model.Parts {
			for _, texture := range part.Textures {
				entries := []characterFileEntry{texture.Color}
				if texture.Alpha != nil {
					entries = append(entries, *texture.Alpha)
				}
				for _, entry := range entries {
					if seen[entry.SHA256] {
						continue
					}
					if _, err := t.characterOriginalTextureFile(ctx, entry, nil); err != nil {
						return err
					}
					seen[entry.SHA256] = true
				}
			}
		}
	}
	return nil
}

func (files wallpaperCharacterFiles) read(ctx context.Context, entry characterFileEntry) ([]byte, error) {
	name := strings.ToLower(entry.SHA256) + ".asset"
	if !slices.Contains(files.names, name) {
		return nil, errors.New("wallpaper is missing character resource " + entry.File)
	}
	return readCachedCharacterFile(ctx, filepath.Join(files.directory, name), entry)
}

func (files wallpaperCharacterFiles) capture(
	ctx context.Context,
	entry characterFileEntry,
	data []byte,
) ([]byte, error) {
	if files.record != nil {
		if err := files.record(ctx, strings.ToLower(entry.SHA256)+".asset", data); err != nil {
			return nil, err
		}
	}
	return data, nil
}

func ReadWallpaperAsset(ctx context.Context, directory, name string, names []string) ([]byte, error) {
	if !slices.Contains(names, name) || filepath.Base(name) != name {
		return nil, os.ErrNotExist
	}
	filename := filepath.Join(directory, name)
	release, err := diskio.Acquire(ctx, filename)
	if err != nil {
		return nil, err
	}
	defer release()
	return os.ReadFile(filename)
}
