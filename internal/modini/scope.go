package modini

import "strings"

// Only prefix sections are local to included files (IniHandler.cpp, SectionPrefix).
var commandPrefixes = [...]string{
	"TextureOverride", "CommandList", "ShaderOverride", "FingerprintOverride", "FingerprintFix",
	"CustomShader", "ShaderRegex", "FingerprintRegex", "BuiltInCommandList", "BuiltInCustomShader",
}

var regularPrefixes = [...]string{
	"WebUI", "TextureLayout", "Material", "Sound", "EmissionSource", "Pool", "Resource", "Filter", "Key",
	"Include", "Preset",
}

func sectionKind(name string) (prefix string, commands bool) {
	for _, prefix := range commandPrefixes {
		if len(name) >= len(prefix) && strings.EqualFold(name[:len(prefix)], prefix) {
			return name[:len(prefix)], true
		}
	}
	for _, prefix := range regularPrefixes {
		if len(name) >= len(prefix) && strings.EqualFold(name[:len(prefix)], prefix) {
			return name[:len(prefix)], false
		}
	}
	switch strings.ToLower(name) {
	case "constants",
		"present",
		"profile",
		"clearrendertargetview",
		"cleardepthstencilview",
		"clearunorderedaccessviewuint",
		"clearunorderedaccessviewfloat":
		return "", true
	}
	return "", false
}

func SectionPrefix(name string) string {
	prefix, _ := sectionKind(name)
	return prefix
}

func AllowsCommands(name string) bool {
	_, commands := sectionKind(name)
	return commands
}

// Scope selects the active lines of one file. Initialize Namespace with the
// include path, or leave it empty for the main INI. It does not execute expressions.
type Scope struct {
	Namespace string
	Name      string
	Prefix    string
	seen      map[string]struct{}
	started   bool
	override  bool
	commands  bool
}

func (s *Scope) Accept(line Line) bool {
	if line.Kind == Header {
		s.started = true
		s.Name = ""
		s.Prefix, s.commands = sectionKind(line.Name)
		s.override = s.Namespace != "" && s.Prefix == ""
		if line.Name == "" {
			return false
		}
		if !s.override {
			id := strings.ToLower(line.Name)
			if _, dup := s.seen[id]; dup {
				return false
			}
			if s.seen == nil {
				s.seen = make(map[string]struct{})
			}
			s.seen[id] = struct{}{}
		}
		s.Name = line.Name
		return true
	}
	if !s.started {
		if line.Kind != Assignment {
			return false
		}
		if strings.EqualFold(line.Key, "namespace") {
			s.Namespace = line.Value
			return true
		}
		return strings.EqualFold(line.Key, "condition")
	}
	if s.Name == "" {
		return false
	}
	switch line.Kind {
	case Command:
		return s.commands
	case Assignment:
		return line.hasValue(s.Name) || strings.EqualFold(s.Name, "Rendering")
	default:
		return false
	}
}

// Section keeps the command sequence apart from case-insensitive setting
// lookups. A repeated draw or run must survive even if its key is indexed.
type Section struct {
	Header, Name string
	Lines        []string
	Values       map[string]string
}

func (s Section) Title() string { return s.Header + s.Name }

func (s Section) Value(key string) string { return s.Values[strings.ToLower(key)] }

// SetValue updates the lookup for this projection. Use Document for source edits.
func (s *Section) SetValue(key, value string) {
	if s.Values == nil {
		s.Values = make(map[string]string)
	}
	s.Values[strings.ToLower(key)] = value
}

func RuntimeSections(text, namespace string) []Section {
	scope := Scope{Namespace: namespace}
	var sections []Section
	var section *Section
	globals := make(map[string]int)
	for _, line := range Entries(text) {
		if !scope.Accept(line) {
			continue
		}
		if line.Kind == Header {
			header := scope.Prefix
			if header == "" {
				header = line.Name
				id := strings.ToLower(header)
				if index, ok := globals[id]; ok {
					section = &sections[index]
					continue
				}
				globals[id] = len(sections)
			}
			sections = append(sections, Section{Header: header, Name: line.Name[len(header):]})
			section = &sections[len(sections)-1]
			continue
		}
		if section == nil {
			continue
		}
		section.Lines = append(section.Lines, line.Text)
		if line.Kind == Assignment && line.hasValue(scope.Name) {
			key := strings.ToLower(line.Key)
			if _, exists := section.Values[key]; !exists || scope.override {
				section.SetValue(key, line.Value)
			}
		}
	}
	return sections
}
