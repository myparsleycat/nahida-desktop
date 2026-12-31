package computeanim

import (
	"iter"
	"maps"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/modini"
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
	hashed     map[*frameswap.Section]string
	firstIndex map[*frameswap.Section]uint64
	priority   map[*frameswap.Section]int
}

func (file *iniFile) callGraph() *callGraph {
	if file.calls != nil {
		return file.calls
	}
	g := &callGraph{
		byName:     make(map[string]*frameswap.Section, len(file.Sections)),
		byHeader:   make(map[int]*frameswap.Section, len(file.Sections)),
		callers:    make(map[*frameswap.Section][]*frameswap.Section),
		callees:    make(map[*frameswap.Section][]*frameswap.Section),
		hashed:     make(map[*frameswap.Section]string),
		firstIndex: make(map[*frameswap.Section]uint64),
		priority:   make(map[*frameswap.Section]int),
	}
	for _, section := range file.Sections {
		g.byName[strings.ToLower(section.Name)] = section
		g.byHeader[section.Header] = section
	}
	for _, section := range file.Sections {
		eachStatement(file, section, func(s *frameswap.Statement) {
			if s.Key() == "hash" {
				g.hashed[section] = strings.ToLower(s.Value())
			}
			if s.Key() == "match_priority" {
				g.priority[section], _ = strconv.Atoi(strings.TrimSpace(s.Value()))
			}
			if s.Key() == "match_first_index" {
				value := strings.ToLower(s.Value())
				digits, hex := strings.CutPrefix(value, "0x")
				base := 10
				if hex {
					base = 16
				}
				if n, err := strconv.ParseUint(digits, base, 32); err == nil {
					g.firstIndex[section] = n
				}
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
	switch s.Key() {
	case "run", "pre run", "post run":
	default:
		return nil
	}
	return g.byName[strings.ToLower(s.Value())]
}

type commandTarget struct {
	file    *iniFile
	section *frameswap.Section
}

func (m *modINIs) indexCommands(file *iniFile) {
	if file.Namespace == "" {
		return
	}

	for _, section := range file.Sections {
		name := strings.ToLower(section.Name)
		for _, prefix := range []string{"commandlist", "customshader"} {
			if suffix, ok := strings.CutPrefix(name, prefix); ok {
				qualified := prefix + "\\" + file.Namespace + "\\" + suffix
				if _, exists := m.commands[qualified]; exists {
					m.commands[qualified] = commandTarget{}
				} else {
					m.commands[qualified] = commandTarget{file, section}
				}
			}
		}
	}
}

type commandEffects struct {
	writes uint64
	draws  bool
	aborts bool
}

func (file *iniFile) externalEffects(name string) commandEffects {
	unknown := commandEffects{writes: 1<<slotCount - 1, draws: true, aborts: true}
	name = strings.ToLower(name)
	m := file.mod
	if m == nil {
		return unknown
	}
	if effects, ok := m.effects[name]; ok {
		return effects
	}

	var effects commandEffects
	pending := []commandTarget{m.commands[name]}
	seen := make(map[commandTarget]bool)
	for len(pending) > 0 {
		target := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if target.section == nil {
			effects = unknown
			break
		}
		if seen[target] {
			continue
		}
		seen[target] = true
		eachStatement(target.file, target.section, func(s *frameswap.Statement) {
			key := unstagedKey(s.Key())
			if slot, ok := bindingKeys[key]; ok {
				effects.writes |= 1 << slot
			}
			switch {
			case key == "run":
				next := m.commands[strings.ToLower(s.Value())]
				if local := target.file.callGraph().callee(s); local != nil {
					next = commandTarget{target.file, local}
				}
				pending = append(pending, next)
			case key == "checktextureoverride":
				effects = unknown
			case strings.HasPrefix(key, "draw"),
				strings.HasPrefix(key, "dispatch"),
				key == "$\\srmi\\vertex_count",
				key == "$\\srmi\\vertcount":
				effects.draws = true
			case key == "handling" && strings.EqualFold(s.Value(), "abort"):
				effects.aborts = true
			}
		})
	}
	m.effects[name] = effects
	return effects
}

func (file *iniFile) canDraw(root *frameswap.Section) bool {
	calls := file.callGraph()
	for section := range withCallees(file, map[*frameswap.Section]bool{root: true}) {
		draw := false
		eachStatement(file, section, func(s *frameswap.Statement) {
			key := unstagedKey(s.Key())
			if strings.HasPrefix(key, "draw") ||
				key == "run" && calls.callee(s) == nil && file.externalEffects(s.Value()).draws {
				draw = true
			}
		})
		if draw {
			return true
		}
	}
	return false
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
		modini.Walk(section.Body, func(s *frameswap.Statement) {
			if s.Kind == frameswap.StatementPlain {
				visit(s)
			}
		})
		return
	}
	for line := section.Header + 1; line < section.End; line++ {
		if text := modini.StatementText(file.Text.Lines[line]); text != "" {
			visit(&frameswap.Statement{Kind: frameswap.StatementPlain, Line: line, Text: text})
		}
	}
}

// countBindings are the bindings that name the mesh a vertex count line
// counts, by the key of the count.
var countBindings = map[string]int{
	"draw": posSlot, "drawinstanced": posSlot,
	`$\srmi\vertex_count`: skinSlot, `$\srmi\vertcount`: skinSlot,
}

const (
	skinSlot = iota
	skinBlendSlot
	ibSlot
	posSlot
	uvSlot
	blendSlot
)

const slotCount = posSlot + 32 // D3D11 input-assembler vertex buffer slots.

var bindingKeys = func() map[string]int {
	keys := map[string]int{
		"ib":                           ibSlot,
		`resource\srmi\positionbuffer`: skinSlot,
		`resource\srmi\blendbuffer`:    skinBlendSlot,
	}
	for slot := posSlot; slot < slotCount; slot++ {
		keys["vb"+strconv.Itoa(slot-posSlot)] = slot
	}
	return keys
}()

func countOperand(key string) (string, int) {
	if plain := unstagedKey(key); plain != key && (plain == "draw" || plain == "drawinstanced") {
		return plain, 3
	}
	return key, 2
}

func isSRMICount(key string) bool { return key == `$\srmi\vertex_count` || key == `$\srmi\vertcount` }

// countCandidates finds the vertex count lines that hold a frame's count.
// inScope are the lines in the draw scope that count the track and hold the
// largest count. untied are the lines holding the largest count that the
// converter cannot tie to it: the SRMI vertex counts outside the scope, and
// lines that may count it but also another mesh, an unknown resource, or a
// frame selection kept as it is. short are the lines that may count it and
// hold a smaller frame's count and need a separate whole-mesh check.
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
			key, operand := countOperand(s.Key())
			if !literalKeys[key] || excluded[s.Line] {
				return
			}
			tokens := frameswap.Tokenize(t.file.Text.Lines[s.Line])
			if len(tokens) <= operand || !frameCount[tokens[operand].Text] {
				return
			}
			owner := ownerTrack
			if binding, ok := countBindings[key]; ok {
				t.countAlts[s.Line] = bound.names(binding)
				owner = ownerOf(t.file, paths, sizes, home, t.countAlts[s.Line])
			}
			relevant := inside || isSRMICount(key)
			switch {
			case owner == ownerOther || !relevant:
			case tokens[operand].Text != largest:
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

// Some SRMI exports use the first frame's full vertex count in both skinning
// paths for every frame, even when later frames split additional vertices.
func (t *track) fixedSkinningCounts(short []int) bool {
	if t.importer != "SRMI" || len(t.overrides) == 0 || slices.Min(t.counts) != t.counts[0] {
		return false
	}
	n := strconv.Itoa(t.counts[0])
	for _, line := range t.overrides {
		tokens := frameswap.Tokenize(t.file.Text.Lines[line])
		if len(tokens) != 3 || tokens[2].Text != n {
			return false
		}
	}
	candidates := make(map[int]bool, len(short))
	for _, line := range short {
		candidates[line] = true
	}
	for _, g := range t.position.groups {
		for frame, branch := range g.Branches {
			draw, srmi := false, false
			for _, line := range branch.Lines {
				key, operand := countOperand(line.Key)
				if key != "draw" && !isSRMICount(key) {
					continue
				}
				names := t.countAlts[line.Line]
				if !candidates[line.Line] || len(names) != 1 ||
					!slices.ContainsFunc(t.position.variants, func(v []string) bool {
						return strings.EqualFold(v[frame], names[0])
					}) {
					return false
				}
				args := line.Tokens[operand:]
				if len(args) == 0 || args[0].Text != n {
					return false
				}
				if key == "draw" {
					if len(args) != 3 || args[1].Text != "," || args[2].Text != "0" {
						return false
					}
					draw = true
				} else {
					if len(args) != 1 {
						return false
					}
					srmi = true
				}
				delete(candidates, line.Line)
			}
			if !draw || !srmi {
				return false
			}
		}
	}
	return len(candidates) == 0
}

func (p *part) member(name string) bool {
	if p.family != nil {
		return p.family.member(name)
	}
	return strings.EqualFold(p.static.Name, name)
}

func (t *track) ownsIndex(name string) bool {
	for _, part := range t.indices {
		if part.member(name) {
			return true
		}
	}
	return false
}

func (m *modINIs) matchingOverrides(file *iniFile, section *frameswap.Section) iter.Seq2[*iniFile, *frameswap.Section] {
	graph := file.callGraph()
	hash := graph.hashed[section]
	first, limited := graph.firstIndex[section]
	return func(yield func(*iniFile, *frameswap.Section) bool) {
		for _, otherFile := range m.files {
			otherGraph := otherFile.callGraph()
			for other, otherHash := range otherGraph.hashed {
				second, otherLimited := otherGraph.firstIndex[other]
				if other == section || hash != otherHash || limited && otherLimited && first != second {
					continue
				}
				if !yield(otherFile, other) {
					return
				}
			}
		}
	}
}

func matchesWholeHash(file *iniFile, section *frameswap.Section) bool {
	matches := true
	eachStatement(file, section, func(s *frameswap.Statement) {
		key := s.Key()
		if (strings.HasPrefix(key, "match_") && key != "match_priority" && key != "match_first_index") ||
			key == "filter_index" {
			matches = false
		}
		if key == "match_first_index" {
			if _, ok := file.callGraph().firstIndex[section]; !ok {
				matches = false
			}
		}
	})
	return matches
}

func (file *iniFile) drawLink(v *frameswap.Section) *frameswap.Section {
	calls := file.callGraph()
	name := strings.ToLower(v.Name)
	hash := calls.hashed[v]
	if _, limited := calls.firstIndex[v]; limited || hash == "" || !strings.HasPrefix(name, "textureoverride") ||
		calls.byName[name] != v || !matchesWholeHash(file, v) {
		return nil
	}

	i := calls.byName[name+"ib"]
	base := strings.TrimRight(name, "0123456789")
	if base != name {
		if numbered := calls.byName[base+"ib"+name[len(base):]]; numbered != nil {
			if i != nil {
				return nil
			}
			i = numbered
		}
	}
	if i == nil {
		return nil
	}
	if _, limited := calls.firstIndex[i]; limited || calls.hashed[i] == "" || calls.hashed[i] == hash ||
		calls.byName[strings.ToLower(i.Name)] != i || !matchesWholeHash(file, i) ||
		!file.bindingFlow().gameDrawBindings(i).alwaysSkips() {
		return nil
	}
	return i
}

func (m *modINIs) drawLinkSide(file *iniFile, i *frameswap.Section) iter.Seq[*frameswap.Section] {
	return func(yield func(*frameswap.Section) bool) {
		if !yield(i) {
			return
		}
		for _, section := range m.matchingOverrides(file, i) {
			if !yield(section) {
				return
			}
		}
	}
}

func (b bindings) alwaysSkips() bool {
	for state := range b {
		if !state.skip {
			return false
		}
	}
	return len(b) > 0
}

type overrideBindings struct {
	position, index, skinned, skipped bool
	before, game, post                attributeSlots
}

type attributeSlots struct {
	unmapped, remapped uint64
}

func (a *attributeSlots) merge(other attributeSlots) {
	a.unmapped |= other.unmapped
	a.remapped |= other.remapped
}

func (t *track) attributeSlots(file *iniFile, state bindingState, inherited attributeSlots) attributeSlots {
	slots := inherited
	for slot, name := range state.buffers {
		if (slot < uvSlot && slot != skinBlendSlot) || strings.HasPrefix(name, unboundPrefix) {
			continue
		}
		bit := uint64(1) << slot
		slots.unmapped &^= bit
		slots.remapped &^= bit
		if name == "null" {
			continue
		}
		if file == t.file {
			found := false
			for _, p := range t.attrs {
				if p.member(name) {
					if p.changesStaticOrder {
						slots.remapped |= bit
					}
					found = true
					break
				}
			}
			if found {
				continue
			}
		}
		slots.unmapped |= bit
	}
	return slots
}

// A merged mod can wrap all overrides of one hash in a read-only selector.
// Outside that branch none of them installs a remapped buffer.
func (file *iniFile) overrideGuard(section *frameswap.Section) *frameswap.Branch {
	var guard *frameswap.Branch
	for _, stmt := range section.Body {
		switch stmt.Key() {
		case "hash", "match_priority", "match_first_index":
			continue
		}
		if guard != nil || len(stmt.Branches) != 1 {
			return nil
		}
		guard = stmt.Branches[0]
	}
	if guard == nil {
		return nil
	}

	name, value, _ := strings.Cut(guard.Cond, "==")
	name, qualified := strings.CutPrefix(strings.ToLower(strings.TrimSpace(name)), `$\`)
	last := strings.LastIndexByte(name, '\\')
	if !qualified || last <= 0 || len(frameswap.Tokenize(name)) != 1 {
		return nil
	}
	if _, err := strconv.Atoi(strings.TrimSpace(value)); err != nil {
		return nil
	}
	for _, source := range file.mod.files {
		if source.WritesQualified(name[:last], name[last+1:]) {
			return nil
		}
	}
	return guard
}

func (file *iniFile) guardedSkip(section *frameswap.Section) bool {
	guard := file.overrideGuard(section)
	if guard == nil || !file.bindingFlow().activeDraws[section].alwaysSkips() {
		return false
	}
	for source, other := range file.mod.matchingOverrides(file, section) {
		branch := source.overrideGuard(other)
		if branch == nil || !strings.EqualFold(guard.Cond, branch.Cond) {
			return false
		}
	}
	return true
}

func (t *track) overridePeers(skinning bool) map[*frameswap.Section]overrideBindings {
	peers := make(map[*frameswap.Section]overrideBindings)

	indexSide := make(map[*frameswap.Section][]*frameswap.Section)
	vertexSide := make(map[*frameswap.Section][]*frameswap.Section)
	for _, file := range t.mod.files {
		for v := range file.callGraph().hashed {
			if i := file.drawLink(v); i != nil {
				for section := range t.mod.drawLinkSide(file, i) {
					indexSide[v] = append(indexSide[v], section)
					vertexSide[section] = append(vertexSide[section], v)
				}
			}
		}
	}

	for _, source := range t.mod.files {
		calls := source.callGraph()
		flow := source.bindingFlow()
		for section := range calls.hashed {
			end := flow.gameDrawBindings(section)
			pos := source == t.file && slices.ContainsFunc(end.names(posSlot), t.position.member)
			ib := source == t.file && slices.ContainsFunc(end.names(ibSlot), t.ownsIndex)
			skinned := source == t.file && skinning && t.componentHook(section, "ib")
			_, limited := calls.firstIndex[section]
			complete := strings.HasPrefix(strings.ToLower(section.Name), "textureoverride") &&
				matchesWholeHash(source, section)
			skip := complete && end.alwaysSkips()
			guarded := complete && !limited && (skinned || pos) && !skip && source.guardedSkip(section)
			if skinned || guarded {
				peer := peers[section]
				peer.skinned = peer.skinned || skinned
				peer.skipped = peer.skipped || guarded
				peers[section] = peer
			}
			var preAttrs, postAttrs attributeSlots
			for state := range end {
				preAttrs.merge(t.attributeSlots(source, state, attributeSlots{}))
			}
			for state := range flow.postDraws[section] {
				postAttrs.merge(t.attributeSlots(source, state, attributeSlots{}))
			}
			if !pos && !ib && !skinned && !skip && preAttrs == (attributeSlots{}) && postAttrs == (attributeSlots{}) {
				continue
			}
			for file, other := range t.mod.matchingOverrides(source, section) {
				peer := peers[other]
				peer.game.merge(preAttrs)
				peer.post.merge(preAttrs)
				if calls.priority[section] <= file.callGraph().priority[other] {
					peer.before.merge(preAttrs)
					peer.post.merge(postAttrs)
				}
				peer.position = peer.position || pos
				peer.index = peer.index || ib
				peer.skinned = peer.skinned || skinned
				_, otherLimited := file.callGraph().firstIndex[other]
				if (skip || guarded) && (!limited || otherLimited) &&
					strings.HasPrefix(strings.ToLower(other.Name), "textureoverride") {
					peer.skipped = true
				}
				peers[other] = peer
			}

			// The index-buffer side draws with what the vertex-buffer side binds, as the GIMI object template expects.
			for _, other := range indexSide[section] {
				peer := peers[other]
				peer.position = peer.position || pos
				peer.index = peer.index || ib
				peer.before.merge(preAttrs)
				peer.game.merge(preAttrs)
				peer.post.merge(preAttrs)
				peer.post.merge(postAttrs)
				peer.skipped = peer.skipped || skip
				peers[other] = peer
			}
			for _, other := range vertexSide[section] {
				peer := peers[other]
				peer.skipped = peer.skipped || skip && !limited
				peer.game.merge(preAttrs)
				peer.post.merge(preAttrs)
				peers[other] = peer
			}
		}
	}
	return peers
}

func (t *track) componentHook(section *frameswap.Section, kind string) bool {
	if section == nil {
		return false
	}
	name := strings.TrimRight(strings.ToLower(section.Name), "0123456789")
	return name == "textureoverride"+t.comp+kind
}

func (t *track) skinningDraw(state bindingState) bool {
	if t.file.callGraph().hashed[state.root] == "" {
		return false
	}
	slot := blendSlot
	if t.importer == "GIMI" {
		if !state.skip || !t.componentHook(state.root, "blend") || state.buffers[posSlot] != unbound(state.root) {
			return false
		}
		slot = uvSlot
	} else if t.importer == "ZZMI" && !state.skip || !t.position.member(state.buffers[posSlot]) ||
		!t.componentHook(state.root, "blend") && !t.componentHook(state.root, "position") {
		return false
	}
	blend := strings.ToLower(state.buffers[slot])
	if !strings.HasPrefix(blend, "resource"+t.comp+"blend") {
		return false
	}
	return slices.ContainsFunc(t.attrs, func(p *part) bool { return p.member(blend) })
}

func (t *track) hasSkinningPass(home map[*frameswap.Section]bool, whole map[int]bool) bool {
	switch t.importer {
	case "SRMI":
		for section := range home {
			if t.file.callGraph().hashed[section] != "" &&
				(t.componentHook(section, "blend") || t.componentHook(section, "position")) {
				return true
			}
		}
	case "ZZMI", "GIMI":
		// Both importers draw the skinned result through a separate IB override.
		// Require a full position and blend draw for every frame.
		flow := t.file.bindingFlow()
		if t.importer == "GIMI" {
			prefix := "textureoverride" + t.comp
			position := flow.calls.byName[prefix+"position"]
			blend := flow.calls.byName[prefix+"blend"]
			if !home[position] || !home[blend] || !flow.activeDraws[blend].alwaysSkips() {
				return false
			}
			for state := range flow.activeDraws[position] {
				if !t.position.member(state.buffers[posSlot]) || state.buffers[ibSlot] != unbound(position) {
					return false
				}
			}
		}
		frames := make(map[int]bool)
		for section := range home {
			flow.visitSection(section, func(s *frameswap.Statement, bound bindings) {
				if !whole[s.Line] || unstagedKey(s.Key()) != "draw" {
					return
				}
				start, count, ok := vertexRange("draw", s.Value(), t.unify.count)
				if !ok || start != 0 {
					return
				}
				for state := range bound {
					frame := state.frame(t.clock)
					if frame >= 0 && frame < len(t.counts) && count == t.counts[frame] && t.skinningDraw(state) {
						frames[frame] = true
					}
				}
			})
		}
		return len(frames) == len(t.counts)
	}
	return false
}

func (t *track) partialDraw(countLines []int) (file *iniFile, line int, countSensitive bool) {
	whole := make(map[int]bool, len(countLines))
	for _, line := range countLines {
		whole[line] = true
	}
	for _, g := range t.position.groups {
		for _, s := range g.Slots {
			key := unstagedKey(s.Key)
			if s.Kind == frameswap.SlotLiteral && (key == "draw" || key == "drawinstanced") &&
				literalTrack(g, s, t.file.families) == t.position {
				for _, b := range g.Branches {
					whole[b.Lines[s.Position].Line] = true
				}
			}
		}
	}
	home := callerScope(t.file, t.position.groups)
	sizes := t.frameSizes()
	scope := withCallees(t.file, home)
	skinning := t.hasSkinningPass(home, whole)
	peers := t.overridePeers(skinning)
	shaders := make(map[*frameswap.Section]bool)
	for _, section := range t.file.Sections {
		if strings.HasPrefix(strings.ToLower(section.Name), "customshader") {
			shaders[section] = true
		}
	}
	shaders = withCallees(t.file, shaders)
	for _, file := range t.mod.files {
		local := file == t.file
		flow := file.bindingFlow()
		for _, section := range file.Sections {
			partial := -1
			attributes := func(state bindingState, game bool) attributeSlots {
				peer := peers[state.root]
				inherited := peer.before
				if state.afterGameDraw {
					inherited = peer.post
				} else if game {
					inherited = peer.game
				}
				return t.attributeSlots(file, state, inherited)
			}
			skinMismatch := func(state bindingState, attrs attributeSlots) bool {
				skin := state.buffers[skinSlot]
				own := local && t.position.member(skin)
				const blend = uint64(1) << skinBlendSlot
				return own && attrs.unmapped&blend != 0 || !own && attrs.remapped&blend != 0
			}
			indexedUsage := func(state bindingState) (ownPos, ownIB, usesPos, usesIB bool) {
				pos, ib := state.buffers[posSlot], state.buffers[ibSlot]
				peer := peers[state.root]
				ownPos, ownIB = local && t.position.member(pos), local && t.ownsIndex(ib)
				usesPos = ownPos || strings.HasPrefix(pos, unboundPrefix) && peer.position
				usesIB = ownIB || strings.HasPrefix(ib, unboundPrefix) && peer.index
				return ownPos, ownIB, usesPos, usesIB
			}
			indexed := func(state bindingState, zero, game bool) bool {
				ownPos, ownIB, usesPos, usesIB := indexedUsage(state)
				gamePos := strings.HasPrefix(state.buffers[posSlot], unboundPrefix)
				gameIB := strings.HasPrefix(state.buffers[ibSlot], unboundPrefix)
				peer := peers[state.root]
				attrs := attributes(state, game)
				if game && skinning && t.importer == "GIMI" && ownPos && gameIB && !usesIB &&
					t.componentHook(state.root, "position") && attrs == (attributeSlots{}) {
					return false
				}
				if (usesPos || usesIB) && attrs.unmapped>>uvSlot != 0 ||
					!usesPos && (!gamePos || !peer.skinned) && attrs.remapped>>uvSlot != 0 {
					return true
				}
				if !ownIB && (ownPos || usesPos && !gameIB) {
					return true
				}
				matchingPosition := ownPos || gamePos && (peer.skinned || !ownIB && peer.position)
				if usesIB && !matchingPosition {
					return true
				}
				return !zero && (usesIB || usesPos)
			}
			flow.visitSection(section, func(s *frameswap.Statement, bound bindings) {
				if partial >= 0 {
					return
				}
				key := unstagedKey(s.Key())
				switch key {
				case `$\srmi\vertex_count`, `$\srmi\vertcount`:
					for state := range bound {
						if skinMismatch(state, attributes(state, false)) {
							partial = s.Line
							return
						}
						countSensitive = countSensitive || local && t.position.member(state.buffers[skinSlot])
					}
				case "run":
					if flow.calls.callee(s) == nil && file.externalEffects(s.Value()).draws {
						for state := range bound {
							if indexed(state, false, false) || skinMismatch(state, attributes(state, false)) {
								partial = s.Line
								return
							}
						}
					}
				case "drawindexed", "drawindexedinstanced", "drawindexedinstancedindirect":
					zero := zeroBaseVertex(key, s.Value())
					for state := range bound {
						if indexed(state, zero, false) ||
							!zero && scope[section] &&
								ownerOf(
									t.file,
									t.position.paths,
									sizes,
									home,
									[]string{state.buffers[posSlot]},
								) != ownerOther {
							partial = s.Line
							return
						}
						_, _, usesPos, usesIB := indexedUsage(state)
						countSensitive = countSensitive || zero && usesPos && !usesIB
					}
				case "draw", "drawinstanced", "drawinstancedindirect", "drawauto":
					start, count, ok := vertexRange(key, s.Value(), t.unify.count)
					resized := local && whole[s.Line] && count != t.unify.count
					for state := range bound {
						pos := state.buffers[posSlot]
						inherited := strings.HasPrefix(pos, unboundPrefix) && peers[state.root].position
						attrs := attributes(state, false)
						ownPos := local && t.position.member(pos)
						if attrs.remapped>>uvSlot != 0 && !inherited && !ownPos {
							partial = s.Line
							return
						}
						countSensitive = countSensitive || ownPos || inherited
						if !inherited &&
							(!scope[section] || ownerOf(t.file, t.position.paths, sizes, home, []string{pos}) == ownerOther) {
							continue
						}
						if attrs.unmapped>>uvSlot != 0 {
							partial = s.Line
							return
						}
						if ok && !resized && t.unify.preservesRange(start, count, state.frame(t.clock)) {
							continue
						}
						if local && whole[s.Line] && ok && start == 0 && key == "draw" && !shaders[section] &&
							skinning && t.skinningDraw(state) {
							continue
						}
						partial = s.Line
						return
					}
				}
			})
			if partial >= 0 {
				return file, partial, countSensitive
			}
			if file.callGraph().hashed[section] == "" {
				continue
			}
			for end := range flow.gameDrawBindings(section) {
				if skinMismatch(end, attributes(end, true)) ||
					!end.skip && !peers[section].skipped && indexed(end, false, true) {
					return file, section.Header, countSensitive
				}
				if local && t.componentHook(section, "texcoord") && t.unmappedAttribute(file, end.buffers[uvSlot]) {
					return file, section.Header, countSensitive
				}
			}
		}
	}
	return nil, -1, countSensitive
}

func (t *track) unmappedAttribute(file *iniFile, name string) bool {
	if name == "null" || strings.HasPrefix(name, unboundPrefix) {
		return false
	}
	return file != t.file || !slices.ContainsFunc(t.attrs, func(p *part) bool { return p.member(name) })
}

func zeroBaseVertex(key, value string) bool {
	args := strings.Split(value, ",")
	var base string
	switch {
	case key == "drawindexed" && strings.EqualFold(strings.TrimSpace(value), "auto"):
		return true
	case key == "drawindexed" && len(args) == 3:
		base = args[2]
	case key == "drawindexedinstanced" && len(args) == 5:
		base = args[3]
	default:
		return false
	}
	n, err := strconv.Atoi(strings.TrimSpace(base))
	return err == nil && n == 0
}

func vertexRange(key, value string, limit int) (start, count int, valid bool) {
	args := strings.Split(value, ",")
	var startArg string
	switch {
	case key == "draw" && len(args) == 2:
		startArg = args[1]
	case key == "drawinstanced" && len(args) == 4:
		startArg = args[2]
	default:
		return 0, 0, false
	}
	start, err := strconv.Atoi(strings.TrimSpace(startArg))
	if err != nil || start < 0 || start > limit {
		return 0, 0, false
	}
	count, err = strconv.Atoi(strings.TrimSpace(args[0]))
	if err != nil || count < 0 || count > limit-start {
		return 0, 0, false
	}
	return start, count, true
}

func (u *unified) preservesRange(start, count, frame int) bool {
	frames := u.frameIdx
	if frame >= 0 && frame < len(frames) {
		frames = frames[frame : frame+1]
	}
	for _, indices := range frames {
		for v := start; v < start+count; v++ {
			if indices[v] != uint32(v) {
				return false
			}
		}
	}
	return true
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

// Each state keeps the resources selected along one control-flow path together.
type bindingState struct {
	buffers       [slotCount]string
	frames        *frameChoice
	root          *frameswap.Section
	skip          bool
	aborted       bool
	afterGameDraw bool
}

type frameChoice struct {
	clock *frameswap.Clock
	frame int
	prior *frameChoice
}

type bindings map[bindingState]struct{}

// unboundPrefix, followed by the line of a section's header, stands for
// what a key holds when the game itself runs the section: its own binding
// for the draw that matched the section.
const unboundPrefix = "\x00unbound\x00"

func unbound(section *frameswap.Section) string { return unboundPrefix + strconv.Itoa(section.Header) }

func uniformState(value string) bindingState {
	var state bindingState
	for slot := range state.buffers {
		state.buffers[slot] = value
	}
	return state
}

func (b bindings) names(slot int) []string {
	seen := make(map[string]bool)
	var names []string
	for state := range b {
		name := state.buffers[slot]
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

func unstagedKey(key string) string {
	return strings.TrimPrefix(strings.TrimPrefix(key, "pre "), "post ")
}

type callInput struct {
	section *frameswap.Section
	state   bindingState
	post    bool
}

// flow follows bindings through the statements of one INI: into the
// sections run = statements run, and from the statements that run a section
// into it.
type flow struct {
	file        *iniFile
	calls       *callGraph
	observed    map[int]bindings
	gameDraws   map[*frameswap.Section]bindings
	activeDraws map[*frameswap.Section]bindings
	postDraws   map[*frameswap.Section]bindings
	outputs     map[callInput]bindings
	active      map[*frameswap.Section]bool
	groups      map[int]*frameswap.Group
	choices     map[frameChoice]*frameChoice
	tracked     map[*frameswap.Clock]bool
}

func newFlow(file *iniFile) *flow {
	f := &flow{
		file:    file,
		calls:   file.callGraph(),
		outputs: make(map[callInput]bindings),
		active:  make(map[*frameswap.Section]bool),
		groups:  make(map[int]*frameswap.Group),
		choices: make(map[frameChoice]*frameChoice),
		tracked: make(map[*frameswap.Clock]bool),
	}
	for _, g := range file.Groups {
		if g.Reason == "" && slices.ContainsFunc(g.Branches[0].Lines, func(line frameswap.FlatLine) bool {
			key := unstagedKey(line.Key)
			_, binds := bindingKeys[key]
			return binds || literalKeys[key] || strings.HasPrefix(key, "draw") || key == "run" || key == "handling" ||
				file.Clocks[strings.TrimPrefix(key, "$")] != nil
		}) {
			f.groups[g.First] = g
			f.tracked[g.Clock] = true
		}
	}
	return f
}

func (f *flow) evaluate() {
	if f.observed != nil {
		return
	}
	f.observed = make(map[int]bindings)
	f.gameDraws = make(map[*frameswap.Section]bindings)
	f.activeDraws = make(map[*frameswap.Section]bindings)
	f.postDraws = make(map[*frameswap.Section]bindings)
	for _, section := range f.file.Sections {
		if len(f.calls.callers[section]) > 0 && f.calls.hashed[section] == "" {
			continue
		}
		state := uniformState(unbound(section))
		state.root = section
		active := *section
		var guard *frameswap.Branch
		if f.calls.hashed[section] != "" {
			guard = f.file.overrideGuard(section)
			if guard != nil {
				active.Body = guard.Body
			}
		}
		pre := f.phase(&active, bindings{state: {}}, false)
		f.activeDraws[section] = pre
		if guard != nil {
			pre = maps.Clone(pre)
			pre[state] = struct{}{}
		}
		f.gameDraws[section] = pre

		// The game's post notification starts a new command-list invocation.
		post := make(bindings, len(pre))
		for state := range pre {
			state.aborted = false
			state.afterGameDraw = true
			post[state] = struct{}{}
		}
		f.postDraws[section] = f.phase(section, post, true)
	}
}

func (f *flow) gameDrawBindings(section *frameswap.Section) bindings {
	f.evaluate()
	return f.gameDraws[section]
}

func (f *flow) visitSection(section *frameswap.Section, visit func(*frameswap.Statement, bindings)) {
	f.evaluate()
	eachStatement(f.file, section, func(s *frameswap.Statement) {
		if seen := f.observed[s.Line]; len(seen) > 0 {
			visit(s, seen)
		}
	})
}

func (f *flow) phase(section *frameswap.Section, bound bindings, post bool) bindings {
	stopped := make(bindings)
	step := func(s *frameswap.Statement, before bindings) bindings {
		key := s.Key()
		implicitRun := key == "run" && !strings.HasPrefix(strings.ToLower(s.Value()), "customshader")
		if !implicitRun && post != strings.HasPrefix(key, "post ") {
			return before
		}
		if len(before) == 0 {
			return before
		}
		if f.observed[s.Line] == nil {
			f.observed[s.Line] = make(bindings)
		}
		maps.Copy(f.observed[s.Line], before)
		after := f.step(s, before, section.Body == nil, post)
		for state := range after {
			if state.aborted {
				stopped[state] = struct{}{}
				delete(after, state)
			}
		}
		return after
	}
	if section.Body == nil {
		eachStatement(f.file, section, func(s *frameswap.Statement) { bound = step(s, bound) })
	} else {
		bound = f.visitBlock(section.Body, bound, step)
	}
	if len(stopped) > 0 {
		bound = maps.Clone(bound)
		maps.Copy(bound, stopped)
	}
	return bound
}

func (f *flow) call(callee *frameswap.Section, bound bindings, post bool) bindings {
	result := make(bindings)
	for state := range bound {
		if state.aborted {
			result[state] = struct{}{}
			continue
		}
		input := callInput{section: callee, state: state, post: post}
		end, ok := f.outputs[input]
		if !ok {
			end = f.phase(callee, bindings{state: {}}, post)
			f.outputs[input] = end
		}
		maps.Copy(result, end)
	}
	return result
}

func (f *flow) step(s *frameswap.Statement, bound bindings, accumulate, post bool) bindings {
	var result bindings
	if slot, ok := bindingKeys[unstagedKey(s.Key())]; ok {
		name := "?"
		if strings.EqualFold(strings.TrimSpace(s.Value()), "null") {
			name = "null"
		}
		for _, tok := range frameswap.Tokenize(s.Value()) {
			if frameswap.IsResourceToken(tok.Text) {
				name = tok.Text
			}
		}
		result = make(bindings, len(bound))
		for state := range bound {
			state.buffers[slot] = name
			result[state] = struct{}{}
		}
	} else if unstagedKey(s.Key()) == "handling" {
		result = make(bindings, len(bound))
		for state := range bound {
			switch strings.ToLower(s.Value()) {
			case "skip":
				state.skip = true
			case "abort":
				state.aborted = true
			}
			result[state] = struct{}{}
		}
	} else if callee := f.calls.callee(s); callee != nil {
		if f.active[callee] {
			return bindings{uniformState("?"): {}}
		}
		f.active[callee] = true
		custom := strings.HasPrefix(strings.ToLower(callee.Name), "customshader")
		if custom || s.Key() != "run" {
			result = f.call(callee, bound, false)
			result = f.call(callee, result, true)
		} else {
			result = f.call(callee, bound, post)
		}
		delete(f.active, callee)
		accumulate = accumulate || custom
	} else if unstagedKey(s.Key()) == "run" {
		effects := f.file.externalEffects(s.Value())
		if effects.writes == 0 && !effects.aborts {
			return bound
		}
		result = make(bindings, len(bound))
		for state := range bound {
			for slot := range state.buffers {
				if effects.writes&(1<<slot) != 0 {
					state.buffers[slot] = "?"
				}
			}
			result[state] = struct{}{}
			if effects.aborts {
				state.aborted = true
				result[state] = struct{}{}
			}
		}
		accumulate = true
	} else if f.file.Clocks[strings.TrimPrefix(unstagedKey(s.Key()), "$")] != nil {
		result = make(bindings, len(bound))
		for state := range bound {
			state.frames = nil
			result[state] = struct{}{}
		}
	} else {
		return bound
	}
	if accumulate {
		maps.Copy(result, bound)
	}
	return result
}

func (state bindingState) frame(clock *frameswap.Clock) int {
	for choice := state.frames; choice != nil; choice = choice.prior {
		if choice.clock == clock {
			return choice.frame
		}
	}
	return -1
}

func (f *flow) withFrame(state bindingState, clock *frameswap.Clock, frame int) bindingState {
	choice := frameChoice{clock: clock, frame: frame, prior: state.frames}
	if f.choices[choice] == nil {
		f.choices[choice] = &choice
	}
	state.frames = f.choices[choice]
	return state
}

func (f *flow) branchPaths(cond string, bound bindings) (selected, remaining bindings) {
	clock, value, ok := frameswap.FrameCondition(cond, f.file.Clocks)
	if !ok || !f.tracked[clock] {
		return bound, bound
	}
	frame := value - clock.Start
	selected, remaining = make(bindings), make(bindings)
	for state := range bound {
		known := state.frame(clock)
		if frame < 0 || frame >= clock.Frames {
			if clock.MayStartOutsideRange && (known < 0 || known == clock.Frames) {
				selected[state] = struct{}{}
			}
			remaining[state] = struct{}{}
			continue
		}
		if known == frame {
			selected[state] = struct{}{}
			continue
		}
		if known >= 0 {
			remaining[state] = struct{}{}
			continue
		}
		selected[f.withFrame(state, clock, frame)] = struct{}{}
		count := clock.Frames
		if clock.MayStartOutsideRange {
			count++
		}
		for other := range count {
			if other != frame {
				remaining[f.withFrame(state, clock, other)] = struct{}{}
			}
		}
	}
	return selected, remaining
}

// splitFrames partitions the incoming paths by a validated frame selection. Separate command
// lists reading the same clock see the same frame until the clock is assigned again.
func (f *flow) splitFrames(bound bindings, g *frameswap.Group) []bindings {
	count := len(g.Branches)
	if g.Clock.MayStartOutsideRange {
		count++
	}
	frames := make([]bindings, count)
	for i := range frames {
		frames[i] = make(bindings)
	}
	for state := range bound {
		if known := state.frame(g.Clock); known >= 0 {
			frames[known][state] = struct{}{}
			continue
		}
		for frame, paths := range frames {
			paths[f.withFrame(state, g.Clock, frame)] = struct{}{}
		}
	}
	return frames
}

func (f *flow) visitBlock(
	body []*frameswap.Statement,
	bound bindings,
	step func(*frameswap.Statement, bindings) bindings,
) bindings {
	for i := 0; i < len(body); i++ {
		s := body[i]
		if g := f.groups[s.Line]; g != nil {
			frames := f.splitFrames(bound, g)
			byLine := make(map[int]bindings, len(frames))
			for j, branch := range g.Branches {
				byLine[branch.BodyStart-1] = frames[j]
			}
			after := make(bindings)
			if len(frames) > len(g.Branches) {
				maps.Copy(after, frames[len(g.Branches)])
			}
			for {
				for _, branch := range body[i].Branches {
					if paths := byLine[branch.Line]; len(paths) > 0 {
						maps.Copy(after, f.visitBlock(branch.Body, paths, step))
					}
				}
				if body[i].End == g.Last {
					break
				}
				i++
			}
			bound = after
			continue
		}
		if s.Kind == frameswap.StatementPlain {
			bound = step(s, bound)
			continue
		}
		after := make(bindings)
		remaining := bound
		for _, branch := range s.Branches {
			selected := remaining
			if branch.IsElse {
				remaining = nil
			} else {
				selected, remaining = f.branchPaths(branch.Cond, remaining)
			}
			if len(selected) > 0 {
				maps.Copy(after, f.visitBlock(branch.Body, selected, step))
			}
		}
		maps.Copy(after, remaining)
		bound = after
	}
	return bound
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
