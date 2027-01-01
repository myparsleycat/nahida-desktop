package modelviewer

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/platform"
)

const maxModelViewerDirectRunExpansions = 4096

var (
	sectionHashUnderscoreRE = regexp.MustCompile(`(?i)_([0-9a-f]{8})_`)
	sectionHashBareRE       = regexp.MustCompile(`(?i)[0-9a-f]{8}`)
)

type modelViewerDirectBufferState struct{ ib, vb0, vb1, vb2 string }

type modelViewerDirectDrawRecord struct {
	sectionName string
	commandForm string
	state       modelViewerDirectBufferState
	// blendBuffers lists the resources bound as vb4 under the draw's conditions, in binding order. They do not fork
	// the record the way the slots of state do: WWMI binds its blend buffer there, often as one branch of a runtime
	// override.
	blendBuffers     []string
	textureHistory   []modelViewerDirectTextureAssignment
	matCapParameters []modelViewerMatCapParameter
	slotTextures     []modelViewerDirectTextureAssignment
	nonDiffuse       []string
	otherState       []string
	thisFiles        []string
	conditions       ModelViewerDNF
	offsetY          float32
	offsetVariants   modelViewerOffsets
	draw             modelViewerDrawInstruction
	auto             bool
	implicit         bool
	copies           int
	shaderFiltered   bool
	foreignIB        bool
	zzmiSkinTexture  bool
}

type modelViewerDirectConditionalBranch struct {
	expression *string
	lines      []string
}

// The conversions below stop compiling when a field is added to a type modelViewerDirectDrawRecordIdentity keys,
// which would otherwise merge draws that differ only in that field.
var (
	_ = modelViewerDirectBufferState(struct{ ib, vb0, vb1, vb2 string }{})
	_ = modelViewerDrawInstruction(struct {
		IBResourceName                     string
		IndexCount, StartIndex, BaseVertex int
		Auto                               bool
		Conditions                         []modelViewerConditionClause
	}{})
	_ = modelViewerConditionClause(struct {
		Expression string
		Expected   bool
	}{})
	_ = modelViewerDirectTextureAssignment(struct {
		role, resource, file string
		textureSlot          int
		authored             bool
		conditions           ModelViewerDNF
		borrowed             bool
	}{})
	_ = ModelViewerDNFClause(struct {
		Var, Value string
		Negate     bool
	}{})
)

// Variants from one draw share immutable texture slices. Intern their contents once
// so equivalent histories from separate draws still compare equal.
type textureHistoryRef struct {
	first  *modelViewerDirectTextureAssignment
	length int
}

type textureHistoryIDs struct {
	bySlice map[textureHistoryRef]int
	byValue map[string]int
}

func (ids textureHistoryIDs) id(textures []modelViewerDirectTextureAssignment) int {
	if textures == nil {
		return -1
	}
	if len(textures) == 0 {
		return 0
	}
	ref := textureHistoryRef{&textures[0], len(textures)}
	if id, ok := ids.bySlice[ref]; ok {
		return id
	}

	var key modelViewerIdentityKey
	for _, texture := range textures {
		key.str(texture.role)
		key.str(texture.resource)
		key.str(texture.file)
		key.num(texture.textureSlot)
		key.flag(texture.authored)
		key.dnf(texture.conditions)
		key.flag(texture.borrowed)
	}
	id, ok := ids.byValue[string(key)]
	if !ok {
		id = len(ids.byValue) + 1
		ids.byValue[string(key)] = id
	}
	ids.bySlice[ref] = id
	return id
}

// modelViewerDirectDrawRecordIdentity keys the fields of record that tell draws apart, as their %#v would.
func modelViewerDirectDrawRecordIdentity(record modelViewerDirectDrawRecord, histories textureHistoryIDs) string {
	var key modelViewerIdentityKey
	key.str(record.sectionName)
	key.str(record.commandForm)
	for _, slot := range []string{record.state.ib, record.state.vb0, record.state.vb1, record.state.vb2} {
		key.str(slot)
	}
	key.str(record.draw.IBResourceName)
	key.num(record.draw.IndexCount)
	key.num(record.draw.StartIndex)
	key.num(record.draw.BaseVertex)
	key.flag(record.draw.Auto)
	key.length(record.draw.Conditions == nil, len(record.draw.Conditions))
	for _, condition := range record.draw.Conditions {
		key.str(condition.Expression)
		key.flag(condition.Expected)
	}
	key.dnf(record.conditions)
	key.num(int(math.Float32bits(record.offsetY)))
	key.str(record.offsetVariants.identity())
	key.num(histories.id(record.textureHistory))
	key.num(histories.id(record.slotTextures))
	for _, parameter := range record.matCapParameters {
		key.num(int(parameter.Layer))
		key.num(int(parameter.Parameter))
		key.str(modelViewerString(parameter.Value))
		key.dnf(parameter.Conditions)
	}
	key.flag(record.auto)
	key.flag(record.zzmiSkinTexture)
	return string(key)
}

func (offsets modelViewerOffsets) identity() string {
	var key modelViewerIdentityKey
	for _, offset := range offsets {
		key.num(int(math.Float32bits(offset.OffsetY)))
		key.dnf(offset.Conditions)
	}
	return string(key)
}

func splitModelViewerDirectConditional(lines []string, start int) ([]modelViewerDirectConditionalBranch, int, bool) {
	_, expression := modini.Control(lines[start])
	branches := []modelViewerDirectConditionalBranch{{expression: &expression}}
	branchStart, depth := start+1, 0
	for index := start + 1; index < len(lines); index++ {
		switch word, condition := modini.Control(lines[index]); word {
		case modini.ControlNone:
			continue
		case modini.ControlIf:
			depth++
		case modini.ControlEndif:
			if depth > 0 {
				depth--
				continue
			}
			branches[len(branches)-1].lines = lines[branchStart:index]
			return branches, index, true
		case modini.ControlElif, modini.ControlElse:
			if depth > 0 {
				continue
			}
			branches[len(branches)-1].lines = lines[branchStart:index]
			var next modelViewerDirectConditionalBranch
			if word == modini.ControlElif {
				next.expression = &condition
			}
			branches = append(branches, next)
			branchStart = index + 1
		}
	}
	return nil, start, false
}

func modelViewerTrimTextureValue(value string) string {
	resource := strings.TrimSpace(value)
	lower := strings.ToLower(resource)
	if strings.HasPrefix(lower, "ref ") {
		resource = strings.TrimSpace(resource[4:])
		lower = strings.ToLower(resource)
	}
	if strings.HasPrefix(lower, "res ") {
		resource = strings.TrimSpace(resource[4:])
	}
	return modelViewerTrimResourcePrefix(resource)
}

func modelViewerTextureAssignment(key, value, sectionName string) (string, string, bool, bool) {
	// `reference ps-tN` aliases the resource bound to that slot rather than naming a mod texture.
	if fields := strings.Fields(value); len(fields) > 0 && strings.EqualFold(fields[0], "reference") {
		return "", "", false, false
	}
	normalizedKey := modelViewerNormalizeKey(key)
	isTextureTarget := normalizedKey == "this" || strings.HasPrefix(normalizedKey, "pst") ||
		strings.Contains(normalizedKey, "diffuse") ||
		strings.Contains(normalizedKey, "normalmap") ||
		strings.Contains(normalizedKey, "lightmap") ||
		strings.Contains(normalizedKey, "materialmap")
	if !isTextureTarget {
		return "", "", false, false
	}
	resource := modelViewerTrimTextureValue(value)
	if resource == "" {
		return "", "", false, false
	}

	// EFMI's HighLightMap is a separate highlight texture, not a light map.
	lowerResource := strings.ReplaceAll(strings.ToLower(resource), "highlightmap", "highlight")
	sectionRole := hashTextureSuffixRE.FindString(sectionName)
	channel := ""
	authored := false
	if role, ok := modelViewerSemanticTextureRole(normalizedKey); ok {
		return role, resource, role == "diffuse", true
	}
	switch {
	case strings.Contains(normalizedKey, "normalmap"):
		channel = "normal_map"
	case strings.Contains(normalizedKey, "lightmap"):
		channel = "light_map"
	case strings.Contains(normalizedKey, "materialmap"):
		channel = "material_map"
	case strings.Contains(normalizedKey, "diffuse"):
		channel = "diffuse"
		authored = true
	case normalizedKey == "this":
		switch {
		case strings.Contains(lowerResource, "normalmap"):
			return "normal_map", resource, false, true
		case strings.Contains(lowerResource, "lightmap"):
			return "light_map", resource, false, true
		case strings.Contains(lowerResource, "materialmap"):
			return "material_map", resource, false, true
		case isModelViewerNamedDiffuse(lowerResource) || strings.EqualFold(sectionRole, "Diffuse"):
			return "diffuse", resource, true, true
		default:
			return "", "", false, false
		}
	case normalizedKey == "pst0":
		channel = "diffuse"
		authored = isModelViewerNamedDiffuse(lowerResource)
	case strings.HasPrefix(normalizedKey, "pst"):
		if strings.Contains(lowerResource, "normalmap") || strings.Contains(lowerResource, "lightmap") ||
			strings.Contains(lowerResource, "materialmap") {
			channel = classifyModelViewerTextureRole(resource)
			return channel, resource, false, true
		}
		if isModelViewerNamedDiffuse(lowerResource) {
			channel = "diffuse"
			authored = true
			break
		}
		return "", "", false, false
	default:
		channel = classifyModelViewerTextureRole(resource)
		if channel == "diffuse" {
			return "", "", false, false
		}
	}
	if channel == "" {
		return "", "", false, false
	}
	return channel, resource, authored, true
}

func modelViewerSemanticTextureRole(key string) (string, bool) {
	normalized := modelViewerNormalizeKey(key)
	for _, namespace := range []string{"gimi", "srmi", "zzmi", "rabbitfx", "wwmi"} {
		prefix := "resource" + namespace
		switch normalized {
		case prefix + "diffuse":
			return "diffuse", true
		case prefix + "normalmap":
			return "normal_map", true
		case prefix + "lightmap":
			return "light_map", true
		case prefix + "materialmap":
			return "material_map", true
		}
	}
	return "", false
}

func dedupeModelViewerDirectDrawRecords(records []modelViewerDirectDrawRecord) []modelViewerDirectDrawRecord {
	histories := textureHistoryIDs{bySlice: make(map[textureHistoryRef]int), byValue: make(map[string]int)}
	seen := make(map[string]int)
	output := make([]modelViewerDirectDrawRecord, 0, len(records))
	for _, record := range records {
		key := modelViewerDirectDrawRecordIdentity(record, histories)
		if index, exists := seen[key]; exists {
			output[index].copies++
			continue
		}
		record.copies = 1
		seen[key] = len(output)
		output = append(output, record)
	}
	return output
}

// Filter only independent roots. A nested command without buffer writes can still set
// a variable or resource used by a later binding in the caller.
func modelViewerBufferCommandLists(sections []modINISection) []modINISection {
	var lists []modINISection
	for _, section := range sections {
		if strings.EqualFold(section.Header, "CommandList") {
			lists = append(lists, section)
		}
	}
	if len(lists) == 0 {
		return nil
	}

	callers := make(map[string][]string)
	writes := make(map[string]bool)
	var pending []string
	mark := func(name string) {
		if !writes[name] {
			writes[name] = true
			pending = append(pending, name)
		}
	}
	for _, section := range sections {
		name := modelViewerNormalizeKey(section.Title())
		modelViewerSectionAssignments(section, func(key, value string) {
			switch key {
			case "ib", "vb0", "vb1", "vb2":
				mark(name)
				return
			}
			if nested := modelViewerNestedSectionName(key, value); nested != "" {
				// Pool indices can change the target during symbolic evaluation.
				if strings.Contains(nested, "[") && modelViewerPoolElementRE.MatchString(nested) {
					mark(name)
					return
				}
				target := modelViewerNormalizeKey(nested)
				callers[target] = append(callers[target], name)
			}
		})
	}

	for len(pending) > 0 {
		last := len(pending) - 1
		name := pending[last]
		pending = pending[:last]
		for _, caller := range callers[name] {
			mark(caller)
		}
	}
	return slices.DeleteFunc(lists, func(section modINISection) bool {
		return !writes[modelViewerNormalizeKey(section.Title())]
	})
}

func collectModelViewerDirectResourceConditions(
	sections []modINISection,
	variables modelViewerConditionVariables,
) map[string]ModelViewerDNF {
	output := make(map[string]ModelViewerDNF)
	roots := newModelViewerSymbolicRootScanner(sections, variables)
	for _, section := range modelViewerBufferCommandLists(sections) {
		state, _, err := roots.scan(section, nil)
		if err != nil {
			continue
		}
		for _, slot := range []string{"ib", "vb0", "vb1", "vb2"} {
			for _, assignment := range state.bufferAssignments(slot) {
				resource := assignment.resource
				key := modelViewerNormalizeKey(resource)
				if key == "" {
					continue
				}
				if existing, exists := output[key]; exists {
					output[key] = modelViewerDNFOr(existing, assignment.conditions)
				} else {
					output[key] = cloneModelViewerDNF(assignment.conditions)
				}
			}
		}
	}
	return output
}

func buildModelViewerDirectScannedMeshes(
	iniPath string,
	sections []modINISection,
	variables map[string]any,
) ([]modelViewerDirectMesh, error) {
	return buildModelViewerDirectScannedMeshesAt(
		iniPath,
		filepath.Dir(iniPath),
		sections,
		variables,
		newModelViewerBufferCache(context.Background()),
		nil,
	)
}

// modelViewerMeshBuildTiming accumulates optional per-stage timings across all
// ini files of one viewer load. Nil timings skip accumulation.
type modelViewerMeshBuildTiming struct {
	ScanMs          int64
	Records         int
	SetupMs         int64
	GeometryMs      int64
	Geometries      int
	OverridesMs     int64
	AttachMs        int64
	NormalizeMs     int64
	LegacyMs        int64
	GroupsMs        int64
	LegacyScanMs    int64
	LegacyPrepareMs int64
	LegacyExtractMs int64
	// SkippedMissingTexcoord is a scan diagnosis flag, not a timing. It is
	// set when a draw had ib+position but no texcoord or packed layout.
	SkippedMissingTexcoord bool
}

func completeModelViewerDrawBufferState(
	state modelViewerDirectBufferState,
	hash, component string,
	hashPositions, hashTexcoords, componentPositions, componentTexcoords map[string]string,
) modelViewerDirectBufferState {
	if state.vb0 != "" && state.vb1 != "" {
		return state
	}
	if state.vb0 == "" {
		state.vb0 = hashPositions[hash]
	}
	if state.vb1 == "" {
		state.vb1 = hashTexcoords[hash]
	}
	if state.vb0 == "" || state.vb1 == "" {
		if state.vb0 == "" {
			state.vb0 = lookupModelViewerComponentValue(componentPositions, component, nil)
		}
		if state.vb1 == "" {
			state.vb1 = lookupModelViewerComponentValue(componentTexcoords, component, nil)
		}
	}
	return state
}

func applyModelViewerGlobalVertexBuffers(
	state, global modelViewerDirectBufferState,
	layoutName string,
	resources map[string]modelViewerResource,
) modelViewerDirectBufferState {
	if global.vb0 == "" || global.vb1 == "" {
		return state
	}
	if layoutName == "wwmi" {
		// A custom object can supply its own vertex file alongside the shared WWMI streams.
		position := modelViewerNormalizeKey(state.vb0)
		if state.vb2 == "" && position != modelViewerNormalizeKey(global.vb0) && resources[position].Filename != "" {
			return state
		}
		if state.vb0 == "" || state.vb1 == "" || state.vb2 == "" {
			state.vb0, state.vb1, state.vb2 = global.vb0, global.vb1, global.vb2
		}
		return state
	}
	if state.vb0 != "" && state.vb1 != "" {
		return state
	}
	if state.vb0 == "" {
		state.vb0 = global.vb0
	}
	if state.vb2 == "" && global.vb2 != "" &&
		modelViewerNormalizeKey(state.vb0) == modelViewerNormalizeKey(global.vb0) {
		state.vb2 = global.vb2
	}
	if state.vb1 == "" {
		state.vb1 = global.vb1
	}
	return state
}

type modelViewerResolvedDraw struct {
	record     modelViewerDirectDrawRecord
	state      modelViewerDirectBufferState
	conditions ModelViewerDNF
}

// Resource names identify immutable stride/format declarations within one INI scan.
// Keep section identity outside this key: meshes can share geometry while retaining
// their own visibility, textures, position overrides, and instance counts.
type modelViewerDrawGeometryKey struct {
	ahaHead                            AhaHeadPart
	ib, position, vector, texcoord     string
	ibFormat                           string
	kind                               string
	packedTexcoordOffset               int
	packedTexcoordDeclared             bool
	inlineTexcoordOffset               int
	indexCount, startIndex, baseVertex int
	auto                               bool
}

func completeModelViewerResolvedDraws(
	records []modelViewerDirectDrawRecord,
	layoutName string,
	hashPositions, hashTexcoords, componentPositions, componentTexcoords map[string]string,
	global modelViewerDirectBufferState,
	fallback []modelViewerSymbolicAssignment,
	componentAssignments, hashAssignments map[string]map[string][]modelViewerSymbolicAssignment,
	overrideHashes map[string]string,
	conditionVariables modelViewerConditionVariables,
	resources map[string]modelViewerResource,
	streamPositions map[string][]modelViewerSymbolicAssignment,
	vertexCaptures map[string]modelViewerVertexCapture,
	bufferConditions *modelViewerBufferConditions,
) []modelViewerResolvedDraw {
	output := make([]modelViewerResolvedDraw, 0, len(records))
	var blendPositionGuards map[string]string
	if slices.ContainsFunc(records, func(record modelViewerDirectDrawRecord) bool {
		return modelViewerDotLODRE.MatchString(record.sectionName)
	}) {
		// A component's own position binding takes precedence over a dotted LOD binding of its parent.
		blendPositionGuards = componentPositions
	}
	for _, record := range records {
		conditions := cloneModelViewerDNF(record.conditions)
		if conditions == nil {
			conditions = modelViewerConditionsToDNF(record.draw.Conditions, conditionVariables)
		}
		state := record.state
		state.ib = cmp.Or(state.ib, global.ib)
		ib := resources[modelViewerNormalizeKey(state.ib)]
		ibName := cmp.Or(ib.Name, state.ib)
		dotLOD := modelViewerDotLODRE.MatchString(record.sectionName)
		component := modelViewerComponentFromIB(ibName, dotLOD)
		// DBMT names the vertex buffer overrides after the hash in the IB names, which can differ from the override's
		// own hash key, so the key only stands in when the names hold none.
		hash := cmp.Or(
			extractSectionHash(record.sectionName),
			extractSectionHash(state.ib),
			overrideHashes[modelViewerNormalizeKey(record.sectionName)],
		)
		state = completeModelViewerDrawBufferState(
			state,
			hash,
			component,
			hashPositions,
			hashTexcoords,
			componentPositions,
			componentTexcoords,
		)
		// Bindings matched by hash only fill a slot that nothing closer bound.
		assignmentsForSlot := func(slot, bound string, direct map[string]string) []modelViewerSymbolicAssignment {
			assignments := lookupModelViewerComponentValue(componentAssignments[slot], component, direct)
			if len(assignments) > 0 || bound != "" {
				return assignments
			}
			return hashAssignments[slot][hash]
		}
		variants := []modelViewerSymbolicBufferVariant{{state: state, conditions: conditions}}
		var positions []modelViewerSymbolicAssignment
		// A draw may keep one IB while its vertex buffers change, so the INI conditions select the frame.
		if layoutName != "wwmi" && state.ib != "" {
			if record.state.vb0 == "" {
				positions = assignmentsForSlot("vb0", state.vb0, componentPositions)
				variants = bindModelViewerBufferVariants(variants, "vb0", positions, bufferConditions.and)
			}
			if record.state.vb1 == "" {
				variants = bindModelViewerBufferVariants(
					variants,
					"vb1",
					assignmentsForSlot("vb1", state.vb1, componentTexcoords),
					bufferConditions.and,
				)
			}
			if record.state.vb2 == "" {
				variants = bindModelViewerBufferVariants(
					variants, "vb2", assignmentsForSlot("vb2", state.vb2, blendPositionGuards),
					bufferConditions.and,
				)
			}
		}
		for _, variant := range variants {
			if dotLOD && len(positions) > 0 && variant.state.vb0 == "" {
				continue
			}
			variant.state = applyModelViewerGlobalVertexBuffers(variant.state, global, layoutName, resources)
			resolved := []modelViewerSymbolicBufferVariant{variant}
			positionKey := modelViewerNormalizeKey(variant.state.vb0)
			if positions := streamPositions[positionKey]; len(positions) != 0 {
				resolved = bindModelViewerBufferVariants(resolved, "vb0", positions, bufferConditions.and)
			} else if layoutName != "wwmi" && variant.state.vb0 == "" {
				resolved = applyModelViewerFallbackVertexBuffers(
					variant.state, variant.conditions, fallback, bufferConditions.and,
				)
			} else if capture, ok := vertexCaptures[positionKey]; ok && capture.section != record.sectionName {
				key := modelViewerVertexCaptureIB{
					file:   modelViewerBufferFileOf(ib),
					dotLOD: dotLOD || capture.dottedSection,
				}
				positions := capture.positionsByIB[key]
				resolved = bindModelViewerBufferVariants(resolved, "vb0", positions, bufferConditions.and)
			}
			for _, bound := range resolved {
				output = append(output, modelViewerResolvedDraw{
					record: record, state: bound.state, conditions: bound.conditions,
				})
			}
		}
	}
	return output
}

func modelViewerHasGeometryGroup(
	ctx context.Context, sections []modINISection, resources []modelViewerResource, profile ModelViewerMaterialProfile,
) bool {
	records, _, err := collectModelViewerSymbolicDrawRecords(
		ctx,
		sections, modelViewerConditionVariables{defaults: collectModelViewerDefaultVariables(sections)}, profile,
	)
	if err != nil || len(records) == 0 {
		return false
	}
	resourceMap := make(map[string]modelViewerResource, len(resources))
	for _, resource := range resources {
		resourceMap[modelViewerNormalizeKey(resource.Name)] = resource
	}
	for _, record := range records {
		ib := resourceMap[modelViewerNormalizeKey(record.state.ib)]
		if ib.Filename == "" {
			continue
		}
		if position := resourceMap[modelViewerNormalizeKey(record.state.vb0)]; position.Filename != "" {
			return true
		}
		for _, resource := range resources {
			if resource.Filename != "" && resource.Stride >= 12 {
				return true
			}
		}
	}
	return false
}

func buildModelViewerDirectScannedMeshesAt(
	iniPath, modDir string,
	sections []modINISection,
	variables map[string]any,
	cache *modelViewerBufferCache,
	timing *modelViewerMeshBuildTiming,
) ([]modelViewerDirectMesh, error) {
	resources := resolveModelViewerEffectiveResourcesAt(
		modDir,
		modDir,
		sections,
		collectModelViewerResources(sections),
		cache,
	)
	profile, _ := matchModelViewerProfile(sections, "", hasModelViewerWWMIBuffers(resources))
	meshes, _, err := buildModelViewerDirectScannedMeshesPrepared(
		iniPath,
		modDir,
		sections,
		profile,
		modelViewerConditionVariables{defaults: variables},
		resources,
		nil,
		cache,
		timing,
	)
	return meshes, err
}

func buildModelViewerDirectScannedMeshesPrepared(
	iniPath, modDir string,
	sections []modINISection,
	profile ModelViewerMaterialProfile,
	input modelViewerConditionVariables,
	resources, siblingTextures []modelViewerResource,
	cache *modelViewerBufferCache,
	timing *modelViewerMeshBuildTiming,
) ([]modelViewerDirectMesh, []ModelViewerStateRule, error) {
	stageStartedAt := time.Now()
	conditionVariables := buildModelViewerConditionVariables(sections, input)
	records, fallbackVB0, err := collectModelViewerSymbolicDrawRecords(cache.ctx, sections, conditionVariables, profile)
	if err != nil {
		return nil, nil, err
	}
	if timing != nil {
		timing.ScanMs += time.Since(stageStartedAt).Milliseconds()
		timing.Records += len(records)
	}
	if len(records) == 0 {
		return nil, nil, nil
	}
	if len(records) > maxModelViewerDraws {
		return nil, nil, infra.ContractError(
			fmt.Sprintf("Mod has too many draws (%d; limit %d).", len(records), maxModelViewerDraws),
		)
	}
	stageStartedAt = time.Now()
	ahaSections := ahaHeadSections(sections)
	efmi := profile == modelViewerEFMIProfile
	zzmi := profile == modelViewerZZMIProfile
	colors := profile.traits().vertexColors

	resourceMap := make(map[string]modelViewerResource)
	for _, resource := range resources {
		resourceMap[modelViewerNormalizeKey(resource.Name)] = resource
	}
	globalBuffers := collectModelViewerGlobalBuffers(sections, conditionVariables, resources, resourceMap)

	// A WWMI mod can include separate objects with packed vertices or just position and UV streams.
	layoutName := modelViewerDrawVertexMihoyo
	if hasModelViewerWWMIBuffers(resources) || profile.isWWMI() && (globalBuffers.vb2 != "" ||
		slices.ContainsFunc(records, func(record modelViewerDirectDrawRecord) bool { return record.state.vb2 != "" })) {
		layoutName = modelViewerDrawVertexWWMI
	}
	overrideHashes := collectModelViewerOverrideHashes(sections)
	// Classic SRMI exports can lack material markers. The selected motion scopes the draw hashes to a game.
	motionDraws := collectMotionDraws(sections, overrideHashes)
	hairOverrides, err := collectModelViewerOriginalHairOverrides(sections, conditionVariables)
	if err != nil {
		return nil, nil, err
	}
	hashPositions, hashTexcoords := collectHashVertexBuffers(sections)
	componentPositions, componentTexcoords := collectModelViewerComponentBuffers(sections, resourceMap)
	var componentAssignments, hashAssignments map[string]map[string][]modelViewerSymbolicAssignment
	var positionBlends map[string]string
	var bufferConditions modelViewerBufferConditions
	var zzmiTexcoords map[string]zzmiTexcoordMaterial
	if zzmi {
		zzmiTexcoords = make(map[string]zzmiTexcoordMaterial)
	}
	streamReplays := collectModelViewerStreamOutputs(modDir, sections, resourceMap, cache)
	var streamPositions map[string][]modelViewerSymbolicAssignment
	var vertexCaptures map[string]modelViewerVertexCapture
	mergedSkinStarts := collectModelViewerMergedSkinStarts(cache.source, modDir, filepath.Dir(iniPath), sections)
	if layoutName != "wwmi" {
		streamPositions, err = collectModelViewerGameStreamPositions(
			modDir,
			sections,
			conditionVariables,
			resourceMap,
			cache,
		)
		if err != nil {
			return nil, nil, err
		}
		maps.DeleteFunc(streamPositions, func(name string, _ []modelViewerSymbolicAssignment) bool {
			_, replayed := streamReplays.outputs[name]
			return replayed || streamReplays.ambiguous[name]
		})
		vertexCaptures, err = collectModelViewerVertexCaptures(
			sections, conditionVariables, records, resourceMap, streamReplays, streamPositions,
		)
		if err != nil {
			return nil, nil, err
		}
		componentAssignments, hashAssignments, positionBlends, err = collectModelViewerComponentBufferAssignments(
			sections,
			conditionVariables,
			resourceMap,
			&bufferConditions,
			zzmiTexcoords,
		)
		if err != nil {
			return nil, nil, err
		}
	}
	draws := completeModelViewerResolvedDraws(
		records,
		layoutName,
		hashPositions,
		hashTexcoords,
		componentPositions,
		componentTexcoords,
		globalBuffers,
		fallbackVB0,
		componentAssignments,
		hashAssignments,
		overrideHashes,
		conditionVariables,
		resourceMap,
		streamPositions,
		vertexCaptures,
		&bufferConditions,
	)
	var packedResources map[string]int
	var inlineResources map[string]modelViewerInlineObjectLayout
	if layoutName != "wwmi" || slices.ContainsFunc(draws, func(draw modelViewerResolvedDraw) bool {
		return draw.state.vb2 == ""
	}) {
		packedResources = collectModelViewerPackedObjectResources(cache.source, modDir, filepath.Dir(iniPath), sections)
		inlineResources = collectModelViewerInlineObjectResources(cache.source, modDir, filepath.Dir(iniPath), sections)
	}
	if timing != nil {
		timing.SetupMs += time.Since(stageStartedAt).Milliseconds()
	}

	type geometryIndexKey struct {
		motionDraw     MotionDraw
		sectionName    string
		commandForm    string
		offsetY        float32
		offsetVariants string
		blend          string
		source         modelViewerDrawGeometryKey
	}
	type geometryIndex struct {
		mesh   *modelViewerDirectMesh
		groups map[uint64]int
	}
	geometryIndexes := make(map[geometryIndexKey]geometryIndex)
	geometries := make(map[modelViewerDrawGeometryKey]*modelViewerGeometry)
	// A section can draw every frame before the next section reuses those same buffers.
	// Extract each position buffer together, retaining draw order within it for texture history.
	groups := modelViewerBufferGroups(len(draws), func(i int) string {
		key := modelViewerNormalizeKey(draws[i].state.vb0)
		if resource, ok := resourceMap[key]; ok {
			return resource.Name
		}
		return key
	})
	order := slices.Concat(groups...)
	meshes := make([]*modelViewerDirectMesh, len(draws))
	releaseAfter := modelViewerDrawBufferLastUses(modDir, draws, order, resourceMap, cache)
	namedBlends := newModelViewerNamedBlends(resources)
	// The draws release the buffers they were the last to read at the start of the next one, which also covers
	// the draws the loop skips.
	if len(releaseAfter) > 0 {
		defer func() { cache.release(releaseAfter[len(releaseAfter)-1]...) }()
	}
	for step, drawIndex := range order {
		if err := cache.ctx.Err(); err != nil {
			return nil, nil, err
		}
		if step > 0 {
			cache.release(releaseAfter[step-1]...)
		}
		draw := draws[drawIndex]
		record := draw.record
		source := resolveModelViewerDrawVertexSource(
			modDir,
			layoutName,
			draw.state,
			resourceMap,
			resources,
			cache,
			packedResources,
			inlineResources,
		)
		if source.kind == "" && layoutName != "wwmi" {
			resource := modelViewerNormalizeKey(draw.state.vb0)
			if stream, ok := streamReplays.outputs[resource]; ok {
				ib := resourceMap[modelViewerNormalizeKey(draw.state.ib)]
				tc := resourceMap[modelViewerNormalizeKey(draw.state.vb1)]
				if ib.Filename != "" && tc.Filename != "" {
					source = modelViewerDrawVertexSource{
						kind: modelViewerDrawVertexMihoyo, ib: ib, texcoord: tc,
						position:     modelViewerResource{Name: draw.state.vb0, Stride: stream.stride},
						positionData: stream.data,
						streamKey:    iniPath + "|" + resource,
						streamFiles:  stream.surfaceFiles,
					}
				}
			}
		}
		if source.kind == "" {
			if source.missingTexcoord && timing != nil {
				timing.SkippedMissingTexcoord = true
			}
			continue
		}
		if len(zzmiTexcoords) != 0 && record.state.vb1 == "" {
			component := modelViewerNormalizeKey(modelViewerComponentFromIB(source.ib.Name, false))
			material := zzmiTexcoords[component]
			record = material.bind(draw, &bufferConditions)
		}
		ib, position := source.ib, source.position
		// A draw on the merged buffer starts at the carrier's rows, which sit at
		// the start of the carrier's own Position file.
		vertexBase := record.draw.BaseVertex
		if source.kind == modelViewerDrawVertexMihoyo {
			source.carrierStart = mergedSkinStarts[modelViewerNormalizeKey(position.Name)]
			if source.carrierStart > 0 && vertexBase >= source.carrierStart {
				vertexBase -= source.carrierStart
			}
		}
		sourceKey := modelViewerDrawGeometryKey{
			ahaHead: ahaSections[record.sectionName],
			ib:      ib.Name, position: position.Name, vector: source.vector.Name, texcoord: source.texcoord.Name,
			ibFormat: ib.Format,
			kind:     source.kind, packedTexcoordOffset: source.packedTexcoordOffset,
			packedTexcoordDeclared: source.packedTexcoordDeclared,
			inlineTexcoordOffset:   source.inlineTexcoordOffset,
			indexCount:             record.draw.IndexCount, startIndex: record.draw.StartIndex,
			baseVertex: record.draw.BaseVertex, auto: record.auto,
		}
		geometryKey := geometryIndexKey{
			sectionName:    record.sectionName,
			commandForm:    record.commandForm,
			offsetY:        record.offsetY,
			offsetVariants: record.offsetVariants.identity(),
			source:         sourceKey,
		}
		if !record.foreignIB && (zzmi || source.kind == modelViewerDrawVertexMihoyo) {
			geometryKey.motionDraw = motionDraws[modelViewerNormalizeKey(record.sectionName)]
		}
		if source.kind == modelViewerDrawVertexMihoyo {
			geometryKey.blend = draw.state.vb2
		}
		if index, exists := geometryIndexes[geometryKey]; exists {
			mesh := index.mesh
			if index.groups == nil {
				index.groups = make(map[uint64]int, len(mesh.conditions))
				for i, group := range mesh.conditions {
					index.groups[hashModelViewerDNFGroup(group)] = i
				}
				geometryIndexes[geometryKey] = index
			}
			mesh.conditions = appendModelViewerDrawConditions(mesh.conditions, draw.conditions, index.groups)
			mesh.zzmiSkinTexture = mesh.zzmiSkinTexture && record.zzmiSkinTexture
			mesh.nonDiffuseTextureFiles = unionSlashPaths(
				mesh.nonDiffuseTextureFiles,
				resourceFilenames(resourceMap, record.nonDiffuse),
			)
			mesh.otherStateTextures = lo.Union(mesh.otherStateTextures, record.otherState)
			appendModelViewerDirectTextureHistory(mesh, record.textureHistory, resourceMap, zzmi)
			mesh.matCapParameters = append(mesh.matCapParameters, record.matCapParameters...)
			appendModelViewerSlotTextureCandidates(mesh, record.slotTextures, resourceMap)
			continue
		}
		ibPath, ibOK := cache.modBufferPath(modDir, ib.Filename)
		if !ibOK {
			continue
		}
		indices, readErr, decodeErr := cache.indexBuffer(ibPath, ib.Format)
		if readErr != nil {
			if infra.IsCancellationError(readErr) {
				return nil, nil, readErr
			}
			if !errors.Is(readErr, fs.ErrNotExist) {
				cache.diagnostics.Add(fmt.Errorf("read index buffer %s (%s): %w", ib.Name, ibPath, readErr))
			}
			continue
		}
		if decodeErr != nil {
			cache.diagnostics.Add(
				fmt.Errorf("decode index buffer %s (%s, format %q): %w", ib.Name, ibPath, ib.Format, decodeErr),
			)
			continue
		}
		end := len(indices)
		if !record.auto {
			end = record.draw.StartIndex + record.draw.IndexCount
		}
		if record.draw.StartIndex < 0 || end < record.draw.StartIndex || record.draw.StartIndex >= len(indices) {
			continue
		}
		// D3D reads indices past the end of the buffer as zero, which only adds
		// degenerate triangles to a draw whose count outlived a mesh re-export.
		if end > len(indices) {
			end = len(indices) - (len(indices)-record.draw.StartIndex)%3
			record.draw.IndexCount = end - record.draw.StartIndex
		}
		active := make([]uint32, 0, end-record.draw.StartIndex)
		for _, index := range indices[record.draw.StartIndex:end] {
			active = append(active, index+uint32(vertexBase))
		}
		if len(active) < 3 {
			continue
		}
		if source.kind == modelViewerDrawVertexWWMI {
			reverseModelViewerTriangleWinding(active)
		}
		buffers, loaded, loadErr := loadModelViewerDrawVertexBuffers(modDir, source, cache)
		if loadErr != nil {
			return nil, nil, loadErr
		}
		if !loaded {
			continue
		}
		if sourceKey.ahaHead == AhaFace && source.kind == modelViewerDrawVertexMihoyo {
			setAhaFaceLayout(&buffers.layout, buffers.posStride)
		}
		if buffers.posStride >= 40 && buffers.hasFrame {
			buffers.layout.Elements = append(
				buffers.layout.Elements,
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
		geometry := geometries[sourceKey]
		if geometry == nil {
			stageStartedAt = time.Now()
			var geometryErr error
			geometry, geometryErr = extractModelViewerGeometry(
				buffers.combined,
				buffers.stride,
				buffers.layout,
				active,
				modelViewerGeometryOptions{
					includeTangents: true,
					includeColors:   colors || sourceKey.ahaHead == AhaFace,
					compact:         true,
				},
				nil,
			)
			if timing != nil {
				timing.GeometryMs += time.Since(stageStartedAt).Milliseconds()
			}
			if geometryErr != nil {
				return nil, nil, geometryErr
			}
			if geometry == nil {
				continue
			}
			geometry.surfaceFiles, geometryErr = cache.surfaceSourceFiles(modDir, ibPath, ib.Format, position.Filename)
			if geometryErr != nil {
				return nil, nil, geometryErr
			}
			if geometry.surfaceFiles != nil {
				maps.Copy(geometry.surfaceFiles, source.streamFiles)
			}
			if source.kind == modelViewerDrawVertexPacked {
				normalizeModelViewerPackedObjectNormals(geometry.Normal)
			}
			if efmi && source.kind == modelViewerDrawVertexMihoyo && buffers.posStride == modelViewerEFMIVertexStride {
				geometry.Normal = decodeModelViewerEFMINormals(buffers.combined, buffers.stride, geometry)
			}
			if timing != nil {
				timing.Geometries++
			}
			for _, coords := range [][]float32{geometry.Texcoord0, geometry.Texcoord1} {
				for offset := 1; offset < len(coords); offset += 2 {
					coords[offset] = 1 - coords[offset]
				}
			}
			geometries[sourceKey] = geometry
		}
		component := record.sectionName
		if component == "" {
			component = record.state.ib
		}
		indexCount := record.draw.IndexCount * recordDrawCopies(record)
		if record.auto {
			indexCount = len(active) * recordDrawCopies(record)
		}
		mesh := modelViewerDirectMesh{
			wwmi:                   profile.isWWMI(),
			ahaHead:                sourceKey.ahaHead,
			motionDraw:             geometryKey.motionDraw,
			component:              component,
			sectionName:            record.sectionName,
			commandForm:            record.commandForm,
			ibName:                 draw.state.ib,
			positionFile:           position.Filename,
			positionResource:       modelViewerNormalizeKey(position.Name),
			geometry:               geometry,
			conditions:             slices.Clip(draw.conditions),
			offsetY:                record.offsetY,
			offsetVariants:         record.offsetVariants,
			matCapParameters:       slices.Clone(record.matCapParameters),
			zzmiSkinTexture:        record.zzmiSkinTexture,
			nonDiffuseTextureFiles: resourceFilenames(resourceMap, record.nonDiffuse),
			otherStateTextures:     record.otherState,
			indexCount:             indexCount,
			drawSource: &DrawSource{
				INIPath:    iniPath,
				Section:    record.sectionName,
				IB:         draw.state.ib,
				IBPath:     ibPath,
				IBFormat:   ib.Format,
				StartIndex: record.draw.StartIndex,
				IndexCount: record.draw.IndexCount,
				BaseVertex: record.draw.BaseVertex,
				Auto:       record.auto,
				Implicit:   record.implicit,
				Reversed:   source.kind == modelViewerDrawVertexWWMI,

				carrierRows: record.draw.BaseVertex - vertexBase,
			},
		}
		mesh.originalHairOverride = cloneModelViewerDNF(
			hairOverrides[overrideHashes[modelViewerNormalizeKey(record.sectionName)]],
		)
		wwmiDraw := source.kind == modelViewerDrawVertexWWMI
		if wwmiDraw || source.kind == modelViewerDrawVertexMihoyo && source.positionData == nil {
			bound := []string{draw.state.vb2, positionBlends[modelViewerNormalizeKey(position.Name)]}
			if wwmiDraw {
				bound = record.blendBuffers
			}
			var zzmiDraw MotionDraw
			if zzmi && !wwmiDraw {
				zzmiDraw = mesh.motionDraw
			}
			mesh.blend = resolveModelViewerBlendSource(
				modDir, bound, position, source.carrierStart, wwmiDraw, zzmiDraw, resourceMap, namedBlends, cache,
			)
			if wwmiDraw && mesh.blend != nil {
				mesh.blend.palette = wwmiComponentPalette(mesh.blend.palette, component)
			}
		}
		appendModelViewerDirectTextureHistory(&mesh, record.textureHistory, resourceMap, zzmi)
		appendModelViewerSlotTextureCandidates(&mesh, record.slotTextures, resourceMap)
		geometryIndexes[geometryKey] = geometryIndex{mesh: &mesh}
		meshes[drawIndex] = &mesh
	}
	output := make([]modelViewerDirectMesh, 0, len(geometryIndexes))
	prefix := modelViewerNormalizeKey(filepath.Base(iniPath)) + ":"
	for _, mesh := range meshes {
		if mesh != nil {
			mesh.id = prefix + modelViewerNormalizeKey(mesh.component) + ":" + strconv.Itoa(len(output))
			output = append(output, *mesh)
		}
	}
	stageStartedAt = time.Now()
	if err := attachModelViewerDirectPositionOverrides(
		output,
		sections,
		resources,
		modDir,
		conditionVariables,
		cache,
	); err != nil {
		return nil, nil, err
	}
	if timing != nil {
		timing.OverridesMs += time.Since(stageStartedAt).Milliseconds()
	}
	stageStartedAt = time.Now()
	recordModelViewerDrawTextureResources(output)
	if zzmi {
		attachZZMISlotDiffuse(output, &bufferConditions, conditionVariables.domains)
	}
	attachFamilyAndStemTextures(output, sections, resources, conditionVariables)
	attachIbComponentDumpTextures(output, sections, slices.Concat(resources, siblingTextures))
	bindHashImageTextures(cache.source, output, sections, resources, modDir, conditionVariables)
	attachRenamedDumpDiffuse(cache.source, output, sections, resources, modDir, conditionVariables)
	inspect := newWwmiTextureInspector(cache.source, modDir)
	attachWwmiDumpTextures(output, resources, inspect)
	attachSlotBoundDiffuse(cache.source, output, modDir, profile.isWWMI(), efmi)
	if err := attachFilterTextures(output, sections, zzmi, inspect); err != nil {
		return nil, nil, err
	}
	if efmi {
		attachEFMIMaterialMaps(cache.source, output, resources, modDir)
	}
	releaseBorrowedSiblingTextures(output)
	for meshIndex := range output {
		output[meshIndex].slotTextureCandidates = nil
	}
	if timing != nil {
		timing.AttachMs += time.Since(stageStartedAt).Milliseconds()
	}
	stageStartedAt = time.Now()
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
		timing.NormalizeMs += time.Since(stageStartedAt).Milliseconds()
	}
	return output, bufferConditions.rules, nil
}

// Capture the bindings before texture inference can add resources to a mesh.
// A section-level fallback may classify a slot used by this draw, but it must
// leave a slot empty when only other draws in the section bind its texture.
func recordModelViewerDrawTextureResources(meshes []modelViewerDirectMesh) {
	sections := make(map[string]map[string]bool)
	for index := range meshes {
		mesh := &meshes[index]
		if mesh.sectionName == "" {
			continue
		}
		section := strings.ToLower(mesh.sectionName)
		resources := sections[section]
		if resources == nil {
			resources = make(map[string]bool)
			sections[section] = resources
		}
		mesh.sectionDrawTextures = resources
		for _, assignments := range [][]modelViewerDirectTextureAssignment{mesh.textureAssignments, mesh.slotTextureCandidates, mesh.boundFilters()} {
			for _, assignment := range assignments {
				key := modelViewerNormalizeKey(assignment.resource)
				if key == "" {
					continue
				}
				resources[key] = true
				mesh.drawTextureResources = append(mesh.drawTextureResources, key)
			}
		}
	}
}

func (mesh *modelViewerDirectMesh) textureBoundOnAnotherDraw(resource string) bool {
	if len(mesh.sectionDrawTextures) == 0 {
		return false
	}
	key := modelViewerNormalizeKey(resource)
	return mesh.sectionDrawTextures[key] && !slices.Contains(mesh.drawTextureResources, key)
}

// modelViewerDrawBufferLastUses lists, for each draw, the buffer files no later draw binds, so the build can
// drop them from the cache once that draw is extracted.
func modelViewerDrawBufferLastUses(
	modDir string,
	draws []modelViewerResolvedDraw,
	order []int,
	resourceMap map[string]modelViewerResource,
	cache *modelViewerBufferCache,
) [][]string {
	lastUse := make(map[string]int)
	paths := make(map[string]string)
	for step, drawIndex := range order {
		draw := draws[drawIndex]
		for _, name := range []string{draw.state.ib, draw.state.vb0, draw.state.vb1, draw.state.vb2} {
			resource, ok := resourceMap[modelViewerNormalizeKey(name)]
			if !ok || resource.Filename == "" {
				continue
			}
			path, ok := cache.modBufferPath(modDir, resource.Filename)
			if !ok {
				continue
			}
			key := strings.ToLower(path)
			lastUse[key], paths[key] = step, path
		}
	}
	releaseAfter := make([][]string, len(draws))
	for key, drawIndex := range lastUse {
		releaseAfter[drawIndex] = append(releaseAfter[drawIndex], paths[key])
	}
	return releaseAfter
}

func collectModelViewerGlobalBuffers(
	sections []modINISection,
	variables modelViewerConditionVariables,
	resources []modelViewerResource,
	resourceMap map[string]modelViewerResource,
) modelViewerDirectBufferState {
	var global modelViewerDirectBufferState
	roots := newModelViewerSymbolicRootScanner(sections, variables)
	for _, section := range modelViewerBufferCommandLists(sections) {
		state, _, err := roots.scan(section, nil)
		if err != nil {
			continue
		}
		unconditional := func(slot string) string {
			for _, assignment := range state.bufferAssignments(slot) {
				if modelViewerDNFIsTrue(assignment.conditions) {
					return assignment.resource
				}
			}
			return ""
		}
		if global.ib == "" {
			global.ib = unconditional("ib")
		}
		if global.vb0 == "" {
			global.vb0 = unconditional("vb0")
		}
		if global.vb1 == "" {
			global.vb1 = unconditional("vb1")
		}
		if global.vb2 == "" {
			global.vb2 = unconditional("vb2")
		}
		if global.ib != "" && global.vb0 != "" && global.vb1 != "" && global.vb2 != "" {
			break
		}
	}

	if global.vb0 != "" && resourceMap[modelViewerNormalizeKey(global.vb0)].Filename == "" {
		for _, resource := range resources {
			if resource.Filename != "" && strings.Contains(strings.ToUpper(resource.Format), "R32G32B32") {
				global.vb0 = resource.Name
				break
			}
		}
	}
	return global
}

type modelViewerDirectPositionResourceAssignment struct {
	target, resource string
	conditions       ModelViewerDNF
}

func attachModelViewerDirectPositionOverrides(
	meshes []modelViewerDirectMesh,
	sections []modINISection,
	resources []modelViewerResource,
	modDir string,
	variables modelViewerConditionVariables,
	cache *modelViewerBufferCache,
) error {
	var assignments []modelViewerDirectPositionResourceAssignment
	roots := newModelViewerSymbolicRootScanner(sections, variables)
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "TextureOverride") ||
			!strings.HasSuffix(strings.ToLower(section.Name), "position") {
			continue
		}
		target := section.Name[:len(section.Name)-len("position")]
		state, _, err := roots.scan(section, nil)
		if err != nil {
			return err
		}
		for _, assignment := range state.bufferAssignments("vb0") {
			if len(assignment.conditions) > 0 {
				assignments = append(
					assignments,
					modelViewerDirectPositionResourceAssignment{
						target:     target,
						resource:   assignment.resource,
						conditions: cloneModelViewerDNF(assignment.conditions),
					},
				)
			}
		}
	}
	if len(assignments) == 0 {
		return nil
	}
	resourceMap := make(map[string]modelViewerResource)
	for _, resource := range resources {
		resourceMap[modelViewerNormalizeKey(resource.Name)] = resource
	}
	// sourceKeys holds the PathFoldKey of each assignment's resolved file, "" when it has none, once resolved.
	var sourceKeys []string
	for meshIndex := range meshes {
		mesh := &meshes[meshIndex]
		basePath, baseErr := cache.resourcePath(modDir, modDir, mesh.positionFile)
		targets := make(map[string]bool)
		if baseErr == nil {
			if sourceKeys == nil {
				sourceKeys = make([]string, len(assignments))
				for index, assignment := range assignments {
					resource := resourceMap[modelViewerNormalizeKey(assignment.resource)]
					if resource.Filename == "" {
						continue
					}
					if sourcePath, err := cache.resourcePath(modDir, modDir, resource.Filename); err == nil {
						sourceKeys[index] = platform.PathFoldKey(sourcePath)
					}
				}
			}
			if baseKey := platform.PathFoldKey(basePath); baseKey != "" {
				for index, assignment := range assignments {
					if sourceKeys[index] == baseKey {
						targets[modelViewerNormalizeKey(assignment.target)] = true
					}
				}
			}
		}

		// A single draw section can switch between unrelated vertex buffers.
		// Prefer the draw's position source over its section's component name.
		selectedTarget := ""
		if len(targets) == 1 {
			for target := range targets {
				selectedTarget = target
			}
		} else {
			component := modelViewerNormalizeKey(mesh.component)
			bestMatch, bestLength := 0, 0
			ambiguous := false
			for _, assignment := range assignments {
				target := modelViewerNormalizeKey(assignment.target)
				if target == "" || len(targets) > 0 && !targets[target] ||
					!modelViewerKeyMatches(assignment.target, mesh.component, false) {
					continue
				}
				match := 1
				if strings.HasPrefix(component, target) {
					match = 2
				}
				if match > bestMatch || match == bestMatch && len(target) > bestLength {
					selectedTarget = target
					bestMatch, bestLength = match, len(target)
					ambiguous = false
				} else if match == bestMatch && len(target) == bestLength && target != selectedTarget {
					ambiguous = true
				}
			}
			if ambiguous {
				selectedTarget = ""
			}
		}

		var variants []modelViewerDirectPositionAssignment
		files := make(map[string]int)
		for _, assignment := range assignments {
			if selectedTarget == "" || modelViewerNormalizeKey(assignment.target) != selectedTarget ||
				!modelViewerDNFIntersects(mesh.conditions, assignment.conditions) {
				continue
			}
			resource, ok := resourceMap[modelViewerNormalizeKey(assignment.resource)]
			if !ok || resource.Filename == "" {
				continue
			}
			sourcePath, err := cache.resourcePath(modDir, modDir, resource.Filename)
			if err != nil {
				continue
			}
			filePath, err := cache.source.path(sourcePath)
			if err != nil {
				continue
			}
			info, err := os.Stat(filePath)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			stride := resource.Stride
			if stride <= 0 {
				stride = 40
			}
			key := platform.PathFoldKey(sourcePath)
			if existingIndex, exists := files[key]; exists {
				variants[existingIndex].conditions = modelViewerDNFMergeExact(
					variants[existingIndex].conditions,
					assignment.conditions,
				)
				continue
			}
			files[key] = len(variants)
			variants = append(
				variants,
				modelViewerDirectPositionAssignment{
					conditions:  cloneModelViewerDNF(assignment.conditions),
					sourcePath:  filePath,
					stride:      stride,
					sourceBytes: info.Size(),
				},
			)
		}
		if _, hasBase := files[platform.PathFoldKey(basePath)]; len(variants) == 1 && baseErr == nil && hasBase {
			continue
		}
		mesh.positionAssignments = variants
	}
	return nil
}

// Merged draws must keep every alternative: an unconditional fallback can bind
// a different draw's position buffer. Only the outer slice belongs to the mesh.
func appendModelViewerDrawConditions(dst, src ModelViewerDNF, groups map[uint64]int) ModelViewerDNF {
	if modelViewerDNFIsTrue(dst) {
		return dst
	}
	if modelViewerDNFIsTrue(src) {
		return src
	}
	for _, group := range src {
		hash := hashModelViewerDNFGroup(group)
		if i, found := groups[hash]; found && (slices.Equal(dst[i], group) || containsModelViewerDNFGroup(dst, group)) {
			continue
		}
		groups[hash] = len(dst)
		dst = append(dst, group)
	}
	return dst
}

func modelViewerDNFMergeExact(left, right ModelViewerDNF) ModelViewerDNF {
	if modelViewerDNFIsTrue(left) || modelViewerDNFIsTrue(right) {
		return modelViewerDNFTrue()
	}
	output := cloneModelViewerDNF(left)
	for _, group := range right {
		if !containsModelViewerDNFGroup(output, group) {
			output = append(output, append([]ModelViewerDNFClause(nil), group...))
		}
	}
	return output
}

func appendModelViewerDirectTextureHistory(
	mesh *modelViewerDirectMesh,
	assignments []modelViewerDirectTextureAssignment,
	resourceMap map[string]modelViewerResource,
	zzmi bool,
) {
	if mesh == nil {
		return
	}
	for _, assignment := range assignments {
		if resource, ok := resourceMap[modelViewerNormalizeKey(assignment.resource)]; ok {
			assignment.file = resource.Filename
		}
		if zzmi && assignment.textureSlot >= 0 && isZZMIAuxiliaryTexture(assignment.resource, assignment.file) {
			continue
		}
		if assignment.role == "diffuse" {
			mesh.textureAuthored = mesh.textureAuthored || assignment.authored
			if mesh.textureDefaultFile == "" && assignment.file != "" {
				mesh.textureDefaultFile = assignment.file
			}
		}
		mesh.textureAssignments = mergeModelViewerTextureAssignment(mesh.textureAssignments, assignment)
	}
}

func appendModelViewerSlotTextureCandidates(
	mesh *modelViewerDirectMesh,
	assignments []modelViewerDirectTextureAssignment,
	resourceMap map[string]modelViewerResource,
) {
	for _, assignment := range assignments {
		if resource, ok := resourceMap[modelViewerNormalizeKey(assignment.resource)]; ok {
			assignment.file = resource.Filename
		}
		if strings.HasPrefix(assignment.role, "ps-t[") {
			mesh.filterTextures = mergeModelViewerTextureAssignment(mesh.filterTextures, assignment)
		} else {
			mesh.slotTextureCandidates = mergeModelViewerTextureAssignment(mesh.slotTextureCandidates, assignment)
		}
	}
}

func mergeModelViewerTextureAssignment(
	assignments []modelViewerDirectTextureAssignment,
	assignment modelViewerDirectTextureAssignment,
) []modelViewerDirectTextureAssignment {
	resource := modelViewerNormalizeKey(assignment.resource)
	for index := range assignments {
		existing := &assignments[index]
		if existing.role != assignment.role ||
			existing.resource != assignment.resource && modelViewerNormalizeKey(existing.resource) != resource {
			continue
		}
		existing.conditions = modelViewerDNFOr(existing.conditions, assignment.conditions)
		existing.authored = existing.authored || assignment.authored
		existing.borrowed = existing.borrowed && assignment.borrowed
		if existing.file == "" {
			existing.file = assignment.file
		}
		return assignments
	}
	assignment.conditions = cloneModelViewerDNF(assignment.conditions)
	return append(assignments, assignment)
}

func resourceFilenames(resourceMap map[string]modelViewerResource, names []string) []string {
	return lo.FilterMap(names, func(name string, _ int) (string, bool) {
		resource, ok := resourceMap[modelViewerNormalizeKey(name)]
		return resource.Filename, ok && resource.Filename != ""
	})
}

func collectHashVertexBuffers(sections []modINISection) (map[string]string, map[string]string) {
	positions := map[string]string{}
	texcoords := map[string]string{}
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "TextureOverride") {
			continue
		}
		hash := extractSectionHash(section.Name)
		if hash == "" {
			continue
		}
		vb0 := modelViewerTrimTextureValue(section.Value("vb0"))
		vb1 := modelViewerTrimTextureValue(section.Value("vb1"))
		if vb0 != "" {
			if _, exists := positions[hash]; !exists {
				positions[hash] = vb0
			}
		}
		if vb1 != "" {
			if _, exists := texcoords[hash]; !exists {
				texcoords[hash] = vb1
			}
		}
	}
	return positions, texcoords
}

func recordDrawCopies(record modelViewerDirectDrawRecord) int {
	if record.copies < 1 {
		return 1
	}
	return record.copies
}

// collectModelViewerOverrideHashes maps each TextureOverride section, by normalized name, to the hash it matches.
func collectModelViewerOverrideHashes(sections []modINISection) map[string]string {
	hashes := make(map[string]string)
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "TextureOverride") {
			continue
		}
		if hash := strings.ToLower(strings.TrimSpace(section.Value("hash"))); hash != "" {
			hashes[modelViewerNormalizeKey(section.Name)] = hash
		}
	}
	return hashes
}

func collectMotionDraws(sections []modINISection, hashes map[string]string) map[string]MotionDraw {
	draws := make(map[string]MotionDraw)
	for _, section := range sections {
		name := modelViewerNormalizeKey(section.Name)
		hash := hashes[name]
		if hash == "" || !strings.EqualFold(section.Header, "TextureOverride") {
			continue
		}
		first, err := strconv.Atoi(section.Value("match_first_index"))
		if err == nil && first >= 0 {
			draws[name] = MotionDraw{Hash: hash, FirstIndex: first}
		}
	}
	return draws
}

func extractSectionHash(name string) string {
	if match := sectionHashUnderscoreRE.FindStringSubmatch(name); len(match) > 1 {
		return strings.ToLower(match[1])
	}
	if match := sectionHashBareRE.FindString(name); match != "" {
		return strings.ToLower(match)
	}
	return ""
}

func sectionHandlingSkip(section modINISection) bool {
	return strings.EqualFold(strings.TrimSpace(section.Value("handling")), "skip")
}

var (
	modelViewerLODOverrideRE = regexp.MustCompile(`(?i)_LOD\d*$`)
	modelViewerDotLODRE      = regexp.MustCompile(`(?i)\.LOD(\d+)(?:_\d+)*$`)
	modelViewerPreviewLOD    = ModelViewerDNF{{{Var: "lodlevel", Value: "0"}}}
)

func isModelViewerPreviewSkippedOverride(name string) bool {
	dotLOD := modelViewerDotLODRE.FindStringSubmatch(name)
	return dotLOD != nil && dotLOD[1] != "0" || modelViewerLODOverrideRE.MatchString(name)
}

func keepModelViewerPreviewLODRecords(records []modelViewerDirectDrawRecord) []modelViewerDirectDrawRecord {
	kept := make([]modelViewerDirectDrawRecord, 0, len(records))
	for _, record := range records {
		if modelViewerDNFIntersects(unscopedModelViewerDNF(record.conditions), modelViewerPreviewLOD) {
			kept = append(kept, record)
		}
	}
	return kept
}

func unscopedModelViewerDNF(dnf ModelViewerDNF) ModelViewerDNF {
	output := cloneModelViewerDNF(dnf)
	for _, group := range output {
		for index := range group {
			group[index].Var = unscopedModelViewerVariable(group[index].Var)
		}
	}
	return output
}

var (
	modelViewerComponentTrailingLettersRE = regexp.MustCompile(`[A-Za-z]+$`)
	modelViewerComponentTrailingWordRE    = regexp.MustCompile(`[A-Z][a-z]+$`)
)

// collectModelViewerComponentBuffers mirrors Electron's resolveComponentBuffers:
// TextureOverrides whose name ends in Blend/Texcoord/Position bind vertex
// buffers per component family ("RobinSummerettoHeadBlend" -> component
// "RobinSummerettoHead"), which is the only linkage XXMI-generated INIs provide
// between buffer overrides and the draw sections that reference the IBs.
func collectModelViewerComponentBuffers(
	sections []modINISection,
	resourceMap map[string]modelViewerResource,
) (map[string]string, map[string]string) {
	componentPositions := make(map[string]string)
	componentTexcoords := make(map[string]string)
	assign := func(mapping map[string]string, component, value string) {
		key := modelViewerNormalizeKey(component)
		value = modelViewerTrimResourcePrefix(value)
		if key == "" || value == "" {
			return
		}
		if _, exists := mapping[key]; !exists {
			mapping[key] = value
		}
	}
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "TextureOverride") {
			continue
		}
		if component, ok := trimModelViewerOverrideSuffix(section.Name, "Texcoord"); ok {
			if value := section.Value("vb1"); value != "" {
				assign(componentTexcoords, component, value)
			}
		}
	}
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "TextureOverride") {
			continue
		}
		if component, ok := trimModelViewerOverrideSuffix(section.Name, "Blend"); ok {
			if value := section.Value("vb0"); value != "" {
				assign(componentPositions, component, value)
			}
			key := modelViewerNormalizeKey(component)
			if value := modelViewerTrimResourcePrefix(section.Value("vb1")); value != "" {
				if _, exists := componentTexcoords[key]; !exists {
					if resource, ok := resourceMap[modelViewerNormalizeKey(value)]; !ok || resource.Stride != 32 {
						componentTexcoords[key] = value
					}
				}
			}
		} else if component, ok := trimModelViewerOverrideSuffix(section.Name, "Position"); ok {
			if value := section.Value("vb0"); value != "" {
				assign(componentPositions, component, value)
			}
		}
	}
	return componentPositions, componentTexcoords
}

// collectModelViewerComponentBufferAssignments indexes command-list and dotted LOD bindings by component and by
// hashes embedded in override names. Standalone blend bindings can also follow the position resource.
func collectModelViewerComponentBufferAssignments(
	sections []modINISection,
	variables modelViewerConditionVariables,
	resources map[string]modelViewerResource,
	bufferConditions *modelViewerBufferConditions,
	zzmiTexcoords map[string]zzmiTexcoordMaterial,
) (components, hashes map[string]map[string][]modelViewerSymbolicAssignment, positionBlends map[string]string, err error) {
	components = make(map[string]map[string][]modelViewerSymbolicAssignment)
	hashes = make(map[string]map[string][]modelViewerSymbolicAssignment)
	positionBlends = make(map[string]string)
	store := func(buffers map[string]map[string][]modelViewerSymbolicAssignment, slot, key string,
		assignments []modelViewerSymbolicAssignment,
	) {
		if buffers[slot] == nil {
			buffers[slot] = make(map[string][]modelViewerSymbolicAssignment)
		}
		buffers[slot][key] = assignments
	}
	directTexcoords := make(map[string]bool)
	roots := newModelViewerSymbolicRootScanner(sections, variables)
	for _, suffix := range []string{"Texcoord", "Blend", "Position"} {
		for _, section := range sections {
			if !strings.EqualFold(section.Header, "TextureOverride") ||
				isModelViewerPreviewSkippedOverride(section.Name) {
				continue
			}
			lod := modelViewerDotLODRE.FindStringIndex(section.Name)
			name := section.Name
			if lod != nil {
				name = name[:lod[0]]
			}
			component, ok := trimModelViewerOverrideSuffix(name, suffix)
			if !ok || component == "" {
				continue
			}
			key := modelViewerNormalizeKey(component)
			directTexcoord := suffix == "Texcoord" && lod == nil && section.Value("vb1") != ""
			if directTexcoord {
				directTexcoords[key] = true
			}
			hasRun := section.Value("run") != ""
			collectMaterial := zzmiTexcoords != nil && suffix == "Texcoord" && lod == nil
			scanDirectTexcoord := collectMaterial && directTexcoord
			if lod == nil && !hasRun && !scanDirectTexcoord &&
				(section.Value("vb0") == "" || section.Value("vb2") == "") {
				continue
			}
			state, conditionVariables, scanErr := roots.scan(section, nil)
			if scanErr != nil {
				return nil, nil, nil, scanErr
			}
			if len(state.bufferAssignments("ib")) > 0 {
				continue
			}
			if collectMaterial && !state.explicitDraw {
				if _, exists := zzmiTexcoords[key]; !exists {
					material, ok, err := collectZZMITexcoordMaterial(state)
					if err != nil {
						return nil, nil, nil, err
					}
					if ok {
						zzmiTexcoords[key] = material
					}
				}
			}
			if lod == nil && !hasRun {
				blends := state.bufferAssignments("vb2")
				var blend string
				if len(blends) == 1 && modelViewerDNFIsTrue(blends[0].conditions) {
					blend = blends[0].resource
				}
				for _, position := range state.bufferAssignments("vb0") {
					key := modelViewerNormalizeKey(position.resource)
					selected := blend
					if previous, exists := positionBlends[key]; exists &&
						modelViewerNormalizeKey(previous) != modelViewerNormalizeKey(blend) {
						selected = ""
					}
					positionBlends[key] = selected
				}
				continue
			}
			hash := extractSectionHash(section.Name)
			for _, slot := range []string{"vb0", "vb1", "vb2"} {
				byComponent := len(components[slot][key]) == 0
				byHash := hash != "" && len(hashes[slot][hash]) == 0
				if !byComponent && !byHash {
					continue
				}
				assignments := state.bufferAssignments(slot)
				if slot == "vb1" && suffix != "Texcoord" {
					if directTexcoords[key] {
						continue
					}
					assignments = lo.Filter(assignments, func(assignment modelViewerSymbolicAssignment, _ int) bool {
						return resources[modelViewerNormalizeKey(assignment.resource)].Stride != 32
					})
				}
				if len(assignments) == 0 {
					continue
				}
				var covered ModelViewerDNF
				for _, assignment := range assignments {
					covered = append(covered, assignment.conditions...)
				}
				covered = normalizeModelViewerDNFWithDomains(covered, conditionVariables.domains)
				if unbound := bufferConditions.unbound(covered); len(unbound) != 0 {
					assignments = append(slices.Clone(assignments), modelViewerSymbolicAssignment{conditions: unbound})
				}
				if byComponent {
					store(components, slot, key, assignments)
				}
				if byHash {
					store(hashes, slot, hash, assignments)
				}
			}
		}
	}
	return components, hashes, positionBlends, nil
}

type modelViewerBufferConditions struct {
	rules  []ModelViewerStateRule
	guards map[string]bool
}

func (c *modelViewerBufferConditions) and(left, right ModelViewerDNF) ModelViewerDNF {
	if conditions, exact := modelViewerExactDNFAnd(left, right); exact {
		return conditions
	}
	return ModelViewerDNF{{c.guard(left, "1"), c.guard(right, "1")}}
}

func (c *modelViewerBufferConditions) unbound(covered ModelViewerDNF) ModelViewerDNF {
	unbound := modelViewerDNFTrue()
	for _, group := range covered {
		var exact bool
		unbound, exact = modelViewerExactDNFAnd(unbound, modelViewerDNFNot(ModelViewerDNF{group}))
		if !exact || len(unbound) > maxModelViewerDNFGroups {
			return ModelViewerDNF{{c.guard(covered, "0")}}
		}
		if len(unbound) == 0 {
			break
		}
	}
	return unbound
}

// guard defers evaluation of an expression whose expansion would exceed the DNF limit.
func (c *modelViewerBufferConditions) guard(conditions ModelViewerDNF, value string) ModelViewerDNFClause {
	key := sha256.Sum256([]byte(modelViewerSymbolicDNFKey(conditions)))
	name := fmt.Sprintf("commandbufferguard%x", key)
	if !c.guards[name] {
		if c.guards == nil {
			c.guards = make(map[string]bool)
		}
		c.guards[name] = true
		c.rules = append(c.rules,
			ModelViewerStateRule{Var: name, Value: "0", Conditions: modelViewerDNFTrue()},
			ModelViewerStateRule{Var: name, Value: "1", Conditions: cloneModelViewerDNF(conditions)},
		)
	}
	return ModelViewerDNFClause{Var: name, Value: value}
}

func trimModelViewerOverrideSuffix(name, suffix string) (string, bool) {
	if len(name) < len(suffix) || !strings.EqualFold(name[len(name)-len(suffix):], suffix) {
		return "", false
	}
	return name[:len(name)-len(suffix)], true
}

// modelViewerComponentFromIB mirrors Electron's ibResToComponent for
// scanner-trimmed IB resource names ("RobinSummerettoHeadAIB" ->
// "RobinSummerettoHead").
func modelViewerComponentFromIB(ibResource string, dotLOD bool) string {
	value := strings.TrimSuffix(modelViewerIBBaseName(ibResource, dotLOD), "IB")
	if len(value) > 0 && value[len(value)-1] >= 'A' && value[len(value)-1] <= 'Z' {
		value = value[:len(value)-1]
	}
	return value
}

func modelViewerIBBaseName(ibResource string, dotLOD bool) string {
	value := strings.TrimSpace(ibResource)
	if base, _, qualified := strings.Cut(value, "."); dotLOD && qualified && strings.HasSuffix(base, "IB") {
		return base
	}
	return trimModelViewerNumericSuffix(value)
}

// A direct binding at a closer component name already supplied the slot.
func lookupModelViewerComponentValue[T any](mapping map[string]T, component string, direct map[string]string) T {
	var zero T
	if len(mapping) == 0 {
		return zero
	}
	for _, candidate := range []string{
		component,
		modelViewerComponentTrailingLettersRE.ReplaceAllString(component, ""),
		modelViewerComponentTrailingWordRE.ReplaceAllString(component, ""),
	} {
		if candidate == "" {
			continue
		}
		key := modelViewerNormalizeKey(candidate)
		if value, ok := mapping[key]; ok {
			return value
		}
		if _, ok := direct[key]; ok {
			return zero
		}
	}
	return zero
}
