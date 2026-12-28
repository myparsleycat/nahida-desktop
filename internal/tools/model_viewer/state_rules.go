package modelviewer

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

func extractModelViewerDirectStateRules(sections []modINISection, defaults map[string]any) []ModelViewerStateRule {
	return collectModelViewerPresentRules(sections, defaults, nil)
}

func collectModelViewerPresentRules(
	sections []modINISection,
	defaults map[string]any,
	bindings []modelViewerSlotBinding,
) []ModelViewerStateRule {
	variables := buildModelViewerConditionVariables(sections, modelViewerConditionVariables{defaults: defaults})
	assignmentRE := regexp.MustCompile(`^\$([\w.]+)\s*=\s*(-?\d+(?:\.\d+)?)\s*$`)
	var rules []ModelViewerStateRule
	var blocks [][]ModelViewerStateRule
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "Present") {
			continue
		}
		walkModelViewerBranchBlocks(section.Lines, func(lines []string, clauses []modelViewerConditionClause) {
			start := len(rules)
			var conditions ModelViewerDNF
			for _, line := range lines {
				match := assignmentRE.FindStringSubmatch(strings.TrimSpace(line))
				if match == nil {
					continue
				}
				if len(rules) == start {
					conditions = modelViewerConditionsToDNF(clauses, variables)
					if len(conditions) == 0 {
						return
					}
				}
				rules = append(
					rules,
					ModelViewerStateRule{
						Var:        modelViewerNormalizeKey(match[1]),
						Value:      match[2],
						Conditions: conditions,
					},
				)
			}
			if bindings != nil && len(rules) > start {
				blocks = append(blocks, rules[start:])
			}
		})
	}
	if len(blocks) > 0 {
		applyModelViewerInitializers(sections, bindings, blocks, defaults)
	}
	return rules
}

// A Present block that closes its own persisted guard sets the initial selection.
// Replaying it from the INI defaults on every preview would undo later selections.
func applyModelViewerInitializers(
	sections []modINISection,
	bindings []modelViewerSlotBinding,
	blocks [][]ModelViewerStateRule,
	defaults map[string]any,
) {
	flags := modelViewerPersistedVariables(sections)
	for _, binding := range bindings {
		delete(flags, binding.Variable)
		for _, effect := range binding.Effects {
			delete(flags, effect.Var)
		}
	}
	writes := make(map[string]int)
	for _, block := range blocks {
		for _, rule := range block {
			writes[rule.Var]++
		}
	}
	for _, block := range blocks {
		conditions := block[0].Conditions
		if len(conditions) != 1 || len(conditions[0]) != 1 {
			continue
		}
		guard := conditions[0][0]
		if !flags[guard.Var] || writes[guard.Var] != 1 || !viewerEvalDNFSatisfied(conditions, defaults) {
			continue
		}
		if slices.ContainsFunc(block, func(rule ModelViewerStateRule) bool {
			return rule.Var == guard.Var && equalModelViewerDNFValues(rule.Value, guard.Value) == guard.Negate
		}) {
			for _, initial := range block {
				defaults[initial.Var] = initial.Value
			}
		}
	}
}

// Present copies per-frame detections before clearing them. Keep selectors between
// alternate draws, leaving activation guards to the normal condition filtering.
func trackModelViewerFrameFlags(
	sections []modINISection,
	transport *ModelViewerTransport,
	rules []ModelViewerStateRule,
	tracked map[string]bool,
) {
	// Only explicit pre/post pairs can identify selectors used exclusively after a toggle.
	phased := make(map[string]bool)
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "Present") {
			continue
		}
		copies := make(map[string][]string)
		postResets := make(map[string]bool)
		walkModelViewerBranchLines(section.Lines, func(line string, clauses []modelViewerConditionClause) {
			if len(clauses) != 0 {
				return
			}
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				return
			}
			phase, key := splitModelViewerAssignmentTarget(key)
			target := modelViewerDNFBareRE.FindStringSubmatch(key)
			if target == nil {
				return
			}
			name := modelViewerNormalizeKey(target[1])
			value, _, _ = strings.Cut(value, ";")
			value = strings.TrimSpace(value)
			if value == "0" {
				if phase == "post" {
					postResets[name] = true
					return
				}
				if transport.MaterialProfile == modelViewerZZMIProfile {
					for _, flag := range copies[name] {
						phased[flag] = false
					}
				}
				delete(copies, name)
				return
			}
			if source := modelViewerDNFBareRE.FindStringSubmatch(value); source != nil && phase != "post" {
				sourceName := modelViewerNormalizeKey(source[1])
				copies[sourceName] = append(copies[sourceName], name)
			}
		})

		// A post reset runs after every pre copy even when it is written first.
		for source := range postResets {
			for _, flag := range copies[source] {
				phased[flag] = true
			}
		}
	}
	if len(phased) == 0 {
		return
	}

	meshes := transport.Meshes
	initialState := viewerEvalApplyStateRules(transport.DefaultState, rules)
	state := make(map[string]any)
	for name, value := range initialState {
		if tracked[name] {
			state[name] = value
		}
	}

	type alternatives struct {
		whenZero, whenOne ModelViewerDNF
	}
	byFlag := make(map[string]map[string]*alternatives)
	observe := func(form string, conditions ModelViewerDNF) {
		for _, group := range conditions {
			for i, clause := range group {
				name := modelViewerNormalizeKey(clause.Var)
				if _, ok := phased[name]; !ok || tracked[name] || (clause.Value != "0" && clause.Value != "1") {
					continue
				}
				if byFlag[name] == nil {
					byFlag[name] = make(map[string]*alternatives)
				}
				pair := byFlag[name][form]
				if pair == nil {
					pair = &alternatives{}
					byFlag[name][form] = pair
				}
				scope := slices.Concat(group[:i], group[i+1:])
				if (clause.Value == "0") != clause.Negate {
					pair.whenZero = append(pair.whenZero, scope)
				} else {
					pair.whenOne = append(pair.whenOne, scope)
				}
			}
		}
	}
	for _, mesh := range meshes {
		if len(mesh.PositionVariants) == 0 {
			observe(mesh.Form, mesh.Conditions)
		}
		for _, variant := range mesh.PositionVariants {
			observe(mesh.Form, modelViewerDNFAnd(mesh.Conditions, variant.Conditions))
		}
	}

	for _, name := range slices.Sorted(maps.Keys(byFlag)) {
		initial, ok := initialState[name].(float64)
		if !ok || initial != 0 && initial != 1 {
			continue
		}
		selector := false
		for _, pair := range byFlag[name] {
			zero := viewerEvalDNFSatisfied(pair.whenZero, state)
			one := viewerEvalDNFSatisfied(pair.whenOne, state)

			// A one-sided opening draw is an activation guard. An unrelated
			// visible mesh must not stand in for its missing alternative.
			if zero != one {
				selector = false
				break
			}
			if (zero || phased[name]) && modelViewerDNFIntersects(pair.whenZero, pair.whenOne) {
				selector = true
			}
		}
		if selector {
			tracked[name] = true
			state[name] = initial
		}
	}
}

// walkModelViewerBranchLines calls visit with every line outside the branch
// keywords and the conditions of the branches enclosing it.
func walkModelViewerBranchLines(lines []string, visit func(line string, clauses []modelViewerConditionClause)) {
	walkModelViewerBranchBlocks(lines, func(block []string, clauses []modelViewerConditionClause) {
		for _, line := range block {
			visit(strings.TrimSpace(line), clauses)
		}
	})
}

func walkModelViewerBranchBlocks(lines []string, visit func([]string, []modelViewerConditionClause)) {
	var stack []modelViewerBranchFrame
	start := 0
	flush := func(end int) {
		if start < end {
			var clauses []modelViewerConditionClause
			for _, frame := range stack {
				clauses = append(clauses, frame.active...)
			}
			visit(lines[start:end], clauses)
		}
		start = end + 1
	}
	for index, raw := range lines {
		line := strings.TrimSpace(raw)
		lower := strings.ToLower(line)
		switch {
		case strings.HasPrefix(lower, "if "):
			flush(index)
			expression := strings.TrimSpace(line[3:])
			stack = append(
				stack,
				modelViewerBranchFrame{
					active:  []modelViewerConditionClause{{Expression: expression, Expected: true}},
					inverse: []modelViewerConditionClause{{Expression: expression, Expected: false}},
				},
			)
		case strings.HasPrefix(lower, "elif "), strings.HasPrefix(lower, "else if "):
			flush(index)
			expression := strings.TrimSpace(line[5:])
			if strings.HasPrefix(lower, "else if ") {
				expression = strings.TrimSpace(line[8:])
			}
			previous := modelViewerBranchFrame{}
			if len(stack) > 0 {
				previous = stack[len(stack)-1]
				stack = stack[:len(stack)-1]
			}
			stack = append(
				stack,
				modelViewerBranchFrame{
					active: append(
						append([]modelViewerConditionClause(nil), previous.inverse...),
						modelViewerConditionClause{Expression: expression, Expected: true},
					),
					inverse: append(
						append([]modelViewerConditionClause(nil), previous.inverse...),
						modelViewerConditionClause{Expression: expression, Expected: false},
					),
				},
			)
		case lower == "else":
			flush(index)
			if len(stack) > 0 {
				previous := stack[len(stack)-1]
				stack[len(stack)-1] = modelViewerBranchFrame{active: previous.inverse}
			}
		case lower == "endif":
			flush(index)
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}
	flush(len(lines))
}
