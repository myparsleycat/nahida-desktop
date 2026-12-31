package glossmask

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modruntime"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

func TestSavedLayersRoundTrip(t *testing.T) {
	const width, height = 5, 3
	fixed := image.NewNRGBA(image.Rect(0, 0, width, height))
	fixed.Pix[7] = 200
	settings, round := PresetWetSkin.Settings()
	layers := []*Layer{
		{Name: "기존 마스크", Area: make([]bool, width*height), Fixed: &Fixed{Main: fixed}},
		{
			Name:     "피부",
			Preset:   PresetWetSkin,
			Settings: settings,
			Round:    round,
			Hidden:   true,
			Area:     make([]bool, width*height),
		},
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

type modFolder string

func (folder modFolder) List(context.Context) ([]db.GamePathRow, error) {
	importer := gimifx.Importer
	return []db.GamePathRow{{ModFolderPath: string(folder), Importer: &importer}}, nil
}

func TestEditsPreserveExternalMaskChanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	games := modFolder(filepath.Dir(root))
	manager := modruntime.New(modruntime.Options{GamePaths: games, Specs: gimifx.RuntimeSpecs()})
	service := New(gimifx.NewWorkspace(gimifx.WorkspaceOptions{Games: games, Runtimes: manager}))
	const ini = "[TextureOverrideBody]\nib = ResourceBodyIB\nps-t0 = ResourceDiffuse\ndrawindexed = 3, 0, 0\n" +
		"[ResourceBodyIB]\nfilename = Body.ib\nformat = R16_UINT\n" +
		"[ResourceBodyPosition]\nfilename = Position.buf\nstride = 40\n" +
		"[ResourceBodyTexcoord]\nfilename = Texcoord.buf\nstride = 20\n" +
		"[ResourceDiffuse]\nfilename = Diffuse.dds\n"
	write := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("Body.ini", []byte(ini))
	write("Body.ib", []byte{0, 0, 1, 0, 2, 0})
	uv := make([]byte, 3*20)
	binary.LittleEndian.PutUint32(uv[20+4:], math.Float32bits(0.75))
	binary.LittleEndian.PutUint32(uv[40+8:], math.Float32bits(0.75))
	write("Texcoord.buf", uv)
	write("Position.buf", make([]byte, 3*40))
	write("Diffuse.dds", encodeMask(image.NewNRGBA(image.Rect(0, 0, 8, 8))))

	target := Target{ModPath: root, Path: "Body.ini", PartID: gimifx.ParseDocument([]byte(ini)).Draws()[0].ID}
	sheet, err := service.Open(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	layer := sheet.NewLayer("Layer", PresetSkin)
	layer.Area = sheet.All()
	apply := func() error {
		_, err := service.Apply(ctx, target, sheet, []*Layer{layer}, false)
		return err
	}
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	layer.Name = "Renamed"
	if err := apply(); err != nil {
		t.Fatal(err)
	}

	sheet, err = service.Open(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(root, target.Path))
	if err != nil {
		t.Fatal(err)
	}
	const mask = "BodyStockingMask.dds"
	other := encodeMask(image.NewNRGBA(image.Rect(0, 0, 8, 8)))
	write(mask, other)
	path := filepath.Join(root, mask)
	stale := infra.ContractError(gimifx.ErrorStale + ":" + path)
	if err := apply(); !errors.Is(err, stale) {
		t.Errorf("apply after external edit = %v", err)
	}
	if _, err := service.Remove(ctx, target, sheet); !errors.Is(err, stale) {
		t.Errorf("remove after external edit = %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(root, target.Path)); err != nil || !bytes.Equal(data, before) {
		t.Errorf("mask binding was not restored: %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, other) {
		t.Fatalf("external mask was not preserved: %v", err)
	}
}
