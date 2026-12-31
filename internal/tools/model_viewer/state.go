package modelviewer

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/modini"
)

// modelViewerDrawnVariables extends the variables gating what the viewer draws with
// those the state rules test to set them, transitively.
func modelViewerDrawnVariables(gating map[string]bool, rules []ModelViewerStateRule) map[string]bool {
	drawn := make(map[string]bool, len(gating))
	for name := range gating {
		drawn[name] = true
	}
	for changed := true; changed; {
		changed = false
		for _, rule := range rules {
			if !drawn[modelViewerNormalizeKey(rule.Var)] {
				continue
			}
			for _, group := range rule.Conditions {
				for _, clause := range group {
					if name := modelViewerNormalizeKey(clause.Var); !drawn[name] {
						drawn[name], changed = true, true
					}
				}
			}
		}
	}
	return drawn
}

func modelViewerDrawLiterals(scans []modelViewerGeometryScan, tracked map[string]bool) map[string]float64 {
	draw := func(header string) bool {
		return strings.EqualFold(header, "TextureOverride") || strings.EqualFold(header, "ShaderOverride")
	}
	literals := make(map[string]float64)
	unknown := make(map[string]bool)
	for _, scan := range scans {
		reachable := modelViewerReachableSections(scan.sections, draw)
		for _, section := range scan.sections {
			if !draw(section.Header) && !reachable[modelViewerNormalizeKey(section.Header+section.Name)] {
				continue
			}
			modelViewerSectionAssignments(section, func(key, value string) {
				if !strings.HasPrefix(key, "$") {
					return
				}
				id := modelViewerNormalizeKey(key)
				if tracked[id] || unknown[id] {
					return
				}
				n, err := strconv.ParseFloat(value, 64)
				if previous, seen := literals[id]; err != nil || math.IsNaN(n) || math.IsInf(n, 0) ||
					seen && previous != n {
					unknown[id] = true
					delete(literals, id)
					return
				}
				literals[id] = n
			})
		}
	}
	return literals
}

func foldModelViewerDrawLiterals(dnf ModelViewerDNF, literals map[string]float64) ModelViewerDNF {
	var result ModelViewerDNF
groups:
	for _, group := range dnf {
		var kept []ModelViewerDNFClause
		for _, clause := range group {
			n, known := literals[modelViewerNormalizeKey(clause.Var)]
			if !known {
				kept = append(kept, clause)
				continue
			}
			want, err := strconv.ParseFloat(clause.Value, 64)
			if (err == nil && n == want) == clause.Negate {
				continue groups
			}
		}
		if len(kept) == 0 {
			return modelViewerDNFTrue()
		}
		result = append(result, kept)
	}
	return absorbModelViewerDNF(result)
}

func configureModelViewerState(
	transport *ModelViewerTransport,
	prepared *modelViewerPreparedGeometry,
	includeAllVariables bool,
) {
	allSections := prepared.sections
	defaults := collectModelViewerDefaultVariables(allSections)
	bindings := collectModelViewerSlotBindings(allSections, defaults)
	animations := detectModelViewerPresentAnimations(allSections, defaults, bindings)
	for _, clip := range prepared.computeAnimations {
		index := slices.IndexFunc(
			animations,
			func(existing modelViewerPreparedAnimationClip) bool {
				return existing.DeformerID == "" && existing.ID == clip.ID
			},
		)
		if index >= 0 {
			animations[index] = clip
		} else {
			animations = append(animations, clip)
		}
	}
	if clip, ok := modelViewerShapeWaveClip(transport.Meshes); ok {
		animations = append(animations, clip)
	}
	stateRules := collectModelViewerPresentRules(allSections, defaults, bindings)
	variables := prependModelViewerShapeVariables(
		buildModelViewerDirectVariables(allSections, bindings, defaults),
		prepared.shapeKeys,
		defaults,
	)
	tracked := make(map[string]bool)
	for _, variable := range variables {
		transport.DefaultState[variable.ID] = variable.DefaultValue
		tracked[modelViewerNormalizeKey(variable.ID)] = true
		for _, effect := range variable.Effects {
			tracked[modelViewerNormalizeKey(effect.Var)] = true
		}
	}
	for _, rule := range stateRules {
		tracked[modelViewerNormalizeKey(rule.Var)] = true
	}
	for _, rule := range prepared.bufferRules {
		tracked[modelViewerNormalizeKey(rule.Var)] = true
	}
	for _, clip := range animations {
		for _, id := range clip.VariableIDs {
			tracked[modelViewerNormalizeKey(id)] = true
		}
	}
	for name, value := range defaults {
		transport.DefaultState[name] = value
	}
	profile := transport.MaterialProfile
	if profile == modelViewerZZMIProfile || profile == modelViewerEFMIProfile ||
		profile == modelViewerWWMIProfile || profile == modelViewerRabbitFXProfile {
		trackModelViewerPersistedSelectors(allSections, tracked)
	}
	trackModelViewerFrameFlags(allSections, transport, stateRules, tracked)
	for _, rule := range prepared.bufferRules {
		rule.Conditions = normalizeModelViewerDNFWithTracked(rule.Conditions, tracked)
		stateRules = append(stateRules, rule)
	}
	normalizeModelViewerTransportConditions(transport, tracked)
	gating := modelViewerDirectGatingVariables(transport)
	animationVars := make(map[string]bool)
	var clockVariables modelViewerConditionVariables
	var drawLiterals map[string]float64
	for _, clip := range animations {
		if clip.Timer != nil {
			if id := clip.Timer.DivisorVar; id != "" {
				gating[id] = true
			}
			if id := clip.Timer.DelayVar; id != "" {
				gating[id] = true
			}
		}
		if clip.Selector != "" {
			gating[clip.Selector] = true
		}
		if clip.Rate != nil {
			if len(clip.recordGuard) > 0 {
				if clockVariables.domains == nil {
					drawLiterals = modelViewerDrawLiterals(prepared.scans, tracked)
					domains := make(map[string][]any, len(drawLiterals))
					for id, value := range drawLiterals {
						domains[id] = []any{defaults[id], value}
					}
					clockVariables = buildModelViewerConditionVariables(allSections, modelViewerConditionVariables{
						defaults: defaults,
						domains:  domains,
					})
				}
				when := foldModelViewerDrawLiterals(
					modelViewerConditionsToDNF(clip.recordGuard, clockVariables),
					drawLiterals,
				)
				clip.Rate.When = &when
				addModelViewerConditionVariables(gating, when)
			}
			for _, id := range clip.Rate.Multipliers {
				gating[id] = true
			}
			for _, id := range clip.Rate.Divisors {
				gating[id] = true
			}
		}
		for _, id := range clip.VariableIDs {
			animationVars[id] = true
		}
	}
	drawn := modelViewerDrawnVariables(gating, stateRules)
	for _, variable := range variables {
		// A variable that changes nothing the viewer draws is still listed: presets and
		// the game take its value. A step counter that draws nothing itself is not, since
		// the variables its steps select are listed instead.
		variable.NoPreview = !variable.alwaysVisible && !modelViewerVariableIsGating(variable, drawn) &&
			!slices.ContainsFunc(variable.Effects, func(effect ModelViewerMenuEffect) bool {
				return drawn[modelViewerNormalizeKey(effect.Var)]
			})
		// An effect or a [Present] rule may already hold the value a choice sets, so
		// such a variable changes the model only in some states.
		variable.indirect = !variable.NoPreview && !variable.alwaysVisible &&
			!modelViewerVariableIsGating(variable, gating)
		hiddenCounter := variable.NoPreview && variable.stepCounter
		if includeAllVariables || !animationVars[variable.ID] && !hiddenCounter {
			transport.Variables = append(transport.Variables, variable)
		}
	}
	for _, prepared := range animations {
		clip := ModelViewerAnimationClip{
			Timer:       prepared.Timer,
			Frames:      slices.Clone(prepared.Frames),
			Selector:    prepared.Selector,
			Segments:    prepared.Segments,
			LoopStart:   prepared.LoopStart,
			Rate:        prepared.Rate,
			ID:          prepared.ID,
			Label:       prepared.Label,
			DeformerID:  prepared.DeformerID,
			VariableIDs: prepared.VariableIDs,
			FPS:         normalizeModelViewerAnimationFPS(prepared.FPS),
			FrameStart:  prepared.FrameStart,
			FrameEnd:    prepared.FrameEnd,
			Loop:        prepared.Loop,
		}
		transport.Animations = append(transport.Animations, clip)
		for _, id := range clip.VariableIDs {
			if _, ok := transport.DefaultState[id]; !ok {
				transport.DefaultState[id] = float64(clip.FrameStart)
			}
		}
	}
	for _, rule := range stateRules {
		if !animationVars[rule.Var] {
			transport.StateRules = append(transport.StateRules, rule)
			if _, ok := transport.DefaultState[rule.Var]; !ok {
				transport.DefaultState[rule.Var] = rule.Value
			}
		}
	}
	remapModelViewerTransportVariables(transport, prepared.variableNames)
	normalizeModelViewerTransportValueTypes(transport)
}

func trackModelViewerPersistedSelectors(sections []modINISection, tracked map[string]bool) {
	isDraw := func(header string) bool {
		return strings.EqualFold(header, "TextureOverride") || strings.EqualFold(header, "ShaderOverride")
	}
	reachable := modelViewerReachableSections(sections, isDraw)
	runtime := make(map[string]bool)
	for _, section := range sections {
		if !isDraw(section.Header) && !strings.EqualFold(section.Header, "Present") &&
			!reachable[modelViewerNormalizeKey(section.Header+section.Name)] {
			continue
		}
		modelViewerSectionAssignments(section, func(key, _ string) {
			if match := modelViewerDNFBareRE.FindStringSubmatch(key); match != nil {
				runtime[modelViewerNormalizeKey(match[1])] = true
			}
		})
	}
	for name := range modelViewerPersistedVariables(sections) {
		if !runtime[name] {
			tracked[name] = true
		}
	}
}

func modelViewerPersistedVariables(sections []modINISection) map[string]bool {
	persisted := make(map[string]bool)
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "Constants") {
			continue
		}
		for _, line := range section.Lines {
			key, _, ok := modini.AssignmentParts(line)
			fields := strings.Fields(key)
			if !ok || len(fields) != 3 {
				continue
			}
			first, second := strings.ToLower(fields[0]), strings.ToLower(fields[1])
			if first == "global" && second == "persist" || first == "persist" && second == "global" {
				persisted[modelViewerNormalizeKey(fields[2])] = true
			}
		}
	}
	return persisted
}

func (t *ModelViewerTransport) GeometryVariesByFrame(frames []ModelViewerAnimationFrame) bool {
	gates := map[string]bool{}
	for _, mesh := range t.Meshes {
		addModelViewerConditionVariables(gates, mesh.Conditions)
		for _, variant := range mesh.PositionVariants {
			addModelViewerConditionVariables(gates, variant.Conditions)
		}
	}
	if len(gates) == 0 {
		return false
	}
	depends := modelViewerDrawnVariables(gates, t.StateRules)
	for _, frame := range frames {
		for id := range frame.Values {
			if depends[modelViewerNormalizeKey(id)] {
				return true
			}
		}
	}
	return false
}
