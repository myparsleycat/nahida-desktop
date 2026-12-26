package modelviewer

import (
	"os"
	"path/filepath"
	"testing"
)

func TestModelViewerAppendedOffsets(t *testing.T) {
	const text = `stride: 8
element[0]:
  SemanticName: BLENDINDICES
  SemanticIndex: 0
  Format: R8_UINT
  InputSlot: 0
  AlignedByteOffset: 0
  InputSlotClass: per-vertex
  InstanceDataStepRate: 0
element[1]:
  SemanticName: COLOR
  SemanticIndex: 0
  Format: R8G8B8A8_UNORM
  InputSlot: 0
  AlignedByteOffset: append
  InputSlotClass: per-vertex
  InstanceDataStepRate: 0`
	for _, tc := range []struct {
		file   string
		offset int
	}{{"Body.fmt", 1}, {"Body-vb0.txt", 4}} {
		t.Run(tc.file, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, tc.file), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			layout, err := loadModelViewerFmt(nil, dir, dir, modelViewerIbResource{Filename: "Body.ib"}, 8, "mihoyo")
			if err != nil {
				t.Fatal(err)
			}
			if len(layout.Elements) != 2 || layout.Elements[1].AlignedByteOffset != tc.offset {
				t.Fatalf("want COLOR at byte %d, got %+v", tc.offset, layout.Elements)
			}
		})
	}
}

func TestLoadModelViewerFmtPrefersLocal(t *testing.T) {
	modDir, assetDir := t.TempDir(), t.TempDir()
	text := "stride: 12\ntopology: trianglelist\nformat: DXGI_FORMAT_R16_UINT\nelement[0]:\n SemanticName: POSITION\n Format: DXGI_FORMAT_R32G32B32_FLOAT\n AlignedByteOffset: 0"
	if err := os.WriteFile(filepath.Join(modDir, "Body.fmt"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	layout, err := loadModelViewerFmt(nil,
		modDir,
		assetDir,
		modelViewerIbResource{Filename: "Body.ib", Format: "DXGI_FORMAT_R16_UINT"},
		12,
		"mihoyo",
	)
	if err != nil || layout.Stride != 12 || len(layout.Elements) != 1 {
		t.Fatalf("layout=%#v err=%v", layout, err)
	}
}
