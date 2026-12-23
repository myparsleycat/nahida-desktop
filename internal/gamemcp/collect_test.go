package gamemcp

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/platform"
)

type sceneFixture struct {
	gameFixture
	diagnosticDelay time.Duration
}

func (g *sceneFixture) RequestSession(
	ctx context.Context,
	id gamelink.SessionID,
	msg gamelink.Message,
) (gamelink.Message, error) {
	if _, ok := msg.(gamelink.GetDiagnostics); ok && g.diagnosticDelay > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(g.diagnosticDelay):
		}
	}
	return g.gameFixture.RequestSession(ctx, id, msg)
}

func TestStateConditionDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		game := &sceneFixture{diagnosticDelay: time.Second}
		game.state.Status = gamelink.StatusConnected
		game.state.Info.Capabilities = gamelink.CapabilityReload | gamelink.CapabilityActiveMods
		game.mods = []gamelink.ActiveMod{{IniPath: "Mods\\Demo\\mod.ini"}}
		controller := gamecontrol.New(game, game, nil)
		r := resources{monitor: controller.Monitor(t.Context()), permissions: Permissions{Read: true}}
		defer r.monitor.Close()

		in := collection{
			target: target{controller.Sessions()[0].ID}, WaitMS: 100,
			When: &condition{Condition: gamecontrol.Condition{Kind: "diagnostic", Level: "warning"}},
		}
		start := time.Now()
		out, err := r.collect(t.Context(), "owner", in)
		if err != nil || out.Status != "timed_out" || time.Since(start) != 100*time.Millisecond {
			t.Errorf("late diagnostic after %v: %+v %v", time.Since(start), out, err)
		}

		in.When = &condition{Condition: gamecontrol.Condition{Kind: "active_mod", Name: "mods/./Demo/mod.ini"}}
		out, err = r.collect(t.Context(), "owner", in)
		if err != nil || out.Trigger == nil || out.Trigger.Name != game.mods[0].IniPath {
			t.Errorf("equivalent INI path: %+v %v", out, err)
		}
	})
}

func (g *sceneFixture) CaptureGameWindow(
	_ context.Context,
	pid uint32,
	_ image.Rectangle,
	_, _ int,
) (platform.CaptureResult, error) {
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	g.mu.Lock()
	if g.writes != 0 {
		img.SetNRGBA(2, 3, color.NRGBA{R: 120, A: 255})
	}
	g.mu.Unlock()
	var data bytes.Buffer
	if err := png.Encode(&data, img); err != nil {
		return platform.CaptureResult{}, err
	}
	return platform.CaptureResult{
		Window: platform.WindowInfo{PID: pid},
		Width:  4,
		Height: 4,
		Scale:  1,
		PNG:    data.Bytes(),
	}, nil
}

func TestConditionalSnapshots(t *testing.T) {
	game := &sceneFixture{}
	game.state = gamelink.State{
		Session: gamelink.SessionID{PID: 42, Generation: 1},
		Status:  gamelink.StatusConnected,
		Info: gamelink.HelloReply{
			Capabilities: gamelink.CapabilityVars | gamelink.CapabilitySharedWatch | gamelink.CapabilityActiveMods | gamelink.CapabilityReload,
		},
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ep := serve(t,
		listener,
		profile{Config: Config{Permissions: Permissions{Read: true, Screen: true}}, Token: "fixture"},
		gamecontrol.New(game, game, nil),
	)
	t.Cleanup(ep.close)
	url := "http://" + listener.Addr().String() + "/mcp"
	client := connect(t, url, "fixture", "2025-11-25")
	other := connect(t, url, "fixture", "2025-11-25")
	session := target{invoke[sessionList](t, client, "xxmi_list_sessions", struct{}{}).Sessions[0].ID}
	in := collection{
		target: session,
		SnapshotOptions: gamecontrol.SnapshotOptions{
			Screen:      true,
			Variables:   []string{"$a"},
			ActiveMods:  true,
			Diagnostics: true,
		},
		When: &condition{Condition: gamecontrol.Condition{Kind: "diagnostic", Level: "warning"}},
	}
	before := invoke[collected](t, client, "xxmi_collect", in)
	if before.Snapshot == nil || before.Trigger.Frame != "17" {
		t.Fatal("missing load frame", before)
	}
	in.When = &condition{Condition: gamecontrol.Condition{Kind: "variable", Name: "$a", Value: new(float32(2))}}
	in.WaitMS = 2500
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTicker(5 * time.Millisecond)
		defer timer.Stop()
		for {
			select {
			case <-t.Context().Done():
				return
			case <-timer.C:
				game.mu.Lock()
				if game.watch.Mode == gamelink.WatchVarsAdditional {
					game.mods = []gamelink.ActiveMod{{IniPath: "body.ini", LastFrame: 24}}
					for _, v := range []uint64{1, 2} {
						game.writes = int(v)
						game.emit(
							gamelink.VarChanged{
								Frame:   22 + v,
								Source:  gamelink.VarChangeScript,
								Changes: []gamelink.VarChange{{Name: "$a", NewValue: float32(v)}},
							},
						)
					}
					game.mu.Unlock()
					return
				}
				game.mu.Unlock()
			}
		}
	}()
	after := invoke[collected](t, client, "xxmi_collect", in)
	if after.Snapshot == nil || after.Trigger.Frame != "24" || after.Snapshot.ActiveFrame != "1152921504606846976" {
		t.Fatal("wrong trigger frame", after)
	}
	<-done
	pair := snapshotPair{
		listing: listing{target: session},
		Before:  before.Snapshot.ID,
		After:   after.Snapshot.ID,
		Region:  &crop{1, 2, 2, 2},
		Channel: "r",
	}
	diff := invoke[snapshotDiff](t, client, "xxmi_compare_snapshots", pair)
	if diff.Screen.Changed != 1 || diff.Screen.Mean != 30 || diff.Changes.Total != 2 ||
		*diff.Changes.Items[0].After.Value != 2 ||
		diff.Changes.Items[1].After.Name != "body.ini" {
		t.Fatal("state or crop mismatch", diff)
	}
	pair.Region = &crop{0, 0, 2, 2}
	if invoke[snapshotDiff](t, client, "xxmi_compare_snapshots", pair).Screen.Changed != 0 {
		t.Fatal("comparison ignored the region")
	}
	query := snapshotQuery{listing: listing{target: session, Limit: 1}, Snapshot: after.Snapshot.ID, Image: true}
	page := invoke[snapshotResult](t, client, "xxmi_get_snapshot", query)
	if page.Data.Next == nil || page.Data.Total != 3 {
		t.Fatal("lost entries", page)
	}
	out, err := other.CallTool(t.Context(), &mcp.CallToolParams{Name: "xxmi_get_snapshot", Arguments: query})
	if err != nil || !out.IsError {
		t.Fatalf("foreign client read window: %v %v", out, err)
	}
	active := invoke[collected](
		t,
		client,
		"xxmi_collect",
		collection{
			target: session,
			When:   &condition{Condition: gamecontrol.Condition{Kind: "active_mod", Name: "BODY.INI"}},
		},
	)
	if active.Trigger == nil || active.Trigger.Frame != "24" {
		t.Fatalf("wrong last active frame: %+v", active)
	}
	in.WaitMS = 20
	miss := invoke[collected](t, client, "xxmi_collect", in)
	game.mu.Lock()
	defer game.mu.Unlock()
	if miss.Status != "timed_out" || miss.Snapshot != nil || game.watch.Mode == gamelink.WatchVarsAdditional {
		t.Fatal("watch remained after timeout", miss, game.watch)
	}
}

func TestCollectPermission(t *testing.T) {
	game := &gameFixture{
		state: gamelink.State{
			Session: gamelink.SessionID{PID: 42, Generation: 1},
			Status:  gamelink.StatusConnected,
			Info:    gamelink.HelloReply{Capabilities: gamelink.CapabilityVars},
		},
	}
	client := gameClient(t, game, Permissions{Screen: true})
	session := target{invoke[sessionList](t, client, "xxmi_list_sessions", struct{}{}).Sessions[0].ID}
	missing := invoke[collected](
		t,
		client,
		"xxmi_collect",
		collection{target: session, SnapshotOptions: gamecontrol.SnapshotOptions{Screen: true}},
	)
	if missing.Status != "partial" || missing.Snapshot == nil || missing.Snapshot.ScreenError == "" ||
		missing.Snapshot.ScreenFinished != 0 {
		t.Fatalf("missing screen incorrectly reported: %+v", missing)
	}
	in := collection{target: session, SnapshotOptions: gamecontrol.SnapshotOptions{Variables: []string{"$a"}}}
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "xxmi_collect", Arguments: in})
	if err != nil || !result.IsError {
		t.Fatalf("screen permission allowed state read: %v %v", result, err)
	}
}
