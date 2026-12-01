package frameinterp

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
)

const (
	markerBegin = "; nahida-frame-interp begin"
	markerEnd   = "; nahida-frame-interp end"
)

// editor collects line edits of one INI and applies them in one pass.
type editor struct {
	text    *lineText
	eol     string
	replace map[int][]string
	drop    map[int]bool
	before  map[int][]string
	after   map[int][]string
	tail    []string
	err     error
}

func newEditor(text *lineText) *editor {
	return &editor{
		text: text, eol: text.eol(), replace: map[int][]string{}, drop: map[int]bool{},
		before: map[int][]string{}, after: map[int][]string{},
	}
}

func (e *editor) line(text string) string { return text + e.eol }

func (e *editor) setLine(index int, lines ...string) {
	if _, ok := e.replace[index]; ok || e.drop[index] {
		e.err = fmt.Errorf("line %d edited twice", index+1)
		return
	}
	e.replace[index] = lines
}

func (e *editor) dropLines(first, last int) {
	for index := first; index <= last; index++ {
		if _, ok := e.replace[index]; ok || e.drop[index] {
			e.err = fmt.Errorf("line %d edited twice", index+1)
			return
		}
		e.drop[index] = true
	}
}

func (e *editor) apply() ([]byte, error) {
	if e.err != nil {
		return nil, e.err
	}
	out := make([]string, 0, len(e.text.lines)+len(e.tail))
	for index, line := range e.text.lines {
		out = append(out, e.before[index]...)
		switch {
		case e.drop[index]:
		case e.replace[index] != nil:
			out = append(out, e.replace[index]...)
		default:
			out = append(out, line)
		}
		out = append(out, e.after[index]...)
	}
	if len(e.tail) > 0 {
		if len(out) > 0 && statementText(out[len(out)-1]) != "" {
			out = append(out, e.line(""))
		}
		out = append(out, e.tail...)
	}
	result := &lineText{bom: e.text.bom, lines: out, terminal: e.text.terminal || len(e.tail) > 0}
	return result.bytes(), nil
}

// rewriteLine replaces tokens of a raw line by index.
func rewriteLine(raw string, tokens []token, replacements map[int]string) string {
	indices := make([]int, 0, len(replacements))
	for index := range replacements {
		indices = append(indices, index)
	}
	slices.Sort(indices)
	var out strings.Builder
	last := 0
	for _, index := range indices {
		tok := tokens[index]
		out.WriteString(raw[last:tok.start])
		out.WriteString(replacements[index])
		last = tok.end
	}
	out.WriteString(raw[last:])
	return out.String()
}

// names of what the converter adds for a track.
func (t *track) resourceName(suffix string) string { return "ResourceNhdFI_" + t.id + "_" + suffix }
func (t *track) shaderName() string                { return "CustomShaderNhdFI_" + t.id }
func (t *track) renderCommand() string             { return "CommandListNhdFI_Render_" + t.id }
func (t *track) activeVar() string                 { return "$nhd_fi_active_" + strings.ToLower(t.id) }
func phaseVar(c *clock) string                     { return "$nhd_fi_phase_" + c.variable }

const (
	savedVar     = "$nhd_fi_saved"
	doneVar      = "$nhd_fi_done"
	applyCommand = "CommandListNhdFI_Apply"
)

// outputPath is a file the converter writes next to the track's INI, as
// the INI names it and relative to the mod root.
func (t *track) outputPath(name string) (string, string) {
	inINI := outputDir + "/" + name
	return inINI, path.Join(path.Dir(t.file.rel), inINI)
}

func (p *part) outputName(t *track) string {
	name := nonAlphaNumRE.ReplaceAllString(strings.TrimPrefix(strings.ToLower(p.name), "resource"), "")
	ext := ".buf"
	if indexSize(p.format) > 0 && p.stride == indexSize(p.format) {
		ext = ".ib"
	}
	return t.id + "_" + name + ext
}

// emission is the rewrite of one INI and the resources it drops.
type emission struct {
	file   *iniFile
	tracks []*track
	ed     *editor
	// deleted holds the keys of the resource sections removed, and
	// rewritten the new filename of each resource the converter refills.
	deleted   map[string]bool
	rewritten map[string]string
	// counted holds the shared vertex count lines a group rewrite emitted or
	// dropped.
	counted map[int]bool
}

func emitFile(file *iniFile, tracks []*track) (*emission, error) {
	e := &emission{
		file: file, tracks: tracks, ed: newEditor(file.text),
		deleted: map[string]bool{}, rewritten: map[string]string{}, counted: map[int]bool{},
	}
	families := buildFamilies(file)
	for _, g := range file.groups {
		if g.reason == "" {
			e.rewriteGroup(g, families)
		}
	}
	for _, t := range tracks {
		for _, line := range t.countLines {
			if !e.counted[line] {
				e.ed.setLine(line, e.withCount(line, file.text.lines[line]))
			}
		}
	}
	e.resources()
	e.constants()
	e.present()
	e.generated()
	return e, e.ed.err
}

// trackOf returns the track whose position family, or one of whose
// per-frame parts, holds the resource slot s of g.
func (e *emission) trackOf(g *group, s *slot) (*track, *part) {
	for _, t := range e.tracks {
		if t.position.member(s.values[0]) && slices.Contains(t.position.groups, g) {
			return t, nil
		}
		for _, p := range append(slices.Clone(t.indices), t.attrs...) {
			if p.family != nil && p.family.member(s.values[0]) && slices.Contains(p.family.groups, g) {
				return t, p
			}
		}
	}
	return nil, nil
}

// rewriteGroup points the group's slots of converted tracks at what the
// converter adds, and collapses the group to one branch when nothing else
// differs between frames.
func (e *emission) rewriteGroup(g *group, families []*family) {
	targets := make(map[*slot][]string)
	touched := false
	for _, s := range g.slots {
		values := slices.Clone(s.values)
		switch s.kind {
		case slotResource:
			t, p := e.trackOf(g, s)
			switch {
			case t == nil:
			case p == nil:
				touched = true
				for b, name := range s.values {
					values[b] = t.positionOutput(s.key, name)
				}
			default:
				touched = true
				for b := range values {
					values[b] = s.values[0]
				}
			}
		case slotLiteral:
			f := literalTrack(g, s, families)
			for _, t := range e.tracks {
				if f != nil && t.position.member(f.variants[0][0]) {
					touched = true
					for b := range values {
						values[b] = strconv.Itoa(t.unify.count)
					}
				}
			}
		}
		targets[s] = values
	}
	if !touched {
		return
	}

	uniform := true
	for _, values := range targets {
		for _, v := range values {
			uniform = uniform && strings.EqualFold(v, values[0])
		}
	}
	lineFor := func(b int, position int) string {
		line := g.branches[b].lines[position]
		replacements := map[int]string{}
		for _, s := range g.slots {
			if s.position == position && !strings.EqualFold(targets[s][b], s.values[b]) {
				replacements[s.token] = targets[s][b]
			}
		}
		raw := e.file.text.lines[line.line]
		if len(replacements) == 0 {
			return raw
		}
		return rewriteLine(raw, line.tokens, replacements)
	}

	if uniform {
		branch := g.branches[0]
		byLine := make(map[int]int, len(branch.lines))
		for position, line := range branch.lines {
			byLine[line.line] = position
		}
		indent := lineIndent(e.file.text.lines[g.first])
		clock := "$" + g.clock.variable
		first, last := g.clock.start, g.clock.start+g.clock.frames-1
		condition := fmt.Sprintf("%sif (%s >= %d && %s <= %d && (%s // 1) == %s)",
			indent, clock, first, clock, last, clock, clock)
		lines := []string{e.ed.line(condition)}
		for index := branch.bodyStart; index < branch.bodyEnd; index++ {
			raw := e.file.text.lines[index]
			if position, ok := byLine[index]; ok {
				raw = lineFor(0, position)
			}
			lines = append(lines, e.withActivation(e.withCount(index, raw))...)
		}
		lines = append(lines, e.ed.line(indent+"endif"))
		e.ed.setLine(g.first, lines...)
		if g.last > g.first {
			e.ed.dropLines(g.first+1, g.last)
		}
		for index := g.first; index <= g.last; index++ {
			e.counted[index] = true
		}
		return
	}
	for b, branch := range g.branches {
		for position, line := range branch.lines {
			raw := e.withCount(line.line, lineFor(b, position))
			if raw == e.file.text.lines[line.line] {
				continue
			}
			e.ed.setLine(line.line, e.withActivation(raw)...)
		}
	}
}

// withCount raises a shared vertex count line of a track to its unified
// count.
func (e *emission) withCount(index int, raw string) string {
	for _, t := range e.tracks {
		if slices.Contains(t.countLines, index) {
			e.counted[index] = true
			return rewriteLine(raw, tokenize(raw), map[int]string{2: strconv.Itoa(t.unify.count)})
		}
	}
	return raw
}

// withActivation returns a rewritten line that binds a track's output with
// the line that has the track's shader run: a flag for the [Present] run, or
// the once-per-frame command list before an EFMI draw.
func (e *emission) withActivation(raw string) []string {
	for _, t := range e.tracks {
		if t.threads() == 0 {
			continue
		}
		for _, tok := range tokenize(raw) {
			name := tok.text
			if !strings.EqualFold(name, t.resourceName("Out")) && !strings.EqualFold(name, t.resourceName("OutCS")) {
				continue
			}
			indent := lineIndent(raw)
			if t.layout.kind == layoutEFMI {
				return []string{e.ed.line(indent + "run = " + applyCommand), raw}
			}
			return []string{raw, e.ed.line(indent + t.activeVar() + " = 1")}
		}
	}
	return []string{raw}
}

// resources removes the per-frame resources of converted tracks, points
// the resources that stay at the converted buffers, and raises the vertex
// limits the converted mesh needs.
func (e *emission) resources() {
	for _, t := range e.tracks {
		for _, name := range t.deletedNames() {
			e.deleted[resourceKey(name)] = true
		}
		for _, p := range append(slices.Clone(t.indices), t.attrs...) {
			if t.identity {
				continue
			}
			inINI, _ := t.outputPath(p.outputName(t))
			for _, r := range p.resources() {
				e.rewritten[r.key] = inINI
			}
		}
		for _, line := range t.overrides {
			raw := e.file.text.lines[line]
			value, _ := strconv.Atoi((&statement{kind: statementPlain, text: statementText(raw)}).value())
			e.ed.setLine(
				line,
				e.ed.line(lineIndent(raw)+"override_vertex_count = "+strconv.Itoa(max(value, t.unify.count))),
			)
		}
	}
	for key := range e.deleted {
		delete(e.rewritten, key)
		r := e.file.resources[key]
		if r == nil {
			continue
		}
		last := r.section.header
		for index := r.section.header + 1; index < r.section.end; index++ {
			if statementText(e.file.text.lines[index]) != "" {
				last = index
			}
		}
		e.ed.dropLines(r.section.header, last)
	}
	for key, filename := range e.rewritten {
		r := e.file.resources[key]
		raw := e.file.text.lines[r.filenameLine]
		e.ed.setLine(r.filenameLine, e.ed.line(lineIndent(raw)+"filename = "+filename))
	}
}

func (e *emission) clocks() []*clock {
	var out []*clock
	for _, t := range e.tracks {
		if !slices.Contains(out, t.clock) {
			out = append(out, t.clock)
		}
	}
	return out
}

func (e *emission) constants() {
	decls := []string{e.ed.line(markerBegin)}
	for _, c := range e.clocks() {
		decls = append(decls, e.ed.line("global "+phaseVar(c)+" = 0"))
	}
	decls = append(decls, e.ed.line("global "+savedVar+" = 0"))
	efmi := false
	for _, t := range e.tracks {
		if t.layout.kind == layoutEFMI {
			efmi = true
		} else if t.threads() > 0 {
			decls = append(decls, e.ed.line("global "+t.activeVar()+" = 0"))
		}
	}
	if efmi {
		decls = append(decls, e.ed.line("global "+doneVar+" = 0"))
	}
	decls = append(decls, e.ed.line(markerEnd))
	for _, section := range e.file.sections {
		if strings.EqualFold(section.name, "Constants") {
			e.ed.after[section.header] = append(e.ed.after[section.header], decls...)
			return
		}
	}
	first := e.file.sections[0].header
	block := append([]string{e.ed.line("[Constants]")}, decls...)
	e.ed.before[first] = append(e.ed.before[first], append(block, e.ed.line(""))...)
}

// present adds each clock's phase next to the clock, so it runs under the
// same conditions, and at the end of [Present] the shaders of the tracks
// drawn this frame.
func (e *emission) present() {
	for _, c := range e.clocks() {
		raw := e.file.text.lines[c.line]
		prefix := ""
		if c.post {
			prefix = "post "
		}
		e.ed.after[c.line] = append(e.ed.after[c.line],
			e.ed.line(lineIndent(raw)+prefix+phaseVar(c)+" = "+c.phaseExpr()))
	}
	section := e.presentSection()
	last := section.header
	for index := section.header + 1; index < section.end; index++ {
		if statementText(e.file.text.lines[index]) != "" {
			last = index
		}
	}
	lines := []string{e.ed.line(markerBegin)}
	efmi := false
	for _, t := range e.tracks {
		if t.layout.kind == layoutEFMI {
			efmi = true
			continue
		}
		if t.threads() == 0 {
			continue
		}
		prefix := "pre "
		if t.clock.post {
			prefix = "post "
		}
		lines = append(lines,
			e.ed.line(prefix+"run = "+t.renderCommand()),
			e.ed.line("post "+t.activeVar()+" = 0"),
		)
	}
	if efmi {
		lines = append(lines, e.ed.line("post "+doneVar+" = 0"))
	}
	lines = append(lines, e.ed.line(markerEnd))
	e.ed.after[last] = append(e.ed.after[last], lines...)
}

func (e *emission) presentSection() *iniSection {
	line := e.tracks[0].clock.line
	for _, section := range e.file.sections {
		if line > section.header && line < section.end {
			return section
		}
	}
	return e.file.sections[0]
}

// generated appends the resources and shaders of every track.
func (e *emission) generated() {
	l := e.ed.line
	out := []string{l(markerBegin)}
	efmiTracks := []*track{}
	for _, t := range e.tracks {
		base, _ := t.outputPath(t.id + "_base.buf")
		frames, _ := t.outputPath(t.id + "_frames.buf")
		stride := strconv.Itoa(t.layout.stride)
		if t.layout.kind == layoutEFMI {
			efmiTracks = append(efmiTracks, t)
			index, _ := t.outputPath(t.id + "_index.buf")
			out = append(
				out,
				l(
					"["+t.resourceName("Base")+"]",
				),
				l("type = StructuredBuffer"),
				l("stride = 16"),
				l("filename = "+base),
				l("["+t.resourceName("Frames")+"]"),
				l("type = StructuredBuffer"),
				l("stride = 16"),
				l("filename = "+frames),
				l("["+t.resourceName("Index")+"]"),
				l("type = Buffer"),
				l("format = DXGI_FORMAT_R32_UINT"),
				l("filename = "+index),
				l("["+t.resourceName("Out")+"]"),
				l("type = RWBuffer"),
				l("format = "+efmiOutputFormat),
				l("array = "+strconv.Itoa(t.unify.count)),
				l("["+t.shaderName()+"]"),
				l("cs = ./"+outputDir+"/"+t.id+".hlsl"),
				l("cs-t50 = "+t.resourceName("Base")),
				l("cs-t51 = "+t.resourceName("Frames")),
				l("cs-t52 = "+t.resourceName("Index")),
				l("cs-u5 = "+t.resourceName("Out")),
				l("Dispatch = "+strconv.Itoa(t.dispatchGroups())+", 1, 1"),
				l("cs-u5 = null"),
				l("cs-t50 = null"),
				l("cs-t51 = null"),
				l("cs-t52 = null"),
				l(""),
			)
			continue
		}
		plain, structured := t.positionOutputs()
		if plain {
			out = append(out, l("["+t.resourceName("Out")+"]"), l("type = Buffer"), l("stride = "+stride),
				l("format = DXGI_FORMAT_UNKNOWN"), l("filename = "+base))
		}
		if structured {
			out = append(out, l("["+t.resourceName("OutCS")+"]"), l("type = StructuredBuffer"),
				l("stride = "+stride), l("format = DXGI_FORMAT_UNKNOWN"), l("filename = "+base))
		}
		if t.threads() == 0 {
			out = append(out, l(""))
			continue
		}
		work := t.resourceName("Work")
		mapFile, _ := t.outputPath(t.id + "_map.buf")
		out = append(out,
			l("["+t.resourceName("Base")+"]"), l("type = Buffer"), l("format = DXGI_FORMAT_R32_UINT"),
			l("filename = "+base),
			l("["+work+"]"), l("type = RWBuffer"), l("format = DXGI_FORMAT_R32_UINT"),
			l("array = "+strconv.Itoa(t.unify.count*t.layout.stride/4)),
			l("["+t.resourceName("Frames")+"]"), l("type = StructuredBuffer"), l("stride = "+stride),
			l("filename = "+frames),
			l("["+t.resourceName("Map")+"]"), l("type = Buffer"), l("format = DXGI_FORMAT_R32_UINT"),
			l("filename = "+mapFile),
			l("["+t.shaderName()+"]"), l("cs = ./"+outputDir+"/"+t.id+".hlsl"),
			l("cs-t50 = "+t.resourceName("Frames")), l("cs-t51 = "+t.resourceName("Map")),
			l(work+" = copy "+t.resourceName("Base")), l("cs-u5 = ref "+work),
			l("Dispatch = "+strconv.Itoa(t.dispatchGroups())+", 1, 1"),
			l("cs-u5 = null"), l("cs-t50 = null"), l("cs-t51 = null"),
		)
		if plain {
			out = append(out, l(t.resourceName("Out")+" = copy "+work))
		}
		if structured {
			out = append(out, l(t.resourceName("OutCS")+" = copy "+work))
		}

		param := "x" + strconv.Itoa(iniParam)
		out = append(out, l(""), l("["+t.renderCommand()+"]"), l("if "+t.activeVar()+" == 1"),
			l("\t"+savedVar+" = "+param), l("\t"+param+" = "+phaseVar(t.clock)),
			l("\trun = "+t.shaderName()), l("\t"+param+" = "+savedVar), l("endif"), l(""))
	}
	if len(efmiTracks) > 0 {
		out = append(out, l("["+applyCommand+"]"), l("if "+doneVar+" == 0"), l("\t"+doneVar+" = 1"),
			l("\t"+savedVar+" = x"+strconv.Itoa(iniParam)))
		for _, t := range efmiTracks {
			out = append(out, l("\tx"+strconv.Itoa(iniParam)+" = "+phaseVar(t.clock)), l("\trun = "+t.shaderName()))
		}
		out = append(out, l("\tx"+strconv.Itoa(iniParam)+" = "+savedVar), l("endif"), l(""))
	}
	out = append(out, l(markerEnd))
	e.ed.tail = append(e.ed.tail, out...)
}

// efmiOutputFormat is the view the EFMI output buffer's shader writes; a
// typed uint store keeps every bit of the packed normal.
const efmiOutputFormat = "DXGI_FORMAT_R32G32B32A32_UINT"

func (t *track) positionOutput(key, name string) string {
	if t.layout.kind == layoutRecords && key != "vb0" {
		if r := t.file.resources[resourceKey(name)]; r != nil && r.structured() {
			return t.resourceName("OutCS")
		}
	}
	return t.resourceName("Out")
}

func (t *track) positionOutputs() (plain, structured bool) {
	for _, g := range t.position.groups {
		for _, s := range g.slots {
			if s.kind != slotResource || !t.position.member(s.values[0]) {
				continue
			}
			for _, name := range s.values {
				if t.positionOutput(s.key, name) == t.resourceName("OutCS") {
					structured = true
				} else {
					plain = true
				}
			}
		}
	}
	return plain, structured
}
