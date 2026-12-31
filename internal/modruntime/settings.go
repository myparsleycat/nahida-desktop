package modruntime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/modini"
)

const (
	SettingKey    = "key"
	SettingBool   = "bool"
	SettingInt    = "int"
	SettingNumber = "number"
	// SettingColor is "r g b", each channel from 0 to 1. A color has three
	// targets, and target i receives channel i.
	SettingColor = "color"

	settingsFile = ".nhd-runtime-settings.json"
)

var (
	keyTokenRE = regexp.MustCompile(`^[!-~]+$`)
	// decimalRE is the plain notation the importer's INI parser reads;
	// strconv.ParseFloat alone would also take exponents, hex and Inf.
	decimalRE = regexp.MustCompile(`^-?(\d+(\.\d*)?|\.\d+)$`)
)

// Setting is a value the user can change in the runtime's bundled INI files.
// Each target is an assignment inside a section; an install writes the value
// after its "=". Default must match the bundled files, so an install with
// default settings writes them unchanged.
type Setting struct {
	ID      string
	Kind    string
	Default string
	// Min and Max bound an int or number; Step is the renderer's increment.
	Min     float64
	Max     float64
	Step    float64
	Targets []Target
}

// Target is the assignment `Name = value` in [Section] of File, a slash path
// in Spec.Files. Section and Name compare case-insensitively; a section
// that appears several times, such as Constants, is searched in every copy.
type Target struct {
	File    string
	Section string
	Name    string
}

type SettingValue struct {
	ID      string  `json:"id"`
	Kind    string  `json:"kind"`
	Value   string  `json:"value"`
	Default string  `json:"default"`
	Min     float64 `json:"min"`
	Max     float64 `json:"max"`
	Step    float64 `json:"step"`
}

type storedSettings struct {
	Values map[string]string `json:"values"`
}

// settingValues reads the values stored in root. A missing or invalid value
// falls back to its default, so a hand-edited file cannot break an install.
func settingValues(root string, spec Spec) (map[string]string, error) {
	values := make(map[string]string, len(spec.Settings))
	var stored storedSettings
	data, err := os.ReadFile(filepath.Join(root, settingsFile))
	switch {
	case err == nil:
		if err := json.Unmarshal(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}), &stored); err != nil {
			stored = storedSettings{}
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	for _, setting := range spec.Settings {
		value := setting.Default
		if candidate, ok := stored.Values[setting.ID]; ok && setting.valid(candidate) == nil {
			value = candidate
		}
		values[setting.ID] = value
	}
	return values, nil
}

func settingStatus(spec Spec, values map[string]string) []SettingValue {
	settings := make([]SettingValue, 0, len(spec.Settings))
	for _, setting := range spec.Settings {
		value, ok := values[setting.ID]
		if !ok {
			value = setting.Default
		}
		settings = append(settings, SettingValue{
			ID: setting.ID, Kind: setting.Kind, Value: value, Default: setting.Default,
			Min: setting.Min, Max: setting.Max, Step: setting.Step,
		})
	}
	return settings
}

// normalizeSettings validates the values the renderer sends; a setting it
// leaves out goes back to its default.
func normalizeSettings(spec Spec, values map[string]string) (map[string]string, error) {
	normalized := make(map[string]string, len(spec.Settings))
	for _, setting := range spec.Settings {
		value, ok := values[setting.ID]
		if !ok {
			normalized[setting.ID] = setting.Default
			continue
		}
		value = strings.Join(strings.Fields(value), " ")
		if err := setting.valid(value); err != nil {
			return nil, fmt.Errorf("%s: %w", setting.ID, err)
		}
		normalized[setting.ID] = value
	}
	return normalized, nil
}

func (s Setting) valid(value string) error {
	switch s.Kind {
	case SettingKey:
		tokens := strings.Split(value, " ")
		if value == "" || len(tokens) > 8 {
			return errors.New("invalid key")
		}
		for _, token := range tokens {
			if !keyTokenRE.MatchString(token) {
				return errors.New("invalid key")
			}
		}
	case SettingBool:
		if value != "0" && value != "1" {
			return errors.New("invalid switch value")
		}
	case SettingInt:
		number, err := strconv.Atoi(value)
		if err != nil || float64(number) < s.Min || float64(number) > s.Max {
			return errors.New("value out of range")
		}
	case SettingNumber:
		if !s.inRange(value) {
			return errors.New("value out of range")
		}
	case SettingColor:
		channels := strings.Split(value, " ")
		unit := Setting{Max: 1}
		if len(channels) != 3 ||
			slices.ContainsFunc(channels, func(channel string) bool { return !unit.inRange(channel) }) {
			return errors.New("invalid color")
		}
	default:
		return fmt.Errorf("unknown setting kind %q", s.Kind)
	}
	return nil
}

func (s Setting) inRange(value string) bool {
	if !decimalRE.MatchString(value) {
		return false
	}
	number, err := strconv.ParseFloat(value, 64)
	return err == nil && number >= s.Min && number <= s.Max
}

// targetValue is what the setting writes into its target at index.
func (s Setting) targetValue(value string, index int) string {
	if s.Kind != SettingColor {
		return value
	}
	return strings.Split(value, " ")[index]
}

// renderSettings writes each target of the settings that apply to file name.
// Every target must be found, so a bundle update that drops one fails the
// install instead of silently ignoring the user's value.
func renderSettings(name string, data []byte, spec Spec, values map[string]string) ([]byte, error) {
	type edit struct {
		target Target
		value  string
		found  bool
	}
	var edits []edit
	bySection := make(map[string]map[string][]int)
	for _, setting := range spec.Settings {
		for index, target := range setting.Targets {
			if target.File != name {
				continue
			}
			section, key := strings.ToLower(target.Section), strings.ToLower(target.Name)
			if bySection[section] == nil {
				bySection[section] = make(map[string][]int)
			}
			bySection[section][key] = append(bySection[section][key], len(edits))
			edits = append(edits, edit{target: target, value: setting.targetValue(values[setting.ID], index)})
		}
	}
	if len(edits) == 0 {
		return data, nil
	}

	doc := modini.Parse(data)
	for section := range doc.Sections() {
		keys := bySection[strings.ToLower(section.Name)]
		if keys == nil {
			continue
		}
		for index := section.Header + 1; index < section.End; index++ {
			key, _, ok := modini.AssignmentParts(doc.Lines[index])
			if !ok {
				continue
			}
			assigned := strings.ToLower(strings.Join(strings.Fields(key), " "))
			for _, i := range keys[assigned] {
				edits[i].found = true
				doc.SetValue(index, edits[i].value)
			}
		}
	}
	for _, item := range edits {
		if !item.found {
			return nil, fmt.Errorf(
				"setting target [%s] %s not found in %s",
				item.target.Section,
				item.target.Name,
				name,
			)
		}
	}
	return doc.Bytes(), nil
}

func writeSettings(write func(string, []byte) error, root string, values map[string]string) error {
	encoded, err := encodeJSON(storedSettings{Values: values})
	if err != nil {
		return err
	}
	return write(filepath.Join(root, settingsFile), encoded)
}
