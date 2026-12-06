package ui

import (
	"context"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/mod/character"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/platform"
)

const viewerCharacterPrefix = "page.tools.model_viewer.dialog.character."

// viewerCharacter is the character whose data the viewer shows. Character is a concrete entry: for an entry with
// forms, auto is that entry and Character the form found for the mod.
type viewerCharacter struct {
	game string
	character.Character
	characterToon
	auto *character.Character
}

func (c *viewerCharacter) styleKey() string { return c.game + "/" + c.ID }

// selectionKey names the catalog entry the character was chosen as.
func (c *viewerCharacter) selectionKey() string {
	if c.auto != nil {
		return c.game + "/" + c.auto.ID
	}
	return c.styleKey()
}

type viewerCharacterSelection struct {
	saved   mod.ViewerCharacter
	request uint64
	loading bool
	failed  bool
	draft   *viewerCharacterDraft
}

type viewerCharacterDraft struct {
	game   string
	id     string
	busy   bool
	failed bool
}

func (v *ModelViewer) canLoadFolderCharacter() bool {
	return !v.closed && v.scene != nil &&
		v.wallpaper == nil && v.blender == nil && v.shell != nil && v.shell.deps.Mod != nil
}

func (v *ModelViewer) characterSelectionAvailable() bool {
	return v.tool == nil && v.canLoadFolderCharacter()
}

type viewerCharacterLoad struct {
	saved mod.ViewerCharacter
	next  *viewerCharacter
	err   error
}

// installCharacter applies the character resolved with the scene, so the first frame draws with its toon style.
func (v *ModelViewer) installCharacter(scene *viewerScene) {
	if v.wallpaper != nil {
		v.applyCharacter(scene.character.next)
		return
	}
	if scene.character == nil || !v.canLoadFolderCharacter() {
		v.loadCharacter()
		return
	}
	v.finishCharacter(*scene.character)
}

func (v *ModelViewer) loadCharacter() {
	if b := v.blender; b != nil {
		v.applyCharacter(v.catalogCharacter(b.importer, b.character))
		return
	}
	if !v.canLoadFolderCharacter() {
		return
	}
	selection := &v.characterSelection
	selection.request++
	selection.loading = true
	request, scene, ctx, post := selection.request, v.scene, v.ctx, v.poster()
	go func() {
		load := v.resolveCharacter(ctx, scene.transport.OpenedModPath)
		post(func() {
			if v.closed || v.scene != scene || selection.request != request {
				return
			}
			v.finishCharacter(*load)
		})
	}()
}

// resolveCharacter reads the mod's character off the UI thread. It returns nil when the viewer has no mod service.
func (v *ModelViewer) resolveCharacter(ctx context.Context, openedPath string) *viewerCharacterLoad {
	if w := v.wallpaper; w != nil {
		load := &viewerCharacterLoad{}
		if c := w.Character; c != nil {
			if w.AssetDir == "" || len(w.CharacterAssets) == 0 {
				load.next = v.catalogCharacter(c.Game, c.ID)
			} else if first := w.CharacterAssets[0].ID; first == c.ID {
				load.next = v.characterForm(c.Game, wallpaperCharacter(c.Game, first), nil)
			} else {
				entry := wallpaperCharacter(c.Game, c.ID)
				entry.Forms = make([]string, 0, len(w.CharacterAssets))
				for _, asset := range w.CharacterAssets {
					entry.Forms = append(entry.Forms, asset.ID)
				}
				load.next = v.characterForm(c.Game, wallpaperCharacter(c.Game, first), &entry)
			}
		}
		return load
	}
	if v.shell == nil || v.shell.deps.Mod == nil {
		return nil
	}
	saved, err := v.shell.deps.Mod.GetViewerCharacter(ctx, v.path, openedPath)
	load := &viewerCharacterLoad{saved: saved, err: err}
	assignment := saved.Override
	if assignment == nil && saved.Inherited != nil {
		assignment = &saved.Inherited.CharacterAssignment
	}
	if assignment != nil && ctx.Err() == nil {
		load.next = v.catalogCharacter(assignment.Game, assignment.ID)
	}
	return load
}

func wallpaperCharacter(game, id string) character.Character {
	if entry, ok := character.Lookup(game, id); ok {
		return entry
	}
	return character.Character{ID: id}
}

func (v *ModelViewer) finishCharacter(load viewerCharacterLoad) {
	selection := &v.characterSelection
	selection.saved, selection.loading = load.saved, false
	selection.failed = load.err != nil || !load.saved.DirectoryMatched
	if load.next != nil || load.err == nil {
		v.applyCharacter(load.next)
	}
}

// catalogCharacter resolves a catalog entry; an entry with forms resolves to its default form.
func (v *ModelViewer) catalogCharacter(game, id string) *viewerCharacter {
	entry, ok := character.Lookup(game, id)
	if !ok {
		return nil
	}
	if len(entry.Forms) == 0 {
		return v.characterForm(game, entry, nil)
	}
	form, ok := character.Lookup(game, entry.Forms[0])
	if !ok {
		return nil
	}
	return v.characterForm(game, form, &entry)
}

func (v *ModelViewer) characterForm(
	game string,
	entry character.Character,
	auto *character.Character,
) *viewerCharacter {
	toon, err := loadCharacterToon(game, entry.ID)
	if err != nil {
		_ = infra.ReportError(v.log, err, "ModelViewer.loadCharacter", infra.Diagnostic{
			Operation: "load-character-toon", Fields: map[string]any{"game": game, "character": entry.ID},
		})
	}
	return &viewerCharacter{game: game, Character: entry, characterToon: toon, auto: auto}
}

// applyCharacter shows another chosen character. An entry with forms chosen again keeps the form found before.
func (v *ModelViewer) applyCharacter(next *viewerCharacter) {
	if (v.character == nil) == (next == nil) && (next == nil || v.character.selectionKey() == next.selectionKey()) {
		return
	}
	v.resetCharacterForms()
	v.showCharacter(next)
}

// showCharacter replaces the character whose data the viewer shows, dropping the data of the one before.
func (v *ModelViewer) showCharacter(next *viewerCharacter) {
	v.flushToonDraft()
	v.stopMotion()
	v.cancelOriginal()
	if v.scene != nil {
		v.dropOriginal(v.scene)
	}
	v.downloads.reset()
	v.motionFailed, v.originalFailed = viewerCharacterKey{}, viewerCharacterKey{}
	v.expression = viewerExpression{}
	v.character = next
	v.revision++
}

func (v *ModelViewer) openCharacterSelection() {
	selection := &v.characterSelection
	if !v.characterSelectionAvailable() || selection.loading || selection.draft != nil {
		return
	}
	d := &viewerCharacterDraft{game: viewerToonProfiles[v.toonProfile()].importer}
	if c := v.character; c != nil {
		d.game, d.id = c.game, c.ID
		if c.auto != nil {
			d.id = c.auto.ID
		}
	}
	selection.draft = d
}

func (v *ModelViewer) characterSelectionDialog(cx *fairy.Cx) {
	selection := &v.characterSelection
	d := selection.draft
	if d == nil {
		return
	}
	const key = "model-viewer.character"
	close := func() {
		if !d.busy {
			selection.draft = nil
		}
	}
	current := T(viewerCharacterPrefix + "current_none")
	if c := v.character; c != nil {
		lang := catalog.Language()
		name := c.Name(lang)
		if c.auto != nil {
			name = T(viewerCharacterPrefix+"auto_form", "name", c.auto.Name(lang), "form", name)
		}
		switch {
		case selection.saved.Override != nil:
			current = T(viewerCharacterPrefix+"current_direct", "name", name)
		case selection.saved.Inherited != nil:
			folder := modname.DisplayName(selection.saved.Inherited.Folder)
			current = T(viewerCharacterPrefix+"current_inherited", "name", name, "folder", folder)
		default:
			current = T(viewerCharacterPrefix+"current", "name", name)
		}
	}
	disabled := d.busy || selection.loading || !selection.saved.DirectoryMatched
	body := fairy.Col(v.shell.characterFields(cx, key, &d.game, &d.id, disabled)...).Gap(16)
	if d.failed {
		body.Child(fairy.Text(T(viewerCharacterPrefix + "save_failed")).Color(kit.T().Destructive).Wrap())
	} else if selection.failed {
		body.Child(fairy.Text(T(viewerCharacterPrefix + "load_failed")).Color(kit.T().Destructive).Wrap())
	}
	var leading []*fairy.El
	if selection.saved.HasOverride {
		leading = append(leading, kit.Button(T(viewerCharacterPrefix+"clear"), func() { v.saveCharacterSelection(nil) },
			kit.Ghost, kit.Disabled(disabled)))
	}
	assignment := mod.CharacterAssignment{Game: d.game, ID: d.id}
	unchanged := selection.saved.Override != nil && *selection.saved.Override == assignment
	kit.ShowDialog(cx, kit.DialogProps{
		Title:          T(viewerCharacterPrefix + "title"),
		Description:    current,
		Body:           body,
		LeadingActions: leading,
		Actions: []*fairy.El{
			kit.Button(T("g.cancel"), close, kit.Ghost, kit.Disabled(d.busy)),
			kit.Button(T("g.save"), func() { v.saveCharacterSelection(&assignment) },
				kit.Loading(d.busy), kit.Disabled(disabled || d.id == "" || unchanged)),
		},
		OnClose: close,
		Key:     key,
	})
}

func (v *ModelViewer) saveCharacterSelection(assignment *mod.CharacterAssignment) {
	selection := &v.characterSelection
	d := selection.draft
	if !v.characterSelectionAvailable() || d == nil || d.busy || selection.loading ||
		!selection.saved.DirectoryMatched {
		return
	}
	d.busy, d.failed = true, false
	s, ctx, path, openedPath := v.shell, v.ctx, v.path, v.scene.transport.OpenedModPath
	s.background(func(context.Context) {
		err := s.deps.Mod.SetViewerCharacter(ctx, path, openedPath, assignment)
		fairy.Go(func() {
			if !v.closed && selection.draft == d {
				d.busy, d.failed = false, err != nil
				if err == nil {
					selection.draft = nil
				}
			}
			if err != nil {
				return
			}
			for viewer := range s.viewers {
				if viewer.canLoadFolderCharacter() &&
					platform.SamePathFold(viewer.scene.transport.OpenedModPath, openedPath) {
					viewer.loadCharacter()
				}
			}
		})
	})
}
