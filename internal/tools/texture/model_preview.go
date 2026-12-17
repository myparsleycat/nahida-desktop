package texture

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"time"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
)

func previewFilename(dir, key string) string {
	return filepath.Join(dir, fmt.Sprintf("%x.png", sha256.Sum256([]byte(key))))
}

func (t *Service) CachedModelPreview(ctx context.Context, key string, size int) image.Image {
	if t.appData == nil {
		return nil
	}
	dir, err := t.appData.Resolve(appdata.ModelPreviewCacheDir)
	if err != nil {
		return nil
	}
	path := previewFilename(dir, key)
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return nil
	}
	defer release()
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > int64(size*size*4+65536) {
		return nil
	}
	raw := make([]byte, info.Size())
	if _, err := io.ReadFull(file, raw); err != nil {
		return nil
	}
	config, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil || config.Width != size || config.Height != size {
		return nil
	}
	img, _, err := infra.DecodeImage(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	if time.Since(info.ModTime()) > 24*time.Hour {
		now := time.Now()
		_ = os.Chtimes(path, now, now)
	}
	return img
}

func (t *Service) SaveModelPreview(ctx context.Context, key string, pixels func() (*image.NRGBA, error)) error {
	if t.appData == nil {
		return nil
	}
	if err := t.previewWriter.Acquire(ctx, 1); err != nil {
		return err
	}
	defer t.previewWriter.Release(1)
	img, err := pixels()
	if err != nil {
		return err
	}
	var data bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	if err = encoder.Encode(&data, img); err != nil {
		return err
	}
	dir, err := t.appData.EnsureDir(appdata.ModelPreviewCacheDir)
	if err != nil {
		return err
	}
	if err = writeViewerCacheFile(ctx, previewFilename(dir, key), data.Bytes()); err != nil {
		return err
	}
	if now := time.Now(); !now.Before(t.previewPruneAfter) {
		t.previewPruneAfter = now.Add(time.Minute)
		return pruneViewerCache(ctx, dir, 512<<20, ".png")
	}
	return nil
}
