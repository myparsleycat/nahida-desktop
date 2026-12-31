package outlinetint

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

const (
	marker     = "; OutlineTint"
	mixKey     = "x162"
	darkKey    = "y162"
	resetMix   = mixKey + " = 0"
	defaultMix = 0.6
	// defaultDark is the share of the diffuse color the game's own outline
	// shader mixes in.
	defaultDark = 0.2
)

var (
	valueRE = regexp.MustCompile(`(?i)^\s*[xy]162\s*=\s*\S+`)
	// markers are the comments the tool may own, this one and the one of the
	// standalone Python tool it was ported from.
	markers = []string{marker, marker + " (외곽선 색 툴)"}

	errSelfCheck = errors.New("edited outline colors did not verify")
)

type tint struct{ mix, dark float64 }

func isMarker(text string) bool { return slices.Contains(markers, strings.TrimSpace(text)) }

func ownsLine(text string) bool {
	return valueRE.MatchString(text) || strings.HasPrefix(strings.TrimSpace(text), marker)
}

// readTint returns the outline color the part sets. ok is false for a part
// with the game's own outline.
func readTint(doc *gimifx.Document, part gimifx.Part) (value tint, ok bool) {
	texts, _ := doc.PartLines(part)
	found := map[string]float64{}
	for _, text := range texts {
		key, raw := gimifx.KeyValue(text)
		if _, seen := found[key]; seen || key != mixKey && key != darkKey {
			continue
		}
		raw, _, _ = strings.Cut(raw, ";")
		if number, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil {
			found[key] = number
		}
	}
	value = tint{mix: found[mixKey], dark: defaultDark}
	if dark, ok := found[darkKey]; ok {
		value.dark = dark
	}
	return value, value.mix != 0
}

// isCustom reports an outline written by hand in a way the tool would break:
// one that depends on a condition, or several values without the tool's mark.
func isCustom(doc *gimifx.Document, part gimifx.Part) bool {
	texts, nested := doc.PartLines(part)
	count := 0
	for i, text := range texts {
		if key, _ := gimifx.KeyValue(text); key == mixKey {
			if nested[i] > 0 {
				return true
			}
			count++
		}
	}
	return count > 1 && !slices.ContainsFunc(texts, isMarker)
}

func findPart(doc *gimifx.Document, id string) (gimifx.Part, bool) {
	parts := doc.Parts()
	i := slices.IndexFunc(parts, func(p gimifx.Part) bool { return p.ID == id })
	if i < 0 {
		return gimifx.Part{}, false
	}
	return parts[i], true
}

// setTint gives the part an outline color, or the game's own when value is nil.
func setTint(doc *gimifx.Document, id string, value *tint) {
	part, ok := findPart(doc, id)
	if !ok {
		return
	}
	doc.RemovePartLines(part, ownsLine)
	if value == nil {
		return
	}
	if part, ok = findPart(doc, id); ok {
		doc.InsertPartLines(part, []string{
			marker,
			fmt.Sprintf("%s = %.2f", mixKey, value.mix),
			fmt.Sprintf("%s = %.2f", darkKey, value.dark),
		}, resetMix)
	}
}

// edit applies changes, by part ID, to a copy of doc and reads the result
// back: only outline lines may differ, and only the chosen parts may change.
func edit(doc *gimifx.Document, changes map[string]*tint) (*gimifx.Document, error) {
	out := doc.Clone()
	for _, part := range doc.Parts() {
		if value, ok := changes[part.ID]; ok {
			setTint(out, part.ID, value)
		}
	}

	if !slices.Equal(foreignLines(doc), foreignLines(out)) {
		return nil, fmt.Errorf("%w: a line of another feature changed", errSelfCheck)
	}
	before, after := doc.Parts(), out.Parts()
	if len(before) != len(after) {
		return nil, fmt.Errorf("%w: %d parts became %d", errSelfCheck, len(before), len(after))
	}
	for i, part := range before {
		want, tinted := readTint(doc, part)
		if value, ok := changes[part.ID]; ok {
			if tinted = value != nil; tinted {
				want = *value
			}
		}
		got, ok := readTint(out, after[i])
		if after[i].ID != part.ID || ok != tinted || ok && !sameTint(got, want) {
			return nil, fmt.Errorf("%w: part %s", errSelfCheck, part.Name)
		}
	}
	return out, nil
}

func sameTint(a, b tint) bool {
	near := func(x, y float64) bool { return x-y < 0.0051 && y-x < 0.0051 }
	return near(a.mix, b.mix) && near(a.dark, b.dark)
}

// foreignLines ignores line endings and trailing blank lines, which change when
// a part ends the file.
func foreignLines(doc *gimifx.Document) []string {
	text := strings.ReplaceAll(string(doc.Bytes()), "\r\n", "\n")
	lines := slices.DeleteFunc(strings.Split(text, "\n"), ownsLine)
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
