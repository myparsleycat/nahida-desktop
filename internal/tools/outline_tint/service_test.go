package outlinetint

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/modruntime"
	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

type fakeGames []db.GamePathRow

func (g fakeGames) List(context.Context) ([]db.GamePathRow, error) { return g, nil }

// The comment is CP949 text, which is not valid UTF-8 and must survive.
const testINI = "; \xbf\xdc\xb0\xfb\xbc\xb1\r\n" +
	"[TextureOverrideBody]\r\nhash = 1\r\n" +
	"ib = ResourceBodyIB\r\nps-t0 = ResourceBodyDiffuse\r\n" +
	"if $\\STFix\\mode != 0\r\n\trun = CommandList\\STFix\\Part\r\nendif\r\ndrawindexed = 3, 0, 0\r\n" +
	"ib = ResourceDressIB\r\ndrawindexed = 3, 3, 0\r\n" +
	"[TextureOverrideHead]\r\nib = ResourceHeadIB\r\nif $glow\r\n\tx162 = 0.3\r\nendif\r\n" +
	"[CommandListHair]\r\nif $swap == 0\r\n\tib = ResourceHairIB.0\r\nelse if $swap == 1\r\n" +
	"\tib = ResourceHairIB.1\r\nendif\r\n" +
	"[ResourceBodyIB]\r\n[ResourceDressIB]\r\n[ResourceHeadIB]\r\n[ResourceHairIB.0]\r\n[ResourceHairIB.1]\r\n" +
	"[ResourceBodyDiffuse]\r\nfilename = Body.dds\r\n"

func newTestService(t *testing.T) (service *Service, modsRoot, mod string) {
	t.Helper()
	modsRoot = filepath.Join(t.TempDir(), "Mods")
	mod = filepath.Join(modsRoot, "Character", "Test")
	if err := os.MkdirAll(mod, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "mod.ini"), []byte(testINI), 0o600); err != nil {
		t.Fatal(err)
	}
	importer := gimifx.Importer
	games := fakeGames{{ModFolderPath: modsRoot, Importer: &importer}}
	runtimes := modruntime.New(modruntime.Options{GamePaths: games, Specs: gimifx.RuntimeSpecs()})
	workspace := gimifx.NewWorkspace(gimifx.WorkspaceOptions{Runtimes: runtimes, Games: games})
	return New(workspace), modsRoot, mod
}

func changeAll(inspection Inspection, enabled bool) []Change {
	var changes []Change
	for _, file := range inspection.Files {
		for _, part := range file.Parts {
			if !part.Custom {
				changes = append(changes, Change{
					Path: file.Path, PartID: part.ID, Enabled: enabled, Mix: 0.5, Dark: 0.25,
				})
			}
		}
	}
	return changes
}

// Mods are the user's own files, so turning the outline on must reach the draw
// of its part alone and turning it off must give back the original bytes.
func TestApplyInstallsRuntimeAndRestoresFile(t *testing.T) {
	service, modsRoot, mod := newTestService(t)
	inspection, err := service.Inspect(t.Context(), mod)
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Runtime.State != modruntime.StateMissing || len(inspection.Files) != 1 ||
		len(inspection.Files[0].Parts) != 5 || !inspection.Files[0].Parts[2].Custom {
		t.Fatalf("inspection = %+v", inspection)
	}

	applied, err := service.Apply(t.Context(), ApplyInput{ModPath: mod, Changes: changeAll(inspection, true)})
	if err != nil {
		t.Fatal(err)
	}
	if applied.Runtime.State != modruntime.StateCurrent {
		t.Fatalf("runtime = %+v", applied.Runtime)
	}
	if _, err := os.Stat(filepath.Join(modsRoot, modruntime.GroupDir, "OutlineTint", "OutlineTint.ini")); err != nil {
		t.Fatal(err)
	}
	const block = "; OutlineTint\r\nx162 = 0.50\r\ny162 = 0.25\r\n"
	const indented = "\t; OutlineTint\r\n\tx162 = 0.50\r\n\ty162 = 0.25\r\n"
	want := strings.NewReplacer(
		"if $\\STFix\\mode", block+"if $\\STFix\\mode",
		"drawindexed = 3, 0, 0\r\n", "drawindexed = 3, 0, 0\r\nx162 = 0\r\n",
		"ib = ResourceDressIB\r\n", "ib = ResourceDressIB\r\n"+block,
		"ib = ResourceHairIB.0\r\n", "ib = ResourceHairIB.0\r\n"+indented,
		"ib = ResourceHairIB.1\r\n", "ib = ResourceHairIB.1\r\n"+indented,
	).Replace(testINI)
	assertFile(t, filepath.Join(mod, "mod.ini"), want)

	if _, err := service.Apply(t.Context(), ApplyInput{ModPath: mod, Changes: changeAll(applied, false)}); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(mod, "mod.ini"), testINI)
}

// The shader mod is also distributed by hand. Installing the bundled copy next
// to one would make the loader read both.
func TestApplyUsesRuntimeInstalledByHand(t *testing.T) {
	service, modsRoot, mod := newTestService(t)
	manual := filepath.Join(modsRoot, "Base Mods v1.1", "Base Mods", "OutlineTint")
	if err := os.MkdirAll(manual, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(manual, "OutlineTint.ini"),
		[]byte("namespace = OutlineTint\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	inspection, err := service.Inspect(t.Context(), mod)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := service.Apply(t.Context(), ApplyInput{ModPath: mod, Changes: changeAll(inspection, true)})
	if err != nil {
		t.Fatal(err)
	}
	if applied.Runtime.State != modruntime.StateForeign || !applied.Files[0].Parts[0].Enabled {
		t.Fatalf("applied = %+v", applied)
	}
	if _, err := os.Stat(filepath.Join(modsRoot, modruntime.GroupDir)); !os.IsNotExist(err) {
		t.Fatalf("bundled runtime installed beside the manual one: %v", err)
	}
}

func assertFile(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("%s:\n%q\nwant:\n%q", path, got, want)
	}
}
