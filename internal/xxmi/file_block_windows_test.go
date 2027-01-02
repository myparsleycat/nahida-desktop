package xxmi

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestFileBlockPathFindsAntivirusCauseInJoinedErrors(t *testing.T) {
	folder := t.TempDir()
	blocked := filepath.Join(folder, "blocked.dll")
	err := errors.Join(
		&os.PathError{Op: "open", Path: filepath.Join(folder, "denied.dll"), Err: os.ErrPermission},
		fmt.Errorf("runtime refresh: %w", &os.PathError{Op: "open", Path: blocked, Err: windows.ERROR_VIRUS_DELETED}),
	)
	if path := FileBlockPath(err); path != blocked {
		t.Fatalf("blocked path = %q, want %q", path, blocked)
	}
}

func TestFileBlockPathReportsBlockedMoveDestination(t *testing.T) {
	folder := t.TempDir()
	source := filepath.Join(folder, "staging")
	destination := filepath.Join(folder, "release")
	for _, op := range []string{"rename", "replace file"} {
		t.Run(op, func(t *testing.T) {
			err := errors.Join(
				&os.LinkError{Op: op, Old: source, New: filepath.Join(folder, "unrelated"), Err: os.ErrPermission},
				&os.LinkError{Op: op, Old: source, New: destination, Err: windows.ERROR_VIRUS_INFECTED},
			)
			if path := FileBlockPath(err); path != destination {
				t.Fatalf("blocked move path = %q, want %q", path, destination)
			}
		})
	}
}
