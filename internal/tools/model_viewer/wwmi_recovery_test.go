package modelviewer

import (
	"bytes"
	"encoding/binary"
	"image/color"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"

	"nahida.live/desktop/internal/appdata"
)

func TestWwmiRecoveryInspectorChargesRejectedCompressedOutput(t *testing.T) {
	t.Parallel()
	const budget = int64(1 << 20)
	root := t.TempDir()
	store, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := &modFiles{ctx: t.Context(), root: root, requested: root, store: store}
	t.Cleanup(func() { _ = files.close() })

	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = encoder.Close() }()

	first := filepath.Join(root, "Components-0 t=00000001.dds.nzst")
	oversized := bytes.Repeat([]byte("x"), int(budget)+1)
	if err := os.WriteFile(first, encoder.EncodeAll(oversized, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(root, "Components-0 t=00000002.dds.nzst")
	smallDDS := encodeWwmiUncompressedDDS(2, 2, []color.NRGBA{
		{R: 255, A: 255}, {G: 255, A: 255}, {B: 255, A: 255}, {R: 255, G: 255, B: 255, A: 255},
	})
	if err := os.WriteFile(second, encoder.EncodeAll(smallDDS, nil), 0o600); err != nil {
		t.Fatal(err)
	}

	inspect := newWwmiRecoveryInspectorWithBudget(files, t.Context(), root, budget)
	if hint := inspect("Components-0 t=00000001.dds"); hint != nil {
		t.Fatalf("oversized candidate hint = %#v, want nil", hint)
	}
	if hint := inspect("Components-0 t=00000002.dds"); hint != nil {
		t.Fatalf("candidate after exhausted decode budget = %#v, want nil", hint)
	}
	if files.bytes != 0 {
		t.Fatalf("ephemeral recovery charged %d retained bytes, want 0", files.bytes)
	}
	entries, err := os.ReadDir(files.stagingDir())
	if err != nil || len(entries) != 0 {
		t.Fatalf("inspection leftovers = %v, %v; want empty staging directory", entries, err)
	}
}

func TestRecoverWwmiDumpTexturesAllowsCompressedDDSBetween32And64MiB(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "Textures"), 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := &modFiles{ctx: t.Context(), root: root, requested: root, store: store}
	t.Cleanup(func() { _ = files.close() })

	const (
		maskFile      = "Textures/Components-0 t=11111111.dds"
		candidateFile = "Textures/Components-0 t=22222222.dds"
	)
	maskPixels := make([]color.NRGBA, 16*16)
	for index := range maskPixels {
		maskPixels[index] = color.NRGBA{R: 255, A: 255}
	}
	if err := os.WriteFile(
		filepath.Join(root, filepath.FromSlash(maskFile)),
		encodeWwmiUncompressedDDS(16, 16, maskPixels),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	largeDDS := encodeWwmiLargePaintedDDS()
	const wantDecodedSize = 33_554_580
	if len(largeDDS) != wantDecodedSize {
		t.Fatalf("large DDS size = %d, want %d", len(largeDDS), wantDecodedSize)
	}
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest))
	if err != nil {
		t.Fatal(err)
	}
	archive := encoder.EncodeAll(largeDDS, nil)
	_ = encoder.Close()
	if err := os.WriteFile(
		filepath.Join(root, filepath.FromSlash(candidateFile)+".nzst"),
		archive,
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	meshes := []modelViewerDirectMesh{{
		component:           "Component0",
		textureDefaultFile:  maskFile,
		textureDumpInferred: true,
	}}
	resources := []modelViewerResource{{Filename: candidateFile}}
	if err := recoverWwmiDumpTextures(files, t.Context(), root, meshes, resources, nil); err != nil {
		t.Fatal(err)
	}
	if got := meshes[0].textureDefaultFile; got != candidateFile {
		t.Fatalf("recovered diffuse = %q, want %q", got, candidateFile)
	}
	if files.bytes != 0 {
		t.Fatalf("ephemeral recovery charged %d retained bytes, want 0", files.bytes)
	}
}

func encodeWwmiLargePaintedDDS() []byte {
	const (
		width  = 2048
		height = 4096
	)
	header := make([]byte, 128)
	copy(header[:4], "DDS ")
	binary.LittleEndian.PutUint32(header[4:8], 124)
	binary.LittleEndian.PutUint32(header[8:12], 0x100f)
	binary.LittleEndian.PutUint32(header[12:16], height)
	binary.LittleEndian.PutUint32(header[16:20], width)
	binary.LittleEndian.PutUint32(header[20:24], width*4)
	binary.LittleEndian.PutUint32(header[76:80], 32)
	binary.LittleEndian.PutUint32(header[80:84], 0x41)
	binary.LittleEndian.PutUint32(header[88:92], 32)
	binary.LittleEndian.PutUint32(header[92:96], 0x00ff0000)
	binary.LittleEndian.PutUint32(header[96:100], 0x0000ff00)
	binary.LittleEndian.PutUint32(header[100:104], 0x000000ff)
	binary.LittleEndian.PutUint32(header[104:108], 0xff000000)
	binary.LittleEndian.PutUint32(header[108:112], 0x1000)

	data := make([]byte, 128+width*height*4+20)
	copy(data, header)
	for y := range height {
		for x := range width {
			offset := 128 + (y*width+x)*4
			data[offset] = 90
			data[offset+1] = byte(y * 255 / (height - 1))
			data[offset+2] = byte(x * 255 / (width - 1))
			data[offset+3] = 255
		}
	}
	return data
}
