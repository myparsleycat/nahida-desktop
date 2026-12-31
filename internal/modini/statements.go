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
	Line int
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
	Body []*Statement
}

func (d *Document) CommandSections() []*CommandSection {
	var sections []*CommandSection
	for span := range d.Sections() {
		sections = append(sections, &CommandSection{Span: span, Body: parseStatements(d, span.Header+1, span.End)})
	}
	return sections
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

func parseStatements(doc *Document, start, end int) []*Statement {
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
				return nil
			}
			block := stack[len(stack)-1].block
			if block.Branches[len(block.Branches)-1].IsElse {
				return nil
			}
			branch := &Branch{Line: i, Cond: condition, IsElse: word == ControlElse}
			block.Branches = append(block.Branches, branch)
			body = &branch.Body
		case ControlEndif:
			if len(stack) == 0 {
				return nil
			}
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			top.block.End = i
			body = top.parent
		default:
			*body = append(*body, &Statement{Kind: StatementPlain, Line: i, Text: text})
		}
	}
	if len(stack) != 0 {
		return nil
	}
	return root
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
