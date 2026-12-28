package modelviewer

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestViewerLuminanceMaterial(t *testing.T) {
	t.Parallel()
	data := append(makeDdsHeader(3, 2), 1, 2, 3, 0, 4, 5, 6, 0)
	for offset, value := range map[int]uint32{8: 0x100f, 20: 4, 76: 32, 80: 0x20000, 88: 8, 92: 255} {
		binary.LittleEndian.PutUint32(data[offset:], value)
	}
	path := filepath.Join(t.TempDir(), "mask.dds")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := goDDS.inspect(t.Context(), path)
	if err != nil || info.Format != "r8-unorm" {
		t.Errorf("material metadata = %+v, %v", info, err)
	}
	dds, err := ParseDDS(data)
	if err != nil {
		t.Fatal(err)
	}
	if dds.Format != 61 || dds.Pitches[0] != 4 || dds.Mips[0][dds.Pitches[0]] != 4 {
		t.Fatalf("material rows = %+v", dds)
	}
	if _, err = ParseDDS(data[:len(data)-1]); err == nil {
		t.Fatal("accepted truncated last row")
	}
	if err := os.WriteFile(path, data[:len(data)-1], 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := goDDS.inspect(t.Context(), path); err == nil {
		t.Fatal("accepted truncated material at inspection")
	}
}
