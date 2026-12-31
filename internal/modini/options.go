package modini

import "strings"

// Option is a single-valued setting. Configuration editors keep a trailing
// comment after whitespace, while XXMI statements retain it in the value.
type Option struct {
	Key, Value     string
	prefix, suffix string
}

func ParseOption(raw string) (Option, bool) {
	line := strings.TrimSuffix(raw, "\r")
	key, value, ok := AssignmentParts(line)
	if !ok || key == "" || strings.ContainsAny(key, " \t\r\n\f;#") {
		return Option{}, false
	}

	right := strings.TrimLeft(line[strings.IndexByte(line, '=')+1:], " \t")
	value = value[:optionValueEnd(value)]
	return Option{Key: key, Value: value, prefix: line[:len(line)-len(right)], suffix: right[len(value):]}, true
}

func optionValueEnd(value string) int {
	quote := byte(0)
	for index := range len(value) {
		char := value[index]
		if quote != 0 {
			if char == quote && value[index-1] != '\\' {
				quote = 0
			}
			continue
		}
		if startsQuote(value, index) {
			quote = char
			continue
		}
		if (char == ';' || char == '#') && index > 0 && (value[index-1] == ' ' || value[index-1] == '\t') {
			return len(strings.TrimRight(value[:index], " \t"))
		}
	}
	return len(value)
}

func (o Option) Comment() string {
	return strings.TrimSpace(o.suffix)
}

func (o Option) WithValue(value string) string {
	return o.prefix + value + o.suffix
}

func (d *Document) FirstSection(name string) (Span, bool) {
	for span := range d.Sections() {
		if strings.EqualFold(span.Name, name) {
			return span, true
		}
	}
	return Span{}, false
}

func (d *Document) Option(section, key string) (string, bool) {
	for span := range d.Sections() {
		if !strings.EqualFold(span.Name, section) {
			continue
		}
		for _, line := range d.Lines[span.Header+1 : span.End] {
			if option, ok := ParseOption(line); ok && strings.EqualFold(option.Key, key) {
				return option.Value, true
			}
		}
	}
	return "", false
}

// MentionedOption includes disabled options and returns a zero option for prose.
func MentionedOption(line string) Option {
	option, _ := ParseOption(strings.TrimLeft(line, " \t;#"))
	return option
}

func (d *Document) MentionsOption(section, key string) bool {
	for span := range d.Sections() {
		if !strings.EqualFold(span.Name, section) {
			continue
		}
		for _, line := range d.Lines[span.Header+1 : span.End] {
			if strings.EqualFold(MentionedOption(line).Key, key) {
				return true
			}
		}
	}
	return false
}

// SetOption replaces the first active setting and removes stale duplicates
// across all sections of the same name. Repeated commands need line edits.
func (d *Document) SetOption(section, key, value string, spaced bool) {
	if d.rewriteOption(section, key, &value) {
		return
	}
	separator := "="
	if spaced {
		separator = " = "
	}
	line := key + separator + value
	span, ok := d.FirstSection(section)
	if !ok {
		lines := []string{"[" + section + "]", line}
		if len(d.Lines) > 0 && strings.TrimSpace(d.Lines[len(d.Lines)-1]) != "" {
			lines = append([]string{""}, lines...)
		}
		d.InsertLines(len(d.Lines), lines...)
		return
	}

	d.InsertLines(d.SectionEnd(span), line)
}

// SectionEnd is the insertion point before the blank lines closing a section.
func (d *Document) SectionEnd(span Span) int {
	end := span.End
	for end > span.Header+1 && strings.TrimSpace(d.Lines[end-1]) == "" {
		end--
	}
	return end
}

func (d *Document) RemoveOption(section, key string) {
	d.rewriteOption(section, key, nil)
}

func (d *Document) rewriteOption(section, key string, value *string) bool {
	active, replaced := false, false
	kept := 0
	for index, raw := range d.Lines {
		if name, ok := SectionName(raw); ok {
			active = strings.EqualFold(name, section)
		} else if active {
			if option, ok := ParseOption(raw); ok && strings.EqualFold(option.Key, key) {
				if value == nil || replaced {
					continue
				}
				d.SetLine(index, option.WithValue(*value))
				replaced = true
			}
		}
		if kept < index {
			d.Lines[kept] = d.Lines[index]
		}
		kept++
	}
	if kept < len(d.Lines) {
		d.DeleteLines(kept, len(d.Lines))
	}
	return replaced
}
