package ui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod/character"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

const (
	// characterFormCovered is the share of the mod's drawn geometry a form's original model must cover for the form
	// to be chosen over the default one. Sunbringer's forms cover up to 0.3 of each other's original geometry.
	characterFormCovered = 0.4
	// characterFormCertain is the share at which no other form can cover more, so the rest are not loaded.
	characterFormCertain = 0.9
)

// viewerCharacterForms finds the form of a character chosen as an entry with forms. It belongs to the UI thread.
type viewerCharacterForms struct {
	scene *viewerScene
	// originals are the forms' original models loaded so far, by form ID.
	originals map[string]*modelviewer.CharacterOriginal
	// found holds the form found for each set of meshes scene draws, named by characterFormKey; shown is the set
	// whose form the viewer shows, once decided.
	found   map[string]string
	shown   string
	decided bool
	// cancel stops the detection running for the set detecting.
	cancel    context.CancelFunc
	detecting string
}

// characterFormPending reports whether the form of the character shown is still to be found, which the character's
// data waits for.
func (v *ModelViewer) characterFormPending() bool {
	f := &v.characterForms
	return v.character != nil && v.character.auto != nil && (f.cancel != nil || !f.decided)
}

func (v *ModelViewer) resetCharacterForms() {
	v.cancelCharacterForm()
	v.characterForms = viewerCharacterForms{}
}

func (v *ModelViewer) cancelCharacterForm() {
	f := &v.characterForms
	if f.cancel != nil {
		f.cancel()
		f.cancel, f.detecting = nil, ""
		v.revision++
	}
}

func characterFormMesh(mesh *viewerMesh) bool { return mesh.drawn() && mesh.info.IndexCount > 0 }

// characterFormKey names the meshes the scene draws, whose geometry decides the form.
func characterFormKey(scene *viewerScene) string {
	var key strings.Builder
	for _, mesh := range scene.meshes {
		if characterFormMesh(mesh) {
			key.WriteString(mesh.info.ID)
			key.WriteByte(0)
			key.WriteString(mesh.info.GeometryURL)
			key.WriteByte(0)
		}
	}
	return key.String()
}

// syncCharacterForm finds the form of a character chosen as an entry with forms whenever the meshes the scene draws
// change, and shows the form found. Call it on each build before syncOriginal and syncMotion, which wait for it.
func (v *ModelViewer) syncCharacterForm() {
	c, scene := v.character, v.scene
	if c == nil || c.auto == nil || scene == nil || v.tools == nil {
		v.cancelCharacterForm()
		return
	}
	f := &v.characterForms
	if f.scene != scene {
		v.cancelCharacterForm()
		f.scene, f.found, f.shown, f.decided = scene, map[string]string{}, "", false
	}
	key := characterFormKey(scene)
	if f.decided && key == f.shown {
		v.cancelCharacterForm()
		return
	}
	// Without drawn geometry there is nothing to judge, so the form shown stays and its data loads.
	if key == "" {
		v.cancelCharacterForm()
		f.shown, f.decided = key, true
		return
	}
	if key == f.detecting {
		return
	}
	if form, ok := f.found[key]; ok {
		v.cancelCharacterForm()
		f.shown, f.decided = key, true
		v.showCharacterForm(form)
		return
	}
	v.detectCharacterForm(key)
}

func (v *ModelViewer) detectCharacterForm(key string) {
	v.cancelCharacterForm()
	f, c, scene := &v.characterForms, v.character, v.scene
	var sources []viewerOriginalSource
	for _, mesh := range scene.meshes {
		if characterFormMesh(mesh) {
			sources = append(sources, newOriginalSource(mesh))
		}
	}
	originals := maps.Clone(f.originals)
	if originals == nil {
		originals = map[string]*modelviewer.CharacterOriginal{}
	}
	ctx, cancel := context.WithCancel(v.characterDataContext())
	f.cancel, f.detecting = cancel, key
	v.revision++

	post := v.poster()
	run := v.downloads.begin(downloadOriginal, post)
	post = v.previewJob(post)
	tools, read, game, auto := v.tools, v.read, c.game, c.auto
	go func() {
		form, err := findCharacterForm(ctx, tools, read, game, auto.Forms, originals, sources, run)
		post(func() {
			run.end()
			stale := ctx.Err() != nil
			cancel()
			if stale {
				return
			}
			defer v.prepareWallpaper()
			f.cancel, f.detecting = nil, ""
			f.originals = originals
			if infra.IsCancellationError(err) {
				form = auto.Forms[0]
			} else if err != nil {
				err = infra.ReportError(v.log, err, "ModelViewer.characterForm", infra.Diagnostic{
					Operation: "detect-character-form",
					Fields:    map[string]any{"modPath": v.path, "game": game, "character": auto.ID},
				})
				v.toasts.Show(kit.ToastError, T("page.tools.model_viewer.toast.form_error"), err.Error())
				// The default form shows without being cached, so the set is judged again when it shows again.
				form = auto.Forms[0]
			} else {
				f.found[key] = form
			}
			f.shown, f.decided = key, true
			v.showCharacterForm(form)
			v.revision++
		})
	}()
}

// findCharacterForm returns the form whose original model covers the most of meshes, or the first form when none
// covers characterFormCovered of them. originals holds the forms' models loaded before and takes those it loads.
func findCharacterForm(
	ctx context.Context,
	tools viewerOriginalTools,
	read viewerReader,
	game string,
	forms []string,
	originals map[string]*modelviewer.CharacterOriginal,
	sources []viewerOriginalSource,
	run viewerDownloadRun,
) (string, error) {
	meshes := make([]modelviewer.OriginalMatchMesh, len(sources))
	for i, source := range sources {
		var err error
		if meshes[i], err = source.matchMesh(ctx, read); err != nil {
			return "", err
		}
	}
	best, bestCoverage := forms[0], -1.0
	for _, form := range forms {
		original := originals[form]
		if original == nil {
			if !modelviewer.HasCharacterOriginal(ctx, game, form) {
				continue
			}
			var err error
			if original, err = tools.LoadCharacterOriginal(ctx, game, form, run.report); err != nil {
				if errors.Is(err, modelviewer.ErrCharacterDownloadDeclined) {
					continue
				}
				return "", fmt.Errorf("original of form %s: %w", form, err)
			}
			originals[form] = original
		}
		if coverage := modelviewer.OriginalCoverage(original, meshes); coverage > bestCoverage {
			best, bestCoverage = form, coverage
		}
		if bestCoverage >= characterFormCertain {
			break
		}
	}
	if bestCoverage < characterFormCovered {
		return forms[0], nil
	}
	return best, nil
}

func (v *ModelViewer) showCharacterForm(id string) {
	c := v.character
	if c.ID == id {
		return
	}
	if v.wallpaper != nil && v.wallpaper.AssetDir != "" {
		v.showCharacter(v.characterForm(c.game, wallpaperCharacter(c.game, id), c.auto))
		return
	}
	if entry, ok := character.Lookup(c.game, id); ok {
		v.showCharacter(v.characterForm(c.game, entry, c.auto))
	}
}
