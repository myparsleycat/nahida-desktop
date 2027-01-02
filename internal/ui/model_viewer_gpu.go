package ui

import (
	"embed"
	"fmt"
	"image"
	"math"
	"slices"
	"strings"
	"sync"
	"unsafe"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/d3d"

	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
	"nahida.live/desktop/internal/ui/shaders"
)

//go:embed shaders/model_viewer.*
var viewerShaderFiles embed.FS

var prepareViewerRenderer = sync.OnceValue(func() <-chan struct{} {
	ready := make(chan struct{})
	go func() {
		_, _ = viewerShaderCode()
		_, _ = viewerBlitCode()
		viewerEnvironmentSH()
		viewerPMREMBands()
		_, _ = bundledToonMaps()
		close(ready)
	}()
	return ready
})

var viewerShaderCode = sync.OnceValues(func() (shaders.Viewer, error) {
	source, err := viewerShaderFiles.ReadFile("shaders/model_viewer.hlsl")
	if err != nil {
		return shaders.Viewer{}, err
	}

	// A direct Go build can have no bundle or one from before a shader edit.
	if data, err := viewerShaderFiles.ReadFile("shaders/model_viewer.cbor"); err == nil {
		if code, ok := shaders.DecodeViewer(source, data); ok {
			return code, nil
		}
	}
	return shaders.CompileViewer(source)
})

// viewerGPUSet is a scene's buffers and textures on one device generation.
type viewerGPUSet struct {
	materialsReady  bool
	materialShaders map[string]d3d.PixelShader
	generated       map[string]viewerTextureGPU
	generation      uint64
	meshes          []viewerMeshGPU
	textures        map[string]viewerTextureGPU
}

func (s *viewerGPUSet) texture(key string) (viewerTextureGPU, bool) {
	texture, ok := s.textures[key]
	if !ok {
		texture, ok = s.generated[key]
	}
	return texture, ok
}

func (s *viewerGPUSet) matchesGeneration(generation uint64) bool {
	return s != nil && generation != 0 && s.generation == generation
}

type viewerMeshGPU struct {
	// vertices holds interleaved positions and normals. extra holds tangents, outline normals and colors.
	vertices d3d.Buffer
	// next holds the mesh's geometry in the animation's next frame, laid out as vertices. It is made when the
	// mesh first has one.
	next             d3d.Buffer
	nextExtra        d3d.Buffer
	useNextExtra     bool
	uvs              d3d.Buffer
	extra            d3d.Buffer
	indices          d3d.Buffer
	indexCount       uint32
	expressionCounts [ahaGroups]uint32
	static           bool
	resourceID       uint64
	sharedVertices   *viewerGPUResource[d3d.Buffer]
	sharedUVs        *viewerGPUResource[d3d.Buffer]
	sharedExtra      *viewerGPUResource[d3d.Buffer]
	sharedIndices    *viewerGPUResource[d3d.Buffer]
}

type viewerTextureGPU struct {
	view       d3d.ShaderResourceView
	resource   *viewerGPUResource[d3d.ShaderResourceView]
	resourceID uint64
	flags      uint32
	normalMode uint32
	upgrade    *viewerTextureUpgrade
	// format is the transport's lower-case format name, such as "bc1-unorm".
	format string
	// outlineMask marks the flat outline width map EFMI binds in the light map slot.
	outlineMask bool
	wwmiFTM     bool
}

func (m *viewerMeshGPU) release() {
	releaseViewerGPUResource(m.sharedVertices, m.vertices)
	m.next.Release()
	m.nextExtra.Release()
	releaseViewerGPUResource(m.sharedUVs, m.uvs)
	releaseViewerGPUResource(m.sharedExtra, m.extra)
	releaseViewerGPUResource(m.sharedIndices, m.indices)
	*m = viewerMeshGPU{}
}

func (t *viewerTextureGPU) release() {
	releaseViewerGPUResource(t.resource, t.view)
	*t = viewerTextureGPU{}
}

func (s *viewerGPUSet) release() {
	if s == nil {
		return
	}
	for i := range s.meshes {
		s.meshes[i].release()
	}
	for _, texture := range s.textures {
		texture.release()
	}
	for _, texture := range s.generated {
		texture.release()
	}
	for _, shader := range s.materialShaders {
		shader.Release()
	}
	*s = viewerGPUSet{}
}

func newViewerMeshGPU(dev d3d.Device, generation uint64, upload viewerMeshUpload) (viewerMeshGPU, error) {
	var mesh viewerMeshGPU
	if len(upload.current) == 0 || len(upload.indices) == 0 {
		return mesh, nil
	}
	fail := func(err error) (viewerMeshGPU, error) {
		mesh.release()
		return viewerMeshGPU{}, err
	}
	var err error
	if !upload.hashed {
		generation = 0
	}
	usage := uint32(d3d.USAGE_DEFAULT)
	if upload.static {
		usage = d3d.USAGE_IMMUTABLE
	}
	if mesh.vertices, mesh.sharedVertices, err = uploadViewerBuffer(
		dev, generation, d3d.BIND_VERTEX_BUFFER, usage, upload.current, upload.verticesHash,
	); err != nil {
		return fail(err)
	}
	if mesh.uvs, mesh.sharedUVs, err = uploadViewerBuffer(
		dev, generation, d3d.BIND_VERTEX_BUFFER, d3d.USAGE_IMMUTABLE, upload.uvs, upload.uvsHash,
	); err != nil {
		return fail(err)
	}
	if mesh.extra, mesh.sharedExtra, err = uploadViewerBuffer(
		dev, generation, d3d.BIND_VERTEX_BUFFER, usage, upload.extra, upload.extraHash,
	); err != nil {
		return fail(err)
	}
	if mesh.indices, mesh.sharedIndices, err = uploadViewerBuffer(
		dev, generation, d3d.BIND_INDEX_BUFFER, d3d.USAGE_IMMUTABLE, upload.indices, upload.indicesHash,
	); err != nil {
		return fail(err)
	}
	mesh.indexCount = uint32(len(upload.indices))
	mesh.expressionCounts = upload.expressionCounts
	mesh.static = upload.static
	mesh.resourceID = viewerResourceID.Add(1)
	return mesh, nil
}

type viewerFrameConstants struct {
	viewProj                           [16]float32
	world                              [16]float32
	eye                                [4]float32
	keyLight                           [4]float32
	fillLight                          [4]float32
	skyLight                           [4]float32
	groundLight                        [4]float32
	shading                            [4]float32
	surface                            [4]float32
	envSH                              [9][4]float32
	envLevels                          [pmremLevels][4]float32
	view                               [16]float32
	proj                               [16]float32
	shadowViewProj                     [16]float32
	toonLight                          [4]float32
	toonShadow                         [4]float32
	toonParams                         [3][4]float32
	toonState                          [4]float32
	efmiLight, efmiSkinLight           [4]float32
	efmiShadowTint, efmiSkinShadowTint [4]float32
	efmiRimLights                      [12][4]float32
	viewport                           [4]float32
}

type viewerMeshConstants struct {
	tint           [4]float32
	faceForward    [4]float32
	flags          uint32
	normalMode     uint32
	characterUse   uint32
	morphWeight    float32
	efmiFaceRight  [4]float32
	efmiCutout     [4]float32
	characterScale float32
	recordMorph    uint32
	expressionTile uint32
	eyeSpecular    uint32
	matCaps        [modelviewer.MatCapLayers][4]float32
	matCapMasks    uint32
	matCapSRGB     uint32
	offsetY        float32
	wwmiFTM        uint32
	finish         [4]float32
}

// Shader flags the renderer adds per mesh, matching FLAG_* in model_viewer.hlsl.
const (
	viewerFlagVertexTangent   = 256
	viewerFlagFace            = 512
	viewerFlagVertexColor     = 1024
	viewerFlagEmission        = 2048
	viewerFlagLightMap        = 4096
	viewerFlagOverlayColor    = 8192
	viewerFlagHair            = 1 << 14
	viewerFlagEye             = 1 << 15
	viewerFlagUV1             = 1 << 16
	viewerFlagMaterialMap     = 1 << 17
	viewerFlagDataMap         = 1 << 18
	viewerFlagHighlightMap    = 1 << 19
	viewerFlagRampMap         = 1 << 20
	viewerFlagLightBC4        = 1 << 21
	viewerFlagLightSigned     = 1 << 22
	viewerFlagPackedMask      = 1 << 23
	viewerFlagOutlineMask     = 1 << 24
	viewerFlagSkinned         = 1 << 25
	viewerFlagMultiply        = 1 << 26
	viewerFlagTranslucent     = 1 << 27
	viewerFlagEFMISDF         = 1 << 28
	viewerFlagEFMIOverlay     = 1 << 29
	viewerFlagEFMISkin        = 1 << 30
	viewerFlagEFMIStockCutout = 1 << 31
)

const (
	viewerShadowMapSize    = 4096
	shadowFootprintPadding = 1.25
)

func shadowMapSizeForPixels(pixels float32) uint32 {
	switch {
	case pixels > 0 && pixels <= 1024:
		return 1024
	case pixels > 0 && pixels <= 2048:
		return 2048
	default:
		return viewerShadowMapSize
	}
}

// viewerToonDraw is the toon shading a draw applies, or nil without Toon Shadows.
type viewerToonDraw struct {
	profile  string
	style    viewerToonStyle
	textures viewerToonTextures
	// materials are the character's stock materials, applied as characterUse allows.
	materials      *characterToonMaterials
	characterUse   uint32
	characterScale float32
	efmi           efmiLighting
}

// viewerDrawOptions are the view settings a draw takes from the screen.
type viewerDrawOptions struct {
	aspect       float64
	crop         [4]float64
	camera       orbitCamera
	mirrorX      bool
	clipPlanes   [2]float64
	materialPass viewerMaterialPass
	// world places the model: the scene's upright correction under the user's rotation.
	world       mat4
	background  [4]float32
	preview     bool
	normalMaps  bool
	doubleSided bool
	showProps   bool
	showEffects bool
	showFloor   bool
	toneMapping string
	environment string
	exposure    float64
	metalness   float64
	roughness   float64
	profile     string
	toon        *viewerToonDraw
	// shadowMapSize overrides the default resolution for non-EFMI toon shadows.
	shadowMapSize uint32
	// minimum and maximum bound the model in viewer space, which the shadow map covers.
	minimum, maximum vec3
	// untextured replaces the linear tint of the meshes without a diffuse texture, or is nil.
	untextured *[3]float32
	// ring is the body shape editor's brush cursor, or nil.
	ring *viewerRing
	// overlay is a tool's markers over the model, or nil.
	overlay *viewerOverlayDraw
	// skin is the character motion that poses the meshes, or nil.
	skin *viewerMotion
	// morph is the share of their next animation frame's geometry the meshes that have one are drawn with.
	morph float32
	// singleSample draws without multisampling. An export rendered above the viewer's size needs none, and
	// multisampled targets at that size can exceed the device's per-resource limit.
	singleSample bool
	// pixelScale is how many target pixels one viewer pixel covers, so details sized in pixels keep their
	// on-screen size in an export; 0 means 1.
	pixelScale float32
}

// viewerRing is a circle drawn over the model without depth testing, in model space.
type viewerRing struct {
	center, normal vec3
	radius         float64
	// color is premultiplied and display-referred.
	color [4]float32
}

// viewerRingConstants matches the Ring cbuffer in model_viewer.hlsl.
type viewerRingConstants struct {
	center, u, v, color [4]float32
}

// viewerRingSegments matches RING_SEGMENTS in model_viewer.hlsl.
const viewerRingSegments = 64

type viewerRenderer struct {
	*viewerPipeline
	generation    uint64
	pipelineErr   error
	overlayVB     d3d.Buffer
	vertexBuffers [5]d3d.Buffer
	vertexStrides [5]uint32
	vertexOffsets [5]uint32

	// The shadow map keeps the contents of the last successful shadow pass for this viewer.
	shadow        d3d.Texture2D
	shadowDSV     d3d.DepthStencilView
	shadowSRV     d3d.ShaderResourceView
	shadowKey     viewerShadowKey
	shadowCasters []viewerShadowCaster
	shadowBuffers []d3d.Buffer
	casterScratch []viewerShadowCaster
	bufferScratch []d3d.Buffer
	shadowDrawn   bool
	shadowSize    uint32
	efmiShadow    viewerEFMIShadowCache
	opaqueDraws   []viewerMeshDraw
	blendedDraws  []viewerMeshDraw
	particles     []modelviewer.CharacterParticle
}

type viewerPipeline struct {
	vs            d3d.VertexShader
	ps            d3d.PixelShader
	psOpaque      d3d.PixelShader
	effectVS      d3d.VertexShader
	effectPS      d3d.PixelShader
	fullscreenVS  d3d.VertexShader
	bloomMSPS     d3d.PixelShader
	bloomFilterPS d3d.PixelShader
	bloomPS       d3d.PixelShader
	effectCB      d3d.Buffer
	outlineVS     d3d.VertexShader
	outlinePS     d3d.PixelShader
	shadowVS      d3d.VertexShader
	floorVS       d3d.VertexShader
	floorPS       d3d.PixelShader
	ringVS        d3d.VertexShader
	ringPS        d3d.PixelShader
	ringCB        d3d.Buffer
	overlayVS     d3d.VertexShader
	overlayPS     d3d.PixelShader
	overlayLayout d3d.InputLayout
	layout        d3d.InputLayout
	frameCB       d3d.Buffer
	meshCB        d3d.Buffer
	// characterCB holds the characterMaterial of the meshes drawn since it was last written.
	characterCB d3d.Buffer
	sampler     d3d.SamplerState
	clamp       d3d.SamplerState
	dfg         d3d.ShaderResourceView
	viewerRasterizers
	mirrored viewerRasterizers
	compare  d3d.SamplerState
	// toonMaps holds the neutral light map, built-in ramp, bundled metal map, a white texture and the bundled
	// face shadow.
	toonMaps [5]d3d.ShaderResourceView
	viewerEFMIPipeline
	depthOn   d3d.DepthStencilState
	depthRead d3d.DepthStencilState
	blend     d3d.BlendState
	// multiply multiplies the target's colour by the pixel's and keeps its alpha.
	multiply d3d.BlendState
}

func (r *viewerRenderer) release() {
	r.releaseShadow()
	r.overlayVB.Release()
	*r = viewerRenderer{}
}

type viewerRasterizers struct {
	raster d3d.RasterizerState
	culled d3d.RasterizerState
	// frontCulled draws back faces only, for the outline hull and the shadows of single-sided meshes.
	frontCulled d3d.RasterizerState
}

func (r *viewerRasterizers) createRasterizers(dev d3d.Device, ccw int32) error {
	var err error
	if r.raster, err = dev.CreateRasterizerState(&d3d.RasterizerDesc{
		FillMode: d3d.FILL_SOLID, CullMode: d3d.CULL_NONE, FrontCounterClockwise: ccw, DepthClipEnable: 1,
		MultisampleEnable: 1,
	}); err != nil {
		return err
	}
	if r.culled, err = dev.CreateRasterizerState(&d3d.RasterizerDesc{
		FillMode: d3d.FILL_SOLID, CullMode: d3d.CULL_BACK, FrontCounterClockwise: ccw, DepthClipEnable: 1,
		MultisampleEnable: 1,
	}); err != nil {
		return err
	}
	if r.frontCulled, err = dev.CreateRasterizerState(&d3d.RasterizerDesc{
		FillMode: d3d.FILL_SOLID, CullMode: d3d.CULL_FRONT, FrontCounterClockwise: ccw, DepthClipEnable: 1,
		MultisampleEnable: 1,
	}); err != nil {
		return err
	}
	return nil
}

func (r *viewerPipeline) release() {
	r.viewerEFMIPipeline.release()
	for _, release := range []func(){
		r.vs.Release, r.ps.Release, r.psOpaque.Release, r.outlineVS.Release, r.outlinePS.Release,
		r.effectVS.Release, r.effectPS.Release, r.effectCB.Release,
		r.fullscreenVS.Release, r.bloomMSPS.Release, r.bloomFilterPS.Release, r.bloomPS.Release,
		r.shadowVS.Release, r.ringVS.Release,
		r.floorVS.Release, r.floorPS.Release,
		r.ringPS.Release, r.ringCB.Release, r.overlayVS.Release, r.overlayPS.Release, r.overlayLayout.Release,
		r.layout.Release,
		r.frameCB.Release, r.meshCB.Release, r.characterCB.Release, r.sampler.Release, r.clamp.Release, r.dfg.Release, r.raster.Release,
		r.mirrored.raster.Release, r.mirrored.culled.Release, r.mirrored.frontCulled.Release,
		r.culled.Release, r.frontCulled.Release, r.compare.Release, r.depthOn.Release, r.depthRead.Release,
		r.blend.Release, r.multiply.Release,
	} {
		release()
	}
	for _, view := range r.toonMaps {
		view.Release()
	}
	*r = viewerPipeline{}
}

func (r *viewerPipeline) create(dev d3d.Device) error {
	code, err := viewerShaderCode()
	if err != nil {
		return err
	}
	if r.vs, err = dev.CreateVertexShader(code.VS); err != nil {
		return err
	}
	if r.ps, err = dev.CreatePixelShader(code.PS); err != nil {
		return err
	}
	if r.effectVS, err = dev.CreateVertexShader(code.EffectVS); err != nil {
		return err
	}
	if r.effectPS, err = dev.CreatePixelShader(code.EffectPS); err != nil {
		return err
	}
	blit, err := viewerBlitCode()
	if err != nil {
		return err
	}
	if r.fullscreenVS, err = dev.CreateVertexShader(blit.vs); err != nil {
		return err
	}
	if r.bloomMSPS, err = dev.CreatePixelShader(code.BloomMSPS); err != nil {
		return err
	}
	if r.bloomFilterPS, err = dev.CreatePixelShader(code.BloomFilterPS); err != nil {
		return err
	}
	if r.bloomPS, err = dev.CreatePixelShader(code.BloomPS); err != nil {
		return err
	}
	if r.psOpaque, err = dev.CreatePixelShader(code.OpaquePS); err != nil {
		return err
	}
	if r.outlineVS, err = dev.CreateVertexShader(code.OutlineVS); err != nil {
		return err
	}
	if r.outlinePS, err = dev.CreatePixelShader(code.OutlinePS); err != nil {
		return err
	}
	if r.shadowVS, err = dev.CreateVertexShader(code.ShadowVS); err != nil {
		return err
	}
	if r.floorVS, err = dev.CreateVertexShader(code.FloorVS); err != nil {
		return err
	}
	if r.floorPS, err = dev.CreatePixelShader(code.FloorPS); err != nil {
		return err
	}
	if r.ringVS, err = dev.CreateVertexShader(code.RingVS); err != nil {
		return err
	}
	if r.ringPS, err = dev.CreatePixelShader(code.RingPS); err != nil {
		return err
	}
	if r.overlayVS, err = dev.CreateVertexShader(code.OverlayVS); err != nil {
		return err
	}
	if r.overlayPS, err = dev.CreatePixelShader(code.OverlayPS); err != nil {
		return err
	}
	if r.overlayLayout, err = dev.CreateInputLayout([]d3d.InputElement{
		{SemanticName: "POSITION", Format: d3d.FORMAT_R32G32B32_FLOAT},
		{SemanticName: "COLOR", Format: d3d.FORMAT_R32G32B32A32_FLOAT, AlignedByteOffset: 12},
	}, code.OverlayVS); err != nil {
		return err
	}
	if r.layout, err = dev.CreateInputLayout([]d3d.InputElement{
		{SemanticName: "POSITION", Format: d3d.FORMAT_R32G32B32_FLOAT},
		{SemanticName: "NORMAL", Format: d3d.FORMAT_R32G32B32_FLOAT, AlignedByteOffset: 12},
		{SemanticName: "TEXCOORD", Format: d3d.FORMAT_R32G32_FLOAT, InputSlot: 1},
		{
			SemanticName:      "TEXCOORD",
			SemanticIndex:     2,
			Format:            d3d.FORMAT_R32G32_FLOAT,
			InputSlot:         1,
			AlignedByteOffset: 8,
		},
		{SemanticName: "TANGENT", Format: d3d.FORMAT_R32G32B32A32_FLOAT, InputSlot: 2},
		{SemanticName: "TANGENT", SemanticIndex: 1, Format: d3d.FORMAT_R32G32B32A32_FLOAT, InputSlot: 4},
		{
			SemanticName:      "TEXCOORD",
			SemanticIndex:     3,
			Format:            d3d.FORMAT_R32G32B32_FLOAT,
			InputSlot:         4,
			AlignedByteOffset: 16,
		},
		{
			SemanticName:      "TEXCOORD",
			SemanticIndex:     1,
			Format:            d3d.FORMAT_R32G32B32_FLOAT,
			InputSlot:         2,
			AlignedByteOffset: 16,
		},
		{SemanticName: "COLOR", Format: d3d.FORMAT_R8G8B8A8_UNORM, InputSlot: 2, AlignedByteOffset: 28},
		{SemanticName: "POSITION", SemanticIndex: 1, Format: d3d.FORMAT_R32G32B32_FLOAT, InputSlot: 3},
		{
			SemanticName:      "NORMAL",
			SemanticIndex:     1,
			Format:            d3d.FORMAT_R32G32B32_FLOAT,
			InputSlot:         3,
			AlignedByteOffset: 12,
		},
	}, code.VS); err != nil {
		return err
	}
	constants := func(size uintptr) (d3d.Buffer, error) {
		return dev.CreateBuffer(&d3d.BufferDesc{
			ByteWidth: uint32(size), Usage: d3d.USAGE_DYNAMIC,
			BindFlags: d3d.BIND_CONSTANT_BUFFER, CPUAccessFlags: d3d.CPU_ACCESS_WRITE,
		}, nil)
	}
	if r.frameCB, err = constants(unsafe.Sizeof(viewerFrameConstants{})); err != nil {
		return err
	}
	if r.meshCB, err = constants(unsafe.Sizeof(viewerMeshConstants{})); err != nil {
		return err
	}
	if r.effectCB, err = constants(unsafe.Sizeof(viewerEffectConstants{})); err != nil {
		return err
	}
	if r.characterCB, err = constants(unsafe.Sizeof(characterMaterial{})); err != nil {
		return err
	}
	if r.ringCB, err = constants(unsafe.Sizeof(viewerRingConstants{})); err != nil {
		return err
	}
	if r.sampler, err = dev.CreateSamplerState(&d3d.SamplerDesc{
		Filter: d3d.FILTER_ANISOTROPIC, MaxAnisotropy: 8,
		AddressU: d3d.TEXTURE_ADDRESS_WRAP, AddressV: d3d.TEXTURE_ADDRESS_WRAP, AddressW: d3d.TEXTURE_ADDRESS_WRAP,
		ComparisonFunc: d3d.COMPARISON_NEVER, MaxLOD: 3.4e38,
	}); err != nil {
		return err
	}
	if r.clamp, err = dev.CreateSamplerState(&d3d.SamplerDesc{
		Filter:   d3d.FILTER_MIN_MAG_MIP_LINEAR,
		AddressU: d3d.TEXTURE_ADDRESS_CLAMP, AddressV: d3d.TEXTURE_ADDRESS_CLAMP, AddressW: d3d.TEXTURE_ADDRESS_CLAMP,
		ComparisonFunc: d3d.COMPARISON_NEVER, MaxLOD: 3.4e38,
	}); err != nil {
		return err
	}
	if r.compare, err = dev.CreateSamplerState(&d3d.SamplerDesc{
		Filter:   d3d.FILTER_COMPARISON_MIN_MAG_MIP_LINEAR,
		AddressU: d3d.TEXTURE_ADDRESS_CLAMP, AddressV: d3d.TEXTURE_ADDRESS_CLAMP, AddressW: d3d.TEXTURE_ADDRESS_CLAMP,
		ComparisonFunc: d3d.COMPARISON_LESS_EQUAL, MaxLOD: 3.4e38,
	}); err != nil {
		return err
	}
	if r.dfg, err = createViewerDFG(dev); err != nil {
		return err
	}
	for i, texture := range []struct {
		size   uint32
		format uint32
		pixels []byte
	}{
		{1, d3d.FORMAT_R8G8B8A8_UNORM, []byte{0, 128, 0, 77}},
		{genshinRampWidth, d3d.FORMAT_R8G8B8A8_UNORM_SRGB, genshinProceduralRamp()},
	} {
		height := uint32(len(texture.pixels)) / (texture.size * 4)
		if r.toonMaps[i], err = (&viewerTextureData{
			format: texture.format, width: texture.size, height: height,
			mips: [][]byte{texture.pixels}, pitches: []uint32{texture.size * 4},
		}).upload(dev, d3d.Context{}, 0); err != nil {
			return err
		}
	}
	if r.toonMaps[3], err = (&viewerTextureData{
		format: d3d.FORMAT_R8G8B8A8_UNORM, width: 1, height: 1,
		mips: [][]byte{{255, 255, 255, 255}}, pitches: []uint32{4},
	}).upload(dev, d3d.Context{}, 0); err != nil {
		return err
	}
	bundled, err := bundledToonMaps()
	if err != nil {
		return err
	}
	if r.toonMaps[2], err = bundled[0].upload(dev, d3d.Context{}, 0); err != nil {
		return err
	}
	if r.toonMaps[4], err = bundled[1].upload(dev, d3d.Context{}, 0); err != nil {
		return err
	}
	// Reflecting the projection reverses winding for both culling and SV_IsFrontFace.
	if err := r.createRasterizers(dev, 1); err != nil {
		return err
	}
	if err := r.mirrored.createRasterizers(dev, 0); err != nil {
		return err
	}
	if r.depthOn, err = dev.CreateDepthStencilState(&d3d.DepthStencilDesc{
		DepthEnable: 1, DepthWriteMask: d3d.DEPTH_WRITE_MASK_ALL, DepthFunc: d3d.COMPARISON_LESS_EQUAL,
	}); err != nil {
		return err
	}
	if r.depthRead, err = dev.CreateDepthStencilState(&d3d.DepthStencilDesc{
		DepthEnable: 1, DepthWriteMask: d3d.DEPTH_WRITE_MASK_ZERO, DepthFunc: d3d.COMPARISON_LESS_EQUAL,
	}); err != nil {
		return err
	}
	blend := d3d.BlendDesc{}
	blend.RenderTarget[0] = d3d.RenderTargetBlendDesc{
		BlendEnable: 1, SrcBlend: d3d.BLEND_ONE, DestBlend: d3d.BLEND_INV_SRC_ALPHA, BlendOp: d3d.BLEND_OP_ADD,
		SrcBlendAlpha: d3d.BLEND_ONE, DestBlendAlpha: d3d.BLEND_INV_SRC_ALPHA, BlendOpAlpha: d3d.BLEND_OP_ADD,
		RenderTargetWriteMask: d3d.COLOR_WRITE_ALL,
	}
	if r.blend, err = dev.CreateBlendState(&blend); err != nil {
		return err
	}
	multiply := d3d.BlendDesc{}
	multiply.RenderTarget[0] = d3d.RenderTargetBlendDesc{
		BlendEnable: 1, SrcBlend: d3d.BLEND_DEST_COLOR, DestBlend: d3d.BLEND_ZERO, BlendOp: d3d.BLEND_OP_ADD,
		SrcBlendAlpha: d3d.BLEND_ZERO, DestBlendAlpha: d3d.BLEND_ONE, BlendOpAlpha: d3d.BLEND_OP_ADD,
		RenderTargetWriteMask: d3d.COLOR_WRITE_ALL,
	}
	r.multiply, err = dev.CreateBlendState(&multiply)
	return err
}

// draw borrows the shared pipeline and targets while Fairy holds the device. A nil lease uses targets
// for this draw only, as for an offscreen capture. The caller reuploads scenes from a different generation.
func (r *viewerRenderer) draw(
	f fairy.SurfaceFrame, scene *viewerScene, opts viewerDrawOptions, lease *viewerTargetLease,
) error {
	g := f.GPU()
	resources := &viewerResources
	resources.mu.Lock()
	defer resources.mu.Unlock()
	if err := resources.selectGeneration(g.Generation); err != nil {
		return err
	}
	efmi := opts.toon != nil && opts.toon.profile == efmiProfile
	captureEffects := lease == nil && opts.background[3] == 0 && opts.showEffects
	if lease == nil {
		lease = &viewerTargetLease{}
		defer resources.releaseTarget(lease)
	}
	samples := uint32(4)
	if opts.singleSample {
		samples = 1
	}
	if err := resources.acquireRenderTarget(
		g.Device,
		lease,
		f.Width,
		f.Height,
		samples,
		efmi,
		captureEffects,
	); err != nil {
		return err
	}
	targets := lease.targets
	ctx := g.Context
	frameTexture, frameRTV := f.RenderTarget()
	rtv := frameRTV
	if targets.colorRTV.P != nil {
		rtv = targets.colorRTV
	}
	if err := r.drawTarget(f, scene, opts, rtv, targets, &resources.pipeline); err != nil {
		return err
	}
	if captureEffects {
		if err := resources.composite.init(g.Device); err != nil {
			return err
		}
		return resources.composite.draw(ctx, resources.pipeline.fullscreenVS, d3d.BlendState{}, frameRTV,
			targets.colorSRV, image.Rect(0, 0, f.Width, f.Height), targets.samples, true)
	}
	if targets.color.P != nil {
		ctx.ResolveSubresource(frameTexture, 0, targets.color, 0, d3d.FORMAT_B8G8R8A8_UNORM)
	}
	return nil
}

func (r *viewerRenderer) drawTarget(
	f fairy.SurfaceFrame, scene *viewerScene, opts viewerDrawOptions, rtv d3d.RenderTargetView,
	targets *viewerTargets, pipeline *viewerPipeline,
) error {
	ctx := f.GPU().Context
	ctx.ClearRenderTargetView(rtv, opts.background)
	clear := uint32(d3d.CLEAR_DEPTH)
	if opts.toon != nil && opts.toon.profile == efmiProfile {
		clear |= d3d.CLEAR_STENCIL
	}
	ctx.ClearDepthStencilView(targets.dsv, clear, 1, 0)
	return r.drawModel(f, scene, opts, rtv, targets, pipeline)
}

func (r *viewerRenderer) drawModel(
	f fairy.SurfaceFrame, scene *viewerScene, opts viewerDrawOptions, rtv d3d.RenderTargetView,
	targets *viewerTargets, pipeline *viewerPipeline,
) error {
	g := f.GPU()
	if r.generation != g.Generation {
		r.release()
		r.generation = g.Generation
	}
	if scene == nil || !scene.gpu.matchesGeneration(g.Generation) {
		return nil
	}
	r.viewerPipeline = pipeline
	if r.vs.P == nil {
		if r.pipelineErr != nil {
			return r.pipelineErr
		}
		if r.pipelineErr = pipeline.create(g.Device); r.pipelineErr != nil {
			pipeline.release()
			return r.pipelineErr
		}
	}
	if opts.toon != nil && opts.toon.profile == efmiProfile {
		if err := r.initEFMI(g.Device); err != nil {
			return err
		}
	}
	scene.prepareGeneratedTextures(g.Device, g.Context, pipeline)
	return r.drawScene(g.Context, rtv, f, scene, opts, targets)
}

type viewerShadowCaster struct {
	index   int
	offsetY float32
}

type viewerShadowKey struct {
	gpu             *viewerGPUSet
	viewProj, world [16]float32
	doubleSided     bool
	ahaRegions      [2]bool
	// posed is the pose of the character motion that posed the casters, or 0 without one.
	posed uint64
	morph float32
}

func (r *viewerRenderer) releaseShadow() {
	r.shadowSRV.Release()
	r.shadowDSV.Release()
	r.shadow.Release()
	r.shadow, r.shadowDSV, r.shadowSRV = d3d.Texture2D{}, d3d.DepthStencilView{}, d3d.ShaderResourceView{}
	r.shadowSize = 0
	r.shadowCasters, r.shadowBuffers, r.shadowDrawn = nil, nil, false
	r.efmiShadow = viewerEFMIShadowCache{}
}

// shadowTargets makes the key light's depth map on first use.
func (r *viewerRenderer) shadowTargets(dev d3d.Device, size uint32) (err error) {
	if r.shadowSRV.P != nil && r.shadowSize == size {
		return nil
	}
	r.releaseShadow()
	r.shadowSize = size
	defer func() {
		if err != nil {
			r.releaseShadow()
		}
	}()
	if r.shadow, err = dev.CreateTexture2D(&d3d.Texture2DDesc{
		Width: size, Height: size, MipLevels: 1, ArraySize: 1,
		Format: d3d.FORMAT_R32_TYPELESS, SampleDesc: d3d.SampleDesc{Count: 1},
		BindFlags: d3d.BIND_DEPTH_STENCIL | d3d.BIND_SHADER_RESOURCE,
	}, nil); err != nil {
		return fmt.Errorf("create model viewer shadow map: %w", err)
	}
	if r.shadowDSV, err = dev.CreateDepthStencilView(r.shadow, &d3d.DSVDesc{
		Format: d3d.FORMAT_D32_FLOAT, ViewDimension: d3d.DSV_DIMENSION_TEXTURE2D,
	}); err != nil {
		return err
	}
	r.shadowSRV, err = dev.CreateShaderResourceView(r.shadow, &d3d.SRVDesc{
		Format: d3d.FORMAT_R32_FLOAT, ViewDimension: d3d.SRV_DIMENSION_TEXTURE2D, U: [4]uint32{0, 1},
	})
	return err
}

// toonFrame fills the toon constants of frame and reports whether the key light casts the shadow map.
func toonFrame(frame *viewerFrameConstants, toon *viewerToonDraw, opts viewerDrawOptions) bool {
	style := toon.style
	light := vec3{6, 8, 10}.normalize()
	if style.LightFollowsCamera || toon.profile == efmiProfile {
		forward := vec3{0, 0, -1}
		if style.LightFollowsCamera {
			forward = opts.camera.forward()
		}
		switch toon.profile {
		case gimiProfile:
			light = toonLightAngles(forward, 0, 25)
		case efmiProfile:
			light = toonLightAngles(forward, toon.efmi.Yaw, toon.efmi.Pitch)
		default:
			light = toonLightAngles(forward, 10, 32)
		}
	}
	frame.toonLight = [4]float32{
		float32(light[0]), float32(light[1]), float32(light[2]), viewerToonProfiles[toon.profile].mode,
	}
	frame.toonParams = packToonParams(toon.profile, style.Shading)
	frame.toonState = [4]float32{
		float32(2.414 * math.Tan(opts.camera.lens()/2)), 1, viewerFlag(toon.textures.faceLightMap.P != nil), 1,
	}
	if !style.SelfShadow {
		return false
	}
	if toon.profile == efmiProfile {
		return true
	}

	// The shadow camera fits the bounding sphere of the model's box, as the React viewer's
	// fitKeyLightShadowToObject does, and sits two radii towards the light.
	center := opts.minimum.add(opts.maximum).scale(0.5)
	radius := opts.maximum.sub(opts.minimum).length() * 0.5 * 1.2
	if radius <= 0 || math.IsNaN(radius) || math.IsInf(radius, 0) {
		radius = 1
	}
	up := vec3{0, 1, 0}
	if math.Abs(light[1]) > 0.999 {
		up = vec3{0, 0, 1}
	}
	lightView := lookAt(center.add(light.scale(2*radius)), center, up)
	frame.shadowViewProj = orthographic(radius, radius*0.1, radius*4).mul(lightView).float32s()
	frame.toonShadow = [4]float32{1, -0.0005, float32(radius * 0.003), float32(opts.shadowMapSize)}
	return true
}

func viewerFlag(on bool) float32 {
	if on {
		return 1
	}
	return 0
}

func (r *viewerRenderer) drawScene(
	ctx d3d.Context,
	rtv d3d.RenderTargetView,
	f fairy.SurfaceFrame,
	scene *viewerScene,
	opts viewerDrawOptions,
	targets *viewerTargets,
) error {
	cam := opts.camera
	pixelScale := opts.pixelScale
	if pixelScale <= 0 {
		pixelScale = 1
	}
	aspect := opts.aspect
	if aspect <= 0 {
		aspect = float64(f.Width) / float64(max(f.Height, 1))
	}
	eye := cam.eye()
	view, proj := cam.view(), opts.projection(aspect)

	frame := viewerFrameConstants{
		viewProj: proj.mul(view).float32s(),
		world:    opts.world.float32s(),
		eye:      [4]float32{float32(eye[0]), float32(eye[1]), float32(eye[2]), 1},
		surface:  [4]float32{float32(opts.metalness), float32(opts.roughness)},
		view:     view.float32s(),
		proj:     proj.float32s(),
		viewport: [4]float32{
			float32(f.Width) / pixelScale,
			float32(f.Height) / pixelScale,
			float32(f.Width),
			float32(f.Height),
		},
	}
	if opts.preview {
		frame.surface[2] = 1
	}
	if opts.showFloor {
		// A character over ten units tall is likely in centimetres. Use the upright rest bounds
		// since even models from the same game can use different units.
		frame.surface[3] = 1
		if scene.maximum[1]-scene.minimum[1] > 10 {
			frame.surface[3] = 100
		}
	}
	lights := viewerLighting(opts.environment)
	direction := func(position vec3, intensity float64) [4]float32 {
		d := position.normalize()
		return [4]float32{float32(d[0]), float32(d[1]), float32(d[2]), float32(intensity)}
	}
	frame.keyLight = direction(vec3{6, 8, 10}, lights.key)
	frame.fillLight = direction(vec3{-6, 4, -8}, lights.fill)
	ground := [3]float64{srgbToLinear(0xb9 / 255.0), srgbToLinear(0xbe / 255.0), srgbToLinear(0xc7 / 255.0)}
	for i := range 3 {
		frame.skyLight[i] = float32(lights.hemisphere)
		frame.groundLight[i] = float32(ground[i] * lights.hemisphere)
	}
	var tone float32
	switch opts.toneMapping {
	case viewerToneACES:
		tone = 1
	case viewerToneNone:
		tone = 2
	}
	frame.shading = [4]float32{float32(lights.ambient), 1, float32(opts.exposure), tone}
	sh := viewerEnvironmentSH()
	switch opts.environment {
	case viewerEnvironmentNone:
		frame.shading[1] = 0
	case viewerEnvironmentSoft:
		for i, c := range sh[1] {
			frame.envSH[i][0] = float32(c)
		}
	default:
		for i, c := range sh[0] {
			frame.envSH[i][0] = float32(c)
		}
	}
	for i, bands := range viewerPMREMBands() {
		frame.envLevels[i] = [4]float32{float32(bands[0]), float32(bands[1]), float32(bands[2])}
	}
	if opts.shadowMapSize == 0 {
		opts.shadowMapSize = viewerShadowMapSize
	}
	shadowed := opts.toon != nil && toonFrame(&frame, opts.toon, opts)
	efmi := opts.toon != nil && opts.toon.profile == efmiProfile
	if efmi {
		opts.toon.efmi.frame(&frame, scene, opts)
	}

	gpu := scene.gpu
	for i, mesh := range scene.meshes {
		if i >= len(gpu.meshes) {
			break
		}
		if err := r.uploadGeometry(ctx, f.GPU().Device, mesh, &gpu.meshes[i]); err != nil {
			return err
		}
	}

	ctx.IASetInputLayout(r.layout)
	ctx.IASetPrimitiveTopology(d3d.PRIMITIVE_TOPOLOGY_TRIANGLELIST)
	ctx.VSSetConstantBuffers(0, r.frameCB, r.meshCB)
	ctx.PSSetConstantBuffers(0, r.frameCB, r.meshCB)
	ctx.PSSetConstantBuffers(3, r.characterCB)
	// Without its buffers the motion leaves the meshes unposed; the viewer turns it off once the draw returns.
	var skin *viewerSkinGPU
	if opts.skin != nil {
		if skin = opts.skin.skinGPU(ctx, f.GPU().Device, f.Generation); skin != nil {
			ctx.VSSetShaderResources(15, skin.bonesView)
		}
	}
	var skinMotion *viewerMotion
	if skin != nil {
		skinMotion = opts.skin
	}
	originals := scene.original.draws(f.GPU().Device, skinMotion, f.Generation)
	if skinMotion != nil && opts.showProps {
		originals = append(originals, skinMotion.props.draws(f.GPU().Device, skinMotion, f.Generation)...)
	}
	for i := range originals {
		if err := r.uploadGeometry(ctx, f.GPU().Device, originals[i].mesh, &originals[i].gpu); err != nil {
			return err
		}
	}
	var efmiGeometry []originalDraw
	if efmi && (shadowed || frame.efmiLight[3] > 0) {
		efmiGeometry = efmiDepthGeometry(scene, skin, originals)
		if shadowed {
			frame.toonShadow[0] = 0
			shadowed = fitEFMIShadow(&frame, efmiGeometry, opts)
		}
	}
	if err := d3d.WriteData(ctx, r.frameCB, []viewerFrameConstants{frame}); err != nil {
		return err
	}
	ctx.PSSetSamplers(0, r.sampler, r.clamp, r.compare)
	selection, atlas := scene.activeAhaExpression()
	if shadowed && efmi {
		if err := r.drawEFMIShadow(ctx, f.GPU().Device, scene, efmiGeometry, opts, skin, &frame); err != nil {
			return err
		}
	} else if shadowed {
		if err := r.drawShadowMap(ctx, f.GPU().Device, scene, opts, skin, originals, &frame, selection); err != nil {
			return err
		}
	} else if r.shadowSRV.P != nil {
		r.releaseShadow()
	}

	ctx.PSSetShaderResources(17, d3d.ShaderResourceView{})
	hasRimDepth := efmi && frame.efmiLight[3] > 0 && slices.ContainsFunc(efmiGeometry, func(draw originalDraw) bool {
		return draw.mesh.toonHair
	})
	if hasRimDepth {
		if err := targets.efmiDepth.ensure(f.GPU().Device, targets.width, targets.height); err != nil {
			return err
		}
		if err := r.drawEFMIDepth(
			ctx,
			scene,
			efmiGeometry,
			opts,
			false,
			targets.efmiDepth.dsv,
			uint32(f.Width),
			uint32(f.Height),
		); err != nil {
			return err
		}
	}
	ctx.OMSetRenderTargets([]d3d.RenderTargetView{rtv}, targets.dsv)
	if hasRimDepth {
		ctx.PSSetShaderResources(17, targets.efmiDepth.srv)
	}
	viewport := d3d.Viewport{Width: float32(f.Width), Height: float32(f.Height), MaxDepth: 1}
	ctx.RSSetViewports(viewport)
	ctx.VSSetSamplers(0, r.sampler)
	ctx.PSSetShaderResources(3, r.dfg)
	if opts.toon != nil {
		textures := opts.toon.textures
		shadow := d3d.ShaderResourceView{}
		if shadowed {
			shadow = r.shadowSRV
		}
		ctx.PSSetShaderResources(6,
			cmpView(textures.metalMap, r.toonMaps[2]),
			cmpView(textures.faceLightMap, r.toonMaps[3]),
			cmpView(textures.faceShadow, r.toonMaps[4]),
			shadow,
		)
	}

	if atlas.P != nil {
		ctx.PSSetShaderResources(18, atlas)
		defer ctx.PSSetShaderResources(18, d3d.ShaderResourceView{})
	}

	if err := r.drawMaterials(ctx, scene, opts, skin, originals, selection); err != nil {
		return err
	}
	if opts.materialPass != viewerSolid && skinMotion != nil && opts.showEffects {
		if err := r.drawEffects(f.GPU().Device, ctx, opts, rtv, targets, viewport); err != nil {
			return err
		}
	}
	if efmi && opts.materialPass != viewerBlended {
		if err := r.drawEFMIOverlays(ctx, scene, opts, skin, originals); err != nil {
			return err
		}
	}
	if opts.overlay != nil {
		if err := r.drawOverlay(ctx, f.GPU().Device, rtv, opts.overlay, f.Time.Seconds()); err != nil {
			return err
		}
	}
	if opts.ring != nil {
		return r.drawRing(ctx, rtv, *opts.ring)
	}
	return nil
}

type viewerMeshDraw struct {
	mesh     *viewerMesh
	buffers  viewerMeshGPU
	material viewerMeshMaterial
	blend    d3d.ShaderResourceView
}

type viewerMaterialPass uint8

const (
	viewerAllMaterials viewerMaterialPass = iota
	viewerSolid
	viewerBlended
)

func (r *viewerRenderer) drawMaterials(
	ctx d3d.Context,
	scene *viewerScene,
	opts viewerDrawOptions,
	skin *viewerSkinGPU,
	originals []originalDraw,
	selection ahaSelection,
) error {
	efmi := opts.toon != nil && opts.toon.profile == efmiProfile
	gpu := scene.gpu
	texture := scene.texture
	if opts.showProps {
		texture = func(key string) (viewerTextureGPU, bool) {
			if tex, ok := opts.skin.props.textures[key]; ok {
				return tex, true
			}
			return scene.texture(key)
		}
	}
	prepare := func(
		mesh *viewerMesh,
		state modelviewer.ViewerMeshState,
		buffers viewerMeshGPU,
		blend d3d.ShaderResourceView,
		anchor int32,
		surface *efmiSurface,
	) {
		if mesh.overlayShadow || selection.hidesEyeLayer(mesh.info.AhaHead) {
			return
		}
		specular := mesh.info.AhaHead == modelviewer.AhaEyeSpecular
		if specular {
			state.TexKey = scene.ahaSpecularKey(state.TexKey)
			if _, ok := scene.texture(state.TexKey); !ok {
				return
			}
		}
		material := meshMaterial(mesh, state, texture, opts)
		constants := &material.constants
		if specular {
			constants.eyeSpecular = 1
			constants.flags &^= viewerFlagMultiply
			constants.flags |= viewerFlagTranslucent
		}
		if efmi {
			if surface != nil {
				material.character = &surface.values
				constants.characterUse = surface.use
				constants.flags &^= viewerFlagHair | viewerFlagEye
				constants.flags |= surface.flags
				if surface.noRamp && state.RampMapKey == "" {
					constants.flags &^= viewerFlagRampMap
				}
				if lut, ok := texture(surface.shadowLUT); ok {
					material.efmiShadowLUT = lut.view
					constants.characterUse |= efmiShadowLUT
				}
				if matcap, ok := texture(surface.eyeMatCap); ok {
					material.efmiEyeMatCap = matcap.view
					constants.characterUse |= efmiEyeMatCap
				}
			}
			if mask := r.efmiCutout(mesh, constants); mask.P != nil {
				material.views[2] = mask
			}
		}
		if blend.P != nil {
			constants.flags |= viewerFlagSkinned
			if constants.flags&viewerFlagFace != 0 {
				forward := opts.skin.turnBy(anchor, mesh.faceForward)
				if efmi {
					right := opts.skin.turnBy(anchor, vec3{
						float64(constants.efmiFaceRight[0]),
						float64(constants.efmiFaceRight[1]),
						float64(constants.efmiFaceRight[2]),
					})
					constants.efmiFaceRight = efmiVector(right, 0)
					forward = opts.skin.turnBy(anchor, vec3{
						float64(constants.faceForward[0]),
						float64(constants.faceForward[1]),
						float64(constants.faceForward[2]),
					})
				}
				constants.faceForward = efmiVector(forward, float64(constants.faceForward[3]))
			}
		}
		constants.morphWeight = morphWeight(mesh, buffers, opts.morph)
		constants.recordMorph = mesh.recordMorph
		draw := viewerMeshDraw{mesh: mesh, buffers: buffers, material: material, blend: blend}
		if constants.flags&(viewerFlagCoverage|viewerFlagMultiply|viewerFlagTranslucent) != 0 {
			r.blendedDraws = append(r.blendedDraws, draw)
		} else {
			r.opaqueDraws = append(r.opaqueDraws, draw)
		}
	}
	for i, mesh := range scene.meshes {
		if !mesh.drawn() || i >= len(gpu.meshes) || gpu.meshes[i].indexCount == 0 {
			continue
		}
		blend, _ := skin.blend(i, mesh.vertexCount)
		state := scene.original.fillState(i, mesh.state, gpu)
		var surface *efmiSurface
		if scene.original != nil {
			surface = scene.original.efmiSurfaces[i]
		}
		prepare(mesh, state, gpu.meshes[i], blend, opts.skin.anchor(i), surface)
	}
	for _, part := range originals {
		prepare(part.mesh, part.state, part.gpu, part.blend, part.anchor, part.mesh.efmiSurface)
	}
	defer func() {
		clear(r.opaqueDraws)
		clear(r.blendedDraws)
		r.opaqueDraws, r.blendedDraws = r.opaqueDraws[:0], r.blendedDraws[:0]
	}()

	states := &r.viewerRasterizers
	if opts.mirrorX {
		states = &r.mirrored
	}
	raster := states.culled
	if opts.doubleSided {
		raster = states.raster
	}
	// Coverage cards overlap in no fixed order and blend over the opaque meshes and their outlines.
	var written *characterMaterial
	passes := [...]string{"opaque", "outline", "blended"}
	active := passes[:]
	switch opts.materialPass {
	case viewerAllMaterials:
	case viewerSolid:
		active = active[:2]
	case viewerBlended:
		active = active[2:]
	}
	for _, pass := range active {
		draws := r.opaqueDraws
		switch pass {
		case "opaque":
			ctx.OMSetDepthStencilState(r.depthOn, 0)
			ctx.OMSetBlendState(d3d.BlendState{}, [4]float32{}, 0xffffffff)
			ctx.VSSetShader(r.vs)
			ctx.RSSetState(raster)
		case "outline":
			if opts.toon == nil || !opts.toon.style.Outlines {
				continue
			}
			ctx.OMSetDepthStencilState(r.depthOn, 0)
			ctx.VSSetShader(r.outlineVS)
			ctx.PSSetShader(r.outlinePS)
			ctx.RSSetState(states.frontCulled)
		case "blended":
			draws = r.blendedDraws
			ctx.OMSetDepthStencilState(r.depthRead, 0)
			ctx.OMSetBlendState(r.blend, [4]float32{}, 0xffffffff)
			// Test against solid geometry, then composite translucent materials over the grid.
			if opts.showFloor && opts.materialPass == viewerAllMaterials {
				ctx.RSSetState(r.raster)
				ctx.IASetInputLayout(d3d.InputLayout{})
				ctx.VSSetShader(r.floorVS)
				ctx.PSSetShader(r.floorPS)
				ctx.Draw(6, 0)
				ctx.IASetInputLayout(r.layout)
			}
			ctx.VSSetShader(r.vs)
			ctx.PSSetShader(r.ps)
			ctx.RSSetState(raster)
		}
		var shader d3d.PixelShader
		for i := range draws {
			draw := &draws[i]
			material := &draw.material
			constants := material.constants
			switch pass {
			case "opaque":
				pixel := r.psOpaque
				if constants.flags&viewerFlagCutout != 0 {
					pixel = r.ps
				}
				if pixel != shader {
					ctx.PSSetShader(pixel)
					shader = pixel
				}
				if efmi {
					ctx.OMSetDepthStencilState(r.efmiDepthStencil, efmiStencil(draw.mesh))
				}
			case "outline":
				if efmi && draw.mesh.toonEye {
					continue
				}
			case "blended":
				if constants.flags&viewerFlagMultiply != 0 {
					ctx.OMSetBlendState(r.multiply, [4]float32{}, 0xffffffff)
				} else {
					ctx.OMSetBlendState(r.blend, [4]float32{}, 0xffffffff)
				}
			}
			if draw.blend.P != nil {
				ctx.VSSetShaderResources(14, draw.blend)
			}
			if err := d3d.WriteData(ctx, r.meshCB, []viewerMeshConstants{constants}); err != nil {
				return err
			}
			if material.character != nil && material.character != written {
				if err := d3d.WriteData(ctx, r.characterCB, []characterMaterial{*material.character}); err != nil {
					return err
				}
				written = material.character
			}
			switch {
			case pass == "outline":
				ctx.PSSetShaderResources(0, material.views[0])
				ctx.PSSetShaderResources(2, material.views[2])
				if efmi {
					ctx.PSSetShaderResources(26, material.efmiShadowLUT)
					ctx.PSSetShaderResources(5, cmpView(material.views[4], r.toonMaps[1]))
					ctx.VSSetShaderResources(13, cmpView(material.outlineMask, r.toonMaps[3]))
				} else {
					ctx.PSSetShaderResources(4, cmpView(material.views[3], r.toonMaps[0]))
				}
			case opts.toon != nil:
				ctx.PSSetShaderResources(0, material.views[:3]...)
				ctx.PSSetShaderResources(4, cmpView(material.views[3], r.toonMaps[0]),
					cmpView(material.views[4], r.toonMaps[1]))
				white := r.toonMaps[3]
				ctx.PSSetShaderResources(10, cmpView(material.views[5], white), cmpView(material.views[6], white),
					cmpView(material.views[7], white))
				if efmi {
					ctx.PSSetShaderResources(26, material.efmiShadowLUT, material.efmiEyeMatCap)
					ctx.PSSetShaderResources(16, material.efmiSDF)
				}
			default:
				ctx.PSSetShaderResources(0, material.views[:3]...)
				ctx.PSSetShaderResources(4, material.views[3])
				ctx.PSSetShaderResources(10, material.views[5])
			}
			if pass != "outline" && constants.matCaps != ([modelviewer.MatCapLayers][4]float32{}) {
				ctx.PSSetShaderResources(19, material.matCapViews[:]...)
			}
			if err := r.drawMeshWithExpression(ctx, draw.buffers, &constants, selection, pass == "opaque"); err != nil {
				return err
			}
		}
		if pass == "blended" {
			ctx.OMSetBlendState(r.blend, [4]float32{}, 0xffffffff)
		}
	}
	return nil
}

// uploadGeometry brings the mesh's buffers up to date with its current and next geometry.
func (r *viewerRenderer) uploadGeometry(
	ctx d3d.Context,
	dev d3d.Device,
	mesh *viewerMesh,
	buffers *viewerMeshGPU,
) error {
	if buffers.indexCount == 0 || buffers.static {
		return nil
	}
	if mesh.swapped {
		mesh.swapped = false
		if buffers.next.P != nil {
			buffers.vertices, buffers.next = buffers.next, buffers.vertices
		} else {
			mesh.dirty, mesh.nextDirty = mesh.current != nil, mesh.next != nil
		}
		r.shadowDrawn = false
		mesh.geometryVersion++
	}
	var size int
	if mesh.dirty || mesh.nextDirty {
		size = int(buffers.vertices.Desc().ByteWidth) / 4
	}
	if mesh.dirty && len(mesh.current) == size {
		d3d.UpdateData(ctx, buffers.vertices, mesh.current)
		mesh.dirty, r.shadowDrawn = false, false
		mesh.geometryVersion++
	}
	buffers.useNextExtra = mesh.nextExtra != nil
	if mesh.nextDirty && len(mesh.next) == size {
		if mesh.nextExtra != nil {
			if buffers.nextExtra.P == nil {
				next, err := d3d.CreateBufferData(dev, d3d.BIND_VERTEX_BUFFER, d3d.USAGE_DEFAULT, mesh.nextExtra)
				if err != nil {
					return fmt.Errorf("create model viewer next tangent buffer: %w", err)
				}
				buffers.nextExtra = next
			} else {
				d3d.UpdateData(ctx, buffers.nextExtra, mesh.nextExtra)
			}
		}
		if buffers.next.P == nil {
			next, err := d3d.CreateBufferData(dev, d3d.BIND_VERTEX_BUFFER, d3d.USAGE_DEFAULT, mesh.next)
			if err != nil {
				return fmt.Errorf("create model viewer next frame buffer: %w", err)
			}
			buffers.next = next
		} else {
			d3d.UpdateData(ctx, buffers.next, mesh.next)
		}
		mesh.nextDirty, r.shadowDrawn = false, false
		mesh.geometryVersion++
	}
	if mesh.extraDirty && len(mesh.extra) == int(buffers.extra.Desc().ByteWidth) {
		d3d.UpdateData(ctx, buffers.extra, mesh.extra)
		mesh.extraDirty, r.shadowDrawn = false, false
		mesh.geometryVersion++
	}
	return nil
}

// morphWeight is the share of its next frame's geometry the mesh draws with: weight once that geometry is on the
// GPU, and 0 without one.
func morphWeight(mesh *viewerMesh, buffers viewerMeshGPU, weight float32) float32 {
	if mesh.next == nil || mesh.nextDirty || buffers.next.P == nil {
		return 0
	}
	return weight
}

// drawRing draws the ring as a line loop over everything, as three.js draws a LineLoop without depth test.
func (r *viewerRenderer) drawRing(ctx d3d.Context, rtv d3d.RenderTargetView, ring viewerRing) error {
	normal := ring.normal.normalize()
	if normal.length() == 0 {
		normal = vec3{0, 0, 1}
	}
	helper := vec3{0, 1, 0}
	if math.Abs(normal[1]) > 0.9 {
		helper = vec3{1, 0, 0}
	}
	u := helper.cross(normal).normalize().scale(ring.radius)
	v := normal.cross(u.normalize()).scale(ring.radius)
	four := func(a vec3) [4]float32 { return [4]float32{float32(a[0]), float32(a[1]), float32(a[2]), 0} }
	if err := d3d.WriteData(ctx, r.ringCB, []viewerRingConstants{{
		center: four(ring.center), u: four(u), v: four(v), color: ring.color,
	}}); err != nil {
		return err
	}
	ctx.OMSetRenderTargets([]d3d.RenderTargetView{rtv}, d3d.DepthStencilView{})
	ctx.OMSetBlendState(r.blend, [4]float32{}, 0xffffffff)
	ctx.RSSetState(r.raster)
	ctx.IASetInputLayout(d3d.InputLayout{})
	ctx.IASetPrimitiveTopology(d3d.PRIMITIVE_TOPOLOGY_LINESTRIP)
	ctx.VSSetConstantBuffers(2, r.ringCB)
	ctx.PSSetConstantBuffers(2, r.ringCB)
	ctx.VSSetShader(r.ringVS)
	ctx.PSSetShader(r.ringPS)
	ctx.Draw(viewerRingSegments+1, 0)
	return nil
}

// drawShadowMap renders the depth of the meshes that cast shadows into the key light's map, unless the map already
// holds them as frame's light sees them.
func (r *viewerRenderer) drawShadowMap(
	ctx d3d.Context,
	dev d3d.Device,
	scene *viewerScene,
	opts viewerDrawOptions,
	skin *viewerSkinGPU,
	originals []originalDraw,
	frame *viewerFrameConstants,
	selection ahaSelection,
) error {
	if err := r.shadowTargets(dev, opts.shadowMapSize); err != nil {
		return err
	}
	gpu := scene.gpu
	casters, buffers := r.casterScratch[:0], r.bufferScratch[:0]
	for i, mesh := range scene.meshes {
		if !mesh.drawn() || i >= len(gpu.meshes) || gpu.meshes[i].indexCount == 0 {
			continue
		}
		// Coverage cards are flat ink decals that block no light, and neither do eye shadows.
		if texture, ok := scene.texture(mesh.state.TexKey); (ok && texture.flags&viewerFlagCoverage != 0) ||
			mesh.eyeShadow || mesh.info.AhaHead == modelviewer.AhaEyeSpecular {
			continue
		}
		casters = append(casters, viewerShadowCaster{i, mesh.state.OffsetY})
		buffers = append(buffers, gpu.meshes[i].vertices)
	}
	for _, part := range originals {
		if part.mesh.layer == nil && part.mesh.info.AhaHead != modelviewer.AhaEyeSpecular {
			buffers = append(buffers, part.gpu.vertices)
		}
	}
	key := viewerShadowKey{
		gpu: gpu, viewProj: frame.shadowViewProj, world: frame.world, doubleSided: opts.doubleSided,
		morph: opts.morph, ahaRegions: [2]bool{selection[0] != 0, selection[1] != 0},
	}
	if skin != nil {
		key.posed = skin.posed
	}
	if r.shadowDrawn && key == r.shadowKey && slices.Equal(casters, r.shadowCasters) &&
		slices.Equal(buffers, r.shadowBuffers) {
		r.casterScratch, r.bufferScratch = casters, buffers
		return nil
	}
	r.casterScratch, r.bufferScratch = r.shadowCasters, r.shadowBuffers
	r.shadowKey, r.shadowCasters, r.shadowBuffers, r.shadowDrawn = key, casters, buffers, false
	r.efmiShadow.valid = false

	ctx.PSSetShaderResources(9, d3d.ShaderResourceView{})
	ctx.OMSetRenderTargets(nil, r.shadowDSV)
	ctx.ClearDepthStencilView(r.shadowDSV, d3d.CLEAR_DEPTH, 1, 0)
	size := float32(opts.shadowMapSize)
	ctx.RSSetViewports(d3d.Viewport{Width: size, Height: size, MaxDepth: 1})
	ctx.OMSetDepthStencilState(r.depthOn, 0)
	ctx.OMSetBlendState(d3d.BlendState{}, [4]float32{}, 0xffffffff)
	// three.js renders the shadows of single-sided materials from their back faces.
	if opts.doubleSided {
		ctx.RSSetState(r.raster)
	} else {
		ctx.RSSetState(r.frontCulled)
	}
	ctx.VSSetShader(r.shadowVS)
	ctx.PSSetShader(d3d.PixelShader{})
	written := false
	var constants viewerMeshConstants
	bind := func(flags uint32, morph, offsetY float32) error {
		if written && flags == constants.flags && morph == constants.morphWeight && offsetY == constants.offsetY {
			return nil
		}
		constants.flags, constants.morphWeight, constants.offsetY = flags, morph, offsetY
		written = true
		return d3d.WriteData(ctx, r.meshCB, []viewerMeshConstants{constants})
	}
	for _, caster := range casters {
		i := caster.index
		var flags uint32
		if blend, ok := skin.blend(i, scene.meshes[i].vertexCount); ok {
			flags = viewerFlagSkinned
			ctx.VSSetShaderResources(14, blend)
		}
		morph := morphWeight(scene.meshes[i], gpu.meshes[i], opts.morph)
		if err := bind(flags, morph, caster.offsetY); err != nil {
			return err
		}
		if err := r.drawMeshWithExpression(ctx, gpu.meshes[i], nil, selection, true); err != nil {
			return err
		}
	}
	for _, part := range originals {
		if part.mesh.layer != nil || part.mesh.info.AhaHead == modelviewer.AhaEyeSpecular {
			continue
		}
		var flags uint32
		if part.skinned {
			flags = viewerFlagSkinned
			ctx.VSSetShaderResources(14, part.blend)
		}
		if err := bind(flags, 0, part.state.OffsetY); err != nil {
			return err
		}
		if err := r.drawMeshWithExpression(ctx, part.gpu, nil, selection, true); err != nil {
			return err
		}
	}
	r.shadowDrawn = true
	return nil
}

func (r *viewerRenderer) bindMesh(ctx d3d.Context, buffers viewerMeshGPU) {
	next := buffers.next
	if next.P == nil {
		next = buffers.vertices
	}
	nextExtra := buffers.extra
	if buffers.useNextExtra {
		nextExtra = buffers.nextExtra
	}
	r.vertexBuffers = [5]d3d.Buffer{buffers.vertices, buffers.uvs, buffers.extra, next, nextExtra}
	r.vertexStrides = [5]uint32{24, 16, viewerVertexExtraStride, 24, viewerVertexExtraStride}
	ctx.IASetVertexBuffers(0, r.vertexBuffers[:], r.vertexStrides[:], r.vertexOffsets[:])
	ctx.IASetIndexBuffer(buffers.indices, d3d.FORMAT_R32_UINT, 0)
}

func (r *viewerRenderer) drawMesh(ctx d3d.Context, buffers viewerMeshGPU) {
	r.bindMesh(ctx, buffers)
	if count := buffers.baseIndexCount(); count != 0 {
		ctx.DrawIndexed(count, 0, 0)
	}
}

func cmpView(view, fallback d3d.ShaderResourceView) d3d.ShaderResourceView {
	if view.P != nil {
		return view
	}
	return fallback
}

// derivativeTangentProfiles are the material profiles whose normal maps may use a tangent frame derived in the
// shader when the mesh has no usable vertex tangents.
var derivativeTangentProfiles = []string{"efmi", "wwmi", "wuwa:rabbitfx"}

// viewerMeshMaterial is what one mesh draws with: its constants and the views of t0-t2, then its light map and
// toon ramp (t4, t5), then its material map, normal map read as data and highlight map (t10-t12).
type viewerMeshMaterial struct {
	constants viewerMeshConstants
	// character is the stock material characterUse applies, or nil.
	character *characterMaterial
	views     [8]d3d.ShaderResourceView
	// outlineMask is EFMI's outline width mask, read by the hull's vertex shader.
	outlineMask                  d3d.ShaderResourceView
	efmiSDF                      d3d.ShaderResourceView
	efmiShadowLUT, efmiEyeMatCap d3d.ShaderResourceView
	matCapViews                  [modelviewer.MatCapLayers * 2]d3d.ShaderResourceView
}

// meshMaterial picks the textures and shader flags state selects for mesh, looking them up with textures.
func meshMaterial(
	mesh *viewerMesh,
	state modelviewer.ViewerMeshState,
	textures func(string) (viewerTextureGPU, bool),
	opts viewerDrawOptions,
) viewerMeshMaterial {
	m := viewerMeshMaterial{constants: viewerMeshConstants{tint: [4]float32{1, 1, 1, 1}}}
	c := &m.constants
	c.offsetY = state.OffsetY
	diffuse, hasDiffuse := textures(state.TexKey)
	if hasDiffuse && state.TexKey != "" {
		m.views[0] = diffuse.view
		c.flags |= viewerFlagDiffuse | diffuse.flags
	} else {
		hasDiffuse = false
		if opts.untextured != nil {
			c.tint = [4]float32{opts.untextured[0], opts.untextured[1], opts.untextured[2], 1}
		} else if opts.toon != nil && opts.toon.profile == efmiProfile {
			c.tint = [4]float32{0.18, 0.18, 0.18, 1}
		}
	}
	// A normal map needs a frame: the mesh's tangents, or one derived in the shader for profiles that allow it.
	usable := mesh.tangentUsable || slices.Contains(derivativeTangentProfiles, opts.profile)
	if texture, ok := textures(state.NormalMapKey); ok && opts.normalMaps && usable &&
		state.NormalMapKey != "" && !mesh.normalMapUnused {
		m.views[1] = texture.view
		c.flags |= viewerFlagNormalMap
		c.normalMode = texture.normalMode
		if mesh.tangentUsable {
			c.flags |= viewerFlagVertexTangent
		}
	}
	if texture, ok := textures(state.CutoutMapKey); ok && state.CutoutMapKey != "" {
		m.views[2] = texture.view
		c.flags |= viewerFlagCutout
	}
	if mesh.eyeShadow {
		c.flags |= viewerFlagMultiply
		c.tint = [4]float32{starRailEyeShadowColor[0], starRailEyeShadowColor[1], starRailEyeShadowColor[2], 1}
	}
	if layer := mesh.layer; layer != nil {
		c.flags |= viewerFlagTranslucent
		c.tint = [4]float32{layer.Tint[0], layer.Tint[1], layer.Tint[2], layer.Opacity}
	}
	if overlay := mesh.overlay; overlay != nil {
		c.flags &^= viewerFlagMultiply | viewerFlagTranslucent
		c.tint = [4]float32{overlay.tint[0], overlay.tint[1], overlay.tint[2], 1}
		if overlay.colors {
			c.flags |= viewerFlagOverlayColor
		}
	}
	lookup := func(key string) (viewerTextureGPU, bool) {
		texture, ok := textures(key)
		return texture, ok && key != ""
	}
	for index, layer := range state.MatCaps {
		texture, ok := lookup(layer.TextureKey)
		if !ok || layer.Opacity <= 0 {
			continue
		}
		m.matCapViews[index*2] = texture.view
		c.matCaps[index] = [4]float32{layer.Blend, layer.Opacity, layer.Strength, layer.MaskOpacity}
		if texture.format == "" || strings.HasSuffix(texture.format, "-srgb") {
			c.matCapSRGB |= 1 << index
		}
		if mask, ok := lookup(layer.MaskKey); ok {
			m.matCapViews[index*2+1] = mask.view
			c.matCapMasks |= 1 << index
		}
	}
	if opts.toon == nil {
		// Without toon shading ZZMI's packed maps drive the standard material: green of the light map is
		// metalness and green of the material map smoothness.
		if opts.profile == zzmiProfile {
			if texture, ok := lookup(state.LightMapKey); ok {
				m.views[3] = texture.view
				c.flags |= viewerFlagLightMap
			}
			if texture, ok := lookup(state.MaterialMapKey); ok {
				m.views[5] = texture.view
				c.flags |= viewerFlagMaterialMap
			}
		}
		return m
	}

	profile := opts.toon.profile
	mode := viewerToonProfiles[profile].mode
	for _, flag := range []struct {
		on   bool
		flag uint32
	}{
		{mesh.hasColors, viewerFlagVertexColor},
		{mesh.hasUV1, viewerFlagUV1},
		{mesh.toonHair, viewerFlagHair},
		{mesh.toonEye, viewerFlagEye},
	} {
		if flag.on {
			c.flags |= flag.flag
		}
	}

	light, hasLight := lookup(state.LightMapKey)
	// One- and two-channel light maps have no material ID or specular mask.
	packed := hasLight && !strings.HasPrefix(light.format, "bc4-") && !strings.HasPrefix(light.format, "bc5-")
	switch mode {
	case toonModeWWMI:
		if ramp, ok := lookup(state.RampMapKey); ok {
			m.views[4] = ramp.view
			c.flags |= viewerFlagRampMap
		}
		if hasLight {
			m.views[3] = light.view
			c.flags |= viewerFlagLightMap
			if light.flags&viewerFlagMapBC4 != 0 {
				c.flags |= viewerFlagLightBC4
			}
			if light.flags&viewerFlagMapSigned != 0 {
				c.flags |= viewerFlagLightSigned
			}
			if packed && !strings.HasPrefix(light.format, "bc6h-") {
				c.flags |= viewerFlagPackedMask
			}
		}
	case toonModeEFMI:
		if hasLight && light.outlineMask {
			m.outlineMask = light.view
			c.flags |= viewerFlagOutlineMask
		} else if packed {
			m.views[3] = light.view
			c.flags |= viewerFlagLightMap
		}
	default:
		if packed {
			m.views[3] = light.view
			c.flags |= viewerFlagLightMap
		}
	}

	surface := opts.toon.materials.forMesh(mesh)
	if surface.values != nil && opts.toon.characterUse != 0 {
		m.character = surface.values
		c.characterUse = opts.toon.characterUse
		c.characterScale = opts.toon.characterScale
	}

	face := mesh.toonFace
	if mode == toonModeEFMI {
		face = opts.toon.style.FlatFace && (mesh.efmiFace || state.FaceSDFMapKey != "") && !mesh.toonEye
		if face || mesh.efmiSkin {
			c.flags |= viewerFlagEFMISkin
		}
	}
	if face {
		c.flags |= viewerFlagFace
		c.faceForward = [4]float32{
			float32(mesh.faceForward[0]),
			float32(mesh.faceForward[1]),
			float32(mesh.faceForward[2]),
			3,
		}
		if mode == toonModeEFMI {
			forward, right := mesh.efmiFaceAxes()
			c.faceForward, c.efmiFaceRight = efmiVector(forward, 0), efmiVector(right, 0)
		}
		if opts.toon.textures.faceRowSet {
			c.faceForward[3] = float32(opts.toon.textures.faceRow)
		}
	}
	// BC1 and opaque images carry no emission mask; their alpha would light everything. Star Rail has no
	// emission.
	if profile == gimiProfile && hasDiffuse && !strings.HasPrefix(diffuse.format, "bc1-") && !face {
		c.flags |= viewerFlagEmission
	}

	switch mode {
	case toonModeGIMI:
		m.views[4] = opts.toon.textures.bodyRamp
		if mesh.toonHair {
			m.views[4] = cmpView(opts.toon.textures.hairRamp, opts.toon.textures.bodyRamp)
		} else if surface.ramp != "" && opts.toon.textures.character != nil {
			m.views[4] = cmpView(opts.toon.textures.rampByName(surface.ramp), m.views[4])
		}
	case toonModeSRMI:
		if ramp := opts.toon.textures.characterRamp(mesh); ramp.P != nil {
			m.views[4] = ramp
			c.flags |= viewerFlagRampMap
		}
	case toonModeZZMI, toonModeWWMI:
		// The material map and the normal map hold shading data, which one- and two-channel containers lack.
		data := func(key string, view int, flag uint32) {
			if texture, ok := lookup(key); ok && !strings.HasPrefix(texture.format, "bc4-") &&
				!strings.HasPrefix(texture.format, "bc5-") {
				m.views[view] = texture.view
				c.flags |= flag
				if flag == viewerFlagMaterialMap && texture.wwmiFTM {
					c.wwmiFTM = 1
				}
			}
		}
		data(state.MaterialMapKey, 5, viewerFlagMaterialMap)
		data(state.NormalMapKey, 6, viewerFlagDataMap)
		if state.Finish.Mask != "" && mode == toonModeWWMI {
			if mask, ok := lookup(state.Finish.Mask); ok && c.flags&viewerFlagMaterialMap != 0 {
				m.views[7] = mask.view
				c.finish = [4]float32{
					state.Finish.Threshold,
					state.Finish.Sheen,
					state.Finish.Coating,
					state.Finish.Fabric,
				}
			}
		}
	case toonModeEFMI:
		for _, slot := range []struct {
			key  string
			view int
			flag uint32
		}{
			{state.MaterialMapKey, 5, viewerFlagMaterialMap},
			{state.HighlightMapKey, 7, viewerFlagHighlightMap},
			{state.RampMapKey, 4, viewerFlagRampMap},
		} {
			if texture, ok := lookup(slot.key); ok {
				m.views[slot.view] = texture.view
				c.flags |= slot.flag
			}
		}
		if sdf, ok := lookup(state.FaceSDFMapKey); face && ok {
			m.efmiSDF = sdf.view
			c.flags |= viewerFlagEFMISDF
		}
		// The character's stock ramp stands in for a _DiffRampMap the mod does not bind.
		if ramp := opts.toon.textures.characterRamp(
			mesh,
		); !mesh.efmiMaterial.NoRamp && c.flags&viewerFlagRampMap == 0 &&
			ramp.P != nil {
			m.views[4] = ramp
			c.flags |= viewerFlagRampMap
		}
	}
	return m
}

func createViewerDFG(dev d3d.Device) (d3d.ShaderResourceView, error) {
	tex, err := dev.CreateTexture2D(&d3d.Texture2DDesc{
		Width: 16, Height: 16, MipLevels: 1, ArraySize: 1, Format: d3d.FORMAT_R16G16_FLOAT,
		SampleDesc: d3d.SampleDesc{Count: 1}, Usage: d3d.USAGE_IMMUTABLE, BindFlags: d3d.BIND_SHADER_RESOURCE,
	}, &d3d.SubresourceData{SysMem: unsafe.Pointer(&viewerDFGLUT[0]), Pitch: 16 * 4})
	if err != nil {
		return d3d.ShaderResourceView{}, fmt.Errorf("create model viewer DFG table: %w", err)
	}
	defer tex.Release()
	return dev.CreateShaderResourceView(tex, nil)
}
