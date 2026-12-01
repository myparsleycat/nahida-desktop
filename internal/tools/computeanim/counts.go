package computeanim

import (
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/frameswap"
)

// callGraph holds the run = edges between the sections of one INI.
type callGraph struct {
	byName   map[string]*frameswap.Section
	byHeader map[int]*frameswap.Section
	callers  map[*frameswap.Section][]*frameswap.Section
	callees  map[*frameswap.Section][]*frameswap.Section
	// hashed marks the sections the game runs on its own for a matching
	// hash, whatever else runs them.
	hashed map[*frameswap.Section]bool
}

func (file *iniFile) callGraph() *callGraph {
	if file.calls != nil {
		return file.calls
	}
	g := &callGraph{
		byName:   make(map[string]*frameswap.Section, len(file.Sections)),
		byHeader: make(map[int]*frameswap.Section, len(file.Sections)),
		callers:  make(map[*frameswap.Section][]*frameswap.Section),
		callees:  make(map[*frameswap.Section][]*frameswap.Section),
		hashed:   make(map[*frameswap.Section]bool),
	}
	for _, section := range file.Sections {
		g.byName[strings.ToLower(section.Name)] = section
		g.byHeader[section.Header] = section
	}
	for _, section := range file.Sections {
		eachStatement(file, section, func(s *frameswap.Statement) {
			if s.Key() == "hash" {
				g.hashed[section] = true
			}
			if callee := g.callee(s); callee != nil {
				g.callers[callee] = append(g.callers[callee], section)
				g.callees[section] = append(g.callees[section], callee)
			}
		})
	}
	file.calls = g
	return g
}

// bindingFlow returns the binding flow of the INI, which depends only on its
// sections and frame selections.
func (file *iniFile) bindingFlow() *flow {
	if file.flow == nil {
		file.flow = newFlow(file)
	}
	return file.flow
}

// callee returns the section of the INI a run = statement runs.
func (g *callGraph) callee(s *frameswap.Statement) *frameswap.Section {
	if s.Key() != "run" {
		return nil
	}
	return g.byName[strings.ToLower(s.Value())]
}

// callerScope returns the sections that run what groups select: their own
// sections and every section that runs one of them, directly or through
// others.
func callerScope(file *iniFile, groups []*frameswap.Group) map[*frameswap.Section]bool {
	g := file.callGraph()
	scope := make(map[*frameswap.Section]bool)
	var queue []*frameswap.Section
	for _, group := range groups {
		if !scope[group.Section] {
			scope[group.Section] = true
			queue = append(queue, group.Section)
		}
	}
	for len(queue) > 0 {
		section := queue[0]
		queue = queue[1:]
		for _, caller := range g.callers[section] {
			if !scope[caller] {
				scope[caller] = true
				queue = append(queue, caller)
			}
		}
	}
	return scope
}

// withCallees returns sections and every section they run, directly or
// through others.
func withCallees(file *iniFile, sections map[*frameswap.Section]bool) map[*frameswap.Section]bool {
	g := file.callGraph()
	scope := make(map[*frameswap.Section]bool, len(sections))
	queue := make([]*frameswap.Section, 0, len(sections))
	for section := range sections {
		scope[section] = true
		queue = append(queue, section)
	}
	for len(queue) > 0 {
		section := queue[0]
		queue = queue[1:]
		for _, callee := range g.callees[section] {
			if !scope[callee] {
				scope[callee] = true
				queue = append(queue, callee)
			}
		}
	}
	return scope
}

// drawScope returns the sections that may draw what groups select: the
// caller scope and every section it runs.
func drawScope(file *iniFile, groups []*frameswap.Group) map[*frameswap.Section]bool {
	return withCallees(file, callerScope(file, groups))
}

func (t *track) drawScope() map[*frameswap.Section]bool { return drawScope(t.file, t.position.groups) }

// eachStatement visits the plain statements of a section, reading the
// lines one by one when its if blocks do not balance.
func eachStatement(file *iniFile, section *frameswap.Section, visit func(*frameswap.Statement)) {
	if section.Body != nil {
		frameswap.Walk(section.Body, func(s *frameswap.Statement) {
			if s.Kind == frameswap.StatementPlain {
				visit(s)
			}
		})
		return
	}
	for line := section.Header + 1; line < section.End; line++ {
		if text := frameswap.StatementText(file.Text.Lines[line]); text != "" {
			visit(&frameswap.Statement{Kind: frameswap.StatementPlain, Line: line, Text: text})
		}
	}
}

// countBindings are the bindings that name the mesh a vertex count line
// counts, by the key of the count.
var countBindings = map[string]string{
	"draw":                `vb0`,
	`$\srmi\vertex_count`: `resource\srmi\positionbuffer`,
	`$\srmi\vertcount`:    `resource\srmi\positionbuffer`,
}

var bindingKeys = map[string]bool{`vb0`: true, `resource\srmi\positionbuffer`: true}

func isSRMICount(key string) bool { return key == `$\srmi\vertex_count` || key == `$\srmi\vertcount` }

// countCandidates finds the vertex count lines that hold a frame's count.
// inScope are the lines in the draw scope that count the track and hold the
// largest count. untied are the lines holding the largest count that the
// converter cannot tie to it: the SRMI vertex counts outside the scope, and
// lines that may count it but also another mesh, an unknown resource, or a
// frame selection kept as it is. short are the lines that may count it and
// hold a smaller frame's count, which no count fits once the frames share
// one mesh in another vertex order.
func (t *track) countCandidates() (inScope, untied, short []int) {
	t.countAlts = make(map[int][]string)
	largest := strconv.Itoa(slices.Max(t.counts))
	frameCount := make(map[string]bool, len(t.counts))
	for _, count := range t.counts {
		frameCount[strconv.Itoa(count)] = true
	}
	excluded := make(map[int]bool)
	kept := make(map[int]bool)
	for _, line := range t.overrides {
		excluded[line] = true
	}
	for _, g := range t.file.Groups {
		if g.Reason != "" {
			for line := g.First; line <= g.Last; line++ {
				kept[line] = true
			}
			continue
		}
		for _, s := range g.Slots {
			for _, b := range g.Branches {
				excluded[b.Lines[s.Position].Line] = true
			}
		}
	}
	paths, sizes := t.position.paths, t.frameSizes()

	home := callerScope(t.file, t.position.groups)
	scope := withCallees(t.file, home)
	f := t.file.bindingFlow()
	for _, section := range t.file.Sections {
		inside := scope[section]
		f.visitSection(section, func(s *frameswap.Statement, bound bindings) {
			key := s.Key()
			if !literalKeys[key] || excluded[s.Line] {
				return
			}
			tokens := frameswap.Tokenize(t.file.Text.Lines[s.Line])
			if len(tokens) < 3 || !frameCount[tokens[2].Text] {
				return
			}
			owner := ownerTrack
			if binding, ok := countBindings[key]; ok {
				t.countAlts[s.Line] = slices.Clone(bound[binding])
				owner = ownerOf(t.file, paths, sizes, home, bound[binding])
			}
			relevant := inside || isSRMICount(key)
			switch {
			case owner == ownerOther || !relevant:
			case tokens[2].Text != largest:
				short = append(short, s.Line)
			case owner == ownerMixed || kept[s.Line] || !inside:
				untied = append(untied, s.Line)
			default:
				inScope = append(inScope, s.Line)
			}
		})
	}
	return inScope, untied, short
}

func (t *track) frameSizes() map[int64]bool {
	sizes := make(map[int64]bool, len(t.counts))
	for _, count := range t.counts {
		sizes[int64(count)*int64(t.layout.stride)] = true
	}
	return sizes
}

const (
	ownerTrack = iota
	ownerOther
	ownerMixed
)

// ownerOf tells whether the resources a binding may hold at a count line
// are the mesh whose frames are paths: a resource is the mesh when it loads
// one of the frames, and another mesh when it loads a file of another size.
// The game's own binding at the start of a section nothing runs is the
// mesh's when that section is in home, the sections that run the mesh's
// frame selections. Anything else, a value that is not a resource, a file of
// a frame's size or the game's binding for another section, is unknown and
// makes the line mixed.
func ownerOf(
	file *iniFile,
	paths []string,
	sizes map[int64]bool,
	home map[*frameswap.Section]bool,
	names []string,
) int {
	ours, other, unknown := 0, 0, 0
	for _, name := range names {
		if root, ok := strings.CutPrefix(name, unboundPrefix); ok {
			header, err := strconv.Atoi(root)
			if err == nil && home[file.callGraph().byHeader[header]] {
				ours++
			} else {
				unknown++
			}
			continue
		}
		r := file.Resources[frameswap.ResourceKey(name)]
		switch {
		case r == nil || r.Path == "":
			unknown++
		case slices.ContainsFunc(paths, func(p string) bool { return platform.SamePathFold(p, r.Path) }):
			ours++
		case !sizes[fileSize(r.Path)]:
			other++
		default:
			unknown++
		}
	}
	switch {
	case unknown > 0 || (ours > 0 && other > 0):
		return ownerMixed
	case other > 0:
		return ownerOther
	}
	return ownerTrack
}

// bindings holds, for each binding key, every resource it may name at a
// point of a section; "?" stands for a value that is not a resource name.
type bindings map[string][]string

// inherited stands, in the bindings a section leaves, for the paths that
// do not bind the key, which keep what the caller bound.
const inherited = "\x00inherited"

// unboundPrefix, followed by the line of a section's header, stands for
// what a key holds when the game itself runs the section: its own binding
// for the draw that matched the section.
const unboundPrefix = "\x00unbound\x00"

func unbound(section *frameswap.Section) string { return unboundPrefix + strconv.Itoa(section.Header) }

// bind applies a binding statement. In a section whose if blocks do not
// balance, accumulate keeps what the key held, since the statement may sit
// in a branch that does not run.
func (b bindings) bind(s *frameswap.Statement, accumulate bool) {
	key := s.Key()
	if !bindingKeys[key] {
		return
	}
	var name string
	for _, tok := range frameswap.Tokenize(s.Value()) {
		if frameswap.IsResourceToken(tok.Text) {
			name = tok.Text
		}
	}
	var names []string
	switch {
	case name != "":
		names = []string{name}
	case strings.EqualFold(strings.TrimSpace(s.Value()), "null"):
	default:
		names = []string{"?"}
	}
	if accumulate {
		names = appendNames(b[key], names...)
	}
	b[key] = names
}

func (b bindings) clone() bindings {
	out := make(bindings, len(b))
	for key, names := range b {
		out[key] = slices.Clone(names)
	}
	return out
}

func appendNames(names []string, more ...string) []string {
	for _, name := range more {
		if !slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, name) }) {
			names = append(names, name)
		}
	}
	return names
}

// flow follows bindings through the statements of one INI: into the
// sections run = statements run, and from the statements that run a section
// into it.
type flow struct {
	file    *iniFile
	calls   *callGraph
	exits   map[*frameswap.Section]bindings
	entries map[*frameswap.Section]bindings
	// active and entering mark the sections whose exit or entry bindings
	// are being computed, to cut call cycles.
	active, entering map[*frameswap.Section]bool
	// groupLast holds the last line of each frame selection of one if
	// block, which covers every frame and so leaves no path through it.
	groupLast map[int]int
}

func newFlow(file *iniFile) *flow {
	f := &flow{
		file: file, calls: file.callGraph(),
		exits: make(map[*frameswap.Section]bindings), entries: make(map[*frameswap.Section]bindings),
		active: make(map[*frameswap.Section]bool), entering: make(map[*frameswap.Section]bool),
		groupLast: make(map[int]int),
	}
	for _, g := range file.Groups {
		if g.Reason == "" {
			f.groupLast[g.First] = g.Last
		}
	}
	return f
}

// visitSection visits a section's plain statements with the bindings that
// may hold at each, before the statement applies.
func (f *flow) visitSection(section *frameswap.Section, visit func(*frameswap.Statement, bindings)) {
	bound := f.entry(section).clone()
	if section.Body == nil {
		eachStatement(f.file, section, func(s *frameswap.Statement) {
			visit(s, bound)
			f.step(s, bound, true)
		})
		return
	}
	f.visitBlock(section.Body, bound, visit)
}

// entry returns the bindings that may hold when a section starts: the
// game's own binding when the game runs it, for a section nothing else runs
// or one with a hash, and what any statement that runs it may see.
func (f *flow) entry(section *frameswap.Section) bindings {
	if entry, ok := f.entries[section]; ok {
		return entry
	}
	entry := bindings{}
	callers := f.calls.callers[section]
	if len(callers) == 0 || f.calls.hashed[section] {
		for key := range bindingKeys {
			entry[key] = []string{unbound(section)}
		}
	}
	if len(callers) == 0 {
		f.entries[section] = entry
		return entry
	}
	if f.entering[section] {
		for key := range bindingKeys {
			entry[key] = appendNames(entry[key], "?")
		}
		return entry
	}
	f.entering[section] = true
	seen := make(map[*frameswap.Section]bool, len(callers))
	for _, caller := range callers {
		if seen[caller] {
			continue
		}
		seen[caller] = true
		f.visitSection(caller, func(s *frameswap.Statement, bound bindings) {
			if f.calls.callee(s) != section {
				return
			}
			for key := range bindingKeys {
				entry[key] = appendNames(entry[key], bound[key]...)
			}
		})
	}
	f.entering[section] = false
	f.entries[section] = entry
	return entry
}

// step applies a plain statement to the bindings: a binding of its own, or
// what the section it runs leaves. A run = of a command list the INI does
// not declare, such as the importers' shared ones, keeps the bindings.
// accumulate keeps what each key held as well, as bind does.
func (f *flow) step(s *frameswap.Statement, bound bindings, accumulate bool) {
	bound.bind(s, accumulate)
	callee := f.calls.callee(s)
	if callee == nil {
		return
	}
	exit := f.exit(callee)
	for key := range bindingKeys {
		var names []string
		if accumulate {
			names = slices.Clone(bound[key])
		}
		for _, name := range exit[key] {
			if name == inherited {
				names = appendNames(names, bound[key]...)
			} else {
				names = appendNames(names, name)
			}
		}
		bound[key] = names
	}
}

// exit returns the bindings a section leaves, with inherited for the paths
// that keep the caller's. A custom shader may restore what it binds once it
// has run, so what the caller held stays possible after one.
func (f *flow) exit(section *frameswap.Section) bindings {
	if exit, ok := f.exits[section]; ok {
		return exit
	}
	start := bindings{}
	for key := range bindingKeys {
		start[key] = []string{inherited}
	}
	if f.active[section] {
		for key := range bindingKeys {
			start[key] = []string{"?"}
		}
		return start
	}
	f.active[section] = true
	if section.Body == nil {
		eachStatement(f.file, section, func(s *frameswap.Statement) { f.step(s, start, true) })
	} else {
		f.visitBlock(section.Body, start, nil)
	}
	if strings.HasPrefix(strings.ToLower(section.Name), "customshader") {
		for key := range bindingKeys {
			start[key] = appendNames(start[key], inherited)
		}
	}
	f.active[section] = false
	f.exits[section] = start
	return start
}

// visitBlock visits a block's plain statements in order with the bindings
// that may hold at each, before the statement applies. After an if block a
// key may hold what any branch left, or what it held before when no else
// branch exists and the block is not a frame selection covering every frame.
func (f *flow) visitBlock(body []*frameswap.Statement, bound bindings, visit func(*frameswap.Statement, bindings)) {
	for _, s := range body {
		if s.Kind == frameswap.StatementPlain {
			if visit != nil {
				visit(s, bound)
			}
			f.step(s, bound, false)
			continue
		}
		after := make([]bindings, 0, len(s.Branches)+1)
		for _, b := range s.Branches {
			inner := bound.clone()
			f.visitBlock(b.Body, inner, visit)
			after = append(after, inner)
		}
		last, selection := f.groupLast[s.Line]
		exhaustive := s.Branches[len(s.Branches)-1].IsElse || (selection && last == s.End)
		if !exhaustive {
			after = append(after, bound.clone())
		}
		for key := range bindingKeys {
			var names []string
			for _, inner := range after {
				names = appendNames(names, inner[key]...)
			}
			bound[key] = names
		}
	}
}

// familyScope holds the caller scope and the draw scope of a family.
type familyScope struct {
	home, draw map[*frameswap.Section]bool
}

// settleCountClaims returns the tracks that must raise a vertex count line
// another mesh may also count by: one whose frames are selected in the
// line's draw scope, converted or not, or a frame selection kept as it is.
func settleCountClaims(tracks []*track) []*track {
	keptScopes := make(map[*iniFile]map[*frameswap.Section]bool)
	familyScopes := make(map[*family]familyScope)
	scopeOf := func(f *family) familyScope {
		s, ok := familyScopes[f]
		if !ok {
			s.home = callerScope(f.file, f.groups)
			s.draw = withCallees(f.file, s.home)
			familyScopes[f] = s
		}
		return s
	}
	var out []*track
	for _, t := range tracks {
		if len(t.countLines) == 0 {
			continue
		}
		kept, ok := keptScopes[t.file]
		if !ok {
			var groups []*frameswap.Group
			for _, g := range t.file.Groups {
				if g.Reason != "" {
					groups = append(groups, g)
				}
			}
			kept = drawScope(t.file, groups)
			keptScopes[t.file] = kept
		}
		if t.sharesCountLine(kept, scopeOf) {
			out = append(out, t)
		}
	}
	return out
}

func (t *track) sharesCountLine(kept map[*frameswap.Section]bool, scopeOf func(*family) familyScope) bool {
	for _, line := range t.countLines {
		section := sectionAt(t.file, line)
		if kept[section] {
			return true
		}
		for _, f := range t.file.families {
			if f == t.position || f.role != rolePosition {
				continue
			}
			scope := scopeOf(f)
			if !scope.draw[section] {
				continue
			}
			sizes := make(map[int64]bool, len(f.paths))
			for _, path := range f.paths {
				sizes[fileSize(path)] = true
			}
			if ownerOf(t.file, f.paths, sizes, scope.home, t.countAlts[line]) != ownerOther {
				return true
			}
		}
	}
	return false
}

func sectionAt(file *iniFile, line int) *frameswap.Section {
	for _, section := range file.Sections {
		if line > section.Header && line < section.End {
			return section
		}
	}
	return nil
}
