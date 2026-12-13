package ui

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unsafe"

	modelviewer "nahida.live/desktop/internal/tools/model_viewer"

	"nahida.live/desktop/internal/d3dtest"
)

func TestRecordMorphDirections(t *testing.T) {
	const entry = `
RWStructuredBuffer<float4> samples : register(u0);
[numthreads(1,1,1)]
void main(uint3 id : SV_DispatchThreadID) {
    VSIn vertex = (VSIn)0;
    vertex.pos = float3(4,0,0);
    vertex.nextPos = float3(0,0,0);
    vertex.normal = float3(1,0,0);
    vertex.nextNormal = float3(0,1,0);
    vertex.tangent = float4(0,1,0,-1);
    vertex.nextTangent = float4(1,0,0,1);
    float weight = id.x == 0 ? 0.25 : 0.5;
    vertex = morph(vertex, weight, id.x == 2 ? 1 : 2);
    samples[id.x] = float4(vertex.pos.x, vertex.normal.x, vertex.tangent.x, vertex.tangent.w);
}
`
	path := filepath.Join(t.TempDir(), "record_morph.hlsl")
	if err := os.WriteFile(path, []byte(string(modelViewerHLSL)+entry), 0o600); err != nil {
		t.Fatal(err)
	}
	code, err := d3dtest.Compile(path)
	if err != nil {
		t.Fatal(err)
	}
	device := d3dtest.NewDevice(t)
	output := device.Structured(make([]byte, 3*16), 16)
	device.Dispatch(
		device.Shader(code),
		d3dtest.Bindings{UAV: map[int]unsafe.Pointer{0: output.UAV()}},
		[3]int{3, 1, 1},
	)
	words := d3dtest.Words(device.Read(output))
	for i, want := range []float64{3, 0.75, 0.25, -1, 2, 0.5, 0.5, 1, 2, math.Sqrt(0.5), math.Sqrt(0.5), 1} {
		got := float64(math.Float32frombits(words[i]))
		if math.Abs(got-want) > 1e-5 || math.IsNaN(got) {
			t.Fatalf("sample[%d] = %g, want %g", i, got, want)
		}
	}
}

func TestRecordMeshUsesBothTangentStreams(t *testing.T) {
	const stride = 56
	frames := make([]byte, 2*stride)
	for frame := range 2 {
		data := frames[frame*stride:]
		binary.LittleEndian.PutUint32(data, math.Float32bits(float32(frame)))
		binary.LittleEndian.PutUint32(data[12:], math.Float32bits(1))
		binary.LittleEndian.PutUint32(data[24:], math.Float32bits(1))
		binary.LittleEndian.PutUint32(data[40+4*(frame+1):], math.Float32bits(1))
		binary.LittleEndian.PutUint32(data[52:], math.Float32bits(float32(1-2*frame)))
	}
	bank := map[string][]byte{"base": frames[:stride], "map": make([]byte, 4), "frames": frames}
	source := func(key string, stride int) modelviewer.ModelViewerComputeBinarySource {
		return modelviewer.ModelViewerComputeBinarySource{URL: key, ByteLength: int64(len(bank[key])), Stride: stride}
	}
	kernel, err := modelviewer.NewComputeDeformer(t.Context(), modelviewer.ModelViewerComputeDeformerTransport{
		Kind: "vertex_frame_records_v1", VertexCount: 1, RecordTracks: []modelviewer.ModelViewerRecordTrack{
			{Base: source("base", stride), Frames: source("frames", stride), Map: source("map", 4), FrameCount: 2},
		},
	}, func(_ context.Context, key string) ([]byte, error) { return bank[key], nil })
	if err != nil {
		t.Fatal(err)
	}
	meshes := []viewerComputeMesh{
		{
			recordStride: stride,
			recordMorph:  viewerRecordMorphLinear,
			hasTangents:  true,
			vertexCount:  1,
			extra:        make([]byte, viewerVertexExtraStride),
		},
	}
	mesh := &viewerMesh{pinned: true}
	c := &viewerCompute{kernel: kernel, meshes: meshes, scene: &viewerScene{meshes: []*viewerMesh{mesh}}}
	var v ModelViewer
	var upload viewerMeshUpload
	for i := range 2 {
		if err := c.computeFrame(i, 0, nil); err != nil {
			t.Fatal(err)
		}
		r := c.pending[0]
		if !r.tangentUsable || !slices.Equal(r.extra[:16], frames[i*stride+40:(i+1)*stride]) ||
			!slices.Equal(r.extra[16:28], frames[i*stride+24:i*stride+36]) {
			t.Fatalf("frame %d: usable=%t vertex extras=%x", i, r.tangentUsable, r.extra)
		}
		if i == 1 {
			c.ahead = &viewerComputeAhead{frame: i}
			v.stageComputeFrame(c)
		}
		v.showComputeFrame(c)
		if i == 0 {
			upload = mesh.upload()
		}
	}

	// Device recovery can still be uploading the first frame when its buffers are recycled.
	if err := c.computeFrame(1, 0, nil); err != nil {
		t.Fatal(err)
	}
	if upload.current[0] != 0 || !slices.Equal(upload.extra[:16], frames[40:stride]) {
		t.Fatalf("reused frame changed the upload: position=%g tangent=%x", upload.current[0], upload.extra[:16])
	}
	c.ahead = &viewerComputeAhead{frame: 1}
	v.stageComputeFrame(c)
	c.clearAhead()
	if err := c.computeFrame(0, 0, nil); err != nil {
		t.Fatal(err)
	}
	if mesh.next != nil || mesh.nextExtra != nil {
		t.Fatal("discarded frame is still used for interpolation")
	}
	if mesh.current[0] != 1 || !slices.Equal(mesh.extra[:16], frames[stride+40:]) {
		t.Fatalf("pending frame changed the displayed mesh: position=%g tangent=%x", mesh.current[0], mesh.extra[:16])
	}
	c.restore()
	if !slices.Equal(mesh.extra, meshes[0].extra) || mesh.computed {
		t.Fatal("stopping playback did not restore the mesh")
	}
}

func TestRecordNormalsMoveOutline(t *testing.T) {
	const stride = 24
	frames := make([]byte, 2*stride)
	binary.LittleEndian.PutUint32(frames[12:], math.Float32bits(1))
	binary.LittleEndian.PutUint32(frames[stride+16:], math.Float32bits(1))
	bank := map[string][]byte{"base": frames[:stride], "frames": frames, "map": make([]byte, 4)}
	source := func(k string, s int) modelviewer.ModelViewerComputeBinarySource {
		return modelviewer.ModelViewerComputeBinarySource{URL: k, ByteLength: int64(len(bank[k])), Stride: s}
	}
	kernel, err := modelviewer.NewComputeDeformer(
		t.Context(),
		modelviewer.ModelViewerComputeDeformerTransport{
			Kind:        "vertex_frame_records_v1",
			VertexCount: 1,
			RecordTracks: []modelviewer.ModelViewerRecordTrack{
				{Base: source("base", stride), Frames: source("frames", stride), Map: source("map", 4), FrameCount: 2},
			},
		},
		func(_ context.Context, k string) ([]byte, error) { return bank[k], nil },
	)
	if err != nil {
		t.Fatal(err)
	}
	mesh := viewerComputeMesh{
		recordStride: stride,
		vertexCount:  1,
		extra:        viewerVertexExtras(nil, []float32{1, 0, 0}, nil, 1),
	}
	c := &viewerCompute{kernel: kernel, meshes: []viewerComputeMesh{mesh}}
	if err := c.computeFrame(1, 0, nil); err != nil {
		t.Fatal(err)
	}
	if got := float32s(c.pending[0].extra[16:28]); !slices.Equal(got, []float32{0, 1, 0}) {
		t.Fatalf("outline %v", got)
	}
}
