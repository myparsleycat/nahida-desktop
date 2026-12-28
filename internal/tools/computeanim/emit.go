package computeanim

import (
	"fmt"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/tools/frameswap"
)

const (
	markerBegin = "; nahida-compute-anim begin"
	markerEnd   = "; nahida-compute-anim end"
)

// names of what the converter adds for a track.
func (t *track) resourceName(suffix string) string { return "ResourceNhdFI_" + t.id + "_" + suffix }
func (t *track) shaderName() string                { return "CustomShaderNhdFI_" + t.id }
func (t *track) renderCommand() string             { return "CommandListNhdFI_Render_" + t.id }
func (t *track) activeVar() string                 { return "$nhd_ca_active_" + strings.ToLower(t.id) }
func (t *track) readyVar() string                  { return "$nhd_ca_ready_" + strings.ToLower(t.id) }
func phaseVar(c *frameswap.Clock) string           { return "$nhd_ca_phase_" + c.Variable }

const (
	savedVar     = "$nhd_ca_saved"
	doneVar      = "$nhd_ca_done"
	applyCommand = "CommandListNhdFI_Apply"
)

// outputPath is a file the converter writes next to the track's INI, as
// the INI names it and relative to the mod root.
func (t *track) outputPath(name string) (string, string) {
	inINI := outputDir + "/" + name
	return inINI, path.Join(path.Dir(t.file.Rel), inINI)
}

func (t *track) assignPartNames() {
	used := map[string]bool{"base": true, "frames": true, "map": true, "index": true}
	for _, parts := range [][]*part{t.indices, t.attrs} {
		for _, p := range parts {
			stem := nonAlphaNumRE.ReplaceAllString(strings.TrimPrefix(strings.ToLower(p.name), "resource"), "")
			p.outputStem = stem
			for suffix := 2; used[p.outputStem]; suffix++ {
				p.outputStem = stem + "_" + strconv.Itoa(suffix)
			}
			used[p.outputStem] = true
		}
	}
}

func (p *part) outputName(t *track) string {
	ext := ".buf"
	if indexSize(p.format) > 0 && p.stride == indexSize(p.format) {
		ext = ".ib"
	}
	return t.id + "_" + p.outputStem + ext
}

func (p *part) attributeName(t *track, frame int) string {
	name := p.outputName(t)
	if p.attributeFrames == nil || p.attributeFrames[frame] == 0 {
		return name
	}
	return fmt.Sprintf("%s_frame%d.buf", strings.TrimSuffix(name, ".buf"), p.attributeFrames[frame])
}

// emission is the rewrite of one INI and the resources it drops.
type emission struct {
	file   *iniFile
	tracks []*track
	ed     *frameswap.Editor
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
		file: file, tracks: tracks, ed: frameswap.NewEditor(file.Text),
		deleted: map[string]bool{}, rewritten: map[string]string{}, counted: map[int]bool{},
	}
	for _, g := range file.Groups {
		if g.Reason == "" && g.Clock.Accumulator == nil {
			e.rewriteGroup(g)
		}
	}
	for _, t := range tracks {
		for _, line := range t.countLines {
			if !e.counted[line] {
				e.ed.SetLine(line, e.withCount(line, file.Text.Lines[line]))
			}
		}
	}
	e.resources()
	e.constants()
	e.present()
	e.generated()
	return e, e.ed.Err()
}

// trackOf returns the track whose position family, or one of whose
// per-frame parts, holds the resource slot s of g.
func (e *emission) trackOf(g *frameswap.Group, s *frameswap.Slot) (*track, *part) {
	for _, t := range e.tracks {
		if t.position.member(s.Values[0]) && slices.Contains(t.position.groups, g) {
			return t, nil
		}
		for _, p := range append(slices.Clone(t.indices), t.attrs...) {
			if p.family != nil && p.family.member(s.Values[0]) && slices.Contains(p.family.groups, g) {
				return t, p
			}
		}
	}
	return nil, nil
}

// rewriteGroup points the group's slots of converted tracks at what the
// converter adds, and collapses the group to one branch when nothing else
// differs between frames.
func (e *emission) rewriteGroup(g *frameswap.Group) {
	targets := make(map[*frameswap.Slot][]string)
	touched := false
	for _, s := range g.Slots {
		values := slices.Clone(s.Values)
		switch s.Kind {
		case frameswap.SlotResource:
			t, p := e.trackOf(g, s)
			switch {
			case t == nil:
			case p == nil:
				touched = true
				for b, name := range s.Values {
					values[b] = t.positionOutput(s.Key, name)
				}
			case p.attributeFrames == nil:
				touched = true
				for b := range values {
					values[b] = s.Values[0]
				}
			}
		case frameswap.SlotLiteral:
			f := literalTrack(g, s, e.file.families)
			for _, t := range e.tracks {
				if f == t.position {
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
		line := g.Branches[b].Lines[position]
		replacements := map[int]string{}
		for _, s := range g.Slots {
			if s.Position == position && !strings.EqualFold(targets[s][b], s.Values[b]) {
				replacements[s.Token] = targets[s][b]
			}
		}
		raw := e.file.Text.Lines[line.Line]
		if len(replacements) == 0 {
			return raw
		}
		return frameswap.RewriteLine(raw, line.Tokens, replacements)
	}

	if uniform {
		branch := g.Branches[0]
		byLine := make(map[int]int, len(branch.Lines))
		for position, line := range branch.Lines {
			byLine[line.Line] = position
		}
		indent := frameswap.LineIndent(e.file.Text.Lines[g.First])
		clock := "$" + g.Clock.Variable
		first, last := g.Clock.Start, g.Clock.Start+g.Clock.Frames-1
		condition := fmt.Sprintf("%sif (%s >= %d && %s <= %d && (%s // 1) == %s)",
			indent, clock, first, clock, last, clock, clock)
		lines := []string{e.ed.Line(condition)}
		for index := branch.BodyStart; index < branch.BodyEnd; index++ {
			raw := e.file.Text.Lines[index]
			if position, ok := byLine[index]; ok {
				raw = lineFor(0, position)
			}
			lines = append(lines, e.withActivation(e.withCount(index, raw))...)
		}
		lines = append(lines, e.ed.Line(indent+"endif"))
		e.ed.SetLine(g.First, lines...)
		if g.Last > g.First {
			e.ed.DropLines(g.First+1, g.Last)
		}
		for index := g.First; index <= g.Last; index++ {
			e.counted[index] = true
		}
		return
	}
	for b, branch := range g.Branches {
		for position, line := range branch.Lines {
			raw := e.withCount(line.Line, lineFor(b, position))
			if raw == e.file.Text.Lines[line.Line] {
				continue
			}
			e.ed.SetLine(line.Line, e.withActivation(raw)...)
		}
	}
}

// withCount raises a shared vertex count line of a track to its unified
// count.
func (e *emission) withCount(index int, raw string) string {
	for _, t := range e.tracks {
		if slices.Contains(t.countLines, index) {
			e.counted[index] = true
			key, _, _ := strings.Cut(frameswap.StatementText(raw), "=")
			_, operand := countOperand(strings.ToLower(strings.TrimSpace(key)))
			return frameswap.RewriteLine(
				raw,
				frameswap.Tokenize(raw),
				map[int]string{operand: strconv.Itoa(t.unify.count)},
			)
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
		for _, tok := range frameswap.Tokenize(raw) {
			name := tok.Text
			if !strings.EqualFold(name, t.resourceName("Out")) && !strings.EqualFold(name, t.resourceName("OutCS")) {
				continue
			}
			indent := frameswap.LineIndent(raw)
			if t.layout.kind == layoutEFMI {
				return []string{e.ed.Line(indent + "run = " + applyCommand), raw}
			}
			return []string{raw, e.ed.Line(indent + t.activeVar() + " = 1")}
		}
	}
	return []string{raw}
}

// resources removes the per-frame resources of converted tracks, points
// the resources that stay at the converted buffers, and raises the vertex
// limits the converted mesh needs.
func (e *emission) resources() {
	for _, t := range e.tracks {
		if len(t.motion) > 0 {
			e.motionBindings(t)
			continue
		}
		for _, name := range t.deletedNames() {
			e.deleted[frameswap.ResourceKey(name)] = true
		}
		for _, p := range append(slices.Clone(t.indices), t.attrs...) {
			if p.attributeFrames != nil && p.static != nil {
				e.bindSharedTexcoords(t, p)
			} else if p.attributeFrames != nil {
				for _, variant := range p.family.variants {
					for frame, name := range variant {
						inINI, _ := t.outputPath(p.attributeName(t, frame))
						e.rewritten[frameswap.ResourceKey(name)] = inINI
					}
				}
				continue
			}
			if t.identity {
				continue
			}
			inINI, _ := t.outputPath(p.outputName(t))
			for _, r := range p.resources() {
				e.rewritten[r.Key] = inINI
			}
		}
		for _, line := range t.overrides {
			raw := e.file.Text.Lines[line]
			value, _ := strconv.Atoi(
				(&frameswap.Statement{Kind: frameswap.StatementPlain, Text: frameswap.StatementText(raw)}).Value(),
			)
			e.ed.SetLine(
				line,
				e.ed.Line(frameswap.LineIndent(raw)+"override_vertex_count = "+strconv.Itoa(max(value, t.unify.count))),
			)
		}
	}
	for key := range e.deleted {
		delete(e.rewritten, key)
		r := e.file.Resources[key]
		if r == nil {
			continue
		}
		last := r.Section.Header
		for index := r.Section.Header + 1; index < r.Section.End; index++ {
			if frameswap.StatementText(e.file.Text.Lines[index]) != "" {
				last = index
			}
		}
		e.ed.DropLines(r.Section.Header, last)
	}
	for key, filename := range e.rewritten {
		r := e.file.Resources[key]
		raw := e.file.Text.Lines[r.FilenameLine]
		e.ed.SetLine(r.FilenameLine, e.ed.Line(frameswap.LineIndent(raw)+"filename = "+filename))
	}
}

func (e *emission) bindSharedTexcoords(t *track, p *part) {
	line := p.texcoordBinding.Line
	raw := e.file.Text.Lines[line]
	indent := frameswap.LineIndent(raw)
	l := e.ed.Line
	var lines []string
	for frame, rep := range p.attributeFrames {
		if rep == 0 {
			continue
		}
		name := t.resourceName(p.outputStem + "_frame" + strconv.Itoa(rep))
		if rep == frame {
			path, _ := t.outputPath(p.attributeName(t, frame))
			e.ed.Append(
				l(""),
				l("["+name+"]"),
				l("type = Buffer"),
				l("stride = "+strconv.Itoa(p.stride)),
				l("filename = "+path),
			)
		}
		keyword := "if"
		if len(lines) > 0 {
			keyword = "else if"
		}
		lines = append(lines, l(fmt.Sprintf("%s%s $%s == %d", indent, keyword, t.clock.Variable, t.clock.Start+frame)),
			l(indent+"\tvb1 = "+name))
	}
	lines = append(lines, l(indent+"else"), "\t"+raw, l(indent+"endif"))
	e.ed.SetLine(line, lines...)
}

func (e *emission) clocks() []*frameswap.Clock {
	var out []*frameswap.Clock
	for _, t := range e.tracks {
		if !slices.Contains(out, t.clock) {
			out = append(out, t.clock)
		}
	}
	return out
}

func (e *emission) constants() {
	decls := []string{e.ed.Line(markerBegin)}
	efmi := e.tracks[0].layout.kind == layoutEFMI
	for _, c := range e.clocks() {
		phase := c.InitialFrame
		if efmi && c.SourceFrame(phase) != phase {
			// EFMI can draw before Present. FRAMES is outside the playback cycle and selects the base pose.
			phase = c.Frames
		}
		decls = append(decls, e.ed.Line("global "+phaseVar(c)+" = "+strconv.Itoa(phase)))
	}
	decls = append(decls, e.ed.Line("global "+savedVar+" = 0"))
	if efmi {
		decls = append(decls, e.ed.Line("global "+doneVar+" = 0"))
	} else {
		for _, t := range e.tracks {
			if t.threads() == 0 {
				continue
			}
			decls = append(decls, e.ed.Line("global "+t.activeVar()+" = 0"))
			if len(t.motion) > 0 {
				decls = append(decls, e.ed.Line("global "+t.readyVar()+" = -1"))
			}
		}
	}
	decls = append(decls, e.ed.Line(markerEnd))
	for _, section := range e.file.Sections {
		if strings.EqualFold(section.Name, "Constants") {
			e.ed.InsertAfter(section.Header, decls...)
			return
		}
	}
	first := e.file.Sections[0].Header
	block := append([]string{e.ed.Line("[Constants]")}, decls...)
	e.ed.InsertBefore(first, append(block, e.ed.Line(""))...)
}

// The phase belongs after the clock update and before the shader dispatch.
func (e *emission) present() {
	for _, c := range e.clocks() {
		raw := e.file.Text.Lines[c.Line]
		prefix := ""
		if c.Post {
			prefix = "post "
		}
		e.ed.InsertAfter(c.Line,
			e.ed.Line(frameswap.LineIndent(raw)+prefix+phaseVar(c)+" = "+phaseExpr(c)))
	}
	section := e.presentSection()
	last := section.Header
	for index := section.Header + 1; index < section.End; index++ {
		if frameswap.StatementText(e.file.Text.Lines[index]) != "" {
			last = index
		}
	}
	lines := []string{e.ed.Line(markerBegin)}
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
		if t.clock.Post {
			prefix = "post "
		}
		lines = append(lines,
			e.ed.Line(prefix+"run = "+t.renderCommand()),
			e.ed.Line("post "+t.activeVar()+" = 0"),
		)
	}
	if efmi {
		lines = append(lines, e.ed.Line("post "+doneVar+" = 0"))
	}
	lines = append(lines, e.ed.Line(markerEnd))
	e.ed.InsertAfter(last, lines...)
}

func (e *emission) presentSection() *frameswap.Section {
	line := e.tracks[0].clock.Line
	for _, section := range e.file.Sections {
		if line > section.Header && line < section.End {
			return section
		}
	}
	return e.file.Sections[0]
}

// generated appends the resources and shaders of every track.
func (e *emission) generated() {
	l := e.ed.Line
	out := []string{l(markerBegin)}
	efmiTracks := []*track{}
	for _, t := range e.tracks {
		if len(t.motion) > 0 {
			out = append(out, e.motionCommands(t)...)
			continue
		}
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
	e.ed.Append(out...)
}

// Keep the original branch as the fallback for integer phases, first use
// after inactivity and any frame that did not dispatch a shader.
func (e *emission) motionBindings(t *track) {
	l := e.ed.Line
	e.padMotionBuffers(t)
	for _, g := range t.position.groups {
		e.ed.InsertBefore(g.First, l(frameswap.LineIndent(e.file.Text.Lines[g.First])+t.activeVar()+" = 1"))
		for _, slot := range g.Slots {
			if slot.Key != "vb0" || !t.position.member(slot.Values[0]) {
				continue
			}
			for _, step := range t.motion {
				b := g.Branches[step.frame]
				line := b.Lines[slot.Position]
				raw := e.file.Text.Lines[line.Line]
				indent := frameswap.LineIndent(raw)
				e.ed.SetLine(line.Line,
					l(indent+"if "+t.readyVar()+" == "+strconv.Itoa(b.Frame)),
					"\t"+frameswap.RewriteLine(raw, line.Tokens, map[int]string{slot.Token: t.resourceName("Out")}),
					l(indent+"else"),
					"\t"+raw,
					l(indent+"endif"))
			}
		}
	}
}

// XXMI caches both copies by buffer description. Pad file-backed buffers
// only when it saves more than the padding costs and no draw counts vb0
// by its byte length. The importer zero-fills the tail on load.
func (e *emission) padMotionBuffers(t *track) {
	resources := map[*frameswap.Resource]int{}
	sizes := map[int]bool{}
	largest, total, cached := 0, 0, 0
	for _, step := range t.motion {
		r := e.file.Resources[frameswap.ResourceKey(t.position.variants[0][step.frame])]
		if _, seen := resources[r]; seen {
			continue
		}
		count := t.counts[step.frame]
		resources[r] = count
		total += count
		largest = max(largest, count)
		if !sizes[count] {
			sizes[count] = true
			cached += count
		}
	}
	if len(resources)*largest-total >= 2*(cached-largest) {
		return
	}

	for _, file := range t.mod.files {
		for _, section := range file.Sections {
			unknownCount := false
			eachStatement(file, section, func(s *frameswap.Statement) {
				switch key := unstagedKey(s.Key()); key {
				case "draw", "drawinstanced":
					if _, _, ok := vertexRange(key, s.Value(), math.MaxInt); !ok {
						unknownCount = true
					}
				case "drawauto", "drawinstancedindirect":
					unknownCount = true
				}
			})
			if unknownCount {
				return
			}
		}
	}
	for r, count := range resources {
		if count < largest {
			e.ed.InsertAfter(r.Section.Header, e.ed.Line("array = "+strconv.Itoa(largest)))
		}
	}
}

func (e *emission) motionCommands(t *track) []string {
	l := e.ed.Line
	work, output := t.resourceName("Work"), t.resourceName("Out")
	phase, param := phaseVar(t.clock), "x"+strconv.Itoa(iniParam)
	lines := []string{
		l("[" + output + "]"),
		l("type = Buffer"),
		l("stride = " + strconv.Itoa(t.layout.stride)),
		l("format = DXGI_FORMAT_UNKNOWN"),
		l("[" + work + "]"),
		l("type = RWBuffer"),
		l("format = DXGI_FORMAT_R32_UINT"),
		l("stride = 4"),
		l("[" + t.renderCommand() + "]"),
		l(t.readyVar() + " = -1"),
		l("if " + t.activeVar() + " == 1 && " + phase + " > 0 && " + phase + " < 1"),
		l("\t" + savedVar + " = " + param),
		l("\t" + param + " = " + phase),
		l("\trun = " + t.shaderName()),
		l("\t" + param + " = " + savedVar),
		l("endif"),
		l("[" + t.shaderName() + "]"),
		l("cs = ./" + outputDir + "/" + t.id + ".hlsl"),
	}
	var resources []string
	for i, step := range t.motion {
		name := t.motionResource(step.frame)
		path, _ := t.outputPath(t.motionName(step.frame))
		resources = append(resources, l("["+name+"]"), l("type = StructuredBuffer"),
			l("stride = "+strconv.Itoa(motionStride)), l("filename = "+path))
		branch := "if "
		if i > 0 {
			branch = "else if "
		}
		frame := strconv.Itoa(t.clock.Start + step.frame)
		groups := (len(step.data)/motionStride + threadsPerGroup - 1) / threadsPerGroup
		lines = append(lines, l(branch+"$"+t.clock.Variable+" == "+frame),
			l("\t"+work+" = copy "+t.position.variants[0][step.frame]),
			l("\tcs-t50 = "+name), l("\tcs-u5 = ref "+work),
			l("\tDispatch = "+strconv.Itoa(groups)+", 1, 1"),
			l("\tcs-u5 = null"), l("\tcs-t50 = null"),
			l("\t"+output+" = copy "+work), l("\t"+t.readyVar()+" = "+frame))
	}
	lines = append(lines, l("endif"), l(""))
	return append(lines, resources...)
}

// efmiOutputFormat is the view the EFMI output buffer's shader writes; a
// typed uint store keeps every bit of the packed normal.
const efmiOutputFormat = "DXGI_FORMAT_R32G32B32A32_UINT"

func (t *track) positionOutput(key, name string) string {
	if t.layout.kind == layoutRecords && key != "vb0" {
		if r := t.file.Resources[frameswap.ResourceKey(name)]; r != nil && r.Structured() {
			return t.resourceName("OutCS")
		}
	}
	return t.resourceName("Out")
}

func (t *track) positionOutputs() (plain, structured bool) {
	for _, g := range t.position.groups {
		for _, s := range g.Slots {
			if s.Kind != frameswap.SlotResource || !t.position.member(s.Values[0]) {
				continue
			}
			for _, name := range s.Values {
				if t.positionOutput(s.Key, name) == t.resourceName("OutCS") {
					structured = true
				} else {
					plain = true
				}
			}
		}
	}
	return plain, structured
}
