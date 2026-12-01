package mod

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"nahida.live/desktop/internal/mod/metadata"
)

func TestWriteDownloadMetadataToPathsWritesOncePerDirectory(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	for _, dir := range []string{first, second} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	filePath := filepath.Join(first, "mod.ini")
	if err := os.WriteFile(filePath, []byte("mod"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(first, "nhd.json"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A loose file lands in a folder that existed before: its tool records and
	// settings stay, and the download keys of an earlier download go.
	group := filepath.Join(root, "group")
	if err := os.MkdirAll(group, 0o755); err != nil {
		t.Fatal(err)
	}
	looseFile := filepath.Join(group, "extra.ini")
	if err := os.WriteFile(looseFile, []byte("mod"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := metadata.Write(group, []byte(`{"liquidEmitter":{"modKey":"0123456789ab"},"mod":{"id":1}}`)); err != nil {
		t.Fatal(err)
	}

	created := 0
	paths := []string{first, filePath, second, looseFile}
	if err := writeDownloadMetadataToPaths(paths, nil, func() metadata.DirectDownload {
		created++
		return metadata.DirectDownload{
			ID:           uuid.NewString(),
			Source:       metadata.DirectSource,
			DownloadedAt: "2025-01-01T00:00:00Z",
		}
	}); err != nil {
		t.Fatal(err)
	}
	if created != 3 {
		t.Fatalf("created metadata = %d, want 3", created)
	}
	var merged map[string]json.RawMessage
	if raw, err := metadata.Read(group); err != nil || json.Unmarshal(raw, &merged) != nil ||
		merged["liquidEmitter"] == nil || merged["mod"] != nil {
		t.Fatalf("metadata in %s = %s, %v", group, raw, err)
	}
	ids := map[string]bool{}
	for _, dir := range []string{first, second, group} {
		raw, err := metadata.Read(dir)
		if err != nil {
			t.Fatal(err)
		}
		var document metadata.DirectDownload
		if err := json.Unmarshal(raw, &document); err != nil || document.Source != metadata.DirectSource ||
			document.DownloadedAt != "2025-01-01T00:00:00Z" || document.ID == "" || ids[document.ID] {
			t.Fatalf("metadata in %s = %s, %v", dir, raw, err)
		}
		ids[document.ID] = true
	}
	if matches, err := filepath.Glob(filepath.Join(root, "*", "nhd.json.backup-*")); err != nil || len(matches) != 0 {
		t.Fatalf("metadata backups = %v, %v", matches, err)
	}
}
