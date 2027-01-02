package platform

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestReplaceAtomicErrorKeepsPathsAndCause(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	source := filepath.Join(dir, "missing")
	destination := filepath.Join(dir, "destination")
	err := ReplaceAtomic(source, destination)
	rename, ok := errors.AsType[*os.LinkError](err)
	if !ok || rename.Old != source || rename.New != destination || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReplaceAtomic(%q, %q) = %v, want both paths and fs.ErrNotExist", source, destination, err)
	}
}

func TestMoveNoReplaceKeepsExistingDestination(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	destination := filepath.Join(dir, "destination")
	if err := os.WriteFile(source, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, []byte("kept"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := MoveNoReplace(source, destination)
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("MoveNoReplace error = %v, want fs.ErrExist", err)
	}
	if got, _ := os.ReadFile(destination); string(got) != "kept" {
		t.Fatalf("destination = %q, want kept", got)
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("source should remain: %v", err)
	}

	if err := os.Remove(destination); err != nil {
		t.Fatal(err)
	}
	if err := MoveNoReplace(source, destination); err != nil {
		t.Fatalf("MoveNoReplace into free name: %v", err)
	}
	if got, _ := os.ReadFile(destination); string(got) != "new" {
		t.Fatalf("destination = %q, want new", got)
	}
}

func TestWriteFileAtomicPreservesDestinationOnWriteFailure(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "original.txt")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeErr := errors.New("stop after partial write")
	err := WriteFileAtomicFunc(path, 0o600, func(w io.Writer) error {
		if _, err := io.WriteString(w, "partial"); err != nil {
			return err
		}
		return writeErr
	})
	if !errors.Is(err, writeErr) {
		t.Fatalf("write error = %v, want %v", err, writeErr)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "original" {
		t.Fatalf("destination = %q, %v, want original content", data, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("directory entries = %v, %v, want only the original file", entries, err)
	}
}
