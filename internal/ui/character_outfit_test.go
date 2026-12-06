package ui

import (
	"bytes"
	"io/fs"
	"testing"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod/character"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

func TestCharacterOutfitAssets(t *testing.T) {
	t.Parallel()
	previews, err := fs.Glob(characterOutfits, "assets/character_outfits/*/*.webp")
	if err != nil {
		t.Fatal(err)
	}
	expected := make(map[string]bool, len(previews))
	for _, file := range previews {
		expected[file] = true
	}
	for _, game := range character.Games() {
		for _, entry := range character.List(game) {
			if !entry.Outfit {
				continue
			}
			file := characterOutfitPath(game, entry.ID)
			delete(expected, file)
			if !modelviewer.HasCharacterOriginal(t.Context(), game, entry.ID) ||
				!modelviewer.HasCharacterMotion(t.Context(), game, entry.ID) {
				t.Errorf("%s/%s is missing model or motion data", game, entry.ID)
			}
			data, err := characterOutfits.ReadFile(file)
			if err != nil {
				t.Error(err)
				continue
			}
			preview, _, err := infra.DecodeImage(bytes.NewReader(data))
			if err != nil {
				t.Errorf("%s: %v", file, err)
				continue
			}
			if size := preview.Bounds().Size(); size.X > 360 || size.Y > 480 {
				t.Errorf("%s is %v, want at most 360×480", file, size)
			}
		}
	}
	for file := range expected {
		t.Errorf("%s has no outfit in the character catalog", file)
	}
}
