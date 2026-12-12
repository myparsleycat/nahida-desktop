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
	wallpaperLibraryDir     = "library"
	wallpaperAssetsDir      = "assets"
	wallpaperDocumentLimit  = 8 << 20
	wallpaperImageLimit     = 128 << 20
	wallpaperBundleLimit    = int64(64 << 30)
	wallpaperSceneVersion   = 2
	wallpaper3DSceneVersion = 3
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
		preset.Scene = ui.WallpaperScene{Camera: preset.Scene.Camera}
		presets = append(presets, preset)
	}
	return presets, nil
}

func (h *wallpaperHost) OpenPreset(ctx context.Context, id string) (ui.WallpaperPreset, error) {
	preset, err := h.readPreset(id)
	if err != nil {
		return preset, err
	}
	err = h.resolveScene(ctx, &preset.Scene)
	return preset, err
}

func (h *wallpaperHost) recoverLegacyWallpaperPresets(
	ctx context.Context, filename string, assignments []wallpaperAssignment,
) error {
	needsPreset := func(a wallpaperAssignment) bool { return a.Preset == "" && a.Scene.NeedsConversion() }
	if !slices.ContainsFunc(assignments, needsPreset) {
		return nil
	}
	presets, err := h.Presets(ctx)
	if err != nil {
		return err
	}
	byScene := make(map[[sha256.Size]byte]string)
	for _, info := range presets {
		if !info.Scene.NeedsConversion() {
			continue
		}
		preset, err := h.readPreset(info.ID)
		if err != nil {
			return err
		}
		document, err := json.Marshal(preset.Scene)
		if err != nil {
			return err
		}
		byScene[sha256.Sum256(document)] = preset.ID
	}
	for i, assignment := range assignments {
		if !needsPreset(assignment) {
			continue
		}
		document, err := json.Marshal(assignment.Scene)
		if err != nil {
			return err
		}
		hash := sha256.Sum256(document)
		id := byScene[hash]
		if id == "" {
			id = hex.EncodeToString(hash[:16])
			if _, err := h.readPreset(id); errors.Is(err, fs.ErrNotExist) {
				preset := ui.WallpaperPreset{
					ID: id, Name: ui.T("page.tools.live_wallpaper.legacy"), Scene: assignment.Scene,
				}
				if _, err := h.savePreset(ctx, preset); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
			byScene[hash] = id
		}
		assignments[i].Preset = id
	}
	return wallpaperJSON(filename, assignments)
}

func (h *wallpaperHost) readPreset(id string) (ui.WallpaperPreset, error) {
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
	return preset, nil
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
	characters := make(map[wallpaperCharacterSelection]modelviewer.WallpaperCharacterAssets)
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
	if scene.NeedsConversion() {
		scene.Version = wallpaperSceneVersion
	} else {
		scene.Version = wallpaper3DSceneVersion
	}
	err = h.resolveScene(ctx, &scene)
	return scene, err
}

type wallpaperCharacterSelection struct {
	game, id         string
	motion, original bool
}

func (h *wallpaperHost) freezeView(
	ctx context.Context, dir string, view *ui.ViewerWallpaper,
	collected map[wallpaperCharacterSelection]modelviewer.WallpaperCharacterAssets,
) error {
	if (view.AssetDir == "" || len(view.CharacterAssets) == 0) && view.Character != nil {
		selection := wallpaperCharacterSelection{
			game: view.Character.Game, id: view.Character.ID, motion: !view.MotionOff,
			original: view.Appearance == nil || view.Appearance.Original,
		}
		assets, ok := collected[selection]
		if !ok {
			var err error
			assets, err = h.collectWallpaperCharacterAssets(ctx, dir, selection)
			if err != nil {
				return err
			}
			collected[selection] = assets
		}
		view.CharacterAssets = assets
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
			appearance.Textures[index] = name
		}
	}
	view.ToonSources = [5]string{}
	return nil
}

func (h *wallpaperHost) collectWallpaperCharacterAssets(
	ctx context.Context, dir string, selection wallpaperCharacterSelection,
) (modelviewer.WallpaperCharacterAssets, error) {
	ids := []string{selection.id}
	original := selection.original
	if entry, ok := character.Lookup(selection.game, selection.id); ok && len(entry.Forms) != 0 {
		ids, original = entry.Forms, true
	}
	return h.rt.tools.CollectWallpaperCharacterFiles(ctx, selection.game, ids, selection.motion, original,
		func(ctx context.Context, name string, data []byte) error {
			return storeWallpaperResource(ctx, filepath.Join(dir, name), data)
		},
	)
}

func (h *wallpaperHost) UpdateCharacterAssets(
	ctx context.Context, scene ui.WallpaperScene, progress func(completed int),
) (ui.WallpaperCharacterUpdate, error) {
	dir, err := h.assetsDir()
	if err != nil {
		return ui.WallpaperCharacterUpdate{}, err
	}
	scene.Layers = slices.Clone(scene.Layers)
	var reset, completed int
	for i := range scene.Layers {
		layer := &scene.Layers[i]
		changes := layer.View.CharacterAssetUpdates()
		if len(changes) == 0 {
			continue
		}
		count, err := h.updateWallpaperLayerAssets(ctx, dir, &layer.View, changes)
		if err != nil {
			return ui.WallpaperCharacterUpdate{}, fmt.Errorf("update wallpaper layer %s: %w", layer.Name, err)
		}
		reset += count
		completed++
		progress(completed)
	}
	return ui.WallpaperCharacterUpdate{Scene: scene, ResetTracks: reset}, nil
}

func (h *wallpaperHost) updateWallpaperLayerAssets(
	ctx context.Context, dir string, view *ui.ViewerWallpaper, changes modelviewer.WallpaperCharacterAssets,
) (int, error) {
	game := view.Character.Game
	previous := view.CharacterAssets
	assets := make(modelviewer.WallpaperCharacterAssets, len(changes))
	motionChanged := false
	for i, change := range changes {
		old := previous.For(change.ID)
		if change.Motion == "" && change.Original == "" {
			old.ID = change.ID
			assets[i] = old
			continue
		}
		updated, err := h.rt.tools.CollectWallpaperCharacterFiles(
			ctx, game, []string{change.ID}, change.Motion != "", change.Original != "",
			func(ctx context.Context, name string, data []byte) error {
				return storeWallpaperResource(ctx, filepath.Join(dir, name), data)
			},
		)
		if err != nil {
			return 0, err
		}
		replacement := updated[0]
		if replacement.Original == "" {
			replacement.Original, replacement.Textures = old.Original, old.Textures
		}
		if replacement.Motion == "" {
			replacement.Motion, replacement.Props = old.Motion, old.Props
		} else if replacement.Motion != old.Motion {
			motionChanged = true
		}
		assets[i] = replacement
	}
	motionChanged = motionChanged ||
		slices.ContainsFunc(previous, func(asset modelviewer.WallpaperCharacterAsset) bool {
			return asset.Motion != "" && assets.For(asset.ID).Motion == ""
		})
	if !motionChanged || (view.Motion == nil &&
		!slices.ContainsFunc(view.Shots, func(shot ui.WallpaperShot) bool { return shot.Motion != nil })) {
		view.CharacterAssets = assets
		return 0, nil
	}

	oldContext := modelviewer.WithWallpaperCharacterFiles(ctx, dir, game, previous)
	newContext := modelviewer.WithWallpaperCharacterFiles(ctx, dir, game, assets)
	var motions []ui.WallpaperMotionChange
	for _, oldAsset := range previous {
		if oldAsset.Motion == "" {
			continue
		}
		old, err := h.rt.tools.LoadCharacterMotion(oldContext, game, oldAsset.ID, nil)
		if err != nil {
			return 0, err
		}
		next := old
		switch name := assets.For(oldAsset.ID).Motion; name {
		case oldAsset.Motion:
		case "":
			next = nil
		default:
			next, err = h.rt.tools.LoadCharacterMotion(newContext, game, oldAsset.ID, nil)
			if err != nil {
				return 0, err
			}
		}
		motions = append(motions, ui.WallpaperMotionChange{Previous: old, Current: next})
	}
	view.CharacterAssets = assets
	return view.RemapMotionTracks(motions), nil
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
	switch scene.Version {
	case 0, wallpaperSceneVersion:
		if !scene.NeedsConversion() {
			return errors.New("wallpaper scene camera requires 3D format")
		}
	case wallpaper3DSceneVersion:
		if scene.NeedsConversion() {
			return errors.New("missing 3D wallpaper scene camera")
		}
	default:
		return errors.New("unsupported wallpaper scene version")
	}
	if err := validateWallpaperAssetVersion(*scene); err != nil {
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
		for _, name := range wallpaperViewAssets(layer.View) {
			if !validWallpaperAsset(name) || !strings.HasSuffix(name, ".asset") {
				return errors.New("invalid wallpaper rendering resource")
			}
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				return fmt.Errorf("wallpaper layer %s: %w", layer.Name, err)
			}
		}
		if c := layer.View.Character; c != nil && len(layer.View.LegacyAssets) != 0 {
			layer.View.CharacterAssets, err = modelviewer.RecoverWallpaperCharacterAssets(
				ctx, dir, c.Game, layer.View.LegacyAssets,
			)
			if err != nil {
				return fmt.Errorf("recover wallpaper layer %s: %w", layer.Name, err)
			}
			if entry, ok := character.Lookup(c.Game, c.ID); ok && len(entry.Forms) != 0 {
				position := func(id string) int {
					if index := slices.Index(entry.Forms, id); index >= 0 {
						return index
					}
					return len(entry.Forms)
				}
				slices.SortStableFunc(layer.View.CharacterAssets, func(a, b modelviewer.WallpaperCharacterAsset) int {
					return position(a.ID) - position(b.ID)
				})
			}
		}
		layer.View.LegacyAssets = nil
		ids := make(map[string]bool, len(layer.View.CharacterAssets))
		for _, asset := range layer.View.CharacterAssets {
			if layer.View.Character == nil || asset.ID == "" || ids[asset.ID] ||
				(asset.Original == "" && len(asset.Textures) != 0) || (asset.Props != "" && asset.Motion == "") {
				return fmt.Errorf("invalid character assets for wallpaper layer %s", layer.Name)
			}
			ids[asset.ID] = true
		}
		if !layer.View.MotionOff &&
			(layer.View.Motion != nil || slices.ContainsFunc(layer.View.Shots, func(shot ui.WallpaperShot) bool {
				return shot.Motion != nil
			})) && !slices.ContainsFunc(layer.View.CharacterAssets, func(asset modelviewer.WallpaperCharacterAsset) bool {
			return asset.Motion != ""
		}) {
			return fmt.Errorf("wallpaper layer %s is missing its saved motion", layer.Name)
		}
		if a := layer.View.Appearance; a != nil {
			if a.Style.AssetDir != "" {
				return errors.New("wallpaper style references a local folder")
			}
			for _, name := range a.Textures {
				if name == "" {
					continue
				}
				data, err := modelviewer.ReadWallpaperAsset(ctx, dir, name)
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
		layer.View.AssetDir = dir
		layer.View.Scene = source
	}
	if scene.Version == 0 {
		scene.Version = wallpaperSceneVersion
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

func validateWallpaperAssetVersion(scene ui.WallpaperScene) error {
	for _, layer := range scene.Layers {
		if scene.Version == 0 && len(layer.View.CharacterAssets) != 0 {
			return errors.New("unexpected character assets in legacy wallpaper scene")
		}
		if scene.Version != 0 && len(layer.View.LegacyAssets) != 0 {
			return errors.New("unexpected legacy wallpaper assets")
		}
	}
	return nil
}

func wallpaperAssetNames(scene ui.WallpaperScene) []string {
	var names []string
	for _, layer := range scene.Layers {
		names = append(append(names, layer.Asset), wallpaperViewAssets(layer.View)...)
	}
	if scene.ImageAsset != "" {
		names = append(names, scene.ImageAsset)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func wallpaperViewAssets(view ui.ViewerWallpaper) []string {
	names := slices.Clone(view.LegacyAssets)
	if view.Appearance != nil {
		for _, name := range view.Appearance.Textures {
			if name != "" {
				names = append(names, name)
			}
		}
	}
	for _, asset := range view.CharacterAssets {
		if asset.Original != "" {
			names = append(names, asset.Original)
		}
		if asset.Motion != "" {
			names = append(names, asset.Motion)
		}
		if asset.Props != "" {
			names = append(names, asset.Props)
		}
		names = append(names, asset.Textures...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func validateWallpaperPresetExtension(filename string) error {
	if !strings.EqualFold(filepath.Ext(filename), "."+platform.WallpaperPresetExtension) {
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
		data, err := json.Marshal(wallpaperBundle{Version: scene.Version, Name: preset.Name, Scene: scene})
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
	return h.importPreset(ctx, filename, false)
}

func (h *wallpaperHost) OpenPresetFile(ctx context.Context, filename string) (ui.WallpaperPreset, error) {
	return h.importPreset(ctx, filename, true)
}

func (h *wallpaperHost) importPreset(ctx context.Context, filename string, reuse bool) (ui.WallpaperPreset, error) {
	var preset ui.WallpaperPreset
	if err := validateWallpaperPresetExtension(filename); err != nil {
		return preset, err
	}
	file, err := os.Open(filename)
	if err != nil {
		return preset, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return preset, err
	}
	if !info.Mode().IsRegular() {
		return preset, errors.New("invalid wallpaper scene file type")
	}
	if info.Size() > wallpaperBundleLimit {
		return preset, errors.New("wallpaper scene file exceeds the size limit")
	}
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
		if (strings.HasSuffix(entry.Name, ".png") || strings.HasSuffix(entry.Name, ".asset")) &&
			entry.UncompressedSize64 > wallpaperImageLimit {
			return preset, errors.New("wallpaper image or rendering resource exceeds the size limit")
		}
		total += entry.UncompressedSize64
		entries[entry.Name] = entry
	}
	release, err := diskio.Acquire(ctx, filename)
	if err != nil {
		return preset, err
	}
	manifest, err := archive.Open("preset.json")
	if err != nil {
		release()
		return preset, err
	}
	var input io.Reader = wallpaperReader{ctx, manifest}
	hash := sha256.New()
	if reuse {
		input = io.TeeReader(input, hash)
	}
	var bundle wallpaperBundle
	err = errors.Join(readWallpaperDocument(input, &bundle), manifest.Close())
	release()
	if err != nil {
		return preset, err
	}
	switch {
	case bundle.Version == 1 && bundle.Scene.Version == 0:
	case bundle.Version == wallpaperSceneVersion && bundle.Scene.Version == wallpaperSceneVersion:
	case bundle.Version == wallpaper3DSceneVersion && bundle.Scene.Version == wallpaper3DSceneVersion:
	default:
		return preset, errors.New("unsupported wallpaper scene file version")
	}
	if err := bundle.Scene.Validate(); err != nil {
		return preset, err
	}
	if err := validateWallpaperAssetVersion(bundle.Scene); err != nil {
		return preset, err
	}
	names := wallpaperAssetNames(bundle.Scene)
	if len(entries) != len(names)+1 {
		return preset, errors.New("invalid asset list in wallpaper scene file")
	}
	for _, name := range names {
		if !validWallpaperAsset(name) || entries[name] == nil {
			return preset, fs.ErrInvalid
		}
	}

	var id string
	repair := false
	if reuse {
		// The manifest includes the content hashes of every bundled asset.
		id = hex.EncodeToString(hash.Sum(nil)[:16])
		h.openPresetMu.Lock()
		defer h.openPresetMu.Unlock()
		if err := ctx.Err(); err != nil {
			return preset, err
		}
		saved, err := h.readPreset(id)
		if err == nil {
			needed := wallpaperAssetNames(saved.Scene)
			if err := h.resolveScene(ctx, &saved.Scene); err == nil {
				return saved, nil
			} else if !errors.Is(err, fs.ErrNotExist) {
				return preset, err
			}
			names = slices.DeleteFunc(needed, func(name string) bool {
				return !validWallpaperAsset(name) || entries[name] == nil
			})
			repair = true
		} else if !errors.Is(err, fs.ErrNotExist) {
			return preset, err
		}
	}
	dir, err := h.assetsDir()
	if err != nil {
		return preset, err
	}
	for _, name := range names {
		path := filepath.Join(dir, name)
		release, err := diskio.Acquire(ctx, filename, path)
		if err != nil {
			return preset, err
		}
		err = importWallpaperAsset(ctx, dir, name, entries[name])
		release()

		if err != nil {
			return preset, err
		}
	}
	if repair {
		saved, err := h.OpenPreset(ctx, id)
		if err != nil {
			return preset, err
		}
		return saved, nil
	}
	if err := h.resolveScene(ctx, &bundle.Scene); err != nil {
		return preset, err
	}
	validated := make(map[string]bool)
	for _, layer := range bundle.Scene.Layers {
		if c := layer.View.Character; c != nil {
			if err := modelviewer.ValidateWallpaperCharacterAssets(
				ctx,
				dir,
				c.Game,
				layer.View.CharacterAssets,
			); err != nil {
				return preset, fmt.Errorf("validate wallpaper layer %s: %w", layer.Name, err)
			}
		}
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
	saved, err := h.savePreset(ctx, ui.WallpaperPreset{ID: id, Name: bundle.Name, Scene: bundle.Scene})
	if err != nil {
		return preset, err
	}
	return saved, nil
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
