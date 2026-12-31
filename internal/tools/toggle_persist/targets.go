package togglepersist

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/platform"
)

type declarationKind uint8

const (
	notDeclared declarationKind = iota
	globalOnly
	globalPersist
	persistGlobal
	misspelledPersist
)

var globalDeclarationRE = regexp.MustCompile(
	`(?i)^(?:(persist)\s+global|global(?:\s+(persist?))?)\s+\$([^\s=\\]+)$`,
)

func globalDeclaration(line modini.Line) (string, declarationKind) {
	match := globalDeclarationRE.FindStringSubmatch(line.KeyOrCommand())
	switch {
	case match == nil:
		return "", notDeclared
	case match[1] != "":
		return match[3], persistGlobal
	case match[2] == "":
		return match[3], globalOnly
	case strings.EqualFold(match[2], "persis"):
		return match[3], misspelledPersist
	default:
		return match[3], globalPersist
	}
}

func constantEntries(doc *modini.Document) iter.Seq2[int, modini.Line] {
	return func(yield func(int, modini.Line) bool) {
		for section := range doc.Sections() {
			if !strings.EqualFold(section.Name, "Constants") {
				continue
			}
			for index := section.Header + 1; index < section.End; index++ {
				if line := modini.ParseLine(doc.Lines[index]); line.Text != "" && !yield(index, line) {
					return
				}
			}
		}
	}
}

type persistTarget struct {
	iniPath     string
	varName     string
	value       string
	key         string
	alias       string
	importer    string
	info        os.FileInfo
	fingerprint string
	persistent  bool
	timeDriven  bool
}

func (target persistTarget) sameRevision(other *persistTarget) bool {
	return sameFileRevision(target.info, other.info) &&
		target.fingerprint == other.fingerprint
}

// Sections 3DMigoto runs on its own every frame or draw call, as opposed to
// [Key*] sections that only run on user input.
var frameSectionPrefixes = []string{
	"present",
	"textureoverride",
	"shaderoverride",
	"shaderregex",
	"clearrendertargetview",
	"cleardepthstencilview",
	"clearunorderedaccessview",
}

var commandTokenRE = regexp.MustCompile(`[$\w\\.]+`)

type commandAssignment struct {
	variable string
	inputs   []string
}

type commandRun struct {
	target     string
	conditions []string
}

type commandSection struct {
	perFrame bool
	assigns  []commandAssignment
	runs     []commandRun
}

var callableSectionPrefixes = []string{"commandlist", "customshader"}

// commandGraph holds the command lists of every INI an importer loads, because
// a mod split over several files assigns and runs across them.
type commandGraph map[string]*commandSection

type persistTargetIndex map[string][]persistTarget

// Index declarations rather than interpreting namespaces as filesystem paths.
// 3DMigoto loads nothing below a DISABLED name, so a disabled copy neither owns
// a persisted value nor makes the enabled copy of its namespace ambiguous.
func indexPersistTargets(ctx context.Context, importerFolder string, selected ...string) (persistTargetIndex, error) {
	root, err := filepath.Abs(importerFolder)
	if err != nil {
		return nil, fmt.Errorf("resolve persist importer %q: %w", importerFolder, err)
	}
	index := persistTargetIndex{}
	pathAliases := persistTargetIndex{}
	graph := commandGraph{}
	incomplete := false
	readError := func(path string, err error) error {
		if ctx.Err() != nil || len(selected) == 0 || slices.ContainsFunc(selected, func(root string) bool {
			return platform.SameOrChildPath(root, path) || platform.SameOrChildPath(path, root)
		}) {
			return err
		}
		incomplete = true
		return nil
	}
	visit := func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return readError(path, walkErr)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(entry.Name(), ".") ||
				strings.HasPrefix(strings.ToLower(entry.Name()), "disabled")) {
				return fs.SkipDir
			}
			return nil
		}
		lowerName := strings.ToLower(entry.Name())
		if !entry.Type().IsRegular() || filepath.Ext(lowerName) != ".ini" ||
			strings.HasPrefix(lowerName, "disabled") || lowerName == "d3dx_user.ini" {
			return nil
		}
		content, info, err := readPersistINIContext(ctx, path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return readError(path, err)
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		namespace := strings.ReplaceAll(relative, string(os.PathSeparator), `\`)
		if strings.EqualFold(relative, "d3dx.ini") {
			namespace = ""
		}
		pathNamespace := namespace
		doc := modini.Parse(content)
		targets, namespace := parsePersistTargets(doc, namespace)
		graph.add(doc, namespace)
		fingerprint := ""
		if len(targets) > 0 {
			fingerprint = fingerprintTogglePersistINI(doc)
		}
		for _, target := range targets {
			target.iniPath = path
			target.importer = root
			target.info = info
			target.fingerprint = fingerprint
			pathKey := strings.ToLower("$" + target.varName)
			if pathNamespace != "" {
				pathKey = strings.ToLower(`$\` + pathNamespace + `\` + target.varName)
			}
			if pathKey != target.key {
				target.alias = pathKey
				alias := target
				alias.key, alias.alias = target.alias, target.key
				pathAliases[target.key] = append(pathAliases[target.key], alias)
			}
			index[target.key] = append(index[target.key], target)
		}
		return nil
	}
	if err := filepath.WalkDir(root, visit); err != nil {
		return nil, fmt.Errorf("index persist declarations in %q: %w", root, err)
	}

	// XXMI may link its Mods directory to the user's external mod collection.
	// Windows junctions have ModeIrregular rather than ModeSymlink. Directory
	// reparse points already visited by the initial walk must not be indexed twice.
	// Follow only this explicit root; nested links and linked INI files are not
	// traversed, so a namespace cannot redirect writes through an arbitrary link.
	mods := filepath.Join(root, "Mods")
	if info, err := os.Lstat(mods); err == nil && !info.IsDir() &&
		info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		if err := filepath.WalkDir(mods+string(os.PathSeparator), visit); err != nil {
			return nil, fmt.Errorf("index linked persist mods %q: %w", mods, err)
		}
	}

	driven := graph.timeDriven()
	for key := range driven {
		for i := range index[key] {
			index[key][i].timeDriven = true
		}
	}

	// XXMI can save values under the INI path even when the file declares a
	// namespace. Keep those aliases subject to the same ownership checks and
	// time-driven classification as the declared namespace.
	for key, targets := range pathAliases {
		_, timeDriven := driven[key]
		for _, target := range targets {
			target.timeDriven = timeDriven
			index[target.key] = append(index[target.key], target)
		}
	}
	// An unreadable INI can share a namespace. Keep only direct path keys
	// without any known collision, including collisions with explicit names.
	if incomplete {
		for key := range pathAliases {
			delete(index, key)
		}
	}
	return index, ctx.Err()
}

func parsePersistTargets(doc *modini.Document, namespace string) ([]persistTarget, string) {
	if declared, ok := doc.Namespace(); ok {
		namespace = modini.WithoutInlineComment(declared)
	}
	var targets []persistTarget
	for _, line := range constantEntries(doc) {
		name, kind := globalDeclaration(line)
		if kind == notDeclared || kind == misspelledPersist {
			continue
		}
		key := "$" + name
		if namespace != "" {
			key = `$\` + namespace + `\` + name
		}
		targets = append(targets, persistTarget{
			key: strings.ToLower(key), varName: name, value: line.Value, persistent: kind != globalOnly,
		})
	}
	return targets, namespace
}

// add records the command lists of one INI under the names other files use to
// reach them: 3DMigoto exposes `$var` and `[CommandListName]` of a namespaced
// file as `$\namespace\var` and `CommandList\namespace\Name`.
func (graph commandGraph) add(doc *modini.Document, namespace string) {
	namespace = strings.ToLower(namespace)
	variable := func(token string) string {
		unqualified := strings.HasPrefix(token, "$") && !strings.HasPrefix(token, `$\`)
		if namespace == "" || !unqualified {
			return token
		}
		return `$\` + namespace + `\` + token[1:]
	}
	callable := func(name string) (string, bool) {
		for _, prefix := range callableSectionPrefixes {
			if rest, ok := strings.CutPrefix(name, prefix); ok {
				if namespace == "" || strings.HasPrefix(rest, `\`) {
					return name, true
				}
				return prefix + `\` + namespace + `\` + rest, true
			}
		}
		return name, false
	}
	tokens := func(text string) []string {
		found := commandTokenRE.FindAllString(text, -1)
		for i, token := range found {
			found[i] = variable(token)
		}
		return found
	}

	for span := range doc.Sections() {
		name := strings.ToLower(span.Name)
		key, shared := callable(name)
		if !shared {
			key = namespace + "|" + name
		}
		section := graph[key]
		if section == nil {
			section = &commandSection{}
			graph[key] = section
		}
		section.perFrame = section.perFrame || slices.ContainsFunc(frameSectionPrefixes, func(prefix string) bool {
			return strings.HasPrefix(name, prefix)
		})

		var conditions [][]string
		for _, raw := range doc.Lines[span.Header+1 : span.End] {
			trimmed := strings.ToLower(modini.StatementText(raw))
			if trimmed == "" {
				continue
			}
			for _, modifier := range []string{"pre ", "post "} {
				trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, modifier))
			}

			switch word, condition := modini.Control(trimmed); word {
			case modini.ControlIf:
				conditions = append(conditions, tokens(condition))
			case modini.ControlElif:
				// A later branch also depends on every earlier condition being false.
				if last := len(conditions) - 1; last >= 0 {
					conditions[last] = append(conditions[last], tokens(condition)...)
				}
			case modini.ControlEndif:
				if last := len(conditions) - 1; last >= 0 {
					conditions = conditions[:last]
				}
			default:
				key, value, found := modini.AssignmentParts(trimmed)
				if !found {
					continue
				}
				key = strings.TrimSpace(strings.TrimPrefix(key, "local "))
				enclosing := slices.Concat(conditions...)
				if key == "run" {
					target, _ := callable(value)
					section.runs = append(section.runs, commandRun{target: target, conditions: enclosing})
				} else if strings.HasPrefix(key, "$") {
					section.assigns = append(section.assigns, commandAssignment{
						variable: variable(key), inputs: append(tokens(value), enclosing...),
					})
				}
			}
		}
	}
}

// A variable is time driven when a frame section, or a command list it runs,
// assigns it a value that depends on the `time` builtin, either in the
// expression or in an enclosing condition, directly or through other variables.
// A condition around `run` encloses everything the command list assigns.
//
// Being assigned from a frame section is not enough: GUI mods handle cursor
// clicks, sliders and presets in [Present]. Time dependence is not sufficient
// either, because a slider that eases toward the value the user picked depends
// on time too, so this only marks candidates and the learner holds them back
// until they stop changing.
func (graph commandGraph) timeDriven() map[string]struct{} {
	var queue []string
	for name, section := range graph {
		if section.perFrame {
			queue = append(queue, name)
		}
	}
	reached := map[string]*commandSection{}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		section := graph[name]
		if _, seen := reached[name]; seen || section == nil {
			continue
		}
		reached[name] = section
		for _, run := range section.runs {
			queue = append(queue, run.target)
		}
	}

	driven := map[string]struct{}{}
	gated := map[string]struct{}{}
	dependent := func(inputs []string) bool {
		return slices.ContainsFunc(inputs, func(input string) bool {
			_, found := driven[input]
			return found || input == "time"
		})
	}
	for changed := true; changed; {
		changed = false
		for name, section := range reached {
			_, sectionGated := gated[name]
			for _, assign := range section.assigns {
				if _, done := driven[assign.variable]; !done && (sectionGated || dependent(assign.inputs)) {
					driven[assign.variable] = struct{}{}
					changed = true
				}
			}
			for _, run := range section.runs {
				if _, done := gated[run.target]; !done && (sectionGated || dependent(run.conditions)) {
					gated[run.target] = struct{}{}
					changed = true
				}
			}
		}
	}
	return driven
}

func (index persistTargetIndex) resolve(key string) (*persistTarget, error) {
	targets := index[strings.ToLower(key)]
	if len(targets) > 1 {
		paths := make([]string, len(targets))
		for i, target := range targets {
			paths[i] = target.iniPath
		}
		return nil, fmt.Errorf("ambiguous persist variable %s declared in %s", key, strings.Join(paths, ", "))
	}
	if len(targets) == 0 || !targets[0].persistent {
		return nil, nil
	}
	return &targets[0], nil
}

// Only an unambiguous alias can override the declaration. A path key can
// still identify a single mod when several copies share its namespace.
func (index persistTargetIndex) lastKey(target *persistTarget, saved map[string]savedAssignment) string {
	if target.alias != "" && len(index[target.alias]) == 1 &&
		saved[target.alias].Position > saved[target.key].Position {
		return target.alias
	}
	return target.key
}

type persistAssignment struct {
	target  *persistTarget
	saved   savedAssignment
	changed bool
}

func (e *persistEngine) assignments(
	index persistTargetIndex,
	saved parsedD3dx,
	previous map[string]savedAssignment,
) map[string][]persistAssignment {
	files := make(map[string][]persistAssignment)
	for i, key := range saved.order {
		current := saved.values[key]
		if current.Position != i+1 {
			continue
		}
		target, err := index.resolve(key)
		if err != nil {
			e.logError("Skipped persist update: "+err.Error(), err)
			continue
		}
		if target == nil || index.lastKey(target, saved.values) != key {
			continue
		}

		// A save of a different variable must not make this one newer than a manual edit.
		old, ok := previous[index.lastKey(target, previous)]
		changed := !ok || old.Value != current.Value
		if !changed {
			current.ChangedAt = old.ChangedAt
			saved.values[key] = current
		}
		files[target.iniPath] = append(files[target.iniPath], persistAssignment{target, current, changed})
	}
	return files
}

func readPersistINI(path string) ([]byte, os.FileInfo, error) {
	return readPersistINIContext(context.Background(), path)
}

func readPersistINIContext(ctx context.Context, path string) ([]byte, os.FileInfo, error) {
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return nil, nil, err
	}
	defer release()

	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	// File.Stat captures Windows file identity from the open handle. os.Stat
	// defers that lookup until SameFile, when the path may belong to another mod.
	info, statErr := file.Stat()
	content, readErr := io.ReadAll(file)
	if err := errors.Join(statErr, readErr, file.Close()); err != nil {
		return nil, nil, fmt.Errorf("read persist ini %q: %w", path, err)
	}
	return content, info, nil
}
