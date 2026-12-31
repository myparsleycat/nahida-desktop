package gimifx

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
)

type gamePaths string

func (root gamePaths) List(context.Context) ([]db.GamePathRow, error) {
	importer := Importer
	return []db.GamePathRow{{ModFolderPath: string(root), Importer: &importer}}, nil
}

func TestCommitChecksSourceAndCancellation(t *testing.T) {
	t.Parallel()
	for _, cancelRun := range []bool{false, true} {
		name := "external edit"
		if cancelRun {
			name = "canceled"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			path := filepath.Join(root, "body.ini")
			if err := os.WriteFile(path, []byte("x = 1"), 0o600); err != nil {
				t.Fatal(err)
			}
			workspace := NewWorkspace(WorkspaceOptions{Games: gamePaths(filepath.Dir(root))})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := "x = 1"
			err := workspace.Run(ctx, Request{ModPath: root}, func(m *Mod) error {
				ini, err := m.LoadINI(ctx, "body.ini")
				if err != nil {
					t.Fatal(err)
				}
				ini.Doc.InsertLines(1, "y = 2")
				if cancelRun {
					cancel()
				} else {
					want = "x = 3"
					if err := os.WriteFile(path, []byte(want), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				return m.Commit(ctx, []Write{WriteINI(ini, ini.Doc)})
			})
			if cancelRun && !errors.Is(err, context.Canceled) ||
				!cancelRun && !errors.Is(err, infra.ContractError(ErrorStale+":"+path)) {
				t.Errorf("commit = %v", err)
			}
			checkFile(t, path, want)
		})
	}
}

func TestCommitRollsBackMixedWrites(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	edited := filepath.Join(root, "edited.ini")
	deleted := filepath.Join(root, "removed.dds")
	created := filepath.Join(root, "new.dds")
	for _, path := range []string{edited, deleted} {
		if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	workspace := NewWorkspace(WorkspaceOptions{Games: gamePaths(filepath.Dir(root))})
	err := workspace.Run(t.Context(), Request{ModPath: root}, func(m *Mod) error {
		return m.Commit(t.Context(), []Write{
			{Path: edited, Before: []byte("original"), Data: []byte("changed")},
			{Path: created, Data: []byte("new")},
			{Path: deleted, Before: []byte("original")},
			{Path: filepath.Join(root, "missing", "last.dds"), Data: []byte("last")},
		})
	})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("commit = %v", err)
	}
	checkFile(t, edited, "original")
	checkFile(t, deleted, "original")
	if _, err := os.Stat(created); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created file after rollback: %v", err)
	}
}

func TestCommitWithinLinkedMods(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	stored := filepath.Join(base, "stored")
	mods := filepath.Join(base, "linked mods")
	other := filepath.Join(base, "other")
	root := filepath.Join(mods, "mod")
	for _, dir := range []string{filepath.Join(stored, "mod"), other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, pair := range [][2]string{{mods, stored}, {filepath.Join(root, "textures"), other}} {
		cmd := exec.CommandContext(t.Context(), "cmd", "/d", "/c", "mklink", "/J", pair[0], pair[1])
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("filesystem cannot create junction: %v (%s)", err, out)
		}
	}
	workspace := NewWorkspace(WorkspaceOptions{Games: gamePaths(mods)})
	err := workspace.Run(t.Context(), Request{ModPath: root}, func(m *Mod) error {
		inside := Write{Path: filepath.Join(root, "mod.ini"), Data: []byte("inside")}
		if err := m.Commit(t.Context(), []Write{inside}); err != nil {
			t.Fatal(err)
		}
		outside := Write{Path: filepath.Join(root, "textures", "mask.dds"), Data: []byte("escaped")}
		return m.Commit(t.Context(), []Write{outside})
	})
	if err == nil {
		t.Error("wrote through a junction outside the mod")
	}
	checkFile(t, filepath.Join(stored, "mod", "mod.ini"), "inside")
	if _, err := os.Stat(filepath.Join(other, "mask.dds")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("external mask after commit: %v", err)
	}
}

func checkFile(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("%s = %q, %v, want %q", path, got, err, want)
	}
}
