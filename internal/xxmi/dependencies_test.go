package xxmi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDependencyLaunchAndRestore(t *testing.T) {
	ctx := t.Context()
	const key = "ZZMI"
	service, cfg := newImporterDiagnosticsTestService(
		t,
		key,
		"[Include]\ninclude_recursive = Mods\nexclude_recursive = DISABLED*\n",
		func(cfg *ImporterConfig) { cfg.SetSkipD3D11Switch(key, true) },
	)
	writeTestFile(t, filepath.Join(cfg.ImporterFolder, "Core", "ZZMI", "main.ini"), []byte("global $version = 1.231\n"))
	id := dependencyIdentity(key, cfg)
	decl := signedDeclaration{
		Tag:    "v1.2.3.1",
		Asset:  "ZZMI-PACKAGE-v1.2.3.1.zip",
		Digest: hashBytes([]byte("importer")),
		Bundle: []byte("{}"),
	}
	path, err := service.declarationPath(id)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(decl)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, encoded)
	const rabbit = "namespace = RabbitFX\n[CommandListRun]\n"
	const helper = "namespace = common_time\n[Constants]\nglobal $delta = 0\n"
	const kat = "namespace = KatMatcapFX\n[CommandListSetParams]\n"
	archive := writeXXMITestZip(
		t,
		map[string]string{
			"RabbitFX/RabbitFX.ini": rabbit, "KatMatcapFX v1.3/KatMatcapFX.ini": kat,
			"RabbitFX/time.ini": helper, "KatMatcapFX v1.3/time.ini": helper,
		},
	)
	manifest := []byte(
		`{"schema":1,"component":"deps:ZZMI","source":"myparsleycat","version":"1.0.0","asset":"ZZMI-DEPS-v1.0.0.zip","packages":[{"id":"rabbitfx","name":"RabbitFX","apis":["dx11","dx12"]},{"id":"katmatcapfx","name":"KatMatcapFX v1.3","apis":["dx12"]}]}`,
	)
	service.verifyProvenance = func(_ context.Context, c provenanceClaim, _ []json.RawMessage, trust trustSource) (json.RawMessage, error) {
		if trust != trustOffline || c.asset != decl.Asset || c.version != id.Version {
			t.Fatal("cached release did not use its offline proof")
		}
		if len(c.subjects) > 1 {
			for name, data := range map[string][]byte{dependencyManifest: manifest, "ZZMI-DEPS-v1.0.0.zip": archive} {
				digest := sha256.Sum256(data)
				if !bytes.Equal(c.subjects[name], digest[:]) {
					t.Fatalf("wrong release subject %s", name)
				}
			}
		}
		return decl.Bundle, nil
	}
	root, err := service.cacheRoot()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "dependencies", hashBytes([]byte(id.Component+"\x00"+id.Source+"\x00"+id.Version)))
	descriptor, err := json.Marshal(dependencyRelease{manifest, hashBytes(archive)})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "release.json"), descriptor)
	writeTestFile(t, filepath.Join(dir, "ZZMI-DEPS-v1.0.0.zip"), archive)
	mods := filepath.Join(cfg.ImporterFolder, "Mods")
	t.Run("enable with missing Mods folder", func(t *testing.T) {
		if err := service.SetImporterDependency(ctx, key, "dx12", "rabbitfx", true); err != nil {
			t.Fatal(err)
		}
		assertFile(t, filepath.Join(mods, dependencyFolder, "RabbitFX", "RabbitFX.ini"), rabbit)
		if err := service.SetImporterDependency(ctx, key, "dx12", "rabbitfx", false); err != nil {
			t.Fatal(err)
		}
		if err := service.SaveImporterConfig(ctx, key, cfg); err != nil {
			t.Fatal(err)
		}
	})
	original := filepath.Join(mods, "My mod", "library", "RabbitFX.ini")
	inactive := filepath.Join(mods, "DISABLED backup", "RabbitFX.ini")
	const legacy = rabbit + "; Original version\n"
	writeTestFile(t, original, []byte(legacy))
	writeTestFile(t, filepath.Join(filepath.Dir(original), "README.txt"), []byte("Usage"))
	writeTestFile(t, filepath.Join(filepath.Dir(original), "DISABLED", "Settings.ini"), []byte("[Constants]\n"))
	writeTestFile(t, inactive, []byte(rabbit))
	shared := filepath.Join(mods, "Utils", "clock.ini")
	writeTestFile(t, shared, []byte(helper))
	writeTestFile(
		t,
		filepath.Join(mods, "My mod", "main.ini"),
		[]byte("[Present]\nrun = CommandList\\KatMatcapFX\\SetParams\n"),
	)
	originalKat := filepath.Join(mods, "Misc", "Old effects", "setup.ini")
	t.Run("installed without references and referenced without installation", func(t *testing.T) {
		var offered []DependencyPrompt
		err := service.prepareDependencies(
			ctx,
			key,
			cfg,
			func(_ context.Context, items []DependencyPrompt) (map[string]bool, error) {
				offered = items
				return nil, nil
			},
			func(s string) { t.Fatal(s) },
		)
		if err != nil || len(offered) != 1 || offered[0].ID != "rabbitfx" ||
			!slices.Equal(offered[0].Paths, []string{filepath.Join("My mod", "library")}) {
			t.Fatalf("expected only the installed library, got %v, error %v", offered, err)
		}
	})
	writeTestFile(t, originalKat, []byte(kat))
	t.Run("disabled during prompt", func(t *testing.T) {
		if err := service.DisableImporter(ctx, key); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := service.SaveImporterConfig(ctx, key, cfg); err != nil {
				t.Error(err)
			}
		}()
		if err := service.saveDependencyAnswers(ctx, key, cfg, id, map[string]bool{"rabbitfx": true}); err == nil {
			t.Fatal("saved a stale answer on a disabled importer")
		}
	})
	ask := func(_ context.Context, items []DependencyPrompt) (map[string]bool, error) {
		if len(items) != 2 || items[0].ID != "rabbitfx" || items[1].ID != "katmatcapfx" ||
			!slices.Equal(items[0].Paths, []string{filepath.Join("My mod", "library")}) {
			t.Fatalf("unexpected offer: %+v", items)
		}
		return map[string]bool{"rabbitfx": true, "katmatcapfx": false}, nil
	}
	if err := service.prepareDependencies(ctx, key, cfg, ask, func(s string) { t.Fatal(s) }); err != nil {
		t.Fatal(err)
	}
	cfg, err = service.GetImporterConfig(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	managed := filepath.Join(mods, "nhd-deps", "RabbitFX", "RabbitFX.ini")
	assertFile(t, managed, rabbit)
	assertFile(t, originalKat, kat)
	assertFile(t, filepath.Join(mods, "My mod", "DISABLED library", "RabbitFX.ini"), legacy)
	if _, err := os.Stat(filepath.Join(mods, "nhd-deps", "KatMatcapFX v1.3")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("declined dependency present: %v", err)
	}
	t.Run("saving an older settings draft preserves dependency choices", func(t *testing.T) {
		draft := cfg
		draft.Dependencies = nil
		if err := service.SaveImporterConfigWithLibraries(ctx, key, draft, nil); err != nil {
			t.Fatal(err)
		}
		saved, err := service.GetImporterConfig(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if on, decided := saved.Dependencies["dx12"]["katmatcapfx"]; !decided || on ||
			!saved.Dependencies["dx12"]["rabbitfx"] {
			t.Fatalf("lost selection %v", saved.Dependencies)
		}
		assertFile(t, managed, rabbit)
	})
	t.Run("unchanged and rejected Mods locations preserve the installation", func(t *testing.T) {
		if _, err := service.SetImporterModFolder(ctx, key, mods); err != nil {
			t.Fatal(err)
		}
		assertFile(t, managed, rabbit)
		if _, err := service.SetImporterModFolder(
			ctx,
			key,
			filepath.Join(mods, "invalid"),
		); !errors.Is(
			err,
			errModFolderInvalidTarget,
		) {
			t.Fatal(err)
		}
		assertFile(t, managed, rabbit)
		target := t.TempDir()
		writeTestFile(t, filepath.Join(target, "occupied.ini"), []byte("[Present]"))
		if _, err := service.SetImporterModFolder(ctx, key, target); !errors.Is(err, errModFolderTargetNotEmpty) {
			t.Fatal(err)
		}
		assertFile(t, managed, rabbit)
	})
	t.Run("canceled release restores missing dependencies before a folder move", func(t *testing.T) {
		if err := os.Remove(managed); err != nil {
			t.Fatal(err)
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		target := filepath.Join(t.TempDir(), "Mods")
		if _, err := service.moveImporterMods(canceled, key, cfg, mods, target); !errors.Is(err, context.Canceled) {
			t.Fatalf("move: %v", err)
		}
		assertFile(t, managed, rabbit)
		if _, err := os.Stat(target); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("move continued after cancellation: %v", err)
		}
	})
	before, err := os.Stat(managed)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, managed, bytes.Repeat([]byte("x"), len(rabbit)))
	if err := os.Chtimes(managed, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(mods, "nhd-deps", "extra.ini")
	writeTestFile(t, extra, []byte("changed"))
	noPrompt := func(context.Context, []DependencyPrompt) (map[string]bool, error) {
		t.Fatal("previous answers were lost")
		return nil, nil
	}
	if err := service.prepareDependencies(ctx, key, cfg, noPrompt, func(s string) { t.Fatal(s) }); err != nil {
		t.Fatal(err)
	}
	assertFile(t, managed, rabbit)
	if _, err := os.Stat(extra); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("extra file survived repair: %v", err)
	}
	managedKat := filepath.Join(mods, "nhd-deps", "KatMatcapFX v1.3", "KatMatcapFX.ini")

	snapshot := service.processSnapshot
	service.processSnapshot = func(context.Context) (map[string]bool, error) {
		return map[string]bool{"zenlesszonezero.exe": true}, nil
	}
	t.Run("full release checks game before removing exclusions", func(t *testing.T) {
		if err := service.client.AppState.Upsert(ctx, defenderImporterPrefix+key, cfg.ImporterFolder, ""); err != nil {
			t.Fatal(err)
		}
		remove := service.defender.removeImporter
		defer func() { service.defender.removeImporter = remove }()
		cleanupErr := errors.New("cleanup failed")
		service.defender.removeImporter = func(context.Context, string) error { return cleanupErr }
		disable := func(ctx context.Context) error { return service.DisableImporter(ctx, key) }
		for name, run := range map[string]func(context.Context) error{
			"disable":  disable,
			"update":   func(ctx context.Context) error { return service.withUpdateRollback(ctx, []string{key}, disable) },
			"external": func(ctx context.Context) error { return service.SetLauncherMode(ctx, LauncherExternal) },
			"reset":    service.ResetBuiltinRuntime,
		} {
			if err := run(ctx); err == nil || err.Error() != "XXMI_GAME_RUNNING" {
				t.Errorf("%s: %v", name, err)
			}
		}

		running := service.processSnapshot
		defer func() { service.processSnapshot = running }()
		service.processSnapshot = snapshot
		if err := disable(ctx); !errors.Is(err, cleanupErr) {
			t.Fatalf("disable: %v", err)
		}
		assertFile(t, managed, rabbit)
		assertFile(t, filepath.Join(mods, "My mod", "DISABLED library", "RabbitFX.ini"), legacy)
		if err := service.client.AppState.Delete(ctx, defenderImporterPrefix+key); err != nil {
			t.Fatal(err)
		}
	})
	if err := service.SetImporterDependency(ctx, key, "dx12", "katmatcapfx", true); err != nil {
		t.Fatal(err)
	}
	assertFile(t, managedKat, kat)
	t.Run("shared managed helper loads once", func(t *testing.T) {
		var active int
		for _, name := range []string{"RabbitFX", "KatMatcapFX v1.3"} {
			if _, err := os.Stat(filepath.Join(mods, dependencyFolder, name, "time.ini")); err == nil {
				active++
			} else if !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
		}
		if active != 1 {
			t.Fatalf("active shared INIs = %d, want 1", active)
		}
		if err := service.SetImporterDependency(ctx, key, "dx12", "katmatcapfx", false); err != nil {
			t.Fatal(err)
		}
		assertFile(t, filepath.Join(filepath.Dir(managed), "time.ini"), helper)
		if err := service.SetImporterDependency(ctx, key, "dx12", "katmatcapfx", true); err != nil {
			t.Fatal(err)
		}
	})
	if err := service.SetImporterDependency(ctx, key, "dx12", "rabbitfx", false); err != nil {
		t.Fatal(err)
	}
	assertFile(t, original, legacy)
	assertFile(t, filepath.Join(mods, "Utils", "DISABLED clock.ini"), helper)
	assertFile(t, filepath.Join(filepath.Dir(managedKat), "time.ini"), helper)
	assertFile(t, managedKat, kat)
	t.Run("concurrent settings change", func(t *testing.T) {
		verify := service.verifyProvenance
		defer func() { service.verifyProvenance = verify }()
		service.verifyProvenance = func(ctx context.Context, claim provenanceClaim, bundles []json.RawMessage, trust trustSource) (json.RawMessage, error) {
			if err := service.client.XXMIImporters.IncrementLaunchCount(ctx, key); err != nil {
				t.Fatal(err)
			}
			return verify(ctx, claim, bundles, trust)
		}
		if err := service.SetImporterDependency(ctx, key, "dx12", "rabbitfx", true); err == nil {
			t.Fatal("stale dependency selection was accepted")
		}
		assertFile(t, original, legacy)
		assertFile(t, managedKat, kat)
		if _, err := os.Stat(managed); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("rejected dependency still active: %v", err)
		}
	})
	if err := service.SetImporterDependency(ctx, key, "dx12", "rabbitfx", true); err != nil {
		t.Fatal(err)
	}
	assertFile(t, managed, rabbit)
	assertFile(t, filepath.Join(mods, "My mod", "DISABLED library", "RabbitFX.ini"), legacy)
	service.processSnapshot = snapshot
	cfg, err = service.GetImporterConfig(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Dependencies["dx12"]["rabbitfx"] || !cfg.Dependencies["dx12"]["katmatcapfx"] {
		t.Fatalf("lost a selection while toggling: %v", cfg.Dependencies)
	}

	embedded := filepath.Join(mods, "Mixed", "main.ini")
	const mixed = "namespace = RabbitFX\n[TextureOverrideBody]\nhash = 12345678\n"
	writeTestFile(t, embedded, []byte(mixed))
	var warnings []string
	if err := service.prepareDependencies(
		ctx,
		key,
		cfg,
		nil,
		func(s string) { warnings = append(warnings, s) },
	); err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 1 {
		t.Fatalf("expected one conflict, got %v", warnings)
	}
	assertFile(t, embedded, mixed)
	assertFile(t, original, legacy)
	assertFile(t, managedKat, kat)
	if _, err := os.Stat(managed); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("blocked copy still active: %v", err)
	}
	if err := os.Remove(embedded); err != nil {
		t.Fatal(err)
	}
	if err := service.prepareDependencies(ctx, key, cfg, noPrompt, func(s string) { t.Fatal(s) }); err != nil {
		t.Fatal(err)
	}
	assertFile(t, managed, rabbit)
	t.Run("provider added while deferring", func(t *testing.T) {
		delete(cfg.Dependencies["dx12"], "katmatcapfx")
		if err := service.SaveImporterConfig(ctx, key, cfg); err != nil {
			t.Fatal(err)
		}
		defer func() {
			cfg.SetDependency(key, "katmatcapfx", true)
			if err := service.SaveImporterConfig(ctx, key, cfg); err != nil {
				t.Error(err)
			}
		}()
		defer func() {
			if err := os.Remove(embedded); err != nil {
				t.Error(err)
			}
		}()
		if err := service.prepareDependencies(
			ctx,
			key,
			cfg,
			func(context.Context, []DependencyPrompt) (map[string]bool, error) {
				writeTestFile(t, embedded, []byte(mixed))
				return nil, nil
			},
			func(string) {},
		); err != nil {
			t.Fatal(err)
		}
		assertFile(t, original, legacy)
		if _, err := os.Stat(managed); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("new provider conflicted with active managed copy")
		}
	})
	if err := service.prepareDependencies(ctx, key, cfg, noPrompt, func(s string) { t.Fatal(s) }); err != nil {
		t.Fatal(err)
	}
	t.Run("rejected update", func(t *testing.T) {
		cfg.SetDependency(key, "rabbitfx", false)
		err := service.withUpdateRollback(ctx, []string{key}, func(ctx context.Context) error {
			if err := service.SaveImporterConfig(ctx, key, cfg); err != nil {
				return err
			}
			return service.client.XXMIImporters.IncrementLaunchCount(ctx, key)
		})
		if err == nil {
			t.Fatal("stale update was committed")
		}
		assertFile(t, managed, rabbit)
		assertFile(t, filepath.Join(mods, "My mod", "DISABLED library", "RabbitFX.ini"), legacy)
	})
	for _, batch := range []bool{true, false} {
		name := "direct"
		if batch {
			name = "compatibility update"
		}
		t.Run(name, func(t *testing.T) {
			cfg.SetDependency(key, "rabbitfx", false)
			verify := service.verifyProvenance
			service.verifyProvenance = func(_ context.Context, _ provenanceClaim, _ []json.RawMessage, _ trustSource) (json.RawMessage, error) {
				t.Fatal("turning off a dependency accessed the release")
				return nil, nil
			}
			defer func() { service.verifyProvenance = verify }()
			save := func(ctx context.Context) error { return service.SaveImporterConfig(ctx, key, cfg) }
			if batch {
				if err := service.withUpdateRollback(ctx, []string{key}, save); err != nil {
					t.Fatal(err)
				}
			} else if err := save(ctx); err != nil {
				t.Fatal(err)
			}
			assertFile(t, original, legacy)
			assertFile(t, inactive, rabbit)
			assertFile(t, managedKat, kat)
			if _, err := os.Stat(managed); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("managed file still active: %v", err)
			}
		})
		if batch {
			cfg.SetDependency(key, "rabbitfx", true)
			if err := service.SaveImporterConfig(ctx, key, cfg); err != nil {
				t.Fatal(err)
			}
			if err := service.prepareDependencies(ctx, key, cfg, noPrompt, func(s string) { t.Fatal(s) }); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, op := range []string{"external", "reset"} {
		t.Run(op, func(t *testing.T) {
			cfg.SetDependency(key, "rabbitfx", true)
			if err := service.SaveImporterConfig(ctx, key, cfg); err != nil {
				t.Fatal(err)
			}
			if err := service.prepareDependencies(ctx, key, cfg, noPrompt, func(s string) { t.Fatal(s) }); err != nil {
				t.Fatal(err)
			}
			assertFile(t, managed, rabbit)
			if op == "external" {
				if err := service.SetLauncherMode(ctx, LauncherExternal); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := service.SetLauncherMode(ctx, LauncherBuiltin); err != nil {
						t.Error(err)
					}
				}()
			} else if err := service.ResetBuiltinRuntime(ctx); err != nil {
				t.Fatal(err)
			}
			assertFile(t, original, legacy)
			assertFile(t, inactive, rabbit)
			assertFile(t, shared, helper)
			if _, err := os.Stat(filepath.Join(mods, dependencyFolder)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("managed folder still active: %v", err)
			}
		})
	}
}

func TestDependencyRepairDoesNotFollowJunction(t *testing.T) {
	root, err := openInstallRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	outside := t.TempDir()
	writeTestFile(t, filepath.Join(outside, "extra.ini"), []byte("original"))
	if err := createJunction(filepath.Join(root.path, "link"), outside); err != nil {
		t.Fatal(err)
	}
	if _, err := dependencyTreeMatches(t.Context(), root, nil); !errors.Is(err, errInstallReparsePoint) {
		t.Fatalf("linked subtree: %v", err)
	}
	assertFile(t, filepath.Join(outside, "extra.ini"), "original")
}

func TestDependencyMixedINI(t *testing.T) {
	const lib = "namespace = RabbitFX\n[CommandListRun]\n[CommandListSetTextures]\n[ShaderRegexMain]\n"
	const merged = lib + "[TextureOverrideCharacterBody]\nhash = 12345678\n"
	pkg := DependencyPackage{ID: "rabbitfx", Name: "RabbitFX"}
	files := map[string][]byte{filepath.Join(pkg.Name, "RabbitFX.ini"): []byte(lib)}
	for _, tc := range []struct {
		name, file, content, disable string
	}{
		{"appended character sections", "RabbitFX.ini", merged, ""},
		{"mixed line endings", "RabbitFX.ini", "namespace = RabbitFX\r\n[CommandListRun]\r\nrun = CommandListRun\n[TextureOverrideBody]\nhash = 1234\n", ""},
		{"case insensitive filename", "rabbitfx.ini", lib, "bundle"},
		{"renamed legacy INI", "old.ini", "namespace = RabbitFX\n[CommandListRun]\n[ShaderRegexDiffuse.Pattern]\n", "bundle"},
		{"individual INI", "RabbitFX.ini", lib, filepath.Join("bundle", "RabbitFX.ini")},
		{"namespace only", "other.ini", "namespace = RabbitFX\n[Present]\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			folder := t.TempDir()
			writeTestFile(t, filepath.Join(folder, "d3dx.ini"), []byte("[Include]\nexclude_recursive = DISABLED*\n"))
			mods := filepath.Join(folder, "Mods")
			root, err := ensureInstallRoot(mods)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			path := filepath.Join("bundle", tc.file)
			writeTestFile(t, filepath.Join(mods, path), []byte(tc.content))
			if tc.disable == path {
				writeTestFile(t, filepath.Join(mods, "bundle", "other.ini"), []byte("[Present]\n"))
			}
			index, err := indexDependencyFiles(map[string]map[string][]byte{pkg.ID: files})
			if err != nil {
				t.Fatal(err)
			}
			scan, err := scanDependencies(t.Context(), folder, index)
			if err != nil {
				t.Fatal(err)
			}
			matches, err := scan.copies(root, pkg.ID, nil)
			copies, blocked := matches.paths(), matches.blocked
			if err != nil {
				t.Fatal(err)
			}
			if tc.disable == "" {
				if blocked != path || len(copies) != 0 {
					t.Fatalf("mixed INI was disabled: %v, conflict %q", copies, blocked)
				}
				return
			}
			if blocked != "" || !slices.Equal(copies, []string{tc.disable}) {
				t.Fatalf("standalone library: %v, conflict %q", copies, blocked)
			}

			id, err := dependencyFileID(root, tc.disable)
			if err != nil {
				t.Fatal(err)
			}
			to := filepath.Join(filepath.Dir(tc.disable), "DISABLED "+filepath.Base(tc.disable))
			move := dependencyMove{tc.disable, to, id}
			writeTestFile(t, filepath.Join(mods, path), []byte(merged))
			if err := move.apply(root, matches.inis[tc.disable]); err == nil {
				t.Fatalf("disabled %s after a character section was added", tc.disable)
			}
			assertFile(t, filepath.Join(mods, path), merged)
		})
	}
}

func TestDependencyRepackedLibrary(t *testing.T) {
	folder := t.TempDir()
	mods := filepath.Join(folder, "Mods")
	writeTestFile(t, filepath.Join(folder, "d3dx.ini"), []byte("[Include]\nexclude_recursive = DISABLED*\n"))
	pkg := DependencyPackage{ID: "material_library", Name: "Material Library"}
	const namespace = "namespace = global\\FinishFX\n"
	const library = namespace + "[CommandListSetParams]\n[ShaderRegexMatcap]\n"
	files := map[string][]byte{filepath.Join(pkg.Name, "KatMatcapFX.ini"): []byte(library)}
	dir := filepath.Join("Outfit", "Effects")
	provider := filepath.Join(dir, "Matcap v1.ini")
	shader := filepath.Join(dir, "Shaders", "filter.ini")
	writeTestFile(t, filepath.Join(mods, provider), []byte("condition = 1\n"+namespace+"[CommandListSetParams]\n"))
	writeTestFile(t, filepath.Join(mods, shader), []byte(namespace+"[ShaderRegexMatcap]\n"))
	writeTestFile(t, filepath.Join(mods, dir, "Shaders", "preview.png"), []byte("preview"))
	writeTestFile(t, filepath.Join(mods, dir, "outfit.ini"), []byte("[TextureOverrideBody]\nhash = 12345678\n"))
	writeTestFile(t, filepath.Join(mods, dir, "other.ini"), []byte("namespace = KatFXMatcap\n[CommandListSetParams]\n"))
	index, err := indexDependencyFiles(map[string]map[string][]byte{pkg.ID: files})
	if err != nil {
		t.Fatal(err)
	}
	scan, err := scanDependencies(t.Context(), folder, index)
	if err != nil {
		t.Fatal(err)
	}
	root, err := openInstallRoot(mods)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	matches, err := scan.copies(root, pkg.ID, nil)
	paths, blocked := matches.paths(), matches.blocked
	if err != nil || blocked != "" || !slices.Equal(paths, []string{provider, shader}) {
		t.Fatalf("expected only the two library INIs, got %v, conflict %q, error %v", paths, blocked, err)
	}
}

func TestDependencyRollbackDoesNotReplaceUserFiles(t *testing.T) {
	dir := t.TempDir()
	root, err := openInstallRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	original := filepath.Join(dir, "library.ini")
	disabled := filepath.Join(dir, "DISABLED library.ini")
	writeTestFile(t, original, []byte("original"))
	id, err := dependencyFileID(root, "library.ini")
	if err != nil {
		t.Fatal(err)
	}
	move := dependencyMove{"library.ini", "DISABLED library.ini", id}
	path := filepath.Join(t.TempDir(), "record.json")
	missing := dependencyMove{From: "gone.ini", To: "DISABLED gone.ini", Identity: "gone"}
	state := dependencyState{Root: dir, Importer: "ZZMI", Pending: []dependencyMove{move, missing}}
	if err := state.save(path); err != nil {
		t.Fatal(err)
	}
	if err := move.apply(root, nil); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, original, []byte("new file"))
	if err := state.recover(root, path); !errors.Is(err, fs.ErrExist) {
		t.Fatal("expected a restore conflict")
	}
	assertFile(t, original, "new file")
	assertFile(t, disabled, "original")
	if err := os.Remove(original); err != nil {
		t.Fatal(err)
	}
	if err := state.recover(root, path); err != nil {
		t.Fatal(err)
	}
	assertFile(t, original, "original")
}

func TestDependencyRendererOffer(t *testing.T) {
	source := dependencySource{dependencyCatalog: dependencyCatalog{Packages: []DependencyPackage{
		{ID: "legacy", APIs: []string{"dx11"}},
		{ID: "modern", APIs: []string{"dx12"}},
		{ID: "vk", APIs: []string{"vulkan"}},
	}}}
	cfg := ImporterConfig{SkipD3D11Switch: true}
	for key, want := range map[string][]string{"WWMI": {"modern", "vk"}, "ZZMI": {"modern"}, "EFMI": {"modern", "vk"}, "GIMI": {"legacy"}} {
		var got []string
		for _, pkg := range source.supported(cfg.DependencyRenderer(key)) {
			got = append(got, pkg.ID)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", key, got, want)
		}
	}
}

func TestDependencyCompanion(t *testing.T) {
	folder := t.TempDir()
	mods := filepath.Join(folder, "Mods")
	writeTestFile(t, filepath.Join(folder, "d3dx.ini"), []byte("[Include]\nexclude_recursive = DISABLED*\n"))
	root, err := ensureInstallRoot(mods)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	pkg := DependencyPackage{ID: "shader_tools", Name: "RabbitFX"}
	packages := []DependencyPackage{pkg}
	clock := []byte("namespace = time\n[Constants]\nglobal $deltaTime = 0\n")
	lib := []byte("namespace = RabbitFX\n[CommandListRun]\n")
	list := []byte("[Present]\nrun = CommandList\\RabbitFX\\Run\n")
	files := map[string][]byte{
		filepath.Join(pkg.Name, "deltaTime.ini"):  clock,
		filepath.Join(pkg.Name, "RabbitFX.ini"):   lib,
		filepath.Join(pkg.Name, "IgnoreList.ini"): list,
	}
	rel := filepath.Join("shared", "deltaTime.ini")
	renamed := filepath.Join("shared", "clock.ini")
	writeTestFile(t, filepath.Join(mods, rel), bytes.ReplaceAll(clock, []byte("\n"), []byte("\r\n")))
	writeTestFile(t, filepath.Join(mods, renamed), clock)
	writeTestFile(t, filepath.Join(mods, "shared", "timer.ini"), []byte("namespace = time\n[Present]\n"))
	writeTestFile(t, filepath.Join(mods, "shared", "character.ini"), []byte("[Present]\n"))
	index, err := indexDependencyFiles(map[string]map[string][]byte{pkg.ID: files})
	if err != nil {
		t.Fatal(err)
	}
	scan, err := scanDependencies(t.Context(), folder, index)
	if err != nil {
		t.Fatal(err)
	}
	matches, err := scan.copies(root, pkg.ID, nil)
	paths, blocked := matches.paths(), matches.blocked
	if err != nil || blocked != "" || !slices.Equal(paths, []string{renamed, rel}) {
		t.Errorf("companion copy: %v %s %v", paths, blocked, err)
	}
	if prompts, err := scan.prompts(t.Context(), root, packages); err != nil || len(prompts) != 0 {
		t.Fatalf("offered a dependency for a helper alone: %v", prompts)
	}
	writeTestFile(t, filepath.Join(mods, "mod", "RabbitFX.ini"), lib)
	writeTestFile(t, filepath.Join(mods, "library", "RabbitFX.ini"), lib)
	writeTestFile(t, filepath.Join(mods, "library", "IgnoreList.ini"), list)
	writeTestFile(
		t,
		filepath.Join(mods, "library", "extras", "exceptions.ini"),
		bytes.ReplaceAll(list, []byte("\n"), []byte("\r\n")),
	)
	consumer := filepath.Join("mod", "IgnoreList.ini")
	writeTestFile(t, filepath.Join(mods, consumer), append(list, []byte("[TextureOverrideBody]\nhash = 1234\n")...))
	scan, err = scanDependencies(t.Context(), folder, index)
	if err != nil {
		t.Fatal(err)
	}
	prompts, err := scan.prompts(t.Context(), root, packages)
	if err != nil || len(prompts) != 1 || !slices.Equal(prompts[0].Paths, []string{"library", "mod"}) {
		t.Errorf("expected only provider locations: %v", prompts)
	}
	matches, err = scan.copies(root, pkg.ID, nil)
	paths, blocked = matches.paths(), matches.blocked
	if err != nil || blocked != "" || slices.Contains(paths, consumer) ||
		!slices.Contains(paths, filepath.Join("library", "extras", "exceptions.ini")) {
		t.Fatalf("companion detection: %v %s %v", paths, blocked, err)
	}
}

func TestDependencySeparateCopiesRestore(t *testing.T) {
	ctx := t.Context()
	folder := t.TempDir()
	root, err := ensureInstallRoot(filepath.Join(folder, "Mods"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	writeTestFile(t, filepath.Join(folder, "d3dx.ini"), []byte("[Include]\nexclude_recursive = DISABLED*\n"))
	path := filepath.Join(folder, "state.json")
	pkg := DependencyPackage{ID: "effects", Name: "Effects"}
	const lib = "namespace = Effects\n[CommandListRun]\n"
	index, err := indexDependencyFiles(map[string]map[string][]byte{pkg.ID: {"Effects/main.ini": []byte(lib)}})
	if err != nil {
		t.Fatal(err)
	}
	state := dependencyState{Root: root.path, Importer: "ZZMI"}
	dir := filepath.Join(root.path, "Bundle")
	extra := filepath.Join(dir, "preview.png")
	writeTestFile(t, extra, []byte("preview"))
	for _, name := range []string{"first.ini", "second.ini"} {
		writeTestFile(t, filepath.Join(dir, name), []byte(lib))
		scan, err := scanDependencies(ctx, folder, index)
		if err != nil {
			t.Fatal(err)
		}
		next, err := state.beginReconcile(
			ctx,
			root,
			path,
			"DISABLED ",
			scan,
			[]DependencyPackage{pkg},
			map[string]bool{pkg.ID: true},
		)
		if err != nil {
			t.Fatal(err)
		}
		if err := state.finish(root, path, next); err != nil {
			t.Fatal(err)
		}
		state = next
		if name == "first.ini" {
			if err := os.Remove(extra); err != nil {
				t.Fatal(err)
			}
		}
	}
	next, err := state.beginRelease(ctx, root, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.finish(root, path, next); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(dir, "first.ini"), lib)
	assertFile(t, filepath.Join(dir, "second.ini"), lib)
}
