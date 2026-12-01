package frameswap

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Group is a frame selection: an if block, or a run of sibling if blocks,
// whose every branch is $clock == k, one branch for each frame of the clock.
type Group struct {
	File    *File
	Section *Section
	Clock   *Clock
	// First and Last are the lines of the first if and the last endif.
	First, Last int
	// Branches are ordered by frame, branch i showing frame Clock.Start+i.
	Branches []GroupBranch
	// Slots are the tokens that differ between branches.
	Slots []*Slot
	// Reason is empty for a valid selection.
	Reason        string
	extendedNames bool
}

type GroupBranch struct {
	Frame int
	// BodyStart and BodyEnd bound the raw lines of the branch's body.
	BodyStart, BodyEnd int
	Lines              []FlatLine
}

// FlatLine is a statement line of a branch body, nested control lines
// included, in order.
type FlatLine struct {
	Line   int
	Text   string
	Key    string
	Tokens []Token
}

type SlotKind int

const (
	SlotResource SlotKind = iota + 1
	SlotLiteral
)

// Slot is a token position whose text differs between the branches of a
// group: a resource name or an allowed integer literal.
type Slot struct {
	Kind SlotKind
	// Position indexes the flat lines of every branch, Token their tokens.
	Position, Token int
	Key             string
	Values          []string
}

var clockCondRE = regexp.MustCompile(`^\$([A-Za-z_][A-Za-z0-9_]*)\s*==\s*(-?\d+)$`)

func unwrapCond(cond string) string {
	cond = strings.TrimSpace(cond)
	for strings.HasPrefix(cond, "(") && strings.HasSuffix(cond, ")") {
		cond = strings.TrimSpace(cond[1 : len(cond)-1])
	}
	return cond
}

// clockCond returns the clock and frame of a $clock == k condition.
func clockCond(cond string, clocks map[string]*Clock) (*Clock, int, bool) {
	match := clockCondRE.FindStringSubmatch(unwrapCond(cond))
	if match == nil {
		return nil, 0, false
	}
	c := clocks[strings.ToLower(match[1])]
	frame, err := strconv.Atoi(match[2])
	return c, frame, c != nil && err == nil
}

// mentionsClock reports a condition that reads a clock variable.
func mentionsClock(cond string, clocks map[string]*Clock) bool {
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
func clockIf(s *Statement, clocks map[string]*Clock) *Clock {
	if s.Kind != StatementIf {
		return nil
	}
	var found *Clock
	for _, b := range s.Branches {
		c, _, ok := clockCond(b.Cond, clocks)
		if b.IsElse || !ok || (found != nil && found != c) {
			return nil
		}
		found = c
	}
	return found
}

// FindGroups returns the frame selections of a section.
func FindGroups(
	file *File,
	section *Section,
	clocks map[string]*Clock,
	literal func(key string, token int) bool,
) ([]*Group, []Rejection) {
	return findGroups(file, section, clocks, literal, false)
}

func FindGroupsWithResourceNames(file *File, section *Section, clocks map[string]*Clock) ([]*Group, []Rejection) {
	return findGroups(file, section, clocks, nil, true)
}

func findGroups(
	file *File,
	section *Section,
	clocks map[string]*Clock,
	literal func(string, int) bool,
	extendedNames bool,
) ([]*Group, []Rejection) {
	if section.Body == nil && sectionMentionsClock(file, section, clocks) {
		return nil, []Rejection{{Part: file.Rel + ": [" + section.Name + "]", Reason: ReasonUnbalancedSection}}
	}
	var groups []*Group
	var visit func(body []*Statement)
	visit = func(body []*Statement) {
		for index := 0; index < len(body); index++ {
			c := clockIf(body[index], clocks)
			if c == nil {
				for _, b := range body[index].Branches {
					visit(b.Body)
				}
				continue
			}
			run := []*Statement{body[index]}
			for index+1 < len(body) && clockIf(body[index+1], clocks) == c {
				index++
				run = append(run, body[index])
			}
			groups = append(groups, newGroup(file, section, c, run, literal, extendedNames))
		}
	}
	visit(section.Body)
	return groups, nil
}

func newGroup(
	file *File, section *Section, c *Clock, run []*Statement,
	literal func(string, int) bool, extendedNames bool,
) *Group {
	g := &Group{
		File: file, Section: section, Clock: c, First: run[0].Line, Last: run[len(run)-1].End,
		extendedNames: extendedNames,
	}
	tokenize := Tokenize
	if extendedNames {
		tokenize = tokenizeResourceNames
	}
	seen := make(map[int]bool)
	for _, s := range run {
		for index, b := range s.Branches {
			_, frame, _ := clockCond(b.Cond, map[string]*Clock{c.Variable: c})
			end := s.End
			if index+1 < len(s.Branches) {
				end = s.Branches[index+1].Line
			}
			if seen[frame] {
				g.Reason = ReasonSelectionRangeMismatch
			}
			seen[frame] = true
			g.Branches = append(g.Branches, GroupBranch{
				Frame: frame, BodyStart: b.Line + 1, BodyEnd: end, Lines: flatten(file, b.Body, tokenize),
			})
		}
	}
	slices.SortFunc(g.Branches, func(a, b GroupBranch) int { return a.Frame - b.Frame })
	if g.Reason == "" && (len(g.Branches) != c.Frames || !framesCover(g.Branches, c)) {
		g.Reason = ReasonSelectionRangeMismatch
	}
	if g.Reason == "" {
		g.align(literal)
		g.checkResources()
	}
	return g
}

func framesCover(branches []GroupBranch, c *Clock) bool {
	for index, b := range branches {
		if b.Frame != c.Start+index {
			return false
		}
	}
	return true
}

func flatten(file *File, body []*Statement, tokenize func(string) []Token) []FlatLine {
	var out []FlatLine
	add := func(line int, key string) {
		text := StatementText(file.Text.Lines[line])
		out = append(out, FlatLine{Line: line, Text: text, Key: key, Tokens: tokenize(file.Text.Lines[line])})
	}
	var visit func([]*Statement)
	visit = func(body []*Statement) {
		for _, s := range body {
			if s.Kind == StatementPlain {
				add(s.Line, s.Key())
				continue
			}
			for _, b := range s.Branches {
				add(b.Line, "")
				visit(b.Body)
			}
			add(s.End, "")
		}
	}
	visit(body)
	return out
}

// align finds the slots of a group, or sets its reason when its branches
// differ in anything but resource names and allowed integer literals.
func (g *Group) align(literal func(string, int) bool) {
	first := g.Branches[0].Lines
	for _, b := range g.Branches[1:] {
		if len(b.Lines) != len(first) {
			g.Reason = ReasonSelectionNotUniform
			return
		}
	}
	for position, line := range first {
		for _, b := range g.Branches[1:] {
			if len(b.Lines[position].Tokens) != len(line.Tokens) || b.Lines[position].Key != line.Key {
				g.Reason = ReasonSelectionNotUniform
				return
			}
		}
		for index := range line.Tokens {
			values := make([]string, len(g.Branches))
			same, resources, numbers := true, true, true
			for b := range g.Branches {
				text := g.Branches[b].Lines[position].Tokens[index].Text
				values[b] = text
				same = same && strings.EqualFold(text, values[0])
				resources = resources && (IsResourceToken(text) || g.extendedNames && isQualifiedResource(text))
				numbers = numbers && IsIntToken(text)
			}
			switch {
			case same:
			case resources:
				g.Slots = append(g.Slots, &Slot{
					Kind: SlotResource, Position: position, Token: index, Key: line.Key, Values: values,
				})
			case numbers && literal != nil && literal(line.Key, index):
				g.Slots = append(g.Slots, &Slot{
					Kind: SlotLiteral, Position: position, Token: index, Key: line.Key, Values: values,
				})
			default:
				g.Reason = ReasonSelectionNotUniform
				return
			}
		}
	}
}

func sectionMentionsClock(file *File, section *Section, clocks map[string]*Clock) bool {
	for line := section.Header + 1; line < section.End; line++ {
		if mentionsClock(StatementText(file.Text.Lines[line]), clocks) {
			return true
		}
	}
	return false
}

func (g *Group) checkResources() {
	if g.Reason != "" {
		return
	}
	for _, slot := range g.Slots {
		if slot.Kind != SlotResource {
			continue
		}
		for _, name := range slot.Values {
			if g.extendedNames && isQualifiedResource(name) {
				continue
			}
			if resource := g.File.Resources[ResourceKey(name)]; resource == nil || resource.Path == "" {
				g.Reason = ReasonResourceMissing
				return
			}
		}
	}
}

func isQualifiedResource(name string) bool {
	last := strings.LastIndexByte(name, '\\')
	return last >= 0 && IsResourceToken(name[last+1:])
}

func (g *Group) Rejection() Rejection {
	return Rejection{
		Part:   fmt.Sprintf("%s: [%s] line %d", g.File.Rel, g.Section.Name, g.First+1),
		Reason: g.Reason,
	}
}
