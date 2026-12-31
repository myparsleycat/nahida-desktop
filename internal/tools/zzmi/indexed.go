package zzmi

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/modini"
)

var indexNumber = regexp.MustCompile(`^[0-9]+`)

func indexSet(indices []string) map[string]bool {
	out := map[string]bool{}
	for _, i := range indices {
		if i != "-1" {
			out[i] = true
		}
	}
	return out
}

func (b *hashBlock) planTransfer(sourceIndices, targetIndices []string) (executionResult, error) {
	sections := hashSections(b.content, b.active)
	title := ""
	current := map[string]bool{}
	indexed := 0
	for _, s := range sections {
		doc, section := s.document(b.content)
		value, _ := doc.Value(section, "match_first_index")
		cut := 2
		if first := indexNumber.FindString(value); first != "" {
			indexed++
			current[first] = true
			cut = 1
		}
		if title == "" {
			prefix := modini.SectionPrefix(section.Name)
			if !strings.EqualFold(prefix, "TextureOverride") {
				return executionResult{}, errors.New("indexed section is not a TextureOverride")
			}
			runes := []rune(section.Name[len(prefix):])
			// An indexless anchor loses its final two characters even when they are not "IB".
			title = string(runes[:max(0, len(runes)-cut)])
		}
	}
	targets := indexSet(targetIndices)
	if indexed == 0 || maps.Equal(current, targets) {
		return executionResult{}, nil
	}
	sources := indexSet(sourceIndices)
	var missing, outside []string
	for _, i := range slices.Sorted(maps.Keys(sources)) {
		if !current[i] {
			missing = append(missing, i)
		}
	}
	if len(missing) > 0 {
		b.warn(
			"Indexed transfer refused: source indices " + strings.Join(
				missing,
				", ",
			) + " are missing, so the sections cannot be rebuilt.",
		)
		return executionResult{failed: true}, nil
	}
	for _, i := range slices.Sorted(maps.Keys(current)) {
		if !sources[i] && !targets[i] {
			outside = append(outside, i)
		}
	}
	if len(outside) > 0 {
		b.warn(
			"Indexed transfer: index(es) " + strings.Join(
				outside,
				", ",
			) + " are not in the index map, so their sections are removed.",
		)
	}
	var out strings.Builder
	for i := range min(len(sourceIndices), len(targetIndices)) {
		if i >= 26 {
			return executionResult{}, errors.New("indexed transfer exceeds 26 section suffixes")
		}
		body := "🤍" + sourceIndices[i] + "🤍"
		if sourceIndices[i] == "-1" {
			body = "ib = null"
		}
		fmt.Fprintf(
			&out,
			"[TextureOverride%s%c]\nhash = %s\nmatch_first_index = %s\n%s\n\n",
			title,
			'A'+i,
			b.active,
			targetIndices[i],
			body,
		)
	}
	capture := sectionEditOptions{captureIndexedContent: "🤍", capturePosition: "🌲"}
	captureUnindexed := indexed < len(sections)
	if captureUnindexed {
		capture.captureContent = "🍰"
	}
	create := queuedCommand{
		operation: createSection,
		section:   sectionEditOptions{savedPosition: "🌲", sectionContent: out.String(), transfer: true},
	}
	commands := []queuedCommand{{operation: removeIndexedSections, section: capture}, create}
	if captureUnindexed {
		create.section.sectionContent = "[TextureOverride" + title + "IB]\nhash = " + b.active + "\n🍰\n\n"
		commands = append(commands, create)
	}
	return executionResult{queueCommands: commands}, nil
}

func segmentCounts(indices, counts []string) map[string]string {
	result := map[string]string{}
	for i, start := range indices {
		if i < len(counts) && counts[i] != "" && counts[i] != "None" {
			result[start] = counts[i]
			continue
		}
		if i+1 < len(indices) {
			a, errA := strconv.Atoi(start)
			next, errB := strconv.Atoi(indices[i+1])
			if errA == nil && errB == nil {
				result[start] = strconv.Itoa(next - a)
			}
		}
	}
	return result
}

type sectionEdit struct {
	sectionMatch
	text string
}

func applySectionEdits(content string, edits []sectionEdit) string {
	if len(edits) == 0 {
		return content
	}
	var out strings.Builder
	last := 0
	for _, edit := range edits {
		out.WriteString(content[last:edit.start])
		out.WriteString(edit.text)
		last = edit.end
	}
	out.WriteString(content[last:])
	return out.String()
}

type indexedCheckOptions struct {
	sourceIndices  []string
	targetIndices  []string
	sourceCounts   []string
	targetCounts   []string
	droppedIndices []string
	fix            bool
}

func (b *hashBlock) checkIndexed(options indexedCheckOptions) executionResult {
	sourceIndices, targetIndices := options.sourceIndices, options.targetIndices
	added := len(sourceIndices) > 0 && len(targetIndices) > len(sourceIndices)
	expected := segmentCounts(targetIndices, options.targetCounts)
	legacy := segmentCounts(sourceIndices, options.sourceCounts)
	last := ""
	if len(targetIndices) > 0 {
		last = targetIndices[len(targetIndices)-1]
	}
	var result executionResult
	note := func(format string, args ...any) {
		result.queueCommands = append(result.queueCommands, logCommand(fmt.Sprintf(format, args...)))
	}
	var edits []sectionEdit
	if added {
		for _, s := range hashSections(b.content, b.active) {
			doc, section := s.document(b.content)
			if _, ok := doc.Value(section, "match_first_index"); ok {
				continue
			}
			if !doc.HasAssignmentFold(section, "handling", "skip") ||
				!doc.HasAssignmentFold(section, "drawindexed", "auto") {
				continue
			}
			title := section.Name[len(modini.SectionPrefix(section.Name)):]
			if hash := doc.AssignmentIndex(section, "hash"); options.fix && hash >= 0 {
				doc.InsertLines(hash+1, "match_first_index = 0")
				edits = append(edits, sectionEdit{s, doc.String()})
				note("+ %s: match_first_index = 0 added so the new segment %s stays out", title, last)
			} else {
				note(
					"! %s: handling = skip + drawindexed = auto without match_first_index; the new segment %s is drawn as well (suggest match_first_index = 0)",
					title,
					last,
				)
			}
		}
		result.touched = len(edits) > 0
		b.content = applySectionEdits(b.content, edits)
		edits = nil
	}

	present := map[string]bool{}
	targets := indexSet(targetIndices)
	for _, s := range hashSections(b.content, b.active) {
		doc, section := s.document(b.content)
		first := doc.AssignmentIndex(section, "match_first_index")
		if first < 0 {
			continue
		}
		index := indexNumber.FindString(modini.ParseLine(doc.Lines[first]).Value)
		if index == "" {
			continue
		}
		title := section.Name[len(modini.SectionPrefix(section.Name)):]
		if present[index] {
			note("! %s: duplicate section for index %s", title, index)
		}
		present[index] = true
		if slices.Contains(options.droppedIndices, index) {
			note("! %s: index %s no longer exists in the new segments (section should be commented)", title, index)
			if options.fix {
				edits = append(edits, sectionEdit{s, commentBlock(b.content[s.start:s.end])})
			}
			continue
		}
		count := doc.AssignmentIndex(section, "match_index_count")
		var rawCount string
		if count >= 0 {
			rawCount = modini.ParseLine(doc.Lines[count]).Value
		}
		value := indexNumber.FindString(rawCount)
		want, known := expected[index]
		switch {
		case known && value != "" && value != want:
			why := "mismatch"
			for _, old := range legacy {
				if value == old {
					why = "stale legacy count"
					break
				}
			}
			note("! %s: match_index_count = %s -> %s (%s)", title, value, want, why)
			if options.fix {
				doc.SetValue(count, want+rawCount[len(value):])
				edits = append(edits, sectionEdit{s, doc.String()})
			}
		case !targets[index]:
			note("! %s: index %s is outside the index map (left untouched)", title, index)
		case added && count < 0 && known && index != last:
			if options.fix {
				doc.InsertLines(first+1, "match_index_count = "+want)
				edits = append(edits, sectionEdit{s, doc.String()})
				note(
					"+ %s: index %s got match_index_count = %s so the new segment %s stays out",
					title,
					index,
					want,
					last,
				)
			} else {
				note(
					"! %s: index %s has no match_index_count; without it the new segment %s is covered as well (expected %s)",
					title,
					index,
					last,
					want,
				)
			}
		}
	}
	b.content = applySectionEdits(b.content, edits)
	result.touched = result.touched || len(edits) > 0
	if len(present) > 0 {
		for i := range min(len(sourceIndices), len(targetIndices)) {
			if sourceIndices[i] == "-1" && targetIndices[i] != "-1" && !present[targetIndices[i]] {
				note("! missing section for index %s (ib = null)", targetIndices[i])
			}
		}
	}
	return result
}
