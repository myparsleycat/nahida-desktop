package modelviewer

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/platform"
)

// Some exporters wrap form-specific draws in CommandList..._<form>Sub and
// leave shared draws outside those wrappers. A single label is insufficient
// evidence of multiple forms, and ordinary ...BaseSub lists remain shared.
var modelViewerCommandFormRE = regexp.MustCompile(`(?i)_([a-z][a-z0-9]*)Sub$`)

// InitialForm selects an alternate only when it draws in the opening state.
func (t *ModelViewerTransport) InitialForm(state map[string]any) string {
	if t.preferredForm == "" || t.FormVariable != "" {
		return ""
	}
	resolved := t.ResolveState(state)
	for _, mesh := range t.Meshes {
		if mesh.Form == t.preferredForm && viewerEvalMeshVisible(mesh, resolved,
			viewerEvalResolvePositionIndex(mesh.PositionVariants, resolved)) {
			return t.preferredForm
		}
	}
	return ""
}

// Nested and post draws retain the name of the override that dispatched them.
func (work modelViewerINITextureWork) renderedSections() map[string]bool {
	rendered := make(map[string]bool)
	for i := range work.meshes {
		rendered[work.meshes[i].sectionName] = true
	}
	return rendered
}

func (p *modelViewerPreparedGeometry) renderedFormDraws() map[string][]zzmiDrawMatch {
	draws := make(map[string][]zzmiDrawMatch, len(p.forms))
	for unit, work := range p.textures {
		if len(work.meshes) == 0 {
			continue
		}
		rendered := work.renderedSections()
		for _, section := range p.scans[unit].sections {
			if !rendered[section.Name] || !strings.EqualFold(section.Header, "TextureOverride") {
				continue
			}
			match := zzmiTextureMatchOf(section).zzmiDrawMatch
			if match.hash == "" {
				return nil
			}
			draws[work.form] = append(draws[work.form], match)
			delete(rendered, section.Name)
		}
		if len(rendered) != 0 {
			return nil
		}
	}
	return draws
}

// Only treat EFMI folders as alternatives if all replace the same indexed draw.
// A separate folder may otherwise supply just an accessory.
func (p *modelViewerPreparedGeometry) efmiPreferredForm() string {
	if len(p.forms) < 2 {
		return ""
	}
	draws := make(map[zzmiDrawMatch]int)
	for i, form := range p.forms {
		if strings.Contains(form.ID, "::") {
			return ""
		}
		for unit, work := range p.textures {
			if work.form != form.ID {
				continue
			}
			rendered := work.renderedSections()
			for _, section := range p.scans[unit].sections {
				if !rendered[section.Name] || !strings.EqualFold(section.Header, "TextureOverride") ||
					!sectionHandlingSkip(section) {
					continue
				}
				match := zzmiTextureMatchOf(section).zzmiDrawMatch
				if match.hash != "" && match.indexCount != "" && draws[match] == i {
					draws[match]++
					if draws[match] == len(p.forms) {
						return p.forms[0].ID
					}
				}
			}
		}
	}
	return ""
}

// Folder groups can be parts drawn together. Prefer the root only when each
// other group draws over a game draw that the root also overrides or detects.
func (p *modelViewerPreparedGeometry) hasZZMIAlternateForms(folder string) bool {
	if len(p.forms) < 2 || !slices.ContainsFunc(p.forms, func(form ModelViewerForm) bool { return form.ID == "." }) {
		return false
	}
	rootMatches := make(map[string][]zzmiDrawMatch)
	for _, scan := range p.scans {
		if !platform.SamePathFold(scan.iniDir, folder) {
			continue
		}
		for _, section := range scan.sections {
			if !strings.EqualFold(section.Header, "TextureOverride") {
				continue
			}
			match := zzmiTextureMatchOf(section).zzmiDrawMatch
			if match.hash == "" {
				continue
			}
			detectsDraw := slices.ContainsFunc(section.Lines, func(line string) bool {
				target, value, found := modini.AssignmentParts(line)
				return found && modelViewerDNFBareRE.MatchString(target) &&
					equalModelViewerDNFValues(value, "1")
			})
			if sectionHasIBOrDraw(section) || detectsDraw {
				rootMatches[match.hash] = append(rootMatches[match.hash], match)
			}
		}
	}
	for _, form := range p.forms {
		if form.ID == "." {
			continue
		}
		directory, _, _ := strings.Cut(form.ID, "::")
		directory = filepath.Join(folder, directory)
		if !slices.ContainsFunc(p.scans, func(scan modelViewerGeometryScan) bool {
			if !platform.SamePathFold(scan.iniDir, directory) {
				return false
			}
			return slices.ContainsFunc(scan.sections, func(section modINISection) bool {
				if !strings.EqualFold(section.Header, "TextureOverride") || !sectionHasIBOrDraw(section) {
					return false
				}
				match := zzmiTextureMatchOf(section).zzmiDrawMatch
				return slices.ContainsFunc(rootMatches[match.hash], match.mayMatchSameDraw)
			})
		}) {
			return false
		}
	}
	return true
}

func (p *modelViewerPreparedGeometry) scopeCommandForms(
	meshes []modelViewerDirectMesh,
	iniPath string,
	scope modelViewerINIScope,
) {
	var labels []string
	for _, mesh := range meshes {
		if mesh.commandForm != "" && !slices.ContainsFunc(labels, func(label string) bool {
			return strings.EqualFold(label, mesh.commandForm)
		}) {
			labels = append(labels, mesh.commandForm)
		}
	}
	if len(labels) < 2 {
		return
	}

	parent := scope.form
	if parent == "" {
		parent = "."
	}
	group := modname.DisplayName(filepath.Dir(iniPath))
	for _, label := range labels {
		id := parent + "::" + filepath.Base(iniPath) + "::" + label
		p.forms = append(p.forms, ModelViewerForm{ID: id, Label: label, Group: group})
		for index := range meshes {
			if strings.EqualFold(meshes[index].commandForm, label) {
				meshes[index].form = id
			}
		}
	}
}

// qualifyModelViewerFormGroups replaces a folder-name heading shared by the
// groups of several INIs, such as two INIs of one folder or two folders with
// the same name, with each group's INI path.
func qualifyModelViewerFormGroups(forms []ModelViewerForm) {
	iniPath := func(form ModelViewerForm) string {
		source := form.ID[:strings.LastIndex(form.ID, "::")]
		return strings.TrimPrefix(strings.Replace(source, "::", "/", 1), "./")
	}
	sources := make(map[string]map[string]bool)
	for _, form := range forms {
		if form.Group == "" {
			continue
		}
		if sources[form.Group] == nil {
			sources[form.Group] = make(map[string]bool)
		}
		sources[form.Group][iniPath(form)] = true
	}
	for index := range forms {
		if len(sources[forms[index].Group]) > 1 {
			forms[index].Group = iniPath(forms[index])
		}
	}
}
