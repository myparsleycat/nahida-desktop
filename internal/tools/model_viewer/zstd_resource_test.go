package modelviewer

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func writeModelViewerZstdTestFile(t *testing.T, path string, source []byte) {
	t.Helper()
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	compressed := encoder.EncodeAll(source, nil)
	if err := encoder.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, compressed, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestModelViewerZstdResourceNamesKeepOriginalExtensions(t *testing.T) {
	tests := []struct {
		name      string
		extension string
		stem      string
	}{
		{name: "Body.buf.zst", extension: ".buf", stem: "Body"},
		{name: "Indices.IB.ZST", extension: ".ib", stem: "Indices"},
		{name: "Diffuse.dds.zst", extension: ".dds", stem: "Diffuse"},
		{name: "Plain.vb", extension: ".vb", stem: "Plain"},
	}
	for _, test := range tests {
		if got := modelViewerResourceExtension(test.name); got != test.extension {
			t.Errorf("modelViewerResourceExtension(%q) = %q, want %q", test.name, got, test.extension)
		}
		if got := modelViewerResourceStem(test.name); got != test.stem {
			t.Errorf("modelViewerResourceStem(%q) = %q, want %q", test.name, got, test.stem)
		}
	}
}

func TestModelViewerComputeSourceAndRecordsReadZstdBuffers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Mesh.buf.zst")
	sourceBytes := []byte{
		1, 2, 3, 4,
		5, 6, 7, 8,
	}
	writeModelViewerZstdTestFile(t, path, sourceBytes)

	source, ok := modelViewerComputeSource(dir, modelViewerResource{
		Name: "MeshPosition", Filename: "Mesh.buf.zst", Stride: 4,
	})
	if !ok {
		t.Fatal("compressed compute resource was not discovered")
	}
	if source.ByteLength != int64(len(sourceBytes)) {
		t.Fatalf("compute source byte length = %d, want %d", source.ByteLength, len(sourceBytes))
	}

	got, err := readModelViewerComputeRecords(context.Background(), source, nil, 2, false)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, sourceBytes) {
		t.Fatalf("compute records = %v, want %v", got, sourceBytes)
	}
}

func TestModelViewerReadZstdResourceIsBoundedAndDoesNotModifySource(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Body.buf.zst")
	source := bytes.Repeat([]byte{1, 2, 3, 4}, 4096)
	writeModelViewerZstdTestFile(t, path, source)

	got, err := modelViewerReadResourceFile(context.Background(), path, int64(len(source)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, source) {
		t.Fatal("expanded resource differs from its source")
	}
	if _, err := modelViewerReadResourceFile(context.Background(), path, int64(len(source)-1)); err == nil {
		t.Fatal("resource exceeding the decoded size limit was accepted")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("compressed source was modified or removed: %v", err)
	}
}
