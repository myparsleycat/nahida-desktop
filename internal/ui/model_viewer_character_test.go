package ui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/mod/character"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

func TestViewerDetectedCharacterIsFallback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	client, err := db.New(filepath.Join(root, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	service := mod.New()
	service.UseClient(client)

	mods := filepath.Join(root, "Mods")
	parent := filepath.Join(mods, "Character")
	path := filepath.Join(parent, "Costume")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := service.AddGame(ctx, "Game", mods, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	opened, err := platform.FinalPath(path)
	if err != nil {
		t.Fatal(err)
	}

	v := &ModelViewer{app: &App{deps: Deps{Mod: service}}, path: path}
	amber := "amber"
	scene := &modelviewer.ModelViewerTransport{MaterialProfile: "gimi", DetectedCharacter: &amber}
	check := func(want string) {
		t.Helper()
		load := v.resolveCharacter(ctx, opened)
		if load.needsDetection() {
			v.detectCharacter(ctx, load, scene)
		}
		if load.err != nil || load.next == nil || load.next.ID != want {
			t.Fatalf("character = %v, %v; want %s", load.next, load.err, want)
		}
	}

	folder := &mod.CharacterAssignment{Game: "GIMI", ID: "diluc"}
	direct := &mod.CharacterAssignment{Game: "GIMI", ID: "furina"}
	if err := service.SetFolderCharacter(ctx, parent, folder); err != nil {
		t.Fatal(err)
	}
	if err := service.SetViewerCharacter(ctx, path, opened, direct); err != nil {
		t.Fatal(err)
	}
	check("furina")

	if err := service.SetViewerCharacter(ctx, path, opened, nil); err != nil {
		t.Fatal(err)
	}
	check("diluc")
	if err := service.SetFolderCharacter(ctx, parent, nil); err != nil {
		t.Fatal(err)
	}
	check("amber")

	if err := service.SetFolderCharacter(ctx, parent, folder); err != nil {
		t.Fatal(err)
	}
	check("diluc")
	if err := service.SetFolderCharacter(ctx, parent, nil); err != nil {
		t.Fatal(err)
	}
	if err := service.SetViewerCharacter(ctx, path, opened, direct); err != nil {
		t.Fatal(err)
	}
	v.finishCharacter(*v.resolveCharacter(ctx, opened))
	metadataPath := filepath.Join(path, "nhd.json")
	metadata, err := os.ReadFile(metadataPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metadataPath, []byte(`{"viewerCharacter":`), 0o600); err != nil {
		t.Fatal(err)
	}
	v.finishCharacter(*v.resolveCharacter(ctx, opened))
	if !v.characterSelection.failed || v.character == nil || v.character.ID != direct.ID ||
		v.characterSelection.saved.Override == nil {
		t.Fatal("failed refresh lost the applied direct assignment")
	}
	if err := os.WriteFile(metadataPath, metadata, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "nhd.json"), []byte(`{"character":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := service.SetViewerCharacter(ctx, path, opened, nil); err != nil {
		t.Fatal(err)
	}
	load := v.resolveCharacter(ctx, opened)
	if load.err == nil || load.needsDetection() || load.next != nil {
		t.Fatalf("unreadable folder assignment selected %v, error %v", load.next, load.err)
	}
	v.finishCharacter(*load)
	if v.character != nil {
		t.Fatalf("cleared assignment still active after folder read failed: %s", v.character.ID)
	}
}

func TestDetectedCharacterDownloadScope(t *testing.T) {
	t.Parallel()
	v := &ModelViewer{ctx: t.Context()}
	amber := &viewerCharacter{game: "GIMI", Character: character.Character{ID: "amber"}}
	load := viewerCharacterLoad{saved: mod.ViewerCharacter{DirectoryMatched: true}, next: amber}
	v.finishCharacter(load)
	if v.wallpaperSnapshot("").Character != nil {
		t.Fatal("unconfirmed inference authorized wallpaper asset downloads")
	}

	load.saved.HasOverride = true
	load.saved.Override = &mod.CharacterAssignment{Game: amber.game, ID: amber.ID}
	v.finishCharacter(load)
	if got := v.wallpaperSnapshot("").Character; got == nil || *got != *load.saved.Override {
		t.Fatal("assigning the same character did not enable its assets")
	}
}

func TestCharacterDownloadDeniedKeepsCachedData(t *testing.T) {
	t.Parallel()
	data, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	download := infra.NewDownload()
	download.UseClient(infra.NewClientWithOptions(infra.ClientOptions{Transport: infra.BlockedProxyTransport{}}))
	service := tools.NewWithOptions(tools.Options{Download: download})
	service.UseAppData(data)
	t.Cleanup(func() { _ = service.ServiceShutdown() })
	denied := modelviewer.WithCharacterDownloadApproval(t.Context(), func(context.Context) bool { return false })

	var texture modelviewer.CharacterOriginalTexture
	texture.Color.File, texture.Color.Size = "textures/missing.webp", 1
	requests := map[string]originalTextureRequest{"missing": {texture: texture}}
	_, _, failed, err := loadOriginalTextures(denied, service, nil, requests, false, viewerDownloadRun{})
	if err != nil || len(failed) != 0 {
		t.Errorf("declined texture caused a load failure: %v, failed: %v", err, failed)
	}

	positions := []float32{0, 0, 0, 1, 0, 0, 0, 1, 0}
	sources := []viewerOriginalSource{{positions: positions}}
	forms := []string{"sunbringer-adult", "lindverne-sunbringer"}
	originals := map[string]*modelviewer.CharacterOriginal{
		forms[1]: {Game: "ZZMI", Parts: []modelviewer.CharacterOriginalPart{{Positions: positions}}},
	}
	form, err := findCharacterForm(denied, service, nil, "ZZMI", forms, originals, sources, viewerDownloadRun{})
	if err != nil || form != forms[1] {
		t.Errorf("form = %q, %v, want cached %q", form, err, forms[1])
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx = modelviewer.WithCharacterDownloadApproval(ctx, func(context.Context) bool {
		cancel()
		return false
	})
	_, err = findCharacterForm(ctx, service, nil, "ZZMI", forms, originals, sources, viewerDownloadRun{})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("canceled form lookup returned %v", err)
	}
}

func TestViewerCharacterChangeDuringLoad(t *testing.T) {
	t.Parallel()
	v := &ModelViewer{app: &App{deps: Deps{Mod: mod.New()}}, loading: true}
	v.loadCharacter()
	if !v.characterSelection.loading || v.characterSelectionAvailable() {
		t.Fatal("assignment change should wait for the scene before refreshing the character")
	}
}

func TestViewerCharacterChangeDiscardsPreviousLoads(t *testing.T) {
	t.Parallel()
	motion, stopMotion := context.WithCancel(t.Context())
	original, stopOriginal := context.WithCancel(t.Context())
	defer stopMotion()
	defer stopOriginal()
	v := &ModelViewer{
		character:      &viewerCharacter{game: "GIMI", Character: character.Character{ID: "diluc"}},
		motionCancel:   stopMotion,
		originalCancel: stopOriginal,
		expression:     viewerExpression{preset: "smile"},
		form:           "costume",
		state:          map[string]any{"outfit": 1},
	}
	previous := v.downloads.begin(downloadMotion, nil)
	previous.report("old", 1, 2, false)

	v.applyCharacter(&viewerCharacter{game: "GIMI", Character: character.Character{ID: "furina"}}, false)
	if motion.Err() == nil || original.Err() == nil {
		t.Fatal("character change left the previous character's data loading")
	}
	if v.character.ID != "furina" || v.expression.preset != "" || v.form != "costume" || v.state["outfit"] != 1 {
		t.Fatalf("character or mod state after switch = %s, %+v, %s, %v",
			v.character.ID, v.expression, v.form, v.state)
	}
	current := v.downloads.begin(downloadMotion, nil)
	defer current.end()
	current.report("new", 1, 4, false)
	previous.report("old", 2, 2, false)
	previous.end()
	if got := v.downloads.shown(); len(got) != 1 || got[0].done != 1 || got[0].total != 4 {
		t.Fatalf("progress after old download completed = %+v; want only 1 of 4 bytes for new character", got)
	}
}

// Choosing an entry with forms again keeps the form found for the mod; choosing the default form's own entry
// replaces it and stops the detection.
func TestViewerCharacterAutoSelection(t *testing.T) {
	t.Parallel()
	auto := &character.Character{ID: "sunbringer", Forms: []string{"sunbringer-adult", "lindverne-sunbringer"}}
	detection, stopDetection := context.WithCancel(t.Context())
	defer stopDetection()
	v := &ModelViewer{
		character: &viewerCharacter{
			game: "ZZMI", Character: character.Character{ID: "lindverne-sunbringer"}, auto: auto,
		},
		characterForms: viewerCharacterForms{cancel: stopDetection, detecting: "body"},
	}

	v.applyCharacter(
		&viewerCharacter{game: "ZZMI", Character: character.Character{ID: "sunbringer-adult"}, auto: auto},
		false,
	)
	if v.character.ID != "lindverne-sunbringer" || detection.Err() != nil {
		t.Fatalf("auto chosen again: form %s, detection stopped %v", v.character.ID, detection.Err() != nil)
	}

	v.applyCharacter(&viewerCharacter{game: "ZZMI", Character: character.Character{ID: "sunbringer-adult"}}, false)
	if v.character.ID != "sunbringer-adult" || v.character.auto != nil || detection.Err() == nil {
		t.Fatalf("explicit form chosen: form %s, auto %v, detection stopped %v",
			v.character.ID, v.character.auto, detection.Err() != nil)
	}
}

func TestArchiveViewerKeepsSelectionLocal(t *testing.T) {
	t.Parallel()
	v := &ModelViewer{app: &App{deps: Deps{Mod: mod.New()}}, allowArchive: true}
	v.finishLoad(t.Context(), nil, infra.ErrArchivePassword)
	if v.archivePrompt == nil || v.archivePrompt.retry {
		t.Fatal("expected a password prompt")
	}
	v.finishLoad(t.Context(), nil, infra.ErrArchivePasswordOrCorrupt)
	if v.archivePrompt == nil || !v.archivePrompt.retry {
		t.Fatal("expected a password retry")
	}
	v.archivePrompt = nil
	v.scene = &viewerScene{transport: modelviewer.ModelViewerTransport{FromArchive: true, ReadOnly: true}}
	v.openCharacterSelection()
	v.saveCharacterSelection(&mod.CharacterAssignment{Game: "GIMI", ID: "amber"})
	if v.character == nil || v.character.ID != "amber" || v.characterSelection.draft != nil {
		t.Fatal("local character choice did not apply")
	}
	if v.storesTextureChoices() {
		t.Fatal("archive viewer would persist texture choices")
	}
}
