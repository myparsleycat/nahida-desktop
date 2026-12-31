// Package modini reads XXMI statements in source order and retains the physical
// document for editing. Settings files have separate option and comment rules.
package modini

import (
	"bufio"
	"io"
	"iter"
	"strings"
)

const UTF8BOM = "\ufeff"

type Kind uint8

const (
	Blank Kind = iota
	Comment
	Header
	Assignment
	Command
)

type Line struct {
	Kind       Kind
	Text       string
	Name       string
	Key, Value string
}

// A declaration such as "local $slot" may omit its initializer.
func (line Line) KeyOrCommand() string {
	if line.Kind == Command {
		return line.Text
	}
	return line.Key
}

func LineIndent(raw string) string {
	return raw[:len(raw)-len(strings.TrimLeft(raw, " \t"))]
}

func StatementText(raw string) string {
	text := strings.Trim(strings.TrimSuffix(raw, "\r"), " \t")
	if strings.HasPrefix(text, ";") {
		return ""
	}
	return text
}

// ParseLine follows IniHandler.cpp. A semicolon inside a value is data,
// and the first closing bracket, if present, ends the section name.
func ParseLine(raw string) Line {
	text := strings.Trim(strings.TrimSuffix(raw, "\r"), " \t")
	if text == "" {
		return Line{}
	}
	switch text[0] {
	case ';':
		return Line{Kind: Comment}
	case '[':
		name, _, _ := strings.Cut(text[1:], "]")
		return Line{Kind: Header, Text: text, Name: strings.Trim(name, " \t")}
	}
	key, value, ok := strings.Cut(text, "=")
	if !ok {
		return Line{Kind: Command, Text: text}
	}
	return Line{Kind: Assignment, Text: text, Key: strings.TrimRight(key, " \t"), Value: strings.TrimLeft(value, " \t")}
}

func SectionName(raw string) (string, bool) {
	if !strings.HasPrefix(strings.TrimLeft(raw, " \t"), "[") {
		return "", false
	}
	return ParseLine(raw).Name, true
}

func AssignmentParts(raw string) (key, value string, ok bool) {
	line := ParseLine(raw)
	return line.Key, line.Value, line.Kind == Assignment
}

// Entries yields zero-based source positions and statements, including the preamble.
func Entries(text string) iter.Seq2[int, Line] {
	return func(yield func(int, Line) bool) {
		index := 0
		for raw := range strings.SplitSeq(strings.TrimPrefix(text, UTF8BOM), "\n") {
			if line := ParseLine(raw); line.Text != "" && !yield(index, line) {
				return
			}
			index++
		}
	}
}

func Scan(r io.Reader, maxLine int) iter.Seq2[Line, error] {
	return func(yield func(Line, error) bool) {
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, min(maxLine, 4096)), maxLine)
		first := true
		for scanner.Scan() {
			raw := scanner.Text()
			if first {
				raw = strings.TrimPrefix(raw, UTF8BOM)
				first = false
			}
			if line := ParseLine(raw); line.Text != "" && !yield(line, nil) {
				return
			}
		}
		if err := scanner.Err(); err != nil {
			yield(Line{}, err)
		}
	}
}

// Span addresses a physical section in Document.Lines. End is exclusive.
type Span struct {
	Name        string
	Header, End int
}

func (d *Document) Sections() iter.Seq[Span] {
	return func(yield func(Span) bool) {
		current := Span{Header: -1}
		for i, raw := range d.Lines {
			name, ok := SectionName(raw)
			if !ok {
				continue
			}
			if current.Header >= 0 {
				current.End = i
				if !yield(current) {
					return
				}
			}
			current = Span{Name: name, Header: i}
		}
		if current.Header >= 0 {
			current.End = len(d.Lines)
			yield(current)
		}
	}
}

func (d *Document) Namespace() (string, bool) {
	var name string
	var found bool
	for _, raw := range d.Lines {
		line := ParseLine(raw)
		if line.Kind == Header {
			break
		}
		if line.Kind == Assignment && strings.EqualFold(line.Key, "namespace") {
			name, found = line.Value, true
		}
	}
	return name, found
}

func (d *Document) AssignmentIndex(section Span, key string) int {
	for offset, raw := range d.Lines[section.Header+1 : section.End] {
		line := ParseLine(raw)
		if line.Kind == Assignment && strings.EqualFold(line.Key, key) && line.hasValue(section.Name) {
			return section.Header + 1 + offset
		}
	}
	return -1
}

func (d *Document) Value(section Span, key string) (string, bool) {
	if index := d.AssignmentIndex(section, key); index >= 0 {
		return ParseLine(d.Lines[index]).Value, true
	}
	return "", false
}

// HasAssignmentFold checks every occurrence, including commands in separate branches.
func (d *Document) HasAssignmentFold(section Span, key, value string) bool {
	for _, raw := range d.Lines[section.Header+1 : section.End] {
		line := ParseLine(raw)
		if line.Kind == Assignment && strings.EqualFold(line.Key, key) && strings.EqualFold(line.Value, value) {
			return true
		}
	}
	return false
}

func startsQuote(text string, index int) bool {
	if text[index] != '\'' {
		return text[index] == '"'
	}
	prefix := strings.TrimRight(text[:index], " \t")
	return prefix == "" || strings.IndexByte("=,(", prefix[len(prefix)-1]) >= 0
}

// WithoutInlineComment is for tools that accept trailing annotations on
// commands. Runtime entries and key bindings retain semicolons verbatim.
func WithoutInlineComment(text string) string {
	if strings.Contains(text, ";") {
		var quote byte
		for i := range len(text) {
			c := text[i]
			if quote != 0 {
				if c == quote {
					quote = 0
				}
			} else if c == ';' {
				text = text[:i]
				break
			} else if startsQuote(text, i) {
				quote = c
			}
		}
	}
	return strings.TrimSpace(text)
}

// LastValue returns the final assignment in a sequence of commands.
func LastValue(lines []string, key string) string {
	for i := len(lines) - 1; i >= 0; i-- {
		name, value, ok := AssignmentParts(lines[i])
		if ok && strings.EqualFold(name, key) {
			return value
		}
	}
	return ""
}

func (line Line) hasValue(section string) bool {
	return line.Value != "" ||
		strings.EqualFold(line.Key, "fingerprint") && strings.HasPrefix(strings.ToLower(section), "textureoverride")
}
