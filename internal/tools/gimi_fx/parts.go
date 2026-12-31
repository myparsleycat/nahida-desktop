package gimifx

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/modini"
)

var (
	versionRE     = regexp.MustCompile(`\.\d+$`)
	indexSuffixRE = regexp.MustCompile(`(?i)IB(\.\d+)?$`)
	refRE         = regexp.MustCompile(`(?i)^ref\s+`)
	resetRE       = regexp.MustCompile(`(?i)^\s*(ps-t\d+\s*=\s*null|x16[02]\s*=\s*0(\.0+)?)\s*$`)
	preparationRE = regexp.MustCompile(`^(ps-t(88|89|90|91|92|93|95)|[xyz]160|[xy]161)\s*=`)
	trailResetRE  = regexp.MustCompile(`(?i)^\s*(ps-t(88|89|90|91|92|93|95)\s*=\s*null|x160\s*=\s*0(\.0+)?)\s*$`)
	stfixCallRE   = regexp.MustCompile(`(?i)^\s*(if\s+\$\\STFix\\mode\s*!=\s*0|run\s*=\s*CommandList\\STFix\\)`)
)

// Document is an INI file whose parts can be edited.
type Document struct{ *modini.Document }

func ParseDocument(data []byte) *Document { return &Document{modini.Parse(data)} }

func (d *Document) Clone() *Document {
	return &Document{d.WithLines(slices.Clone(d.Lines))}
}

// KeyValue splits an assignment, with the key in lower case. Both are empty
// for any other line.
func KeyValue(text string) (key, value string) {
	key, value, _ = modini.AssignmentParts(text)
	return strings.ToLower(key), value
}

func control(text string) modini.ControlWord {
	word, _ := modini.Control(text)
	return word
}

// Resource is a [Resource...] section with its keys in lower case.
type Resource struct {
	Name   string
	Values map[string]string
}

// Resources returns the resource sections by lower-case name.
func (d *Document) Resources() map[string]Resource {
	resources := map[string]Resource{}
	for s := range d.Sections() {
		id := strings.ToLower(s.Name)
		if !strings.HasPrefix(id, "resource") {
			continue
		}
		values := map[string]string{}
		for _, text := range d.Lines[s.Header+1 : s.End] {
			if key, value := KeyValue(text); key != "" {
				values[key] = value
			}
		}
		resources[id] = Resource{Name: s.Name, Values: values}
	}
	return resources
}

// Part is one index buffer binding with the lines that belong to it: up to
// the next binding, or the end of the section or if branch holding it. Toggle
// mods merged into one INI bind each variant in a branch of a command list.
type Part struct {
	ID        string
	Name      string
	Section   string
	Condition string
	Line      int
	// Diffuse is the resource name of the part's diffuse texture, or empty.
	Diffuse  string
	LightMap string
	// NormalMap reports a normal map the game's own shader reads.
	NormalMap bool
	Index     string
	// Draw is the one draw the part was narrowed to by Draws, or nil, and
	// Label the name the INI gives it.
	Draw  *Draw
	Label string

	top, bind, end int
	scopes         modini.LineScopes
	section        *modini.CommandSection
	draws          []int
	shared         bool
	// only reports the only draw of its part.
	only bool
}

func (d *Document) Parts() []Part {
	resources := d.Resources()
	counts := map[string]int{}
	var parts []Part
	for s := range d.Sections() {
		id := strings.ToLower(s.Name)
		list := strings.HasPrefix(id, "commandlist")
		if !list && !strings.HasPrefix(id, "textureoverride") {
			continue
		}
		section := d.Commands(s)
		if section.Unbalanced {
			continue
		}
		for _, part := range d.sectionParts(section, resources) {
			index := part.Index
			name := index[len("resource"):]
			part.Name = indexSuffixRE.ReplaceAllString(name, "$1")
			if list {
				part.Condition = part.scopes.At(part.bind).Cond
			}
			part.Diffuse = d.partTexture(part, resources, "diffuse")
			part.LightMap = d.partTexture(part, resources, "lightmap")
			part.NormalMap = d.bindsTexture(part, resources, "normalmap")

			base := strings.ToLower(strings.Join([]string{s.Name, index, part.Condition}, "\x00"))
			part.ID = base + "\x00" + strconv.Itoa(counts[base])
			counts[base]++
			parts = append(parts, part)
		}
	}
	return parts
}

// A binding nested below the last binding without a draw in between swaps
// the model of the same part. STFix can also target externally supplied buffers.
func (d *Document) sectionParts(section *modini.CommandSection, resources map[string]Resource) []Part {
	scopes := section.Scopes()
	var parts []Part
	for i := section.Header + 1; i < section.End; i++ {
		key, value := KeyValue(d.Lines[i])
		var last *Part
		if len(parts) > 0 && i < parts[len(parts)-1].end {
			last = &parts[len(parts)-1]
		}
		if key == "drawindexed" && last != nil {
			last.draws = append(last.draws, i)
		}
		if key != "ib" || strings.EqualFold(value, "null") || strings.EqualFold(value, "none") {
			continue
		}
		if resources != nil {
			resource, ok := resources[strings.ToLower(value)]
			if !ok {
				continue
			}
			value = resource.Name
		}
		scope := scopes.At(i)
		if last != nil {
			if len(last.draws) == 0 && scope.Depth > scopes.At(last.bind).Depth {
				continue
			}
			last.end = i
		}
		if len(parts) > 0 {
			parts[len(parts)-1].shared = true
		}
		parts = append(parts, Part{
			Section: section.Name, Line: i + 1, Index: value,
			section: section, scopes: scopes, top: d.partTop(scope.Line, i), bind: i, end: scope.End,
		})
	}
	return parts
}

// partTop finds where the part's own lines begin, since some INIs bind the
// textures above the index buffer. Resets right after the previous part's
// draw belong to that part.
func (d *Document) partTop(start, bind int) int {
	top := bind
	previous := ""
	for top-1 > start {
		text := d.Lines[top-1]
		previous, _ = KeyValue(text)
		if control(text) != modini.ControlNone || previous == "ib" || previous == "drawindexed" {
			break
		}
		top--
	}
	if previous == "drawindexed" {
		for top < bind && resetRE.MatchString(d.Lines[top]) {
			top++
		}
	}
	return top
}

// partTexture finds a texture of the part by the word in its resource name:
// one the part binds, else one named after the part.
func (d *Document) partTexture(p Part, resources map[string]Resource, word string) string {
	seen := map[string]bool{}
	for _, text := range d.Lines[p.top:p.end] {
		key, value := KeyValue(text)
		number, ok := strings.CutPrefix(key, "ps-t")
		if slot, err := strconv.Atoi(number); !ok || err != nil || slot >= maxTextureSlot || seen[key] {
			continue
		}
		resource, ok := resources[strings.ToLower(refRE.ReplaceAllString(value, ""))]
		if !ok || resource.Values["filename"] == "" {
			continue
		}
		seen[key] = true
		if strings.Contains(strings.ToLower(resource.Name), word) {
			return resource.Name
		}
	}

	version := versionRE.FindString(p.Name)
	component := strings.ToLower(p.Section)
	component = strings.TrimPrefix(strings.TrimPrefix(component, "textureoverride"), "commandlist")
	for _, owner := range []string{strings.ToLower(strings.TrimSuffix(p.Name, version)), component} {
		for _, suffix := range []string{version, ""} {
			if resource, ok := resources["resource"+owner+word+suffix]; ok && resource.Values["filename"] != "" {
				return resource.Name
			}
		}
	}
	return ""
}

// PartInfo names a part to the user.
type PartInfo struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Section string `json:"section"`
	// Condition tells apart the toggle variants of one part.
	Condition string `json:"condition"`
	Line      int    `json:"line"`
}

func (p Part) Info() PartInfo {
	return PartInfo{ID: p.ID, Name: p.Name, Section: p.Section, Condition: p.Condition, Line: p.Line}
}

// Part finds a part by its ID.
func (d *Document) Part(id string) (Part, bool) {
	for _, part := range d.Parts() {
		if part.ID == id {
			return part, true
		}
	}
	return Part{}, false
}

// maxTextureSlot is the end of the slots the game's materials use. Shader mods
// bind their masks above it.
const maxTextureSlot = 60

func (d *Document) bindsTexture(p Part, resources map[string]Resource, word string) bool {
	for _, text := range d.Lines[p.top:p.end] {
		key, value := KeyValue(text)
		number, ok := strings.CutPrefix(key, "ps-t")
		if slot, err := strconv.Atoi(number); !ok || err != nil || slot >= maxTextureSlot {
			continue
		}
		resource, ok := resources[strings.ToLower(refRE.ReplaceAllString(value, ""))]
		if ok && strings.Contains(strings.ToLower(resource.Name), word) {
			return true
		}
	}
	return false
}

// Draw is one drawindexed line. Count is negative for "auto", which draws
// the whole buffer.
type Draw struct {
	Count, Start, Base int

	line int
}

// Draws splits every part into its draws, which often are separate pieces of
// clothing. A part the game itself draws stays whole.
func (d *Document) Draws() []Part {
	var out []Part
	for _, part := range d.Parts() {
		if len(part.draws) == 0 {
			out = append(out, part)
			continue
		}
		for n, line := range part.draws {
			draw, ok := parseDraw(d.Lines[line])
			if !ok {
				continue
			}
			draw.line = line
			one := part
			one.ID += "\x00" + strconv.Itoa(n)
			one.Draw, one.Line, one.draws = &draw, line+1, []int{line}
			one.only = len(part.draws) == 1
			one.Condition = LineCondition(part.scopes.At(line))
			if len(part.draws) > 1 {
				one.Label = d.drawLabel(part.bind, line)
			}
			out = append(out, one)
		}
	}
	return out
}

func parseDraw(text string) (Draw, bool) {
	_, value := KeyValue(text)
	if strings.EqualFold(value, "auto") {
		return Draw{Count: -1}, true
	}
	var numbers [3]int
	fields := strings.Split(value, ",")
	if len(fields) != len(numbers) {
		return Draw{}, false
	}
	for i, field := range fields {
		number, err := strconv.Atoi(strings.TrimSpace(field))
		if err != nil {
			return Draw{}, false
		}
		numbers[i] = number
	}
	return Draw{Count: numbers[0], Start: numbers[1], Base: numbers[2]}, numbers[0] >= 0
}

// drawLabel is the comment that names the draw, as many exporters write one.
func (d *Document) drawLabel(bind, line int) string {
	for i := line - 1; i > bind; i-- {
		text := d.Lines[i]
		if isPreparation(text) || strings.TrimSpace(text) == "" || control(text) == modini.ControlIf {
			continue
		}
		if !isComment(text) {
			break
		}
		return strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(text), ";"))
	}
	return ""
}

// FindDraw finds an entry of Draws by its ID.
func (d *Document) FindDraw(id string) (Part, bool) {
	for _, part := range d.Draws() {
		if part.ID == id {
			return part, true
		}
	}
	return Part{}, false
}

// PartLines returns the text of the part's lines and how many if blocks each
// is nested in below the part itself.
func (d *Document) PartLines(p Part) (texts []string, nested []int) {
	base := p.scopes.At(p.bind).Depth
	for i := p.top; i < p.end; i++ {
		texts = append(texts, d.Lines[i])
		nested = append(nested, p.scopes.At(i).Depth-base)
	}
	return texts, nested
}

// DropPartLines deletes the lines of PartLines whose entry in drop is set.
// Parts found earlier no longer describe the document afterwards.
func (d *Document) DropPartLines(p Part, drop []bool) {
	for i := p.end - 1; i >= p.top; i-- {
		if drop[i-p.top] {
			d.DeleteLines(i, i+1)
		}
	}
}

// AppendSection adds a section at the end of the file.
func (d *Document) AppendSection(name string, lines ...string) {
	at := len(d.Lines)
	for at > 0 && modini.StatementText(d.Lines[at-1]) == "" && !isComment(d.Lines[at-1]) {
		at--
	}
	d.InsertLines(at, append([]string{"", "[" + name + "]"}, lines...)...)
}

// DropUnusedResource deletes a resource section that nothing names any more.
func (d *Document) DropUnusedResource(name string) {
	for _, raw := range d.Lines {
		_, value, ok := modini.AssignmentParts(raw)
		if !ok {
			continue
		}
		fields := strings.Fields(value)
		if len(fields) > 0 && strings.EqualFold(fields[len(fields)-1], name) {
			return
		}
	}
	for s := range d.Sections() {
		if !strings.EqualFold(s.Name, name) {
			continue
		}
		start, end := s.Header, s.End
		for end-1 > start && strings.TrimSpace(d.Lines[end-1]) == "" {
			end--
		}
		if start > 0 && strings.TrimSpace(d.Lines[start-1]) == "" {
			start--
		}
		d.DeleteLines(start, end)
		return
	}
}

func isComment(text string) bool { return strings.HasPrefix(strings.TrimSpace(text), ";") }

// isPreparation reports a line another shader mod needs directly above the
// draw: ramp blending (x160) and StockingFX (ps-t88 and up).
func isPreparation(text string) bool {
	text = strings.ToLower(strings.TrimSpace(text))
	return preparationRE.MatchString(text) || strings.HasPrefix(text, "; stockingfx") ||
		strings.HasPrefix(text, ";") && strings.Contains(text, "rampblendpatch")
}

// InsertPartLines adds block to the part where its draws see it: above the
// first draw and any preparation lines, or at the end of a part the game
// draws. STFix draws the part again, so the block also goes above its calls.
// reset follows the last draw when the section goes on to draw another part.
func (d *Document) InsertPartLines(p Part, block []string, reset string) {
	at := p.end
	if len(p.draws) > 0 {
		at = p.draws[0]
		if p.shared && reset != "" {
			_, last := p.drawBounds(p.draws[len(p.draws)-1])
			after := last + 1
			for after < p.end && trailResetRE.MatchString(d.Lines[after]) {
				after++
			}
			d.insert(after, p.bind, []string{reset})
		}
		for at-1 > p.bind && isPreparation(d.Lines[at-1]) {
			at--
		}
	} else {
		for at-1 > p.bind {
			text := strings.TrimSpace(d.Lines[at-1])
			if text != "" && !strings.HasPrefix(text, ";") {
				break
			}
			at--
		}
	}
	for i := p.bind + 1; i < at; i++ {
		if stfixCallRE.MatchString(d.Lines[i]) {
			at = i
			break
		}
	}

	if at < p.end {
		at, _ = p.drawBounds(at)
	}
	d.insert(at, p.bind, block)
}

// A conditional draw must keep both the preparation and reset outside the
// enclosing block so that every alternative uses the same effect.
func (p Part) drawBounds(line int) (int, int) {
	scope := p.scopes.At(line)
	base := p.scopes.At(p.bind)
	if scope.Depth <= base.Depth {
		return line, line
	}
	for scope.Depth > base.Depth+1 {
		scope = scope.Parent
	}
	return scope.Block.Line, scope.Block.End
}

// insert adds texts at a line with the indent of line like.
func (d *Document) insert(at, like int, texts []string) {
	indent := modini.LineIndent(d.Lines[like])
	indented := make([]string, len(texts))
	for i, text := range texts {
		indented[i] = indent + text
	}
	d.InsertLines(at, indented...)
}
