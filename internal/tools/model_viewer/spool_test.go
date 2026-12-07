package modelviewer

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/platform"
)

func TestModelViewerLoadsCompressedMod(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "DISABLED Model")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometry(t, dir)
	ini := "[TextureOverrideBody]\nib = ResourceBodyIB\nvb0 = ResourcePos\nvb1 = ResourceTc\n" +
		"ps-t0 = ResourceDiffuse\ndrawindexed = 3, 0, 0\n" + viewerBodyResources +
		"\n[ResourceDiffuse]\nfilename = ../Shared/color.dds\n"
	textureBytes := encodeModelViewerBC1DDS(t, 16, 16, 1, 0)
	writeTextureFile(t, filepath.Dir(dir), "Shared/color.dds", textureBytes)
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service := New()
	service.UseAppData(store)
	plain, err := service.LoadModViewer(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	want, err := service.ReadResource(t.Context(), plain.Meshes[0].GeometryURL)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = service.CleanupModelViewer(t.Context(), plain.MemorySessionID)
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = encoder.Close() }()
	sharedTexture := filepath.Join(filepath.Dir(dir), "Shared", "color.dds")
	if err := os.WriteFile(sharedTexture+".nzst", encoder.EncodeAll(textureBytes, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sharedTexture); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+".NZST", encoder.EncodeAll(data, nil), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	for name, load := range map[string]func(context.Context, string) (ModelViewerTransport, error){
		"viewer": service.LoadModViewer, "preview": service.LoadModGridPreview,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := load(t.Context(), dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = service.CleanupModelViewer(context.Background(), got.MemorySessionID) })
			data, err := service.ReadResource(t.Context(), got.Meshes[0].GeometryURL)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(data, want) || !platform.SamePathFold(got.INIPath, plain.INIPath) || !got.ReadOnly {
				t.Fatalf("compressed geometry or INI identity changed: %s", got.INIPath)
			}
			texture, ok := got.Textures[texKey(got.Meshes[0])]
			if !ok {
				t.Fatal("mesh has no shared DDS texture")
			}
			data, err = service.ReadResource(t.Context(), texture.URL)
			if err != nil || !bytes.Equal(data, textureBytes) {
				t.Fatalf("read compressed DDS after load: %d bytes, %v", len(data), err)
			}
			if _, err := service.CleanupModelViewer(t.Context(), got.MemorySessionID); err != nil {
				t.Fatal(err)
			}
			spool, err := store.Resolve(appdata.ModelViewerSpoolDir)
			if err != nil {
				t.Fatal(err)
			}
			if remaining, err := os.ReadDir(spool); err != nil || len(remaining) != 0 {
				t.Fatalf("temporary files after cleanup = %v, %v", remaining, err)
			}
		})
	}
	if remaining, err := os.ReadDir(dir); err != nil || len(remaining) != len(entries) {
		t.Fatalf("source directory changed: %v, %v", remaining, err)
	} else {
		for _, entry := range remaining {
			if filepath.Ext(entry.Name()) != ".NZST" {
				t.Fatalf("viewer wrote original file %s", entry.Name())
			}
		}
	}
}

func TestModelViewerSpoolServesGeometryAndIsRemovedOnCleanup(t *testing.T) {
	dir := t.TempDir()
	writeViewerGeometry(t, dir)
	ini := "[TextureOverrideBody]\nib = ResourceBodyIB\nvb0 = ResourcePos\nvb1 = ResourceTc\n" +
		"drawindexed = 3, 0, 0\n" + viewerBodyResources
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	memory := New()
	want, err := memory.LoadModViewer(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = memory.CleanupModelViewer(ctx, want.MemorySessionID) })

	store, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	spooled := New()
	spooled.UseAppData(store)
	got, err := spooled.LoadModViewer(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	spoolDir, err := store.Resolve(appdata.ModelViewerSpoolDir)
	if err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(spoolDir); len(entries) != 1 {
		t.Fatalf("spool files = %d, want 1", len(entries))
	}
	for index, mesh := range got.Meshes {
		gotBytes, err := spooled.ReadResource(ctx, mesh.GeometryURL)
		if err != nil {
			t.Fatal(err)
		}
		wantBytes, err := memory.ReadResource(ctx, want.Meshes[index].GeometryURL)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(gotBytes, wantBytes) {
			t.Fatalf("mesh %s geometry differs from the in-memory session", mesh.ID)
		}
	}

	if removed, err := spooled.CleanupModelViewer(ctx, got.MemorySessionID); err != nil || !removed {
		t.Fatalf("cleanup removed=%v err=%v", removed, err)
	}
	if entries, _ := os.ReadDir(spoolDir); len(entries) != 0 {
		t.Fatalf("spool files after cleanup = %d", len(entries))
	}
}
