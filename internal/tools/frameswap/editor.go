package frameswap

import (
	"fmt"
	"slices"
	"strings"
)

// Editor collects line edits of one INI and applies them in one pass.
type Editor struct {
	text    *Text
	eol     string
	replace map[int][]string
	drop    map[int]bool
	before  map[int][]string
	after   map[int][]string
	tail    []string
	err     error
}

func NewEditor(text *Text) *Editor {
	return &Editor{
		text: text, eol: text.EOL(), replace: map[int][]string{}, drop: map[int]bool{},
		before: map[int][]string{}, after: map[int][]string{},
	}
}

func (e *Editor) Line(text string) string { return text + e.eol }

func (e *Editor) SetLine(index int, lines ...string) {
	if _, ok := e.replace[index]; ok || e.drop[index] {
		e.err = fmt.Errorf("line %d edited twice", index+1)
		return
	}
	e.replace[index] = lines
}

func (e *Editor) DropLines(first, last int) {
	for index := first; index <= last; index++ {
		if _, ok := e.replace[index]; ok || e.drop[index] {
			e.err = fmt.Errorf("line %d edited twice", index+1)
			return
		}
		e.drop[index] = true
	}
}

func (e *Editor) Apply() ([]byte, error) {
	if e.err != nil {
		return nil, e.err
	}
	out := make([]string, 0, len(e.text.Lines)+len(e.tail))
	for index, line := range e.text.Lines {
		out = append(out, e.before[index]...)
		switch {
		case e.drop[index]:
		case e.replace[index] != nil:
			out = append(out, e.replace[index]...)
		default:
			out = append(out, line)
		}
		out = append(out, e.after[index]...)
	}
	if len(e.tail) > 0 {
		if len(out) > 0 && StatementText(out[len(out)-1]) != "" {
			out = append(out, e.Line(""))
		}
		out = append(out, e.tail...)
	}
	result := &Text{bom: e.text.bom, Lines: out, terminal: e.text.terminal || len(e.tail) > 0}
	return result.Bytes(), nil
}

// RewriteLine replaces tokens of a raw line by index.
func RewriteLine(raw string, tokens []Token, replacements map[int]string) string {
	indices := make([]int, 0, len(replacements))
	for index := range replacements {
		indices = append(indices, index)
	}
	slices.Sort(indices)
	var out strings.Builder
	last := 0
	for _, index := range indices {
		tok := tokens[index]
		out.WriteString(raw[last:tok.Start])
		out.WriteString(replacements[index])
		last = tok.End
	}
	out.WriteString(raw[last:])
	return out.String()
}

func (e *Editor) InsertBefore(index int, lines ...string) {
	e.before[index] = append(e.before[index], lines...)
}

func (e *Editor) InsertAfter(index int, lines ...string) {
	e.after[index] = append(e.after[index], lines...)
}

func (e *Editor) Append(lines ...string) {
	e.tail = append(e.tail, lines...)
}

func (e *Editor) Err() error {
	return e.err
}
