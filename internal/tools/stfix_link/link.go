package stfixlink

import (
	"errors"
	"regexp"
	"slices"
	"strings"

	"nahida.live/desktop/internal/modini"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

var (
	texfxRunRE     = regexp.MustCompile(`(?i)^\s*run\s*=\s*CommandList\\texfx\\\S+\s*$`)
	transparencyRE = regexp.MustCompile(
		`(?i)^\s*(?:(?:pre|post)\s+)?run\s*=\s*CommandList\\texfx\\(?:T|Transparency)\b\S*\s*$`,
	)
	referenceRE = regexp.MustCompile(`(?i)\\STFix\\`)
	conditionRE = regexp.MustCompile(`(?i)^\$\\STFix\\\w+\s*(==|!=)\s*(\d+)$`)
	bindingRE   = regexp.MustCompile(`(?i)^\s*(ps-t\d+|ib|match_first_index)\s*=`)
	oldLinkRE   = regexp.MustCompile(`(?i)^\s*if\s+\$\\STFix\\mode\s*==\s*0\s*$`)
	oldPostRE   = regexp.MustCompile(`(?i)^\s*post\s+run\s*=\s*CommandList\\STFix\\PartPost\s*$`)

	// errUnusualCondition reports STFix conditions the tool did not write.
	errUnusualCondition = errors.New("unusual STFix condition")
	errUnbalanced       = errors.New("if and endif do not match")
)

const (
	mapSlot      = "ps-t69"
	stfixEnabled = `if $\STFix\mode != 0`
)

// A cleared slot or a copy command belongs to the mod's own effects.
func transparencyMap(text string) string {
	key, value := gimifx.KeyValue(text)
	if key != mapSlot || strings.EqualFold(value, "null") || strings.EqualFold(value, "resourcenull") ||
		len(strings.Fields(value)) != 1 {
		return ""
	}
	return value
}

func references(text string) bool {
	return referenceRE.MatchString(modini.StatementText(text))
}

// drawKey is the draw call of the game a section replaces.
type drawKey struct{ hash, first string }

func draw(doc *gimifx.Document, s modini.Span) drawKey {
	hash, _ := doc.Value(s, "hash")
	first, _ := doc.Value(s, "match_first_index")
	return drawKey{hash: strings.ToLower(hash), first: first}
}

// backFaces lists the draws whose back faces the mod draws itself, through a
// custom shader that culls the front.
func backFaces(doc *gimifx.Document, all []modini.Span) map[drawKey]bool {
	byName := map[string]modini.Span{}
	for _, s := range all {
		byName[strings.ToLower(s.Name)] = s
	}
	found := map[drawKey]bool{}
	for _, s := range all {
		if !strings.EqualFold(modini.SectionPrefix(s.Name), "TextureOverride") {
			continue
		}
		for _, text := range doc.Lines[s.Header+1 : s.End] {
			key, value := gimifx.KeyValue(text)
			shader, ok := byName[strings.ToLower(value)]
			if key != "run" || !ok || !strings.EqualFold(modini.SectionPrefix(shader.Name), "CustomShader") {
				continue
			}
			if cull, _ := doc.Value(shader, "cull"); strings.EqualFold(cull, "front") {
				found[draw(doc, s)] = true
			}
		}
	}
	return found
}

// lastCommand is the last line of the section that is not blank or a comment.
func lastCommand(lines []string, s modini.Span) int {
	i := s.End - 1
	for i > s.Header && modini.StatementText(lines[i]) == "" {
		i--
	}
	return i
}

func calls(twoSided bool) []string {
	out := []string{stfixEnabled}
	if twoSided {
		out = append(out, `    $\STFix\twosided = 1`)
	}
	return append(out, `    run = CommandList\STFix\Part`, "endif", `post run = CommandList\STFix\PartPost`)
}

func link(doc *gimifx.Document) error {
	lines := doc.Lines
	all := slices.Collect(doc.Sections())
	inside := backFaces(doc, all)
	ed := modini.NewEditor(doc.Document)
	hashes := map[string]bool{}
	for _, s := range all {
		body := lines[s.Header+1 : s.End]
		if !strings.EqualFold(modini.SectionPrefix(s.Name), "TextureOverride") || !slices.ContainsFunc(body, hasMap) {
			continue
		}
		section := doc.Commands(s)
		if section.Unbalanced {
			return errUnbalanced
		}
		key := draw(doc, s)
		hashes[key.hash] = true
		if slices.ContainsFunc(body, references) {
			moveOldLink(doc, ed, section)
			continue
		}
		if at, ok := lastMatch(lines, s.Header+1, s.End, texfxRunRE); ok {
			guardTexFx(ed, lines[at], at, "    ")
		}
		doc.InsertSTFixCalls(ed, section, calls(inside[key]))
	}
	if err := linkToggles(doc, ed, all, inside, hashes); err != nil {
		return err
	}

	// A part of the same mesh without a map of its own must not inherit
	// the previous part's transparency map.
	for _, s := range all {
		if !strings.EqualFold(modini.SectionPrefix(s.Name), "TextureOverride") {
			continue
		}
		_, partial := doc.Value(s, "match_first_index")
		_, bound := doc.Value(s, mapSlot)
		if !partial || bound || !hashes[draw(doc, s).hash] {
			continue
		}
		if at, ok := lastMatch(lines, s.Header+1, s.End, bindingRE); ok {
			indent := modini.LineIndent(lines[at])
			ed.InsertAfter(
				at,
				ed.Line(indent+stfixEnabled),
				ed.Line(indent+"    "+mapSlot+" = null"),
				ed.Line(indent+"endif"),
			)
		}
	}
	return applyLink(doc, ed)
}

func hasMap(text string) bool { return transparencyMap(text) != "" }

func applyLink(doc *gimifx.Document, ed *modini.Editor) error {
	edited, err := ed.ApplyDocument()
	if err != nil {
		return err
	}
	doc.Document = edited
	return nil
}

func lastMatch(lines []string, start, end int, pattern *regexp.Regexp) (int, bool) {
	for i := end - 1; i >= start; i-- {
		if pattern.MatchString(lines[i]) {
			return i, true
		}
	}
	return 0, false
}

func guardTexFx(ed *modini.Editor, text string, at int, step string) {
	indent := modini.LineIndent(text)
	ed.SetLine(at, ed.Line(indent+`if $\STFix\mode == 0`), indent+step+text[len(indent):], ed.Line(indent+"endif"))
}

// Early links put the TexFx and STFix calls in the two arms of one if.
func moveOldLink(doc *gimifx.Document, ed *modini.Editor, s *modini.CommandSection) {
	lines := doc.Lines
	for _, stmt := range s.Body {
		if len(stmt.Branches) != 2 || !stmt.Branches[1].IsElse || !oldLinkRE.MatchString(stmt.Text) {
			continue
		}
		first, other := stmt.Branches[0], stmt.Branches[1]
		post := stmt.End + 1
		if len(first.Body) != 1 || !texfxRunRE.MatchString(first.Body[0].Text) ||
			len(other.Body) < 1 || len(other.Body) > 2 || post >= s.End || !oldPostRE.MatchString(lines[post]) {
			continue
		}
		last := lastCommand(lines, s.Span)
		if last == post {
			return
		}
		ed.DropLines(other.Line, stmt.End-1)
		ed.SetLine(post)
		doc.InsertSTFixCalls(ed, s, calls(len(other.Body) == 2))
		return
	}
}

// linkToggles links the parts of a merged toggle mod, whose maps are bound in
// the branches of a command list. The calls go last in the list, under the
// conditions of the branches with a map.
func linkToggles(
	doc *gimifx.Document,
	ed *modini.Editor,
	all []modini.Span,
	inside map[drawKey]bool,
	hashes map[string]bool,
) error {
	lines := doc.Lines
	owners := map[string][]drawKey{}
	for _, s := range all {
		if !strings.EqualFold(modini.SectionPrefix(s.Name), "TextureOverride") {
			continue
		}
		for _, text := range doc.Lines[s.Header+1 : s.End] {
			key, value := gimifx.KeyValue(text)
			if key == "run" && strings.EqualFold(modini.SectionPrefix(value), "CommandList") &&
				!strings.Contains(value, `\`) {
				list := strings.ToLower(value)
				owners[list] = append(owners[list], draw(doc, s))
			}
		}
	}

	for _, s := range all {
		keys := owners[strings.ToLower(s.Name)]
		if len(keys) == 0 || !slices.ContainsFunc(lines[s.Header+1:s.End], hasMap) {
			continue
		}
		section := doc.Commands(s)
		if section.Unbalanced {
			return errUnbalanced
		}
		for _, key := range keys {
			hashes[key.hash] = true
		}
		if slices.ContainsFunc(lines[s.Header+1:s.End], references) {
			continue
		}

		scopes := section.Scopes()
		seen := map[*modini.CommandScope]bool{}
		conditions := []string{}
		for i := s.Header + 1; i < s.End; i++ {
			if !hasMap(lines[i]) {
				continue
			}
			scope := scopes.At(i)
			if seen[scope] {
				continue
			}
			seen[scope] = true
			if condition := gimifx.LineCondition(scope); !slices.Contains(conditions, condition) {
				conditions = append(conditions, condition)
			}
			for _, stmt := range slices.Backward(scope.Body) {
				if texfxRunRE.MatchString(stmt.Text) {
					guardTexFx(ed, lines[stmt.Line], stmt.Line, "\t")
					break
				}
			}
		}

		tail := calls(slices.ContainsFunc(keys, func(key drawKey) bool { return inside[key] }))
		if !slices.Contains(conditions, "") {
			wrapped := []string{"if (" + strings.Join(conditions, ") || (") + ")"}
			for _, text := range tail[:len(tail)-1] {
				wrapped = append(wrapped, "\t"+text)
			}
			wrapped = append(wrapped, "endif", tail[len(tail)-1])
			tail = wrapped
		}
		doc.SetRampResets(ed, section, false)
		ed.InsertBlock(lastCommand(lines, s)+1, strings.Join(tail, "\n"))
	}
	return nil
}

func unlink(doc *gimifx.Document) error {
	// Restore resets before replacing an enclosing toggle as a whole.
	if doc.UsesRampBlend() {
		ed := modini.NewEditor(doc.Document)
		for span := range doc.Sections() {
			if !slices.ContainsFunc(doc.Lines[span.Header+1:span.End], references) {
				continue
			}
			section := doc.Commands(span)
			if section.Unbalanced {
				return errUnbalanced
			}
			doc.SetRampResets(ed, section, true)
		}
		if err := applyLink(doc, ed); err != nil {
			return err
		}
	}
	ed := modini.NewEditor(doc.Document)
	for span := range doc.Sections() {
		if !slices.ContainsFunc(doc.Lines[span.Header+1:span.End], references) {
			continue
		}
		section := doc.Commands(span)
		if section.Unbalanced {
			return errUnbalanced
		}
		for _, stmt := range section.Body {
			if stmt.Kind == modini.StatementPlain {
				if references(stmt.Text) {
					ed.SetLine(stmt.Line)
				}
				continue
			}
			if !slices.ContainsFunc(doc.Lines[stmt.Line:stmt.End+1], references) {
				continue
			}
			kept, err := unlinkIf(doc.Lines, stmt)
			if err != nil {
				return err
			}
			ed.SetLine(stmt.Line, kept...)
			ed.DropLines(stmt.Line+1, stmt.End)
		}
	}
	return applyLink(doc, ed)
}

func unlinkBody(lines []string, b *modini.Branch) ([]string, error) {
	var kept []string
	at := b.Line + 1
	for _, stmt := range b.Body {
		kept = append(kept, lines[at:stmt.Line]...)
		if stmt.Kind == modini.StatementIf {
			body, err := unlinkIf(lines, stmt)
			if err != nil {
				return nil, err
			}
			kept = append(kept, body...)
			at = stmt.End + 1
		} else {
			if !references(stmt.Text) {
				kept = append(kept, lines[stmt.Line])
			}
			at = stmt.Line + 1
		}
	}
	return append(kept, lines[at:b.End]...), nil
}

func unlinkIf(lines []string, stmt *modini.Statement) ([]string, error) {
	arms := stmt.Branches
	if slices.ContainsFunc(arms, func(b *modini.Branch) bool { return references(b.Cond) }) {
		match := conditionRE.FindStringSubmatch(arms[0].Cond)
		hasElse := len(arms) == 2 && arms[1].IsElse
		if match == nil || len(arms) > 1 && !hasElse {
			return nil, errUnusualCondition
		}

		// Without STFix its variables read zero.
		selected := arms[0]
		if (match[2] == "0") != (match[1] == "==") {
			if !hasElse {
				return nil, nil
			}
			selected = arms[1]
		}
		body, err := unlinkBody(lines, selected)
		if err != nil {
			return nil, err
		}
		return indentTo(body, modini.LineIndent(lines[stmt.Line])), nil
	}
	var kept []string
	empty := true
	for _, b := range arms {
		body, err := unlinkBody(lines, b)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(body, func(text string) bool { return strings.TrimSpace(text) != "" }) {
			empty = false
		}
		kept = append(kept, lines[b.Line])
		kept = append(kept, body...)
	}
	if empty && slices.ContainsFunc(lines[stmt.Line:stmt.End+1], references) {
		return nil, nil
	}
	return append(kept, lines[stmt.End]), nil
}

func indentTo(body []string, indent string) []string {
	shallowest := -1
	for _, text := range body {
		if strings.TrimSpace(text) != "" {
			if width := len(modini.LineIndent(text)); shallowest < 0 || width < shallowest {
				shallowest = width
			}
		}
	}
	if shallowest < 0 {
		return body
	}
	out := make([]string, len(body))
	for i, text := range body {
		if strings.TrimSpace(text) != "" {
			text = indent + text[shallowest:]
		}
		out[i] = text
	}
	return out
}

// makeOpaque removes the transparency maps along with STFix, and the sections
// of the maps that nothing binds any more.
func makeOpaque(doc *gimifx.Document) error {
	if err := unlink(doc); err != nil {
		return err
	}
	ed := modini.NewEditor(doc.Document)
	maps := map[string]bool{}
	for s := range doc.Sections() {
		found := false
		for i := s.Header + 1; i < s.End; i++ {
			key, value := gimifx.KeyValue(doc.Lines[i])
			if key != mapSlot || len(strings.Fields(value)) != 1 {
				continue
			}
			ed.SetLine(i)
			if name := transparencyMap(doc.Lines[i]); name != "" {
				found = true
				maps[strings.ToLower(name)] = true
			}
		}
		if found {
			for i := s.Header + 1; i < s.End; i++ {
				if transparencyRE.MatchString(doc.Lines[i]) {
					ed.SetLine(i)
				}
			}
		}
	}
	edited, err := ed.ApplyDocument()
	if err != nil {
		return err
	}
	doc.Document = edited
	for name := range maps {
		doc.DropUnusedResource(name)
	}
	return nil
}
