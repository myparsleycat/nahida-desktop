package modelviewer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestViewerFrameRecords(t *testing.T) {
	for _, modern := range []bool{false, true} {
		for _, damage := range []string{"", "map", "frames"} {
			t.Run(fmt.Sprintf("modern=%t/damage=%s", modern, damage), func(t *testing.T) {
				dir := t.TempDir()
				var present, sections strings.Builder
				phase := "nhd_fi_phase_frame"
				if modern {
					phase = "nhd_ca_phase_frame"
				}
				count := 2
				if modern && damage == "" {
					count = 4097
				}
				clock := fmt.Sprintf("$frame = (time * $fps %% %d + 5) // 1", count)
				phaseExpr := fmt.Sprintf("(time * $fps) %% %d", count)
				wantFPS := 24.0
				if modern && damage == "map" {
					clock = "if $tick % 2 == 0\nif $frame < 6\n$frame = $frame + 1\nelse\n$frame = 5\nendif\nendif\npost $tick = $tick + 1"
					phaseExpr = "($frame - (5)) + (($tick % 2) / 2)"
					wantFPS = 30
				}
				initialFPS := 24
				if modern && damage == "" {
					initialFPS = 0
					wantFPS = 0
					phaseExpr += "\nif $frame == 7\n$frame = 8\nendif"
				}
				divide := modern && damage == "frames" || !modern && damage == "map"
				if divide {
					wantFPS = 48
					if modern {
						initialFPS, wantFPS = 0, 0
					}
					clock = fmt.Sprintf("$frame = (time * 1152 / $fps %% %d + 5) // 1", count)
					phaseExpr = fmt.Sprintf("(time * 1152 / $fps) %% %d", count)
				}
				guard := "if $mod_enabled && $enabled == 1"
				if !modern && damage == "frames" {
					guard = "if $mod_enabled == 0 || $enabled == 1"
				}
				if modern {
					guard = "$canPlay = $enabled == 1\nif $canPlay"
				}
				fmt.Fprintf(
					&present,
					"[Constants]\nglobal $frame = 5\nglobal $fps = %d\nglobal $enabled = 1\nglobal $mod_enabled = 0\nglobal $canPlay = 0\nglobal $tick = 0\nglobal $%s = 0\n[Present]\n%s\n%s\n$%s = %s\nendif\n",
					initialFPS,
					phase,
					guard,
					clock,
					phase,
					phaseExpr,
				)
				for index, name := range []string{"Body", "Limb"} {
					words := 10 + index*4
					if modern && index == 0 {
						words = 6
					}
					base := make([]float32, 8*words)
					for v := range 8 {
						base[v*words] = float32(v + index*10)
						base[v*words+1] = float32(v % 2)
						base[v*words+4] = 1
						if words >= 10 {
							base[v*words+6] = 1
							base[v*words+9] = 1
						}
						if words == 14 {
							base[v*words+10] = 1
							base[v*words+13] = 1
						}
					}
					frames := make([]float32, count*words)
					for i := range count {
						copy(frames[i*words:], base[words:2*words])
					}
					frames[words] += 4
					if words >= 10 {
						frames[words+9] = -1
					}
					if words == 14 {
						frames[words+13] = -1
					}
					if damage == "frames" && index == 1 {
						frames = frames[:len(frames)-1]
					}
					mapIndex := uint32(1)
					if damage == "map" && index == 1 {
						mapIndex = 8
					}
					writeTextureFile(t, dir, name+"Position.buf", modelViewerFloat32Bytes(base))
					writeTextureFile(t, dir, name+"F.buf", modelViewerFloat32Bytes(frames))
					writeTextureFile(t, dir, name+"M.buf", modelViewerUint32Bytes([]uint32{mapIndex}))
					var call, bind, out, shaderOut, write string
					if modern {
						fmt.Fprintf(&present, "pre run = CommandList%s\n", name)
						call = fmt.Sprintf("[CommandList%s]\nx187 = $%s\nrun = CustomShader%s\n", name, phase, name)
						bind = "ResourceWork" + name + " = copy ResourceBase" + name + "\ncs-u5 = ref ResourceWork" + name
						out = "cs-u5 = null\nResourcePosition" + name + " = copy ResourceWork" + name
						shaderOut = `RWBuffer<uint> output : register(u5);
void storeRecord(uint v, Record r) { for (uint i=0;i<WORDS;i++) output[v*WORDS+i]=r.w[i]; }`
						write = "storeRecord(map[k], result);"
					} else {
						fmt.Fprintf(&present, "x187 = $%s\nrun = CustomShader%s\n", phase, name)
						bind = "cs-u5 = copy ResourceBase" + name
						out = "ResourcePosition" + name + " = ref cs-u5"
						shaderOut = "RWStructuredBuffer<Record> output : register(u5);"
						write = "output[map[k]] = result;"
					}
					fmt.Fprintf(&sections, `%[1]s[CustomShader%[2]s]
cs = %[2]s.hlsl
cs-t50 = ResourceFrames%[2]s
cs-t51 = ResourceMap%[2]s
%[3]s
Dispatch = 1, 1, 1
%[4]s
[ResourceBase%[2]s]
filename = %[2]sPosition.buf
stride = %[5]d
[ResourcePosition%[2]s]
filename = %[2]sPosition.buf
stride = %[5]d
[ResourceFrames%[2]s]
filename = %[2]sF.buf
stride = %[5]d
[ResourceMap%[2]s]
format = DXGI_FORMAT_R32_UINT
filename = %[2]sM.buf
[TextureOverride%[2]s]
run = CommandListDetect
vb0 = ResourcePosition%[2]s
vb1 = ResourceTc
ib = ResourceBodyIB
drawindexed = 3, 0, 0
`, call, name, bind, out, words*4)
					shader := fmt.Sprintf(`#define WORDS %d
#define FRAMES %d
#define COUNT 1
struct Record { uint w[WORDS]; };
Texture1D<float4> IniParams : register(t120);
StructuredBuffer<Record> frames : register(t50);
Buffer<uint> map : register(t51);
%s
float3 load3(Record r, uint n) { return asfloat(uint3(r.w[n],r.w[n+1],r.w[n+2])); }
void store3(inout Record r,uint n,float3 v) { r.w[n]=asuint(v.x); r.w[n+1]=asuint(v.y); r.w[n+2]=asuint(v.z); }
[numthreads(64,1,1)]
void main(uint3 id : SV_DispatchThreadID) {
    uint k=id.x;
    if(k>=COUNT) return;
    float phase = IniParams.Load(int2(187, 0)).x;
    uint a = (uint)floor(phase);
    uint b = a+1==FRAMES ? 0 : a+1;
    float t = frac(phase);
    Record A = frames[a * COUNT + k];
    Record B = frames[b * COUNT + k];
    Record result = A;
    store3(result, 0, lerp(load3(A, 0), load3(B, 0), t));
    store3(result, 3, lerp(load3(A, 3), load3(B, 3), t));
    for (uint n=6;n<WORDS;n+=4) {
        store3(result,n,lerp(load3(A,n),load3(B,n),t));
        result.w[n+3]=t<0.5 ? A.w[n+3] : B.w[n+3];
    }
    %s
}`, words, count, shaderOut, write)
					writeTextureFile(t, dir, name+".hlsl", []byte(shader))
				}
				sections.WriteString(
					"[CommandListKept]\nif $frame == 5\nib = ResourceBodyIB\nelse if $frame == 6\nib = ResourceBodyIB\nendif\n",
				)
				sections.WriteString(
					"[CommandListDetect]\nrun = CommandListMark\n[CommandListMark]\n$mod_enabled = 1\n",
				)
				if damage == "map" {
					sections.WriteString("$enabled = 1\n[KeyEnabled]\ntype = cycle\nkey = j\n$enabled = 0,1\n")
				}
				sections.WriteString("[KeyFPS]\nkey = k\ntype = cycle\n$fps = 24,48\n")
				fpsID, enabledID := "fps", "enabled"
				if !modern && damage == "" {
					writeTextureFile(t, dir, "zz.ini", []byte("namespace = Other\n[CommandListDetect]\nx187 = 0\n"))
					fpsID, enabledID = "mod::fps", "mod::enabled"
				}
				fixture := loadViewerFixture(t, dir, present.String()+sections.String()+viewerBodyResources)
				model := fixture.result
				if len(model.Animations) != 1 || len(model.ComputeDeformers) != 1 {
					t.Fatalf(
						"meshes=%d clips=%d deformers=%d",
						len(model.Meshes),
						len(model.Animations),
						len(model.ComputeDeformers),
					)
				}
				clip, d := model.Animations[0], model.ComputeDeformers[0]
				if modern && damage == "" {
					frame := clip.Frames[2]
					state, _ := EvaluateViewerState(model, frame.Values, "")
					if frame.Index != 7 || state[clip.ID] != float64(8) {
						t.Errorf(
							"expected playback frame 7 to select resource 8, got %d and %v",
							frame.Index,
							state[clip.ID],
						)
					}
				}
				wantMeshes := 2
				if damage != "" {
					wantMeshes = 1
				}
				if clip.DeformerID != d.ID || clip.FrameStart != 5 || clip.FrameEnd != 5+count-1 ||
					clip.FPS != wantFPS ||
					len(d.MeshIDs) != wantMeshes ||
					len(model.Meshes) != 2 {
					t.Fatalf(
						"clip %s %d..%d fps=%g bound=%v meshes=%d",
						clip.DeformerID,
						clip.FrameStart,
						clip.FrameEnd,
						clip.FPS,
						d.MeshIDs,
						len(model.Meshes),
					)
				}
				previewFPS := slices.ContainsFunc(
					model.Variables,
					func(v ModelViewerVariable) bool { return v.ID == fpsID && !v.NoPreview },
				)
				if wantFPS != 30 && !previewFPS {
					t.Error("FPS selector does not affect preview")
				}
				resolved, _ := EvaluateViewerState(model, map[string]any{fpsID: "48"}, "")
				effective := wantFPS
				if wantFPS != 30 {
					effective = 48
				}
				if divide {
					effective = 24
				}
				if got := clip.PlaybackFPS(resolved); got != effective {
					t.Errorf("playback FPS = %g, want %g", got, effective)
				}
				resolved[enabledID] = "0"
				if got := clip.PlaybackFPS(resolved); got != 0 {
					t.Errorf("disabled phase advances at %g FPS", got)
				}
				if wantFPS != 30 {
					resolved[enabledID] = "1"
					resolved[fpsID] = "0"
					if got := clip.PlaybackFPS(resolved); got != 0 {
						t.Errorf("zero FPS advances at %g", got)
					}
				}
				canceled, cancel := context.WithCancel(t.Context())
				cancel()
				_, readErr := fixture.service.ReadResource(canceled, d.RecordTracks[0].Frames.URL)
				if !errors.Is(readErr, context.Canceled) {
					t.Errorf("canceled frame bank read returned %v", readErr)
				}
				kernel, err := fixture.service.NewComputeDeformer(t.Context(), d)
				if err != nil {
					t.Fatal(err)
				}
				for _, index := range []int{5, 6, clip.FrameEnd, 5} {
					frame, err := kernel.Frame(index, 0, nil)
					if err != nil {
						t.Fatal(err)
					}
					for track := range wantMeshes {
						offset := track * 3
						delta := 0
						if index == 6 {
							delta = 1
						}
						want := float32(1 + track*10 + delta*4)
						if frame.Positions[(offset+1)*3] != want || frame.Positions[offset*3] != float32(track*10) ||
							((!modern || track == 1) && frame.Tangents[(offset+1)*4+3] != float32(1-2*delta)) ||
							(track == 1 && frame.SecondTangents[(offset+1)*4+3] != float32(1-2*delta)) ||
							clip.Frames[index-5].Values[clip.ID] != float64(index) {
							t.Fatalf("frame=%d positions=%v tangents=%v", index, frame.Positions, frame.Tangents)
						}
					}
				}
			})
		}
	}
}
