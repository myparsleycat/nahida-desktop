package ui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
)

func TestOverlayLiveActiveModsFollowRenderedCharacters(t *testing.T) {
	root := t.TempDir()
	modRoot := filepath.Join(root, "Mods")
	oldINI := filepath.Join("Mods", "First", "Outfit", "Settings", "mod.ini")
	newINI := filepath.Join("Mods", "Second", "Outfit", "mod.ini")
	oldMod, newMod := filepath.Join(modRoot, "First", "Outfit"), filepath.Join(root, filepath.Dir(newINI))
	siblingINI := filepath.Join("Mods", "First", "Outfit", "Variant", "mod.ini")
	for _, ini := range []string{oldINI, newINI, siblingINI} {
		path := filepath.Join(root, ini)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("[TextureOverrideBody]\nhash = deadbeef\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	importerFolder := filepath.Join(root, "Importer")
	if err := os.Mkdir(importerFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	junction := filepath.Join(importerFolder, "Mods")
	if out, err := exec.CommandContext(t.Context(), "cmd", "/d", "/c", "mklink", "/J", junction, modRoot).
		CombinedOutput(); err != nil {
		t.Fatalf("create Mods junction: %v (%s)", err, out)
	}
	client, err := db.New(filepath.Join(root, "overlay.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	library := mod.New()
	library.UseClient(client)
	if err := library.AddGame(t.Context(), "Test game", modRoot, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	synctest.Test(t, func(t *testing.T) {
		view, link := newOverlayLiveTest(t, gameOverlayTabKeys,
			gamelink.CapabilityKeyBindings|gamelink.CapabilityToggleLock)
		view.link.Info.ImporterFolder = importerFolder
		view.link.ToggleLocks = &gamelink.ToggleLockSnapshot{}
		view.game.ModFolderPath = modRoot
		view.app.deps.Mod = library
		keys := overlayLiveKeyReply(1)
		keys.Bindings[0].IniPath = siblingINI
		view.refreshLive()
		link.reply(link.next(t), keys, nil)
		if got := view.keys.owners[siblingINI].Path; !platform.SamePathFold(got, oldMod) {
			t.Fatalf("default card = %q, want %q", got, oldMod)
		}

		listing, err := library.GetMods(t.Context(), oldMod)
		if err != nil || len(listing.Mods) != 2 {
			t.Fatalf("subgroup cards = %v, %v", listing.Mods, err)
		}
		view.toggleExpanded(filepath.Dir(oldMod))
		view.mods.group, view.mods.listing = oldMod, &listing
		link.advance(t, gameOverlayKeysRefresh)
		link.reply(link.next(t), keys, nil)
		if got := view.keys.owners[siblingINI].Directory; !platform.SamePathFold(got, filepath.Dir(siblingINI)) {
			t.Fatalf("lock would cover a sibling card: %q, want %q", got, filepath.Dir(siblingINI))
		}
		view.mods.group, view.mods.listing = "", nil
		link.advance(t, gameOverlayKeysRefresh)
		link.reply(link.next(t), keys, nil)
		if got := view.keys.owners[siblingINI].Path; !platform.SamePathFold(got, oldMod) {
			t.Fatalf("previous subgroup still controls lock on %q", got)
		}
	})

	synctest.Test(t, func(t *testing.T) {
		view, link := newOverlayLiveTest(t, gameOverlayTabMods, gamelink.CapabilityActiveMods)
		view.link.Info.ImporterFolder = importerFolder
		view.game.ModFolderPath = modRoot
		view.app.deps.Mod = library
		view.refreshLive()

		read := link.next(t)
		if read.msg != (gamelink.GetActiveMods{WindowFrames: 8}) {
			t.Fatalf("active mods request = %#v", read.msg)
		}
		conflict := gamelink.ActiveConflict{
			Kind: gamelink.OverrideTexture, Hash: 0xdeadbeef, IniPaths: []string{oldINI, newINI},
		}
		reply := gamelink.ActiveModsReply{
			Frame:     10,
			Mods:      []gamelink.ActiveMod{{IniPath: oldINI, LastFrame: 10, HitCount: 2}},
			Conflicts: []gamelink.ActiveConflict{conflict},
		}
		link.reply(read, reply, nil)
		if !view.isModActive(oldMod) || view.isModActive(newMod) || len(view.active.conflicts) != 1 {
			t.Fatalf("first character active state = %+v", view.active.resolvedActiveMods)
		}

		link.advance(t, gameOverlayActiveRefresh)
		read = link.next(t)
		reply.Frame++
		reply.Mods[0].LastFrame++
		reply.Mods[0].HitCount++
		reply.Conflicts[0].LastFrame++
		frames := link.frames
		link.reply(read, reply, nil)
		if link.frames != frames {
			t.Fatal("new frame counters redrew an unchanged list")
		}

		link.advance(t, gameOverlayActiveRefresh)
		link.reply(link.next(t), gamelink.ActiveModsReply{
			Frame: 20, Mods: []gamelink.ActiveMod{{IniPath: newINI, LastFrame: 20}},
		}, nil)
		if view.isModActive(oldMod) || !view.isModActive(newMod) || len(view.active.mods) != 1 ||
			len(view.active.conflicts) != 0 || link.frames == frames {
			t.Fatalf("second character active state = %+v", view.active.resolvedActiveMods)
		}

		link.advance(t, gameOverlayActiveRefresh)
		link.reply(link.next(t), gamelink.ActiveModsReply{Frame: 30}, nil)
		if !view.active.loaded || len(view.active.mods) != 0 || view.isModActive(newMod) {
			t.Fatalf("empty active state = %+v", view.active.resolvedActiveMods)
		}
	})
}

func TestOverlayLiveKeysDiscardSupersededReadsAndRecover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		view, link := newOverlayLiveTest(t, gameOverlayTabKeys,
			gamelink.CapabilityKeyBindings|gamelink.CapabilityToggleLock)
		view.keys.activeOnly = true
		view.refreshLive()
		old := link.next(t)

		reconnected := view.link
		reconnected.Session.Generation++
		view.SetLink(reconnected, true)
		view.refreshLive()
		link.expectIdle(t)
		link.reply(old, overlayLiveKeyReply(1), nil)
		if len(view.filteredKeyBindings()) != 0 || link.frames != 0 {
			t.Fatal("a reply from the previous session was shown")
		}

		read := link.next(t)
		if got, ok := read.msg.(gamelink.GetKeyBindings); !ok || !got.ActiveOnly || got.WindowFrames != 8 {
			t.Fatalf("key bindings request = %#v", read.msg)
		}
		keyReply := overlayLiveKeyReply(2)
		keyReply.Bindings[0].IniPath = `Mods\Character\Outfit\mod.ini`
		keyReply.Bindings[0].ToggleLocked = true
		read.reply <- overlayLiveTestReply{msg: keyReply}

		lockRead := link.next(t)
		if _, ok := lockRead.msg.(gamelink.GetToggleLocks); !ok {
			t.Fatalf("inherited lock request = %#v", lockRead.msg)
		}
		const locked = `Mods\Character`
		link.reply(lockRead, gamelink.ToggleLocks{Directories: []string{locked}}, nil)
		reconnected.ToggleLocks = &gamelink.ToggleLockSnapshot{Directories: []string{locked}}
		view.SetLink(reconnected, true)
		link.reply(link.next(t), keyReply, nil)
		if !view.filteredKeyBindings()[0].ToggleLocked {
			t.Fatal("the session's inherited lock is missing")
		}
		link.advance(t, gameOverlayKeysRefresh)
		link.reply(link.next(t), nil, errors.New("game temporarily paused"))
		if got := view.filteredKeyBindings()[0].Vars[0].CurrentValue; got != 2 {
			t.Fatalf("current value after failed refresh = %v, want 2", got)
		}
		link.advance(t, gameOverlayLiveRetry)
		link.reply(link.next(t), overlayLiveKeyReply(3), nil)
		if got := view.filteredKeyBindings()[0].Vars[0].CurrentValue; got != 3 {
			t.Fatalf("current value after retried refresh = %v, want 3", got)
		}

		link.advance(t, gameOverlayKeysRefresh)
		old = link.next(t)
		view.selectTab(gameOverlayTabMods)
		link.reply(old, overlayLiveKeyReply(4), nil)
		time.Sleep(2 * gameOverlayKeysRefresh)
		link.expectIdle(t)
		if len(view.filteredKeyBindings()) != 0 {
			t.Fatal("a reply from the hidden tab was shown")
		}

		view.selectTab(gameOverlayTabKeys)
		old = link.next(t)
		view.SetPanel(false)
		link.reply(old, overlayLiveKeyReply(5), nil)
		time.Sleep(2 * gameOverlayKeysRefresh)
		link.expectIdle(t)
		if len(view.filteredKeyBindings()) != 0 {
			t.Fatal("a reply from the closed panel was shown")
		}
	})
}

func overlayLiveKeyReply(value float32) gamelink.KeyBindingsReply {
	return gamelink.KeyBindingsReply{Bindings: []gamelink.KeyBinding{{
		Section: "KeyOutfit", Vars: []gamelink.KeyBindingVar{{Name: "$outfit", CurrentValue: value}},
	}}}
}

type overlayLiveTestLink struct {
	requests chan overlayLiveTestRequest
	posted   chan func()
	frames   int
}

type overlayLiveTestRequest struct {
	msg   gamelink.Message
	reply chan overlayLiveTestReply
}

type overlayLiveTestReply struct {
	msg gamelink.Message
	err error
}

func newOverlayLiveTest(
	t *testing.T,
	tab string,
	capabilities gamelink.Capability,
) (*GameOverlay, *overlayLiveTestLink) {
	t.Helper()
	link := &overlayLiveTestLink{
		requests: make(chan overlayLiveTestRequest, 2),
		posted:   make(chan func(), 4),
	}
	ctx, cancel := context.WithCancel(t.Context())
	view := &GameOverlay{
		ctx: ctx, cancel: cancel, app: &App{},
		panel: true, tab: tab, gameKnown: true, game: &mod.GameConfig{ID: "test"},
		linkFound: true, link: gamelink.State{
			Session: gamelink.SessionID{PID: 1, Generation: 1}, Status: gamelink.StatusConnected,
			Info: gamelink.HelloReply{Capabilities: capabilities},
		},
		live: overlayLiveRefresh{post: func(fn func()) { link.posted <- fn }},
		opts: GameOverlayOptions{Request: link.request, RequestFrame: func() { link.frames++ }},
	}
	t.Cleanup(func() {
		view.Close()
		view.Wait()
	})
	return view, link
}

func (l *overlayLiveTestLink) request(ctx context.Context, message gamelink.Message) (gamelink.Message, error) {
	read := overlayLiveTestRequest{msg: message, reply: make(chan overlayLiveTestReply, 1)}
	l.requests <- read
	select {
	case result := <-read.reply:
		return result.msg, result.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *overlayLiveTestLink) next(t *testing.T) overlayLiveTestRequest {
	t.Helper()
	synctest.Wait()
	select {
	case read := <-l.requests:
		return read
	default:
		t.Fatal("overlay did not request fresh game state")
		return overlayLiveTestRequest{}
	}
}

func (l *overlayLiveTestLink) expectIdle(t *testing.T) {
	t.Helper()
	synctest.Wait()
	select {
	case read := <-l.requests:
		t.Fatalf("unexpected extra request %#v", read.msg)
	default:
	}
	select {
	case <-l.posted:
		t.Fatal("unexpected update to the hidden or closed view")
	default:
	}
}

func (l *overlayLiveTestLink) reply(read overlayLiveTestRequest, reply gamelink.Message, err error) {
	read.reply <- overlayLiveTestReply{msg: reply, err: err}
	(<-l.posted)()
}

func (l *overlayLiveTestLink) advance(t *testing.T, interval time.Duration) {
	t.Helper()
	time.Sleep(interval)
	synctest.Wait()
	select {
	case post := <-l.posted:
		post()
	default:
		t.Fatal("overlay did not schedule its next live refresh")
	}
}
