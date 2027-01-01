package mod

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/platform"
)

type testToggleLockLink struct {
	states          []gamelink.State
	locks           map[gamelink.SessionID][]string
	dropNextReply   bool
	failNextRequest bool
}

func (l *testToggleLockLink) States() []gamelink.State { return l.states }

func (l *testToggleLockLink) RequestSession(
	_ context.Context, session gamelink.SessionID, message gamelink.Message,
) (gamelink.Message, error) {
	switch m := message.(type) {
	case gamelink.SetToggleLock:
		if l.failNextRequest {
			l.failNextRequest = false
			return nil, gamelink.ErrNotConnected
		}
		if m.Locked {
			l.locks[session] = append(l.locks[session], m.Directory)
		} else {
			l.locks[session] = slices.DeleteFunc(
				l.locks[session],
				func(directory string) bool { return directory == m.Directory },
			)
		}
		if l.dropNextReply {
			l.dropNextReply = false
			return nil, context.DeadlineExceeded
		}
		return gamelink.ToggleLockApplied(m), nil
	case gamelink.GetToggleLocks:
		return gamelink.ToggleLocks{Directories: slices.Clone(l.locks[session])}, nil
	default:
		return nil, errors.New("unexpected test request")
	}
}

func TestToggleLockTargetsAndApply(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, root := newTestMod(t, testSettings{})
	mods := filepath.Join(root, "Mods")
	costume := filepath.Join(mods, "Character", "Costume")
	for _, directory := range []string{costume, filepath.Join(root, "OtherImporter")} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.AddGame(ctx, "Game", mods, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	link := &testToggleLockLink{locks: make(map[gamelink.SessionID][]string)}
	for i, folder := range []string{root, root, root, filepath.Join(root, "OtherImporter")} {
		id := gamelink.SessionID{PID: uint32(i + 1), Generation: uint64(i + 1)}
		capability := gamelink.CapabilityToggleLock
		if i == 2 {
			capability = gamelink.CapabilityVars
		}
		link.states = append(link.states, gamelink.State{
			PID: id.PID, Session: id, Status: gamelink.StatusConnected,
			Info: gamelink.HelloReply{ImporterFolder: folder, Capabilities: capability},
		})
	}
	service.gameLink = link
	targets := service.ToggleLockTargets(mods)
	if len(targets) != 2 || targets[0].Directory != "Mods" || targets[1].Directory != "Mods" {
		t.Fatalf("toggle lock targets = %+v", targets)
	}
	target := targets[1].Session
	directory := filepath.Join("Mods", "Character", "Costume")

	if applied, err := service.SetToggleLock(ctx, target, costume, "", true); err != nil ||
		applied != (gamelink.ToggleLockApplied{Directory: directory, Locked: true}) {
		t.Fatalf("set toggle lock = %+v, %v", applied, err)
	}
	if other, err := service.GetToggleLocks(ctx, targets[0].Session); err != nil || len(other) != 0 {
		t.Fatalf("another session's locks = %v, %v", other, err)
	}
	link.dropNextReply = true
	if _, err := service.SetToggleLock(ctx, target, costume, "", false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error when losing the unlock reply = %v", err)
	}
	if locks, err := service.GetToggleLocks(ctx, target); err != nil || len(locks) != 0 {
		t.Fatalf("DLL state after losing the unlock reply = %v, %v", locks, err)
	}

	if paths, err := service.SavedToggleLocks(ctx, mods); err != nil || len(paths) != 0 {
		t.Fatalf("lost unlock reply left a saved lock: %v, %v", paths, err)
	}

	const ancestor = "Mods"
	unrelated := filepath.Join("Mods", "Character Copy")
	link.locks[target] = []string{ancestor, unrelated}
	if _, err := service.SetToggleLock(ctx, target, costume, unrelated, false); err == nil {
		t.Error("accepted an unlock for a directory that does not contain the selected mod")
	}
	if applied, err := service.SetToggleLock(ctx, target, costume, ancestor, false); err != nil ||
		applied != (gamelink.ToggleLockApplied{Directory: ancestor}) {
		t.Errorf("unlock ancestor = %+v, %v", applied, err)
	}
	if locks, err := service.GetToggleLocks(ctx, target); err != nil || !slices.Equal(locks, []string{unrelated}) {
		t.Errorf("DLL state after unlocking ancestor = %v, %v", locks, err)
	}

	disabled := filepath.Join(mods, "Character", "DISABLED Costume")
	child := filepath.Join(directory, "Settings")
	link.locks[target] = []string{child, unrelated}
	if _, err := service.SetToggleLock(ctx, target, costume, child, false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(link.locks[target], []string{unrelated}) {
		t.Fatalf("child unlock affected other mods: %v", link.locks[target])
	}
	if err := os.Mkdir(disabled, 0o755); err != nil {
		t.Fatal(err)
	}
	if applied, err := service.SetToggleLock(ctx, target, disabled, "", true); err == nil {
		t.Errorf("set toggle lock on disabled mod = %+v, want error", applied)
	}
}

func TestToggleLockOwnerFollowsLibraryGroups(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"normal", "expanded", "manual", "classified"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			service, root := newClassificationFixture(t)
			mods := filepath.Join(root, "mods")
			top := filepath.Join(mods, "Diluc")
			pack := filepath.Join(top, "Costume")
			outfit := filepath.Join(pack, "Outfit")
			if err := os.MkdirAll(filepath.Join(outfit, "Settings"), 0755); err != nil {
				t.Fatal(err)
			}
			ini := filepath.Join("mods", "Diluc", "Costume", "Outfit", "Settings", "mod.ini")
			if err := os.WriteFile(filepath.Join(root, ini), []byte("[KeySwap]\nkey = F1\n"), 0600); err != nil {
				t.Fatal(err)
			}
			want := outfit
			switch mode {
			case "normal":
				want = pack
			case "expanded":
				if err := service.SetGroupExpanded(ctx, top, true); err != nil {
					t.Fatal(err)
				}
			case "manual":
				if err := service.SetManualSubGroup(ctx, pack, true); err != nil {
					t.Fatal(err)
				}
			case "classified":
				game := testGameID(t, service, "Game")
				c, err := service.SaveClassification(ctx, game, nil, "Element", []ClassificationGroup{{Name: "Pyro"}})
				if err != nil {
					t.Fatal(err)
				}
				if err := service.SetCharacterClassification(ctx, pack, c.ID, &c.Groups[0].ID); err != nil {
					t.Fatal(err)
				}
				if err := service.SetActiveClassification(ctx, game, &c.ID); err != nil {
					t.Fatal(err)
				}
			}
			service.xxmi = compressionImporterSource{{Key: "GIMI", ImporterFolder: root}}
			ids := service.CaptureOwners(ctx, "GIMI", []string{ini})
			group := filepath.Dir(want)
			if ids[strings.ToLower(ini)] != platform.PathFoldKey(group)+"/"+stableID(group, want) {
				t.Fatalf("capture owner for %q: %v", ini, ids)
			}
			owners, err := service.INIOwners(ctx, root, mods, []string{ini})
			if err != nil {
				t.Fatal(err)
			}
			if got := owners[ini]; got.Path != want || filepath.Join(root, got.Directory) != want {
				t.Fatalf("owner of %q = %+v, want %q", ini, got, want)
			}
		})
	}
}

func TestLegacyToggleLockMarkerIsNotModContent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, mods := newTestMod(t, testSettings{})
	group := filepath.Join(mods, "Character")
	modPath := filepath.Join(group, "Costume")
	markerOnly := filepath.Join(group, "Marker Only")
	for _, directory := range []string{modPath, markerOnly} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, legacyToggleLockFile), []byte("legacy"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(modPath, "mod.ini"), []byte("[KeySwap]\nkey = F1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := service.AddGame(ctx, "Game", mods, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, list := range []func(context.Context, string) (FolderGroup, error){service.GetModsLight, service.GetMods} {
		got, err := list(ctx, group)
		if err != nil || len(got.Mods) != 1 || got.Mods[0].Path != modPath {
			t.Fatalf("listed mods = %+v, %v, want only %s", got.Mods, err, modPath)
		}
	}
}

func TestSavedToggleLockAcrossGameSessions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, root := newTestMod(t, testSettings{})
	mods := filepath.Join(root, "Mods")
	costume := filepath.Join(mods, "Character", "Costume")
	if err := os.MkdirAll(costume, 0755); err != nil {
		t.Fatal(err)
	}
	if err := service.AddGame(ctx, "Game", mods, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := service.SetToggleLock(ctx, gamelink.SessionID{}, costume, "", true); err != nil {
		t.Fatalf("locking before launch: %v", err)
	}

	if err := service.client.Close(); err != nil {
		t.Fatal(err)
	}
	client, err := db.New(filepath.Join(root, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	link := &testToggleLockLink{locks: make(map[gamelink.SessionID][]string)}
	service = NewWithOptions(Options{GameLink: link})
	service.UseClient(client)
	moved := filepath.Join(mods, "New Group", "Renamed")
	if err := os.MkdirAll(filepath.Dir(moved), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(costume, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(costume, 0755); err != nil {
		t.Fatal(err)
	}
	relative := filepath.Join("New Group", "Renamed")
	if paths, err := service.SavedToggleLocks(ctx, mods); err != nil || !slices.Equal(paths, []string{relative}) {
		t.Fatalf("offline locks after move and restart = %v, %v", paths, err)
	}
	directory := filepath.Join("Mods", relative)
	other := filepath.Join("Mods", "Unrelated")
	start := func(pid uint32, expected ...string) gamelink.SessionID {
		t.Helper()
		id := gamelink.SessionID{PID: pid, Generation: uint64(pid)}
		link.locks[id] = []string{other}
		link.states = []gamelink.State{{Status: gamelink.StatusConnected, Session: id,
			Info:        gamelink.HelloReply{ImporterFolder: root, Capabilities: gamelink.CapabilityToggleLock},
			ToggleLocks: &gamelink.ToggleLockSnapshot{Directories: link.locks[id]}}}
		if err := service.RestoreToggleLocks(ctx, id); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(link.locks[id], append([]string{other}, expected...)) {
			t.Fatalf("locks on launch %d = %v", pid, link.locks[id])
		}
		return id
	}
	first := start(1, directory)
	if err := service.SetOverlayToggleLock(ctx, first, gamelink.SetToggleLock{Directory: directory}); err != nil {
		t.Fatal(err)
	}
	second := start(2)
	if err := service.SetOverlayToggleLock(
		ctx,
		second,
		gamelink.SetToggleLock{Directory: directory, Locked: true},
	); err != nil {
		t.Fatal(err)
	}
	start(3, directory)
	link.states = nil
	if _, err := service.SetToggleLock(ctx, gamelink.SessionID{}, moved, "", false); err != nil {
		t.Fatal(err)
	}
	start(4)
}

func TestToggleLockReconciliation(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{
		"reuse path", "disabled sibling", "unlock before reload", "offline unlock",
		"offline unlock after move", "failed connected unlock", "other process", "unavailable root",
	} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			service, root := newTestMod(t, testSettings{})
			mods := filepath.Join(root, "Mods")
			folder := filepath.Join(mods, "Character", "Outfit")
			moved := filepath.Join(filepath.Dir(folder), "Moved")
			directory := filepath.Join("Mods", "Character", "Outfit")
			renamed := filepath.Join(filepath.Dir(directory), "Moved")
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			check(os.MkdirAll(folder, 0755))
			check(service.AddGame(ctx, "Game", mods, nil, nil, nil, nil))
			link := &testToggleLockLink{locks: make(map[gamelink.SessionID][]string)}
			service.gameLink = link
			connect := func(pid uint32, current ...string) gamelink.SessionID {
				id := gamelink.SessionID{PID: pid, Generation: uint64(len(link.locks) + 1)}
				link.locks[id] = slices.Clone(current)
				link.states = []gamelink.State{{Session: id, Status: gamelink.StatusConnected,
					Info:        gamelink.HelloReply{ImporterFolder: root, Capabilities: gamelink.CapabilityToggleLock},
					ToggleLocks: &gamelink.ToggleLockSnapshot{Directories: current}}}
				return id
			}
			restore := func(id gamelink.SessionID, want ...string) {
				t.Helper()
				check(service.RestoreToggleLocks(ctx, id))
				got := slices.Clone(link.locks[id])
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Fatalf("restored locks = %q, want %q", got, want)
				}
			}
			first := connect(1)
			_, err := service.SetToggleLock(ctx, first, folder, "", true)
			check(err)
			switch scenario {
			case "reuse path":
				check(os.Rename(folder, moved))
				check(os.Mkdir(folder, 0755))
				link.locks[first] = []string{renamed}
				link.states[0].ToggleLocks = &gamelink.ToggleLockSnapshot{Directories: []string{renamed}}
				_, err = service.SetToggleLock(ctx, first, folder, "", true)
				check(err)
				restore(connect(2), renamed, directory)
			case "disabled sibling":
				disabled := filepath.Join(filepath.Dir(folder), "DISABLED Outfit")
				check(os.Rename(folder, disabled))
				check(os.Mkdir(folder, 0755))
				second := connect(2)
				restore(second)
				check(os.Rename(disabled, moved))
				check(service.ReloadToggleLocks(ctx, second))
				if !slices.Equal(link.locks[second], []string{renamed}) {
					t.Fatalf("reenabled on reload: %q", link.locks[second])
				}
				restore(connect(3), renamed)
			case "unlock before reload":
				check(os.Rename(folder, moved))
				other := filepath.Join(mods, "Character", "Other")
				check(os.Mkdir(other, 0755))
				_, err = service.SetToggleLock(ctx, first, other, "", true)
				check(err)
				check(service.SetOverlayToggleLock(ctx, first, gamelink.SetToggleLock{Directory: directory}))
				restore(connect(first.PID, renamed), renamed, filepath.Join("Mods", "Character", "Other"))
				restore(connect(2), filepath.Join("Mods", "Character", "Other"))
			case "offline unlock":
				link.states = nil
				_, err = service.SetToggleLock(ctx, gamelink.SessionID{}, folder, "", false)
				check(err)
				peer := filepath.Join("Mods", "Other")
				reconnected := connect(1, directory, peer)
				link.dropNextReply = true
				if err := service.RestoreToggleLocks(ctx, reconnected); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("expected pending unlock to reach the DLL, got %v", err)
				}
				restore(connect(1, directory, peer), peer)
				restore(connect(1, directory, peer), directory, peer)
			case "offline unlock after move":
				link.states = nil
				check(os.Rename(folder, moved))
				_, err = service.SetToggleLock(ctx, gamelink.SessionID{}, moved, "", false)
				check(err)
				restore(connect(first.PID, renamed))
			case "failed connected unlock":
				link.failNextRequest = true
				_, err = service.SetToggleLock(ctx, first, folder, "", false)
				if !errors.Is(err, gamelink.ErrNotConnected) || !errors.Is(err, ErrToggleLockNotConfirmed) {
					t.Fatalf("unconfirmed unlock: %v", err)
				}
				restore(connect(first.PID, link.locks[first]...))
			case "other process":
				link.states = nil
				_, err = service.SetToggleLock(ctx, gamelink.SessionID{}, folder, "", false)
				check(err)
				other := connect(2, directory)
				link.states = append(link.states, gamelink.State{PID: first.PID, Status: gamelink.StatusConnecting})
				restore(other, directory)
				restore(connect(first.PID, directory))
			case "unavailable root":
				next := connect(2)
				check(os.Rename(mods, mods+".away"))
				if err := service.RestoreToggleLocks(ctx, next); err == nil {
					t.Fatal("restore succeeded while the game's Mods folder was unavailable")
				}
				check(os.Rename(mods+".away", mods))
				restore(next, directory)
			}
		})
	}
}
