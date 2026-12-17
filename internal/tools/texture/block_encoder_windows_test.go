//go:build native_kernels && amd64

package texture

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/myparsleycat/ddsutil"
	"golang.org/x/sync/semaphore"
	"golang.org/x/sys/cpu"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/nativecompute"
)

func TestBC7BundledKernelMatchesGo(t *testing.T) {
	t.Parallel()
	service := bundledKernelService(t, "TestBC7BundledKernelMatchesGo", "NAHIDA_TEST_BC7_CACHE")
	if service == nil {
		return
	}
	native := service.nativeEncoder(t.Context())
	encode := func(width, height uint32, rgba, dst []byte) (bool, error) {
		return native(ddsutil.BC7RgbaUnormSrgb, ddsutil.QualityFast, width, height, rgba, dst)
	}

	const width, height = 517, 513
	const paddedWidth, paddedHeight = 520, 516
	rgba := make([]byte, width*height*4)
	padded := make([]byte, paddedWidth*paddedHeight*4)
	rng := rand.New(rand.NewPCG(11, 71))
	for i := 16; i < len(rgba); i++ {
		rgba[i] = uint8(rng.Uint32())
	}
	colorBlock := bc7ColorRegressionBlock()
	alphaBlock := bc7AlphaRegressionBlock()
	isolatedColorBlock := append(
		bytes.Repeat([]byte{72, 144, 72, 255}, 8),
		bytes.Repeat([]byte{144, 72, 144, 255}, 6)...)
	isolatedColorBlock = append(isolatedColorBlock, 0, 0, 144, 255, 0, 0, 144, 255)
	for row := range 4 {
		copy(rgba[row*width*4:], colorBlock[row*16:][:16])
		copy(rgba[row*width*4+16:], alphaBlock[row*16:][:16])
		copy(rgba[row*width*4+32:], isolatedColorBlock[row*16:][:16])
	}
	for row := range height {
		copy(padded[row*paddedWidth*4:], rgba[row*width*4:][:width*4])
	}
	source := &ddsutil.SurfaceRgba8{Width: width, Height: height, Depth: 1, Layers: 1, Mipmaps: 1, Data: rgba}
	want, err := source.Encode(ddsutil.BC7RgbaUnormSrgb, ddsutil.QualityFast, ddsutil.MipmapsDisabled)
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	got, err := encodeTexture(t.Context(), source, ddsutil.BC7RgbaUnormSrgb, ddsutil.MipmapsDisabled,
		func(_ ddsutil.ImageFormat, _ ddsutil.Quality, width, height uint32, rgba, dst []byte) (bool, error) {
			calls++
			if width != paddedWidth || height != paddedHeight || !bytes.Equal(rgba, padded) {
				t.Fatalf("callback received unexpected padded RGBA8: %dx%d, %d bytes", width, height, len(rgba))
			}
			handled, err := encode(width, height, rgba, dst)
			if err == nil && handled != (cpu.X86.HasAVX && cpu.X86.HasAVX2) {
				t.Fatalf("native BC7 handled = %t", handled)
			}
			return handled, err
		})
	if err != nil || calls != 1 {
		t.Fatalf("texture encode used the BC7 callback %d times, error = %v", calls, err)
	}
	decoded := assertBC7AlphaCoverage(t, got, rgba)
	assertBC7DominantColor(t, decoded, width)
	if !bytes.Equal(got.Data, want.Data) {
		t.Fatal("texture encode differs from the Go BC7 output")
	}

	dst := make([]byte, paddedWidth*paddedHeight)
	if cpu.X86.HasAVX && cpu.X86.HasAVX2 {
		if _, err := encode(paddedWidth, paddedHeight, padded, dst[:len(dst)-1]); err == nil {
			t.Fatal("accepted an undersized output buffer")
		}
	}
	if handled, err := encode(4, 4, make([]byte, 64), make([]byte, 16)); handled || err != nil {
		t.Fatalf("small mip handled = %t, error = %v", handled, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if handled, err := service.nativeEncoder(
		ctx,
	)(
		ddsutil.BC7RgbaUnormSrgb,
		ddsutil.QualityFast,
		paddedWidth,
		paddedHeight,
		padded,
		dst,
	); handled ||
		!errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled encode handled = %t, error = %v", handled, err)
	}

	t.Run("launch compression respects cancellation before the first slot", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "Diffuse.dds")
		writeTestDDS(t, path, 1024, 1024, ddsutil.Rgba8Unorm)
		original, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var calls atomic.Int32
		kernel := &nativeBlocks{workers: 1, slots: semaphore.NewWeighted(1)}
		kernel.bc7 = syscall.NewCallback(func(_, _, _, _ uintptr) uintptr {
			calls.Add(1)
			return 1
		})
		if err := kernel.slots.Acquire(ctx, 1); err != nil {
			t.Fatal(err)
		}
		launchService := New()
		launchService.loadNative = func() *nativeBlocks {
			cancel()
			kernel.slots.Release(1)
			return kernel
		}
		result, err := launchService.CompressUncompressed(ctx, []UncompressedTexture{{Path: path}}, true, nil)
		if !errors.Is(err, context.Canceled) || len(result.Files) != 0 || calls.Load() != 0 {
			t.Fatalf("cancelled texture compression = %+v, error = %v, native calls = %d", result, err, calls.Load())
		}
		if current, err := os.ReadFile(path); err != nil || !bytes.Equal(current, original) {
			t.Fatalf("cancelled texture changed, read error = %v", err)
		}
		if regularFile(path + ".bak") {
			t.Fatal("encoding never started but a backup was created")
		}
	})

	t.Run("launch compression saves the active texture on cancellation", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "Diffuse.dds")
		source := &ddsutil.SurfaceRgba8{
			Width: 1024, Height: 1024, Depth: 1, Layers: 1, Mipmaps: 1,
			Data: bytes.Repeat([]byte{64, 128, 192, 255}, 1024*1024),
		}
		dds, err := source.EncodeDds(ddsutil.Rgba8Unorm, ddsutil.QualityFast, ddsutil.MipmapsGeneratedExact(2))
		if err != nil {
			t.Fatal(err)
		}
		if err := writeDDSAtomically(path, dds); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		launchService := New()
		kernel := service.loadNative()
		if kernel != nil {
			active := *kernel
			active.bc7 = syscall.NewCallback(func(src, dst, width, rows uintptr) uintptr {
				cancel()
				result, _, _ := syscall.SyscallN(kernel.bc7, src, dst, width, rows)
				return result
			})
			launchService.loadNative = func() *nativeBlocks { return &active }
		} else {
			launchService.loadNative = func() *nativeBlocks { return nil }
		}
		result, err := compressUncompressed(ctx, []UncompressedTexture{{Path: path}}, true, nil,
			func(ctx context.Context) blockEncoder {
				encode := launchService.newNativeEncoder(ctx, true)
				if kernel != nil {
					return encode
				}
				return func(format ddsutil.ImageFormat, quality ddsutil.Quality, width, height uint32, rgba, dst []byte,
				) (bool, error) {
					handled, err := encode(format, quality, width, height, rgba, dst)
					cancel()
					return handled, err
				}
			})
		if err != nil || ctx.Err() == nil || result.Updated != 1 || len(result.Files) != 1 ||
			!result.Files[0].BackupCreated {
			t.Fatalf("active texture compression = %+v, error = %v, context error = %v", result, err, ctx.Err())
		}
		encoded, err := readDDSFile(path)
		if err != nil || encoded.NumMipmapLevels() != 2 {
			t.Fatalf("expected both authored mip levels to be saved, read error = %v", err)
		}
	})
}

func TestBC7BundledViewerMips(t *testing.T) {
	t.Parallel()
	service := bundledKernelService(t, t.Name(), "NAHIDA_TEST_BC7_MIPS")
	if service == nil {
		return
	}
	kernel := service.loadNative()
	if (kernel != nil && kernel.mip != 0) != (cpu.X86.HasAVX && cpu.X86.HasAVX2) {
		t.Fatal("unexpected BC7 mip availability")
	}
	const width, height = 1040, 1028
	rgba := make([]byte, width*height*4)
	rng := rand.New(rand.NewPCG(13, 42))
	for i := range rgba {
		rgba[i] = byte(rng.Uint32())
	}
	pixels := func() ([]byte, error) { return rgba, nil }
	want, err := New().ViewerTextureDDS(t.Context(), [32]byte{}, width, height, pixels)
	if err != nil {
		t.Fatal(err)
	}
	got, err := service.ViewerTextureDDS(t.Context(), [32]byte{}, width, height, pixels)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("fused BC7 mip chain differs from the Go DDS")
	}
}

func TestBC7BundledResize(t *testing.T) {
	t.Parallel()
	service := bundledKernelService(t, t.Name(), "NAHIDA_TEST_BC7_RESIZE")
	if service == nil {
		return
	}
	kernel := service.loadNative()
	if !cpu.X86.HasAVX || !cpu.X86.HasAVX2 {
		if kernel != nil && kernel.resize != 0 {
			t.Fatal("BC7 resize requires AVX2")
		}
		return
	}
	if kernel == nil || kernel.resize == 0 {
		t.Fatal("missing BC7 resize kernel")
	}

	const width, height = 516, 324
	data := make([]byte, width*height*2)
	rng := rand.New(rand.NewPCG(71, 42))
	for i := range data {
		data[i] = byte(rng.Uint32())
	}
	for i := 0; i < len(data); i += 16 {
		mode := (i / 16) % 8
		data[i] = data[i]&(byte(0xff)<<mode) | (1 << mode)
	}
	src := &ddsutil.Surface{
		Width:       width,
		Height:      height,
		Depth:       1,
		Layers:      2,
		Mipmaps:     1,
		ImageFormat: ddsutil.BC7RgbaUnormSrgb,
		Data:        data,
	}
	base, err := src.DecodeRgbaf32()
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range [][2]uint32{{258, 162}, {344, 216}, {43, 27}} {
		want, err := resizeTextureSurfaceRgba32F(base, size[0], size[1])
		if err != nil {
			t.Fatal(err)
		}
		got, err := kernel.resizeBC7(t.Context(), src, size[0], size[1])
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.Data, want.Data) {
			t.Fatalf("BC7 resize to %dx%d differs from Go", size[0], size[1])
		}
	}
}

// bundledKernelService returns a service bound to the bundled kernels when it runs in the subprocess that
// testName starts with cacheEnv set, and nil after running that subprocess.
func bundledKernelService(t *testing.T, testName, cacheEnv string) *Service {
	t.Helper()
	cache := os.Getenv(cacheEnv)
	if cache == "" {
		// Windows keeps the loaded DLL file locked until the subprocess exits.
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^"+testName+"$")
		cmd.Env = append(cmd.Environ(), cacheEnv+"="+t.TempDir())
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s subprocess: %v\n%s", testName, err, output)
		}
		return nil
	}
	store, err := appdata.Open(cache)
	if err != nil {
		t.Fatal(err)
	}
	service := New()
	service.UseNativeCompute(nativecompute.New(store, nil))
	return service
}

func TestBCnBundledKernelMatchesGo(t *testing.T) {
	t.Parallel()
	service := bundledKernelService(t, "TestBCnBundledKernelMatchesGo", "NAHIDA_TEST_BCN_CACHE")
	if service == nil {
		return
	}

	// Each 4x4 block takes one kind of content: noise, gradients, flat blocks, partly and fully transparent
	// blocks, and values around the 8-bit and snorm8 boundaries.
	const width, height = 1030, 513
	rgba := make([]byte, width*height*4)
	rng := rand.New(rand.NewPCG(5, 23))
	edges := []byte{0, 1, 2, 126, 127, 128, 129, 254, 255}
	for y := range height {
		for x := range width {
			pixel := rgba[(y*width+x)*4:][:4]
			switch (x/4 + y/4*3) % 7 {
			case 0:
				for c := range pixel {
					pixel[c] = uint8(rng.Uint32())
				}
			case 1:
				pixel[0], pixel[1], pixel[2], pixel[3] = uint8(x), uint8(y*3), uint8(x+y), 255
			case 2:
				pixel[0], pixel[1], pixel[2], pixel[3] = uint8(x/4*7), uint8(y/4*13), 90, uint8(y/4*29)
			case 3:
				pixel[0], pixel[1], pixel[2] = uint8(x*5), uint8(y*7), uint8(rng.IntN(40))
				pixel[3] = uint8(rng.IntN(2) * 255)
			case 4:
				for c := range pixel {
					pixel[c] = edges[rng.IntN(len(edges))]
				}
			case 5:
				pixel[0], pixel[1], pixel[2], pixel[3] = uint8(rng.Uint32()), uint8(y), uint8(x), uint8(rng.IntN(128))
			default:
				pixel[0], pixel[1], pixel[2] = uint8(100+rng.IntN(12)), uint8(30+rng.IntN(6)), uint8(rng.IntN(256))
				pixel[3] = uint8(rng.IntN(256))
			}
		}
	}
	source := &ddsutil.SurfaceRgba8{Width: width, Height: height, Depth: 1, Layers: 1, Mipmaps: 1, Data: rgba}
	encode := service.nativeEncoder(t.Context())
	formats := []ddsutil.ImageFormat{
		ddsutil.BC1RgbaUnorm, ddsutil.BC2RgbaUnormSrgb, ddsutil.BC3RgbaUnorm, ddsutil.BC4RUnorm,
		ddsutil.BC4RSnorm, ddsutil.BC5RgUnorm, ddsutil.BC5RgSnorm,
	}
	for _, format := range formats {
		for _, quality := range []ddsutil.Quality{ddsutil.QualityFast, ddsutil.QualityNormal, ddsutil.QualitySlow} {
			want, err := source.Encode(format, quality, ddsutil.MipmapsGeneratedExact(2))
			if err != nil {
				t.Fatal(err)
			}
			var handled int
			got, err := source.EncodeWithBlockEncoder(format, quality, ddsutil.MipmapsGeneratedExact(2),
				func(format ddsutil.ImageFormat, quality ddsutil.Quality, width, height uint32, data, dst []byte,
				) (bool, error) {
					ok, err := encode(format, quality, width, height, data, dst)
					if ok {
						handled++
					}
					return ok, err
				})
			if err != nil {
				t.Fatal(err)
			}
			if wantHandled := cpu.X86.HasAVX && cpu.X86.HasAVX2; (handled == 1) != wantHandled {
				t.Fatalf("%v at quality %v: native encoder handled %d mips", format, quality, handled)
			}
			if !bytes.Equal(got.Data, want.Data) {
				t.Fatalf("%v at quality %v differs from the Go encoder", format, quality)
			}
		}
	}
}
