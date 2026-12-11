package ui

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/mod"
)

// Toggling renames the mod folder, and a new key would decode the same preview again and flash the card.
func TestModPreviewKeyKeepsToggledMods(t *testing.T) {
	key := func(folder, image, version string) string {
		return modPreviewKey(mod.ModInfo{Path: folder, PreviewVersion: version, Mtime: 1}, folder+`\`+image)
	}
	base := key(`D:\Mods\Group\Character`, "preview.png", "1:2")
	for _, folder := range []string{
		`D:\Mods\Group\DISABLED Character`,
		`D:\Mods\Group\DISABLED_Character`,
		`D:\Mods\DISABLED Group\DISABLED Character`,
	} {
		if got := key(folder, "preview.png", "1:2"); got != base {
			t.Errorf("key(%s) = %s, want %s", folder, got, base)
		}
	}

	// Mods keep variants in DISABLED folders of their own, and each holds a different image.
	if key(`D:\Mods\Character`, `Variant\preview.png`, "1:2") ==
		key(`D:\Mods\Character`, `DISABLED Variant\preview.png`, "1:2") {
		t.Error("the variants of one mod share a key")
	}
	// Without a preview version only the path tells a mod apart from its disabled sibling.
	if key(`D:\Mods\Character`, "preview.png", "") == key(`D:\Mods\DISABLED Character`, "preview.png", "") {
		t.Error("siblings without a preview version share a key")
	}
}

// Stepping to another preview must not blank the card, and the backdrop behind its toggle list, while the next
// image loads.
func TestModCardPreviewHoldsLastImageWhileNextLoads(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 64, 64))); err != nil {
		t.Fatal(err)
	}
	first, second := filepath.Join(root, "a.png"), filepath.Join(root, "b.png")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, data.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	at := func(preview string) mod.ModInfo {
		return mod.ModInfo{Path: root, Preview: &preview, PreviewVersion: "test"}
	}
	firstKey, secondKey := modPreviewKey(at(first), first), modPreviewKey(at(second), second)
	t.Cleanup(func() {
		fairy.Images.Forget(firstKey)
		fairy.Images.Forget(secondKey)
	})
	wait := func(what string, ready func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !ready() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(time.Millisecond)
		}
	}

	s := &Shell{App: &App{}}
	wait("first preview", func() bool { return s.modCardPreview(at(first)).ready() })

	started, proceed := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-proceed:
		default:
			close(proceed)
		}
	})
	fairy.Images.Sized(secondKey, modPreviewMaxWidth, modCardHeight, fairy.FitContain, func() ([]byte, error) {
		close(started)
		<-proceed
		return os.ReadFile(second)
	})
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("second preview read did not start")
	}
	if got := s.modCardPreview(at(second)); got.key != firstKey || got.image == nil || got.backdrop == nil {
		t.Fatalf("card while the next preview loads = %+v, want the first preview with its backdrop", got)
	}

	close(proceed)
	wait("second preview", func() bool {
		got := s.modCardPreview(at(second))
		return got.key == secondKey && got.ready()
	})
}

func TestSizedModPreviewRetriesRenamedFileWithThumbnail(t *testing.T) {
	t.Parallel()
	for _, pending := range []bool{false, true} {
		name := "failed read"
		if pending {
			name = "pending read"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			oldFolder := filepath.Join(root, "Character")
			newFolder := filepath.Join(root, "DISABLED Character")
			if err := os.Mkdir(oldFolder, 0o700); err != nil {
				t.Fatal(err)
			}
			var data bytes.Buffer
			if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 512, 512))); err != nil {
				t.Fatal(err)
			}
			oldPath := filepath.Join(oldFolder, "preview.png")
			newPath := filepath.Join(newFolder, "preview.png")
			if err := os.WriteFile(oldPath, data.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			key := "mod-preview-test:" + root
			t.Cleanup(func() { fairy.Images.Forget(key) })
			wait := func(what string, ready func() bool) {
				t.Helper()
				deadline := time.Now().Add(5 * time.Second)
				for !ready() {
					if time.Now().After(deadline) {
						t.Fatalf("timed out waiting for %s", what)
					}
					time.Sleep(time.Millisecond)
				}
			}
			s := &Shell{App: &App{}}
			var thumbnail *fairy.Image
			wait("thumbnail", func() bool {
				thumbnail = s.sizedModPreview(key, oldPath, 40, 40, fairy.FitContain)
				return thumbnail != nil
			})

			started, proceed := make(chan struct{}), make(chan struct{})
			t.Cleanup(func() {
				select {
				case <-proceed:
				default:
					close(proceed)
				}
			})
			fairy.Images.Sized(key, 512, 512, fairy.FitContain, func() ([]byte, error) {
				close(started)
				<-proceed
				return os.ReadFile(oldPath)
			})
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("large image read did not start")
			}
			if err := os.Rename(oldFolder, newFolder); err != nil {
				t.Fatal(err)
			}
			if pending {
				if got := s.sizedModPreview(key, newPath, 512, 512, fairy.FitContain); got != thumbnail {
					t.Fatal("pending read discarded the cached thumbnail")
				}
			}
			close(proceed)
			wait("old-path failure", func() bool {
				return fairy.Images.SizedErr(key, 512, 512, fairy.FitContain) != nil
			})

			wait("full-size image from renamed file", func() bool {
				img := s.sizedModPreview(key, newPath, 512, 512, fairy.FitContain)
				if img == nil {
					return false
				}
				width, height := img.Size()
				return width == 512 && height == 512
			})
			if err := fairy.Images.SizedErr(key, 512, 512, fairy.FitContain); err != nil {
				t.Fatalf("renamed preview still has a cached error: %v", err)
			}
		})
	}
}

func TestWallpaperFileRequestIsDroppedWhenLeavingEditor(t *testing.T) {
	for _, test := range []struct {
		name  string
		leave func(*Shell)
	}{
		{"other tool", func(s *Shell) { s.openTool("") }},
		{"window closed", (*Shell).Close},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := (&App{deps: Deps{Events: NewEvents()}}).NewShell()
			s.router = NewRouter(RouteTools)
			s.OpenWallpaperFile(`C:\Scenes\waiting.nhdwp`)
			test.leave(s)
			if pending := s.tools.wallpaper.pendingFile; pending != "" {
				t.Fatalf("leaving the editor kept a wallpaper open request for %q", pending)
			}
		})
	}
}

func TestWallpaperFileRequestWaitsForLayerBatch(t *testing.T) {
	s := (&App{deps: Deps{Events: NewEvents()}}).NewShell()
	s.router = NewRouter(RouteTools)
	s.OpenWallpaperFile(`C:\Scenes\waiting.nhdwp`)
	p := &s.tools.wallpaper
	p.preset.Name = "Draft"
	p.layerBatch = &wallpaperLayerBatch{}
	p.openPendingFile(s)
	if p.pendingFile == "" || s.confirms.len() != 0 {
		t.Fatal("requested a draft discard before the layer batch finished")
	}

	p.layerBatch = nil
	p.openPendingFile(s)
	if s.confirms.len() != 1 {
		t.Fatal("the pending file did not ask to replace the draft after the batch")
	}
	other := s.confirms.enqueue(Confirmation{})
	s.Close()
	if s.confirms.len() != 1 || s.confirms.items[0].id != other {
		t.Fatal("closing the editor did not remove just the file-open confirmation")
	}
}

func TestWallpaperModPickKeepsSelectionAcrossFolders(t *testing.T) {
	s := &Shell{App: &App{}, router: NewRouter(RouteTools)}
	s.openTool(toolWallpaper)
	s.router.Record(s.location())
	p := &s.tools.wallpaper
	p.preset.Name = "Draft"
	p.preset.Scene.Layers = make([]WallpaperLayer, maxWallpaperLayers-2)
	p.pickingMod = true
	s.navigate(RouteMod)

	first := mod.ModInfo{Path: `C:\Mods\First\DISABLED Cape`, Name: "Cape"}
	second := mod.ModInfo{Path: `C:\Mods\Second\Hat`, Name: "Hat"}
	s.mods.group = &mod.FolderGroup{Path: `C:\Mods\First`}
	s.mods.mergeMode = true
	s.mods.mergeSelected = map[string]bool{}
	s.clickMod(first)
	if s.mods.mergeSelected[first.Path] {
		t.Fatal("wallpaper selection also changed the merge selection")
	}

	s.selectGroup(nil)
	s.clickMod(second)
	s.clickMod(mod.ModInfo{Path: `C:\Mods\Second\Coat`, Name: "Coat"})
	if !slices.Equal(p.pickedMods, []string{first.Path, second.Path}) {
		t.Fatalf(
			"selected mods = %v, want %s and %s in order within the layer limit",
			p.pickedMods,
			first.Path,
			second.Path,
		)
	}

	p.togglePickedMod(first.Path)
	if !slices.Equal(p.pickedMods, []string{second.Path}) {
		t.Fatalf("selected mods after removing the first choice = %v, want only %s", p.pickedMods, second.Path)
	}
	s.finishWallpaperModPick(false)
	if s.router.Current() != RouteTools || s.tools.active != toolWallpaper || p.preset.Name != "Draft" ||
		p.pickingMod || len(p.pickedMods) != 0 || p.editor != nil || len(p.preset.Scene.Layers) != maxWallpaperLayers-2 {
		t.Fatal("cancel did not return to the existing wallpaper draft")
	}
}

func TestWallpaperModReplaceSingleSelection(t *testing.T) {
	s := &Shell{App: &App{}, router: NewRouter(RouteTools)}
	s.openTool(toolWallpaper)
	s.router.Record(s.location())
	p := &s.tools.wallpaper
	p.preset.Name = "Full"
	p.preset.Scene.Layers = make([]WallpaperLayer, maxWallpaperLayers)
	p.openModSource(true, 3)
	p.modSourceOpen = false
	p.pickingMod = true
	s.navigate(RouteMod)
	// Leaving RouteTools for RouteMod runs leaveWallpaper on the next View frame.
	s.leaveWallpaper()

	first := mod.ModInfo{Path: `C:\Mods\First\SkinA`, Name: "SkinA"}
	second := mod.ModInfo{Path: `C:\Mods\Second\SkinB`, Name: "SkinB"}
	s.clickMod(first)
	if !slices.Equal(p.pickedMods, []string{first.Path}) {
		t.Fatalf("selected mod = %v, want [%s]", p.pickedMods, first.Path)
	}
	s.clickMod(second)
	if !slices.Equal(p.pickedMods, []string{second.Path}) {
		t.Fatalf("selecting a second mod in replace mode = %v, want [%s]", p.pickedMods, second.Path)
	}
	s.clickMod(second)
	if len(p.pickedMods) != 0 {
		t.Fatalf("toggling selected mod off = %v, want empty", p.pickedMods)
	}

	s.clickMod(second)
	s.finishWallpaperModPick(true)
	if s.router.Current() != RouteTools || s.tools.active != toolWallpaper {
		t.Fatal("confirm did not return to live wallpaper")
	}
	if p.layerBatch == nil || !p.layerBatch.replace || p.layerBatch.replaceIndex != 3 ||
		!slices.Equal(p.layerBatch.paths, []string{second.Path}) {
		t.Fatalf("confirm started wrong layer batch: %+v", p.layerBatch)
	}
	p.closeEditor()
	if p.pickingMod || p.replacingLayer || p.replaceIndex != 0 || len(p.pickedMods) != 0 ||
		len(p.preset.Scene.Layers) != maxWallpaperLayers {
		t.Fatal("confirm did not reset picker state cleanly")
	}
}
