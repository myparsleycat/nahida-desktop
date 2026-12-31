package modelviewer

import (
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
)

func buildModelViewerDirectVariables(
	sections []modINISection,
	bindings []modelViewerSlotBinding,
	defaults map[string]any,
) []ModelViewerVariable {
	seen := make(map[string]bool)
	var output []ModelViewerVariable
	sort.SliceStable(bindings, func(i, j int) bool {
		return bindings[i].AlwaysVisible && !bindings[j].AlwaysVisible
	})
	for _, binding := range bindings {
		if seen[binding.Variable] {
			continue
		}
		seen[binding.Variable] = true
		variable := ModelViewerVariable{
			ID:            binding.Variable,
			Label:         humanizeModelViewerLabel(binding.Variable),
			DefaultValue:  defaults[binding.Variable],
			Order:         len(output),
			Slot:          binding.Slot,
			ControlType:   "buttons",
			alwaysVisible: binding.AlwaysVisible,
			stepCounter:   binding.StepCounter,
		}
		variable.Label, variable.Effects = modelViewerDirectVariableMetadata(sections, binding, variable.Label)
		if variable.DefaultValue == nil && len(binding.Values) > 0 {
			variable.DefaultValue = binding.Values[0]
		}
		for _, value := range binding.Values {
			variable.Values = append(
				variable.Values,
				ModelViewerVariableValue{Value: value, Label: modelViewerString(value)},
			)
		}
		if slider := inferModelViewerSlider(binding.Variable, binding.Values, false); slider != nil {
			variable.ControlType = "slider"
			variable.Slider = slider
		}
		output = append(output, variable)
	}
	return output
}

func prependModelViewerShapeVariables(
	variables []ModelViewerVariable,
	shapeKeys []modelViewerShapeKey,
	defaults map[string]any,
) []ModelViewerVariable {
	seen := make(map[string]bool)
	output := make([]ModelViewerVariable, 0, len(variables))
	for _, shapeKey := range shapeKeys {
		for _, dimension := range shapeKey.Dimensions {
			id := modelViewerNormalizeKey(dimension.VariableID)
			if dimension.wave != nil {
				// The renderer advances the phase itself; only its speed is a control.
				id = modelViewerNormalizeKey(dimension.wave.SpeedVar)
			}
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			defaultValue, ok := defaults[id]
			if !ok {
				defaultValue = float64(0)
			}
			slider := &ModelViewerSlider{Min: 0, Max: 1, Step: 0.01}
			if dimension.Divisor > 0 {
				slider = &ModelViewerSlider{Min: 0, Max: dimension.Divisor, Step: 1}
			}
			output = append(output, ModelViewerVariable{
				ID:            id,
				Label:         humanizeModelViewerLabel(id),
				DefaultValue:  defaultValue,
				Values:        []ModelViewerVariableValue{},
				ControlType:   "slider",
				Slider:        slider,
				alwaysVisible: true,
			})
		}
	}
	for _, variable := range variables {
		id := modelViewerNormalizeKey(variable.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		output = append(output, variable)
	}
	for index := range output {
		output[index].Order = index
	}
	return output
}

func modelViewerDirectVariableMetadata(
	sections []modINISection,
	binding modelViewerSlotBinding,
	fallbackLabel string,
) (string, []ModelViewerMenuEffect) {
	label := fallbackLabel
	if binding.Label != "" {
		label = binding.Label
	}
	var effects []ModelViewerMenuEffect
	for _, section := range sections {
		if !strings.HasPrefix(strings.ToLower(section.Header), "key") {
			continue
		}
		containsBinding := false
		for _, line := range section.Lines {
			assignment := modelViewerMenuAssignRE.FindStringSubmatch(strings.TrimSpace(line))
			if assignment != nil && modelViewerNormalizeKey(assignment[1]) == binding.Variable &&
				strings.Contains(assignment[2], ",") {
				containsBinding = true
				break
			}
		}
		if !containsBinding {
			continue
		}
		fullName := section.Header
		if strings.EqualFold(section.Header, "Key") {
			fullName += section.Name
		}
		if strings.HasPrefix(strings.ToLower(fullName), "key") && len(fullName) > 3 {
			label = fullName[3:]
		}
		for _, line := range section.Lines {
			assignment := modelViewerMenuAssignRE.FindStringSubmatch(strings.TrimSpace(line))
			if assignment == nil {
				continue
			}
			key, raw := assignment[1], strings.TrimSpace(assignment[2])
			if strings.Contains(raw, ",") || modelViewerNormalizeKey(key) == binding.Variable {
				continue
			}
			value := strings.TrimSpace(raw)
			if value != "" {
				effects = append(effects, ModelViewerMenuEffect{Var: modelViewerNormalizeKey(key), Value: value})
			}
		}
	}
	effects = append(effects, binding.Effects...)
	return label, effects
}

type modelViewerNumericPool struct {
	initial float64
	writer  string
	shared  bool
	reset   bool
}

type modelViewerConditionVariables struct {
	defaults map[string]any
	aliases  map[string]ModelViewerDNF
	domains  map[string][]any
	pools    map[string]*modelViewerNumericPool
}

func buildModelViewerConditionVariables(
	sections []modINISection,
	input modelViewerConditionVariables,
) modelViewerConditionVariables {
	// Only a fully analyzed INI has an alias table, even when empty. Its scans share the read-only result.
	if input.aliases != nil {
		return input
	}

	domains := make(map[string][]any, len(input.domains))
	for name, domain := range input.domains {
		domains[name] = slices.Clip(domain)
	}

	bindings := collectModelViewerSlotBindings(sections, input.defaults)
	addModelViewerBindingDomains(domains, bindings)
	for _, clip := range detectModelViewerPresentAnimations(sections, input.defaults, bindings) {
		start, end := clip.FrameStart, clip.FrameEnd
		if clip.Timer != nil {
			// A faster step can skip values that a slower preset visits.
			start, end = clip.Timer.Start, clip.Timer.Limit-1
		}
		for _, variable := range clip.VariableIDs {
			key := modelViewerNormalizeKey(variable)
			current := domains[key]
			for value := start; value <= end; value++ {
				current = appendUniqueModelViewerValue(current, float64(value))
			}
			domains[key] = current
		}
	}
	var pools map[string]*modelViewerNumericPool
	for _, section := range sections {
		if !strings.HasPrefix(strings.ToLower(section.Header), "pool") {
			continue
		}
		value, err := strconv.ParseFloat(section.Value("pool_variable_default_value"), 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			continue
		}
		if pools == nil {
			pools = make(map[string]*modelViewerNumericPool)
		}
		pools[modelViewerNormalizeKey(section.Header)] = &modelViewerNumericPool{initial: value}
	}
	if len(pools) != 0 {
		for _, section := range sections {
			modelViewerSectionAssignments(section, func(key, value string) {
				name, index, indexed := strings.Cut(key, "[")
				if !indexed || !strings.HasPrefix(name, "$") || !strings.HasSuffix(index, "]") {
					return
				}
				pool := pools[unscopedModelViewerVariable(modelViewerNormalizeKey(name))]
				if pool == nil {
					return
				}
				if strings.EqualFold(section.Header, "Present") &&
					strings.TrimSpace(strings.TrimSuffix(index, "]")) == "*" {
					if reset, err := strconv.ParseFloat(value, 64); err == nil && reset == pool.initial {
						pool.reset = true
						return
					}
				}
				if pool.writer != "" && pool.writer != section.Name ||
					!strings.EqualFold(section.Header, "TextureOverride") {
					pool.shared = true
				}
				pool.writer = section.Name
			})
		}
	}
	return modelViewerConditionVariables{
		defaults: input.defaults,
		aliases:  buildModelViewerBoolAliases(sections, domains),
		domains:  domains,
		pools:    pools,
	}
}

func addModelViewerBindingDomains(output map[string][]any, bindings []modelViewerSlotBinding) {
	for _, binding := range bindings {
		key := modelViewerNormalizeKey(binding.Variable)
		current := output[key]
		for _, value := range binding.Values {
			current = appendUniqueModelViewerValue(current, value)
		}
		output[key] = current
	}
}

// collectModelViewerBindingDomains returns the value domains the bindings of
// every loaded INI give their variables. A unit is built from its own sections
// alone, so a domain another unit's toggles define must be handed to it.
func collectModelViewerBindingDomains(sections []modINISection) map[string][]any {
	domains := make(map[string][]any)
	addModelViewerBindingDomains(
		domains,
		collectModelViewerSlotBindings(sections, collectModelViewerDefaultVariables(sections)),
	)
	return domains
}
