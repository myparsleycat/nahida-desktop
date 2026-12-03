package zzmi

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func iniPattern(pattern string) *regexp.Regexp {
	return regexp.MustCompile(strings.ReplaceAll(pattern, `\s`, `[\t-\r\x1c-\x20\x85\p{Z}]`))
}

var (
	hashDiscovery    = iniPattern(`(?i)(?:^|\n)\s*hash\s*=\s*([a-f0-9]*)`)
	hashAssignment   = iniPattern(`(?i)^\n\s*hash\s*=\s*`)
	hashBarrier      = iniPattern(`(?i)^\n[ \t]*hash\s*=`)
	overrideHeader   = regexp.MustCompile(`(?i)^\[(?:Texture|Shader)Override.*\][ \t]*$`)
	headerStart      = regexp.MustCompile(`(?m)^[ \t]*\[`)
	trailHeader      = regexp.MustCompile(`(?im)^[ \t]*\[(?:Texture|Shader)Override[^\]]*\][^\n]*\n`)
	activeLine       = regexp.MustCompile(`(?m)^[ \t]*hash[ \t]*=[ \t]*([0-9a-fA-F]+)[ \t]*$`)
	trailLine        = regexp.MustCompile(`(?m)^[ \t]*;[ \t]*hash[ \t]*=[ \t]*([0-9a-fA-F]+)[ \t]*$`)
	runLine          = iniPattern(`(?i)^\s*(run|vb1|vb2)\s*=\s*(.*)\s*$`)
	indexAssignment  = iniPattern(`(?i)\n\s*match_first_index\s*=`)
	injectAfterIndex = iniPattern(`(?i)\n\s*match_first_index\s*=.*?\n`)
	zzmiFootprint    = iniPattern(`(?i)\n\s*(?:Resource\\ZZMI\\[a-z]+\s*=\s*ref|run\s*=\s*CommandList\\ZZMI)`)
	rabbitFootprint  = iniPattern(`(?i)\n\s*(?:(?:\$|Resource)\\RabbitFX\\[a-z]+\s*=|run\s*=\s*CommandList\\RabbitFX)`)
	hasRun           = iniPattern(
		`(?i)\n\s*(?:;\s*)?run\s*=\s*(?:CommandList|CustomShader)|if\s+0\s*==\s*1\s*\n\s*run\s*=`,
	)
)

type sectionMatch struct {
	start, end, spanEnd int
}

func pythonSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

func lineEnd(content string, start int) int {
	if i := strings.IndexByte(content[start:], '\n'); i >= 0 {
		return start + i
	}
	return len(content)
}

func matchSections(content, key string, byHash, firstOnly bool) []sectionMatch {
	var matches []sectionMatch
	for start := 0; start < len(content); {
		lineStop := lineEnd(content, start)
		line := strings.TrimLeft(content[start:lineStop], " \t")
		next := lineStop + 1
		if !strings.HasPrefix(line, "[") {
			start = next
			continue
		}

		end := -1
		if byHash && overrideHeader.MatchString(line) {
			for p := lineStop; p < len(content); {
				after := content[p:]
				if loc := hashAssignment.FindStringIndex(after); loc != nil {
					value := p + loc[1]
					if len(content)-value >= len(key) && strings.EqualFold(content[value:value+len(key)], key) {
						end = value + len(key)
						for end < len(content) && (content[end] == ' ' || content[end] == '\t') {
							end++
						}
						break
					}
				}
				if hashBarrier.MatchString(after) || strings.HasPrefix(strings.TrimLeft(after[1:], " \t"), "[") {
					break
				}
				p = lineEnd(content, p+1)
			}
		} else if !byHash {
			header := "[" + key + "]"
			if len(line) >= len(header) && strings.EqualFold(line[:len(header)], header) {
				end = lineStop - len(line) + len(header)
			}
		}
		if end < 0 {
			start = next
			continue
		}

		// The body can extend only from a newline, and ends on the last $ or word line.
		if end < len(content) && content[end] == '\n' {
			for p := end + 1; p < len(content); {
				stop := lineEnd(content, p)
				bodyLine := strings.TrimLeft(content[p:stop], " \t")
				if strings.HasPrefix(bodyLine, "[") {
					break
				}
				r, _ := utf8.DecodeRuneInString(bodyLine)
				if r == '$' || r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) {
					end = stop
				}
				p = stop + 1
			}
		}
		spanEnd := len(content) - len(strings.TrimLeftFunc(content[end:], pythonSpace))
		matches = append(matches, sectionMatch{start: start, end: end, spanEnd: spanEnd})
		if firstOnly {
			break
		}
		start = spanEnd
		if start > 0 && content[start-1] != '\n' {
			start = lineEnd(content, start) + 1
		}
	}
	return matches
}

func hashSections(content, hash string) []sectionMatch {
	return matchSections(content, hash, true, false)
}

func firstSection(content, key string, byHash bool) (sectionMatch, bool) {
	matches := matchSections(content, key, byHash, true)
	if len(matches) == 0 {
		return sectionMatch{}, false
	}
	return matches[0], true
}

func collectHashes(content string) []string {
	var hashes []string
	for _, m := range hashDiscovery.FindAllStringSubmatch(content, -1) {
		hashes = append(hashes, strings.ToLower(m[1]))
	}
	return hashes
}

func replaceHashLines(content, oldHash, newHash string) (string, int) {
	re := iniPattern(`(?i)((?:^|\n)\s*)(hash\s*=\s*` + regexp.QuoteMeta(oldHash) + `)`)
	var out strings.Builder
	last, count := 0, 0
	for _, m := range re.FindAllStringSubmatchIndex(content, -1) {
		if m[1] < len(content) && strings.ContainsRune("0123456789abcdefABCDEF", rune(content[m[1]])) {
			continue
		}
		out.WriteString(content[last:m[3]])
		out.WriteString("hash = " + newHash + "\n; ")
		out.WriteString(content[m[4]:m[5]])
		last = m[1]
		count++
	}
	if count == 0 {
		return content, 0
	}
	out.WriteString(content[last:])
	return out.String(), count
}

func trailHashPairs(content string) [][2]string {
	var pairs [][2]string
	for _, m := range trailHeader.FindAllStringIndex(content, -1) {
		body := content[m[1]:]
		if next := headerStart.FindStringIndex(body); next != nil {
			body = body[:next[0]]
		}
		active, old := activeLine.FindStringSubmatch(body), trailLine.FindStringSubmatch(body)
		if active != nil && old != nil {
			pair := [2]string{strings.ToLower(old[1]), strings.ToLower(active[1])}
			if pair[0] != pair[1] && !slices.Contains(pairs, pair) {
				pairs = append(pairs, pair)
			}
		}
	}
	return pairs
}

func sectionBlocks(content, title string) []string {
	header := regexp.MustCompile(`(?m)^\[TextureOverride` + regexp.QuoteMeta(title) + `\]`)
	var blocks []string
	for _, m := range header.FindAllStringIndex(content, -1) {
		body := content[m[1]:]
		if next := strings.Index(body, "\n["); next >= 0 {
			body = body[:next]
		}
		blocks = append(blocks, body)
	}
	return blocks
}

func (ini *hashINI) hasHash(hash string) bool {
	hash = strings.ToLower(hash)
	return ini.done[hash] || slices.Contains(ini.hashes, hash)
}

func hasSectionHash(content, title, hash string) bool {
	if title == "" {
		return false
	}
	re := iniPattern(`(?im)^\s*;?\s*hash\s*=\s*` + regexp.QuoteMeta(hash) + `\s*$`)
	return slices.ContainsFunc(sectionBlocks(content, title), re.MatchString)
}

func (ini *hashINI) renameAnchor(hash, title, body string) string {
	hash = strings.ToLower(hash)
	anchor, ok := ini.pack.Variants[hash]
	if !ok || title == "" || slices.Contains(anchor.Titles, title) ||
		slices.ContainsFunc(
			ini.pack.VariantGroups[anchor.Group],
			ini.hasHash,
		) || hasSectionHash(ini.content, title, hash) {
		return ""
	}
	expected := strings.TrimSpace("hash = " + hash + "\n" + body)
	var old string
	for _, name := range anchor.Titles {
		for _, candidate := range sectionBlocks(ini.content, name) {
			if old != "" || strings.TrimSpace(candidate) != expected {
				return ""
			}
			old = name
		}
	}
	if old != "" {
		re := regexp.MustCompile(`(?m)^\[TextureOverride` + regexp.QuoteMeta(old) + `\]`)
		m := re.FindStringIndex(ini.content)
		ini.content = ini.content[:m[0]] + "[TextureOverride" + title + "]" + ini.content[m[1]:]
	}
	return old
}

func (b *hashBlock) addSection(cmd Command) executionResult {
	hashes, _ := hashArgs(cmd.Args, 0)
	title := cmd.Args[1].(string)
	body, _ := stringArg(cmd.Args, 2)
	multiply := cmd.Op == "multiply_section_if_missing"
	for _, hash := range hashes {
		if !b.hasHash(hash) && !hasSectionHash(b.content, title, hash) {
			continue
		}
		note := "/ Skipping Section Addition"
		if multiply {
			note = "/ Skipping Section Multiplication"
		} else if old := b.renameAnchor(hash, title, body); old != "" {
			return executionResult{
				touched:       true,
				queueCommands: []Command{logCommand("+ Renaming Section " + old + " -> " + title)},
			}
		}
		return executionResult{queueCommands: []Command{logCommand(note + " - " + hash + " - [..." + title + "]")}}
	}
	capture := map[string]any{"capture_position": "🌲"}
	note := "+ Adding Section"
	if multiply {
		capture["capture_content"] = "🍰"
		body = "🍰\n"
		note = "+ Multiplying Section"
	}
	hash := hashes[0]
	return executionResult{queueHashes: []string{hash}, queueCommands: []Command{
		logCommand(note + " - " + hash + " - [..." + title + "]"),
		{Op: "capture_section", Kwargs: capture},
		{
			Op: "create_new_section",
			Kwargs: map[string]any{
				"saved_position":  "🌲",
				"section_content": "\n[TextureOverride" + title + "]\nhash = " + hash + "\n" + body,
			},
		},
	}}
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	// Python str.splitlines also recognises standalone CRs and Unicode line separators.
	if strings.ContainsAny(s, "\r\v\f\x1c\x1d\x1e\u0085\u2028\u2029") {
		s = strings.ReplaceAll(s, "\r\n", "\n")
		s = strings.Map(func(r rune) rune {
			if strings.ContainsRune("\r\v\f\x1c\x1d\x1e\u0085\u2028\u2029", r) {
				return '\n'
			}
			return r
		}, s)
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

func criticalContent(body string) (string, string) {
	var lines []string
	index := "None"
	for _, line := range splitLines(body) {
		if strings.HasPrefix(strings.TrimSpace(line), "[") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if ok {
			switch strings.ToLower(strings.TrimSpace(key)) {
			case "hash":
				continue
			case "match_first_index":
				index = strings.TrimSpace(value)
				continue
			}
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n"), index
}

func (b *hashBlock) capture(key, value string) {
	if key == "" {
		return
	}
	if _, ok := b.data[key]; !ok {
		b.keys = append(b.keys, key)
	}
	b.data[key] = value
}

func (b *hashBlock) editSections(cmd Command) (executionResult, error) {
	var result executionResult
	param := func(name string) string { v, _ := cmd.Kwargs[name].(string); return v }
	switch cmd.Op {
	case "capture_section", "remove_section":
		m, ok := firstSection(b.content, b.active, true)
		if !ok {
			return result, errors.New("active hash section is missing")
		}
		critical, _ := criticalContent(b.content[m.start:m.end])
		b.capture(param("capture_content"), critical)
		pos := utf8.RuneCountInString(b.content[:m.end]) + 1
		if cmd.Op == "remove_section" {
			pos = utf8.RuneCountInString(b.content[:m.start])
			b.content = b.content[:m.start] + b.content[m.end:]
			result.touched = true
		}
		b.capture(param("capture_position"), strconv.Itoa(pos))
	case "remove_indexed_sections":
		sections := hashSections(b.content, b.active)
		var out strings.Builder
		pos, previous := len(b.content), 0
		for i, m := range sections {
			if i == 0 {
				pos = m.start
			}
			body := b.content[m.start:m.end]
			key := param("capture_content")
			critical, index := criticalContent(body)
			if indexAssignment.MatchString(body) {
				key = param("capture_indexed_content")
				if key != "" {
					key = key + index + key
				}
			}
			b.capture(key, critical)
			out.WriteString(b.content[previous:m.start])
			previous = m.spanEnd
		}
		b.capture(param("capture_position"), strconv.Itoa(utf8.RuneCountInString(b.content[:pos])))
		out.WriteString(b.content[previous:])
		b.content = out.String()
		result.touched = len(sections) > 0
	case "create_new_section":
		body := param("section_content")
		for _, key := range b.keys {
			if !strings.HasPrefix(key, "_") {
				body = strings.ReplaceAll(body, key, b.data[key])
			}
		}
		if strings.ContainsAny(body, "🍰🌲🤍") {
			// The indexed sections are already removed at this point; upstream saves the file without them.
			if fatal, _ := cmd.Kwargs["transfer"].(bool); fatal {
				return result, errors.New("indexed section substitution failed")
			}
			result.failed = true
			return result, nil
		}
		pos := -1
		if saved, ok := b.data[param("saved_position")]; ok {
			pos, _ = strconv.Atoi(saved)
		}
		b.capture(param("capture_position"), strconv.Itoa(pos+utf8.RuneCountInString(body)))
		if pos < 0 {
			pos = max(0, utf8.RuneCountInString(b.content)+pos)
		}
		offset := 0
		for offset < len(b.content) && pos > 0 {
			_, n := utf8.DecodeRuneInString(b.content[offset:])
			offset += n
			pos--
		}
		b.content = b.content[:offset] + body + b.content[offset:]
		result.touched = true
	case "comment_sections", "comment_commandlists":
		key := b.active
		byHash := cmd.Op == "comment_sections"
		if !byHash {
			key, _ = stringArg(cmd.Args, 0)
		}
		sections := matchSections(b.content, key, byHash, false)
		for _, m := range slices.Backward(sections) {
			b.content = b.content[:m.start] + commentBlock(b.content[m.start:m.end]) + b.content[m.end:]
		}
		result.touched = len(sections) > 0
	}
	return result, nil
}

func commentBlock(body string) string {
	return "; " + strings.Join(splitLines(body), "\n; ")
}

func (b *hashBlock) addIBChecks() executionResult {
	sections := hashSections(b.content, b.active)
	inject := "CommandListSkinTexture"
	for _, m := range sections {
		body := b.content[m.start:m.end]
		if zzmiFootprint.MatchString(body) {
			inject = `CommandList\ZZMI\SetTextures`
			break
		}
		if rabbitFootprint.MatchString(body) {
			inject = `CommandList\RabbitFX\SetTextures`
			break
		}
	}
	var out strings.Builder
	needed := false
	for _, m := range sections {
		body, span := b.content[m.start:m.end], b.content[m.start:m.spanEnd]
		if !hasRun.MatchString(body) && indexAssignment.MatchString(body) {
			needed = true
			if idx := injectAfterIndex.FindStringIndex(span); idx != nil {
				span = span[:idx[1]] + "run = " + inject + "\n" + span[idx[1]:]
			}
		}
		out.WriteString(span)
	}
	if !needed {
		return executionResult{queueCommands: []Command{logCommand("/ Skipping CommandList Addition")}}
	}
	return executionResult{queueCommands: []Command{
		logCommand("+ Adding run = " + inject + " to indexed mesh"),
		{Op: "remove_indexed_sections", Kwargs: map[string]any{"capture_position": "🌲"}},
		{
			Op:     "create_new_section",
			Kwargs: map[string]any{"saved_position": "🌲", "section_content": out.String(), "transfer": true},
		},
	}}
}

func referencedResources(content, hash, target string) []string {
	m, ok := firstSection(content, hash, true)
	if !ok {
		return nil
	}
	var resources []string
	seen, visited := map[string]bool{}, map[string]bool{}
	var visit func(string)
	visit = func(body string) {
		for _, line := range splitLines(body) {
			match := runLine.FindStringSubmatch(line)
			if match == nil {
				continue
			}
			name := match[2]
			key := strings.ToLower(name)
			if strings.EqualFold(match[1], target) {
				// Duplicate resources would apply the same text edit twice at stale offsets.
				if !seen[key] {
					resources = append(resources, name)
					seen[key] = true
				}
			} else if strings.EqualFold(match[1], "run") && !visited[key] {
				// Stop command-list cycles at the first repeated list.
				visited[key] = true
				if sub, found := firstSection(content, name, false); found {
					visit(content[sub.start:sub.end])
				}
			}
		}
	}
	visit(content[m.start:m.end])
	return resources
}
