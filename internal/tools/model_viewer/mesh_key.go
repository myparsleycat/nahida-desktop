package modelviewer

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

var modelViewerMeshFamilyRE = regexp.MustCompile(
	`(?i)(head|body|dress|hair|face|weapon|cloth|skirt|shoe|arm|leg|hand|foot)(?:[a-z0-9]+)?$`,
)

var modelViewerMeshFamilies = []string{
	"head", "body", "dress", "hair", "face", "weapon", "cloth", "skirt", "shoe", "arm", "leg", "hand", "foot",
}

func modelViewerTrimResourcePrefix(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(strings.ToLower(value), "ref ") {
		value = strings.TrimSpace(value[4:])
	}
	if strings.HasPrefix(strings.ToLower(value), "resource") {
		value = value[len("resource"):]
		if space := strings.LastIndexAny(value, " \t"); space >= 0 &&
			strings.EqualFold(value[space+1:], "unless_null") {
			value = strings.TrimSpace(value[:space])
		}
	}
	return value
}

// modelViewerNumericSuffixDot returns the index of the dot that starts a trailing ".<digits>", or -1.
func modelViewerNumericSuffixDot(value string) int {
	start := len(value)
	for start > 0 && value[start-1] >= '0' && value[start-1] <= '9' {
		start--
	}
	if start == len(value) || start == 0 || value[start-1] != '.' {
		return -1
	}
	return start - 1
}

func modelViewerNumericSuffix(value string) (int, bool) {
	dot := modelViewerNumericSuffixDot(value)
	if dot < 0 {
		return 0, false
	}
	parsed, err := strconv.Atoi(value[dot+1:])
	return parsed, err == nil
}

func trimModelViewerNumericSuffix(value string) string {
	if dot := modelViewerNumericSuffixDot(value); dot >= 0 {
		return value[:dot]
	}
	return value
}

// trimModelViewerMeshFamily cuts what follows a mesh family word that ends the key in letters and digits, as
// modelViewerMeshFamilyRE replaced with its group does. Keys outside ASCII go through the expression, whose
// case folding also matches some non-ASCII letters.
func trimModelViewerMeshFamily(value string) string {
	tail := len(value)
	for i := len(value) - 1; i >= 0; i-- {
		c := value[i]
		if c >= utf8.RuneSelf {
			return modelViewerMeshFamilyRE.ReplaceAllString(value, "$1")
		}
		if tail == i+1 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			tail = i
		}
	}
	for start := tail; start < len(value); start++ {
		for _, family := range modelViewerMeshFamilies {
			if len(value)-start >= len(family) && strings.EqualFold(value[start:start+len(family)], family) {
				return value[:start+len(family)]
			}
		}
	}
	return value
}

func modelViewerCanonicalMeshKey(value string) string {
	suffix, hasSuffix := modelViewerNumericSuffix(value)
	value = trimModelViewerNumericSuffix(value)
	value = modelViewerTrimResourcePrefix(value)
	lower := strings.ToLower(value)
	if strings.HasSuffix(lower, "indexbuffer") {
		value = value[:len(value)-len("indexbuffer")]
	} else if strings.HasSuffix(lower, "ib") {
		value = value[:len(value)-2]
	}
	value = trimModelViewerMeshFamily(value)
	if hasSuffix {
		value += "." + strconv.Itoa(suffix)
	}
	return value
}

func modelViewerKeyMatches(groupKey, ibKey string, strict bool) bool {
	a, b := modelViewerNormalizeKey(
		modelViewerCanonicalMeshKey(groupKey),
	), modelViewerNormalizeKey(
		modelViewerCanonicalMeshKey(ibKey),
	)
	if a == b {
		return true
	}
	groupSuffix, groupHas := modelViewerNumericSuffix(groupKey)
	ibSuffix, ibHas := modelViewerNumericSuffix(ibKey)
	if groupHas || ibHas {
		if strict && (!groupHas || !ibHas || groupSuffix != ibSuffix) || groupHas && ibHas && groupSuffix != ibSuffix {
			return false
		}
		groupBase := modelViewerNormalizeKey(
			trimModelViewerNumericSuffix(modelViewerCanonicalMeshKey(groupKey)),
		)
		ibBase := modelViewerNormalizeKey(
			trimModelViewerNumericSuffix(modelViewerCanonicalMeshKey(ibKey)),
		)
		if strict {
			return groupBase == ibBase
		}
		return groupBase == ibBase || strings.Contains(groupBase, ibBase) || strings.Contains(ibBase, groupBase)
	}
	if strict {
		return false
	}
	return strings.Contains(a, b) || strings.Contains(b, a)
}

func modelViewerBestKeyForIB(stem, resourceName string, keys []string) string {
	normalizedStem := modelViewerNormalizeKey(modelViewerCanonicalMeshKey(stem))
	normalizedName := modelViewerNormalizeKey(modelViewerCanonicalMeshKey(resourceName))
	sorted := append([]string(nil), keys...)
	sort.Slice(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })
	suffix, hasSuffix := modelViewerNumericSuffix(resourceName)
	if !hasSuffix {
		suffix, hasSuffix = modelViewerNumericSuffix(stem)
	}
	var sameSuffix []string
	if hasSuffix {
		for _, key := range sorted {
			if value, ok := modelViewerNumericSuffix(key); ok && value == suffix {
				sameSuffix = append(sameSuffix, key)
			}
		}
	}
	for _, pool := range [][]string{sameSuffix, sorted} {
		for _, key := range pool {
			normalized := modelViewerNormalizeKey(modelViewerCanonicalMeshKey(key))
			if normalized == normalizedName || normalized == normalizedStem {
				return key
			}
		}
	}
	if len(sameSuffix) == 1 {
		return sameSuffix[0]
	}
	baseMatches := func(key string) bool {
		key = strings.TrimRight(modelViewerNormalizeKey(modelViewerCanonicalMeshKey(key)), "0123456789")
		stemBase := strings.TrimRight(normalizedStem, "0123456789")
		nameBase := strings.TrimRight(normalizedName, "0123456789")
		return strings.Contains(stemBase, key) || strings.Contains(nameBase, key) || strings.Contains(key, stemBase) ||
			strings.Contains(key, nameBase)
	}
	for _, pool := range [][]string{sameSuffix, sorted} {
		for _, key := range pool {
			if baseMatches(key) {
				return key
			}
		}
	}
	return stem
}
