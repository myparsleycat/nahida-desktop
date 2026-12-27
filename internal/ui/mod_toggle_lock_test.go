package ui

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/myparsleycat/fairy/icons/lucide"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/mod"
)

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
