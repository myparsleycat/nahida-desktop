package nzst

import (
	"bytes"
	"context"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestCopyWithMaxMemoryDecodesWithinOutputLimit(t *testing.T) {
	t.Parallel()
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := encoder.Close(); err != nil {
			t.Errorf("close encoder: %v", err)
		}
	}()

	payload := []byte("bounded Zstandard payload")
	var output bytes.Buffer
	count, err := CopyWithMaxMemory(
		context.Background(),
		&output,
		bytes.NewReader(encoder.EncodeAll(payload, nil)),
		int64(len(payload)-1),
		64<<20,
	)
	if err != nil {
		t.Fatal(err)
	}
	if count != int64(len(payload)) || output.Len() != len(payload) {
		t.Fatalf("decoded count=%d output=%d, want %d", count, output.Len(), len(payload))
	}
}

func TestCopyWithMaxMemoryHonorsCancellation(t *testing.T) {
	t.Parallel()
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := encoder.Close(); err != nil {
			t.Errorf("close encoder: %v", err)
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var output bytes.Buffer
	if _, err := CopyWithMaxMemory(ctx, &output, bytes.NewReader(encoder.EncodeAll([]byte("payload"), nil)), 1024, 64<<20); err == nil {
		t.Fatal("cancelled decode unexpectedly succeeded")
	}
}
