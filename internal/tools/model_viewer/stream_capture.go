package modelviewer

import (
	"os"
	"slices"
	"strconv"
	"strings"
)

type modelViewerGameStreamCaptures struct {
	modDir       string
	cache        *modelViewerBufferCache
	resources    map[string]modelViewerResource
	vertexCounts map[string]int
	positions    map[string][]modelViewerSymbolicAssignment
	unresolved   map[string]ModelViewerDNF
}

func collectModelViewerGameStreamPositions(
	modDir string,
	sections []modINISection,
	variables modelViewerConditionVariables,
	resources map[string]modelViewerResource,
	cache *modelViewerBufferCache,
) (map[string][]modelViewerSymbolicAssignment, error) {
	hasCapture := slices.ContainsFunc(sections, func(section modINISection) bool {
		return slices.ContainsFunc(section.Lines, func(line string) bool {
			target, _ := modelViewerStreamCaptureTarget(line)
			return target != ""
		})
	})
	if !hasCapture {
		return nil, nil
	}
	captures := &modelViewerGameStreamCaptures{
		modDir: modDir, cache: cache, resources: resources,
		vertexCounts: make(map[string]int),
		positions:    make(map[string][]modelViewerSymbolicAssignment),
		unresolved:   make(map[string]ModelViewerDNF),
	}
	roots := newModelViewerSymbolicRootScanner(sections, variables)
	roots.streamCaptures = captures
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "TextureOverride") || isModelViewerPreviewSkippedOverride(section.Name) {
			continue
		}
		if _, _, err := roots.scan(section, nil); err != nil {
			return nil, err
		}
	}
	for target, assignments := range captures.positions {
		// Distinct position files must describe separate states. The game can
		// choose between overlapping captures using information the viewer lacks.
		for index, assignment := range assignments {
			if modelViewerDNFIntersects(assignment.conditions, captures.unresolved[target]) ||
				slices.ContainsFunc(assignments[:index], func(other modelViewerSymbolicAssignment) bool {
					return modelViewerDNFIntersects(other.conditions, assignment.conditions)
				}) {
				delete(captures.positions, target)
				break
			}
		}
	}
	return captures.positions, nil
}

func (c *modelViewerGameStreamCaptures) collect(
	lines []string,
	drawLine int,
	value string,
	state *modelViewerSymbolicSectionState,
	conditions ModelViewerDNF,
) {
	inherited, exact := conditions, true
	if modelViewerDNFIntersects(conditions, state.streamOutputChanged) {
		inherited, exact = excludeModelViewerStreamConditions(conditions, state.streamOutputChanged)
		if len(inherited) == 0 {
			return
		}
	}
	countText, startText, _ := strings.Cut(value, ",")
	count, err := strconv.Atoi(strings.TrimSpace(countText))
	start, startErr := strconv.Atoi(strings.TrimSpace(startText))
	fullDraw := exact && err == nil && startErr == nil && count > 0 && start == 0

	// A reference can capture the active slot before the draw fills it. A
	// copy must follow the draw. The adjacent command keeps both in one branch
	// without an intervening draw, command list, or slot binding.
	for _, step := range []int{-1, 1} {
		index := drawLine + step
		for index >= 0 && index < len(lines) {
			line, _, _ := strings.Cut(lines[index], ";")
			if strings.TrimSpace(line) != "" {
				break
			}
			index += step
		}
		if index < 0 || index >= len(lines) {
			continue
		}
		target, reference := modelViewerStreamCaptureTarget(lines[index])
		resource, exists := c.resources[target]
		if !exists || resource.Filename != "" || step < 0 && !reference {
			continue
		}
		var covered ModelViewerDNF
		if fullDraw {
			covered = c.collectPositions(target, resource, count, state.buffers["vb0"], inherited)
		}
		if !modelViewerDNFGroupsCover(covered, inherited) {
			uncovered, _ := excludeModelViewerStreamConditions(inherited, covered)
			c.unresolved[target] = modelViewerDNFMergeExact(c.unresolved[target], uncovered)
		}
	}
}

func (c *modelViewerGameStreamCaptures) collectPositions(
	target string,
	resource modelViewerResource,
	count int,
	positions []modelViewerSymbolicAssignment,
	conditions ModelViewerDNF,
) ModelViewerDNF {
	bindings, unsure := effectiveModelViewerSymbolicAssignmentsWithin(positions, conditions)
	if modelViewerDNFIntersects(conditions, unsure) {
		return nil
	}
	var covered ModelViewerDNF
	for _, binding := range bindings {
		key := modelViewerNormalizeKey(binding.resource)
		input := c.resources[key]
		if input.Filename == "" || input.Stride < 12 || resource.Stride > 0 && resource.Stride != input.Stride {
			continue
		}
		// The inherited output's offset and unused rows are unknown. A
		// full draw starting at zero supplies the bind-pose vertex addresses.
		vertexCount, checked := c.vertexCounts[key]
		if !checked {
			if path, ok := c.cache.modBufferPath(c.modDir, input.Filename); ok {
				info, err := os.Stat(path)
				if err == nil && info.Mode().IsRegular() && info.Size() <= maxModelViewerBufferFileBytes &&
					info.Size()%int64(input.Stride) == 0 {
					vertexCount = int(info.Size() / int64(input.Stride))
				}
			}
			c.vertexCounts[key] = vertexCount
		}
		if count != vertexCount {
			continue
		}
		scope, exact := modelViewerExactDNFAnd(conditions, binding.conditions)
		if !exact {
			return nil
		}
		if len(scope) == 0 {
			continue
		}
		covered = modelViewerDNFMergeExact(covered, scope)
		assignments := c.positions[target]
		if index := slices.IndexFunc(assignments, func(assignment modelViewerSymbolicAssignment) bool {
			return assignment.resource == input.Name
		}); index >= 0 {
			assignments[index].conditions = modelViewerDNFMergeExact(assignments[index].conditions, scope)
		} else {
			c.positions[target] = append(assignments, modelViewerSymbolicAssignment{
				resource: input.Name, conditions: scope,
			})
		}
	}
	return covered
}

func excludeModelViewerStreamConditions(scope, exclusion ModelViewerDNF) (ModelViewerDNF, bool) {
	remaining, exact := modelViewerDNFNotExact(exclusion)
	if exact {
		if difference, exact := modelViewerExactDNFAnd(scope, remaining); exact {
			return difference, true
		}
	}
	return scope, false
}

func modelViewerStreamCaptureTarget(line string) (name string, reference bool) {
	line, _, _ = strings.Cut(line, ";")
	key, value, _ := strings.Cut(line, "=")
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(key)), "resource") {
		return "", false
	}
	fields := strings.Fields(strings.ToLower(value))
	if len(fields) == 0 {
		return "", false
	}
	if fields[len(fields)-1] == "unless_null" {
		fields = fields[:len(fields)-1]
	}
	name = modelViewerNormalizeKey(modelViewerResourceToken(key))
	switch {
	case len(fields) == 1 && fields[0] == "so0", len(fields) == 2 && fields[0] == "copy" && fields[1] == "so0":
		return name, false
	case len(fields) == 2 && (fields[0] == "ref" || fields[0] == "reference") && fields[1] == "so0":
		return name, true
	}
	return "", false
}

func foldModelViewerStreamDrawType(atoms []string) {
	// ZZMI's skinning pass runs with DRAW_TYPE == 1.
	for index, atom := range atoms {
		if !strings.Contains(strings.ToLower(atom), "draw_type") {
			continue
		}
		tokens, err := tokenizeModelViewerExpression(atom)
		if err != nil || slices.ContainsFunc(tokens, func(token modelViewerExpressionToken) bool {
			return token.kind == "identifier" && !strings.EqualFold(token.text, "draw_type")
		}) {
			continue
		}
		parser := modelViewerExpressionParser{tokens: tokens, variables: map[string]any{"drawtype": 1.0}}
		if value, err := parser.logicalOr(); err == nil && parser.index == len(tokens) {
			atoms[index] = "0"
			if modelViewerTruthy(value) {
				atoms[index] = "1"
			}
		}
	}
}
