package gamemcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/platform"
)

type gameFixture struct {
	mu             sync.Mutex
	state          gamelink.State
	subs           map[*gamelink.Subscriber]bool
	watch          gamelink.WatchVars
	trial          uint64
	trialSequence  uint64
	diagnosticMode uint8
	afterBegin     func()
	mods           []gamelink.ActiveMod
	writes         int
	released       chan uint64
}

func (g *gameFixture) States() []gamelink.State {
	g.mu.Lock()
	defer g.mu.Unlock()
	return []gamelink.State{g.state}
}

func (g *gameFixture) Subscribe(s gamelink.Subscriber) func() {
	g.mu.Lock()
	if g.subs == nil {
		g.subs = make(map[*gamelink.Subscriber]bool)
	}
	g.subs[&s] = true
	g.mu.Unlock()
	return func() { g.mu.Lock(); delete(g.subs, &s); g.mu.Unlock() }
}

func (g *gameFixture) emit(msg gamelink.Message) {
	for sub := range g.subs {
		if sub.OnMessage != nil {
			sub.OnMessage("", g.state.Session, msg)
		}
	}
}

func (g *gameFixture) RequestSession(
	_ context.Context,
	id gamelink.SessionID,
	m gamelink.Message,
) (gamelink.Message, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if id != g.state.Session {
		return nil, gamelink.ErrNotConnected
	}
	switch msg := m.(type) {
	case gamelink.RenderDiagnostics:
		if msg.Action == gamelink.DiagnosticsBegin {
			g.diagnosticMode = msg.Mode
			return gamelink.RenderDiagnosticState{Mode: msg.Mode, Recording: true}, nil
		}
		if g.diagnosticMode == gamelink.DiagnosticsLOD {
			state := gamelink.RenderDiagnosticState{
				Mode: g.diagnosticMode, Recording: msg.Action == gamelink.DiagnosticsQuery, Dependencies: 2,
				Reasons: []gamelink.RenderReason{
					{Stage: "lod", Reason: "ambiguous", Count: 1},
					{Stage: "lod", Reason: "incomplete", Count: 1},
				},
			}
			if msg.Limit != 0 {
				state.NextAfter = 2
				state.Events = []gamelink.RenderEvent{
					{Sequence: 1, Stage: "lod", Reason: "ambiguous", Shader: 1<<60 + 1, Blend: 10, Candidates: 2},
					{Sequence: 2, Stage: "lod", Reason: "incomplete"},
				}
			}
			return state, nil
		}
		state := gamelink.RenderDiagnosticState{
			Mode: gamelink.DiagnosticsDependencies, Recording: msg.Action == gamelink.DiagnosticsQuery,
			Failures: 256, Dependencies: 4098,
			Reasons: []gamelink.RenderReason{
				{Stage: "dispatch", Reason: "bind_tables", Count: 1},
				{Stage: "dependency", Reason: "same_queue", Count: 4096},
				{Stage: "prepare", Reason: "pending_write", Count: 255},
			},
		}
		switch {
		case msg.Limit == 0:
		case msg.Limit == 1 && msg.Queues && msg.After == 0:
			state.Events = []gamelink.RenderEvent{{Sequence: 4, Frame: 61, Stage: "dependency", Reason: "same_queue",
				Producer: 3, Consumer: 3, Fence: 4, Required: 1<<60 + 1, Completed: 1 << 60}}
			state.NextAfter, state.More = 4, true
		case msg.Limit == 1 && msg.After == 0:
			state.Events = []gamelink.RenderEvent{{Sequence: 1, Frame: 5, Stage: "dispatch", Reason: "bind_tables"}}
			state.NextAfter, state.More = 1, true
		case msg.After == 4353 && msg.Limit == 64:
			state.Events = []gamelink.RenderEvent{
				{Sequence: 4354, Frame: 62, Stage: "prepare", Reason: "pending_write"},
			}
			state.NextAfter = 4354
		default:
			return nil, errors.New("unexpected diagnostic page")
		}
		return state, nil
	case gamelink.WatchVars:
		g.watch = msg
		return gamelink.WatchVarsReply{Mode: msg.Mode}, nil
	case gamelink.BeginTrial:
		if g.trial != 0 {
			return nil, &gamelink.RemoteError{Code: "BUSY"}
		}
		g.trial = msg.ID
		if g.afterBegin != nil {
			g.afterBegin()
		}
		return gamelink.TrialState{ID: msg.ID, Status: gamelink.TrialActive, ReceiveSequence: g.trialSequence}, nil
	case gamelink.EndTrial:
		if g.trial != msg.ID {
			return nil, &gamelink.RemoteError{Code: "UNKNOWN_TRIAL"}
		}
		g.trial = 0
		return gamelink.TrialState{ID: msg.ID, Status: gamelink.TrialEnded}, nil
	case gamelink.GetActiveMods:
		return gamelink.ActiveModsReply{Frame: 1 << 60, Mods: g.mods, Conflicts: []gamelink.ActiveConflict{
			{Kind: gamelink.OverrideShader, Hash: 0xfedcba9876543210, IniPaths: []string{"a.ini", "b.ini"}},
		}}, nil
	case gamelink.SetVars:
		g.writes++
		return gamelink.VarsApplied{Frame: 13, Values: []gamelink.Var{
			{Name: msg.Vars[0].Name, Exists: true, Value: msg.Vars[0].Value},
			{Name: "$locked", Exists: true, Value: 0}, {Name: "$missing"},
		}}, nil
	case gamelink.GetVars:
		return gamelink.VarsReply{Values: []gamelink.Var{{Name: "$a", Exists: true, Value: float32(g.writes)}}}, nil
	case gamelink.GetTriggerBindings:
		return gamelink.TriggerBindingsReply{
			Bindings: []gamelink.KeyBinding{{ID: 1<<40 | 3, Kind: gamelink.KeyBindingCycle, CurrentIndex: 2}},
		}, nil
	case gamelink.TriggerBinding:
		if msg.Action == gamelink.BindingHold {
			return gamelink.BindingTriggered{After: 0}, nil
		}
		if msg.Action == gamelink.BindingRelease {
			g.released <- msg.ID
			return gamelink.BindingTriggered{After: -1}, nil
		}
		if msg.ID != 1<<40|3 || msg.ExpectedIndex != 2 || msg.Action != gamelink.BindingPrevious ||
			msg.Operation != 0xf1 {
			return nil, fmt.Errorf("unexpected trigger: %+v", msg)
		}
		return gamelink.BindingTriggered{Before: 2, After: 1, Transitioning: true}, nil
	case gamelink.GetKeyBindings:
		return gamelink.KeyBindingsReply{Bindings: []gamelink.KeyBinding{
			{
				Kind:         gamelink.KeyBindingCycle,
				Section:      "KeyCycle",
				Keys:         []string{"x"},
				BackKeys:     []string{},
				CurrentIndex: 1,
				ConditionMet: len(g.mods) == 0,
				Vars: []gamelink.KeyBindingVar{
					{Name: "$a", CurrentValue: 1, CycleValues: []float32{0, 1}},
					{Name: "$b", CurrentValue: float32(math.NaN()), CycleValues: []float32{float32(math.Inf(1)), 2}},
				},
			},
		}}, nil
	case gamelink.SetToggleLock:
		return gamelink.ToggleLockApplied(msg), nil
	case gamelink.GetToggleLocks:
		return gamelink.ToggleLocks{Directories: []string{"one", "two", "three"}}, nil
	case gamelink.ReloadConfig:
		g.emit(gamelink.Event{Kind: gamelink.EventReloaded, ReceiveSequence: 1, Frame: 5})
		g.emit(gamelink.Event{Kind: gamelink.EventReloaded, ReceiveSequence: 3, Frame: 17})
		return gamelink.ReloadQueued{ReceiveSequence: 2, Frame: 16}, nil
	case gamelink.GetDiagnostics:
		return gamelink.DiagnosticsReply{
			ReloadFrame: 17,
			LoadedInis:  12,
			Diagnostics: []gamelink.Diagnostic{{Level: gamelink.DiagnosticWarning}},
		}, nil
	default:
		return nil, errors.New("unexpected game request")
	}
}

func (g *gameFixture) CaptureGameWindow(
	_ context.Context,
	pid uint32,
	rect image.Rectangle,
	_, _ int,
) (platform.CaptureResult, error) {
	if pid != 42 || rect != image.Rect(2, 4, 6, 8) {
		return platform.CaptureResult{}, errors.New("incorrect target or crop")
	}
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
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

func gameClient(t *testing.T, game *gameFixture, permissions Permissions) *mcp.ClientSession {
	t.Helper()
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ep := serve(t,
		listener,
		profile{Config: Config{Permissions: permissions}, Token: "fixture"},
		gamecontrol.New(game, game, nil),
	)
	t.Cleanup(ep.close)
	return connect(t, "http://"+listener.Addr().String()+"/mcp", "fixture", "2025-11-25")
}

func invoke[T any](t *testing.T, client *mcp.ClientSession, name string, input any) T {
	t.Helper()
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: input})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("%s: %v", name, result.Content[0])
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestHoldOwnership(t *testing.T) {
	game := &gameFixture{released: make(chan uint64, 2), state: gamelink.State{
		PID: 42, Session: gamelink.SessionID{PID: 42, Generation: 2}, Status: gamelink.StatusConnected,
		Info: gamelink.HelloReply{Capabilities: gamelink.CapabilityTriggerBinding},
	}}
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ep := serve(
		t,
		listener,
		profile{Config: Config{Permissions: Permissions{Read: true, Control: true}}, Token: "fixture"},
		gamecontrol.New(game, game, nil),
	)
	t.Cleanup(ep.close)
	url := "http://" + listener.Addr().String() + "/mcp"
	first := connect(t, url, "fixture", "2025-11-25")
	second := connect(t, url, "fixture", "2025-11-25")
	id := invoke[sessionList](t, first, "xxmi_list_sessions", struct{}{}).Sessions[0].ID
	in := bindingAction{
		target:    target{id},
		Binding:   gamecontrol.BindingID(id, 5),
		Action:    "hold",
		Operation: "f2",
		HoldMS:    5000,
	}
	invoke[bindingOutcome](t, first, "xxmi_trigger_binding", in)
	in.Action, in.Operation, in.HoldMS = "release", "f3", 0
	reply, err := second.CallTool(t.Context(), &mcp.CallToolParams{Name: "xxmi_trigger_binding", Arguments: in})
	if err != nil || !reply.IsError {
		t.Fatalf("foreign release: %v %v", reply, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case binding := <-game.released:
		if binding != 5 {
			t.Fatalf("released binding %d", binding)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("hold survived client disconnect")
	}
}

func TestTriggerBinding(t *testing.T) {
	game := &gameFixture{
		state: gamelink.State{
			PID:     42,
			Session: gamelink.SessionID{PID: 42, Generation: 2},
			Status:  gamelink.StatusConnected,
			Info: gamelink.HelloReply{
				Capabilities: gamelink.CapabilityTriggerBinding | gamelink.CapabilityKeyBindings,
			},
		},
	}
	client := gameClient(t, game, Permissions{Read: true, Control: true})
	id := invoke[sessionList](t, client, "xxmi_list_sessions", struct{}{}).Sessions[0].ID
	key := invoke[bindings](t, client, "xxmi_get_key_bindings", target{id}).Bindings.Items[0]
	in := bindingAction{target: target{id}, Binding: key.ID, Action: "previous", Operation: "f1", Expected: &key.Index}
	out := invoke[bindingOutcome](t, client, "xxmi_trigger_binding", in)
	if out.Before != 2 || out.After != 1 || !out.Transitioning {
		t.Fatalf("trigger: %+v", out)
	}
	in.Binding = "old-" + key.ID
	reply, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "xxmi_trigger_binding", Arguments: in})
	if err != nil || !reply.IsError {
		t.Fatalf("foreign binding: %v, %v", reply, err)
	}
}

func TestDiagnosticsDuringTrial(t *testing.T) {
	game := &gameFixture{state: gamelink.State{
		Status: gamelink.StatusConnected, Session: gamelink.SessionID{PID: 42, Generation: 1},
		Info: gamelink.HelloReply{Capabilities: gamelink.CapabilityRenderDiagnostics | gamelink.CapabilityTrial},
	}}
	controller := gamecontrol.New(game, game, nil)
	r := &resources{monitor: controller.Monitor(t.Context())}
	defer r.monitor.Close()
	session := target{controller.Sessions()[0].ID}
	start, err := r.beginDiagnostics(t.Context(), "owner", diagnosticStart{target: session, Mode: "dependencies"})
	if err != nil {
		t.Fatal(err)
	}
	trial, _, err := r.monitor.BeginTrial(
		t.Context(),
		"owner",
		session.Session,
		[]gamelink.Assign{{Name: "$x", Value: 1}},
		30000,
	)
	if err != nil {
		t.Fatal(err)
	}
	id := diagnosticID{target: session, Diagnostics: start.Diagnostics}
	if _, err = r.diagnosticSummary(t.Context(), "owner", id, gamelink.DiagnosticsQuery); err != nil {
		t.Fatalf("query during trial: %v", err)
	}
	if _, err = r.diagnosticSummary(t.Context(), "owner", id, gamelink.DiagnosticsEnd); err != nil {
		t.Fatalf("stop during trial: %v", err)
	}
	in := diagnosticStart{target: session, Trial: trial}
	if _, err := r.beginDiagnostics(t.Context(), "other", in); err == nil {
		t.Fatal("another owner used the trial")
	}
	if _, err := r.beginDiagnostics(t.Context(), "owner", in); err != nil {
		t.Fatalf("start during owned trial: %v", err)
	}
	if _, err := r.monitor.EndTrial(t.Context(), "owner", session.Session, trial); err != nil {
		t.Fatal(err)
	}
}

func TestLODDiagnostics(t *testing.T) {
	game := &gameFixture{state: gamelink.State{
		Status: gamelink.StatusConnected, Session: gamelink.SessionID{PID: 42, Generation: 1},
		Info: gamelink.HelloReply{Capabilities: gamelink.CapabilityLODDiagnostics},
	}}
	client := gameClient(t, game, Permissions{Profile: true})
	session := target{invoke[sessionList](t, client, "xxmi_list_sessions", struct{}{}).Sessions[0].ID}
	start := invoke[diagnosticSummary](
		t,
		client,
		"xxmi_begin_diagnostics",
		diagnosticStart{target: session, Mode: "lod"},
	)
	id := diagnosticID{target: session, Diagnostics: start.Diagnostics}
	page := invoke[diagnosticEvents](t, client, "xxmi_list_diagnostic_events", diagnosticQuery{diagnosticID: id})
	if page.Mode != "lod" || page.Reasons["lod.ambiguous"] != 1 || len(page.Items) != 2 ||
		page.Items[0].Shader != "1000000000000001" || page.Items[0].Blend != "0000000a" ||
		page.Items[0].Candidates == nil || *page.Items[0].Candidates != 2 {
		t.Fatalf("lost LOD evidence: %+v", page)
	}
	if count := page.Items[1].Candidates; count == nil || *count != 0 {
		t.Fatalf("expected explicit zero candidates, got %v", count)
	}
	frozen := invoke[diagnosticSummary](t, client, "xxmi_end_diagnostics", id)
	if frozen.Recording || frozen.Dependencies != 2 || frozen.LostDependencies != 0 {
		t.Fatalf("incomplete LOD summary: %+v", frozen)
	}
}

func TestRenderDiagnostics(t *testing.T) {
	game := &gameFixture{state: gamelink.State{
		Status:  gamelink.StatusConnected,
		Session: gamelink.SessionID{PID: 42, Generation: 1},
		Info:    gamelink.HelloReply{Capabilities: gamelink.CapabilityRenderDiagnostics},
	}}
	read := gameClient(t, game, Permissions{Read: true})
	if _, err := read.CallTool(
		t.Context(),
		&mcp.CallToolParams{Name: "xxmi_begin_diagnostics", Arguments: diagnosticStart{}},
	); err == nil {
		t.Fatal("read-only client could start a recording")
	}
	client := gameClient(t, game, Permissions{Profile: true})
	session := target{invoke[sessionList](t, client, "xxmi_list_sessions", struct{}{}).Sessions[0].ID}
	start := invoke[diagnosticSummary](
		t,
		client,
		"xxmi_begin_diagnostics",
		diagnosticStart{target: session, Mode: "dependencies"},
	)
	id := diagnosticID{target: session, Diagnostics: start.Diagnostics}
	first := invoke[diagnosticEvents](
		t,
		client,
		"xxmi_list_diagnostic_events",
		diagnosticQuery{diagnosticID: id, Limit: 1},
	)
	if len(first.Items) != 1 || first.Items[0].Frame != "5" || !first.More || first.NextAfter != 1 ||
		first.LostDependencies != 2 ||
		first.LostFailures != 0 {
		t.Fatalf("lost independent failure history: %+v", first)
	}
	queues := invoke[diagnosticEvents](
		t,
		client,
		"xxmi_get_queue_dependencies",
		diagnosticQuery{diagnosticID: id, Limit: 1},
	)
	if len(queues.Items) != 1 || queues.Items[0].Required != "1152921504606846977" || !queues.More ||
		queues.NextAfter != 4 {
		t.Fatalf("lost queue decision or fence precision: %+v", queues)
	}
	last := invoke[diagnosticEvents](
		t,
		client,
		"xxmi_list_diagnostic_events",
		diagnosticQuery{diagnosticID: id, After: 4353},
	)
	if len(last.Items) != 1 || last.Items[0].Sequence != 4354 || last.More {
		t.Fatalf("unexpected final page: %+v", last)
	}
	frozen := invoke[diagnosticSummary](t, client, "xxmi_end_diagnostics", id)
	if frozen.Recording || frozen.Reasons["dispatch.bind_tables"] != 1 {
		t.Fatalf("incomplete stop summary: %+v", frozen)
	}
}

func TestGameTools(t *testing.T) {
	game := &gameFixture{
		state: gamelink.State{
			PID:     42,
			Session: gamelink.SessionID{PID: 42, Generation: 1},
			Status:  gamelink.StatusConnected,
			Info: gamelink.HelloReply{
				RenderAPI: gamelink.RenderVulkan,
				Capabilities: gamelink.CapabilityActiveMods | gamelink.CapabilityVars | gamelink.CapabilityReload |
					gamelink.CapabilityToggleLock | gamelink.CapabilityKeyBindings,
			},
		},
	}
	readOnly := gameClient(t, game, Permissions{Read: true})
	readSession := invoke[sessionList](t, readOnly, "xxmi_list_sessions", struct{}{}).Sessions[0]
	blocked := &mcp.CallToolParams{
		Name:      "xxmi_set_variables",
		Arguments: assignments{target: target{readSession.ID}, Variables: []assignment{{"$a", 1}}},
	}
	if _, err := readOnly.CallTool(t.Context(), blocked); err == nil {
		t.Fatal("read-only client can call the write tool")
	}
	client := gameClient(t, game, Permissions{Read: true, Control: true, Screen: true})
	sessions := invoke[sessionList](t, client, "xxmi_list_sessions", struct{}{})
	if len(sessions.Sessions) != 1 || sessions.Sessions[0].API != "Vulkan" {
		t.Fatalf("games: %+v", sessions)
	}
	id := sessions.Sessions[0].ID
	if got := invoke[gamecontrol.Session](t, client, "xxmi_get_session", target{id}); got.ID != id {
		t.Fatal("wrong game")
	}
	locks := invoke[page[string]](t, client, "xxmi_get_toggle_locks", listing{target: target{id}, Limit: 1, Offset: 1})
	if len(locks.Items) != 1 || locks.Items[0] != "two" || locks.Next == nil || *locks.Next != 2 {
		t.Fatalf("locks: %+v", locks)
	}
	locked := invoke[lock](
		t,
		client,
		"xxmi_set_toggle_lock",
		map[string]any{"session": id, "directory": "one", "locked": true},
	)
	if !locked.Locked || locked.Directory != "one" {
		t.Fatalf("lock: %+v", locked)
	}
	keys := invoke[bindings](t, client, "xxmi_get_key_bindings", target{id})
	if len(keys.Bindings.Items) != 1 || len(keys.Bindings.Items[0].Vars) != 2 {
		t.Fatalf("cycle: %+v", keys)
	}
	bound := keys.Bindings.Items[0].Vars
	if *bound[0].Cycle[1] != 1 || bound[1].Current != nil || bound[1].Cycle[0] != nil || *bound[1].Cycle[1] != 2 {
		t.Fatalf("binding values: %+v", bound)
	}
	active := invoke[activeResult](t, client, "xxmi_get_active_mods", map[string]any{"session": id, "filter": "b.ini"})
	if active.Frame != "1152921504606846976" || len(active.Conflicts.Items) != 1 ||
		active.Conflicts.Items[0].Hash != "fedcba9876543210" {
		t.Fatalf("lost frame or hash precision: %+v", active)
	}
	input := assignments{target: target{id}, Variables: []assignment{{"$a", 1}, {"$locked", 1}, {"$missing", 1}}}
	applied := invoke[variables](t, client, "xxmi_set_variables", input)
	if len(applied.Values) != 3 || !*applied.Values[0].Matches || *applied.Values[1].Matches ||
		applied.Values[2].Exists {
		t.Fatalf("unexpected confirmation: %+v", applied)
	}
	actual := invoke[variables](t, client, "xxmi_get_variables", variableNames{target{id}, []string{"$a"}})
	if len(actual.Values) != 1 || *actual.Values[0].Value != 1 {
		t.Fatalf("read-back: %+v", actual)
	}
	loaded := invoke[loadResult](t, client, "xxmi_reload_config", target{id})
	report := invoke[diagnostics](t, client, "xxmi_get_diagnostics", target{id})
	if report.ReloadFrame != loaded.ReloadFrame || report.Diagnostics.Items[0].Level != "warning" {
		t.Fatalf("diagnostics: %+v", report)
	}
	if loaded.ReloadFrame != "17" || loaded.QueuedFrame != "16" || loaded.Warnings != 1 {
		t.Fatalf("wrong reload: %+v", loaded)
	}
	screenshot, err := client.CallTool(
		t.Context(),
		&mcp.CallToolParams{
			Name:      "xxmi_capture_screen",
			Arguments: capture{target: target{id}, Region: &crop{2, 4, 4, 4}},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	data, ok := screenshot.Content[0].(*mcp.ImageContent)
	if !ok || data.MIMEType != "image/png" {
		t.Fatalf("missing PNG: %v", screenshot.Content)
	}
	game.mu.Lock()
	game.state.Session.Generation++
	game.mu.Unlock()
	stale, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "xxmi_set_variables", Arguments: input})
	if err != nil {
		t.Fatal(err)
	}
	game.mu.Lock()
	defer game.mu.Unlock()
	if !stale.IsError || game.writes != 1 {
		t.Fatal("old session modified a reconnected game")
	}
}
