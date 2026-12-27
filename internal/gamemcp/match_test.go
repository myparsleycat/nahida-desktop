package gamemcp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamelink"
)

func TestMatchBaseline(t *testing.T) {
	ctx := t.Context()
	store, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	capture := func(generation uint64, hash string) (*resources, matchQuery) {
		t.Helper()
		g := &analysisFixture{root: t.TempDir()}
		g.state = gamelink.State{
			Importer: "GIMI",
			Session:  gamelink.SessionID{PID: 42, Generation: generation},
			Status:   gamelink.StatusConnected,
			Info:     gamelink.HelloReply{Capabilities: gamelink.CapabilityAnalysis, ImporterFolder: g.root},
		}
		games := gamecontrol.New(g, g, g)
		games.UseLibrary(store, nil)
		r := &resources{monitor: games.Monitor(ctx), permissions: Permissions{Analysis: true, Control: true}}
		t.Cleanup(r.monitor.Close)
		session := games.Sessions()[0].ID
		handle, state, err := r.monitor.Analyse(
			ctx,
			"owner",
			gamecontrol.AnalysisRequest{Session: session, Command: gamelink.Analyse{Action: gamelink.AnalysisBegin}},
		)
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(g.root, state.Directory)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		log := fmt.Sprintf(
			"D3D12: commands in recording order\n000001 Draw(3, 0)\n       ps-t0 hash=%s dhash=1234567890abcdef fingerprint=v1:%s\n",
			hash,
			strings.Repeat("0f", 64),
		)
		if err := os.WriteFile(filepath.Join(dir, "log.txt"), []byte(log), 0600); err != nil {
			t.Fatal(err)
		}
		g.mu.Lock()
		g.phase = gamelink.AnalysisComplete
		g.mu.Unlock()
		return r, matchQuery{Capture: handle, Session: session}
	}
	r, query := capture(1, "12340000")
	query.Action = "save_baseline"
	saved, err := r.matchHashes(ctx, "owner", query)
	if err != nil {
		t.Fatal(err)
	}
	next, compare := capture(2, "45670000")
	compare.Action = "match"
	compare.Baseline = saved.Baselines[0].ID
	next.permissions.Control = false
	if _, err := next.matchHashes(
		ctx,
		"owner",
		matchQuery{Action: "delete_baseline", Baseline: compare.Baseline},
	); err == nil {
		t.Fatal("analysis-only client deleted a baseline")
	}
	got, err := next.matchHashes(ctx, "owner", compare)
	if err != nil || got.Matches.Total != 1 || got.Matches.Items[0].Status != "candidate" ||
		got.Matches.Items[0].Candidates[0].Hash != "45670000" {
		t.Fatalf("baseline comparison: %+v %v", got, err)
	}
	if err := next.monitor.DeleteBaseline(ctx, compare.Baseline); err != nil {
		t.Fatal(err)
	}
	if _, err := next.matchHashes(ctx, "owner", compare); err == nil {
		t.Fatal("deleted reference was still usable")
	}
}
