package ui

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/setting"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

func TestTogglePresetPreviewLeavesDeleteClickable(t *testing.T) {
	const listWidth = 448
	s := &Shell{App: &App{}}
	d := &togglePresetsDialog{
		loaded: true,
		list:   mod.TogglePresetList{Presets: []mod.TogglePreset{{ID: "a", Name: "Alpha"}}},
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, fairy.Quit)
	defer stop()
	err := fairy.Main(func() error {
		var w *fairy.Window
		var err error
		w, err = fairy.NewWindow(fairy.Options{
			Headless: true, Width: 880, Height: 400,
			View: func(cx *fairy.Cx) *fairy.El {
				if s.confirms.len() > 0 {
					fairy.Quit()
				}
				return fairy.Box(s.togglePresetList(cx, d, true).W(listWidth)).WFull().HFull().Center()
			},
			OnFrame: func(frame fairy.Frame) {
				center, y := float32(frame.Width)/2, float32(frame.Height)/2

				// The delete button is 8 px from the right edge and 28 px wide.
				x := center + (listWidth/2-8-14)*w.Scale()
				switch frame.Seq {
				case 1:
					w.InjectPointerMove(center, y)
				case 2:
					w.InjectPointerMove(x, y)
				case 3:
					w.InjectButton(0, true, x, y)
					w.InjectButton(0, false, x, y)
				}
			},
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.confirms.items) != 1 || s.confirms.items[0].Title != T(togglePresetsPrefix+"delete-title") {
		t.Fatal("clicking delete with the preview open did not request confirmation")
	}
}

func previewMod(signature string, toggles ...[3]string) mod.ModInfo {
	info := mod.ModInfo{Path: `D:\Mods\Character`, Signature: signature, Mtime: 1}
	for _, toggle := range toggles {
		current := toggle[2]
		info.Inis = append(info.Inis, mod.IniResult{ToggleKeys: []mod.ToggleKey{
			{IniFileName: toggle[0], Variable: toggle[1], CurrentValue: &current},
		}})
	}
	return info
}

// The card shows the mod as its INIs pose it, so a toggle must reach the variable of its own INI even when
// another INI has one of the same name.
func TestModelPreviewStateScopesVariablesToTheirINI(t *testing.T) {
	transport := modelviewer.ModelViewerTransport{
		Variables: []modelviewer.ModelViewerVariable{
			{ID: "First::Swap"}, {ID: "Second::Swap"}, {ID: "Outfit"},
		},
	}
	info := previewMod("a",
		[3]string{`sub\First.ini`, "$swap", "1"},
		[3]string{"Second.ini", "$swap", "2"},
		[3]string{"Character.ini", "$OUTFIT", "3"},
		[3]string{"Character.ini", "$missing", "9"},
	)

	state := modelPreviewState(transport, info)
	want := map[string]any{"First::Swap": "1", "Second::Swap": "2", "Outfit": "3"}
	if len(state) != len(want) {
		t.Fatalf("state = %v, want %v", state, want)
	}
	for key, value := range want {
		if state[key] != value {
			t.Errorf("state[%q] = %v, want %v", key, state[key], value)
		}
	}
}

// A preset names each INI by its slash-separated path in the mod. Its preview must pose the variables of that INI
// only, keep same-named variables of other INIs, and leave variables the preset does not hold as they are.
func TestTogglePresetValuesPoseTheirINI(t *testing.T) {
	modPath := filepath.Join(t.TempDir(), "Character")
	inis := []modelviewer.ModelViewerINI{
		{Path: filepath.Join(modPath, "Sub", "First.ini"), Prefix: "First::"},
		{Path: filepath.Join(modPath, "Second.ini"), Prefix: "Second::"},
	}
	state := map[string]any{"First::swap": 0, "Second::swap": 0, "First::outfit": 2}
	preset := map[string]map[string]string{"sub/first.ini": {"Swap": "1"}}

	got := viewerStateWithValues(state, inis, presetINIValues(modPath, preset))
	want := map[string]any{"First::swap": 1, "Second::swap": 0, "First::outfit": 2}
	if !maps.Equal(got, want) {
		t.Errorf("state = %v, want %v", got, want)
	}
}

// A failure keeps the card from asking again for a minute and, after the retry, for good, so a render that
// was stopped because its folder was left must not count as one.
func TestModelPreviewCancelIsNotAFailure(t *testing.T) {
	s := &Shell{App: &App{}}
	p := &s.mods.modelPreviews
	job := &modelPreviewJob{key: "key", info: previewMod("a")}
	job.cancel = func() {}
	p.running = map[*modelPreviewJob]struct{}{job: {}}
	p.cancelRunning()

	s.finishModelPreview(job, nil, context.Canceled)

	if len(p.running) != 0 {
		t.Error("the preview queue is still marked running")
	}
	if failure := p.failure(job.key, job.info.Path); failure != nil {
		t.Errorf("the canceled render was recorded as a failure: %+v", *failure)
	}
}

func TestModelPreviewRefreshesSharedResourcesAfterRescan(t *testing.T) {
	s := &Shell{App: &App{}}
	p := &s.mods.modelPreviews
	p.pumpPosted = true
	info := previewMod("same signature")
	key := modelPreviewKey(info, s.currentImporter())
	entry := &modelPreviewImage{image: &fairy.Image{}, listingSeq: new(s.mods.listingSeq)}
	p.store(key, entry)
	if img, _ := s.requestModelPreview(info, nil, 0); img != entry.image {
		t.Fatal("preview was not reused within the same listing")
	}
	s.mods.listingSeq++
	if img, loading := s.requestModelPreview(info, nil, 0); img != nil || !loading {
		t.Fatal("a rescan reused a preview with untracked dependencies")
	}
}

// A card built while its own preview renders must not queue it again, or the mod is rendered twice in a row.
func TestModelPreviewDoesNotQueueTheRunningKey(t *testing.T) {
	s := &Shell{App: &App{}}
	s.preferences.values = map[string]any{
		setting.KeyModelViewerToneMapping: "",
		setting.KeyModelViewerEnvironment: "",
		setting.KeyModelViewerExposure:    1.0,
		setting.KeyModelViewerToonShadows: true,
		setting.KeyModelViewerToonStyles:  "",
	}
	info := previewMod("a", [3]string{"Character.ini", "$outfit", "0"})
	p := &s.mods.modelPreviews
	p.running = map[*modelPreviewJob]struct{}{{key: modelPreviewKey(info, s.currentImporter())}: {}}

	if img, loading := s.requestModelPreview(info, nil, 0); img != nil || !loading {
		t.Errorf("modelPreview = %v, %v; want a placeholder while it renders", img, loading)
	}
	s.preferences.values[setting.KeyModelViewerExposure] = 0.7
	s.preferences.values[setting.KeyModelViewerToonShadows] = false
	s.requestModelPreview(info, nil, 0)
	if len(p.queue) != 0 {
		t.Errorf("the running preview was queued again: %v", slices.Collect(maps.Keys(p.queue)))
	}
}

func TestTogglePresetPreviewDropsTheLeftPresets(t *testing.T) {
	s := &Shell{App: &App{}}
	p := &s.mods.modelPreviews
	p.pumpPosted = true
	canceled := false
	running := &modelPreviewJob{key: "preset a", preset: &mod.TogglePreset{ID: "a"}, cancel: func() { canceled = true }}
	p.running = map[*modelPreviewJob]struct{}{running: {}}
	p.queue = map[string]*modelPreviewJob{
		"preset b": {key: "preset b", preset: &mod.TogglePreset{ID: "b"}},
		"card":     {key: "card", build: 1, lookup: true},
	}
	p.build++
	info := previewMod("a", [3]string{"Character.ini", "$outfit", "0"})
	preset := mod.TogglePreset{ID: "c", INIs: map[string]map[string]string{"Character.ini": {"outfit": "1"}}}
	if img, loading := s.requestModelPreview(info, &preset, -1); img != nil || !loading {
		t.Errorf("requestModelPreview = %v, %v; want a placeholder", img, loading)
	}
	s.viewers = map[*ModelViewer]struct{}{{loading: true}: {}}
	s.pumpModelPreviews()
	if !running.stopped || !canceled {
		t.Errorf("the render of the left preset kept running: stopped=%v canceled=%v", running.stopped, canceled)
	}
	next := p.next("", time.Now(), true)
	if len(p.queue) != 2 || p.queue["card"] == nil || next == nil || next.preset == nil || next.preset.ID != "c" {
		t.Fatalf("queued=%v next=%v, want preset c before the card", slices.Collect(maps.Keys(p.queue)), next)
	}
}

func TestModelPreviewPrioritizesVisibleAndHoveredCards(t *testing.T) {
	s := &Shell{App: &App{}}
	p := &s.mods.modelPreviews
	p.pumpPosted = true
	p.columns, p.height, p.scroll = 2, 400, modCardHeight+modCardGap+modGridPadding
	for index, path := range []string{"above", "above2", "visible", "hover", "below"} {
		info := previewMod(path)
		info.Path = path
		s.requestModelPreview(info, nil, index)
	}
	if len(p.running) != 0 {
		t.Fatal("work started before the rest of the grid was built")
	}
	now := time.Now()
	if job := p.next("hover", now, true); job.info.Path != "hover" {
		t.Fatalf("hovered card lost priority to %s", job.info.Path)
	}
	seen := map[string]bool{}
	for range 2 {
		job := p.next("", now, true)
		seen[job.info.Path] = true
		delete(p.queue, job.key)
	}
	if !seen["visible"] || !seen["hover"] {
		t.Fatalf("offscreen card started first: %v", seen)
	}
	if job := p.next("", now, true); job.info.Path != "below" {
		t.Fatalf("downward prefetch picked %s", job.info.Path)
	}
	p.up = true
	job := p.next("", now, true)
	if job.index >= 2 {
		t.Fatalf("upward prefetch picked %s", job.info.Path)
	}

	delete(p.queue, job.key)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	job.cancel = cancel
	p.running = map[*modelPreviewJob]struct{}{job: {}}
	p.scroll += 10 * modCardHeight
	s.pumpModelPreviews()
	if ctx.Err() == nil || len(p.queue) != 0 {
		t.Fatal("scrolling away left stale work in the scheduler")
	}
}

// A cached image must not outlive a change to what it shows.
func TestModelPreviewKeyFollowsWhatTheImageShows(t *testing.T) {
	const importer = "ZZMI"
	base := modelPreviewKey(previewMod("a", [3]string{"Character.ini", "$outfit", "0"}), importer)

	chosen := previewMod("a", [3]string{"Character.ini", "$outfit", "0"})
	chosen.ViewerTextureChoices = map[string]string{"body": "costume"}
	changed := map[string]string{
		"texture choice": modelPreviewKey(chosen, importer),
		"toggle value":   modelPreviewKey(previewMod("a", [3]string{"Character.ini", "$outfit", "1"}), importer),
		"signature":      modelPreviewKey(previewMod("b", [3]string{"Character.ini", "$outfit", "0"}), importer),
		"importer": modelPreviewKey(previewMod("a", [3]string{"Character.ini", "$outfit", "0"}),
			"WWMI"),
	}
	for name, key := range changed {
		if key == base {
			t.Errorf("a change of %s keeps the key %s", name, key)
		}
	}

	spelled := previewMod("a", [3]string{"CHARACTER.INI", "$Outfit", "0"})
	spelled.Path = `d:\mods\character`
	if key := modelPreviewKey(spelled, importer); key != base {
		t.Errorf("another spelling of the same mod gives %s, want %s", key, base)
	}

	toggled := previewMod("a", [3]string{"Character.ini", "$outfit", "0"})
	toggled.Path = `D:\Mods\DISABLED Character`
	if key := modelPreviewKey(toggled, importer); key != base {
		t.Errorf("the disabled mod gives %s, want %s", key, base)
	}
}
