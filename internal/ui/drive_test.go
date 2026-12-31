package ui

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/myparsleycat/fairy/keyboard"

	"nahida.live/desktop/internal/auth"
	"nahida.live/desktop/internal/drive"
)

func TestRenewLinkDiscardsStaleSelection(t *testing.T) {
	im := &driveImport{
		url:    "https://nahida.live/akasha/link/shared",
		source: &driveImportSource{link: &drive.ResolveLinkResult{LinkID: "shared", Token: "expired"}},
		root:   "root", selected: map[string]bool{"removed": true},
	}
	im.handleLinkError("DRIVE_LINK_INVALID_TOKEN")
	if len(im.selected) != 0 || im.source != nil || im.url == "" {
		t.Fatalf(
			"renewal retained %d selections, has source=%t, has URL=%t",
			len(im.selected),
			im.source != nil,
			im.url != "",
		)
	}
}

func TestClearingImportURLCancelsVerification(t *testing.T) {
	t.Parallel()

	s := &Shell{App: &App{session: &auth.Session{}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.drive.importer = &driveImport{url: "https://nahida.live/akasha/link/test", resolving: true, cancel: cancel}
	s.setImportURL("")
	if ctx.Err() == nil {
		t.Fatal("verification still running after clearing the URL")
	}
}

// Copying a folder and a folder inside it would import the inner one twice, so a selection never holds both.
func TestToggleImportKeepsOneFolderPerSubtree(t *testing.T) {
	t.Parallel()

	im := &driveImport{selected: map[string]bool{}, nodes: map[string]*driveImportNode{
		"root":  {id: "root", isDir: true},
		"a":     {id: "a", parent: "root", isDir: true},
		"a1":    {id: "a1", parent: "a", isDir: true},
		"b":     {id: "b", parent: "root", isDir: true},
		"file":  {id: "file", parent: "b"},
		"cycle": {id: "cycle", parent: "cycle", isDir: true},
	}}
	selected := func() []string {
		var ids []string
		for id := range im.selected {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		return ids
	}

	im.toggleImport("a1")
	im.toggleImport("b")
	im.toggleImport("a")
	if got := selected(); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("after selecting a over a1 = %q, want [a b]", got)
	}
	im.toggleImport("a1")
	im.toggleImport("file")
	im.toggleImport("cycle")
	if got := selected(); !slices.Equal(got, []string{"a", "b", "cycle"}) {
		t.Fatalf("selecting under a selected folder or a file changed the selection to %q", got)
	}
	if partly := im.partlySelected(); !partly["root"] || partly["a"] {
		t.Fatalf("partly selected = %v, want root only", partly)
	}
}

// The drive service hands over the server's record as decoded JSON or CBOR maps; the top folder is the ancestor
// whose parentId is null.
func TestParseDriveListing(t *testing.T) {
	t.Parallel()

	updated := time.Date(2026, 3, 1, 9, 30, 0, 0, time.UTC)
	listing := parseDriveListing(map[string]any{
		"content": map[string]any{"id": "f1", "name": "Mods", "isDir": true},
		"children": []any{
			map[string]any{
				"id": "c1", "name": "a.zip", "isDir": false, "size": uint64(2048), "updatedAt": updated,
				"storing": true, "preview": map[string]any{"img": map[string]any{
					"default": "https://cdn/a.webp", "thumbnail": "https://cdn/a.thumb.webp", "cover": nil,
				}},
			},
			map[string]any{"id": "c2", "name": "b", "isDir": true, "size": nil, "updatedAt": "2026-03-01T09:30:00Z"},
			map[string]any{"name": "no id"},
		},
		"ancestors": []any{
			map[string]any{"id": "root", "name": "root", "parentId": nil, "depth": 0},
			map[string]any{"id": "f1", "name": "Mods", "parentId": "root", "depth": 1},
		},
		"parent": map[string]any{"id": "root", "parentId": nil},
	})

	if listing.content.Name != "Mods" || len(listing.children) != 2 {
		t.Fatalf("content = %q with %d children, want Mods with 2", listing.content.Name, len(listing.children))
	}
	file, dir := listing.children[0], listing.children[1]
	if file.Size != 2048 || !file.HasSize || !file.Storing || !file.Updated.Equal(updated) ||
		file.Thumb != "https://cdn/a.thumb.webp" || file.Image != "https://cdn/a.webp" {
		t.Fatalf("file = %+v", file)
	}
	if dir.HasSize || !dir.Updated.Equal(updated) {
		t.Fatalf("folder = %+v, want no size and the parsed date", dir)
	}
	if !listing.ancestors[0].Root || listing.ancestors[1].Root || listing.parent == nil || !listing.parent.Root {
		t.Fatalf("ancestors = %+v, parent = %+v", listing.ancestors, listing.parent)
	}
}

func TestDriveKeySelectsFilteredItemsAndPreservesClipboard(t *testing.T) {
	t.Parallel()

	s := &Shell{App: &App{session: &auth.Session{}, preferences: newSettingValues()}}
	v := &s.drive.drive
	v.listing = &driveListing{
		content: driveItem{ID: "root", Name: "Drive", IsDir: true},
		children: []driveItem{
			{ID: "1", Name: "alpha.png", Image: "https://cdn/alpha.png"},
			{ID: "2", Name: "beta.zip"},
		},
	}
	v.listed = "root"
	v.search = "alpha"
	v.searchApplied = "alpha"

	if !s.driveKey(v, keyboard.KeyEvent{Key: keyboard.KeyA, Mods: keyboard.ModCtrl}) {
		t.Fatal("Ctrl+A was not handled")
	}
	if !slices.Equal(v.selected, []string{"1"}) {
		t.Fatalf("Ctrl+A selected %q, want [1] (filtered item only)", v.selected)
	}

	if !s.driveKey(v, keyboard.KeyEvent{Key: keyboard.KeySpace}) {
		t.Fatal("Space was not handled")
	}
	if s.drive.preview == nil || s.drive.preview.ID != "1" {
		t.Fatalf("Space preview = %+v, want item 1", s.drive.preview)
	}
	s.drive.preview = nil
	v.search = ""
	clickDriveItem(v, s.driveDisplay(v), 1, 0)
	if s.driveKey(v, keyboard.KeyEvent{Key: keyboard.KeySpace}) {
		t.Fatal("Space was consumed for an item with no preview")
	}

	s.setDriveClipboard([]driveItem{v.listing.children[0]}, false)
	if !s.driveKey(v, keyboard.KeyEvent{Key: keyboard.KeyEscape}) {
		t.Fatal("Escape was not handled")
	}
	if len(v.selected) != 0 {
		t.Fatalf("Escape left selection %q, want empty", v.selected)
	}
	if len(s.drive.clipboard.items) != 1 || s.drive.clipboard.items[0].ID != "1" {
		t.Fatalf("Escape cleared clipboard: %+v", s.drive.clipboard.items)
	}
}

func TestDriveRangeSelectionFollowsMovingEnd(t *testing.T) {
	t.Parallel()
	s := &Shell{App: &App{preferences: newSettingValues()}}
	v := &s.drive.drive
	v.listing = &driveListing{children: []driveItem{
		{ID: "a", Name: "a"}, {ID: "b", Name: "b"}, {ID: "c", Name: "c"}, {ID: "d", Name: "d"},
	}}
	clickDriveItem(v, s.driveDisplay(v), 1, 0)
	for _, step := range []struct {
		key  keyboard.Key
		want []string
	}{
		{keyboard.KeyDown, []string{"b", "c"}},
		{keyboard.KeyDown, []string{"b", "c", "d"}},
		{keyboard.KeyUp, []string{"b", "c"}},
		{keyboard.KeyUp, []string{"b"}},
		{keyboard.KeyUp, []string{"a", "b"}},
	} {
		s.driveKey(v, keyboard.KeyEvent{Key: step.key, Mods: keyboard.ModShift})
		if !slices.Equal(v.selected, step.want) {
			t.Fatalf("selected %v, want %v", v.selected, step.want)
		}
	}
}
