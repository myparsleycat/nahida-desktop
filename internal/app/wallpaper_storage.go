package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/infra"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
	"nahida.live/desktop/internal/ui"
)

const (
	wallpaperFilename = "active.scene"
	wallpaperPending  = ".pending-"
)

type preparedWallpaper struct {
	spec    ui.ViewerWallpaper
	staging string
}

func (h *wallpaperHost) prepareWallpaper(
	ctx context.Context, directory string, spec ui.ViewerWallpaper,
) (*preparedWallpaper, error) {
	source := spec.Path
	spec.Path = ""
	view, err := json.Marshal(spec)
	if err != nil {
		return nil, fmt.Errorf("encode wallpaper view: %w", err)
	}
	file, err := os.CreateTemp(directory, wallpaperPending+"*.tmp")
	if err != nil {
		return nil, err
	}
	staging := file.Name()
	keep := false
	defer func() {
		if !keep {
			h.removeWallpaperStaging(staging)
		}
	}()
	err = h.rt.tools.WriteWallpaperScene(ctx, file, source, view)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return nil, fmt.Errorf("write wallpaper scene: %w", err)
	}
	prepared, err := openWallpaper(ctx, staging)
	if err != nil {
		return nil, err
	}
	prepared.staging = staging
	keep = true
	return prepared, nil
}

func openWallpaper(ctx context.Context, filename string) (*preparedWallpaper, error) {
	scene, view, err := modelviewer.OpenWallpaperScene(ctx, filename)
	if err != nil {
		return nil, err
	}
	var spec ui.ViewerWallpaper
	if err := json.Unmarshal(view, &spec); err != nil {
		return nil, fmt.Errorf("decode wallpaper view: %w", err)
	}
	if spec.Path != "" {
		return nil, errors.New("wallpaper scene contains an original path")
	}
	spec.Scene = scene
	return &preparedWallpaper{spec: spec}, nil
}

func readWallpaper(ctx context.Context, filename string) (*preparedWallpaper, bool, error) {
	prepared, err := openWallpaper(ctx, filename)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return prepared, true, err
}

func (h *wallpaperHost) clearWallpaper(ctx context.Context, scene *modelviewer.WallpaperScene) error {
	filename, err := h.rt.appData.Resolve(filepath.Join(appdata.WallpaperDir, wallpaperFilename))
	if err != nil {
		return err
	}
	return modelviewer.RemoveWallpaperScene(ctx, filename, scene)
}

func (h *wallpaperHost) removeWallpaperStaging(staging string) {
	if err := os.Remove(staging); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = infra.ReportError(h.log, err, "Wallpaper", infra.Diagnostic{
			Operation: "cleanup", Stage: "staging-file", Fields: map[string]any{"path": staging},
		})
	}
}
