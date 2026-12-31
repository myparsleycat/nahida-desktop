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
type Document struct{ text *modini.Document }

func ParseDocument(data []byte) *Document { return &Document{text: modini.Parse(data)} }

func (d *Document) Bytes() []byte { return d.text.Bytes() }

func (d *Document) Clone() *Document {
	return &Document{text: d.text.WithLines(slices.Clone(d.text.Lines))}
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
	for s := range d.text.Sections() {
		id := strings.ToLower(s.Name)
		if !strings.HasPrefix(id, "resource") {
			continue
		}
		values := map[string]string{}
		for _, text := range d.text.Lines[s.Header+1 : s.End] {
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
	Diffuse string
	Index   string

	start, top, bind, end int
	draws                 []int
	shared                bool
}

// branchEnd is the line closing the if branch that holds line at, or end.
func (d *Document) branchEnd(at, end int) int {
	depth := 0
	for i := at + 1; i < end; i++ {
		switch control(d.text.Lines[i]) {
		case modini.ControlNone:
		case modini.ControlIf:
			depth++
		case modini.ControlEndif:
			if depth == 0 {
				return i
			}
			depth--
		case modini.ControlElif, modini.ControlElse:
			if depth == 0 {
				return i
			}
		}
	}
	return end
}

func (d *Document) depth(start, at int) int {
	depth := 0
	for _, text := range d.text.Lines[start+1 : at] {
		if word := control(text); word == modini.ControlIf {
			depth++
		} else if word == modini.ControlEndif {
			depth--
		}
	}
	return depth
}

func (d *Document) branchCondition(start, at int) string {
	depth := 0
	for i := at - 1; i > start; i-- {
		word, condition := modini.Control(d.text.Lines[i])
		switch word {
		case modini.ControlNone:
		case modini.ControlEndif:
			depth++
		case modini.ControlIf:
			if depth == 0 {
				return condition
			}
			depth--
		case modini.ControlElif, modini.ControlElse:
			if depth == 0 {
				return condition
			}
		}
	}
	return ""
}

func (d *Document) Parts() []Part {
	resources := d.Resources()
	var parts []Part
	for s := range d.text.Sections() {
		id := strings.ToLower(s.Name)
		list := strings.HasPrefix(id, "commandlist")
		if !list && !strings.HasPrefix(id, "textureoverride") {
			continue
		}
		binds := d.indexBindings(s, resources)
		for n, bind := range binds {
			end := d.branchEnd(bind, s.End)
			if n+1 < len(binds) {
				end = min(end, binds[n+1])
			}
			_, index := KeyValue(d.text.Lines[bind])
			index = resources[strings.ToLower(index)].Name
			part := Part{
				Section: s.Name,
				Line:    bind + 1,
				Index:   index,
				start:   s.Header,
				top:     d.partTop(s.Header, bind),
				bind:    bind,
				end:     end,
				shared:  n+1 < len(binds),
			}
			name := strings.TrimPrefix(index, index[:len("resource")])
			part.Name = indexSuffixRE.ReplaceAllString(name, "$1")
			if list {
				part.Condition = d.branchCondition(s.Header, bind)
			}
			for i := bind; i < end; i++ {
				if key, _ := KeyValue(d.text.Lines[i]); key == "drawindexed" {
					part.draws = append(part.draws, i)
				}
			}
			part.Diffuse = d.partTexture(part, resources, "diffuse")

			base := strings.ToLower(strings.Join([]string{s.Name, index, part.Condition}, "\x00"))
			repeat := 0
			for _, other := range parts {
				if strings.HasPrefix(other.ID, base+"\x00") {
					repeat++
				}
			}
			part.ID = base + "\x00" + strconv.Itoa(repeat)
			parts = append(parts, part)
		}
	}
	return parts
}

// indexBindings lists the bindings that start a part. A binding deeper inside
// an if with no draw since the last one swaps the model of the same part.
func (d *Document) indexBindings(s modini.Span, resources map[string]Resource) []int {
	var binds []int
	for i := s.Header + 1; i < s.End; i++ {
		key, value := KeyValue(d.text.Lines[i])
		if key != "ib" {
			continue
		}
		if _, ok := resources[strings.ToLower(value)]; !ok {
			continue
		}
		if len(binds) > 0 {
			last := binds[len(binds)-1]
			drawn := slices.ContainsFunc(d.text.Lines[last:i], func(text string) bool {
				key, _ := KeyValue(text)
				return key == "drawindexed"
			})
			if !drawn && i < d.branchEnd(last, s.End) && d.depth(s.Header, i) > d.depth(s.Header, last) {
				continue
			}
		}
		binds = append(binds, i)
	}
	return binds
}

// partTop finds where the part's own lines begin, since some INIs bind the
// textures above the index buffer. Resets right after the previous part's
// draw belong to that part.
func (d *Document) partTop(start, bind int) int {
	top := bind
	previous := ""
	for top-1 > start {
		text := d.text.Lines[top-1]
		previous, _ = KeyValue(text)
		if control(text) != modini.ControlNone || previous == "ib" || previous == "drawindexed" {
			break
		}
		top--
	}
	if previous == "drawindexed" {
		for top < bind && resetRE.MatchString(d.text.Lines[top]) {
			top++
		}
	}
	return top
}

// partTexture finds a texture of the part by the word in its resource name:
// one the part binds, else one named after the part.
func (d *Document) partTexture(p Part, resources map[string]Resource, word string) string {
	seen := map[string]bool{}
	for _, text := range d.text.Lines[p.top:p.end] {
		key, value := KeyValue(text)
		number, ok := strings.CutPrefix(key, "ps-t")
		if slot, err := strconv.Atoi(number); !ok || err != nil || slot >= 60 || seen[key] {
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

// PartLines returns the text of the part's lines and how many if blocks each
// is nested in below the part itself.
func (d *Document) PartLines(p Part) (texts []string, nested []int) {
	base := d.depth(p.start, p.bind)
	for i := p.top; i < p.end; i++ {
		texts = append(texts, d.text.Lines[i])
		nested = append(nested, d.depth(p.start, i)-base)
	}
	return texts, nested
}

// RemovePartLines deletes the part's lines that match. Parts found earlier no
// longer describe the document afterwards.
func (d *Document) RemovePartLines(p Part, match func(text string) bool) {
	for i := p.end - 1; i >= p.top; i-- {
		if match(d.text.Lines[i]) {
			d.text.DeleteLines(i, i+1)
		}
	}
}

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
			after := p.draws[len(p.draws)-1] + 1
			for after < p.end && trailResetRE.MatchString(d.text.Lines[after]) {
				after++
			}
			d.insert(after, p.bind, []string{reset})
		}
		for at-1 > p.bind && isPreparation(d.text.Lines[at-1]) {
			at--
		}
	} else {
		for at-1 > p.bind {
			text := strings.TrimSpace(d.text.Lines[at-1])
			if text != "" && !strings.HasPrefix(text, ";") {
				break
			}
			at--
		}
	}
	for i := p.bind + 1; i < at; i++ {
		if stfixCallRE.MatchString(d.text.Lines[i]) {
			at = i
			break
		}
	}

	base := d.depth(p.start, p.bind)
	for at-1 > p.bind && d.depth(p.start, at) > base {
		at--
	}
	d.insert(at, p.bind, block)
}

// insert adds texts at a line with the indent of line like.
func (d *Document) insert(at, like int, texts []string) {
	indent := modini.LineIndent(d.text.Lines[like])
	indented := make([]string, len(texts))
	for i, text := range texts {
		indented[i] = indent + text
	}
	d.text.InsertLines(at, indented...)
}
