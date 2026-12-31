package modelviewer

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/modini"
)

type modelViewerConditionClause struct {
	Expression string
	Expected   bool
}

type modelViewerDrawInstruction struct {
	IBResourceName string
	IndexCount     int
	StartIndex     int
	BaseVertex     int
	Auto           bool
	Conditions     []modelViewerConditionClause
}

type modelViewerDrawBinding struct {
	SectionName    string
	IBResourceName string
	OverrideHash   string
	Draws          []modelViewerDrawInstruction
}

var modelViewerDefaultVariableRE = regexp.MustCompile(
	`(?i)^(?:global\s+(?:persist?\s+)?|persist\s+(?:global\s+)?)?(\$\w+)\s*=\s*([^,]+)$`,
)

// collectModelViewerDefaultVariables takes the first value assigned to each
// variable. A global declaration holds the value the variable starts with, so
// it wins over an assignment a command list makes at runtime, even one that a
// merged INI places earlier.
func collectModelViewerDefaultVariables(sections []modINISection) map[string]any {
	variables := make(map[string]any)
	for _, declarations := range []bool{true, false} {
		for _, section := range sections {
			for _, line := range section.Lines {
				line = strings.TrimSpace(line)
				if declarations && !modelViewerVariableDeclRE.MatchString(line) {
					continue
				}
				match := modelViewerDefaultVariableRE.FindStringSubmatch(line)
				if match == nil {
					continue
				}
				key := modelViewerNormalizeKey(match[1])
				if _, exists := variables[key]; exists {
					continue
				}
				valueText := strings.TrimSpace(match[2])
				value := any(valueText)
				if parsed, err := strconv.ParseFloat(valueText, 64); err == nil {
					value = parsed
				}
				variables[key] = value
			}
		}
	}
	return variables
}

func collectModelViewerDrawBindings(sections []modINISection, variables map[string]any) []modelViewerDrawBinding {
	sectionLookup := make(map[string]modINISection)
	for _, section := range sections {
		sectionLookup[modelViewerNormalizeKey(section.Header+section.Name)] = section
	}
	var bindings []modelViewerDrawBinding
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "TextureOverride") || isModelViewerPreviewSkippedOverride(section.Name) {
			continue
		}
		draws, _ := collectModelViewerDrawContext(section, variables, sectionLookup, nil, "", make(map[string]bool))
		byIB := make(map[string][]modelViewerDrawInstruction)
		order := make([]string, 0)
		for _, draw := range draws {
			if draw.IBResourceName == "" {
				continue
			}
			key := modelViewerNormalizeKey(draw.IBResourceName)
			if _, exists := byIB[key]; !exists {
				order = append(order, key)
			}
			byIB[key] = append(byIB[key], draw)
		}
		for _, key := range order {
			group := byIB[key]
			bindings = append(
				bindings,
				modelViewerDrawBinding{
					SectionName:    section.Name,
					IBResourceName: group[0].IBResourceName,
					OverrideHash:   section.Value("hash"),
					Draws:          group,
				},
			)
		}
	}
	return bindings
}

func collectModelViewerDrawContext(
	section modINISection,
	variables map[string]any,
	sectionLookup map[string]modINISection,
	inherited []modelViewerConditionClause,
	inheritedIB string,
	visited map[string]bool,
) ([]modelViewerDrawInstruction, string) {
	name := modelViewerNormalizeKey(section.Header + section.Name)
	if visited[name] {
		return nil, inheritedIB
	}
	visited = cloneModelViewerVisited(visited)
	visited[name] = true
	var instructions []modelViewerDrawInstruction
	currentIB := inheritedIB
	walkModelViewerBranchLines(section.Lines, func(line string, clauses []modelViewerConditionClause) {
		key, value, ok := modini.AssignmentParts(line)
		if !ok {
			return
		}
		if nested := modelViewerNestedSectionName(key, value); nested != "" {
			if nestedSection, ok := sectionLookup[modelViewerNormalizeKey(nested)]; ok {
				draws, nextIB := collectModelViewerDrawContext(
					nestedSection,
					variables,
					sectionLookup,
					slices.Concat(inherited, clauses),
					currentIB,
					visited,
				)
				instructions = append(instructions, draws...)
				if nextIB != "" {
					currentIB = nextIB
				}
			}
			return
		}
		switch {
		case modelViewerNormalizeKey(key) == "ib":
			currentIB = modelViewerTrimResourcePrefix(value)
		case strings.EqualFold(key, "drawindexed") || strings.EqualFold(key, "drawindexedinstanced"):
			draw, ok := parseModelViewerDrawIndexed(key, value, variables, nil)
			if !ok || draw.Auto {
				return
			}
			draw.IBResourceName = currentIB
			draw.Conditions = slices.Concat(inherited, clauses)
			instructions = append(instructions, draw)
		}
	})
	return instructions, currentIB
}

func buildModelViewerIndicesForState(
	bindings []modelViewerDrawBinding,
	ibName string,
	indices []uint32,
	variables map[string]any,
	warn func(string),
) ([]uint32, error) {
	var active []modelViewerDrawInstruction
	for _, binding := range bindings {
		if modelViewerNormalizeKey(binding.IBResourceName) != modelViewerNormalizeKey(ibName) {
			continue
		}
		for _, draw := range binding.Draws {
			enabled := true
			for _, clause := range draw.Conditions {
				if evaluateModelViewerCondition(clause.Expression, variables) != clause.Expected {
					enabled = false
					break
				}
			}
			if enabled {
				active = append(active, draw)
			}
		}
	}
	if len(active) == 0 {
		return indices, nil
	}
	merged := make([]uint32, 0)
	for _, draw := range active {
		end := draw.StartIndex + draw.IndexCount
		if draw.StartIndex < 0 || draw.IndexCount < 0 || end < 0 || end > len(indices) {
			if warn != nil {
				warn(fmt.Sprintf("Skipping invalid draw range start=%d count=%d", draw.StartIndex, draw.IndexCount))
			}
			continue
		}
		for _, index := range indices[draw.StartIndex:end] {
			value := int64(index) + int64(draw.BaseVertex)
			if value < 0 {
				return nil, fmt.Errorf(
					"merged index became negative for draw start=%d count=%d baseVertex=%d",
					draw.StartIndex,
					draw.IndexCount,
					draw.BaseVertex,
				)
			}
			merged = append(merged, uint32(value))
		}
	}
	return merged, nil
}

func cloneModelViewerVisited(input map[string]bool) map[string]bool {
	out := make(map[string]bool, len(input)+1)
	for key, value := range input {
		out[key] = value
	}
	return out
}
