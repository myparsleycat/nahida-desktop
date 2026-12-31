package infra

import (
	"archive/tar"
	"archive/zip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsArchiveOfKeepsCustomDownloadSniffToElectronFormats(t *testing.T) {
	root := t.TempDir()
	zipPath := filepath.Join(root, "payload.bin")
	writeZip(t, zipPath, map[string]string{"mod.ini": "[Constants]"})

	tarPath := filepath.Join(root, "payload.dat")
	tarFile, err := os.Create(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	tarWriter := tar.NewWriter(tarFile)
	body := []byte("[Constants]")
	if err := tarWriter.WriteHeader(&tar.Header{Name: "mod.ini", Mode: 0o600, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tarWriter.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tarFile.Close(); err != nil {
		t.Fatal(err)
	}

	archive := NewArchive()
	if !archive.IsArchiveOf(context.Background(), zipPath, "zip", "7z", "rar") {
		t.Fatal("ZIP magic was not accepted")
	}
	if archive.IsArchiveOf(context.Background(), tarPath, "zip", "7z", "rar") {
		t.Fatal("TAR magic exceeded Electron's download archive contract")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if archive.IsArchiveOf(canceled, zipPath, "zip", "7z", "rar") {
		t.Fatal("canceled archive sniff should stop")
	}
}

func TestIsArchiveOfRejectsZipContainersThatAreNotArchives(t *testing.T) {
	root := t.TempDir()
	docxPath := filepath.Join(root, "document.bin")
	writeZip(t, docxPath, map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8"?><Types/>`,
		"_rels/.rels":         `<Relationships/>`,
		"word/document.xml":   `<w:document/>`,
	})
	jarPath := filepath.Join(root, "library.bin")
	writeZip(t, jarPath, map[string]string{"META-INF/MANIFEST.MF": "Manifest-Version: 1.0"})

	archive := NewArchive()
	for _, path := range []string{docxPath, jarPath} {
		if archive.IsArchiveOf(context.Background(), path, "zip", "7z", "rar") {
			t.Fatalf("%s was classified as an archive", filepath.Base(path))
		}
	}
}

func writeZip(t *testing.T, path string, entries map[string]string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for name, content := range entries {
		entry, createErr := writer.Create(name)
		if createErr != nil {
			t.Fatal(createErr)
		}
		if _, writeErr := entry.Write([]byte(content)); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestArchiveHasSingleTopLevelDirectory(t *testing.T) {
	directory := t.TempDir()
	single := filepath.Join(directory, "single.zip")
	writeZip(t, single, map[string]string{
		"Root/file.txt": "value",
		"desktop.ini":   "ignored",
	})
	archive := NewArchive()
	got, err := archive.HasSingleTopLevelDirectory(context.Background(), single)
	if err != nil {
		t.Fatal(err)
	}
	if !got {
		t.Fatal("HasSingleTopLevelDirectory() = false")
	}

	multiple := filepath.Join(directory, "multiple.zip")
	writeZip(t, multiple, map[string]string{
		"Root/file.txt":  "value",
		"Other/file.txt": "value",
	})
	got, err = archive.HasSingleTopLevelDirectory(context.Background(), multiple)
	if err != nil {
		t.Fatal(err)
	}
	if got {
		t.Fatal("HasSingleTopLevelDirectory() = true")
	}
}

func TestArchiveExtractFlattensSingleRootAndUsesUniqueName(t *testing.T) {
	directory := t.TempDir()
	archivePath := filepath.Join(directory, "archive.zip")
	writeZip(t, archivePath, map[string]string{
		"Root/nested/file.txt": "contents",
	})
	target := filepath.Join(directory, "target")
	if err := os.MkdirAll(filepath.Join(target, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	var finalPercent int
	extracted, err := NewArchive().Extract(
		context.Background(),
		archivePath,
		target,
		ExtractOptions{},
		func(percent int, _ string) { finalPercent = percent },
	)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(extracted) != "nested (2)" {
		t.Fatalf("extracted path = %q", extracted)
	}
	content, err := os.ReadFile(filepath.Join(extracted, "file.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "contents" {
		t.Fatalf("content = %q", content)
	}
	if finalPercent != 100 {
		t.Fatalf("final progress = %d", finalPercent)
	}
}

func TestArchiveExtractCanKeepArchiveNamedRoot(t *testing.T) {
	directory := t.TempDir()
	archivePath := filepath.Join(directory, "pack.gz.zip")
	writeZip(t, archivePath, map[string]string{"Root/file.txt": "contents"})
	flatten := false
	extracted, err := NewArchive().Extract(
		context.Background(),
		archivePath,
		filepath.Join(directory, "target"),
		ExtractOptions{FlattenSingleRoot: &flatten},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(extracted) != "pack.gz" {
		t.Fatalf("extracted path = %q", extracted)
	}
	if _, err := os.Stat(filepath.Join(extracted, "Root", "file.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestArchiveExtractRejectsTraversalAndCleansTemp(t *testing.T) {
	directory := t.TempDir()
	archivePath := filepath.Join(directory, "unsafe.zip")
	writeZip(t, archivePath, map[string]string{"../escape.txt": "forbidden"})
	target := filepath.Join(directory, "target")
	_, err := NewArchive().Extract(context.Background(), archivePath, target, ExtractOptions{}, nil)
	if err == nil {
		t.Fatal("Extract() error = nil")
	}
	if _, statErr := os.Stat(filepath.Join(directory, "escape.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("escape file stat error = %v", statErr)
	}
	entries, readErr := os.ReadDir(target)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("target contains leftover entries: %v", entries)
	}
}

func TestArchiveExtractPasswords(t *testing.T) {
	for _, name := range []string{
		"plain.zip", "plain.7z", "plain.rar", "legacy.zip", "aes.zip",
		"headers.rar", "locked.rar", "headers.7z", "locked.7z", "stored.7z",
	} {
		t.Run(name, func(t *testing.T) {
			archive := NewArchive()
			path := filepath.Join("testdata", "viewer-archives", name)
			target := t.TempDir()
			if !archive.IsArchiveOf(t.Context(), path, filepath.Ext(name)) {
				t.Fatal("format detection failed")
			}
			var opts ExtractOptions
			if !strings.HasPrefix(name, "plain.") {
				for _, password := range []string{"", "wrong"} {
					opts.Password = password
					_, err := archive.Extract(t.Context(), path, target, opts, nil)
					want := ErrArchivePassword
					if password != "" {
						want = ErrArchivePasswordOrCorrupt
					}
					if !errors.Is(err, want) {
						t.Fatalf("password prompt = %v, want %v", err, want)
					}
					if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
						t.Fatalf("failed attempt left %v, %v", entries, err)
					}
				}
				opts.Password = "fixture"
			}
			root, err := archive.Extract(t.Context(), path, target, opts, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(root, "mod.ini"))
			if err != nil || string(got) != strings.Repeat("[Constants]\nglobal $toggle = 1\n", 32) {
				t.Fatalf("unexpected content (%d bytes): %v", len(got), err)
			}
		})
	}
}

func TestArchiveExtractMixedZIP(t *testing.T) {
	// The encrypted symlink precedes unencrypted Zstandard, Bzip2 and XZ entries.
	path := filepath.Join("testdata", "viewer-archives", "mixed.zip")
	archive := NewArchive()
	target := t.TempDir()
	_, err := archive.Extract(t.Context(), path, target, ExtractOptions{}, nil)
	if !errors.Is(err, ErrArchivePassword) {
		t.Errorf("encrypted link did not request a password: %v", err)
	}
	root, err := archive.Extract(t.Context(), path, target, ExtractOptions{Password: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"link":      "mod.ini",
		"mod.ini":   "mod.ini",
		"body.ib":   "body.ib",
		"color.dds": "color.dds",
	} {
		if got, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v, want %q", name, got, err, want)
		}
	}
}

func TestArchiveExtractLimitsAndCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mod.zip")
	writeZip(t, path, map[string]string{"a": "12", "b": "34"})
	for _, tc := range []struct {
		name    string
		options ExtractOptions
		want    error
	}{
		{"bytes", ExtractOptions{MaxBytes: 3}, ErrArchiveLimit},
		{"entries", ExtractOptions{MaxEntries: 1}, ErrArchiveLimit},
		{"cancel", ExtractOptions{MaxBytes: 4, MaxEntries: 2}, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := t.TempDir()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			_, err := NewArchive().Extract(ctx, path, target, tc.options, func(percent int, _ string) {
				if errors.Is(tc.want, context.Canceled) && percent > 1 && percent < 90 {
					cancel()
				}
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("extract error = %v, want %v", err, tc.want)
			}
			if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
				t.Fatalf("left %v, %v", entries, err)
			}
		})
	}
}
