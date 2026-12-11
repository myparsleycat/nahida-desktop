package mod

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeModFile(t *testing.T, root, relative, content string) string {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWalkModCollectsSizeMtimeIniAndPreviewInOnePass(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	group := filepath.Join(root, "CharF")
	modPath := filepath.Join(group, "Costume")
	preview := writeModFile(t, modPath, "preview.png", "image")
	writeModFile(t, modPath, "mod.ini", "[KeyToggle]\nkey = F1\n$swap = 0, 1\n")
	writeModFile(t, modPath, "nested/buffer.buf", "xxxxx")

	walked := walkMod(group, modPath, filepath.Base(modPath))
	if walked == nil || walked.info == nil {
		t.Fatal("walkMod returned nil")
	}
	if walked.info.Size == 0 || walked.info.Mtime == 0 {
		t.Fatalf("size/mtime not collected: %#v", walked.info)
	}
	if walked.info.Preview == nil || *walked.info.Preview != preview {
		t.Fatalf("preview = %v, want %q", walked.info.Preview, preview)
	}
	if len(walked.iniPaths) != 1 || filepath.Base(walked.iniPaths[0]) != "mod.ini" {
		t.Fatalf("ini paths = %#v", walked.iniPaths)
	}

	info := scanMod(group, modPath)
	if info == nil || len(info.Inis) != 1 || !info.Inis[0].HasToggleKey {
		t.Fatalf("scanMod inis = %#v", info)
	}
}

func TestWalkModPreviewVersionDistinguishesFilesAcrossRenames(t *testing.T) {
	t.Parallel()
	group := t.TempDir()
	modPath := filepath.Join(group, "Character")
	siblingPath := filepath.Join(group, "DISABLED Character")
	stamp := time.Unix(1700000000, 0)
	for folder, content := range map[string]string{modPath: "first", siblingPath: "other"} {
		preview := writeModFile(t, folder, "preview.bmp", content)
		if err := os.Chtimes(preview, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	first := scanMod(group, modPath)
	sibling := scanMod(group, siblingPath)
	if first == nil || sibling == nil || first.PreviewVersion == "" || sibling.PreviewVersion == "" {
		t.Fatalf("missing preview versions: %#v, %#v", first, sibling)
	}
	if first.PreviewVersion == sibling.PreviewVersion {
		t.Fatal("different preview files with the same size and mtime share a version")
	}

	renamedPath := filepath.Join(group, "DISABLED_Character")
	if err := os.Rename(modPath, renamedPath); err != nil {
		t.Fatal(err)
	}
	writeModFile(t, renamedPath, "mod.ini", "[Constants]\n")
	renamed := scanMod(group, renamedPath)
	if renamed == nil || renamed.PreviewVersion != first.PreviewVersion {
		t.Fatalf("renaming or changing another file invalidated the preview: %#v", renamed)
	}
	preview := filepath.Join(renamedPath, "preview.bmp")
	if err := os.Chtimes(preview, stamp, stamp.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	changed := scanMod(group, renamedPath)
	if changed == nil || changed.PreviewVersion == first.PreviewVersion {
		t.Fatal("changing the preview mtime kept its version")
	}
}

func TestFolderPreviewVersionChangesWhenReplacedAtSamePath(t *testing.T) {
	t.Parallel()
	service, root := newTestMod(t, testSettings{})
	game := filepath.Join(root, "Mods")
	folder := filepath.Join(game, "Character")
	preview := writeModFile(t, folder, "preview.png", "original")
	source := writeModFile(t, root, "replacement.png", "updated!")
	if err := service.AddGame(t.Context(), "Fixture", game, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	stamp := time.Unix(1700000000, 0)
	if err := os.Chtimes(preview, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	before := listGroups(game, false)[0].PreviewVersion
	if path, err := service.PastePreview(t.Context(), folder, source, "path", &preview); err != nil || path != preview {
		t.Fatalf("replace preview = %q, %v", path, err)
	}
	if err := os.Chtimes(preview, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if after := listGroups(game, false)[0].PreviewVersion; before == "" || after == "" || after == before {
		t.Fatalf("preview versions before and after replacing the file = %q, %q", before, after)
	}
}

func TestWalkModSignatureTracksFileRenamesWithUnchangedMetadata(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	group := filepath.Join(root, "Char")
	modPath := filepath.Join(group, "Mod")
	writeModFile(t, modPath, "mod.ini", "[Constants]\n")
	buffer := writeModFile(t, modPath, "body.buf", "xxxxx")

	first := walkMod(group, modPath, filepath.Base(modPath))
	again := walkMod(group, modPath, filepath.Base(modPath))
	if first == nil || first.info.Signature == "" || again.info.Signature != first.info.Signature {
		t.Fatalf("signature is not stable: %#v, %#v", first, again)
	}

	if err := os.Rename(buffer, filepath.Join(modPath, "head.buf")); err != nil {
		t.Fatal(err)
	}
	renamed := walkMod(group, modPath, filepath.Base(modPath))
	if renamed.info.Size != first.info.Size || renamed.info.Mtime != first.info.Mtime {
		t.Fatalf("rename changed size or mtime: %#v -> %#v", first.info, renamed.info)
	}
	if renamed.info.Signature == first.info.Signature {
		t.Fatal("signature did not change after a file rename")
	}
}

func TestOrdinaryScannerExcludesOGGWhileNTEPreviewFinderAcceptsIt(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	group := filepath.Join(root, "Group")
	modPath := filepath.Join(group, "Mod")
	ogg := writeModFile(t, modPath, "preview.ogg", "audio")
	writeModFile(t, modPath, "mod.ini", "[Constants]\n")
	walked := walkMod(group, modPath, filepath.Base(modPath))
	if walked == nil || walked.info == nil {
		t.Fatal("ordinary scanner returned nil")
	}
	if walked.info.Preview != nil {
		t.Fatalf("ordinary scanner preview = %q, want nil", *walked.info.Preview)
	}
	previewEqual(t, findPreview(modPath, false), ogg)
}

func TestScanGroupScansModsInParallel(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, name := range []string{"Mod B", "Mod A", "DISABLED Mod C", "DISABLED_mod b"} {
		writeModFile(t, root, filepath.Join(name, "mod.ini"), "[KeyToggle]\nkey = F1\n$swap = 0, 1\n")
		writeModFile(t, root, filepath.Join(name, "preview.png"), "image")
	}
	if err := os.MkdirAll(filepath.Join(root, "Empty"), 0o755); err != nil {
		t.Fatal(err)
	}

	group := scanGroup(root)
	if group.ModCount != 4 || group.EnabledModCount != 2 {
		t.Fatalf("counts = %+v", group)
	}
	for _, info := range group.Mods {
		if info.Preview == nil || len(info.Inis) != 1 {
			t.Fatalf("mod missing preview/ini: %#v", info)
		}
	}

	// The DISABLED prefix is left out of the name unless a sibling folder has the same name without it, and the
	// enabled state still comes from the folder name on disk.
	want := map[string]struct {
		name    string
		enabled bool
	}{
		"Mod A":          {"Mod A", true},
		"Mod B":          {"Mod B", true},
		"DISABLED Mod C": {"Mod C", false},
		"DISABLED_mod b": {"DISABLED_mod b", false},
	}
	for _, info := range group.Mods {
		expected := want[filepath.Base(info.Path)]
		if info.Name != expected.name || info.IsEnabled != expected.enabled {
			t.Fatalf("mod %q = {%q, %v}, want %+v", filepath.Base(info.Path), info.Name, info.IsEnabled, expected)
		}
	}
	for _, listed := range listGroups(root, false) {
		expected, ok := want[filepath.Base(listed.Path)]
		if ok && (listed.Name != expected.name || listed.IsEnabled != expected.enabled) {
			t.Fatalf(
				"group %q = {%q, %v}, want %+v",
				filepath.Base(listed.Path),
				listed.Name,
				listed.IsEnabled,
				expected,
			)
		}
	}
}

func TestScannerRequiresContentBeyondFolderMetadata(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		files    []string
		wantMods int
		disabled bool
	}{
		{name: "empty folder"},
		{name: "metadata only", files: []string{"nhd.json"}},
		{name: "nested metadata only", files: []string{"nested/nhd.json"}},
		{name: "mixed case metadata only", files: []string{"NhD.JsOn"}},
		{name: "ini content", files: []string{"nhd.json", "mod.ini"}, wantMods: 1},
		{name: "buffer content", files: []string{"nhd.json", "nested/buffer.buf"}, wantMods: 1},
		{name: "other json content", files: []string{"manifest.json"}, wantMods: 1},
		{name: "disabled content", files: []string{"nhd.json", "mod.ini"}, wantMods: 1, disabled: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			name := "Costume"
			if test.disabled {
				name = "DISABLED " + name
			}
			modPath := filepath.Join(root, name)
			if err := os.MkdirAll(modPath, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, file := range test.files {
				writeModFile(t, modPath, file, "{}")
			}

			wantEnabled := test.wantMods
			if test.disabled {
				wantEnabled = 0
			}
			count, enabled := countChildMods(root)
			if count != test.wantMods || enabled != wantEnabled {
				t.Errorf("counts = %d/%d, want %d/%d", count, enabled, test.wantMods, wantEnabled)
			}
			for _, scan := range []func(string, ...func(error)) FolderGroup{scanGroup, scanGroupLight} {
				group := scan(root)
				if len(group.Mods) != test.wantMods || group.ModCount != test.wantMods ||
					group.EnabledModCount != wantEnabled {
					t.Errorf("scan = %#v, want %d/%d", group, test.wantMods, wantEnabled)
				}
			}
		})
	}
}

func TestScannerAndNteUseTheirSeparateElectronCollations(t *testing.T) {
	t.Parallel()

	ordinaryRoot := filepath.Join(t.TempDir(), "ordinary")
	for _, name := range []string{"Mod10", "Mod2"} {
		writeModFile(t, ordinaryRoot, filepath.Join(name, "mod.ini"), "[Constants]\n")
	}
	ordinary := scanGroup(ordinaryRoot)
	if len(ordinary.Mods) != 2 || ordinary.Mods[0].Name != "Mod2" || ordinary.Mods[1].Name != "Mod10" {
		t.Fatalf("ordinary scanner order = %#v, want natural Mod2, Mod10", modNames(ordinary))
	}

	nteRoot := filepath.Join(t.TempDir(), "nte")
	nteGroup := filepath.Join(nteRoot, "Character", "Group")
	for _, name := range []string{"Mod10", "Mod2"} {
		writePak(t, filepath.Join(nteGroup, name), "mod.pak")
	}
	nte := nteScanGroup(testNteRoots(nteRoot), nteGroup, false)
	if len(nte.Mods) != 2 || nte.Mods[0].Name != "Mod10" || nte.Mods[1].Name != "Mod2" {
		t.Fatalf("NTE order = %#v, want locale Mod10, Mod2", modNames(nte))
	}
}

func TestGetModsLightDefersIniParse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, root := newTestMod(t, testSettings{preview: true})
	modsRoot := filepath.Join(root, "mods")
	group := filepath.Join(modsRoot, "CharF")
	modPath := filepath.Join(group, "Costume")
	preview := writeModFile(t, modPath, "preview.png", "image")
	writeModFile(t, modPath, "mod.ini", "[KeyToggle]\nkey = F1\n$swap = 0, 1\n")
	if err := service.AddGame(ctx, "Game", modsRoot, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	light, err := service.GetModsLight(ctx, group)
	if err != nil {
		t.Fatal(err)
	}
	if light.ModCount != 1 || !light.Mods[0].IsEnabled || len(light.Mods[0].Inis) != 0 {
		t.Fatalf("light = %#v", light)
	}
	if light.Mods[0].Preview == nil || *light.Mods[0].Preview != preview {
		t.Fatalf("light preview = %v, want %q", light.Mods[0].Preview, preview)
	}
	if light.Mods[0].Size != 0 || light.Mods[0].Mtime != 0 {
		t.Fatalf("light should omit size/mtime: %#v", light.Mods[0])
	}

	full, err := service.GetMods(ctx, group)
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Mods[0].Inis) != 1 || !full.Mods[0].Inis[0].HasToggleKey {
		t.Fatalf("full inis = %#v", full.Mods[0].Inis)
	}
	if full.Mods[0].Size == 0 {
		t.Fatal("full scan missing size")
	}
	// The UI keys preview images by this version, so a mismatch decodes every preview again after the light
	// listing.
	if light.Mods[0].PreviewVersion == "" || light.Mods[0].PreviewVersion != full.Mods[0].PreviewVersion {
		t.Fatalf("preview version light = %q, full = %q", light.Mods[0].PreviewVersion, full.Mods[0].PreviewVersion)
	}
}

func TestGetModsReparsesIniPathsWithoutScanCache(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, root := newTestMod(t, testSettings{preview: true})
	modsRoot := filepath.Join(root, "mods")
	group := filepath.Join(modsRoot, "CharF")
	modPath := filepath.Join(group, "Costume")
	iniPath := writeModFile(t, modPath, "CC.ini", "[KeyToggle]\nkey = F1\n$swap = 0, 1\n")
	faceDir := filepath.Join(modPath, "DD_face")
	faceINI := writeModFile(t, faceDir, "face.ini", "[KeyToggle]\nkey = F3\n$swap = 0\n")
	if err := service.AddGame(ctx, "Game", modsRoot, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	first, err := service.GetMods(ctx, group)
	if err != nil {
		t.Fatal(err)
	}
	if cached, err := service.client.ModScanCache.Get(ctx, first.Mods[0].Path); err != nil || cached != nil {
		t.Fatalf("first scan should not write cache: %+v %v", cached, err)
	}
	if len(first.Mods[0].Inis) != 2 {
		t.Fatalf("first scan inis = %#v", first.Mods[0].Inis)
	}

	renamedINI := filepath.Join(modPath, "CC88.ini")
	if err := os.Rename(iniPath, renamedINI); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(renamedINI, []byte("[KeyToggle]\nkey = F2\n$swap = 0, 1, 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	renamedFaceDir := filepath.Join(modPath, "DD_face8")
	if err := os.Rename(faceDir, renamedFaceDir); err != nil {
		t.Fatal(err)
	}
	renamedFaceINI := filepath.Join(renamedFaceDir, "face.ini")
	if _, err := os.Stat(renamedFaceINI); err != nil {
		t.Fatal(err)
	}

	second, err := service.GetMods(ctx, group)
	if err != nil {
		t.Fatal(err)
	}
	if cached, err := service.client.ModScanCache.Get(ctx, second.Mods[0].Path); err != nil || cached != nil {
		t.Fatalf("second scan should not write cache: %+v %v", cached, err)
	}
	if len(second.Mods[0].Inis) != 2 {
		t.Fatalf("second scan inis = %#v", second.Mods[0].Inis)
	}
	paths := map[string]IniResult{}
	for _, ini := range second.Mods[0].Inis {
		paths[ini.Path] = ini
	}
	if got, ok := paths[renamedINI]; !ok || got.Name != "CC88.ini" || got.ToggleKeys[0].Key == nil ||
		*got.ToggleKeys[0].Key != "F2" ||
		len(got.ToggleKeys[0].Values) != 3 {
		t.Fatalf("renamed ini not reparsed: %#v", second.Mods[0].Inis)
	}
	if _, ok := paths[renamedFaceINI]; !ok {
		t.Fatalf("renamed nested ini missing: %#v", second.Mods[0].Inis)
	}
	if _, err := os.Stat(faceINI); !os.IsNotExist(err) {
		t.Fatalf("old nested ini still present: %v", err)
	}
}
