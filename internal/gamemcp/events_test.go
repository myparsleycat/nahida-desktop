package gamemcp

import (
	"context"
	"errors"
	"net"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamelink"
)

type cleanupFixture struct {
	gameFixture
	unresponsive                        bool
	stallProfile                        bool
	stallRelease                        bool
	held                                bool
	hunt, capture, profile, diagnostics uint64
}

func (g *cleanupFixture) RequestSession(
	ctx context.Context,
	session gamelink.SessionID,
	msg gamelink.Message,
) (gamelink.Message, error) {
	var active *uint64
	var id uint64
	var begin bool
	var reply gamelink.Message
	switch cmd := msg.(type) {
	case gamelink.TriggerBinding:
		if cmd.Action == gamelink.BindingRelease && g.stallRelease {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		if cmd.Action == gamelink.BindingRelease && g.unresponsive {
			return nil, &gamelink.RemoteError{Code: "BUSY"}
		}
		g.held = cmd.Action == gamelink.BindingHold
		return gamelink.BindingTriggered{}, nil
	case gamelink.Hunt:
		if cmd.Action == gamelink.HuntEnable {
			g.mu.Lock()
			owned := g.hunt == cmd.ID
			g.mu.Unlock()
			if !owned {
				return nil, &gamelink.RemoteError{Code: "UNKNOWN_HUNT"}
			}
			time.Sleep(100 * time.Millisecond)
			return gamelink.HuntState{Enabled: true}, nil
		}
		if cmd.Action != gamelink.HuntBegin && cmd.Action != gamelink.HuntEnd {
			return nil, errors.New("unexpected hunt request")
		}
		active, id, begin = &g.hunt, cmd.ID, cmd.Action == gamelink.HuntBegin
		reply = gamelink.HuntState{}
	case gamelink.Analyse:
		if cmd.Action != gamelink.AnalysisBegin && cmd.Action != gamelink.AnalysisCancel {
			return nil, errors.New("unexpected analysis request")
		}
		active, id, begin = &g.capture, cmd.ID, cmd.Action == gamelink.AnalysisBegin
		reply = gamelink.AnalysisState{Phase: gamelink.AnalysisRecording}
	case gamelink.RenderDiagnostics:
		active, id, begin = &g.diagnostics, cmd.ID, cmd.Action == gamelink.DiagnosticsBegin
		reply = gamelink.RenderDiagnosticState{Mode: cmd.Mode, Recording: begin}
	case gamelink.Profile:
		if cmd.Action != gamelink.ProfileBegin && cmd.Action != gamelink.ProfileCancel {
			return nil, errors.New("unexpected profile request")
		}
		active, id, begin = &g.profile, cmd.ID, cmd.Action == gamelink.ProfileBegin
		reply = gamelink.ProfileState{Phase: gamelink.ProfileWarmup}
		if !begin && g.stallProfile {
			<-ctx.Done()
			return nil, ctx.Err()
		}
	default:
		return g.gameFixture.RequestSession(ctx, session, msg)
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	if begin {
		*active = id
		if g.unresponsive {
			return nil, context.DeadlineExceeded
		}
	} else if g.unresponsive {
		return nil, &gamelink.RemoteError{Code: "BUSY"}
	} else if *active == id && ctx.Err() == nil {
		*active = 0
	}
	return reply, ctx.Err()
}

func TestHuntRenewalDuringCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		game := &cleanupFixture{}
		game.state.Status = gamelink.StatusConnected
		game.state.Info.Capabilities = gamelink.CapabilityHunting
		controller := gamecontrol.New(game, game, nil)
		m := controller.Monitor(t.Context())
		defer m.Close()

		session := controller.Sessions()[0].ID
		handle, _, err := m.Hunt(t.Context(), "owner", session, "", gamelink.Hunt{Action: gamelink.HuntBegin})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2*time.Minute - 50*time.Millisecond)
		enable := gamelink.Hunt{Action: gamelink.HuntEnable}
		if _, _, err := m.Hunt(t.Context(), "owner", session, handle, enable); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if _, _, err := m.Hunt(t.Context(), "owner", session, handle, enable); err != nil {
			t.Fatalf("renewed hunt: %v", err)
		}
		time.Sleep(2*time.Minute + time.Second)
		synctest.Wait()
		if game.hunt != 0 {
			t.Fatal("idle hunt was not released after renewal expired")
		}
	})
}

func TestPendingCleanup(t *testing.T) {
	for _, stage := range []string{"begin", "release"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				game := &cleanupFixture{unresponsive: stage == "begin"}
				game.state.Status = gamelink.StatusConnected
				game.state.Info.Capabilities = gamelink.CapabilityHunting | gamelink.CapabilityAnalysis |
					gamelink.CapabilityProfile | gamelink.CapabilityRenderDiagnostics
				controller := gamecontrol.New(game, game, nil)
				m := controller.Monitor(t.Context())
				defer m.Close()

				session := controller.Sessions()[0].ID
				hunt, _, huntErr := m.Hunt(t.Context(), "owner", session, "", gamelink.Hunt{Action: gamelink.HuntBegin})
				_, _, captureErr := m.Analyse(
					t.Context(),
					"owner",
					gamecontrol.AnalysisRequest{
						Session: session,
						Hunt:    hunt,
						Command: gamelink.Analyse{Action: gamelink.AnalysisBegin},
					},
				)
				_, profileErr := m.StartProfile(t.Context(), "owner", gamecontrol.ProfileRequest{Session: session})
				diagnostics, _, diagErr := m.RenderDiagnostics(
					t.Context(),
					"owner",
					session,
					"",
					"",
					gamelink.RenderDiagnostics{
						Action: gamelink.DiagnosticsBegin, Mode: gamelink.DiagnosticsFailures, DurationMS: 30000,
					},
				)
				for _, err := range []error{huntErr, captureErr, profileErr, diagErr} {
					if (err != nil) != (stage == "begin") {
						t.Fatal("unexpected begin result", err)
					}
				}

				if stage == "release" {
					_, _, err := m.RenderDiagnostics(
						t.Context(),
						"other",
						session,
						diagnostics,
						"",
						gamelink.RenderDiagnostics{
							Action: gamelink.DiagnosticsEnd,
						},
					)
					if err == nil {
						t.Fatal("another owner stopped the recording")
					}
					game.mu.Lock()
					game.unresponsive = true
					game.mu.Unlock()
					m.Release("owner")
				}

				game.mu.Lock()
				game.unresponsive = false
				game.mu.Unlock()
				time.Sleep(time.Second)
				synctest.Wait()
				if game.diagnostics != 0 {
					t.Fatalf("diagnostics still recording after cleanup retry: %d", game.diagnostics)
				}
				if game.hunt != 0 || game.capture != 0 || game.profile != 0 {
					t.Fatalf(
						"active after retry: hunt %d, capture %d, profile %d",
						game.hunt,
						game.capture,
						game.profile,
					)
				}
			})
		})
	}
}

func TestHoldCleanup(t *testing.T) {
	for _, stage := range []string{"shutdown", "retry"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				game := &cleanupFixture{stallRelease: stage == "shutdown"}
				game.state.Status = gamelink.StatusConnected
				game.state.Info.Capabilities = gamelink.CapabilityTriggerBinding | gamelink.CapabilityHunting
				controller := gamecontrol.New(game, game, nil)
				m := controller.Monitor(t.Context())
				session := controller.Sessions()[0].ID

				if _, _, err := m.Hunt(
					t.Context(),
					"owner",
					session,
					"",
					gamelink.Hunt{Action: gamelink.HuntBegin},
				); err != nil {
					t.Fatal(err)
				}
				if _, err := m.Trigger(
					t.Context(),
					"owner",
					session,
					gamecontrol.BindingID(session, 5),
					1,
					"hold",
					5000,
					nil,
				); err != nil {
					t.Fatal(err)
				}

				if stage == "shutdown" {
					m.Close()
					if game.hunt != 0 {
						t.Fatal("stalled hold release prevented hunt cancellation")
					}
					return
				}

				defer m.Close()
				game.mu.Lock()
				game.unresponsive = true
				game.mu.Unlock()
				m.Release("owner")
				game.mu.Lock()
				game.unresponsive = false
				game.mu.Unlock()
				time.Sleep(time.Second)
				synctest.Wait()
				if game.held {
					t.Fatal("busy hold release was not retried")
				}
			})
		})
	}
}

func TestTrialCleanupBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		game := &cleanupFixture{stallProfile: true}
		game.state = gamelink.State{
			Status: gamelink.StatusConnected,
			Info:   gamelink.HelloReply{Capabilities: gamelink.CapabilityTrial | gamelink.CapabilityProfile},
		}
		controller := gamecontrol.New(game, game, nil)
		m := controller.Monitor(t.Context())
		t.Cleanup(m.Close)
		session := controller.Sessions()[0].ID
		trial, _, err := m.BeginTrial(t.Context(), "owner", session, []gamelink.Assign{{Name: "$x", Value: 1}}, 30000)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.StartProfile(
			t.Context(),
			"owner",
			gamecontrol.ProfileRequest{Session: session, Trial: trial},
		); err != nil {
			t.Fatal(err)
		}
		m.Release("owner")
		if game.trial != 0 {
			t.Fatal("timed-out profile cleanup prevented trial restoration")
		}
	})
}

func TestCancelAfterTrialApplied(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	game := &gameFixture{
		afterBegin: cancel,
		state: gamelink.State{
			Session: gamelink.SessionID{PID: 7, Generation: 1},
			Status:  gamelink.StatusConnected,
			Info:    gamelink.HelloReply{Capabilities: gamelink.CapabilityTrial},
		},
	}
	controller := gamecontrol.New(game, game, nil)
	monitor := controller.Monitor(t.Context())
	defer monitor.Close()
	_, _, err := monitor.BeginTrial(
		ctx,
		"owner",
		controller.Sessions()[0].ID,
		[]gamelink.Assign{{Name: "$x", Value: 1}},
		5000,
	)
	game.mu.Lock()
	defer game.mu.Unlock()
	if !errors.Is(err, context.Canceled) || game.trial != 0 {
		t.Fatalf("canceled preview still active: %d, %v", game.trial, err)
	}
}

func TestTrialEndedWithoutSubscription(t *testing.T) {
	game := &gameFixture{
		state: gamelink.State{
			Session: gamelink.SessionID{PID: 7, Generation: 1},
			Status:  gamelink.StatusConnected,
			Info: gamelink.HelloReply{
				Capabilities: gamelink.CapabilityTrial | gamelink.CapabilityVars | gamelink.CapabilityProfile,
			},
		},
	}
	controller := gamecontrol.New(game, game, nil)
	monitor := controller.Monitor(t.Context())
	defer monitor.Close()
	session := controller.Sessions()[0].ID
	vars := []gamelink.Assign{{Name: "$x", Value: 1}}
	for i, kind := range []gamelink.EventKind{gamelink.EventTrialEnded, gamelink.EventReloaded} {
		sequence := uint64(2*i + 1)
		game.trialSequence = sequence
		end := func() { game.emit(gamelink.Event{Kind: kind, ReceiveSequence: sequence + 1}) }
		if i == 0 {
			game.afterBegin = end
		} else {
			game.afterBegin = nil
		}
		handle, _, err := monitor.BeginTrial(t.Context(), "owner", session, vars, 5000)
		if err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			game.emit(gamelink.Event{Kind: gamelink.EventTrialEnded, ReceiveSequence: sequence - 1})
			if _, err := controller.SetVariables(t.Context(), session, vars); err == nil {
				t.Fatal("previous event unlocked a new trial")
			}
			end()
		}
		if _, err := controller.SetVariables(t.Context(), session, vars); err != nil {
			t.Errorf("write after trial ended: %v", err)
		}
		_, err = monitor.StartProfile(t.Context(), "owner", gamecontrol.ProfileRequest{Session: session, Trial: handle})
		if err == nil || err.Error() != "UNKNOWN_TRIAL" {
			t.Errorf("profile with ended trial: %v", err)
		}
		if _, err := monitor.EndTrial(t.Context(), "owner", session, handle); err != nil {
			t.Fatalf("retrieve ended trial: %v", err)
		}
	}
}

func TestFirstSampleBeforeSubscribeReturns(t *testing.T) {
	game := &gameFixture{
		state: gamelink.State{
			Session: gamelink.SessionID{PID: 7, Generation: 1},
			Status:  gamelink.StatusConnected,
			Info:    gamelink.HelloReply{Capabilities: gamelink.CapabilityActiveMods | gamelink.CapabilityKeyBindings},
		},
	}
	client := gameClient(t, game, Permissions{Read: true})
	session := invoke[sessionList](t, client, "xxmi_list_sessions", struct{}{}).Sessions[0].ID
	filter := gamecontrol.EventFilter{Session: session, Kinds: []string{"key_bindings", "active_mods"}}
	handle := invoke[subscriptionID](t, client, "xxmi_subscribe", filter)
	game.mu.Lock()
	game.mods = []gamelink.ActiveMod{{IniPath: "example.ini"}}
	game.mu.Unlock()
	result := invoke[gamecontrol.EventBatch](
		t,
		client,
		"xxmi_read_events",
		eventQuery{subscriptionID: handle, Limit: 2, Collect: true, WaitMS: 3000},
	)
	var kinds []string
	for _, e := range result.Events {
		kinds = append(kinds, e.Kind)
	}
	slices.Sort(kinds)
	if result.Lost || !slices.Equal(kinds, []string{"active_mods", "key_bindings"}) {
		t.Fatalf("missed first change: %+v", result)
	}
}

func TestBuiltinSessionOwnership(t *testing.T) {
	game := &gameFixture{
		state: gamelink.State{
			PID:     42,
			Session: gamelink.SessionID{PID: 42, Generation: 1},
			Status:  gamelink.StatusConnected,
			Info:    gamelink.HelloReply{Capabilities: gamelink.CapabilityTrial | gamelink.CapabilityVars},
		},
	}
	s := &Service{games: gamecontrol.New(game, game, nil)}
	defer s.Close()
	if err := s.OpenLocal(Builtin, Permissions{Read: true, Control: true}); err != nil {
		t.Fatal(err)
	}
	a, err := s.ConnectBuiltin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	b, err := s.ConnectBuiltin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	id := invoke[sessionList](t, a, "xxmi_list_sessions", struct{}{}).Sessions[0].ID
	in := preview{
		assignments: assignments{target: target{id}, Variables: []assignment{{Name: "$a", Value: 3}}},
		DurationMS:  30000,
	}
	trial := invoke[trialState](t, a, "xxmi_begin_trial", in)
	reply, err := b.CallTool(
		t.Context(),
		&mcp.CallToolParams{Name: "xxmi_end_trial", Arguments: endTrial{target{id}, trial.Trial}},
	)
	if err != nil || !reply.IsError {
		t.Fatalf("foreign trial released: %v, %v", reply, err)
	}
	s.CloseLocal(Builtin)
	game.mu.Lock()
	defer game.mu.Unlock()
	if game.trial != 0 {
		t.Fatal("revoked trial was not restored")
	}
}

func TestSharedWatchAndTrialOwnership(t *testing.T) {
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	game := &gameFixture{
		state: gamelink.State{
			PID:     42,
			Session: gamelink.SessionID{PID: 42, Generation: 1},
			Status:  gamelink.StatusConnected,
			Info: gamelink.HelloReply{
				Capabilities: gamelink.CapabilityTrial | gamelink.CapabilitySharedWatch | gamelink.CapabilityVars,
			},
		},
	}
	ep := serve(t,
		listener,
		profile{Config: Config{Permissions: Permissions{Read: true, Control: true}}, Token: "fixture"},
		gamecontrol.New(game, game, nil),
	)
	t.Cleanup(ep.close)
	url := "http://" + listener.Addr().String() + "/mcp"
	first := connect(t, url, "fixture", "2025-11-25")
	second := connect(t, url, "fixture", "2026-07-28")
	session := invoke[sessionList](t, first, "xxmi_list_sessions", struct{}{}).Sessions[0].ID
	subscribe := func(client *mcp.ClientSession, name string) subscriptionID {
		return invoke[subscriptionID](
			t,
			client,
			"xxmi_subscribe",
			gamecontrol.EventFilter{Session: session, Kinds: []string{"variable"}, Names: []string{name}},
		)
	}
	a := subscribe(first, "$a")
	b := subscribe(second, "$b")
	game.mu.Lock()
	watch := game.watch
	for i := range 300 {
		game.emit(
			gamelink.VarChanged{
				Frame:   uint64(i),
				Source:  gamelink.VarChangeDesktop,
				Changes: []gamelink.VarChange{{Name: "$a", NewValue: float32(i)}},
			},
		)
	}
	game.emit(
		gamelink.VarChanged{
			Frame:   301,
			Source:  gamelink.VarChangeKey,
			Changes: []gamelink.VarChange{{Name: "$B", NewValue: 2}},
		},
	)
	game.mu.Unlock()
	if watch.Mode != gamelink.WatchVarsAdditional || !slices.Equal(watch.Names, []string{"$a", "$b"}) {
		t.Fatalf("combined watch: %+v", watch)
	}
	one := invoke[gamecontrol.EventBatch](t, second, "xxmi_read_events", eventQuery{subscriptionID: b, WaitMS: 500})
	if one.Lost || len(one.Events) != 1 || one.Events[0].Source != "key" || one.Events[0].Name != "$B" {
		t.Fatalf("unrelated events: %+v", one)
	}
	batch := invoke[gamecontrol.EventBatch](t, first, "xxmi_read_events", eventQuery{subscriptionID: a, Limit: 2})
	if !batch.Lost || batch.Cursor != 46 || len(batch.Events) != 2 || *batch.Events[0].Value != 44 {
		t.Fatalf("overflow: %+v", batch)
	}
	next := invoke[gamecontrol.EventBatch](
		t,
		first,
		"xxmi_read_events",
		eventQuery{subscriptionID: a, After: batch.Cursor, Limit: 1},
	)
	if next.Lost || len(next.Events) != 1 || *next.Events[0].Value != 46 {
		t.Fatalf("cursor: %+v", next)
	}
	timeout := invoke[gamecontrol.EventBatch](
		t,
		second,
		"xxmi_read_events",
		eventQuery{subscriptionID: b, After: one.Cursor, WaitMS: 10},
	)
	if !timeout.TimedOut || timeout.Cursor != one.Cursor {
		t.Fatal("empty wait advanced the cursor")
	}
	input := preview{
		assignments: assignments{target: target{session}, Variables: []assignment{{Name: "$a", Value: 3}}},
		DurationMS:  30000,
	}
	trial := invoke[trialState](t, first, "xxmi_begin_trial", input)
	for _, params := range []*mcp.CallToolParams{
		{Name: "xxmi_unsubscribe", Arguments: a},
		{Name: "xxmi_end_trial", Arguments: endTrial{target{session}, trial.Trial}},
		{Name: "xxmi_set_variables", Arguments: input.assignments},
	} {
		result, err := second.CallTool(t.Context(), params)
		if err != nil || !result.IsError {
			t.Fatalf("second client %s: %v, %v", params.Name, result, err)
		}
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		game.mu.Lock()
		restored := game.trial == 0 && slices.Equal(game.watch.Names, []string{"$b"}) && game.writes == 0
		game.mu.Unlock()
		if restored {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("disconnect failed to release only the departing client's resources")
		}
		time.Sleep(time.Millisecond)
	}
	invoke[struct{}](t, second, "xxmi_unsubscribe", b)
	game.mu.Lock()
	defer game.mu.Unlock()
	if game.watch.Mode != gamelink.WatchVarsClearAdditional {
		t.Fatalf("overlay watch overwritten: %+v", game.watch)
	}
}
