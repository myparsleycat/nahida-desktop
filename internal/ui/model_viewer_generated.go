package ui

import (
	"errors"

	"github.com/myparsleycat/fairy/d3d"

	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

const maxViewerMaterialShaders = 16

var errMaterialInput = errors.New("missing material input")

type viewerTextureGenerator struct {
	dev      d3d.Device
	ctx      d3d.Context
	pipeline *viewerPipeline
	shaders  map[string]d3d.PixelShader
}

func (s *viewerScene) prepareGeneratedTextures(dev d3d.Device, ctx d3d.Context, p *viewerPipeline) {
	set := s.gpu
	if set.materialsReady {
		return
	}
	set.materialsReady = true
	var used map[string]*modelviewer.GeneratedTexture
	for _, m := range s.meshes {
		if m == nil || !m.state.Visible {
			continue
		}
		for _, t := range m.state.Generated {
			if used == nil {
				used = make(map[string]*modelviewer.GeneratedTexture)
			}
			used[t.Key] = t
		}
	}
	for k, t := range set.generated {
		if used[k] == nil {
			t.release()
			delete(set.generated, k)
		}
	}
	// Keep compiled variants across toggles. Render targets are much larger and only live while visible.
	pass := viewerTextureGenerator{dev: dev, ctx: ctx, pipeline: p, shaders: set.materialShaders}
	if len(set.materialShaders) >= maxViewerMaterialShaders {
		pass.shaders = make(map[string]d3d.PixelShader)
		for _, t := range used {
			pass.retainShaders(t, set.materialShaders)
		}
		for _, shader := range set.materialShaders {
			shader.Release()
		}
	}
	for k, t := range used {
		if _, ok := set.generated[k]; ok {
			continue
		}
		view := pass.materialView(t)
		if view.P == nil {
			continue
		}
		if set.generated == nil {
			set.generated = make(map[string]viewerTextureGPU)
		}
		texture := viewerTextureGPU{view: view}
		if s.transport.NormalXYReconstruct {
			texture.normalMode = 1
		}
		set.generated[k] = texture
	}
	set.materialShaders = pass.shaders
}

func (p *viewerTextureGenerator) retainShaders(t *modelviewer.GeneratedTexture, previous map[string]d3d.PixelShader) {
	if shader, ok := previous[t.Filter]; ok {
		p.shaders[t.Filter] = shader
		delete(previous, t.Filter)
	}
	for _, input := range t.Inputs {
		p.retainShaders(input.Texture, previous)
	}
}

func (p *viewerTextureGenerator) materialView(t *modelviewer.GeneratedTexture) d3d.ShaderResourceView {
	if t.Filter != "" {
		view, err := p.filterMaterial(t)
		if err == nil {
			return view
		}
		if t.Fallback != nil {
			return p.materialView(t.Fallback)
		}
		return d3d.ShaderResourceView{}
	}
	pixels := t.Pixels()
	if pixels == nil {
		return d3d.ShaderResourceView{}
	}
	data := viewerTextureData{
		format:  t.Format,
		width:   t.Width,
		height:  t.Height,
		mips:    pixels.Mips,
		pitches: pixels.Pitches,
	}
	view, _ := data.upload(p.dev, p.ctx, 0)
	return view
}

func (p *viewerTextureGenerator) filterMaterial(t *modelviewer.GeneratedTexture) (d3d.ShaderResourceView, error) {
	var empty d3d.ShaderResourceView
	dev, ctx := p.dev, p.ctx
	shader, ok := p.shaders[t.Filter]
	if !ok {
		code, err := d3d.Compile([]byte(t.Filter), "viewer_material.hlsl", "main", "ps_5_0")
		if err != nil {
			return empty, err
		}
		shader, err = dev.CreatePixelShader(code)
		if err != nil {
			return empty, err
		}
		if p.shaders == nil {
			p.shaders = make(map[string]d3d.PixelShader)
		}
		if len(p.shaders) < maxViewerMaterialShaders {
			p.shaders[t.Filter] = shader
		} else {
			defer shader.Release()
		}
	}
	inputs := make([]d3d.ShaderResourceView, len(t.Inputs))
	for i, input := range t.Inputs {
		view := p.materialView(input.Texture)
		if view.P == nil {
			return empty, errMaterialInput
		}
		defer view.Release()
		inputs[i] = view
	}
	desc := d3d.Texture2DDesc{
		Width:      t.Width,
		Height:     t.Height,
		MipLevels:  1,
		ArraySize:  1,
		Format:     t.Format,
		SampleDesc: d3d.SampleDesc{Count: 1},
		BindFlags:  d3d.BIND_RENDER_TARGET | d3d.BIND_SHADER_RESOURCE,
	}
	target, err := dev.CreateTexture2D(&desc, nil)
	if err != nil {
		return empty, err
	}
	defer target.Release()
	rtv, err := dev.CreateRenderTargetView(target, nil)
	if err != nil {
		return empty, err
	}
	defer rtv.Release()
	ctx.OMSetRenderTargets([]d3d.RenderTargetView{rtv}, d3d.DepthStencilView{})
	ctx.RSSetViewports(d3d.Viewport{Width: float32(t.Width), Height: float32(t.Height), MaxDepth: 1})
	ctx.RSSetState(d3d.RasterizerState{})
	ctx.OMSetBlendState(d3d.BlendState{}, [4]float32{}, 0xffffffff)
	ctx.OMSetDepthStencilState(d3d.DepthStencilState{}, 0)
	ctx.IASetInputLayout(d3d.InputLayout{})
	ctx.IASetPrimitiveTopology(d3d.PRIMITIVE_TOPOLOGY_TRIANGLELIST)
	ctx.VSSetShader(p.pipeline.fullscreenVS)
	ctx.PSSetShader(shader)
	for i, input := range t.Inputs {
		ctx.PSSetShaderResources(input.Slot, inputs[i])
	}
	for _, slot := range t.Samplers {
		ctx.PSSetSamplers(slot, p.pipeline.clamp)
	}
	ctx.Draw(3, 0)
	ctx.OMSetRenderTargets(nil, d3d.DepthStencilView{})
	for _, input := range t.Inputs {
		ctx.PSSetShaderResources(input.Slot, empty)
	}
	for _, slot := range t.Samplers {
		ctx.PSSetSamplers(slot, d3d.SamplerState{})
	}
	return dev.CreateShaderResourceView(target, nil)
}
