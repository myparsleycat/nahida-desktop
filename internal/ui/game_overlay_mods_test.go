package ui

import (
	"context"
	"path/filepath"
	"testing"

	"nahida.live/desktop/internal/mod"
)

func TestOverlayDetailRenameResetsToggleState(t *testing.T) {
	group := t.TempDir()
	before, after := filepath.Join(group, "Foo"), filepath.Join(group, "DISABLED Foo")
	currentToggle := overlayToggle{ini: filepath.Join(before, "mod.ini"), name: "variant"}
	for _, fromOverlay := range []bool{false, true} {
		name := "external toggle"
		if fromOverlay {
			name = "overlay toggle"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			view := &GameOverlay{
				shell: &Shell{}, ctx: ctx,
				mods: overlayMods{
					group: group, detail: before,
					listing: &mod.FolderGroup{Mods: []mod.ModInfo{{ID: "foo", Path: before}}},
				},
				toggles: overlayToggles{pending: map[string]float32{currentToggle.id(): 1}, presetsLoaded: true},
			}
			if fromOverlay {
				view.setDetail(after)
			}
			view.applyListing(group, mod.FolderGroup{Mods: []mod.ModInfo{{ID: "foo", Path: after}}})
			if info, ok := view.findMod(view.mods.detail); !ok || info.Path != after {
				t.Fatalf("detail after rename = %q, want %q", view.mods.detail, after)
			}
			if _, pending := view.toggles.pending[currentToggle.id()]; pending || view.toggles.presetsLoaded {
				t.Fatal("the renamed detail retained the previous path's toggle state")
			}
		})
	}
}

// A toggle from the main window or the file watcher renames the mod folder while its toggles are open; the detail
// keeps following the mod, and stays where it is when the listing cannot tell two mods apart.
func TestContinueDetailFollowsToggledFolder(t *testing.T) {
	group := func(mods ...mod.ModInfo) *mod.FolderGroup { return &mod.FolderGroup{Mods: mods} }
	info := func(id, path string) mod.ModInfo { return mod.ModInfo{ID: id, Path: path} }
	tests := []struct {
		name   string
		prev   *mod.FolderGroup
		next   *mod.FolderGroup
		detail string
		want   string
		ok     bool
	}{
		{
			name:   "disabled outside the overlay",
			prev:   group(info("a", `C:\mods\Foo`)),
			next:   group(info("a", `C:\mods\DISABLED Foo`)),
			detail: `C:\mods\Foo`,
			want:   `C:\mods\DISABLED Foo`, ok: true,
		},
		{
			name:   "enabled outside the overlay",
			prev:   group(info("a", `C:\mods\DISABLED Foo`)),
			next:   group(info("a", `C:\mods\Foo`)),
			detail: `C:\mods\DISABLED Foo`,
			want:   `C:\mods\Foo`, ok: true,
		},
		{
			name:   "other mods changed",
			prev:   group(info("a", `C:\mods\Foo`), info("b", `C:\mods\Bar`)),
			next:   group(info("a", `C:\mods\DISABLED Foo`), info("b", `C:\mods\Bar`)),
			detail: `C:\mods\Foo`,
			want:   `C:\mods\DISABLED Foo`, ok: true,
		},
		{
			name:   "path still listed",
			prev:   group(info("a", `C:\mods\Foo`)),
			next:   group(info("a", `C:\mods\Foo`)),
			detail: `C:\mods\Foo`,
			want:   `C:\mods\Foo`, ok: true,
		},
		{
			name:   "renamed by hand",
			prev:   group(info("a", `C:\mods\Foo`)),
			next:   group(info("b", `C:\mods\Bar`)),
			detail: `C:\mods\Foo`,
		},
		{
			name:   "listing without the mod",
			prev:   group(info("a", `C:\mods\Foo`)),
			next:   group(),
			detail: `C:\mods\Foo`,
		},
		{
			name:   "id shared before the toggle",
			prev:   group(info("a", `C:\mods\Foo`), info("a", `C:\mods\DISABLED Foo`)),
			next:   group(info("a", `C:\mods\DISABLED Foo`)),
			detail: `C:\mods\Foo`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := continueDetail(tc.prev, tc.next, tc.detail)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("continueDetail() = %q, %t, want %q, %t", got, ok, tc.want, tc.ok)
			}
		})
	}
}
