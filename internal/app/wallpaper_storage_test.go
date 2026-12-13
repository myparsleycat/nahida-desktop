package app

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/mod/character"
	"nahida.live/desktop/internal/tools"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
	"nahida.live/desktop/internal/ui"
)

func TestOpenWallpaperPresetFileReusesSavedPreset(t *testing.T) {
	ctx := t.Context()
	data, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host := newWallpaperHost("", &runtime{appData: data})
	filename := filepath.Join(t.TempDir(), "공유 씬.nhdwp")
	source := ui.WallpaperPreset{Name: "Shared", Scene: ui.WallpaperScene{
		Size: image.Pt(1280, 720), Background: "image", Image: image.NewNRGBA(image.Rect(0, 0, 2, 2)),
	}}
	if err := host.ExportPreset(ctx, source, filename); err != nil {
		t.Fatal(err)
	}
	opened, err := host.OpenPresetFile(ctx, filename)
	if err != nil {
		t.Fatal(err)
	}
	assetDir, err := host.assetsDir()
	if err != nil {
		t.Fatal(err)
	}
	discardedBackground := filepath.Join(assetDir, opened.Scene.ImageAsset)
	if err := os.Remove(discardedBackground); err != nil {
		t.Fatal(err)
	}
	restored, err := host.OpenPresetFile(ctx, filename)
	if err != nil {
		t.Fatal(err)
	}
	if restored.ID != opened.ID || restored.Scene.Image == nil {
		t.Fatalf("reopening did not repair a missing background in the saved preset: %+v", restored)
	}

	opened.Name = "Edited"
	opened.Scene.Background = ""
	if _, err := host.SavePreset(ctx, opened); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(discardedBackground); err != nil {
		t.Fatal(err)
	}

	host = newWallpaperHost("", &runtime{appData: data})
	reopened, err := host.OpenPresetFile(ctx, filename)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.ID != opened.ID || reopened.Name != opened.Name {
		t.Fatalf("reopened %q (%s), want %q (%s)", reopened.Name, reopened.ID, opened.Name, opened.ID)
	}
	if _, err := os.Stat(discardedBackground); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("reopening restored a discarded background, stat error = %v", err)
	}
	presets, err := host.Presets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(presets) != 1 {
		t.Fatalf("reopening created a duplicate: %+v", presets)
	}

	source.Scene.Size = image.Pt(1920, 1080)
	if err := host.ExportPreset(ctx, source, filename); err != nil {
		t.Fatal(err)
	}
	updated, err := host.OpenPresetFile(ctx, filename)
	if err != nil {
		t.Fatal(err)
	}
	if updated.ID == opened.ID || updated.Scene.Size != source.Scene.Size {
		t.Fatalf("updated file opened the old preset: %+v", updated)
	}
}

func TestWallpaperBundlePreservesArchivedMotion(t *testing.T) {
	ctx := t.Context()
	data, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host := newWallpaperHost("", &runtime{appData: data, tools: tools.New()})
	source := filepath.Join(t.TempDir(), "Mod")
	writeWallpaperTestMod(t, source)
	preset, err := host.SavePreset(ctx, ui.WallpaperPreset{Name: "Archived motion", Scene: ui.WallpaperScene{
		Size: image.Pt(1280, 720), Layers: []ui.WallpaperLayer{{
			Name: "Alice", Scale: 1, View: ui.ViewerWallpaper{Path: source},
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	dir := preset.Scene.Layers[0].View.AssetDir
	modelName := preset.Scene.Layers[0].Asset
	model, err := os.ReadFile(filepath.Join(dir, modelName))
	if err != nil {
		t.Fatal(err)
	}
	pack := func(document []byte) []byte {
		for len(document)%4 != 0 {
			document = append(document, ' ')
		}
		var compressed bytes.Buffer
		gzipWriter := gzip.NewWriter(&compressed)
		header := [5]uint32{0x46546c67, 2, uint32(20 + len(document) + 8 + 64), uint32(len(document)), 0x4e4f534a}
		bin := [16]float32{0: 1, 5: 1, 10: 1, 15: 1}
		if err := binary.Write(gzipWriter, binary.LittleEndian, header); err != nil {
			t.Fatal(err)
		}
		if _, err := gzipWriter.Write(document); err != nil {
			t.Fatal(err)
		}
		if err := binary.Write(gzipWriter, binary.LittleEndian, [2]uint32{64, 0x004e4942}); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(binary.Write(gzipWriter, binary.LittleEndian, bin), gzipWriter.Close()); err != nil {
			t.Fatal(err)
		}
		return compressed.Bytes()
	}
	motionData := pack([]byte(`{
		"extras":{"format":2,"game":"zzmi","character":"alice","fps":30},
		"nodes":[{"name":"root","children":[1]},{"name":"hand","translation":[1,0,0]}],
		"skins":[{"joints":[0],"inverseBindMatrices":0}],
		"animations":[{"name":"Archived clip","samplers":[{"output":1}],
			"channels":[{"sampler":0,"target":{"node":1,"path":"translation"}}]}],
		"accessors":[{"bufferView":0,"componentType":5126,"count":1,"type":"MAT4"},
			{"bufferView":0,"componentType":5126,"count":5,"type":"VEC3"}],
		"bufferViews":[{"byteLength":64}]
	}`))
	props := pack([]byte(`{
		"extras":{"format":3,"game":"zzmi","character":"alice","fps":30},
		"nodes":[{"name":"prop_cup","mesh":0,"skin":0,"scale":[0,0,0],"translation":[0,2,0],
			"children":[1],"extras":{"attach":"hand","moves":{"Archived clip":{"from":0,"to":0.05}}}},
			{"mesh":0,"skin":0,"translation":[0,3,0]}],
		"skins":[{"joints":[0]}],
		"materials":[{"extras":{"effect":{"additive":true}}}],
		"meshes":[{"primitives":[
			{"attributes":{"POSITION":0,"JOINTS_0":1,"WEIGHTS_0":2},"indices":3},
			{"attributes":{"POSITION":0,"JOINTS_0":1,"WEIGHTS_0":2},"indices":3,"material":0}]}],
		"accessors":[{"bufferView":0,"componentType":5126,"count":1,"type":"VEC3"},
			{"bufferView":0,"byteOffset":4,"componentType":5126,"count":1,"type":"VEC4"},
			{"bufferView":0,"componentType":5126,"count":1,"type":"VEC4"},
			{"bufferView":0,"byteOffset":4,"componentType":5126,"count":3,"type":"SCALAR"}],
		"bufferViews":[{"byteLength":64}]
	}`))
	motionName := fmt.Sprintf("%x.asset", sha256.Sum256(motionData))
	propName := fmt.Sprintf("%x.asset", sha256.Sum256(props))
	t.Run("empty legacy assets can be frozen", func(t *testing.T) {
		scene := preset.Scene
		scene.Version = 0
		scene.Layers = slices.Clone(scene.Layers)
		if err := json.Unmarshal([]byte(`{"assets":[]}`), &scene.Layers[0].View); err != nil {
			t.Fatal(err)
		}
		if _, err := host.freezeScene(t.Context(), scene); err != nil {
			t.Fatal(err)
		}
	})
	legacy := preset.Scene
	legacy.Layers = slices.Clone(legacy.Layers)
	legacy.Version = 0
	legacy.Layers[0].View = ui.ViewerWallpaper{
		Character: &mod.CharacterAssignment{Game: "ZZMI", ID: "alice"}, LegacyAssets: []string{motionName, propName},
		Appearance: &ui.WallpaperAppearance{},
	}
	writeLegacyBundle := func(t *testing.T, scene ui.WallpaperScene) string {
		t.Helper()
		manifest, err := json.Marshal(wallpaperBundle{Version: 1, Name: preset.Name, Scene: scene})
		if err != nil {
			t.Fatal(err)
		}
		filename := filepath.Join(t.TempDir(), "motion.nhdwp")
		if err := wallpaperAtomicFile(filename, func(out *os.File) error {
			archive := zip.NewWriter(out)
			for name, contents := range map[string][]byte{
				"preset.json": manifest, modelName: model, motionName: motionData, propName: props,
			} {
				entry, err := archive.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
				if err != nil {
					return err
				}
				if _, err := entry.Write(contents); err != nil {
					return err
				}
			}
			return archive.Close()
		}); err != nil {
			t.Fatal(err)
		}
		return filename
	}
	v1 := writeLegacyBundle(t, legacy)
	t.Run("legacy manifest rejects character assets before extraction", func(t *testing.T) {
		scene := legacy
		scene.Layers = slices.Clone(legacy.Layers)
		scene.Layers[0].View.CharacterAssets = modelviewer.WallpaperCharacterAssets{{ID: "alice", Motion: motionName}}
		filename := writeLegacyBundle(t, scene)
		data, err := appdata.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		receiver := newWallpaperHost("", &runtime{appData: data, tools: tools.New()})
		if _, err := receiver.ImportPreset(t.Context(), filename); err == nil {
			t.Fatal("imported a legacy manifest with character assets")
		}
		dir, err := receiver.assetsDir()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, motionName)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("legacy manifest wrote a character asset: %v", err)
		}
	})
	imported, err := host.ImportPreset(ctx, v1)
	if err != nil {
		t.Fatal(err)
	}
	imported.Scene.Layers[0].View.PropsOff = true
	v2 := filepath.Join(t.TempDir(), "portable.nhdwp")
	if err := host.ExportPreset(ctx, imported, v2); err != nil {
		t.Fatal(err)
	}
	other, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	receiver := newWallpaperHost("", &runtime{appData: other, tools: tools.New()})
	portable, err := receiver.ImportPreset(ctx, v2)
	if err != nil {
		t.Fatal(err)
	}
	portable, err = receiver.OpenPreset(ctx, portable.ID)
	if err != nil {
		t.Fatal(err)
	}
	view := portable.Scene.Layers[0].View
	if !view.PropsOff || view.EffectsOff {
		t.Fatal("the imported preset did not keep effects visible and props hidden")
	}
	changes := view.CharacterAssetUpdates()
	if len(changes) != 1 || changes[0].Motion == "" || changes[0].Motion == motionName {
		t.Fatalf("expected an update for the archived motion, got %+v", changes)
	}
	playback := modelviewer.WithWallpaperCharacterFiles(ctx, view.AssetDir, view.Character.Game, view.CharacterAssets)
	motion, err := receiver.rt.tools.LoadCharacterMotion(playback, "ZZMI", "alice", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(motion.Clips) != 1 || motion.Clips[0].Name != "Archived clip" {
		t.Fatalf("expected the archived motion on the receiving host, got %+v", motion.Clips)
	}
	pose := motion.NewPose()
	bones := make([][12]float32, motion.BoneCount())
	if err := pose.Evaluate(0, 0, bones); err != nil {
		t.Fatal(err)
	}
	parts := motion.Props.Parts
	for i, part := range parts {
		bone := bones[part.Nodes[0]]
		x := bone[0]*part.Positions[0] + bone[3]
		y := bone[5]*part.Positions[1] + bone[7]
		if x != -2 || y != 2 {
			t.Errorf("archived prop part %d at (%v, %v), want (-2, 2) on the mirrored hand", i, x, y)
		}
	}
	if len(parts) != 4 || parts[0].Effect != nil || parts[1].Effect == nil || !parts[1].Effect.Additive {
		t.Fatal("expected separate solid and additive parts on both meshes")
	}
	if err := pose.Evaluate(0, 4, bones); err != nil {
		t.Fatal(err)
	}
	for _, part := range parts {
		if bones[part.PropRoot] != [12]float32{} || bones[part.Nodes[0]] != [12]float32{} {
			t.Fatal("archived prop remained visible past its window")
		}
	}
}

func TestWallpaperCharacterUpdateUsesCurrentFormOrder(t *testing.T) {
	const game, id = "ZZMI", "sunbringer"
	entry, _ := character.Lookup(game, id)
	want := make(modelviewer.WallpaperCharacterAssets, 0, len(entry.Forms))
	for _, form := range entry.Forms {
		asset := modelviewer.CurrentWallpaperCharacterAsset(game, form)
		asset.Motion = ""
		want = append(want, asset)
	}
	archived := slices.Clone(want)
	slices.Reverse(archived)
	archived = append(modelviewer.WallpaperCharacterAssets{{ID: id}}, archived...)

	data, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host := newWallpaperHost("", &runtime{appData: data, tools: tools.New()})
	dir, err := host.assetsDir()
	if err != nil {
		t.Fatal(err)
	}
	scene := ui.WallpaperScene{Layers: []ui.WallpaperLayer{{View: ui.ViewerWallpaper{
		AssetDir: dir, Character: &mod.CharacterAssignment{Game: game, ID: id},
		CharacterAssets: archived, MotionOff: true,
	}}}}
	updated, err := host.UpdateCharacterAssets(t.Context(), scene, func(int) {})
	if err != nil {
		t.Fatal(err)
	}
	got := updated.Scene.Layers[0].View.CharacterAssets
	if !slices.EqualFunc(got, want, func(a, b modelviewer.WallpaperCharacterAsset) bool {
		return a.ID == b.ID && a.Original == b.Original
	}) {
		t.Fatalf("updated forms = %+v, want %+v", got, want)
	}
}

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
	t.Run("converted scene", func(t *testing.T) {
		var layout ui.WallpaperScene
		err := json.Unmarshal([]byte(`{
			"sceneCamera":{"target":[0,1,0],"distance":4,"radius":1},
			"sceneCameraShots":[{"camera":{"target":[0,1,-1],"distance":5,"radius":1},"seconds":2}]
		}`), &layout)
		if err != nil {
			t.Fatal(err)
		}
		converted := imported
		converted.Scene.Camera, converted.Scene.CameraShots = layout.Camera, layout.CameraShots
		converted.Scene.Layers = slices.Clone(imported.Scene.Layers)
		converted.Scene.Layers[0].Position = [3]float64{1, 2, -3}
		converted.Scene.Layers[0].Rotation = [3]float64{0, 90, 0}
		saved, err := receiver.SavePreset(ctx, converted)
		if err != nil {
			t.Fatal(err)
		}
		opened, err := receiver.OpenPreset(ctx, saved.ID)
		if err != nil {
			t.Fatal(err)
		}
		if opened.Scene.NeedsConversion() || opened.Scene.Version != wallpaper3DSceneVersion ||
			*opened.Scene.Camera != *layout.Camera || !slices.Equal(opened.Scene.CameraShots, layout.CameraShots) ||
			opened.Scene.Layers[0].Position != converted.Scene.Layers[0].Position ||
			opened.Scene.Layers[0].Rotation != converted.Scene.Layers[0].Rotation {
			t.Fatalf("saved 3D layout did not round trip: %+v", opened.Scene)
		}
		exported := filepath.Join(t.TempDir(), "converted.nhdwp")
		if err := receiver.ExportPreset(ctx, opened, exported); err != nil {
			t.Fatal(err)
		}
		reimported, err := host.ImportPreset(ctx, exported)
		if err != nil {
			t.Fatal(err)
		}
		if reimported.Scene.Version != wallpaper3DSceneVersion || reimported.Scene.NeedsConversion() ||
			reimported.Scene.Layers[0].Position != converted.Scene.Layers[0].Position {
			t.Fatalf("3D layout was lost during bundle transfer: %+v", reimported.Scene)
		}
	})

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

func TestWallpaperRestoreKeepsLegacyAssignmentsAvailableForConversion(t *testing.T) {
	data, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host := newWallpaperHost("", &runtime{appData: data})
	filename, err := host.assignmentsPath()
	if err != nil {
		t.Fatal(err)
	}
	scene := ui.WallpaperScene{Size: image.Pt(1280, 720), Background: "color", Color: 0x223344}
	assignments := []wallpaperAssignment{{Scene: scene}}
	if err := host.recoverLegacyWallpaperPresets(t.Context(), filename, assignments); err != nil {
		t.Fatal(err)
	}
	presets, err := host.Presets(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(presets) != 1 || !presets[0].Scene.NeedsConversion() || presets[0].ID != assignments[0].Preset {
		t.Fatalf("legacy assignment was not made available in the preset list: %+v", presets)
	}
	var restored []wallpaperAssignment
	if err := readWallpaperJSON(filename, &restored); err != nil {
		t.Fatal(err)
	}
	if len(restored) != 1 || restored[0].Preset != presets[0].ID || restored[0].Scene.Color != scene.Color {
		t.Fatalf("legacy assignment changed when recorded for conversion: %+v", restored)
	}
	host.Apply(scene, ui.WallpaperTarget{}, func(err error) {
		if !errors.Is(err, ui.ErrWallpaperConversionRequired) {
			t.Errorf("applying legacy scene returned %v, want conversion required", err)
		}
	})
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

func TestFreezeSceneCollectsCharacterAssetsAfterLayerReplacement(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	data, err := appdata.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	host := newWallpaperHost("", &runtime{appData: data, tools: tools.New()})
	dir, err := host.assetsDir()
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(home, "ReplacementMod")
	writeWallpaperTestMod(t, source)

	var pngData bytes.Buffer
	if err := png.Encode(&pngData, image.NewNRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	texName := fmt.Sprintf("%x.asset", sha256.Sum256(pngData.Bytes()))
	if err := storeWallpaperResource(ctx, filepath.Join(dir, texName), pngData.Bytes()); err != nil {
		t.Fatal(err)
	}

	scene := ui.WallpaperScene{
		Size: image.Pt(1280, 720),
		Layers: []ui.WallpaperLayer{{
			Name:   "Replaced",
			Center: [2]float64{0.5, 0.5},
			Scale:  1,
			View: ui.ViewerWallpaper{
				Path:       source,
				AssetDir:   dir,
				MotionOff:  true,
				Character:  &mod.CharacterAssignment{Game: "GIMI", ID: "amber"},
				Appearance: &ui.WallpaperAppearance{Original: false, Textures: [5]string{texName}},
			},
		}},
	}
	frozen, err := host.freezeScene(ctx, scene)
	if err != nil {
		t.Fatalf("freezeScene after layer replacement: %v", err)
	}
	got := frozen.Layers[0]
	if got.Asset == "" || len(got.View.CharacterAssets) != 1 || got.View.CharacterAssets[0].ID != "amber" {
		t.Fatalf("frozen layer did not collect replacement character assets: %+v", got)
	}
	if got.View.Appearance == nil || got.View.Appearance.Textures[0] != texName {
		t.Fatalf("frozen layer lost archived toon texture: %+v", got.View.Appearance)
	}
}
