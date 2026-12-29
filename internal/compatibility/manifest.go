package compatibility

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/semver"
)

const (
	Desktop = "nahida-desktop"
	DLL     = "xxmi-libs"
	File    = "compatibility.json"
	MaxSize = 64 << 10
	Fork    = "myparsleycat"
)

type Manifest struct {
	Schema    int           `json:"schema"`
	Component string        `json:"component"`
	Source    string        `json:"source"`
	Version   string        `json:"version"`
	Provides  []string      `json:"provides"`
	Requires  []Requirement `json:"requires"`
}

type Requirement struct {
	Target     string   `json:"target"`
	WhenSource string   `json:"whenSource,omitempty"`
	Source     string   `json:"source,omitempty"`
	MinVersion string   `json:"minVersion,omitempty"`
	Features   []string `json:"features,omitempty"`
}

var featureID = regexp.MustCompile("^[a-z][a-z0-9_]*$")
var sourceID = regexp.MustCompile("^[a-z0-9]+$")

// The last releases before declarations became mandatory. New releases never
// fall back to the legacy policy after a missing asset or failed verification.
var legacyThrough = map[string]string{
	Desktop: "3.67.0", DLL: "4.4.0",
	"importer:ZZMI": "1.5.3.1", "importer:WWMI": "1.2.2.1",
	"importer:SRMI": "2.4.3.1", "importer:APMI": "0.5.0",
	"importer:EFMI": "",
}

func Required(component, source, version string) bool {
	last, managed := legacyThrough[component]
	if !managed || source != Fork || version == "" {
		return false
	}
	order, ok := Compare(version, last)
	return last == "" || !ok || order > 0
}

func validComponent(name string) bool {
	_, ok := legacyThrough[name]
	return ok || name == "importer:GIMI" || name == "importer:HIMI"
}

func validateFeatures(features []string) error {
	seen := make(map[string]bool, len(features))
	for _, f := range features {
		if !featureID.MatchString(f) || seen[f] {
			return fmt.Errorf("invalid or duplicate feature %q", f)
		}
		seen[f] = true
	}
	return nil
}

func uniqueKeys(d *json.Decoder, depth int) error {
	if depth > 5 {
		return errors.New("excessive nesting")
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		if token == nil {
			return errors.New("null manifest value")
		}
		return nil
	}
	seen := map[string]bool{}
	for d.More() {
		if delim == '{' {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			switch name {
			case "schema",
				"version",
				"source",
				"component",
				"provides",
				"requires",
				"target",
				"minVersion",
				"whenSource",
				"features":
			default:
				return fmt.Errorf("invalid field %q", name)
			}
			if !ok || seen[name] {
				return fmt.Errorf("duplicate or invalid key %q", key)
			}
			seen[name] = true
		}
		if err := uniqueKeys(d, depth+1); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

func validVersion(value, component string, release bool) bool {
	base, revision, ok := Version(value)
	if !ok ||
		strings.Count(
			strings.TrimSuffix(strings.TrimSuffix(base, semver.Build(base)), semver.Prerelease(base)),
			".",
		) != 2 {
		return false
	}
	if revision >= 0 {
		return strings.HasPrefix(component, "importer:") && strings.HasSuffix(value, "."+strconv.Itoa(revision)) &&
			(!release || component != "importer:APMI" && revision > 0)
	}
	return !release || !strings.HasPrefix(component, "importer:") || component == "importer:APMI"
}

func ParseDesktop(data []byte, version string) (Manifest, error) {
	return parse(data, Desktop, Fork, version, true)
}

func Parse(data []byte, component, source, version string) (Manifest, error) {
	return parse(data, component, source, version, false)
}

func parse(data []byte, component, source, version string, embedded bool) (Manifest, error) {
	var m Manifest
	if len(data) > MaxSize || !json.Valid(data) {
		return m, errors.New("invalid compatibility.json")
	}
	if err := uniqueKeys(json.NewDecoder(bytes.NewReader(data)), 0); err != nil {
		return m, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, err
	}
	if embedded {
		if m.Version != "" {
			return m, errors.New("desktop version must come from build metadata")
		}
		m.Version = version
	}
	if m.Schema != 1 || m.Component != component || m.Source != source || m.Version != version ||
		!validComponent(component) ||
		!sourceID.MatchString(source) ||
		m.Provides == nil ||
		m.Requires == nil {
		return m, fmt.Errorf("invalid compatibility declaration for %s/%s %s", component, source, version)
	}
	if !validVersion(version, component, true) {
		return m, fmt.Errorf("invalid release version %q", version)
	}
	if err := validateFeatures(m.Provides); err != nil {
		return m, err
	}
	for _, r := range m.Requires {
		if !validComponent(r.Target) || r.Target == component ||
			strings.HasPrefix(component, "importer:") && strings.HasPrefix(r.Target, "importer:") {
			return m, fmt.Errorf("invalid dependency %s -> %s", component, r.Target)
		}
		if r.MinVersion == "" && r.Source == "" && len(r.Features) == 0 {
			return m, fmt.Errorf("empty requirement on %s", r.Target)
		}
		if r.WhenSource != "" && !sourceID.MatchString(r.WhenSource) ||
			r.Source != "" && !sourceID.MatchString(r.Source) {
			return m, fmt.Errorf("invalid source for %s", r.Target)
		}
		if r.MinVersion != "" && !validVersion(r.MinVersion, r.Target, false) {
			return m, fmt.Errorf("invalid minimum version %q", r.MinVersion)
		}
		if err := validateFeatures(r.Features); err != nil {
			return m, err
		}
	}
	return m, nil
}

// Check evaluates one direction, scoped to a target actually in use.
func (m Manifest) Check(target Manifest) error {
	for _, r := range m.Requires {
		if r.Target != target.Component || r.WhenSource != "" && r.WhenSource != target.Source {
			continue
		}
		if r.Source != "" && r.Source != target.Source {
			return fmt.Errorf("%s %s requires %s from %s", m.Component, m.Version, r.Target, r.Source)
		}
		if r.MinVersion != "" {
			order, ok := Compare(target.Version, r.MinVersion)
			if !ok || order < 0 {
				return fmt.Errorf(
					"%s %s requires %s >= %s (selected %s)",
					m.Component,
					m.Version,
					r.Target,
					r.MinVersion,
					target.Version,
				)
			}
		}
		for _, f := range r.Features {
			if !slices.Contains(target.Provides, f) {
				return fmt.Errorf("%s %s requires %s feature %s", m.Component, m.Version, r.Target, f)
			}
		}
	}
	return nil
}

func Pair(a, b Manifest) error {
	if err := a.Check(b); err != nil {
		return err
	}
	return b.Check(a)
}

// Version returns version as a semantic version and the revision of a fourth numeric component, which a
// package source appends to the official release it builds on, as in 1.2.2.1; the revision is -1 without one.
func Version(version string) (base string, revision int, ok bool) {
	parts := strings.Split(version, ".")
	if len(parts) != 4 || strings.ContainsAny(parts[2], "-+") {
		return "v" + version, -1, semver.IsValid("v" + version)
	}
	revision, err := strconv.Atoi(parts[3])
	if err != nil || revision < 0 || strings.ContainsAny(parts[3], "+-") {
		return "", 0, false
	}
	base = "v" + strings.Join(parts[:3], ".")
	return base, revision, semver.IsValid(base)
}

// Compare orders two versions by semantic version and then by revision. ok is false when either is
// not a version Version reads.
func Compare(a, b string) (order int, ok bool) {
	baseA, revisionA, okA := Version(a)
	baseB, revisionB, okB := Version(b)
	if !okA || !okB {
		return 0, false
	}
	if order := semver.Compare(baseA, baseB); order != 0 {
		return order, true
	}
	return cmp.Compare(revisionA, revisionB), true
}
