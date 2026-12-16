package togglepersist

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestSyncReadFailuresRespectBackupScope(t *testing.T) {
	t.Parallel()
	h := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	importer := persistImporter{Key: "test", Folder: filepath.Dir(h.d3dxPath)}
	writePersistFixture(t, h, "other.ini", "[Constants]\n")
	writePersistFixture(t, h, "d3dx_user.ini", renderPersistD3dxUserINI([][2]string{{"Toggle", "1"}}))
	path, err := windows.UTF16PtrFromString(filepath.Join(importer.Folder, "other.ini"))
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(path, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	if err := h.engine.syncImporter(t.Context(), importer, []string{filepath.Dir(h.targetINIPath)}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(h.targetINIPath); err != nil || !strings.Contains(string(got), "$Toggle = 1") {
		t.Fatalf("selected target = %q, %v", got, err)
	}
	if err := h.engine.syncImporter(t.Context(), importer, []string{importer.Folder}); err == nil {
		t.Fatal("unreadable selected INI did not stop synchronization")
	}
}

func TestSyncUnresolvedModsScope(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mods := filepath.Join(root, "Mods")
	createPersistJunction(t, mods, filepath.Join(root, "missing"))
	if _, err := syncModFolders(mods, []string{root}); err == nil {
		t.Fatal("unresolved Mods link under the selected root was ignored")
	}
	if paths, err := syncModFolders(mods, []string{t.TempDir()}); err != nil || len(paths) != 0 {
		t.Fatalf("unrelated broken link = %v, %v", paths, err)
	}
}

func TestPersistWatcherSupportsJunctionModsRoot(t *testing.T) {
	t.Parallel()
	harness := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	mods := filepath.Join(filepath.Dir(harness.d3dxPath), "Mods")
	external := filepath.Join(t.TempDir(), "External Mods")
	if err := os.Rename(mods, external); err != nil {
		t.Fatal(err)
	}
	createPersistJunction(t, mods, external)
	if err := harness.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(harness.engine.Stop)

	harness.trigger([][2]string{{"Toggle", "2"}})
	harness.engine.Advance(3_000)
	raw, err := os.ReadFile(filepath.Join(external, "Example", "mod.ini"))
	if err != nil || !strings.Contains(string(raw), "$Toggle = 2") {
		t.Fatalf("junction target content = %q, %v; diagnostics = %v", raw, err, harness.errors)
	}

	harness.trigger([][2]string{{"Toggle", "3"}})
	importer := persistImporter{Key: "test", Folder: filepath.Dir(harness.d3dxPath)}
	if err := harness.engine.syncImporter(t.Context(), importer, []string{external}); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(filepath.Join(external, "Example", "mod.ini"))
	if err != nil || !strings.Contains(string(raw), "$Toggle = 3") {
		t.Fatalf("backup of linked Mods = %q, %v", raw, err)
	}
}

func TestPersistWatcherIgnoresNestedJunctions(t *testing.T) {
	t.Parallel()
	harness := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	mods := filepath.Join(filepath.Dir(harness.d3dxPath), "Mods")
	collection := filepath.Join(t.TempDir(), "External Mods")
	if err := os.Rename(mods, collection); err != nil {
		t.Fatal(err)
	}
	createPersistJunction(t, mods, collection)
	external := t.TempDir()
	path := filepath.Join(external, "mod.ini")
	input := "namespace = Shared\n[Constants]\nglobal persist $Toggle = 7\n"
	if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	createPersistJunction(t, filepath.Join(collection, "escape"), external)
	if err := harness.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(harness.engine.Stop)

	triggerPersistContent(t, harness, `$\Shared\Toggle = 9`)
	harness.engine.Advance(3_000)
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != input {
		t.Fatalf("nested junction INI changed: %q, %v", raw, err)
	}
}

func createPersistJunction(t *testing.T, link, target string) {
	t.Helper()
	output, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput()
	if err != nil {
		t.Fatalf("create junction: %v (%s)", err, output)
	}
}
