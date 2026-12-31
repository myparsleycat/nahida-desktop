/**
 * Strict key mapping behavior is derived from XXMI-Menu-Maker.
 * Copyright (c) 2026 星念. MIT licensed; see internal/tools/menumaker/NOTICE.md.
 */
package menumaker

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/modini"
)

const (
	originalLinesPrefix    = "; nahida-menu-maker-original="
	disabledKeyPrefix      = "; nahida-menu-maker-disabled-key="
	generatedReverseMarker = "; nahida-menu-maker-generated-reverse"
)

var (
	variableRe     = regexp.MustCompile(`(?i)^(?:\$[A-Za-z0-9_]+|[xyzw](?:\d+)?)$`)
	generatedKeyRe = regexp.MustCompile(`(?i)^KeyGui(?:Menu|Hold|Click|RightClick)$`)
	keyPrefixRe    = regexp.MustCompile(`(?i)^Key`)
	commentTailRe  = regexp.MustCompile(`\s+;.*`)
	wrapFalseRe    = regexp.MustCompile(`(?i)^(false|0|no|off)$`)
	spaceRe        = regexp.MustCompile(`\s+`)
	noModifiersRe  = regexp.MustCompile(`(?i)\bno_modifiers\b`)
	identifierRe   = regexp.MustCompile(`[^A-Za-z0-9_]`)
)

func parseDocument(text string) MenuMakerDocument {
	sections := parseSections(text)
	handlers := parseHandlers(sections)
	return MenuMakerDocument{
		Text:     text,
		Sections: sections,
		Handlers: handlers,
		Slots:    groupHandlers(handlers),
	}
}

func parseSections(text string) []MenuMakerSection {
	doc := modini.ParseString(text)
	lines := make([]string, 0, len(doc.Lines)+1)
	for _, raw := range doc.Lines {
		line := strings.TrimSuffix(raw, "\r")
		if encoded, ok := strings.CutPrefix(strings.TrimSpace(line), disabledKeyPrefix); ok {
			if decoded, ok := readOriginalLines([]string{originalLinesPrefix + encoded}); ok {
				lines = append(lines, decoded...)
				continue
			}
		}
		lines = append(lines, line)
	}
	if len(doc.Lines) == 0 || strings.HasSuffix(text, "\n") {
		lines = append(lines, "")
	}

	sections := []MenuMakerSection{{Lines: lines}}
	for span := range doc.WithLines(lines).Sections() {
		if len(sections) == 1 {
			sections[0].Lines = lines[:span.Header:span.Header]
		}
		sections = append(sections, MenuMakerSection{
			Name: &span.Name, Lines: lines[span.Header:span.End:span.End], Index: len(sections),
		})
	}
	return sections
}

func parseHandlers(sections []MenuMakerSection) []MenuMakerHandler {
	handlers := make([]MenuMakerHandler, 0)
	used := map[string]bool{}
	for _, section := range sections {
		if section.Name == nil || !keyPrefixRe.MatchString(*section.Name) || generatedKeyRe.MatchString(*section.Name) {
			continue
		}
		skipReverse := false
		for _, line := range section.Lines {
			if strings.EqualFold(strings.TrimSpace(line), generatedReverseMarker) {
				skipReverse = true
				break
			}
		}
		if skipReverse {
			continue
		}
		originalLines, ok := readOriginalLines(section.Lines)
		var semanticLines []string
		if ok {
			for _, line := range section.Lines {
				key, _, _ := modini.AssignmentParts(line)
				if strings.EqualFold(key, "key") || strings.EqualFold(key, "condition") {
					semanticLines = append(semanticLines, line)
				}
			}
			for _, line := range originalLines {
				key, _, _ := modini.AssignmentParts(line)
				if !strings.EqualFold(key, "key") && !strings.EqualFold(key, "condition") {
					semanticLines = append(semanticLines, line)
				}
			}
		} else if len(section.Lines) > 0 {
			semanticLines = section.Lines[1:]
		}
		keys := []string{}
		condition := ""
		typeName := ""
		back := ""
		wrap := true
		entries := []MenuMakerEntry{}
		for _, raw := range semanticLines {
			line := modini.ParseLine(raw)
			if line.Text == "" {
				continue
			}
			switch strings.ToLower(line.Key) {
			case "key":
				keys = append(keys, bindingValue(line.Value))
			case "condition":
				condition = modini.WithoutInlineComment(line.Value)
			case "type":
				typeName = strings.ToLower(modini.WithoutInlineComment(line.Value))
			case "back":
				back = bindingValue(line.Value)
			case "wrap":
				wrap = !wrapFalseRe.MatchString(bindingValue(line.Value))
			case "smart", "transition", "transition_type", "delay", "release_delay":
				continue
			case "run":
				entries = append(entries, MenuMakerEntry{
					Kind: "run", Target: modini.WithoutInlineComment(line.Value), Raw: line.Text,
				})
			default:
				if value := modini.WithoutInlineComment(line.Value); value != "" && variableRe.MatchString(line.Key) {
					values := []string{}
					for token := range strings.SplitSeq(value, ",") {
						if trimmed := strings.TrimSpace(token); trimmed != "" {
							values = append(values, trimmed)
						}
					}
					entries = append(entries, MenuMakerEntry{
						Kind: "assign", Variable: line.Key, Values: values, Raw: line.Text,
					})
					continue
				}
				entries = append(entries, MenuMakerEntry{Kind: "raw", Line: line.Text})
			}
		}
		if len(entries) == 0 {
			continue
		}
		base := safeIdentifier(*section.Name)
		id := base
		suffix := 2
		for used[strings.ToLower(id)] {
			id = fmt.Sprintf("%s_%d", base, suffix)
			suffix++
		}
		used[strings.ToLower(id)] = true
		assignments := make([]MenuMakerEntry, 0)
		commandLists := make([]string, 0)
		rawEntries := make([]string, 0)
		steps := 0
		for _, entry := range entries {
			switch entry.Kind {
			case "assign":
				assignments = append(assignments, entry)
				if len(entry.Values) > steps {
					steps = len(entry.Values)
				}
			case "run":
				commandLists = append(commandLists, entry.Target)
			case "raw":
				rawEntries = append(rawEntries, entry.Line)
			}
		}
		if len(keys) == 0 {
			keys = []string{""}
		}
		handlers = append(handlers, MenuMakerHandler{
			ID:                  id,
			Section:             *section.Name,
			SourceIndex:         section.Index,
			Keys:                keys,
			Key:                 keys[0],
			Condition:           condition,
			Type:                typeName,
			Back:                back,
			Wrap:                wrap,
			Entries:             entries,
			Assignments:         assignments,
			CommandLists:        commandLists,
			RawEntries:          rawEntries,
			Steps:               steps,
			CommandName:         "CommandListCycle" + id,
			BackCommandName:     "CommandListCycle" + id + "Back",
			ActivateCommandName: "CommandListActivate" + id,
			StepVar:             "$ks_step_" + id,
			ActivatePulseVar:    "$gui_activate_pulse_" + id,
		})
	}
	return handlers
}

func groupHandlers(handlers []MenuMakerHandler) []MenuMakerSlot {
	type group struct {
		key      string
		handlers []MenuMakerHandler
	}
	order := []string{}
	groups := map[string]*group{}
	for _, handler := range handlers {
		for _, key := range handler.Keys {
			normalized := normalizeMenuMakerKey(key)
			groupKey := "section\x00" + strconv.Itoa(handler.SourceIndex)
			if normalized != "" {
				groupKey = "key\x00" + normalized
			}
			existing, ok := groups[groupKey]
			if !ok {
				existing = &group{key: key}
				groups[groupKey] = existing
				order = append(order, groupKey)
			}
			existing.handlers = append(existing.handlers, handler)
		}
	}
	slots := make([]MenuMakerSlot, 0, len(order))
	for index, groupKey := range order {
		group := groups[groupKey]
		variable := ""
		for _, handler := range group.handlers {
			if len(handler.Assignments) > 0 {
				variable = strings.TrimPrefix(handler.Assignments[0].Variable, "$")
				break
			}
		}
		name := variable
		if name == "" {
			names := make([]string, 0, len(group.handlers))
			for _, handler := range group.handlers {
				names = append(names, handler.Section)
			}
			name = strings.Join(names, " / ")
		}
		originalKeys := []string{}
		for _, handler := range group.handlers {
			originalKeys = append(originalKeys, handler.Keys...)
		}
		slots = append(slots, MenuMakerSlot{
			ID:           fmt.Sprintf("slot-%d-%s", index, safeIdentifier(groupKey)),
			Key:          group.key,
			OriginalKeys: uniqueCaseInsensitive(originalKeys),
			Handlers:     group.handlers,
			Name:         name,
			Skip:         false,
			MergeMode:    "strict",
		})
	}
	return slots
}

func normalizeMenuMakerKey(key string) string {
	normalized := strings.TrimSpace(key)
	normalized = spaceRe.ReplaceAllString(normalized, " ")
	normalized = noModifiersRe.ReplaceAllString(normalized, "")
	normalized = spaceRe.ReplaceAllString(normalized, " ")
	return strings.ToLower(strings.TrimSpace(normalized))
}

func bindingValue(value string) string {
	return strings.TrimSpace(commentTailRe.ReplaceAllString(value, ""))
}

func safeIdentifier(value string) string {
	value = strings.TrimPrefix(value, "$")
	value = identifierRe.ReplaceAllString(value, "_")
	if value == "" {
		return "active"
	}
	return value
}

func uniqueCaseInsensitive(values []string) []string {
	return lo.UniqBy(values, strings.ToLower)
}

func readOriginalLines(lines []string) ([]string, bool) {
	var encoded string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(strings.ToLower(trimmed), originalLinesPrefix) {
			encoded = trimmed
			break
		}
	}
	if encoded == "" {
		return nil, false
	}
	decoded, err := decodeURIComponent(encoded[len(originalLinesPrefix):])
	if err != nil {
		return nil, false
	}
	var parsed any
	if err := json.Unmarshal([]byte(decoded), &parsed); err != nil {
		return nil, false
	}
	items, ok := parsed.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		text, isString := item.(string)
		if !isString {
			return nil, false
		}
		out = append(out, text)
	}
	return out, true
}

func encodeURIComponent(value string) string {
	var b strings.Builder
	for i := range len(value) {
		c := value[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '!' || c == '~' || c == '*' || c == '\'' || c == '(' || c == ')' {
			b.WriteByte(c)
			continue
		}
		_, _ = fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

func decodeURIComponent(value string) (string, error) {
	return url.PathUnescape(strings.ReplaceAll(value, "+", "%2B"))
}
