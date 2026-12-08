package ui

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/tools"
	togglepersist "nahida.live/desktop/internal/tools/toggle_persist"
)

func TestOverlayReloadSnapshotWaitsForToggleWrites(t *testing.T) {
	root := t.TempDir()
	ini := filepath.Join(root, "mod.ini")
	if err := os.WriteFile(ini, []byte("[Constants]\nglobal $variant = 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session := gamelink.SessionID{PID: 42, Generation: 1}
	state := gamelink.State{
		PID: session.PID, Session: session, Status: gamelink.StatusConnected,
		Info: gamelink.HelloReply{Capabilities: gamelink.CapabilityVars, ImporterFolder: root},
	}
	link := overlaySnapshotLink{t: t, state: state}
	var snapshot func(context.Context) OverlayToggleSnapshot
	view := &GameOverlay{
		shell:         &Shell{deps: Deps{Tools: tools.NewWithOptions(tools.Options{GameLink: link})}},
		link:          state,
		panel:         true,
		toggleWrites:  2,
		liveOverrides: map[string]map[string]struct{}{},
	}
	view.opts.RequestReload = func() { snapshot = view.ReloadSnapshot() }

	if view.ReloadSnapshot() != nil {
		t.Fatal("a reload could start while both toggle writes were outstanding")
	}
	view.toggleWriteFinished()
	if snapshot != nil || view.ReloadSnapshot() != nil {
		t.Fatal("a reload could start while the last toggle write was outstanding")
	}
	// The successful SetVars callback records its override before marking the write done.
	view.liveOverrides[ini] = map[string]struct{}{"variant": {}}
	view.toggleWriteFinished()
	if snapshot == nil {
		t.Fatal("the final write did not resume the pending reload")
	}
	if got, exists := snapshot(t.Context())[ini]["variant"]; !exists || got != 3 {
		t.Fatalf("snapshot variant = %v, present = %t, want the applied live value 3", got, exists)
	}
}

func TestOverlayVarChangedSyncAndHUD(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	ini := filepath.Join(root, "Mods", "Char", "mod.ini")
	const key = `$\outfit_mod\outfit`
	frames := 0
	view := &GameOverlay{
		opts:    GameOverlayOptions{RequestFrame: func() { frames++ }},
		notices: true,
		link: gamelink.State{
			Status: gamelink.StatusConnected,
			Info:   gamelink.HelloReply{ImporterFolder: root},
		},
		mods: overlayMods{detail: filepath.Dir(ini)},
		toggles: overlayToggles{
			values: map[string]map[string]togglepersist.LiveToggleValue{
				ini: {"outfit": {Key: key, Value: 0}},
			},
		},
	}

	view.VarChanged(gamelink.VarChanged{
		Source:  gamelink.VarChangeKey,
		Changes: []gamelink.VarChange{{Name: key, NewValue: 1}},
	})
	if got := view.toggles.values[ini]["outfit"].Value; got != 1 {
		t.Fatalf("toggles outfit with toggle change notices off = %v, want 1", got)
	}
	if view.HasHUD() {
		t.Fatal("key-triggered var change showed a HUD notice with toggle change notices off")
	}

	view.SetSettings(true, true, true)
	view.VarChanged(gamelink.VarChanged{
		Frame:  10,
		Source: gamelink.VarChangeKey,
		Changes: []gamelink.VarChange{
			{Name: key, OldValue: 1, NewValue: 2, IniPath: `Mods\Char\mod.ini`},
		},
	})
	if got := view.toggles.values[ini]["outfit"].Value; got != 2 {
		t.Fatalf("toggles outfit = %v, want 2", got)
	}
	if !view.HasHUD() || frames == 0 {
		t.Fatalf("expected HUD notice and frame request for key-triggered var change, hasHUD=%v frames=%d",
			view.HasHUD(), frames)
	}
	if got := view.hud.items[0].title; got != "outfit: 2" {
		t.Fatalf("HUD notice without cycle maximum = %q, want outfit: 2", got)
	}

	// Rapid consecutive key changes replace the single toggle HUD item in place instead of stacking.
	firstID := view.hud.items[0].id
	cycleMax := float32(4)
	view.VarChanged(gamelink.VarChanged{
		Frame:  11,
		Source: gamelink.VarChangeKey,
		Changes: []gamelink.VarChange{
			{Name: key, OldValue: 2, NewValue: 3, IniPath: `Mods\Char\mod.ini`, CycleMax: &cycleMax},
		},
	})
	if len(view.hud.items) != 1 || view.hud.items[0].id != firstID || view.hud.items[0].title != "outfit: 3/4" {
		t.Fatalf("consecutive key changes = %+v, want single replaced item with id %d and title %q",
			view.hud.items, firstID, "outfit: 3/4")
	}

	view.Notify(kit.ToastSuccess, "Reloaded")
	view.SetSettings(true, true, false)
	if len(view.hud.items) != 1 || view.hud.items[0].title != "Reloaded" {
		t.Fatalf("notices after turning off toggle change notices = %+v, want reload notice only", view.hud.items)
	}

	view.hud = hudNotices{}
	view.panel, view.tab = true, gameOverlayTabMods
	previousFrames := frames
	view.VarChanged(gamelink.VarChanged{
		Frame:  12,
		Source: gamelink.VarChangeScript,
		Changes: []gamelink.VarChange{
			{Name: key, OldValue: 3, NewValue: 4},
		},
	})
	if view.HasHUD() {
		t.Fatal("script-triggered var change must not push a HUD notice")
	}
	if got := view.toggles.values[ini]["outfit"].Value; got != 4 {
		t.Fatalf("toggles outfit after script change = %v, want 4", got)
	}
	if frames != previousFrames+1 {
		t.Fatalf("script changed an open toggle, got %d new frame requests", frames-previousFrames)
	}

	// The first INI was sampled before the event, while another INI was still being read.
	view.toggles.reading = true
	view.VarChanged(gamelink.VarChanged{
		Frame:           13,
		Source:          gamelink.VarChangeScript,
		ReceiveSequence: 2,
		Changes: []gamelink.VarChange{
			{Name: key, OldValue: 4, NewValue: 6},
		},
	})
	view.toggles.finishRead(map[string]map[string]togglepersist.LiveToggleValue{
		ini: {"outfit": {Key: key, Value: 4, ReceiveSequence: 1}},
	})
	if got := view.toggles.values[ini]["outfit"].Value; got != 6 {
		t.Fatalf("an older read replaced the live outfit with %v, want 6", got)
	}

	view.VarChanged(gamelink.VarChanged{
		Source: gamelink.VarChangeScript,
		Changes: []gamelink.VarChange{
			{Name: `$\another_mod\outfit`, NewValue: 5},
		},
	})
	if got := view.toggles.values[ini]["outfit"].Value; got != 6 {
		t.Fatalf("another mod's event changed the displayed outfit to %v, want 6", got)
	}

	view.toggles.reading = true
	view.VarChanged(gamelink.VarChanged{
		Source:          gamelink.VarChangeScript,
		ReceiveSequence: 3,
		Changes:         []gamelink.VarChange{{Name: key, NewValue: 7}},
	})
	view.toggles.finishRead(map[string]map[string]togglepersist.LiveToggleValue{
		ini: {"outfit": {Key: key, Value: 8, ReceiveSequence: 4}},
	})
	if got := view.toggles.values[ini]["outfit"].Value; got != 8 {
		t.Fatalf("an older event replaced the newer reply with %v, want 8", got)
	}

	view.toggles.reading = true
	view.toggles.applyChanges(map[string]togglepersist.LiveToggleValue{
		key: {Key: key, Value: 10, ReceiveSequence: 7},
	})
	view.VarChanged(gamelink.VarChanged{
		Source:          gamelink.VarChangeScript,
		ReceiveSequence: 6,
		Changes:         []gamelink.VarChange{{Name: key, NewValue: 9}},
	})
	if got := view.toggles.values[ini]["outfit"].Value; got != 10 {
		t.Fatalf("an older notification replaced the confirmed write with %v, want 10", got)
	}
	view.toggles.finishRead(map[string]map[string]togglepersist.LiveToggleValue{
		ini: {"outfit": {Key: key, Value: 8, ReceiveSequence: 5}},
	})
	if got := view.toggles.values[ini]["outfit"].Value; got != 10 {
		t.Fatalf("an older read replaced the confirmed write with %v, want 10", got)
	}
}

type overlaySnapshotLink struct {
	t     *testing.T
	state gamelink.State
}

func (l overlaySnapshotLink) States() []gamelink.State { return []gamelink.State{l.state} }

func (l overlaySnapshotLink) Request(context.Context, uint32, gamelink.Message) (gamelink.Message, error) {
	l.t.Fatal("snapshot request must target the selected session")
	return nil, nil
}

func (l overlaySnapshotLink) RequestSession(
	_ context.Context, id gamelink.SessionID, msg gamelink.Message,
) (gamelink.Message, error) {
	get, ok := msg.(gamelink.GetVars)
	if id != l.state.Session || !ok || len(get.Names) != 1 {
		l.t.Fatalf("snapshot request to %v: %#v", id, msg)
	}
	return gamelink.VarsReply{Values: []gamelink.Var{{Name: get.Names[0], Value: 3, Exists: true}}}, nil
}
