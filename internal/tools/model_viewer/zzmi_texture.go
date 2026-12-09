package modelviewer

import (
	"maps"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/platform"
)

const (
	zzmiSetTextures    = `CommandList\ZZMI\SetTextures`
	zzmiResourcePrefix = `resource\zzmi\`
	zzmiDiffuse        = zzmiResourcePrefix + "diffuse"
)

type zzmiSlotDiffuse uint8

const (
	zzmiSlotDiffuseNone zzmiSlotDiffuse = iota
	zzmiSlotDiffusePartial
	zzmiSlotDiffuseComplete
)

func isZZMIAuxiliaryTexture(resource, file string) bool {
	for _, name := range []string{resource, strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))} {
		key := modelViewerNormalizeKey(name)
		if strings.HasSuffix(key, "glow") || strings.Contains(key, "glowmap") ||
			strings.Contains(key, "glowgradient") || strings.Contains(key, "emission") ||
			strings.Contains(key, "emissive") {
			return true
		}
	}
	return false
}

func attachZZMISlotDiffuse(
	meshes []modelViewerDirectMesh,
	conditions *modelViewerBufferConditions,
	domains map[string][]any,
) {
	for index := range meshes {
		mesh := &meshes[index]
		if len(mesh.slotTextureCandidates) == 0 || meshHasRole(mesh, "diffuse") {
			continue
		}
		var normal, light ModelViewerDNF
		for _, assignment := range mesh.textureAssignments {
			switch {
			case assignment.role == "normal_map" && assignment.textureSlot == 4:
				normal = modelViewerDNFMergeExact(normal, assignment.conditions)
			case assignment.role == "light_map" && (assignment.textureSlot == 5 || assignment.textureSlot == 6):
				light = modelViewerDNFMergeExact(light, assignment.conditions)
			}
		}
		characterMaps := conditions.and(normal, light)
		var coverage ModelViewerDNF
		firstFile := ""
		for _, candidate := range mesh.slotTextureCandidates {
			filename := filepath.Base(candidate.file)
			if candidate.textureSlot != 3 || !hashImageExtRE.MatchString(filename) ||
				isZZMIAuxiliaryTexture(candidate.resource, candidate.file) ||
				classifyModelViewerTextureRole(candidate.resource) != "diffuse" ||
				classifyModelViewerTextureRole(filename) != "diffuse" {
				continue
			}
			if !isModelViewerNamedDiffuse(filename) {
				supported := characterMaps
				for _, other := range mesh.slotTextureCandidates {
					if other.textureSlot == 9 && platform.SamePathFold(candidate.file, other.file) {
						supported = modelViewerDNFMergeExact(supported, other.conditions)
					}
				}
				candidate.conditions = conditions.and(candidate.conditions, supported)
				if len(candidate.conditions) == 0 {
					continue
				}
			}
			candidate.role = "diffuse"
			mesh.textureAssignments = mergeModelViewerTextureAssignment(mesh.textureAssignments, candidate)
			coverage = modelViewerDNFMergeExact(coverage, candidate.conditions)
			if firstFile == "" {
				firstFile = candidate.file
			}
		}
		if firstFile == "" {
			continue
		}
		mesh.textureDefaultFile = firstFile
		mesh.textureAuthored = true
		mesh.zzmiSlotDiffuse = zzmiSlotDiffusePartial
		if modelViewerDNFGroupsCover(
			normalizeModelViewerDNFWithDomains(coverage, domains),
			normalizeModelViewerDNFWithDomains(mesh.conditions, domains),
		) {
			mesh.zzmiSlotDiffuse = zzmiSlotDiffuseComplete
		}
	}
}

type zzmiTexcoordMaterial struct {
	buffers  map[string]ModelViewerDNF
	textures []modelViewerDirectTextureAssignment
}

func collectZZMITexcoordMaterial(state *modelViewerSymbolicSectionState) (zzmiTexcoordMaterial, bool) {
	bindings := state.bufferAssignments("vb1")
	if len(bindings) == 0 {
		return zzmiTexcoordMaterial{}, false
	}
	material := zzmiTexcoordMaterial{}
	for _, texture := range modelViewerSymbolicTextureHistory(state, modelViewerDNFTrue()) {
		if texture.textureSlot >= 0 && zzmiOriginalRoles[texture.role] != "" {
			material.textures = append(material.textures, texture)
		}
	}
	if len(material.textures) != 0 {
		material.buffers = make(map[string]ModelViewerDNF, len(bindings))
		for _, binding := range bindings {
			key := modelViewerNormalizeKey(binding.resource)
			material.buffers[key] = modelViewerDNFOr(material.buffers[key], binding.conditions)
		}
	}
	return material, true
}

func (material zzmiTexcoordMaterial) bind(
	draw modelViewerResolvedDraw,
	conditions *modelViewerBufferConditions,
) modelViewerDirectDrawRecord {
	record := draw.record
	bufferScope := material.buffers[modelViewerNormalizeKey(draw.state.vb1)]
	if len(bufferScope) == 0 {
		return record
	}
	scope := conditions.and(draw.conditions, bufferScope)
	var inherited []modelViewerDirectTextureAssignment
	for _, texture := range material.textures {
		var overridden ModelViewerDNF
		for _, bindings := range [][]modelViewerDirectTextureAssignment{record.textureHistory, record.slotTextures} {
			for _, binding := range bindings {
				if binding.role == texture.role || binding.textureSlot == texture.textureSlot {
					overridden = modelViewerDNFOr(overridden, binding.conditions)
				}
			}
		}
		texture.conditions = conditions.and(scope, conditions.and(texture.conditions, conditions.unbound(overridden)))
		if len(texture.conditions) != 0 {
			inherited = append(inherited, texture)
		}
	}
	if len(inherited) > 0 {
		record.textureHistory = append(inherited, record.textureHistory...)
	}
	return record
}

// ModelViewerZZMISkinTextures identifies draws that call the legacy skin texture
// hook. Scope identifies their INI unit within the transport.
type ModelViewerZZMISkinTextures struct {
	Scope     int                              `json:"scope"`
	Unbound   []string                         `json:"unbound,omitempty"`
	Overrides []ModelViewerZZMITextureOverride `json:"overrides,omitempty"`
}

type ModelViewerZZMITextureOverride struct {
	Role     string                      `json:"role"`
	Hash     string                      `json:"hash"`
	Variants []ModelViewerTextureVariant `json:"variants"`
}

var zzmiOriginalRoles = map[string]string{
	"diffuse": OriginalTextureDiffuse, "normal_map": OriginalTextureNormal,
	"light_map": OriginalTextureLight, "material_map": OriginalTextureMaterial,
}

func buildZZMISkinTextures(
	mesh *modelViewerDirectMesh,
	item *ModelViewerMeshTransport,
	scope int,
	textures map[string]modelViewerTexturePayload,
) *ModelViewerZZMISkinTextures {
	binding := &ModelViewerZZMISkinTextures{Scope: scope}
	slots := textureChoiceSlots(item)
	for index, role := range [4]string{"diffuse", "normal_map", "light_map", "material_map"} {
		slot := slots[index]
		key := *slot.key
		if !meshHasRole(mesh, role) && (key == nil || *key == "") && len(*slot.variants) == 0 {
			binding.Unbound = append(binding.Unbound, zzmiOriginalRoles[role])
		}
	}
	for _, source := range mesh.zzmiHashTextures {
		override := ModelViewerZZMITextureOverride{Role: zzmiOriginalRoles[source.role], Hash: source.hash}
		for _, file := range source.files {
			override.Variants = append(override.Variants, ModelViewerTextureVariant{
				Conditions: copyModelViewerDNFExact(file.cond),
				TexKey:     textures[modelViewerTextureVariantKey(file.file, source.role, file.file)].Key,
			})
		}
		if !slices.ContainsFunc(override.Variants, func(variant ModelViewerTextureVariant) bool {
			return variant.TexKey != ""
		}) {
			// Keep the hash as evidence of a competing override even when none of its images loaded.
			override.Variants = nil
		}
		binding.Overrides = append(binding.Overrides, override)
	}
	return binding
}

// MatchZZMISharedTextures finds hash replacements for empty slots by the stock
// texture those slots sample. A slot with competing replacements keeps its
// original texture, since the INI does not identify the game's active hash.
func MatchZZMISharedTextures(
	original *CharacterOriginal,
	sources []int,
	meshes []ModelViewerMeshTransport,
) map[int][]ModelViewerZZMITextureOverride {
	if original == nil || original.Game != "ZZMI" || len(sources) != len(meshes) {
		return nil
	}
	type imageFiles struct {
		color, alpha, alphaChannel string
	}
	type textureSlot struct {
		scope             int
		form, role        string
		diffuse, mapImage imageFiles
	}
	filesOf := func(part int, role string) imageFiles {
		texture, ok := original.Texture(part, role)
		if !ok {
			return imageFiles{}
		}
		files := imageFiles{color: texture.Color.File}
		if texture.Alpha != nil {
			files.alpha, files.alphaChannel = texture.Alpha.File, texture.AlphaChannel
		}
		return files
	}
	slotOf := func(index int, role string) (textureSlot, bool) {
		part := sources[index]
		diffuse := filesOf(part, OriginalTextureDiffuse)
		image := diffuse
		if role != OriginalTextureDiffuse {
			image = filesOf(part, role)
		}
		mesh := &meshes[index]
		return textureSlot{
			scope: mesh.ZZMISkinTextures.Scope, form: mesh.Form, role: role, diffuse: diffuse, mapImage: image,
		}, diffuse.color != "" && image.color != ""
	}
	overrides := make(map[textureSlot]ModelViewerZZMITextureOverride)
	for index, mesh := range meshes {
		if mesh.ZZMISkinTextures == nil {
			continue
		}
		for _, override := range mesh.ZZMISkinTextures.Overrides {
			slot, ok := slotOf(index, override.Role)
			if !ok {
				continue
			}
			if previous, found := overrides[slot]; !found {
				overrides[slot] = override
			} else if !reflect.DeepEqual(previous, override) {
				overrides[slot] = ModelViewerZZMITextureOverride{}
			}
		}
	}
	if len(overrides) == 0 {
		return nil
	}
	matches := make(map[int][]ModelViewerZZMITextureOverride)
	for index, mesh := range meshes {
		if mesh.ZZMISkinTextures == nil || len(mesh.TextureChoices) != 0 {
			continue
		}
		for _, role := range mesh.ZZMISkinTextures.Unbound {
			slot, ok := slotOf(index, role)
			if override := overrides[slot]; ok && len(override.Variants) > 0 {
				matches[index] = append(matches[index], override)
			}
		}
	}
	return matches
}

func (t ModelViewerZZMITextureOverride) Resolve(state map[string]any) string {
	return viewerEvalResolveTexture(t.Variants, nil, state)
}

type zzmiDrawMatch struct {
	hash, firstIndex, indexCount string
}

type zzmiTextureMatch struct {
	zzmiDrawMatch
	name     string
	priority int
}

func zzmiTextureMatchOf(section modINISection) zzmiTextureMatch {
	meta := sectionMatchMeta(section)
	return zzmiTextureMatch{
		zzmiDrawMatch: zzmiDrawMatch{
			hash:       meta.hash,
			firstIndex: modelViewerSectionValue(section, "match_first_index"),
			indexCount: modelViewerSectionValue(section, "match_index_count"),
		},
		name:     strings.ToLower(section.Name),
		priority: meta.priority,
	}
}

func (match zzmiDrawMatch) mayMatchSameDraw(other zzmiDrawMatch) bool {
	return match.hash == other.hash &&
		zzmiDrawValuesOverlap(match.firstIndex, other.firstIndex) &&
		zzmiDrawValuesOverlap(match.indexCount, other.indexCount)
}

func zzmiDrawValuesOverlap(left, right string) bool {
	rightRanges := zzmiDrawIndexRanges(right)
	for _, a := range zzmiDrawIndexRanges(left) {
		for _, b := range rightRanges {
			if max(a.start, b.start) < min(a.end, b.end) {
				return true
			}
		}
	}
	return false
}

type zzmiDrawIndexRange struct {
	start, end uint64
}

// Half-open ranges cover the UINT32 draw values. An unrecognized filter may match any value.
func zzmiDrawIndexRanges(filter string) [2]zzmiDrawIndexRange {
	const end = uint64(math.MaxUint32) + 1
	all := [2]zzmiDrawIndexRange{{end: end}}
	operand := strings.TrimLeft(filter, "<>=!")
	value, err := strconv.ParseUint(strings.TrimSpace(operand), 10, 32)
	if err != nil {
		return all
	}
	switch filter[:len(filter)-len(operand)] {
	case "", "=":
		return [2]zzmiDrawIndexRange{{start: value, end: value + 1}}
	case "<":
		return [2]zzmiDrawIndexRange{{end: value}}
	case "<=":
		return [2]zzmiDrawIndexRange{{end: value + 1}}
	case ">":
		return [2]zzmiDrawIndexRange{{start: value + 1, end: end}}
	case ">=":
		return [2]zzmiDrawIndexRange{{start: value, end: end}}
	case "!":
		return [2]zzmiDrawIndexRange{{end: value}, {start: value + 1, end: end}}
	default:
		return all
	}
}

type zzmiTextureOverride struct {
	ini       int
	resources map[string]modINISection
}

func collectSplitZZMITextures(
	parsed []modelViewerParsedINI,
	iniPaths []string,
	drawINI int,
) map[zzmiTextureMatch]zzmiTextureOverride {
	dir := filepath.Dir(iniPaths[drawINI])
	matches := make(map[zzmiTextureMatch]zzmiTextureOverride)
	for index, ini := range parsed {
		if index == drawINI || ini.Namespace != "" || !platform.SamePathFold(dir, filepath.Dir(iniPaths[index])) ||
			slices.ContainsFunc(ini.Sections, sectionHasIBOrDraw) {
			continue
		}
		scanner := newModelViewerSymbolicRootScanner(ini.Sections, modelViewerConditionVariables{})
		for _, section := range ini.Sections {
			if !strings.EqualFold(section.Header, "TextureOverride") {
				continue
			}
			match := zzmiTextureMatchOf(section)
			if match.hash == "" || match.firstIndex == "" || modelViewerSectionValue(section, "handling") != "" {
				continue
			}
			resources := splitZZMISectionTextures(section, scanner)
			if len(resources) == 0 {
				continue
			}
			if _, ambiguous := matches[match]; ambiguous {
				matches[match] = zzmiTextureOverride{}
				continue
			}
			matches[match] = zzmiTextureOverride{ini: index, resources: resources}
		}
	}
	return matches
}

func splitZZMISectionTextures(
	section modINISection,
	scanner *modelViewerSymbolicRootScanner,
) map[string]modINISection {
	setTextures := -1
	for index, line := range section.Lines {
		key, value, ok := strings.Cut(line, "=")
		if strings.HasPrefix(strings.ToLower(line), "if ") {
			return nil
		}
		if !ok {
			continue
		}
		key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
		if key == "run" && strings.EqualFold(value, zzmiSetTextures) {
			if setTextures >= 0 {
				return nil
			}
			setTextures = index
			continue
		}
		if setTextures >= 0 && strings.HasPrefix(key, zzmiResourcePrefix) {
			if _, ok := modelViewerSemanticTextureRole(key); ok {
				return nil
			}
		}
	}
	if setTextures < 0 {
		return nil
	}
	section.Lines = section.Lines[:setTextures]
	state, _, err := scanner.scan(section, nil)
	if err != nil || state.explicitDraw || len(state.buffers["ib"]) != 0 {
		return nil
	}
	bindings := make(map[string]modINISection)
	for key := range state.buffers {
		if _, ok := modelViewerSemanticTextureRole(key); !ok || !strings.HasPrefix(key, zzmiResourcePrefix) {
			continue
		}
		assignments := state.bufferAssignments(key)
		if len(assignments) != 1 || assignments[0].cleared || !modelViewerDNFIsTrue(assignments[0].conditions) {
			continue
		}
		resource := scanner.lookup[modelViewerForeignSectionKey("Resource", assignments[0].resource)]
		if isHashImageResource(modelViewerResource{Filename: modelViewerSectionValue(resource, "filename")}) {
			bindings[key] = resource
		}
	}
	return bindings
}

func splitZZMIHasMatchingDraw(match zzmiDrawMatch, parsed []modelViewerParsedINI, iniPaths []string, dir string) bool {
	for index, ini := range parsed {
		if !platform.SamePathFold(dir, filepath.Dir(iniPaths[index])) {
			continue
		}
		scanner := newModelViewerSymbolicRootScanner(ini.Sections, modelViewerConditionVariables{})
		for _, section := range ini.Sections {
			if !strings.EqualFold(section.Header, "TextureOverride") ||
				!match.mayMatchSameDraw(zzmiTextureMatchOf(section).zzmiDrawMatch) {
				continue
			}
			if sectionHasIBOrDraw(section) {
				return true
			}
			state, _, err := scanner.scan(section, nil)
			if err != nil || state.explicitDraw || len(state.buffers["ib"]) != 0 {
				return true
			}
		}
	}
	return false
}

// The two overrides match the same game draw. Seed the material before the mesh INI's own
// commands so its bindings still win in each conditional branch.
func applySplitZZMITextures(
	sections []modINISection,
	parsed []modelViewerParsedINI,
	iniPaths []string,
	drawINI int,
	folder string,
) ([]modINISection, string) {
	if parsed[drawINI].Namespace != "" || len(parsed) < 2 ||
		!slices.ContainsFunc(sections, sectionHasIBOrDraw) {
		return sections, ""
	}
	matches := collectSplitZZMITextures(parsed, iniPaths, drawINI)
	if len(matches) == 0 {
		return sections, ""
	}

	lookup := modelViewerAssignmentSectionLookup(sections)
	imported := make(map[string]string)
	importTexture := func(ini int, resource modINISection) string {
		alias := modelViewerForeignSectionPrefix(ini, "") + resource.Name
		key := modelViewerNormalizeKey("Resource" + alias)
		if _, exists := lookup[key]; exists {
			return ""
		}
		if previous, exists := imported[key]; exists {
			if previous != alias {
				return ""
			}
			return alias
		}
		resource.Name = alias
		setModelViewerSectionLines(&resource, resource.Lines)
		added := []modINISection{resource}
		rebaseModelViewerResources(added, iniPaths[ini], folder)
		sections = append(sections, added[0])
		imported[key] = alias
		return alias
	}
	companions := make(map[int]bool)
	for index, section := range sections {
		if !strings.EqualFold(section.Header, "TextureOverride") || !sectionHasIBOrDraw(section) {
			continue
		}
		match := zzmiTextureMatchOf(section)
		override := matches[match]
		if len(override.resources) == 0 || !slices.ContainsFunc(section.Lines, func(line string) bool {
			key, value, ok := strings.Cut(line, "=")
			return ok && strings.EqualFold(strings.TrimSpace(key), "run") &&
				strings.EqualFold(strings.TrimSpace(value), zzmiSetTextures)
		}) {
			continue
		}
		var bindings []string
		for _, key := range slices.Sorted(maps.Keys(override.resources)) {
			if alias := importTexture(override.ini, override.resources[key]); alias != "" {
				bindings = append(bindings, key+" = ref Resource"+alias)
			}
		}
		if len(bindings) > 0 {
			companions[override.ini] = true
			setModelViewerSectionLines(&sections[index], append(bindings, section.Lines...))
		}
	}

	// The game supplies the face mesh. Accept a face file from a paired INI only
	// when the candidates agree and the draw is still supplied by the game.
	var face modINISection
	var faceINI int
	draws := make(map[zzmiDrawMatch]bool)
	dir := filepath.Dir(iniPaths[drawINI])
	for match, override := range matches {
		resource := override.resources[zzmiDiffuse]
		file := modelViewerSectionValue(resource, "filename")
		if !companions[override.ini] || !modelViewerNameHasFace(filepath.Base(file)) {
			continue
		}
		hasDraw, found := draws[match.zzmiDrawMatch]
		if !found {
			hasDraw = splitZZMIHasMatchingDraw(match.zzmiDrawMatch, parsed, iniPaths, dir)
			draws[match.zzmiDrawMatch] = hasDraw
		}
		if hasDraw {
			continue
		}
		if face.Name != "" && !platform.SamePathFold(modelViewerSectionValue(face, "filename"), file) {
			return sections, ""
		}
		face, faceINI = resource, override.ini
	}
	if face.Name == "" {
		return sections, ""
	}
	alias := importTexture(faceINI, face)
	return sections, alias
}
