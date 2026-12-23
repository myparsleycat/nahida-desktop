package gamemcp

import (
	"context"
	"net"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamelink"
)

type timingFixture struct {
	gameFixture
	wrongPage bool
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
