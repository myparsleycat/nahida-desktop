package ui

import (
	"slices"
	"strconv"
	"testing"

	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/setting"
)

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
			s := &Shell{}
			s.settings.values = map[string]any{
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
