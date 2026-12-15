package ui

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod"
)

func TestEnteringModScreenSelectsRunningGame(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	root := t.TempDir()
	client, err := db.New(filepath.Join(root, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	log := infra.NewLogWithOptions(infra.LogOptions{Writer: io.Discard, DisableFile: true})
	t.Cleanup(func() { _ = log.Close() })

	folderA, folderB := filepath.Join(root, "mods-a"), filepath.Join(root, "mods-b")
	for _, folder := range []string{folderA, folderB} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	srmi, gimi := "SRMI", "GIMI"
	for _, row := range []db.GamePathRow{
		{ID: "game-a", Game: "Game A", ModFolderPath: folderA, Importer: &srmi},
		{ID: "game-b", Game: "Game B", ModFolderPath: folderB, Importer: &gimi},
	} {
		if err := client.GamePaths.Insert(ctx, row); err != nil {
			t.Fatal(err)
		}
	}

	service := mod.NewWithOptions(mod.Options{
		Log: log,
		GameProcesses: func(context.Context, map[string][]string) (map[uint32]string, error) {
			return map[uint32]string{42: gimi}, nil
		},
	})
	service.UseClient(client)
	t.Cleanup(func() { _ = service.ServiceShutdown() })

	app := NewApp(Deps{Events: NewEvents(), Mod: service, Log: log}, "")
	t.Cleanup(app.Close)
	shell := app.NewShell()
	t.Cleanup(shell.Close)
	shell.mods.started, shell.mods.gamesLoaded = true, true
	shell.mods.games = []mod.GameConfig{
		{ID: "game-a", Game: "Game A", ModFolderPath: folderA, Importer: &srmi},
		{ID: "game-b", Game: "Game B", ModFolderPath: folderB, Importer: &gimi},
	}
	shell.mods.gameID = "game-a"
	shell.router = NewRouter(RouteXXMI)

	phase := 0
	stop := context.AfterFunc(ctx, fairy.Quit)
	defer stop()
	if err := fairy.Main(func() error {
		view := func(*fairy.Cx) *fairy.El {
			switch phase {
			case 0:
				shell.router.Navigate(RouteMod)
				shell.syncModRoute()
				phase = 1
			case 1:
				if shell.mods.gameID == "game-b" {
					phase = 2
					fairy.Quit()
				}
			}
			return fairy.Box()
		}
		_, err := fairy.NewWindow(fairy.Options{Headless: true, Width: 24, Height: 24, View: view})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if phase != 2 || shell.mods.gameID != "game-b" {
		t.Fatalf("selected game after entering the mod screen = %q, want %q", shell.mods.gameID, "game-b")
	}
}

func TestRunningGameResultRespectsModWork(t *testing.T) {
	app := NewApp(Deps{Events: NewEvents(), Ready: func(context.Context) error { return context.Canceled }}, "")
	defer app.Close()
	shell := app.NewShell()
	defer shell.Close()
	m := &shell.mods
	m.started, m.gamesLoaded = true, true
	m.games = []mod.GameConfig{{ID: "a"}, {ID: "b"}}
	m.gameID = "a"

	selection := app.modOperations.selection
	m.presetDraft = &presetDraft{gameID: "a"}
	shell.applyRunningGame("b", selection)
	if m.gameID != "a" {
		t.Fatal("changed game while editing a preset")
	}
	m.presetDraft = nil
	shell.selectGame("b")
	shell.selectGame("a")
	shell.applyRunningGame("b", selection)
	if m.gameID != "a" {
		t.Fatal("a stale process snapshot replaced a manual selection")
	}
}
