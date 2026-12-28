package ui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg" // Mod textures that are not DDS arrive as PNG or JPEG.
	_ "image/png"

	"math"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	_ "golang.org/x/image/webp" // The bundled character ramps are WebP.

	"github.com/myparsleycat/ddsutil"
	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/d3d"

	"nahida.live/desktop/internal/infra"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

// viewerTextureData is a texture decoded in memory, ready for upload.
type viewerTextureData struct {
	format uint32
	width  uint32
	height uint32
	// mips holds the levels from the largest down with their row pitches; an RGBA image has one level and
	// gets the rest from GenerateMips.
	mips    [][]byte
	pitches []uint32
	// generateMips marks an uncompressed image whose lower levels the GPU builds.
	generateMips bool
	// resample marks a compressed texture without a mip chain, which upload redraws into an uncompressed one
	// that has mips.
	resample   bool
	flags      uint32
	normalMode uint32
	// sourceFormat is the transport's lower-case format name.
	sourceFormat    string
	outlineMask     bool
	wwmiFTM         bool
	wallpaperSource *modelviewer.WallpaperTextureSource
}

// Shader flags of a mesh, matching FLAG_* in model_viewer.hlsl.
const (
	viewerFlagDiffuse     = 1
	viewerFlagDiffuseSRGB = 2
	viewerFlagMapBC4      = 4
	viewerFlagMapSigned   = 8
	viewerFlagInvertAlpha = 16
	viewerFlagCoverage    = 32
	viewerFlagNormalMap   = 64
	viewerFlagCutout      = 128
)

// loadViewerTexture reads a transport texture through read and decodes it the way the React viewer does:
// a compressed DDS goes to the GPU as is, anything else as RGBA8 decoded from its image or PNG fallback.
func loadViewerTexture(
	ctx context.Context,
	read func(context.Context, string) ([]byte, error),
	entry modelviewer.ModelViewerTextureTransport,
	normalXYReconstruct bool,
) (*viewerTextureData, error) {
	var texture *viewerTextureData
	var directErr error
	if entry.Encoding == "dds" && entry.URL != "" && entry.Width > 0 && entry.Height > 0 && entry.MipCount > 0 {
		data, err := read(ctx, entry.URL)
		if err == nil {
			var dds *modelviewer.DDS
			dds, err = modelviewer.ParseDDS(data)
			if err == nil {
				texture = &viewerTextureData{
					format: uint32(
						dds.Format,
					),
					width:   dds.Width,
					height:  dds.Height,
					mips:    dds.Mips,
					pitches: dds.Pitches,
				}
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		directErr = err
	}
	if entry.Encoding == "rgba8" {
		data, err := read(ctx, entry.URL)
		if err != nil {
			return nil, err
		}
		if texture, err = rawViewerImage(data, entry.Width, entry.Height); err != nil {
			return nil, err
		}
	}
	if texture == nil {
		url := entry.URL
		if entry.Encoding == "dds" {
			url = entry.FallbackURL
		}
		if url == "" {
			return nil, errors.Join(directErr, errors.New("texture has no decodable source"))
		}
		data, err := read(ctx, url)
		if err != nil {
			return nil, errors.Join(directErr, err)
		}
		if entry.FallbackWidth > 0 {
			texture, err = rawViewerImage(data, entry.FallbackWidth, entry.FallbackHeight)
		} else {
			texture, err = decodeViewerImage(data)
		}
		if err != nil {
			return nil, errors.Join(directErr, err)
		}
	}

	switch ddsutil.DxgiFormat(texture.format) {
	case ddsutil.DxgiFormatBC1_UNorm, ddsutil.DxgiFormatBC2_UNorm,
		ddsutil.DxgiFormatBC3_UNorm, ddsutil.DxgiFormatBC7_UNorm:
		texture.resample = len(texture.mips) == 1 && max(texture.width, texture.height) > viewerMipmapMinDimension
	default:
	}
	if texture.resample && texture.width == entry.Width && texture.height == entry.Height {
		texture.wallpaperSource = entry.WallpaperSource
	}
	texture.applyMetadata(entry, normalXYReconstruct)
	return texture, nil
}

func (texture *viewerTextureData) applyMetadata(
	entry modelviewer.ModelViewerTextureTransport,
	normalXYReconstruct bool,
) {
	format := strings.ToLower(entry.Format)
	texture.sourceFormat = format
	texture.outlineMask = entry.OutlineMask
	texture.wwmiFTM = entry.WWMIFTM
	direct := texture.format != d3d.FORMAT_R8G8B8A8_UNORM
	bc4 := direct && strings.HasPrefix(format, "bc4-")
	signed := direct && strings.HasSuffix(format, "snorm")
	if entry.Role == "diffuse" {
		texture.flags |= viewerFlagDiffuseSRGB
	}
	if bc4 {
		texture.flags |= viewerFlagMapBC4
	}
	if signed {
		texture.flags |= viewerFlagMapSigned
	}
	if entry.InvertAlpha {
		texture.flags |= viewerFlagInvertAlpha
	}
	if entry.CoverageMask {
		texture.flags |= viewerFlagCoverage
	}
	if normalXYReconstruct {
		// Converted normal maps keep their source channels, and blue may hold shading data, so Z is rebuilt
		// for them too.
		switch {
		case bc4 && signed:
			texture.normalMode = 4
		case bc4:
			texture.normalMode = 3
		case signed:
			texture.normalMode = 2
		default:
			texture.normalMode = 1
		}
	}
}

func decodeViewerImage(data []byte) (*viewerTextureData, error) {
	decoded, _, err := infra.DecodeImage(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode texture image: %w", err)
	}
	bounds := decoded.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 || bounds.Dx() > modelviewer.MaxTextureSize ||
		bounds.Dy() > modelviewer.MaxTextureSize {
		return nil, fmt.Errorf("texture image size %dx%d is unsupported", bounds.Dx(), bounds.Dy())
	}
	rgba, ok := decoded.(*image.NRGBA)
	if !ok || rgba.Rect.Min != (image.Point{}) {
		rgba = image.NewNRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
		draw.Draw(rgba, rgba.Rect, decoded, bounds.Min, draw.Src)
	}
	return &viewerTextureData{
		format:       d3d.FORMAT_R8G8B8A8_UNORM,
		width:        uint32(bounds.Dx()),
		height:       uint32(bounds.Dy()),
		mips:         [][]byte{rgba.Pix},
		pitches:      []uint32{uint32(rgba.Stride)},
		generateMips: true,
	}, nil
}

// rawViewerImage takes RGBA8 rows from the top as an image of width by height.
func rawViewerImage(data []byte, width, height uint32) (*viewerTextureData, error) {
	if width == 0 || height == 0 || width > modelviewer.MaxTextureSize || height > modelviewer.MaxTextureSize {
		return nil, fmt.Errorf("texture image size %dx%d is unsupported", width, height)
	}
	if uint64(len(data)) != uint64(width)*uint64(height)*4 {
		return nil, fmt.Errorf("texture of %d bytes is not %dx%d RGBA8", len(data), width, height)
	}
	return &viewerTextureData{
		format:       d3d.FORMAT_R8G8B8A8_UNORM,
		width:        width,
		height:       height,
		mips:         [][]byte{data},
		pitches:      []uint32{width * 4},
		generateMips: true,
	}, nil
}

// upload makes the texture on dev and returns a view of it. A texture that needs generated mips is filled
// and mipped through ctx.
func (t *viewerTextureData) upload(dev d3d.Device, ctx d3d.Context, generation uint64) (d3d.ShaderResourceView, error) {
	desc := d3d.Texture2DDesc{
		Width: t.width, Height: t.height, MipLevels: uint32(len(t.mips)), ArraySize: 1,
		Format: t.format, SampleDesc: d3d.SampleDesc{Count: 1},
		Usage: d3d.USAGE_IMMUTABLE, BindFlags: d3d.BIND_SHADER_RESOURCE,
	}
	var init []d3d.SubresourceData
	if t.generateMips {
		desc.MipLevels = 0
		desc.Usage = d3d.USAGE_DEFAULT
		desc.BindFlags |= d3d.BIND_RENDER_TARGET
		desc.MiscFlags = d3d.RESOURCE_MISC_GENERATE_MIPS
	} else {
		for level, mip := range t.mips {
			init = append(init, d3d.SubresourceData{SysMem: unsafePointer(mip), Pitch: t.pitches[level]})
		}
	}
	var first *d3d.SubresourceData
	if len(init) > 0 {
		first = &init[0]
	}
	tex, err := dev.CreateTexture2D(&desc, first)
	runtime.KeepAlive(t.mips)
	if err != nil {
		return d3d.ShaderResourceView{}, fmt.Errorf(
			"create %dx%d texture format %d: %w",
			t.width,
			t.height,
			t.format,
			err,
		)
	}
	defer tex.Release()
	view, err := dev.CreateShaderResourceView(tex, nil)
	if err != nil {
		return d3d.ShaderResourceView{}, err
	}
	if t.generateMips {
		ctx.UpdateSubresource(tex, nil, unsafePointer(t.mips[0]), t.pitches[0], 0)
		ctx.GenerateMips(view)
		runtime.KeepAlive(t.mips)
	}
	if t.resample && ctx.P != nil {
		defer view.Release()
		return resampleViewerTexture(dev, ctx, generation, view, t.width, t.height)
	}
	return view, nil
}

// Mods often ship DDS files without a mip chain, which alias when minified, and the GPU cannot generate mips
// for a compressed texture. As the React viewer's mipmapper did, a four-channel texture larger than
// viewerMipmapMinDimension is redrawn into an uncompressed one of at most viewerMipmapMaxDimension that has
// them; the other formats keep their compressed upload, because their shaders read the packed channels.
const (
	viewerMipmapMinDimension = 512
	viewerMipmapMaxDimension = 2048
)

type viewerTextureEncoder func(
	context.Context, [32]byte, uint32, uint32, func() ([]byte, error),
) ([]byte, error)

type viewerTextureUpgrade struct {
	content       [32]byte
	width, height uint32
}

func (t *viewerTextureData) uploadPrepared(
	ctx context.Context, encode viewerTextureEncoder, log *infra.Log, compressColor bool,
) (viewerTextureGPU, uint64, error) {
	sourceKey := t.assetKey()
	var upgrade *viewerTextureUpgrade
	var compressed *viewerTextureData
	if encode != nil && compressColor {
		width, height := t.width, t.height
		if t.resample {
			width, height = viewerMipmapSize(width, height)
		}
		if width%4 == 0 && height%4 == 0 && max(width, height) <= 4096 {
			if t.wallpaperSource != nil {
				t.wallpaperSource.RememberKey(ctx, sourceKey.content)
			}
			upgrade = &viewerTextureUpgrade{sourceKey.content, width, height}
			// Cache lookup never runs the encoder. A miss can draw using the same texture as the fallback path.
			dds, err := encode(ctx, sourceKey.content, width, height, nil)
			if err == nil && len(dds) != 0 {
				converted := *t
				err = converted.setCompressedMips(dds)
				if err == nil {
					compressed = &converted
				}
			}
			reportViewerTextureCompression(log, err, *upgrade)
		}
	}
	if err := ctx.Err(); err != nil {
		return viewerTextureGPU{}, 0, err
	}
	var compressedKey viewerTextureKey
	if compressed != nil {
		compressedKey = compressed.assetKey()
	}
	var texture viewerTextureGPU
	var generation uint64
	var uploadErr error
	err := fairy.UseDevice(func(g fairy.GPU) error {
		generation = g.Generation
		if compressed != nil {
			texture, uploadErr = compressed.uploadAsset(g, compressedKey)
			if uploadErr == nil {
				return nil
			}
		}
		texture, uploadErr = t.uploadAsset(g, sourceKey)
		if uploadErr == nil && texture.resource != nil && compressed == nil {
			texture.upgrade = upgrade
		}
		return nil
	})
	if err != nil {
		return viewerTextureGPU{}, 0, err
	}
	return texture, generation, uploadErr
}

func (t *viewerTextureData) setCompressedMips(dds []byte) error {
	mipped, err := modelviewer.ParseDDS(dds)
	if err != nil {
		return err
	}
	t.width, t.height = mipped.Width, mipped.Height
	t.format, t.mips, t.pitches = uint32(mipped.Format), mipped.Mips, mipped.Pitches
	t.generateMips, t.resample = false, false
	return nil
}

func reportViewerTextureCompression(log *infra.Log, err error, upgrade viewerTextureUpgrade) {
	if err != nil && !infra.IsCancellationError(err) {
		_ = infra.ReportError(log, err, "ModelViewer.compressTexture", infra.Diagnostic{
			Operation: "encode-viewer-texture", Severity: infra.DiagnosticWarn,
			Fields: map[string]any{"width": upgrade.width, "height": upgrade.height},
		})
	}
}

func viewerMipmapSize(width, height uint32) (uint32, uint32) {
	scale := min(1, viewerMipmapMaxDimension/float64(max(width, height)))
	return max(uint32(math.Round(float64(width)*scale)), 1), max(uint32(math.Round(float64(height)*scale)), 1)
}

const viewerBlitHLSL = `
Texture2D source : register(t0);
SamplerState linearClamp : register(s0);

struct Out {
    float4 pos : SV_Position;
    float2 uv : TEXCOORD0;
};

Out vs_main(uint id : SV_VertexID) {
    Out o;
    o.uv = float2((id << 1) & 2, id & 2);
    o.pos = float4(o.uv * float2(2, -2) + float2(-1, 1), 0, 1);
    return o;
}

float4 ps_main(Out i) : SV_Target {
    return source.Sample(linearClamp, i.uv);
}
`

type viewerBlitShaders struct{ vs, ps []byte }

var viewerBlitCode = sync.OnceValues(func() (viewerBlitShaders, error) {
	var code viewerBlitShaders
	var err error
	if code.vs, err = d3d.Compile([]byte(viewerBlitHLSL), "model_viewer_blit.hlsl", "vs_main", "vs_5_0"); err != nil {
		return viewerBlitShaders{}, fmt.Errorf("compile model viewer blit shader: %w", err)
	}
	if code.ps, err = d3d.Compile([]byte(viewerBlitHLSL), "model_viewer_blit.hlsl", "ps_main", "ps_5_0"); err != nil {
		return viewerBlitShaders{}, fmt.Errorf("compile model viewer blit shader: %w", err)
	}
	return code, nil
})

type viewerBlitPipeline struct {
	vs      d3d.VertexShader
	ps      d3d.PixelShader
	sampler d3d.SamplerState
}

func (p *viewerBlitPipeline) release() {
	p.vs.Release()
	p.ps.Release()
	p.sampler.Release()
	*p = viewerBlitPipeline{}
}

func (p *viewerBlitPipeline) init(dev d3d.Device) (err error) {
	if p.sampler.P != nil {
		return nil
	}
	code, err := viewerBlitCode()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			p.release()
		}
	}()
	if p.vs, err = dev.CreateVertexShader(code.vs); err != nil {
		return err
	}
	if p.ps, err = dev.CreatePixelShader(code.ps); err != nil {
		return err
	}
	p.sampler, err = dev.CreateSamplerState(&d3d.SamplerDesc{
		Filter:   d3d.FILTER_MIN_MAG_MIP_LINEAR,
		AddressU: d3d.TEXTURE_ADDRESS_CLAMP, AddressV: d3d.TEXTURE_ADDRESS_CLAMP, AddressW: d3d.TEXTURE_ADDRESS_CLAMP,
		ComparisonFunc: d3d.COMPARISON_NEVER, MaxLOD: 3.4e38,
	})
	return err
}

// resampleViewerTexture draws source, a texture of width by height, into an uncompressed texture with a full
// mip chain and returns a view of it. The values are copied as stored, so the result decodes as source does.
func resampleViewerTexture(
	dev d3d.Device,
	ctx d3d.Context,
	generation uint64,
	source d3d.ShaderResourceView,
	width, height uint32,
) (d3d.ShaderResourceView, error) {
	width, height = viewerMipmapSize(width, height)
	target, err := blitViewerTexture(dev, ctx, generation, source, width, height, true)
	if err != nil {
		return d3d.ShaderResourceView{}, err
	}
	defer target.Release()
	view, err := dev.CreateShaderResourceView(target, nil)
	if err != nil {
		return d3d.ShaderResourceView{}, err
	}
	ctx.GenerateMips(view)
	return view, nil
}

func blitViewerTexture(
	dev d3d.Device, ctx d3d.Context, generation uint64, source d3d.ShaderResourceView,
	width, height uint32, mipChain bool,
) (d3d.Texture2D, error) {
	var local viewerBlitPipeline
	blit := &local
	if generation == 0 {
		defer local.release()
	} else {
		resources := &viewerResources
		resources.mu.Lock()
		defer resources.mu.Unlock()
		if err := resources.selectGeneration(generation); err != nil {
			return d3d.Texture2D{}, err
		}
		blit = &resources.blit
	}
	if err := blit.init(dev); err != nil {
		return d3d.Texture2D{}, err
	}
	desc := d3d.Texture2DDesc{
		Width: width, Height: height, ArraySize: 1, Format: d3d.FORMAT_R8G8B8A8_UNORM,
		SampleDesc: d3d.SampleDesc{Count: 1}, MipLevels: 1, BindFlags: d3d.BIND_RENDER_TARGET,
	}
	if mipChain {
		desc.MipLevels = 0
		desc.BindFlags |= d3d.BIND_SHADER_RESOURCE
		desc.MiscFlags = d3d.RESOURCE_MISC_GENERATE_MIPS
	}
	target, err := dev.CreateTexture2D(&desc, nil)
	if err != nil {
		return d3d.Texture2D{}, fmt.Errorf("create %dx%d texture target: %w", width, height, err)
	}
	rtv, err := dev.CreateRenderTargetView(target, nil)
	if err != nil {
		target.Release()
		return d3d.Texture2D{}, err
	}
	defer rtv.Release()

	ctx.OMSetRenderTargets([]d3d.RenderTargetView{rtv}, d3d.DepthStencilView{})
	ctx.RSSetViewports(d3d.Viewport{Width: float32(width), Height: float32(height), MaxDepth: 1})
	ctx.RSSetState(d3d.RasterizerState{})
	ctx.OMSetBlendState(d3d.BlendState{}, [4]float32{}, 0xffffffff)
	ctx.OMSetDepthStencilState(d3d.DepthStencilState{}, 0)
	ctx.IASetInputLayout(d3d.InputLayout{})
	ctx.IASetPrimitiveTopology(d3d.PRIMITIVE_TOPOLOGY_TRIANGLELIST)
	ctx.VSSetShader(blit.vs)
	ctx.PSSetShader(blit.ps)
	ctx.PSSetShaderResources(0, source)
	ctx.PSSetSamplers(0, blit.sampler)
	ctx.Draw(3, 0)
	// Neither texture may stay bound: the caller releases source, and target is sampled next.
	ctx.OMSetRenderTargets(nil, d3d.DepthStencilView{})
	ctx.PSSetShaderResources(0, d3d.ShaderResourceView{})
	return target, nil
}

func unsafePointer(data []byte) unsafe.Pointer { return unsafe.Pointer(unsafe.SliceData(data)) }
