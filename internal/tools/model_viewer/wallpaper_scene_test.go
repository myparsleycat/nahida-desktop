package modelviewer

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"testing"
)

func TestWallpaperSceneLoadsWithoutOriginalMod(t *testing.T) {
	t.Run("shared PNG", func(t *testing.T) { testWallpaperSceneRestore(t, false, 0) })
	t.Run("shared DDS across a junction", func(t *testing.T) { testWallpaperSceneRestore(t, true, 16) })
	t.Run("DDS requiring a fallback", func(t *testing.T) { testWallpaperSceneRestore(t, false, 18) })
}

func testWallpaperSceneRestore(t *testing.T, junction bool, ddsWidth uint32) {
	t.Helper()
	root := t.TempDir()
	original := filepath.Join(root, "Original")
	mod := filepath.Join(original, "Test Mod")
	target := mod
	if junction {
		target = filepath.Join(original, "Targets", "Original Assets")
	}
	nested := filepath.Join(target, "Body")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if junction {
		createViewerDirectoryLink(t, "junction", target, mod)
	}
	writeViewerGeometry(t, nested)
	textureName, textureBytes := "color.png", encodeColorPNG(16, 16)
	if ddsWidth != 0 {
		textureName, textureBytes = "color.dds", encodeModelViewerBC1DDS(t, ddsWidth, 16, 1, 0)
	}
	writeTextureFile(t, original, "Shared textures/"+textureName, textureBytes)
	writeTextureFile(t, target, "Body/model.ini", []byte(`[TextureOverrideBody]
hash = beef000d
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
ps-t0 = ResourceDiffuse
drawindexed = 3, 0, 0
[ResourceDiffuse]
filename = ..\..\Shared textures\`+textureName+"\n"+viewerBodyResources))
	view := json.RawMessage(`{"monitor":"display","sequence":"Test","shots":[{"seconds":3}]}`)
	archive, err := os.Create(filepath.Join(root, "wallpaper.scene"))
	if err != nil {
		t.Fatal(err)
	}
	service := New()
	if err := errors.Join(service.WriteWallpaperScene(t.Context(), archive, mod, view), archive.Close()); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(original); err != nil {
		t.Fatal(err)
	}

	scene, restoredView, err := OpenWallpaperScene(t.Context(), archive.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(view, restoredView) {
		t.Fatalf("restored wallpaper view = %s", restoredView)
	}
	restarted := New()
	transport, err := restarted.LoadWallpaperScene(t.Context(), scene)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = restarted.CleanupModelViewer(t.Context(), transport.MemorySessionID) })
	if len(transport.Meshes) != 1 {
		t.Fatalf("restored mesh count = %d", len(transport.Meshes))
	}
	mesh := readViewerMesh(t, restarted.protocol, transport.Meshes[0].GeometryURL)
	if len(mesh.Indices) != 3 || len(mesh.Positions) == 0 {
		t.Fatalf("restored mesh has %d indices and %d position values", len(mesh.Indices), len(mesh.Positions))
	}
	texture, ok := transport.Textures[texKey(transport.Meshes[0])]
	if !ok {
		t.Fatal("restored mesh has no shared texture")
	}
	switch ddsWidth {
	case 16:
		pixels, err := restarted.ReadResource(t.Context(), texture.URL)
		if err != nil || texture.Encoding != "dds" || !bytes.Equal(pixels, textureBytes) {
			t.Fatalf("read stored DDS: encoding=%q error=%v", texture.Encoding, err)
		}
		if texture.FallbackURL != "" {
			t.Fatal("stored a fallback for a DDS the viewer can upload directly")
		}
		return
	case 18:
		fallback, err := restarted.ReadResource(t.Context(), texture.FallbackURL)
		if err != nil || texture.URL != "" || texture.FallbackWidth != ddsWidth ||
			texture.FallbackHeight != 16 || len(fallback) != int(ddsWidth)*16*4 {
			t.Fatalf("stored DDS fallback: size=%dx%d bytes=%d error=%v",
				texture.FallbackWidth, texture.FallbackHeight, len(fallback), err)
		}
		return
	}
	pixels, err := restarted.ReadResource(t.Context(), texture.URL)
	if err != nil {
		t.Fatalf("read stored texture: %v", err)
	}
	if texture.Encoding != "rgba8" || texture.Width != 16 || texture.Height != 16 || len(pixels) != 16*16*4 {
		t.Fatalf("restored texture is not raw RGBA8: encoding=%q size=%dx%d bytes=%d",
			texture.Encoding, texture.Width, texture.Height, len(pixels))
	}

	resourceNumber, err := strconv.Atoi(path.Base(transport.Meshes[0].GeometryURL))
	if err != nil {
		t.Fatal(err)
	}
	end := scene.metadataOffset
	if resourceNumber < len(scene.metadata.Resources) {
		end = scene.metadata.Resources[resourceNumber].Offset
	}
	file, err := os.OpenFile(archive.Name(), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	var last [1]byte
	_, err = file.ReadAt(last[:], end-1)
	if err == nil {
		last[0] ^= 0xff
		_, err = file.WriteAt(last[:], end-1)
	}
	if err := errors.Join(err, file.Close()); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.ReadResource(t.Context(), transport.Meshes[0].GeometryURL); err == nil {
		t.Fatal("read a mesh with a damaged zstd checksum")
	}
}
