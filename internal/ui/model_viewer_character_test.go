package ui

import (
	"context"
	"testing"

	"nahida.live/desktop/internal/mod/character"
)

func TestViewerCharacterChangeDiscardsPreviousLoads(t *testing.T) {
	t.Parallel()
	motion, stopMotion := context.WithCancel(t.Context())
	original, stopOriginal := context.WithCancel(t.Context())
	defer stopMotion()
	defer stopOriginal()
	v := &ModelViewer{
		character:      &viewerCharacter{game: "GIMI", Character: character.Character{ID: "diluc"}},
		motionCancel:   stopMotion,
		originalCancel: stopOriginal,
		expression:     viewerExpression{preset: "smile"},
		form:           "costume",
		state:          map[string]any{"outfit": 1},
	}
	previous := v.downloads.begin(downloadMotion, nil)
	previous.report("old", 1, 2, false)

	v.applyCharacter(&viewerCharacter{game: "GIMI", Character: character.Character{ID: "furina"}})
	if motion.Err() == nil || original.Err() == nil {
		t.Fatal("character change left the previous character's data loading")
	}
	if v.character.ID != "furina" || v.expression.preset != "" || v.form != "costume" || v.state["outfit"] != 1 {
		t.Fatalf("character or mod state after switch = %s, %+v, %s, %v",
			v.character.ID, v.expression, v.form, v.state)
	}
	current := v.downloads.begin(downloadMotion, nil)
	defer current.end()
	current.report("new", 1, 4, false)
	previous.report("old", 2, 2, false)
	previous.end()
	if got := v.downloads.shown(); len(got) != 1 || got[0].done != 1 || got[0].total != 4 {
		t.Fatalf("progress after old download completed = %+v; want only 1 of 4 bytes for new character", got)
	}
}

// Choosing an entry with forms again keeps the form found for the mod; choosing the default form's own entry
// replaces it and stops the detection.
func TestViewerCharacterAutoSelection(t *testing.T) {
	t.Parallel()
	auto := &character.Character{ID: "sunbringer", Forms: []string{"sunbringer-adult", "lindverne-sunbringer"}}
	detection, stopDetection := context.WithCancel(t.Context())
	defer stopDetection()
	v := &ModelViewer{
		character: &viewerCharacter{
			game: "ZZMI", Character: character.Character{ID: "lindverne-sunbringer"}, auto: auto,
		},
		characterForms: viewerCharacterForms{cancel: stopDetection, detecting: "body"},
	}

	v.applyCharacter(&viewerCharacter{game: "ZZMI", Character: character.Character{ID: "sunbringer-adult"}, auto: auto})
	if v.character.ID != "lindverne-sunbringer" || detection.Err() != nil {
		t.Fatalf("auto chosen again: form %s, detection stopped %v", v.character.ID, detection.Err() != nil)
	}

	v.applyCharacter(&viewerCharacter{game: "ZZMI", Character: character.Character{ID: "sunbringer-adult"}})
	if v.character.ID != "sunbringer-adult" || v.character.auto != nil || detection.Err() == nil {
		t.Fatalf("explicit form chosen: form %s, auto %v, detection stopped %v",
			v.character.ID, v.character.auto, detection.Err() != nil)
	}
}
