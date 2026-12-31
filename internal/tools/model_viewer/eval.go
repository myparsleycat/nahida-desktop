package modelviewer

import (
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

type viewerEvalMesh struct {
	ID                   string
	OffsetY              float32
	Visible              bool
	TexKey               string
	NormalMapKey         string
	LightMapKey          string
	MaterialMapKey       string
	CutoutMapKey         string
	MatCaps              [MatCapLayers]ViewerMatCapState
	PositionVariantIndex *int
	OriginalHairHidden   bool
	// ChoiceKeys holds the resolved keys of the mesh's texture choices, which the UI may draw in place of its own.
	ChoiceKeys []string
}

func (mesh *viewerEvalMesh) fillZZMITextures(overrides []ModelViewerZZMITextureOverride, state map[string]any) {
	for _, override := range overrides {
		var key *string
		switch override.Role {
		case OriginalTextureDiffuse:
			key = &mesh.TexKey
		case OriginalTextureNormal:
			key = &mesh.NormalMapKey
		case OriginalTextureLight:
			key = &mesh.LightMapKey
		case OriginalTextureMaterial:
			key = &mesh.MaterialMapKey
		}
		if key != nil && *key == "" {
			*key = override.Resolve(state)
		}
	}
}

type viewerEvalClipClock struct {
	timer   ModelViewerAnimationTimer
	enabled bool
	fps     float64
	segment ModelViewerAnimationSegment
}

type viewerEvalState struct {
	State       map[string]any
	Meshes      []viewerEvalMesh
	FaceTexKey  string
	faceMorphs  []ViewerFaceMorph
	HiddenBangs map[string]bool
	clipClocks  []viewerEvalClipClock
}

func viewerEvalLookup(state map[string]any, variable string) (any, bool) {
	if value, ok := state[variable]; ok {
		return value, true
	}
	lowered := strings.ToLower(variable)
	for key, value := range state {
		if strings.ToLower(key) == lowered {
			return value, true
		}
	}
	return nil, false
}

// viewerEvalDNFSatisfied treats a nil DNF like an empty one, as the DNF
// builders do: modelViewerDNFAnd returns nil when every alternative contradicts.
func viewerEvalDNFSatisfied(dnf ModelViewerDNF, state map[string]any) bool {
	if len(dnf) == 0 {
		return false
	}
	for _, group := range dnf {
		matched := true
		for _, clause := range group {
			current, ok := viewerEvalLookup(state, clause.Var)
			if !ok {
				continue
			}
			equal := equalModelViewerDNFValues(modelViewerString(current), clause.Value)
			if equal == clause.Negate {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func viewerEvalApplyStateRules(state map[string]any, rules []ModelViewerStateRule) map[string]any {
	next := cloneViewerEvalState(state)
	for _, rule := range rules {
		if viewerEvalDNFSatisfied(rule.Conditions, next) {
			next[rule.Var] = rule.Value
		}
	}
	return next
}

func viewerEvalResolveTexture(variants []ModelViewerTextureVariant, fallback *string, state map[string]any) string {
	for index := len(variants) - 1; index >= 0; index-- {
		if viewerEvalDNFSatisfied(variants[index].Conditions, state) {
			return variants[index].TexKey
		}
	}
	if fallback == nil {
		return ""
	}
	return *fallback
}

func viewerEvalResolvePositionIndex(variants []ModelViewerPositionVariant, state map[string]any) *int {
	if len(variants) == 0 {
		return nil
	}
	for index := len(variants) - 1; index >= 0; index-- {
		if viewerEvalDNFSatisfied(variants[index].Conditions, state) {
			value := index
			return &value
		}
	}
	return nil
}

func viewerEvalMenuGuardHolds(when *ModelViewerMenuGuard, state map[string]any) bool {
	if when == nil {
		return true
	}
	current, ok := viewerEvalLookup(state, when.Var)
	if !ok {
		return false
	}
	if when.Op == "==" {
		return modelViewerString(current) == when.Value
	}
	if when.Op == "!=" {
		return modelViewerString(current) != when.Value
	}
	left, leftOK := anyToFloat(current)
	right, rightOK := parseViewerEvalNumber(when.Value)
	if !leftOK || !rightOK || math.IsNaN(left) || math.IsInf(left, 0) || math.IsNaN(right) || math.IsInf(right, 0) {
		return false
	}
	switch when.Op {
	case ">":
		return left > right
	case "<":
		return left < right
	case ">=":
		return left >= right
	case "<=":
		return left <= right
	}
	return false
}

func applyViewerVariableSelection(state map[string]any, variable ModelViewerVariable, value any) map[string]any {
	next := cloneViewerEvalState(state)
	next[variable.ID] = value
	for _, effect := range variable.Effects {
		holds := viewerEvalMenuGuardHolds(effect.When, next)
		for index := 0; holds && index < len(effect.Also); index++ {
			holds = viewerEvalMenuGuardHolds(&effect.Also[index], next)
		}
		if holds {
			next[effect.Var] = effect.Value
		}
	}
	return next
}

func evaluateViewerTransport(payload ModelViewerTransport, state map[string]any) viewerEvalState {
	return evaluateViewerTransportInForm(payload, state, "")
}

func (payload *ModelViewerTransport) ResolveState(state map[string]any) map[string]any {
	return viewerEvalApplyStateRules(mergeViewerEvalState(payload.DefaultState, state), payload.StateRules)
}

// evaluateViewerTransportInForm hides the meshes outside form the way the
// renderer's evaluateViewerState does; an empty form selects every mesh.
func evaluateViewerTransportInForm(payload ModelViewerTransport, state map[string]any, form string) viewerEvalState {
	resolved := payload.ResolveState(state)
	evaluated := viewerEvalState{
		State:      resolved,
		Meshes:     make([]viewerEvalMesh, len(payload.Meshes)),
		FaceTexKey: ViewerFaceTexture(payload, resolved, form),
		faceMorphs: payload.ResolveFaceMorphs(resolved, form),
	}
	for index, mesh := range payload.Meshes {
		positionIndex := viewerEvalResolvePositionIndex(mesh.PositionVariants, resolved)
		inForm := viewerFormVisible(mesh.Form, form)
		offset, ok := mesh.OffsetVariants.resolve(resolved)
		if !ok {
			offset = mesh.OffsetY
		}
		evaluated.Meshes[index] = viewerEvalMesh{
			ID:                   mesh.ID,
			OffsetY:              offset,
			Visible:              inForm && viewerEvalMeshVisible(mesh, resolved, positionIndex),
			OriginalHairHidden:   inForm && viewerEvalDNFSatisfied(mesh.OriginalHairOverride, resolved),
			TexKey:               viewerEvalResolveTexture(mesh.TextureVariants, mesh.TexKey, resolved),
			NormalMapKey:         viewerEvalResolveTexture(mesh.NormalMapVariants, mesh.NormalMapKey, resolved),
			LightMapKey:          viewerEvalResolveTexture(mesh.LightMapVariants, mesh.LightMapKey, resolved),
			MaterialMapKey:       viewerEvalResolveTexture(mesh.MaterialMapVariants, mesh.MaterialMapKey, resolved),
			CutoutMapKey:         viewerEvalResolveTexture(mesh.CutoutMapVariants, mesh.CutoutMapKey, resolved),
			MatCaps:              mesh.matCapsAt(resolved),
			PositionVariantIndex: positionIndex,
			ChoiceKeys:           viewerEvalChoiceKeys(mesh.TextureChoices, resolved),
		}
	}
	for _, override := range payload.bangOverrides {
		if override.active(resolved, form) {
			if evaluated.HiddenBangs == nil {
				evaluated.HiddenBangs = make(map[string]bool)
			}
			evaluated.HiddenBangs[override.character] = true
		}
	}
	return evaluated
}

func (offsets modelViewerOffsets) resolve(state map[string]any) (float32, bool) {
	for _, offset := range slices.Backward(offsets) {
		if viewerEvalDNFSatisfied(offset.Conditions, state) {
			return offset.OffsetY, true
		}
	}
	return 0, false
}

func viewerEvalMeshVisible(mesh ModelViewerMeshTransport, resolved map[string]any, positionIndex *int) bool {
	return viewerEvalDNFSatisfied(mesh.Conditions, resolved) &&
		(len(mesh.PositionVariants) == 0 || positionIndex != nil)
}

func viewerEvalChoiceKeys(choices []ModelViewerTextureChoice, resolved map[string]any) []string {
	var keys []string
	for i := range choices {
		for _, slot := range choices[i].slots() {
			keys = append(keys, viewerEvalResolveTexture(*slot.variants, *slot.key, resolved))
		}
	}
	return keys
}

// ViewerMeshState is how one mesh of a transport draws in a viewer state.
type ViewerMeshState struct {
	Finish          MaterialFinish
	Generated       []*GeneratedTexture
	Visible         bool
	OffsetY         float32
	TexKey          string
	NormalMapKey    string
	LightMapKey     string
	MaterialMapKey  string
	CutoutMapKey    string
	MatCaps         [MatCapLayers]ViewerMatCapState
	FaceSDFMapKey   string
	HighlightMapKey string
	RampMapKey      string
	// PositionVariant indexes the mesh's PositionVariants, or is -1 for its base positions.
	PositionVariant int
	// ShapeWeights holds a weight per entry of the mesh's ShapeTargets.
	ShapeWeights []float64

	OriginalHairHidden bool
}

// EvaluateViewerState resolves state over the transport's defaults and state rules, and returns the
// resolved state with the state of each mesh in Meshes order. An empty form selects every mesh.
func EvaluateViewerState(
	payload ModelViewerTransport,
	state map[string]any,
	form string,
) (map[string]any, []ViewerMeshState) {
	evaluated := evaluateViewerTransportInForm(payload, state, form)
	meshes := make([]ViewerMeshState, len(evaluated.Meshes))
	for index, mesh := range evaluated.Meshes {
		variant := -1
		if mesh.PositionVariantIndex != nil {
			variant = *mesh.PositionVariantIndex
		}
		meshes[index] = ViewerMeshState{
			Visible:         mesh.Visible,
			OffsetY:         mesh.OffsetY,
			TexKey:          mesh.TexKey,
			NormalMapKey:    mesh.NormalMapKey,
			LightMapKey:     mesh.LightMapKey,
			MaterialMapKey:  mesh.MaterialMapKey,
			CutoutMapKey:    mesh.CutoutMapKey,
			MatCaps:         mesh.MatCaps,
			FaceSDFMapKey:   viewerEvalResolveTexture(nil, payload.Meshes[index].FaceSDFMapKey, nil),
			HighlightMapKey: viewerEvalResolveTexture(nil, payload.Meshes[index].HighlightMapKey, nil),
			RampMapKey:      viewerEvalResolveTexture(nil, payload.Meshes[index].RampMapKey, nil),
			PositionVariant: variant,
			ShapeWeights:    viewerShapeWeights(payload.Meshes[index].ShapeTargets, evaluated.State),

			OriginalHairHidden: mesh.OriginalHairHidden,
		}
	}
	for _, program := range payload.materials {
		program.apply(evaluated.State, payload.Meshes, meshes)
	}
	return evaluated.State, meshes
}

// ViewerFaceTexture returns the key of the face diffuse the mod puts on the face the game draws in the resolved
// state, from the first INI of the form that sets one, or "" when none does.
func ViewerFaceTexture(payload ModelViewerTransport, resolved map[string]any, form string) string {
	for _, face := range payload.FaceTextures {
		if !viewerFormVisible(face.Form, form) {
			continue
		}
		if key := viewerEvalResolveTexture(face.Variants, face.TexKey, resolved); key != "" {
			return key
		}
	}
	return ""
}

func viewerShapeWeights(targets []ModelViewerShapeTarget, state map[string]any) []float64 {
	if len(targets) == 0 {
		return nil
	}
	weights := make([]float64, len(targets))
	for index, target := range targets {
		current, _ := viewerEvalLookup(state, target.Var)
		value, ok := anyToFloat(current)
		if !ok {
			continue
		}
		switch {
		case target.Wave != nil && viewerEvalDNFSatisfied(target.Wave.When, state):
			weights[index] = target.Wave.Amplitude*math.Sin(value*target.Wave.AngularScale) + target.Wave.Bias
		case target.Wave != nil:
		case target.Divisor != 0:
			weights[index] = value / target.Divisor
		default:
			weights[index] = value
		}
	}
	return weights
}

// ApplyViewerVariableSelection returns state with variable set to value and the menu effects that the
// selection triggers applied.
func ApplyViewerVariableSelection(state map[string]any, variable ModelViewerVariable, value any) map[string]any {
	return applyViewerVariableSelection(state, variable, value)
}

func viewerFormVisible(meshForm, selected string) bool {
	return selected == "" || meshForm == "" || meshForm == selected || strings.HasPrefix(selected, meshForm+"::")
}

type viewerBlockingVar struct {
	ID    string
	Label string
	Value any
}

func viewerEvalStatesDiffer(left, right viewerEvalState) bool {
	if len(left.Meshes) != len(right.Meshes) || left.FaceTexKey != right.FaceTexKey ||
		!slices.Equal(left.faceMorphs, right.faceMorphs) ||
		!maps.Equal(left.HiddenBangs, right.HiddenBangs) || !slices.Equal(left.clipClocks, right.clipClocks) {
		return true
	}
	for index := range left.Meshes {
		if left.Meshes[index].Visible != right.Meshes[index].Visible ||
			left.Meshes[index].Visible && left.Meshes[index].OffsetY != right.Meshes[index].OffsetY ||
			left.Meshes[index].OriginalHairHidden != right.Meshes[index].OriginalHairHidden ||
			left.Meshes[index].TexKey != right.Meshes[index].TexKey ||
			left.Meshes[index].NormalMapKey != right.Meshes[index].NormalMapKey ||
			left.Meshes[index].LightMapKey != right.Meshes[index].LightMapKey ||
			left.Meshes[index].MaterialMapKey != right.Meshes[index].MaterialMapKey ||
			left.Meshes[index].CutoutMapKey != right.Meshes[index].CutoutMapKey ||
			left.Meshes[index].MatCaps != right.Meshes[index].MatCaps ||
			!slices.Equal(left.Meshes[index].ChoiceKeys, right.Meshes[index].ChoiceKeys) ||
			viewerEvalIndexValue(
				left.Meshes[index].PositionVariantIndex,
			) != viewerEvalIndexValue(
				right.Meshes[index].PositionVariantIndex,
			) {
			return true
		}
	}
	return false
}

func viewerEvalIndexValue(value *int) int {
	if value == nil {
		return -1
	}
	return *value
}

func buildViewerBlockingVars(payload ModelViewerTransport, testedVar string, state map[string]any) []viewerBlockingVar {
	testedLower := strings.ToLower(testedVar)
	coOccurring := map[string]bool{}
	addDNF := func(dnf ModelViewerDNF) {
		for _, group := range dnf {
			hasTested := false
			for _, clause := range group {
				if strings.ToLower(clause.Var) == testedLower {
					hasTested = true
					break
				}
			}
			if !hasTested {
				continue
			}
			for _, clause := range group {
				if strings.ToLower(clause.Var) != testedLower {
					coOccurring[clause.Var] = true
				}
			}
		}
	}
	for _, mesh := range payload.Meshes {
		addDNF(mesh.Conditions)
		addDNF(mesh.OriginalHairOverride)
		for _, offset := range mesh.OffsetVariants {
			addDNF(offset.Conditions)
		}
		for _, variant := range mesh.PositionVariants {
			addDNF(variant.Conditions)
		}
		for _, variants := range mesh.textureVariantLists() {
			for _, variant := range variants {
				addDNF(variant.Conditions)
			}
		}
	}
	for _, face := range payload.FaceTextures {
		for _, variant := range face.Variants {
			addDNF(variant.Conditions)
		}
	}
	for _, morph := range payload.FaceMorphs {
		for _, variant := range morph.Variants {
			addDNF(variant.Conditions)
		}
	}
	for _, override := range payload.bangOverrides {
		addDNF(override.conditions)
	}
	coOccurringLower := map[string]bool{}
	for name := range coOccurring {
		coOccurringLower[strings.ToLower(name)] = true
	}
	var blocking []viewerBlockingVar
	for _, variable := range payload.Variables {
		if strings.ToLower(variable.ID) == testedLower {
			continue
		}
		directly := coOccurringLower[strings.ToLower(variable.ID)]
		effect := false
		for _, item := range variable.Effects {
			if coOccurringLower[strings.ToLower(item.Var)] {
				effect = true
				break
			}
		}
		if !directly && !effect {
			continue
		}
		current, ok := viewerEvalLookup(state, variable.ID)
		if !ok {
			continue
		}
		blocking = append(blocking, viewerBlockingVar{ID: variable.ID, Label: variable.Label, Value: current})
	}
	return blocking
}

func cloneViewerEvalState(state map[string]any) map[string]any {
	next := make(map[string]any, len(state))
	for key, value := range state {
		next[key] = value
	}
	return next
}

func mergeViewerEvalState(base, overlay map[string]any) map[string]any {
	next := cloneViewerEvalState(base)
	for key, value := range overlay {
		next[key] = value
	}
	return next
}

func anyToFloat(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case string:
		return parseViewerEvalNumber(typed)
	default:
		return parseViewerEvalNumber(modelViewerString(value))
	}
}

func parseViewerEvalNumber(value string) (float64, bool) {
	// Menu guards use JavaScript Number() in the renderer, including whitespace
	// and unsigned radix prefixes; keep backend suggestions consistent with it.
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, true
	}
	if len(value) > 2 && value[0] == '0' {
		base := 0
		switch value[1] {
		case 'x', 'X':
			base = 16
		case 'b', 'B':
			base = 2
		case 'o', 'O':
			base = 8
		}
		if base != 0 {
			number, err := strconv.ParseUint(value[2:], base, 64)
			return float64(number), err == nil
		}
	}
	number, err := strconv.ParseFloat(value, 64)
	return number, err == nil
}
