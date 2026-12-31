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
	glossBindRE  = regexp.MustCompile(`(?i)^\s*ps-t(88|89|90|91|92)\s*=`)
	glossResetRE = regexp.MustCompile(`(?i)^\s*ps-t(88|89|90|91|92)\s*=\s*null\s*$`)
)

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

func runsSTFix(text string) bool {
	key, value := KeyValue(text)
	return key == "run" && strings.EqualFold(value, `CommandList\STFix\Part`)
}

// STFix draws the part again with what is bound at its call. Keep it ahead of
// the ramp and gloss commands for the normal draw, without reordering user code.
func (d *Document) InsertSTFixCalls(ed *modini.Editor, section *modini.CommandSection, calls []string) {
	at := section.End
	for at > section.Header+1 && modini.StatementText(d.Lines[at-1]) == "" {
		at--
	}
	mapLine := -1
	for i := section.Header + 1; i < section.End; i++ {
		key, _ := KeyValue(d.Lines[i])
		if key == "ps-t69" && mapLine < 0 {
			mapLine = i
		}
		if key != "drawindexed" || mapLine < 0 {
			continue
		}

		at = i
		for scope := section.Scopes().At(i); scope.Parent != nil && scope.Block.Line > mapLine; scope = scope.Parent {
			at = scope.Block.Line
		}
		break
	}
	for at > section.Header+1 && (isRamp(d.Lines[at-1]) || isGlossBind(d.Lines[at-1])) {
		at--
	}
	ed.InsertBlock(at, strings.Join(calls, "\n"))
	d.SetRampResets(ed, section, false)
}

func (d *Document) rampResetAt(p Part) int {
	_, last := p.drawBounds(p.draws[len(p.draws)-1])
	after := last + 1
	for after < p.end && glossResetRE.MatchString(d.Lines[after]) {
		after++
	}
	return after
}

// STFix clears the blend after its own draw. Without it the normal draw needs
// the reset directly after the StockingFX slots are cleared.
func (d *Document) SetRampResets(ed *modini.Editor, section *modini.CommandSection, enabled bool) {
	lines := d.Lines[section.Header+1 : section.End]
	if !slices.ContainsFunc(lines, isRamp) || enabled && !slices.ContainsFunc(lines, runsSTFix) {
		return
	}
	for _, p := range d.sectionParts(section, nil) {
		if len(p.draws) == 0 {
			continue
		}
		scope := p.scopes.At(p.bind)
		active := false
		for i := p.bind + 1; i < p.draws[0]; i++ {
			if p.scopes.At(i) == scope && !isComment(d.Lines[i]) && isRamp(d.Lines[i]) {
				active = true
				break
			}
		}
		if !active {
			continue
		}
		at := d.rampResetAt(p)
		exists := at < p.end && isRampReset(d.Lines[at])
		if enabled && !exists {
			ed.InsertBefore(at, ed.Line(modini.LineIndent(d.Lines[p.bind])+"x160 = 0"))
		} else if !enabled && exists {
			ed.SetLine(at)
		}
	}
}

// A guard moved out of a toggle must also exclude every earlier arm of each
// enclosing if, even when the selected arm has its own elif condition.
func LineCondition(scope *modini.CommandScope) string {
	var conditions []string
	for ; scope.Parent != nil; scope = scope.Parent {
		if scope.Cond != "" {
			conditions = append(conditions, scope.Cond)
		}
		var earlier []string
		for _, branch := range scope.Block.Branches {
			if branch == scope.Branch {
				break
			}
			earlier = append(earlier, branch.Cond)
		}
		if len(earlier) > 0 {
			conditions = append(conditions, "!(("+strings.Join(earlier, ") || (")+"))")
		}
	}
	if len(conditions) < 2 {
		return strings.Join(conditions, "")
	}
	slices.Reverse(conditions)
	return "(" + strings.Join(conditions, ") && (") + ")"
}

func (d *Document) SetRampBlend(p Part, materials *[2]uint8) {
	at, after := p.end, -1
	if len(p.draws) > 0 {
		at, _ = p.drawBounds(p.draws[0])
		if !slices.ContainsFunc(d.Lines[p.section.Header+1:p.section.End], runsSTFix) {
			after = d.rampResetAt(p)
		}
	} else {
		for at > p.bind+1 && modini.StatementText(d.Lines[at-1]) == "" {
			at--
		}
	}
	for at > p.bind+1 && isGlossBind(d.Lines[at-1]) {
		at--
	}
	scope := p.scopes.At(p.bind)
	for i := p.end - 1; i >= p.top; i-- {
		if p.scopes.At(i) != scope || !isRamp(d.Lines[i]) && !isRampReset(d.Lines[i]) {
			continue
		}
		d.DeleteLines(i, i+1)
		if i < at {
			at--
		}
		if i < after {
			after--
		}
	}
	if materials == nil {
		return
	}
	if after >= 0 {
		d.insert(after, p.bind, []string{"x160 = 0"})
	}
	share := func(material uint8) string { return strconv.FormatFloat(float64(material)/255, 'f', 4, 64) }
	d.insert(at, p.bind, []string{
		fmt.Sprintf("; RampBlendPatch.ini (auto): blend shadow ramp A=%d -> B=%d by lightmap alpha",
			materials[0], materials[1]),
		"x160 = 1", "y160 = " + share(materials[0]), "z160 = " + share(materials[1]),
	})
}

func (d *Document) UsesRampBlend() bool {
	return slices.ContainsFunc(d.Lines, func(text string) bool { return !isComment(text) && isRamp(text) })
}
