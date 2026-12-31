package modini

import (
	"encoding/json"
	"iter"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	persistDeclRE   = regexp.MustCompile(`(?i)^(?:global\s+persist|persist\s+global)\s+\$`)
	mergedHeader    = regexp.MustCompile(`(?i)^\s*;\s*(?:merged mods?|合并mod)\s*:\s*(.+)$`)
	mergedDelimiter = regexp.MustCompile(`(?i)\.ini["']?\s*,`)
)

func MergedPaths(text string) []string {
	return mergedPaths(strings.SplitSeq(strings.TrimPrefix(text, UTF8BOM), "\n"))
}

func (d *Document) MergedPaths() []string {
	return mergedPaths(slices.Values(d.Lines))
}

func mergedPaths(lines iter.Seq[string]) []string {
	var paths []string
	for raw := range lines {
		raw = strings.TrimSpace(raw)
		if strings.HasPrefix(raw, "[") && !strings.HasPrefix(raw, "[;") {
			break
		}
		match := mergedHeader.FindStringSubmatch(raw)
		if match == nil {
			continue
		}
		value := strings.TrimSpace(match[1])
		if strings.HasPrefix(value, "[") {
			var list []any
			if json.Unmarshal([]byte(value), &list) == nil {
				for _, item := range list {
					if name, ok := item.(string); ok && strings.TrimSpace(name) != "" {
						paths = append(paths, strings.TrimSpace(name))
					}
				}
				continue
			}
		}
		if strings.HasPrefix(value, `"`) {
			var name string
			if json.Unmarshal([]byte(value), &name) == nil && strings.TrimSpace(name) != "" {
				paths = append(paths, strings.TrimSpace(name))
				continue
			}
		}
		// Legacy lists use unescaped commas, including in directory names.
		if strings.HasSuffix(strings.ToLower(strings.TrimRight(value, `"'`)), ".ini") {
			start := 0
			for _, pair := range mergedDelimiter.FindAllStringIndex(value, -1) {
				name := strings.Trim(strings.TrimSpace(value[start:pair[1]-1]), `"'`)
				paths = append(paths, name)
				start = pair[1]
			}
			value = strings.TrimSpace(value[start:])
		}
		if name := strings.Trim(value, `"'`); name != "" {
			paths = append(paths, name)
		}
	}
	return paths
}

func PrimaryScore(path, text string) int {
	base := strings.ToLower(filepath.Base(path))
	score := 0
	overrideCount, resourceCount := 0, 0
	if base == "merged.ini" {
		score += 120
	}
	if strings.HasPrefix(base, "master") && strings.HasSuffix(base, ".ini") {
		score += 140
	}
	merged := len(MergedPaths(text)) > 0
	if merged {
		score += 80
	}
	keyHelp, namespaced, preamble := false, false, true
	for _, line := range Entries(text) {
		switch {
		case line.Kind == Header:
			preamble = false
			switch strings.ToLower(SectionPrefix(line.Name)) {
			case "textureoverride":
				overrideCount++
			case "resource":
				resourceCount++
			}
			keyHelp = keyHelp || strings.EqualFold(line.Name, "keyhelp")
		case preamble && strings.EqualFold(line.Key, "namespace"):
			namespaced = line.Value != ""
		case persistDeclRE.MatchString(line.Text):
			score += 15
		case strings.EqualFold(line.Key, "type") && strings.EqualFold(line.Value, "cycle"):
			score += 10
		}
	}
	score += min(overrideCount, 50) + min(resourceCount, 50)
	if namespaced {
		score += 60
	}
	if keyHelp {
		score -= 25
	}
	if strings.HasPrefix(base, "disabled") && !merged {
		score -= 10
	}
	return score
}
