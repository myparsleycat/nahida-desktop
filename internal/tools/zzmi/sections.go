package zzmi

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"nahida.live/desktop/internal/modini"
)

func iniPattern(pattern string) *regexp.Regexp {
	return regexp.MustCompile(strings.ReplaceAll(pattern, `\s`, `[\t-\r\x1c-\x20\x85\p{Z}]`))
}

var (
	hashToken       = regexp.MustCompile(`(?i)^[a-f0-9]+`)
	zzmiFootprint   = iniPattern(`(?i)\n\s*(?:Resource\\ZZMI\\[a-z]+\s*=\s*ref|run\s*=\s*CommandList\\ZZMI)`)
	rabbitFootprint = iniPattern(`(?i)\n\s*(?:(?:\$|Resource)\\RabbitFX\\[a-z]+\s*=|run\s*=\s*CommandList\\RabbitFX)`)
	hasRun          = iniPattern(
		`(?i)\n\s*(?:;\s*)?run\s*=\s*(?:CommandList|CustomShader)|if\s+0\s*==\s*1\s*\n\s*run\s*=`,
	)
)

type sectionMatch struct {
	start, end, spanEnd int
	name                string
}

func (m sectionMatch) document(content string) (*modini.Document, modini.Span) {
	doc := modini.ParseString(content[m.start:m.end])
	return doc, modini.Span{Name: m.name, End: len(doc.Lines)}
}

func isOverride(name string) bool {
	prefix := modini.SectionPrefix(name)
	return strings.EqualFold(prefix, "TextureOverride") || strings.EqualFold(prefix, "ShaderOverride")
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
		stop := lineEnd(content, start)
		name, header := modini.SectionName(content[start:stop])
		if !header || byHash && !isOverride(name) || !byHash && !strings.EqualFold(name, key) {
			start = stop + 1
			continue
		}

		// Upstream edits byte spans ending at the last command. Trailing comments
		// remain in place when it removes or replaces the matched section.
		end := stop
		matched := !byHash
		next := stop + 1
		for next < len(content) {
			stop = lineEnd(content, next)
			line := modini.ParseLine(content[next:stop])
			if line.Kind == modini.Header {
				break
			}
			next = stop + 1
			if !matched && strings.EqualFold(line.Key, "hash") && line.Value != "" {
				if !strings.EqualFold(hashToken.FindString(line.Value), key) {
					break
				}
				matched = true
			}
			r, _ := utf8.DecodeRuneInString(line.Text)
			if r == '$' || r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) {
				end = stop
			}
		}
		if matched {
			limit := min(next, len(content))
			spanEnd := limit - len(strings.TrimLeftFunc(content[end:limit], pythonSpace))
			matches = append(matches, sectionMatch{start: start, end: end, spanEnd: spanEnd, name: name})
			if firstOnly {
				break
			}
		}
		start = next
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
	for _, line := range modini.Entries(content) {
		if strings.EqualFold(line.Key, "hash") {
			if hash := hashToken.FindString(line.Value); hash != "" {
				hashes = append(hashes, strings.ToLower(hash))
			}
		}
	}
	return hashes
}

func replaceHashLines(content, oldHash, newHash string) (string, int) {
	doc := modini.ParseString(content)
	var output []string
	start, count := 0, 0
	for i, raw := range doc.Lines {
		key, value, ok := modini.AssignmentParts(raw)
		if !ok || !strings.EqualFold(key, "hash") || !strings.EqualFold(hashToken.FindString(value), oldHash) {
			continue
		}
		indent := modini.LineIndent(raw)
		output = append(output, doc.Lines[start:i]...)
		output = append(output, indent+"hash = "+newHash+doc.EOL(), "; "+raw[len(indent):])
		start = i + 1
		count++
	}
	if count == 0 {
		return content, 0
	}
	return doc.WithLines(append(output, doc.Lines[start:]...)).String(), count
}

func sectionHash(raw string) (hash string, commented bool) {
	code, commented := strings.CutPrefix(strings.TrimLeft(raw, " \t"), ";")
	key, value, ok := modini.AssignmentParts(code)
	if !ok || !strings.EqualFold(key, "hash") || hashToken.FindString(value) != value {
		return "", commented
	}
	return strings.ToLower(value), commented
}

func trailHashPairs(content string) [][2]string {
	var pairs [][2]string
	doc := modini.ParseString(content)
	for section := range doc.Sections() {
		if !isOverride(section.Name) {
			continue
		}
		var active, old string
		for _, raw := range doc.Lines[section.Header+1 : section.End] {
			hash, commented := sectionHash(raw)
			if commented && old == "" {
				old = hash
			} else if !commented && active == "" {
				active = hash
			}
			if active != "" && old != "" {
				pair := [2]string{old, active}
				if old != active && !slices.Contains(pairs, pair) {
					pairs = append(pairs, pair)
				}
				break
			}
		}
	}
	return pairs
}

func (ini *hashINI) hasHash(hash string) bool {
	hash = strings.ToLower(hash)
	return ini.done[hash] || slices.Contains(ini.hashes, hash)
}

func hasSectionHash(content, title, hash string) bool {
	if title == "" {
		return false
	}
	doc := modini.ParseString(content)
	for section := range doc.Sections() {
		if !strings.EqualFold(section.Name, "TextureOverride"+title) {
			continue
		}
		for _, raw := range doc.Lines[section.Header+1 : section.End] {
			if value, _ := sectionHash(raw); strings.EqualFold(value, hash) {
				return true
			}
		}
	}
	return false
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
	doc := modini.ParseString(ini.content)
	var old string
	index := -1
	for section := range doc.Sections() {
		name, ok := strings.CutPrefix(section.Name, "TextureOverride")
		if !ok || !slices.Contains(anchor.Titles, name) {
			continue
		}
		candidate := strings.Join(doc.Lines[section.Header+1:section.End], "\n")
		if index >= 0 || strings.TrimSpace(candidate) != expected {
			return ""
		}
		index, old = section.Header, name
	}
	if index >= 0 {
		doc.SetLine(index, strings.Replace(doc.Lines[index], "TextureOverride"+old, "TextureOverride"+title, 1))
		ini.content = doc.String()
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
				queueCommands: []queuedCommand{logCommand("+ Renaming Section " + old + " -> " + title)},
			}
		}
		return executionResult{
			queueCommands: []queuedCommand{logCommand(note + " - " + hash + " - [..." + title + "]")},
		}
	}
	capture := sectionEditOptions{capturePosition: "🌲"}
	note := "+ Adding Section"
	if multiply {
		capture.captureContent = "🍰"
		body = "🍰\n"
		note = "+ Multiplying Section"
	}
	hash := hashes[0]
	return executionResult{queueHashes: []string{hash}, queueCommands: []queuedCommand{
		logCommand(note + " - " + hash + " - [..." + title + "]"),
		{operation: captureSection, section: capture},
		{
			operation: createSection,
			section: sectionEditOptions{
				savedPosition:  "🌲",
				sectionContent: "\n[TextureOverride" + title + "]\nhash = " + hash + "\n" + body,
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
		entry := modini.ParseLine(line)
		if entry.Kind == modini.Header || strings.EqualFold(entry.Key, "hash") {
			continue
		}
		if strings.EqualFold(entry.Key, "match_first_index") {
			index = entry.Value
			continue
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

type sectionEditOptions struct {
	capturePosition       string
	captureContent        string
	captureIndexedContent string
	savedPosition         string
	sectionContent        string
	transfer              bool
}

func (b *hashBlock) runQueuedCommand(command queuedCommand) (executionResult, error) {
	var result executionResult
	options := command.section
	switch command.operation {
	case logMessage:
		if b.log != nil {
			b.log(command.message)
		}
	case captureSection:
		m, ok := firstSection(b.content, b.active, true)
		if !ok {
			return result, errors.New("active hash section is missing")
		}
		critical, _ := criticalContent(b.content[m.start:m.end])
		b.capture(options.captureContent, critical)
		pos := utf8.RuneCountInString(b.content[:m.end]) + 1
		b.capture(options.capturePosition, strconv.Itoa(pos))
	case removeIndexedSections:
		sections := hashSections(b.content, b.active)
		var out strings.Builder
		pos, previous := len(b.content), 0
		for i, m := range sections {
			if i == 0 {
				pos = m.start
			}
			body := b.content[m.start:m.end]
			key := options.captureContent
			critical, index := criticalContent(body)
			if index != "None" {
				key = options.captureIndexedContent
				if key != "" {
					key = key + index + key
				}
			}
			b.capture(key, critical)
			out.WriteString(b.content[previous:m.start])
			previous = m.spanEnd
		}
		b.capture(options.capturePosition, strconv.Itoa(utf8.RuneCountInString(b.content[:pos])))
		out.WriteString(b.content[previous:])
		b.content = out.String()
		result.touched = len(sections) > 0
	case createSection:
		body := options.sectionContent
		for _, key := range b.keys {
			if !strings.HasPrefix(key, "_") {
				body = strings.ReplaceAll(body, key, b.data[key])
			}
		}
		if strings.ContainsAny(body, "🍰🌲🤍") {
			// The indexed sections are already removed at this point; upstream saves the file without them.
			if options.transfer {
				return result, errors.New("indexed section substitution failed")
			}
			result.failed = true
			return result, nil
		}
		pos := -1
		if saved, ok := b.data[options.savedPosition]; ok {
			pos, _ = strconv.Atoi(saved)
		}
		b.capture(options.capturePosition, strconv.Itoa(pos+utf8.RuneCountInString(body)))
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
		if !hasRun.MatchString(body) {
			doc, section := m.document(b.content)
			if idx := doc.AssignmentIndex(section, "match_first_index"); idx >= 0 {
				doc.InsertLines(idx+1, "run = "+inject)
				span = doc.String() + b.content[m.end:m.spanEnd]
				needed = true
			}
		}
		out.WriteString(span)
	}
	if !needed {
		return executionResult{queueCommands: []queuedCommand{logCommand("/ Skipping CommandList Addition")}}
	}
	return executionResult{queueCommands: []queuedCommand{
		logCommand("+ Adding run = " + inject + " to indexed mesh"),
		{operation: removeIndexedSections, section: sectionEditOptions{capturePosition: "🌲"}},
		{
			operation: createSection,
			section:   sectionEditOptions{savedPosition: "🌲", sectionContent: out.String(), transfer: true},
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
			field, name, ok := modini.AssignmentParts(line)
			if !ok || name == "" {
				continue
			}
			key := strings.ToLower(name)
			if strings.EqualFold(field, target) {
				// Duplicate resources would apply the same text edit twice at stale offsets.
				if !seen[key] {
					resources = append(resources, name)
					seen[key] = true
				}
			} else if strings.EqualFold(field, "run") && !visited[key] {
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
