package frameswap

import (
	"regexp"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/modini"
)

type Section = modini.CommandSection

type Statement = modini.Statement

type Branch = modini.Branch

const (
	StatementPlain = modini.StatementPlain
	StatementIf    = modini.StatementIf
)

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

func CollectResources(text *modini.Document, sections []*Section) map[string]*Resource {
	out := make(map[string]*Resource)
	for _, section := range sections {
		if !IsResourceToken(section.Name) {
			continue
		}
		r := &Resource{Name: section.Name, Key: ResourceKey(section.Name), FilenameLine: -1, Section: section}
		for index := section.Header + 1; index < section.End; index++ {
			key, value, ok := modini.AssignmentParts(text.Lines[index])
			if !ok {
				continue
			}
			switch strings.ToLower(key) {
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
