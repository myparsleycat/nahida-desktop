package ui

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/tools"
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
