package xxmi

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"

	"nahida.live/desktop/internal/modini"
)

// iniTail returns where the run of blank and comment lines that ends body starts. In a d3dx.ini that run is
// the banner of the next section.
func iniTail(body []string) int {
	tail := len(body)
	for tail > 0 {
		line := strings.TrimSpace(body[tail-1])
		if line != "" && !strings.HasPrefix(line, ";") {
			break
		}
		tail--
	}
	return tail
}

// iniBanner returns where the comment block that ends body starts, along with the blank lines above it.
func iniBanner(body []string) int {
	banner := len(body)
	for banner > 0 && strings.HasPrefix(strings.TrimSpace(body[banner-1]), ";") {
		banner--
	}
	for banner > 0 && strings.TrimSpace(body[banner-1]) == "" {
		banner--
	}
	return banner
}

// iniVerbatimSection reports whether a rebuild keeps the previous body of the section instead of its values.
// [Loader] is listed with the command sections because a launch writes it, but its lines are plain options.
func iniVerbatimSection(name string) bool {
	return !iniSettingsSection(name) && !strings.EqualFold(name, "loader")
}

// mergeINI returns template holding what previous set. An option both set takes the previous value in the
// template's place, and one previous only has commented out keeps its line: it was turned off on purpose.
// Options the template does not set, and commented-out ones it does not mention, are kept ahead of the banner
// that ends their section. A section of commands keeps its previous body, where a line means something only in
// its place, and sections the template lacks follow at the end. Everything else of previous, its comments
// included, is dropped.
//
// base is the template previous was last merged from, or nil when that is not known. What previous still holds
// of it was never the user's, so the current template takes its place: an option line base has too, set or
// commented out alike, and a section of commands base has with the same commands.
//
// The result merges into itself, so a launch that repeats it leaves the file alone. lost reports whether a line
// of previous that base lacks is gone, which is when the caller backs the file up.
func mergeINI(template, base, previous []byte) (doc *modini.Document, lost bool) {
	template, _ = iniValidUTF8(template)
	tpl := modini.Parse(template)
	previous, lost = iniValidUTF8(previous)
	prev := modini.Parse(previous)

	// The loss is judged on the whole file: the filter also drops comments and ignored duplicates of the user's. A
	// line base has word for word, such as a banner, is the template's.
	original, inherited, baseText := prev, make([]bool, len(prev.Lines)), map[string]bool{}
	if len(base) > 0 {
		base, _ = iniValidUTF8(base)
		baseDoc := modini.Parse(base)

		// A user who disabled the cache may have the same value as the old provider default.
		if value, set := prev.Option(shaderCacheSection, shaderCacheKey); set && shaderCacheOff(value) {
			baseDoc.RemoveOption(shaderCacheSection, shaderCacheKey)
		}
		prev, inherited = withoutTemplateLines(prev, baseDoc)
		for _, line := range baseDoc.Lines {
			baseText[strings.TrimSpace(line)] = true
		}
	}
	out := make([]string, 0, len(tpl.Lines))

	prevBody, prevHeader, prevOrder := map[string][]string{}, map[string]string{}, []string{}
	for span := range prev.Sections() {
		if span.Name == "" {
			continue
		}
		key := strings.ToLower(span.Name)
		if _, ok := prevHeader[key]; !ok {
			prevHeader[key] = prev.Lines[span.Header]
			prevOrder = append(prevOrder, key)
		} else if iniVerbatimSection(span.Name) {
			lost = true
			continue
		}
		prevBody[key] = append(prevBody[key], prev.Lines[span.Header+1:span.End]...)
	}

	seen, carried := map[string]bool{}, map[string]bool{}
	cursor := 0
	for span := range tpl.Sections() {
		out = append(out, tpl.Lines[cursor:span.Header+1]...)
		cursor = span.End
		lines := tpl.Lines[span.Header+1 : span.End]
		key := strings.ToLower(span.Name)
		first := !seen[key]
		seen[key] = true
		old, had := prevBody[key]

		if iniVerbatimSection(span.Name) {
			tail := iniTail(lines)
			switch {
			case !first || !had:
				out = append(out, lines...)
			case tail > 0:
				kept := old[:iniTail(old)]
				if strings.EqualFold(span.Name, "include") {
					kept = iniRestoreIncludes(lines[:tail], old)
				}
				out = append(out, kept...)
				out = append(out, lines[tail:]...)
			default:
				// The template only documents the section, so the previous commands go below that text
				// instead of bringing a second copy of it along.
				commands := slices.DeleteFunc(slices.Clone(old), func(line string) bool {
					line = strings.TrimSpace(line)
					return line == "" || strings.HasPrefix(line, ";")
				})
				banner := iniBanner(lines)
				out = append(out, lines[:banner]...)
				out = append(out, commands...)
				out = append(out, lines[banner:]...)
			}
			continue
		}

		body := make([]string, 0, len(lines))
		for _, line := range lines {
			option, active := modini.ParseOption(line)
			optionKey := option.Key
			if !active {
				optionKey = modini.MentionedOption(line).Key
			}
			if !active && !iniSettingKeyPattern.MatchString(optionKey) {
				body = append(body, line)
				continue
			}
			id := key + "." + strings.ToLower(optionKey)
			if carried[id] {
				body = append(body, line)
				continue
			}
			if value, ok := prev.Option(span.Name, optionKey); ok {
				if active {
					carried[id] = true
					line = option.WithValue(value)
				}
			} else {
				for _, previousLine := range old {
					if strings.EqualFold(modini.MentionedOption(previousLine).Key, optionKey) {
						line = previousLine
						break
					}
				}
			}
			body = append(body, line)
		}
		if first && had {
			var extra []string
			for _, line := range old {
				if option, ok := modini.ParseOption(line); ok {
					if _, set := tpl.Option(span.Name, option.Key); !set {
						extra = append(extra, line)
					}
					continue
				}

				// A later template that sets the option would otherwise turn it back on. The key pattern
				// keeps prose such as "; 0 = off" from passing for one.
				key := modini.MentionedOption(line).Key
				if iniSettingKeyPattern.MatchString(key) && !tpl.MentionsOption(span.Name, key) {
					extra = append(extra, line)
				}
			}
			body = slices.Insert(body, iniTail(body), extra...)
		}
		out = append(out, body...)
	}

	out = append(out, tpl.Lines[cursor:]...)
	for _, key := range prevOrder {
		if seen[key] {
			continue
		}
		if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
			out = append(out, "")
		}
		body := prevBody[key]
		tail := iniTail(body)
		out = append(append(out, prevHeader[key]), body[:tail]...)
		if iniVerbatimSection(key) {
			continue
		}

		// The run that ends the section is dropped as the banner of the next one, but an option commented out
		// in it has to outlive that like one further up.
		for _, line := range body[tail:] {
			if iniSettingKeyPattern.MatchString(modini.MentionedOption(line).Key) {
				out = append(out, line)
			}
		}
	}

	kept := make(map[string]bool, len(out))
	for _, line := range out {
		kept[strings.TrimSpace(line)] = true
	}
	for index, line := range original.Lines {
		line = strings.TrimSpace(line)
		lost = lost || line != "" && !kept[line] && !inherited[index] && !baseText[line]
	}
	return tpl.WithNormalizedLines(out), lost
}

// withoutTemplateLines returns previous without what it still holds of base: the option lines base has too and,
// where the first section of commands of a name has the commands base has, that section along with the duplicates
// of it a merge ignores. A settings section left with nothing but its banner is dropped along with its header.
//
// inherited marks the lines of previous that are dropped as base's own, an option or command base has too, so
// losing them loses nothing of the user's. Comments, an option line whose trailing comment base lacks, the other
// lines of an option whose value is base's, and duplicate sections are dropped without that mark.
func withoutTemplateLines(previous, base *modini.Document) (filtered *modini.Document, inherited []bool) {
	// options holds, by section and state, the trailing comments base writes after the option.
	options, commands := map[string][]string{}, map[string]string{}
	for span := range base.Sections() {
		lines := base.Lines[span.Header+1 : span.End]
		key := strings.ToLower(span.Name)
		if span.Name == "" {
			continue
		}
		if iniVerbatimSection(span.Name) {
			if _, ok := commands[key]; !ok {
				commands[key] = iniCommands(span.Name, lines)
			}
			continue
		}
		for _, line := range lines {
			if state, comment, ok := iniOptionState(line); ok {
				options[key+"."+state] = append(options[key+"."+state], comment)
			}
		}
	}

	// 3DMigoto reads the first value a section sets for a key. Where that value is base's, the other lines of the key
	// go with it: a later duplicate or a commented-out line left behind would take its place in the merge.
	resolved, owned, section := map[string]bool{}, map[string]bool{}, ""
	for _, line := range previous.Lines {
		if name, ok := modini.SectionName(line); ok {
			section = strings.ToLower(name)
			continue
		}
		state, _, ok := iniOptionState(line)
		if !ok || strings.HasPrefix(state, ";") {
			continue
		}
		option, _, _ := strings.Cut(state, "=")
		if id := section + "." + option; !resolved[id] {
			resolved[id] = true
			_, owned[id] = options[section+"."+state]
		}
	}

	dropped, inherited := make([]bool, len(previous.Lines)), make([]bool, len(previous.Lines))
	seen, matched := map[string]bool{}, map[string]bool{}
	for span := range previous.Sections() {
		name, start, end := span.Name, span.Header, span.End
		key := strings.ToLower(name)

		if iniVerbatimSection(name) {
			first := !seen[key]
			seen[key] = true
			if first {
				baseCommands, ok := commands[key]
				matched[key] = ok && baseCommands == iniCommands(name, previous.Lines[start+1:end])
			}
			for index := start; matched[key] && index < end; index++ {
				line := strings.TrimSpace(previous.Lines[index])
				dropped[index] = true
				inherited[index] = first && !strings.HasPrefix(line, ";")
			}
			continue
		}

		content := false
		for index := start + 1; index < end; index++ {
			state, comment, ok := iniOptionState(previous.Lines[index])
			option, _, _ := strings.Cut(strings.TrimPrefix(state, ";"), "=")
			if comments, found := options[key+"."+state]; ok && found {
				dropped[index] = true
				inherited[index] = comment == "" || slices.Contains(comments, comment)
			} else if ok && owned[key+"."+option] {
				dropped[index] = true
			} else if iniContentLine(previous.Lines[index]) {
				content = true
			}
		}
		if !content && slices.Contains(dropped[start+1:end], true) {
			for index := start; index < end; index++ {
				dropped[index] = true
			}
			inherited[start] = true
		}
	}

	kept := make([]string, 0, len(previous.Lines))
	for index, line := range previous.Lines {
		if !dropped[index] {
			kept = append(kept, line)
		}
	}
	return previous.WithLines(kept), inherited
}

// iniOptionState names what an option line sets, as "key=value" with the key in lowercase, or as ";key=value"
// for a commented-out one, along with the comment that follows the value. Lines that differ only in spacing, the
// case of the key, or the trailing comment name the same state.
func iniOptionState(line string) (state, comment string, ok bool) {
	trimmed := strings.TrimSpace(line)
	option := modini.MentionedOption(trimmed)
	if !iniSettingKeyPattern.MatchString(option.Key) {
		return "", "", false
	}
	state = strings.ToLower(option.Key) + "=" + option.Value
	if trimmed[0] == ';' || trimmed[0] == '#' {
		state = ";" + state
	}
	return state, option.Comment(), true
}

// iniCommands returns the lines of a section body that are neither blank nor comments. In [Include] a commented-out
// include counts too: it turns off one the template may set, so a body that has it is not the template's.
func iniCommands(section string, body []string) string {
	include := strings.EqualFold(section, "include")
	var commands []string
	for _, line := range body {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, ";") {
			option := modini.MentionedOption(line)
			if !include || !strings.EqualFold(option.Key, "include") {
				continue
			}
		}
		commands = append(commands, line)
	}
	return strings.Join(commands, "\n")
}

// iniContentLine reports whether a line of a settings section is more than a blank line or prose: an option,
// set or commented out, or any other line that is not a comment.
func iniContentLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	return !strings.HasPrefix(trimmed, ";") || iniSettingKeyPattern.MatchString(modini.MentionedOption(line).Key)
}

// iniRestoreIncludes returns the previous [Include] body with each line the template sets and previous does not
// mention, set or commented out, put back ahead of its first option. A file that lost the package's own include,
// such as Core\EFMI\main.ini, loads no mod that depends on it, and keeping the section verbatim never repairs it.
func iniRestoreIncludes(template, previous []string) []string {
	mentioned := map[string]bool{}
	for _, line := range previous {
		if option := modini.MentionedOption(line); option.Key != "" {
			mentioned[iniIncludeID(option)] = true
		}
	}
	set := map[string]bool{}
	var missing []string
	for _, line := range template {
		option, ok := modini.ParseOption(line)
		if !ok {
			continue
		}
		id := iniIncludeID(option)
		set[id] = true
		if !mentioned[id] {
			missing = append(missing, line)
		}
	}

	// An include commented out in the run that ends the section would be dropped as the banner of the next one,
	// and the rebuild after that would turn it back on.
	tail := iniTail(previous)
	body := slices.Clone(previous[:tail])
	for _, line := range previous[tail:] {
		if option := modini.MentionedOption(line); option.Key != "" &&
			set[iniIncludeID(option)] {
			body = append(body, line)
		}
	}

	at := slices.IndexFunc(body, isINIOption)
	if at < 0 {
		at = len(body)
	}
	return slices.Insert(body, at, missing...)
}

func isINIOption(line string) bool {
	_, ok := modini.ParseOption(line)
	return ok
}

// iniIncludeID identifies a repeatable include by its key and path, and any other option, such as user_config, by
// its key alone: 3DMigoto reads the first value of a single-valued key, so a template default put ahead of the
// previous value would replace it.
func iniIncludeID(option modini.Option) string {
	key := strings.ToLower(option.Key)
	switch key {
	case "include", "include_recursive", "exclude_recursive":
		return key + "=" + strings.ToLower(strings.ReplaceAll(option.Value, "/", `\`))
	}
	return key
}

// iniValidUTF8 returns data with every byte that is not part of a UTF-8 sequence read as Windows-1252. 3DMigoto
// reads a d3dx.ini as UTF-8 and stops at the first invalid byte, which silently drops the rest of the file.
// lossy reports a byte Windows-1252 does not define, which is replaced and cannot be told from the result.
func iniValidUTF8(data []byte) (valid []byte, lossy bool) {
	if utf8.Valid(data) {
		return data, false
	}
	valid = make([]byte, 0, len(data)+utf8.UTFMax)
	for len(data) > 0 {
		char, size := utf8.DecodeRune(data)
		if char == utf8.RuneError && size == 1 {
			char = charmap.Windows1252.DecodeByte(data[0])
			lossy = lossy || char == utf8.RuneError
		}
		valid = utf8.AppendRune(valid, char)
		data = data[size:]
	}
	return valid, lossy
}

var iniSettingKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// iniSettingsSection reports whether a d3dx.ini section holds independent options. The others are command
// lists, overrides, and sections the launch writes itself, where a line means something only in its place.
func iniSettingsSection(name string) bool {
	if strings.EqualFold(name, "Loader") || modini.AllowsCommands(name) {
		return false
	}
	switch strings.ToLower(modini.SectionPrefix(name)) {
	case "include", "key", "preset", "resource", "texturelayout":
		return false
	}
	return true
}
