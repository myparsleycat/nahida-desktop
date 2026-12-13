package modelviewer

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sync/errgroup"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/platform"
)

func TestModFilesResolvesOneCopyAndPrefersOriginal(t *testing.T) {
	root := t.TempDir()
	store, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := &modFiles{ctx: t.Context(), root: root, requested: root, store: store}
	t.Cleanup(func() { _ = files.close() })
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = encoder.Close() }()
	logical := filepath.Join(root, "Mesh.buf")
	payload := []byte("mesh bytes")
	if err := os.WriteFile(logical+".NZST", encoder.EncodeAll(payload, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	var paths [2]string
	var readers errgroup.Group
	for index := range paths {
		readers.Go(func() error {
			requested := logical
			if index == 1 {
				requested = filepath.Join(root, "mesh.BUF")
			}
			path, err := files.path(requested)
			paths[index] = path
			return err
		})
	}
	if err := readers.Wait(); err != nil {
		t.Fatal(err)
	}
	if !files.staged(paths[0]) || !platform.SamePathFold(paths[0], paths[1]) {
		t.Fatalf("concurrent reads resolved to %q and %q", paths[0], paths[1])
	}
	if data, err := files.readFile(logical); err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("restored contents = %q, %v", data, err)
	}
	if err := os.WriteFile(logical, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, err := files.readFile(logical); err != nil || string(data) != "original" {
		t.Fatalf("plain file did not take priority: %q, %v", data, err)
	}
}

func TestModFilesResolvesXXMIZstandardAssetsWithoutChangingSource(t *testing.T) {
	root := t.TempDir()
	store, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := &modFiles{ctx: t.Context(), root: root, requested: root, store: store}
	t.Cleanup(func() { _ = files.close() })

	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = encoder.Close() }()
	logical := filepath.Join(root, "Albedo.dds.zst")
	payload := []byte("decoded DDS bytes")
	encoded := encoder.EncodeAll(payload, nil)
	if err := os.WriteFile(logical, encoded, 0o600); err != nil {
		t.Fatal(err)
	}

	entries, err := files.readDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "Albedo.dds.zst" {
		t.Fatalf("directory entries = %v, want Albedo.dds.zst", entries)
	}

	resolved, err := files.path(logical)
	if err != nil {
		t.Fatal(err)
	}
	if !files.staged(resolved) || filepath.Ext(resolved) != ".dds" {
		t.Fatalf("resolved path = %q, want a staged .dds file", resolved)
	}
	if data, err := files.readFile(logical); err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("decoded contents = %q, %v", data, err)
	}
	if info, err := files.stat(logical); err != nil || info.Size() != int64(len(payload)) {
		t.Fatalf("decoded resource size = %v, %v; want %d", info, err, len(payload))
	}
	if source, err := os.ReadFile(logical); err != nil || !bytes.Equal(source, encoded) {
		t.Fatalf("compressed source was modified: %v", err)
	}
}

func TestModFilesInspectionRestoreIsBoundedAndEphemeral(t *testing.T) {
	root := t.TempDir()
	store, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := &modFiles{ctx: t.Context(), root: root, requested: root, store: store}
	t.Cleanup(func() { _ = files.close() })

	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = encoder.Close() }()

	limit := int64(1 << 20)
	oversized := filepath.Join(root, "Oversized.dds.zst")
	oversizedBytes := encoder.EncodeAll(bytes.Repeat([]byte("x"), int(limit)+1), nil)
	if err := os.WriteFile(oversized, oversizedBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, decodedBytes, err := files.inspectionPath(t.Context(), oversized, limit); !errors.Is(err, errModelViewerInspectionLimit) {
		t.Fatalf("oversized inspection error = %v, want inspection limit", err)
	} else if decodedBytes != limit+1 {
		t.Fatalf("oversized inspection decoded %d bytes, want %d to account for rejected output", decodedBytes, limit+1)
	}
	if files.bytes != 0 {
		t.Fatalf("inspection charged %d retained bytes, want 0", files.bytes)
	}
	if used, failure := files.restorationStatus(); used || failure != nil {
		t.Fatalf("inspection changed restoration status: used=%t failure=%v", used, failure)
	}
	entries, err := os.ReadDir(files.stagingDir())
	if err != nil || len(entries) != 0 {
		t.Fatalf("rejected inspection files = %v, %v; want empty staging directory", entries, err)
	}

	payload := []byte("short-lived texture inspection")
	logical := filepath.Join(root, "Small.dds.zst")
	if err := os.WriteFile(logical, encoder.EncodeAll(payload, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	path, cleanup, decodedBytes, err := files.inspectionPath(t.Context(), logical, int64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	if decodedBytes != int64(len(payload)) {
		t.Fatalf("inspection decoded %d bytes, want %d", decodedBytes, len(payload))
	}
	decoded, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(decoded, payload) {
		t.Fatalf("inspection bytes = %q, %v", decoded, err)
	}
	cleanup()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inspection output still exists after cleanup: %v", err)
	}
	if files.bytes != 0 {
		t.Fatalf("successful inspection charged %d retained bytes, want 0", files.bytes)
	}
}

func TestModelViewerCompressedResourceExtensionAndStem(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		extension string
		stem      string
	}{
		{name: "Body.buf.zst", extension: ".buf", stem: "Body"},
		{name: "Mesh.vb.zst", extension: ".vb", stem: "Mesh"},
		{name: "Indices.ib.zst", extension: ".ib", stem: "Indices"},
		{name: "Diffuse.DDS.ZST", extension: ".dds", stem: "Diffuse"},
	}
	for _, test := range tests {
		if got := modelViewerResourceExtension(test.name); got != test.extension {
			t.Errorf("compressed resource extension for %q = %q, want %q", test.name, got, test.extension)
		}
		if got := modelViewerResourceStem(test.name); got != test.stem {
			t.Errorf("compressed resource stem for %q = %q, want %q", test.name, got, test.stem)
		}
	}
}

func TestModFilesRejectsEscapingJunctionAndDiscardsCorruptOutput(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	store, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := &modFiles{ctx: t.Context(), root: root, requested: root, store: store}
	t.Cleanup(func() { _ = files.close() })
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = encoder.Close() }()
	encoded := encoder.EncodeAll(bytes.Repeat([]byte("buffer bytes"), 8192), nil)
	if err := os.WriteFile(filepath.Join(outside, "asset.buf.nzst"), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "Assets")
	createViewerDirectoryLink(t, "junction", outside, link)
	if _, err := files.path(filepath.Join(link, "asset.buf")); err == nil ||
		!strings.Contains(err.Error(), "outside the resource folder") {
		t.Fatalf("escaped archive: %v", err)
	}
	bad := filepath.Join(root, "bad.buf")
	encoded[len(encoded)-1] ^= 1
	if err := os.WriteFile(bad+".nzst", encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	if path, err := files.path(bad); err == nil || path != "" {
		t.Fatalf("corrupt archive resolved to %q, %v", path, err)
	}
	if entries, err := os.ReadDir(files.stagingDir()); err != nil || len(entries) != 0 {
		t.Fatalf("incomplete decoded files = %v, %v", entries, err)
	}
	if _, err := os.Stat(bad); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("corrupt archive created an original file: %v", err)
	}
}
