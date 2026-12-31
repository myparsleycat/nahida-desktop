package computeanim

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/tools/frameswap"
)

type iniFile struct {
	*frameswap.File
	mod      *modINIs
	families []*family
	calls    *callGraph
	flow     *flow
}

type modINIs struct {
	*frameswap.Mod
	files    []*iniFile
	commands map[string]commandTarget
	effects  map[string]commandEffects
}

func loadMod(ctx context.Context, root string) (*modINIs, error) {
	mod, err := frameswap.Load(ctx, root)
	if err != nil {
		if pathErr, ok := errors.AsType[*fs.PathError](err); ok && errors.Is(pathErr, modini.ErrUTF16) {
			return nil, infra.ContractError(ErrorUnsupportedINI + ":" + pathErr.Path)
		}
		return nil, err
	}
	wrapped := &modINIs{
		Mod:      mod,
		files:    make([]*iniFile, 0, len(mod.Files)),
		commands: make(map[string]commandTarget),
		effects:  make(map[string]commandEffects),
	}
	for _, file := range mod.Files {
		entry := &iniFile{File: file, mod: wrapped}
		wrapped.files = append(wrapped.files, entry)
		wrapped.indexCommands(entry)
	}
	return wrapped, nil
}

// literalKeys are the keys whose first value may differ between frames when
// it is the frame's vertex count.
var literalKeys = map[string]bool{
	"draw":                  true,
	"drawinstanced":         true,
	`$\srmi\vertex_count`:   true,
	`$\srmi\vertcount`:      true,
	"override_vertex_count": true,
}

type familyRole int

const (
	roleOther familyRole = iota
	rolePosition
	roleIndex
	roleAttribute
)

func roleOf(key string) familyRole {
	slot, binds := bindingKeys[key]
	switch {
	case key == "vb0" || key == `resource\srmi\positionbuffer`:
		return rolePosition
	case key == "ib":
		return roleIndex
	case key == `resource\srmi\blendbuffer` || binds && slot >= uvSlot:
		return roleAttribute
	}
	return roleOther
}

// family is a set of per-frame resources that load the same file in each
// frame, under one or several names (a Buffer and a StructuredBuffer of the
// same file, say).
type family struct {
	file  *iniFile
	clock *frameswap.Clock
	role  familyRole
	// paths holds the file of each frame.
	paths []string
	// variants holds the resource names of each frame, one list per name set.
	variants       [][]string
	groups         []*frameswap.Group
	conflict       bool
	sharedTexcoord string
}

func (f *family) names() []string {
	var out []string
	for _, v := range f.variants {
		out = append(out, v...)
	}
	return out
}

func (f *family) member(name string) bool {
	key := frameswap.ResourceKey(name)
	for _, v := range f.variants {
		for _, n := range v {
			if frameswap.ResourceKey(n) == key {
				return true
			}
		}
	}
	return false
}

// buildFamilies groups the resource slots of the file's valid groups into
// families.
func buildFamilies(file *iniFile) []*family {
	var families []*family
	byPaths := make(map[string]*family)
	for _, g := range file.Groups {
		if g.Reason != "" {
			continue
		}
		for _, s := range g.Slots {
			if s.Kind != frameswap.SlotResource {
				continue
			}
			paths := make([]string, len(s.Values))
			for index, name := range s.Values {
				paths[index] = file.Resources[frameswap.ResourceKey(name)].Path
			}
			key := strings.ToLower(g.Clock.Variable + "|" + strings.Join(paths, "|"))
			f := byPaths[key]
			if f == nil {
				f = &family{file: file, clock: g.Clock, role: roleOf(s.Key), paths: paths}
				byPaths[key] = f
				families = append(families, f)
			}
			if role := roleOf(s.Key); role != f.role {
				f.conflict = true
			}
			if !slices.ContainsFunc(
				f.variants,
				func(v []string) bool { return slices.EqualFunc(v, s.Values, strings.EqualFold) },
			) {
				f.variants = append(f.variants, s.Values)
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
	texcoordNameRE = regexp.MustCompile(`(?i)^resource.+?texcoord(?:_lod\d*)?(?:\.?\d+)?$`)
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

func (f *family) positionLabel() (label string, fallback bool, invalid string) {
	for _, name := range f.names() {
		c, byFrame := positionComponent(name)
		if c == "" || (label != "" && !strings.EqualFold(c, label)) {
			return "", true, name
		}
		if label == "" {
			label = c
		}
		fallback = fallback || byFrame
	}
	return label, fallback, ""
}

// components lists the mesh names the file's resources use, longest first.
func components(file *iniFile) []string {
	set := make(map[string]bool)
	for _, r := range file.Resources {
		if match := efmiFrameRE.FindStringSubmatch(r.Name); match != nil {
			set[strings.ToLower(match[1])] = true
		} else if match := componentRE.FindStringSubmatch(r.Name); match != nil {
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
	outputStem         string
	changesStaticOrder bool
	texcoordBinding    *frameswap.Reference
	attributeFrames    []int // First frame with the same remapped records, when the attribute varies.
	elements           int
	family             *family
	// static is the resource of a part every frame shares.
	static *frameswap.Resource
	name   string
	stride int
	format string
}

func (p *part) path(frame int) string {
	if p.family != nil {
		return p.family.paths[frame]
	}
	return p.static.Path
}

func (p *part) sourceCount(vertices int) int {
	if p.static != nil {
		return p.elements
	}
	return vertices
}

// Unified tracks rewrite the first resource of each variant. Accumulator
// tracks use every frame's original binding.
func (p *part) resources() []*frameswap.Resource {
	if p.static != nil {
		return []*frameswap.Resource{p.static}
	}
	var out []*frameswap.Resource
	for _, v := range p.family.variants {
		if p.family.clock.Accumulator == nil {
			v = v[:1]
		}
		for _, name := range v {
			out = append(out, p.family.file.Resources[frameswap.ResourceKey(name)])
		}
	}
	return out
}

// track is one mesh whose frames convert.
type track struct {
	importer string
	shader   []byte
	id       string
	comp     string
	// label is comp as the mod spells it, for generated names.
	label    string
	mod      *modINIs
	file     *iniFile
	clock    *frameswap.Clock
	position *family
	layout   recordLayout
	indices  []*part
	attrs    []*part
	// counts holds the vertex count of each frame.
	counts []int
	// identity is set when every frame indexes the same vertices, so the mesh
	// keeps its vertex order.
	identity      bool
	unify         *unified
	motion        []motionStep
	motionSources map[string][sha256.Size]byte
	warnings      []string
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
	packed bool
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

// packedPositionRecords reports 24-byte records whose position is a half4
// with w = 1. Such a record also holds a byte SNORM normal in word 2, half2
// texcoords in words 3 and 4, and a byte SNORM tangent in word 5.
func packedPositionRecords(data []byte) bool {
	if len(data) == 0 || len(data)%24 != 0 {
		return false
	}
	for offset := 6; offset < len(data); offset += 24 {
		if data[offset] != 0 || data[offset+1] != 0x3c {
			return false
		}
	}
	return true
}

// discover finds the tracks of the mod and the parts that keep swapping
// frames.
func discover(mod *modINIs, importer string) ([]*track, []Kept) {
	importer = strings.ToUpper(importer)
	// Importer texture helpers preserve the mesh bindings. Mod definitions take precedence.
	var textureCommands []string
	switch importer {
	case "ZZMI":
		textureCommands = []string{
			`commandlist\zzmi\settextures`,
			"commandlistskintexture",
			`commandlist\zzmiv1\skintexture`,
		}
	case "GIMI":
		textureCommands = []string{`commandlist\global\orfix\orfix`, `commandlist\global\orfix\nnfix`}
	}
	for _, command := range textureCommands {
		if _, defined := mod.commands[command]; !defined {
			mod.effects[command] = commandEffects{}
		}
	}
	var tracks []*track
	var kept []Kept
	for _, file := range mod.files {
		matches := frameswap.FindAnimationClocks(file.File, mod.Files)
		if importer == "GIMI" {
			matches.AddAccumulators(file.File, mod.Files)
		}
		clocks, rejected := matches.Resolve(counterPhaseRejection)
		kept = appendKept(kept, rejected)
		file.Clocks = make(map[string]*frameswap.Clock, len(clocks))
		for _, c := range clocks {
			file.Clocks[c.Variable] = c
		}
		if len(clocks) == 0 {
			continue
		}
		for _, section := range file.Sections {
			groups, rejected := frameswap.FindGroups(file.File, section, file.Clocks, meshLiteral)
			file.Groups = append(file.Groups, groups...)
			kept = appendKept(kept, rejected)
		}
		families := settleFamilies(file, importer)
		file.families = families
		file.Refs = frameswap.CollectReferences(file.File)
		for _, g := range file.Groups {
			if g.Reason != "" {
				kept = append(kept, Kept(g.Rejection()))
			}
		}
		comps := components(file)
		parts := meshParts(mod, file, comps, supportsFrameTexcoords(importer))
		for _, f := range families {
			if f.role != rolePosition {
				continue
			}
			t, reason, detail := newTrack(mod, file, f, parts[f], comps, importer)
			if reason != "" {
				kept = append(kept, Kept{Part: file.Rel + ": " + f.variants[0][0], Reason: reason, Detail: detail})
				continue
			}
			tracks = append(tracks, t)
		}
	}
	assignTrackIDs(tracks)
	return tracks, kept
}

func appendKept(kept []Kept, rejected []frameswap.Rejection) []Kept {
	for _, r := range rejected {
		kept = append(kept, Kept(r))
	}
	return kept
}

func meshLiteral(key string, token int) bool {
	key, operand := countOperand(key)
	return literalKeys[key] && token == operand
}

// GIMI selects vb0 and draws the same mesh with vb1 in separate overrides.
// Tie the draw count to the position family before checking literal slots.
func linkBlendGroups(file *iniFile, families []*family) {
	calls := file.callGraph()
	for _, pos := range families {
		if pos.role != rolePosition || pos.clock.Accumulator != nil {
			continue
		}
		label, fallback, invalid := pos.positionLabel()
		if fallback || invalid != "" {
			continue
		}
		label = strings.ToLower(label)
		prefix := "textureoverride" + label
		position, blend := calls.byName[prefix+"position"], calls.byName[prefix+"blend"]
		if calls.hashed[position] == "" || calls.hashed[blend] == "" || calls.hashed[position] == calls.hashed[blend] ||
			!callerScope(file, pos.groups)[position] {
			continue
		}
		left, right := file.overrideGuard(position), file.overrideGuard(blend)
		if (left == nil) != (right == nil) || left != nil && !strings.EqualFold(left.Cond, right.Cond) {
			continue
		}
		for _, g := range file.Groups {
			if g.Reason != "" || g.Clock != pos.clock || slices.Contains(pos.groups, g) {
				continue
			}
			for _, slot := range g.Slots {
				if slot.Key == "vb1" && slot.Kind == frameswap.SlotResource &&
					strings.HasPrefix(strings.ToLower(slot.Values[0]), "resource"+label+"blend") &&
					callerScope(file, []*frameswap.Group{g})[blend] {
					pos.groups = append(pos.groups, g)
					break
				}
			}
		}
	}
}

// Discard selections with unexplained vertex counts until the remaining
// groups agree on which position families they select.
func settleFamilies(file *iniFile, importer string) []*family {
	for {
		families := buildFamilies(file)
		if importer == "GIMI" {
			linkBlendGroups(file, families)
		}
		changed := false
		for _, g := range file.Groups {
			if g.Reason != "" {
				continue
			}
			for _, s := range g.Slots {
				if s.Kind == frameswap.SlotLiteral && literalTrack(g, s, families) == nil {
					g.Reason = ReasonVertexCountUnmatched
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

// Accumulator tracks keep the original draw counts. A separate blend
// command can supply them if exactly one mesh matches every frame.
func literalTrack(g *frameswap.Group, s *frameswap.Slot, families []*family) *family {
	var owner *family
	for _, f := range families {
		if f.role != rolePosition || f.clock != g.Clock ||
			(g.Clock.Accumulator == nil && !slices.Contains(f.groups, g)) {
			continue
		}
		stride := familyStride(f)
		if stride <= 0 {
			continue
		}
		matches := true
		for index, value := range s.Values {
			count, err := strconv.Atoi(value)
			info, statErr := os.Stat(f.paths[index])
			if err != nil || statErr != nil || info.Size() != int64(count*stride) {
				matches = false
				break
			}
		}
		if matches {
			if g.Clock.Accumulator == nil {
				return f
			}
			if owner != nil {
				return nil
			}
			owner = f
		}
	}
	return owner
}

func familyStride(f *family) int {
	stride := 0
	for _, v := range f.variants {
		r := f.file.Resources[frameswap.ResourceKey(v[0])]
		if r == nil || r.Stride <= 0 || (stride != 0 && r.Stride != stride) {
			return 0
		}
		stride = r.Stride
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

func supportsFrameTexcoords(importer string) bool {
	return importer == "GIMI" || importer == "SRMI" || importer == "ZZMI"
}

// An INI resource has one filename, including when a mesh that keeps swapping
// frames also binds it. Collect its owners before rejecting any tracks.
func meshParts(mod *modINIs, file *iniFile, comps []string, frameTexcoords bool) map[*family][]*family {
	scopes := make(map[*family]map[*frameswap.Section]bool)
	for _, f := range file.families {
		if f.role == roleIndex || f.role == roleAttribute {
			scopes[f] = callerScope(file, f.groups)
		}
	}
	links := make(map[*family]map[*family]bool)
	linkOwners := make(map[*family]int)
	for _, pos := range file.families {
		if pos.role != rolePosition {
			continue
		}
		linked := make(map[*frameswap.Section]bool)
		for v := range callerScope(file, pos.groups) {
			if i := file.drawLink(v); i != nil {
				for section := range mod.drawLinkSide(file, i) {
					linked[section] = true
				}
			}
		}
		if len(linked) == 0 {
			continue
		}
		related := make(map[*family]bool)
		for f, scope := range scopes {
			if f.clock != pos.clock {
				continue
			}
			for section := range scope {
				if linked[section] {
					related[f] = true
					linkOwners[f]++
					break
				}
			}
		}
		links[pos] = related
	}

	parts := make(map[*family][]*family)
	owners := make(map[*family]*family)
	for _, pos := range file.families {
		if pos.role != rolePosition {
			continue
		}
		label, fallback, _ := pos.positionLabel()
		comp := strings.ToLower(label)
		for _, f := range file.families {
			if pos.clock != f.clock || (f.role != roleAttribute && f.role != roleIndex) {
				continue
			}
			sharesGroup := slices.ContainsFunc(f.groups, func(g *frameswap.Group) bool {
				return slices.Contains(pos.groups, g)
			})
			link := links[pos][f] && linkOwners[f] == 1
			if !sharesGroup && !link && (fallback || componentOf(f.variants[0][0], comps, f.role) != comp) {
				continue
			}
			parts[pos] = append(parts[pos], f)
			if _, seen := owners[f]; seen {
				owners[f] = nil
			} else {
				owners[f] = pos
			}
		}
	}
	if !frameTexcoords {
		return parts
	}
	texcoords := make(map[string]*family)
	for _, f := range file.families {
		for _, name := range f.names() {
			if !texcoordNameRE.MatchString(name) {
				continue
			}
			key := frameswap.ResourceKey(name)
			if prior := texcoords[key]; prior != nil && prior != f {
				prior.sharedTexcoord = name
				f.sharedTexcoord = name
			}
			if owners[f] == nil {
				f.sharedTexcoord = name
			}
			texcoords[key] = f
		}
	}
	if len(texcoords) > 0 {
		markSharedTexcoordBindings(mod, file, texcoords, owners)
	}
	return parts
}

func markSharedTexcoordBindings(mod *modINIs, file *iniFile, texcoords map[string]*family, owners map[*family]*family) {
	roots := make(map[*family]map[*frameswap.Section]bool)
	for _, owner := range owners {
		if owner == nil || roots[owner] != nil {
			continue
		}
		home := callerScope(file, owner.groups)
		roots[owner] = make(map[*frameswap.Section]bool)
		label, fallback, invalid := owner.positionLabel()
		if fallback || invalid != "" {
			continue
		}
		prefix := strings.ToLower("TextureOverride" + label)
		// Paired Position or Blend and Texcoord overrides can cover several hashes of one mesh.
		for name, section := range file.callGraph().byName {
			suffix, ok := strings.CutPrefix(name, prefix+"texcoord")
			if !ok || strings.Trim(suffix, "0123456789") != "" {
				continue
			}
			if home[file.callGraph().byName[prefix+"blend"+suffix]] ||
				home[file.callGraph().byName[prefix+"position"+suffix]] {
				roots[owner][section] = true
			}
		}
	}
	check := func(state bindingState) {
		uv := state.buffers[uvSlot]
		f := texcoords[frameswap.ResourceKey(uv)]
		if f == nil || f.sharedTexcoord != "" {
			return
		}
		pos := state.buffers[posSlot]
		owner := owners[f]
		if strings.HasPrefix(pos, unboundPrefix) && roots[owner][state.root] {
			return
		}
		if !owner.member(pos) {
			f.sharedTexcoord = f.variants[0][0]
		}
	}
	flow := file.bindingFlow()
	for _, section := range file.Sections {
		flow.visitSection(section, func(s *frameswap.Statement, bound bindings) {
			keys := strings.Fields(s.Key())
			if len(keys) > 0 && strings.HasPrefix(keys[len(keys)-1], "draw") {
				for state := range bound {
					check(state)
				}
			}
		})
		if file.callGraph().hashed[section] == "" {
			continue
		}
		peerDraw := false
		for otherFile, other := range mod.matchingOverrides(file, section) {
			if otherFile.canDraw(other) {
				peerDraw = true
				break
			}
		}
		for state := range flow.gameDrawBindings(section) {
			if !state.skip || peerDraw {
				check(state)
			}
		}
	}
}

// newTrack checks a position family and the buffers drawn with it, and
// returns the track or why it keeps swapping frames.
func newTrack(
	mod *modINIs,
	file *iniFile,
	position *family,
	parts []*family,
	comps []string,
	importer string,
) (*track, string, string) {
	if position.clock.UnknownInitialFrame {
		return nil, ReasonClockUnsupported, "unknown initial value of $" + position.clock.Variable
	}
	if position.conflict {
		return nil, ReasonRoleConflict, ""
	}
	label, fallback, invalid := position.positionLabel()
	if invalid != "" {
		return nil, ReasonUnknownComponent, invalid
	}
	comp := strings.ToLower(label)
	stride := familyStride(position)
	layout, ok := recordLayoutFor(importer, stride)
	if !ok {
		return nil, ReasonLayoutUnknown, fmt.Sprintf("stride %d", stride)
	}
	t := &track{
		importer: importer,
		comp:     comp,
		label:    label,
		file:     file,
		mod:      mod,
		clock:    position.clock,
		position: position,
		layout:   layout,
	}
	for frame, path := range position.paths {
		info, err := os.Stat(path)
		if err != nil || info.Size()%int64(stride) != 0 || info.Size() == 0 {
			return nil, ReasonBufferSizeMismatch, fmt.Sprintf("frame %d: %s", position.clock.Start+frame, path)
		}
		t.counts = append(t.counts, int(info.Size()/int64(stride)))
	}

	for _, r := range file.Refs {
		if !position.member(r.Token.Text) {
			continue
		}
		if r.Slot == nil || roleOf(r.Slot.Key) != rolePosition {
			return nil, ReasonPositionConsumed, fmt.Sprintf("[%s] line %d", r.Section.Name, r.Line+1)
		}
	}

	for _, f := range parts {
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
	var scope map[*frameswap.Section]bool
	if fallback {
		scope = t.drawScope()
	}
	for _, r := range file.Refs {
		role := roleOf(r.Key)
		if r.Slot != nil || r.Opaque || (role != roleIndex && role != roleAttribute) || seen[r.Name()] {
			continue
		}
		owned := componentOf(r.Token.Text, comps, role) == comp
		if fallback {
			owned = scope[r.Section]
		}
		if !owned || inFamilies(file.families, r.Token.Text) {
			continue
		}
		seen[r.Name()] = true
		res := file.Resources[r.Name()]
		if res == nil {
			// 3DMigoto drops a statement naming an undefined resource when it loads the INI.
			continue
		}
		if res.Path == "" {
			return nil, ReasonResourceMissing, r.Token.Text
		}
		p := &part{static: res, name: res.Name}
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
		func(a, b *part) int {
			return strings.Compare(frameswap.ResourceKey(a.name), frameswap.ResourceKey(b.name))
		},
	)
	slices.SortFunc(t.attrs, func(a, b *part) int {
		return strings.Compare(frameswap.ResourceKey(a.name), frameswap.ResourceKey(b.name))
	})

	if reason, detail := t.checkReferences(mod); reason != "" {
		return nil, reason, detail
	}
	t.identity = !slices.ContainsFunc(t.indices, func(p *part) bool { return p.family != nil }) && allEqual(t.counts)
	if !t.identity && len(t.indices) == 0 {
		return nil, ReasonNoIndexBuffer, ""
	}
	t.overrides = vertexCountOverrides(file, comp, importer == "SRMI")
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

// A shared ZZMI vb1 can cover the largest frame even when another frame
// merges vertices. Only a dedicated binding can follow the remapped order.
func (t *track) sharedTexcoord(p *part) *frameswap.Reference {
	if t.importer != "ZZMI" || p.static == nil || !texcoordNameRE.MatchString(p.name) ||
		!strings.EqualFold(p.static.Typ, "Buffer") || p.static.Format != "" || p.static.Array != "" {
		return nil
	}
	var binding *frameswap.Reference
	for _, r := range t.file.Refs {
		if r.Name() != p.static.Key {
			continue
		}
		calls := t.file.callGraph()
		if binding != nil || r.Key != "vb1" || r.Group != nil || !t.componentHook(r.Section, "texcoord") ||
			calls.hashed[r.Section] == "" || len(calls.callers[r.Section]) != 0 {
			return nil
		}
		for _, s := range r.Section.Body {
			if s.Key() != "hash" && (s.Line != r.Line || !strings.EqualFold(s.Value(), p.name)) {
				return nil
			}
		}
		binding = r
	}
	return binding
}

func (t *track) checkPart(p *part, role familyRole) (string, string) {
	rs := p.resources()
	p.stride, p.format = rs[0].Stride, rs[0].Format
	for _, r := range rs[1:] {
		if role == roleIndex && !strings.EqualFold(r.Format, p.format) {
			return ReasonIndexFormatUnsupported, r.Name
		}
		if role == roleAttribute && t.clock.Accumulator != nil && r.Stride != p.stride {
			return ReasonLayoutUnknown, r.Name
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
	for frame, count := range t.counts {
		if frame == 0 || p.family != nil {
			info, err := os.Stat(p.path(frame))
			if err != nil || info.Size()%int64(p.stride) != 0 {
				return ReasonBufferSizeMismatch, p.path(frame)
			}
			elements := int(info.Size() / int64(p.stride))
			if role == roleIndex && frame > 0 && elements != p.elements && t.clock.Accumulator == nil {
				return ReasonTopologyVaries, fmt.Sprintf("%s frame %d", p.name, t.clock.Start+frame)
			}
			p.elements = elements
		}
		if role == roleAttribute && p.elements != count {
			p.texcoordBinding = t.sharedTexcoord(p)
			if p.texcoordBinding == nil || p.elements != maxInt(t.counts) {
				return ReasonAttributeCountMismatch, fmt.Sprintf("%s frame %d", p.name, t.clock.Start+frame)
			}
			break
		}
	}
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
// all positions and the redundant resources of parts collapsed to one buffer.
func (t *track) deletedNames() []string {
	if t.clock.Accumulator != nil {
		return nil
	}
	out := t.position.names()
	for _, p := range append(slices.Clone(t.indices), t.attrs...) {
		if p.family == nil || p.attributeFrames != nil {
			continue
		}
		for _, v := range p.family.variants {
			for _, name := range v[1:] {
				if !strings.EqualFold(name, v[0]) {
					out = append(out, name)
				}
			}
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
		names[frameswap.ResourceKey(n)] = true
	}
	for _, p := range append(slices.Clone(t.indices), t.attrs...) {
		if p.static != nil {
			names[p.static.Key] = true
			continue
		}
		for _, n := range p.family.names() {
			names[frameswap.ResourceKey(n)] = true
		}
	}
	for _, r := range t.file.Refs {
		if !names[r.Name()] || t.position.member(r.Token.Text) {
			continue
		}
		role := roleOf(r.Key)
		perFrame := r.Slot == nil && t.familyMember(r.Token.Text)
		if r.Opaque || perFrame || (r.Slot == nil && role != roleIndex && role != roleAttribute) {
			return ReasonUnsupportedReference, fmt.Sprintf("[%s] line %d", r.Section.Name, r.Line+1)
		}
	}
	for _, other := range mod.files {
		if other == t.file {
			continue
		}
		for line, raw := range other.Text.Lines {
			for _, tok := range frameswap.Tokenize(raw) {
				lower := strings.ToLower(tok.Text)
				for name := range names {
					// An INI that declares a resource of the same name binds its own.
					if lower == name && other.Resources[name] == nil ||
						strings.HasSuffix(lower, `\`+strings.TrimPrefix(name, "resource")) {
						return ReasonExternalReference, fmt.Sprintf("%s line %d", other.Rel, line+1)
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
func vertexCountOverrides(file *iniFile, comp string, srmi bool) []int {
	var lines []int
	for _, section := range file.Sections {
		suffix, ok := strings.CutPrefix(strings.ToLower(section.Name), "textureoverride"+comp)
		matched := suffix == "draw" || suffix == "vertexlimitraise" || srmi && suffix == "vertexlimitdraw"
		if !ok || !matched {
			continue
		}
		modini.Walk(section.Body, func(s *frameswap.Statement) {
			if s.Key() == "override_vertex_count" {
				if _, err := strconv.Atoi(s.Value()); err == nil {
					lines = append(lines, s.Line)
				}
			}
		})
	}
	return lines
}
