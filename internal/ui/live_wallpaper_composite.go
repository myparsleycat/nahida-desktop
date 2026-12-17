package ui

import (
	_ "embed"
	"fmt"
	"image"
	"maps"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/d3d"

	"nahida.live/desktop/internal/infra"
)

const wallpaperCompositeKey = "wallpaper.composite"

//go:embed shaders/wallpaper_composite.hlsl
var wallpaperCompositeHLSL []byte

var wallpaperCompositeCode = sync.OnceValues(func() ([2][]byte, error) {
	var code [2][]byte
	for i, name := range [...]string{"ps_single", "ps_msaa"} {
		var err error
		code[i], err = d3d.Compile(wallpaperCompositeHLSL, "wallpaper_composite.hlsl", name, "ps_5_0")
		if err != nil {
			return code, fmt.Errorf("compile wallpaper shader %s: %w", name, err)
		}
	}
	return code, nil
})

type viewerCompositePipeline struct {
	ps        [2]d3d.PixelShader
	placement d3d.Buffer
}

func (p *viewerCompositePipeline) init(dev d3d.Device) (err error) {
	if p.placement.P != nil {
		return nil
	}
	code, err := wallpaperCompositeCode()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			p.release()
		}
	}()
	for i, binary := range code {
		if p.ps[i], err = dev.CreatePixelShader(binary); err != nil {
			return err
		}
	}
	p.placement, err = dev.CreateBuffer(&d3d.BufferDesc{
		ByteWidth:      16,
		Usage:          d3d.USAGE_DYNAMIC,
		BindFlags:      d3d.BIND_CONSTANT_BUFFER,
		CPUAccessFlags: d3d.CPU_ACCESS_WRITE,
	}, nil)
	return err
}

func (p *viewerCompositePipeline) release() {
	for _, ps := range p.ps {
		ps.Release()
	}
	p.placement.Release()
	*p = viewerCompositePipeline{}
}

type wallpaperLayerDraw struct {
	viewer   *ModelViewer
	viewport *viewerViewport
	rect     image.Rectangle
	stencil  bool
	bloom    bool
}

func wallpaperPixelRect(left, top, right, bottom, scale float32) image.Rectangle {
	// Match Fairy's snap of each layer's physical edges.
	pixel := func(v float32) int {
		return int(math.Floor(math.Round(float64(v*scale)*64)/64 + 0.5))
	}
	return image.Rect(pixel(left), pixel(top), pixel(right), pixel(bottom))
}

func (c *wallpaperCanvas) releaseTargets() {
	for i := range c.targets {
		if c.targets[i].targets != nil {
			c.targets[i].release()
		}
	}
	if c.sceneTarget.targets != nil {
		c.sceneTarget.release()
	}
	c.releaseImages()
}

func (c *wallpaperCanvas) releaseImages() {
	for _, image := range c.images {
		image.release()
	}
	clear(c.images)
}

func (c *wallpaperCanvas) releaseMissingImages() {
	maps.DeleteFunc(c.images, func(viewport *viewerViewport, image wallpaperLayerImage) bool {
		if slices.ContainsFunc(c.layers, func(layer wallpaperLayerDraw) bool { return layer.viewport == viewport }) {
			return false
		}
		image.release()
		return true
	})
}

type wallpaperRenderBudget struct {
	outputs []*wallpaperCanvas
}

func (b *wallpaperRenderBudget) update(current *wallpaperCanvas, active bool) {
	index := slices.Index(b.outputs, current)
	if active && index < 0 {
		b.outputs = append(b.outputs, current)
	} else if !active && index >= 0 {
		b.outputs = slices.Delete(b.outputs, index, index+1)
		current.composite = false
	}
	plans := make([]wallpaperOutputPlan, len(b.outputs))
	for i, output := range b.outputs {
		plans[i] = output.plan
	}
	for i, composite := range wallpaperCompositeOutputs(plans) {
		output := b.outputs[i]
		if output.composite != composite {
			output.composite = composite
			if output != current {
				output.window.Update()
			}
		}
	}
}

type wallpaperOutputPlan struct {
	// Each entry records whether any user of this target can allocate bloom.
	layers, scratch map[viewerTargetKey]bool
	layerColors     int64
	compositeColor  int64
}

func (c *wallpaperCanvas) planOutput(output image.Point) wallpaperOutputPlan {
	if c.sampleDevice != fairy.DeviceGeneration() || c.samples[0] == 0 {
		if err := fairy.UseDevice(func(g fairy.GPU) error {
			resources := &viewerResources
			resources.mu.Lock()
			defer resources.mu.Unlock()
			if err := resources.selectGeneration(g.Generation); err != nil {
				return err
			}
			c.sampleDevice = g.Generation
			c.samples = [2]uint32{
				resources.targetSamples(g.Device, d3d.FORMAT_D32_FLOAT, 4),
				resources.targetSamples(g.Device, d3d.FORMAT_D24_UNORM_S8_UINT, 4),
			}
			return nil
		}); err != nil {
			return wallpaperOutputPlan{}
		}
	}
	return planWallpaperOutput(c.layers, output, c.samples)
}

func planWallpaperOutput(layers []wallpaperLayerDraw, output image.Point, samples [2]uint32) wallpaperOutputPlan {
	plan := wallpaperOutputPlan{
		layers:         make(map[viewerTargetKey]bool),
		compositeColor: 4 * int64(output.X) * int64(output.Y),
	}
	formats := [...]uint32{d3d.FORMAT_D32_FLOAT, d3d.FORMAT_D24_UNORM_S8_UINT}
	var largest [2]image.Point
	var separate [2]int64
	var bloom [2]bool
	for _, layer := range layers {
		size := layer.rect.Size()
		i := 0
		if layer.stencil {
			i = 1
		}
		key := newViewerTargetKey(uint32(size.X), uint32(size.Y), samples[i], formats[i], false)
		if _, ok := plan.layers[key]; !ok {
			separate[i] += int64(size.X) * int64(size.Y)
		}
		plan.layers[key] = plan.layers[key] || layer.bloom
		bloom[i] = bloom[i] || layer.bloom
		plan.layerColors += 4 * int64(size.X) * int64(size.Y)
		largest[i].X = max(largest[i].X, size.X)
		largest[i].Y = max(largest[i].Y, size.Y)
	}
	if len(layers) < 2 {
		return plan
	}
	plan.scratch = make(map[viewerTargetKey]bool)
	for i, size := range largest {
		if size == (image.Point{}) {
			continue
		}
		if int64(size.X)*int64(size.Y) > separate[i] {
			plan.scratch = nil
			break
		}
		key := newViewerTargetKey(uint32(size.X), uint32(size.Y), samples[i], formats[i], true)
		plan.scratch[key] = bloom[i]
	}
	return plan
}

func wallpaperCompositeOutputs(plans []wallpaperOutputPlan) []bool {
	selected := make([]bool, len(plans))
	baseline := wallpaperTargetBytes(plans, selected)
	for i, plan := range plans {
		selected[i] = len(plan.scratch) > 0
	}
	if wallpaperTargetBytes(plans, selected) < baseline {
		return selected
	}

	// An output only saves a scratch target if no other output still needs that allocation.
	clear(selected)
	for i, plan := range plans {
		if len(plan.scratch) == 0 {
			continue
		}
		selected[i] = true
		if bytes := wallpaperTargetBytes(plans, selected); bytes < baseline {
			baseline = bytes
		} else {
			selected[i] = false
		}
	}
	return selected
}

func wallpaperTargetBytes(plans []wallpaperOutputPlan, selected []bool) int64 {
	shared := make(map[viewerTargetKey]bool)
	var bytes int64
	for i, plan := range plans {
		targets := plan.layers
		// Both paths can retain one resolved color per layer; compositing also needs a window-sized surface.
		bytes += plan.layerColors
		if selected[i] {
			targets = plan.scratch
			bytes += plan.compositeColor
		}
		for key, bloom := range targets {
			shared[key] = shared[key] || bloom
		}
	}
	for key, bloom := range shared {
		pixelBytes := int64(4 * key.samples)
		if key.samples > 1 || key.offscreen {
			pixelBytes *= 2
		}
		bytes += int64(key.width) * int64(key.height) * pixelBytes
		if bloom {
			samples := int64(key.samples)
			for _, size := range bloomSizes(key.width, key.height) {
				bytes += 4 * int64(size.X) * int64(size.Y) * samples
				samples = 1
			}
		}
	}
	return bytes
}

func (c *wallpaperCanvas) render(f fairy.SurfaceFrame, plan wallpaperPreparedLayers) {
	if len(c.layers) == 0 {
		return
	}
	err := c.draw(f, plan)
	c.drawErrors.Report(c.layers[0].viewer.log, err, "Wallpaper.composite", infra.Diagnostic{
		Operation: "compose-layers",
	})
}

type wallpaperPreparedLayers struct {
	layers       []wallpaperPreparedLayer
	sizes        [2]image.Point
	retainImages bool
}

func (c *wallpaperCanvas) prepareLayers(size image.Point, generation uint64) wallpaperPreparedLayers {
	now := time.Now()
	bounds := image.Rectangle{Max: size}
	c.prepared = c.prepared[:0]
	var sizes [2]image.Point
	animated, invalidated, unchanged := false, false, false
	for _, layer := range c.layers {
		rect := layer.rect.Intersect(bounds)
		if rect.Empty() {
			continue
		}
		dirty := layer.viewport.invalidated
		invalidated = invalidated || dirty
		unchanged = unchanged || !dirty
		prepared := layer.viewer.startViewportDraw(layer.viewport, generation, rect.Size(), now)
		prepared.animated = prepared.animated && !layer.viewer.wallpaperPaused
		animated = animated || prepared.animated
		index := 0
		if prepared.options.toon != nil && prepared.options.toon.profile == efmiProfile {
			index = 1
		}
		sizes[index].X = max(sizes[index].X, rect.Dx())
		sizes[index].Y = max(sizes[index].Y, rect.Dy())
		layer.rect = rect
		c.prepared = append(c.prepared, wallpaperPreparedLayer{layer, prepared, index, dirty})
	}
	return wallpaperPreparedLayers{layers: c.prepared, sizes: sizes, retainImages: animated || invalidated && unchanged}
}

func (c *wallpaperCanvas) draw(f fairy.SurfaceFrame, plan wallpaperPreparedLayers) error {
	defer clear(plan.layers)
	g := f.GPU()
	resources := &viewerResources
	resources.mu.Lock()
	defer resources.mu.Unlock()
	if err := resources.selectGeneration(g.Generation); err != nil {
		return err
	}
	if c.imageDevice != g.Generation {
		c.releaseImages()
		c.imageDevice = g.Generation
	}
	if err := resources.blit.init(g.Device); err != nil {
		return err
	}
	if err := resources.composite.init(g.Device); err != nil {
		return err
	}
	for index, size := range plan.sizes {
		lease := &c.targets[index]
		if size == (image.Point{}) {
			resources.releaseTarget(lease)
			continue
		}
		if err := resources.acquireRenderTarget(g.Device, lease, size.X, size.Y, 4, index == 1, true); err != nil {
			return err
		}
	}

	if !plan.retainImages {
		c.releaseImages()
	}
	for _, layer := range plan.layers {
		if err := c.drawLayer(f, resources, layer, plan.retainImages && !layer.frame.animated); err != nil {
			return err
		}
	}
	return nil
}

type wallpaperPreparedLayer struct {
	wallpaperLayerDraw
	frame       viewerPreparedFrame
	target      int
	invalidated bool
}

type wallpaperLayerImageKey struct {
	revision uint64
	size     image.Point
	aspect   float64
	crop     [4]float64
	camera   orbitCamera
	shadow   uint32
}

type wallpaperLayerImage struct {
	key wallpaperLayerImageKey
	rtv d3d.RenderTargetView
	srv d3d.ShaderResourceView
}

func (cached wallpaperLayerImage) release() {
	cached.rtv.Release()
	cached.srv.Release()
}

func (c *wallpaperCanvas) drawLayer(
	f fairy.SurfaceFrame, resources *viewerDeviceResources, layer wallpaperPreparedLayer, retain bool,
) error {
	g := f.GPU()
	_, destination := f.RenderTarget()
	compose := func(target d3d.RenderTargetView, blend d3d.BlendState, source d3d.ShaderResourceView,
		rect image.Rectangle, samples uint32,
	) error {
		return resources.composite.draw(g.Context, resources.blit.vs, blend, target, source, rect, samples, false)
	}
	size, opts := layer.rect.Size(), layer.frame.options
	key := wallpaperLayerImageKey{layer.viewer.revision, size, opts.aspect, opts.crop, opts.camera, opts.shadowMapSize}
	cached := c.images[layer.viewport]
	if cached.srv.P != nil {
		if retain && !layer.invalidated && cached.key == key {
			return compose(destination, resources.pipeline.blend, cached.srv, layer.rect, 1)
		}
		if !retain || cached.key.size != size {
			cached.release()
			delete(c.images, layer.viewport)
			cached = wallpaperLayerImage{}
		}
	}

	lease := &c.targets[layer.target]
	targets := lease.targets
	f.Width, f.Height = size.X, size.Y
	f.Texture, f.Target = targets.color.P, targets.colorRTV.P
	g.Context.ClearState()
	err := layer.viewer.renderer.drawTarget(f, layer.viewer.scene, opts, targets.colorRTV, targets, &resources.pipeline)
	layer.viewer.finishViewportDraw(layer.viewport, layer.frame.animated, err)
	if err != nil {
		cached.release()
		delete(c.images, layer.viewport)
		return nil //nolint:nilerr // The viewer reports this layer's error. The remaining layers still need to draw.
	}
	if retain && cached.srv.P == nil {
		cached = newWallpaperLayerImage(g.Device, size)
	}
	if cached.srv.P != nil {
		if err := compose(
			cached.rtv, d3d.BlendState{}, targets.colorSRV, image.Rectangle{Max: size}, lease.key.samples,
		); err != nil {
			cached.release()
			delete(c.images, layer.viewport)
			return err
		}
		cached.key = key
		if c.images == nil {
			c.images = make(map[*viewerViewport]wallpaperLayerImage)
		}
		c.images[layer.viewport] = cached
		return compose(destination, resources.pipeline.blend, cached.srv, layer.rect, 1)
	}
	return compose(destination, resources.pipeline.blend, targets.colorSRV, layer.rect, lease.key.samples)
}

func newWallpaperLayerImage(dev d3d.Device, size image.Point) wallpaperLayerImage {
	texture, err := dev.CreateTexture2D(&d3d.Texture2DDesc{
		Width: uint32(size.X), Height: uint32(size.Y), MipLevels: 1, ArraySize: 1,
		Format: d3d.FORMAT_B8G8R8A8_UNORM, SampleDesc: d3d.SampleDesc{Count: 1},
		BindFlags: d3d.BIND_RENDER_TARGET | d3d.BIND_SHADER_RESOURCE,
	}, nil)
	if err != nil {
		return wallpaperLayerImage{}
	}
	defer texture.Release()
	rtv, err := dev.CreateRenderTargetView(texture, nil)
	if err != nil {
		return wallpaperLayerImage{}
	}
	srv, err := dev.CreateShaderResourceView(texture, nil)
	if err != nil {
		rtv.Release()
		return wallpaperLayerImage{}
	}
	return wallpaperLayerImage{rtv: rtv, srv: srv}
}

func (p *viewerCompositePipeline) draw(
	ctx d3d.Context, vs d3d.VertexShader, blend d3d.BlendState, destination d3d.RenderTargetView,
	source d3d.ShaderResourceView, rect image.Rectangle, samples uint32, preserveEmission bool,
) error {
	placement := [4]uint32{uint32(rect.Min.X), uint32(rect.Min.Y), samples}
	if preserveEmission {
		placement[3] = 1
	}
	if err := d3d.WriteData(ctx, p.placement, placement[:]); err != nil {
		return err
	}
	ctx.OMSetRenderTargets([]d3d.RenderTargetView{destination}, d3d.DepthStencilView{})
	ctx.OMSetBlendState(blend, [4]float32{}, 0xffffffff)
	ctx.OMSetDepthStencilState(d3d.DepthStencilState{}, 0)
	ctx.RSSetState(d3d.RasterizerState{})
	ctx.RSSetViewports(d3d.Viewport{
		TopLeftX: float32(rect.Min.X), TopLeftY: float32(rect.Min.Y),
		Width: float32(rect.Dx()), Height: float32(rect.Dy()), MaxDepth: 1,
	})
	ctx.IASetInputLayout(d3d.InputLayout{})
	ctx.IASetPrimitiveTopology(d3d.PRIMITIVE_TOPOLOGY_TRIANGLELIST)
	ctx.VSSetShader(vs)
	ctx.PSSetConstantBuffers(0, p.placement)
	slot := 0
	if samples > 1 {
		slot = 1
	}
	ctx.PSSetShader(p.ps[slot])
	ctx.PSSetShaderResources(uint32(slot), source)
	ctx.Draw(3, 0)
	return nil
}
