package zzmi

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	transferFirst    = iniPattern(`\n\s*match_first_index\s*=\s*([0-9]+)`)
	transferTitle    = regexp.MustCompile(`(?i)^\[TextureOverride(.*?)\]`)
	checkTitle       = iniPattern(`^\s*\[(?:Texture|Shader)Override([^\]]*)\]`)
	checkFirst       = iniPattern(`\nmatch_first_index\s*=\s*([0-9]+)`)
	checkCount       = iniPattern(`\nmatch_index_count\s*=\s*([0-9]+)`)
	checkSkip        = regexp.MustCompile(`(?im)^[ \t]*handling[ \t]*=[ \t]*skip[ \t]*$`)
	checkDraw        = regexp.MustCompile(`(?im)^[ \t]*drawindexed[ \t]*=[ \t]*auto[ \t]*$`)
	insertAfterHash  = regexp.MustCompile(`\nhash[ \t]*=[^\n]*`)
	insertAfterFirst = regexp.MustCompile(`\nmatch_first_index[ \t]*=[^\n]*`)
)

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
		body := b.content[s.start:s.end]
		first := transferFirst.FindStringSubmatch(body)
		cut := 2
		if first != nil {
			indexed++
			current[first[1]] = true
			cut = 1
		}
		if title == "" {
			m := transferTitle.FindStringSubmatch(body)
			if m == nil {
				return executionResult{}, errors.New("indexed section is not a TextureOverride")
			}
			runes := []rune(m[1])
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

func insertAfter(body string, re *regexp.Regexp, line string) string {
	if m := re.FindStringIndex(body); m != nil {
		return body[:m[1]] + "\n" + line + body[m[1]:]
	}
	return body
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

func indexedTitle(body string) string {
	if m := checkTitle.FindStringSubmatch(body); m != nil {
		return m[1]
	}
	return ""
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
			body := b.content[s.start:s.end]
			if checkFirst.MatchString(body) || !checkSkip.MatchString(body) || !checkDraw.MatchString(body) {
				continue
			}
			title := indexedTitle(body)
			if filled := insertAfter(body, insertAfterHash, "match_first_index = 0"); options.fix && filled != body {
				edits = append(edits, sectionEdit{s, filled})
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
		body := b.content[s.start:s.end]
		first := checkFirst.FindStringSubmatch(body)
		if first == nil {
			continue
		}
		index, title := first[1], indexedTitle(body)
		if present[index] {
			note("! %s: duplicate section for index %s", title, index)
		}
		present[index] = true
		if slices.Contains(options.droppedIndices, index) {
			note("! %s: index %s no longer exists in the new segments (section should be commented)", title, index)
			if options.fix {
				edits = append(edits, sectionEdit{s, commentBlock(body)})
			}
			continue
		}
		count := checkCount.FindStringSubmatchIndex(body)
		want, known := expected[index]
		switch {
		case known && count != nil && body[count[2]:count[3]] != want:
			value := body[count[2]:count[3]]
			why := "mismatch"
			for _, old := range legacy {
				if value == old {
					why = "stale legacy count"
					break
				}
			}
			note("! %s: match_index_count = %s -> %s (%s)", title, value, want, why)
			if options.fix {
				edits = append(edits, sectionEdit{s, body[:count[2]] + want + body[count[3]:]})
			}
		case !targets[index]:
			note("! %s: index %s is outside the index map (left untouched)", title, index)
		case added && count == nil && known && index != last:
			if filled := insertAfter(
				body,
				insertAfterFirst,
				"match_index_count = "+want,
			); options.fix &&
				filled != body {
				edits = append(edits, sectionEdit{s, filled})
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
