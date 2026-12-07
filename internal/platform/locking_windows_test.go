//go:build windows

package platform

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestIsLockedPathErrorFindsDirectoryLockOwner(t *testing.T) {
	const lockDirectoryEnv = "NAHIDA_TEST_LOCK_DIRECTORY"
	const ready = "ready\n"
	if path := os.Getenv(lockDirectoryEnv); path != "" {
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			t.Fatal(err)
		}
		handle, err := windows.CreateFile(name, windows.FILE_LIST_DIRECTORY, windows.FILE_SHARE_READ|
			windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = windows.CloseHandle(handle) }()
		if _, err := io.WriteString(os.Stdout, ready); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		return
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		sub  string
	}{
		{name: "target"},
		{name: "nested directory", sub: filepath.Join("Textures", "Effects")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "mod folder")
			lockedPath := filepath.Join(root, tc.sub)
			if err := os.MkdirAll(lockedPath, 0o755); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, executable, "-test.run=^TestIsLockedPathErrorFindsDirectoryLockOwner$")
			command.Env = append(os.Environ(), lockDirectoryEnv+"="+lockedPath)
			input, err := command.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			output, err := command.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			command.Stderr = command.Stdout
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			reader := bufio.NewReader(output)
			defer func() {
				_ = input.Close()
				rest, _ := io.ReadAll(reader)
				if err := command.Wait(); err != nil {
					t.Errorf("directory lock helper exited: %v\n%s", err, rest)
				}
			}()
			if line, err := reader.ReadString('\n'); err != nil || line != ready {
				t.Fatalf("directory lock helper did not start: %v, output: %q", err, line)
			}

			err = os.Rename(root, root+" disabled")
			if !isLockCandidate(err) {
				t.Fatalf("rename of the locked directory returned %v", err)
			}
			lock := NewFS().IsLockedPathError(err, root)
			pid, name := uint32(command.Process.Pid), filepath.Base(executable)
			if !lock.IsLocked || !slices.ContainsFunc(lock.Processes, func(process ProcessInfo) bool {
				return process.PID == pid && strings.EqualFold(process.Name, name)
			}) {
				t.Fatalf(
					"directory lock from %s (%d) was not identified after rename returned %v: %+v",
					name,
					pid,
					err,
					lock,
				)
			}
		})
	}
}

func TestLockingPathsInDirSkipsDotNamedEntriesLikeJwalk(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	visible := filepath.Join(root, "visible.txt")
	hiddenFile := filepath.Join(root, ".hidden.txt")
	hiddenDir := filepath.Join(root, ".hidden")
	visibleNested := filepath.Join(root, "visible", "nested.txt")
	hiddenNested := filepath.Join(hiddenDir, "nested.txt")
	for _, path := range []string{visible, hiddenFile, visibleNested, hiddenNested} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	directories, files := lockingPathsInDir(root)
	if !slices.Contains(files, visible) || !slices.Contains(files, visibleNested) {
		t.Fatalf("visible files missing from %v", files)
	}
	if slices.Contains(files, hiddenFile) || slices.Contains(files, hiddenNested) {
		t.Fatalf("dot-named entries were not skipped: %v", files)
	}
	if !slices.Equal(directories, []string{filepath.Dir(visibleNested)}) {
		t.Fatalf("directory candidates = %v, want only the visible subdirectory", directories)
	}
}

func TestLockingPathsInDirAllowsDotNamedRoot(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), ".root")
	file := filepath.Join(root, "visible.txt")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, files := lockingPathsInDir(root); !slices.Contains(files, file) {
		t.Fatalf("dot-named root should still be traversed: %v", files)
	}
}
