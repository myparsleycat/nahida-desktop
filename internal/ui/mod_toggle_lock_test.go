package ui

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/mod"
)

func TestToggleLockSubmenuLeavesNextActionClickable(t *testing.T) {
	s := &Shell{App: &App{}}
	s.mods.toggleLockRoot = "Root"
	s.mods.toggleLockSessions = []*modToggleLockSession{{target: mod.ToggleLockTarget{
		Directory: "Mods",
		Locks: &gamelink.ToggleLockSnapshot{
			Directories: []string{filepath.Join("Mods", "Character", strings.Repeat("Costume", 12))},
		},
	}}}
	info := mod.ModInfo{Path: filepath.Join("Root", "Character"), IsEnabled: true}
	var action string
	items := func() []kit.MenuItem {
		lock := s.modToggleLockMenuItem(info)
		for i := range lock.Submenu {
			lock.Submenu[i].OnClick = func() { action = "lock" }
		}
		return []kit.MenuItem{lock, {Label: "Open", OnClick: func() { action = "open" }}}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, fairy.Quit)
	defer stop()
	err := fairy.Main(func() error {
		var w *fairy.Window
		var err error
		w, err = fairy.NewWindow(fairy.Options{
			Headless: true, Width: 800, Height: 240,
			View: func(cx *fairy.Cx) *fairy.El {
				s.mods.windowWidth, _ = cx.Size()
				if action != "" {
					fairy.Quit()
				}
				return kit.ContextMenu("mod", fairy.Box().WFull().HFull(), items, kit.Width(224))
			},
			OnFrame: func(frame fairy.Frame) {
				scale := w.Scale()

				// The menu opens left of the pointer, with two 28 px rows below its top padding.
				const x, y = 660, 80
				const center, first = x - 1 - 224/2, y + 4 + 28/2
				switch frame.Seq {
				case 1:
					w.InjectButton(1, true, x*scale, y*scale)
					w.InjectButton(1, false, x*scale, y*scale)
				case 2:
					w.InjectPointerMove(center*scale, first*scale)
				case 3:
					w.InjectButton(0, true, center*scale, (first+28)*scale)
					w.InjectButton(0, false, center*scale, (first+28)*scale)
				}
			},
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if action != "open" {
		t.Fatalf("click below toggle lock invoked %q, want open", action)
	}
}

func TestModToggleLockMenuOffersRetryAfterLoadFailure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	shell := Shell{
		ctx: t.Context(),
		App: &App{deps: Deps{LibraryReady: func(context.Context) error { return context.Canceled }}},
	}
	shell.mods.toggleLockRoot = root
	shell.mods.toggleLockSessions = []*modToggleLockSession{{target: mod.ToggleLockTarget{
		Directory: "Mods", Locks: &gamelink.ToggleLockSnapshot{Failed: true},
	}}}
	info := mod.ModInfo{Path: filepath.Join(root, "Costume"), IsEnabled: true}

	for range 2 {
		item := shell.modToggleLockMenuItem(info)
		if item.Loading || item.Disabled || item.OnClick == nil || item.Icon != lucide.RefreshCw {
			t.Fatalf("menu item after a failed load = %+v, want an enabled retry action", item)
		}
	}
	for _, directory := range []string{filepath.Join("Mods", "Costume"), filepath.Join("Mods", "Costume", "Settings")} {
		shell.mods.toggleLockSessions[0].target.Locks = &gamelink.ToggleLockSnapshot{
			Failed: true, ReceiveSequence: 1, Directories: []string{directory},
		}
		item := shell.modToggleLockMenuItem(info)
		if item.Icon != shell.modToggleLockIcon(info.Path) || item.OnClick == nil || item.Checkbox {
			t.Errorf("retry does not reflect the last confirmed lock on %q", directory)
		}
	}
}

func TestModToggleLockMenuShowsInheritedLock(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	parent := filepath.Join("Mods", "Character", "PACK")
	exact := filepath.Join("Mods", "Character", "Pack", "Costume")
	shell := Shell{ctx: t.Context(), App: &App{}}
	shell.mods.toggleLockRoot = root
	shell.mods.toggleLockSessions = []*modToggleLockSession{
		{
			target: mod.ToggleLockTarget{
				Directory: "Mods",
				Locks:     &gamelink.ToggleLockSnapshot{Directories: []string{parent}},
			},
		},
	}
	info := mod.ModInfo{Path: filepath.Join(root, "Character", "Pack", "Costume"), IsEnabled: true}
	sibling := filepath.Join(root, "Character", "Pack Copy", "Costume")

	if shell.modToggleLockIcon(info.Path) != lucide.Lock || shell.modToggleLockIcon(sibling) != lucide.LockOpen {
		t.Fatalf("lock on %q must apply to the child only", parent)
	}
	shell.mods.toggleLockSessions[0].target.Locks = &gamelink.ToggleLockSnapshot{Directories: []string{parent, exact}}
	item := shell.modToggleLockMenuItem(info)
	if len(item.Submenu) != 2 {
		t.Fatalf("menu = %+v, want actions for both lock directories", item)
	}
	for i, directory := range []string{parent, exact} {
		lock := item.Submenu[i]
		if lock.Label != directory || !lock.Checked || lock.Disabled || lock.OnClick == nil {
			t.Fatalf("lock action for %q = %+v", directory, lock)
		}
	}
	child := filepath.Join(exact, "Settings")
	shell.mods.toggleLockSessions[0].target.Locks = &gamelink.ToggleLockSnapshot{Directories: []string{child}}
	item = shell.modToggleLockMenuItem(info)
	if item.Icon != lucide.FolderLock || len(item.Submenu) != 2 || item.Submenu[0].Label != child ||
		item.Submenu[1].Disabled || item.Submenu[1].OnClick == nil {
		t.Fatalf("expected separate child unlock and whole-mod lock actions, got %+v", item)
	}
}
