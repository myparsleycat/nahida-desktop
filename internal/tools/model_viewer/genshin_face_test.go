package modelviewer

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestGenshinFaceMorphFromSeparateINI(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTextureFile(t, dir, "face/face.ini", []byte(`[Constants]
global $offset = -0.25
global persist $height = 0
[KeyHeight]
type = cycle
key = H
$height = 0,1,2,3,4
[TextureOverrideFeatures]
hash = 11223344
if $height != 1
run = CommandListShape
endif
[TextureOverrideFeaturesAlt]
hash = 55667788
if $height == 1
run = CommandListShape
endif
[CommandListShape]
if @ps-t0 == @ResourceFace
if $height != 3
ResourceOut = copy this
endif
if $height != 2
run = CustomShaderShape
endif
if $height != 4
this = ResourceOut
endif
if $height == 1
$\global\offset\offset = $offset
run = CommandList\global\offset\Offset
endif
endif
[CustomShaderShape]
cs = shape.hlsl
cs-u1 = copy ResourceOut
cs-t0 = copy ResourceBase
cs-t1 = copy ResourceKey
dispatch = 3, 1, 1
ResourceOut = copy cs-u1
[ResourceOut]
[ResourceBase]
stride = 40
filename = base.buf
[ResourceKey]
stride = 40
filename = key.buf`))
	writeTextureFile(t, dir, "face/shape.hlsl", []byte(`struct vb0 { float3 position; float3 normal; float4 tangent; };
RWStructuredBuffer<vb0> rw_buffer : register(u1);
StructuredBuffer<vb0> base : register(t0);
StructuredBuffer<vb0> key : register(t1);
[numthreads(1, 1, 1)]
void main(uint3 DTid : SV_DispatchThreadID) {
    rw_buffer[DTid.x].position += key[DTid.x].position - base[DTid.x].position;
}`))
	buffer := make([]float32, 40)
	buffer[10], buffer[21] = 0.125, 0.125
	writeTextureFile(t, dir, "face/base.buf", modelViewerFloat32Bytes(buffer))
	buffer[0], buffer[11] = 0.0625, 0.03125
	writeTextureFile(t, dir, "face/key.buf", modelViewerFloat32Bytes(buffer))
	const body = `[Constants]
global $offset = -0.125
[TextureOverrideCharPosition]
hash = 11111111
vb0 = ResourcePos
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = auto
` + viewerBodyResources
	writeTextureFile(t, dir, "other/other.ini", []byte(body))
	writeViewerGeometry(t, filepath.Join(dir, "other"))
	result := loadViewerMod(t, dir, body)
	if toggle := findViewerVariable(result, "face::height"); toggle == nil || toggle.Form != "." || toggle.NoPreview {
		t.Errorf("missing face toggle on the root form: %+v", toggle)
	}

	original := CharacterOriginal{Game: "GIMI", faceToMod: motionAffine{0, 0, -1, 0, -1, 0, 0, 1, 0, 1, 0, 0}}
	part := CharacterOriginalPart{Role: OriginalRoleEye, Positions: []float32{0, 1, 0, 0, 1, 0.125, 0, 0.875, 0}}
	want := []float32{0, 0.9375, 0, 0, 1, 0.125, 0, 0.875, 0.03125}
	for height, wantOffset := range []float32{0, -0.25} {
		state := result.ResolveState(map[string]any{"face::height": height})
		positions, offset := original.FacePositions(part, result.ResolveFaceMorphs(state, "."))
		if !slices.Equal(positions, want) || offset != wantOffset {
			t.Errorf(
				"height=%d face positions=%v offset=%v, want %v and %v",
				height,
				positions,
				offset,
				want,
				wantOffset,
			)
		}
	}
	for height := 2; height <= 4; height++ {
		state := result.ResolveState(map[string]any{"face::height": height})
		if len(result.ResolveFaceMorphs(state, ".")) != 0 {
			t.Errorf("height=%d applied a face morph without a complete copy, dispatch and rebind", height)
		}
	}
}

func TestGenshinFaceReorderedSeam(t *testing.T) {
	t.Parallel()
	original := CharacterOriginal{faceToMod: motionIdentity()}
	part := CharacterOriginalPart{
		Role:      OriginalRoleEye,
		Positions: []float32{0, 0, 0, 0.003, 0, 0, 0, 0, 0, 0.02, 0, 0, 0.03, 0, 0},
	}
	morph := GenshinFaceMorph{
		Base:  []float32{0, 0, 0, 0, 0, 0, 0.003, 0, 0, 0.02, 0, 0, 0.03, 0, 0},
		Delta: []float32{0, 0.001, 0, 0, 0.001, 0, 0, -0.001, 0, 0, 0, 0, 0, 0, 0},
	}
	want := []float32{0, 0.001, 0, 0.003, -0.001, 0, 0, 0.001, 0, 0.02, 0, 0, 0.03, 0, 0}
	for _, shift := range []float32{0, 0.00018} {
		for i := 2; i < len(morph.Base); i += 3 {
			morph.Base[i] = shift
		}
		got, _ := original.FacePositions(part, []ViewerFaceMorph{{morph: &morph}})
		if !slices.Equal(got, want) {
			t.Errorf("base shift %v: positions = %v, want %v", shift, got, want)
		}
	}
}
