package modelviewer

import (
	"fmt"
	"slices"
	"strings"
)

// detectModelViewerFormSelector finds the variable that picks one form, as the master INI of a namespace merge
// declares. Independent folders with disjoint draws supply shared parts. Each other folder draws at exactly one
// value, and the forms follow those values in order. A value the INI names keeps its label
// and lends it to its form; the others take their form's label.
func detectModelViewerFormSelector(transport *ModelViewerTransport, draws map[string][]zzmiDrawMatch) {
	forms := transport.Forms
	if len(forms) < 2 || slices.ContainsFunc(forms, func(form ModelViewerForm) bool { return form.Group != "" }) {
		return
	}
	byID := make(map[string]ModelViewerForm, len(forms))
	for _, form := range forms {
		byID[form.ID] = form
	}
	for index := range transport.Variables {
		variable := &transport.Variables[index]
		formOfValue := modelViewerFormsByValue(transport, *variable, byID)
		if formOfValue == nil {
			continue
		}

		ordered := make([]ModelViewerForm, 0, len(variable.Values))
		labels := make([]string, 0, len(variable.Values))
		for _, value := range variable.Values {
			form := byID[formOfValue[fmt.Sprint(value.Value)]]
			delete(byID, form.ID)
			form.Value = value.Value
			ordered = append(ordered, form)
			labels = append(labels, form.Label)
		}
		if len(byID) != 0 {
			if transport.preferredForm != "" || !modelViewerDrawsDisjoint(draws, ordered, byID) {
				return
			}
			transport.shareModelViewerFolders(byID)
		}
		labels = trimModelViewerCommonLabelPrefix(labels)
		for at, value := range variable.Values {
			if value.Label != "" && value.Label != fmt.Sprint(value.Value) {
				ordered[at].Label = value.Label
				continue
			}
			ordered[at].Label = labels[at]
			variable.Values[at].Label = labels[at]
		}
		transport.Forms = ordered
		transport.FormVariable = variable.ID
		return
	}
}

func modelViewerDrawsDisjoint(
	draws map[string][]zzmiDrawMatch,
	selected []ModelViewerForm,
	shared map[string]ModelViewerForm,
) bool {
	byHash := make(map[string][]zzmiDrawMatch)
	for _, form := range selected {
		if len(draws[form.ID]) == 0 {
			return false
		}
		for _, match := range draws[form.ID] {
			byHash[match.hash] = append(byHash[match.hash], match)
		}
	}
	for id := range shared {
		if len(draws[id]) == 0 {
			return false
		}
		for _, match := range draws[id] {
			if slices.ContainsFunc(byHash[match.hash], match.mayMatchSameDraw) {
				return false
			}
		}
		for _, match := range draws[id] {
			byHash[match.hash] = append(byHash[match.hash], match)
		}
	}
	return true
}

func (t *ModelViewerTransport) shareModelViewerFolders(folders map[string]ModelViewerForm) {
	share := func(form *string) {
		if _, ok := folders[*form]; ok {
			*form = ""
		}
	}
	for i := range t.Meshes {
		share(&t.Meshes[i].Form)
	}
	for i := range t.Variables {
		share(&t.Variables[i].Form)
	}
	for i := range t.FaceTextures {
		share(&t.FaceTextures[i].Form)
	}
	for i := range t.FaceMorphs {
		share(&t.FaceMorphs[i].Form)
	}
	for i := range t.bangOverrides {
		share(&t.bangOverrides[i].form)
	}
	for i := range t.OverlayMenus {
		share(&t.OverlayMenus[i].Form)
	}
}

// modelViewerFormsByValue maps each value of variable to the form it alone draws, or returns nil when variable
// does not pick between the forms that way or its default draws none of them.
func modelViewerFormsByValue(
	transport *ModelViewerTransport,
	variable ModelViewerVariable,
	forms map[string]ModelViewerForm,
) map[string]string {
	if variable.ControlType == "slider" || len(variable.Values) < 2 || len(variable.Values) > len(forms) ||
		slices.ContainsFunc(transport.Forms, func(form ModelViewerForm) bool {
			return form.ID == variable.Form || strings.HasPrefix(form.ID, variable.Form+"::")
		}) {
		return nil
	}

	valueOfForm := make(map[string]string, len(forms))
	for i := range transport.Meshes {
		mesh := &transport.Meshes[i]
		if _, ok := forms[mesh.Form]; !ok {
			continue
		}
		value, ok := modelViewerFormGate(mesh.Conditions, variable.ID)
		if !ok {
			return nil
		}
		if seen, found := valueOfForm[mesh.Form]; found && seen != value {
			return nil
		}
		valueOfForm[mesh.Form] = value
	}
	if len(valueOfForm) != len(forms) {
		return nil
	}

	formOfValue := make(map[string]string, len(variable.Values))
	for form, value := range valueOfForm {
		if value == "" {
			continue
		}
		if _, duplicate := formOfValue[value]; duplicate {
			return nil
		}
		formOfValue[value] = form
	}
	if len(formOfValue) != len(variable.Values) {
		return nil
	}
	// A key may cycle through a value twice, which would leave a form out of the variable's values.
	distinct := make(map[string]bool, len(variable.Values))
	for _, value := range variable.Values {
		key := fmt.Sprint(value.Value)
		if _, ok := formOfValue[key]; !ok || distinct[key] {
			return nil
		}
		distinct[key] = true
	}
	defaultValue, set := transport.DefaultState[variable.ID]
	if !set {
		defaultValue = variable.DefaultValue
	}
	if _, ok := formOfValue[fmt.Sprint(defaultValue)]; !ok {
		return nil
	}
	return formOfValue
}

// An empty gate means no branch references the selector. A partial gate cannot identify a form.
func modelViewerFormGate(dnf ModelViewerDNF, variable string) (string, bool) {
	required := ""
	for i, clauses := range dnf {
		value := ""
		referenced := false
		for _, clause := range clauses {
			if clause.Var != variable {
				continue
			}
			referenced = true
			if clause.Negate {
				continue
			}
			if value != "" && value != clause.Value {
				return "", false
			}
			value = clause.Value
		}
		if (referenced && value == "") || (i > 0 && required != value) {
			return "", false
		}
		required = value
	}
	return required, true
}

// trimModelViewerCommonLabelPrefix drops the leading words all labels share, such as the character name the
// folders of a merge repeat. Words end at '_', '-' or a space; labels stay whole when one would be left empty or
// two would read the same.
func trimModelViewerCommonLabelPrefix(labels []string) []string {
	if len(labels) < 2 {
		return labels
	}
	prefix := labels[0]
	for _, label := range labels[1:] {
		for !strings.HasPrefix(label, prefix) {
			prefix = prefix[:len(prefix)-1]
		}
	}
	cut := strings.LastIndexAny(prefix, "_- ") + 1
	if cut == 0 {
		return labels
	}
	trimmed := make([]string, len(labels))
	seen := make(map[string]bool, len(labels))
	for at, label := range labels {
		rest := strings.TrimLeft(label[cut:], "_- ")
		if rest == "" || seen[rest] {
			return labels
		}
		seen[rest] = true
		trimmed[at] = rest
	}
	return trimmed
}
