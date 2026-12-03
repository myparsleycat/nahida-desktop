package zzmi

import (
	"context"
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

func (b *hashBlock) planTransfer(kwargs map[string]any) (executionResult, error) {
	src, _ := stringSlice(kwargs["src_indices"])
	trg, _ := stringSlice(kwargs["trg_indices"])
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
	targets := indexSet(trg)
	if indexed == 0 || maps.Equal(current, targets) {
		return executionResult{}, nil
	}
	sources := indexSet(src)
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
	for i := range min(len(src), len(trg)) {
		if i >= 26 {
			return executionResult{}, errors.New("indexed transfer exceeds 26 section suffixes")
		}
		body := "🤍" + src[i] + "🤍"
		if src[i] == "-1" {
			body = "ib = null"
		}
		fmt.Fprintf(
			&out,
			"[TextureOverride%s%c]\nhash = %s\nmatch_first_index = %s\n%s\n\n",
			title,
			'A'+i,
			b.active,
			trg[i],
			body,
		)
	}
	params := map[string]any{"capture_indexed_content": "🤍", "capture_position": "🌲"}
	create := func(text string) Command {
		return Command{
			Op:     "create_new_section",
			Kwargs: map[string]any{"saved_position": "🌲", "section_content": text, "transfer": true},
		}
	}
	commands := []Command{{Op: "remove_indexed_sections", Kwargs: params}, create(out.String())}
	if indexed < len(sections) {
		params["capture_content"] = "🍰"
		commands = append(commands, create("[TextureOverride"+title+"IB]\nhash = "+b.active+"\n🍰\n\n"))
	}
	return executionResult{queueCommands: commands}, nil
}

func transferIndexed(content, hash string, kwargs map[string]any) (string, error) {
	ini := hashINI{engine: &engine{ctx: context.Background()}, content: content}
	b := hashBlock{hashINI: &ini, active: hash, data: map[string]string{}}
	err := b.execute([]Command{{Op: "transfer_indexed_sections", Kwargs: kwargs}})
	return ini.content, err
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

func (b *hashBlock) checkIndexed(kwargs map[string]any) executionResult {
	src, _ := stringSlice(kwargs["src_indices"])
	trg, _ := stringSlice(kwargs["trg_indices"])
	srcCounts, _ := stringSlice(kwargs["src_counts"])
	trgCounts, _ := stringSlice(kwargs["trg_counts"])
	drop, _ := stringSlice(kwargs["drop_indices"])
	fix, _ := kwargs["fix"].(bool)
	added := len(src) > 0 && len(trg) > len(src)
	expected := segmentCounts(trg, trgCounts)
	legacy := segmentCounts(src, srcCounts)
	last := ""
	if len(trg) > 0 {
		last = trg[len(trg)-1]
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
			if filled := insertAfter(body, insertAfterHash, "match_first_index = 0"); fix && filled != body {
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
	targets := indexSet(trg)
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
		if slices.Contains(drop, index) {
			note("! %s: index %s no longer exists in the new segments (section should be commented)", title, index)
			if fix {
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
			if fix {
				edits = append(edits, sectionEdit{s, body[:count[2]] + want + body[count[3]:]})
			}
		case !targets[index]:
			note("! %s: index %s is outside the index map (left untouched)", title, index)
		case added && count == nil && known && index != last:
			if filled := insertAfter(body, insertAfterFirst, "match_index_count = "+want); fix && filled != body {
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
		for i := range min(len(src), len(trg)) {
			if src[i] == "-1" && trg[i] != "-1" && !present[trg[i]] {
				note("! missing section for index %s (ib = null)", trg[i])
			}
		}
	}
	return result
}
