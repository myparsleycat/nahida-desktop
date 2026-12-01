package frameinterp

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/modmesh"
)

// iniFile is an INI 3DMigoto loads from the mod.
type iniFile struct {
	path, rel, dir string
	text           *lineText
	sections       []*iniSection
	resources      map[string]*resource
	clocks         map[string]*clock
	groups         []*group
	families       []*family
	refs           []*reference
	calls          *callGraph
	flow           *flow
}

type modINIs struct {
	root  string
	files []*iniFile
	// disabled holds the INIs 3DMigoto skips, read only for the files they
	// name, and replaced the paths of those that only work in place of a
	// loaded INI. keepAll is set when one of disabled could not be read.
	disabled []*iniFile
	replaced []string
	keepAll  bool
}

// loadMod reads the INIs of the mod at root. Those in files or folders
// named DISABLED* below root, which 3DMigoto skips, go to disabled, except
// the sources explicitly listed by a merged INI.
func loadMod(ctx context.Context, root string) (*modINIs, error) {
	release, err := diskio.AcquireDir(ctx, root)
	if err != nil {
		return nil, err
	}
	defer release()

	mod := &modINIs{root: root}
	var unreadable []string
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".ini") || !entry.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		disabled := slices.ContainsFunc(strings.Split(rel, string(filepath.Separator)), func(name string) bool {
			return strings.HasPrefix(strings.ToLower(name), "disabled")
		})
		text, err := readINIText(path)
		if disabled && text == nil {
			unreadable = append(unreadable, path)
			return nil
		}
		if errors.Is(err, errUTF16INI) {
			return infra.ContractError(ErrorUnsupportedINI + ":" + path)
		}
		if err != nil {
			return err
		}
		file := &iniFile{path: path, rel: filepath.ToSlash(rel), dir: filepath.Dir(path), text: text}
		file.sections = parseSections(text)
		file.resources = collectResources(text, file.sections)
		for _, r := range file.resources {
			r.path = resolveResourceFile(root, file.dir, r.filename)
		}
		if disabled {
			mod.disabled = append(mod.disabled, file)
		} else {
			mod.files = append(mod.files, file)
		}
		return nil
	})
	slices.SortFunc(mod.files, func(a, b *iniFile) int { return strings.Compare(a.rel, b.rel) })

	replaced := mergeSources(mod.files)
	mod.disabled = slices.DeleteFunc(mod.disabled, func(file *iniFile) bool {
		if replacesINI(replaced, file.path) {
			mod.replaced = append(mod.replaced, file.path)
			return true
		}
		return false
	})
	for _, path := range unreadable {
		if replacesINI(replaced, path) {
			mod.replaced = append(mod.replaced, path)
		} else {
			mod.keepAll = true
		}
	}
	return mod, err
}

func readINIText(path string) (*lineText, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseLineText(data)
}

// mergeSources lists the INIs named in the "; Merged Mod:" header comments
// that merge tools write, which they disable after merging.
func mergeSources(files []*iniFile) []string {
	var out []string
	for _, file := range files {
		for _, line := range file.text.lines {
			list, ok := strings.CutPrefix(strings.TrimSpace(line), "; Merged Mod:")
			if !ok {
				continue
			}
			for _, name := range strings.Split(list, ",") {
				name = strings.TrimSpace(strings.ReplaceAll(name, `\`, "/"))
				if name != "" {
					out = append(out, filepath.Join(file.dir, filepath.FromSlash(name)))
				}
			}
		}
	}
	return out
}

// replacesINI reports a disabled INI that names one of the replaced INIs
// once the DISABLED prefix of its file name is removed.
func replacesINI(replaced []string, path string) bool {
	name := filepath.Base(path)
	if !strings.HasPrefix(strings.ToLower(name), "disabled") {
		return false
	}
	enabled := filepath.Join(filepath.Dir(path), strings.TrimLeft(name[len("disabled"):], " _-"))
	return slices.ContainsFunc(replaced, func(other string) bool { return platform.SamePathFold(other, enabled) })
}

func resolveResourceFile(root, dir, filename string) string {
	filename = strings.Trim(strings.TrimSpace(filename), `"`)
	if filename == "" {
		return ""
	}
	abs := filepath.Join(dir, filepath.FromSlash(strings.ReplaceAll(filename, `\`, "/")))
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return ""
	}
	resolved, err := modmesh.ResolveResource(root, rel)
	if err != nil {
		return ""
	}
	return resolved
}

// reference is a resource name read by a statement outside the resource
// sections.
type reference struct {
	file    *iniFile
	section *iniSection
	line    int
	token   token
	key     string
	// group is the frame selection holding the statement, and slot the
	// differing token it is, if any.
	group *group
	slot  *slot
	// opaque marks a statement depending on a clock outside a valid group,
	// or in a section whose if blocks do not balance.
	opaque bool
}

func (r *reference) name() string { return resourceKey(r.token.text) }

func collectReferences(file *iniFile) []*reference {
	var refs []*reference
	slotAt := make(map[[2]int]*slot)
	for _, g := range file.groups {
		if g.reason != "" {
			continue
		}
		for _, s := range g.slots {
			for _, b := range g.branches {
				line := b.lines[s.position]
				slotAt[[2]int{line.line, line.tokens[s.token].start}] = s
			}
		}
	}
	groupAt := func(line int) *group {
		for _, g := range file.groups {
			if g.reason == "" && line >= g.first && line <= g.last {
				return g
			}
		}
		return nil
	}
	add := func(section *iniSection, line int, key string, opaque bool) {
		for _, tok := range tokenize(file.text.lines[line]) {
			if !isResourceToken(tok.text) {
				continue
			}
			g := groupAt(line)
			refs = append(refs, &reference{
				file: file, section: section, line: line, token: tok, key: key, group: g,
				slot: slotAt[[2]int{line, tok.start}], opaque: opaque && g == nil,
			})
		}
	}
	for _, section := range file.sections {
		if isResourceToken(section.name) {
			continue
		}
		if section.body == nil {
			for line := section.header + 1; line < section.end; line++ {
				if text := statementText(file.text.lines[line]); text != "" {
					add(section, line, (&statement{kind: statementPlain, text: text}).key(), true)
				}
			}
			continue
		}
		var visit func(body []*statement, clocky bool)
		visit = func(body []*statement, clocky bool) {
			for _, s := range body {
				if s.kind == statementPlain {
					add(section, s.line, s.key(), clocky)
					continue
				}
				for _, b := range s.branches {
					visit(b.body, clocky || mentionsClock(b.cond, file.clocks))
				}
			}
		}
		visit(section.body, false)
	}
	return refs
}

type familyRole int

const (
	roleOther familyRole = iota
	rolePosition
	roleIndex
	roleAttribute
)

func roleOf(key string) familyRole {
	switch {
	case key == "vb0" || key == `resource\srmi\positionbuffer`:
		return rolePosition
	case key == "ib":
		return roleIndex
	case key == `resource\srmi\blendbuffer` || vbKeyRE.MatchString(key):
		return roleAttribute
	}
	return roleOther
}

var vbKeyRE = regexp.MustCompile(`^vb[1-7]$`)

// family is a set of per-frame resources that load the same file in each
// frame, under one or several names (a Buffer and a StructuredBuffer of the
// same file, say).
type family struct {
	file  *iniFile
	clock *clock
	role  familyRole
	// paths holds the file of each frame.
	paths []string
	// variants holds the resource names of each frame, one list per name set.
	variants [][]string
	groups   []*group
	conflict bool
}

func (f *family) names() []string {
	var out []string
	for _, v := range f.variants {
		out = append(out, v...)
	}
	return out
}

func (f *family) member(name string) bool {
	key := resourceKey(name)
	for _, v := range f.variants {
		for _, n := range v {
			if resourceKey(n) == key {
				return true
			}
		}
	}
	return false
}

// buildFamilies groups the resource slots of the file's valid groups into
// families. A group naming a missing resource becomes invalid.
func buildFamilies(file *iniFile) []*family {
	var families []*family
	byPaths := make(map[string]*family)
	for _, g := range file.groups {
		for _, s := range g.slots {
			if g.reason != "" || s.kind != slotResource {
				continue
			}
			for _, name := range s.values {
				if r := file.resources[resourceKey(name)]; r == nil || r.path == "" {
					g.reason = ReasonResourceMissing
					break
				}
			}
		}
	}
	for _, g := range file.groups {
		if g.reason != "" {
			continue
		}
		for _, s := range g.slots {
			if s.kind != slotResource {
				continue
			}
			paths := make([]string, len(s.values))
			for index, name := range s.values {
				paths[index] = file.resources[resourceKey(name)].path
			}
			key := strings.ToLower(g.clock.variable + "|" + strings.Join(paths, "|"))
			f := byPaths[key]
			if f == nil {
				f = &family{file: file, clock: g.clock, role: roleOf(s.key), paths: paths}
				byPaths[key] = f
				families = append(families, f)
			}
			if role := roleOf(s.key); role != f.role {
				f.conflict = true
			}
			if !slices.ContainsFunc(
				f.variants,
				func(v []string) bool { return slices.EqualFunc(v, s.values, strings.EqualFold) },
			) {
				f.variants = append(f.variants, s.values)
			}
			if !slices.Contains(f.groups, g) {
				f.groups = append(f.groups, g)
			}
		}
	}
	return families
}

var (
	positionNameRE = regexp.MustCompile(`(?i)^resource(.+?)position(?:\.?\d+)?(?:cs)?$`)
	efmiFrameRE    = regexp.MustCompile(`(?i)^resource_?(component\d+)_vb\d+(?:_lod\d*)?$`)
	frameNameRE    = regexp.MustCompile(`(?i)^resource_?([a-z0-9_]*[a-z])_?\.?\d+$`)
	componentRE    = regexp.MustCompile(`(?i)^resource(.+?)(?:position|blend|texcoord)`)
	indexRestRE    = regexp.MustCompile(`(?i)^_?[a-z0-9_]*?ib(?:\.?\d+)?$`)
	attrRestRE     = regexp.MustCompile(`(?i)^_?(?:blend|texcoord|vb[1-9])(?:_lod\d*)?(?:\.?\d+)?(?:cs)?$`)
)

// positionComponent names the mesh a per-frame position resource belongs
// to. fallback is set when only the frame number marked the name, which says
// nothing about the names of the mesh's other buffers.
func positionComponent(name string) (label string, fallback bool) {
	if match := efmiFrameRE.FindStringSubmatch(name); match != nil {
		return match[1], false
	}
	if match := positionNameRE.FindStringSubmatch(name); match != nil {
		return strings.TrimSuffix(match[1], "_"), false
	}
	if match := frameNameRE.FindStringSubmatch(name); match != nil {
		return match[1], true
	}
	return "", false
}

// components lists the mesh names the file's resources use, longest first.
func components(file *iniFile) []string {
	set := make(map[string]bool)
	for _, r := range file.resources {
		if match := efmiFrameRE.FindStringSubmatch(r.name); match != nil {
			set[strings.ToLower(match[1])] = true
		} else if match := componentRE.FindStringSubmatch(r.name); match != nil {
			set[strings.ToLower(strings.TrimSuffix(match[1], "_"))] = true
		}
	}
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	slices.SortFunc(out, longestFirst)
	return out
}

func longestFirst(a, b string) int {
	if len(a) != len(b) {
		return len(b) - len(a)
	}
	return strings.Compare(a, b)
}

// componentOf names the mesh of an index or attribute resource: the longest
// component whose name it extends with an index or attribute suffix.
func componentOf(name string, comps []string, role familyRole) string {
	lower := strings.ToLower(name)
	for _, comp := range comps {
		prefix := "resource" + comp
		rest, ok := strings.CutPrefix(lower, prefix)
		if !ok {
			continue
		}
		switch role {
		case roleIndex:
			if indexRestRE.MatchString(rest) {
				return comp
			}
		case roleAttribute:
			if attrRestRE.MatchString(rest) {
				return comp
			}
		case roleOther, rolePosition:
		}
	}
	return ""
}

// part is an index or attribute buffer of a track: per-frame from a family,
// or one resource every frame uses.
type part struct {
	elements int
	family   *family
	// static is the resource of a part every frame shares.
	static *resource
	name   string
	stride int
	format string
}

func (p *part) path(frame int) string {
	if p.family != nil {
		return p.family.paths[frame]
	}
	return p.static.path
}

// resources returns the part's resource sections; the first is the one a
// rewritten part keeps.
func (p *part) resources() []*resource {
	if p.static != nil {
		return []*resource{p.static}
	}
	var out []*resource
	for _, v := range p.family.variants {
		out = append(out, p.family.file.resources[resourceKey(v[0])])
	}
	return out
}

// track is one mesh whose frames convert.
type track struct {
	id   string
	comp string
	// label is comp as the mod spells it, for generated names.
	label    string
	file     *iniFile
	clock    *clock
	position *family
	layout   recordLayout
	indices  []*part
	attrs    []*part
	// counts holds the vertex count of each frame.
	counts []int
	// identity is set when every frame indexes the same vertices, so the mesh
	// keeps its vertex order and the other buffers stay as they are.
	identity bool
	unify    *unified
	warnings []string
	// overrides are the lines of override_vertex_count for the mesh, and
	// countLines the vertex count lines the converter raises. countAlts
	// holds, for each count line that holds the count its frames share, the
	// resources the line's binding may name there.
	overrides  []int
	countLines []int
	countAlts  map[int][]string
}

type recordLayout struct {
	kind   string
	stride int
	// normal and tangents are word offsets, -1 or empty when absent.
	normal   int
	tangents []int
}

const (
	layoutRecords = "records"
	layoutEFMI    = "efmi"
)

func recordLayoutFor(importer string, stride int) (recordLayout, bool) {
	if strings.EqualFold(importer, "EFMI") {
		return recordLayout{kind: layoutEFMI, stride: 16, normal: 3}, stride == 16
	}
	switch stride {
	case 24:
		return recordLayout{kind: layoutRecords, stride: 24, normal: 3}, true
	case 40:
		return recordLayout{kind: layoutRecords, stride: 40, normal: 3, tangents: []int{6}}, true
	case 56:
		return recordLayout{kind: layoutRecords, stride: 56, normal: 3, tangents: []int{6, 10}}, true
	}
	return recordLayout{}, false
}

// discover finds the tracks of the mod and the parts that keep swapping
// frames.
func discover(mod *modINIs, importer string) ([]*track, []Kept) {
	var tracks []*track
	var kept []Kept
	for _, file := range mod.files {
		clocks, clockKept := findClocks(file, mod.files)
		kept = append(kept, clockKept...)
		file.clocks = make(map[string]*clock, len(clocks))
		for _, c := range clocks {
			file.clocks[c.variable] = c
		}
		if len(clocks) == 0 {
			continue
		}
		for _, section := range file.sections {
			if section.body == nil && sectionMentionsClock(file, section) {
				kept = append(kept, Kept{Part: file.rel + ": [" + section.name + "]", Reason: ReasonUnbalancedSection})
				continue
			}
			if section.body != nil {
				file.groups = append(file.groups, findGroups(file, section, file.clocks)...)
			}
		}
		families := settleFamilies(file)
		file.families = families
		file.refs = collectReferences(file)
		for _, g := range file.groups {
			if g.reason != "" {
				kept = append(kept, Kept{
					Part:   fmt.Sprintf("%s: [%s] line %d", file.rel, g.section.name, g.first+1),
					Reason: g.reason,
				})
			}
		}
		comps := components(file)
		for _, f := range families {
			if f.role != rolePosition {
				continue
			}
			t, reason, detail := newTrack(mod, file, f, families, comps, importer)
			if reason != "" {
				kept = append(kept, Kept{Part: file.rel + ": " + f.variants[0][0], Reason: reason, Detail: detail})
				continue
			}
			tracks = append(tracks, t)
		}
	}
	assignTrackIDs(tracks)
	return tracks, kept
}

func sectionMentionsClock(file *iniFile, section *iniSection) bool {
	for line := section.header + 1; line < section.end; line++ {
		if mentionsClock(statementText(file.text.lines[line]), file.clocks) {
			return true
		}
	}
	return false
}

// settleFamilies builds the file's families, then invalidates each group
// whose differing vertex counts match no position family in it, until no
// group changes.
func settleFamilies(file *iniFile) []*family {
	for {
		families := buildFamilies(file)
		changed := false
		for _, g := range file.groups {
			if g.reason != "" {
				continue
			}
			for _, s := range g.slots {
				if s.kind == slotLiteral && literalTrack(g, s, families) == nil {
					g.reason = ReasonVertexCountUnmatched
					changed = true
					break
				}
			}
		}
		if !changed {
			return families
		}
	}
}

// literalTrack returns the position family of g whose per-frame vertex
// counts the literal slot holds.
func literalTrack(g *group, s *slot, families []*family) *family {
	for _, f := range families {
		if f.role != rolePosition || !slices.Contains(f.groups, g) {
			continue
		}
		stride := familyStride(f)
		if stride <= 0 {
			continue
		}
		matches := true
		for index, value := range s.values {
			count, err := strconv.Atoi(value)
			info, statErr := os.Stat(f.paths[index])
			if err != nil || statErr != nil || info.Size() != int64(count*stride) {
				matches = false
				break
			}
		}
		if matches {
			return f
		}
	}
	return nil
}

func familyStride(f *family) int {
	stride := 0
	for _, v := range f.variants {
		r := f.file.resources[resourceKey(v[0])]
		if r == nil || r.stride <= 0 || (stride != 0 && r.stride != stride) {
			return 0
		}
		stride = r.stride
	}
	return stride
}

func assignTrackIDs(tracks []*track) {
	reserved := make(map[string]bool, len(tracks))
	for _, t := range tracks {
		t.id = nonAlphaNumRE.ReplaceAllString(t.label, "")
		if t.id == "" {
			t.id = "Mesh"
		}
		reserved[strings.ToLower(t.id)] = true
	}

	nextSuffix := make(map[string]int)
	for _, t := range tracks {
		key := strings.ToLower(t.id)
		if nextSuffix[key] == 0 {
			nextSuffix[key] = 2
			continue
		}
		for {
			candidate := t.id + strconv.Itoa(nextSuffix[key])
			nextSuffix[key]++
			candidateKey := strings.ToLower(candidate)
			if !reserved[candidateKey] {
				reserved[candidateKey] = true
				t.id = candidate
				break
			}
		}
	}
}

var nonAlphaNumRE = regexp.MustCompile(`[^A-Za-z0-9]`)

// newTrack checks a position family and the buffers drawn with it, and
// returns the track or why it keeps swapping frames.
func newTrack(
	mod *modINIs,
	file *iniFile,
	position *family,
	families []*family,
	comps []string,
	importer string,
) (*track, string, string) {
	if position.conflict {
		return nil, ReasonRoleConflict, ""
	}
	label, fallback := "", false
	for _, name := range position.names() {
		c, byFrame := positionComponent(name)
		if c == "" || (label != "" && !strings.EqualFold(c, label)) {
			return nil, ReasonUnknownComponent, name
		}
		if label == "" {
			label = c
		}
		fallback = fallback || byFrame
	}
	comp := strings.ToLower(label)
	stride := familyStride(position)
	layout, ok := recordLayoutFor(importer, stride)
	if !ok {
		return nil, ReasonLayoutUnknown, fmt.Sprintf("stride %d", stride)
	}
	t := &track{comp: comp, label: label, file: file, clock: position.clock, position: position, layout: layout}
	for frame, path := range position.paths {
		info, err := os.Stat(path)
		if err != nil || info.Size()%int64(stride) != 0 || info.Size() == 0 {
			return nil, ReasonBufferSizeMismatch, fmt.Sprintf("frame %d: %s", position.clock.start+frame, path)
		}
		t.counts = append(t.counts, int(info.Size()/int64(stride)))
	}

	for _, r := range file.refs {
		if !position.member(r.token.text) {
			continue
		}
		if r.slot == nil || roleOf(r.slot.key) != rolePosition {
			return nil, ReasonPositionConsumed, fmt.Sprintf("[%s] line %d", r.section.name, r.line+1)
		}
	}

	shares := func(f *family) bool {
		for _, g := range f.groups {
			if slices.Contains(position.groups, g) {
				return true
			}
		}
		return false
	}
	for _, f := range families {
		if f == position || f.clock != position.clock || (f.role != roleIndex && f.role != roleAttribute) {
			continue
		}
		if !shares(f) && (fallback || componentOf(f.variants[0][0], comps, f.role) != comp) {
			continue
		}
		if f.conflict {
			return nil, ReasonRoleConflict, f.variants[0][0]
		}
		p := &part{family: f, name: f.variants[0][0]}
		if reason, detail := t.checkPart(p, f.role); reason != "" {
			return nil, reason, detail
		}
		if f.role == roleIndex {
			t.indices = append(t.indices, p)
		} else {
			t.attrs = append(t.attrs, p)
		}
	}
	seen := make(map[string]bool)
	var scope map[*iniSection]bool
	if fallback {
		scope = t.drawScope()
	}
	for _, r := range file.refs {
		role := roleOf(r.key)
		if r.slot != nil || r.opaque || (role != roleIndex && role != roleAttribute) || seen[r.name()] {
			continue
		}
		owned := componentOf(r.token.text, comps, role) == comp
		if fallback {
			owned = scope[r.section]
		}
		if !owned || inFamilies(families, r.token.text) {
			continue
		}
		seen[r.name()] = true
		res := file.resources[r.name()]
		if res == nil {
			// 3DMigoto drops a statement naming an undefined resource when it loads the INI.
			continue
		}
		if res.path == "" {
			return nil, ReasonResourceMissing, r.token.text
		}
		p := &part{static: res, name: res.name}
		if reason, detail := t.checkPart(p, role); reason != "" {
			return nil, reason, detail
		}
		if role == roleIndex {
			t.indices = append(t.indices, p)
		} else {
			t.attrs = append(t.attrs, p)
		}
	}
	slices.SortFunc(
		t.indices,
		func(a, b *part) int { return strings.Compare(resourceKey(a.name), resourceKey(b.name)) },
	)
	slices.SortFunc(t.attrs, func(a, b *part) int { return strings.Compare(resourceKey(a.name), resourceKey(b.name)) })

	if reason, detail := t.checkReferences(mod); reason != "" {
		return nil, reason, detail
	}
	t.identity = !slices.ContainsFunc(t.indices, func(p *part) bool { return p.family != nil }) && allEqual(t.counts)
	if !t.identity && len(t.indices) == 0 {
		return nil, ReasonNoIndexBuffer, ""
	}
	t.overrides = vertexCountOverrides(file, comp)
	return t, "", ""
}

func inFamilies(families []*family, name string) bool {
	return slices.ContainsFunc(families, func(f *family) bool { return f.member(name) })
}

func allEqual(values []int) bool {
	for _, v := range values {
		if v != values[0] {
			return false
		}
	}
	return true
}

// checkPart checks a part's buffers hold one element per vertex of each
// frame, for an attribute, or a whole number of indices in one format.
func (t *track) checkPart(p *part, role familyRole) (string, string) {
	rs := p.resources()
	p.stride, p.format = rs[0].stride, rs[0].format
	for _, r := range rs[1:] {
		if role == roleIndex && !strings.EqualFold(r.format, p.format) {
			return ReasonIndexFormatUnsupported, r.name
		}
	}
	if role == roleIndex {
		size := indexSize(p.format)
		if size == 0 {
			return ReasonIndexFormatUnsupported, p.name
		}
		p.stride = size
	}
	if p.stride <= 0 {
		return ReasonLayoutUnknown, p.name
	}
	var first int64 = -1
	for frame := range t.counts {
		info, err := os.Stat(p.path(frame))
		if err != nil || info.Size()%int64(p.stride) != 0 {
			return ReasonBufferSizeMismatch, p.path(frame)
		}
		elements := info.Size() / int64(p.stride)
		switch {
		case role == roleAttribute && elements != int64(t.counts[frame]):
			return ReasonAttributeCountMismatch, fmt.Sprintf("%s frame %d", p.name, t.clock.start+frame)
		case role == roleIndex && first >= 0 && elements != first:
			return ReasonTopologyVaries, fmt.Sprintf("%s frame %d", p.name, t.clock.start+frame)
		}
		first = elements
	}
	p.elements = int(first)
	return "", ""
}

func indexSize(format string) int {
	switch strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(format), "DXGI_FORMAT_")) {
	case "R32_UINT":
		return 4
	case "R16_UINT":
		return 2
	}
	return 0
}

// deletedNames lists the resources the converter removes for the track:
// every frame of its position, and every frame but the first of its other
// per-frame buffers, whose first frame it refills.
func (t *track) deletedNames() []string {
	out := t.position.names()
	for _, p := range append(slices.Clone(t.indices), t.attrs...) {
		if p.family == nil {
			continue
		}
		for _, v := range p.family.variants {
			out = append(out, v[1:]...)
		}
	}
	return out
}

// checkReferences checks every statement reading the track's index and
// attribute resources binds them for a draw, and that no other INI of the
// mod names any resource of the track.
func (t *track) checkReferences(mod *modINIs) (string, string) {
	names := make(map[string]bool)
	for _, n := range t.position.names() {
		names[resourceKey(n)] = true
	}
	for _, p := range append(slices.Clone(t.indices), t.attrs...) {
		for _, r := range p.resources() {
			names[r.key] = true
		}
		if p.family != nil {
			for _, n := range p.family.names() {
				names[resourceKey(n)] = true
			}
		}
	}
	for _, r := range t.file.refs {
		if !names[r.name()] || t.position.member(r.token.text) {
			continue
		}
		role := roleOf(r.key)
		perFrame := r.slot == nil && t.familyMember(r.token.text)
		if r.opaque || perFrame || (r.slot == nil && role != roleIndex && role != roleAttribute) {
			return ReasonUnsupportedReference, fmt.Sprintf("[%s] line %d", r.section.name, r.line+1)
		}
	}
	for _, other := range mod.files {
		if other == t.file {
			continue
		}
		for line, raw := range other.text.lines {
			for _, tok := range tokenize(raw) {
				lower := strings.ToLower(tok.text)
				for name := range names {
					if lower == name || strings.HasSuffix(lower, `\`+strings.TrimPrefix(name, "resource")) {
						return ReasonExternalReference, fmt.Sprintf("%s line %d", other.rel, line+1)
					}
				}
			}
		}
	}
	return "", ""
}

// familyMember reports a frame of one of the track's per-frame index or
// attribute buffers. Read outside the frame selection, it would draw the
// converted buffer with indices it was not made for, or a removed frame.
func (t *track) familyMember(name string) bool {
	return slices.ContainsFunc(append(slices.Clone(t.indices), t.attrs...), func(p *part) bool {
		return p.family != nil && p.family.member(name)
	})
}

// vertexCountOverrides returns the override_vertex_count lines of the
// sections that raise the mesh's vertex limit.
func vertexCountOverrides(file *iniFile, comp string) []int {
	var lines []int
	for _, section := range file.sections {
		lower := strings.ToLower(section.name)
		if lower != "textureoverride"+comp+"draw" && lower != "textureoverride"+comp+"vertexlimitraise" {
			continue
		}
		walk(section.body, func(s *statement) {
			if s.key() == "override_vertex_count" {
				if _, err := strconv.Atoi(s.value()); err == nil {
					lines = append(lines, s.line)
				}
			}
		})
	}
	return lines
}
