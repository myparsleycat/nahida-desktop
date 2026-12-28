package modelviewer

import (
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"nahida.live/desktop/internal/platform"
)

func wwmiFilterBinding(target, value string) (string, string, bool) {
	name, closed := strings.CutSuffix(target[len("ps-t["):], "]")
	name = strings.TrimSpace(name)
	if !closed || name == "" || strings.ContainsAny(name, "[]") {
		return "", "", false
	}
	resource := modelViewerResourceToken(value)
	return "ps-t[" + name + "]", resource, resource != "" || strings.EqualFold(value, "null")
}

func attachWwmiFilterTextures(
	meshes []modelViewerDirectMesh,
	sections []modINISection,
	inspect func(string) *wwmiTextureHint,
) error {
	var colorFilters map[string]bool
	for i := range meshes {
		mesh := &meshes[i]
		if len(mesh.filterTextures) == 0 {
			continue
		}
		if colorFilters == nil {
			colorFilters = make(map[string]bool)
			for _, section := range sections {
				if !strings.HasSuffix(strings.ToUpper(modelViewerSectionValue(section, "match_format")), "_SRGB") {
					continue
				}
				name := section.Header + section.Name
				if section.Header == section.Name && !strings.EqualFold(section.Header, "Filter") {
					name = section.Name
				}
				colorFilters["ps-t["+strings.ToLower(name)+"]"] = true
			}
		}
		if err := selectWwmiFilterDiffuse(mesh, colorFilters, inspect); err != nil {
			return err
		}
		mesh.filterTextures = nil
	}
	return nil
}

func selectWwmiFilterDiffuse(
	mesh *modelViewerDirectMesh,
	colorFilters map[string]bool,
	inspect func(string) *wwmiTextureHint,
) error {
	d := newBindingDiagram()
	scope := d.compile(mesh.conditions)
	if !mesh.textureDumpInferred {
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
	byFile := make(map[string]int)
	for _, assignment := range mesh.filterTextures {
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
		key := platform.PathFoldKey(assignment.file)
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
