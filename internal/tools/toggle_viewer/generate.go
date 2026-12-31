package toggleviewer

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"nahida.live/desktop/internal/modini"
)

const (
	defaultHotkey   = "ctrl H"
	artifactININame = "toggle-viewer.ini"
	artifactTXTName = "toggle-viewer.txt"
)

type toggleKeySection struct {
	sectionName string
	keyValue    string
	backValue   string
}

type toggleViewerSource struct {
	iniPath string
	keys    []toggleKeySection
	hash    string
}

// toggleViewerArtifact is the single toggle-viewer pair of one folder. 3DMigoto loads every INI in
// the folder, so all sources there share it instead of overwriting each other's key list.
type toggleViewerArtifact struct {
	targetINIPaths []string
	toggleTXTPath  string
	toggleINIPath  string
	toggleTXTHash  string
	toggleINIHash  string
	txtContent     string
	iniContent     string
}

var functionKeyRE = regexp.MustCompile(`^F\d+$`)

// findToggleKeySections returns the key sections that switch a variable between states: a cycle
// through at least two values, or a toggle, which flips its single value with the variable's default.
func findToggleKeySections(sections []modini.Section) []toggleKeySection {
	var out []toggleKeySection
	for _, section := range sections {
		if !strings.EqualFold(section.Header, "key") {
			continue
		}
		minValues := 0
		switch strings.ToLower(section.Value("type")) {
		case "cycle":
			minValues = 2
		case "toggle":
			minValues = 1
		default:
			continue
		}
		switches := false
		for _, raw := range section.Lines {
			entry := modini.ParseLine(raw)
			if !strings.HasPrefix(entry.Key, "$") {
				continue
			}
			count := 0
			for _, value := range strings.Split(entry.Value, ",") {
				if strings.TrimSpace(value) != "" {
					count++
				}
			}
			if count >= minValues {
				switches = true
				break
			}
		}
		key := section.Value("key")
		if !switches || key == "" {
			continue
		}
		out = append(
			out,
			toggleKeySection{sectionName: section.Title(), keyValue: key, backValue: section.Value("back")},
		)
	}
	return out
}

func resolveTogglePositionHash(sections []modini.Section) string {
	var textureSections, resourceSections []modini.Section
	for _, section := range sections {
		lower := strings.ToLower(section.Header)
		if lower == "textureoverride" {
			textureSections = append(textureSections, section)
		}
		if lower == "resource" {
			resourceSections = append(resourceSections, section)
		}
	}
	for _, section := range textureSections {
		if strings.Contains(strings.ToLower(section.Title()), "bodyposition") {
			if hash := section.Value("hash"); hash != "" {
				return hash
			}
		}
	}
	bodyPositionResources := toggleResourceNameSet(resourceSections, "bodyposition")
	if len(bodyPositionResources) > 0 {
		if hash := hashForReferencedResource(textureSections, bodyPositionResources, false); hash != "" {
			return hash
		}
	}
	positionResources := toggleResourceNameSet(resourceSections, "position")
	if len(positionResources) > 0 {
		if hash := hashForReferencedResource(textureSections, positionResources, true); hash != "" {
			return hash
		}
	}
	for _, section := range resourceSections {
		if !strings.Contains(strings.ToLower(section.Title()), "position") {
			continue
		}
		for _, texture := range textureSections {
			if strings.EqualFold(texture.Value("vb0"), section.Title()) {
				if hash := texture.Value("hash"); hash != "" {
					return hash
				}
			}
		}
		break
	}
	for _, section := range sections {
		if !strings.EqualFold(section.Title(), "CommandListOverrideSharedResources") ||
			!strings.Contains(strings.ToLower(section.Value("vb0")), "position") {
			continue
		}
		for _, texture := range textureSections {
			if strings.Contains(strings.ToLower(texture.Title()), "component") {
				if hash := texture.Value("hash"); hash != "" {
					return hash
				}
			}
		}
	}
	return ""
}

func toggleResourceNameSet(sections []modini.Section, fragment string) map[string]bool {
	out := make(map[string]bool)
	for _, section := range sections {
		if strings.Contains(strings.ToLower(section.Title()), fragment) {
			out[strings.ToLower(section.Title())] = true
		}
	}
	return out
}

func hashForReferencedResource(textures []modini.Section, names map[string]bool, bodyOnly bool) string {
	for _, section := range textures {
		if bodyOnly && !strings.Contains(strings.ToLower(section.Title()), "body") {
			continue
		}
		if names[strings.ToLower(section.Value("vb0"))] {
			if hash := section.Value("hash"); hash != "" {
				return hash
			}
		}
	}
	return ""
}

func buildToggleViewerTXT(sources []toggleViewerSource) string {
	lines := []string{"Mod: " + filepath.Base(filepath.Dir(sources[0].iniPath))}
	for _, source := range sources {
		lines = append(lines, "", "Ini: "+filepath.Base(source.iniPath))
		for _, key := range source.keys {
			lines = append(lines, "", key.sectionName+":", "    Key: "+formatToggleKeySequence(key.keyValue))
			if key.backValue != "" {
				lines = append(lines, "    Back: "+formatToggleKeySequence(key.backValue))
			}
		}
	}
	// The XXMI text shader draws from a 16x6 glyph atlas covering printable ASCII only, so any other
	// character would render as an unrelated glyph.
	return strings.Map(func(r rune) rune {
		if r == '\n' || r >= ' ' && r <= '~' {
			return r
		}
		return '?'
	}, strings.Join(lines, "\n")+"\n")
}

func buildToggleViewerINI(sources []toggleViewerSource, hotkey string) string {
	lines := []string{
		"[Constants]", "global $active = 0", "global $enabled = 0", "",
		"[Key]", "key = " + hotkey, "condition = $active == 1", "type = cycle", "$enabled = 0,1", "",
	}
	var hashes []string
	for _, source := range sources {
		if !slices.ContainsFunc(hashes, func(hash string) bool { return strings.EqualFold(hash, source.hash) }) {
			hashes = append(hashes, source.hash)
		}
	}
	// The hash is borrowed from the source mod, so match_priority marks the duplicate as intended;
	// without it XXMI reports a mod conflict on every load.
	for index, hash := range hashes {
		section := "[TextureOverrideCharacterPosition]"
		if index > 0 {
			section = fmt.Sprintf("[TextureOverrideCharacterPosition%d]", index+1)
		}
		lines = append(lines, section, "hash = "+hash, "match_priority = 0", "$active = 1", "")
	}
	lines = append(lines,
		"[Present]", "post $active = 0", "run = CommandListKey", "",
		"[CommandListKey]", "if $active == 1 && $enabled == 1",
		`    pre Resource\ShaderFixes\help.ini\NotificationParams = ResourceBox`,
		`    pre run = CustomShader\ShaderFixes\help.ini\FormatText`,
		`    pre Resource\ShaderFixes\help.ini\Notification = Resourcename1`, "endif", "",
		"[ResourceBox]", "type = StructuredBuffer", "array = 1",
		"data = R32_FLOAT   -0.95 -1 1 1      1 1 1 1    0 0 0 0.95   0.05 0.05     1 2   0  1.0", "",
		"[Resourcename1]", "type = buffer", "format = R8_UINT", "filename = "+artifactTXTName, "",
	)
	return strings.Join(lines, "\n")
}

func replaceToggleViewerHotkey(content, hotkey string) string {
	doc := modini.ParseString(content)
	if section, ok := doc.FirstSection("Key"); ok {
		if index := doc.AssignmentIndex(section, "key"); index >= 0 && doc.SetValue(index, hotkey) {
			return doc.String()
		}
	}
	return content
}

// parseToggleViewerSource returns nil when the INI does not qualify, reporting whether that is only
// because no position hash was found for its toggle keys.
func parseToggleViewerSource(iniPath, content string) (*toggleViewerSource, bool) {
	sections := modini.RuntimeSections(content, iniPath)
	keys := findToggleKeySections(sections)
	if len(keys) == 0 {
		return nil, false
	}
	hash := resolveTogglePositionHash(sections)
	if hash == "" {
		return nil, true
	}
	return &toggleViewerSource{iniPath: iniPath, keys: keys, hash: hash}, false
}

// buildToggleViewerArtifact expects sources from one folder in a stable order.
func buildToggleViewerArtifact(sources []toggleViewerSource, hotkey string) toggleViewerArtifact {
	dir := filepath.Dir(sources[0].iniPath)
	txt, ini := buildToggleViewerTXT(sources), buildToggleViewerINI(sources, hotkey)
	targets := make([]string, len(sources))
	for index, source := range sources {
		targets[index] = source.iniPath
	}
	return toggleViewerArtifact{
		targetINIPaths: targets, toggleTXTPath: filepath.Join(dir, artifactTXTName),
		toggleINIPath: filepath.Join(dir, artifactININame), toggleTXTHash: toggleContentSHA(txt),
		toggleINIHash: toggleContentSHA(ini), txtContent: txt, iniContent: ini,
	}
}

func toggleContentSHA(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func formatToggleKeySequence(value string) string {
	if value == "" {
		return ""
	}
	var labels []string
	for _, key := range strings.Split(value, " ") {
		if label := formatToggleKeyLabel(key); label != "" {
			labels = append(labels, label)
		}
	}
	return strings.Join(labels, " + ")
}

func formatToggleKeyLabel(key string) string {
	trimmed := strings.TrimSpace(key)
	if trimmed == "" || strings.HasPrefix(strings.ToLower(trimmed), "no_") {
		return ""
	}
	upper := strings.ToUpper(trimmed)
	if label := toggleKeyLabels[upper]; label != "" {
		return label
	}
	if strings.HasPrefix(upper, "VK_") {
		stripped := strings.TrimPrefix(upper, "VK_")
		if len(stripped) == 1 || functionKeyRE.MatchString(stripped) {
			return stripped
		}
		if strings.HasPrefix(stripped, "NUMPAD") {
			return strings.Replace(stripped, "NUMPAD", "Num", 1)
		}
	}
	if strings.HasPrefix(upper, "XB_") {
		return strings.TrimPrefix(upper, "XB_")
	}
	runes := []rune(trimmed)
	if len(runes) == 0 {
		return ""
	}
	return strings.ToUpper(string(runes[0])) + string(runes[1:])
}

var toggleKeyLabels = map[string]string{
	"VK_CONTROL":        "Ctrl",
	"CONTROL":           "Ctrl",
	"VK_LCONTROL":       "Ctrl",
	"VK_RCONTROL":       "Ctrl",
	"VK_MENU":           "Alt",
	"ALT":               "Alt",
	"VK_LMENU":          "Alt",
	"VK_RMENU":          "Alt",
	"VK_SHIFT":          "Shift",
	"SHIFT":             "Shift",
	"VK_LSHIFT":         "Shift",
	"VK_RSHIFT":         "Shift",
	"VK_LWIN":           "Win",
	"VK_RWIN":           "Win",
	"VK_APPS":           "Menu",
	"VK_UP":             "Up",
	"UP":                "Up",
	"VK_DOWN":           "Down",
	"DOWN":              "Down",
	"VK_LEFT":           "Left",
	"LEFT":              "Left",
	"VK_RIGHT":          "Right",
	"RIGHT":             "Right",
	"VK_HOME":           "Home",
	"VK_END":            "End",
	"VK_PRIOR":          "PgUp",
	"VK_NEXT":           "PgDn",
	"VK_RETURN":         "Enter",
	"ENTER":             "Enter",
	"VK_BACK":           "Backspace",
	"VK_TAB":            "Tab",
	"VK_SPACE":          "Space",
	"VK_ESCAPE":         "Esc",
	"VK_DELETE":         "Del",
	"VK_INSERT":         "Ins",
	"VK_SNAPSHOT":       "PrtSc",
	"VK_PAUSE":          "Pause",
	"VK_OEM_3":          "`",
	"VK_OEM_MINUS":      "-",
	"VK_OEM_PLUS":       "+",
	"VK_OEM_COMMA":      ",",
	"VK_OEM_PERIOD":     ".",
	"VK_OEM_1":          ";",
	"VK_OEM_2":          "/",
	"VK_OEM_4":          "[",
	"VK_OEM_5":          "\\",
	"VK_OEM_6":          "]",
	"VK_OEM_7":          "'",
	"XB_LEFT_TRIGGER":   "LT",
	"XB_RIGHT_TRIGGER":  "RT",
	"XB_LEFT_SHOULDER":  "LB",
	"XB_RIGHT_SHOULDER": "RB",
	"XB_LEFT_THUMB":     "LS",
	"XB_RIGHT_THUMB":    "RS",
	"XB_DPAD_UP":        "D-Pad Up",
	"XB_DPAD_DOWN":      "D-Pad Down",
	"XB_DPAD_LEFT":      "D-Pad Left",
	"XB_DPAD_RIGHT":     "D-Pad Right",
	"XB_A":              "A",
	"XB_B":              "B",
	"XB_X":              "X",
	"XB_Y":              "Y",
	"XB_START":          "Start",
	"XB_BACK":           "Back",
	"XB_GUIDE":          "Guide",
}
