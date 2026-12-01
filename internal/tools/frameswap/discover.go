package frameswap

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/modmesh"
)

// File is an INI 3DMigoto loads from the mod.
type File struct {
	Path, Rel, Dir string
	Text           *Text
	Sections       []*Section
	Resources      map[string]*Resource
	Clocks         map[string]*Clock
	Groups         []*Group
	Refs           []*Reference
}

type Mod struct {
	Root  string
	Files []*File
	// Disabled holds the INIs 3DMigoto skips, read only for the files they
	// name, and Replaced the paths of those that only work in place of a
	// loaded INI. KeepAll is set when one of Disabled could not be read.
	Disabled []*File
	Replaced []string
	KeepAll  bool
}

// Load reads the INIs of the mod at root. Those in files or folders
// named DISABLED* below root, which 3DMigoto skips, go to Disabled, except
// the sources explicitly listed by a merged INI.
func Load(ctx context.Context, root string) (*Mod, error) {
	release, err := diskio.AcquireDir(ctx, root)
	if err != nil {
		return nil, err
	}
	defer release()

	mod := &Mod{Root: root}
	var unreadable []string
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".ini") || !entry.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		disabled := slices.ContainsFunc(strings.Split(rel, string(filepath.Separator)), func(name string) bool {
			return strings.HasPrefix(strings.ToLower(name), "disabled")
		})
		text, err := readINIText(path)
		if disabled && text == nil {
			unreadable = append(unreadable, path)
			return nil
		}
		if errors.Is(err, ErrUTF16) {
			return &fs.PathError{Op: "read", Path: path, Err: err}
		}
		if err != nil {
			return err
		}
		file := &File{Path: path, Rel: filepath.ToSlash(rel), Dir: filepath.Dir(path), Text: text}
		file.Sections = ParseSections(text)
		file.Resources = CollectResources(text, file.Sections)
		for _, r := range file.Resources {
			r.Path = resolveResourceFile(root, file.Dir, r.Filename)
		}
		if disabled {
			mod.Disabled = append(mod.Disabled, file)
		} else {
			mod.Files = append(mod.Files, file)
		}
		return nil
	})
	slices.SortFunc(mod.Files, func(a, b *File) int { return strings.Compare(a.Rel, b.Rel) })

	replaced := mergeSources(mod.Files)
	mod.Disabled = slices.DeleteFunc(mod.Disabled, func(file *File) bool {
		if replacesINI(replaced, file.Path) {
			mod.Replaced = append(mod.Replaced, file.Path)
			return true
		}
		return false
	})
	for _, path := range unreadable {
		if replacesINI(replaced, path) {
			mod.Replaced = append(mod.Replaced, path)
		} else {
			mod.KeepAll = true
		}
	}
	return mod, err
}

func readINIText(path string) (*Text, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseText(data)
}

// mergeSources lists the INIs named in the "; Merged Mod:" header comments
// that merge tools write, which they disable after merging.
func mergeSources(files []*File) []string {
	var out []string
	for _, file := range files {
		for _, line := range file.Text.Lines {
			list, ok := strings.CutPrefix(strings.TrimSpace(line), "; Merged Mod:")
			if !ok {
				continue
			}
			for _, name := range strings.Split(list, ",") {
				name = strings.TrimSpace(strings.ReplaceAll(name, `\`, "/"))
				if name != "" {
					out = append(out, filepath.Join(file.Dir, filepath.FromSlash(name)))
				}
			}
		}
	}
	return out
}

// replacesINI reports a disabled INI that names one of the replaced INIs
// once the DISABLED prefix of its file name is removed.
func replacesINI(replaced []string, path string) bool {
	name := filepath.Base(path)
	if !strings.HasPrefix(strings.ToLower(name), "disabled") {
		return false
	}
	enabled := filepath.Join(filepath.Dir(path), strings.TrimLeft(name[len("disabled"):], " _-"))
	return slices.ContainsFunc(replaced, func(other string) bool { return platform.SamePathFold(other, enabled) })
}

func resolveResourceFile(root, dir, filename string) string {
	filename = strings.Trim(strings.TrimSpace(filename), `"`)
	if filename == "" {
		return ""
	}
	abs := filepath.Join(dir, filepath.FromSlash(strings.ReplaceAll(filename, `\`, "/")))
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return ""
	}
	resolved, err := modmesh.ResolveResource(root, rel)
	if err != nil {
		return ""
	}
	return resolved
}

// Reference is a resource name read by an INI statement.
type Reference struct {
	File    *File
	Section *Section
	Line    int
	Token   Token
	Key     string
	// Group is the frame selection holding the statement, and slot the
	// differing token it is, if any.
	Group *Group
	Slot  *Slot
	// Opaque marks a statement depending on a clock outside a valid group,
	// or in a section whose if blocks do not balance.
	Opaque bool
}

func (r *Reference) Name() string { return ResourceKey(r.Token.Text) }

func CollectReferences(file *File) []*Reference {
	var refs []*Reference
	slotAt := make(map[[2]int]*Slot)
	for _, g := range file.Groups {
		if g.Reason != "" {
			continue
		}
		for _, s := range g.Slots {
			for _, b := range g.Branches {
				line := b.Lines[s.Position]
				slotAt[[2]int{line.Line, line.Tokens[s.Token].Start}] = s
			}
		}
	}
	groupAt := func(line int) *Group {
		for _, g := range file.Groups {
			if g.Reason == "" && line >= g.First && line <= g.Last {
				return g
			}
		}
		return nil
	}
	add := func(section *Section, line int, key string, opaque bool) {
		for _, tok := range Tokenize(file.Text.Lines[line]) {
			if !IsResourceToken(tok.Text) {
				continue
			}
			g := groupAt(line)
			refs = append(refs, &Reference{
				File: file, Section: section, Line: line, Token: tok, Key: key, Group: g,
				Slot: slotAt[[2]int{line, tok.Start}], Opaque: opaque && g == nil,
			})
		}
	}
	for _, section := range file.Sections {
		if IsResourceToken(section.Name) {
			continue
		}
		if section.Body == nil {
			for line := section.Header + 1; line < section.End; line++ {
				if text := StatementText(file.Text.Lines[line]); text != "" {
					add(section, line, (&Statement{Kind: StatementPlain, Text: text}).Key(), true)
				}
			}
			continue
		}
		var visit func(body []*Statement, clocky bool)
		visit = func(body []*Statement, clocky bool) {
			for _, s := range body {
				if s.Kind == StatementPlain {
					add(section, s.Line, s.Key(), clocky)
					continue
				}
				for _, b := range s.Branches {
					visit(b.Body, clocky || mentionsClock(b.Cond, file.Clocks))
				}
			}
		}
		visit(section.Body, false)
	}
	return refs
}

func CollectReferencesWithResourceNames(file *File) []*Reference {
	var refs []*Reference
	var section *Section
	next := 0
	for index, raw := range file.Text.Lines {
		if next < len(file.Sections) && index == file.Sections[next].Header {
			section = file.Sections[next]
			next++
			continue
		}
		line := StatementText(raw)
		if line == "" {
			continue
		}
		key, _, _ := strings.Cut(line, "=")
		key = strings.ToLower(strings.TrimSpace(key))
		if section != nil && IsResourceToken(section.Name) && key == "filename" {
			continue
		}
		for _, token := range tokenizeResourceNames(raw) {
			name := token.Text[strings.LastIndexByte(token.Text, '\\')+1:]
			if IsResourceToken(name) && (section == nil || !strings.EqualFold(section.Name, name)) {
				refs = append(refs, &Reference{File: file, Section: section, Line: index, Token: token, Key: key})
			}
		}
	}
	return refs
}
