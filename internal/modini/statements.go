package modini

import "strings"

type StatementKind int

const (
	StatementPlain StatementKind = iota + 1
	StatementIf
)

// Statement is a plain line or an if block of a section.
type Statement struct {
	Kind StatementKind
	Line int
	Text string
	// Branches and End belong to an if block: End is its endif line.
	Branches []*Branch
	End      int
}

type Branch struct {
	// End is the next branch header or the closing endif, excluded from Body.
	Line, End int
	// Cond is empty for an else branch.
	Cond   string
	IsElse bool
	Body   []*Statement
}

func (s *Statement) Key() string {
	if s.Kind != StatementPlain {
		return ""
	}
	key, _, _ := AssignmentParts(s.Text)
	return strings.ToLower(key)
}

func (s *Statement) Value() string {
	_, value, _ := AssignmentParts(s.Text)
	return value
}

type CommandSection struct {
	Span
	// Body is nil for an empty section or unbalanced control flow.
	Body       []*Statement
	Unbalanced bool
}

func (d *Document) Commands(span Span) *CommandSection {
	body, ok := parseStatements(d, span.Header+1, span.End)
	return &CommandSection{Span: span, Body: body, Unbalanced: !ok}
}

func (d *Document) CommandSections() []*CommandSection {
	var sections []*CommandSection
	for span := range d.Sections() {
		sections = append(sections, d.Commands(span))
	}
	return sections
}

// CommandScope covers a branch body, including its comments and blank lines.
// The outermost scope covers the section and has no enclosing if.
type CommandScope struct {
	*Branch
	Block  *Statement
	Parent *CommandScope
	Depth  int
}

type LineScopes struct {
	header int
	lines  []*CommandScope
}

func (s LineScopes) At(line int) *CommandScope { return s.lines[line-s.header] }

// Scopes indexes source lines in one pass. Control lines belong to the scope
// containing the entire if, so an edit there cannot split one of its branches.
func (s *CommandSection) Scopes() LineScopes {
	index := LineScopes{header: s.Header, lines: make([]*CommandScope, s.End-s.Header)}
	var visit func(*CommandScope)
	visit = func(scope *CommandScope) {
		at := scope.Line + 1
		for _, stmt := range scope.Body {
			for _, branch := range stmt.Branches {
				for ; at <= branch.Line; at++ {
					index.lines[at-s.Header] = scope
				}
				visit(&CommandScope{Branch: branch, Block: stmt, Parent: scope, Depth: scope.Depth + 1})
				at = branch.End
			}
		}
		for ; at < scope.End; at++ {
			index.lines[at-s.Header] = scope
		}
	}
	root := &CommandScope{Branch: &Branch{Line: s.Header, End: s.End, Body: s.Body}}
	index.lines[0] = root
	visit(root)
	return index
}

type ControlWord int

const (
	ControlNone ControlWord = iota
	ControlIf
	ControlElif
	ControlElse
	ControlEndif
)

// Tools also accept a tab or opening parenthesis after if and elif.
func Control(text string) (ControlWord, string) {
	text = strings.TrimSpace(text)
	if len(text) < 2 {
		return ControlNone, ""
	}
	switch text[0] {
	case 'e', 'E':
		if strings.EqualFold(text, "endif") {
			return ControlEndif, ""
		}
		if strings.EqualFold(text, "else") {
			return ControlElse, ""
		}
	case 'i', 'I':
	default:
		return ControlNone, ""
	}
	split := strings.IndexAny(text, " \t(")
	if split < 0 {
		return ControlNone, ""
	}
	word, condition := text[:split], strings.TrimSpace(text[split:])
	switch {
	case strings.EqualFold(word, "if"):
		return ControlIf, condition
	case strings.EqualFold(word, "elif"):
		return ControlElif, condition
	case strings.EqualFold(word, "else"):
		if at := strings.IndexAny(condition, " \t("); at == 2 && strings.EqualFold(condition[:at], "if") {
			return ControlElif, strings.TrimSpace(condition[at:])
		}
	}
	return ControlNone, ""
}

func parseStatements(doc *Document, start, end int) ([]*Statement, bool) {
	var root []*Statement
	body := &root
	type frame struct {
		block  *Statement
		parent *[]*Statement
	}
	var stack []frame
	for i := start; i < end; i++ {
		text := StatementText(doc.Lines[i])
		if text == "" {
			continue
		}
		word, condition := Control(text)
		switch word {
		case ControlIf:
			branch := &Branch{Line: i, Cond: condition}
			block := &Statement{Kind: StatementIf, Line: i, Text: text, Branches: []*Branch{branch}}
			*body = append(*body, block)
			stack = append(stack, frame{block: block, parent: body})
			body = &branch.Body
		case ControlElif, ControlElse:
			if len(stack) == 0 {
				return nil, false
			}
			block := stack[len(stack)-1].block
			last := block.Branches[len(block.Branches)-1]
			if last.IsElse {
				return nil, false
			}
			last.End = i
			branch := &Branch{Line: i, Cond: condition, IsElse: word == ControlElse}
			block.Branches = append(block.Branches, branch)
			body = &branch.Body
		case ControlEndif:
			if len(stack) == 0 {
				return nil, false
			}
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			top.block.End = i
			top.block.Branches[len(top.block.Branches)-1].End = i
			body = top.parent
		default:
			*body = append(*body, &Statement{Kind: StatementPlain, Line: i, Text: text})
		}
	}
	if len(stack) != 0 {
		return nil, false
	}
	return root, true
}

// Walk calls visit for every statement, plain or if, depth first.
func Walk(body []*Statement, visit func(*Statement)) {
	for _, s := range body {
		visit(s)
		for _, b := range s.Branches {
			Walk(b.Body, visit)
		}
	}
}

// ExpandCommandLists inlines local run targets for static analysis. A cycle
// leaves its run statement in place, and a later independent run still expands.
func ExpandCommandLists(lines []string, lists map[string]Section) []string {
	active := make(map[string]bool)
	var out []string
	var expand func([]string)
	expand = func(lines []string) {
		for _, raw := range lines {
			line := ParseLine(raw)
			if strings.EqualFold(line.Key, "run") {
				ref := strings.Fields(WithoutInlineComment(line.Value))
				if len(ref) > 0 {
					key := strings.ToLower(ref[0])
					if section, ok := lists[key]; ok && !active[key] {
						active[key] = true
						expand(section.Lines)
						delete(active, key)
						continue
					}
				}
			}
			out = append(out, raw)
		}
	}
	expand(lines)
	return out
}
