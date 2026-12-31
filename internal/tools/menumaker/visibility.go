package menumaker

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/modini"
)

const visibilityMarker = " ; nahida-menu-maker-visibility"

var (
	visibilityGlobalRe   = regexp.MustCompile(`(?i)^global\s+(\$[a-z0-9_]+)(?:\s*=|\s*$)`)
	visibilityHashRe     = regexp.MustCompile(`(?i)^[a-f0-9]{8}$`)
	visibilityVariableRe = regexp.MustCompile(`(?i)\$[a-z0-9_]+`)
)

// visibilityScan is what one pass over the sections tells us about how the menu
// is rendered: which flags exist, which resets restore them, and which
// command lists a render override can reach.
type visibilityScan struct {
	declared         map[string]bool
	reset            map[string][]string
	used             map[string]bool
	commands         map[string][]string
	positionSections []int
	inputs           []string
	visited          map[string]bool
}

// prepareVisibility reuses a frame-scoped render flag, or instruments existing
// Position overrides without introducing competing hash registrations.
func prepareVisibility(sections []MenuMakerSection) ([]MenuMakerSection, []string, string) {
	scan := scanVisibilitySections(sections)
	if len(scan.inputs) > 0 {
		return sections, visibilityInputConditions(sections, scan.inputs), ""
	}
	// Position binding may be delegated to an animation command list, or an
	// existing active assignment may be missing its per-frame reset.
	hooks := collectVisibilityHooks(sections, scan)
	if len(scan.positionSections) == 0 && len(hooks) == 0 {
		return sections, nil, ""
	}

	variable := "$nhd_menu_active"
	for suffix := 2; scan.used[variable]; suffix++ {
		variable = "$nhd_menu_active_" + strconv.Itoa(suffix)
	}
	insertVisibilityHooks(sections, scan.positionSections, hooks, variable)
	return sections, []string{variable + " == 1"}, variable
}

// scanVisibilitySections strips stale markers and collects the render-flag
// state of every section.
func scanVisibilitySections(sections []MenuMakerSection) visibilityScan {
	scan := visibilityScan{
		declared: map[string]bool{},
		reset:    map[string][]string{},
		used:     map[string]bool{},
		commands: map[string][]string{},
	}
	renderLines := []string{}
	for index := range sections {
		section := &sections[index]
		kept := []string{}
		for _, line := range section.Lines {
			if !strings.HasSuffix(line, visibilityMarker) {
				kept = append(kept, line)
			}
		}
		section.Lines = kept
		if section.Name == nil {
			continue
		}
		name := strings.ToLower(*section.Name)
		if name == "present" {
			recordVisibilityResets(section, scan.reset)
		}
		hasHash := false
		position := strings.Contains(name, "position")
		for _, line := range section.Lines {
			line = modini.WithoutInlineComment(line)
			for _, variable := range visibilityVariableRe.FindAllString(line, -1) {
				scan.used[strings.ToLower(variable)] = true
			}
			if name == "constants" {
				if match := visibilityGlobalRe.FindStringSubmatch(line); match != nil {
					scan.declared[strings.ToLower(match[1])] = true
				}
			}
			key, value, _ := modini.AssignmentParts(line)
			hasHash = hasHash || strings.EqualFold(key, "hash") && visibilityHashRe.MatchString(value)
			if strings.EqualFold(key, "vb0") &&
				strings.Contains(strings.ToLower(value), "position") {
				position = true
			}
		}
		if strings.HasPrefix(name, "commandlist") {
			scan.commands[name] = append(scan.commands[name], section.Lines...)
		}
		if strings.HasPrefix(name, "textureoverride") && hasHash {
			renderLines = append(renderLines, section.Lines...)
			if position {
				scan.positionSections = append(scan.positionSections, index)
			}
		}
	}
	scan.inputs, scan.visited = visibilityInputs(renderLines, scan)
	return scan
}

// recordVisibilityResets keeps the branch predicates around frame resets,
// including manager slot gates.
func recordVisibilityResets(section *MenuMakerSection, reset map[string][]string) {
	section.Lines = stripGeneratedPresent(section.Lines)
	filtered := []string{}
	for _, line := range section.Lines {
		if !strings.EqualFold(modini.WithoutInlineComment(line), "post run = CommandListGuiActivateReset") {
			filtered = append(filtered, line)
		}
	}
	section.Lines = filtered
	for _, scoped := range visibilityScopedLines(filtered) {
		if !strings.HasPrefix(strings.ToLower(scoped.line), "post ") {
			continue
		}
		key, value, _ := modini.AssignmentParts(scoped.line[5:])
		if value != "0" || !variableRe.MatchString(key) {
			continue
		}
		variable := strings.ToLower(key)
		reset[variable] = append(reset[variable], scoped.condition)
	}
}

// visibilityInputs walks the render lines, following `run = CommandList…` hops,
// and returns the visibility inputs plus the command lists it reached. Lines
// pulled in through a hop are scanned as well, which is why both results come
// out of one traversal.
func visibilityInputs(renderLines []string, scan visibilityScan) ([]string, map[string]bool) {
	inputs := []string{}
	visited := map[string]bool{}
	for index := 0; index < len(renderLines); index++ {
		line := modini.WithoutInlineComment(renderLines[index])
		key, value, _ := modini.AssignmentParts(line)
		if value == "1" && variableRe.MatchString(key) {
			variable := strings.ToLower(key)
			if scan.declared[variable] && len(scan.reset[variable]) > 0 {
				for _, condition := range scan.reset[variable] {
					input := variable + " == 1"
					if condition != "" {
						input += " && (" + condition + ")"
					}
					inputs = append(inputs, input)
				}
			}
		}
		if strings.EqualFold(key, "run") {
			command := strings.ToLower(value)
			if !visited[command] {
				visited[command] = true
				renderLines = append(renderLines, scan.commands[command]...)
			}
		}
	}
	return inputs, visited
}

// visibilityInputConditions expands each input with the condition of every
// key-prefixed section that reads the same variable.
func visibilityInputConditions(sections []MenuMakerSection, inputs []string) []string {
	conditions := []string{}
	for _, input := range uniqueStrings(inputs) {
		variable := strings.Fields(input)[0]
		found := false
		for _, section := range sections {
			if section.Name == nil || !keyPrefixRe.MatchString(*section.Name) {
				continue
			}
			for _, line := range section.Lines {
				key, condition, _ := modini.AssignmentParts(modini.WithoutInlineComment(line))
				if !strings.EqualFold(key, "condition") {
					continue
				}
				for _, token := range visibilityVariableRe.FindAllString(condition, -1) {
					if strings.EqualFold(token, variable) {
						conditions = append(conditions, "("+input+") && ("+condition+")")
						found = true
						break
					}
				}
			}
		}
		if !found {
			conditions = append(conditions, input)
		}
	}
	return uniqueStrings(conditions)
}

// collectVisibilityHooks finds the lines that need a per-frame visibility flag:
// Position bindings and active-state assignments in eligible sections.
func collectVisibilityHooks(sections []MenuMakerSection, scan visibilityScan) map[int][]int {
	hooks := map[int][]int{}
	for index, section := range sections {
		if section.Name == nil {
			continue
		}
		name := strings.ToLower(*section.Name)
		eligible := scan.visited[name]
		for _, positionSection := range scan.positionSections {
			eligible = eligible || positionSection == index
		}
		if strings.HasPrefix(name, "textureoverride") {
			for _, line := range section.Lines {
				key, value, _ := modini.AssignmentParts(modini.WithoutInlineComment(line))
				eligible = eligible || strings.EqualFold(key, "hash") && visibilityHashRe.MatchString(value)
			}
		}
		if !eligible {
			continue
		}
		for lineIndex, line := range section.Lines {
			line = modini.WithoutInlineComment(line)
			key, value, _ := modini.AssignmentParts(line)
			if strings.EqualFold(key, "vb0") &&
				strings.Contains(strings.ToLower(value), "position") {
				hooks[index] = append(hooks[index], lineIndex)
			} else if value == "1" && variableRe.MatchString(key) && scan.declared[strings.ToLower(key)] &&
				strings.Contains(strings.ToLower(key), "active") {
				hooks[index] = append(hooks[index], lineIndex)
			}
		}
	}
	return hooks
}

// insertVisibilityHooks anchors the visibility flag on sections that bind a
// position but carry no assignment to hook onto.
func insertVisibilityHooks(sections []MenuMakerSection, positionSections []int, hooks map[int][]int, variable string) {
	for _, index := range positionSections {
		if len(hooks[index]) > 0 {
			continue
		}
		section := &sections[index]
		anchor := -1
		for lineIndex, line := range section.Lines {
			key, value, _ := modini.AssignmentParts(modini.WithoutInlineComment(line))
			if strings.EqualFold(key, "vb0") &&
				strings.Contains(strings.ToLower(value), "position") {
				anchor = lineIndex
				break
			}
			if strings.EqualFold(key, "hash") && visibilityHashRe.MatchString(value) {
				anchor = lineIndex + 1
			}
		}
		if anchor >= 0 {
			hooks[index] = []int{anchor}
		}
	}
	for index, anchors := range hooks {
		for i := len(anchors) - 1; i >= 0; i-- {
			sections[index].Lines = slices.Insert(sections[index].Lines, anchors[i], variable+" = 1"+visibilityMarker)
		}
	}
}

type visibilityScopedLine struct {
	line      string
	condition string
}

// Preserve branch predicates around frame resets, including manager slot gates.
func visibilityScopedLines(lines []string) []visibilityScopedLine {
	type branch struct{ previous, current string }
	stack := []branch{}
	out := []visibilityScopedLine{}
	for _, raw := range lines {
		line := modini.WithoutInlineComment(raw)
		word, expression := modini.Control(line)
		switch {
		case word == modini.ControlIf:
			condition := "(" + expression + ")"
			stack = append(stack, branch{previous: condition, current: condition})
		case word == modini.ControlElif && len(stack) > 0:
			condition := "(" + expression + ")"
			top := &stack[len(stack)-1]
			top.current = "!(" + top.previous + ") && " + condition
			top.previous += " || " + condition
		case word == modini.ControlElse && len(stack) > 0:
			top := &stack[len(stack)-1]
			top.current = "!(" + top.previous + ")"
		case word == modini.ControlEndif && len(stack) > 0:
			stack = stack[:len(stack)-1]
		default:
			conditions := []string{}
			for _, item := range stack {
				conditions = append(conditions, "("+item.current+")")
			}
			out = append(out, visibilityScopedLine{line: line, condition: strings.Join(conditions, " && ")})
		}
	}
	return out
}
