package modelviewer

import (
	"context"
	"encoding/binary"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/platform"
)

type modelViewerDirectMesh struct {
	id, component, sectionName, ibName string
	ahaHead                            AhaHeadPart
	// commandForm comes from an authored _<form>Sub draw wrapper. It becomes
	// selectable only when the INI draws at least two distinct named forms.
	commandForm      string
	form             string
	positionFile     string
	positionResource string
	geometry         *modelViewerGeometry
	// blend is the buffer holding the bone weights of the position rows, or nil.
	blend                  *modelViewerBlendSource
	motionDraw             MotionDraw
	conditions             ModelViewerDNF
	originalHairOverride   ModelViewerDNF
	zzmiSkinTexture        bool
	zzmiSlotDiffuse        zzmiSlotDiffuse
	zzmiHashTextures       []familyRoleSection
	textureAssignments     []modelViewerDirectTextureAssignment
	matCapParameters       []modelViewerMatCapParameter
	offsetY                float32
	offsetVariants         modelViewerOffsets
	positionAssignments    []modelViewerDirectPositionAssignment
	textureAuthored        bool
	textureDumpInferred    bool
	textureDefaultFile     string
	nonDiffuseTextureFiles []string
	otherStateTextures     []string
	drawTextureResources   []string
	sectionDrawTextures    map[string]bool
	slotTextureCandidates  []modelViewerDirectTextureAssignment
	filterTextures         []modelViewerDirectTextureAssignment
	wwmi                   bool
	partialFilterDiffuse   bool
	// textureChoices are the sibling texture sets the user may pick for a mesh the INI leaves without textures.
	textureChoices []modelViewerDirectTextureChoice
	// hashAtlasCandidates are the hash-replaced texture sets the mesh's draw could use when its INI does not say
	// which, led by the one bindHashImageTextures gave it. refineWwmiHashAtlases matches them to the mesh's UVs.
	hashAtlasCandidates []hashAtlasCandidate
	indexCount          int
	drawSource          *DrawSource
}

type modelViewerDirectTextureAssignment struct {
	role        string
	resource    string
	file        string
	textureSlot int
	authored    bool
	conditions  ModelViewerDNF
	// borrowed marks a texture of a sibling part that releaseBorrowedSiblingTextures takes off again.
	borrowed bool
}

type modelViewerDirectTextureChoice struct {
	source      string
	assignments []modelViewerDirectTextureAssignment
}

type hashAtlasCandidate struct {
	diffuse, light string
}

type modelViewerDirectPositionAssignment struct {
	conditions  ModelViewerDNF
	sourcePath  string
	stride      int
	sourceBytes int64
}

func addModelViewerConditionVariables(output map[string]bool, dnf ModelViewerDNF) {
	for _, group := range dnf {
		for _, clause := range group {
			output[modelViewerNormalizeKey(clause.Var)] = true
		}
	}
}

func modelViewerDirectGatingVariables(transport *ModelViewerTransport) map[string]bool {
	output := make(map[string]bool)
	addDNF := func(dnf ModelViewerDNF) { addModelViewerConditionVariables(output, dnf) }
	for _, mesh := range transport.Meshes {
		addDNF(mesh.Conditions)
		addDNF(mesh.OriginalHairOverride)
		for _, offset := range mesh.OffsetVariants {
			addDNF(offset.Conditions)
		}
		for _, variants := range mesh.textureVariantLists() {
			for _, variant := range variants {
				addDNF(variant.Conditions)
			}
		}
		for _, parameter := range mesh.MatCapParameters {
			addDNF(parameter.Conditions)
		}
		for _, variant := range mesh.PositionVariants {
			addDNF(variant.Conditions)
		}
	}
	for _, face := range transport.FaceTextures {
		for _, variant := range face.Variants {
			addDNF(variant.Conditions)
		}
	}
	for _, morph := range transport.FaceMorphs {
		for _, variant := range morph.Variants {
			addDNF(variant.Conditions)
		}
	}
	for _, override := range transport.bangOverrides {
		addDNF(override.conditions)
	}
	return output
}

func modelViewerVariableIsGating(variable ModelViewerVariable, gating map[string]bool) bool {
	return gating[modelViewerNormalizeKey(variable.ID)]
}

func buildModelViewerDirectMeshes(
	iniPath, assetPath string,
	sections []modINISection,
) ([]modelViewerDirectMesh, []modelViewerTextureBinding, []modelViewerResource, []modelViewerShapeKey, error) {
	return buildModelViewerDirectMeshesAt(
		iniPath,
		filepath.Dir(iniPath),
		assetPath,
		sections,
		newModelViewerBufferCache(context.Background()),
		nil,
	)
}

func buildModelViewerDirectMeshesAt(
	iniPath, modDir, assetPath string,
	sections []modINISection,
	cache *modelViewerBufferCache,
	timing *modelViewerMeshBuildTiming,
) ([]modelViewerDirectMesh, []modelViewerTextureBinding, []modelViewerResource, []modelViewerShapeKey, error) {
	resources := resolveModelViewerEffectiveResourcesAt(
		modDir,
		modDir,
		sections,
		collectModelViewerResources(sections),
		cache,
	)
	profile, _ := matchModelViewerProfile(sections, "", hasModelViewerWWMIBuffers(resources))
	meshes, bindings, resources, shapes, _, err := buildModelViewerDirectMeshesPrepared(
		iniPath, modDir, assetPath, sections, profile, resources, nil, modelViewerConditionVariables{}, cache, timing,
	)
	return meshes, bindings, resources, shapes, err
}

// buildModelViewerDirectMeshesPrepared builds the meshes of one INI. siblingTextures are the textures that
// texture-only INIs in the same folder replace; their dump-named files bind to the meshes of the IB they name, ahead
// of the slot and name guesses.
func buildModelViewerDirectMeshesPrepared(
	iniPath, modDir, assetPath string,
	sections []modINISection,
	profile ModelViewerMaterialProfile,
	resources, siblingTextures []modelViewerResource,
	variables modelViewerConditionVariables,
	cache *modelViewerBufferCache,
	timing *modelViewerMeshBuildTiming,
) ([]modelViewerDirectMesh, []modelViewerTextureBinding, []modelViewerResource, []modelViewerShapeKey, []ModelViewerStateRule, error) {
	local := collectModelViewerDefaultVariables(sections)
	if len(variables.defaults) > 0 {
		maps.Copy(local, variables.defaults)
		maps.Copy(local, modelViewerOverlayInitialState(sections))
	}
	variables.defaults = local
	textures := collectModelViewerTextureBindings(sections, variables.defaults, profile)
	scanned, bufferRules, scanErr := buildModelViewerDirectScannedMeshesPrepared(
		iniPath,
		modDir,
		sections,
		profile,
		variables,
		resources,
		siblingTextures,
		cache,
		timing,
	)
	if scanErr != nil {
		return nil, nil, nil, nil, nil, scanErr
	}
	if len(scanned) > 0 {
		return scanned, textures, resources, collectModelViewerShapeKeys(
			cache.source,
			sections,
			resources,
			modDir,
		), bufferRules, nil
	}
	output, legacyErr := buildModelViewerLegacyMeshes(modelViewerLegacyBuild{
		iniPath:   iniPath,
		modDir:    modDir,
		assetPath: assetPath,
		profile:   profile,
		sections:  sections,
		resources: resources,
		siblings:  siblingTextures,
		variables: variables,
		textures:  textures,
		cache:     cache,
		timing:    timing,
	})
	if legacyErr != nil {
		return nil, nil, nil, nil, nil, legacyErr
	}
	return output, textures, resources, collectModelViewerShapeKeys(cache.source, sections, resources, modDir), nil, nil
}

// modelViewerLegacyBuild carries the shared inputs of the legacy mesh build.
type modelViewerLegacyBuild struct {
	iniPath   string
	modDir    string
	assetPath string
	profile   ModelViewerMaterialProfile
	sections  []modINISection
	resources []modelViewerResource
	siblings  []modelViewerResource
	variables modelViewerConditionVariables
	textures  []modelViewerTextureBinding
	cache     *modelViewerBufferCache
	timing    *modelViewerMeshBuildTiming
}

// buildModelViewerLegacyMeshes handles the implicit-group fallback. Electron's
// component resolver can still construct a draw group when an override supplies
// only an IB and the vertex buffers are discoverable by resource family, so this
// path stays reachable even though the scanned path handles every explicit case.
func buildModelViewerLegacyMeshes(build modelViewerLegacyBuild) ([]modelViewerDirectMesh, error) {
	iniPath, modDir, assetPath := build.iniPath, build.modDir, build.assetPath
	sections, resources, variables := build.sections, build.resources, build.variables
	textures, cache, timing := build.textures, build.cache, build.timing
	legacyStartedAt := time.Now()
	layoutName := modelViewerDrawVertexMihoyo
	for _, resource := range resources {
		if typed := parseModelViewerWwmiResourceName(resource.Name); typed != nil && typed.Kind == "vector" {
			layoutName = modelViewerDrawVertexWWMI
			break
		}
	}
	colors := build.profile.traits().vertexColors
	groupsStartedAt := time.Now()
	groups, err := collectModelViewerBufferGroups(modDir, layoutName, resources, cache, nil)
	if timing != nil {
		timing.GroupsMs += time.Since(groupsStartedAt).Milliseconds()
	}
	if err != nil {
		return nil, err
	}
	conditionVariables := buildModelViewerConditionVariables(sections, variables)
	legacyScanStartedAt := time.Now()
	resourceConditions := collectModelViewerDirectResourceConditions(sections, conditionVariables)
	draws := collectModelViewerDrawBindings(sections, variables.defaults)
	ibs := collectModelViewerIBResources(resources, groups, sections, textures, draws)
	if timing != nil {
		timing.LegacyScanMs += time.Since(legacyScanStartedAt).Milliseconds()
	}
	var output []modelViewerDirectMesh
	type legacyPreparedDraw struct {
		section string
		draw    modelViewerDrawInstruction
	}
	type legacyPreparedIB struct {
		ib           modelViewerIbResource
		ibPath       string
		ibFormat     string
		group        *modelViewerBufferGroup
		layout       modelViewerFmtLayout
		indices      []uint32
		surfaceFiles map[string][32]byte
		draws        []legacyPreparedDraw
	}
	ahaSections := ahaHeadSections(sections)
	var prepared []legacyPreparedIB
	drawTotal := 0
	legacyPrepareStartedAt := time.Now()
	for _, ib := range ibs {
		var group *modelViewerBufferGroup
		for index := range groups {
			if modelViewerKeyMatches(groups[index].Key, ib.Key, true) {
				group = &groups[index]
				break
			}
		}
		if group == nil {
			for index := range groups {
				if modelViewerKeyMatches(groups[index].Key, ib.Key, false) {
					group = &groups[index]
					break
				}
			}
		}
		if group == nil {
			continue
		}
		localFMT := filepath.Join(
			modDir,
			strings.TrimSuffix(filepath.Base(ib.Filename), filepath.Ext(ib.Filename))+".fmt",
		)
		fmtKey := fmt.Sprintf("%s|%s|%s|%d|%s|%s", modDir, assetPath, ib.Filename, group.Stride, layoutName, ib.Format)
		layout, loadErr := cache.fmtLayout(fmtKey, func() (modelViewerFmtLayout, error) {
			info, err := cache.source.probe(localFMT)
			if assetPath != "" || err == nil && info.Mode().IsRegular() {
				return loadModelViewerFmt(cache.source, modDir, assetPath, ib, group.Stride, layoutName)
			}
			return modelViewerFmtLayout{}, fmt.Errorf("asset layout path is not configured")
		})
		if loadErr != nil {
			layout, loadErr = inferModelViewerFmtLayout(*group, resources, layoutName, ib.Format)
			if loadErr != nil {
				continue
			}
			if len(ahaSections) > 0 && group.texcoordStride > 0 {
				for _, binding := range draws {
					if ahaSections[binding.SectionName] == AhaFace &&
						modelViewerNormalizeKey(binding.IBResourceName) == modelViewerNormalizeKey(ib.Name) {
						setAhaFaceLayout(&layout, group.Stride-group.texcoordStride)
						break
					}
				}
			}
		}
		ibPath := filepath.Join(modDir, filepath.FromSlash(ib.Filename))
		ibFormat := lo.CoalesceOrEmpty(ib.Format, layout.IndexFormat)
		indices, readErr, decodeErr := cache.indexBuffer(ibPath, ibFormat)
		if readErr != nil || decodeErr != nil {
			continue
		}
		positionFiles := group.SourceFiles
		if len(positionFiles) > 1 {
			positionFiles = positionFiles[:1]
		}
		surfaceFiles, sourceErr := cache.surfaceSourceFiles(modDir, ibPath, ibFormat, positionFiles...)
		if sourceErr != nil {
			return nil, sourceErr
		}
		var ibDraws []legacyPreparedDraw
		for _, binding := range draws {
			if modelViewerNormalizeKey(binding.IBResourceName) == modelViewerNormalizeKey(ib.Name) {
				for _, draw := range binding.Draws {
					ibDraws = append(ibDraws, legacyPreparedDraw{section: binding.SectionName, draw: draw})
				}
			}
		}
		if len(ibDraws) == 0 {
			ibDraws = append(
				ibDraws,
				legacyPreparedDraw{draw: modelViewerDrawInstruction{IBResourceName: ib.Name, IndexCount: len(indices)}},
			)
		}
		drawTotal += len(ibDraws)
		if drawTotal > maxModelViewerDraws {
			return nil, infra.ContractError(
				fmt.Sprintf("Mod has too many draws (%d; limit %d).", drawTotal, maxModelViewerDraws),
			)
		}
		prepared = append(
			prepared,
			legacyPreparedIB{
				ib:           ib,
				ibPath:       ibPath,
				ibFormat:     ibFormat,
				group:        group,
				layout:       layout,
				indices:      indices,
				surfaceFiles: surfaceFiles,
				draws:        ibDraws,
			},
		)
	}
	if timing != nil {
		timing.LegacyPrepareMs += time.Since(legacyPrepareStartedAt).Milliseconds()
	}
	// Per-draw geometry extraction runs in parallel; results are reassembled in
	// the original ib+draw order so mesh output stays identical to the serial pass.
	type legacyTask struct {
		entry     legacyPreparedIB
		draw      legacyPreparedDraw
		drawIndex int
	}
	var tasks []legacyTask
	for _, entry := range prepared {
		for drawIndex, drawEntry := range entry.draws {
			tasks = append(tasks, legacyTask{entry: entry, draw: drawEntry, drawIndex: drawIndex})
		}
	}
	legacyExtractStartedAt := time.Now()
	taskMeshes := make([]modelViewerDirectMesh, len(tasks))
	taskValid := make([]bool, len(tasks))
	buildLegacyMesh := func(task legacyTask) (modelViewerDirectMesh, bool) {
		end := task.draw.draw.StartIndex + task.draw.draw.IndexCount
		if task.draw.draw.StartIndex < 0 || end > len(task.entry.indices) {
			return modelViewerDirectMesh{}, false
		}
		active := make([]uint32, 0, task.draw.draw.IndexCount)
		for _, index := range task.entry.indices[task.draw.draw.StartIndex:end] {
			value := int64(index) + int64(task.draw.draw.BaseVertex)
			if value >= 0 {
				active = append(active, uint32(value))
			}
		}
		if layoutName == "wwmi" {
			reverseModelViewerTriangleWinding(active)
		}
		geoKey := fmt.Sprintf(
			"%s|%d|%s|%s|%s|%d|%d|%d",
			strings.Join(task.entry.group.SourceFiles, "|"),
			task.entry.group.Stride,
			modelViewerLayoutKey(task.entry.layout),
			filepath.Join(modDir, filepath.FromSlash(task.entry.ib.Filename)),
			lo.CoalesceOrEmpty(task.entry.ib.Format, task.entry.layout.IndexFormat),
			task.draw.draw.StartIndex,
			task.draw.draw.IndexCount,
			task.draw.draw.BaseVertex,
		)
		geometry, geometryErr := cache.geometry(geoKey, func() (*modelViewerGeometry, error) {
			geometry, err := extractModelViewerGeometry(
				task.entry.group.VB,
				task.entry.group.Stride,
				task.entry.layout,
				active,
				modelViewerGeometryOptions{
					includeTangents: true,
					includeColors:   colors || ahaSections[task.draw.section] == AhaFace,
					compact:         true,
				},
				nil,
			)
			if err != nil || geometry == nil {
				return geometry, err
			}
			geometry.surfaceFiles = task.entry.surfaceFiles
			for _, coords := range [][]float32{geometry.Texcoord0, geometry.Texcoord1} {
				for offset := 1; offset < len(coords); offset += 2 {
					coords[offset] = 1 - coords[offset]
				}
			}
			return geometry, nil
		})
		if geometryErr != nil || geometry == nil {
			return modelViewerDirectMesh{}, false
		}
		conditions := modelViewerConditionsToDNF(task.draw.draw.Conditions, conditionVariables)
		if assigned, exists := resourceConditions[modelViewerNormalizeKey(task.entry.ib.Name)]; exists {
			conditions = modelViewerDNFAnd(conditions, assigned)
		}
		// Electron names meshes after the TextureOverride section (displayName),
		// not the IB resource key.
		component := task.draw.section
		if component == "" {
			component = task.entry.ib.Name
		}
		id := modelViewerNormalizeKey(
			filepath.Base(iniPath),
		) + ":" + modelViewerNormalizeKey(
			component,
		) + ":" + strconv.Itoa(
			task.drawIndex,
		)
		positionFile := task.entry.group.VBFilename
		if len(task.entry.group.SourceFiles) > 0 {
			positionFile = task.entry.group.SourceFiles[0]
		}
		mesh := modelViewerDirectMesh{
			id:           id,
			component:    component,
			sectionName:  task.draw.section,
			ahaHead:      ahaSections[task.draw.section],
			ibName:       task.entry.ib.Name,
			positionFile: positionFile,
			geometry:     geometry,
			conditions:   conditions,
		}
		if group := task.entry.group; group.BlendFile != "" &&
			modelViewerBlendStride(group.BlendStride, group.BlendWWMI) {
			if path, ok := cache.modBufferPath(modDir, group.BlendFile); ok {
				mesh.blend = &modelViewerBlendSource{
					path:    path,
					palette: strings.ToLower(filepath.ToSlash(group.BlendFile)) + "#0",
					stride:  group.BlendStride,
					wwmi:    group.BlendWWMI,
				}
				if group.BlendWWMI {
					mesh.blend.palette = wwmiComponentPalette(mesh.blend.palette, component)
				}
			}
		}
		// A draw without an override section has no INI line to hook, and a
		// dropped index would shift mesh faces off the draw's triangles.
		if task.draw.section != "" && len(active) == task.draw.draw.IndexCount {
			mesh.drawSource = &DrawSource{
				INIPath:    iniPath,
				Section:    task.draw.section,
				IB:         task.entry.ib.Name,
				IBPath:     task.entry.ibPath,
				IBFormat:   task.entry.ibFormat,
				StartIndex: task.draw.draw.StartIndex,
				IndexCount: task.draw.draw.IndexCount,
				BaseVertex: task.draw.draw.BaseVertex,
				Auto:       task.draw.draw.Auto,
				Reversed:   layoutName == "wwmi",
			}
		}
		return mesh, true
	}
	if workers := min(len(tasks), runtime.GOMAXPROCS(0)); workers > 1 {
		work := make(chan int)
		var workerGroup sync.WaitGroup
		for range workers {
			workerGroup.Add(1)
			go func() {
				defer workerGroup.Done()
				for taskIndex := range work {
					taskMeshes[taskIndex], taskValid[taskIndex] = buildLegacyMesh(tasks[taskIndex])
				}
			}()
		}
		for taskIndex := range tasks {
			work <- taskIndex
		}
		close(work)
		workerGroup.Wait()
	} else {
		for taskIndex := range tasks {
			taskMeshes[taskIndex], taskValid[taskIndex] = buildLegacyMesh(tasks[taskIndex])
		}
	}
	if timing != nil {
		timing.LegacyExtractMs += time.Since(legacyExtractStartedAt).Milliseconds()
	}
	for taskIndex := range tasks {
		if taskValid[taskIndex] {
			output = append(output, taskMeshes[taskIndex])
		}
	}
	// Draw numbers restart with each index buffer, so a section drawing over
	// several, such as one per animation frame, would repeat an ID. The suffix
	// cannot meet a draw number, so unique IDs saved before stay as they were.
	usedIDs := make(map[string]bool, len(output))
	for meshIndex := range output {
		id := output[meshIndex].id
		for suffix := 1; usedIDs[id]; suffix++ {
			id = output[meshIndex].id + "-" + strconv.Itoa(suffix)
		}
		usedIDs[id] = true
		output[meshIndex].id = id
	}
	if err := attachModelViewerDirectPositionOverrides(
		output,
		sections,
		resources,
		modDir,
		conditionVariables,
		cache,
	); err != nil {
		return nil, err
	}
	attachFamilyAndStemTextures(output, sections, resources, conditionVariables)
	attachIbComponentDumpTextures(output, sections, slices.Concat(resources, build.siblings))
	bindHashImageTextures(cache.source, output, sections, resources, modDir, conditionVariables)
	attachWwmiDumpTextures(output, resources, newWwmiTextureInspector(cache.source, modDir))
	releaseBorrowedSiblingTextures(output)
	for meshIndex := range output {
		output[meshIndex].conditions = normalizeModelViewerDNFWithDomains(
			output[meshIndex].conditions,
			conditionVariables.domains,
		)
		normalizeModelViewerTextureAssignments(&output[meshIndex], conditionVariables.domains)
		for assignmentIndex := range output[meshIndex].positionAssignments {
			output[meshIndex].positionAssignments[assignmentIndex].conditions = normalizeModelViewerDNFWithDomains(
				output[meshIndex].positionAssignments[assignmentIndex].conditions,
				conditionVariables.domains,
			)
		}
	}
	if timing != nil {
		timing.LegacyMs += time.Since(legacyStartedAt).Milliseconds()
	}
	return output, nil
}

func collectModelViewerIBResources(
	resources []modelViewerResource,
	groups []modelViewerBufferGroup,
	sections []modINISection,
	textureBindings []modelViewerTextureBinding,
	drawBindings []modelViewerDrawBinding,
) []modelViewerIbResource {
	keys := sortedModelViewerGroupKeys(groups)
	shaderInputs := modelViewerShaderInputResources(sections)
	var output []modelViewerIbResource
	seen := make(map[string]bool)
	for _, resource := range resources {
		filename := strings.TrimSpace(resource.Filename)
		nameKey := strings.ToLower(resource.Name)
		extension := strings.ToLower(filepath.Ext(filename))
		isIndexBuffer := extension == ".ib" || strings.HasSuffix(nameKey, "ib") ||
			strings.Contains(nameKey, "indexbuffer") ||
			strings.Contains(strings.ToUpper(resource.Format), "UINT") &&
				!shaderInputs[modelViewerNormalizeKey(resource.Name)]
		if filename == "" || !isIndexBuffer {
			continue
		}
		identity := modelViewerNormalizeKey(resource.Name + ":" + filename)
		if seen[identity] {
			continue
		}
		seen[identity] = true
		stem := strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename))
		ib := modelViewerIbResource{
			Name:     resource.Name,
			Filename: filename,
			Format:   resource.Format,
			Key:      modelViewerBestKeyForIB(stem, resource.Name, keys),
		}
		for _, binding := range drawBindings {
			if modelViewerNormalizeKey(binding.IBResourceName) == modelViewerNormalizeKey(resource.Name) &&
				binding.OverrideHash != "" {
				ib.OverrideHashes = appendUniqueModelViewer(ib.OverrideHashes, binding.OverrideHash)
			}
		}
		for _, binding := range textureBindings {
			if modelViewerNormalizeKey(binding.IBResourceName) == modelViewerNormalizeKey(resource.Name) &&
				binding.OverrideHash != "" {
				ib.OverrideHashes = appendUniqueModelViewer(ib.OverrideHashes, binding.OverrideHash)
			}
		}
		if len(ib.OverrideHashes) > 0 {
			ib.OverrideHash = ib.OverrideHashes[0]
		}
		output = append(output, ib)
	}
	return output
}

// modelViewerShaderInputResources lists the resources bound to shader slots and
// never as an index buffer, such as WWMI's blend remap and shape key tables,
// whose UINT format alone does not make them index buffers.
func modelViewerShaderInputResources(sections []modINISection) map[string]bool {
	inputs := make(map[string]bool)
	indexBuffers := make(map[string]bool)
	for _, section := range sections {
		for _, raw := range section.Lines {
			left, right, ok := modini.AssignmentParts(modini.WithoutInlineComment(raw))
			resource := modelViewerResourceToken(right)
			if !ok || resource == "" {
				continue
			}
			target := strings.ToLower(modelViewerAssignmentTarget(left))
			switch {
			case target == "ib":
				indexBuffers[modelViewerNormalizeKey(resource)] = true
			case modelViewerShaderSlotRE.MatchString(target):
				inputs[modelViewerNormalizeKey(resource)] = true
			}
		}
	}
	for key := range indexBuffers {
		delete(inputs, key)
	}
	return inputs
}

func inferModelViewerFmtLayout(
	group modelViewerBufferGroup,
	resources []modelViewerResource,
	layoutName, indexFormat string,
) (modelViewerFmtLayout, error) {
	layout := modelViewerFmtLayout{Stride: group.Stride, Topology: "trianglelist", IndexFormat: indexFormat}
	if layout.IndexFormat == "" {
		layout.IndexFormat = "DXGI_FORMAT_R32_UINT"
	}
	if layoutName == "wwmi" {
		byKind := make(map[string]modelViewerResource)
		for _, resource := range resources {
			typed := parseModelViewerWwmiResourceName(resource.Name)
			if typed == nil || !modelViewerKeyMatches(typed.Key, group.Key, true) {
				continue
			}
			byKind[typed.Kind] = resource
		}
		offset, texcoordOffset := 0, -1
		for _, kind := range []string{"position", "vector", "blend", "color", "texcoord"} {
			resource, exists := byKind[kind]
			if !exists {
				continue
			}
			switch kind {
			case "position":
				layout.Elements = append(
					layout.Elements,
					modelViewerFmtElement{
						SemanticName:      "POSITION",
						Format:            "DXGI_FORMAT_R32G32B32_FLOAT",
						AlignedByteOffset: offset,
						InputSlotClass:    "per-vertex",
					},
				)
			case "vector":
				layout.Elements = append(
					layout.Elements,
					modelViewerFmtElement{
						SemanticName: "NORMAL",
						Format:       lo.CoalesceOrEmpty(resource.Format, "DXGI_FORMAT_R8G8B8A8_SNORM"),
						// WWMI packs the tangent before the normal and bitangent sign.
						AlignedByteOffset: offset + 4,
						InputSlotClass:    "per-vertex",
					},
				)
			case "texcoord":
				texcoordOffset = offset
			case "color":
				layout.Elements = append(layout.Elements, modelViewerFmtElement{
					SemanticName: "COLOR", Format: lo.CoalesceOrEmpty(resource.Format, "DXGI_FORMAT_R8G8B8A8_UNORM"),
					AlignedByteOffset: offset, InputSlotClass: "per-vertex",
				})
			}
			offset += resource.Stride
		}
		if texcoordOffset >= 0 {
			layout.Elements = append(
				layout.Elements,
				modelViewerFmtElement{
					SemanticName:      "TEXCOORD",
					Format:            "DXGI_FORMAT_R16G16_FLOAT",
					AlignedByteOffset: texcoordOffset,
					InputSlotClass:    "per-vertex",
				},
			)
		}
	} else {
		positionStride, blendStride, texcoordStride := 0, 0, 0
		for _, resource := range resources {
			typed := parseModelViewerMihoyoResourceName(resource.Name)
			if typed == nil || !modelViewerKeyMatches(typed.Key, group.Key, true) {
				continue
			}
			switch typed.Kind {
			case "position":
				positionStride = resource.Stride
			case "blend":
				blendStride = resource.Stride
			case "texcoord":
				texcoordStride = resource.Stride
			}
		}
		if positionStride == 0 {
			positionStride = group.Stride
		}
		if texcoordStride == 0 && isModelViewerPackedObjectStride(group.Stride) &&
			modelViewerPositionLooksPackedObject(group.VB, group.Stride) {
			return modelViewerPackedObjectLayout(indexFormat, group.Stride), nil
		}
		layout.Elements = append(
			layout.Elements,
			modelViewerFmtElement{
				SemanticName:      "POSITION",
				Format:            "DXGI_FORMAT_R32G32B32_FLOAT",
				AlignedByteOffset: 0,
				InputSlotClass:    "per-vertex",
			},
		)
		if positionStride >= 40 && detectModelViewerPositionFrame(group.VB, group.Stride) {
			layout.Elements = append(
				layout.Elements,
				modelViewerFmtElement{
					SemanticName:      "NORMAL",
					Format:            "DXGI_FORMAT_R32G32B32_FLOAT",
					AlignedByteOffset: 12,
					InputSlotClass:    "per-vertex",
				},
				modelViewerFmtElement{
					SemanticName:      "TANGENT",
					Format:            "DXGI_FORMAT_R32G32B32A32_FLOAT",
					AlignedByteOffset: 24,
					InputSlotClass:    "per-vertex",
				},
			)
		}
		if texcoordStride > 0 {
			baseOffset := positionStride + blendStride
			uvOffset, uvFormat := detectModelViewerUVBest(group.VB, group.Stride, baseOffset, texcoordStride)
			layout.Elements = append(
				layout.Elements,
				modelViewerFmtElement{
					SemanticName:      "TEXCOORD",
					Format:            uvFormat,
					AlignedByteOffset: uvOffset,
					InputSlotClass:    "per-vertex",
				},
			)
			appendModelViewerMihoyoColor(&layout, baseOffset, uvOffset)
		}
	}
	if findModelViewerElement(layout, "POSITION", -1) == nil {
		return layout, fmt.Errorf("could not infer vertex layout for %s", group.Key)
	}
	return layout, nil
}

func appendModelViewerMihoyoColor(layout *modelViewerFmtLayout, texcoordOffset, uvOffset int) {
	var format string
	switch uvOffset - texcoordOffset {
	case 4:
		format = "DXGI_FORMAT_R8G8B8A8_UNORM"
	case 16:
		format = "DXGI_FORMAT_R32G32B32A32_FLOAT"
	default:
		return
	}
	layout.Elements = append(layout.Elements, modelViewerFmtElement{
		SemanticName:      "COLOR",
		Format:            format,
		AlignedByteOffset: texcoordOffset,
		InputSlotClass:    "per-vertex",
	})
}

func buildModelViewerDirectMeshPayload(
	mesh modelViewerDirectMesh,
	textures []modelViewerTextureBinding,
	availableTextures map[string]modelViewerTexturePayload,
	shapeKeys []modelViewerShapeKey,
	cache *modelViewerBufferCache,
) (ModelViewerMeshTransport, modelViewerMeshPayload) {
	item := ModelViewerMeshTransport{
		ID:                  mesh.id,
		AhaHead:             mesh.ahaHead,
		Component:           mesh.component,
		Form:                mesh.form,
		OffsetY:             mesh.offsetY,
		OffsetVariants:      mesh.offsetVariants,
		Conditions:          mesh.conditions,
		TextureVariants:     []ModelViewerTextureVariant{},
		NormalMapVariants:   []ModelViewerTextureVariant{},
		LightMapVariants:    []ModelViewerTextureVariant{},
		MaterialMapVariants: []ModelViewerTextureVariant{},
		CutoutMapVariants:   []ModelViewerTextureVariant{},
		ShapeTargets:        []ModelViewerShapeTarget{},
		PositionVariants:    []ModelViewerPositionVariant{},
		MatCapParameters:    mesh.matCapParameters,
	}
	item.OriginalHairOverride = mesh.originalHairOverride
	payload := modelViewerMeshPayload{
		Positions:     mesh.geometry.Position,
		Normals:       mesh.geometry.Normal,
		Tangents:      mesh.geometry.Tangent,
		UVs:           mesh.geometry.Texcoord0,
		UVs1:          mesh.geometry.Texcoord1,
		Colors:        modelViewerColorBytes(mesh.geometry.Color0),
		Indices:       mesh.geometry.Indices,
		SourceIndices: mesh.geometry.SourceIndices,
	}
	if blend := readModelViewerMeshBlend(cache, mesh.blend, mesh.geometry.SourceIndices,
		len(mesh.geometry.Position)/3); blend != nil {
		payload.Blend, item.BlendPalette = blend, mesh.blend.palette
		if mesh.motionDraw.Hash != "" {
			item.MotionDraws = []MotionDraw{mesh.motionDraw}
		}
	}
	if len(mesh.positionAssignments) > 0 {
		for _, assignment := range mesh.positionAssignments {
			if assignment.sourcePath == "" || assignment.stride <= 0 || assignment.sourceBytes <= 0 ||
				len(assignment.conditions) == 0 {
				continue
			}
			item.PositionVariants = append(
				item.PositionVariants,
				ModelViewerPositionVariant{Conditions: assignment.conditions},
			)
			payload.PositionSources = append(payload.PositionSources, assignment)
		}
	}
	authoredRoles := applyModelViewerTextureAssignments(&item, mesh.textureAssignments, availableTextures)
	if mesh.zzmiSlotDiffuse == zzmiSlotDiffusePartial || mesh.partialFilterDiffuse {
		item.TexKey = nil
	}
	for _, choice := range mesh.textureChoices {
		var set ModelViewerMeshTransport
		applyModelViewerTextureAssignments(&set, choice.assignments, availableTextures)
		if set.TexKey == nil && len(set.TextureVariants) == 0 {
			continue
		}
		item.TextureChoices = append(item.TextureChoices, ModelViewerTextureChoice{
			Source: choice.source, TexKey: set.TexKey, TextureVariants: set.TextureVariants,
			NormalMapKey: set.NormalMapKey, NormalMapVariants: set.NormalMapVariants,
			LightMapKey: set.LightMapKey, LightMapVariants: set.LightMapVariants,
			MaterialMapKey: set.MaterialMapKey, MaterialMapVariants: set.MaterialMapVariants,
		})
	}
	for _, binding := range textures {
		if modelViewerNormalizeKey(binding.IBResourceName) != modelViewerNormalizeKey(mesh.ibName) {
			continue
		}
		if mesh.sectionName != "" && !strings.EqualFold(binding.SectionName, mesh.sectionName) {
			continue
		}
		candidates := append([]string(nil), binding.TextureResourceNames...)
		candidates = appendUniqueModelViewer(candidates, binding.DiffuseResourceName)
		sort.Strings(candidates)
		bestByRole := make(map[string]string)
		for _, name := range candidates {
			if mesh.textureBoundOnAnotherDraw(name) {
				continue
			}
			key := modelViewerNormalizeKey(name)
			role := binding.TextureRoles[key]
			if role == "" {
				role = classifyModelViewerTextureRole(name)
			}
			if authoredRoles[role] || role == "diffuse" && mesh.zzmiSlotDiffuse != zzmiSlotDiffuseNone ||
				meshTextureBelongsToOtherState(&mesh, name) {
				continue
			}
			if available, ok := availableTextures[key]; !ok || available.Role != role {
				continue
			}
			existing := bestByRole[role]
			if existing == "" || modelViewerTextureNamePriority(name) > modelViewerTextureNamePriority(existing) {
				bestByRole[role] = name
			}
		}
		for role, name := range bestByRole {
			key := availableTextures[modelViewerNormalizeKey(name)].Key
			switch role {
			case "diffuse":
				item.TexKey = lo.ToPtr(key)
			case "normal_map":
				item.NormalMapKey = lo.ToPtr(key)
			case "light_map":
				item.LightMapKey = lo.ToPtr(key)
			case "material_map":
				item.MaterialMapKey = lo.ToPtr(key)
			}
		}
		break
	}
	ownDiffuse := item.TexKey != nil || len(item.TextureVariants) > 0
	if !ownDiffuse && len(item.TextureChoices) == 1 {
		ApplyTextureChoice(&item, TextureChoiceOf(&item), &item.TextureChoices[0])
	}
	if ownDiffuse || len(item.TextureChoices) < 2 {
		item.TextureChoices = nil
	}
	for _, shapeKey := range shapeKeys {
		matched := false
		for _, prefix := range shapeKey.TargetMeshPrefixes {
			if modelViewerKeyMatches(prefix, mesh.component, false) {
				matched = true
				break
			}
		}
		if !matched && len(shapeKey.TargetMeshPrefixes) == 0 && shapeKey.BasePath != "" && mesh.positionFile != "" {
			positionPath := mesh.positionFile
			if !filepath.IsAbs(positionPath) {
				positionPath = filepath.Join(shapeKey.modDir, filepath.FromSlash(positionPath))
			}
			matched = platform.SamePathFold(shapeKey.BasePath, positionPath)
		}
		if !matched {
			continue
		}
		for _, dimension := range shapeKey.Dimensions {
			var high []float32
			var highErr error
			if dimension.Sparse {
				high, highErr = readModelViewerSparseShapePositions(cache, dimension, mesh.geometry)
			} else {
				high, highErr = readModelViewerShapePositions(
					cache,
					dimension.BiggerPath,
					shapeKey.VertexStride,
					mesh.geometry.SourceIndices,
					mesh.geometry.VertexCount,
				)
			}
			var low []float32
			var lowErr error
			if dimension.Mode == modelViewerMidpointPairMode {
				low = mesh.geometry.Position
				if dimension.SmallerPath != "" {
					low, lowErr = readModelViewerShapePositions(
						cache,
						dimension.SmallerPath,
						shapeKey.VertexStride,
						mesh.geometry.SourceIndices,
						mesh.geometry.VertexCount,
					)
				}
			}
			if highErr != nil || lowErr != nil {
				continue
			}
			// A sparse key usually touches few of a large mod's draws.
			if dimension.Sparse && slices.Equal(high, mesh.geometry.Position) {
				continue
			}
			target := ModelViewerShapeTarget{
				Var:     dimension.VariableID,
				Mode:    dimension.Mode,
				Divisor: dimension.Divisor,
			}
			if dimension.wave != nil {
				// Each target owns its copy because public names are remapped in place.
				wave := *dimension.wave
				wave.When = cloneModelViewerDNF(wave.When)
				target.Wave = &wave
			}
			item.ShapeTargets = append(item.ShapeTargets, target)
			payload.ShapePositions = append(payload.ShapePositions, high)
			payload.ShapeLowPositions = append(payload.ShapeLowPositions, low)
		}
	}
	return item, payload
}

// applyModelViewerTextureAssignments puts the textures of assignments that loaded into item's slots and returns the
// roles they fill.
func applyModelViewerTextureAssignments(
	item *ModelViewerMeshTransport,
	assignments []modelViewerDirectTextureAssignment,
	availableTextures map[string]modelViewerTexturePayload,
) map[string]bool {
	authoredRoles := make(map[string]bool)
	var firstDiffuseKey string
	skippedMissingDiffuse := false
	for _, assignment := range assignments {
		key := modelViewerAssignmentTextureKey(assignment)
		if key == "" {
			continue
		}
		availableTexture, available := availableTextures[key]
		if !available {
			if fallback := modelViewerNormalizeKey(assignment.resource); fallback != "" {
				if availableTexture, available = availableTextures[fallback]; available {
					key = availableTexture.Key
				} else {
					if assignment.role == "diffuse" {
						skippedMissingDiffuse = true
					}
					continue
				}
			} else {
				if assignment.role == "diffuse" {
					skippedMissingDiffuse = true
				}
				continue
			}
		} else {
			key = availableTexture.Key
		}
		authoredRoles[assignment.role] = true
		if item.assignMatCapTexture(assignment.role, key, assignment.conditions) {
			continue
		}
		if assignment.role == "diffuse" && firstDiffuseKey == "" {
			firstDiffuseKey = key
		}
		if modelViewerDNFIsTrue(assignment.conditions) {
			switch assignment.role {
			case "diffuse":
				item.TexKey = lo.ToPtr(key)
			case "normal_map":
				item.NormalMapKey = lo.ToPtr(key)
			case "light_map":
				item.LightMapKey = lo.ToPtr(key)
			case "material_map":
				item.MaterialMapKey = lo.ToPtr(key)
			case modelViewerCutoutMapRole:
				item.CutoutMapKey = lo.ToPtr(key)
			case modelViewerHighlightMapRole:
				item.HighlightMapKey = lo.ToPtr(key)
			case modelViewerFaceSDFRole:
				item.FaceSDFMapKey = lo.ToPtr(key)
			case modelViewerRampMapRole:
				item.RampMapKey = lo.ToPtr(key)
			}
			continue
		}
		variant := ModelViewerTextureVariant{Conditions: assignment.conditions, TexKey: key}
		switch assignment.role {
		case "diffuse":
			item.TextureVariants = append(item.TextureVariants, variant)
		case "normal_map":
			item.NormalMapVariants = append(item.NormalMapVariants, variant)
		case "light_map":
			item.LightMapVariants = append(item.LightMapVariants, variant)
		case "material_map":
			item.MaterialMapVariants = append(item.MaterialMapVariants, variant)
		case modelViewerCutoutMapRole:
			item.CutoutMapVariants = append(item.CutoutMapVariants, variant)
		}
	}
	if item.TexKey == nil && firstDiffuseKey != "" && !skippedMissingDiffuse {
		// Electron uses the mesh default file as texKey. If that file is missing,
		// remaining conditional variants stay variants only (load.test.ts).
		item.TexKey = lo.ToPtr(firstDiffuseKey)
	}
	return authoredRoles
}

func modelViewerSourceIndicesAreIdentity(indices []uint32) bool {
	if len(indices) == 0 {
		return true
	}
	for index, source := range indices {
		if source != uint32(index) {
			return false
		}
	}
	return true
}

func readModelViewerShapePositions(
	cache *modelViewerBufferCache,
	path string,
	stride int,
	sources []uint32,
	vertexCount int,
) ([]float32, error) {
	raw, err := cache.read(path)
	if err != nil {
		return nil, err
	}
	if stride <= 0 {
		stride = 40
	}
	if sources == nil {
		sources = make([]uint32, vertexCount)
		for index := range sources {
			sources[index] = uint32(index)
		}
	}
	output := make([]float32, len(sources)*3)
	for index, source := range sources {
		offset := int(source) * stride
		if offset+12 > len(raw) {
			continue
		}
		output[index*3] = math.Float32frombits(binary.LittleEndian.Uint32(raw[offset:]))
		output[index*3+1] = math.Float32frombits(binary.LittleEndian.Uint32(raw[offset+4:]))
		output[index*3+2] = math.Float32frombits(binary.LittleEndian.Uint32(raw[offset+8:]))
	}
	return output, nil
}
