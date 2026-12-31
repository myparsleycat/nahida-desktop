package ui

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/setting"
)

func TestReplacementFolderGroupEditPreservesAcceptedEdit(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	client, err := db.New(filepath.Join(root, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	service := mod.New()
	service.UseClient(client)
	game := filepath.Join(root, "Mods")
	firstPath, secondPath := filepath.Join(game, "First"), filepath.Join(game, "Second")
	for _, path := range []string{firstPath, secondPath} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.AddGame(t.Context(), "Fixture", game, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	app := NewApp(Deps{Events: NewEvents(), Mod: service, Ready: func(context.Context) error {
		<-ready
		return nil
	}}, "")
	defer app.Close()

	old := app.NewShell()
	old.togglePersistent(firstPath)
	old.Close()
	current := app.NewShell()
	defer current.Close()
	current.togglePersistent(secondPath)
	close(ready)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		groups, err := service.GetExpandedGroups(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(groups, secondPath) {
			if !slices.Contains(groups, firstPath) {
				t.Fatalf("replacement window displaced first saved group: %v", groups)
			}
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("replacement window's group edit did not persist: %v", groups)
		case <-ticker.C:
		}
	}
}

func TestFolderParents(t *testing.T) {
	folder := func(path, parent string) folderRow {
		return folderRow{group: mod.FolderGroup{Path: path}, collapsePath: parent}
	}
	rows := []folderRow{
		{section: true, key: "a"},
		folder(`M:\A`, ""),
		folder(`M:\A\B`, `M:\A`),
		folder(`M:\A\B\C`, `M:\A\B`),
		folder(`M:\A\D`, `M:\A`),
		{section: true, key: "b"},
		folder(`M:\A\B\E`, ""),
		// A search left out X, the parent of F, so F does not go under the folder before it.
		folder(`M:\G`, ""),
		folder(`M:\X\F`, `M:\X`),
	}
	if got, want := folderParents(rows), []int{-1, -1, 1, 2, 1, -1, -1, -1, -1}; !slices.Equal(got, want) {
		t.Fatalf("folderParents() = %v, want %v", got, want)
	}
}

func TestFolderRowsAfterClassificationLoad(t *testing.T) {
	t.Parallel()
	s := &Shell{App: &App{preferences: newSettingValues()}}
	s.mods.characters = []mod.FolderGroup{{Name: "Robin", Path: "Robin"}}
	s.folderRows()
	s.mods.classifications = []mod.Classification{{ID: "game", Active: true}}
	if rows := s.folderRows(); len(rows) != 2 || !rows[0].unassigned {
		t.Fatalf("expected an unassigned section above Robin, got %v", rows)
	}
}

func TestFolderRowsSearchParents(t *testing.T) {
	character := mod.FolderGroup{Name: "Character", Path: `M:\Character`, HasManualSubGroups: true}
	robin := mod.FolderGroup{Name: "Robin", Path: `M:\Character\Robin`, ModCount: 1}
	weapon := mod.FolderGroup{Name: "Weapon", Path: `M:\Weapon`, HasSubGroups: true}
	sword := mod.FolderGroup{Name: "Sword", Path: `M:\Weapon\Sword`, ModCount: 1}

	tests := []struct {
		name    string
		parents bool
		want    []string
	}{
		{name: "parents on", parents: true, want: []string{"0:Character", "1:Robin"}},
		{name: "parents off", parents: false, want: []string{"1:Robin"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Shell{App: &App{}}
			s.preferences.values = map[string]any{
				setting.KeyGeneralNameSortPolicy:   setting.NameSortNatural,
				setting.KeyModSidebarSearchParents: tt.parents,
			}
			s.mods.sidebarSearch = "robin"
			s.mods.characters = []mod.FolderGroup{character, weapon}
			s.mods.manualGroups = map[string][]mod.FolderGroup{character.Path: {robin}}
			// An expanded folder without a match must not stay listed as a parent.
			s.mods.expanded = map[string]bool{weapon.Path: true}
			s.mods.subGroups = map[string][]mod.FolderGroup{weapon.Path: {sword}}

			var got []string
			for _, row := range s.folderRows() {
				got = append(got, strconv.Itoa(row.depth)+":"+row.group.Name)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("folderRows() = %v, want %v", got, tt.want)
			}
		})
	}
}
