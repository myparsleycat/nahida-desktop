package togglepersist

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nahida.live/desktop/internal/appdata"
)

func TestPersistWatcherResolvesNamespaceDeclarations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		files     map[string]string
		state     string
		want      map[string]string
		ambiguous bool
	}{
		{
			name: "ordinary copies remain independent",
			files: map[string]string{
				"Mods/Example - 1/mod.ini": "[Constants]\nglobal persist $Toggle = 0\n",
				"Mods/Example - 2/mod.ini": "[Constants]\nglobal persist $Toggle = 0\n",
			},
			state: `$\Mods\Example - 1\mod.ini\Toggle = 1` + "\n" + `$\Mods\Example - 2\mod.ini\Toggle = 2`,
			want: map[string]string{
				"Mods/Example - 1/mod.ini": "$Toggle = 1",
				"Mods/Example - 2/mod.ini": "$Toggle = 2",
			},
		},
		{
			name: "explicit namespaces without ini suffix",
			files: map[string]string{
				"Mods/Example - 1/mod.ini": "namespace = Creator\\One\n[Constants]\nglobal persist $Toggle = 0\n",
				"Mods/Example - 2/mod.ini": "namespace = Creator\\Two\n[Constants]\nglobal persist $Toggle = 0\n",
			},
			state: `$\Creator\One\Toggle = 1` + "\n" + `$\Creator\Two\Toggle = 2`,
			want: map[string]string{
				"Mods/Example - 1/mod.ini": "$Toggle = 1",
				"Mods/Example - 2/mod.ini": "$Toggle = 2",
			},
		},
		{
			name: "file path keys remain valid with an explicit namespace",
			files: map[string]string{
				"Mods/Characters/Suoming/쇄명 - 키사키 v1.1/mod.ini": "namespace = Suoming\\Kisaki_CowBikini\r\n" +
					"[Constants]\r\nglobal persist $Bottom = 1\r\nglobal persist $Tail = 1\r\n",
			},
			state: `$\mods\characters\suoming\쇄명 - 키사키 v1.1\mod.ini\bottom = 0` + "\n" +
				`$\mods\characters\suoming\쇄명 - 키사키 v1.1\mod.ini\tail = 0`,
			want: map[string]string{
				"Mods/Characters/Suoming/쇄명 - 키사키 v1.1/mod.ini": "$Bottom = 0\r\nglobal persist $Tail = 0",
			},
		},
		{
			name: "file path keys distinguish copies sharing an explicit namespace",
			files: map[string]string{
				"Mods/One/mod.ini": "namespace = Shared\n[Constants]\nglobal persist $Toggle = 0\n",
				"Mods/Two/mod.ini": "namespace = Shared\n[Constants]\nglobal persist $Toggle = 0\n",
			},
			state: `$\Mods\One\mod.ini\Toggle = 1` + "\n" + `$\Mods\Two\mod.ini\Toggle = 2`,
			want: map[string]string{
				"Mods/One/mod.ini": "$Toggle = 1",
				"Mods/Two/mod.ini": "$Toggle = 2",
			},
		},
		{
			name: "explicit namespace matching its file path is indexed once",
			files: map[string]string{
				"Mods/Copy/mod.ini": "namespace = mods\\copy\\mod.ini\n[Constants]\nglobal persist $Toggle = 0\n",
			},
			state: `$\Mods\Copy\mod.ini\Toggle = 2`,
			want:  map[string]string{"Mods/Copy/mod.ini": "$Toggle = 2"},
		},
		{
			name: "path shaped namespace cannot hijack another declaration",
			files: map[string]string{
				"Mods/Copy/mod.ini": "namespace = Mods\\Example\\mod.ini\n[Constants]\nglobal persist $Toggle = 0\n",
			},
			state:     `$\Mods\Example\mod.ini\Toggle = 1`,
			want:      map[string]string{"Mods/Copy/mod.ini": "$Toggle = 0", "Mods/Example/mod.ini": "$Toggle = 0"},
			ambiguous: true,
		},
		{
			name: "path alias conflicts with another explicit namespace",
			files: map[string]string{
				"Mods/One/mod.ini": "namespace = Creator\\One\n[Constants]\nglobal persist $Toggle = 0\n",
				"Mods/Two/mod.ini": "namespace = Mods\\One\\mod.ini\n[Constants]\nglobal persist $Toggle = 0\n",
			},
			state: `$\Mods\One\mod.ini\Toggle = 9`,
			want: map[string]string{
				"Mods/One/mod.ini": "$Toggle = 0",
				"Mods/Two/mod.ini": "$Toggle = 0",
			},
			ambiguous: true,
		},
		{
			name: "path shaped namespace does not require file to exist",
			files: map[string]string{
				"Mods/Copy/mod.ini": "namespace = Missing\\Original.ini\n[Constants]\nglobal persist $Toggle = 0\n",
			},
			state: `$\Missing\Original.ini\Toggle = 2`,
			want:  map[string]string{"Mods/Copy/mod.ini": "$Toggle = 2", "Mods/Example/mod.ini": "$Toggle = 0"},
		},
		{
			name: "helper ini shares namespace with distinct variables",
			files: map[string]string{
				"Mods/Copy/mod.ini": "namespace = Creator\\Outfit\n[Constants]\nglobal persist $Toggle = 0\n",
				"Mods/Copy/help.ini": "namespace = Creator\\Outfit\n[Constants]\nglobal persist $Help = 0\n" +
					"[Present]\n$\\Creator\\Outfit\\Toggle = $Help\n",
			},
			state: `$\Creator\Outfit\Toggle = 2` + "\n" + `$\Creator\Outfit\Help = 1`,
			want: map[string]string{
				"Mods/Copy/mod.ini":  "$Toggle = 2",
				"Mods/Copy/help.ini": "global persist $Help = 1",
			},
		},
		{
			name: "duplicate explicit namespaces do not overwrite either copy",
			files: map[string]string{
				"Mods/One/mod.ini": "namespace = Creator\\Outfit\n[Constants]\nglobal persist $Toggle = 1\n",
				"Mods/Two/mod.ini": "namespace = Creator\\Outfit\n[Constants]\nglobal persist $Toggle = 2\n",
			},
			state: `$\Creator\Outfit\Toggle = 9`,
			want: map[string]string{
				"Mods/One/mod.ini": "$Toggle = 1",
				"Mods/Two/mod.ini": "$Toggle = 2",
			},
			ambiguous: true,
		},
		{
			name: "disabled copy is not a duplicate",
			files: map[string]string{
				"Mods/DISABLED One/mod.ini": "namespace = Creator\\Outfit\n[Constants]\nglobal persist $Toggle = 1\n",
				"Mods/Two/mod.ini":          "namespace = Creator\\Outfit\n[Constants]\nglobal persist $Toggle = 2\n",
			},
			state: `$\Creator\Outfit\Toggle = 9`,
			want: map[string]string{
				"Mods/DISABLED One/mod.ini": "$Toggle = 1",
				"Mods/Two/mod.ini":          "$Toggle = 9",
			},
		},
		{
			name: "unambiguous variables save alongside a conflict",
			files: map[string]string{
				"Mods/One/mod.ini": "namespace = Shared\n[Constants]\nglobal persist $Toggle = 1\nglobal persist $Unique = 0\n",
				"Mods/Two/mod.ini": "namespace = Shared\n[Constants]\nglobal persist $Toggle = 2\n",
			},
			state: `$\Shared\Toggle = 9` + "\n" + `$\Shared\Unique = 3`,
			want: map[string]string{
				"Mods/One/mod.ini": "$Toggle = 1\nglobal persist $Unique = 3",
				"Mods/Two/mod.ini": "$Toggle = 2",
			},
			ambiguous: true,
		},
		{
			name: "nonpersistent redeclaration is also ambiguous",
			files: map[string]string{
				"Mods/Copy/mod.ini":  "namespace = Shared\n[Constants]\nglobal persist $Toggle = 0\n",
				"Mods/Copy/help.ini": "namespace = Shared\n[Constants]\nglobal $Toggle = 2\n",
			},
			state:     `$\Shared\Toggle = 9`,
			want:      map[string]string{"Mods/Copy/mod.ini": "$Toggle = 0", "Mods/Copy/help.ini": "$Toggle = 2"},
			ambiguous: true,
		},
		{
			name: "case insensitive namespace and bom",
			files: map[string]string{
				"Mods/Copy/mod.ini": "\uFEFF; header\r\nNaMeSpAcE = Creator\\Outfit#1 ; original namespace\r\n" +
					"[constants]\r\nglobal\tpersist\t$Toggle = 0\r\n",
			},
			state: `$\CREATOR\OUTFIT#1\toggle = 2`,
			want:  map[string]string{"Mods/Copy/mod.ini": "$Toggle = 2"},
		},
		{
			name: "bom before constants",
			files: map[string]string{
				"Mods/Copy/mod.ini": "\uFEFF[Constants]\r\nglobal persist $Toggle = 0\r\n",
			},
			state: `$\Mods\Copy\mod.ini\Toggle = 2`,
			want:  map[string]string{"Mods/Copy/mod.ini": "$Toggle = 2"},
		},
		{
			name: "declaration without initializer",
			files: map[string]string{
				"Mods/Copy/mod.ini": "namespace = Creator\\Outfit\n[Constants]\nglobal persist $Toggle\n",
			},
			state: `$\Creator\Outfit\Toggle = 2`,
			want:  map[string]string{"Mods/Copy/mod.ini": "$Toggle = 2"},
		},
		{
			name: "namespace looking like traversal remains a label",
			files: map[string]string{
				"Mods/Copy/mod.ini": "namespace = ..\\outside.ini\n[Constants]\nglobal persist $Toggle = 0\n",
			},
			state: `$\..\outside.ini\Toggle = 2`,
			want:  map[string]string{"Mods/Copy/mod.ini": "$Toggle = 2"},
		},
		{
			name: "disabled ini backup is excluded",
			files: map[string]string{
				"Mods/Copy/mod.ini":                 "namespace = Creator\\Outfit\n[Constants]\nglobal persist $Toggle = 0\n",
				"Mods/Copy/DISABLED_BACKUP_mod.ini": "namespace = Creator\\Outfit\n[Constants]\nglobal persist $Toggle = 1\n",
			},
			state: `$\Creator\Outfit\Toggle = 2`,
			want: map[string]string{
				"Mods/Copy/mod.ini":                 "$Toggle = 2",
				"Mods/Copy/DISABLED_BACKUP_mod.ini": "$Toggle = 1",
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			harness := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
			for path, content := range test.files {
				writePersistFixture(t, harness, path, content)
			}
			if err := harness.start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(harness.engine.Stop)

			triggerPersistContent(t, harness, test.state)
			harness.engine.Advance(3_000)
			for path, expected := range test.want {
				raw, err := os.ReadFile(filepath.Join(filepath.Dir(harness.d3dxPath), filepath.FromSlash(path)))
				if err != nil || !strings.Contains(string(raw), expected) {
					t.Errorf("%s = %q, %v; want %q", path, raw, err, expected)
				}
			}
			if test.ambiguous != (countContains(harness.errors, "ambiguous persist variable") > 0) {
				t.Errorf("ambiguity diagnostics = %v", harness.errors)
			}
		})
	}
}

func TestSyncPersistedToggles(t *testing.T) {
	t.Parallel()
	h := createPersistHarness(t, nil)
	ini := "namespace = Outfit\n[Constants]\nglobal persist $Toggle = 0\nglobal persist $Phase = 0\n" +
		"global persist $Amount = 0\n[Present]\n$Phase = time\n"
	writePersistFixture(t, h, "Mods/Example/mod.ini", ini)
	other := "[Constants]\nglobal persist $Other = 0\n"
	writePersistFixture(t, h, "Mods/Other/mod.ini", other)
	writePersistFixture(t, h, "d3dx_user.ini", "[Constants]\n"+
		"$\\Mods\\Example\\mod.ini\\Toggle = 0\n$\\Outfit\\Toggle = 1\n"+
		"$\\Mods\\Example\\mod.ini\\Toggle = 2\n$\\Outfit\\Phase = 9\n"+
		"$\\Outfit\\Amount = 0.25\n$\\Mods\\Other\\mod.ini\\Other = 4\n")
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.engine.Stop)
	importer := persistImporter{Key: "test", Folder: filepath.Dir(h.d3dxPath)}
	if err := h.engine.syncImporter(t.Context(), importer, []string{filepath.Dir(h.targetINIPath)}); err != nil {
		t.Fatal(err)
	}
	want := "namespace = Outfit\n[Constants]\nglobal persist $Toggle = 2\nglobal persist $Phase = 0\n" +
		"global persist $Amount = 0.25\n[Present]\n$Phase = time\n"
	if raw, err := os.ReadFile(h.targetINIPath); err != nil || string(raw) != want {
		t.Fatalf("initial sync = %q, %v", raw, err)
	}
	otherPath := filepath.Join(importer.Folder, "Mods", "Other", "mod.ini")
	if raw, err := os.ReadFile(otherPath); err != nil || string(raw) != other {
		t.Fatalf("unselected INI = %q, %v", raw, err)
	}

	triggerPersistContent(t, h, "$\\Outfit\\Toggle = 3\n$\\Outfit\\Phase = 8")
	writePersistFixture(t, h, "d3dx_user.ini", "[Constants]\n$\\Outfit\\Toggle = 4\n$\\Outfit\\Phase = 8\n")
	if err := h.engine.syncImporter(t.Context(), importer, nil); err != nil {
		t.Fatal(err)
	}
	want = strings.Replace(want, "$Toggle = 2", "$Toggle = 4", 1)
	if raw, err := os.ReadFile(h.targetINIPath); err != nil || string(raw) != want {
		t.Fatalf("sync before watcher callback = %q, %v", raw, err)
	}
	h.engine.Advance(maximumQuietMs)
	if raw, err := os.ReadFile(h.targetINIPath); err != nil || string(raw) != want {
		t.Fatalf("stale pending update = %q, %v", raw, err)
	}
	h.engine.Advance(timeDrivenSettleMs)
	if raw, err := os.ReadFile(h.targetINIPath); err != nil || !strings.Contains(string(raw), "$Phase = 8") {
		t.Fatalf("settled time-driven value = %q, %v", raw, err)
	}

	triggerPersistContent(t, h, "$\\Outfit\\Toggle = 3")
	h.engine.Advance(maximumQuietMs)
	if raw, err := os.ReadFile(h.targetINIPath); err != nil || !strings.Contains(string(raw), "$Toggle = 3") {
		t.Fatalf("toggle reverted after sync = %q, %v", raw, err)
	}
}

func TestSyncAfterPartialWatcherSave(t *testing.T) {
	t.Parallel()
	h := createPersistHarness(t, [][2]string{{"A", "0"}, {"B", "0"}})
	writePersistFixture(t, h, "d3dx_user.ini", renderPersistD3dxUserINI([][2]string{{"A", "1"}, {"B", "0"}}))
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.engine.Stop)
	latest := [][2]string{{"A", "1"}, {"B", "2"}}
	h.trigger(latest)
	h.engine.Advance(maximumQuietMs)

	importer := persistImporter{Key: "test", Folder: filepath.Dir(h.d3dxPath)}
	if err := h.engine.syncImporter(t.Context(), importer, nil); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(h.targetINIPath); err != nil || string(raw) != renderPersistTargetINI(latest) {
		t.Fatalf("sync after saving only B = %q, %v", raw, err)
	}
}

func TestSyncPreservesViewerSaveWhenAnotherModChanges(t *testing.T) {
	t.Parallel()
	h := createPersistHarness(t, [][2]string{{"A", "0"}})
	writePersistFixture(t, h, "Mods/Second/mod.ini", "[Constants]\nglobal persist $B = 0\n")
	writePersistFixture(
		t,
		h,
		"d3dx_user.ini",
		"[Constants]\n$\\Mods\\Example\\mod.ini\\A = 0\n$\\Mods\\Second\\mod.ini\\B = 0\n",
	)
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.engine.Stop)
	if _, err := h.engine.PersistStateToINI(h.targetINIPath, map[string]any{"A": 3}); err != nil {
		t.Fatal(err)
	}
	count, err := updateUserINI(h.d3dxPath, map[string]string{`$\mods\second\mod.ini\b`: "1"})
	if err != nil || count != 1 {
		t.Fatalf("other mod update = %d, %v", count, err)
	}
	h.onModify()
	importer := persistImporter{Key: "test", Folder: filepath.Dir(h.d3dxPath)}
	if err := h.engine.syncImporter(t.Context(), importer, nil); err != nil {
		t.Fatal(err)
	}
	h.engine.Advance(maximumQuietMs)
	if raw, err := os.ReadFile(h.targetINIPath); err != nil || !strings.Contains(string(raw), "$A = 3") {
		t.Fatalf("viewer save after syncing another mod = %q, %v", raw, err)
	}
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	if err := h.engine.syncImporter(t.Context(), importer, nil); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(h.targetINIPath); err != nil || !strings.Contains(string(raw), "$A = 3") {
		t.Fatalf("viewer save after watcher restart = %q, %v", raw, err)
	}

	h.trigger([][2]string{{"A", "0"}})
	h.engine.Advance(maximumQuietMs)
	if raw, err := os.ReadFile(h.targetINIPath); err != nil || !strings.Contains(string(raw), "$A = 0") {
		t.Fatalf("new game selection after viewer save = %q, %v", raw, err)
	}
}

func TestSyncAndWatcherUseLastAlias(t *testing.T) {
	t.Parallel()
	h := createPersistHarness(t, nil)
	const ini = "namespace = Outfit\n[Constants]\nglobal persist $A = "
	writePersistFixture(t, h, "Mods/Example/mod.ini", ini+"0\n")
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.engine.Stop)
	const namespace = "$\\Outfit\\A = 1"
	const path = "$\\Mods\\Example\\mod.ini\\A = 2"
	writePersistFixture(t, h, "d3dx_user.ini", "[Constants]\n"+namespace+"\n"+path+"\n")
	importer := persistImporter{Key: "test", Folder: filepath.Dir(h.d3dxPath)}
	if err := h.engine.syncImporter(t.Context(), importer, nil); err != nil {
		t.Fatal(err)
	}
	h.onModify()
	h.engine.Advance(maximumQuietMs)
	if raw, err := os.ReadFile(h.targetINIPath); err != nil || string(raw) != ini+"2\n" {
		t.Fatalf("delayed watcher event after sync = %q, %v", raw, err)
	}

	triggerPersistContent(t, h, path+"\n"+namespace)
	h.engine.Advance(maximumQuietMs)
	if raw, err := os.ReadFile(h.targetINIPath); err != nil || string(raw) != ini+"1\n" {
		t.Fatalf("reordered aliases = %q, %v", raw, err)
	}
}

func TestSyncKeepsNewerModINI(t *testing.T) {
	t.Parallel()
	h := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	data, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.engine.appData = data
	writePersistFixture(t, h, "d3dx_user.ini", renderPersistD3dxUserINI([][2]string{{"Toggle", "1"}}))
	earlier := time.Now().Add(-time.Hour)
	if err := os.Chtimes(h.d3dxPath, earlier, earlier); err != nil {
		t.Fatal(err)
	}
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.engine.Stop)
	h.trigger([][2]string{{"Toggle", "1"}, {"Other", "2"}})
	importer := persistImporter{Key: "test", Folder: filepath.Dir(h.d3dxPath)}
	if err := h.engine.syncImporter(t.Context(), importer, nil); err != nil {
		t.Fatal(err)
	}
	h.engine.Stop()
	h.engine = newPersistEngine()
	h.engine.appData = data
	t.Cleanup(h.engine.Stop)
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	if err := h.engine.syncImporter(t.Context(), importer, nil); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(h.targetINIPath); err != nil || !strings.Contains(string(raw), "$Toggle = 0") {
		t.Fatalf("newer mod INI = %q, %v", raw, err)
	}
}

func TestSyncReconsidersSaveAfterQueuedRevisionChanges(t *testing.T) {
	t.Parallel()
	h := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.engine.Stop)
	h.trigger([][2]string{{"Toggle", "1"}})
	writePersistFixture(t, h, "Mods/Example/mod.ini", "; edited\n"+renderPersistTargetINI([][2]string{{"Toggle", "3"}}))
	writePersistFixture(t, h, "d3dx_user.ini", renderPersistD3dxUserINI([][2]string{{"Toggle", "4"}}))
	importer := persistImporter{Key: "test", Folder: filepath.Dir(h.d3dxPath)}
	if err := h.engine.syncImporter(t.Context(), importer, nil); err != nil {
		t.Fatal(err)
	}
	h.engine.Advance(maximumQuietMs)
	if raw, err := os.ReadFile(h.targetINIPath); err != nil || !strings.Contains(string(raw), "$Toggle = 4") {
		t.Fatalf("new save after edit = %q, %v", raw, err)
	}
}

func TestViewerReturnsCommittedChangesOnUserINIError(t *testing.T) {
	t.Parallel()
	h := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.engine.Stop)
	if err := os.Remove(h.d3dxPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(h.d3dxPath, 0o700); err != nil {
		t.Fatal(err)
	}
	result, err := h.engine.PersistStateToINI(h.targetINIPath, map[string]any{"Toggle": 2})
	if err == nil || !result.UserINISyncFailed || len(result.UpdatedVariables) != 1 ||
		result.UpdatedVariables[0] != "Toggle" {
		t.Fatalf("partial save = %+v, %v", result, err)
	}
}

func TestViewerRejectsReplacedModBeforeUserINISync(t *testing.T) {
	t.Parallel()
	h := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.engine.Stop)
	updates := map[string]string{"toggle": "3"}
	written, err := applyPersistUpdates(h.targetINIPath, updates, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(h.targetINIPath, h.targetINIPath+".old"); err != nil {
		t.Fatal(err)
	}
	writePersistFixture(t, h, "Mods/Example/mod.ini", written.doc.String())
	importer := persistImporter{Key: "test", Folder: filepath.Dir(h.d3dxPath)}
	if err := h.engine.saveViewerValues(importer, h.targetINIPath, written, updates); err == nil {
		t.Fatal("viewer accepted a replacement mod")
	}
	if raw, err := os.ReadFile(h.d3dxPath); err != nil || !strings.Contains(string(raw), "Toggle = 0") {
		t.Fatalf("replacement's saved value = %q, %v", raw, err)
	}
}

func TestViewerSaveOnlyChangesOwnedAliases(t *testing.T) {
	t.Parallel()
	h := createPersistHarness(t, nil)
	const ini = "namespace = Shared\n[Constants]\nglobal persist $A = 0\n"
	writePersistFixture(t, h, "Mods/Example/mod.ini", ini+"global persist $B = 0\n")
	writePersistFixture(t, h, "Mods/Copy/mod.ini", ini)
	const other = "[Constants]\n$\\Shared\\A = 1\n$\\Mods\\Copy\\mod.ini\\A = 2\n"
	writePersistFixture(t, h, "d3dx_user.ini", other+"$\\Mods\\Example\\mod.ini\\A = 3\n$\\Shared\\B = 4\n")
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.engine.Stop)
	if _, err := h.engine.PersistStateToINI(h.targetINIPath, map[string]any{"A": 5, "B": 6}); err != nil {
		t.Fatal(err)
	}
	want := other + "$\\Mods\\Example\\mod.ini\\A = 5\n$\\Shared\\B = 6\n"
	if raw, err := os.ReadFile(h.d3dxPath); err != nil || string(raw) != want {
		t.Fatalf("game settings after viewer save = %q, %v", raw, err)
	}
}

func TestPersistWatcherRevalidatesQueuedOwnership(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(*testing.T, *persistHarness)
	}{
		{
			name: "new duplicate",
			change: func(t *testing.T, harness *persistHarness) {
				t.Helper()
				writePersistFixture(
					t,
					harness,
					"Mods/Copy/mod.ini",
					"namespace = Creator\\Outfit\n[Constants]\nglobal persist $Toggle = 7\n",
				)
			},
		},
		{
			name: "changed namespace",
			change: func(t *testing.T, harness *persistHarness) {
				t.Helper()
				writePersistFixture(
					t,
					harness,
					"Mods/Example/mod.ini",
					"namespace = Other\n[Constants]\nglobal persist $Toggle = 0\n",
				)
			},
		},
		{
			name: "file replaced by identical copy",
			change: func(t *testing.T, harness *persistHarness) {
				t.Helper()
				raw, err := os.ReadFile(harness.targetINIPath)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(harness.targetINIPath, harness.targetINIPath+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(harness.targetINIPath, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "disabled during quiet window",
			change: func(t *testing.T, harness *persistHarness) {
				t.Helper()
				oldFolder := filepath.Dir(harness.targetINIPath)
				newFolder := filepath.Join(filepath.Dir(oldFolder), "DISABLED Example")
				if err := os.Rename(oldFolder, newFolder); err != nil {
					t.Fatal(err)
				}
				harness.targetINIPath = filepath.Join(newFolder, "mod.ini")
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			harness := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
			writePersistFixture(
				t,
				harness,
				"Mods/Example/mod.ini",
				"namespace = Creator\\Outfit\n[Constants]\nglobal persist $Toggle = 0\n",
			)
			if err := harness.start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(harness.engine.Stop)
			triggerPersistContent(t, harness, `$\Creator\Outfit\Toggle = 9`)

			test.change(t, harness)
			harness.engine.Advance(3_000)
			raw, err := os.ReadFile(harness.targetINIPath)
			if err != nil || !strings.Contains(string(raw), "$Toggle = 0") {
				t.Fatalf("queued update changed replaced target: %q, %v", raw, err)
			}
		})
	}
}

func TestPersistWatcherKeepsLaterUpdatesAfterAtomicWrite(t *testing.T) {
	t.Parallel()
	harness := createPersistHarness(t, [][2]string{{"Toggle", "0"}, {"Amount", "0"}})
	if err := harness.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(harness.engine.Stop)
	harness.trigger([][2]string{{"Toggle", "1"}, {"Amount", "0"}})
	harness.engine.Advance(1_000)
	harness.trigger([][2]string{{"Toggle", "1"}, {"Amount", "2"}})
	harness.engine.Advance(2_000)
	harness.engine.Advance(1_000)
	raw, err := os.ReadFile(harness.targetINIPath)
	if err != nil || !strings.Contains(string(raw), "$Toggle = 1") || !strings.Contains(string(raw), "$Amount = 2") {
		t.Fatalf("staggered updates = %q, %v", raw, err)
	}
}

func TestPersistWatcherDoesNotOverwriteAnExplicitSave(t *testing.T) {
	t.Parallel()
	harness := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	if err := harness.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(harness.engine.Stop)
	harness.trigger([][2]string{{"Toggle", "1"}})
	if _, err := harness.engine.PersistStateToINI(harness.targetINIPath, map[string]any{"Toggle": 2}); err != nil {
		t.Fatal(err)
	}
	harness.engine.Advance(3_000)
	raw, err := os.ReadFile(harness.targetINIPath)
	if err != nil || !strings.Contains(string(raw), "$Toggle = 2") {
		t.Fatalf("explicit save was overwritten by old queued state: %q, %v", raw, err)
	}
}

func TestPersistWatcherSupportsLinkedModsRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	external := t.TempDir()
	if err := os.Symlink(external, filepath.Join(root, "Mods")); err != nil {
		t.Skipf("directory symlink is unavailable: %v", err)
	}
	path := filepath.Join(external, "mod.ini")
	if err := os.WriteFile(path, []byte("[Constants]\nglobal persist $Toggle = 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	index, err := indexPersistTargets(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	target, err := index.resolve(`$\Mods\mod.ini\Toggle`)
	if err != nil || target == nil {
		t.Fatalf("linked target = %#v, %v", target, err)
	}
	if _, err := applyPersistUpdates(
		target.iniPath,
		map[string]string{"toggle": "2"},
		target,
		false,
	); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), "$Toggle = 2") {
		t.Fatalf("linked target content = %q, %v", raw, err)
	}
}

func TestPersistWatcherIgnoresNestedLinks(t *testing.T) {
	t.Parallel()
	harness := createPersistHarness(t, [][2]string{{"Toggle", "0"}})
	external := t.TempDir()
	path := filepath.Join(external, "mod.ini")
	input := "namespace = Shared\n[Constants]\nglobal persist $Toggle = 7\n"
	if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(filepath.Dir(harness.targetINIPath), "escape")); err != nil {
		t.Skipf("directory symlink is unavailable: %v", err)
	}
	if err := harness.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(harness.engine.Stop)
	triggerPersistContent(t, harness, `$\Shared\Toggle = 9`)
	harness.engine.Advance(3_000)
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != input {
		t.Fatalf("linked INI changed: %q, %v", raw, err)
	}
}

func TestPersistWatcherWritesTimeDrivenVariablesOnlyOnceSettled(t *testing.T) {
	t.Parallel()

	// $anime_state depends on time only through a condition on a counter that
	// another INI advances, and $glow through a variable of that other INI.
	// $step is assigned in a command list that only a time condition runs.
	// $menu is assigned every frame as well, but only from cursor input.
	harness := createPersistHarness(t, nil)
	writePersistFixture(t, harness, "Mods/Example/mod.ini", strings.Join([]string{
		"[Constants]",
		"global persist $anime_state = 0",
		"global persist $menu = 0",
		"global persist $step = 0",
		"global $loop = 0",
		"[Present]",
		"local $dt = time - $ts",
		"$ts = time",
		"if $anime_state == 0 && $loop > 50",
		"\t$anime_state = 1",
		"endif",
		"if cursor_x > 0.5 && $clicked == 1",
		"\t$menu = 1 - $menu",
		"endif",
		"if time > $next",
		"	run = CommandListStep",
		"endif",
		`post run = CommandList\Parts\Advance`,
		"[CommandListStep]",
		"$step = $step + 1",
		"",
	}, "\r\n"))
	partsPath := filepath.Join(filepath.Dir(harness.targetINIPath), "parts.ini")
	writePersistFixture(t, harness, "Mods/Example/parts.ini", strings.Join([]string{
		"namespace = Parts",
		"[Constants]",
		"global persist $glow = 0",
		"global persist $path_glow = 0",
		"[CommandListAdvance]",
		`$frame = $frame + 23 * $\Mods\Example\mod.ini\dt`,
		"if $frame > 60",
		`	$\Mods\Example\mod.ini\loop = $\Mods\Example\mod.ini\loop + 1`,
		"endif",
		"$glow = $frame % 2",
		"$path_glow = $frame % 2",
		"",
	}, "\n"))
	if err := harness.start(); err != nil {
		t.Fatal(err)
	}
	trigger := func(animeState string) {
		t.Helper()
		triggerPersistContent(t, harness, strings.Join([]string{
			`$\Mods\Example\mod.ini\anime_state = ` + animeState,
			`$\Mods\Example\mod.ini\menu = 1`,
			`$\Mods\Example\mod.ini\step = 1`,
			`$\Parts\glow = 1`,
			`$\Mods\Example\parts.ini\path_glow = 1`,
		}, "\n"))
	}
	expect := func(path string, want ...string) {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, declaration := range want {
			if !strings.Contains(strings.ReplaceAll(string(raw), "\r\n", "\n"), "global persist "+declaration+"\n") {
				t.Errorf("%s is missing %q: %s", filepath.Base(path), declaration, raw)
			}
		}
	}

	trigger("2")
	harness.engine.Advance(initialQuietMs)
	expect(harness.targetINIPath, "$anime_state = 0", "$menu = 1", "$step = 0")
	expect(partsPath, "$glow = 0", "$path_glow = 0")

	// The animation keeps cycling while $glow has settled.
	for _, animeState := range []string{"0", "1", "2"} {
		trigger(animeState)
		harness.engine.Advance(timeDrivenSettleMs / 2)
	}
	expect(harness.targetINIPath, "$anime_state = 0")
	expect(partsPath, "$glow = 1", "$path_glow = 1")

	harness.engine.Advance(timeDrivenSettleMs)
	expect(harness.targetINIPath, "$anime_state = 2")
}

func writePersistFixture(t *testing.T, harness *persistHarness, relative, content string) {
	t.Helper()
	path := filepath.Join(filepath.Dir(harness.d3dxPath), filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func triggerPersistContent(t *testing.T, harness *persistHarness, constants string) {
	t.Helper()
	if err := os.WriteFile(harness.d3dxPath, []byte("[Constants]\n"+constants+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	harness.onModify()
}
