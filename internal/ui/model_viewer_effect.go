package ui

import (
	"image"
	"math"

	"github.com/myparsleycat/fairy/d3d"

	"nahida.live/desktop/internal/infra"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

// Matches Effects in model_viewer.hlsl. A larger burst is split across instanced draws.
type viewerEffectConstants struct {
	tint        [4]float32
	scroll      [2]float32
	alpha       uint32
	additive    float32
	maskChannel uint32
	smoke       float32
	baseColor   float32
	fullHeight  float32
	particles   [128]modelviewer.CharacterParticle
}

const bloomFormat = 26 // DXGI_FORMAT_R11G11B10_FLOAT

type viewerBloomLevel struct {
	rtv      d3d.RenderTargetView
	srv      d3d.ShaderResourceView
	viewport d3d.Viewport
}

type viewerBloom []viewerBloomLevel

func bloomSizes(width, height uint32) []image.Point {
	const levels = 7
	sizes := make([]image.Point, 0, levels)
	for range levels {
		sizes = append(sizes, image.Pt(int(width), int(height)))
		if len(sizes) > 1 && width == 1 && height == 1 {
			break
		}
		width, height = (width+1)/2, (height+1)/2
	}
	return sizes
}

func (b viewerBloom) release() {
	for _, level := range b {
		level.rtv.Release()
		level.srv.Release()
	}
}

func (t *viewerTargets) initBloom(dev d3d.Device) error {
	if t.bloom != nil {
		return nil
	}
	// Both render targets must support the sample count chosen for the scene.
	if t.samples > 1 && dev.MultisampleQualityLevels(bloomFormat, t.samples) == 0 {
		t.bloom = viewerBloom{}
		return nil
	}

	desc := d3d.Texture2DDesc{
		ArraySize: 1, MipLevels: 1, Format: bloomFormat,
		SampleDesc: d3d.SampleDesc{Count: t.samples},
		BindFlags:  d3d.BIND_RENDER_TARGET | d3d.BIND_SHADER_RESOURCE,
	}
	sizes := bloomSizes(t.width, t.height)
	levels := make(viewerBloom, len(sizes))
	for i, size := range sizes {
		desc.Width, desc.Height = uint32(size.X), uint32(size.Y)
		texture, err := dev.CreateTexture2D(&desc, nil)
		if err != nil {
			levels.release()
			return err
		}
		level := &levels[i]
		level.viewport = d3d.Viewport{Width: float32(desc.Width), Height: float32(desc.Height), MaxDepth: 1}
		level.rtv, err = dev.CreateRenderTargetView(texture, nil)
		if err == nil {
			level.srv, err = dev.CreateShaderResourceView(texture, nil)
		}
		texture.Release()
		if err != nil {
			levels.release()
			return err
		}
		desc.SampleDesc.Count = 1
	}
	t.bloom = levels
	return nil
}

func (r *viewerRenderer) drawBloom(
	ctx d3d.Context,
	targets *viewerTargets,
	rtv d3d.RenderTargetView,
	viewport d3d.Viewport,
) {
	levels := targets.bloom
	ctx.IASetInputLayout(d3d.InputLayout{})
	ctx.VSSetShader(r.fullscreenVS)
	ctx.OMSetBlendState(d3d.BlendState{}, [4]float32{}, 0xffffffff)

	draw := func(source, destination viewerBloomLevel, shader d3d.PixelShader, slot uint32) {
		ctx.OMSetRenderTargets([]d3d.RenderTargetView{destination.rtv}, d3d.DepthStencilView{})
		ctx.RSSetViewports(destination.viewport)
		ctx.PSSetShader(shader)
		ctx.PSSetShaderResources(slot, source.srv)
		ctx.Draw(3, 0)
		ctx.PSSetShaderResources(slot, d3d.ShaderResourceView{})
	}
	first := 1
	if targets.samples > 1 {
		draw(levels[0], levels[1], r.bloomMSPS, 25)
		first++
	}
	for i := first; i < len(levels); i++ {
		draw(levels[i-1], levels[i], r.bloomFilterPS, 0)
	}

	ctx.OMSetBlendState(r.blend, [4]float32{}, 0xffffffff)
	for i := len(levels) - 1; i > 1; i-- {
		draw(levels[i], levels[i-1], r.bloomFilterPS, 0)
	}
	draw(levels[1], viewerBloomLevel{rtv: rtv, viewport: viewport}, r.bloomPS, 0)
	ctx.IASetInputLayout(r.layout)
	ctx.OMSetRenderTargets([]d3d.RenderTargetView{rtv}, targets.dsv)
}

func (m *viewerMotion) hasEffects() bool {
	return m != nil && m.props != nil && len(m.props.effects) > 0
}

func (r *viewerRenderer) drawEffects(
	dev d3d.Device,
	ctx d3d.Context,
	opts viewerDrawOptions,
	rtv d3d.RenderTargetView,
	targets *viewerTargets,
	viewport d3d.Viewport,
) error {
	m := opts.skin
	o, at := m.props, m.posedAt
	if o.generation != m.gpu.generation || m.posed == 0 {
		return nil
	}
	o.ensureSkin(dev, m)
	motionClip := m.motion.Clips[at.clip]
	clip := motionClip.Name
	fps := float32(m.motion.FPS)
	effectLoop := modelviewer.CharacterEffectLoop{
		Start:   float32(motionClip.LoopStart) / fps,
		FPS:     fps,
		Wrapped: at.wrappedFrames > 0,
	}
	frame := float64(at.frame)
	if at.next == at.frame+1 || at.next < at.frame {
		frame += at.t
	}
	seconds := float32(frame / m.motion.FPS)
	elapsed := (frame + float64(at.wrappedFrames)) / m.motion.FPS
	ctx.OMSetDepthStencilState(r.depthRead, 0)
	ctx.OMSetBlendState(r.blend, [4]float32{}, 0xffffffff)
	ctx.RSSetState(r.raster)
	ctx.VSSetShader(r.effectVS)
	ctx.PSSetShader(r.effectPS)
	ctx.VSSetConstantBuffers(4, r.effectCB)
	ctx.PSSetConstantBuffers(4, r.effectCB)
	constants := viewerEffectConstants{fullHeight: viewport.Height * float32(max(1, opts.crop[1]))}
	var bloom viewerBloom
	for _, i := range o.effects {
		part := o.parts[i]
		source := &o.data.Parts[part.index]
		if !part.shown || o.skin[i].view.P == nil || m.bones[source.PropRoot] == viewerMotionHidden {
			continue
		}
		effect := source.Effect
		r.particles = effect.Particles(r.particles[:0], clip, seconds, effectLoop)
		if len(r.particles) == 0 {
			continue
		}
		texture := o.textures[part.mesh.state.TexKey]
		if texture.view.P == nil {
			continue
		}
		if bloom == nil {
			if err := targets.initBloom(dev); err != nil {
				targets.bloom = viewerBloom{}
				o.bloomErrors.Report(o.log, err, "ModelViewer.bloom", infra.Diagnostic{
					Operation: "draw", Stage: "allocate-bloom", Severity: infra.DiagnosticWarn,
					Fields: map[string]any{
						"width": targets.width, "height": targets.height, "samples": targets.samples,
					},
				})
			}
			bloom = targets.bloom
			if len(bloom) != 0 {
				ctx.ClearRenderTargetView(bloom[0].rtv, [4]float32{})
				ctx.OMSetRenderTargets([]d3d.RenderTargetView{rtv, bloom[0].rtv}, targets.dsv)
			}
		}
		constants.tint = effect.Tint
		for axis, speed := range effect.Scroll {
			constants.scroll[axis] = float32(math.Mod(float64(speed)*elapsed, 1))
		}
		constants.alpha = effect.Alpha
		constants.additive = viewerFlag(effect.Additive)
		constants.smoke = viewerFlag(effect.Smoke)
		constants.baseColor = viewerFlag(effect.Alpha == 3 && source.Textures["_MainTex"].Alpha != nil)
		mask := o.textures[part.effectMask]
		constants.maskChannel = 0
		if mask.view.P != nil {
			constants.maskChannel = effect.Mask + 1
		}
		ctx.PSSetShaderResources(0, texture.view)
		ctx.PSSetShaderResources(2, mask.view)
		ctx.VSSetShaderResources(14, o.skin[i].view)
		r.bindMesh(ctx, part.gpu)
		for particles := r.particles; len(particles) > 0; {
			n := copy(constants.particles[:], particles)
			if err := d3d.WriteData(ctx, r.effectCB, []viewerEffectConstants{constants}); err != nil {
				return err
			}
			ctx.DrawIndexedInstanced(part.gpu.baseIndexCount(), uint32(n), 0, 0, 0)
			particles = particles[n:]
		}
	}
	if len(bloom) != 0 {
		r.drawBloom(ctx, targets, rtv, viewport)
	}
	return nil
}
