package modelviewer

import (
	"context"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/platform"
)

// Imported filters carry modelViewerForeignSectionPrefix before the original name.
var zzmiFilterNameRE = regexp.MustCompile(`(?i)^(__[0-9]+_\w*__)?xxmidhash([0-9]+)$`)

type zzmiFilterSlot struct {
	color string
	index int
}

type zzmiFilterSlots map[string]zzmiFilterSlot

// Both light and material use BC6H. Only their position within the same
// numbered group distinguishes them.
var zzmiFilterLayout = [...]struct{ format, role string }{
	{"BC7_UNORM_SRGB", "diffuse"},
	{"R8G8B8A8_UNORM", "normal_map"},
	{"BC6H_UF16", "light_map"},
	{"BC6H_UF16", "material_map"},
}

func collectZZMIFilterSlots(sections []modINISection) zzmiFilterSlots {
	type filterID struct {
		prefix string
		number uint64
	}
	filters := make(map[filterID]modINISection)
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "Filter") {
			continue
		}
		match := zzmiFilterNameRE.FindStringSubmatch(section.Name)
		if match == nil {
			continue
		}
		number, err := strconv.ParseUint(match[2], 10, 32)
		if err == nil {
			filters[filterID{strings.ToLower(match[1]), number}] = section
		}
	}

	var result zzmiFilterSlots
groups:
	for first := range filters {
		var slots [len(zzmiFilterLayout)]string
		for i, want := range zzmiFilterLayout {
			section := filters[filterID{first.prefix, first.number + uint64(i)}]
			if strings.TrimPrefix(strings.ToUpper(section.Value("match_format")), "DXGI_FORMAT_") != want.format {
				continue groups
			}
			slots[i] = "ps-t[" + strings.ToLower(section.Title()) + "]"
		}
		if result == nil {
			result = make(zzmiFilterSlots)
		}
		for i, slot := range slots {
			result[slot] = zzmiFilterSlot{slots[0], i}
		}
	}
	return result
}

func hasZZMIFilterDraw(ctx context.Context, scan modelViewerGeometryScan) bool {
	slots := collectZZMIFilterSlots(scan.sections)
	if len(slots) == 0 {
		return false
	}
	images := make(map[string]bool)
	for _, resource := range scan.resources {
		if hashImageExtRE.MatchString(resource.Filename) {
			images[modelViewerNormalizeKey(resource.Name)] = true
		}
	}
	variables := modelViewerConditionVariables{defaults: collectModelViewerDefaultVariables(scan.sections)}
	records, _, err := collectModelViewerSymbolicDrawRecords(ctx, scan.sections, variables, modelViewerZZMIProfile)
	if err != nil {
		return false
	}
	for _, record := range records {
		if len(record.slotTextures) < len(zzmiFilterLayout) {
			continue
		}
		d := newBindingDiagram()
		active := make(map[string][len(zzmiFilterLayout)]bindingCondition)
		for _, assignment := range record.slotTextures {
			if slot, ok := slots[assignment.role]; ok && images[modelViewerNormalizeKey(assignment.resource)] {
				group := active[slot.color]
				group[slot.index] = d.or(group[slot.index], d.compile(assignment.conditions))
				active[slot.color] = group
			}
		}
		for _, group := range active {
			scope := d.compile(record.conditions)
			for _, condition := range group {
				scope = d.and(scope, condition)
			}
			if scope != bindingFalse && d.err == nil {
				return true
			}
		}
	}
	return false
}

func filterBinding(target, value string) (string, string, bool) {
	name, closed := strings.CutSuffix(target[len("ps-t["):], "]")
	name = strings.TrimSpace(name)
	if !closed || name == "" || strings.ContainsAny(name, "[]") {
		return "", "", false
	}
	resource := modelViewerResourceToken(value)
	return "ps-t[" + name + "]", resource, resource != "" || strings.EqualFold(value, "null")
}

// Outside WWMI, filters only fill gaps left by the ordinary texture binders.
func (mesh *modelViewerDirectMesh) boundFilters() []modelViewerDirectTextureAssignment {
	if !mesh.wwmi {
		return nil
	}
	return mesh.filterTextures
}

func attachFilterTextures(
	meshes []modelViewerDirectMesh,
	sections []modINISection,
	zzmi bool,
	inspect func(string) *wwmiTextureHint,
) error {
	var colorFilters map[string]bool
	var slots zzmiFilterSlots
	for i := range meshes {
		mesh := &meshes[i]
		if len(mesh.filterTextures) == 0 {
			continue
		}
		if colorFilters == nil {
			if zzmi {
				slots = collectZZMIFilterSlots(sections)
			}
			colorFilters = make(map[string]bool)
			for _, section := range sections {
				if !strings.HasSuffix(strings.ToUpper(section.Value("match_format")), "_SRGB") {
					continue
				}
				name := section.Header + section.Name
				if section.Header == section.Name && !strings.EqualFold(section.Header, "Filter") {
					name = section.Name
				}
				colorFilters["ps-t["+strings.ToLower(name)+"]"] = true
			}
		}
		if err := selectFilterDiffuse(mesh, colorFilters, slots, inspect); err != nil {
			return err
		}
		if len(slots) > 0 {
			if err := attachZZMIFilterData(mesh, slots); err != nil {
				return err
			}
		}
		mesh.filterTextures = nil
	}
	return nil
}

func selectFilterDiffuse(
	mesh *modelViewerDirectMesh,
	colorFilters map[string]bool,
	slots zzmiFilterSlots,
	inspect func(string) *wwmiTextureHint,
) error {
	d := newBindingDiagram()
	scope := d.compile(mesh.conditions)
	if !mesh.wwmi || !mesh.textureDumpInferred {
		for _, assignment := range mesh.textureAssignments {
			if assignment.role == "diffuse" {
				scope = d.and(scope, ^d.compile(assignment.conditions))
			}
		}
		if scope == bindingFalse {
			return d.err
		}
	}

	type candidate struct {
		rank              wwmiDumpCandidate
		assignment        modelViewerDirectTextureAssignment
		active, preferred bindingCondition
		dump              bool
	}
	var candidates []candidate
	type candidateKey struct{ file, group string }
	byFile := make(map[candidateKey]int)
	for _, assignment := range mesh.filterTextures {
		if !mesh.wwmi && !colorFilters[assignment.role] {
			continue
		}
		if !hashImageExtRE.MatchString(assignment.file) ||
			classifyModelViewerTextureRole(assignment.resource) != "diffuse" ||
			classifyModelViewerTextureRole(filepath.Base(assignment.file)) != "diffuse" {
			continue
		}
		active := d.and(scope, d.compile(assignment.conditions))
		if active == bindingFalse {
			continue
		}
		hint := inspect(assignment.file)
		if hint == nil || !isLikelyWwmiDiffuse(*hint) || hint.PrimaryColorFraction >= 0.5 {
			continue
		}
		key := candidateKey{file: platform.PathFoldKey(assignment.file), group: slots[assignment.role].color}
		index, exists := byFile[key]
		if !exists {
			index = len(candidates)
			byFile[key] = index
			candidates = append(candidates, candidate{
				assignment: assignment, rank: hint.candidate(assignment.file, index),
			})
		}
		c := &candidates[index]
		c.active = d.or(c.active, active)

		// match_format describes the original game texture, not the replacement's encoding.
		if colorFilters[assignment.role] && hint.SRGB && hint.Analyzed {
			c.preferred = d.or(c.preferred, active)
		}
	}
	if len(candidates) == 0 {
		return d.err
	}

	// Where two color filters overlap, rank both against the ordinary dump instead of guessing a slot.
	var preferred, ambiguous bindingCondition
	for _, c := range candidates {
		ambiguous = d.or(ambiguous, d.and(preferred, c.preferred))
		preferred = d.or(preferred, c.preferred)
	}
	unique := d.and(preferred, ^ambiguous)
	remaining := d.and(scope, ^unique)
	if mesh.textureDumpInferred {
		if hint := inspect(mesh.textureDefaultFile); hint != nil {
			candidates = append(candidates, candidate{
				rank: hint.candidate(mesh.textureDefaultFile, -1), active: scope, dump: true,
			})
		}
	}

	// Only a painted rival active in the same state can displace a palette.
	sort.Slice(candidates, func(i, j int) bool {
		left, right := candidates[i].rank, candidates[j].rank
		if left.Area != right.Area {
			return left.Area > right.Area
		}
		return left.painted() && !right.painted()
	})
	var painted bindingCondition
	for i := range candidates {
		c := &candidates[i]
		if c.rank.painted() {
			painted = d.or(painted, c.active)
		} else if c.rank.ColorBlocks >= wwmiPaletteColorBlocks {
			c.active = d.and(c.active, ^painted)
		}
	}

	sort.Slice(candidates, func(i, j int) bool { return candidates[i].rank.before(candidates[j].rank) })
	var selected []modelViewerDirectTextureAssignment
	var covered bindingCondition
	for _, c := range candidates {
		if c.dump {
			remaining = d.and(remaining, ^c.active)
			continue
		}
		hit := d.or(d.and(unique, c.preferred), d.and(remaining, c.active))
		if hit == bindingFalse {
			continue
		}
		remaining = d.and(remaining, ^hit)
		covered = d.or(covered, hit)
		assignment := c.assignment
		assignment.role = "diffuse"
		assignment.conditions = d.expand(hit)
		selected = append(selected, assignment)
	}
	if d.err != nil || len(selected) == 0 {
		return d.err
	}
	if mesh.textureDumpInferred && covered == scope {
		mesh.textureAssignments = slices.DeleteFunc(
			mesh.textureAssignments,
			func(a modelViewerDirectTextureAssignment) bool {
				return a.role == "diffuse"
			},
		)
		mesh.textureDefaultFile = ""
	}
	mesh.partialFilterDiffuse = !mesh.textureDumpInferred && covered != scope
	mesh.textureDumpInferred = false
	mesh.textureAssignments = append(mesh.textureAssignments, selected...)
	if mesh.textureDefaultFile == "" {
		mesh.textureDefaultFile = selected[0].file
	}
	return nil
}

func attachZZMIFilterData(mesh *modelViewerDirectMesh, slots zzmiFilterSlots) error {
	d := newBindingDiagram()
	scope := d.compile(mesh.conditions)
	colors := make(map[string]bindingCondition)
	reserved := make(map[string]bindingCondition)
	for _, a := range mesh.textureAssignments {
		if a.role == "diffuse" {
			key := modelViewerNormalizeKey(a.resource)
			colors[key] = d.or(colors[key], d.compile(a.conditions))
		} else {
			reserved[a.role] = d.or(reserved[a.role], d.compile(a.conditions))
		}
	}

	// Several groups can reference the same color. Only infer maps where one group owns it.
	active := make(map[string]bindingCondition)
	for _, a := range mesh.filterTextures {
		if slots[a.role].color != a.role {
			continue
		}
		selected := colors[modelViewerNormalizeKey(a.resource)]
		active[a.role] = d.or(active[a.role], d.and(selected, d.compile(a.conditions)))
	}
	var covered, ambiguous bindingCondition
	for _, hit := range active {
		ambiguous = d.or(ambiguous, d.and(covered, hit))
		covered = d.or(covered, hit)
	}
	scope = d.and(scope, ^ambiguous)
	for _, a := range mesh.filterTextures {
		slot, ok := slots[a.role]
		if !ok || slot.color == a.role {
			continue
		}
		a.role = zzmiFilterLayout[slot.index].role
		hit := d.and(scope, active[slot.color])
		hit = d.and(hit, ^reserved[a.role])
		hit = d.and(hit, d.compile(a.conditions))
		if hit != bindingFalse {
			a.conditions = d.expand(hit)
			mesh.textureAssignments = append(mesh.textureAssignments, a)
		}
	}
	return d.err
}
