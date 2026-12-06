package app

import (
	"archive/zip"
	"errors"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/tools"
	"nahida.live/desktop/internal/ui"
)

func TestWallpaperReplacementAndClear(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	data, err := appdata.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	directory, err := data.EnsureDir(appdata.WallpaperDir)
	if err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(directory, wallpaperFilename)
	host := newWallpaperHost("", &runtime{appData: data, tools: tools.New()})
	source := filepath.Join(home, "Mod")
	original := ui.ViewerWallpaper{
		Path: source, Monitor: "display", Sequence: "Saved",
		Shots: []ui.WallpaperShot{{Seconds: 3, State: map[string]any{"toggle": "on"}}},
	}
	writeWallpaperTestMod(t, source)

	current, err := host.prepareWallpaper(ctx, directory, original)
	if err != nil {
		t.Fatal(err)
	}
	if err := current.spec.Scene.Promote(ctx, filename, nil); err != nil {
		t.Fatal(err)
	}

	changed := original
	changed.Sequence = "Replacement"
	changed.Character = &mod.CharacterAssignment{Game: "GIMI", ID: "amber"}
	replacement, err := host.prepareWallpaper(ctx, directory, changed)
	if err != nil {
		t.Fatal(err)
	}
	if replacement.spec.Character == nil || *replacement.spec.Character != *changed.Character {
		t.Fatalf("restored character selection = %#v", replacement.spec.Character)
	}
	if err := os.Remove(replacement.staging); err != nil {
		t.Fatal(err)
	}
	if err := replacement.spec.Scene.Promote(ctx, filename, current.spec.Scene); err == nil {
		t.Fatal("committed a missing replacement")
	}
	transport, err := host.rt.tools.LoadWallpaperScene(ctx, current.spec.Scene)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.rt.tools.ReadModelViewerResource(ctx, transport.Meshes[0].GeometryURL); err != nil {
		t.Fatalf("replacement failure invalidated the live wallpaper: %v", err)
	}
	_, _ = host.rt.tools.CleanupModelViewer(ctx, transport.MemorySessionID)
	if err := os.Rename(source, filepath.Join(home, "Moved Mod")); err != nil {
		t.Fatal(err)
	}

	restarted, saved, err := readWallpaper(ctx, filename)
	if err != nil || !saved {
		t.Fatalf("restore last committed wallpaper: saved = %v, error = %v", saved, err)
	}
	spec := restarted.spec
	if spec.Sequence != original.Sequence || spec.Monitor != original.Monitor || len(spec.Shots) != 1 ||
		spec.Shots[0].Seconds != original.Shots[0].Seconds || spec.Shots[0].State["toggle"] != "on" {
		t.Fatalf("restored wrong wallpaper: %+v", spec)
	}
	if err := host.clearWallpaper(ctx, restarted.spec.Scene); err != nil {
		t.Fatal(err)
	}
	if prepared, saved, err := readWallpaper(ctx, filename); err != nil || saved || prepared != nil {
		t.Fatalf("wallpaper returned after clear: saved = %v, error = %v", saved, err)
	}
}

func writeWallpaperTestMod(t *testing.T, source string) {
	t.Helper()
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	fixture := map[string][]byte{
		"mod.ini": []byte(`[TextureOverrideBody]
hash = beef000d
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceBodyIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
`),
		"pos.buf": make([]byte, 3*40),
		"tc.buf":  make([]byte, 3*20),
		"body.ib": {0, 0, 0, 0, 1, 0, 0, 0, 2, 0, 0, 0},
	}
	for name, content := range fixture {
		if err := os.WriteFile(filepath.Join(source, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWallpaperPresetBundleIsPortable(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	data, err := appdata.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	host := newWallpaperHost("", &runtime{appData: data, tools: tools.New()})
	source := filepath.Join(home, "Mod")
	writeWallpaperTestMod(t, source)
	layer := ui.WallpaperLayer{
		Name: "First", Center: [2]float64{0.3, 0.5}, Scale: 0.7,
		View:        ui.ViewerWallpaper{Path: source, Sequence: "Saved", Shots: []ui.WallpaperShot{{Seconds: 3}}},
		ModelBounds: [4]float64{-0.15, -0.4, 0.2, 0.4},
	}
	second := layer
	second.Name, second.Center, second.Hidden = "Second", [2]float64{0.7, 0.5}, true
	second.ModelBounds = [4]float64{}
	background := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	background.SetNRGBA(1, 1, color.NRGBA{R: 31, G: 61, B: 83, A: 255})
	preset := ui.WallpaperPreset{Name: "Portable", Scene: ui.WallpaperScene{
		Size: image.Pt(3840, 1080), Background: "image", Image: background,
		Layers: []ui.WallpaperLayer{layer, second},
	}}
	filename := filepath.Join(t.TempDir(), "portable.nhdwp")
	if err := host.ExportPreset(ctx, preset, filename); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(source, filepath.Join(home, "Moved Mod")); err != nil {
		t.Fatal(err)
	}
	other, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	receiver := newWallpaperHost("", &runtime{appData: other, tools: tools.New()})
	imported, err := receiver.ImportPreset(ctx, filename)
	if err != nil {
		t.Fatal(err)
	}
	got := imported.Scene
	if got.Size != preset.Scene.Size || got.Image.At(1, 1) != background.At(1, 1) || len(got.Layers) != 2 ||
		got.Layers[0].Asset != got.Layers[1].Asset || got.Layers[0].View.Shots[0].Seconds != 3 ||
		got.Layers[0].ModelBounds != layer.ModelBounds ||
		got.Layers[1].Center != second.Center || got.Layers[1].Scale != second.Scale || !got.Layers[1].Hidden {
		t.Fatalf("unexpected imported scene: %+v", got)
	}
	again, err := receiver.ImportPreset(ctx, filename)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID == imported.ID {
		t.Fatal("import replaced the same-named preset")
	}
	transport, err := receiver.rt.tools.LoadWallpaperScene(ctx, got.Layers[0].View.Scene)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := receiver.rt.tools.ReadModelViewerResource(ctx, transport.Meshes[0].GeometryURL); err != nil {
		t.Fatalf("reimport invalidated an open asset: %v", err)
	}
	_, _ = receiver.rt.tools.CleanupModelViewer(ctx, transport.MemorySessionID)

	legacy := filepath.Join(filepath.Dir(filename), "portable.nhdwallpaper")
	if err := os.Rename(filename, legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := receiver.ImportPreset(ctx, legacy); !errors.Is(err, ui.ErrWallpaperPresetExtension) {
		t.Fatalf("import with legacy extension: got %v, want an extension error", err)
	}
	if err := receiver.ExportPreset(ctx, imported, legacy); !errors.Is(err, ui.ErrWallpaperPresetExtension) {
		t.Fatalf("export with legacy extension: got %v, want an extension error", err)
	}

	corrupt := filepath.Join(t.TempDir(), "traversal.nhdwp")
	if err := wallpaperAtomicFile(corrupt, func(out *os.File) error {
		archive := zip.NewWriter(out)
		if _, err := archive.CreateHeader(&zip.FileHeader{Name: "../preset.json", Method: zip.Store}); err != nil {
			return err
		}
		return archive.Close()
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := receiver.ImportPreset(ctx, corrupt); err == nil {
		t.Fatal("import accepted an unsafe archive entry")
	}
	presets, err := receiver.Presets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(presets) != 2 ||
		!slices.ContainsFunc(presets, func(p ui.WallpaperPreset) bool { return p.ID == imported.ID }) {
		t.Fatalf("failed import altered the library: %+v", presets)
	}
}

func TestDeleteWallpaperPresetKeepsSharedAssets(t *testing.T) {
	ctx := t.Context()
	data, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host := newWallpaperHost("", &runtime{appData: data})
	background := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	background.SetNRGBA(0, 0, color.NRGBA{R: 61, A: 255})
	preset := ui.WallpaperPreset{Name: "Shared background", Scene: ui.WallpaperScene{
		Size: image.Pt(1920, 1080), Background: "image", Image: background,
	}}
	first, err := host.SavePreset(ctx, preset)
	if err != nil {
		t.Fatal(err)
	}
	second, err := host.SavePreset(ctx, preset)
	if err != nil {
		t.Fatal(err)
	}

	if err := host.DeletePreset(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	presets, err := host.Presets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(presets) != 1 || presets[0].ID != second.ID {
		t.Fatalf("presets after deleting %s = %+v, want only %s", first.ID, presets, second.ID)
	}
	surviving, err := host.OpenPreset(ctx, second.ID)
	if err != nil {
		t.Fatalf("open preset with shared background: %v", err)
	}
	if got := color.NRGBAModel.Convert(surviving.Scene.Image.At(0, 0)); got != background.NRGBAAt(0, 0) {
		t.Errorf("surviving preset background = %v, want %v", got, background.At(0, 0))
	}
}
