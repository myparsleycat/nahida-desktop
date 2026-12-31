package frameswap

import (
	"slices"
	"strings"
)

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
