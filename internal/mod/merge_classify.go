package mod

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/modini"
)

type MergePackClassification struct {
	Path           string   `json:"path"`
	Name           string   `json:"name"`
	Family         string   `json:"family"`
	Dialect        string   `json:"dialect"`
	PrimaryIniPath *string  `json:"primaryIniPath"`
	Hashes         []string `json:"hashes"`
	ObjectGuid     *string  `json:"objectGuid"`
	AllowsClassic  bool     `json:"allowsClassic"`
	Warnings       []string `json:"warnings"`
}

type ClassifyMergePacksResult struct {
	Packs       []MergePackClassification `json:"packs"`
	HashOverlap bool                      `json:"hashOverlap"`
	Warnings    []string                  `json:"warnings"`
}

var (
	objectGUIDRE  = regexp.MustCompile(`(?i)^global\s+\$object_guid$`)
	persistVarRE  = regexp.MustCompile(`(?i)^(?:global\s+persist|persist\s+global)\s+\$`)
	numberedResRE = regexp.MustCompile(`\.\d+$`)
)

func (m *Mod) ClassifyMergePacks(
	ctx context.Context,
	modPaths []string,
) (ClassifyMergePacksResult, error) {
	result := ClassifyMergePacksResult{Packs: []MergePackClassification{}, HashOverlap: true, Warnings: []string{}}
	if len(modPaths) == 0 {
		return result, errorsNewInvalidMergePacks()
	}
	for _, path := range modPaths {
		if !filepath.IsAbs(path) {
			return result, errorsNewInvalidMergePacks()
		}
		if _, err := m.ownedPath(ctx, path); err != nil {
			return result, err
		}
		classification, err := classifyMergePack(ctx, path)
		if err != nil {
			return result, err
		}
		result.Packs = append(result.Packs, classification)
	}
	comparable := []MergePackClassification{}
	warningSet := map[string]struct{}{}
	for _, pack := range result.Packs {
		for _, warning := range pack.Warnings {
			if _, exists := warningSet[warning]; !exists {
				warningSet[warning] = struct{}{}
				result.Warnings = append(result.Warnings, warning)
			}
		}
		if pack.Family != "support" && len(pack.Hashes) > 0 {
			comparable = append(comparable, pack)
		}
	}
	if len(comparable) >= 2 {
		for _, pack := range comparable[1:] {
			if !mergePacksOverlap(comparable[0], pack) {
				result.HashOverlap = false
				if _, exists := warningSet["hash_mismatch"]; !exists {
					warningSet["hash_mismatch"] = struct{}{}
					result.Warnings = append(result.Warnings, "hash_mismatch")
				}
				break
			}
		}
	}
	return result, nil
}

func classifyMergePack(ctx context.Context, modPath string) (MergePackClassification, error) {
	result := MergePackClassification{
		Path: modPath, Name: stripDisabled(filepath.Base(modPath)), Family: "support",
		Dialect: "unknown", Hashes: []string{}, Warnings: []string{},
	}
	inis, err := collectEnabledINIs(modPath)
	if err != nil {
		return result, err
	}
	if len(inis) == 0 {
		result.Warnings = []string{"no_enabled_ini"}
		return result, nil
	}
	var path, text string
	var best, overrideINIs int
	var masterSwap bool
	for _, candidate := range inis {
		raw, readErr := modini.Read(ctx, candidate)
		if readErr != nil {
			return result, readErr
		}
		source := string(raw)
		if score := modini.PrimaryScore(candidate, source); path == "" || score > best {
			path, text, best = candidate, source, score
		}
		masterSwap = masterSwap || hasMasterSwapRef(source)

		// A second override INI would remain active for every classic slot.
		if overrideINIs < 2 {
			for _, line := range modini.Entries(source) {
				if line.Kind == modini.Header && strings.EqualFold(modini.SectionPrefix(line.Name), "TextureOverride") {
					overrideINIs++
					break
				}
			}
		}
	}

	result.PrimaryIniPath = &path
	result.Dialect = detectMergeDialect(text)
	var namespace string
	var resource, numbered, commandList, key, override, control bool
	preamble := true
	persist := 0
	for _, line := range modini.Entries(text) {
		if line.Kind == modini.Header {
			preamble = false
			switch strings.ToLower(modini.SectionPrefix(line.Name)) {
			case "resource":
				resource = true
				numbered = numbered || numberedResRE.MatchString(line.Name)
			case "commandlist":
				commandList = true
			case "key":
				key = true
			case "textureoverride":
				override = true
			}
			continue
		}
		switch {
		case preamble && strings.EqualFold(line.Key, "namespace"):
			namespace = modini.WithoutInlineComment(line.Value)
		case strings.EqualFold(line.Key, "hash") && mergeHashRE.MatchString(line.Value):
			result.Hashes = append(result.Hashes, strings.ToLower(line.Value))
		case result.ObjectGuid == nil && line.Value != "" && objectGUIDRE.MatchString(line.Key):
			if fields := strings.Fields(line.Value); len(fields) > 0 {
				result.ObjectGuid = &fields[0]
			}
		case persistVarRE.MatchString(line.Text):
			persist++
		default:
			if !control {
				word, _ := modini.Control(line.Text)
				control = word != modini.ControlNone
			}
		}
	}
	result.Hashes = lo.Uniq(result.Hashes)
	base := strings.ToLower(filepath.Base(path))
	switch {
	case masterSwap || isMasterIniPath(path) || !resource && strings.HasSuffix(strings.ToLower(namespace), `\master`):
		result.Family = "namespace_merge"
	case len(modini.MergedPaths(text)) > 0 || base == "merged.ini" || numbered && commandList && strings.Contains(strings.ToLower(text), "$swapvar"):
		result.Family = "classic_merge"
	case !override && isSupportINIText(text, base):
		result.Family = "support"
	case key || persist >= 2:
		result.Family = "in_mod_toggle"
	default:
		result.Family = "ordinary"
	}
	result.Warnings = mergeWarnings(result.Family, result.Dialect, namespace != "")
	result.AllowsClassic = result.Family == "ordinary" && result.Dialect != "wwmi" &&
		result.Dialect != "efmi" && result.Dialect != "unknown" && !control && overrideINIs <= 1
	return result, nil
}

func collectEnabledINIs(root string) ([]string, error) {
	result := []string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.Type().IsRegular() || !strings.EqualFold(filepath.Ext(entry.Name()), ".ini") {
			return nil
		}
		name := strings.ToLower(entry.Name())
		if (strings.HasPrefix(name, "disabled") && strings.HasSuffix(name, ".ini")) ||
			strings.HasPrefix(name, "disabled_backup_") || isSupportININame(name) {
			return nil
		}
		relative, _ := filepath.Rel(root, filepath.Dir(path))
		for _, segment := range strings.FieldsFunc(filepath.ToSlash(relative), func(r rune) bool { return r == '/' }) {
			if isDisabled(segment) {
				return nil
			}
		}
		result = append(result, path)
		return nil
	})
	sort.Strings(result)
	return result, err
}

func detectMergeDialect(text string) string {
	switch {
	case regexAny(text, `(?i);\s*WWMI`, `(?i)\$\\WWMIv1\\`, `(?i)\[TextureOverrideComponent\d`):
		return "wwmi"
	case regexAny(text, `(?i);\s*EFMI`, `(?i)\$\\EFMIv1\\`, `(?i)\[TextureOverride_Component\d`):
		return "efmi"
	case regexAny(text, `(?i)\$\\SRMI\\`, `(?i)Resource\\SRMI\\`, `(?i)HeadBlend|HairBlend`):
		return "srmi"
	case regexAny(text, `(?i)\$\\ZZMI\\`, `(?i)Resource\\ZZMI\\`):
		return "zzmi"
	case regexAny(text, `(?i)TextureOverride\w+Position`, `(?i)VertexLimitRaise`):
		return "gimi"
	default:
		return "unknown"
	}
}

func mergeWarnings(family, dialect string, namespaced bool) []string {
	result := []string{}
	if family == "in_mod_toggle" {
		result = append(result, "in_mod_toggle")
	}
	if family == "support" {
		result = append(result, "support")
	}
	if dialect == "wwmi" || dialect == "efmi" {
		result = append(result, "namespace_only_dialect")
	}
	if dialect == "unknown" {
		result = append(result, "unknown_dialect")
	}
	if namespaced && family == "in_mod_toggle" {
		result = append(result, "namespaced_toggle")
	}
	return result
}

func mergePacksOverlap(left, right MergePackClassification) bool {
	if left.ObjectGuid != nil && right.ObjectGuid != nil {
		return *left.ObjectGuid == *right.ObjectGuid
	}
	set := map[string]struct{}{}
	for _, hash := range right.Hashes {
		set[hash] = struct{}{}
	}
	for _, hash := range left.Hashes {
		if _, ok := set[hash]; ok {
			return true
		}
	}
	return false
}

func isSupportININame(name string) bool {
	switch strings.ToLower(name) {
	case "crossibclassifier.ini", "ibskip.ini", "draw_image.ini", "cutoutmask.ini",
		"menu.ini", "help.ini", "selectionmenu.ini", "qh.ini":
		return true
	}
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "preset") && strings.HasSuffix(lower, ".ini")
}

func isSupportINIText(text, basename string) bool {
	if isSupportININame(basename) {
		return true
	}
	return regexAny(text,
		`(?i)CommandList\\global\\ORFix`, `(?i)CommandList\\TexFx`,
		`(?i)Resource\\ZZMI\\`, `(?i)Resource\\SRMI\\`, `(?i)Resource\\WWMIv1\\`,
		`(?i)Resource\\EFMIv1\\`, `(?i)ShaderFixes\\help`)
}

var mergePatterns sync.Map

func regexAny(text string, expressions ...string) bool {
	for _, expression := range expressions {
		compiled, ok := mergePatterns.Load(expression)
		if !ok {
			compiled, _ = mergePatterns.LoadOrStore(expression, regexp.MustCompile(expression))
		}
		if compiled.(*regexp.Regexp).MatchString(text) {
			return true
		}
	}
	return false
}

func errorsNewInvalidMergePacks() error {
	return &mergeValidationError{message: "Invalid merge pack payload"}
}

type mergeValidationError struct{ message string }

func (e *mergeValidationError) Error() string { return e.message }
