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
