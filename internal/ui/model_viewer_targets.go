package ui

import (
	"errors"
	"fmt"
	"sync"

	"github.com/myparsleycat/fairy/d3d"
)

type viewerDeviceResources struct {
	// Fairy serializes context use on one device. This lock also covers a draw or upload
	// that overlaps a different device generation or the end of the UI loop.
	mu         sync.Mutex
	generation uint64
	closed     bool
	pipeline   viewerPipeline
	blit       viewerBlitPipeline
	composite  wallpaperCompositePipeline
	samples    [2][2]uint32
	targets    map[viewerTargetKey]*viewerTargets
}

var viewerResources viewerDeviceResources

// ReleaseViewerDeviceResources closes the renderer cache at application shutdown.
func ReleaseViewerDeviceResources() {
	viewerResources.mu.Lock()
	defer viewerResources.mu.Unlock()
	viewerResources.closed = true
	viewerResources.release()
}

func (c *viewerDeviceResources) selectGeneration(generation uint64) error {
	if c.closed {
		return errors.New("model viewer device resources are closed")
	}
	if generation < c.generation {
		return fmt.Errorf("model viewer device generation %d is obsolete", generation)
	}
	if generation != c.generation {
		c.release()
		c.generation = generation
	}
	return nil
}

func (c *viewerDeviceResources) release() {
	for _, targets := range c.targets {
		targets.release()
	}
	c.targets = nil
	c.samples = [2][2]uint32{}
	c.blit.release()
	c.composite.release()
	c.pipeline.release()
}

type viewerTargetKey struct {
	width, height uint32
	samples       uint32
	depthFormat   uint32
	offscreen     bool
}

type viewerTargetLease struct {
	key     viewerTargetKey
	targets *viewerTargets
}

func (l *viewerTargetLease) release() {
	viewerResources.mu.Lock()
	defer viewerResources.mu.Unlock()
	viewerResources.releaseTarget(l)
}

type viewerTargets struct {
	refs          int
	color         d3d.Texture2D
	colorRTV      d3d.RenderTargetView
	colorSRV      d3d.ShaderResourceView
	depth         d3d.Texture2D
	dsv           d3d.DepthStencilView
	efmiDepth     viewerDepthTexture
	width, height uint32
}

func (t *viewerTargets) release() {
	t.efmiDepth.release()
	t.dsv.Release()
	t.depth.Release()
	t.colorRTV.Release()
	t.colorSRV.Release()
	t.color.Release()
	*t = viewerTargets{}
}

func (c *viewerDeviceResources) releaseTarget(l *viewerTargetLease) {
	if targets := c.targets[l.key]; targets != nil && targets == l.targets {
		targets.refs--
		if targets.refs == 0 {
			targets.release()
			delete(c.targets, l.key)
		}
	}
	*l = viewerTargetLease{}
}

func (c *viewerDeviceResources) acquireTarget(
	dev d3d.Device, l *viewerTargetLease, width, height int, singleSample, stencil bool,
) error {
	limit := uint32(4)
	if singleSample {
		limit = 1
	}
	return c.acquireRenderTarget(dev, l, width, height, limit, stencil, false)
}

func (c *viewerDeviceResources) acquireRenderTarget(
	dev d3d.Device, l *viewerTargetLease, width, height int, maxSamples uint32, stencil, offscreen bool,
) error {
	format := uint32(d3d.FORMAT_D32_FLOAT)
	if stencil {
		format = d3d.FORMAT_D24_UNORM_S8_UINT
	}
	samples := c.targetSamples(dev, format, maxSamples)
	key := newViewerTargetKey(uint32(width), uint32(height), samples, format, offscreen)
	targets := c.targets[key]
	if targets != nil && l.targets == targets {
		return nil
	}
	c.releaseTarget(l)
	if targets == nil {
		targets = &viewerTargets{}
		if err := targets.create(dev, key); err != nil {
			targets.release()
			return err
		}
		if c.targets == nil {
			c.targets = make(map[viewerTargetKey]*viewerTargets)
		}
		c.targets[key] = targets
	}
	targets.refs++
	*l = viewerTargetLease{key: key, targets: targets}
	return nil
}

func newViewerTargetKey(width, height, samples, format uint32, offscreen bool) viewerTargetKey {
	return viewerTargetKey{width, height, samples, format, offscreen && samples == 1}
}

func (c *viewerDeviceResources) targetSamples(dev d3d.Device, depthFormat, limit uint32) uint32 {
	index := 0
	if depthFormat == d3d.FORMAT_D24_UNORM_S8_UINT {
		index = 1
	}
	for i, count := range [...]uint32{4, 2} {
		if count > limit {
			continue
		}
		if c.samples[index][i] == 0 {
			c.samples[index][i] = 1
			if dev.MultisampleQualityLevels(d3d.FORMAT_B8G8R8A8_UNORM, count) > 0 &&
				dev.MultisampleQualityLevels(depthFormat, count) > 0 {
				c.samples[index][i] = count
			}
		}
		if c.samples[index][i] == count {
			return count
		}
	}
	return 1
}

func (t *viewerTargets) create(dev d3d.Device, key viewerTargetKey) error {
	desc := d3d.Texture2DDesc{
		Width: key.width, Height: key.height, MipLevels: 1, ArraySize: 1,
		Format: d3d.FORMAT_B8G8R8A8_UNORM, SampleDesc: d3d.SampleDesc{Count: key.samples},
		BindFlags: d3d.BIND_RENDER_TARGET,
	}
	var err error
	if key.samples > 1 || key.offscreen {
		// A render-target-only color texture can resolve with stray pixels along triangle edges.
		desc.BindFlags |= d3d.BIND_SHADER_RESOURCE
		if t.color, err = dev.CreateTexture2D(&desc, nil); err != nil {
			return err
		}
		rtv := d3d.RTVDesc{Format: desc.Format, ViewDimension: d3d.RTV_DIMENSION_TEXTURE2D}
		if key.samples > 1 {
			rtv.ViewDimension = d3d.RTV_DIMENSION_TEXTURE2DMS
		}
		if t.colorRTV, err = dev.CreateRenderTargetView(t.color, &rtv); err != nil {
			return err
		}
		if t.colorSRV, err = dev.CreateShaderResourceView(t.color, nil); err != nil {
			return err
		}
	}
	desc.Format, desc.BindFlags = key.depthFormat, d3d.BIND_DEPTH_STENCIL
	if t.depth, err = dev.CreateTexture2D(&desc, nil); err != nil {
		return err
	}
	dsvDesc := d3d.DSVDesc{Format: key.depthFormat, ViewDimension: d3d.DSV_DIMENSION_TEXTURE2D}
	if key.samples > 1 {
		dsvDesc.ViewDimension = d3d.DSV_DIMENSION_TEXTURE2DMS
	}
	t.dsv, err = dev.CreateDepthStencilView(t.depth, &dsvDesc)
	t.width, t.height = key.width, key.height
	return err
}
