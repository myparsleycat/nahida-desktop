package ui

import (
	"github.com/myparsleycat/fairy/d3d"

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
	_           [2]float32
	particles   [128]modelviewer.CharacterParticle
}

func (r *viewerRenderer) drawEffects(ctx d3d.Context, m *viewerMotion) error {
	o, at := m.props, m.posedAt
	if o.skinFor != m || m.posed == 0 {
		return nil
	}
	clip := m.motion.Clips[at.clip].Name
	frame := float64(at.frame)
	if at.next == at.frame+1 {
		frame += at.t
	}
	seconds := float32(frame / m.motion.FPS)
	ctx.OMSetDepthStencilState(r.depthRead, 0)
	ctx.OMSetBlendState(r.blend, [4]float32{}, 0xffffffff)
	ctx.RSSetState(r.raster)
	ctx.VSSetShader(r.effectVS)
	ctx.PSSetShader(r.effectPS)
	ctx.VSSetConstantBuffers(4, r.effectCB)
	ctx.PSSetConstantBuffers(4, r.effectCB)
	var constants viewerEffectConstants
	for _, i := range o.effects {
		part := o.parts[i]
		source := &o.data.Parts[part.index]
		if !part.shown || o.skin[i].view.P == nil || m.bones[source.PropRoot] == viewerMotionHidden {
			continue
		}
		effect := source.Effect
		r.particles = effect.Particles(r.particles[:0], clip, seconds)
		if len(r.particles) == 0 {
			continue
		}
		texture := o.textures[part.mesh.state.TexKey]
		if texture.view.P == nil {
			continue
		}
		constants.tint = effect.Tint
		constants.scroll = [2]float32{effect.Scroll[0] * seconds, effect.Scroll[1] * seconds}
		constants.alpha = effect.Alpha
		constants.additive = viewerFlag(effect.Additive)
		constants.smoke = viewerFlag(effect.Smoke)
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
	return nil
}
