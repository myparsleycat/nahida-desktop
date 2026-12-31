package modini

import (
	"fmt"
	"strings"
)

// Editor collects line edits of one INI and applies them in one pass.
type Editor struct {
	text    *Document
	eol     string
	replace map[int][]string
	before  map[int][]string
	after   map[int][]string
	tail    []string
	err     error
}

func NewEditor(text *Document) *Editor {
	return &Editor{
		text: text, eol: text.EOL(), replace: map[int][]string{},
		before: map[int][]string{}, after: map[int][]string{},
	}
}

func (e *Editor) Line(text string) string { return text + e.eol }

func (e *Editor) SetLine(index int, lines ...string) {
	if index < 0 || index >= len(e.text.Lines) {
		e.err = fmt.Errorf("invalid INI line %d", index+1)
		return
	}
	if _, ok := e.replace[index]; ok {
		e.err = fmt.Errorf("line %d edited twice", index+1)
		return
	}
	e.replace[index] = lines
}

func (e *Editor) DropLines(first, last int) {
	if first < 0 || last >= len(e.text.Lines) || last < first {
		e.err = fmt.Errorf("invalid INI range %d..%d", first+1, last+1)
		return
	}
	for index := first; index <= last; index++ {
		e.SetLine(index)
	}
}

func (e *Editor) Apply() ([]byte, error) {
	doc, err := e.ApplyDocument()
	if err != nil {
		return nil, err
	}
	return doc.Bytes(), nil
}

func (e *Editor) ApplyDocument() (*Document, error) {
	if e.err != nil {
		return nil, e.err
	}

	end := len(e.text.Lines)
	out := make([]string, 0, end+len(e.tail))
	for i, raw := range e.text.Lines {
		out = append(out, e.before[i]...)
		if lines, ok := e.replace[i]; ok {
			out = append(out, lines...)
		} else {
			if i+1 == end && !e.text.terminal && len(e.after[i])+len(e.before[end])+len(e.tail) > 0 {
				raw += e.eol
			}
			out = append(out, raw)
		}
		out = append(out, e.after[i]...)
	}
	out = append(out, e.before[end]...)
	if len(e.tail) > 0 {
		if len(out) > 0 && StatementText(out[len(out)-1]) != "" {
			out = append(out, e.Line(""))
		}
		out = append(out, e.tail...)
	} else if !e.text.terminal && len(out) > 0 {
		_, replaced := e.replace[end-1]
		if replaced || len(e.before[end])+len(e.after[end-1]) > 0 {
			out[len(out)-1] = strings.TrimSuffix(out[len(out)-1], "\r")
		}
	}
	result := e.text.WithLines(out)
	if len(e.tail) > 0 {
		result.terminal = true
		result.changed = true
	}
	return result, nil
}

func (e *Editor) InsertBefore(index int, lines ...string) {
	if index < 0 || index > len(e.text.Lines) {
		e.err = fmt.Errorf("invalid INI line %d", index+1)
		return
	}
	e.before[index] = append(e.before[index], lines...)
}

// InsertBlock inserts LF-delimited generated text at an original line boundary.
func (e *Editor) InsertBlock(index int, text string) {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = e.Line(strings.TrimSuffix(line, "\r"))
	}
	e.InsertBefore(index, lines...)
}

func (e *Editor) InsertAfter(index int, lines ...string) {
	if index < 0 || index >= len(e.text.Lines) {
		e.err = fmt.Errorf("invalid INI line %d", index+1)
		return
	}
	e.after[index] = append(e.after[index], lines...)
}

func (e *Editor) Append(lines ...string) {
	e.tail = append(e.tail, lines...)
}

func (e *Editor) Err() error {
	return e.err
}
