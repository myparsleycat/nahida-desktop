//go:build native_kernels && amd64

package modelviewer

import (
	"bytes"
	"compress/gzip"
	"math/rand/v2"
	"os"
	"slices"
	"testing"

	"github.com/myparsleycat/ddsutil"
)

func TestBundledLibraryViewerKernels(t *testing.T) {
	t.Parallel()
	service := bundledViewerService(t)
	if service == nil {
		return
	}
	kernels := service.nativeKernels()
	if kernels.gunzip == 0 || kernels.bc7 == 0 || kernels.normals == 0 {
		t.Fatal("missing viewer kernels")
	}

	t.Run("gzip", func(t *testing.T) {
		t.Parallel()
		plain := bytes.Repeat([]byte("glTF"), 64)
		var buf bytes.Buffer
		writer := gzip.NewWriter(&buf)
		if _, err := writer.Write(plain); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		data := buf.Bytes()
		dst := make([]byte, len(plain))
		if !kernels.inflate(data, dst) || !bytes.Equal(dst, plain) {
			t.Fatal("native decompression failed")
		}
		if _, err := service.gunzipGLB(data, int64(len(plain)-1), "test"); err == nil {
			t.Fatal("exceeded size limit")
		}
		multi := bytes.Repeat(data, 2)
		if got, err := service.gunzipGLB(multi, 1024, "test"); err != nil || !bytes.Equal(got, bytes.Repeat(plain, 2)) {
			t.Fatalf("concatenated gzip: %v", err)
		}
		data[len(data)-8] ^= 1
		if _, err := service.gunzipGLB(data, 1024, "test"); err == nil {
			t.Fatal("accepted bad checksum")
		}
	})

	t.Run("BC7", func(t *testing.T) {
		t.Parallel()
		const width, height = 1027, 267
		data := make([]byte, modelViewerDDSMipBytes(width, height, 16))
		rng := rand.New(rand.NewPCG(1, 2))
		for i := range data {
			data[i] = byte(rng.Uint32())
		}
		for i := 0; i < len(data); i += 16 {
			mode := (i / 16) % 8
			data[i] = data[i]&(byte(0xff)<<mode) | (1 << mode)
		}
		path := writeModelViewerDDSurface(t, width, height, ddsutil.BC7RgbaUnormSrgb, data)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		ref, err := goDDS.decodeHint(path, info.Size())
		if err != nil {
			t.Fatal(err)
		}
		got, err := kernels.bc7.decodeHint(path, info.Size())
		if err != nil {
			t.Fatal(err)
		}
		if ref.Rect != got.Rect || !bytes.Equal(ref.Pix, got.Pix) {
			t.Fatal("BC7 resampling differs from Go")
		}
	})

	t.Run("normals", func(t *testing.T) {
		t.Parallel()
		var goKernel, native ComputeDeformer
		native.normals.proc = kernels.normals
		vertices := []float32{0, 0, 0, 1, 0, 0, 1, 1, 1, 0, 0, 1, -0.000004, 0, 0, 0, 1, 0, 1, 1, 1, 0, 0, -1}
		for _, frame := range [][]float32{vertices, vertices[6:12], vertices[6:]} {
			got := native.AverageRecordNormals(frame)
			want := goKernel.AverageRecordNormals(frame)
			if !slices.Equal(got, want) {
				t.Fatalf("normals %v, want %v", got, want)
			}
		}
	})
}
