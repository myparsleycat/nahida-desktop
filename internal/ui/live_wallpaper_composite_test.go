package ui

import (
	"image"
	"testing"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/d3d"
)

func TestWallpaperCompositeFitsRenderTargetBudget(t *testing.T) {
	output := image.Pt(2560, 1440)
	samples := [2]uint32{4, 4}
	for _, test := range []struct {
		name  string
		sizes []image.Point
		want  bool
	}{
		{"crossed crops", []image.Point{image.Pt(2048, 128), image.Pt(128, 1152)}, false},
		{"already shared sizes", []image.Point{image.Pt(2048, 1280), image.Pt(2048, 1280)}, false},
		{"overlapping sizes", []image.Point{image.Pt(2048, 1280), image.Pt(2200, 1320)}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var layers []wallpaperLayerDraw
			for _, size := range test.sizes {
				layers = append(layers, wallpaperLayerDraw{rect: image.Rectangle{Max: size}})
			}
			plan := planWallpaperOutput(layers, output, samples)
			if got := wallpaperCompositeOutputs([]wallpaperOutputPlan{plan})[0]; got != test.want {
				t.Errorf("composite fits budget = %t, want %t", got, test.want)
			}
		})
	}

	small := wallpaperLayerDraw{rect: image.Rect(0, 0, 960, 540)}
	large := wallpaperLayerDraw{rect: image.Rect(0, 0, 1024, 576)}
	twoLayers := planWallpaperOutput([]wallpaperLayerDraw{small, large}, output, samples)
	oneLayer := planWallpaperOutput([]wallpaperLayerDraw{large}, output, samples)
	if got := wallpaperCompositeOutputs([]wallpaperOutputPlan{twoLayers, twoLayers}); got[0] || got[1] {
		t.Errorf("selected composite %v with both intermediate targets shared across outputs", got)
	}
	mixed := []wallpaperOutputPlan{twoLayers, oneLayer}
	got := wallpaperCompositeOutputs(mixed)
	if !got[0] || got[1] || wallpaperTargetBytes(mixed, got) >= wallpaperTargetBytes(mixed, []bool{false, false}) {
		t.Errorf("composite output did not share its MSAA target with the other output: %v", got)
	}

	big := planWallpaperOutput([]wallpaperLayerDraw{
		{rect: image.Rect(0, 0, 2048, 1280)}, {rect: image.Rect(0, 0, 2200, 1320)},
	}, output, samples)
	if got := wallpaperCompositeOutputs([]wallpaperOutputPlan{big, big}); !got[0] || !got[1] {
		t.Errorf("missed savings from converting both outputs together: %v", got)
	}

	small.bloom = true
	large.rect = image.Rect(0, 0, 1920, 1080)
	mixedEffects := planWallpaperOutput([]wallpaperLayerDraw{small, large}, output, samples)
	if wallpaperCompositeOutputs([]wallpaperOutputPlan{mixedEffects})[0] {
		t.Error("expanding the small layer's bloom to the full scratch size exceeds the savings")
	}
}

func TestWallpaperCompositeReusesScratchWithLayerOffsets(t *testing.T) {
	dev, ctx, _, err := d3d.CreateDeviceWithOptions(d3d.DeviceOptions{MinFeatureLevel: d3d.FEATURE_LEVEL_11_0})
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Release()
	defer ctx.Release()
	defer ctx.ClearState()

	resources := viewerDeviceResources{}
	defer resources.release()
	var lease viewerTargetLease
	if err := resources.acquireRenderTarget(dev, &lease, 3, 3, 4, false, true); err != nil {
		t.Fatal(err)
	}
	if err := resources.blit.init(dev); err != nil {
		t.Fatal(err)
	}
	if err := resources.composite.init(dev); err != nil {
		t.Fatal(err)
	}
	if err := resources.pipeline.create(dev); err != nil {
		t.Fatal(err)
	}

	output, err := dev.CreateTexture2D(&d3d.Texture2DDesc{
		Width: 8, Height: 6, MipLevels: 1, ArraySize: 1, SampleDesc: d3d.SampleDesc{Count: 1},
		Format: d3d.FORMAT_R8G8B8A8_UNORM, BindFlags: d3d.BIND_RENDER_TARGET,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Release()
	view, err := dev.CreateRenderTargetView(output, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer view.Release()
	ctx.ClearRenderTargetView(view, [4]float32{})

	for _, layer := range []struct {
		rect  image.Rectangle
		color [4]float32
	}{
		{image.Rect(2, 1, 5, 4), [4]float32{85.0 / 255, 0, 0, 85.0 / 255}},
		{image.Rect(4, 2, 6, 4), [4]float32{0, 0, 153.0 / 255, 153.0 / 255}},
	} {
		ctx.ClearState()
		ctx.ClearRenderTargetView(lease.targets.colorRTV, layer.color)
		if err := resources.composite.draw(
			ctx,
			resources.blit.vs,
			resources.pipeline.blend,
			view,
			lease.targets.colorSRV,
			layer.rect,
			lease.key.samples,
			false,
		); err != nil {
			t.Fatal(err)
		}
	}
	pixels, _, err := ctx.ReadPixels(output)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		point image.Point
		want  [4]byte
	}{
		{image.Pt(1, 1), [4]byte{}},
		{image.Pt(2, 1), [4]byte{85, 0, 0, 85}},
		{image.Pt(4, 2), [4]byte{34, 0, 153, 187}},
		{image.Pt(5, 3), [4]byte{0, 0, 153, 153}},
		{image.Pt(5, 4), [4]byte{}},
	} {
		offset := (check.point.Y*8 + check.point.X) * 4
		if got := [4]byte(pixels[offset : offset+4]); got != check.want {
			t.Errorf("pixel %v = %v, want %v", check.point, got, check.want)
		}
	}

	t.Run("transparent capture", func(t *testing.T) {
		var capture viewerTargetLease
		defer resources.releaseTarget(&capture)
		for _, samples := range []uint32{1, 4} {
			if err := resources.acquireRenderTarget(dev, &capture, 3, 3, samples, false, true); err != nil {
				t.Fatal(err)
			}
			ctx.ClearState()
			ctx.ClearRenderTargetView(capture.targets.colorRTV, [4]float32{0.2, 0.4, 0.6, 0})
			if err := resources.composite.draw(ctx, resources.pipeline.fullscreenVS, d3d.BlendState{}, view,
				capture.targets.colorSRV, image.Rect(0, 0, 3, 3), capture.key.samples, true); err != nil {
				t.Fatal(err)
			}
			got, _, err := ctx.ReadPixels(output)
			if err != nil {
				t.Fatal(err)
			}
			if [4]byte(got[:4]) != [4]byte{51, 102, 153, 153} {
				t.Errorf("%dx capture lost additive color: %v", capture.key.samples, got[:4])
			}
		}
	})

	t.Run("retained layer", func(t *testing.T) {
		viewer, viewport := &ModelViewer{}, &viewerViewport{}
		layer := wallpaperPreparedLayer{wallpaperLayerDraw: wallpaperLayerDraw{
			viewer: viewer, viewport: viewport, rect: image.Rect(2, 1, 5, 4),
		}}
		cached := newWallpaperLayerImage(dev, layer.rect.Size())
		if cached.srv.P == nil {
			t.Fatal("could not allocate the retained layer")
		}
		cached.key.size = layer.rect.Size()
		canvas := wallpaperCanvas{
			targets: [2]viewerTargetLease{lease},
			images:  map[*viewerViewport]wallpaperLayerImage{viewport: cached},
		}
		defer canvas.releaseImages()
		ctx.ClearRenderTargetView(cached.rtv, [4]float32{85.0 / 255, 0, 0, 85.0 / 255})
		frame := fairy.SurfaceFrame{Device: dev.P, Context: ctx.P, Texture: output.P, Target: view.P}
		const pixel = (8 + 2) * 4
		for revision, want := range [][4]byte{{85, 0, 0, 85}, {}} {
			viewer.revision = uint64(revision)
			ctx.ClearRenderTargetView(view, [4]float32{})
			if err := canvas.drawLayer(frame, &resources, layer, true); err != nil {
				t.Fatal(err)
			}
			pixels, _, err := ctx.ReadPixels(output)
			if err != nil {
				t.Fatal(err)
			}
			if got := [4]byte(pixels[pixel : pixel+4]); got != want {
				t.Errorf("revision %d pixel = %v, want %v", revision, got, want)
			}
		}
	})
}
