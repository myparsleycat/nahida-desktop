//go:build native_kernels && amd64

package modelviewer

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"syscall"
	"testing"

	"golang.org/x/sys/cpu"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/nativecompute"
)

func bundledViewerService(t *testing.T) *Service {
	t.Helper()
	const cacheEnv = "NAHIDA_TEST_VIEWER_KERNEL_CACHE"
	cache := os.Getenv(cacheEnv)
	if cache == "" {
		// Windows keeps the DLL file locked until the subprocess exits.
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^"+t.Name()+"$")
		cmd.Env = append(cmd.Environ(), cacheEnv+"="+t.TempDir())
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("viewer kernel subprocess: %v\n%s", err, output)
		}
		return nil
	}
	store, err := appdata.Open(cache)
	if err != nil {
		t.Fatal(err)
	}

	service := New()
	service.UseAppData(store)
	service.UseNativeCompute(nativecompute.New(store, nil))
	return service
}

func TestPackedSkinningBundledKernelMatchesGo(t *testing.T) {
	t.Parallel()
	service := bundledViewerService(t)
	if service == nil {
		return
	}
	available := cpu.X86.HasAVX && cpu.X86.HasF16C
	procs := service.skinning()
	if (procs.legacy != 0) != available || (procs.variants != 0) != available || (procs.efmi != 0) != available {
		t.Fatalf(
			"loaded legacy = %t, loaded variants = %t, loaded EFMI = %t, want all %t",
			procs.legacy != 0,
			procs.variants != 0,
			procs.efmi != 0,
			available,
		)
	}
	session := service.protocol.CreateMemorySession()
	t.Cleanup(func() { service.protocol.CleanupMemorySession(session) })
	source := func(t *testing.T, id string, stride int, data []byte) ModelViewerComputeBinarySource {
		t.Helper()
		url, storeErr := service.protocol.StoreMemoryBuffer(session, id, data, "application/octet-stream")
		if storeErr != nil {
			t.Fatal(storeErr)
		}
		return ModelViewerComputeBinarySource{URL: url, Stride: stride, ByteLength: int64(len(data))}
	}
	blend := func(weights [4]float32, bones [4]uint32) []byte {
		record := make([]byte, computeBlendStride)
		for i := range 4 {
			binary.LittleEndian.PutUint32(record[i*4:], math.Float32bits(weights[i]))
			binary.LittleEndian.PutUint32(record[16+i*4:], bones[i])
		}
		return record
	}
	errorText := func(err error) string {
		if err == nil {
			return ""
		}
		return err.Error()
	}

	half := float32(math.Sqrt(0.5))
	identity := []float32{1, 1, 1, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0}
	turned := []float32{2, 1, 1, 1, -1, 0, 0, -half, 0, -half, 0, 0, 0, 0}
	orthogonal := []float32{1, 2, 1, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0}
	single := blend([4]float32{1}, [4]uint32{})
	checkFrame := func(t *testing.T, frame float64, gotFrame, wantFrame ComputeFrame) {
		t.Helper()
		for _, stream := range []struct {
			name      string
			got, want []float32
		}{
			{"positions", gotFrame.Positions, wantFrame.Positions},
			{"normals", gotFrame.Normals, wantFrame.Normals},
			{"tangents", gotFrame.Tangents, wantFrame.Tangents},
		} {
			if len(stream.got) != len(stream.want) {
				t.Fatalf("frame %g %s length = %d, want %d",
					frame, stream.name, len(stream.got), len(stream.want))
			}
			for i, value := range stream.want {
				if math.Float32bits(stream.got[i]) != math.Float32bits(value) {
					t.Fatalf("frame %g %s[%d] = %08x, want %08x",
						frame, stream.name, i, math.Float32bits(stream.got[i]), math.Float32bits(value))
				}
			}
		}
	}
	compare := func(t *testing.T, d ModelViewerComputeDeformerTransport, observed skinningProcs, calls *int) {
		t.Helper()
		modelService := NewWithOptions(Options{Protocol: service.protocol})
		modelService.skinning = func() skinningProcs { return observed }
		got, err := modelService.NewComputeDeformer(t.Context(), d)
		if err != nil {
			t.Fatal(err)
		}
		want, err := NewComputeDeformer(t.Context(), d, service.ReadResource)
		if err != nil {
			t.Fatal(err)
		}
		for _, frame := range []int{0, 1, 2, 0} {
			*calls = 0
			actual, err := got.Frame(frame, 0, nil)
			if err != nil {
				t.Fatal(err)
			}
			if cpu.X86.HasAVX && *calls != 1 {
				t.Fatalf("frame %d: native calls = %d, want 1", frame, *calls)
			}
			expected, err := want.Frame(frame, 0, nil)
			if err != nil {
				t.Fatal(err)
			}
			checkFrame(t, float64(frame), actual, expected)
		}
	}
	t.Run("shape passes without pose", func(t *testing.T) {
		if (procs.shapeBlend != 0) != cpu.X86.HasAVX {
			t.Fatalf("shape blend available = %t, want %t", procs.shapeBlend != 0, cpu.X86.HasAVX)
		}
		const vertices = 32769
		for _, stride := range []int{40, 44} {
			buffer := func(name string, seed int) ModelViewerComputeBinarySource {
				values := make([]float32, vertices*(stride/4))
				for i := range values {
					values[i] = float32((i*seed)%103-51) / 17
				}
				return source(t, name+strconv.Itoa(stride), stride, modelViewerFloat32Bytes(values))
			}
			d := ModelViewerComputeDeformerTransport{
				Kind: modelViewerGIMIShapePoseKind, VertexCount: vertices, Base: buffer("base", 7),
				ShapePasses: []ModelViewerComputeShapePass{
					{Target: buffer("first", 5), Bias: 0.17, Amplitude: 0.8, PhaseRate: 1, AngularScale: 1},
					{Target: buffer("second", 11), Bias: -0.32},
				},
			}
			got, err := service.NewComputeDeformer(t.Context(), d)
			if err != nil {
				t.Fatal(err)
			}
			want, err := NewComputeDeformer(t.Context(), d, service.ReadResource)
			if err != nil {
				t.Fatal(err)
			}
			for _, phase := range []float64{0.2, 1.7} {
				actual, err := got.Frame(0, phase, nil)
				if err != nil {
					t.Fatal(err)
				}
				expected, err := want.Frame(0, phase, nil)
				if err != nil {
					t.Fatal(err)
				}
				checkFrame(t, phase, actual, expected)
			}
		}
	})
	t.Run("shape pose", func(t *testing.T) {
		if (procs.shapePose != 0) != cpu.X86.HasAVX {
			t.Fatalf("shape pose available = %t, want %t", procs.shapePose != 0, cpu.X86.HasAVX)
		}
		base := []float32{1.0003, 2, -3, 0, 1, 0, 1, 0, 0, -1}
		target := []float32{2, 3, 1, 0.5, 0.5, 0, 1, 0.5, 0, -1}
		d := ModelViewerComputeDeformerTransport{
			Kind: modelViewerGIMIShapePoseKind, VertexCount: 2,
			Base: source(t, "shape-base", 40, modelViewerFloat32Bytes(slices.Repeat(base, 2))),
			ShapePasses: []ModelViewerComputeShapePass{{
				Target: source(t, "shape-target", 40, modelViewerFloat32Bytes(slices.Repeat(target, 2))), Bias: 0.25,
			}},
			Pose: &ModelViewerComputePoseSource{
				Blend: source(t, "shape-blend", 32, slices.Concat(
					blend([4]float32{0.25, 0.75}, [4]uint32{0, 1}), make([]byte, 32))),
				Frames: source(
					t,
					"shape-pose",
					56,
					modelViewerFloat32Bytes(slices.Concat(identity, turned, orthogonal, identity)),
				),
				BoneCount:  2,
				FrameCount: 2,
			},
		}
		var calls int
		var observed skinningProcs
		observed.shapeBlend = procs.shapeBlend
		if procs.shapePose != 0 {
			observed.shapePose = syscall.NewCallback(
				func(n, count, weights, bones, palette, p, normals, tangents uintptr) uintptr {
					calls++
					_, _, _ = syscall.SyscallN(procs.shapePose, n, count, weights, bones, palette, p, normals, tangents)
					return 0
				},
			)
		}
		compare(t, d, observed, &calls)
	})
	t.Run("cyclic", func(t *testing.T) {
		if (procs.cyclic != 0) != cpu.X86.HasAVX {
			t.Fatalf("cyclic available = %t, want %t", procs.cyclic != 0, cpu.X86.HasAVX)
		}
		matrix := []float32{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0}
		moved := []float32{0, 0.5, 0, -1, 0.25, 0, 1, 0, 0, 1, -0.5, 2}
		d := ModelViewerComputeDeformerTransport{
			Kind: modelViewerPackedObjectKind, VertexCount: 2,
			Base: source(t, "cyclic-base", 20, bytes.Repeat(packedHalfVertex(), 2)),
			Pose: &ModelViewerComputePoseSource{
				Blend: source(
					t,
					"cyclic-blend",
					32,
					slices.Concat(single, blend([4]float32{0.125, 0.875}, [4]uint32{1, 0, math.MaxUint32, 0})),
				),
				Frames: source(
					t,
					"cyclic-pose",
					48,
					modelViewerFloat32Bytes(slices.Concat(matrix, moved, moved, matrix)),
				),
				BoneCount:  2,
				FrameCount: 2,
			},
		}
		var calls int
		var observed skinningProcs
		if procs.cyclic != 0 {
			observed.cyclic = syscall.NewCallback(func(n, weights, bones, palette, base, p, normals uintptr) uintptr {
				calls++
				_, _, _ = syscall.SyscallN(procs.cyclic, n, weights, bones, palette, base, p, normals)
				return 0
			})
		}
		compare(t, d, observed, &calls)
	})
	tests := []struct {
		name      string
		vertices  int
		bones     int
		blend     []byte
		poses     [][]float32
		wantError string
		directOK  bool
		efmiOK    bool
		shapes    bool
	}{
		{
			name: "one bone", vertices: 1, bones: 1, blend: single,
			poses: [][]float32{identity, turned},
		},
		{
			name: "two bones with translation", vertices: 2, bones: 2,
			blend: slices.Concat(single, blend([4]float32{0.25, 0.75}, [4]uint32{1, 0, 1, 1})),
			poses: [][]float32{
				identity, {1, 1, 1, 0.5, 0, 0, half, 0, 0, half, 0.1, 0.2, 0, 0},
				turned, {1, 2, 1, 0, 0, 0.5, 0, 0, half, half, 0, 0.1, 0.3, 0},
			},
			shapes: true,
		},
		{
			name: "orthogonal second influence", vertices: 1, bones: 2,
			blend: blend([4]float32{0.5, 0.5}, [4]uint32{0, 1, 0, 0}),
			poses: [][]float32{identity, orthogonal, identity, orthogonal},
		},
		{
			name: "largest finite float16", vertices: 1, bones: 1, blend: single,
			poses: [][]float32{
				{65504, 1, 1, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0},
				{65504, 1, 1, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0},
			},
		},
		{
			name: "float16 overflow", vertices: 1, bones: 1, blend: single,
			poses: [][]float32{
				{65520, 1, 1, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0},
				{65520, 1, 1, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0},
			},
			wantError: "packed dual-quaternion position exceeds finite float16 range",
			efmiOK:    true,
		},
		{
			name: "degenerate pose at vertex 1", vertices: 2, bones: 2,
			blend:     slices.Concat(single, blend([4]float32{1}, [4]uint32{1, 1, 1, 1})),
			poses:     [][]float32{identity, make([]float32, 14), identity, make([]float32, 14)},
			wantError: "invalid packed dual-quaternion pose at vertex 1",
			directOK:  true,
		},
		{
			name: "non-finite pose at zero weight", vertices: 1, bones: 1, blend: single,
			poses: [][]float32{
				identity, {1, 1, 1, 0, 0, 0, float32(math.Inf(1)), 0, 0, 1, 0, 0, 0, 0},
			},
			wantError: "invalid packed dual-quaternion pose at vertex 0",
		},
	}
	variants := []struct {
		pose   ModelViewerDualQuaternionVariant
		native packedSkinningVariant
		efmi   bool
	}{
		{"", packedSkinningLegacy, false},
		{modelViewerObjectPoseVariant, packedSkinningObject, false},
		{modelViewerObjectDirectPoseVariant, packedSkinningObjectDirect, false},
		{modelViewerEFMIArmatureVariant, packedSkinningEFMITyped, true},
		{modelViewerEFMICompactVariant, packedSkinningEFMICompact, true},
	}
	for index, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			id := strconv.Itoa(index)
			descriptor := ModelViewerComputeDeformerTransport{
				Kind: modelViewerPackedDualQuaternionKind, ID: "packed-" + id, VertexCount: tt.vertices,
				Base: source(t,
					"base-"+id, computePackedVertexStride, bytes.Repeat(packedHalfVertex(), tt.vertices),
				),
				Pose: &ModelViewerComputePoseSource{
					Blend: source(t, "blend-"+id, computeBlendStride, tt.blend),
					Frames: source(t,
						"pose-"+id, computeDualQuaternionSize, modelViewerFloat32Bytes(slices.Concat(tt.poses...)),
					),
					BoneCount: tt.bones, FrameCount: 2,
				},
			}
			floatSource := func(name string, vertices []float32) ModelViewerComputeBinarySource {
				buffer := source(t, name+"-"+id, computePackedFloatStride, modelViewerFloat32Bytes(vertices))
				buffer.Encoding = modelViewerPackedFloatEncoding
				return buffer
			}
			efmiBase := floatSource(
				"efmi-base", slices.Repeat([]float32{1.0003, 2, 3, 1, 0.25, -0.5, 0.75}, tt.vertices),
			)
			var shapes []ModelViewerComputeShapePass
			if tt.shapes {
				shapes = []ModelViewerComputeShapePass{
					{
						Target: floatSource("efmi-first", []float32{
							2.1, 1, 1.5, 1, 0, 1, 0,
							3.1, 1, 1.5, 1, 0, 1, 0,
						}),
						PhaseRate: 3.0, WrapAt: 1.0, AngularScale: 2.0, Amplitude: 0.5, Bias: 0.25,
					},
					{
						Target: floatSource("efmi-second", []float32{
							-2.1, 4, 3.5, 1, 1, 0, 0,
							-4.1, 4, 3.5, 1, 1, 0, 0,
						}),
						PhaseRate: 0.5, PhaseOffset: 1.5, AngularScale: 2.0, Amplitude: 0.25, Bias: -0.35,
					},
				}
			}
			for _, variant := range variants {
				name := string(variant.pose)
				if name == "" {
					name = "legacy"
				}
				t.Run(name, func(t *testing.T) {
					descriptor := descriptor
					pose := *descriptor.Pose
					pose.DualQuaternionVariant = variant.pose
					descriptor.Pose = &pose
					wantError := tt.wantError
					if (variant.pose == modelViewerObjectDirectPoseVariant || variant.efmi) && tt.directOK {
						wantError = ""
					}
					if variant.efmi {
						descriptor.Base, descriptor.ShapePasses = efmiBase, shapes
						if tt.efmiOK {
							wantError = ""
						}
					}
					var calls []packedSkinningVariant
					observed := skinningProcs{}
					if available {
						observed.legacy = syscall.NewCallback(func(args uintptr) uintptr {
							calls = append(calls, packedSkinningLegacy)
							result, _, _ := syscall.SyscallN(procs.legacy, args)
							return result
						})
						observed.variants = syscall.NewCallback(func(args, variant uintptr) uintptr {
							calls = append(calls, packedSkinningVariant(variant))
							result, _, _ := syscall.SyscallN(procs.variants, args, variant)
							return result
						})
						observed.efmi = syscall.NewCallback(func(args, variant, shapes, count uintptr) uintptr {
							calls = append(calls, packedSkinningVariant(variant))
							result, _, _ := syscall.SyscallN(procs.efmi, args, variant, shapes, count)
							return result
						})
					}
					modelService := NewWithOptions(Options{Protocol: service.protocol})
					modelService.skinning = func() skinningProcs { return observed }
					got, err := modelService.NewComputeDeformer(t.Context(), descriptor)
					if err != nil {
						t.Fatal(err)
					}
					want, err := NewComputeDeformer(t.Context(), descriptor, service.ReadResource)
					if err != nil {
						t.Fatal(err)
					}

					for _, frame := range []float64{0, 0.25, 0.5, 1, 2} {
						calls = calls[:0]
						phase := frame*0.75 - 0.125
						gotFrame, gotErr := got.compute(frame, phase, nil)
						if available && (len(calls) != 1 || calls[0] != variant.native) {
							t.Fatalf(
								"frame %g: native calls = %v, want one call for variant %d",
								frame,
								calls,
								variant.native,
							)
						}
						wantFrame, wantErr := want.compute(frame, phase, nil)
						if errorText(wantErr) != wantError {
							t.Fatalf("frame %g: Go error = %v, want %q", frame, wantErr, wantError)
						}
						if errorText(gotErr) != errorText(wantErr) {
							t.Fatalf("frame %g: Rust error = %v, want %v", frame, gotErr, wantErr)
						}
						if wantErr != nil {
							continue
						}
						checkFrame(t, frame, gotFrame, wantFrame)
					}
				})
			}
		})
	}
}
