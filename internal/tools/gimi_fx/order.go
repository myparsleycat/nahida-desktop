package gimifx

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/modini"
)

var (
	glossBindRE   = regexp.MustCompile(`(?i)^\s*ps-t(88|89|90|91|92)\s*=`)
	glossResetRE  = regexp.MustCompile(`(?i)^\s*ps-t(88|89|90|91|92)\s*=\s*null\s*$`)
	glossSlotRE   = regexp.MustCompile(`(?i)^\s*(ps-t(?:88|89|90|91|92))\s*=`)
	stfixTailRE   = regexp.MustCompile(`(?i)^\s*if\s+\$\\STFix\\mode\s*!=\s*0\s*$`)
	stfixPostRE   = regexp.MustCompile(`(?i)^\s*post\s+run\s*=\s*CommandList\\STFix\\PartPost\s*$`)
	stfixAnchorRE = regexp.MustCompile(`(?i)^\s*(if\s+\$\\STFix\\mode\s*==\s*0\s*$|ps-t69\s*=)`)
)

// Lines returns the text of every line.
func (d *Document) Lines() []string {
	lines := make([]string, len(d.text.Lines))
	for i, text := range d.text.Lines {
		lines[i] = strings.TrimSuffix(text, "\r")
	}
	return lines
}

// SetLines replaces every line, with the line ending most of the file uses.
func (d *Document) SetLines(lines []string) { d.text = d.text.WithNormalizedLines(lines) }

// ReorderToolLines puts the lines of the shader mods around each draw in the
// order they depend on, whichever tool wrote them first: the STFix calls, the
// ramp blend, the gloss masks, the draw, then their resets. STFix draws the
// part again with what is bound at its call.
func ReorderToolLines(lines []string) []string {
	var out []string
	start := 0
	flush := func(end int) {
		section := lines[start:end]
		if len(section) > 0 {
			name, ok := modini.SectionName(section[0])
			if ok && strings.HasPrefix(strings.ToLower(name), "textureoverride") {
				section = reorderSection(slices.Clone(section))
			}
		}
		out = append(out, section...)
		start = end
	}
	for i, text := range lines {
		if _, ok := modini.SectionName(text); ok {
			flush(i)
		}
	}
	flush(len(lines))
	return out
}

func isDraw(text string) bool {
	key, _ := KeyValue(text)
	return key == "drawindexed"
}

func isRamp(text string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(text))
	if strings.HasPrefix(trimmed, ";") {
		return strings.Contains(trimmed, "rampblendpatch")
	}
	key, value := KeyValue(text)
	switch key {
	case "y160", "z160", "x161", "y161":
		return true
	case "x160":
		number, err := strconv.ParseFloat(value, 64)
		return err != nil || number != 0
	}
	return false
}

func isRampReset(text string) bool {
	key, value := KeyValue(text)
	number, err := strconv.ParseFloat(value, 64)
	return key == "x160" && err == nil && number == 0
}

func isGlossBind(text string) bool {
	return strings.HasPrefix(strings.TrimSpace(text), "; StockingFX") ||
		glossBindRE.MatchString(text) && !glossResetRE.MatchString(text)
}

// stfixCalls finds the lines that hand the part to STFix.
func stfixCalls(lines []string) (start, end int, ok bool) {
	for i, text := range lines {
		if !stfixTailRE.MatchString(text) {
			continue
		}
		end := i + 1
		for end < len(lines) && control(lines[end]) != modini.ControlEndif {
			end++
		}
		if end == len(lines) {
			return 0, 0, false
		}
		end++
		if end < len(lines) && stfixPostRE.MatchString(lines[end]) {
			end++
		}
		return i, end, true
	}
	return 0, 0, false
}

func reorderSection(section []string) []string {
	_, _, linked := stfixCalls(section)
	var starts []int
	for i, text := range section {
		key, value := KeyValue(text)
		if key == "ib" && !strings.EqualFold(value, "null") && !strings.EqualFold(value, "none") {
			starts = append(starts, i)
		}
	}
	for n, start := range slices.Backward(starts) {
		end := len(section)
		if n+1 < len(starts) {
			end = starts[n+1]
		}
		section = slices.Replace(section, start, end, reorderPart(slices.Clone(section[start:end]), linked)...)
	}
	return moveSTFixCalls(section)
}

// split separates the lines of a part that match from the rest. Lines inside
// an if depend on it and always stay where they are.
func split(part []string, match func(string) bool) (found, rest []string) {
	depth := 0
	for _, text := range part {
		word := control(text)
		if word == modini.ControlEndif {
			depth--
		}
		if depth == 0 && match(text) {
			found = append(found, text)
		} else {
			rest = append(rest, text)
		}
		if word == modini.ControlIf {
			depth++
		}
	}
	return found, rest
}

func reorderPart(part []string, linked bool) []string {
	draws, _ := split(part, isDraw)
	binds, unbound := split(part, isGlossBind)
	if len(draws) == 0 {
		start, _, ok := stfixCalls(part)
		if first := slices.IndexFunc(part, isGlossBind); !ok || len(binds) == 0 || first > start {
			return part
		}
		_, end, _ := stfixCalls(unbound)
		return slices.Insert(unbound, end, binds...)
	}
	ramp, rest := split(unbound, isRamp)
	if len(draws) > 1 || len(ramp) == 0 && len(binds) == 0 {
		return part
	}

	indent := modini.LineIndent(draws[0])
	var after []string
	for _, text := range binds {
		if match := glossSlotRE.FindStringSubmatch(text); match != nil {
			after = append(after, indent+match[1]+" = null")
		}
	}
	_, rest = split(rest, glossResetRE.MatchString)
	if len(ramp) > 0 {
		var resets []string
		resets, rest = split(rest, isRampReset)
		// STFix draws the part once more after the section, so there the
		// runtime clears the blend instead.
		if !linked {
			after = append(after, append(resets, indent+"x160 = 0")[0])
		}
	}
	draw := slices.IndexFunc(rest, isDraw)
	return slices.Concat(rest[:draw], ramp, binds, rest[draw:draw+1], after, rest[draw+1:])
}

// moveSTFixCalls puts the STFix calls right above the first draw after the
// transparency map, and above what is prepared for that draw.
func moveSTFixCalls(section []string) []string {
	start, end, ok := stfixCalls(section)
	if !ok {
		return section
	}
	calls := slices.Clone(section[start:end])
	rest := slices.Concat(section[:start], section[end:])
	from := max(slices.IndexFunc(section, stfixAnchorRE.MatchString), 0)
	if from >= start {
		from = max(from-(end-start), 0)
	}
	draw := slices.IndexFunc(rest[from:], isDraw)
	if draw < 0 {
		return section
	}
	at := from + draw
	for at > 0 && (isRamp(rest[at-1]) || isGlossBind(rest[at-1])) {
		at--
	}
	return slices.Insert(rest, at, calls...)
}

// LineBranch returns the lines that open and close the if branch holding a
// line of the section, or the section's own bounds.
func LineBranch(lines []string, start, end, at int) (opens, closes int) {
	doc := Document{text: modini.ParseString("").WithLines(lines)}
	opens, depth := start, 0
	for i := at - 1; i > start; i-- {
		word := control(lines[i])
		if word == modini.ControlEndif {
			depth++
		} else if depth == 0 && word != modini.ControlNone {
			opens = i
			break
		} else if word == modini.ControlIf {
			depth--
		}
	}
	return opens, doc.branchEnd(at, end)
}

// LineCondition is the condition under which a line of the section runs, with
// the enclosing ones, or "" when it always does.
func LineCondition(lines []string, start, at int) string {
	var conditions []string
	for {
		opens, _ := LineBranch(lines, start, len(lines), at)
		if opens <= start {
			break
		}
		word, condition := modini.Control(lines[opens])
		var earlier []string
		for control(lines[opens]) != modini.ControlIf {
			previous, _ := LineBranch(lines, start, len(lines), opens)
			if previous <= start {
				break
			}
			opens = previous
			if _, other := modini.Control(lines[opens]); other != "" {
				earlier = append(earlier, other)
			}
		}
		if word == modini.ControlElse {
			slices.Reverse(earlier)
			condition = "!((" + strings.Join(earlier, ") || (") + "))"
		}
		conditions = append(conditions, condition)
		at = opens
		if control(lines[opens]) != modini.ControlIf {
			break
		}
	}
	if len(conditions) < 2 {
		return strings.Join(conditions, "")
	}
	slices.Reverse(conditions)
	return "(" + strings.Join(conditions, ") && (") + ")"
}

// SetRampBlend makes the part blend the shadow colors of two materials, given
// by their numbers, or stops it when both are nil. Parts found earlier no
// longer describe the document afterwards.
func (d *Document) SetRampBlend(p Part, materials *[2]uint8) {
	lines := d.Lines()
	_, _, linked := stfixCalls(lines[p.start:d.sectionEnd(p.start)])
	base := d.depth(p.start, p.bind)
	level := func(at int) int { return d.depth(p.start, at) - base }

	body := slices.Clone(lines[p.top:p.end])
	keep := body[:0]
	for i, text := range body {
		if level(p.top+i) != 0 || !isRamp(text) && !isRampReset(text) {
			keep = append(keep, text)
		}
	}
	if materials != nil {
		keep = insertRamp(keep, modini.LineIndent(lines[p.bind]), *materials, linked)
	}
	d.SetLines(ReorderToolLines(slices.Concat(lines[:p.top], keep, lines[p.end:])))
}

func (d *Document) sectionEnd(start int) int {
	for s := range d.text.Sections() {
		if s.Header == start {
			return s.End
		}
	}
	return len(d.text.Lines)
}

func insertRamp(body []string, indent string, materials [2]uint8, linked bool) []string {
	first, last := -1, -1
	opened, depth := 0, 0
	for i, text := range body {
		switch control(text) {
		case modini.ControlIf:
			if depth == 0 {
				opened = i
			}
			depth++
		case modini.ControlEndif:
			depth--
			if depth == 0 && last >= opened {
				last = i
			}
		case modini.ControlNone, modini.ControlElif, modini.ControlElse:
		}
		if isDraw(text) {
			last = i
			if first < 0 && depth > 0 {
				first = opened
			} else if first < 0 {
				first = i
			}
		}
	}

	// The patch clears the blend after every draw of the game, so a part the
	// game draws needs no reset.
	at := len(body)
	if first >= 0 {
		at = first
		if !linked {
			body = slices.Insert(body, last+1, indent+"x160 = 0")
		}
		for at > 0 && isGlossBind(body[at-1]) {
			at--
		}
	} else {
		for at > 0 && modini.StatementText(body[at-1]) == "" {
			at--
		}
	}
	share := func(material uint8) string { return strconv.FormatFloat(float64(material)/255, 'f', 4, 64) }
	return slices.Insert(body, at,
		fmt.Sprintf("%s; RampBlendPatch.ini (auto): blend shadow ramp A=%d -> B=%d by lightmap alpha",
			indent, materials[0], materials[1]),
		indent+"x160 = 1", indent+"y160 = "+share(materials[0]), indent+"z160 = "+share(materials[1]))
}

// UsesRampBlend reports whether any part blends shadow colors.
func (d *Document) UsesRampBlend() bool {
	return slices.ContainsFunc(d.text.Lines, func(text string) bool { return !isComment(text) && isRamp(text) })
}
