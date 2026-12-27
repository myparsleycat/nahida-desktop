package frameanalysis

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"io"
	"math"
	"strings"
	"testing"

	"nahida.live/desktop/internal/meshfmt"
)

func TestInspectMesh(t *testing.T) {
	for _, api := range []string{"D3D11", "D3D12", "Vulkan"} {
		t.Run(api, func(t *testing.T) {
			log := "000001 DrawIndexed(IndexCount:3, StartIndexLocation:1, BaseVertexLocation:-2)\n"
			if api != "D3D11" {
				log = api + ": commands in recording order\n" + log
			}
			idx, err := Parse(t.Context(), strings.NewReader(log))
			if err != nil {
				t.Fatal(err)
			}
			header := `byte offset: 8
stride: 16
topology: trianglelist
element[0]:
  SemanticName: POSITION
  SemanticIndex: 0
  Format: DXGI_FORMAT_R32G32B32_FLOAT
  InputSlot: 0
  AlignedByteOffset: 0
element[1]:
  SemanticName: COLOR
  InputSlot: 1
  Format: R8_UINT
  AlignedByteOffset: 1
element[2]:
  SemanticName: TEXCOORD
  InputSlot: 0
  Format: R16G16_FLOAT
  AlignedByteOffset: append

vertex-data:
`
			if api == "Vulkan" {
				header = strings.Replace(header, "POSITION", "ATTRIBUTE", 1)
			}
			vb := make([]byte, 64)
			for i, p := range [][3]float32{{0, 0, 0}, {1, 0, 1}, {0, 2, 0}, {55, 55, 55}} {
				for j, v := range p {
					binary.LittleEndian.PutUint32(vb[i*16+j*4:], math.Float32bits(v))
				}
			}
			binary.LittleEndian.PutUint16(vb[16+12:], 0x4000)
			binary.LittleEndian.PutUint16(vb[32+14:], 0x3c00)
			ib := []byte{5, 0, 2, 0, 3, 0, 4, 0}
			if api == "D3D11" {
				ib = append([]byte{9, 0}, ib...)
				vb = append(make([]byte, 8), vb...)
			}
			files := map[string][]byte{
				"vb0.txt": []byte(header),
				"vb0.buf": vb,
				"ib.buf":  ib,
				"ib.txt":  []byte("byte offset: 2\nformat: DXGI_FORMAT_R16_UINT\n"),
			}
			for name, data := range files {
				idx.Attach("000001-"+name, int64(len(data)))
			}
			if err = idx.Finalize(); err != nil {
				t.Fatal(err)
			}
			read := func(f File, fn func(io.ReaderAt) error) error {
				return fn(bytes.NewReader(files[strings.TrimPrefix(f.Name, "000001-")]))
			}
			o := BufferOptions{Draw: "000001", Preview: "uv", MaxEdge: 96}
			if api == "Vulkan" {
				o.Overrides = []SemanticOverride{{Semantic: "POSITION"}}
			}
			report, data, err := idx.InspectBuffer(t.Context(), o, read)
			if err != nil {
				t.Fatal(err)
			}
			if report.Triangles != 1 || report.UniqueVertices != 3 || report.BaseVertex != -2 ||
				len(report.Streams) != 2 {
				t.Fatalf("draw range: %+v", report)
			}
			attrs := report.Streams[1].Attributes
			if len(attrs) != 2 || len(attrs[0].Center) != 3 || attrs[0].Center[1] != 1 || attrs[1].Outside != 1 ||
				attrs[1].AlignedByteOffset != 12 {
				t.Fatalf("layout: %+v", attrs)
			}
			img, err := png.Decode(bytes.NewReader(data))
			if err != nil || img.Bounds().Dx() != 96 {
				t.Fatalf("UV preview: %v", err)
			}
			edges := 0
			for y := range 96 {
				if img.At(48, y) != img.At(0, 0) {
					edges++
				}
			}
			if edges != 2 {
				t.Fatalf("expected a horizontal and a diagonal edge, got %d intersections", edges)
			}
		})
	}
}

func TestRejectUnsupportedFormat(t *testing.T) {
	o := BufferOptions{}
	s := BufferStream{Slot: "vb0", Stride: 4}
	l := meshfmt.Layout{Elements: []meshfmt.Element{{Format: "R8G8B8A8_UNORM_SRGB", SemanticName: "COLOR"}}}
	if err := o.attributesFor("D3D11", 0, l, &s); err == nil {
		t.Fatal("sRGB was silently interpreted as linear UNORM")
	}
}
