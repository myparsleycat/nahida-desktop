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

func writeModelViewerZstdTestFrames(t *testing.T, path string, frames ...[]byte) []byte {
	t.Helper()
	var compressed, decoded []byte
	for _, frame := range frames {
		encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
		if err != nil {
			t.Fatal(err)
		}
		compressed = append(compressed, encoder.EncodeAll(frame, nil)...)
		if err := encoder.Close(); err != nil {
			t.Fatal(err)
		}
		decoded = append(decoded, frame...)
	}
	if err := os.WriteFile(path, compressed, 0o600); err != nil {
		t.Fatal(err)
	}
	return decoded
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

func TestModelViewerZstdDecodedSizeUsesExpandedBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Large.buf.zst")
	source := bytes.Repeat([]byte{0x5a}, 1<<20)
	writeModelViewerZstdTestFile(t, path, source)

	size, err := modelViewerResourceDecodedSize(context.Background(), path, int64(len(source)))
	if err != nil {
		t.Fatal(err)
	}
	if size != int64(len(source)) {
		t.Fatalf("decoded size = %d, want %d", size, len(source))
	}
	if _, err := modelViewerResourceDecodedSize(context.Background(), path, int64(len(source)-1)); err == nil {
		t.Fatal("resource exceeding the decoded size limit was accepted")
	}
}

func TestModelViewerZstdPrefixReadDoesNotPopulateBufferCache(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Header.buf.zst")
	source := bytes.Repeat([]byte{0, 1, 2, 3, 4, 5}, 32<<10)
	writeModelViewerZstdTestFile(t, path, source)

	want := source[:24]
	got, err := modelViewerReadResourcePrefix(context.Background(), path, len(want), int64(len(source)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("resource prefix = %v, want %v", got, want)
	}

	cache := newModelViewerBufferCache(context.Background())
	size, err := cache.resourceSize(path)
	if err != nil {
		t.Fatal(err)
	}
	if size != int64(len(source)) {
		t.Fatalf("cached resource size = %d, want %d", size, len(source))
	}
	if len(cache.files) != 0 {
		t.Fatalf("size-only probe retained %d files in the buffer cache", len(cache.files))
	}
}

func TestModelViewerReadZstdResourceEnforcesSeparateLimits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Bounded.buf.zst")
	source := bytes.Repeat([]byte{0x4a, 0x7b}, 32<<10)
	writeModelViewerZstdTestFile(t, path, source)

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := modelViewerReadResourceFileWithLimits(
		context.Background(), path, info.Size(), int64(len(source)),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, source) {
		t.Fatal("expanded resource differs from its source")
	}
	if _, err := modelViewerReadResourceFileWithLimits(
		context.Background(), path, info.Size(), int64(len(source)-1),
	); err == nil {
		t.Fatal("resource exceeding the expanded limit was accepted")
	}
	if _, err := modelViewerReadResourceFileWithLimits(
		context.Background(), path, info.Size()-1, int64(len(source)),
	); err == nil {
		t.Fatal("resource exceeding the compressed limit was accepted")
	}
}

func TestModelViewerZstdDecodedLimitAppliesAcrossConcatenatedFrames(t *testing.T) {
	dir := t.TempDir()
	const limit = 64 << 10
	first := bytes.Repeat([]byte{0x31}, 40<<10)
	second := bytes.Repeat([]byte{0x72}, 40<<10)
	overPath := filepath.Join(dir, "over-limit.buf.zst")
	writeModelViewerZstdTestFrames(t, overPath, first, second)

	if _, err := modelViewerReadResourceFileWithLimits(context.Background(), overPath, limit, limit); err == nil {
		t.Fatal("resource whose concatenated frames exceed the decoded limit was accepted")
	}
	if _, err := modelViewerResourceDecodedSize(context.Background(), overPath, limit); err == nil {
		t.Fatal("decoded-size probe accepted concatenated frames above the limit")
	}

	exactFirst := bytes.Repeat([]byte{0x13}, 32<<10)
	exactSecond := bytes.Repeat([]byte{0x27}, 32<<10)
	exactPath := filepath.Join(dir, "exact-limit.buf.zst")
	want := writeModelViewerZstdTestFrames(t, exactPath, exactFirst, exactSecond)
	got, err := modelViewerReadResourceFileWithLimits(context.Background(), exactPath, limit, limit)
	if err != nil {
		t.Fatalf("read exact-limit concatenated frames: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("concatenated frames did not expand to the expected bytes")
	}
	size, err := modelViewerResourceDecodedSize(context.Background(), exactPath, limit)
	if err != nil {
		t.Fatalf("measure exact-limit concatenated frames: %v", err)
	}
	if size != limit {
		t.Fatalf("decoded size = %d, want %d", size, limit)
	}
}

func TestModelViewerComputeSourceContextStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, ok := modelViewerComputeSourceContext(ctx, t.TempDir(), modelViewerResource{
		Name: "MeshPosition", Filename: "Mesh.buf.zst", Stride: 4,
	})
	if ok {
		t.Fatal("compute source was discovered after cancellation")
	}
}
