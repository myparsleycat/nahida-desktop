package modelviewer

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"nahida.live/desktop/internal/meshfmt"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/platform"
)

const (
	modelViewerPackedObjectStride                                  = 20
	modelViewerPackedObjectStride24                                = 24
	modelViewerPackedObjectStride28                                = 28
	modelViewerPackedObjectKind     ModelViewerComputeDeformerKind = "gimi_cyclic_packed_v1"
	modelViewerPackedObjectWEpsilon                                = 0.05

	modelViewerDrawVertexMihoyo       = "mihoyo"
	modelViewerDrawVertexWWMI         = "wwmi"
	modelViewerDrawVertexPacked       = "packed"
	modelViewerDrawVertexInlineObject = "inline_object"
)

var (
	modelViewerFilenamePositionRE     = regexp.MustCompile(`(?i)position`)
	modelViewerPackedPositionAbsLimit = 1e5
)

func isModelViewerPackedObjectStride(stride int) bool {
	return stride == modelViewerPackedObjectStride || stride == modelViewerPackedObjectStride24 ||
		stride == modelViewerPackedObjectStride28
}

func modelViewerPackedObjectLayout(indexFormat string, stride int) modelViewerFmtLayout {
	return modelViewerPackedObjectLayoutAt(indexFormat, stride, 12)
}

func modelViewerPackedObjectLayoutAt(indexFormat string, stride, texcoordOffset int) modelViewerFmtLayout {
	if indexFormat == "" {
		indexFormat = "DXGI_FORMAT_R32_UINT"
	}
	if !isModelViewerPackedObjectStride(stride) {
		stride = modelViewerPackedObjectStride
	}
	return modelViewerFmtLayout{
		Stride:      stride,
		Topology:    "trianglelist",
		IndexFormat: indexFormat,
		Elements: []modelViewerFmtElement{
			{
				SemanticName:      "POSITION",
				Format:            "DXGI_FORMAT_R16G16B16A16_FLOAT",
				AlignedByteOffset: 0,
				InputSlotClass:    "per-vertex",
			},
			{
				SemanticName:      "NORMAL",
				Format:            "DXGI_FORMAT_R8G8B8A8_SINT",
				AlignedByteOffset: 8,
				InputSlotClass:    "per-vertex",
			},
			{
				SemanticName:      "TEXCOORD",
				Format:            "DXGI_FORMAT_R16G16_FLOAT",
				AlignedByteOffset: texcoordOffset,
				InputSlotClass:    "per-vertex",
			},
		},
	}
}

func modelViewerPackedObjectShaderLayout(shader string) (stride, texcoordOffset int, known bool) {
	compact := compactModelViewerShader(shader)
	switch {
	case strings.Contains(compact, "structvertexattributes{uint2position;uintnormal;uinttexcoord;uinttangent;}"):
		return modelViewerPackedObjectStride, 12, true
	case strings.Contains(compact, "structvertexattributes{uint2position;uintnormal;uinttangent;uinttexcoord;uinttexcoord1;}"):
		return modelViewerPackedObjectStride24, 16, true
	case strings.Contains(
		compact,
		"structvertexattributes{uint2position;uintnormal;uinttangent;uintcolor;uinttexcoord;uinttexcoord1;}",
	):
		return modelViewerPackedObjectStride28, 20, true
	case strings.Contains(
		compact,
		"structvertexattributes{uint2position;uintnormal;uinttangent;uintcolor;uinttexcoord0;uinttexcoord1;}",
	):
		return modelViewerPackedObjectStride28, 20, true
	default:
		return 0, 0, false
	}
}

// modelViewerInlineObjectShaderLayout recognizes unpacked GIMI object vertex
// records that keep the diffuse texcoord inside the same buffer. Stride alone
// cannot identify the layout, so only compute shaders that declare the exact
// record are trusted.
func modelViewerInlineObjectShaderLayout(shader string) (stride, texcoordOffset int, known bool) {
	compact := compactModelViewerShader(shader)
	switch {
	case strings.Contains(
		compact,
		"structvertexattributes{float3position;float3normal;uinttexcoord0;float2texcoord1;uint2tangent;}",
	):
		return 44, 24, true
	default:
		return 0, 0, false
	}
}

type modelViewerInlineObjectLayout struct {
	stride         int
	texcoordOffset int
}

func collectModelViewerInlineObjectResources(inputFiles *modFiles,
	root, shaderBaseDir string,
	sections []modINISection,
) map[string]modelViewerInlineObjectLayout {
	inline := map[string]modelViewerInlineObjectLayout{}
	reachable := collectModelViewerReachableComputeSections(sections)
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "CustomShader") ||
			!reachable[modelViewerNormalizeKey(section.Header+section.Name)] {
			continue
		}
		for _, pass := range collectModelViewerComputePasses(section) {
			shader, ok := readModelViewerComputeShader(inputFiles, root, shaderBaseDir, pass.shader)
			if !ok {
				continue
			}
			stride, texcoordOffset, known := modelViewerInlineObjectShaderLayout(shader)
			if !known {
				continue
			}
			for _, name := range []string{pass.outputName, pass.t50} {
				if key := modelViewerNormalizeKey(name); key != "" {
					inline[key] = modelViewerInlineObjectLayout{stride: stride, texcoordOffset: texcoordOffset}
				}
			}
		}
	}
	return inline
}

func isKnownModelViewerGIMICyclicPackedBoneShader(shader string) bool {
	if _, _, known := modelViewerPackedObjectShaderLayout(shader); !known {
		return false
	}
	compact := compactModelViewerShader(shader)
	required := []string{
		"structposeattributes{float4x;float4y;float4z;}",
		"structuredbuffer<vertexattributes>", "register(t50)",
		"structuredbuffer<blendattributes>", "register(t51)",
		"structuredbuffer<poseattributes>", "register(t52)",
		"f16tof32", "f32tof16",
		"frame*((int)vg_count)", "(frame+1)*((int)vg_count)",
		"dot(trans,pos)",
	}
	for _, signature := range required {
		if !strings.Contains(compact, signature) {
			return false
		}
	}
	return strings.Contains(compact, "int4indicies") || strings.Contains(compact, "int4indices")
}

func collectModelViewerPackedObjectResources(
	inputFiles *modFiles,
	root, shaderBaseDir string,
	sections []modINISection,
) map[string]int {
	packed := map[string]int{}
	reachable := collectModelViewerReachableComputeSections(sections)
	add := func(name string, texcoordOffset int) {
		if key := modelViewerNormalizeKey(name); key != "" {
			packed[key] = texcoordOffset
		}
	}
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "CustomShader") ||
			!reachable[modelViewerNormalizeKey(section.Header+section.Name)] {
			continue
		}
		for _, pass := range collectModelViewerComputePasses(section) {
			shader, ok := readModelViewerComputeShader(inputFiles, root, shaderBaseDir, pass.shader)
			if !ok {
				continue
			}
			// Dual-quaternion records move the diffuse UV with their vertex
			// layout; the generic object layout cannot tell the 24-byte and
			// 28-byte records apart by stride alone.
			if _, texcoordOffset, known := modelViewerPackedDualQuaternionLayout(shader); known {
				add(pass.outputName, texcoordOffset)
				add(pass.t50, texcoordOffset)
				continue
			}
			_, texcoordOffset, known := modelViewerPackedObjectShaderLayout(shader)
			if !known {
				continue
			}
			add(pass.outputName, texcoordOffset)
			add(pass.t50, texcoordOffset)
		}
	}
	return packed
}

func modelViewerUsePackedObjectLayout(resource modelViewerResource, data []byte, shaderPacked bool) (int, bool) {
	stride, ok := modelViewerPackedObjectStrideOf(resource.Stride, data)
	if !ok {
		return 0, false
	}
	if shaderPacked || modelViewerPositionLooksPackedObject(data, stride) {
		return stride, true
	}
	return 0, false
}

func modelViewerPackedObjectStrideOf(declared int, data []byte) (int, bool) {
	if isModelViewerPackedObjectStride(declared) {
		if len(data) < declared || len(data)%declared != 0 {
			return 0, false
		}
		return declared, true
	}
	if declared != 0 {
		return 0, false
	}
	if len(data) >= modelViewerPackedObjectStride24 && len(data)%modelViewerPackedObjectStride24 == 0 &&
		modelViewerPositionLooksPackedObject(data, modelViewerPackedObjectStride24) {
		return modelViewerPackedObjectStride24, true
	}
	if len(data) >= modelViewerPackedObjectStride && len(data)%modelViewerPackedObjectStride == 0 &&
		modelViewerPositionLooksPackedObject(data, modelViewerPackedObjectStride) {
		return modelViewerPackedObjectStride, true
	}
	if len(data) >= modelViewerPackedObjectStride28 && len(data)%modelViewerPackedObjectStride28 == 0 &&
		modelViewerPositionLooksPackedObject(data, modelViewerPackedObjectStride28) {
		return modelViewerPackedObjectStride28, true
	}
	return 0, false
}

func modelViewerPositionLooksPackedObject(data []byte, stride int) bool {
	if !isModelViewerPackedObjectStride(stride) || len(data) < stride || len(data)%stride != 0 {
		return false
	}
	vertexCount := len(data) / stride
	sampleCount := min(vertexCount, 256)
	step := max(1, vertexCount/sampleCount)
	sampled, valid := 0, 0
	requireW := stride >= modelViewerPackedObjectStride24
	for vertex := 0; vertex < vertexCount && sampled < sampleCount; vertex += step {
		offset := vertex * stride
		x := meshfmt.HalfToFloat(binary.LittleEndian.Uint16(data[offset:]))
		y := meshfmt.HalfToFloat(binary.LittleEndian.Uint16(data[offset+2:]))
		z := meshfmt.HalfToFloat(binary.LittleEndian.Uint16(data[offset+4:]))
		sampled++
		if !modelViewerPackedPositionSampleOK(x, y, z) {
			continue
		}
		if requireW {
			w := meshfmt.HalfToFloat(binary.LittleEndian.Uint16(data[offset+6:]))
			if math.IsNaN(float64(w)) || math.IsInf(float64(w), 0) ||
				math.Abs(float64(w-1)) > modelViewerPackedObjectWEpsilon {
				continue
			}
		}
		valid++
	}
	return sampled > 0 && float64(valid)/float64(sampled) >= 0.9
}

func modelViewerPackedPositionSampleOK(x, y, z float32) bool {
	for _, value := range []float32{x, y, z} {
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) ||
			math.Abs(float64(value)) > modelViewerPackedPositionAbsLimit {
			return false
		}
	}
	return true
}

func lookupModelViewerFamilyTexcoord(
	modDir string,
	position modelViewerResource,
	resources []modelViewerResource,
	cache *modelViewerBufferCache,
) (modelViewerResource, bool) {
	posCount, _, ok := modelViewerResourceVertexCount(modDir, position, 40, cache)
	if !ok || posCount == 0 {
		return modelViewerResource{}, false
	}
	if typed := cache.typedResourceName(position.Name, false); typed != nil && typed.Kind == "position" {
		for _, resource := range resources {
			other := cache.typedResourceName(resource.Name, false)
			if other == nil || other.Kind != "texcoord" ||
				modelViewerNormalizeKey(other.Key) != modelViewerNormalizeKey(typed.Key) ||
				resource.Filename == "" {
				continue
			}
			if tcCount, _, tcOK := modelViewerResourceVertexCount(
				modDir,
				resource,
				resource.Stride,
				cache,
			); tcOK &&
				tcCount == posCount {
				return resource, true
			}
		}
	}
	for _, filename := range modelViewerSiblingTexcoordFilenames(position) {
		path, err := resolveModelViewerResourcePath(modDir, modDir, filename)
		if err != nil || !platform.SameOrChildPath(modDir, path) {
			continue
		}
		size, err := cache.fileSize(path)
		if err != nil || size <= 0 || size%int64(posCount) != 0 {
			continue
		}
		stride := int(size / int64(posCount))
		if stride < 4 || stride > 64 {
			continue
		}
		return modelViewerResource{
			Name:     strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename)),
			Filename: filename,
			Stride:   stride,
		}, true
	}
	return modelViewerResource{}, false
}

func modelViewerResourceVertexCount(
	modDir string,
	resource modelViewerResource,
	defaultStride int,
	cache *modelViewerBufferCache,
) (int, int64, bool) {
	stride := resource.Stride
	if stride <= 0 {
		stride = defaultStride
	}
	if stride <= 0 || resource.Filename == "" {
		return 0, 0, false
	}
	path, err := resolveModelViewerResourcePath(modDir, modDir, resource.Filename)
	if err != nil || !platform.SameOrChildPath(modDir, path) {
		return 0, 0, false
	}
	size, err := cache.fileSize(path)
	if err != nil || size <= 0 || size%int64(stride) != 0 {
		return 0, 0, false
	}
	return int(size / int64(stride)), size, true
}

type modelViewerDrawVertexSource struct {
	kind                           string
	packedTexcoordOffset           int
	packedTexcoordDeclared         bool
	inlineTexcoordOffset           int
	ib, position, texcoord, vector modelViewerResource
	packed                         []byte
	packedStride                   int
	missingTexcoord                bool
	// positionData carries replayed stream-output positions; streamKey identifies
	// that stream for caching, because it has no buffer file of its own.
	positionData []byte
	streamKey    string
	streamFiles  map[string][32]byte
	// carrierStart is where the position rows begin in a merged vertex buffer.
	carrierStart int
}

func modelViewerInlineObjectForResource(
	inline map[string]modelViewerInlineObjectLayout,
	names ...string,
) (modelViewerInlineObjectLayout, bool) {
	for _, name := range names {
		if layout, ok := inline[modelViewerNormalizeKey(name)]; ok {
			return layout, true
		}
	}
	return modelViewerInlineObjectLayout{}, false
}

func resolveModelViewerDrawVertexSource(
	modDir, layoutName string,
	state modelViewerDirectBufferState,
	resourceMap map[string]modelViewerResource,
	resources []modelViewerResource,
	cache *modelViewerBufferCache,
	packedResources map[string]int,
	inlineResources map[string]modelViewerInlineObjectLayout,
) modelViewerDrawVertexSource {
	ib, ibOK := resourceMap[modelViewerNormalizeKey(state.ib)]
	position, posOK := resourceMap[modelViewerNormalizeKey(state.vb0)]
	if !ibOK || !posOK || ib.Filename == "" || position.Filename == "" {
		return modelViewerDrawVertexSource{}
	}
	source := modelViewerDrawVertexSource{ib: ib, position: position}
	if offset, ok := modelViewerInlineObjectForResource(inlineResources, state.vb0, position.Name); ok &&
		position.Stride == offset.stride {
		source.kind = modelViewerDrawVertexInlineObject
		source.inlineTexcoordOffset = offset.texcoordOffset
		return source
	}
	if layoutName == "wwmi" && state.vb2 != "" {
		vector, vectorOK := resourceMap[modelViewerNormalizeKey(state.vb1)]
		texcoord, tcOK := resourceMap[modelViewerNormalizeKey(state.vb2)]
		if !vectorOK || vector.Filename == "" || !tcOK || texcoord.Filename == "" {
			return source
		}
		source.kind = modelViewerDrawVertexWWMI
		source.vector = vector
		source.texcoord = texcoord
		return source
	}
	source.packedTexcoordOffset = packedResources[modelViewerNormalizeKey(state.vb0)]
	if source.packedTexcoordOffset == 0 {
		source.packedTexcoordOffset = packedResources[modelViewerNormalizeKey(position.Name)]
	}
	source.packedTexcoordDeclared = source.packedTexcoordOffset != 0
	if !source.packedTexcoordDeclared {
		source.packedTexcoordOffset = 12
	}
	shaderPacked := source.packedTexcoordDeclared
	texcoord, tcOK := resourceMap[modelViewerNormalizeKey(state.vb1)]
	if !tcOK || texcoord.Filename == "" {
		if raw, packedStride, packed := readModelViewerPackedObjectBuffer(
			modDir,
			position,
			cache,
			shaderPacked,
		); packed {
			source.kind = modelViewerDrawVertexPacked
			source.packed = raw
			source.packedStride = packedStride
			return source
		}
		if sibling, ok := lookupModelViewerFamilyTexcoord(modDir, position, resources, cache); ok {
			source.kind = modelViewerDrawVertexMihoyo
			source.texcoord = sibling
			return source
		}
		source.missingTexcoord = true
		return source
	}
	if shaderPacked {
		if raw, packedStride, packed := readModelViewerPackedObjectBuffer(modDir, position, cache, true); packed {
			source.kind = modelViewerDrawVertexPacked
			source.packed = raw
			source.packedStride = packedStride
			return source
		}
	}
	source.kind = modelViewerDrawVertexMihoyo
	source.texcoord = texcoord
	return source
}

// readModelViewerObjectBuffer resolves an object buffer inside modDir before
// the cache touches the filesystem: resource filenames come from mod INI files
// and must not escape the mod folder.
func readModelViewerObjectBuffer(
	modDir string,
	position modelViewerResource,
	cache *modelViewerBufferCache,
) ([]byte, bool) {
	path, ok := cache.modBufferPath(modDir, position.Filename)
	if !ok {
		return nil, false
	}
	raw, err := cache.read(path)
	if err != nil {
		return nil, false
	}
	return raw, true
}

func readModelViewerPackedObjectBuffer(
	modDir string,
	position modelViewerResource,
	cache *modelViewerBufferCache,
	shaderPacked bool,
) ([]byte, int, bool) {
	raw, ok := readModelViewerObjectBuffer(modDir, position, cache)
	if !ok {
		return nil, 0, false
	}
	stride, packed := modelViewerUsePackedObjectLayout(position, raw, shaderPacked)
	return raw, stride, packed
}

type modelViewerDrawVertexBuffers struct {
	combined  []byte
	stride    int
	layout    modelViewerFmtLayout
	posStride int
	hasFrame  bool
}

func loadModelViewerDrawVertexBuffers(
	modDir string,
	source modelViewerDrawVertexSource,
	cache *modelViewerBufferCache,
) (modelViewerDrawVertexBuffers, bool, error) {
	position, vector, texcoord := source.position, source.vector, source.texcoord
	posStride := position.Stride
	if posStride <= 0 {
		posStride = 40
	}
	tcStride := texcoord.Stride
	if tcStride <= 0 {
		tcStride = 20
	}
	switch source.kind {
	case modelViewerDrawVertexInlineObject:
		stride := position.Stride
		if stride <= 0 {
			return modelViewerDrawVertexBuffers{}, false, nil
		}
		raw, ok := readModelViewerObjectBuffer(modDir, position, cache)
		if !ok {
			return modelViewerDrawVertexBuffers{}, false, nil
		}
		return modelViewerDrawVertexBuffers{
			combined:  raw,
			stride:    stride,
			posStride: stride,
			layout: modelViewerFmtLayout{
				Stride:      stride,
				Topology:    "trianglelist",
				IndexFormat: source.ib.Format,
				Elements: []modelViewerFmtElement{
					{
						SemanticName:      "POSITION",
						Format:            "DXGI_FORMAT_R32G32B32_FLOAT",
						AlignedByteOffset: 0,
						InputSlotClass:    "per-vertex",
					},
					{
						SemanticName:      "NORMAL",
						Format:            "DXGI_FORMAT_R32G32B32_FLOAT",
						AlignedByteOffset: 12,
						InputSlotClass:    "per-vertex",
					},
					{
						SemanticName:      "TEXCOORD",
						Format:            "DXGI_FORMAT_R16G16_FLOAT",
						AlignedByteOffset: source.inlineTexcoordOffset,
						InputSlotClass:    "per-vertex",
					},
					{
						SemanticName:      "TEXCOORD",
						SemanticIndex:     1,
						Format:            "DXGI_FORMAT_R32G32_FLOAT",
						AlignedByteOffset: source.inlineTexcoordOffset + 4,
						InputSlotClass:    "per-vertex",
					},
				},
			},
		}, true, nil
	case modelViewerDrawVertexPacked:
		stride := source.packedStride
		if stride <= 0 {
			stride = modelViewerPackedObjectStride
		}
		texcoordOffset := source.packedTexcoordOffset
		if isModelViewerPackedObjectStride(stride) && !source.packedTexcoordDeclared {
			texcoordOffset = detectModelViewerPackedTexcoordOffset(source.packed, stride)
		}
		if texcoordOffset == 16 {
			texcoordOffset = resolveModelViewerPackedTexcoordOffset(modDir, position, source.packed, stride, cache)
		}
		layout := modelViewerPackedObjectLayoutAt(source.ib.Format, stride, texcoordOffset)
		if source.packedTexcoordDeclared &&
			(stride == modelViewerPackedObjectStride24 && texcoordOffset == 16 ||
				stride == modelViewerPackedObjectStride28 && texcoordOffset == 20) {
			layout.Elements = append(layout.Elements, modelViewerFmtElement{
				SemanticName: "TEXCOORD", SemanticIndex: 1, Format: "DXGI_FORMAT_R16G16_FLOAT",
				AlignedByteOffset: texcoordOffset + 4, InputSlotClass: "per-vertex",
			})
			if stride == modelViewerPackedObjectStride28 {
				layout.Elements = append(layout.Elements, modelViewerFmtElement{
					SemanticName: "COLOR", Format: "DXGI_FORMAT_R8G8B8A8_UNORM",
					AlignedByteOffset: 16, InputSlotClass: "per-vertex",
				})
			}
		}
		return modelViewerDrawVertexBuffers{
			combined:  source.packed,
			stride:    stride,
			posStride: stride,
			layout:    layout,
		}, true, nil
	case modelViewerDrawVertexWWMI:
		vectorStride := vector.Stride
		if vectorStride <= 0 {
			vectorStride = 8
		}
		parts, readErr := readModelViewerResourceSet(
			modDir,
			[]*modelViewerResource{&position, &vector, &texcoord},
			cache,
		)
		if readErr == nil {
			strides := []int{posStride, vectorStride, tcStride}
			key := strings.ToLower(
				strings.Join([]string{position.Filename, vector.Filename, texcoord.Filename}, "|"),
			) + "#" + fmt.Sprint(
				strides,
			)
			combined, stride, buffersErr := cache.interleavedBuffers(key, func() ([]byte, int, error) {
				// WWMI may replace just one stream. Compact extraction validates the draw's
				// actual indices against the common prefix, preserving original vertex IDs.
				rows := len(parts[0]) / posStride
				for i, part := range parts {
					if len(part)%strides[i] != 0 {
						return nil, 0, &modelViewerInterleaveValidationError{msg: "partial WWMI vertex"}
					}
					rows = min(rows, len(part)/strides[i])
				}
				for i := range parts {
					parts[i] = parts[i][:rows*strides[i]]
				}
				bytes, combinedStride, _, combineErr := interleaveModelViewerBuffers(parts, strides)
				return bytes, combinedStride, combineErr
			})
			if buffersErr == nil {
				uvOffset, uvFormat := detectModelViewerUVBest(combined, stride, posStride+vectorStride, tcStride)
				vectorFormat := lo.CoalesceOrEmpty(vector.Format, "DXGI_FORMAT_R8G8B8A8_SNORM")
				return modelViewerDrawVertexBuffers{
					combined:  combined,
					stride:    stride,
					posStride: posStride,
					layout: modelViewerFmtLayout{
						Stride:      stride,
						Topology:    "trianglelist",
						IndexFormat: source.ib.Format,
						Elements: []modelViewerFmtElement{
							{
								SemanticName:      "POSITION",
								Format:            "DXGI_FORMAT_R32G32B32_FLOAT",
								AlignedByteOffset: 0,
								InputSlotClass:    "per-vertex",
							},
							{
								SemanticName: "NORMAL",
								Format:       vectorFormat,
								// WWMI packs the tangent before the normal and bitangent sign.
								AlignedByteOffset: posStride + 4,
								InputSlotClass:    "per-vertex",
							},
							{
								SemanticName:      "TEXCOORD",
								Format:            uvFormat,
								AlignedByteOffset: uvOffset,
								InputSlotClass:    "per-vertex",
							},
						},
					},
				}, true, nil
			}
		}
		return modelViewerDrawVertexBuffers{}, false, nil
	case modelViewerDrawVertexMihoyo:
		posSource := source.streamKey
		if source.positionData == nil {
			path, ok := cache.modBufferPath(modDir, position.Filename)
			if !ok {
				return modelViewerDrawVertexBuffers{}, false, nil
			}
			posSource = path
		}
		tcPath, ok := cache.modBufferPath(modDir, texcoord.Filename)
		if !ok {
			return modelViewerDrawVertexBuffers{}, false, nil
		}
		buffers, buffersErr := cache.paired(
			posSource,
			posStride,
			tcPath,
			tcStride,
			source.positionData,
			source.carrierStart,
		)
		if buffersErr != nil {
			if isModelViewerInterleaveValidationError(buffersErr) {
				return modelViewerDrawVertexBuffers{}, false, nil
			}
			return modelViewerDrawVertexBuffers{}, false, buffersErr
		}
		layout := modelViewerFmtLayout{
			Stride:      buffers.stride,
			Topology:    "trianglelist",
			IndexFormat: source.ib.Format,
			Elements: []modelViewerFmtElement{
				{
					SemanticName:      "POSITION",
					Format:            "DXGI_FORMAT_R32G32B32_FLOAT",
					AlignedByteOffset: 0,
					InputSlotClass:    "per-vertex",
				},
				{
					SemanticName:      "TEXCOORD",
					Format:            buffers.uvFormat,
					AlignedByteOffset: buffers.uvOffset,
					InputSlotClass:    "per-vertex",
				},
			},
		}
		appendModelViewerMihoyoColor(&layout, posStride, buffers.uvOffset)
		return modelViewerDrawVertexBuffers{
			combined:  buffers.combined,
			stride:    buffers.stride,
			posStride: posStride,
			hasFrame:  buffers.hasFrame,
			layout:    layout,
		}, true, nil
	default:
		return modelViewerDrawVertexBuffers{}, false, nil
	}
}

// detectModelViewerPackedTexcoordOffset picks the UV0 word for a packed object
// buffer whose layout no compute shader declares; callers must not use it to
// second-guess a declared layout. 24-byte dumps are not uniform: the cyclic
// animation layout stores tangent before the two UV sets (UV0 at byte 16),
// while older frame-swap dumps keep UV0 in the tangent slot (byte 12). Judge
// from the data so both keep working. 28-byte dumps normally keep UV0 behind
// tangent (byte 12) and color (byte 16) at byte 20; the mirrored UV1 word at
// byte 24 must never be mistaken for the diffuse set.
func detectModelViewerPackedTexcoordOffset(data []byte, stride int) int {
	switch stride {
	case modelViewerPackedObjectStride24:
		// A few tiled UV0 coordinates can fall outside the score's range while
		// UV1 stays in an atlas. Require a clear improvement before switching sets.
		if modelViewerPackedUVScore(data, stride, 16) > modelViewerPackedUVScore(data, stride, 12)+0.05 {
			return 16
		}
		return 12
	case modelViewerPackedObjectStride28:
		offset := 12
		if modelViewerPackedUVScore(data, stride, 20) >= modelViewerPackedUVScore(data, stride, 12) {
			offset = 20
		}
		if modelViewerPackedUVScore(data, stride, 16) > modelViewerPackedUVScore(data, stride, offset)+0.05 {
			return 16
		}
		return offset
	default:
		return 12
	}
}

// modelViewerPackedUVScore reports how much the 16-bit pair at a candidate
// offset looks like a live UV stream. Non-finite and out-of-range pairs count
// against the score, and a stream that never varies scores zero.
func modelViewerPackedUVScore(data []byte, stride, offset int) float64 {
	if stride <= 0 || offset+4 > stride {
		return 0
	}
	vertexCount := len(data) / stride
	if vertexCount == 0 {
		return 0
	}
	step := max(1, vertexCount/1024)
	sampled, inRange := 0, 0
	minU, maxU, minV, maxV := float32(0), float32(0), float32(0), float32(0)
	first := true
	for vertex := 0; vertex < vertexCount; vertex += step {
		base := vertex*stride + offset
		if base+4 > len(data) {
			break
		}
		u := meshfmt.HalfToFloat(binary.LittleEndian.Uint16(data[base:]))
		v := meshfmt.HalfToFloat(binary.LittleEndian.Uint16(data[base+2:]))
		sampled++
		if math.IsNaN(float64(u)) || math.IsInf(float64(u), 0) ||
			math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			continue
		}
		if first {
			minU, maxU, minV, maxV = u, u, v, v
			first = false
		}
		minU, maxU = min(minU, u), max(maxU, u)
		minV, maxV = min(minV, v), max(maxV, v)
		if u >= -0.01 && u <= 2 && v >= -0.01 && v <= 2 {
			inRange++
		}
	}
	if sampled == 0 || (maxU-minU)+(maxV-minV) < 1e-4 {
		return 0
	}
	return float64(inRange) / float64(sampled)
}

// Some compute shaders name the untouched UV word "tangent". Only override
// their declared layout when a separate UV stream matches every vertex byte.
func resolveModelViewerPackedTexcoordOffset(
	modDir string,
	position modelViewerResource,
	packed []byte,
	stride int,
	cache *modelViewerBufferCache,
) int {
	if stride < 20 || len(packed) == 0 || len(packed)%stride != 0 {
		return 16
	}
	for _, filename := range modelViewerSiblingTexcoordFilenames(position) {
		resolved, ok := cache.modBufferPath(modDir, filename)
		if !ok {
			continue
		}
		info, err := cache.modFiles().stat(resolved)
		if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(packed)/stride)*4 {
			continue
		}
		uv, err := cache.read(resolved)
		if err != nil || len(uv) != len(packed)/stride*4 {
			continue
		}
		for _, offset := range []int{16, 12} {
			matches := true
			for vertex := range len(uv) / 4 {
				if !bytes.Equal(uv[vertex*4:vertex*4+4], packed[vertex*stride+offset:vertex*stride+offset+4]) {
					matches = false
					break
				}
			}
			if matches {
				return offset
			}
		}
	}
	return 16
}

func normalizeModelViewerPackedObjectNormals(normals []float32) {
	for offset := 0; offset+2 < len(normals); offset += 3 {
		x, y, z := normals[offset], normals[offset+1], normals[offset+2]
		length := float32(math.Sqrt(float64(x*x + y*y + z*z)))
		if length > 1e-8 {
			normals[offset] = x / length
			normals[offset+1] = y / length
			normals[offset+2] = z / length
		}
	}
}

func modelViewerSiblingTexcoordFilenames(position modelViewerResource) []string {
	raw := strings.ReplaceAll(position.Filename, `\`, "/")
	dir, base := path.Dir(raw), path.Base(raw)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	join := func(name string) string {
		if dir == "." || dir == "" {
			return name
		}
		return dir + "/" + name
	}
	var names []string
	seen := map[string]bool{}
	add := func(name string) {
		key := modelViewerNormalizeKey(name)
		if name == "" || seen[key] {
			return
		}
		seen[key] = true
		names = append(names, name)
	}
	if replaced := modelViewerFilenamePositionRE.ReplaceAllString(
		stem,
		"Texcoord",
	); !strings.EqualFold(
		replaced,
		stem,
	) {
		add(join(replaced + ext))
	}
	add(join(stem + "Texcoord" + ext))
	if typed := parseModelViewerMihoyoResourceName(position.Name); typed != nil && typed.Key != "" {
		add(join(typed.Key + "Texcoord" + ext))
	}
	return names
}
