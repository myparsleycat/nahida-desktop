package modelviewer

import (
	"context"
	"encoding/binary"
	"maps"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/modini"
)

type materialDraw struct {
	section, ib        string
	count, start, base int
}

type materialRoot struct {
	guard   string
	slots   []int
	formats map[int]int
	outputs map[string]int
}

type materialProgram struct {
	finishes map[string]materialFinish
	commands map[string][]materialCommand
	shaders  map[string]*materialShader
	roots    map[string]*materialRoot
	sources  map[string]*GeneratedTexture
	draws    map[string]materialDraw
	names    map[string]modelViewerVariableName
	defaults map[string]any
}

func isAuxiliaryMaterialPass(sec modINISection) bool {
	target := modini.LastValue(sec.Lines, "o0")
	if strings.EqualFold(target, "null") && modini.LastValue(sec.Lines, "od") != "" {
		return true
	}
	if !strings.EqualFold(modini.LastValue(sec.Lines, "depth_write_mask"), "zero") {
		return false
	}
	if target != "" && modini.LastValue(sec.Lines, "od") != "" {
		if modini.LastValue(sec.Lines, "mask[0]") == "8" {
			return true
		}
		// Offscreen layers drawn against a prepass feed the later composite.
		if strings.EqualFold(modini.LastValue(sec.Lines, "depth_func"), "equal") &&
			strings.HasPrefix(materialRef(target), "resource") &&
			strings.HasPrefix(materialRef(modini.LastValue(sec.Lines, "o1")), "resource") &&
			strings.HasPrefix(materialRef(modini.LastValue(sec.Lines, "od")), "resource") {
			return true
		}
	}
	if modini.LastValue(sec.Lines, "mask") != "0" {
		return false
	}
	blend := strings.ToUpper(strings.Join(strings.Fields(modini.LastValue(sec.Lines, "blend[0]")), " "))
	if blend == "ADD ONE ONE" || modini.LastValue(sec.Lines, "mask[0]") == "" {
		return true
	}
	return strings.EqualFold(modini.LastValue(sec.Lines, "depth_func"), "equal") &&
		modini.LastValue(sec.Lines, "mask[0]") == "7" &&
		strings.EqualFold(modini.LastValue(sec.Lines, "alpha"), "ADD ZERO ONE") &&
		blend == "ADD ONE INV_SRC_ALPHA"
}

func materialRole(format int) string {
	switch format {
	case 99:
		return "diffuse"
	case 98:
		return "normal_map"
	case 77:
		return "light_map"
	case 61:
		return "material_map"
	}
	return ""
}

func materialRef(value string) string {
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return ""
	}
	return modelViewerNormalizeKey(fields[len(fields)-1])
}

func materialShaderTargets(section modINISection, resources map[string]modelViewerResource) []materialTarget {
	if !strings.EqualFold(modini.LastValue(section.Lines, "depth_enable"), "false") ||
		!strings.EqualFold(modini.LastValue(section.Lines, "blend"), "disable") {
		return nil
	}
	var targets []materialTarget
	for i := range 2 {
		ref := materialRef(modini.LastValue(section.Lines, "o"+strconv.Itoa(i)))
		if ref == "" {
			break
		}
		res := resources[strings.TrimPrefix(ref, "resource")]
		w, _ := strconv.ParseUint(res.Values["width"], 10, 32)
		h, _ := strconv.ParseUint(res.Values["height"], 10, 32)
		f := map[string]uint32{"R8G8B8A8_UNORM_SRGB": 29, "R8G8B8A8_UNORM": 28, "R8_UNORM": 61}[strings.ToUpper(res.Values["format"])]
		if f == 0 || w == 0 || w > 4096 || h == 0 || h > 4096 || !strings.EqualFold(res.Values["type"], "Texture2D") {
			return nil
		}
		targets = append(targets, materialTarget{name: ref, width: uint32(w), height: uint32(h), format: f})
	}
	return targets
}

func prepareMaterialProgram(
	ctx context.Context,
	folder string,
	scan modelViewerGeometryScan,
	meshes []modelViewerDirectMesh,
	names map[string]modelViewerVariableName,
	budget *int64,
) *materialProgram {
	if len(meshes) == 0 {
		return nil
	}
	resources := modelViewerResourceMap(scan.resources)
	p := &materialProgram{
		shaders: make(map[string]*materialShader),
		roots:   make(map[string]*materialRoot),
		sources: make(map[string]*GeneratedTexture),
		draws:   make(map[string]materialDraw),
		names:   make(map[string]modelViewerVariableName),
	}

	for _, sec := range scan.sections {
		if ctx.Err() != nil {
			return nil
		}
		if !strings.EqualFold(sec.Header, "CustomShader") {
			continue
		}
		targets := materialShaderTargets(sec, resources)
		if len(targets) == 0 {
			continue
		}
		src, ok := readModelViewerComputeShader(
			scan.paths.source,
			folder,
			scan.iniDir,
			modini.LastValue(sec.Lines, "ps"),
		)
		if !ok {
			continue
		}
		shader := parseMaterialShader(src, targets)
		if shader == nil {
			continue
		}
		p.shaders[modelViewerNormalizeKey(sec.Header+sec.Name)] = shader
	}
	if len(p.shaders) == 0 {
		return nil
	}
	p.finishes = make(map[string]materialFinish)
	for _, sec := range scan.sections {
		if !strings.EqualFold(sec.Header, "CustomShader") ||
			!strings.EqualFold(modini.LastValue(sec.Lines, "blend[0]"), "ADD ONE ONE") ||
			!strings.EqualFold(modini.LastValue(sec.Lines, "depth_func"), "equal") {
			continue
		}
		if finish, ok := readMaterialFinish(scan, folder, modini.LastValue(sec.Lines, "ps")); ok {
			finish.draw = modini.LastValue(sec.Lines, "drawindexed")
			p.finishes[modelViewerNormalizeKey(sec.Header+sec.Name)] = finish
		}
	}
	sections := modelViewerAssignmentSectionLookup(scan.sections)

	p.defaults = modelViewerOverlayInitialState(scan.sections)
	callers := make(map[string][]string)

	for key, sec := range sections {
		modelViewerSectionAssignments(sec, func(k, v string) {
			if k == "run" {
				ref := modelViewerNormalizeKey(v)
				callers[ref] = append(callers[ref], key)
			}
		})
	}
	reachable := make(map[string]bool)
	for key := range p.shaders {
		queue := []string{key}
		for len(queue) > 0 {
			id := queue[0]
			queue = queue[1:]
			if reachable[id] {
				continue
			}
			reachable[id] = true
			queue = append(queue, callers[id]...)
		}
	}
	domains := collectModelViewerBindingDomains(scan.sections)
	for _, mesh := range meshes {
		d := mesh.drawSource
		if d == nil {
			continue
		}
		root := modelViewerNormalizeKey("TextureOverride" + d.Section)
		if !reachable[root] {
			continue
		}
		if _, ok := p.roots[root]; !ok {
			override := sections[root]
			formats := materialFormats(override)
			if len(formats) == 0 {
				delete(reachable, root)
				continue
			}
			p.roots[root] = &materialRoot{
				formats: formats,
				slots:   slices.Sorted(maps.Keys(formats)),
				guard:   materialReplacementGuard(override, domains),
				outputs: make(map[string]int),
			}
		}
		p.draws[mesh.id] = materialDraw{root, modelViewerNormalizeKey(d.IB), d.IndexCount, d.StartIndex, d.BaseVertex}
	}
	if len(p.draws) == 0 {
		return nil
	}

	files := p.compile(ctx, sections, resources, names)
	if len(files) == 0 {
		return nil
	}
	loaded := make(map[string]*GeneratedTexture)
	for _, id := range files {
		if ctx.Err() != nil {
			return nil
		}
		res := resources[strings.TrimPrefix(id, "resource")]
		if !strings.HasSuffix(strings.ToLower(res.Filename), ".dds") {
			continue
		}
		path, err := scan.paths.resourcePath(folder, folder, res.Filename)
		if err != nil {
			continue
		}
		if tex := loaded[path]; tex != nil {
			p.sources[id] = tex
			continue
		}
		info, err := scan.paths.source.stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > *budget || info.Size() > 128<<20 {
			continue
		}
		raw, err := scan.paths.source.readFile(path)
		if err != nil || int64(len(raw)) != info.Size() {
			continue
		}
		d, err := parseViewerDDS(raw, true)
		if err != nil {
			continue
		}
		format := uint32(d.Format)
		if binary.LittleEndian.Uint32(raw[84:]) == ddsFourCCDX10 {
			switch f := binary.LittleEndian.Uint32(raw[128:]); f {
			case 72, 75, 78, 99:
				format = f
			}
		}
		*budget -= int64(len(raw))
		p.sources[id] = &GeneratedTexture{
			Key:    materialKey(path),
			Source: d,
			Format: format,
			Width:  d.Width,
			Height: d.Height,
		}
		loaded[path] = p.sources[id]
	}
	if len(p.sources) == 0 {
		return nil
	}
	return p
}

// Follow each override separately. Two unrelated draws can use the same
// texture register for completely different input sets.
func (p *materialProgram) compile(
	ctx context.Context,
	sections map[string]modINISection,
	resources map[string]modelViewerResource,
	names map[string]modelViewerVariableName,
) []string {
	inputs := make(map[string]bool)
	p.commands = make(map[string][]materialCommand)
	var files []string
	rebinds := make(map[string]bool)
	for key := range p.shaders {
		modelViewerSectionAssignments(sections[key], func(k, v string) {
			if strings.HasPrefix(k, "ps-t") || k == "run" && sections[modelViewerNormalizeKey(v)].Header != "" {
				rebinds[key] = true
			}
		})
	}
	for _, root := range slices.Sorted(maps.Keys(p.roots)) {
		aliases := make(map[string][]string)
		var needed []string
		queue := []string{root}
		visited := make(map[string]bool)
		for len(queue) > 0 {
			key := queue[0]
			queue = queue[1:]
			if ctx.Err() != nil {
				return nil
			}
			if visited[key] {
				continue
			}
			visited[key] = true
			sec, ok := sections[key]
			if !ok {
				continue
			}

			if strings.EqualFold(sec.Header, "CustomShader") {
				if f, ok := p.finishes[key]; ok {
					needed = append(needed, f.coverage)
					for _, m := range modelViewerVariableUseRE.FindAllStringSubmatch(f.draw, -1) {
						inputs[modelViewerNormalizeKey(m[1])] = true
					}
					continue
				}
				if p.shaders[key] == nil {
					continue
				}
			}
			code, compiled := p.commands[key]
			if !compiled {
				code = compileMaterialCommands(sec, inputs)
				for i := range code {
					op := &code[i]
					if strings.HasPrefix(op.key, "pst") && strings.HasPrefix(op.value, "resource") {
						res := resources[strings.TrimPrefix(op.value, "resource")]
						op.renderTarget = res.Filename == "" && strings.EqualFold(res.Values["type"], "Texture2D")
					}
				}
				p.commands[key] = code
			}
			// An unconditional binding before a filter supersedes earlier users
			// of that register. At branches and unknown calls keep all candidates.
			bound := make(map[string]string)
			branchEnd := 0
			for pc, op := range code {
				branchEnd = max(branchEnd, op.jump)
				switch {
				case strings.Contains(op.value, "->format"):
					p.roots[root].recordOutputs(op.value)
				case op.key == "run":
					queue = append(queue, op.value)
					shader := p.shaders[op.value]
					if shader == nil || rebinds[op.value] {
						clear(bound)
					}
					if shader == nil {
						continue
					}
					for _, slot := range shader.inputs {
						id := "pst" + strconv.Itoa(slot.slot)
						if resource := bound[id]; resource != "" {
							id = resource
						}
						needed = append(needed, id)
					}
				case strings.HasPrefix(op.key, "pst") || strings.HasPrefix(op.key, "resource"):
					aliases[op.key] = append(aliases[op.key], op.value)
					if strings.HasPrefix(op.key, "pst") {
						if pc >= branchEnd {
							bound[op.key] = op.value
						} else {
							delete(bound, op.key)
						}
					}
				}
			}
		}

		seen := make(map[string]bool)
		for len(needed) > 0 {
			if ctx.Err() != nil {
				return nil
			}
			id := needed[0]
			needed = needed[1:]
			if seen[id] {
				continue
			}
			seen[id] = true
			needed = append(needed, aliases[id]...)
			if strings.HasPrefix(id, "resource") {
				files = append(files, id)
			}
		}
	}
	for k := range inputs {
		if n, ok := names[k]; ok {
			p.names[k] = n
		}
	}
	maps.DeleteFunc(p.defaults, func(k string, _ any) bool { return !inputs[k] })

	return files
}

func (r *materialRoot) recordOutputs(expression string) {
	for term := range strings.SplitSeq(expression, "&&") {
		name, value, found := strings.Cut(term, "->format")
		name = strings.TrimSpace(name)
		if !found || !materialOutput(name) {
			continue
		}
		num, eq := strings.CutPrefix(strings.TrimSpace(value), "==")
		format, err := strconv.Atoi(strings.TrimSpace(num))
		if !eq || err != nil || format <= 0 {
			continue
		}
		outputs := r.outputs
		if old, seen := outputs[name]; seen && old != format {
			format = 0
		}
		outputs[name] = format
	}
}

func materialReplacementGuard(override modINISection, domains map[string][]any) string {
	var outer string
	depth := 0
	for _, raw := range override.Lines {
		line := strings.ToLower(modini.WithoutInlineComment(raw))
		word, expression := modini.Control(line)
		switch {
		case word == modini.ControlIf:
			if depth == 0 {
				outer = ""
				if m := modelViewerDrawVariableRE.FindStringSubmatch(expression); m != nil {
					outer = modelViewerNormalizeKey(m[1])
				}
			}
			depth++
		case word == modini.ControlEndif:
			depth--
		case depth == 1 && (word == modini.ControlElse || word == modini.ControlElif):
			outer = ""
		case depth > 0 && outer != "" && len(domains[outer]) == 0:
			k, v, ok := modini.AssignmentParts(line)
			if ok && k == "handling" && v == "skip" {
				return outer
			}
		}
	}
	return ""
}

// A shorter outline guard can reuse the main material slots with different formats.
func materialFormats(sec modINISection) map[int]int {
	var best map[int]int
	ambiguous := false
	for _, line := range sec.Lines {
		line = strings.ToLower(strings.TrimSpace(line))
		word, expression := modini.Control(line)
		if word != modini.ControlIf || !strings.Contains(expression, "->format") {
			continue
		}
		formats := materialGuard(expression)
		if len(formats) > len(best) {
			best = formats
			ambiguous = false
		} else if len(formats) == len(best) && !maps.Equal(formats, best) {
			ambiguous = true
		}
	}
	if ambiguous {
		return nil
	}
	return best
}

func materialGuard(expression string) map[int]int {
	if strings.Contains(expression, "||") {
		return nil
	}
	formats := make(map[int]int)
	color := false
	for term := range strings.SplitSeq(expression, "&&") {
		key, value, ok := strings.Cut(term, "==")
		if !strings.HasSuffix(strings.TrimSpace(key), "->format") {
			continue
		}
		slot, valid := modelViewerPsSlotNumber(strings.TrimSuffix(strings.TrimSpace(key), "->format"))
		format, err := strconv.Atoi(strings.TrimSpace(value))
		if ok && valid && err == nil && slot >= 0 && slot < 128 {
			if _, duplicate := formats[slot]; duplicate || format == 99 && color {
				return nil
			}
			formats[slot] = format
			color = color || format == 99
		}
	}
	if !color || len(formats) > 4 {
		return nil
	}
	if len(formats) == 4 {
		roles := make(map[string]bool)
		for _, format := range formats {
			role := materialRole(format)
			if role == "" || roles[role] {
				return nil
			}
			roles[role] = true
		}
	}
	return formats
}

type materialRun struct {
	*materialProgram
	root, ib  string
	vars      map[string]any
	bindings  map[string]*GeneratedTexture
	draws     map[materialDraw][]int
	states    []ViewerMeshState
	remaining int
}

func (p *materialProgram) apply(state map[string]any, meshes []ModelViewerMeshTransport, states []ViewerMeshState) {
	draws := make(map[materialDraw][]int)
	for i, m := range meshes {
		if d, ok := p.draws[m.ID]; ok && states[i].Visible {
			draws[d] = append(draws[d], i)
		}
	}
	if len(draws) == 0 {
		return
	}
	vars := maps.Clone(p.defaults)
	for k, name := range p.names {
		if v, ok := state[name.PublicID]; ok {
			vars[k] = modelViewerAsFloat(v)
		}
	}
	for root, pass := range p.roots {
		r := materialRun{
			materialProgram: p,
			root:            root,
			vars:            maps.Clone(vars),
			bindings:        maps.Clone(p.sources),
			draws:           draws,
			states:          states,
			remaining:       65536,
		}
		if guard := pass.guard; guard != "" {
			r.vars[guard] = float64(1)
		}
		r.run(root, 0)
	}
}

func (r *materialRun) eval(op *materialCommand) any {
	if len(op.tokens) > 0 {
		parser := modelViewerExpressionParser{tokens: op.tokens, variables: r.vars}
		v, err := parser.logicalOr()
		if err != nil || parser.index != len(op.tokens) {
			return nil
		}
		return v
	}
	expr := op.value
	if strings.Contains(expr, "->") || strings.Contains(expr, "null") {
		for term := range strings.SplitSeq(expr, "&&") {
			term = strings.TrimSpace(term)
			if key, val, ok := strings.Cut(term, "->format"); ok {
				slot, valid := modelViewerPsSlotNumber(key)
				_, num, eq := strings.Cut(val, "==")
				format, err := strconv.Atoi(strings.TrimSpace(num))
				if materialOutput(key) && eq && err == nil && format > 0 &&
					r.roots[r.root].outputs[strings.TrimSpace(key)] == format {
					continue
				}
				if !valid || !eq || err != nil || format <= 0 || r.roots[r.root].formats[slot] != format {
					return false
				}
			} else if key, _, ok := strings.Cut(term, "!== null"); ok {
				if materialOutput(key) {
					if r.roots[r.root].outputs[strings.TrimSpace(key)] == 0 {
						return false
					}
				} else if r.bindings[modelViewerNormalizeKey(key)] == nil {
					return false
				}
			} else {
				v, err := evaluateModelViewerExpression(term, r.vars)
				if err != nil || !modelViewerTruthy(v) {
					return false
				}
			}
		}
		return true
	}
	return nil
}

func materialOutput(key string) bool {
	key = strings.TrimSpace(key)
	return len(key) == 2 && key[0] == 'o' && key[1] >= '0' && key[1] <= '7'
}

type materialCommand struct {
	key, value   string
	tokens       []modelViewerExpressionToken
	renderTarget bool
	jump         int
}

// Compile once per INI. A failed test skips its whole branch, including nested
// calls and expressions. A taken arm jumps past all remaining alternatives.
func compileMaterialCommands(section modINISection, inputs map[string]bool) []materialCommand {
	type branch struct {
		test  int
		exits []int
	}
	var stack []branch
	var commands []materialCommand
	for _, raw := range section.Lines {
		line := strings.ToLower(modini.WithoutInlineComment(raw))
		var cmd materialCommand
		switch word, expression := modini.Control(line); word {
		case modini.ControlIf:
			stack = append(stack, branch{test: len(commands)})
			cmd.key, cmd.value = "if", expression
		case modini.ControlElse, modini.ControlElif:
			if len(stack) == 0 {
				return nil
			}
			b := &stack[len(stack)-1]
			if b.test < 0 {
				return nil
			}
			commands[b.test].jump = len(commands) + 1
			b.exits = append(b.exits, len(commands))
			commands = append(commands, materialCommand{key: "jump"})
			b.test = -1
			if word == modini.ControlElse {
				continue
			}
			b.test = len(commands)
			cmd.key, cmd.value = "if", expression
		case modini.ControlEndif:
			if len(stack) == 0 {
				return nil
			}
			b := stack[len(stack)-1]
			if b.test >= 0 {
				commands[b.test].jump = len(commands)
			}
			for _, j := range b.exits {
				commands[j].jump = len(commands)
			}
			stack = stack[:len(stack)-1]
			continue
		default:
			entry := modini.ParseLine(line)
			phase, k := splitModelViewerAssignmentTarget(entry.KeyOrCommand())
			if phase == "post" {
				continue
			}
			if local, decl := strings.CutPrefix(k, "local "); decl {
				k = strings.TrimSpace(local)
				commands = append(commands, materialCommand{key: "local", value: modelViewerNormalizeKey(k)})
			}
			if entry.Kind != modini.Assignment {
				continue
			}
			v := entry.Value
			switch {
			case k == "run":
				cmd = materialCommand{key: k, value: modelViewerNormalizeKey(v)}
			case k == "ib":
				cmd = materialCommand{key: k, value: modelViewerNormalizeKey(modelViewerTrimResourcePrefix(v))}
			case k == "draw":
				args := strings.Join(strings.Fields(v), "")
				if args != "3,0" && args != "4,0" {
					continue
				}
				cmd.key = k
			case k == "drawindexed" || k == "drawindexedinstanced":
				cmd = materialCommand{key: k, value: v}
			case strings.HasPrefix(k, "resource") || strings.HasPrefix(k, "ps-t"):
				cmd = materialCommand{key: modelViewerNormalizeKey(k), value: materialRef(v)}
			case strings.HasPrefix(k, "$") || len(k) > 1 && strings.ContainsAny(k[:1], "xyzw") && k[1] >= '0' && k[1] <= '9':
				if strings.ContainsAny(k, "[]") {
					continue
				}
				cmd = materialCommand{key: "$" + modelViewerNormalizeKey(k), value: v}
			default:
				continue
			}
		}
		if cmd.key == "if" || strings.HasPrefix(cmd.key, "$") {
			if !strings.Contains(cmd.value, "->") && !strings.Contains(cmd.value, "null") {
				cmd.tokens, _ = tokenizeModelViewerExpression(cmd.value)
			}
		}
		if strings.Contains(cmd.value, "$") {
			for _, m := range modelViewerVariableUseRE.FindAllStringSubmatch(cmd.value, -1) {
				inputs[modelViewerNormalizeKey(m[1])] = true
			}
		}
		commands = append(commands, cmd)
	}
	if len(stack) != 0 {
		return nil
	}
	return commands
}

func (r *materialRun) run(key string, depth int) {
	if depth > 32 || r.remaining <= 0 {
		return
	}
	r.remaining--
	if finish, ok := r.finishes[key]; ok {
		r.finish(finish)
		return
	}
	code := r.commands[key]
	for pc := 0; pc < len(code); {
		r.remaining--
		if r.remaining <= 0 {
			return
		}
		op := &code[pc]
		pc++
		switch op.key {
		case "jump":
			pc = op.jump
		case "if":
			if !modelViewerTruthy(r.eval(op)) {
				pc = op.jump
			}
		case "run":
			r.run(op.value, depth+1)
		case "ib":
			r.ib = op.value
		case "draw":
			if shader := r.shaders[key]; shader != nil {
				r.generate(shader)
			}
		case "drawindexed", "drawindexedinstanced":
			if d, valid := parseModelViewerDrawIndexed(op.key, op.value, r.vars, nil); valid {
				r.draw(materialDraw{r.root, r.ib, d.IndexCount, d.StartIndex, d.BaseVertex})
			}
		case "local":
			name := op.value
			old, exists := r.vars[name]
			delete(r.vars, name)
			defer func() {
				if exists {
					r.vars[name] = old
				} else {
					delete(r.vars, name)
				}
			}()
		default:
			if op.key[0] == '$' {
				r.vars[op.key[1:]] = r.eval(op)
				continue
			}
			// Keep the underlying material when an unsupported pass replaces it with a render target.
			if input := r.bindings[op.value]; input != nil || !op.renderTarget {
				r.bindings[op.key] = input
			}
		}
	}
}

func (r *materialRun) generate(shader *materialShader) {
	inputs := make(map[int]*GeneratedTexture)
	for _, s := range shader.inputs {
		inputs[s.slot] = r.bindings["pst"+strconv.Itoa(s.slot)]
	}
	for _, out := range shader.targets {
		r.bindings[out.name] = shader.render(out, inputs, r.vars)
	}
}

func (r *materialRun) draw(d materialDraw) {
	for _, i := range r.draws[d] {
		m := &r.states[i]
		for _, slot := range r.roots[d.section].slots {
			format := r.roots[d.section].formats[slot]
			t := r.bindings["pst"+strconv.Itoa(slot)]
			if t == nil {
				continue
			}
			var dst *string
			switch materialRole(format) {
			case "diffuse":
				dst = &m.TexKey
			case "normal_map":
				dst = &m.NormalMapKey
			case "light_map":
				dst = &m.LightMapKey
			case "material_map":
				dst = &m.MaterialMapKey
			default:
				continue
			}
			if t.Source != nil && (format != 99 || format != int(t.Format)) {
				continue
			}
			if *dst == t.Key {
				continue
			}
			if strings.HasPrefix(*dst, "generated::") {
				for j, old := range m.Generated {
					if old.Key == *dst {
						m.Generated[j] = t
						break
					}
				}
			} else {
				m.Generated = append(m.Generated, t)
			}
			*dst = t.Key
		}
	}
}
