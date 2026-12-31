package ui

import (
	"context"
	"fmt"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/kit"
	"github.com/samber/lo"

	"nahida.live/desktop/internal/tools"
	facehash "nahida.live/desktop/internal/tools/face_hash"
	"nahida.live/desktop/internal/tools/mipmaps"
	stfixlink "nahida.live/desktop/internal/tools/stfix_link"
)

const (
	faceHashPrefix  = "page.tools.face_hash."
	mipmapsPrefix   = "page.tools.mipmaps."
	stfixLinkPrefix = "page.tools.stfix_link."
)

// faceHashTool adds the face hashes a mod lacks.
type faceHashTool struct {
	inspection facehash.Inspection
	selected   map[string]bool
}

func (*faceHashTool) name() string    { return "face_hash" }
func (*faceHashTool) dirty() bool     { return false }
func (*faceHashTool) runtime() string { return "" }
func (f *faceHashTool) empty() bool   { return f.inspection.Faces == 0 }

func (f *faceHashTool) inspect(ctx context.Context, t *tools.Tools, modPath string) (func(), error) {
	inspection, err := t.FaceHashInspect(ctx, modPath)
	return func() { f.show(inspection) }, err
}

func (f *faceHashTool) show(inspection facehash.Inspection) {
	f.inspection, f.selected = inspection, map[string]bool{}
	for _, file := range inspection.Files {
		f.selected[file.Path] = len(file.Missing) > 0
	}
}

func (f *faceHashTool) body(s *Shell, d *gimiDraft) *fairy.El {
	if len(f.inspection.Files) == 0 {
		return fairy.Text(T(faceHashPrefix + "complete")).FontSize(14).Wrap()
	}
	list := fairy.Col().Gap(4).MaxH(360).ScrollY()
	for _, file := range sortedByName(f.inspection.Files, func(f facehash.File) string { return f.Path }, s.nameCompare()) {
		sections := lo.Map(file.Missing, func(m facehash.Missing, _ int) string { return m.Section })
		list.Child(gimiRow(f.selected[file.Path], d.busy, false, file.Path, strings.Join(sections, ", "),
			T(faceHashPrefix+"missing", "count", len(file.Missing)),
			func(on bool) { f.selected[file.Path] = on }, nil))
	}
	return list
}

func (f *faceHashTool) actions(s *Shell, d *gimiDraft) []*fairy.El {
	files := selectedPaths(f.selected)
	return []*fairy.El{kit.Button(T(faceHashPrefix+"add"), func() {
		s.runGimi(d, "apply", T(gimiPrefix+"applied"), func(ctx context.Context, t *tools.Tools) (func(), error) {
			inspection, err := t.FaceHashApply(ctx, d.modPath, files)
			return func() { f.show(inspection) }, err
		})
	}, kit.Loading(d.busy), kit.Disabled(d.loading || len(files) == 0))}
}

func selectedPaths(selected map[string]bool) []string {
	return lo.Keys(lo.PickBy(selected, func(_ string, on bool) bool { return on }))
}

// mipmapTool adds the smaller texture levels a mod lacks.
type mipmapTool struct {
	inspection  mipmaps.Inspection
	selected    map[string]bool
	done, total int
}

func (*mipmapTool) name() string    { return "mipmaps" }
func (*mipmapTool) dirty() bool     { return false }
func (*mipmapTool) runtime() string { return "" }
func (m *mipmapTool) empty() bool   { return len(m.inspection.Textures) == 0 }

func (m *mipmapTool) inspect(ctx context.Context, t *tools.Tools, modPath string) (func(), error) {
	inspection, err := t.MipmapsInspect(ctx, modPath)
	return func() { m.show(inspection) }, err
}

func (m *mipmapTool) show(inspection mipmaps.Inspection) {
	m.inspection, m.selected = inspection, map[string]bool{}
	for _, texture := range inspection.Textures {
		m.selected[texture.Path] = texture.State == mipmaps.StateMissing
	}
}

func (m *mipmapTool) body(s *Shell, d *gimiDraft) *fairy.El {
	list := fairy.Col().Gap(4).MaxH(360).ScrollY()
	byPath := func(t mipmaps.Texture) string { return t.Path }
	for _, texture := range sortedByName(m.inspection.Textures, byPath, s.nameCompare()) {
		list.Child(gimiRow(m.selected[texture.Path], d.busy || texture.State == mipmaps.StatePresent, false,
			texture.Path, fmt.Sprintf("%d×%d", texture.Width, texture.Height),
			T(mipmapsPrefix+"state."+string(texture.State)),
			func(on bool) { m.selected[texture.Path] = on }, nil))
	}
	if d.busy && m.total > 0 {
		label := T(mipmapsPrefix+"progress", "done", m.done, "total", m.total)
		return fairy.Col(list, fairy.Col(
			liquidHint(label), kit.Progress(float64(m.done)/float64(m.total), kit.Label(label)),
		).Gap(6)).Gap(12)
	}
	return list
}

func (m *mipmapTool) actions(s *Shell, d *gimiDraft) []*fairy.El {
	pick := func(state mipmaps.State) (files []string) {
		for _, texture := range m.inspection.Textures {
			if texture.State == state && m.selected[texture.Path] {
				files = append(files, texture.Path)
			}
		}
		return files
	}
	run := func(files []string, undo bool, done string) func() {
		return func() {
			m.done, m.total = 0, len(files)
			s.runGimi(d, "apply", done, func(ctx context.Context, t *tools.Tools) (func(), error) {
				inspection, err := t.MipmapsApply(ctx, d.modPath, files, undo, func(done, total int) {
					fairy.Go(func() { m.done, m.total = done, total })
				})
				return func() { m.show(inspection) }, err
			})
		}
	}
	missing, added := pick(mipmaps.StateMissing), pick(mipmaps.StateAdded)
	return []*fairy.El{
		kit.Button(T(mipmapsPrefix+"remove"), run(added, true, T(gimiPrefix+"restored")), kit.Ghost,
			kit.Disabled(d.busy || d.loading || len(added) == 0)),
		kit.Button(T(mipmapsPrefix+"add"), run(missing, false, T(gimiPrefix+"applied")), kit.Loading(d.busy),
			kit.Disabled(d.loading || len(missing) == 0)),
	}
}

// stfixLinkTool connects translucent parts to STFix.
type stfixLinkTool struct {
	inspection stfixlink.Inspection
	selected   map[string]bool
}

func (*stfixLinkTool) name() string      { return "stfix_link" }
func (*stfixLinkTool) dirty() bool       { return false }
func (l *stfixLinkTool) runtime() string { return l.inspection.Runtime.State }
func (l *stfixLinkTool) empty() bool     { return len(l.inspection.Files) == 0 }

func (l *stfixLinkTool) inspect(ctx context.Context, t *tools.Tools, modPath string) (func(), error) {
	inspection, err := t.STFixLinkInspect(ctx, modPath)
	return func() { l.show(inspection) }, err
}

func (l *stfixLinkTool) show(inspection stfixlink.Inspection) {
	l.inspection, l.selected = inspection, map[string]bool{}
	for _, file := range inspection.Files {
		l.selected[file.Path] = true
	}
}

func (l *stfixLinkTool) body(s *Shell, d *gimiDraft) *fairy.El {
	list := fairy.Col().Gap(4).MaxH(360).ScrollY()
	for _, file := range sortedByName(l.inspection.Files, func(f stfixlink.File) string { return f.Path }, s.nameCompare()) {
		state := "unlinked"
		switch {
		case file.Linked && file.Linkable:
			state = "outdated"
		case file.Linked:
			state = "linked"
		}
		list.Child(gimiRow(l.selected[file.Path], d.busy, false, file.Path, strings.Join(file.Parts, ", "),
			T(stfixLinkPrefix+"state."+state), func(on bool) { l.selected[file.Path] = on }, nil))
	}
	return fairy.Col(list, liquidHint(T(stfixLinkPrefix+"hint"))).Gap(12)
}

func (l *stfixLinkTool) actions(s *Shell, d *gimiDraft) []*fairy.El {
	pick := func(match func(stfixlink.File) bool) (files []string) {
		for _, file := range l.inspection.Files {
			if l.selected[file.Path] && match(file) {
				files = append(files, file.Path)
			}
		}
		return files
	}
	run := func(action stfixlink.Action, files []string) {
		s.runGimi(d, string(action), T(gimiPrefix+"applied"), func(ctx context.Context, t *tools.Tools) (func(), error) {
			inspection, err := t.STFixLinkApply(ctx, d.modPath, action, files)
			return func() { l.show(inspection) }, err
		})
	}
	button := func(action stfixlink.Action, files []string, onClick func(), options ...kit.Option) *fairy.El {
		return kit.Button(T(stfixLinkPrefix+string(action)), onClick,
			append(options, kit.Disabled(d.busy || d.loading || len(files) == 0))...)
	}
	all := pick(func(stfixlink.File) bool { return true })
	linked := pick(func(f stfixlink.File) bool { return f.Linked })
	linkable := pick(func(f stfixlink.File) bool { return f.Linkable })
	opaque := func() {
		description := T(stfixLinkPrefix + "opaque_confirm")
		if len(pick(func(f stfixlink.File) bool { return f.Glow })) > 0 {
			description += " " + T(stfixLinkPrefix+"opaque_glow")
		}
		s.Confirm(Confirmation{
			Title: T(stfixLinkPrefix + "opaque"), Description: description,
			ConfirmLabel: T(stfixLinkPrefix + "opaque"), Danger: true,
			OnResult: func(confirmed bool) {
				if confirmed {
					run(stfixlink.ActionOpaque, all)
				}
			},
		})
	}
	return []*fairy.El{
		button(stfixlink.ActionOpaque, all, opaque, kit.Ghost),
		button(stfixlink.ActionUnlink, linked, func() { run(stfixlink.ActionUnlink, linked) }, kit.Ghost),
		button(stfixlink.ActionLink, linkable, func() { run(stfixlink.ActionLink, linkable) }),
	}
}
