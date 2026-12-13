package modelviewer

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"nahida.live/desktop/internal/infra"
)

const viewerBodyResources = `
[ResourcePos]
filename = pos.buf
stride = 40
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceBodyIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
`

func TestAhaFaceExpressionUVs(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stride   int
		floatUVs bool
	}{
		{name: "half", stride: 16},
		{name: "padded half", stride: 20},
		{name: "float", stride: 20, floatUVs: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeViewerGeometry(t, dir)
			texcoords := make([]byte, 8*tc.stride)
			for v := range 8 {
				row := texcoords[v*tc.stride:]
				row[0] = 131
				if tc.floatUVs {
					binary.LittleEndian.PutUint32(row[4:], math.Float32bits(float32(v)/8))
					binary.LittleEndian.PutUint32(row[8:], math.Float32bits(1-float32(v)/8))
					binary.LittleEndian.PutUint32(row[12:], math.Float32bits(.5))
					binary.LittleEndian.PutUint32(row[16:], math.Float32bits(.25))
					continue
				}
				binary.LittleEndian.PutUint16(row[4:], uint16(0x3400+v*32))
				binary.LittleEndian.PutUint16(row[6:], uint16(0x3800+v*32))
				binary.LittleEndian.PutUint16(row[8:], 0x3800)
				binary.LittleEndian.PutUint16(row[10:], 0x3400)
			}
			writeTextureFile(t, dir, "tc.buf", texcoords)
			writeTextureFile(t, dir, "blend.buf", make([]byte, 8*32))
			ini := fmt.Sprintf(`[TextureOverrideHeadA]
hash = 37268e80
match_first_index = 0
ib = ResourceHeadAIB
vb0 = ResourceHeadPosition
vb1 = ResourceHeadTexcoord
drawindexed = 3, 0, 0
[ResourceHeadAIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceHeadPosition]
filename = pos.buf
stride = 40
[ResourceHeadTexcoord]
filename = tc.buf
stride = %d
[ResourceHeadBlend]
filename = blend.buf
stride = 32
`, tc.stride)
			writeTextureFile(t, dir, "mod.ini", []byte(ini))
			fixture := loadViewerDir(t, dir)
			mesh := fixture.result.Meshes[0]
			geometry := readViewerMesh(t, fixture.protocol, mesh.GeometryURL)
			wantUVs := []float32{.5, .75, .5, .75, .5, .75}
			if !slices.Equal(geometry.UVs1, wantUVs) ||
				len(geometry.Colors) != 12 || geometry.Colors[0] != 131 {
				t.Errorf("expression UVs = %v, colors = %v", geometry.UVs1, geometry.Colors)
			}

			sections := parseModINI(ini)
			cache := newModelViewerBufferCache(t.Context())
			defer cache.releaseAll()
			legacy, err := buildModelViewerLegacyMeshes(modelViewerLegacyBuild{
				iniPath: filepath.Join(
					dir,
					"mod.ini",
				),
				modDir:    dir,
				profile:   fixture.result.MaterialProfile,
				sections:  sections,
				resources: collectModelViewerResources(sections),
				cache:     cache,
			})
			if err != nil || len(legacy) != 1 {
				t.Fatalf("legacy meshes = %d, error %v", len(legacy), err)
			}
			g := legacy[0].geometry
			if !slices.Equal(g.Texcoord1, wantUVs) || len(g.Color0) != 12 ||
				math.Round(float64(g.Color0[0])*255) != 131 {
				t.Errorf("legacy expression UVs = %v, colors = %v", g.Texcoord1, g.Color0)
			}
		})
	}
}

func TestLoadModViewerProfileAndOrientation(t *testing.T) {
	const sharedOverrides = `[TextureOverrideBodyPosition]
hash = 12345678
vb0 = ResourceBodyPosition
vb2 = ResourceBodyBlend
[TextureOverrideBodyVertexLimitRaise]
hash = 87654321
`
	for _, test := range []struct {
		name      string
		marker    string
		importer  string
		lookupErr error
		wwmi      bool
		profile   ModelViewerMaterialProfile
		up        UpAxis
		yaw       float64
	}{
		{name: "unknown"},
		{name: "registered ZZMI", importer: "ZZMI", profile: modelViewerZZMIProfile, up: ZUp},
		{name: "registered SRMI", importer: "SRMI", profile: modelViewerSRMIProfile, up: YUp},
		{name: "registered WWMI with two streams", importer: "WWMI", profile: modelViewerWWMIProfile, up: ZUp, yaw: 180},
		{name: "unregistered position overrides", marker: sharedOverrides, profile: modelViewerGIMIProfile},
		{name: "importer lookup failed", marker: sharedOverrides, lookupErr: os.ErrPermission, profile: modelViewerGIMIProfile},
		{name: "unsupported importer", marker: sharedOverrides, importer: "NTE", profile: modelViewerGIMIProfile},
		{name: "registered ZZMI with position overrides", marker: sharedOverrides, importer: "ZZMI", profile: modelViewerZZMIProfile, up: ZUp},
		{
			name:     "GIMI hair blend through a command list",
			marker:   "[TextureOverrideCharHairBlend]\nrun = CommandListCharHairBlend\n",
			importer: "GIMI",
			profile:  modelViewerGIMIProfile,
			up:       YUp,
		},
		{
			name:     "GIMI with separate hair blend",
			marker:   "[TextureOverrideCharHairBlend]\nvb1 = ResourceCharHairBlend\nhandling = skip\n",
			importer: "GIMI",
			profile:  modelViewerGIMIProfile,
			up:       YUp,
		},
		{
			name:     "SRMI with position overrides",
			marker:   sharedOverrides,
			importer: "SRMI",
			profile:  modelViewerSRMIProfile,
			up:       YUp,
		},
		{
			name:     "registered GIMI with SRMI binding",
			marker:   "[CommandListBody]\nResource\\SRMI\\Diffuse = ref ResourceBodyDiffuse\n",
			importer: "GIMI",
			profile:  modelViewerGIMIProfile,
			up:       YUp,
		},
		{
			name:     "registered ZZMI with GIMI binding",
			marker:   "[CommandListBody]\nResource\\GIMI\\Diffuse = ref ResourceBodyDiffuse\n",
			importer: "ZZMI",
			profile:  modelViewerZZMIProfile,
			up:       ZUp,
		},
		{
			name:     "registered WWMI with RabbitFX only",
			marker:   "[CommandListBody]\nrun = CommandList\\RabbitFX\\SetTextures\n",
			importer: "WWMI",
			profile:  modelViewerRabbitFXProfile,
			wwmi:     true,
			up:       ZUp,
			yaw:      180,
		},
		{name: "unregistered head blend", marker: "[TextureOverrideHeadBlend]\nhash = 12345678\n", profile: modelViewerSRMIProfile},
		{name: "zzmi", marker: "[CommandListBody]\nrun = CommandListSkinTexture\n", profile: modelViewerZZMIProfile, up: ZUp},
		{
			name: "ZZMI pre run",
			marker: `[TextureOverrideHeadBlend]
pre run = CommandList\ZZMI\ApplyShapeKeys
`,
			profile: modelViewerZZMIProfile, up: ZUp,
		},
		{
			name: "ZZMI post run",
			marker: `[TextureOverrideHairBlend]
post run = CommandList\ZZMIv1\SetTextures
`,
			profile: modelViewerZZMIProfile, up: ZUp,
		},
		{name: "efmi", marker: "[Constants]\nglobal $required_efmi_version = 1\n", profile: modelViewerEFMIProfile, up: ZUp},
		{name: "wwmi marker", marker: "[Constants]\nglobal $required_wwmi_version = 0.77\n", wwmi: true, profile: modelViewerWWMIProfile, up: ZUp, yaw: 180},
		{name: "wwmi resource layout", wwmi: true, profile: modelViewerWWMIProfile, up: ZUp, yaw: 180},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			ini := test.marker + `[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
` + viewerBodyResources
			if test.wwmi {
				writeTextureFile(t, dir, "vector.buf", make([]byte, 8*8))
				ini = strings.ReplaceAll(ini, "vb1 = ResourceTc", "vb1 = ResourceVectorBuffer\nvb2 = ResourceTc")
				ini += `[ResourceVectorBuffer]
filename = vector.buf
format = DXGI_FORMAT_R8G8B8A8_SNORM
stride = 8
`
				if test.marker == "" {
					ini = strings.NewReplacer(
						"ResourceBodyIB", "ResourceIndexBuffer",
						"ResourcePos", "ResourcePositionBuffer",
						"ResourceTc", "ResourceTexCoordBuffer",
					).Replace(ini)
				}
			}
			writeViewerGeometry(t, dir)
			writeTextureFile(t, dir, "mod.ini", []byte(ini))
			service := NewWithOptions(Options{
				ImporterForModPath: func(context.Context, string) (string, error) { return test.importer, test.lookupErr },
			})
			defer func() { _ = service.Shutdown() }()
			got, err := service.LoadModViewer(t.Context(), dir)
			if err != nil {
				t.Fatal(err)
			}
			if got.UpAxis != test.up || got.DefaultYaw != test.yaw {
				t.Fatalf("up axis %q, yaw %v, want %q, %v", got.UpAxis, got.DefaultYaw, test.up, test.yaw)
			}
			if got.MaterialProfile != test.profile {
				t.Fatalf("material profile = %q, want %q", got.MaterialProfile, test.profile)
			}
		})
	}
}

func TestLoadModViewerRecoversMissingComputeOutputFile(t *testing.T) {
	fixture := loadViewerFixture(t, t.TempDir(), `[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourceBodyPosition
vb1 = ResourceTc
drawindexed = 3, 0, 0
[CustomShaderKeys]
cs-u5 = copy ResourcePos
ResourceBodyPosition = copy ref cs-u5
[ResourceBodyPosition]
type = Buffer
filename = missing-output.buf
stride = 40
`+viewerBodyResources)
	body := meshesNamed(fixture.result, "Body")
	if len(body) != 1 {
		t.Fatalf("body meshes = %d; all meshes = %#v", len(body), fixture.result.Meshes)
	}
	geometry := readViewerMesh(t, fixture.protocol, body[0].GeometryURL)
	if len(geometry.Positions) != 9 || len(geometry.Indices) != 3 {
		t.Fatalf("recovered geometry = %#v", geometry)
	}
}

func TestLoadModViewerRecoversCopiedVertexBuffers(t *testing.T) {
	for _, binding := range []string{"", "vb0 = ResourcePos"} {
		t.Run(binding, func(t *testing.T) {
			fixture := loadViewerFixture(t, t.TempDir(), `[Constants]
global $generation = 0
global $previous = -1
[TextureOverrideBodyPosition]
vb0 = ResourcePos
[TextureOverrideBodyTexcoord]
vb1 = ResourceTc
[TextureOverrideBodyA]
ib = ResourceBodyAIB
`+binding+`
if $generation != $previous
run = CustomShaderPhysics
endif
if $generation == $previous
vb0 = ResourceTemp
endif
drawindexed = 3, 0, 0
[TextureOverrideOther]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[CustomShaderPhysics]
ResourceTemp = vb0
cs-u5 = copy ResourceTemp
vb0 = null
ResourceTemp = copy cs-u5
cs-u5 = null
[ResourceTemp]
type = RWBuffer
[ResourceBodyAIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
`+viewerBodyResources)
			body := meshesNamed(fixture.result, "BodyA")
			if len(body) != 1 {
				t.Fatalf("copied body meshes = %d; all meshes = %#v", len(body), fixture.result.Meshes)
			}
			positions := readViewerMesh(t, fixture.protocol, body[0].GeometryURL).Positions
			if len(positions) != 9 {
				t.Fatalf("recovered positions = %v", positions)
			}
			source, ok := fixture.service.DrawSource(fixture.result.MemorySessionID, body[0].ID)
			if !ok || source.Section != "BodyA" || source.IB != "BodyAIB" || source.StartIndex != 0 ||
				source.IndexCount != 3 {
				t.Fatalf("recovered surface draw source = %#v, found = %t", source, ok)
			}
		})
	}
}

func TestLoadModViewerUsesVertexBufferCapturedByAnotherOverride(t *testing.T) {
	for _, test := range []struct {
		name          string
		capture       string
		captureFirst  string
		positionExtra string
		extra         string
		wantDraws     int
		missingBlend  bool
		// captureInPosition moves the capture to the position override, ahead of its own vb0.
		captureInPosition bool
	}{
		{name: "unique source", wantDraws: 1},
		{name: "missing blend file", wantDraws: 1, missingBlend: true},
		{name: "ambiguous family", extra: "[TextureOverride_0123abcd_AlternatePosition]\nvb0 = ResourcePos\n"},
		{name: "reference capture", capture: "ref vb0", wantDraws: 1},
		{name: "plain capture", capture: "vb0", wantDraws: 1},
		{
			name:          "command list swaps the source",
			positionExtra: "run = CommandListSwap\n",
			extra:         "[CommandListSwap]\nif $swap == 1\nvb0 = ResourcePos\nendif\n",
		},
		{
			name:          "command list keeps the source",
			positionExtra: "run = CommandListSame\n",
			extra:         "[CommandListSame]\nvb0 = ResourceLegsPosition\n",
			wantDraws:     1,
		},
		{
			name:         "capture after a command list without vb0",
			captureFirst: "run = CommandListTextures\n",
			extra:        "[CommandListTextures]\nps-t5 = null\n",
			wantDraws:    1,
		},
		{
			name:         "capture after a command list binding vb0",
			captureFirst: "run = CommandListBind\n",
			extra:        "[CommandListBind]\nvb0 = ResourceLegsPosition\n",
		},
		{name: "capture in the position override before its vb0", captureInPosition: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			captureLine := "ResourceCaptured = " + cmp.Or(test.capture, "copy vb0 unless_null") + "\n"
			ibCapture, positionCapture := test.captureFirst+captureLine, ""
			if test.captureInPosition {
				ibCapture, positionCapture = "", captureLine
			}
			dir := t.TempDir()
			position := make([]byte, 8*40)
			for vertex := range 8 {
				binary.LittleEndian.PutUint32(position[vertex*40:], math.Float32bits(float32(vertex+10)))
			}
			writeTextureFile(t, dir, "legs.buf", position)
			writeTextureFile(t, dir, "body-blend.buf", viewerTestBlendWeights(3))
			if !test.missingBlend {
				writeTextureFile(t, dir, "legs-blend.buf", viewerTestBlendWeights(7))
			}
			fixture := loadViewerFixture(t, dir, `[TextureOverride_VB_8765abcd_Position]
vb0 = ResourcePos
vb2 = ResourceBodyBlend
[TextureOverride_IB_8765abcd_Component1]
handling = skip
ib = ResourceBodyIB
vb1 = ResourceTc
drawindexed = 3, 0, 0
ib = ResourceLegsIB
vb0 = ResourceCaptured
drawindexed = 3, 0, 0
[TextureOverride_IB_0123abcd_Component1]
`+ibCapture+`handling = skip
ib = ResourceLegsIB
[TextureOverride_VB_0123abcd_Position]
`+positionCapture+`vb0 = ResourceLegsPosition
vb2 = ResourceLegsBlend
`+test.positionExtra+`[ResourceCaptured]
[ResourceLegsPosition]
filename = legs.buf
stride = 40
[ResourceLegsBlend]
filename = legs-blend.buf
stride = 32
[ResourceBodyBlend]
filename = body-blend.buf
stride = 32
[ResourceLegsIB]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
`+test.extra+viewerBodyResources)
			_, states := EvaluateViewerState(fixture.result, nil, "")
			var draws int
			for index, mesh := range fixture.result.Meshes {
				source, ok := fixture.service.DrawSource(fixture.result.MemorySessionID, mesh.ID)
				if !ok || source.IB != "LegsIB" || !states[index].Visible {
					continue
				}
				draws++
				if mesh.Bounds == nil || mesh.Bounds.Min[0] != 10 || mesh.Bounds.Max[0] != 12 {
					t.Fatalf("captured mesh bounds = %+v, want x = 10..12", mesh.Bounds)
				}
				if test.missingBlend {
					if mesh.BlendURL != "" || mesh.BlendPalette != "" {
						t.Fatalf("captured mesh has unexpected blend palette %q", mesh.BlendPalette)
					}
					continue
				}
				if mesh.BlendURL == "" || mesh.BlendPalette != "legs-blend.buf#0" {
					t.Fatalf("captured mesh blend = (%q, %q), want legs-blend.buf#0", mesh.BlendURL, mesh.BlendPalette)
				}
				blend, err := fixture.service.ReadResource(t.Context(), mesh.BlendURL)
				if err != nil {
					t.Fatal(err)
				}
				if len(blend) != 3*16 {
					t.Fatalf("captured mesh blend = %v, want three vertices weighted to group 7", blend)
				}
				for row := range 3 {
					if binary.LittleEndian.Uint16(blend[row*16:]) != 7 ||
						binary.LittleEndian.Uint16(blend[row*16+8:]) != math.MaxUint16 {
						t.Fatalf(
							"captured mesh blend row %d = %v, want full weight to group 7",
							row,
							blend[row*16:row*16+16],
						)
					}
				}
			}
			if draws != test.wantDraws {
				t.Fatalf("visible captured draws = %d, want %d", draws, test.wantDraws)
			}
		})
	}
}

func TestLoadModViewerBindsCapturedPositionsByIndexBuffer(t *testing.T) {
	const legsBlend = `[TextureOverrideLegsBlend]
run = CommandListLegsBlend
`
	const legsBlendLOD0 = `[TextureOverrideLegsBlend.LOD0]
run = CommandListLegsBlend
`
	const frameZeroPosition = `[CommandListLegsBlend]
if $frame == 0
vb0 = ResourceLegsPosition.0
endif
`
	const frameOnePosition = `if $frame == 1
vb0 = ResourceLegsPosition.1
endif
`
	const skippedCapture = `[TextureOverrideLegsA.LOD1]
hash = 0133abcd
handling = skip
pre run = CommandListLegsLOD1
[CommandListLegsLOD1]
run = CommandListCopyLegs
[CommandListCopyLegs]
ResourceCaptured = copy vb0 unless_null
`
	for _, test := range []struct {
		name, beforeCapture, extra    string
		frameZeroIB, frameOneIB       string
		positionOverrides, lodSuffix  string
		afterFrameOneIB, capturePhase string
		consumerPhase, consumerLOD    string
		beforeDraw, producerIBs       string
		want                          [2][]float32
	}{
		{name: "frame-specific positions", want: [2][]float32{{10}, {20}}},
		{
			name:        "producer inherits index buffer",
			producerIBs: "handling = skip",
			want:        [2][]float32{{10}, {20}},
		},
		{
			name:        "producer clears its own index buffer",
			producerIBs: "ib = null",
			want:        [2][]float32{{10}, {20}},
		},
		{
			name:        "inherited capture with unrelated index buffer",
			producerIBs: "handling = skip",
			frameZeroIB: "OtherAIB.0",
			frameOneIB:  "OtherAIB.1",
		},
		{
			name: "LOD0 position override",
			positionOverrides: legsBlendLOD0 + `[TextureOverrideLegsBlend.LOD1]
vb0 = ResourcePos
` + frameZeroPosition + frameOnePosition,
			want: [2][]float32{{10}, {20}},
		},
		{
			name:              "qualified LOD0 index buffers",
			frameZeroIB:       "LegsAIB.On",
			frameOneIB:        "LegsAIB.Off",
			positionOverrides: legsBlendLOD0 + frameZeroPosition + frameOnePosition,
			lodSuffix:         ".LOD0",
			want:              [2][]float32{{10}, {20}},
		},
		{
			name:              "qualified index buffers read by LOD0 draw",
			frameZeroIB:       "LegsAIB.On",
			frameOneIB:        "LegsAIB.Off",
			positionOverrides: legsBlendLOD0 + frameZeroPosition + frameOnePosition,
			consumerLOD:       ".LOD0",
			want:              [2][]float32{{10}, {20}},
		},
		{
			name:              "shared capture name in skipped LOD",
			positionOverrides: legsBlendLOD0 + frameZeroPosition + frameOnePosition,
			lodSuffix:         ".LOD0",
			extra: `[TextureOverrideLegsA.LOD1]
hash = 0133abcd
handling = skip
ResourceCaptured = copy vb0 unless_null
ib = ResourceLegsBIB
`,
			want: [2][]float32{{10}, {20}},
		},
		{
			name:              "command lists called only by skipped LOD",
			positionOverrides: legsBlendLOD0 + frameZeroPosition + frameOnePosition,
			lodSuffix:         ".LOD0",
			extra:             skippedCapture,
			want:              [2][]float32{{10}, {20}},
		},
		{
			name:              "command list also called by active LOD",
			positionOverrides: legsBlendLOD0 + frameZeroPosition + frameOnePosition,
			lodSuffix:         ".LOD0",
			extra: skippedCapture + `[TextureOverrideOtherLegs.LOD0]
hash = 1133abcd
handling = skip
run = CommandListCopyLegs
`,
		},
		{
			name:         "explicit pre capture",
			capturePhase: "pre ",
			want:         [2][]float32{{10}, {20}},
		},
		{
			name:          "pre bindings in captured draw",
			consumerPhase: "pre ",
			want:          [2][]float32{{10}, {20}},
		},
		{
			name:       "index buffer aliases with different components",
			frameOneIB: "AlternateLegsAIB.1",
			positionOverrides: legsBlend + frameZeroPosition + `[TextureOverrideAlternateLegsBlend]
` + frameOnePosition,
			want: [2][]float32{{10}, {20}},
		},
		{
			name: "deferred position cleanup",
			positionOverrides: legsBlend + `post run = CommandListLegsCleanup
` + frameZeroPosition + frameOnePosition + `[CommandListLegsCleanup]
vb0 = null
`,
			want: [2][]float32{{10}, {20}},
		},
		{
			name: "conflicting position in one frame",
			extra: `[TextureOverrideLegsPosition]
if $frame == 1
vb0 = ResourcePos
endif
`,
			want: [2][]float32{{10}, nil},
		},
		{
			name: "vb0 changed before capture",
			beforeCapture: `if $frame == 1
vb0 = null
endif
`,
			want: [2][]float32{{10}, nil},
		},
		{
			name: "custom shader run before capture",
			beforeCapture: `if $frame == 1
pre run = CustomShaderLegsCleanup
endif
`,
			extra: `[CustomShaderLegsCleanup]
vb0 = null
`,
			want: [2][]float32{{10}, nil},
		},
		{
			name:            "index buffer cleared before draw",
			afterFrameOneIB: "pre ib = null\n",
			want:            [2][]float32{{10}, nil},
		},
		{
			name: "index buffer cleared in captured draw",
			beforeDraw: `if $frame == 1
ib = null
endif
`,
			want: [2][]float32{{10}, nil},
		},
		{
			name: "position buffer cleared in captured draw",
			beforeDraw: `if $frame == 1
pre vb0 = null
endif
`,
			want: [2][]float32{{10}, nil},
		},
		{
			name:       "deferred consumer cleanup",
			beforeDraw: "post run = CommandListClearConsumer\n",
			extra: `[CommandListClearConsumer]
ib = null
vb0 = null
`,
			want: [2][]float32{{10}, {20}},
		},
		{
			name:       "deferred consumer buffer restore",
			beforeDraw: "post run = CommandListRestoreConsumer\n",
			extra: `[CommandListRestoreConsumer]
vb0 = ref ResourceLegsPosition.0
`,
			want: [2][]float32{{10}, {20}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			frameZeroIB := cmp.Or(test.frameZeroIB, "LegsAIB.0")
			frameOneIB := cmp.Or(test.frameOneIB, "LegsAIB.1")
			for frame := range 2 {
				positions := make([]byte, 8*40)
				for vertex := range 8 {
					row := positions[vertex*40:]
					binary.LittleEndian.PutUint32(row, math.Float32bits(float32((frame+1)*10+vertex)))
					binary.LittleEndian.PutUint32(row[4:], math.Float32bits(float32(vertex/2)))
				}
				writeTextureFile(t, dir, fmt.Sprintf("legs%d.buf", frame), positions)
			}
			fixture := loadViewerFixture(t, dir, `[Constants]
global $frame = 0
global $fps = 30
global $useCapture = 1
[KeyCapture]
type = cycle
$useCapture = 0,1
[Present]
$frame = (time * $fps) // 1
[TextureOverrideBodyA`+cmp.Or(test.consumerLOD, test.lodSuffix)+`]
hash = 8765abcd
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
`+test.consumerPhase+`ib = Resource`+frameZeroIB+`
`+test.consumerPhase+`vb0 = ResourceCaptured
`+test.beforeDraw+`drawindexed = 3, 0, 0
ib = ResourceLegsBIB
drawindexed = 3, 0, 0
[TextureOverrideLegsA`+test.lodSuffix+`]
hash = 0123abcd
match_first_index = 0
handling = skip
`+test.beforeCapture+`if $useCapture == 1
`+test.capturePhase+`ResourceCaptured = copy vb0 unless_null
endif
`+cmp.Or(test.producerIBs, "run = CommandListLegsIB")+`
[CommandListLegsIB]
if $frame == 0
ib = Resource`+frameZeroIB+`
else if $frame == 1
ib = Resource`+frameOneIB+`
`+test.afterFrameOneIB+`endif
`+cmp.Or(test.positionOverrides, legsBlend+frameZeroPosition+frameOnePosition)+`[ResourceCaptured]
[Resource`+frameZeroIB+`]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
[Resource`+frameOneIB+`]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
[ResourceLegsBIB]
filename = bodyc.ib
format = DXGI_FORMAT_R32_UINT
[ResourceLegsPosition.0]
filename = legs0.buf
stride = 40
[ResourceLegsPosition.1]
filename = legs1.buf
stride = 40
`+test.extra+viewerBodyResources)
			for capture := range 2 {
				for frame := range 2 {
					_, evaluated := EvaluateViewerState(fixture.result, map[string]any{
						"frame": frame, "useCapture": capture,
					}, "")
					var positions []float32
					for index, mesh := range fixture.result.Meshes {
						if !evaluated[index].Visible {
							continue
						}
						source, ok := fixture.service.DrawSource(fixture.result.MemorySessionID, mesh.ID)
						if ok && source.IB == "BodyIB" {
							continue
						}
						if !ok || source.IB != frameZeroIB {
							t.Fatalf("capture=%d frame=%d: unexpected draw %+v", capture, frame, source)
						}
						if variant := evaluated[index].PositionVariant; variant >= 0 {
							data := readModelViewerProtocolBytes(
								t,
								fixture.protocol,
								mesh.PositionVariants[variant].GeometryURL,
							)
							x := math.Float32frombits(binary.LittleEndian.Uint32(data[modelViewerVariantHeaderBytes:]))
							positions = append(positions, x)
							continue
						}
						geometry := readViewerMesh(t, fixture.protocol, mesh.GeometryURL)
						positions = append(positions, geometry.Positions[0])
					}
					var want []float32
					if capture == 1 {
						want = test.want[frame]
					}
					if !slices.Equal(positions, want) {
						t.Errorf(
							"capture=%d frame=%d: visible positions = %v, want %v",
							capture,
							frame,
							positions,
							want,
						)
					}
				}
			}
		})
	}
}

func TestLoadModViewerLoadsINIBuffersAndTexturesWithoutAssetLayout(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "diffuse.png", encodeTinyPNG())
	fixture := loadViewerFixture(t, dir, `[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
Resource\GIMI\Diffuse = ref ResourceDiffuse
drawindexed = 3, 0, 0
`+viewerBodyResources+`
[ResourceDiffuse]
filename = diffuse.png
`)
	if len(fixture.result.Meshes) < 1 {
		t.Fatalf("meshes = %#v", fixture.result.Meshes)
	}
	mesh := fixture.result.Meshes[0]
	positions := readViewerMesh(t, fixture.protocol, mesh.GeometryURL).Positions
	indices := readViewerMesh(t, fixture.protocol, mesh.GeometryURL).Indices
	if len(positions) != 9 || len(indices) != 3 || indices[0] != 0 || indices[1] != 1 || indices[2] != 2 {
		t.Fatalf("positions=%v indices=%v", positions, indices)
	}
	if texKey(mesh) == "" || fixture.result.Textures[texKey(mesh)].Role != "diffuse" {
		t.Fatalf("texKey=%q textures=%#v", texKey(mesh), fixture.result.Textures)
	}
}

func TestLoadModViewerPreservesAlphaTextureVariants(t *testing.T) {
	for _, extension := range []string{"png", "dds"} {
		t.Run(extension, func(t *testing.T) {
			dir := t.TempDir()
			filename := "mask." + extension
			if extension == "png" {
				writeModelViewerTestPNG(t, filepath.Join(dir, filename), color.NRGBA{R: 255, A: 255})
			} else {
				writeTextureFile(t, dir, filename, encodeModelViewerBC1DDS(t, 4, 4, 1, 0))
			}
			fixture := loadViewerFixture(t, dir, `[Constants]
global persist $color = 0
[KeyColor]
type = cycle
$color = 0,1,2
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
Resource\GIMI\Diffuse = ref ResourceBodyDiffuse
if $color == 1
Resource\GIMI\Diffuse = ref ResourceBodyDiffuseInvertAlpha
endif
if $color == 2
Resource\GIMI\Diffuse = ref ResourceBodyDiffuseAlias
endif
drawindexed = 3, 0, 0
`+viewerBodyResources+`
[ResourceBodyDiffuse]
filename = `+filename+`
[ResourceBodyDiffuseInvertAlpha]
filename = `+filename+`
[ResourceBodyDiffuseAlias]
filename = `+filename+`
`)
			if len(fixture.result.Meshes) != 1 || len(fixture.result.Textures) != 2 {
				t.Fatalf("meshes=%d textures=%d, want one mesh and two alpha variants",
					len(fixture.result.Meshes), len(fixture.result.Textures))
			}
			keys := make([]string, 3)
			for index := range keys {
				evaluated := evaluateViewerTransport(fixture.result, map[string]any{"color": index})
				keys[index] = evaluated.Meshes[0].TexKey
			}
			if keys[0] != "diffuse::"+filename || keys[1] == keys[0] || keys[2] != keys[0] {
				t.Fatalf("texture keys=%q, want distinct inversion and shared normal alias", keys)
			}
			for index, key := range keys[:2] {
				texture, exists := fixture.result.Textures[key]
				if !exists {
					t.Fatalf("missing texture for state %d: %q", index, key)
				}
				if extension == "dds" {
					if texture.Encoding != "dds" || texture.InvertAlpha != (index == 1) {
						t.Fatalf("state %d texture=%#v", index, texture)
					}
					continue
				}
				decoded, _, err := image.Decode(
					bytes.NewReader(readModelViewerProtocolBytes(t, fixture.protocol, texture.URL)),
				)
				if err != nil {
					t.Fatal(err)
				}
				wantAlpha := uint8(255)
				if index == 1 {
					wantAlpha = 0
				}
				if alpha := color.NRGBAModel.Convert(decoded.At(0, 0)).(color.NRGBA).A; alpha != wantAlpha {
					t.Fatalf("state %d alpha=%d, want %d", index, alpha, wantAlpha)
				}
			}
		})
	}
}

func TestLoadModViewerSeparatesCommandListForms(t *testing.T) {
	fixture := loadViewerFixture(t, t.TempDir(), `[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
run = CommandListBody_HumanSub
run = CommandListBody_MermaidSub
run = CommandListBodyBaseSub
[CommandListBody_HumanSub]
run = CommandListHumanDraw
[CommandListHumanDraw]
drawindexed = 3, 0, 0
[CommandListBody_MermaidSub]
drawindexed = 3, 0, 0
[CommandListBodyBaseSub]
drawindexed = 3, 0, 0
`+viewerBodyResources)
	if len(fixture.result.Forms) != 2 || len(fixture.result.Meshes) != 3 {
		t.Fatalf("forms = %#v; mesh count = %d", fixture.result.Forms, len(fixture.result.Meshes))
	}
	for index, label := range []string{"Human", "Mermaid"} {
		form := fixture.result.Forms[index]
		if form.Label != label || fixture.result.Meshes[index].Form != form.ID {
			t.Fatalf("form %d = %#v; mesh form = %q", index, form, fixture.result.Meshes[index].Form)
		}
	}
	if fixture.result.Meshes[2].Form != "" {
		t.Fatalf("shared mesh has exclusive form %q", fixture.result.Meshes[2].Form)
	}
	for _, mesh := range fixture.result.Meshes {
		source, ok := fixture.service.DrawSource(fixture.result.MemorySessionID, mesh.ID)
		if !ok || source.Section != "Body" || source.IndexCount != 3 {
			t.Fatalf("form surface draw source = %#v, found = %t", source, ok)
		}
	}
}

func TestQualifyModelViewerFormGroupsSeparatesINIsSharingAFolderName(t *testing.T) {
	forms := []ModelViewerForm{
		{ID: "Raiden::body.ini::Default", Group: "Raiden"},
		{ID: "Raiden::weapon.ini::Default", Group: "Raiden"},
		{ID: "Skin1/Body::a.ini::Default", Group: "Body"},
		{ID: "Skin2/Body::a.ini::Default", Group: "Body"},
		{ID: "Ei::ei.ini::Default", Group: "Ei"},
		{ID: "Ei::ei.ini::Swim", Group: "Ei"},
		{ID: "Folder", Label: "Folder"},
	}
	qualifyModelViewerFormGroups(forms)
	want := []string{"Raiden/body.ini", "Raiden/weapon.ini", "Skin1/Body/a.ini", "Skin2/Body/a.ini", "Ei", "Ei", ""}
	for index, form := range forms {
		if form.Group != want[index] {
			t.Fatalf("form %q group = %q; want %q", form.ID, form.Group, want[index])
		}
	}
}

func TestLoadModViewerInitializesEmptyTransportCollections(t *testing.T) {
	dir := t.TempDir()
	result := loadViewerMod(t, dir, `[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
`+viewerBodyResources)

	if result.Meshes == nil || result.Textures == nil || result.Variables == nil || result.DefaultState == nil ||
		result.StateRules == nil ||
		result.Animations == nil {
		t.Fatalf("transport contains nil collections: %#v", result)
	}
}

func TestLoadModViewerPreservesNamedPsTextureRoles(t *testing.T) {
	for _, bindings := range []string{
		"ps-t0 = ResourceBodyDiffuse\nps-t1 = ResourceBodyLightMap",
		"ps-t5 = ResourceBodyLightMap\nps-t9 = ResourceBodyDiffuse",
	} {
		t.Run(bindings, func(t *testing.T) {
			dir := t.TempDir()
			writeTextureFile(t, dir, "diffuse.png", encodeTinyPNG())
			writeTextureFile(t, dir, "light.png", encodeTinyPNG())
			fixture := loadViewerFixture(t, dir, `[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
`+bindings+`
drawindexed = 3, 0, 0
`+viewerBodyResources+`
[ResourceBodyDiffuse]
filename = diffuse.png
[ResourceBodyLightMap]
filename = light.png
`)
			if len(fixture.result.Meshes) != 1 {
				t.Fatalf("meshes = %d", len(fixture.result.Meshes))
			}
			mesh := fixture.result.Meshes[0]
			if texKey(mesh) != "diffuse::diffuse.png" || mesh.LightMapKey == nil ||
				*mesh.LightMapKey != "light_map::light.png" || mesh.NormalMapKey != nil || mesh.MaterialMapKey != nil {
				t.Fatalf("named texture roles changed: %+v", mesh)
			}
		})
	}
}

func TestLoadModViewerBindsUnlabeledPsTexturesBySlotRoles(t *testing.T) {
	dir := t.TempDir()
	writeViewerGeometry(t, dir)
	writeTextureFile(t, dir, "body.ib", modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5}))
	for _, name := range []string{"objectAPst8.png", "objectAPst9.png", "objectAPst12.png", "objectAPst14.png"} {
		writeTextureFile(t, dir, name, encodeTinyPNG())
	}
	writeTextureFile(t, dir, "mod.ini", []byte(`[TextureOverrideObjectA]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
ps-t9 = ref ResourceObjectAPst8
ps-t10 = ref ResourceObjectAPst9
ps-t13 = ref ResourceObjectAPst12
ps-t15 = ref ResourceObjectAPst14
drawindexed = 3, 3, 0
`+viewerBodyResources+`
[ResourceObjectAPst8]
filename = objectAPst8.png
[ResourceObjectAPst9]
filename = objectAPst9.png
[ResourceObjectAPst12]
filename = objectAPst12.png
[ResourceObjectAPst14]
filename = objectAPst14.png
`))
	fixture := loadViewerDir(t, dir)
	if len(fixture.result.Meshes) != 2 {
		t.Fatalf("meshes = %#v", fixture.result.Meshes)
	}
	_, states := EvaluateViewerState(fixture.result, nil, "")
	if early := states[0]; early.TexKey != "" || early.NormalMapKey != "" ||
		early.LightMapKey != "" || early.MaterialMapKey != "" {
		t.Errorf("draw before slot bindings inherited textures: %+v", early)
	}
	mesh := fixture.result.Meshes[1]
	if !strings.HasSuffix(texKey(mesh), "objectAPst8.png") ||
		mesh.NormalMapKey == nil || !strings.HasSuffix(*mesh.NormalMapKey, "objectAPst9.png") ||
		mesh.LightMapKey == nil || !strings.HasSuffix(*mesh.LightMapKey, "objectAPst12.png") ||
		mesh.MaterialMapKey == nil || !strings.HasSuffix(*mesh.MaterialMapKey, "objectAPst14.png") {
		t.Fatalf("mesh textures = %#v", mesh)
	}
	if len(fixture.result.Textures) != 4 {
		t.Fatalf("textures = %#v", fixture.result.Textures)
	}
}

func TestLoadModViewerKeepsZZMITexturesOnTheirDraws(t *testing.T) {
	dir := t.TempDir()
	writeViewerGeometry(t, dir)
	writeTextureFile(t, dir, "body.ib", modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5}))
	for _, name := range []string{"body.png", "light.png", "material.png"} {
		writeTextureFile(t, dir, name, encodeTinyPNG())
	}
	writeTextureFile(t, dir, "mod.ini", []byte(`[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
Resource\ZZMI\MaterialMap = ref ResourceBaseMaterial
run = CommandList\ZZMI\SetTextures
drawindexed = 3, 0, 0
run = CommandListBodyTextures
run = CommandList\ZZMI\SetTextures
drawindexed = 3, 3, 0
[CommandListBodyTextures]
Resource\ZZMI\Diffuse = ref ResourceBodyDiffuse
Resource\ZZMI\LightMap = ref ResourceBodyLightMap
`+viewerBodyResources+`
[ResourceBodyDiffuse]
filename = body.png
[ResourceBodyLightMap]
filename = light.png
[ResourceBaseMaterial]
filename = material.png
`))
	result := loadViewerDir(t, dir).result
	_, states := EvaluateViewerState(result, nil, "")
	if len(states) != 2 {
		t.Fatalf("got %d draws, want 2", len(states))
	}
	for index, want := range []struct{ diffuse, light string }{
		{},
		{diffuse: "diffuse::body.png", light: "light_map::light.png"},
	} {
		mesh := states[index]
		if mesh.TexKey != want.diffuse || mesh.LightMapKey != want.light ||
			mesh.MaterialMapKey != "material_map::material.png" {
			t.Errorf("draw %d textures = diffuse %q, light %q, material %q",
				index, mesh.TexKey, mesh.LightMapKey, mesh.MaterialMapKey)
		}
	}
}

func TestLoadModViewerUsesZZMITexcoordTextures(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeViewerGeometry(t, dir)
	for _, name := range []string{"atlas.png", "alternate.png", "draw.png", "normal.png", "light.png", "material.png"} {
		writeTextureFile(t, dir, name, encodeTinyPNG())
	}
	writeTextureFile(t, dir, "mod.ini", []byte(`[Constants]
global $variant = 0
[KeyVariant]
type = cycle
$variant = 0, 1, 2
[TextureOverrideBodyTexcoord]
run = CommandListBodyTexcoord
ps-t4 = ResourceAtlasNormalMap
ps-t5 = ResourceAtlasLightMap
ps-t6 = ResourceAtlasMaterialMap
[CommandListBodyTexcoord]
vb1 = ResourceTc
if $variant == 0
    ps-t3 = ResourceAtlasDiffuse
else
    ps-t3 = ResourceAlternateDiffuse
endif
[TextureOverrideBodyA]
run = CommandListSkinTexture
ib = ResourceBodyIB
vb0 = ResourcePos
if $variant == 2
    ps-t3 = ResourceDrawDiffuse
endif
drawindexed = auto
[TextureOverrideHeadA]
run = CommandListSkinTexture
ib = ResourceHeadIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = auto
`+viewerBodyResources+`
[ResourceHeadIB]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
[ResourceAtlasDiffuse]
filename = atlas.png
[ResourceAlternateDiffuse]
filename = alternate.png
[ResourceDrawDiffuse]
filename = draw.png
[ResourceAtlasNormalMap]
filename = normal.png
[ResourceAtlasLightMap]
filename = light.png
[ResourceAtlasMaterialMap]
filename = material.png
`))
	result := loadViewerDir(t, dir).result
	for variant, diffuse := range []string{"atlas.png", "alternate.png", "draw.png"} {
		_, states := EvaluateViewerState(result, map[string]any{"variant": float64(variant)}, "")
		var visible []ViewerMeshState
		for _, state := range states {
			if state.Visible {
				visible = append(visible, state)
			}
		}
		if len(visible) != 2 {
			t.Fatalf("variant %d: got %d visible draws, want 2", variant, len(visible))
		}
		body, head := visible[0], visible[1]
		if body.TexKey != "diffuse::"+diffuse || body.NormalMapKey != "normal_map::normal.png" ||
			body.LightMapKey != "light_map::light.png" || body.MaterialMapKey != "material_map::material.png" {
			t.Errorf("variant %d: body = %+v, want %s and the texcoord maps", variant, body, diffuse)
		}
		if head.TexKey != "" || head.NormalMapKey != "" || head.LightMapKey != "" || head.MaterialMapKey != "" {
			t.Errorf("variant %d: unrelated head draw inherited the texcoord maps: %+v", variant, head)
		}
	}
}

func TestLoadModViewerSharesZZMIHashTexturesOnStockAtlas(t *testing.T) {
	dir := t.TempDir()
	writeViewerGeometry(t, dir)
	writeTextureFile(t, dir, "body.ib", modelViewerUint32Bytes(slices.Repeat([]uint32{0, 1, 2}, 7)))
	for _, file := range []string{"atlas.png", "alternate.png", "explicit.png", "light.png"} {
		writeTextureFile(t, dir, file, encodeTinyPNG())
	}
	writeTextureFile(t, dir, "mod.ini", []byte(`[Constants]
global persist $swap = 0
global persist $finish = 0
[KeySwap]
key = z
type = cycle
$swap = 0,1,2
[KeyFinish]
key = x
type = cycle
$finish = 0,1
[TextureOverrideGemA]
hash = abcdef01
run = CommandListReplace
drawindexed = 3, 0, 0
[TextureOverrideBootsA]
hash = abcdef02
run = CommandListReplace
drawindexed = 3, 3, 0
[TextureOverrideHairA]
hash = abcdef03
run = CommandListReplace
drawindexed = 3, 6, 0
[TextureOverrideCoatA]
hash = abcdef04
run = CommandListReplace
drawindexed = 3, 9, 0
[TextureOverrideSleevesA]
hash = abcdef05
ps-t0 = ResourceExplicit
run = CommandListReplace
drawindexed = 3, 12, 0
[TextureOverrideGlovesA]
hash = abcdef06
if $swap == 1
    run = CommandListSkinTexture
endif
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 15, 0
[TextureOverrideOtherA]
hash = abcdef0a
run = CommandListReplace
drawindexed = 3, 18, 0
[CommandListReplace]
run = CommandListSkinTexture
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
[TextureOverrideGemADiffuse]
hash = abcdef07
if $swap == 0
    this = ResourceAtlas
else if $swap == 1
    this = ResourceAlternate
endif
[TextureOverrideGemALightMap]
hash = abcdef08
if $finish == 0
    this = ResourceLight
else if $finish == 1
    this = ResourceLight
endif
[TextureOverrideOtherALightMap]
hash = abcdef08
this = ResourceLight
[TextureOverrideGemANormalMap]
hash = abcdef0b
this = ResourceMissing
[ResourceAtlas]
filename = atlas.png
[ResourceAlternate]
filename = alternate.png
[ResourceLight]
filename = light.png
[ResourceExplicit]
filename = explicit.png
[ResourceMissing]
filename = missing.png
`+viewerBodyResources))
	fixture := loadViewerDir(t, dir)
	result := fixture.result
	original := &CharacterOriginal{Game: "ZZMI", Parts: []CharacterOriginalPart{
		{Textures: map[string]CharacterOriginalTexture{
			"_MainTex":      {Color: characterFileEntry{File: "textures/stock.webp"}},
			"_OtherDataTex": {Color: characterFileEntry{File: "textures/stock-light.webp"}},
			"_LightTex":     {Color: characterFileEntry{File: "textures/stock-normal.webp"}},
		}},
		{Textures: map[string]CharacterOriginalTexture{
			"_MainTex":      {Color: characterFileEntry{File: "textures/other.webp"}},
			"_OtherDataTex": {Color: characterFileEntry{File: "textures/stock-light.webp"}},
		}},
	}}
	sources := make([]int, len(result.Meshes))
	indices := make(map[string]int, len(result.Meshes))
	for index, mesh := range result.Meshes {
		indices[mesh.Component] = index
		if mesh.Component == "CoatA" {
			sources[index] = 1
		}
	}
	matches := MatchZZMISharedTextures(original, sources, result.Meshes)
	finish := slices.IndexFunc(
		result.Variables,
		func(variable ModelViewerVariable) bool { return variable.ID == "finish" },
	)
	if finish < 0 || !result.Variables[finish].NoPreview {
		t.Errorf("finish should not gate the light map it sets for every value: %v", result.Variables)
	}
	for _, name := range []string{"BootsA", "HairA", "CoatA", "SleevesA", "GlovesA"} {
		index, found := indices[name]
		if !found {
			t.Fatalf("missing draw %s", name)
		}
		bindings := matches[index]
		switch name {
		case "CoatA", "GlovesA":
			if len(bindings) != 0 {
				t.Errorf("%s inherited textures without a shared atlas and skin texture call: %v", name, bindings)
			}
			continue
		case "SleevesA":
			if len(bindings) != 1 || bindings[0].Role != OriginalTextureLight {
				t.Errorf("%s should inherit only the missing light map: %v", name, bindings)
			}
			continue
		}
		for _, test := range []struct {
			swap int
			want string
		}{{0, "diffuse::atlas.png"}, {1, "diffuse::alternate.png"}, {2, ""}} {
			resolved, _ := EvaluateViewerState(result, map[string]any{"swap": test.swap}, "")
			got := make(map[string]string)
			for _, binding := range bindings {
				got[binding.Role] = binding.Resolve(resolved)
			}
			if got[OriginalTextureDiffuse] != test.want || got[OriginalTextureLight] != "light_map::light.png" {
				t.Errorf("%s swap=%d inherited %v, want diffuse %q and light.png", name, test.swap, got, test.want)
			}
		}
	}

	gemIndex, found := indices["GemA"]
	if !found || result.Meshes[gemIndex].ZZMISkinTextures == nil {
		t.Fatal("missing GemA's ZZMI texture overrides")
	}
	gem := result.Meshes[gemIndex]
	for _, test := range []struct {
		shared      map[int][]ModelViewerZZMITextureOverride
		ineffective bool
	}{{nil, true}, {matches, false}} {
		entries, err := fixture.service.GetModelViewerIneffectiveValues(
			context.Background(), result.MemorySessionID, "", map[string]any{"swap": 0}, test.shared,
		)
		if err != nil {
			t.Fatal(err)
		}
		ineffective := slices.ContainsFunc(entries, func(entry ModelViewerIneffectiveValue) bool {
			return entry.VariableID == "swap" && entry.Value == "2"
		})
		if ineffective != test.ineffective {
			t.Errorf("swap=2 ineffective with shared matches=%t: got %t, want %t",
				len(test.shared) != 0, ineffective, test.ineffective)
		}
	}
	competing := *gem.ZZMISkinTextures
	competing.Overrides = slices.Clone(competing.Overrides)
	for i := range competing.Overrides {
		if competing.Overrides[i].Role == OriginalTextureDiffuse {
			competing.Overrides[i].Hash = "abcdef09"
		}
	}
	gem.ZZMISkinTextures = &competing
	sources = append(sources, 0)
	result.Meshes = append(result.Meshes, gem)
	bindings := MatchZZMISharedTextures(original, sources, result.Meshes)[indices["BootsA"]]
	if len(bindings) != 1 || bindings[0].Role != OriginalTextureLight {
		t.Errorf("competing diffuse hashes should leave only the unambiguous light map: %v", bindings)
	}
}

func TestZZMISkinTexturesRespectFinalMeshBindings(t *testing.T) {
	normal := "bound-normal"
	mesh := ModelViewerMeshTransport{
		NormalMapKey: &normal,
		LightMapVariants: []ModelViewerTextureVariant{{
			Conditions: ModelViewerDNF{{{Var: "finish", Value: "1"}}},
			TexKey:     "bound-light",
		}},
	}
	binding := buildZZMISkinTextures(&modelViewerDirectMesh{}, &mesh, 1, nil)
	if want := []string{OriginalTextureDiffuse, OriginalTextureMaterial}; !slices.Equal(binding.Unbound, want) {
		t.Errorf("unbound texture slots = %v, want %v", binding.Unbound, want)
	}
}

func TestLoadModViewerBindsTexturesAcrossPresentIBFrames(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "body.png", encodeTinyPNG())
	fixture := loadViewerFixture(t, dir, `[Constants]
global $fps = 30
global $swapvar = 0
[Present]
$swapvar = (time * $fps % 2) // 1
[TextureOverrideBody]
run = CommandListBodyFrames
if ps-t5 == 1
ps-t5 = Resource-1
else
ps-t2 = Resource-1
endif
[CommandListBodyFrames]
if $swapvar == 0
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
elif $swapvar == 1
ib = ResourceBodyIBB
vb0 = ResourcePos
vb1 = ResourceTc
endif
`+viewerBodyResources+`
[ResourceBodyIBB]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
[Resource-1]
filename = body.png
`)
	if len(fixture.result.Meshes) != 2 {
		t.Fatalf("meshes = %#v", fixture.result.Meshes)
	}
	if len(fixture.result.Animations) != 1 || len(fixture.result.Animations[0].Frames) != 2 {
		t.Fatalf("animations = %#v", fixture.result.Animations)
	}
	for _, mesh := range fixture.result.Meshes {
		if !strings.HasSuffix(texKey(mesh), "body.png") {
			t.Fatalf("frame mesh lost its texture: %#v", mesh)
		}
	}
	first := evaluateViewerTransport(fixture.result, map[string]any{"swapvar": "0"})
	second := evaluateViewerTransport(fixture.result, map[string]any{"swapvar": "1"})
	for frame, evaluated := range []viewerEvalState{first, second} {
		visible := 0
		for _, mesh := range evaluated.Meshes {
			if !mesh.Visible {
				continue
			}
			visible++
			if !strings.HasSuffix(mesh.TexKey, "body.png") {
				t.Fatalf("frame %d visible mesh lost its texture: %#v", frame, mesh)
			}
		}
		if visible != 1 {
			t.Fatalf("frame %d visible meshes = %d", frame, visible)
		}
	}
}

func TestLoadModViewerIgnoresRuntimeGuardsButKeepsToggleConditions(t *testing.T) {
	dir := t.TempDir()
	result := loadViewerMod(t, dir, `[Constants]
global $mod_enabled = 0
global persist $outfit = 0
[KeyOutfit]
type = cycle
$outfit = 0, 1
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $mod_enabled
if $outfit == 0
drawindexed = 3, 0, 0
endif
endif
`+viewerBodyResources)

	if len(result.Meshes) != 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	wanted := ModelViewerDNF{{{Var: "outfit", Value: "0"}}}
	if !reflect.DeepEqual(result.Meshes[0].Conditions, wanted) {
		t.Fatalf("conditions = %#v", result.Meshes[0].Conditions)
	}
	if evaluated := evaluateViewerTransport(result, nil); !evaluated.Meshes[0].Visible {
		t.Fatalf("default mesh is hidden: %#v", evaluated)
	}
	if evaluated := evaluateViewerTransport(result, map[string]any{"outfit": "1"}); evaluated.Meshes[0].Visible {
		t.Fatalf("toggle condition was discarded: %#v", evaluated)
	}
}

func TestLoadModViewerKeepsPhasedFormSelectorAfterToggle(t *testing.T) {
	t.Parallel()

	result := loadViewerMod(t, t.TempDir(), `[Constants]
global persist $auto = 0
global $detected = 0
global $form = 0
global $seen = 0
global $active = 0
[KeyAuto]
type = cycle
$auto = 0, 1
[Present]
post $detected = 0
pre $form = $detected
pre $active = $seen
post $seen = 0
[TextureOverrideBodyPosition]
$detected = 1
$seen = 1
vb0 = ResourcePos
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $auto == 0 && $active == 0 || ($auto == 1 && $active == 1 && $form == 0)
drawindexed = 3, 0, 0
endif
if $auto == 1 && $active == 1 && $form == 1
drawindexed = 3, 0, 3
endif
`+viewerBodyResources)
	for _, form := range []int{0, 1} {
		_, states := EvaluateViewerState(result, map[string]any{"auto": 1, "form": form}, "")
		if len(states) != 2 || states[0].Visible != (form == 0) || states[1].Visible != (form == 1) {
			t.Fatalf("form %d: want only the matching draw, got %+v", form, states)
		}
	}
}

func TestLoadModViewerSeparatesFrameSelectorFromActivation(t *testing.T) {
	for _, accessory := range []bool{false, true} {
		t.Run(fmt.Sprintf("accessory=%t", accessory), func(t *testing.T) {
			dir := t.TempDir()
			writeViewerGeometry(t, dir)
			writeTextureFile(t, dir, "body.ib", modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5, 1, 2, 3, 2, 3, 4}))
			ini := `[Constants]
global $active = 0
global $seen = 0
global $form = 0
global $detected = 0
global persist $debug = 0
[KeyDebug]
type = cycle
$debug = 0,1
[Present]
pre $active = $seen
post $seen = 0
pre $form = $detected
post $detected = 0
[TextureOverrideDetector]
$seen = 1
[TextureOverrideForm]
$detected = 1
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $active == 1
    if $form == 0
        drawindexed = 3, 0, 0
    else
        drawindexed = 3, 3, 0
    endif
endif
if $active == 0 && $debug == 1
    drawindexed = 3, 6, 0
endif
`
			if accessory {
				ini += "drawindexed = 3, 9, 0\n"
			}
			writeTextureFile(t, dir, "mod.ini", []byte(ini+viewerBodyResources))
			result := loadViewerDir(t, dir).result
			for _, form := range []int{0, 1} {
				_, states := EvaluateViewerState(result, map[string]any{"form": form}, "")
				var visible []int
				for index, state := range states {
					if state.Visible {
						visible = append(visible, index)
					}
				}
				want := []int{form}
				if accessory {
					want = append(want, 3)
				}
				if !slices.Equal(visible, want) {
					t.Errorf("form %d: visible draws %v, want %v", form, visible, want)
				}
			}
		})
	}
}

func TestLoadModViewerKeepsZZMIFrameFlagsAtRest(t *testing.T) {
	dir := t.TempDir()
	writeViewerGeometry(t, dir)
	writeTextureFile(t, dir, "body.ib", modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5, 1, 2, 3}))
	writeTextureFile(t, dir, "body.png", encodeTinyPNG())
	writeTextureFile(t, dir, "mod.ini", []byte(`[Constants]
global $active = 0
global $object_detected = 0
global $attack = 0
global $transformed = 0
global persist $debug = 0
[KeyDebug]
type = cycle
key = d
$debug = 0,1
[Present]
$active = $object_detected
$object_detected = 0
$transformed = $attack
$attack = 0
[TextureOverrideAttack]
hash = 12345678
$attack = 1
[TextureOverrideDetector]
hash = 3456789a
$object_detected = 1
[TextureOverrideBody]
hash = 23456789
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
Resource\ZZMI\Diffuse = ref ResourceDiffuse
run = CommandList\ZZMI\SetTextures
if $active == 1
    if $transformed == 0
        drawindexed = 3, 0, 0
    else
        drawindexed = 3, 3, 0
    endif
endif
if $active == 0 && $debug == 1
    drawindexed = 3, 6, 0
endif
[ResourceDiffuse]
filename = body.png
`+viewerBodyResources))
	result := loadViewerDir(t, dir).result

	_, states := EvaluateViewerState(result, nil, "")
	var visible []int
	for index, state := range states {
		if state.Visible {
			visible = append(visible, index)
		}
	}
	if !slices.Equal(visible, []int{0}) {
		t.Fatalf("visible draws = %v, want only the resting draw", visible)
	}
}

func TestLoadModViewerKeepsMeshDrawsWithJointZZMIFrameFlags(t *testing.T) {
	dir := t.TempDir()
	writeViewerGeometry(t, dir)
	writeTextureFile(t, dir, "body.ib", modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5}))
	writeTextureFile(t, dir, "body.png", encodeTinyPNG())
	writeTextureFile(t, dir, "mod.ini", []byte(`[Constants]
global $mainDetected = 0
global $alternateDetected = 0
global $main = 0
global $alternate = 0
[Present]
$main = $mainDetected
$alternate = $alternateDetected
$mainDetected = 0
$alternateDetected = 0
[TextureOverrideMainDetector]
hash = 12345678
$mainDetected = 1
[TextureOverrideAlternateDetector]
hash = 3456789a
$alternateDetected = 1
[TextureOverrideBody]
hash = 23456789
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
Resource\ZZMI\Diffuse = ref ResourceDiffuse
run = CommandList\ZZMI\SetTextures
if $main == 1 && $alternate == 0
    drawindexed = 3, 0, 0
endif
if $main == 0 && $alternate == 1
    drawindexed = 3, 3, 0
endif
[ResourceDiffuse]
filename = body.png
`+viewerBodyResources))
	result := loadViewerDir(t, dir).result
	_, states := EvaluateViewerState(result, nil, "")
	if !slices.ContainsFunc(states, func(state ViewerMeshState) bool { return state.Visible }) {
		t.Fatalf("joint frame flags hid every draw: %+v", states)
	}
}

func TestEFMIOverlappingFormDraws(t *testing.T) {
	const ini = `[Constants]
global $required_efmi_version = 1.46
[TextureOverrideHide]
hash = 23456789
match_index_count = 3
handling = skip
run = CommandListHide
[CommandListHide]
ib = null
[TextureOverridePart]
hash = %s
match_index_count = 3
handling = skip
run = CommandListPart
[CommandListPart]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
`
	for _, test := range []struct {
		name, secondHash string
		showBoth         bool
	}{
		{name: "shared replacement", secondHash: "12345678"},
		{name: "only shared skip", secondHash: "34567890", showBoth: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, hash := range map[string]string{"First": "12345678", "Second": test.secondHash} {
				writeTextureFile(t, dir, name+"/mod.ini", []byte(fmt.Sprintf(ini, hash)+viewerBodyResources))
				writeViewerGeometry(t, filepath.Join(dir, name))
			}
			result := loadViewerDir(t, dir).result
			_, states := EvaluateViewerState(result, nil, result.InitialForm(nil))
			if len(states) != 2 || !states[0].Visible || states[1].Visible != test.showBoth {
				t.Fatalf("mesh visibility = %+v, want first visible and second visible=%t", states, test.showBoth)
			}
		})
	}
}

func TestLoadModViewerOpensZZMIRootOnlyForAlternateDraws(t *testing.T) {
	for _, test := range []struct {
		name, hash, firstIndex, wantForm, extraRoot string
	}{
		{name: "alternate draw", hash: "23456789", firstIndex: "0", wantForm: "."},
		{name: "separate draw range", hash: "23456789", firstIndex: "3"},
		{name: "independent component", hash: "12345678", firstIndex: "0"},
		{
			name: "independent component with a root texture override", hash: "12345678", firstIndex: "0",
			extraRoot: `[TextureOverridePartDiffuse]
hash = 12345678
this = ResourceBody
`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			writeViewerGeometry(t, dir)
			writeTextureFile(t, dir, "body.png", encodeTinyPNG())
			writeTextureFile(t, dir, "mod.ini", []byte(`[Constants]
global persist $body = 1
[KeyBody]
type = cycle
key = c
$body = 0,1
[TextureOverrideBody]
hash = 23456789
match_first_index = 0
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
Resource\ZZMI\Diffuse = ref ResourceBody
run = CommandList\ZZMI\SetTextures
if $body == 1
    drawindexed = 3, 0, 0
endif
[ResourceBody]
filename = body.png
`+viewerBodyResources+test.extraRoot))
			writeTextureFile(t, dir, "Alternate/mod.ini", []byte("[TextureOverridePart]\nhash = "+test.hash+
				"\nmatch_first_index = "+test.firstIndex+"\n"+viewerSplitZZMIDraw))
			writeViewerGeometry(t, filepath.Join(dir, "Alternate"))
			result := loadViewerDir(t, dir).result

			if form := result.InitialForm(nil); form != test.wantForm {
				t.Fatalf("default form = %q, want %q", form, test.wantForm)
			}
			state := map[string]any{"mod::body": 0}
			form := result.InitialForm(state)
			_, meshes := EvaluateViewerState(result, state, form)
			var visibleForms []string
			for index, mesh := range meshes {
				if mesh.Visible {
					visibleForms = append(visibleForms, result.Meshes[index].Form)
				}
			}
			if form != "" || !slices.Equal(visibleForms, []string{"Alternate"}) {
				t.Fatalf("form = %q, visible forms = %v, want All showing Alternate", form, visibleForms)
			}
		})
	}
}

func TestLoadModViewerKeepsCrossIBTargetDraw(t *testing.T) {
	const skinIB = `
[ResourceSkinIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
`
	const draw = "drawindexed = 3, 0, 0\n"
	for _, test := range []struct {
		name, targetDraw, sourceDraw string
		wantCloth                    int
	}{
		{
			name:       "shader filtered source",
			targetDraw: draw,
			sourceDraw: "if vs == 201\n" + draw + "endif\n",
			wantCloth:  0,
		},
		{
			name:       "toggled source",
			targetDraw: draw,
			sourceDraw: "if $shared == 0\n" + draw + "endif\n",
			wantCloth:  1,
		},
		{
			name:       "source visible where target is hidden",
			targetDraw: "if $shared == 0\n" + draw + "endif\n",
			sourceDraw: "if vs == 201\nif $shared == 0 || $other == 0\n" + draw + "endif\nendif\n",
			wantCloth:  1,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := loadViewerMod(t, t.TempDir(), `[Constants]
global persist $shared = 0
global persist $other = 0
[KeyShared]
type = cycle
$shared = 0, 1
[KeyOther]
type = cycle
$other = 0, 1
[TextureOverrideSkin]
ib = ResourceSkinIB
vb0 = ResourcePos
vb1 = ResourceTc
if vs == 202 || vs == 203
ib = ResourceBodyIB
`+test.targetDraw+`endif
[TextureOverrideCloth]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
`+test.sourceDraw+viewerBodyResources+skinIB)

			if got := len(meshesNamed(result, "Skin")); got != 1 {
				t.Fatalf("target meshes = %d: %#v", got, result.Meshes)
			}
			if got := len(meshesNamed(result, "Cloth")); got != test.wantCloth {
				t.Fatalf("source meshes = %d, want %d", got, test.wantCloth)
			}
		})
	}
}

func TestLoadModViewerLoadsMeshINIsFromSubfolders(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(dir, "mod.ini"),
		[]byte("[Constants]\nglobal $swap = 0\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometry(t, dir)
	if err := os.MkdirAll(filepath.Join(dir, "body"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "body", "body.ini"), []byte(`[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
[ResourcePos]
filename = ../pos.buf
stride = 40
[ResourceTc]
filename = ../tc.buf
stride = 20
[ResourceBodyIB]
filename = ../body.ib
format = DXGI_FORMAT_R32_UINT
`), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture := loadViewerDir(t, dir)
	if len(fixture.result.Meshes) < 1 {
		t.Fatalf("meshes = %#v", fixture.result.Meshes)
	}
	positions := readViewerMesh(t, fixture.protocol, fixture.result.Meshes[0].GeometryURL).Positions
	indices := readViewerMesh(t, fixture.protocol, fixture.result.Meshes[0].GeometryURL).Indices
	if len(positions) != 9 || len(indices) != 3 {
		t.Fatalf("positions=%v indices=%v", positions, indices)
	}
}

func TestLoadModViewerKeepsMidSectionIBReassignmentAsTwoMeshes(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(`[TextureOverrideBodyBlend]
ib = ResourceBodyHeadIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
ib = ResourceBodyDressIB
drawindexed = 3, 0, 0
[ResourceBodyHeadIB]
filename = head.ib
format = DXGI_FORMAT_R32_UINT
[ResourceBodyDressIB]
filename = dress.ib
format = DXGI_FORMAT_R32_UINT
`+viewerBodyResources), 0o600); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometryN(t, dir, 32)
	if err := os.WriteFile(
		filepath.Join(dir, "head.ib"),
		modelViewerUint32Bytes([]uint32{10, 11, 12}),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(dir, "dress.ib"),
		modelViewerUint32Bytes([]uint32{20, 21, 22}),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	fixture := loadViewerDir(t, dir)
	if len(fixture.result.Meshes) != 2 {
		t.Fatalf("meshes = %#v", fixture.result.Meshes)
	}
	sets := make([][]int, 2)
	for index, mesh := range fixture.result.Meshes {
		positions := readViewerMesh(t, fixture.protocol, mesh.GeometryURL).Positions
		indices := readViewerMesh(t, fixture.protocol, mesh.GeometryURL).Indices
		values := make([]int, len(indices))
		for i, vertex := range indices {
			values[i] = int(math.Round(float64(positions[vertex*3])))
		}
		sortInts(values)
		sets[index] = values
	}
	if sets[0][0] > sets[1][0] {
		sets[0], sets[1] = sets[1], sets[0]
	}
	if len(sets[0]) != 3 || sets[0][0] != 10 || sets[0][1] != 11 || sets[0][2] != 12 ||
		len(sets[1]) != 3 || sets[1][0] != 20 || sets[1][1] != 21 || sets[1][2] != 22 {
		t.Fatalf("vertex sets = %#v", sets)
	}
}

func TestLoadModViewerHidesAndShowsCycleDNFDraws(t *testing.T) {
	dir := t.TempDir()
	fixture := loadViewerFixture(t, dir, `[Constants]
global $outfit = 0
[KeyOutfit]
type = cycle
$outfit = 0,1
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $outfit == 0
drawindexed = 3, 0, 0
else
drawindexed = 3, 3, 0
endif
`+viewerBodyResources)
	if err := os.WriteFile(
		filepath.Join(dir, "body.ib"),
		modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5}),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	fixture = loadViewerDir(t, dir)
	if len(fixture.result.Meshes) != 2 {
		t.Fatalf("meshes = %#v", fixture.result.Meshes)
	}
	first := evaluateViewerTransport(fixture.result, map[string]any{"outfit": "0"})
	second := evaluateViewerTransport(fixture.result, map[string]any{"outfit": "1"})
	if !first.Meshes[0].Visible || first.Meshes[1].Visible || second.Meshes[0].Visible || !second.Meshes[1].Visible {
		t.Fatalf("first=%#v second=%#v", first.Meshes, second.Meshes)
	}
}

func TestLoadModViewerResolvesOriginalBangOverrides(t *testing.T) {
	const body = `
[Constants]
global $swapvar = 0
[KeySwap]
key = ]
type = cycle
$swapvar = 0,1
[TextureOverrideBody]
hash = bf1830b6
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
`
	for _, test := range []struct {
		name string
		ini  string
		want [2]bool
	}{
		{
			name: "skip without replacement",
			ini:  "[TextureOverrideHair]\nhash = 425d891c\nhandling = skip\n",
			want: [2]bool{true, true},
		},
		{
			name: "conditional command list",
			ini: `
[TextureOverrideHair]
hash = 425D891C
match_first_index = 0
run = CommandListHair
[CommandListHair]
if $swapvar == 1
    ib = null
endif
`,
			want: [2]bool{false, true},
		},
		{
			name: "different original draw",
			ini:  "[TextureOverrideHair]\nhash = 425d891c\nmatch_first_index = 15600\nhandling = skip\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := loadViewerFixture(t, t.TempDir(), body+viewerBodyResources+test.ini)
			payload := fixture.result
			if len(payload.Meshes) != 1 {
				t.Fatalf("loaded %d meshes, want just the body", len(payload.Meshes))
			}
			for swap, want := range test.want {
				resolved, _ := EvaluateViewerState(payload, map[string]any{"swapvar": swap}, "")
				if got := payload.OverridesGenshinBangs("odette", resolved, ""); got != want {
					t.Errorf("Swap %d overrides Odette bangs = %t, want %t", swap, got, want)
				}
				if payload.OverridesGenshinBangs("nicole", resolved, "") {
					t.Errorf("Swap %d also overrides Nicole's bangs", swap)
				}
			}
			if test.want[0] != test.want[1] {
				variable := findViewerVariable(payload, "swapvar")
				if variable == nil || variable.NoPreview {
					t.Fatalf("Swap unavailable for preview: %v", variable)
				}
				first := evaluateViewerTransport(payload, map[string]any{"swapvar": 0})
				second := evaluateViewerTransport(payload, map[string]any{"swapvar": 1})
				if !viewerEvalStatesDiffer(first, second) {
					t.Error("changing only the original Bang was considered ineffective")
				}
			}
		})
	}
}

func TestLoadModViewerResolvesLaterWriteWinsDiffuseByState(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"diffuseA.png", "diffuseB.png", "diffuseC.png", "normalA.png", "normalB.png", "light.png", "material.png"} {
		writeTextureFile(t, dir, name, encodeTinyPNG())
	}
	result := loadViewerMod(t, dir, `[Constants]
global persist $color = 0
global $detail = 0
global $metal = 0
[KeyColor]
type = cycle
$color = 0,1,2
[KeyDetail]
type = cycle
$detail = 0,1
[KeyMetal]
type = cycle
$metal = 0,1
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
Resource\GIMI\Diffuse = ref ResourceDiffuseA
if $color == 1
Resource\GIMI\Diffuse = ref ResourceDiffuseB
endif
if $color == 2
Resource\GIMI\Diffuse = ref ResourceDiffuseC
endif
if $detail == 0
Resource\ZZMI\NormalMap = ref ResourceNormalA
else
Resource\ZZMI\NormalMap = ref ResourceNormalB
endif
Resource\ZZMI\LightMap = ref ResourceLight
if $metal == 1
Resource\ZZMI\MaterialMap = ref ResourceMaterial
endif
drawindexed = 3, 0, 0
`+viewerBodyResources+`
[ResourceDiffuseA]
filename = diffuseA.png
[ResourceDiffuseB]
filename = diffuseB.png
[ResourceDiffuseC]
filename = diffuseC.png
[ResourceNormalA]
filename = normalA.png
[ResourceNormalB]
filename = normalB.png
[ResourceLight]
filename = light.png
[ResourceMaterial]
filename = material.png
`)
	if result.MaterialProfile != "zzmi" || len(result.Meshes) != 1 {
		t.Fatalf("result = %#v", result)
	}
	mesh := result.Meshes[0]
	if len(mesh.TextureVariants) < 3 || len(mesh.NormalMapVariants) < 2 || mesh.LightMapKey == nil ||
		!strings.HasSuffix(*mesh.LightMapKey, "light.png") ||
		len(mesh.MaterialMapVariants) < 1 ||
		len(mesh.MaterialMapVariants[0].Conditions) == 0 {
		t.Fatalf("mesh = %#v", mesh)
	}
	color0 := evaluateViewerTransport(result, map[string]any{"color": "0", "detail": "0", "metal": "0"})
	color1 := evaluateViewerTransport(result, map[string]any{"color": "1", "detail": "1", "metal": "1"})
	color2 := evaluateViewerTransport(result, map[string]any{"color": "2", "detail": "0", "metal": "0"})
	if !strings.HasSuffix(color0.Meshes[0].TexKey, "diffuseA.png") ||
		!strings.HasSuffix(color1.Meshes[0].TexKey, "diffuseB.png") ||
		!strings.HasSuffix(color2.Meshes[0].TexKey, "diffuseC.png") {
		t.Fatalf("texKeys %q %q %q", color0.Meshes[0].TexKey, color1.Meshes[0].TexKey, color2.Meshes[0].TexKey)
	}
	if !strings.HasSuffix(color0.Meshes[0].NormalMapKey, "normalA.png") ||
		!strings.HasSuffix(color1.Meshes[0].NormalMapKey, "normalB.png") {
		t.Fatalf("normals %q %q", color0.Meshes[0].NormalMapKey, color1.Meshes[0].NormalMapKey)
	}
	if color0.Meshes[0].MaterialMapKey != "" || !strings.HasSuffix(color1.Meshes[0].MaterialMapKey, "material.png") {
		t.Fatalf("materials %q %q", color0.Meshes[0].MaterialMapKey, color1.Meshes[0].MaterialMapKey)
	}
}

func TestLoadModViewerKeepsSingleRemainingConditionalDiffuse(t *testing.T) {
	dir := t.TempDir()
	writeTextureFile(t, dir, "diffuseB.png", encodeTinyPNG())
	result := loadViewerMod(t, dir, `[Constants]
global persist $color = 0
[KeyColor]
type = cycle
$color = 0,1,2
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
Resource\GIMI\Diffuse = ref ResourceDiffuseA
if $color == 1
Resource\GIMI\Diffuse = ref ResourceDiffuseB
endif
if $color == 2
Resource\GIMI\Diffuse = ref ResourceDiffuseC
endif
drawindexed = 3, 0, 0
`+viewerBodyResources+`
[ResourceDiffuseA]
filename = missingA.png
[ResourceDiffuseB]
filename = diffuseB.png
[ResourceDiffuseC]
filename = missingC.png
`)
	if len(result.Meshes) != 1 || len(result.Meshes[0].TextureVariants) != 1 ||
		modelViewerDNFIsTrue(result.Meshes[0].TextureVariants[0].Conditions) {
		t.Fatalf("mesh = %#v", result.Meshes[0])
	}
	color0 := evaluateViewerTransport(result, map[string]any{"color": "0"})
	color1 := evaluateViewerTransport(result, map[string]any{"color": "1"})
	if !strings.HasSuffix(color1.Meshes[0].TexKey, "diffuseB.png") ||
		color0.Meshes[0].TexKey == color1.Meshes[0].TexKey {
		t.Fatalf("color0=%q color1=%q", color0.Meshes[0].TexKey, color1.Meshes[0].TexKey)
	}
}

func TestLoadModViewerReplaysPresentLiteralAssignmentsBeforeVisibility(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(`[Constants]
global persist $outfit = 0
global $piece = 0
[KeyOutfit]
type = cycle
$outfit = 0,1
[Present]
if $outfit == 0
    $piece = 0
elif $outfit == 1
    $piece = 1
endif
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $piece == 0
drawindexed = 3, 0, 0
endif
if $piece == 1
drawindexed = 3, 3, 0
endif
`+viewerBodyResources), 0o600); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometry(t, dir)
	if err := os.WriteFile(
		filepath.Join(dir, "body.ib"),
		modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5}),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	fixture := loadViewerDir(t, dir)
	foundPiece := false
	for _, rule := range fixture.result.StateRules {
		if rule.Var == "piece" {
			foundPiece = true
			break
		}
	}
	if !foundPiece {
		t.Fatalf("stateRules = %#v", fixture.result.StateRules)
	}
	first := evaluateViewerTransport(fixture.result, map[string]any{"outfit": "0"})
	second := evaluateViewerTransport(fixture.result, map[string]any{"outfit": "1"})
	if modelViewerString(first.State["piece"]) != "0" || modelViewerString(second.State["piece"]) != "1" {
		t.Fatalf("state first=%#v second=%#v", first.State, second.State)
	}
	if len(first.Meshes) != 2 || !first.Meshes[0].Visible || first.Meshes[1].Visible || second.Meshes[0].Visible ||
		!second.Meshes[1].Visible {
		t.Fatalf("first=%#v second=%#v", first.Meshes, second.Meshes)
	}
}

func TestLoadModViewerFlipsUVV(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(`[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
`+viewerBodyResources), 0o600); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometry(t, dir)
	tc := make([]byte, 8*20)
	for index, uv := range [][2]float32{{0, .25}, {1, .75}, {.5, .5}} {
		binary.LittleEndian.PutUint32(tc[index*20+4:], math.Float32bits(uv[0]))
		binary.LittleEndian.PutUint32(tc[index*20+8:], math.Float32bits(uv[1]))
	}
	if err := os.WriteFile(filepath.Join(dir, "tc.buf"), tc, 0o600); err != nil {
		t.Fatal(err)
	}
	fixture := loadViewerDir(t, dir)
	if len(readViewerMesh(t, fixture.protocol, fixture.result.Meshes[0].GeometryURL).UVs) == 0 {
		t.Fatal("missing UVs")
	}
	uvs := readViewerMesh(t, fixture.protocol, fixture.result.Meshes[0].GeometryURL).UVs
	if len(uvs) < 6 || uvs[0] != 0 || math.Abs(float64(uvs[1]-.75)) > 1e-6 || uvs[2] != 1 ||
		math.Abs(float64(uvs[3]-.25)) > 1e-6 ||
		math.Abs(float64(uvs[4]-.5)) > 1e-6 ||
		math.Abs(float64(uvs[5]-.5)) > 1e-6 {
		t.Fatalf("uvs = %v", uvs)
	}
}

func TestLoadModViewerReplaysMenuSlotEffects(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(`[Constants]
global persist $top = 1
global persist $pasties = 0
global persist $glasses = 0
global $clickedSlot
[CommandListClickedSlot]
if $clickedSlot == 1
    $top = 1 - $top
    if $top == 0
        $pasties = 1
    endif
elif $clickedSlot == 2
    $glasses = $glasses + 1
    if $glasses > 2
        $glasses = 0
    endif
endif
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $top == 1
drawindexed = 3, 0, 0
endif
if $pasties == 1
drawindexed = 3, 3, 0
endif
`+viewerBodyResources), 0o600); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometry(t, dir)
	if err := os.WriteFile(
		filepath.Join(dir, "body.ib"),
		modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5}),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	result := loadViewerDir(t, dir).result
	top := findViewerVariable(result, "top")
	if top == nil || !viewerVariableHasEffect(*top, "pasties") {
		t.Fatalf("variables = %#v", result.Variables)
	}
	withoutEffects := evaluateViewerTransport(result, map[string]any{"top": "0", "pasties": "0"})
	if withoutEffects.Meshes[0].Visible || withoutEffects.Meshes[1].Visible {
		t.Fatalf("withoutEffects = %#v", withoutEffects.Meshes)
	}
	selected := applyViewerVariableSelection(result.DefaultState, *top, "0")
	if modelViewerString(selected["top"]) != "0" || modelViewerString(selected["pasties"]) != "1" {
		t.Fatalf("selected = %#v", selected)
	}
	withEffects := evaluateViewerTransport(result, selected)
	if withEffects.Meshes[0].Visible || !withEffects.Meshes[1].Visible {
		t.Fatalf("withEffects = %#v", withEffects.Meshes)
	}
}

func TestLoadModViewerAppliesToggleSideEffectsAndHidesSingleValueVars(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(`[Constants]
global persist $top = 1
global persist $onepiece = 1
[KeyTop]
condition = $active == 1
key = no_modifiers UP
type = cycle
$top = 0,1,2,3
$onepiece = 0
[KeyOnePiece]
condition = $active == 1
key = no_modifiers DOWN
type = cycle
$onepiece = 0,1
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $top == 1 && $onepiece == 0
drawindexed = 3, 0, 0
endif
if $onepiece == 1
drawindexed = 3, 3, 0
endif
`+viewerBodyResources), 0o600); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometry(t, dir)
	if err := os.WriteFile(
		filepath.Join(dir, "body.ib"),
		modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5}),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	result := loadViewerDir(t, dir).result
	top := findViewerVariable(result, "top")
	if top == nil || !viewerVariableHasEffect(*top, "onepiece") {
		t.Fatalf("variables = %#v", result.Variables)
	}
	for _, variable := range result.Variables {
		if variable.ID == "onepiece" && variable.Label == "Top" {
			t.Fatalf("onepiece should not reuse the Top label: %#v", variable)
		}
	}
	selected := applyViewerVariableSelection(result.DefaultState, *top, "2")
	if modelViewerString(selected["top"]) != "2" || modelViewerString(selected["onepiece"]) != "0" {
		t.Fatalf("selected = %#v", selected)
	}
	evaluated := evaluateViewerTransport(result, selected)
	if evaluated.Meshes[0].Visible || evaluated.Meshes[1].Visible {
		t.Fatalf("evaluated = %#v", evaluated.Meshes)
	}
}

func TestLoadModViewerTracksToggleEffectVariablesAsGatingVars(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(`[Constants]
global persist $top = 0
global persist $resetvar = 0
[KeyTop]
condition = $active == 1
key = no_modifiers UP
type = cycle
$top = 0,1,2,3
$resetvar = 0
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $top == 1
if $resetvar == 0
drawindexed = 3, 0, 0
endif
endif
if $resetvar == 1
drawindexed = 3, 3, 0
endif
`+viewerBodyResources), 0o600); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometry(t, dir)
	if err := os.WriteFile(
		filepath.Join(dir, "body.ib"),
		modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5}),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	result := loadViewerDir(t, dir).result
	baseline := evaluateViewerTransport(result, map[string]any{"top": "0", "resetvar": "0"})
	reset := evaluateViewerTransport(result, map[string]any{"top": "0", "resetvar": "1"})
	active := evaluateViewerTransport(result, map[string]any{"top": "1", "resetvar": "0"})
	if baseline.Meshes[0].Visible || baseline.Meshes[1].Visible || reset.Meshes[0].Visible ||
		!reset.Meshes[1].Visible ||
		!active.Meshes[0].Visible ||
		active.Meshes[1].Visible {
		t.Fatalf("baseline=%#v reset=%#v active=%#v", baseline.Meshes, reset.Meshes, active.Meshes)
	}
}

func TestLoadModViewerDisablesIneffectiveToggleValues(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(`[Constants]
global persist $skirt = 0
global persist $bottom = 0
global persist $futa = 0
[KeySkirt]
type = cycle
$skirt = 0,1
[KeyBottom]
type = cycle
$bottom = 0,1
[KeyFutanari]
type = cycle
$futa = 0,1,2,3,4
$bottom = 0
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $skirt == 1 && ($bottom != 0 || ($bottom == 0 && $futa != 4))
drawindexed = 3, 0, 0
endif
`+viewerBodyResources), 0o600); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometry(t, dir)
	if err := os.WriteFile(
		filepath.Join(dir, "body.ib"),
		modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5}),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	result := loadViewerDir(t, dir).result
	dead := computeViewerIneffectiveValues(result, map[string]any{"futa": "4", "bottom": "0", "skirt": "0"})
	skirtDead := dead["skirt"]
	if skirtDead == nil || skirtDead["1"] == nil {
		t.Fatalf("dead = %#v", dead)
	}
	foundFuta := false
	for _, blocking := range skirtDead["1"] {
		if strings.Contains(blocking.Label, "Futanari") {
			foundFuta = true
		}
	}
	if !foundFuta || skirtDead["0"] != nil {
		t.Fatalf("skirtDead = %#v", skirtDead)
	}
	live := computeViewerIneffectiveValues(result, map[string]any{"futa": "0", "bottom": "0", "skirt": "0"})
	if live["skirt"]["1"] != nil {
		t.Fatalf("live = %#v", live)
	}
}

// A toggle may change only what the viewer does not draw, such as the texture of a
// mesh the mod leaves to the game. It is still listed so presets and the game get
// its value, but none of its values may be reported as ineffective. The same holds for
// a toggle drawing only through an effect another value already holds. The Menu Maker
// counter stepping a toggle is not listed next to it.
func TestLoadModViewerListsTogglesWithoutVisibleEffect(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(`[Constants]
global persist $hat = 0
global persist $face = 0
global persist $outfit = 0
global $ks_step_KeyFace = 0
[KeyHat]
type = cycle
$hat = 0,1
[KeyOutfit]
type = cycle
$outfit = 0,1
$hat = 0
[KeyFace]
key = vk_down
run = CommandListCycleKeyFace
[CommandListCycleKeyFace]
$ks_step_KeyFace = $ks_step_KeyFace + 1
if $ks_step_KeyFace >= 2
  $ks_step_KeyFace = 0
endif
if $ks_step_KeyFace == 0
  $face = 0
elif $ks_step_KeyFace == 1
  $face = 1
endif
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $hat == 1
drawindexed = 3, 0, 0
endif
[TextureOverrideGameFace]
hash = a10efc40
if $face == 0
ps-t0 = ResourceFaceA
else
ps-t0 = ResourceFaceB
endif
[ResourceFaceA]
filename = face_a.dds
[ResourceFaceB]
filename = face_b.dds
`+viewerBodyResources), 0o600); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometry(t, dir)
	fixture := loadViewerDir(t, dir)
	result := fixture.result
	hat, face := findViewerVariable(result, "hat"), findViewerVariable(result, "face")
	if hat == nil || face == nil || findViewerVariable(result, "outfit") == nil || len(result.Variables) != 3 {
		t.Fatalf("variables = %#v, want hat, outfit and face only", result.Variables)
	}
	if hat.NoPreview || !face.NoPreview {
		t.Fatalf("NoPreview hat=%v face=%v, want false and true", hat.NoPreview, face.NoPreview)
	}
	entries, err := fixture.service.GetModelViewerIneffectiveValues(
		context.Background(),
		result.MemorySessionID,
		"",
		map[string]any{"hat": "0", "face": "0", "outfit": "0"},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.VariableID == "face" || entry.VariableID == "outfit" {
			t.Fatalf("%s value %s reported ineffective", entry.VariableID, entry.Value)
		}
	}
}

func TestLoadModViewerResolvesHiddenSingleValueEffectTargetsAsBlockingVars(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(`[Constants]
global persist $skirt = 0
global persist $outfit = 0
global persist $body = 0
global $clickedSlot
[CommandListClickedSlot]
if $clickedSlot == 1
    $outfit = 1 - $outfit
    if $outfit == 1
        $body = 1
    endif
elif $clickedSlot == 2
    $skirt = 1 - $skirt
endif
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $skirt == 1 && $body != 0
drawindexed = 3, 0, 0
endif
`+viewerBodyResources), 0o600); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometry(t, dir)
	if err := os.WriteFile(
		filepath.Join(dir, "body.ib"),
		modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5}),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	result := loadViewerDir(t, dir).result
	outfit := findViewerVariable(result, "outfit")
	if outfit == nil || findViewerVariable(result, "body") != nil || !viewerVariableHasEffect(*outfit, "body") {
		t.Fatalf("variables = %#v", result.Variables)
	}
	dead := computeViewerIneffectiveValues(result, map[string]any{"outfit": "0", "skirt": "0", "body": "0"})
	entry := dead["skirt"]["1"]
	if entry == nil {
		t.Fatalf("dead = %#v", dead)
	}
	foundOutfit, foundBody := false, false
	for _, blocking := range entry {
		if blocking.ID == "outfit" {
			foundOutfit = true
		}
		if blocking.ID == "body" {
			foundBody = true
		}
	}
	if !foundOutfit || foundBody {
		t.Fatalf("blocking = %#v", entry)
	}
	live := computeViewerIneffectiveValues(result, map[string]any{"outfit": "1", "skirt": "0", "body": "1"})
	if live["skirt"]["1"] != nil {
		t.Fatalf("live = %#v", live)
	}
}

func TestLoadModViewerEvaluatesSecondToggleWithoutRebuildingGeometry(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(`[Constants]
global $hat = 0
[KeyHat]
type = cycle
$hat = 0,1
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $hat == 0
drawindexed = 3, 0, 0
else
drawindexed = 3, 3, 0
endif
`+viewerBodyResources), 0o600); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometry(t, dir)
	if err := os.WriteFile(
		filepath.Join(dir, "body.ib"),
		modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5}),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	result := loadViewerDir(t, dir).result
	if len(result.Meshes) != 2 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	geometry := []string{result.Meshes[0].GeometryURL, result.Meshes[1].GeometryURL}
	first := evaluateViewerTransport(result, map[string]any{"hat": "0"})
	second := evaluateViewerTransport(result, map[string]any{"hat": "1"})
	if !first.Meshes[0].Visible || first.Meshes[1].Visible || second.Meshes[0].Visible || !second.Meshes[1].Visible {
		t.Fatalf("first=%#v second=%#v", first.Meshes, second.Meshes)
	}
	if result.Meshes[0].GeometryURL != geometry[0] || result.Meshes[1].GeometryURL != geometry[1] {
		t.Fatal("geometry URLs changed after evaluation")
	}
}

func TestLoadModViewerDrawsReboundIBWithItsOwnOffset(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTextureFile(t, dir, "split.ib", modelViewerUint32Bytes([]uint32{3, 4, 5}))
	result := loadViewerFixture(t, dir, `[Constants]
global $head = -0.25
global $body = -0.125
global persist $split = 1
[KeySplit]
type = cycle
$split = 0,1
[TextureOverrideCharIB]
hash = 33333333
handling = skip
drawindexed = auto
[TextureOverrideCharBody]
hash = 33333333
match_first_index = 10
vb0 = ResourcePos
vb1 = ResourceTc
if $split == 1
ib = ResourceSplitIB
$\global\offset\offset = $head
run = CommandList\global\offset\Offset
drawindexed = 3, 0, 0
ib = ResourceBodyIB
$\global\offset\offset = $body
run = CommandList\global\offset\Offset
else
ib = ResourceBodyIB
drawindexed = 3, 0, 0
ib = null
endif
[ResourceSplitIB]
filename = split.ib
format = DXGI_FORMAT_R32_UINT
`+viewerBodyResources).result
	for split, want := range [][]float64{{0}, {2.75, -0.125}} {
		_, states := EvaluateViewerState(result, map[string]any{"split": split}, "")
		var heights []float64
		for i, state := range states {
			if state.Visible {
				heights = append(heights, result.Meshes[i].Bounds.Min[1])
			}
		}
		if !slices.Equal(heights, want) {
			t.Errorf("split=%d: visible draw heights = %v, want %v", split, heights, want)
		}
	}
}

func TestLoadModViewerConditionalOffset(t *testing.T) {
	t.Parallel()
	result := loadViewerMod(t, t.TempDir(), `[Constants]
global persist $height = 0
[KeyHeight]
type = cycle
$height = 0,1,2
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $height == 1
    $\global\offset\offset = -0.25
else
    $\global\offset\offset = -0.125
endif
if $height != 0
    run = CommandList\global\offset\Offset
endif
drawindexed = auto
`+viewerBodyResources)
	for height, want := range []float32{0, -0.25, -0.125} {
		_, states := EvaluateViewerState(result, map[string]any{"height": height}, "")
		if got := states[0].OffsetY; got != want {
			t.Errorf("height=%d: offset = %v, want %v", height, got, want)
		}
	}
	if !viewerEvalStatesDiffer(
		evaluateViewerTransport(result, nil),
		evaluateViewerTransport(result, map[string]any{"height": 1}),
	) {
		t.Fatal("enabling the offset did not change the preview")
	}
}

func TestLoadModViewerResolvesVarDrawindexedAndHidesUnusedAutoDraws(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(`[Constants]
global $n = 3
global $off = 0
global persist $top = 0
[KeySwap]
type = cycle
$top = 0,1
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $top == 0
drawindexed = $n, $off, 0
endif
if $top == 1
drawindexed = $n, 3, 0
endif
[TextureOverrideBodyIB]
hash = beef0013
handling = skip
drawindexed = auto
`+viewerBodyResources), 0o600); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometry(t, dir)
	if err := os.WriteFile(
		filepath.Join(dir, "body.ib"),
		modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5}),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	result := loadViewerDir(t, dir).result
	if len(result.Meshes) != 2 || findViewerVariable(result, "top") == nil {
		t.Fatalf("result = %#v", result)
	}
	first := evaluateViewerTransport(result, map[string]any{"top": "0"})
	second := evaluateViewerTransport(result, map[string]any{"top": "1"})
	if !first.Meshes[0].Visible || first.Meshes[1].Visible || second.Meshes[0].Visible || !second.Meshes[1].Visible {
		t.Fatalf("first=%#v second=%#v", first.Meshes, second.Meshes)
	}
}

func TestLoadModViewerExpandsTopLessThanTwoAgainstCycleValues(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(`[Constants]
global persist $top = 0
[KeySwap]
type = cycle
$top = 0,1,2
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $top < 2
drawindexed = 3, 0, 0
endif
if $top == 2
drawindexed = 3, 3, 0
endif
`+viewerBodyResources), 0o600); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometry(t, dir)
	if err := os.WriteFile(
		filepath.Join(dir, "body.ib"),
		modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5}),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	result := loadViewerDir(t, dir).result
	if len(result.Meshes) != 2 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	low := evaluateViewerTransport(result, map[string]any{"top": "0"})
	high := evaluateViewerTransport(result, map[string]any{"top": "2"})
	if !low.Meshes[0].Visible || low.Meshes[1].Visible || high.Meshes[0].Visible || !high.Meshes[1].Visible {
		t.Fatalf("low=%#v high=%#v", low.Meshes, high.Meshes)
	}
}

func TestLoadModViewerCollapsesPerFrameDrawindexedAnimation(t *testing.T) {
	dir := t.TempDir()
	result := loadViewerMod(t, dir, `[Constants]
global $fps = 15
global $frame = 0
[Present]
post $frame = time * $fps
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $frame == 0
drawindexed = 3, 0, 0
elif $frame == 1
drawindexed = 3, 0, 0
endif
`+viewerBodyResources)
	if len(result.Animations) != 1 || len(result.Meshes) != 1 || len(result.Meshes[0].PositionVariants) != 0 {
		t.Fatalf("result = %#v", result)
	}
	first := evaluateViewerTransport(result, map[string]any{"frame": 0})
	second := evaluateViewerTransport(result, map[string]any{"frame": 1})
	missing := evaluateViewerTransport(result, map[string]any{"frame": 2})
	if !first.Meshes[0].Visible || !second.Meshes[0].Visible || !missing.Meshes[0].Visible {
		t.Fatalf("first=%#v second=%#v missing=%#v", first.Meshes, second.Meshes, missing.Meshes)
	}
}

func TestLoadModViewerPreservesDrawsThatDifferOnlyByBaseVertex(t *testing.T) {
	dir := t.TempDir()
	result := loadViewerMod(t, dir, `[Constants]
global $mode = 0
[KeyMode]
type = cycle
$mode = 0, 1
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $mode == 0
drawindexed = 3, 0, 0
elif $mode == 1
drawindexed = 3, 0, 1
endif
`+viewerBodyResources)
	if len(result.Meshes) != 2 || len(result.Meshes[0].PositionVariants) != 0 ||
		len(result.Meshes[1].PositionVariants) != 0 {
		t.Fatalf("result = %#v", result)
	}
	if result.Meshes[0].GeometryURL == result.Meshes[1].GeometryURL {
		t.Fatal("different base vertices share geometry")
	}
	first := evaluateViewerTransport(result, map[string]any{"mode": "0"})
	second := evaluateViewerTransport(result, map[string]any{"mode": "1"})
	if !first.Meshes[0].Visible || first.Meshes[1].Visible || second.Meshes[0].Visible || !second.Meshes[1].Visible {
		t.Fatalf("first=%#v second=%#v", first.Meshes, second.Meshes)
	}
}

func TestLoadModViewerDoesNotTreatExcludedElseBranchAsVisible(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mod.ini"), []byte(`[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if 1
    drawindexed = 3, 0, 0
else
    drawindexed = 3, 3, 0
endif
`+viewerBodyResources), 0o600); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometry(t, dir)
	if err := os.WriteFile(
		filepath.Join(dir, "body.ib"),
		modelViewerUint32Bytes([]uint32{0, 1, 2, 3, 4, 5}),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	result := loadViewerDir(t, dir).result
	if len(result.Meshes) != 1 {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	if !modelViewerDNFIsTrue(result.Meshes[0].Conditions) {
		t.Fatalf("conditions = %#v", result.Meshes[0].Conditions)
	}
	evaluated := evaluateViewerTransport(result, map[string]any{})
	if len(evaluated.Meshes) != 1 || !evaluated.Meshes[0].Visible {
		t.Fatalf("evaluated = %#v", evaluated.Meshes)
	}
}

func readViewerMesh(t *testing.T, protocol *infra.Protocol, url string) modelViewerMeshPayload {
	t.Helper()
	raw := readModelViewerProtocolBytes(t, protocol, url)
	if len(raw) < 32 || string(raw[:4]) != "MVG3" {
		t.Fatal("invalid mesh header")
	}
	counts := make([]int, 7)
	total := 32
	for index := range counts {
		counts[index] = int(binary.LittleEndian.Uint32(raw[4+index*4:]))
		if index == 5 {
			total += counts[index]
		} else {
			total += counts[index] * 4
		}
	}
	if len(raw) != total {
		t.Fatalf("mesh bytes = %d, want %d", len(raw), total)
	}
	payload := modelViewerMeshPayload{}
	offset := 32
	for index, values := range []*[]float32{
		&payload.Positions, &payload.Normals, &payload.Tangents, &payload.UVs, &payload.UVs1,
	} {
		if counts[index] == 0 {
			continue
		}
		*values = make([]float32, counts[index])
		for i := range *values {
			(*values)[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[offset:]))
			offset += 4
		}
	}
	if counts[5] > 0 {
		payload.Colors = append([]uint8(nil), raw[offset:offset+counts[5]]...)
		offset += counts[5]
	}
	payload.Indices = make([]uint32, counts[6])
	for i := range payload.Indices {
		payload.Indices[i] = binary.LittleEndian.Uint32(raw[offset:])
		offset += 4
	}
	return payload
}

func findViewerVariable(payload ModelViewerTransport, id string) *ModelViewerVariable {
	for index := range payload.Variables {
		if payload.Variables[index].ID == id {
			return &payload.Variables[index]
		}
	}
	return nil
}

func viewerVariableHasEffect(variable ModelViewerVariable, name string) bool {
	for _, effect := range variable.Effects {
		if effect.Var == name {
			return true
		}
	}
	return false
}

func sortInts(values []int) {
	for i := range values {
		for j := i + 1; j < len(values); j++ {
			if values[j] < values[i] {
				values[i], values[j] = values[j], values[i]
			}
		}
	}
}
