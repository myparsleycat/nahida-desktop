package frameinterp

import (
	"bytes"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

var errUTF16INI = errors.New("utf-16 ini")

// lineText keeps an INI as lines so edits leave every other byte as it was.
// Lines split on LF and keep their own CR, so a file mixing CRLF and LF lines
// round-trips unchanged.
type lineText struct {
	bom      []byte
	lines    []string
	terminal bool
}

func parseLineText(data []byte) (*lineText, error) {
	if bytes.HasPrefix(data, []byte{0xff, 0xfe}) || bytes.HasPrefix(data, []byte{0xfe, 0xff}) {
		return nil, errUTF16INI
	}
	text := &lineText{}
	if bytes.HasPrefix(data, []byte{0xef, 0xbb, 0xbf}) {
		text.bom = []byte{0xef, 0xbb, 0xbf}
		data = data[3:]
	}
	body := string(data)
	text.terminal = strings.HasSuffix(body, "\n")
	body = strings.TrimSuffix(body, "\n")
	if body != "" || text.terminal {
		text.lines = strings.Split(body, "\n")
	}
	return text, nil
}

func (t *lineText) bytes() []byte {
	body := strings.Join(t.lines, "\n")
	if t.terminal {
		body += "\n"
	}
	return append(append([]byte(nil), t.bom...), body...)
}

// eol is the line ending the file mostly uses, for lines the tool adds.
func (t *lineText) eol() string {
	crlf := 0
	for _, line := range t.lines {
		if strings.HasSuffix(line, "\r") {
			crlf++
		}
	}
	if crlf*2 > len(t.lines) {
		return "\r"
	}
	return ""
}

func lineIndent(line string) string {
	return line[:len(line)-len(strings.TrimLeft(line, " \t"))]
}

// statementText is a line without indentation, CR and surrounding spaces, or
// "" for a blank line or a comment. 3DMigoto treats ; only at the start of a
// line as a comment.
func statementText(line string) string {
	text := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	if strings.HasPrefix(text, ";") {
		return ""
	}
	return text
}

type iniSection struct {
	name string
	// header is the line of [name]; end is the first line after the section.
	header, end int
	// body holds the section's statements as a tree, or is nil when its
	// if blocks do not balance.
	body []*statement
}

type statementKind int

const (
	statementPlain statementKind = iota + 1
	statementIf
)

// statement is a plain line or an if block of a section.
type statement struct {
	kind statementKind
	line int
	text string
	// branches and end belong to an if block: end is its endif line.
	branches []*branch
	end      int
}

type branch struct {
	line int
	// cond is empty for an else branch.
	cond   string
	isElse bool
	body   []*statement
}

// key returns the lowercase text before = of a plain statement.
func (s *statement) key() string {
	index := strings.Index(s.text, "=")
	if index < 0 || s.kind != statementPlain {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(s.text[:index]))
}

func (s *statement) value() string {
	index := strings.Index(s.text, "=")
	if index < 0 {
		return ""
	}
	return strings.TrimSpace(s.text[index+1:])
}

func parseSections(text *lineText) []*iniSection {
	var sections []*iniSection
	for index, line := range text.lines {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if !strings.HasPrefix(trimmed, "[") || !strings.HasSuffix(trimmed, "]") {
			continue
		}
		if len(sections) > 0 {
			sections[len(sections)-1].end = index
		}
		sections = append(sections, &iniSection{name: strings.TrimSpace(trimmed[1 : len(trimmed)-1]), header: index})
	}
	if len(sections) > 0 {
		sections[len(sections)-1].end = len(text.lines)
	}
	for _, section := range sections {
		section.body = parseStatements(text, section.header+1, section.end)
	}
	return sections
}

type statementParser struct {
	text  *lineText
	lines []int
	at    int
	err   bool
}

func parseStatements(text *lineText, start, end int) []*statement {
	parser := &statementParser{text: text}
	for index := start; index < end; index++ {
		if statementText(text.lines[index]) != "" {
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
func (p *statementParser) block(nested bool) []*statement {
	var out []*statement
	for p.at < len(p.lines) && !p.err {
		line := p.lines[p.at]
		text := statementText(p.text.lines[line])
		word, cond := control(text)
		switch word {
		case controlElif, controlElse, controlEndif:
			if !nested {
				p.err = true
			}
			return out
		case controlIf:
			p.at++
			block := &statement{kind: statementIf, line: line, text: text}
			current := &branch{line: line, cond: cond}
			for {
				current.body = p.block(true)
				block.branches = append(block.branches, current)
				if p.err || p.at >= len(p.lines) {
					p.err = true
					return out
				}
				next := p.lines[p.at]
				nextWord, nextCond := control(statementText(p.text.lines[next]))
				p.at++
				if nextWord == controlEndif {
					block.end = next
					break
				}
				if current.isElse {
					p.err = true
					return out
				}
				current = &branch{line: next, cond: nextCond, isElse: nextWord == controlElse}
			}
			out = append(out, block)
		default:
			p.at++
			out = append(out, &statement{kind: statementPlain, line: line, text: text})
		}
	}
	return out
}

// walk calls visit for every statement, plain or if, depth first.
func walk(body []*statement, visit func(*statement)) {
	for _, s := range body {
		visit(s)
		for _, b := range s.branches {
			walk(b.body, visit)
		}
	}
}

// token is a word of a statement with its byte span in the raw line.
type token struct {
	text       string
	start, end int
}

var tokenRE = regexp.MustCompile(`[A-Za-z_\\$][A-Za-z0-9_\\.$]*|\d+(?:\.\d+)?|\S`)

func tokenize(line string) []token {
	spans := tokenRE.FindAllStringIndex(line, -1)
	out := make([]token, 0, len(spans))
	for _, span := range spans {
		if line[span[0]] == '\r' {
			continue
		}
		out = append(out, token{text: line[span[0]:span[1]], start: span[0], end: span[1]})
	}
	return out
}

// isResourceToken reports a name of a resource of the same INI: Resource
// followed by a name, without a namespace path.
func isResourceToken(text string) bool {
	return len(text) > len("resource") && strings.EqualFold(text[:len("resource")], "resource") &&
		!strings.Contains(text, `\`)
}

func isIntToken(text string) bool {
	_, err := strconv.Atoi(text)
	return err == nil
}

// resource is a [Resource...] section.
type resource struct {
	// name is the section name, Resource included, as written.
	name string
	key  string
	typ  string
	// stride, format, filename and array hold the values as written.
	stride   int
	format   string
	filename string
	array    string
	// filenameLine is the line of filename = or -1.
	filenameLine int
	section      *iniSection
	// path is the resolved file, or "" when the section names none or the
	// file is missing.
	path string
}

func resourceKey(name string) string { return strings.ToLower(name) }

func collectResources(text *lineText, sections []*iniSection) map[string]*resource {
	out := make(map[string]*resource)
	for _, section := range sections {
		if !isResourceToken(section.name) {
			continue
		}
		r := &resource{name: section.name, key: resourceKey(section.name), filenameLine: -1, section: section}
		for index := section.header + 1; index < section.end; index++ {
			text := statementText(text.lines[index])
			eq := strings.Index(text, "=")
			if eq < 0 {
				continue
			}
			value := strings.TrimSpace(text[eq+1:])
			switch strings.ToLower(strings.TrimSpace(text[:eq])) {
			case "type":
				r.typ = value
			case "stride":
				r.stride, _ = strconv.Atoi(value)
			case "format":
				r.format = value
			case "filename":
				r.filename, r.filenameLine = value, index
			case "array":
				r.array = value
			}
		}
		out[r.key] = r
	}
	return out
}

func (r *resource) structured() bool {
	return strings.EqualFold(r.typ, "StructuredBuffer") || strings.EqualFold(r.typ, "RWStructuredBuffer")
}
