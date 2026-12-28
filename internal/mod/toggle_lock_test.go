package mod

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/platform"
)

type testToggleLockLink struct {
	states        []gamelink.State
	locks         map[gamelink.SessionID][]string
	dropNextReply bool
}

func (l *testToggleLockLink) States() []gamelink.State { return l.states }

func (l *testToggleLockLink) RequestSession(
	_ context.Context, session gamelink.SessionID, message gamelink.Message,
) (gamelink.Message, error) {
	switch m := message.(type) {
	case gamelink.SetToggleLock:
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
