package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/mod/character"
	"nahida.live/desktop/internal/platform"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
	"nahida.live/desktop/internal/ui"
)

const (
	wallpaperLibraryDir    = "library"
	wallpaperAssetsDir     = "assets"
	wallpaperDocumentLimit = 8 << 20
	wallpaperImageLimit    = 128 << 20
	wallpaperBundleLimit   = int64(64 << 30)
)

func (h *wallpaperHost) libraryDir() (string, error) {
	return h.rt.appData.EnsureDir(filepath.Join(appdata.WallpaperDir, wallpaperLibraryDir))
}

func (h *wallpaperHost) assetsDir() (string, error) {
	return h.rt.appData.EnsureDir(filepath.Join(appdata.WallpaperDir, wallpaperAssetsDir))
}

func validWallpaperAsset(name string) bool {
	hash, extension, ok := strings.Cut(name, ".")
	if !ok || len(hash) != 64 || (extension != "scene" && extension != "png" && extension != "asset") {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil && hash == strings.ToLower(hash)
}

func wallpaperAtomicFile(name string, write func(*os.File) error) error {
	staged, err := os.CreateTemp(filepath.Dir(name), wallpaperPending+"*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(staged.Name()) }()
	err = write(staged)
	if err == nil {
		err = staged.Sync()
	}
	if err = errors.Join(err, staged.Close()); err != nil {
		return err
	}
	return platform.ReplaceAtomic(staged.Name(), name)
}

func wallpaperJSON(name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(data) > wallpaperDocumentLimit {
		return errors.New("wallpaper document is too large")
	}
	return wallpaperAtomicFile(name, func(file *os.File) error {
		_, err := file.Write(data)
		return err
	})
}

func readWallpaperDocument(reader io.Reader, value any) error {
	data, err := io.ReadAll(io.LimitReader(reader, wallpaperDocumentLimit+1))
	if err != nil {
		return err
	}
	if len(data) > wallpaperDocumentLimit {
		return errors.New("wallpaper document is too large")
	}
	return json.Unmarshal(data, value)
}

func (h *wallpaperHost) Presets(ctx context.Context) ([]ui.WallpaperPreset, error) {
	directory, err := h.libraryDir()
	if err != nil {
		return nil, err
	}
	var presets []ui.WallpaperPreset
	release, err := diskio.AcquireDir(ctx, directory)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(directory)
	release()
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		var preset ui.WallpaperPreset
		filename := filepath.Join(directory, entry.Name())
		if err := readWallpaperJSON(filename, &preset); err != nil {
			return nil, fmt.Errorf("read wallpaper scene %s: %w", entry.Name(), err)
		}
		if preset.ID+".json" != entry.Name() {
			return nil, errors.New("invalid wallpaper scene identifier")
		}
		presets = append(presets, ui.WallpaperPreset{ID: preset.ID, Name: preset.Name})
	}
	return presets, nil
}

func (h *wallpaperHost) OpenPreset(ctx context.Context, id string) (ui.WallpaperPreset, error) {
	var preset ui.WallpaperPreset
	if !validWallpaperID(id) {
		return preset, errors.New("invalid wallpaper scene identifier")
	}
	directory, err := h.libraryDir()
	if err != nil {
		return preset, err
	}
	if err := readWallpaperJSON(filepath.Join(directory, id+".json"), &preset); err != nil {
		return preset, err
	}
	if preset.ID != id {
		return preset, errors.New("invalid wallpaper scene identifier")
	}
	err = h.resolveScene(ctx, &preset.Scene)
	return preset, err
}

func readWallpaperJSON(name string, value any) error {
	file, err := os.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	return readWallpaperDocument(file, value)
}

func (h *wallpaperHost) SavePreset(ctx context.Context, preset ui.WallpaperPreset) (ui.WallpaperPreset, error) {
	scene, err := h.freezeScene(ctx, preset.Scene)
	if err != nil {
		return ui.WallpaperPreset{}, err
	}
	preset.Scene = scene
	return h.savePreset(ctx, preset)
}

func (h *wallpaperHost) DeletePreset(ctx context.Context, id string) error {
	if !validWallpaperID(id) {
		return errors.New("invalid wallpaper scene identifier")
	}
	directory, err := h.libraryDir()
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err = os.Remove(filepath.Join(directory, id+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (h *wallpaperHost) savePreset(ctx context.Context, preset ui.WallpaperPreset) (ui.WallpaperPreset, error) {
	if err := ctx.Err(); err != nil {
		return ui.WallpaperPreset{}, err
	}
	if preset.ID == "" {
		preset.ID = newWallpaperID()
	}
	if !validWallpaperID(preset.ID) || strings.TrimSpace(preset.Name) == "" {
		return ui.WallpaperPreset{}, errors.New("invalid wallpaper scene")
	}
	directory, err := h.libraryDir()
	if err != nil {
		return ui.WallpaperPreset{}, err
	}
	return preset, wallpaperJSON(filepath.Join(directory, preset.ID+".json"), preset)
}

func (h *wallpaperHost) freezeScene(ctx context.Context, scene ui.WallpaperScene) (ui.WallpaperScene, error) {
	if err := scene.Validate(); err != nil {
		return scene, err
	}
	dir, err := h.assetsDir()
	if err != nil {
		return scene, err
	}
	scene.Layers = slices.Clone(scene.Layers)
	var models []struct{ source, asset string }
	characters := make(map[wallpaperCharacterSelection][]string)
	for i := range scene.Layers {
		layer := &scene.Layers[i]
		if layer.Asset == "" {
			for _, model := range models {
				if platform.SamePathFold(model.source, layer.View.Path) {
					layer.Asset = model.asset
					break
				}
			}
			if layer.Asset == "" {
				prepared, err := h.prepareWallpaper(ctx, dir, ui.ViewerWallpaper{Path: layer.View.Path})
				if err != nil {
					return scene, fmt.Errorf("prepare layer %s: %w", layer.Name, err)
				}
				layer.Asset, err = putWallpaperFile(ctx, dir, prepared.staging, ".scene")
				h.removeWallpaperStaging(prepared.staging)
				if err != nil {
					return scene, err
				}
				models = append(models, struct{ source, asset string }{source: layer.View.Path, asset: layer.Asset})
			}
		}
		if err := h.freezeView(ctx, dir, &layer.View, characters); err != nil {
			return scene, fmt.Errorf("prepare layer %s resources: %w", layer.Name, err)
		}

		layer.View.Path, layer.View.Monitor = "", ""
	}
	if scene.Background != "image" {
		scene.ImageAsset, scene.Image = "", nil
	} else if scene.ImageAsset == "" {
		file, err := os.CreateTemp(dir, wallpaperPending+"*.png")
		if err != nil {
			return scene, err
		}
		defer h.removeWallpaperStaging(file.Name())
		if err := errors.Join(png.Encode(file, scene.Image), file.Close()); err != nil {
			return scene, err
		}
		scene.ImageAsset, err = putWallpaperFile(ctx, dir, file.Name(), ".png")
		if err != nil {
			return scene, err
		}
	}
	err = h.resolveScene(ctx, &scene)
	return scene, err
}

type wallpaperCharacterSelection struct {
	game, id         string
	motion, original bool
}

func (h *wallpaperHost) freezeView(
	ctx context.Context, dir string, view *ui.ViewerWallpaper, collected map[wallpaperCharacterSelection][]string,
) error {
	if view.AssetDir == "" && view.Character != nil {
		selection := wallpaperCharacterSelection{
			game: view.Character.Game, id: view.Character.ID, motion: !view.MotionOff,
			original: view.Appearance == nil || view.Appearance.Original,
		}
		names, ok := collected[selection]
		if !ok {
			ids := []string{selection.id}
			if entry, ok := character.Lookup(selection.game, selection.id); ok && len(entry.Forms) != 0 {
				ids = entry.Forms
			}
			err := h.rt.tools.CollectWallpaperCharacterFiles(ctx,
				selection.game, ids, selection.motion, selection.original,
				func(ctx context.Context, name string, data []byte) error {
					if slices.Contains(names, name) {
						return nil
					}
					if err := storeWallpaperResource(ctx, filepath.Join(dir, name), data); err != nil {
						return err
					}
					names = append(names, name)
					return nil
				},
			)
			if err != nil {
				return err
			}
			collected[selection] = names
		}
		view.Assets = slices.Clone(names)
	}
	if view.Appearance != nil {
		appearance := *view.Appearance
		view.Appearance = &appearance
		for index, source := range view.ToonSources {
			if source == "" {
				continue
			}
			data, err := h.rt.tools.ReadModelViewerResource(ctx, source)
			if err != nil {
				return err
			}
			if len(data) > wallpaperImageLimit {
				return errors.New("wallpaper rendering texture is too large")
			}
			hash := sha256.Sum256(data)
			name := hex.EncodeToString(hash[:]) + ".asset"
			if err := storeWallpaperResource(ctx, filepath.Join(dir, name), data); err != nil {
				return err
			}
			view.Assets = append(slices.Clone(view.Assets), name)
			appearance.Textures[index] = name
		}
	}
	view.ToonSources = [5]string{}
	view.Assets = slices.Clone(view.Assets)
	slices.Sort(view.Assets)
	view.Assets = slices.Compact(view.Assets)
	return nil
}

var wallpaperAssetWrite sync.Mutex

func storeWallpaperResource(ctx context.Context, filename string, data []byte) error {
	release, err := diskio.Acquire(ctx, filename)
	if err != nil {
		return err
	}
	defer release()
	wallpaperAssetWrite.Lock()
	defer wallpaperAssetWrite.Unlock()
	if _, err := os.Stat(filename); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return wallpaperAtomicFile(filename, func(file *os.File) error {
		_, err := io.Copy(file, wallpaperReader{ctx, bytes.NewReader(data)})
		return err
	})
}

func putWallpaperFile(ctx context.Context, dir, filename, extension string) (string, error) {
	release, err := diskio.Acquire(ctx, filename)
	if err != nil {
		return "", err
	}
	defer release()
	file, err := os.Open(filename)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	_, readErr := io.Copy(hash, wallpaperReader{ctx, file})
	if err := errors.Join(readErr, file.Close()); err != nil {
		return "", err
	}
	name := hex.EncodeToString(hash.Sum(nil)) + extension
	destination := filepath.Join(dir, name)
	wallpaperAssetWrite.Lock()
	defer wallpaperAssetWrite.Unlock()

	if _, err := os.Stat(destination); err == nil {
		return name, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return name, platform.ReplaceAtomic(filename, destination)
}

type wallpaperReader struct {
	ctx context.Context
	io.Reader
}

func (r wallpaperReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func (h *wallpaperHost) resolveScene(ctx context.Context, scene *ui.WallpaperScene) error {
	if err := scene.Validate(); err != nil {
		return err
	}
	dir, err := h.assetsDir()
	if err != nil {
		return err
	}
	opened := map[string]*modelviewer.WallpaperScene{}
	for i := range scene.Layers {
		layer := &scene.Layers[i]
		if !validWallpaperAsset(layer.Asset) || !strings.HasSuffix(layer.Asset, ".scene") || layer.View.Path != "" {
			return errors.New("invalid wallpaper model asset")
		}
		source := opened[layer.Asset]
		if source == nil {
			source, _, err = modelviewer.OpenWallpaperScene(ctx, filepath.Join(dir, layer.Asset))
			if err != nil {
				return err
			}
			opened[layer.Asset] = source
		}
		for _, name := range layer.View.Assets {
			if !validWallpaperAsset(name) || !strings.HasSuffix(name, ".asset") {
				return errors.New("invalid wallpaper rendering resource")
			}
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				return err
			}
		}
		if a := layer.View.Appearance; a != nil {
			if a.Style.AssetDir != "" {
				return errors.New("wallpaper style references a local folder")
			}
			for _, name := range a.Textures {
				if name == "" {
					continue
				}
				data, err := modelviewer.ReadWallpaperAsset(ctx, dir, name, layer.View.Assets)
				if err != nil {
					return err
				}
				config, _, err := image.DecodeConfig(bytes.NewReader(data))
				if err != nil || config.Width < 1 || config.Height < 1 ||
					int64(config.Width)*int64(config.Height) > 32<<20 {
					return errors.New("invalid wallpaper rendering texture")
				}
			}
		}
		if layer.View.Appearance != nil || len(layer.View.Assets) > 0 {
			layer.View.AssetDir = dir
		}

		layer.View.Scene = source
	}
	if scene.ImageAsset != "" && scene.Image == nil {
		if !validWallpaperAsset(scene.ImageAsset) || !strings.HasSuffix(scene.ImageAsset, ".png") {
			return errors.New("invalid wallpaper image asset")
		}
		filename := filepath.Join(dir, scene.ImageAsset)
		file, err := os.Open(filename)
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		config, err := png.DecodeConfig(io.LimitReader(file, wallpaperImageLimit))
		if err != nil || config.Width < 1 || config.Height < 1 ||
			int64(config.Width)*int64(config.Height) > 32<<20 {
			return errors.New("invalid wallpaper image dimensions")
		}
		if _, err = file.Seek(0, io.SeekStart); err != nil {
			return err
		}
		scene.Image, err = png.Decode(io.LimitReader(file, wallpaperImageLimit))
		return err
	}
	return nil
}

type wallpaperBundle struct {
	Version int               `json:"version"`
	Name    string            `json:"name"`
	Scene   ui.WallpaperScene `json:"scene"`
}

func wallpaperAssetNames(scene ui.WallpaperScene) []string {
	var names []string
	for _, layer := range scene.Layers {
		names = append(names, layer.Asset)
		names = append(names, layer.View.Assets...)
	}
	if scene.ImageAsset != "" {
		names = append(names, scene.ImageAsset)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func validateWallpaperPresetExtension(filename string) error {
	if !strings.EqualFold(filepath.Ext(filename), "."+ui.WallpaperPresetExtension) {
		return fmt.Errorf("%w: %q", ui.ErrWallpaperPresetExtension, filename)
	}
	return nil
}

func (h *wallpaperHost) ExportPreset(ctx context.Context, preset ui.WallpaperPreset, filename string) error {
	if err := validateWallpaperPresetExtension(filename); err != nil {
		return err
	}
	scene, err := h.freezeScene(ctx, preset.Scene)
	if err != nil {
		return err
	}
	dir, err := h.assetsDir()
	if err != nil {
		return err
	}
	return wallpaperAtomicFile(filename, func(out *os.File) error {
		archive := zip.NewWriter(out)
		data, err := json.Marshal(wallpaperBundle{Version: 1, Name: preset.Name, Scene: scene})
		if err != nil || len(data) > wallpaperDocumentLimit {
			return errors.Join(err, errors.New("cannot encode wallpaper scene manifest"))
		}
		entry, err := archive.CreateHeader(&zip.FileHeader{Name: "preset.json", Method: zip.Store})
		if err != nil {
			return err
		}
		if _, err := entry.Write(data); err != nil {
			return err
		}
		remaining := wallpaperBundleLimit - int64(len(data))
		for _, name := range wallpaperAssetNames(scene) {
			info, err := os.Stat(filepath.Join(dir, name))
			if err != nil {
				return err
			}
			remaining -= info.Size()
			if remaining < 0 {
				return errors.New("wallpaper scene file exceeds the size limit")
			}
			entry, err := archive.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
			if err != nil {
				return err
			}
			path := filepath.Join(dir, name)
			release, err := diskio.Acquire(ctx, path, filename)
			if err != nil {
				return err
			}
			file, err := os.Open(path)
			if err == nil {
				_, err = io.Copy(entry, wallpaperReader{ctx, file})
				err = errors.Join(err, file.Close())
			}
			release()
			if err != nil {
				return err
			}
		}
		return archive.Close()
	})
}

func (h *wallpaperHost) ImportPreset(ctx context.Context, filename string) (ui.WallpaperPreset, error) {
	var preset ui.WallpaperPreset
	if err := validateWallpaperPresetExtension(filename); err != nil {
		return preset, err
	}
	info, err := os.Stat(filename)
	if err != nil {
		return preset, err
	}
	if info.Size() > wallpaperBundleLimit {
		return preset, errors.New("wallpaper scene file exceeds the size limit")
	}
	file, err := os.Open(filename)
	if err != nil {
		return preset, err
	}
	defer func() { _ = file.Close() }()
	archive, err := zip.NewReader(file, info.Size())
	if err != nil {
		return preset, err
	}
	entries := make(map[string]*zip.File, len(archive.File))
	var total uint64
	for _, entry := range archive.File {
		if entry.Method != zip.Store || entry.UncompressedSize64 != entry.CompressedSize64 ||
			entry.Mode().Type() != 0 || entry.UncompressedSize64 > uint64(wallpaperBundleLimit)-total ||
			(entry.Name != "preset.json" && !validWallpaperAsset(entry.Name)) || entries[entry.Name] != nil {
			return preset, errors.New("invalid entry in wallpaper scene file")
		}
		total += entry.UncompressedSize64
		entries[entry.Name] = entry
	}
	manifest, err := archive.Open("preset.json")
	if err != nil {
		return preset, err
	}
	var bundle wallpaperBundle
	err = errors.Join(readWallpaperDocument(manifest, &bundle), manifest.Close())
	if err != nil {
		return preset, err
	}
	if bundle.Version != 1 {
		return preset, errors.New("unsupported wallpaper scene file version")
	}
	if err := bundle.Scene.Validate(); err != nil {
		return preset, err
	}
	names := wallpaperAssetNames(bundle.Scene)
	if len(entries) != len(names)+1 {
		return preset, errors.New("invalid asset list in wallpaper scene file")
	}
	dir, err := h.assetsDir()
	if err != nil {
		return preset, err
	}
	for _, name := range names {
		entry := entries[name]
		if !validWallpaperAsset(name) || entry == nil {
			return preset, fs.ErrInvalid
		}
		path := filepath.Join(dir, name)
		release, err := diskio.Acquire(ctx, filename, path)
		if err != nil {
			return preset, err
		}
		err = importWallpaperAsset(ctx, dir, name, entry)
		release()

		if err != nil {
			return preset, err
		}
	}
	if err := h.resolveScene(ctx, &bundle.Scene); err != nil {
		return preset, err
	}
	validated := make(map[string]bool)
	for _, layer := range bundle.Scene.Layers {
		if validated[layer.Asset] {
			continue
		}
		if err := layer.View.Scene.ValidateResources(ctx); err != nil {
			return preset, err
		}
		transport, err := h.rt.tools.LoadWallpaperScene(ctx, layer.View.Scene)
		if err != nil {
			return preset, err
		}
		if _, err := h.rt.tools.CleanupModelViewer(context.WithoutCancel(ctx), transport.MemorySessionID); err != nil {
			return preset, err
		}
		validated[layer.Asset] = true
	}
	return h.savePreset(ctx, ui.WallpaperPreset{Name: bundle.Name, Scene: bundle.Scene})
}

func copyLegacyWallpaper(ctx context.Context, filename string, destination *os.File) error {
	release, err := diskio.Acquire(ctx, filename, destination.Name())
	if err != nil {
		return errors.Join(err, destination.Close())
	}
	defer release()
	source, err := os.Open(filename)
	if err != nil {
		return errors.Join(err, destination.Close())
	}
	_, err = io.Copy(destination, wallpaperReader{ctx, source})
	return errors.Join(err, source.Close(), destination.Close())
}

func importWallpaperAsset(ctx context.Context, dir, name string, entry *zip.File) error {
	if (strings.HasSuffix(name, ".png") || strings.HasSuffix(name, ".asset")) &&
		entry.UncompressedSize64 > wallpaperImageLimit {
		return errors.New("wallpaper image or rendering resource exceeds the size limit")
	}
	out, err := os.CreateTemp(dir, wallpaperPending+"*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(out.Name()) }()
	input, err := entry.Open()
	if err != nil {
		return errors.Join(err, out.Close())
	}
	hash := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, hash), wallpaperReader{ctx, input})
	if err == nil {
		err = out.Sync()
	}
	if err := errors.Join(err, input.Close(), out.Close()); err != nil {
		return err
	}
	if !strings.HasPrefix(name, hex.EncodeToString(hash.Sum(nil))+".") {
		return errors.New("invalid wallpaper asset checksum")
	}
	destination := filepath.Join(dir, name)
	wallpaperAssetWrite.Lock()
	defer wallpaperAssetWrite.Unlock()
	if _, err := os.Stat(destination); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return platform.ReplaceAtomic(out.Name(), destination)
}
