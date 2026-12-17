package texture

import (
	"image"
	"image/color"
	"os"
	"testing"

	"nahida.live/desktop/internal/appdata"
)

func TestModelPreviewCacheRestoresTransparentPixelsAndRejectsDamagedEntries(t *testing.T) {
	data, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	first := New()
	first.UseAppData(data)
	want := color.NRGBA{R: 65, G: 92, B: 130, A: 115}
	pixels := func() (*image.NRGBA, error) {
		img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
		img.SetNRGBA(2, 3, want)
		return img, nil
	}
	if err := first.SaveModelPreview(ctx, "outfit-1", pixels); err != nil {
		t.Fatal(err)
	}
	reopened := New()
	reopened.UseAppData(data)
	if img := reopened.CachedModelPreview(ctx, "outfit-1", 8); img == nil || img.At(2, 3) != want {
		t.Fatal("cached preview lost its color or alpha")
	}
	if reopened.CachedModelPreview(ctx, "outfit-2", 8) != nil {
		t.Fatal("another outfit reused the cached preview")
	}
	if reopened.CachedModelPreview(ctx, "outfit-1", 16) != nil {
		t.Fatal("accepted an incorrectly sized preview")
	}
	dir, err := data.Resolve(appdata.ModelPreviewCacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(previewFilename(dir, "outfit-1"), 40); err != nil {
		t.Fatal(err)
	}
	if reopened.CachedModelPreview(ctx, "outfit-1", 8) != nil {
		t.Fatal("accepted a truncated preview")
	}
	if err := reopened.SaveModelPreview(ctx, "outfit-1", pixels); err != nil {
		t.Fatal(err)
	}
	if img := reopened.CachedModelPreview(ctx, "outfit-1", 8); img == nil || img.At(2, 3) != want {
		t.Fatal("preview was not regenerated")
	}
}
