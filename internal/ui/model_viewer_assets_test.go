package ui

import (
	"testing"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/d3d"
)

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
