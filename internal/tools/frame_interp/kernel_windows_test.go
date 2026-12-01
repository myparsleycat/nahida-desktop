//go:build windows

package frameinterp

import (
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unsafe"

	"nahida.live/desktop/internal/d3dtest"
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
	run := func(phase float32) []uint32 {
		d := d3dtest.NewDevice(t)
		baseBuffer := d.Structured(d3dtest.Bytes(flatten(base)), 16)
		frameBuffer := d.Structured(d3dtest.Bytes(flatten(packed)), 16)
		indexBuffer := d.Typed(d3dtest.Bytes(index), d3dtest.FormatR32Uint)
		out := d.Typed(make([]byte, 16*vertices), d3dtest.FormatR32G32B32A32Uint)
		params := d.IniParams(map[int][4]float32{iniParam: {phase}})
		d.Dispatch(d.Shader(code), d3dtest.Bindings{
			SRV: map[int]unsafe.Pointer{
				50:  baseBuffer.SRV(),
				51:  frameBuffer.SRV(),
				52:  indexBuffer.SRV(),
				120: params,
			},
			UAV: map[int]unsafe.Pointer{5: out.UAV()},
		}, [3]int{(vertices + 63) / 64, 1, 1})
		return d3dtest.Words(d.Read(out))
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
