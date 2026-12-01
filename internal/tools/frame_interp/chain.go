package frameinterp

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// group is a frame selection: an if block, or a run of sibling if blocks,
// whose every branch is $clock == k, one branch for each frame of the clock.
type group struct {
	file    *iniFile
	section *iniSection
	clock   *clock
	// first and last are the lines of the first if and the last endif.
	first, last int
	// branches are ordered by frame, branch i showing frame clock.start+i.
	branches []groupBranch
	// slots are the tokens that differ between branches.
	slots []*slot
	// reason is empty when the branches differ only in slots.
	reason string
}

type groupBranch struct {
	frame int
	// bodyStart and bodyEnd bound the raw lines of the branch's body.
	bodyStart, bodyEnd int
	lines              []flatLine
}

// flatLine is a statement line of a branch body, nested control lines
// included, in order.
type flatLine struct {
	line   int
	text   string
	key    string
	tokens []token
}

type slotKind int

const (
	slotResource slotKind = iota + 1
	slotLiteral
)

// slot is a token position whose text differs between the branches of a
// group: a resource name or a whitelisted vertex count.
type slot struct {
	kind slotKind
	// position indexes the flat lines of every branch, token their tokens.
	position, token int
	key             string
	values          []string
}

var clockCondRE = regexp.MustCompile(`^\$([A-Za-z_][A-Za-z0-9_]*)\s*==\s*(-?\d+)$`)

// literalKeys are the keys whose first value may differ between frames when
// it is the frame's vertex count.
var literalKeys = map[string]bool{
	"draw":                  true,
	`$\srmi\vertex_count`:   true,
	`$\srmi\vertcount`:      true,
	"override_vertex_count": true,
}

func unwrapCond(cond string) string {
	cond = strings.TrimSpace(cond)
	for strings.HasPrefix(cond, "(") && strings.HasSuffix(cond, ")") {
		cond = strings.TrimSpace(cond[1 : len(cond)-1])
	}
	return cond
}

// clockCond returns the clock and frame of a $clock == k condition.
func clockCond(cond string, clocks map[string]*clock) (*clock, int, bool) {
	match := clockCondRE.FindStringSubmatch(unwrapCond(cond))
	if match == nil {
		return nil, 0, false
	}
	c := clocks[strings.ToLower(match[1])]
	frame, err := strconv.Atoi(match[2])
	return c, frame, c != nil && err == nil
}

// mentionsClock reports a condition that reads a clock variable.
func mentionsClock(cond string, clocks map[string]*clock) bool {
	lower := strings.ToLower(cond)
	for name := range clocks {
		if regexp.MustCompile(`\$` + regexp.QuoteMeta(name) + `\b`).MatchString(lower) {
			return true
		}
	}
	return false
}

// clockIf returns the clock of an if block whose every branch tests it
// against a frame, without an else.
func clockIf(s *statement, clocks map[string]*clock) *clock {
	if s.kind != statementIf {
		return nil
	}
	var found *clock
	for _, b := range s.branches {
		c, _, ok := clockCond(b.cond, clocks)
		if b.isElse || !ok || (found != nil && found != c) {
			return nil
		}
		found = c
	}
	return found
}

// findGroups returns the frame selections of a section.
func findGroups(file *iniFile, section *iniSection, clocks map[string]*clock) []*group {
	var groups []*group
	var visit func(body []*statement)
	visit = func(body []*statement) {
		for index := 0; index < len(body); index++ {
			c := clockIf(body[index], clocks)
			if c == nil {
				for _, b := range body[index].branches {
					visit(b.body)
				}
				continue
			}
			run := []*statement{body[index]}
			for index+1 < len(body) && clockIf(body[index+1], clocks) == c {
				index++
				run = append(run, body[index])
			}
			groups = append(groups, newGroup(file, section, c, run))
		}
	}
	visit(section.body)
	return groups
}

func newGroup(file *iniFile, section *iniSection, c *clock, run []*statement) *group {
	g := &group{file: file, section: section, clock: c, first: run[0].line, last: run[len(run)-1].end}
	seen := make(map[int]bool)
	for _, s := range run {
		for index, b := range s.branches {
			_, frame, _ := clockCond(b.cond, map[string]*clock{c.variable: c})
			end := s.end
			if index+1 < len(s.branches) {
				end = s.branches[index+1].line
			}
			if seen[frame] {
				g.reason = ReasonSelectionRangeMismatch
			}
			seen[frame] = true
			g.branches = append(g.branches, groupBranch{
				frame: frame, bodyStart: b.line + 1, bodyEnd: end, lines: flatten(file, b.body),
			})
		}
	}
	slices.SortFunc(g.branches, func(a, b groupBranch) int { return a.frame - b.frame })
	if g.reason == "" && (len(g.branches) != c.frames || !framesCover(g.branches, c)) {
		g.reason = ReasonSelectionRangeMismatch
	}
	if g.reason == "" {
		g.align()
	}
	return g
}

func framesCover(branches []groupBranch, c *clock) bool {
	for index, b := range branches {
		if b.frame != c.start+index {
			return false
		}
	}
	return true
}

func flatten(file *iniFile, body []*statement) []flatLine {
	var out []flatLine
	add := func(line int, key string) {
		text := statementText(file.text.lines[line])
		out = append(out, flatLine{line: line, text: text, key: key, tokens: tokenize(file.text.lines[line])})
	}
	var visit func([]*statement)
	visit = func(body []*statement) {
		for _, s := range body {
			if s.kind == statementPlain {
				add(s.line, s.key())
				continue
			}
			for _, b := range s.branches {
				add(b.line, "")
				visit(b.body)
			}
			add(s.end, "")
		}
	}
	visit(body)
	return out
}

// align finds the slots of a group, or sets its reason when its branches
// differ in anything but resource names and whitelisted vertex counts.
func (g *group) align() {
	first := g.branches[0].lines
	for _, b := range g.branches[1:] {
		if len(b.lines) != len(first) {
			g.reason = ReasonSelectionNotUniform
			return
		}
	}
	for position, line := range first {
		for _, b := range g.branches[1:] {
			if len(b.lines[position].tokens) != len(line.tokens) || b.lines[position].key != line.key {
				g.reason = ReasonSelectionNotUniform
				return
			}
		}
		for index := range line.tokens {
			values := make([]string, len(g.branches))
			same, resources, numbers := true, true, true
			for b := range g.branches {
				text := g.branches[b].lines[position].tokens[index].text
				values[b] = text
				same = same && strings.EqualFold(text, values[0])
				resources = resources && isResourceToken(text)
				numbers = numbers && isIntToken(text)
			}
			switch {
			case same:
			case resources:
				g.slots = append(g.slots, &slot{
					kind: slotResource, position: position, token: index, key: line.key, values: values,
				})
			case numbers && literalKeys[line.key] && index == 2:
				g.slots = append(g.slots, &slot{
					kind: slotLiteral, position: position, token: index, key: line.key, values: values,
				})
			default:
				g.reason = ReasonSelectionNotUniform
				return
			}
		}
	}
}
