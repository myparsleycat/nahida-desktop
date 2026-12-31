package glossmask

import (
	"image"
	"reflect"
	"testing"
)

func TestSavedLayersRoundTrip(t *testing.T) {
	const width, height = 5, 3
	fixed := image.NewNRGBA(image.Rect(0, 0, width, height))
	fixed.Pix[7] = 200
	settings, round := PresetWetSkin.Settings()
	layers := []*Layer{
		{Name: "기존 마스크", Area: make([]bool, width*height), Fixed: &Fixed{Main: fixed}},
		{Name: "피부", Preset: PresetWetSkin, Settings: settings, Round: round, Hidden: true, Area: make([]bool, width*height)},
	}
	layers[0].Area[1], layers[1].Area[14] = true, true

	data, err := saveLayers(layers, width, height)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := loadLayers(data, width, height)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded, layers) {
		t.Fatalf("layers changed: %+v", loaded)
	}
}
