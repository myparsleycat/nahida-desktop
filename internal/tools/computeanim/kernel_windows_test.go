//go:build windows

package computeanim

import (
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unsafe"

	"nahida.live/desktop/internal/d3dtest"
	"nahida.live/desktop/internal/tools/frameswap"
)

func compileKernel(t *testing.T, layout string, params kernelParams) []byte {
	t.Helper()
	source, err := renderKernel(layout, params)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "kernel.hlsl")
	if err := os.WriteFile(path, source, 0o600); err != nil {
		t.Fatal(err)
	}
	code, err := d3dtest.Compile(path)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

// referenceRecord blends two float-word records as the records kernel does.
func referenceRecord(a, b []uint32, t float32, params kernelParams) []uint32 {
	out := slices.Clone(a)
	blend := func(offset int, direction bool) {
		var v [3]float32
		var length2 float32
		for axis := range 3 {
			x := math.Float32frombits(a[offset+axis])
			y := math.Float32frombits(b[offset+axis])
			v[axis] = x + t*(y-x)
			length2 += v[axis] * v[axis]
		}
		if direction && params.Normalize {
			if length2 > 1e-24 {
				scale := float32(1 / math.Sqrt(float64(length2)))
				for axis := range v {
					v[axis] *= scale
				}
			} else {
				for axis := range v {
					v[axis] = math.Float32frombits(a[offset+axis])
				}
			}
		}
		for axis := range 3 {
			out[offset+axis] = math.Float32bits(v[axis])
		}
	}
	blend(0, false)
	if params.Normal >= 0 {
		blend(params.Normal, true)
	}
	for _, tangent := range params.Tangents {
		blend(tangent, true)
		if t >= 0.5 {
			out[tangent+3] = b[tangent+3]
		}
	}
	return out
}

func randomDirection(rng *rand.Rand) [3]float32 {
	x, y, z := rng.Float64()*2-1, rng.Float64()*2-1, rng.Float64()*2-1
	length := math.Sqrt(x*x + y*y + z*z)
	if length < 1e-3 {
		return [3]float32{0, 0, 1}
	}
	return [3]float32{float32(x / length), float32(y / length), float32(z / length)}
}

func TestRecordsKernel(t *testing.T) {
	tests := []struct {
		name     string
		words    int
		normal   int
		tangents []int
	}{
		{name: "position and normal", words: 6, normal: 3},
		{name: "one tangent", words: 10, normal: 3, tangents: []int{6}},
		{name: "two tangents", words: 14, normal: 3, tangents: []int{6, 10}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const frames, vertices, moving = 4, 101, 67
			rng := rand.New(rand.NewPCG(1, uint64(tt.words)))
			params := kernelParams{
				Param: iniParam, Words: tt.words, Count: vertices, Frames: frames, Animated: moving,
				Normalize: true, Normal: tt.normal, Tangents: tt.tangents,
			}
			record := func() []uint32 {
				r := make([]uint32, tt.words)
				for axis := range 3 {
					r[axis] = math.Float32bits(float32(rng.Float64()*4 - 2))
				}
				n := randomDirection(rng)
				for axis := range 3 {
					r[tt.normal+axis] = math.Float32bits(n[axis])
				}
				for _, tangent := range tt.tangents {
					d := randomDirection(rng)
					for axis := range 3 {
						r[tangent+axis] = math.Float32bits(d[axis])
					}
					r[tangent+3] = math.Float32bits(float32(1 - 2*rng.IntN(2)))
				}
				return r
			}
			base := make([][]uint32, vertices)
			for v := range base {
				base[v] = record()
			}
			mapping := rng.Perm(vertices)[:moving]
			packed := make([][]uint32, frames*moving)
			for index := range packed {
				packed[index] = record()
			}
			// Words that are not plain floats must come through a whole phase as
			// they are: a NaN payload, a denormal and a negative zero.
			special := packed[2*moving+5]
			original := slices.Clone(special)
			special[0] = 0x7fc12345
			special[1] = 0x00000001
			special[2] = 0x80000000

			code := compileKernel(t, layoutRecords, params)
			run := func(phase float32) [][]uint32 {
				d := d3dtest.NewDevice(t)
				out := d.Typed(d3dtest.Bytes(slices.Concat(base...)), d3dtest.FormatR32Uint)
				frameBuffer := d.Structured(d3dtest.Bytes(slices.Concat(packed...)), 4*tt.words)
				indices := make([]uint32, moving)
				for k, v := range mapping {
					indices[k] = uint32(v)
				}
				mapBuffer := d.Typed(d3dtest.Bytes(indices), d3dtest.FormatR32Uint)
				params := d.IniParams(map[int][4]float32{iniParam: {phase}})
				d.Dispatch(d.Shader(code), d3dtest.Bindings{
					SRV: map[int]unsafe.Pointer{50: frameBuffer.SRV(), 51: mapBuffer.SRV(), 120: params},
					UAV: map[int]unsafe.Pointer{5: out.UAV()},
				}, [3]int{(moving + threadsPerGroup - 1) / threadsPerGroup, 1, 1})
				vertex := d.CopyToVertexBuffer(out, uint32(4*tt.words))
				words := d3dtest.Words(d.Read(vertex))
				result := make([][]uint32, vertices)
				for v := range result {
					result[v] = words[v*tt.words : (v+1)*tt.words]
				}
				return result
			}

			for _, frame := range []int{0, 2, 3} {
				got := run(float32(frame))
				for v := range vertices {
					want := base[v]
					if k := slices.Index(mapping, v); k >= 0 {
						want = packed[frame*moving+k]
					}
					if !slices.Equal(got[v], want) {
						t.Fatalf("phase %d vertex %d: got %x, want %x", frame, v, got[v], want)
					}
				}
			}

			copy(special, original)
			for _, phase := range []float32{1.25, 3.75, 2.5} {
				a := int(math.Floor(float64(phase)))
				b := (a + 1) % frames
				blend := phase - float32(a)
				got := run(phase)
				for v := range vertices {
					if !slices.Contains(mapping, v) && !slices.Equal(got[v], base[v]) {
						t.Fatalf("phase %v static vertex %d: got %x, want %x", phase, v, got[v], base[v])
					}
				}
				for k, v := range mapping {
					want := referenceRecord(packed[a*moving+k], packed[b*moving+k], blend, params)
					for word := range want {
						x, y := math.Float32frombits(got[v][word]), math.Float32frombits(want[word])
						if math.IsNaN(float64(x)) || math.Abs(float64(x-y)) > 1e-5 {
							t.Fatalf("phase %v vertex %d word %d: got %v, want %v", phase, v, word, x, y)
						}
					}
				}
			}

			for _, phase := range []float32{-0.5, float32(frames)} {
				got := run(phase)
				for k, v := range mapping {
					if !slices.Equal(got[v], packed[k]) {
						t.Fatalf("phase %v vertex %d: got %x, want frame 0", phase, v, got[v])
					}
				}
			}
		})
	}
}

func TestMotionKernelKeepsUnrelatedComponents(t *testing.T) {
	var a, b motionFrame
	var before, after []uint32
	var source []uint32
	for i := range 3 {
		for j := range 4 {
			p := [3]float32{float32(i*4 + j%2), float32(j / 2), 0}
			a.points = append(a.points, p)
			before = append(before, d3dtest.FloatBits(p[0], p[1], p[2], 0, 0, 1, 1, 0, 0, -1)...)
			if i < 2 {
				p[2] = 1
			}
			b.points = append(b.points, p)
			after = append(after, d3dtest.FloatBits(p[0], p[1], p[2]/2, 0, 0, 1, 1, 0, 0, -1)...)
		}
		for _, v := range []uint32{0, 1, 2, 2, 1, 3} {
			source = append(source, uint32(i)*4+v)
		}
	}

	// The last two components split a shared vertex. Only the middle
	// component follows the first component's translation.
	target := slices.Clone(source)
	b.points = append(b.points, [3]float32{4, 1, 1.125}, [3]float32{8, 1, -0.125})
	target[9], target[15] = 12, 13
	a.indices, b.indices = [][]uint32{source}, [][]uint32{target}
	step := new(motionWorkspace).between(a, b)

	code := compileKernel(t, layoutRecords, kernelParams{Param: iniParam, Words: 10, Motion: true})
	device := d3dtest.NewDevice(t)
	delta := device.Structured(step.data, motionStride)
	for _, phase := range []float32{0, 0.5} {
		out := device.Typed(d3dtest.Bytes(before), d3dtest.FormatR32Uint)
		params := device.IniParams(map[int][4]float32{iniParam: {phase}})
		device.Dispatch(device.Shader(code), d3dtest.Bindings{
			SRV: map[int]unsafe.Pointer{50: delta.SRV(), 120: params},
			UAV: map[int]unsafe.Pointer{5: out.UAV()},
		}, [3]int{1, 1, 1})
		want := before
		if phase > 0 {
			want = after
		}
		got := d3dtest.Words(device.Read(device.CopyToVertexBuffer(out, 40)))
		for i, word := range want {
			if got[i] != word {
				t.Fatalf("phase %v vertex %d word %d: got %x want %x", phase, i/10, i%10, got[i], word)
			}
		}
	}
}

func encodeHalf(v float32) uint16 {
	sign := uint16(math.Float32bits(v)>>16) & 0x8000
	magnitude := math.Abs(float64(v))
	if math.IsNaN(magnitude) {
		return sign | 0x7e00
	}
	if magnitude >= 65520 {
		return sign | 0x7c00
	}
	exp := max(-14, math.Ilogb(magnitude))
	units := uint16(math.RoundToEven(math.Ldexp(magnitude, 10-exp)))
	return sign | (uint16(exp+14)<<10 + units)
}

func decodeHalf(h uint16) float32 {
	sign := uint32(h&0x8000) << 16
	exp := uint32(h>>10) & 31
	frac := uint32(h & 0x3ff)
	switch exp {
	case 0:
		return math.Float32frombits(sign | math.Float32bits(float32(frac)*0x1p-24))
	case 31:
		return math.Float32frombits(sign | 0x7f800000 | frac<<13)
	default:
		return math.Float32frombits(sign | (exp+112)<<23 | frac<<13)
	}
}

func TestPackedRecordsKernel(t *testing.T) {
	const frames, vertices, words = 4, 19, 6
	rng := rand.New(rand.NewPCG(24, 6))
	data := make([]uint32, frames*vertices*words)
	record := func(frame, v int) []uint32 {
		start := (frame*vertices + v) * words
		return data[start : start+words]
	}
	randomHalf := func() uint32 { return uint32(encodeHalf(8*rng.Float32() - 4)) }
	for frame := range frames {
		for v := range vertices {
			r := record(frame, v)
			for _, w := range []int{0, 3, 4} {
				r[w] = randomHalf() | randomHalf()<<16
			}
			r[1] = randomHalf() | 0x3c000000
			for _, w := range []int{2, 5} {
				sign := int8(127 - 254*rng.IntN(2))
				r[w] = uint32(uint8(sign)) << 24
				for axis, x := range randomDirection(rng) {
					r[w] |= uint32(uint8(int8(math.RoundToEven(float64(x)*127)))) << (8 * axis)
				}
			}
		}
	}

	// Opposite unit vectors exercise the zero-length midpoint and the -128 SNORM encoding.
	record(2, 0)[5], record(3, 0)[5] = 0x81000080, 0x7f00007f

	params := kernelParams{
		Param: iniParam, Words: words, Count: vertices, Frames: frames, Animated: vertices,
		Packed: true, Normal: -1,
	}
	d := d3dtest.NewDevice(t)
	shader := d.Shader(compileKernel(t, layoutRecords, params))
	frameBuffer := d.Structured(d3dtest.Bytes(data), 4*words)
	indices := make([]uint32, vertices)
	for v := range indices {
		indices[v] = uint32(v)
	}
	mapping := d.Typed(d3dtest.Bytes(indices), d3dtest.FormatR32Uint)
	out := d.Typed(make([]byte, 4*words*vertices), d3dtest.FormatR32Uint)
	for _, phase := range []float32{0, 2, 3, 1.25, 3.75, 2.5} {
		ini := d.IniParams(map[int][4]float32{iniParam: {phase}})
		d.Dispatch(shader, d3dtest.Bindings{
			SRV: map[int]unsafe.Pointer{50: frameBuffer.SRV(), 51: mapping.SRV(), 120: ini},
			UAV: map[int]unsafe.Pointer{5: out.UAV()},
		}, [3]int{1, 1, 1})
		result := d3dtest.Words(d.Read(out))
		blend := phase - float32(int(phase))
		for v := range vertices {
			got := result[v*words : (v+1)*words]
			a, b := record(int(phase), v), record((int(phase)+1)%frames, v)
			if blend == 0 {
				if !slices.Equal(got, a) {
					t.Fatalf("phase %v vertex %d: got %x, want %x", phase, v, got, a)
				}
				continue
			}
			if got[1]>>16 != a[1]>>16 {
				t.Fatalf("phase %v vertex %d position.w: got %04x, want %04x", phase, v, got[1]>>16, a[1]>>16)
			}
			for _, w := range []int{0, 1, 3, 4} {
				for _, shift := range []int{0, 16} {
					if w == 1 && shift == 16 {
						continue
					}
					x, y := decodeHalf(uint16(a[w]>>shift)), decodeHalf(uint16(b[w]>>shift))
					want := float64(x + blend*(y-x))
					value := float64(decodeHalf(uint16(got[w] >> shift)))
					ulp := math.Ldexp(1, max(-14, math.Ilogb(math.Abs(want)))-10)
					if !(math.Abs(value-want) <= ulp) {
						t.Fatalf("phase %v vertex %d word %d bit %d: got %v, want %v", phase, v, w, shift, value, want)
					}
				}
			}
			for _, w := range []int{2, 5} {
				near := a[w]
				if blend >= 0.5 {
					near = b[w]
				}
				if got[w]>>24 != near>>24 {
					t.Fatalf("phase %v vertex %d word %d sign: got %02x, want %02x", phase, v, w, got[w]>>24, near>>24)
				}
				snorm := func(word uint32, axis int) float64 {
					return max(-1, float64(int8(word>>(8*axis)))/127)
				}
				var direction [3]float64
				var length2 float64
				for axis := range direction {
					x, y := snorm(a[w], axis), snorm(b[w], axis)
					direction[axis] = x + float64(blend)*(y-x)
					length2 += direction[axis] * direction[axis]
				}
				for axis := range direction {
					want := snorm(a[w], axis)
					if length2 > 1e-24 {
						want = direction[axis] / math.Sqrt(length2)
					}
					if value := snorm(got[w], axis); math.Abs(value-want) > 1.0/127+1e-6 {
						t.Fatalf("phase %v vertex %d word %d axis %d: got %v, want %v", phase, v, w, axis, value, want)
					}
				}
			}
		}
	}
}

func packEFMINormal(n [3]float32, high uint32) uint32 {
	sum := float32(math.Abs(float64(n[0])) + math.Abs(float64(n[1])) + math.Abs(float64(n[2])))
	x, y, z := n[0]/sum, n[1]/sum, n[2]/sum
	sign := func(v float32) float32 {
		if v >= 0 {
			return 1
		}
		return -1
	}
	if z < 0 {
		x, y = (1-float32(math.Abs(float64(y))))*sign(x), (1-float32(math.Abs(float64(x))))*sign(y)
	}
	xi := int32(math.Round(float64(x * 511)))
	yi := int32(math.Round(float64(y * 511)))
	return high&0xfff00000 | (uint32(yi)&0x3ff)<<10 | uint32(xi)&0x3ff
}

func dispatchEFMI(t *testing.T, code, base, frames, index []byte, phase float32) []byte {
	t.Helper()
	d := d3dtest.NewDevice(t)
	baseBuffer := d.Structured(base, 16)
	frameBuffer := d.Structured(frames, 16)
	indexBuffer := d.Typed(index, d3dtest.FormatR32Uint)
	out := d.Typed(make([]byte, len(base)), d3dtest.FormatR32G32B32A32Uint)
	params := d.IniParams(map[int][4]float32{iniParam: {phase}})
	d.Dispatch(d.Shader(code), d3dtest.Bindings{
		SRV: map[int]unsafe.Pointer{
			50:  baseBuffer.SRV(),
			51:  frameBuffer.SRV(),
			52:  indexBuffer.SRV(),
			120: params,
		},
		UAV: map[int]unsafe.Pointer{5: out.UAV()},
	}, [3]int{(len(base)/16 + threadsPerGroup - 1) / threadsPerGroup, 1, 1})
	return d.Read(out)
}

func TestEFMIRemappedInitialPose(t *testing.T) {
	const ini = `[Constants]
global $swapvar = 0
[Present]
$swapvar = (time * 40 % 2) // 1
if $swapvar == 0
	$swapvar = 1
endif
[TextureOverrideBody]
hash = 11111111
if $swapvar == 0
	vb0 = ResourceBodyPosition.0
elif $swapvar == 1
	vb0 = ResourceBodyPosition.1
endif
draw = 2, 0
[ResourceBodyPosition.0]
type = Buffer
stride = 16
filename = Body0.buf
[ResourceBodyPosition.1]
type = Buffer
stride = 16
filename = Body1.buf
`
	files := map[string][]byte{
		"mod.ini":   []byte(ini),
		"Body0.buf": d3dtest.Bytes(d3dtest.FloatBits(1, 0, 0, 0, 2, 0, 0, 0)),
		"Body1.buf": d3dtest.Bytes(d3dtest.FloatBits(5, 0, 0, 0, 2, 0, 0, 0)),
	}
	p, err := analyzeMod(t.Context(), writeTestMod(t, files), "EFMI", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.tracks) != 1 {
		t.Fatalf("expected an EFMI track, kept %+v", p.kept)
	}

	target := generateTestMod(t, p)
	mod, err := loadMod(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	initial, ok := frameswap.ConstantValues(mod.Files[0], nil)["nhd_ca_phase_swapvar"]
	if !ok {
		t.Fatal("missing initial phase")
	}

	code, err := d3dtest.Compile(filepath.Join(target, outputDir, "Body.hlsl"))
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join(target, outputDir, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	base, frames, index := read("Body_base.buf"), read("Body_frames.buf"), read("Body_index.buf")
	if got := dispatchEFMI(t, code, base, frames, index, float32(initial)); !slices.Equal(got, files["Body0.buf"]) {
		t.Errorf("before Present: phase %g drew %x, want the declared pose", initial, got)
	}
	if got := dispatchEFMI(t, code, base, frames, index, 0); !slices.Equal(got, files["Body1.buf"]) {
		t.Errorf("after Present: phase 0 drew %x, want frame 1", got)
	}
}

func TestEFMIKernel(t *testing.T) {
	const frames, vertices, moving = 3, 90, 40
	rng := rand.New(rand.NewPCG(7, 9))
	record := func(high uint32) [4]uint32 {
		return [4]uint32{
			math.Float32bits(float32(rng.Float64())), math.Float32bits(float32(rng.Float64())),
			math.Float32bits(float32(rng.Float64())), packEFMINormal(randomDirection(rng), high),
		}
	}
	base := make([][4]uint32, vertices)
	for v := range base {
		base[v] = record(0xabc00000)
	}
	animated := rng.Perm(vertices)[:moving]
	slices.Sort(animated)
	index := make([]uint32, vertices)
	for v := range index {
		index[v] = 0xffffffff
	}
	for slot, v := range animated {
		index[v] = uint32(slot)
	}
	packed := make([][4]uint32, frames*moving)
	for slot := range packed {
		packed[slot] = record(uint32(slot%2+1) << 20)
	}
	params := kernelParams{Param: iniParam, Count: vertices, Frames: frames, Animated: moving}
	code := compileKernel(t, layoutEFMI, params)
	flatten := func(records [][4]uint32) []uint32 {
		out := make([]uint32, 0, 4*len(records))
		for _, r := range records {
			out = append(out, r[:]...)
		}
		return out
	}
	baseData, frameData, indexData := d3dtest.Bytes(flatten(base)), d3dtest.Bytes(flatten(packed)), d3dtest.Bytes(index)
	run := func(phase float32) []uint32 {
		return d3dtest.Words(dispatchEFMI(t, code, baseData, frameData, indexData, phase))
	}

	for frame := range frames {
		got := run(float32(frame))
		for v := range vertices {
			want := base[v]
			if slot := index[v]; slot != 0xffffffff {
				want = packed[frame*moving+int(slot)]
			}
			if !slices.Equal(got[4*v:4*v+4], want[:]) {
				t.Fatalf("phase %d vertex %d: got %x, want %x", frame, v, got[4*v:4*v+4], want)
			}
		}
	}

	got := run(1.75)
	for slot, v := range animated {
		a, b := packed[moving+slot], packed[2*moving+slot]
		if high := got[4*v+3] & 0xfff00000; high != b[3]&0xfff00000 {
			t.Fatalf("vertex %d keeps flags %x, want the nearer frame's %x", v, high, b[3]&0xfff00000)
		}
		for axis := range 3 {
			x := math.Float32frombits(a[axis]) + 0.75*(math.Float32frombits(b[axis])-math.Float32frombits(a[axis]))
			if diff := math.Abs(float64(math.Float32frombits(got[4*v+axis]) - x)); diff > 1e-5 {
				t.Fatalf("vertex %d axis %d off by %v", v, axis, diff)
			}
		}
	}
}
