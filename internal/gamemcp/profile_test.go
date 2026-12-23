package gamemcp

import (
	"context"
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamelink"
)

type timingFixture struct {
	gameFixture
	wrongPage  bool
	queryDelay time.Duration
	pageDelay  time.Duration
	recording  bool
	cancelled  bool
}

func (g *timingFixture) RequestSession(
	ctx context.Context,
	id gamelink.SessionID,
	msg gamelink.Message,
) (gamelink.Message, error) {
	cmd, ok := msg.(gamelink.Profile)
	if !ok {
		return g.gameFixture.RequestSession(ctx, id, msg)
	}
	if cmd.Action == gamelink.ProfileBegin {
		return gamelink.ProfileState{Phase: gamelink.ProfileWarmup}, nil
	}
	if cmd.Action == gamelink.ProfileCancel {
		g.cancelled = true
		return gamelink.ProfileState{Phase: gamelink.ProfileCancelled}, ctx.Err()
	}
	delay := g.queryDelay
	if cmd.Offset != 0 {
		delay = g.pageDelay
	}
	if delay > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
	if g.recording {
		g.recording = false
		return gamelink.ProfileState{Phase: gamelink.ProfileRecording}, nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	s := gamelink.ProfileState{Phase: gamelink.ProfileComplete, Recorded: 513, Offset: cmd.Offset}
	for i := cmd.Offset; i < min(cmd.Offset+cmd.Limit, s.Recorded); i++ {
		s.Samples = append(s.Samples, gamelink.ProfileFrame{Frame: uint64(i), IntervalNS: 1000000})
	}
	if cmd.Offset > 0 {
		if g.wrongPage {
			s.Offset = 0
		}
		s.Samples[0].IntervalNS = 50000000
	}
	return s, nil
}

func (g *timingFixture) setup(t *testing.T) (*resources, target) {
	t.Helper()
	g.state = gamelink.State{
		Session: gamelink.SessionID{PID: 4, Generation: 1},
		Status:  gamelink.StatusConnected,
		Info:    gamelink.HelloReply{Capabilities: gamelink.CapabilityProfile},
	}
	controller := gamecontrol.New(g, g, nil)
	r := &resources{monitor: controller.Monitor(t.Context()), permissions: Permissions{Profile: true}}
	return r, target{controller.Sessions()[0].ID}
}

func TestProfileWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		game := &timingFixture{recording: true, queryDelay: 150 * time.Millisecond}
		r, id := game.setup(t)
		defer r.monitor.Close()
		job, err := r.monitor.StartProfile(
			t.Context(),
			"owner",
			gamecontrol.ProfileRequest{Session: id.Session, Frames: 513},
		)
		if err != nil {
			t.Fatal(err)
		}
		query := profileQuery{listing: listing{target: id}, Profile: job.ID, WaitMS: 400}
		out, err := r.getProfile(t.Context(), "owner", query)
		if err != nil || out.Phase != "recording" || game.cancelled {
			t.Fatalf("last confirmed profile: %s %v", out.Phase, err)
		}
		query.WaitMS = 50
		if _, err := r.getProfile(t.Context(), "owner", query); err == nil {
			t.Fatal("no reply before deadline")
		}
		game.queryDelay = 9 * time.Second
		query.WaitMS = 10000
		if _, err := r.getProfile(t.Context(), "owner", query); err == nil {
			t.Fatal("ignored game timeout")
		}
		game.queryDelay = 0
		game.pageDelay = 300 * time.Millisecond
		query.View, query.WaitMS = "frames", 100
		if _, err := r.getProfile(t.Context(), "owner", query); !errors.Is(err, errWaitExpired) {
			t.Errorf("incomplete terminal page: %v", err)
		}
		query.WaitMS = 0
		out, err = r.getProfile(t.Context(), "owner", query)
		if err != nil || len(out.Frames) != 513 {
			t.Fatalf("requery: %s %v", out.Phase, err)
		}
	})
}

func TestFrameTimeDeadline(t *testing.T) {
	for _, tc := range []struct {
		status    string
		waitMS    int
		delay     time.Duration
		threshold float64
		cancel    bool
	}{
		{"timed_out", 100, 0, 33, true},
		{"timed_out", 10000, 300 * time.Millisecond, 33, false},
		{"matched", 10000, 50 * time.Millisecond, 33, false},
		{"no_match", 10000, 50 * time.Millisecond, 60, false},
	} {
		t.Run(tc.status, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				game := &timingFixture{recording: true, queryDelay: 4850 * time.Millisecond, pageDelay: tc.delay}
				r, id := game.setup(t)
				defer r.monitor.Close()
				in := collection{
					target: id, WaitMS: tc.waitMS,
					When:    &condition{Condition: gamecontrol.Condition{Kind: "frame_time"}},
					Profile: &gamecontrol.ProfileRequest{Session: id.Session, Frames: 513, Threshold: tc.threshold},
				}
				start := time.Now()
				out, err := r.collect(t.Context(), "owner", in)
				if err != nil || out.Status != tc.status || out.Profile == nil || game.cancelled != tc.cancel {
					t.Fatalf("collection: %s, cancelled=%v, %v", out.Status, game.cancelled, err)
				}
				if tc.status == "timed_out" {
					if elapsed := time.Since(start); elapsed != time.Duration(tc.waitMS)*time.Millisecond {
						t.Fatalf("expected timeout at %d ms, got %v", tc.waitMS, elapsed)
					}
					if out.Snapshot != nil || out.Trigger != nil {
						t.Fatal("triggered after the deadline")
					}
					if tc.cancel {
						if out.Profile.Phase != "cancelled" {
							t.Fatal("unfinished profile was not cancelled")
						}
						return
					}
					report, err := r.monitor.Profile(
						t.Context(),
						"owner",
						id.Session,
						out.Profile.ID,
						gamelink.ProfileQuery,
					)
					if err != nil || len(report.Frames) != 513 || report.Statistics.Worst.Frame != "512" {
						t.Fatalf("incomplete result after timeout: %d frames, %v", len(report.Frames), err)
					}
				}
			})
		})
	}
}

func TestProfilePages(t *testing.T) {
	game := &timingFixture{wrongPage: true}
	game.state = gamelink.State{
		Session: gamelink.SessionID{PID: 4, Generation: 1},
		Status:  gamelink.StatusConnected,
		Info:    gamelink.HelloReply{Capabilities: gamelink.CapabilityProfile},
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ep := serve(t,
		listener,
		profile{Config: Config{Permissions: Permissions{Profile: true}}, Token: "fixture"},
		gamecontrol.New(game, game, nil),
	)
	t.Cleanup(ep.close)
	url := "http://" + listener.Addr().String() + "/mcp"
	c := connect(t, url, "fixture", "2025-11-25")
	other := connect(t, url, "fixture", "2025-11-25")
	id := target{invoke[sessionList](t, c, "xxmi_list_sessions", struct{}{}).Sessions[0].ID}
	st := invoke[gamecontrol.ProfileReport](
		t,
		c,
		"xxmi_start_profile",
		gamecontrol.ProfileRequest{Session: id.Session, Frames: 513},
	)
	query := profileQuery{listing: listing{target: id}, Profile: st.ID, View: "spikes"}
	out, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: "xxmi_get_profile", Arguments: query})
	if err != nil || !out.IsError {
		t.Fatalf("inconsistent page accepted: %v %v", out, err)
	}
	game.mu.Lock()
	game.wrongPage = false
	game.mu.Unlock()
	result := invoke[profileResult](t, c, "xxmi_get_profile", query)
	if result.Samples.Total != 1 || result.Samples.Items[0].Frame != "512" || result.Statistics.Worst.MS != 50 {
		t.Fatalf("lost spike on page boundary: %+v", result)
	}
	out, err = other.CallTool(t.Context(), &mcp.CallToolParams{Name: "xxmi_get_profile", Arguments: query})
	if err != nil || !out.IsError {
		t.Fatalf("profile leaked to another client: %v %v", out, err)
	}
}
