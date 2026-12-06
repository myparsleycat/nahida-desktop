package modelviewer

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestInterleaveModelViewerBuffersRejectsInvalidLengthsAndCounts(t *testing.T) {
	if _, _, _, err := interleaveModelViewerBuffers([][]byte{make([]byte, 41)}, []int{40}); err == nil {
		t.Fatal("non-divisible position buffer length succeeded")
	}
	if _, _, _, err := interleaveModelViewerBuffers(
		[][]byte{make([]byte, 80), make([]byte, 32)},
		[]int{40, 32},
	); err == nil {
		t.Fatal("mismatched vertex counts succeeded")
	}
}

func TestModelViewerResourceGrouping(t *testing.T) {
	if got := parseModelViewerMihoyoResourceName(
		"BodyPosition.1",
	); got == nil || got.Key != "Body.1" ||
		got.Kind != "position" {
		t.Fatalf("mihoyo = %#v", got)
	}
	if got := parseModelViewerWwmiResourceName(
		"BodyTexCoordBuffer.2",
	); got == nil || got.Key != "BodyIndexBuffer.2" ||
		got.Kind != "texcoord" {
		t.Fatalf("wwmi = %#v", got)
	}
	dir := t.TempDir()
	files := map[string][]byte{"pos.buf": {1, 2, 3, 4}, "blend.buf": {5, 6}, "uv.buf": {7, 8, 9, 10}}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	resources := []modelViewerResource{
		{Name: "BodyPosition", Filename: "pos.buf", Stride: 2},
		{Name: "BodyBlend", Filename: "blend.buf", Stride: 1},
		{Name: "BodyTexcoord", Filename: "uv.buf", Stride: 2},
	}
	groups, err := collectModelViewerMihoyoGroups(dir, resources, newModelViewerBufferCache(context.Background()), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].Stride != 5 || !bytes.Equal(groups[0].VB, []byte{1, 2, 5, 7, 8, 3, 4, 6, 9, 10}) {
		t.Fatalf("groups = %#v", groups)
	}
}

func TestCollectModelViewerMihoyoGroupsReadsZstdBuffers(t *testing.T) {
	dir := t.TempDir()
	files := map[string][]byte{
		"pos.buf.zst":   {1, 2, 3, 4},
		"blend.buf.zst": {5, 6},
		"uv.buf.zst":    {7, 8, 9, 10},
	}
	for name, data := range files {
		writeModelViewerZstdTestFile(t, filepath.Join(dir, name), data)
	}
	resources := []modelViewerResource{
		{Name: "BodyPosition", Filename: "pos.buf.zst", Stride: 2},
		{Name: "BodyBlend", Filename: "blend.buf.zst", Stride: 1},
		{Name: "BodyTexcoord", Filename: "uv.buf.zst", Stride: 2},
	}
	groups, err := collectModelViewerMihoyoGroups(
		dir, resources, newModelViewerBufferCache(context.Background()), nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].Stride != 5 ||
		!bytes.Equal(groups[0].VB, []byte{1, 2, 5, 7, 8, 3, 4, 6, 9, 10}) {
		t.Fatalf("groups = %#v", groups)
	}
}

func TestCollectModelViewerMihoyoGroupsSkipsInterleaveValidationErrors(t *testing.T) {
	dir := t.TempDir()
	files := map[string][]byte{
		"bad-pos.buf":   make([]byte, 41),
		"bad-blend.buf": make([]byte, 32),
		"bad-uv.buf":    make([]byte, 20),
		"pos.buf":       {1, 2, 3, 4},
		"blend.buf":     {5, 6},
		"uv.buf":        {7, 8, 9, 10},
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	resources := []modelViewerResource{
		{Name: "HairPosition", Filename: "bad-pos.buf", Stride: 40},
		{Name: "HairBlend", Filename: "bad-blend.buf", Stride: 32},
		{Name: "HairTexcoord", Filename: "bad-uv.buf", Stride: 20},
		{Name: "BodyPosition", Filename: "pos.buf", Stride: 2},
		{Name: "BodyBlend", Filename: "blend.buf", Stride: 1},
		{Name: "BodyTexcoord", Filename: "uv.buf", Stride: 2},
	}
	groups, err := collectModelViewerMihoyoGroups(dir, resources, newModelViewerBufferCache(context.Background()), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].Key != "Body" {
		t.Fatalf("groups = %#v", groups)
	}
}

func TestCollectModelViewerMihoyoGroupsPropagatesReadErrors(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"pos.buf", "blend.buf", "uv.buf"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	resources := []modelViewerResource{
		{Name: "BodyPosition", Filename: "pos.buf", Stride: 40},
		{Name: "BodyBlend", Filename: "blend.buf", Stride: 32},
		{Name: "BodyTexcoord", Filename: "uv.buf", Stride: 20},
	}
	if _, err := collectModelViewerMihoyoGroups(
		dir,
		resources,
		newModelViewerBufferCache(context.Background()),
		nil,
	); err == nil {
		t.Fatal("unreadable vertex buffers succeeded")
	}
}

func TestInferModelViewerWWMILayoutUsesInterleaveOrder(t *testing.T) {
	resources := []modelViewerResource{
		{Name: "ColorBuffer", Stride: 4, Format: "DXGI_FORMAT_R8G8B8A8_UNORM"},
		{Name: "PositionBuffer", Stride: 12, Format: "DXGI_FORMAT_R32G32B32_FLOAT"},
		{Name: "TexCoordBuffer", Stride: 16, Format: "DXGI_FORMAT_R16G16_FLOAT"},
		{Name: "BlendBuffer", Stride: 8, Format: "DXGI_FORMAT_R8_UINT"},
		{Name: "VectorBuffer", Stride: 8, Format: "DXGI_FORMAT_R8G8B8A8_SNORM"},
	}
	layout, err := inferModelViewerFmtLayout(
		modelViewerBufferGroup{Key: "IndexBuffer", Stride: 48},
		resources,
		"wwmi",
		"DXGI_FORMAT_R32_UINT",
	)
	if err != nil {
		t.Fatal(err)
	}
	normal := findModelViewerElement(layout, "NORMAL", -1)
	texcoord := findModelViewerElement(layout, "TEXCOORD", 0)
	if normal == nil || normal.AlignedByteOffset != 16 || normal.Format != "DXGI_FORMAT_R8G8B8A8_SNORM" {
		t.Fatalf("normal = %#v", normal)
	}
	if texcoord == nil || texcoord.AlignedByteOffset != 32 {
		t.Fatalf("texcoord = %#v", texcoord)
	}
	vb := make([]byte, layout.Stride)
	copy(vb[28:32], []byte{64, 128, 192, 255})
	geometry, err := extractModelViewerGeometry(vb, layout.Stride, layout, []uint32{0, 0, 0},
		modelViewerGeometryOptions{includeColors: modelViewerWWMIProfile.traits().vertexColors}, nil)
	if err != nil || geometry == nil ||
		!bytes.Equal(modelViewerColorBytes(geometry.Color0), []byte{64, 128, 192, 255}) {
		t.Fatalf("WWMI vertex colors: geometry=%+v error=%v", geometry, err)
	}
}
