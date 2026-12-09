package modelviewer

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"

	"nahida.live/desktop/internal/appdata"
)

func TestModelViewerCompressedTextureFilenameRecognition(t *testing.T) {
	t.Parallel()
	for _, filename := range []string{
		"Diffuse.dds", "Diffuse.dds.zst", "Diffuse.PNG.ZST", "Diffuse.jpg",
	} {
		if !hashImageExtRE.MatchString(filename) {
			t.Errorf("hash image extension did not accept %q", filename)
		}
	}
	for _, filename := range []string{"Mesh.buf.zst", "Diffuse.dds.zst", "Diffuse.DDS.ZST"} {
		if got := modelViewerResourceExtension(filename); got == "" {
			t.Errorf("compressed resource extension missing for %q", filename)
		}
	}
	if got := modelViewerResourceExtension("Diffuse.dds.zst"); got != ".dds" {
		t.Fatalf("compressed DDS extension = %q", got)
	}
	if !wwmiRecoveryFileRE.MatchString("Components-0-1 t=beef1234.dds.zst") {
		t.Fatal("WWMI recovery matcher rejected a compressed DDS dump")
	}
}

func TestPeekImageAreaReadsCompressedDDSResource(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := &modFiles{ctx: t.Context(), root: root, requested: root, store: store}
	t.Cleanup(func() { _ = files.close() })

	header := make([]byte, 148)
	copy(header[:4], "DDS ")
	binary.LittleEndian.PutUint32(header[4:8], 124)
	binary.LittleEndian.PutUint32(header[8:12], 0x1007)
	binary.LittleEndian.PutUint32(header[12:16], 16)
	binary.LittleEndian.PutUint32(header[16:20], 32)
	binary.LittleEndian.PutUint32(header[76:80], 32)
	binary.LittleEndian.PutUint32(header[80:84], 0x4)
	copy(header[84:88], "DX10")
	binary.LittleEndian.PutUint32(header[128:132], 29)

	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = encoder.Close() }()
	path := filepath.Join(root, "Textures", "Diffuse.dds.zst")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encoder.EncodeAll(header, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := peekImageArea(viewerResourcePath(files, root, "Textures/Diffuse.dds.zst")); got != 32*16 {
		t.Fatalf("compressed DDS area = %d, want %d", got, 32*16)
	}
}

