package modini

import (
	"bytes"
	"errors"
	"slices"
	"strings"
)

var ErrUTF16 = errors.New("utf-16 ini")

func IsUTF16(data []byte) bool {
	return bytes.HasPrefix(data, []byte{0xff, 0xfe}) || bytes.HasPrefix(data, []byte{0xfe, 0xff})
}

// Lines exclude the BOM and LF but keep each CR so mixed endings round-trip.
// Use the editing methods for changes that need to be tracked by Changed.
type Document struct {
	Lines    []string
	bom      bool
	terminal bool
	eol      string
	changed  bool
}

func Parse(data []byte) *Document {
	return ParseString(string(data))
}

func ParseString(text string) *Document {
	body, bom := strings.CutPrefix(text, UTF8BOM)
	body, terminal := strings.CutSuffix(body, "\n")
	d := &Document{bom: bom, terminal: terminal}
	if body != "" || terminal {
		d.Lines = strings.Split(body, "\n")
		crlf := 0
		for _, raw := range d.Lines {
			if strings.HasSuffix(raw, "\r") {
				crlf++
			}
		}
		if crlf*2 > len(d.Lines) || !terminal && crlf*2 == len(d.Lines) {
			d.eol = "\r"
		}
	}
	return d
}

// EOL returns the suffix to place before LF on inserted lines.
func (d *Document) EOL() string { return d.eol }

func (d *Document) LineEnding(index int) string {
	if !d.terminal && index == len(d.Lines)-1 {
		return ""
	}
	if strings.HasSuffix(d.Lines[index], "\r") {
		return "\r\n"
	}
	return "\n"
}

func (d *Document) Bytes() []byte {
	size := len(d.Lines)
	for _, raw := range d.Lines {
		size += len(raw)
	}
	if d.bom {
		size += len(UTF8BOM)
	}
	data := make([]byte, 0, size)
	if d.bom {
		data = append(data, UTF8BOM...)
	}
	for i, raw := range d.Lines {
		data = append(data, raw...)
		if i+1 < len(d.Lines) || d.terminal {
			data = append(data, '\n')
		}
	}
	return data
}

func (d *Document) String() string {
	if !d.bom && !d.terminal {
		return strings.Join(d.Lines, "\n")
	}
	return string(d.Bytes())
}

func (d *Document) Changed() bool { return d.changed }

// WithLines takes ownership of a freshly assembled set of raw lines.
func (d *Document) WithLines(lines []string) *Document {
	out := *d
	out.Lines = lines
	out.changed = d.changed || !slices.Equal(lines, d.Lines)
	return &out
}

func (d *Document) WithNormalizedLines(lines []string) *Document {
	out := make([]string, len(lines))
	for i, raw := range lines {
		out[i] = strings.TrimSuffix(raw, "\r")
		if d.eol != "" && (i+1 < len(lines) || d.terminal) {
			out[i] += d.eol
		}
	}
	return d.WithLines(out)
}

func (d *Document) SetLine(index int, text string) {
	if d.LineEnding(index) == "\r\n" {
		text = strings.TrimSuffix(text, "\r") + "\r"
	}
	if d.Lines[index] != text {
		d.Lines[index] = text
		d.changed = true
	}
}

// SetValue replaces the right side of an assignment, preserving its separator.
func (d *Document) SetValue(index int, value string) bool {
	raw := d.Lines[index]
	line := ParseLine(raw)
	if line.Kind != Assignment || line.Value == value {
		return false
	}
	start := strings.IndexByte(raw, '=') + 1
	start += len(LineIndent(raw[start:]))
	d.SetLine(index, raw[:start]+value+raw[start+len(line.Value):])
	return true
}

func (d *Document) RemoveAssignments(section Span, key string) {
	start := section.Header + 1
	body := slices.DeleteFunc(d.Lines[start:section.End], func(raw string) bool {
		name, _, ok := AssignmentParts(raw)
		return ok && strings.EqualFold(name, key)
	})
	d.DeleteLines(start+len(body), section.End)
}

func (d *Document) InsertLines(index int, lines ...string) {
	if len(lines) == 0 {
		return
	}
	appended := index == len(d.Lines) && !d.terminal
	if d.eol != "" {
		lines = slices.Clone(lines)
		for i := range lines {
			if !appended || i+1 < len(lines) {
				lines[i] += d.eol
			}
		}
		if appended && index > 0 {
			d.Lines[index-1] += d.eol
		}
	}
	d.Lines = slices.Insert(d.Lines, index, lines...)
	d.changed = true
}

func (d *Document) DeleteLines(first, end int) {
	if first == end {
		return
	}
	tail := end == len(d.Lines)
	d.Lines = slices.Delete(d.Lines, first, end)
	if tail && !d.terminal && first > 0 {
		d.Lines[first-1] = strings.TrimSuffix(d.Lines[first-1], "\r")
	}
	d.changed = true
}
