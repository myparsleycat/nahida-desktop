package texture

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/myparsleycat/ddsutil"

	"nahida.live/desktop/internal/appdata"
)

func TestViewerTextureDDSRestoresTruncatedCache(t *testing.T) {
	data, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	key := [32]byte{42}
	pixels := func() ([]byte, error) {
		return bytes.Repeat([]byte{25, 85, 150, 240}, 16*8), nil
	}
	first := New()
	first.UseAppData(data)
	cached, err := first.ViewerTextureDDS(ctx, key, 16, 8, nil)
	if err != nil || cached != nil {
		t.Fatalf("empty cache lookup = %v, %v", cached, err)
	}
	want, err := first.ViewerTextureDDS(ctx, key, 16, 8, pixels)
	if err != nil {
		t.Fatal(err)
	}

	reopened := New()
	reopened.UseAppData(data)
	if err := reopened.viewerEncoding.Acquire(ctx, 1); err != nil {
		t.Fatal(err)
	}
	lookup, cancel := context.WithTimeout(ctx, time.Second)
	cached, err = reopened.ViewerTextureDDS(lookup, key, 16, 8, nil)
	cancel()
	reopened.viewerEncoding.Release(1)
	if err != nil || !bytes.Equal(cached, want) {
		t.Fatalf("reopened cache did not retain the complete DDS: %v", err)
	}

	dir, err := data.Resolve(appdata.ViewerTextureCacheDir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%x-16x8.dds", key))
	if err := os.Truncate(path, int64(len(want)-1)); err != nil {
		t.Fatal(err)
	}
	got, err := reopened.ViewerTextureDDS(ctx, key, 16, 8, pixels)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("viewer did not regenerate the truncated DDS: %v", err)
	}
	repaired, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(repaired, want) {
		t.Fatalf("cache did not retain the regenerated DDS: %v", err)
	}
}

func TestViewerTextureDDSKeepsColorInRectangularMips(t *testing.T) {
	const width, height = 256, 16
	data, err := New().ViewerTextureDDS(t.Context(), [32]byte{}, width, height, func() ([]byte, error) {
		return bytes.Repeat([]byte{255, 255, 255, 255}, width*height), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := ddsutil.NewDdsReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for level := range reader.Metadata().Mipmaps {
		surface, err := reader.ReadMip(0, level)
		if err != nil {
			t.Fatal(err)
		}
		mip, err := surface.DecodeRgba8()
		if err != nil {
			t.Fatal(err)
		}
		for _, channel := range mip.Data {
			if channel != 255 {
				t.Fatalf("mip %d (%dx%d) has channel %d, want 255", level, mip.Width, mip.Height, channel)
			}
		}
	}
}
