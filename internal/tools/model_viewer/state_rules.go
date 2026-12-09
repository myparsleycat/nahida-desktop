package modelviewer

import (
	"maps"
	"regexp"
	"strings"
)

func extractModelViewerDirectStateRules(sections []modINISection, defaults map[string]any) []ModelViewerStateRule {
	variables := buildModelViewerConditionVariables(sections, modelViewerConditionVariables{defaults: defaults})
	assignmentRE := regexp.MustCompile(`^\$([\w.]+)\s*=\s*(-?\d+(?:\.\d+)?)\s*$`)
	var rules []ModelViewerStateRule
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "Present") {
			continue
		}
		walkModelViewerBranchLines(section.Lines, func(line string, clauses []modelViewerConditionClause) {
			match := assignmentRE.FindStringSubmatch(line)
			if match == nil {
				return
			}
			conditions := modelViewerConditionsToDNF(clauses, variables)
			if len(conditions) == 0 {
				return
			}
			rules = append(
				rules,
				ModelViewerStateRule{Var: modelViewerNormalizeKey(match[1]), Value: match[2], Conditions: conditions},
			)
		})
	}
	return rules
}

// ZZMI mods copy per-frame detections before clearing them in Present. Keep flags that select between
// draws at the opening toggle values, leaving game activation guards to the normal condition filtering.
func trackZZMIFrameFlags(
	sections []modINISection,
	meshes []ModelViewerMeshTransport,
	initialState map[string]any,
	tracked map[string]bool,
) {
	flags := make(map[string]uint8)
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "Present") {
			continue
		}
		copies := make(map[string][]string)
		walkModelViewerBranchLines(section.Lines, func(line string, clauses []modelViewerConditionClause) {
			if len(clauses) != 0 {
				return
			}
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				return
			}
			target := modelViewerDNFBareRE.FindStringSubmatch(strings.TrimSpace(key))
			if target == nil {
				return
			}
			name := modelViewerNormalizeKey(target[1])
			value, _, _ = strings.Cut(value, ";")
			switch value = strings.TrimSpace(value); value {
			case "0":
				for _, flag := range copies[name] {
					flags[flag] = 0
				}
			default:
				source := modelViewerDNFBareRE.FindStringSubmatch(value)
				if initial, ok := initialState[name].(float64); source != nil && ok && (initial == 0 || initial == 1) {
					sourceName := modelViewerNormalizeKey(source[1])
					copies[sourceName] = append(copies[sourceName], name)
				}
			}
		})
	}
	if len(flags) == 0 {
		return
	}

	state := make(map[string]any)
	for name, value := range initialState {
		if tracked[name] {
			state[name] = value
		}
	}
	const (
		whenZero uint8 = 1 << iota
		whenOne
	)
	observe := func(conditions ModelViewerDNF) {
		for _, group := range conditions {
			if !viewerEvalDNFSatisfied(ModelViewerDNF{group}, state) {
				continue
			}
			for _, clause := range group {
				name := modelViewerNormalizeKey(clause.Var)
				seen, candidate := flags[name]
				if !candidate || clause.Value != "0" && clause.Value != "1" {
					continue
				}
				if (clause.Value == "0") != clause.Negate {
					seen |= whenZero
				} else {
					seen |= whenOne
				}
				flags[name] = seen
			}
		}
	}
	for _, mesh := range meshes {
		observe(mesh.Conditions)
		for _, variant := range mesh.PositionVariants {
			observe(modelViewerDNFAnd(mesh.Conditions, variant.Conditions))
		}
	}

	var candidates []string
	initialWithFlags := maps.Clone(state)
	for name, seen := range flags {
		if seen == whenZero|whenOne && !tracked[name] {
			initialWithFlags[name] = initialState[name]
			candidates = append(candidates, name)
		}
	}
	if len(candidates) == 0 {
		return
	}

	visibleForms := func(values map[string]any) map[string]bool {
		visible := make(map[string]bool)
		for _, mesh := range meshes {
			if !visible[mesh.Form] &&
				viewerEvalMeshVisible(mesh, values, viewerEvalResolvePositionIndex(mesh.PositionVariants, values)) {
				visible[mesh.Form] = true
			}
		}
		return visible
	}
	withFlags := visibleForms(initialWithFlags)
	for form := range visibleForms(state) {
		if !withFlags[form] {
			return
		}
	}
	for _, name := range candidates {
		tracked[name] = true
	}
}

// walkModelViewerBranchLines calls visit with every line outside the branch
// keywords and the conditions of the branches enclosing it.
func walkModelViewerBranchLines(lines []string, visit func(line string, clauses []modelViewerConditionClause)) {
	var stack []modelViewerBranchFrame
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		lower := strings.ToLower(line)
		switch {
		case strings.HasPrefix(lower, "if "):
			expression := strings.TrimSpace(line[3:])
			stack = append(
				stack,
				modelViewerBranchFrame{
					active:  []modelViewerConditionClause{{Expression: expression, Expected: true}},
					inverse: []modelViewerConditionClause{{Expression: expression, Expected: false}},
				},
			)
			continue
		case strings.HasPrefix(lower, "elif "), strings.HasPrefix(lower, "else if "):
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
			continue
		case lower == "else":
			if len(stack) > 0 {
				previous := stack[len(stack)-1]
				stack[len(stack)-1] = modelViewerBranchFrame{active: previous.inverse}
			}
			continue
		case lower == "endif":
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			continue
		}
		var clauses []modelViewerConditionClause
		for _, frame := range stack {
			clauses = append(clauses, frame.active...)
		}
		visit(line, clauses)
	}
}
