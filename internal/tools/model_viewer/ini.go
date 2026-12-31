package modelviewer

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/platform"
)

const (
	maxModelViewerINIFiles = 64
	maxModelViewerINIDepth = 3
)

type modelViewerINILine struct {
	Text    string
	INIPath string
	LineNo  int
	Section string
}

type modelViewerParsedINI struct {
	Sections  []modINISection
	Lines     map[string][]modelViewerINILine
	Namespace string
}

type modelViewerVariableName struct {
	PublicID string
	Label    string
	Form     string
}

var (
	modelViewerVariableUseRE  = regexp.MustCompile(`\$(\w+)`)
	modelViewerVariableDeclRE = regexp.MustCompile(`(?i)^(?:global\s+(?:persist?\s+)?|persist\s+global\s+)\$(\w+)\b`)
	modelViewerZZMIResourceRE = regexp.MustCompile(`(?i)Resource\\ZZMI\\(?:Diffuse|NormalMap|LightMap|MaterialMap)`)
	modelViewerZZMICommandRE  = regexp.MustCompile(
		`(?i)^(?:(?:pre|post)\s+)?run\s*=\s*CommandList(?:\\ZZMI(?:v1)?\\|SkinTexture$)`,
	)
	modelViewerWWMIMarkerRE = regexp.MustCompile(
		`(?i)(?:global\s+\$required_wwmi_version\b|(?:Resource|CommandList|\$)\\WWMIv1\\)`,
	)
	modelViewerEFMIMarkerRE = regexp.MustCompile(
		`(?i)(?:global\s+\$required_efmi_version\b|(?:Resource|CommandList|\$)\\EFMIv1\\)`,
	)
	modelViewerRabbitFXRE = regexp.MustCompile(
		`(?i)(?:Resource\\RabbitFX\\(?:Diffuse|NormalMap|LightMap|MaterialMap)|run\s*=\s*CommandList\\RabbitFX\\SetTextures\b)`,
	)
	modelViewerGIMIMarkerRE       = regexp.MustCompile(`(?i)(?:Resource|CommandList|\$)\\GIMI\\`)
	modelViewerGIMISectionRE      = regexp.MustCompile(`(?i)(?:Position|VertexLimitRaise)$`)
	modelViewerSRMIMarkerRE       = regexp.MustCompile(`(?i)(?:Resource|CommandList|\$)\\SRMI\\`)
	modelViewerSRMIBlendSectionRE = regexp.MustCompile(`(?i)(?:Head|Hair)Blend$`)
	modelViewerScopeTokenRE       = regexp.MustCompile(`^` + modelViewerScopeTokenPrefix + `\d+`)
)

const modelViewerScopeTokenPrefix = "mvscope"

// unscopedModelViewerVariable returns the INI name behind a normalized
// variable that scopeModelViewerSections renamed, for checks that look for a
// variable by the name the INI gives it.
func unscopedModelViewerVariable(name string) string {
	return modelViewerScopeTokenRE.ReplaceAllString(name, "")
}

func hasModelViewerRabbitFX(sections []modINISection) bool {
	for _, section := range sections {
		for _, line := range section.Lines {
			if modelViewerLineMayMatch(line, "rabbitfx") && modelViewerRabbitFXRE.MatchString(line) {
				return true
			}
		}
	}
	return false
}

// The second result tells whether the profile also establishes the up axis.
// Position and blend section names alone occur in both Y-up and Z-up mods.
func matchModelViewerProfile(
	sections []modINISection, registered ModelViewerMaterialProfile, wwmiBuffers bool,
) (ModelViewerMaterialProfile, bool) {
	if registered != "" {
		if registered == modelViewerWWMIProfile && hasModelViewerRabbitFX(sections) {
			return modelViewerRabbitFXProfile, true
		}
		return registered, true
	}

	wwmi := declaresModelViewerConstant(sections, "requiredwwmiversion")
	efmi := declaresModelViewerConstant(sections, "requiredefmiversion")
	var zzmiResource, zzmiCommand, gimi, srmi bool
	for _, section := range sections {
		for _, line := range section.Lines {
			wwmi = wwmi || modelViewerLineMayMatch(line, "wwmi") && modelViewerWWMIMarkerRE.MatchString(line)
			efmi = efmi || modelViewerLineMayMatch(line, "efmi") && modelViewerEFMIMarkerRE.MatchString(line)
			if !zzmiResource {
				zzmi := modelViewerLineMayMatch(line, "zzmi")
				zzmiResource = zzmi && modelViewerZZMIResourceRE.MatchString(line)
				zzmiCommand = zzmiCommand || (zzmi || modelViewerLineMayMatch(line, "skintexture")) &&
					modelViewerZZMICommandRE.MatchString(line)
			}
			gimi = gimi || modelViewerLineMayMatch(line, "gimi") && modelViewerGIMIMarkerRE.MatchString(line)
			srmi = srmi || modelViewerLineMayMatch(line, "srmi") && modelViewerSRMIMarkerRE.MatchString(line)
		}
	}
	if wwmi && hasModelViewerRabbitFX(sections) {
		return modelViewerRabbitFXProfile, true
	}
	if zzmiResource {
		return modelViewerZZMIProfile, true
	}
	if efmi {
		return modelViewerEFMIProfile, true
	}
	if wwmi {
		return modelViewerWWMIProfile, true
	}
	if srmi {
		return modelViewerSRMIProfile, true
	}
	if gimi {
		return modelViewerGIMIProfile, true
	}

	// Other games' texture bindings sometimes also call ZZMI's SetTextures.
	if zzmiCommand {
		return modelViewerZZMIProfile, true
	}
	if wwmiBuffers {
		if hasModelViewerRabbitFX(sections) {
			return modelViewerRabbitFXProfile, true
		}
		return modelViewerWWMIProfile, true
	}

	// Section names overlap across games. Classic Y-up exports bind the blend buffer to vb1
	// separately, while ZZMI exports bind all three component buffers in the blend override.
	var classic ModelViewerMaterialProfile
	var separateBlend bool
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "TextureOverride") {
			continue
		}
		if component, ok := trimModelViewerOverrideSuffix(section.Name, "Blend"); ok {
			vb1 := section.Value("vb1")
			if strings.EqualFold(section.Value("checktextureoverride"), "ib") &&
				strings.EqualFold(section.Value("vb0"), "Resource"+component+"Position") &&
				strings.EqualFold(vb1, "Resource"+component+"Texcoord") &&
				strings.EqualFold(section.Value("vb2"), "Resource"+component+"Blend") {
				return modelViewerZZMIProfile, true
			}
			if strings.EqualFold(vb1, "Resource"+component+"Blend") &&
				strings.EqualFold(section.Value("handling"), "skip") &&
				section.Value("vb2") == "" {
				separateBlend = true
			}
		}
		if modelViewerSRMIBlendSectionRE.MatchString(section.Name) {
			classic = modelViewerSRMIProfile
		} else if classic == "" && modelViewerGIMISectionRE.MatchString(section.Name) {
			classic = modelViewerGIMIProfile
		}
	}
	return classic, classic != "" && separateBlend
}

// modelViewerLineMayMatch reports whether a case-insensitive expression that needs literal, which is lower-case ASCII
// starting with a letter, can match line. Lines outside ASCII always may, since case folding also matches some
// non-ASCII letters.
func modelViewerLineMayMatch(line, literal string) bool {
	for start := 0; start+len(literal) <= len(line); start++ {
		if line[start]|0x20 == literal[0] && strings.EqualFold(line[start:start+len(literal)], literal) {
			return true
		}
	}
	return !isModelViewerASCII(line)
}

func isModelViewerASCII(value string) bool {
	for i := range len(value) {
		if value[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// The viewer combines repeated sections and accepts trailing annotations
// except on key bindings, where a semicolon may itself be the bound key.
func parseModelViewerINI(text, iniPath string) modelViewerParsedINI {
	parsed := modelViewerParsedINI{Lines: make(map[string][]modelViewerINILine)}
	indexes := make(map[string]int)
	var current string
	var section *modINISection
	preamble := true
	for index, line := range modini.Entries(text) {
		if line.Kind == modini.Header {
			preamble = false
			current = line.Name
			section = nil
			if current == "" {
				continue
			}
			at, exists := indexes[current]
			if !exists {
				header, name := current, current
				switch prefix := modini.SectionPrefix(current); strings.ToLower(prefix) {
				case "textureoverride", "shaderoverride", "resource", "commandlist", "customshader", "filter":
					header, name = prefix, current[len(prefix):]
				default:
					if strings.EqualFold(current, "Constants") || strings.EqualFold(current, "Present") {
						name = ""
					}
				}
				at = len(parsed.Sections)
				indexes[current] = at
				parsed.Sections = append(parsed.Sections, modINISection{Header: header, Name: name})
			}
			section = &parsed.Sections[at]
			continue
		}
		if preamble && strings.EqualFold(line.Key, "namespace") {
			parsed.Namespace = modini.WithoutInlineComment(line.Value)
		}
		if section == nil {
			continue
		}
		if !strings.EqualFold(line.Key, "key") && !strings.EqualFold(line.Key, "back") {
			if code := modini.WithoutInlineComment(line.Text); code != line.Text {
				line = modini.ParseLine(code)
			}
		}
		section.Lines = append(section.Lines, line.Text)
		parsed.Lines[current] = append(parsed.Lines[current], modelViewerINILine{
			Text: line.Text, INIPath: iniPath, LineNo: index + 1, Section: current,
		})
		if line.Kind == modini.Assignment {
			section.SetValue(line.Key, stripModelViewerQuotes(line.Value))
		}
	}
	return parsed
}

func readModelViewerINI(iniPath string, files *modFiles) (modelViewerParsedINI, error) {
	raw, err := files.readFile(iniPath)
	if err != nil {
		return modelViewerParsedINI{}, err
	}
	return parseModelViewerINI(string(raw), iniPath), nil
}

func discoverModelViewerActiveINIs(folder string, files *modFiles, reports ...func(error)) ([]string, error) {
	less := platform.NewLocaleLess()
	paths := activeModelViewerINIs(folder, less, files, reports...)
	if len(paths) >= maxModelViewerINIFiles {
		return paths, nil
	}
	var walk func(string, int)
	walk = func(current string, depth int) {
		if len(paths) >= maxModelViewerINIFiles {
			return
		}
		entries, err := os.ReadDir(current)
		if err != nil {
			for _, report := range reports {
				report(err)
			}
			return
		}
		var dirs []os.DirEntry
		for _, entry := range entries {
			// 3DMigoto loads nothing below a DISABLED folder, such as the backup a
			// merge leaves.
			if entry.IsDir() && !strings.HasPrefix(strings.ToUpper(entry.Name()), "DISABLED") {
				dirs = append(dirs, entry)
			}
		}
		sort.SliceStable(dirs, func(i, j int) bool { return less(dirs[i].Name(), dirs[j].Name()) })
		if depth > 0 {
			for _, iniPath := range activeModelViewerINIs(current, less, files, reports...) {
				paths = append(paths, iniPath)
				if len(paths) >= maxModelViewerINIFiles {
					return
				}
			}
		}
		if depth >= maxModelViewerINIDepth {
			return
		}
		for _, dir := range dirs {
			walk(filepath.Join(current, dir.Name()), depth+1)
			if len(paths) >= maxModelViewerINIFiles {
				return
			}
		}
	}
	walk(folder, 0)
	return paths, nil
}

func activeModelViewerINIs(
	folder string,
	less func(string, string) bool,
	files *modFiles,
	reports ...func(error),
) []string {
	entries, err := files.readDir(folder)
	if err != nil {
		for _, report := range reports {
			report(err)
		}
		return nil
	}
	var paths []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".ini") ||
			strings.HasPrefix(strings.ToUpper(entry.Name()), "DISABLED") {
			continue
		}
		paths = append(paths, filepath.Join(folder, entry.Name()))
	}
	sort.SliceStable(paths, func(i, j int) bool { return less(filepath.Base(paths[i]), filepath.Base(paths[j])) })
	return paths
}

// modelViewerINIScope names what one INI of a folder contributes: prefix
// scopes its variables' public IDs, meshKey starts its meshes' IDs and form is
// the folder holding it, relative to the mod folder.
type modelViewerINIScope struct {
	prefix, meshKey, form string
}

// modelViewerINIScopes keeps the names an INI's file name gives wherever that
// name is unique, and adds its folder where several share it, as a bundle of
// a character's forms does with one INI name in each form's folder.
func modelViewerINIScopes(iniPaths []string, folder string) []modelViewerINIScope {
	scopes := make([]modelViewerINIScope, len(iniPaths))
	stems := make(map[string]int, len(iniPaths))
	for _, iniPath := range iniPaths {
		stems[strings.ToLower(modelViewerINIStem(iniPath))]++
	}
	for index, iniPath := range iniPaths {
		scope := &scopes[index]
		scope.meshKey = modelViewerNormalizeKey(filepath.Base(iniPath))
		if len(iniPaths) == 1 {
			continue
		}
		scope.form = "."
		if relative, err := filepath.Rel(folder, filepath.Dir(iniPath)); err == nil {
			scope.form = filepath.ToSlash(relative)
		}
		stem := modelViewerINIStem(iniPath)
		if stems[strings.ToLower(stem)] == 1 {
			scope.prefix = stem + "::"
			continue
		}
		scope.prefix = path.Join(scope.form, stem) + "::"
		// Normalized keys drop every character outside a-z and 0-9, which may
		// be the whole folder name.
		sum := sha256.Sum256([]byte(strings.ToLower(scope.form)))
		scope.meshKey += hex.EncodeToString(sum[:4])
	}
	return scopes
}

func modelViewerINIStem(iniPath string) string {
	return strings.TrimSuffix(filepath.Base(iniPath), filepath.Ext(iniPath))
}

func canonicalModelViewerVariables(sections []modINISection) map[string]string {
	declared := make(map[string]string)
	seen := make(map[string]string)
	for _, section := range sections {
		for _, line := range section.Lines {
			trimmed := strings.TrimSpace(line)
			if match := modelViewerVariableDeclRE.FindStringSubmatch(trimmed); len(match) == 2 {
				key := strings.ToLower(match[1])
				if _, exists := declared[key]; !exists {
					declared[key] = match[1]
				}
			}
			for _, match := range modelViewerVariableUseRE.FindAllStringSubmatch(trimmed, -1) {
				key := strings.ToLower(match[1])
				if _, exists := seen[key]; !exists {
					seen[key] = match[1]
				}
			}
		}
	}
	for key, name := range seen {
		if _, exists := declared[key]; !exists {
			declared[key] = name
		}
	}
	return declared
}

// scopeModelViewerSections assigns a collision-free internal token to each INI
// variable. Public IDs are restored only after the Electron-compatible payload
// has been assembled.
func scopeModelViewerSections(
	sections []modINISection,
	scopeIndex int,
	publicPrefix, form string,
) ([]modINISection, map[string]modelViewerVariableName) {
	canonical := canonicalModelViewerVariables(sections)
	internalByLower := make(map[string]string, len(canonical))
	publicByInternal := make(map[string]modelViewerVariableName, len(canonical))
	for lower, name := range canonical {
		internal := modelViewerScopeToken(scopeIndex, name)
		internalByLower[lower] = internal
		publicByInternal[modelViewerNormalizeKey(internal)] = modelViewerVariableName{
			PublicID: publicPrefix + name,
			Label:    name,
			Form:     form,
		}
	}
	output := make([]modINISection, len(sections))
	for index, section := range sections {
		output[index] = modINISection{Header: section.Header, Name: section.Name}
		lines := make([]string, 0, len(section.Lines))
		for _, line := range section.Lines {
			lines = append(lines, modelViewerVariableUseRE.ReplaceAllStringFunc(line, func(token string) string {
				name := strings.TrimPrefix(token, "$")
				if internal := internalByLower[strings.ToLower(name)]; internal != "" {
					return "$" + internal
				}
				return token
			}))
		}
		setModelViewerSectionLines(&output[index], lines)
	}
	return output, publicByInternal
}

func modelViewerScopeToken(scopeIndex int, name string) string {
	return modelViewerScopeTokenPrefix + modelViewerString(scopeIndex) + modelViewerNormalizeKey(name)
}

// setModelViewerSectionLines replaces the lines of a section and rebuilds its
// values from them, as parseModelViewerINI derives them.
func setModelViewerSectionLines(section *modINISection, lines []string) {
	section.Lines = lines
	section.Values = nil
	for _, line := range lines {
		if key, value, ok := modini.AssignmentParts(line); ok {
			section.SetValue(key, stripModelViewerQuotes(value))
		}
	}
}

func rebaseModelViewerResources(sections []modINISection, iniPath, folder string) {
	relativeDir, err := filepath.Rel(folder, filepath.Dir(iniPath))
	if err != nil || relativeDir == "." || relativeDir == "" {
		return
	}
	for index := range sections {
		section := &sections[index]
		if !strings.EqualFold(section.Header, "Resource") {
			continue
		}
		filename := section.Value("filename")
		if filename == "" {
			continue
		}
		rebased := filepath.Clean(
			filepath.Join(relativeDir, filepath.FromSlash(strings.ReplaceAll(filename, `\`, "/"))),
		)
		section.SetValue("filename", rebased)
	}
}

func stripModelViewerQuotes(value string) string {
	if len(value) >= 2 &&
		(value[0] == '"' && value[len(value)-1] == '"' || value[0] == '\'' && value[len(value)-1] == '\'') {
		return value[1 : len(value)-1]
	}
	return value
}
