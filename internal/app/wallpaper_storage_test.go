package app

import (
	"os"
	"path/filepath"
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
