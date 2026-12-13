package ui

import (
	"math"
	"slices"
	"testing"
	"unsafe"

	"github.com/myparsleycat/fairy/d3d"

	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

func TestEFMIHighlightColor(t *testing.T) {
	mesh, generation, err := uploadViewerMesh(viewerMeshUpload{
		current: []float32{-1, -1, 0, 0, 0, 1, -1, 1, 0, 0, 0, 1, 1, -1, 0, 0, 0, 1},
		uvs:     make([]float32, 12), extra: make([]byte, 3*viewerVertexExtraStride), indices: []uint32{0, 2, 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mesh.release()
	viewer := ModelViewer{scene: &viewerScene{
		meshes: []*viewerMesh{{state: modelviewer.ViewerMeshState{Visible: true}}},
		gpu:    &viewerGPUSet{generation: generation, meshes: []viewerMeshGPU{mesh}},
	}}
	shot, err := viewer.captureImage(32, 32, viewerDrawOptions{
		camera: orbitCamera{distance: 3, radius: 1}, world: identity4(),
		untextured: &[3]float32{0.95, 0.8, 0.65},
		toon:       &viewerToonDraw{profile: efmiProfile, efmi: efmiPreset("")},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer shot.Release()
	pixels, err := shot.NRGBA()
	if err != nil {
		t.Fatal(err)
	}
	if c := pixels.NRGBAAt(10, 22); c.A != 255 || c.R <= c.G || c.G <= c.B {
		t.Errorf("lit EFMI surface = %v, want a warm highlight with distinct channels", c)
	}
}

func TestEFMIDepthPassCutout(t *testing.T) {
	dev, ctx, _, err := d3d.CreateDeviceWithOptions(d3d.DeviceOptions{MinFeatureLevel: d3d.FEATURE_LEVEL_11_0})
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Release()
	defer ctx.Release()

	renderer := viewerRenderer{viewerPipeline: &viewerPipeline{}}
	defer renderer.viewerPipeline.release()
	defer renderer.releaseShadow()
	if err := renderer.create(dev); err != nil {
		t.Fatal(err)
	}
	if err := renderer.initEFMI(dev); err != nil {
		t.Fatal(err)
	}
	vertices := []float32{-1, -1, 0.5, 0, 0, 1, -1, 1, 0.5, 0, 0, 1, 1, -1, 0.5, 0, 0, 1}
	gpu, err := newViewerMeshGPU(dev, 0, viewerMeshUpload{
		current: vertices,
		uvs:     make([]float32, 12), extra: make([]byte, 3*viewerVertexExtraStride), indices: []uint32{0, 1, 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer gpu.release()
	mask, err := (&viewerTextureData{
		format: d3d.FORMAT_R8_UNORM, width: 1, height: 1, mips: [][]byte{{0}}, pitches: []uint32{1},
	}).upload(dev, ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer mask.Release()
	scene := &viewerScene{gpu: &viewerGPUSet{textures: map[string]viewerTextureGPU{"mask": {view: mask}}}}

	const size = 4
	var depth viewerDepthTexture
	defer depth.release()
	if err := depth.ensure(dev, size, size); err != nil {
		t.Fatal(err)
	}
	makeReadback := func(size uint32) d3d.Texture2D {
		t.Helper()
		readback, err := dev.CreateTexture2D(&d3d.Texture2DDesc{
			Width: size, Height: size, MipLevels: 1, ArraySize: 1,
			Format: d3d.FORMAT_R32_TYPELESS, SampleDesc: d3d.SampleDesc{Count: 1},
			Usage: d3d.USAGE_STAGING, CPUAccessFlags: d3d.CPU_ACCESS_READ,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return readback
	}
	readback := makeReadback(size)
	defer readback.Release()
	shadowReadback := makeReadback(efmiShadowSize)
	defer shadowReadback.Release()

	mat := identity4().float32s()
	frame := viewerFrameConstants{viewProj: mat, world: mat, shadowViewProj: mat}
	if err := d3d.WriteData(ctx, renderer.frameCB, []viewerFrameConstants{frame}); err != nil {
		t.Fatal(err)
	}
	ctx.IASetInputLayout(renderer.layout)
	ctx.IASetPrimitiveTopology(d3d.PRIMITIVE_TOPOLOGY_TRIANGLELIST)
	ctx.VSSetConstantBuffers(0, renderer.frameCB, renderer.meshCB)
	ctx.PSSetConstantBuffers(0, renderer.frameCB, renderer.meshCB)
	ctx.PSSetSamplers(0, renderer.sampler, renderer.clamp)

	checkDepth := func(t *testing.T, texture, readback d3d.Texture2D, y uint32, want float64) {
		t.Helper()
		ctx.OMSetRenderTargets(nil, d3d.DepthStencilView{})
		ctx.CopyResource(readback, texture)
		mapped, err := ctx.Map(readback, d3d.MAP_READ)
		if err != nil {
			t.Fatal(err)
		}
		got := float64(*(*float32)(unsafe.Add(mapped.Data, y*mapped.RowPitch)))
		ctx.Unmap(readback)
		if math.Abs(got-want) > 0.0001 {
			t.Errorf("depth at row %d = %g, want %g", y, got, want)
		}
	}
	for _, pass := range []struct {
		name   string
		shadow bool
	}{{"camera", false}, {"key light", true}} {
		for _, sample := range []struct {
			name, texture string
			stock         efmiStockMaterial
			want          float64
		}{
			{name: "opaque", want: 0.5},
			{name: "custom cutout", texture: "mask", want: 1},
			{name: "stock cutout", stock: efmiStockMaterial{Cutoff: 0.5, Tile: [2]int{1, 0}}, want: 1},
		} {
			t.Run(pass.name+" "+sample.name, func(t *testing.T) {
				draw := originalDraw{
					mesh:  &viewerMesh{efmiMaterial: sample.stock},
					state: modelviewer.ViewerMeshState{CutoutMapKey: sample.texture}, gpu: gpu,
				}
				if err := renderer.drawEFMIDepth(ctx, scene, []originalDraw{draw}, viewerDrawOptions{},
					pass.shadow, depth.dsv, size, size); err != nil {
					t.Fatal(err)
				}
				checkDepth(t, depth.texture, readback, 2, sample.want)
			})
		}
	}

	t.Run("shadow cache", func(t *testing.T) {
		draws := []originalDraw{{mesh: &viewerMesh{}, gpu: gpu}}
		for _, sample := range []struct {
			mask                   string
			projectionZ, geometryZ float32
			want                   float64
		}{
			{projectionZ: 1, want: 0.5},
			{projectionZ: 1, want: 0.75},
			{projectionZ: 0.5, want: 0.25},
			{projectionZ: 0.5, geometryZ: 0.25, want: 0.125},
			{projectionZ: 0.5, mask: "mask", want: 1},
		} {
			frame.shadowViewProj[10] = sample.projectionZ
			if err := d3d.WriteData(ctx, renderer.frameCB, []viewerFrameConstants{frame}); err != nil {
				t.Fatal(err)
			}
			if sample.geometryZ != 0 {
				mesh := draws[0].mesh
				mesh.current = slices.Clone(vertices)
				for i := 2; i < len(mesh.current); i += 6 {
					mesh.current[i] = sample.geometryZ
				}
				mesh.dirty = true
				if err := renderer.uploadGeometry(ctx, dev, mesh, &draws[0].gpu); err != nil {
					t.Fatal(err)
				}
			}
			draws[0].state.CutoutMapKey = sample.mask
			if renderer.shadowDSV.P != nil {
				ctx.ClearDepthStencilView(renderer.shadowDSV, d3d.CLEAR_DEPTH, 0.75, 0)
			}
			if err := renderer.drawEFMIShadow(ctx, dev, scene, draws, viewerDrawOptions{}, nil, &frame); err != nil {
				t.Fatal(err)
			}
			checkDepth(t, renderer.shadow, shadowReadback, efmiShadowSize/2, sample.want)
		}
	})
}
