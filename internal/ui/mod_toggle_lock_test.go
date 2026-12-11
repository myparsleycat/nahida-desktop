package ui

import (
	"context"
	"path/filepath"
	"testing"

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
	shell.mods.toggleLockSessions = []*modToggleLockSession{{target: mod.ToggleLockTarget{Directory: "Mods"}}}
	info := mod.ModInfo{Path: filepath.Join(root, "Costume"), IsEnabled: true}

	for range 2 {
		item := shell.modToggleLockMenuItem(info)
		if item.Loading || item.Disabled || item.OnClick == nil {
			t.Fatalf("menu item after a failed load = %+v, want an enabled retry action", item)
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
	shell.mods.toggleLockSessions = []*modToggleLockSession{{
		target: mod.ToggleLockTarget{Directory: "Mods"}, ready: true, locked: []string{parent},
	}}
	info := mod.ModInfo{Path: filepath.Join(root, "Character", "Pack", "Costume"), IsEnabled: true}
	sibling := filepath.Join(root, "Character", "Pack Copy", "Costume")

	if !shell.modToggleLocked(info.Path) || shell.modToggleLocked(sibling) {
		t.Fatalf("lock on %q must apply to the child only", parent)
	}
	shell.mods.toggleLockSessions[0].locked = append(shell.mods.toggleLockSessions[0].locked, exact)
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
}
