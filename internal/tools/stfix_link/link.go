package stfixlink

import (
	"errors"
	"regexp"
	"slices"
	"strings"

	"nahida.live/desktop/internal/modini"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

var (
	texfxRunRE     = regexp.MustCompile(`(?i)^\s*run\s*=\s*CommandList\\texfx\\\S+\s*$`)
	transparencyRE = regexp.MustCompile(`(?i)^\s*(?:(?:pre|post)\s+)?run\s*=\s*CommandList\\texfx\\(?:T|Transparency)\b\S*\s*$`)
	referenceRE    = regexp.MustCompile(`(?i)\\STFix\\`)
	conditionRE    = regexp.MustCompile(`(?i)^\$\\STFix\\\w+\s*(==|!=)\s*(\d+)$`)
	bindingRE      = regexp.MustCompile(`(?i)^\s*(ps-t\d+|ib|match_first_index)\s*=`)
	oldLinkRE      = regexp.MustCompile(`(?i)^\s*if\s+\$\\STFix\\mode\s*==\s*0\s*$`)
	oldPostRE      = regexp.MustCompile(`(?i)^\s*post\s+run\s*=\s*CommandList\\STFix\\PartPost\s*$`)

	// errUnusualCondition reports STFix conditions the tool did not write.
	errUnusualCondition = errors.New("unusual STFix condition")
	errUnbalanced       = errors.New("if and endif do not match")
)

const mapSlot = "ps-t69"

type section struct {
	name       string
	start, end int
}

func sections(lines []string) []section {
	var out []section
	for i, text := range lines {
		if name, ok := modini.SectionName(text); ok {
			if len(out) > 0 {
				out[len(out)-1].end = i
			}
			out = append(out, section{name: name, start: i, end: len(lines)})
		}
	}
	return out
}

func (s section) is(prefix string) bool { return strings.HasPrefix(strings.ToLower(s.name), prefix) }

func (s section) value(lines []string, key string) (string, bool) {
	for _, text := range lines[s.start+1 : s.end] {
		if found, value := gimifx.KeyValue(text); found == key {
			return value, true
		}
	}
	return "", false
}

// transparencyMap returns the map a line binds, or "" for any other line and
// for one that clears the slot
// or copies a resource, which belongs to an effect of the mod.
func transparencyMap(text string) string {
	key, value := gimifx.KeyValue(text)
	if key != mapSlot || strings.EqualFold(value, "null") || strings.EqualFold(value, "resourcenull") ||
		len(strings.Fields(value)) != 1 {
		return ""
	}
	return value
}

func references(text string) bool {
	return !strings.HasPrefix(strings.TrimSpace(text), ";") && referenceRE.MatchString(text)
}

// drawKey is the draw call of the game a section replaces.
type drawKey struct{ hash, first string }

func (s section) draw(lines []string) drawKey {
	hash, _ := s.value(lines, "hash")
	first, _ := s.value(lines, "match_first_index")
	return drawKey{hash: strings.ToLower(hash), first: first}
}

// backFaces lists the draws whose back faces the mod draws itself, through a
// custom shader that culls the front.
func backFaces(lines []string, all []section) map[drawKey]bool {
	byName := map[string]section{}
	for _, s := range all {
		byName[strings.ToLower(s.name)] = s
	}
	found := map[drawKey]bool{}
	for _, s := range all {
		if !s.is("textureoverride") {
			continue
		}
		for _, text := range lines[s.start+1 : s.end] {
			key, value := gimifx.KeyValue(text)
			shader, ok := byName[strings.ToLower(value)]
			if key != "run" || !ok || !shader.is("customshader") {
				continue
			}
			if cull, _ := shader.value(lines, "cull"); strings.EqualFold(cull, "front") {
				found[s.draw(lines)] = true
			}
		}
	}
	return found
}

// lastCommand is the last line of the section that is not blank or a comment.
func (s section) lastCommand(lines []string) int {
	i := s.end - 1
	for i > s.start && modini.StatementText(lines[i]) == "" {
		i--
	}
	return i
}

func calls(twoSided bool) []string {
	out := []string{`if $\STFix\mode != 0`}
	if twoSided {
		out = append(out, `    $\STFix\twosided = 1`)
	}
	return append(out, `    run = CommandList\STFix\Part`, "endif", `post run = CommandList\STFix\PartPost`)
}

// change replaces count lines at a position.
type change struct {
	at, count int
	lines     []string
}

// link connects every part with a transparency map to STFix. The calls go last
// in the section, since STFix draws the part right there with everything the
// section set before. TexFx keeps its call for when STFix is switched off.
func link(lines []string) []string {
	all := sections(lines)
	inside := backFaces(lines, all)
	var changes []change
	hashes := map[string]bool{}
	for _, s := range all {
		if !s.is("textureoverride") || !slices.ContainsFunc(lines[s.start+1:s.end], func(text string) bool {
			return transparencyMap(text) != ""
		}) {
			continue
		}
		hashes[s.draw(lines).hash] = true
		body := lines[s.start+1 : s.end]
		if slices.ContainsFunc(body, references) {
			changes = append(changes, moveOldLink(lines, s)...)
			continue
		}
		if at, ok := lastMatch(lines, s.start+1, s.end, texfxRunRE); ok {
			changes = append(changes, guardTexFx(lines[at], at, "    "))
		}
		changes = append(changes, change{at: s.lastCommand(lines) + 1, lines: calls(inside[s.draw(lines)])})
	}
	changes = append(changes, linkToggles(lines, all, inside, hashes)...)

	// A part of the same mesh without a map of its own would be drawn with the
	// one of the part before it.
	for _, s := range all {
		_, partial := s.value(lines, "match_first_index")
		_, bound := s.value(lines, mapSlot)
		if !s.is("textureoverride") || !partial || bound || !hashes[s.draw(lines).hash] {
			continue
		}
		if at, ok := lastMatch(lines, s.start+1, s.end, bindingRE); ok {
			changes = append(changes, change{at: at + 1, lines: []string{mapSlot + " = null"}})
		}
	}
	return gimifx.ReorderToolLines(applyChanges(lines, changes))
}

func applyChanges(lines []string, changes []change) []string {
	slices.SortStableFunc(changes, func(a, b change) int { return b.at - a.at })
	lines = slices.Clone(lines)
	for _, c := range changes {
		lines = slices.Replace(lines, c.at, c.at+c.count, c.lines...)
	}
	return lines
}

func lastMatch(lines []string, start, end int, pattern *regexp.Regexp) (int, bool) {
	for i := end - 1; i >= start; i-- {
		if pattern.MatchString(lines[i]) {
			return i, true
		}
	}
	return 0, false
}

func guardTexFx(text string, at int, step string) change {
	indent := modini.LineIndent(text)
	return change{at: at, count: 1, lines: []string{
		indent + `if $\STFix\mode == 0`, indent + step + strings.TrimSpace(text), indent + "endif",
	}}
}

// moveOldLink turns a link of the tool's first versions, one if with both
// calls in the middle of the section, into the present one.
func moveOldLink(lines []string, s section) []change {
	for i := s.start + 1; i < s.end; i++ {
		if !oldLinkRE.MatchString(lines[i]) {
			continue
		}
		for _, size := range []int{6, 7} {
			end := i + size
			if end > s.end || !strings.EqualFold(strings.TrimSpace(lines[i+2]), "else") ||
				!strings.EqualFold(strings.TrimSpace(lines[end-2]), "endif") || !oldPostRE.MatchString(lines[end-1]) {
				continue
			}
			last := s.lastCommand(lines)
			if last == end-1 {
				return nil
			}
			indent := modini.LineIndent(lines[i])
			return []change{
				{at: i, count: size, lines: []string{indent + `if $\STFix\mode == 0`, lines[i+1], indent + "endif"}},
				{at: last + 1, lines: calls(size == 7)},
			}
		}
	}
	return nil
}

// linkToggles links the parts of a merged toggle mod, whose maps are bound in
// the branches of a command list. The calls go last in the list, under the
// conditions of the branches with a map.
func linkToggles(lines []string, all []section, inside map[drawKey]bool, hashes map[string]bool) []change {
	owners := map[string][]drawKey{}
	for _, s := range all {
		if !s.is("textureoverride") {
			continue
		}
		for _, text := range lines[s.start+1 : s.end] {
			key, value := gimifx.KeyValue(text)
			if key == "run" && strings.HasPrefix(strings.ToLower(value), "commandlist") && !strings.Contains(value, `\`) {
				list := strings.ToLower(value)
				owners[list] = append(owners[list], s.draw(lines))
			}
		}
	}

	var changes []change
	for _, s := range all {
		keys := owners[strings.ToLower(s.name)]
		if len(keys) == 0 {
			continue
		}
		var conditions []string
		guarded := map[int]bool{}
		linked := slices.ContainsFunc(lines[s.start+1:s.end], references)
		for i := s.start + 1; i < s.end; i++ {
			if transparencyMap(lines[i]) == "" {
				continue
			}
			for _, key := range keys {
				hashes[key.hash] = true
			}
			if linked {
				break
			}
			if condition := gimifx.LineCondition(lines, s.start, i); !slices.Contains(conditions, condition) {
				conditions = append(conditions, condition)
			}
			start, end := gimifx.LineBranch(lines, s.start, s.end, i)
			if at, ok := lastMatch(lines, start+1, end, texfxRunRE); ok && !guarded[at] {
				guarded[at] = true
				changes = append(changes, guardTexFx(lines[at], at, "\t"))
			}
		}
		if len(conditions) == 0 {
			continue
		}
		tail := calls(slices.ContainsFunc(keys, func(key drawKey) bool { return inside[key] }))
		if !slices.Contains(conditions, "") {
			wrapped := []string{"if (" + strings.Join(conditions, ") || (") + ")"}
			for _, text := range tail[:len(tail)-1] {
				wrapped = append(wrapped, "\t"+text)
			}
			wrapped = append(wrapped, "endif", tail[len(tail)-1])
			tail = wrapped
		}
		changes = append(changes, change{at: s.lastCommand(lines) + 1, lines: tail})
	}
	return changes
}

// unlink removes every STFix call and what only guarded one, which leaves the
// mod as it runs without STFix: with its original TexFx calls.
func unlink(lines []string) ([]string, error) {
	out, _, err := unlinkBlock(lines, 0, false)
	return out, err
}

func isReference(text string) bool {
	trimmed := strings.TrimSpace(text)
	return references(text) || strings.HasPrefix(trimmed, ";") && strings.Contains(strings.ToLower(trimmed), "stfix")
}

type arm struct {
	head  string
	empty bool
	body  []string
}

func unlinkBlock(lines []string, at int, nested bool) (out []string, end int, err error) {
	for at < len(lines) {
		text := lines[at]
		word, _ := modini.Control(text)
		if nested {
			if _, ok := modini.SectionName(text); ok {
				return nil, 0, errUnbalanced
			}
			if word != modini.ControlNone && word != modini.ControlIf {
				return out, at, nil
			}
		}
		if word != modini.ControlIf {
			if !isReference(text) {
				out = append(out, text)
			}
			at++
			continue
		}

		first := at
		var arms []arm
		for {
			body, next, err := unlinkBlock(lines, at+1, true)
			if err != nil {
				return nil, 0, err
			}
			if next >= len(lines) {
				return nil, 0, errUnbalanced
			}
			arms = append(arms, arm{head: lines[at], empty: next == at+1, body: body})
			at = next
			if closing, _ := modini.Control(lines[at]); closing == modini.ControlEndif {
				break
			}
		}
		kept, err := keepArms(arms, lines[first:at+1])
		if err != nil {
			return nil, 0, err
		}
		out = append(out, kept...)
		at++
	}
	return out, at, nil
}

// keepArms is what is left of an if once its STFix lines are gone.
func keepArms(arms []arm, original []string) ([]string, error) {
	if slices.ContainsFunc(arms, func(a arm) bool { return references(a.head) }) {
		_, condition := modini.Control(arms[0].head)
		match := conditionRE.FindStringSubmatch(strings.TrimSpace(condition))
		hasElse := len(arms) == 2
		if hasElse {
			word, _ := modini.Control(arms[1].head)
			hasElse = word == modini.ControlElse
		}
		if match == nil || len(arms) > 1 && !hasElse {
			return nil, errUnusualCondition
		}
		// Without STFix all of its variables read 0.
		if (match[2] == "0") == (match[1] == "==") {
			return indentTo(arms[0].body, modini.LineIndent(arms[0].head)), nil
		}
		if hasElse {
			return indentTo(arms[1].body, modini.LineIndent(arms[0].head)), nil
		}
		return nil, nil
	}

	held := slices.ContainsFunc(arms, func(a arm) bool { return !a.empty })
	left := slices.ContainsFunc(arms, func(a arm) bool {
		return slices.ContainsFunc(a.body, func(text string) bool { return strings.TrimSpace(text) != "" })
	})
	if held && !left && slices.ContainsFunc(original, references) {
		return nil, nil
	}
	var out []string
	for _, a := range arms {
		out = append(append(out, a.head), a.body...)
	}
	return append(out, original[len(original)-1]), nil
}

func indentTo(body []string, indent string) []string {
	shallowest := -1
	for _, text := range body {
		if strings.TrimSpace(text) != "" {
			if width := len(modini.LineIndent(text)); shallowest < 0 || width < shallowest {
				shallowest = width
			}
		}
	}
	if shallowest < 0 {
		return body
	}
	out := make([]string, len(body))
	for i, text := range body {
		if strings.TrimSpace(text) != "" {
			text = indent + text[shallowest:]
		}
		out[i] = text
	}
	return out
}

// makeOpaque removes the transparency maps along with STFix, and the sections
// of the maps that nothing binds any more.
func makeOpaque(lines []string) ([]string, error) {
	lines, err := unlink(lines)
	if err != nil {
		return nil, err
	}
	drop := make([]bool, len(lines))
	maps := map[string]bool{}
	for _, s := range sections(lines) {
		found := false
		for i := s.start + 1; i < s.end; i++ {
			if key, value := gimifx.KeyValue(lines[i]); key != mapSlot || len(strings.Fields(value)) != 1 {
				continue
			}
			drop[i] = true
			if name := transparencyMap(lines[i]); name != "" {
				found, maps[strings.ToLower(name)] = true, true
			}
		}
		for i := s.start + 1; i < s.end; i++ {
			drop[i] = drop[i] || found && transparencyRE.MatchString(lines[i])
		}
	}
	var kept []string
	for i, text := range lines {
		if !drop[i] {
			kept = append(kept, text)
		}
	}

	for name := range maps {
		if slices.ContainsFunc(kept, func(text string) bool {
			_, value := gimifx.KeyValue(text)
			fields := strings.Fields(value)
			return len(fields) > 0 && strings.EqualFold(fields[len(fields)-1], name)
		}) {
			continue
		}
		for _, s := range sections(kept) {
			if !strings.EqualFold(s.name, name) {
				continue
			}
			end := s.start + 1
			for end < s.end && modini.ParseLine(kept[end]).Kind == modini.Assignment {
				end++
			}
			if end < s.end && strings.TrimSpace(kept[end]) == "" {
				end++
			}
			kept = slices.Delete(kept, s.start, end)
			break
		}
	}
	return kept, nil
}
