package ui

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/d3d"

	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
	"nahida.live/desktop/internal/tools/texture"
)

func TestViewerSceneWaitsForRenderer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ready := make(chan struct{})
		upload := func(ctx context.Context) <-chan error {
			done := make(chan error, 1)
			go func() {
				set, err := uploadViewerScene(
					ctx,
					ready,
					nil,
					nil,
					nil,
					modelviewer.ModelViewerTransport{},
					nil,
					nil,
					nil,
				)
				set.release()
				done <- err
			}()
			return done
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		viewer, preview := upload(t.Context()), upload(ctx)
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-preview:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("canceled preview returned %v, want context.Canceled", err)
			}
		default:
			t.Error("canceled preview still waiting for renderer")
		}
		select {
		case err := <-viewer:
			t.Fatalf("viewer finished before renderer was ready: %v", err)
		default:
		}
		close(ready)
		if err := <-viewer; err != nil {
			t.Fatal(err)
		}
	})
}

func TestViewerMeshUploadsShareImmutableBuffers(t *testing.T) {
	upload := viewerMeshUpload{
		current: []float32{1, 2, 3, 0, 0, 1}, uvs: []float32{0, 0, 1, 1},
		extra: make([]byte, viewerVertexExtraStride), indices: []uint32{0, 0, 0},
	}
	load := func(upload viewerMeshUpload) *viewerMeshGPU {
		t.Helper()
		mesh, _, err := uploadViewerMesh(upload)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(mesh.release)
		return &mesh
	}
	first, second := load(upload), load(upload)
	if first.uvs != second.uvs || first.indices != second.indices {
		t.Fatal("identical UV and index data were uploaded twice")
	}
	if first.vertices == second.vertices || first.extra == second.extra {
		t.Fatal("mutable vertex buffers were shared")
	}
	first.release()
	third := load(upload)
	if third.uvs != second.uvs || third.indices != second.indices {
		t.Fatal("releasing one mesh removed buffers still in use by another")
	}

	upload.static = true
	staticFirst, staticSecond := load(upload), load(upload)
	if staticFirst.vertices != staticSecond.vertices || staticFirst.extra != staticSecond.extra {
		t.Fatal("identical static vertex data were uploaded twice")
	}
	upload.current = []float32{4, 2, 3, 0, 0, 1}
	if changed := load(upload); changed.vertices == staticFirst.vertices {
		t.Fatal("different static vertex data reused the same buffer")
	}
}

func TestViewerTextureAssetsKeepContentAndMetadataSeparate(t *testing.T) {
	load := func(pixel byte, flags uint32) *viewerTextureGPU {
		t.Helper()
		data, err := rawViewerImage([]byte{pixel, 0, 0, 255}, 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		data.flags = flags
		var texture viewerTextureGPU
		key := data.assetKey()
		if err := fairy.UseDevice(func(g fairy.GPU) error {
			var err error
			texture, err = data.uploadAsset(g, key)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(texture.release)
		return &texture
	}
	diffuse := load(43, viewerFlagDiffuseSRGB)
	linear := load(43, 0)
	if diffuse.view != linear.view || linear.flags != 0 || diffuse.flags != viewerFlagDiffuseSRGB {
		t.Fatal("equal texture pixels with different shading metadata did not share only the texture view")
	}
	if changed := load(44, 0); changed.view == linear.view {
		t.Fatal("different pixels reused the same texture view")
	}
	diffuse.release()
	diffuse.release()
	if replacement := load(43, 0); replacement.resource != linear.resource {
		t.Fatal("releasing one texture twice evicted a texture still owned by another viewer")
	}
}

func TestViewerTextureCacheMissDrawsBeforeCompression(t *testing.T) {
	pixels := bytes.Repeat([]byte{63, 147, 213, 109}, 16*8)
	data, err := rawViewerImage(pixels, 16, 8)
	if err != nil {
		t.Fatal(err)
	}
	data.flags = viewerFlagDiffuseSRGB
	fallback, generation, err := data.uploadPrepared(
		t.Context(), func(_ context.Context, _ [32]byte, _, _ uint32, read func() ([]byte, error)) ([]byte, error) {
			if read != nil {
				t.Fatal("a cache miss would encode pixels before the texture can draw")
			}
			return nil, nil
		}, nil, true,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer fallback.release()
	if fallback.view.P == nil || fallback.upgrade == nil {
		t.Fatal("a cache miss must return a drawable texture with a pending upgrade")
	}
	encode := texture.New().ViewerTextureDDS
	replacement, err := fallback.upgrade.upload(t.Context(), func(
		ctx context.Context, key [32]byte, width, height uint32, read func() ([]byte, error),
	) ([]byte, error) {
		got, err := read()
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(got, pixels) {
			return nil, errors.New("the background upload did not read the fallback's base level")
		}
		return encode(ctx, key, width, height, func() ([]byte, error) { return got, nil })
	}, fallback, generation)
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.release()
	if replacement.view.P == nil || replacement.view == fallback.view || replacement.flags != fallback.flags {
		t.Fatal("the compressed view must replace the fallback while preserving its shading flags")
	}
}

func TestViewerAssetsStayOnIndependentDevices(t *testing.T) {
	first, firstCtx, err := d3d.CreateDevice()
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	defer firstCtx.Release()
	second, secondCtx, err := d3d.CreateDevice()
	if err != nil {
		t.Fatal(err)
	}
	defer second.Release()
	defer secondCtx.Release()

	t.Run("texture", func(t *testing.T) {
		data, err := rawViewerImage([]byte{255, 0, 0, 255}, 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		key := data.assetKey()
		a, err := data.uploadAsset(fairy.GPU{Device: first, Context: firstCtx}, key)
		if err != nil {
			t.Fatal(err)
		}
		defer a.release()
		b, err := data.uploadAsset(fairy.GPU{Device: second, Context: secondCtx}, key)
		if err != nil {
			t.Fatal(err)
		}
		defer b.release()
		if a.view == b.view {
			t.Fatal("independent devices shared a texture view")
		}
	})
	t.Run("skin weights", func(t *testing.T) {
		packed := []uint32{1, 2, 3, 4}
		a, err := uploadViewerSkinBlend(first, 0, packed)
		if err != nil {
			t.Fatal(err)
		}
		defer a.release()
		b, err := uploadViewerSkinBlend(second, 0, packed)
		if err != nil {
			t.Fatal(err)
		}
		defer b.release()
		if a.view == b.view {
			t.Fatal("independent devices shared a skin weight view")
		}
	})
	t.Run("blit after shared device", func(t *testing.T) {
		data, err := rawViewerImage([]byte{255, 0, 0, 255}, 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		data.resample = true
		if err := fairy.UseDevice(func(g fairy.GPU) error {
			view, err := data.upload(g.Device, g.Context, g.Generation)
			view.Release()
			return err
		}); err != nil {
			t.Fatal(err)
		}
		view, err := data.upload(first, firstCtx, 0)
		if err != nil {
			t.Fatal(err)
		}
		view.Release()
	})
}

func TestViewerMeshUploadsWithoutHashesKeepDistinctGeometry(t *testing.T) {
	first := viewerMeshUpload{
		current: []float32{1, 2, 3, 0, 0, 1}, uvs: []float32{0, 0, 1, 1},
		extra: make([]byte, viewerVertexExtraStride), indices: []uint32{0, 0, 0}, static: true,
	}
	second := first
	second.current = []float32{4, 2, 3, 0, 0, 1}
	if err := fairy.UseDevice(func(g fairy.GPU) error {
		a, err := newViewerMeshGPU(g.Device, g.Generation, first)
		if err != nil {
			return err
		}
		defer a.release()
		b, err := newViewerMeshGPU(g.Device, g.Generation, second)
		if err != nil {
			return err
		}
		defer b.release()
		if a.vertices == b.vertices {
			t.Error("different vertices without precomputed hashes shared a buffer")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
