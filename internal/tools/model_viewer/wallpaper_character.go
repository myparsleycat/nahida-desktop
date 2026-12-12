package modelviewer

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/diskio"
)

type wallpaperCharacterKey struct{}

type wallpaperCharacterFiles struct {
	directory string
	game      string
	assets    WallpaperCharacterAssets
	record    func(context.Context, string, []byte) error
}

type WallpaperCharacterAsset struct {
	ID       string   `json:"id"`
	Original string   `json:"original,omitempty"`
	Motion   string   `json:"motion,omitempty"`
	Props    string   `json:"props,omitempty"`
	Textures []string `json:"textures,omitempty"`
}

type WallpaperCharacterAssets []WallpaperCharacterAsset

func (assets WallpaperCharacterAssets) For(id string) WallpaperCharacterAsset {
	for _, asset := range assets {
		if asset.ID == id {
			return asset
		}
	}
	return WallpaperCharacterAsset{}
}

func CurrentWallpaperCharacterAsset(game, id string) WallpaperCharacterAsset {
	asset := WallpaperCharacterAsset{ID: id}
	if entry, ok := characterOriginalLookup(game, id); ok {
		asset.Original = characterAssetName(entry.characterFileEntry)
		if entry.Props != nil {
			asset.Props = characterAssetName(*entry.Props)
		}
	}
	if entry, ok := characterMotionLookup(game, id); ok {
		asset.Motion = characterAssetName(entry)
	}
	return asset
}

func WithWallpaperCharacterFiles(
	ctx context.Context, directory, game string, assets WallpaperCharacterAssets,
) context.Context {
	return context.WithValue(ctx, wallpaperCharacterKey{}, wallpaperCharacterFiles{
		directory: directory, game: game, assets: assets,
	})
}

func (files wallpaperCharacterFiles) character(game, id string) WallpaperCharacterAsset {
	if !strings.EqualFold(files.game, game) {
		return WallpaperCharacterAsset{}
	}
	return files.assets.For(id)
}

func (t *Service) CollectWallpaperCharacterFiles(
	ctx context.Context, game string, ids []string, motion, original bool,
	record func(context.Context, string, []byte) error,
) (WallpaperCharacterAssets, error) {
	var assets WallpaperCharacterAssets
	for _, id := range ids {
		current := CurrentWallpaperCharacterAsset(game, id)
		asset := WallpaperCharacterAsset{ID: id}
		var textures []string
		capture := context.WithValue(ctx, wallpaperCharacterKey{}, wallpaperCharacterFiles{
			record: func(ctx context.Context, name string, data []byte) error {
				if name != current.Original && name != current.Motion && name != current.Props {
					textures = append(textures, name)
				}
				return record(ctx, name, data)
			},
		})
		if motion && current.Motion != "" {
			if _, err := t.LoadCharacterMotion(capture, game, id, nil); err != nil {
				return nil, err
			}
			asset.Motion = current.Motion
			asset.Props = current.Props
		}
		if original && current.Original != "" {
			model, err := t.LoadCharacterOriginal(capture, game, id, nil)
			if err != nil {
				return nil, err
			}
			for _, part := range model.Parts {
				for _, texture := range part.Textures {
					entries := []characterFileEntry{texture.Color}
					if texture.Alpha != nil {
						entries = append(entries, *texture.Alpha)
					}
					for _, entry := range entries {
						if slices.Contains(textures, characterAssetName(entry)) {
							continue
						}
						if _, err := t.characterOriginalTextureFile(capture, entry, nil); err != nil {
							return nil, err
						}
					}
				}
			}
			asset.Original = current.Original
			slices.Sort(textures)
			asset.Textures = slices.Compact(textures)
		}
		assets = append(assets, asset)
	}
	return assets, nil
}

func (files wallpaperCharacterFiles) read(ctx context.Context, entry characterFileEntry) ([]byte, error) {
	name := characterAssetName(entry)
	for _, asset := range files.assets {
		if slices.Contains(asset.Textures, name) {
			return readWallpaperCharacterFile(ctx, files.directory, name, entry.Size)
		}
	}
	return nil, fmt.Errorf("wallpaper is missing character texture %s", entry.File)
}

func (files wallpaperCharacterFiles) capture(
	ctx context.Context,
	entry characterFileEntry,
	data []byte,
) ([]byte, error) {
	if files.record != nil {
		if err := files.record(ctx, characterAssetName(entry), data); err != nil {
			return nil, err
		}
	}
	return data, nil
}

func characterAssetName(entry characterFileEntry) string {
	return strings.ToLower(entry.SHA256) + ".asset"
}

func readWallpaperCharacterFile(ctx context.Context, directory, name string, limit int64) ([]byte, error) {
	hash, ok := strings.CutSuffix(name, ".asset")
	if !ok || len(hash) != 64 {
		return nil, os.ErrNotExist
	}
	if _, err := hex.DecodeString(hash); err != nil {
		return nil, os.ErrNotExist
	}
	filename := filepath.Join(directory, name)
	release, err := diskio.Acquire(ctx, filename)
	if err != nil {
		return nil, err
	}
	defer release()
	file, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > limit {
		return nil, errors.New("wallpaper resource exceeds the size limit")
	}
	data, err := io.ReadAll(io.LimitReader(file, info.Size()+1))
	if err != nil {
		return nil, err
	}
	return data, verifyCharacterFile(data, characterFileEntry{File: name, Size: info.Size(), SHA256: hash})
}

func ReadWallpaperAsset(ctx context.Context, directory, name string) ([]byte, error) {
	return readWallpaperCharacterFile(ctx, directory, name, 128<<20)
}

func RecoverWallpaperCharacterAssets(
	ctx context.Context, directory, game string, names []string,
) (WallpaperCharacterAssets, error) {
	var assets WallpaperCharacterAssets
	for _, name := range names {
		doc, err := readWallpaperCharacterMetadata(ctx, filepath.Join(directory, name))
		if err != nil {
			return nil, fmt.Errorf("read wallpaper character metadata %s: %w", name, err)
		}
		if doc == nil || !strings.EqualFold(doc.Extras.Game, game) || doc.Extras.Character == "" ||
			(doc.Extras.Format < 1 || doc.Extras.Format > 3) {
			continue
		}
		id := doc.Extras.Character
		index := slices.IndexFunc(assets, func(asset WallpaperCharacterAsset) bool { return asset.ID == id })
		if index == -1 {
			index = len(assets)
			assets = append(assets, WallpaperCharacterAsset{ID: id})
		}
		asset := &assets[index]
		switch doc.Extras.Format {
		case 1:
			if asset.Original != "" {
				return nil, fmt.Errorf("multiple original models in wallpaper for %s/%s", game, id)
			}
			asset.Original = name
			asset.Textures = wallpaperOriginalTextures(doc)
			for _, texture := range asset.Textures {
				if !slices.Contains(names, texture) {
					return nil, fmt.Errorf("wallpaper original for %s/%s is missing texture %s", game, id, texture)
				}
			}
		case 2:
			if asset.Motion != "" {
				return nil, fmt.Errorf("multiple motion files in wallpaper for %s/%s", game, id)
			}
			asset.Motion = name
		case 3:
			if asset.Props != "" {
				return nil, fmt.Errorf("multiple prop files in wallpaper for %s/%s", game, id)
			}
			asset.Props = name
		}
	}
	slices.SortFunc(assets, func(a, b WallpaperCharacterAsset) int { return strings.Compare(a.ID, b.ID) })
	return assets, nil
}

func ValidateWallpaperCharacterAssets(
	ctx context.Context, directory, game string, assets WallpaperCharacterAssets,
) error {
	for _, asset := range assets {
		for _, root := range []struct {
			name   string
			format int
		}{{asset.Original, 1}, {asset.Motion, 2}, {asset.Props, 3}} {
			if root.name == "" {
				continue
			}
			doc, err := readWallpaperCharacterMetadata(ctx, filepath.Join(directory, root.name))
			if err != nil {
				return err
			}
			if doc == nil || doc.Extras.Format != root.format || doc.Extras.Character != asset.ID ||
				!strings.EqualFold(doc.Extras.Game, game) {
				return fmt.Errorf("invalid wallpaper character file for %s/%s: %s", game, asset.ID, root.name)
			}
			if root.format == 1 && !slices.Equal(wallpaperOriginalTextures(doc), asset.Textures) {
				return fmt.Errorf("invalid wallpaper original textures for %s/%s", game, asset.ID)
			}
		}
	}
	return nil
}

func wallpaperOriginalTextures(doc *characterGLTF) []string {
	var names []string
	materials := make(map[int]bool)
	for _, node := range doc.Nodes {
		if node.Mesh == nil || *node.Mesh < 0 || *node.Mesh >= len(doc.Meshes) ||
			node.Skin == nil || *node.Skin < 0 || *node.Skin >= len(doc.Skins) {
			continue
		}
		for _, part := range doc.Meshes[*node.Mesh].Primitives {
			if part.Material == nil || *part.Material < 0 || *part.Material >= len(doc.Materials) ||
				materials[*part.Material] {
				continue
			}
			materials[*part.Material] = true
			for _, reference := range doc.Materials[*part.Material].Extras.Textures {
				texture, ok := reference.texture()
				if !ok {
					continue
				}
				names = append(names, characterAssetName(texture.Color))
				if texture.Alpha != nil {
					names = append(names, characterAssetName(*texture.Alpha))
				}
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func readWallpaperCharacterMetadata(ctx context.Context, filename string) (*characterGLTF, error) {
	release, err := diskio.Acquire(ctx, filename)
	if err != nil {
		return nil, err
	}
	defer release()
	file, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	input := bufio.NewReader(file)
	magic, err := input.Peek(2)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(magic) < 2 || magic[0] != 0x1f || magic[1] != 0x8b {
		return nil, nil
	}
	reader, err := gzip.NewReader(input)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	var header [20]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return nil, err
	}
	length, err := characterGLBJSONLength(header[:])
	if err != nil {
		return nil, err
	}
	if length > 32<<20 {
		return nil, errors.New("wallpaper character metadata exceeds the size limit")
	}
	var doc characterGLTF
	if err := json.NewDecoder(io.LimitReader(reader, int64(length))).Decode(&doc); err != nil {
		return nil, err
	}
	return &doc, nil
}
