package frameswap

import (
	"bytes"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

var ErrUTF16 = errors.New("utf-16 ini")

// Text keeps an INI as lines so edits leave every other byte as it was.
// Lines split on LF and keep their own CR, so a file mixing CRLF and LF lines
// round-trips unchanged.
type Text struct {
	bom      []byte
	Lines    []string
	terminal bool
}

func ParseText(data []byte) (*Text, error) {
	if bytes.HasPrefix(data, []byte{0xff, 0xfe}) || bytes.HasPrefix(data, []byte{0xfe, 0xff}) {
		return nil, ErrUTF16
	}
	text := &Text{}
	if bytes.HasPrefix(data, []byte{0xef, 0xbb, 0xbf}) {
		text.bom = []byte{0xef, 0xbb, 0xbf}
		data = data[3:]
	}
	body := string(data)
	text.terminal = strings.HasSuffix(body, "\n")
	body = strings.TrimSuffix(body, "\n")
	if body != "" || text.terminal {
		text.Lines = strings.Split(body, "\n")
	}
	return text, nil
}

func (t *Text) Bytes() []byte {
	body := strings.Join(t.Lines, "\n")
	if t.terminal {
		body += "\n"
	}
	return append(append([]byte(nil), t.bom...), body...)
}

// EOL is the line ending the file mostly uses, for lines the tool adds.
func (t *Text) EOL() string {
	crlf := 0
	for _, line := range t.Lines {
		if strings.HasSuffix(line, "\r") {
			crlf++
		}
	}
	if crlf*2 > len(t.Lines) {
		return "\r"
	}
	return ""
}

func LineIndent(line string) string {
	return line[:len(line)-len(strings.TrimLeft(line, " \t"))]
}

// StatementText is a line without indentation, CR and surrounding spaces, or
// "" for a blank line or a comment. 3DMigoto treats ; only at the start of a
// line as a comment.
func StatementText(line string) string {
	text := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	if strings.HasPrefix(text, ";") {
		return ""
	}
	return text
}

type Section struct {
	Name string
	// Header is the line of [name]; End is the first line after the section.
	Header, End int
	// Body holds the section's statements as a tree, or is nil when its
	// if blocks do not balance.
	Body []*Statement
}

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

// Key returns the lowercase text before = of a plain statement.
func (s *Statement) Key() string {
	index := strings.Index(s.Text, "=")
	if index < 0 || s.Kind != StatementPlain {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(s.Text[:index]))
}

func (s *Statement) Value() string {
	index := strings.Index(s.Text, "=")
	if index < 0 {
		return ""
	}
	return strings.TrimSpace(s.Text[index+1:])
}

func ParseSections(text *Text) []*Section {
	var sections []*Section
	for index, line := range text.Lines {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if !strings.HasPrefix(trimmed, "[") || !strings.HasSuffix(trimmed, "]") {
			continue
		}
		if len(sections) > 0 {
			sections[len(sections)-1].End = index
		}
		sections = append(sections, &Section{Name: strings.TrimSpace(trimmed[1 : len(trimmed)-1]), Header: index})
	}
	if len(sections) > 0 {
		sections[len(sections)-1].End = len(text.Lines)
	}
	for _, section := range sections {
		section.Body = parseStatements(text, section.Header+1, section.End)
	}
	return sections
}

type statementParser struct {
	text  *Text
	lines []int
	at    int
	err   bool
}

func parseStatements(text *Text, start, end int) []*Statement {
	parser := &statementParser{text: text}
	for index := start; index < end; index++ {
		if StatementText(text.Lines[index]) != "" {
			parser.lines = append(parser.lines, index)
		}
	}
	body := parser.block(false)
	if parser.err || parser.at < len(parser.lines) {
		return nil
	}
	return body
}

type controlWord int

const (
	controlNone controlWord = iota
	controlIf
	controlElif
	controlElse
	controlEndif
)

var (
	ifRE     = regexp.MustCompile(`(?i)^if[\s(]`)
	elifRE   = regexp.MustCompile(`(?i)^(?:elif|else\s+if)[\s(]`)
	elseRE   = regexp.MustCompile(`(?i)^else$`)
	endifRE  = regexp.MustCompile(`(?i)^endif$`)
	ifCondRE = regexp.MustCompile(`(?i)^(?:if|elif|else\s+if)\s*`)
)

func control(text string) (controlWord, string) {
	switch {
	case endifRE.MatchString(text):
		return controlEndif, ""
	case elseRE.MatchString(text):
		return controlElse, ""
	case elifRE.MatchString(text):
		return controlElif, strings.TrimSpace(ifCondRE.ReplaceAllString(text, ""))
	case ifRE.MatchString(text):
		return controlIf, strings.TrimSpace(ifCondRE.ReplaceAllString(text, ""))
	}
	return controlNone, ""
}

// block parses statements until the end, or inside an if block until the
// elif, else or endif that ends the branch, which it leaves unread.
func (p *statementParser) block(nested bool) []*Statement {
	var out []*Statement
	for p.at < len(p.lines) && !p.err {
		line := p.lines[p.at]
		text := StatementText(p.text.Lines[line])
		word, cond := control(text)
		switch word {
		case controlElif, controlElse, controlEndif:
			if !nested {
				p.err = true
			}
			return out
		case controlIf:
			p.at++
			block := &Statement{Kind: StatementIf, Line: line, Text: text}
			current := &Branch{Line: line, Cond: cond}
			for {
				current.Body = p.block(true)
				block.Branches = append(block.Branches, current)
				if p.err || p.at >= len(p.lines) {
					p.err = true
					return out
				}
				next := p.lines[p.at]
				nextWord, nextCond := control(StatementText(p.text.Lines[next]))
				p.at++
				if nextWord == controlEndif {
					block.End = next
					break
				}
				if current.IsElse {
					p.err = true
					return out
				}
				current = &Branch{Line: next, Cond: nextCond, IsElse: nextWord == controlElse}
			}
			out = append(out, block)
		default:
			p.at++
			out = append(out, &Statement{Kind: StatementPlain, Line: line, Text: text})
		}
	}
	return out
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

// Token is a word of a statement with its byte span in the raw line.
type Token struct {
	Text       string
	Start, End int
}

var tokenRE = regexp.MustCompile(`[A-Za-z_\\$][A-Za-z0-9_\\.$]*|\d+(?:\.\d+)?|\S`)

var resourceNameSuffix = regexp.MustCompile(`^[A-Za-z0-9_.\\]+$`)

// Tokenize splits a line into words. A resource name, namespaced or not,
// keeps the hyphens written inside it, as in ResourceObj-2Body.0 or
// Resource\ns\Obj-Body.0.
func Tokenize(line string) []Token {
	spans := tokenRE.FindAllStringIndex(line, -1)
	tokens := make([]Token, 0, len(spans))
	for _, span := range spans {
		if line[span[0]] == '\r' {
			continue
		}
		tokens = append(tokens, Token{Text: line[span[0]:span[1]], Start: span[0], End: span[1]})
	}

	out := tokens[:0]
	for index := 0; index < len(tokens); index++ {
		token := tokens[index]
		if IsResourceToken(token.Text) || isQualifiedResource(token.Text) || isNamespacedResource(token.Text) {
			for index+1 < len(tokens) {
				next := tokens[index+1]
				if next.Start != token.End {
					break
				}
				if next.Text == "-" {
					if index+2 >= len(tokens) || tokens[index+2].Start != next.End ||
						!resourceNameSuffix.MatchString(tokens[index+2].Text) {
						break
					}
					next = tokens[index+2]
					index++
				} else if !resourceNameSuffix.MatchString(next.Text) {
					break
				}
				token.End = next.End
				index++
			}
			token.Text = line[token.Start:token.End]
		}
		out = append(out, token)
	}
	return out
}

func isNamespacedResource(text string) bool {
	return len(text) > len(`resource\`) && strings.EqualFold(text[:len(`resource\`)], `resource\`)
}

// IsResourceToken reports a name of a resource of the same INI: Resource
// followed by a name, without a namespace path.
func IsResourceToken(text string) bool {
	return len(text) > len("resource") && strings.EqualFold(text[:len("resource")], "resource") &&
		!strings.Contains(text, `\`)
}

func IsIntToken(text string) bool {
	_, err := strconv.Atoi(text)
	return err == nil
}

// Resource is a [Resource...] section.
type Resource struct {
	// Name is the section name, Resource included, as written.
	Name string
	Key  string
	Typ  string
	// Stride, Format, Filename and Array hold the values as written.
	Stride   int
	Format   string
	Filename string
	Array    string
	// FilenameLine is the line of filename = or -1.
	FilenameLine int
	Section      *Section
	// Path is the resolved file, or "" when the section names none or the
	// file is missing.
	Path string
}

func ResourceKey(name string) string { return strings.ToLower(name) }

func CollectResources(text *Text, sections []*Section) map[string]*Resource {
	out := make(map[string]*Resource)
	for _, section := range sections {
		if !IsResourceToken(section.Name) {
			continue
		}
		r := &Resource{Name: section.Name, Key: ResourceKey(section.Name), FilenameLine: -1, Section: section}
		for index := section.Header + 1; index < section.End; index++ {
			text := StatementText(text.Lines[index])
			eq := strings.Index(text, "=")
			if eq < 0 {
				continue
			}
			value := strings.TrimSpace(text[eq+1:])
			switch strings.ToLower(strings.TrimSpace(text[:eq])) {
			case "type":
				r.Typ = value
			case "stride":
				r.Stride, _ = strconv.Atoi(value)
			case "format":
				r.Format = value
			case "filename":
				r.Filename, r.FilenameLine = value, index
			case "array":
				r.Array = value
			}
		}
		out[r.Key] = r
	}
	return out
}

func (r *Resource) Structured() bool {
	return strings.EqualFold(r.Typ, "StructuredBuffer") || strings.EqualFold(r.Typ, "RWStructuredBuffer")
}
