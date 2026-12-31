package mod

import (
	"path/filepath"
	"regexp"
	"strings"

	"nahida.live/desktop/internal/modini"
)

var (
	mergeHashRE     = regexp.MustCompile(`(?i)^[0-9a-f]+$`)
	masterSwapRefRE = regexp.MustCompile(`(?i)\$\\[^\\\s]+\\Master\\swapvar\w*`)
	masterSwapIfRE  = regexp.MustCompile(
		`(?i)^if\s+\(?\s*\$\\[^\\\s]+\\master\\swapvar\w*(?:\s*==\s*\S+\s*\)?)?\s*(?:;.*)?$`,
	)
	masterSwapElseIfRE = regexp.MustCompile(
		`(?i)^(?:else\s+if|elif)\s+\(?\s*\$\\[^\\\s]+\\master\\swapvar\w*(?:\s*==\s*\S+\s*\)?)?\s*(?:;.*)?$`,
	)
	masterSwapElseRE     = regexp.MustCompile(`(?i)^else\s*(?:;.*)?$`)
	compoundMasterSwapRE = regexp.MustCompile(
		`(?i)^(?:if|else\s+if|elif)\s+\(?\s*\$\\[^\\\s]+\\master\\swapvar\w*.*(?:&&|\|\|)`,
	)
	existingSwapSlotRE      = regexp.MustCompile(`(?i)\$\\[^\\\s]+\\Master\\swapvar\w*\s*==\s*(\d+)`)
	positionSectionPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)position$`),
		regexp.MustCompile(`(?i)markbonedatacb$`),
		regexp.MustCompile(`(?i)headblend$`),
		regexp.MustCompile(`(?i)hairblend$`),
		regexp.MustCompile(`(?i)textureoverride(?:_?)component0(?:_lod0)?$`),
		regexp.MustCompile(`(?i)textureoverride\w+ib$`),
	}
)

type namespaceOverride struct {
	hash     string
	position bool
	matches  []string
}

func selectNamespaceOverride(text string) namespaceOverride {
	doc := modini.ParseString(text)
	best := len(positionSectionPatterns) + 1
	var selected modini.Span
	var override namespaceOverride
	for section := range doc.Sections() {
		hash, ok := doc.Value(section, "hash")
		if !ok {
			continue
		}
		rank := len(positionSectionPatterns)
		for i, pattern := range positionSectionPatterns {
			if pattern.MatchString(section.Name) {
				rank = i
				break
			}
		}
		position := rank < len(positionSectionPatterns)
		if rank >= best || !position && !mergeHashRE.MatchString(hash) {
			continue
		}
		best = rank
		selected = section
		override.hash, override.position = strings.ToLower(hash), position
		if best == 0 {
			break
		}
	}
	if override.hash != "" {
		for _, raw := range doc.Lines[selected.Header+1 : selected.End] {
			key, value, ok := modini.AssignmentParts(raw)
			if ok && isOverrideMatchKey(key) && !strings.EqualFold(key, "allow_duplicate_hash") {
				override.matches = append(override.matches, key+" = "+value)
			}
		}
	}
	return override
}

func hasMasterSwapRef(text string) bool {
	return masterSwapRefRE.MatchString(text)
}

func isFileDisabledIniName(fileName string) bool {
	lower := strings.ToLower(fileName)
	return strings.HasPrefix(lower, "disabled") && strings.HasSuffix(lower, ".ini")
}

func isBackupIniName(fileName string) bool {
	return strings.HasPrefix(strings.ToLower(fileName), "disabled_backup_")
}

func isHelperIniName(fileName string) bool {
	lower := strings.ToLower(fileName)
	return isSupportININame(lower) || strings.Contains(lower, "orfix")
}

func isMasterIniPath(iniPath string) bool {
	base := strings.ToLower(filepath.Base(iniPath))
	return strings.HasPrefix(base, "master") && strings.HasSuffix(base, ".ini")
}
