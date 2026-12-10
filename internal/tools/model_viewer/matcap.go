package modelviewer

import (
	"regexp"
	"slices"
	"strings"

	"github.com/samber/lo"
)

const MatCapLayers = 3

var matCapCommand = regexp.MustCompile(
	`(?i)^commandlist(?:\\kat(?:matcapfx|fxmatcap)\\|__\d+_kat(?:matcapfx|fxmatcap)__)(clear|reset|setparams|set)$`,
)

var matCapVariable = regexp.MustCompile(
	`(?i)^\$(?:\\(?:katmatcapfx|katfxmatcap)\\|mvscope\d+)?matcap([123])_?(blend|opacity|alpha|strength|mask_?opacity)$`,
)

var matCapTextureRoles = [MatCapLayers][2]string{
	{"matcap1", "matcap_mask1"},
	{"matcap2", "matcap_mask2"},
	{"matcap3", "matcap_mask3"},
}

func matCapSlotRole(slot int, efmi bool) string {
	if efmi && (slot == 122 || slot == 123) {
		return matCapTextureRoles[2][123-slot]
	}
	switch slot {
	case 125:
		return matCapTextureRoles[0][0]
	case 126:
		return matCapTextureRoles[0][1]
	case 124:
		return matCapTextureRoles[1][0]
	case 127:
		return matCapTextureRoles[1][1]
	case 122:
		return matCapTextureRoles[2][0]
	case 123:
		return matCapTextureRoles[2][1]
	default:
		return ""
	}
}

type matCapParameter uint8

const (
	matCapBlend matCapParameter = iota
	matCapOpacity
	matCapStrength
	matCapMaskOpacity
)

const matCapParameterCount = int(matCapMaskOpacity) + 1

type modelViewerMatCapParameter struct {
	Layer      uint8           `json:"layer"`
	Parameter  matCapParameter `json:"parameter"`
	Value      float32         `json:"value"`
	Conditions ModelViewerDNF  `json:"conditions"`
}

type ModelViewerMatCap struct {
	TextureKey      *string                     `json:"textureKey,omitempty"`
	TextureVariants []ModelViewerTextureVariant `json:"textureVariants,omitempty"`
	MaskKey         *string                     `json:"maskKey,omitempty"`
	MaskVariants    []ModelViewerTextureVariant `json:"maskVariants,omitempty"`
}

type ViewerMatCapState struct {
	TextureKey, MaskKey                   string
	Blend, Opacity, Strength, MaskOpacity float32
}

func (m *ModelViewerMeshTransport) assignMatCapTexture(role, key string, conditions ModelViewerDNF) bool {
	for index, roles := range matCapTextureRoles {
		layer := &m.MatCaps[index]
		var slot modelViewerTextureSlot
		switch role {
		case roles[0]:
			slot = modelViewerTextureSlot{&layer.TextureKey, &layer.TextureVariants}
		case roles[1]:
			slot = modelViewerTextureSlot{&layer.MaskKey, &layer.MaskVariants}
		default:
			continue
		}
		if modelViewerDNFIsTrue(conditions) {
			*slot.key = lo.ToPtr(key)
		} else {
			*slot.variants = append(*slot.variants, ModelViewerTextureVariant{Conditions: conditions, TexKey: key})
		}
		return true
	}
	return false
}

func (m *ModelViewerMeshTransport) matCapsAt(state map[string]any) [MatCapLayers]ViewerMatCapState {
	var result [MatCapLayers]ViewerMatCapState
	for i, layer := range m.MatCaps {
		key := viewerEvalResolveTexture(layer.TextureVariants, layer.TextureKey, state)
		if key == "" {
			continue
		}
		result[i] = ViewerMatCapState{
			TextureKey: key, MaskKey: viewerEvalResolveTexture(layer.MaskVariants, layer.MaskKey, state),
			Blend: 1, Opacity: 1, Strength: 1, MaskOpacity: 1,
		}
	}
	for _, assignment := range m.MatCapParameters {
		if assignment.Layer >= MatCapLayers {
			continue
		}
		layer := &result[assignment.Layer]
		if layer.TextureKey == "" || !viewerEvalDNFSatisfied(assignment.Conditions, state) {
			continue
		}
		switch assignment.Parameter {
		case matCapBlend:
			layer.Blend = assignment.Value
		case matCapOpacity:
			layer.Opacity = assignment.Value
		case matCapStrength:
			layer.Strength = assignment.Value
		case matCapMaskOpacity:
			layer.MaskOpacity = assignment.Value
		}
	}
	return result
}

func hasMatCapCommands(sections []modINISection) bool {
	for _, section := range sections {
		params := false
		modelViewerSectionAssignments(section, func(key, value string) {
			if strings.EqualFold(key, "run") && matCapCommand.MatchString(value) {
				params = true
			}
		})
		if params {
			return true
		}
	}
	return false
}

type modelViewerMatCapBindings struct {
	pending, applied []modelViewerMatCapParameter
}

func (c *modelViewerSymbolicScanContext) assignMatCapParameter(
	state *modelViewerSymbolicSectionState, key, value string, conditions ModelViewerDNF,
) {
	match := matCapVariable.FindStringSubmatch(key)
	if match == nil {
		return
	}
	resolved, ok := c.numericExpressionValues(value, c.variables.defaults)
	if !ok {
		return
	}
	parameter := matCapBlend
	switch strings.ToLower(match[2]) {
	case "opacity", "alpha":
		parameter = matCapOpacity
	case "strength":
		parameter = matCapStrength
	case "mask_opacity", "maskopacity":
		parameter = matCapMaskOpacity
	}
	for _, item := range resolved.values {
		if when := modelViewerDNFAnd(item.conditions, conditions); len(when) > 0 {
			state.matCaps.pending = append(state.matCaps.pending, modelViewerMatCapParameter{
				Layer: match[1][0] - '1', Parameter: parameter, Value: float32(item.value), Conditions: when,
			})
		}
	}
}

func (s *modelViewerSymbolicSectionState) applyMatCapCommand(command string, conditions ModelViewerDNF) {
	if strings.EqualFold(command, "setparams") || strings.EqualFold(command, "set") {
		if modelViewerDNFIsTrue(conditions) {
			s.matCaps.applied = slices.Clone(s.matCaps.pending)
			return
		}
		for _, value := range s.matCaps.pending {
			value.Conditions = modelViewerDNFAnd(value.Conditions, conditions)
			if len(value.Conditions) != 0 {
				s.matCaps.applied = append(s.matCaps.applied, value)
			}
		}
		return
	}
	if modelViewerDNFIsTrue(conditions) {
		s.matCaps = modelViewerMatCapBindings{}
	} else {
		for layer := range MatCapLayers {
			for parameter := range matCapParameterCount {
				reset := modelViewerMatCapParameter{
					Layer: uint8(layer), Parameter: matCapParameter(parameter), Value: 1, Conditions: conditions,
				}
				s.matCaps.pending = append(s.matCaps.pending, reset)
				s.matCaps.applied = append(s.matCaps.applied, reset)
			}
		}
	}
	for _, roles := range matCapTextureRoles {
		for _, role := range roles {
			if len(s.textures[role]) != 0 {
				s.appendTexture(role, modelViewerSymbolicAssignment{conditions: conditions})
			}
		}
	}
}

func (s *modelViewerSymbolicSectionState) matCapParametersAt(scope ModelViewerDNF) []modelViewerMatCapParameter {
	var output []modelViewerMatCapParameter
	for _, parameter := range s.matCaps.applied {
		parameter.Conditions = modelViewerDNFAnd(parameter.Conditions, scope)
		if len(parameter.Conditions) != 0 {
			output = append(output, parameter)
		}
	}
	return output
}
