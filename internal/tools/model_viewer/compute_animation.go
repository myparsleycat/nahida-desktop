package modelviewer

import (
	"context"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/platform"
)

const (
	modelViewerGIMIShapePoseKind        ModelViewerComputeDeformerKind = "gimi_shape_pose_v1"
	modelViewerPackedDualQuaternionKind ModelViewerComputeDeformerKind = "gimi_packed_dual_quaternion_v1"
	maxModelViewerComputePoseFrames                                    = 65536
	maxModelViewerComputeShaderBytes                                   = 1 << 20
)

var (
	modelViewerComputeBindingRE = regexp.MustCompile(
		`(?i)^(?:post\s+)?(cs-[tu]\d+|cs|x8[89]|dispatch|resource[\w.]+)\s*=\s*(.+)$`,
	)
	modelViewerPhaseExpressionRE = regexp.MustCompile(`(?i)^\$([\w.]+)(?:\s*([+-])\s*([\d.]+))?$`)
	modelViewerStateBranchRE     = regexp.MustCompile(
		`(?i)^(?:if|elif|else\s+if)\s+\$([\w.]+)\s*==\s*(-?\d+(?:\.\d+)?)\s*$`,
	)
	modelViewerShaderCommentRE = regexp.MustCompile(`(?s)/\*.*?\*/|//[^\r\n]*`)
	modelViewerShapeWeightRE   = regexp.MustCompile(
		`([+-]?\d+(?:\.\d+)?)\*\(sin\(freq\*([+-]?\d+(?:\.\d+)?)\)\+([+-]?\d+(?:\.\d+)?)\)`,
	)
)

type modelViewerComputePass struct {
	x88, x89           string
	t50, t51, t52, t53 string
	shader, outputName string
	// outputSource is the resource bound to the UAV that outputName refers to.
	outputSource string
	equalities   []modelViewerStateEquality
	// deltaParams holds the variables bound to the x100+ registers at this dispatch.
	deltaParams map[int]string
}

// usableForPackedShape reports whether the pass binds the two buffers and the
// phase texture a packed shape animation needs, without a third target buffer.
func (p modelViewerComputePass) usableForPackedShape() bool {
	return p.t50 != "" && p.t51 != "" && p.t52 == "" && p.x88 != "" && p.outputName != "" && p.shader != ""
}

type modelViewerKnownBoneKernel struct {
	kind                  ModelViewerComputeDeformerKind
	dualQuaternionVariant ModelViewerDualQuaternionVariant
	baseStride            int
	blendStride           int
	poseStride            int
	shapePasses           bool
}

func modelViewerKnownBoneKernelForShader(shader string) (modelViewerKnownBoneKernel, bool) {
	if variant, known := modelViewerPackedDualQuaternionVariantForShader(shader); known {
		return modelViewerKnownBoneKernel{
			kind:                  modelViewerPackedDualQuaternionKind,
			dualQuaternionVariant: variant.poseVariant,
			baseStride:            variant.baseStride,
			blendStride:           32,
			poseStride:            56,
		}, true
	}
	switch {
	case isKnownModelViewerGIMIShapePoseBoneShader(shader):
		return modelViewerKnownBoneKernel{
			kind:        modelViewerGIMIShapePoseKind,
			baseStride:  40,
			blendStride: 32,
			poseStride:  56,
			shapePasses: true,
		}, true
	case isKnownModelViewerGIMICyclicPackedBoneShader(shader):
		stride, _, _ := modelViewerPackedObjectShaderLayout(shader)
		return modelViewerKnownBoneKernel{
			kind:        modelViewerPackedObjectKind,
			baseStride:  stride,
			blendStride: 32,
			poseStride:  48,
		}, true
	}
	return modelViewerKnownBoneKernel{}, false
}

func detectModelViewerComputeAnimation(
	root, shaderBaseDir, scopeID string,
	sections []modINISection,
	effectiveResources []modelViewerResource,
	meshes []modelViewerDirectMesh,
	names map[string]modelViewerVariableName,
	diagnostics ...func(string),
) (*ModelViewerComputeDeformerTransport, []modelViewerPreparedAnimationClip) {
	return detectModelViewerComputeAnimationContext(
		context.Background(), root, shaderBaseDir, scopeID, sections, effectiveResources, meshes, names, diagnostics...,
	)
}

func detectModelViewerComputeAnimationContext(
	ctx context.Context,
	root, shaderBaseDir, scopeID string,
	sections []modINISection,
	effectiveResources []modelViewerResource,
	meshes []modelViewerDirectMesh,
	names map[string]modelViewerVariableName,
	diagnostics ...func(string),
) (*ModelViewerComputeDeformerTransport, []modelViewerPreparedAnimationClip) {
	if err := ctx.Err(); err != nil {
		return nil, nil
	}
	warn := func(message string) {
		for _, diagnostic := range diagnostics {
			diagnostic(message)
		}
	}
	rawResources := modelViewerResourceMap(collectModelViewerResources(sections))
	effective := modelViewerResourceMap(effectiveResources)
	defaults := collectModelViewerDefaultVariables(sections)
	if deformer, clips := detectModelViewerEFMIArmature(
		ctx, root, shaderBaseDir, scopeID, sections, effective, rawResources, defaults, names, meshes, warn,
	); deformer != nil {
		return deformer, clips
	}
	reachable := collectModelViewerReachableComputeSections(sections)
	shapeOnly := func() (*ModelViewerComputeDeformerTransport, []modelViewerPreparedAnimationClip) {
		if deformer, clips := detectModelViewerShapeOnlyAnimation(
			ctx,
			root,
			shaderBaseDir,
			scopeID,
			sections,
			reachable,
			effective,
			defaults,
			meshes,
		); deformer != nil {
			return deformer, clips
		}
		if deformer, clips := detectModelViewerPackedShapeAnimation(
			ctx,
			root,
			shaderBaseDir,
			scopeID,
			sections,
			reachable,
			effective,
			defaults,
			meshes,
		); deformer != nil {
			return deformer, clips
		}
		return detectModelViewerMergedDeltaAnimation(
			ctx,
			root,
			shaderBaseDir,
			scopeID,
			sections,
			reachable,
			effective,
			defaults,
			meshes,
		)
	}
	posePass, poseSection, kernel, ok := detectModelViewerKnownBonePass(
		root,
		shaderBaseDir,
		sections,
		reachable,
		effective,
	)
	if !ok {
		return shapeOnly()
	}
	base, baseOK := effective[modelViewerNormalizeKey(posePass.t50)]
	blend, blendOK := rawResources[modelViewerNormalizeKey(posePass.t51)]
	pose, poseOK := rawResources[modelViewerNormalizeKey(posePass.t52)]
	outputRaw, outputRawOK := rawResources[modelViewerNormalizeKey(posePass.outputName)]
	outputEffective, outputEffectiveOK := effective[modelViewerNormalizeKey(posePass.outputName)]
	boneCountValue, boneCountOK := resolveModelViewerNumericToken(posePass.x89, defaults)
	if !boneCountOK || math.IsNaN(boneCountValue) || math.IsInf(boneCountValue, 0) ||
		boneCountValue != math.Trunc(boneCountValue) ||
		boneCountValue <= 0 ||
		boneCountValue > float64(math.MaxInt/kernel.poseStride) {
		return shapeOnly()
	}
	boneCount := int(boneCountValue)
	declaredPoseStride := pose.Stride
	if kernel.kind == modelViewerPackedDualQuaternionKind && pose.Stride == 52 {
		pose.Stride = kernel.poseStride
	}
	if !baseOK || !blendOK || !poseOK || !outputRawOK || !outputEffectiveOK || outputRaw.Filename != "" ||
		!platform.SamePathFold(outputEffective.Filename, base.Filename) ||
		base.Stride != kernel.baseStride ||
		blend.Stride != kernel.blendStride ||
		pose.Stride != kernel.poseStride {
		return shapeOnly()
	}
	sourceSizes := make(map[string]int64)
	baseSource, baseOK := modelViewerComputeSourceContext(ctx, root, base, sourceSizes)
	blendSource, blendOK := modelViewerComputeSourceContext(ctx, root, blend, sourceSizes)
	poseSource, poseOK := modelViewerComputeSourceContext(ctx, root, pose, sourceSizes)
	if !baseOK || !blendOK || !poseOK || baseSource.ByteLength%int64(kernel.baseStride) != 0 {
		return shapeOnly()
	}
	vertexCount := int(baseSource.ByteLength / int64(kernel.baseStride))
	if vertexCount == 0 || blendSource.ByteLength != int64(vertexCount*kernel.blendStride) ||
		poseSource.ByteLength%int64(boneCount*kernel.poseStride) != 0 {
		return shapeOnly()
	}
	frameCount := int(poseSource.ByteLength / int64(boneCount*kernel.poseStride))
	meshIDs := modelViewerComputeMeshIDs(meshes, base.Filename)
	if len(meshIDs) == 0 || frameCount < 2 {
		return shapeOnly()
	}
	if declaredPoseStride != pose.Stride {
		warn(
			fmt.Sprintf(
				"Normalized pose stride: shader=%q pose=%q declaredStride=%d appliedStride=%d boneCount=%d frameCount=%d",
				filepath.Join(shaderBaseDir, posePass.shader),
				poseSource.sourcePath,
				declaredPoseStride,
				pose.Stride,
				boneCount,
				frameCount,
			),
		)
	}
	deformerID := modelViewerComputeDeformerID(scopeID, lo.CoalesceOrEmpty(posePass.outputName, base.Name))
	deformer := &ModelViewerComputeDeformerTransport{
		Kind:        kernel.kind,
		ID:          deformerID,
		MeshIDs:     meshIDs,
		VertexCount: vertexCount,
		Base:        baseSource,
		Pose: &ModelViewerComputePoseSource{
			DualQuaternionVariant: kernel.dualQuaternionVariant,
			Blend:                 blendSource, Frames: poseSource, BoneCount: boneCount, FrameCount: frameCount,
		},
	}
	if kernel.shapePasses {
		deformer.ShapePasses = detectModelViewerKnownShapePasses(
			ctx,
			root,
			shaderBaseDir,
			sections,
			reachable,
			effective,
			defaults,
			base,
			vertexCount,
		)
	}
	clips, explicitRange := detectModelViewerGIMIShapePoseClips(
		sections,
		poseSection,
		posePass.x88,
		defaults,
		names,
		deformerID,
		frameCount,
		func(message string) {
			warn(
				fmt.Sprintf(
					"shader=%q pose=%q %s",
					filepath.Join(shaderBaseDir, posePass.shader),
					poseSource.sourcePath,
					message,
				),
			)
		},
	)
	if len(clips) == 0 {
		if explicitRange || frameCount > maxModelViewerComputePoseFrames {
			warn(
				fmt.Sprintf(
					"Skipped invalid compute pose range: shader=%q pose=%q frameCount=%d explicitRange=%t",
					filepath.Join(shaderBaseDir, posePass.shader),
					poseSource.sourcePath,
					frameCount,
					explicitRange,
				),
			)
			return shapeOnly()
		}
		fps := 30.0
		if rate, ok := modelViewerComputePoseFPS(sections, poseSection, posePass.x88, defaults); ok {
			fps = rate
		}
		clips = []modelViewerPreparedAnimationClip{
			buildModelViewerComputeFallbackClip(deformerID, "Pose Animation", frameCount, fps),
		}
	}
	clips = bindModelViewerComputeBranch(clips, posePass.equalities)
	if len(clips) == 0 {
		return shapeOnly()
	}
	return deformer, clips
}

func bindModelViewerComputeBranch(
	clips []modelViewerPreparedAnimationClip,
	equalities []modelViewerStateEquality,
) []modelViewerPreparedAnimationClip {
	for _, equality := range equalities {
		value, err := strconv.ParseFloat(equality.value, 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			return nil
		}
		matching := clips[:0]
		for _, clip := range clips {
			if slices.ContainsFunc(clip.Frames, func(frame modelViewerPreparedAnimationFrame) bool {
				current, exists := frame.Values[equality.variable]
				return exists && modelViewerString(current) != modelViewerString(value)
			}) {
				continue
			}
			if !slices.Contains(clip.VariableIDs, equality.variable) {
				clip.VariableIDs = append(clip.VariableIDs, equality.variable)
			}
			for frame := range clip.Frames {
				if clip.Frames[frame].Values == nil {
					clip.Frames[frame].Values = make(map[string]any)
				}
				clip.Frames[frame].Values[equality.variable] = value
			}
			matching = append(matching, clip)
		}
		clips = matching
	}
	return clips
}

func detectModelViewerShapeOnlyAnimation(
	ctx context.Context,
	root, shaderBaseDir, scopeID string,
	sections []modINISection,
	reachable map[string]bool,
	resources map[string]modelViewerResource,
	defaults map[string]any,
	meshes []modelViewerDirectMesh,
) (*ModelViewerComputeDeformerTransport, []modelViewerPreparedAnimationClip) {
	base, source, vertexCount, ok := findModelViewerKnownShapeBase(ctx, root, shaderBaseDir, sections, reachable, resources)
	if !ok {
		return nil, nil
	}
	meshIDs := modelViewerComputeMeshIDs(meshes, base.Filename)
	if len(meshIDs) == 0 {
		return nil, nil
	}
	deformerID := modelViewerComputeDeformerID(scopeID, base.Name)
	passes := detectModelViewerKnownShapePasses(
		ctx,
		root,
		shaderBaseDir,
		sections,
		reachable,
		resources,
		defaults,
		base,
		vertexCount,
	)
	if len(passes) == 0 {
		return nil, nil
	}
	deformer := &ModelViewerComputeDeformerTransport{
		Kind:        modelViewerGIMIShapePoseKind,
		ID:          deformerID,
		MeshIDs:     meshIDs,
		VertexCount: vertexCount,
		Base:        source,
		ShapePasses: passes,
	}
	duration := 1.0
	if passes[0].WrapAt != 0 && passes[0].WrapAt > passes[0].PhaseStart && passes[0].PhaseRate > 0 {
		duration = (passes[0].WrapAt - passes[0].PhaseStart) / passes[0].PhaseRate
	} else if passes[0].AngularScale > 0 && passes[0].PhaseRate > 0 {
		duration = 2 * math.Pi / (passes[0].AngularScale * passes[0].PhaseRate)
	}
	frameCount := min(max(int(math.Ceil(duration*30))+1, 2), maxModelViewerAnimationFrames)
	return deformer, []modelViewerPreparedAnimationClip{
		buildModelViewerComputeFallbackClip(deformerID, "Shape Animation", frameCount, 30),
	}
}

func findModelViewerKnownShapeBase(
	ctx context.Context,
	root, shaderBaseDir string,
	sections []modINISection,
	reachable map[string]bool,
	resources map[string]modelViewerResource,
) (modelViewerResource, ModelViewerComputeBinarySource, int, bool) {
	sourceSizes := make(map[string]int64)
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "CustomShader") ||
			!reachable[modelViewerNormalizeKey(section.Header+section.Name)] {
			continue
		}
		for _, pass := range collectModelViewerComputePasses(section) {
			shader, shaderOK := readModelViewerComputeShader(root, shaderBaseDir, pass.shader)
			stride, strideOK := modelViewerShapeShaderStride(shader)
			if _, _, _, known := knownModelViewerShapeShaderParameters(shader); !shaderOK || !strideOK || !known {
				continue
			}
			base, exists := resources[modelViewerNormalizeKey(pass.t50)]
			source, sourceOK := modelViewerComputeSourceContext(ctx, root, base, sourceSizes)
			if exists && sourceOK && source.Stride == stride && source.ByteLength%int64(stride) == 0 {
				return base, source, int(source.ByteLength / int64(stride)), true
			}
		}
	}
	return modelViewerResource{}, ModelViewerComputeBinarySource{}, 0, false
}

func buildModelViewerComputeFallbackClip(
	deformerID, label string,
	frameCount int,
	fps float64,
) modelViewerPreparedAnimationClip {
	clip := modelViewerPreparedAnimationClip{
		ID:         deformerID + ":default",
		Label:      label,
		DeformerID: deformerID,
		FPS:        fps,
		FrameStart: 0,
		FrameEnd:   frameCount - 1,
		Loop:       true,
	}
	for frame := range frameCount {
		clip.Frames = append(
			clip.Frames,
			modelViewerPreparedAnimationFrame{Index: frame, Time: float64(frame) / fps, Values: map[string]any{}},
		)
	}
	return clip
}

func modelViewerComputeDeformerID(scopeID, resourceName string) string {
	resourceKey := modelViewerNormalizeKey(resourceName)
	if resourceKey == "" {
		resourceKey = "position"
	}
	if scopeKey := modelViewerNormalizeKey(scopeID); scopeKey != "" {
		return "gimi-compute:" + scopeKey + ":" + resourceKey
	}
	return "gimi-compute:" + resourceKey
}

func modelViewerResourceMap(resources []modelViewerResource) map[string]modelViewerResource {
	output := make(map[string]modelViewerResource, len(resources))
	for _, resource := range resources {
		output[modelViewerNormalizeKey(resource.Name)] = resource
	}
	return output
}

func modelViewerComputeSource(
	folder string,
	resource modelViewerResource,
	sizeCaches ...map[string]int64,
) (ModelViewerComputeBinarySource, bool) {
	return modelViewerComputeSourceContext(context.Background(), folder, resource, sizeCaches...)
}

func modelViewerComputeSourceContext(
	ctx context.Context,
	folder string,
	resource modelViewerResource,
	sizeCaches ...map[string]int64,
) (ModelViewerComputeBinarySource, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ModelViewerComputeBinarySource{}, false
	}
	if resource.Filename == "" || resource.Stride <= 0 {
		return ModelViewerComputeBinarySource{}, false
	}
	path, err := resolveModelViewerResourcePath(folder, folder, resource.Filename)
	if err != nil || !platform.SameOrChildPath(folder, path) {
		return ModelViewerComputeBinarySource{}, false
	}
	key := strings.ToLower(path)
	var sizes map[string]int64
	if len(sizeCaches) > 0 {
		sizes = sizeCaches[0]
	}
	if size, ok := sizes[key]; ok {
		if size <= 0 || size%int64(resource.Stride) != 0 {
			return ModelViewerComputeBinarySource{}, false
		}
		return ModelViewerComputeBinarySource{ByteLength: size, Stride: resource.Stride, sourcePath: path}, true
	}
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return ModelViewerComputeBinarySource{}, false
	}
	defer release()
	size, err := modelViewerResourceDecodedSize(ctx, path, maxModelViewerBufferFileBytes)
	if err != nil || size <= 0 || size%int64(resource.Stride) != 0 {
		return ModelViewerComputeBinarySource{}, false
	}
	if sizes != nil {
		sizes[key] = size
	}
	return ModelViewerComputeBinarySource{ByteLength: size, Stride: resource.Stride, sourcePath: path}, true
}

func modelViewerMeshUsesFile(positionFile, filename string) bool {
	if platform.SamePathFold(positionFile, filename) {
		return true
	}
	return strings.EqualFold(filepath.Base(positionFile), filepath.Base(filename))
}

func modelViewerComputeMeshIDs(meshes []modelViewerDirectMesh, filename string) []string {
	output := lo.FilterMap(meshes, func(mesh modelViewerDirectMesh, _ int) (string, bool) {
		return mesh.id, mesh.geometry != nil && modelViewerMeshUsesFile(mesh.positionFile, filename)
	})
	sort.Strings(output)
	return output
}

func detectModelViewerKnownBonePass(
	root, shaderBaseDir string,
	sections []modINISection,
	reachable map[string]bool,
	resources map[string]modelViewerResource,
) (modelViewerComputePass, modINISection, modelViewerKnownBoneKernel, bool) {
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "CustomShader") ||
			!reachable[modelViewerNormalizeKey(section.Header+section.Name)] {
			continue
		}
		equalitySets := collectModelViewerComputeDispatchEqualities(section)
		for index, pass := range collectModelViewerComputePasses(section) {
			if pass.t50 == "" || pass.t51 == "" || pass.t52 == "" || pass.x88 == "" || pass.x89 == "" ||
				pass.outputName == "" {
				continue
			}
			// Conditional dispatches can animate different buffers. Select the pass
			// matching the resolved preview output before committing to a kernel.
			base, baseOK := resources[modelViewerNormalizeKey(pass.t50)]
			output, outputOK := resources[modelViewerNormalizeKey(pass.outputName)]
			if !baseOK || !outputOK || base.Filename == "" || !platform.SamePathFold(output.Filename, base.Filename) {
				continue
			}
			shader, ok := readModelViewerComputeShader(root, shaderBaseDir, pass.shader)
			if !ok {
				continue
			}
			if kernel, known := modelViewerKnownBoneKernelForShader(shader); known {
				pass.equalities = equalitySets[index]
				return pass, section, kernel, true
			}
		}
	}
	return modelViewerComputePass{}, modINISection{}, modelViewerKnownBoneKernel{}, false
}

func detectModelViewerKnownShapePasses(
	ctx context.Context,
	root, shaderBaseDir string,
	sections []modINISection,
	reachable map[string]bool,
	resources map[string]modelViewerResource,
	defaults map[string]any,
	base modelViewerResource,
	vertexCount int,
) []ModelViewerComputeShapePass {
	var output []ModelViewerComputeShapePass
	phaseVariable := ""
	hasLinkedOutput := false
	resourceList := make([]modelViewerResource, 0, len(resources))
	for _, resource := range resources {
		resourceList = append(resourceList, resource)
	}
	aliases := collectModelViewerResourceAliases(sections, resourceList)
	sourceSizes := make(map[string]int64)
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "CustomShader") ||
			!reachable[modelViewerNormalizeKey(section.Header+section.Name)] {
			continue
		}
		for _, pass := range collectModelViewerComputePasses(section) {
			if pass.t50 == "" || pass.t51 == "" || pass.x88 == "" || pass.t52 != "" {
				continue
			}
			shader, shaderOK := readModelViewerComputeShader(root, shaderBaseDir, pass.shader)
			angularScale, amplitude, bias, known := knownModelViewerShapeShaderParameters(shader)
			if !shaderOK || !known {
				continue
			}
			passBase, baseOK := resources[modelViewerNormalizeKey(pass.t50)]
			target, targetOK := resources[modelViewerNormalizeKey(pass.t51)]
			variable, offset, expressionOK := parseModelViewerPhaseExpression(pass.x88)
			if !baseOK || !targetOK || !expressionOK || passBase.Stride != base.Stride ||
				!platform.SamePathFold(passBase.Filename, base.Filename) {
				continue
			}
			source, sourceOK := modelViewerComputeSourceContext(ctx, root, target, sourceSizes)
			if !sourceOK || source.Stride != base.Stride || source.ByteLength != int64(vertexCount*base.Stride) {
				continue
			}
			if phaseVariable == "" {
				phaseVariable = variable
			} else if phaseVariable != variable {
				return nil
			}
			output = append(
				output,
				ModelViewerComputeShapePass{
					Target:       source,
					PhaseOffset:  offset,
					AngularScale: angularScale,
					Amplitude:    amplitude,
					Bias:         bias,
				},
			)
			if modelViewerComputeOutputMatchesBase(resources, aliases, pass.outputName, base.Filename) {
				hasLinkedOutput = true
			}
		}
	}
	if len(output) == 0 || !hasLinkedOutput {
		return nil
	}
	rate, rateOK := findModelViewerAccumulatorRate(sections, phaseVariable, defaults)
	if !rateOK {
		return nil
	}
	wrap, phaseStart := findModelViewerAccumulatorLoop(sections, phaseVariable, defaults)
	for index := range output {
		output[index].PhaseRate = rate
		output[index].WrapAt = wrap
		output[index].PhaseStart = phaseStart
	}
	return output
}

// modelViewerComputeOutputMatchesBase accepts the declared output resource
// alias as well as the named resource: object mods commonly alias an unnamed
// output to the shader UAV inside the compute section.
func modelViewerComputeOutputMatchesBase(
	resources map[string]modelViewerResource,
	aliases modelViewerResourceAliases,
	outputName, baseFilename string,
) bool {
	if outputName == "" || baseFilename == "" {
		return false
	}
	if resource, exists := resources[modelViewerNormalizeKey(outputName)]; exists &&
		resource.Filename != "" &&
		platform.SamePathFold(resource.Filename, baseFilename) {
		return true
	}
	resolved, ok := aliases.resolve(outputName)
	return ok && resolved.Filename != "" && platform.SamePathFold(resolved.Filename, baseFilename)
}

func collectModelViewerReachableComputeSections(sections []modINISection) map[string]bool {
	return modelViewerReachableSections(sections, func(header string) bool {
		return strings.EqualFold(header, "Present") || strings.EqualFold(header, "Constants")
	})
}

func modelViewerReachableSections(sections []modINISection, root func(string) bool) map[string]bool {
	lookup := make(map[string]modINISection)
	for _, section := range sections {
		if strings.EqualFold(section.Header, "CommandList") || strings.EqualFold(section.Header, "CustomShader") {
			lookup[modelViewerNormalizeKey(section.Header+section.Name)] = section
		}
	}
	queue := make([]modINISection, 0)
	for _, section := range sections {
		if root(section.Header) {
			queue = append(queue, section)
		}
	}
	reachable := make(map[string]bool)
	expansions := 0
	for len(queue) > 0 && expansions < maxModelViewerDirectRunExpansions {
		section := queue[0]
		queue = queue[1:]
		for _, raw := range section.Lines {
			line := strings.TrimSpace(strings.SplitN(raw, ";", 2)[0])
			left, right, ok := strings.Cut(line, "=")
			if !ok || !strings.EqualFold(modelViewerAssignmentTarget(left), "run") {
				continue
			}
			key := modelViewerNormalizeKey(strings.TrimSpace(right))
			nested, exists := lookup[key]
			if !exists || reachable[key] {
				continue
			}
			reachable[key] = true
			queue = append(queue, nested)
			expansions++
		}
	}
	return reachable
}

func collectModelViewerComputePasses(section modINISection) []modelViewerComputePass {
	state := modelViewerComputePass{}
	uav := make(map[string]string)
	deltaParams := make(map[int]string)
	var output []modelViewerComputePass
	for _, raw := range section.Lines {
		line := strings.TrimSpace(strings.SplitN(raw, ";", 2)[0])
		if match := modelViewerMergedDeltaBindRE.FindStringSubmatch(line); match != nil {
			if register, err := strconv.Atoi(match[1]); err == nil && register >= modelViewerMergedDeltaFirstParam {
				if match[2] == "" {
					delete(deltaParams, register)
				} else {
					deltaParams[register] = match[2]
				}
				continue
			}
		}
		match := modelViewerComputeBindingRE.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		key, value := strings.ToLower(match[1]), strings.TrimSpace(match[2])
		switch key {
		case "x88":
			state.x88 = value
		case "x89":
			state.x89 = value
		case "cs-t50":
			state.t50 = modelViewerResourceToken(value)
		case "cs-t51":
			state.t51 = modelViewerResourceToken(value)
		case "cs-t52":
			state.t52 = modelViewerResourceToken(value)
		case "cs-t53":
			state.t53 = modelViewerResourceToken(value)
		case "cs":
			state.shader = stripModelViewerQuotes(value)
		case "dispatch":
			state.deltaParams = maps.Clone(deltaParams)
			output = append(output, state)
		default:
			if modelViewerUAVSlotRE.MatchString(key) {
				if strings.EqualFold(value, "null") {
					delete(uav, key)
				} else {
					uav[key] = modelViewerResourceToken(value)
				}
				continue
			}
			if target := modelViewerResourceToken(key); target != "" {
				if slot := modelViewerUAVReference(value); slot != "" && uav[slot] != "" {
					state.outputName, state.outputSource = target, uav[slot]
				}
			}
		}
	}
	return output
}

func readModelViewerComputeShader(root, baseDir, relative string) (string, bool) {
	path, err := resolveModelViewerResourcePath(root, baseDir, relative)
	if err != nil || !platform.SameOrChildPath(root, path) {
		return "", false
	}
	file, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, maxModelViewerComputeShaderBytes+1))
	if err != nil || len(raw) > maxModelViewerComputeShaderBytes {
		return "", false
	}
	return string(raw), true
}

func compactModelViewerShader(shader string) string {
	shader = modelViewerShaderCommentRE.ReplaceAllString(shader, "")
	return strings.Map(func(char rune) rune {
		if char == ' ' || char == '\t' || char == '\r' || char == '\n' {
			return -1
		}
		return char
	}, strings.ToLower(shader))
}

func isKnownModelViewerGIMIShapePoseBoneShader(shader string) bool {
	compact := compactModelViewerShader(shader)
	required := []string{
		"structvertexattributes{float3position;float3normal;float4tangent;}",
		"structposeattributes{float3s;float3t;float4qr;float4qd;}",
		"structuredbuffer<vertexattributes>", "register(t50)",
		"structuredbuffer<blendattributes>", "register(t51)",
		"structuredbuffer<poseattributes>", "register(t52)",
		"frame*vg_count", "(frame+1)*vg_count", "p0_prev.s*weights.x", "p0_prev.t*weights.x",
		"pos.xyz=pos.xyz*scale+bias", "sign(dot(p0_prev.qr,", "p0_prev.qd*weights.x",
		"qr/=qr_len", "qd/=qr_len", "-qdw*qx+qdx*qw-qdy*qz+qdz*qy",
		"m00*pos.x+m01*pos.y+m02*pos.z", "m00*normal.x+m01*normal.y+m02*normal.z",
		".position=float3(pos_result.x,pos_result.y,pos_result.z)",
		".normal=normalize(float3(normal_result.x,normal_result.y,normal_result.z))",
	}
	for _, signature := range required {
		if !strings.Contains(compact, signature) {
			return false
		}
	}
	return strings.Contains(compact, "int4indicies") || strings.Contains(compact, "int4indices")
}

// modelViewerShapeShaderStride reports the vertex record size for known
// cyclic shapekey shaders. The 40-byte form blends position, normal, and
// tangent; the 44-byte object form blends position and normal and keeps a
// packed texcoord where the tangent would sit.
func modelViewerShapeShaderStride(shader string) (int, bool) {
	compact := compactModelViewerShader(shader)
	switch {
	case strings.Contains(compact, "structvertexattributes{float3position;float3normal;float4tangent;}"):
		return 40, true
	case strings.Contains(
		compact,
		"structvertexattributes{float3position;float3normal;uinttexcoord0;float2texcoord1;uint2tangent;}",
	):
		return 44, true
	default:
		return 0, false
	}
}

func knownModelViewerShapeShaderParameters(shader string) (float64, float64, float64, bool) {
	compact := compactModelViewerShader(shader)
	stride, known := modelViewerShapeShaderStride(shader)
	if !known {
		return 0, 0, 0, false
	}
	required := []string{
		"structuredbuffer<vertexattributes>", "register(t50)", "register(t51)",
		"shapekey[i].position-base[i].position", "shapekey[i].normal-base[i].normal",
		".position+=diff.position*", ".normal+=diff.normal*",
	}
	if stride == 40 {
		required = append(
			required,
			"shapekey[i].tangent-base[i].tangent", ".tangent+=diff.tangent*",
		)
	}
	for _, signature := range required {
		if !strings.Contains(compact, signature) {
			return 0, 0, 0, false
		}
	}
	return parseModelViewerShapeWeight(compact)
}

func parseModelViewerShapeWeight(compact string) (float64, float64, float64, bool) {
	match := modelViewerShapeWeightRE.FindStringSubmatch(compact)
	if match == nil {
		return 0, 0, 0, false
	}
	amplitude, amplitudeErr := strconv.ParseFloat(match[1], 64)
	scale, scaleErr := strconv.ParseFloat(match[2], 64)
	innerBias, biasErr := strconv.ParseFloat(match[3], 64)
	if amplitudeErr != nil || scaleErr != nil || biasErr != nil || amplitude == 0 || scale <= 0 {
		return 0, 0, 0, false
	}
	return scale, amplitude, amplitude * innerBias, true
}

func parseModelViewerPhaseExpression(expression string) (string, float64, bool) {
	match := modelViewerPhaseExpressionRE.FindStringSubmatch(strings.TrimSpace(expression))
	if match == nil {
		return "", 0, false
	}
	offset := 0.0
	if match[3] != "" {
		parsed, err := strconv.ParseFloat(match[3], 64)
		if err != nil {
			return "", 0, false
		}
		if match[2] == "-" {
			parsed = -parsed
		}
		offset = parsed
	}
	return modelViewerNormalizeKey(match[1]), offset, true
}

// modelViewerVariablePattern matches a normalized variable under the spelling an
// INI gives it, which may separate its characters with underscores or dots.
func modelViewerVariablePattern(variable string) string {
	return strings.Join(strings.Split(regexp.QuoteMeta(variable), ""), `[_.]*`)
}

func findModelViewerAccumulatorRate(
	sections []modINISection,
	variable string,
	defaults map[string]any,
) (float64, bool) {
	for _, section := range sections {
		if rate, ok := findModelViewerAccumulatorRateInLines(section.Lines, variable, defaults); ok {
			return rate, true
		}
	}
	return 0, false
}

func findModelViewerAccumulatorRateInLines(lines []string, variable string, defaults map[string]any) (float64, bool) {
	token, ok := findModelViewerAccumulatorRateToken(lines, variable)
	if !ok {
		return 0, false
	}
	return resolveModelViewerNumericToken(token, defaults)
}

// findModelViewerAccumulatorRateToken returns X of `$v = $v + X * $dt` unresolved,
// so that a caller can keep a rate variable live instead of its default.
func findModelViewerAccumulatorRateToken(lines []string, variable string) (string, bool) {
	pattern := regexp.MustCompile(
		fmt.Sprintf(
			`(?i)^\$%s\s*=\s*\$%s\s*\+\s*(\$?[\w.-]+)\s*\*\s*\$[\w.]*dt[\w.]*\s*$`,
			modelViewerVariablePattern(variable),
			modelViewerVariablePattern(variable),
		),
	)
	for _, raw := range lines {
		if match := pattern.FindStringSubmatch(strings.TrimSpace(raw)); match != nil {
			return match[1], true
		}
	}
	return "", false
}

func findModelViewerAccumulatorLoop(
	sections []modINISection,
	variable string,
	defaults map[string]any,
) (float64, float64) {
	guardPattern := regexp.MustCompile(
		fmt.Sprintf(`(?i)^if\s+\$%s\s*>\s*(\$?[\w.-]+)\s*$`, modelViewerVariablePattern(variable)),
	)
	resetPattern := regexp.MustCompile(
		fmt.Sprintf(`(?i)^\$%s\s*=\s*(\$?[\w.-]+)\s*$`, modelViewerVariablePattern(variable)),
	)
	for _, section := range sections {
		depth, guardDepth := 0, 0
		wrap := 0.0
		for _, raw := range section.Lines {
			line := strings.TrimSpace(strings.SplitN(raw, ";", 2)[0])
			lower := strings.ToLower(line)
			if strings.HasPrefix(lower, "if ") {
				depth++
				if guardDepth == 0 {
					if match := guardPattern.FindStringSubmatch(line); match != nil {
						if value, ok := resolveModelViewerNumericToken(match[1], defaults); ok && value != 0 {
							wrap, guardDepth = value, depth
						}
					}
				}
				continue
			}

			// Only a direct reset in this guard belongs to its loop; key bindings,
			// nested conditions, and else branches must not supply the start value.
			if guardDepth > 0 && depth == guardDepth && (lower == "endif" || lower == "else" ||
				strings.HasPrefix(lower, "elif ") || strings.HasPrefix(lower, "else if ")) {
				return wrap, 0
			}
			if lower == "endif" {
				depth--
				continue
			}
			if guardDepth == 0 || depth != guardDepth {
				continue
			}
			if match := resetPattern.FindStringSubmatch(line); match != nil &&
				modelViewerNormalizeKey(match[1]) != modelViewerNormalizeKey(variable) {
				if reset, ok := resolveModelViewerNumericToken(match[1], defaults); ok {
					return wrap, reset
				}
			}
		}
		if guardDepth > 0 {
			return wrap, 0
		}
	}
	return 0, 0
}

func findModelViewerAccumulatorWrapInLines(lines []string, variable string, defaults map[string]any) float64 {
	pattern := regexp.MustCompile(fmt.Sprintf(`(?i)^if\s+\$%s\s*>\s*(\$?[\w.-]+)\s*$`, regexp.QuoteMeta(variable)))
	for _, raw := range lines {
		if match := pattern.FindStringSubmatch(strings.TrimSpace(raw)); match != nil {
			value, _ := resolveModelViewerNumericToken(match[1], defaults)
			return value
		}
	}
	return 0
}

func modelViewerComputePoseFPS(
	sections []modINISection,
	poseSection modINISection,
	frameExpression string,
	defaults map[string]any,
) (float64, bool) {
	variable, _, ok := parseModelViewerPhaseExpression(frameExpression)
	if !ok {
		return 0, false
	}
	if fps, ok := findModelViewerAccumulatorRateInLines(poseSection.Lines, variable, defaults); ok && fps > 0 {
		return fps, true
	}
	fps, ok := findModelViewerAccumulatorRate(sections, variable, defaults)
	if !ok || fps <= 0 {
		return 0, false
	}
	return fps, true
}

// Mods that keep the frame accumulator and its wrap in [Present] leave the
// compute pass with only the frame variable. Search the pose section first,
// then every other section so both conventions resolve the same ranges.
func modelViewerPoseFrameLogicLines(poseSection modINISection, sections []modINISection) [][]string {
	lines := make([][]string, 0, len(sections)+1)
	lines = append(lines, poseSection.Lines)
	for _, section := range sections {
		if strings.EqualFold(section.Header, poseSection.Header) && section.Name == poseSection.Name {
			continue
		}
		lines = append(lines, section.Lines)
	}
	return lines
}

func detectModelViewerGIMIShapePoseClips(
	sections []modINISection,
	poseSection modINISection,
	frameExpression string,
	defaults map[string]any,
	names map[string]modelViewerVariableName,
	deformerID string,
	frameCount int,
	diagnostics ...func(string),
) ([]modelViewerPreparedAnimationClip, bool) {
	frameVariable, _, ok := parseModelViewerPhaseExpression(frameExpression)
	if !ok {
		return nil, false
	}
	fps, ok := modelViewerComputePoseFPS(sections, poseSection, frameExpression, defaults)
	if !ok {
		fps = 30
	}
	endVariable, startVariable := "", ""
	endOffset, startOffset := 0.0, 0.0
	explicitRange, hasReset := false, false
	endPattern := regexp.MustCompile(
		fmt.Sprintf(`(?i)^if\s+\$%s\s*>\s*(.+)$`, modelViewerVariablePattern(frameVariable)),
	)
	resetPattern := regexp.MustCompile(fmt.Sprintf(`(?i)^\$%s\s*=\s*(.+)$`, modelViewerVariablePattern(frameVariable)))
	for _, lines := range modelViewerPoseFrameLogicLines(poseSection, sections) {
		depth, rangeDepth := 0, 0
		for _, raw := range lines {
			line := strings.TrimSpace(strings.SplitN(raw, ";", 2)[0])
			lower := strings.ToLower(line)
			if strings.HasPrefix(lower, "if ") {
				depth++
				if !explicitRange {
					if match := endPattern.FindStringSubmatch(line); match != nil {
						explicitRange, rangeDepth = true, depth
						expression := modelViewerComputeRangeClause(match[1])
						var valid bool
						endVariable, endOffset, valid = parseModelViewerComputeRangeToken(expression)
						if !valid {
							return nil, true
						}
					}
				}
				continue
			}

			// A reset belongs to the selected loop guard, not a key binding,
			// state-entry assignment, or the guard's else branch.
			if rangeDepth > 0 && depth == rangeDepth && (lower == "endif" || lower == "else" ||
				strings.HasPrefix(lower, "elif ") || strings.HasPrefix(lower, "else if ")) {
				break
			}
			if lower == "endif" {
				depth--
				continue
			}
			if rangeDepth == 0 {
				continue
			}
			if match := resetPattern.FindStringSubmatch(line); match != nil {
				candidate, offset, valid := parseModelViewerComputeRangeToken(match[1])
				if valid && candidate != frameVariable {
					startVariable, startOffset, hasReset = candidate, offset, true
					break
				}
			}
		}
		if explicitRange {
			break
		}
	}
	if !explicitRange {
		return nil, false
	}
	if !hasReset || endOffset != math.Trunc(endOffset) || startOffset != math.Trunc(startOffset) {
		return nil, true
	}
	ranges := collectModelViewerStateRanges(sections, startVariable, endVariable)
	if len(ranges) == 0 {
		start, end := startOffset, endOffset
		startOK, endOK := true, true
		if startVariable != "" {
			start, startOK = resolveModelViewerNumericToken("$"+startVariable, defaults)
			start += startOffset
		}
		if endVariable != "" {
			end, endOK = resolveModelViewerNumericToken("$"+endVariable, defaults)
			end += endOffset
		}
		if !startOK || !endOK || !validModelViewerComputePoseRange(start, end, frameCount) {
			return nil, true
		}
		clip := buildModelViewerComputeFallbackClip(deformerID, "Pose Animation", int(end-start)+1, fps)
		clip.FrameStart, clip.FrameEnd = int(start), int(end)
		for index := range clip.Frames {
			clip.Frames[index].Index += int(start)
		}
		return []modelViewerPreparedAnimationClip{clip}, true
	}
	var clips []modelViewerPreparedAnimationClip
	for _, value := range sortedModelViewerStateRangeKeys(ranges) {
		rangeValue := ranges[value]
		start, end := float64(rangeValue.start)+startOffset, float64(rangeValue.end)+endOffset
		if !validModelViewerComputePoseRange(start, end, frameCount) {
			for _, diagnostic := range diagnostics {
				diagnostic(
					fmt.Sprintf(
						"Skipped invalid compute pose state range: variable=%q state=%q frameStart=%g frameEnd=%g frameCount=%d",
						rangeValue.variable,
						value,
						start,
						end,
						frameCount,
					),
				)
			}
			continue
		}
		rangeValue.start, rangeValue.end = int(start), int(end)
		stateVariable := rangeValue.variable
		labelName := stateVariable
		if name, exists := names[modelViewerNormalizeKey(stateVariable)]; exists {
			labelName = name.Label
		}
		clip := modelViewerPreparedAnimationClip{
			ID:         deformerID + ":" + value,
			Label:      humanizeModelViewerLabel(labelName) + " " + value,
			DeformerID: deformerID,
			VariableIDs: []string{
				stateVariable,
			},
			FPS:        fps,
			FrameStart: rangeValue.start,
			FrameEnd:   rangeValue.end,
			Loop:       true,
		}
		stateValue, _ := strconv.ParseFloat(value, 64)
		for frame := rangeValue.start; frame <= rangeValue.end; frame++ {
			clip.Frames = append(
				clip.Frames,
				modelViewerPreparedAnimationFrame{
					Index:  frame,
					Time:   float64(frame-rangeValue.start) / fps,
					Values: map[string]any{stateVariable: stateValue},
				},
			)
		}
		clips = append(clips, clip)
	}
	return clips, true
}

// Numeric literals are common in older packed matrix mods; preserve those
// ranges as well as named constants and their constant offsets.
func parseModelViewerComputeRangeToken(expression string) (string, float64, bool) {
	if variable, offset, ok := parseModelViewerPhaseExpression(expression); ok {
		return variable, offset, true
	}
	value, err := strconv.ParseFloat(strings.TrimSpace(expression), 64)
	return "", value, err == nil && !math.IsNaN(value) && !math.IsInf(value, 0)
}

func modelViewerComputeRangeClause(expression string) string {
	if index := strings.IndexAny(expression, "|&"); index >= 0 {
		return strings.TrimSpace(expression[:index])
	}
	return strings.TrimSpace(expression)
}

func validModelViewerComputePoseRange(start, end float64, frameCount int) bool {
	return !math.IsNaN(start) && !math.IsNaN(end) && start == math.Trunc(start) && end == math.Trunc(end) &&
		start >= 0 &&
		end >= start &&
		end < float64(frameCount) &&
		end-start+1 <= maxModelViewerComputePoseFrames
}

type modelViewerStateRange struct {
	variable   string
	start, end int
	hasStart   bool
	hasEnd     bool
}

func collectModelViewerStateRanges(
	sections []modINISection,
	startVariable, endVariable string,
) map[string]modelViewerStateRange {
	output := make(map[string]modelViewerStateRange)
	assignmentRE := regexp.MustCompile(`(?i)^\$([\w.]+)\s*=\s*(-?\d+(?:\.\d+)?)\s*$`)
	type branch struct{ parentVariable, parentValue, variable, value string }
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "Present") {
			continue
		}
		var stack []branch
		for _, raw := range section.Lines {
			line := strings.TrimSpace(strings.SplitN(raw, ";", 2)[0])
			lower := strings.ToLower(line)
			switch {
			case strings.HasPrefix(lower, "if "):
				parentVariable, parentValue := "", ""
				if len(stack) > 0 {
					parentVariable, parentValue = stack[len(stack)-1].variable, stack[len(stack)-1].value
				}
				variable, value := parentVariable, parentValue
				if match := modelViewerStateBranchRE.FindStringSubmatch(line); match != nil {
					variable, value = modelViewerNormalizeKey(match[1]), match[2]
				}
				stack = append(
					stack,
					branch{parentVariable: parentVariable, parentValue: parentValue, variable: variable, value: value},
				)
				continue
			case strings.HasPrefix(lower, "elif ") || strings.HasPrefix(lower, "else if "):
				if len(stack) == 0 {
					continue
				}
				current := &stack[len(stack)-1]
				current.variable, current.value = current.parentVariable, current.parentValue
				if match := modelViewerStateBranchRE.FindStringSubmatch(line); match != nil {
					current.variable, current.value = modelViewerNormalizeKey(match[1]), match[2]
				}
				continue
			case lower == "endif":
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
				continue
			}
			if len(stack) == 0 || stack[len(stack)-1].variable == "" {
				continue
			}
			match := assignmentRE.FindStringSubmatch(line)
			if match == nil {
				continue
			}
			assigned := modelViewerNormalizeKey(match[1])
			number, err := strconv.ParseFloat(match[2], 64)
			if err != nil || math.Trunc(number) != number {
				continue
			}
			current := output[stack[len(stack)-1].value]
			current.variable = stack[len(stack)-1].variable
			switch assigned {
			case startVariable:
				current.start, current.hasStart = int(number), true
			case endVariable:
				current.end, current.hasEnd = int(number), true
			default:
				continue
			}
			output[stack[len(stack)-1].value] = current
		}
	}
	for key, value := range output {
		if !value.hasStart || !value.hasEnd {
			delete(output, key)
		}
	}
	return output
}

func sortedModelViewerStateRangeKeys(ranges map[string]modelViewerStateRange) []string {
	keys := make([]string, 0, len(ranges))
	for key := range ranges {
		keys = append(keys, key)
	}
	sortModelViewerNumericStrings(keys)
	return keys
}

func sortModelViewerNumericStrings(keys []string) {
	sort.Slice(keys, func(i, j int) bool {
		left, leftErr := strconv.ParseFloat(keys[i], 64)
		right, rightErr := strconv.ParseFloat(keys[j], 64)
		if leftErr == nil && rightErr == nil {
			return left < right
		}
		return keys[i] < keys[j]
	})
}
