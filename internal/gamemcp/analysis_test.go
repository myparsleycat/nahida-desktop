package gamemcp

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/xxmi"
)

type analysisFixture struct {
	gameFixture
	root       string
	parent     string
	directory  string
	phase      uint8
	queryDelay time.Duration
	queryErr   error
}

func (g *analysisFixture) ResolveHuntingRuntime(context.Context, string) (xxmi.HuntingRuntime, error) {
	return xxmi.HuntingRuntime{ImporterFolder: g.root}, nil
}

func (g *analysisFixture) RequestSession(
	ctx context.Context,
	id gamelink.SessionID,
	msg gamelink.Message,
) (gamelink.Message, error) {
	switch cmd := msg.(type) {
	case gamelink.Hunt:
		return gamelink.HuntState{
			Enabled:   true,
			Supported: 2,
			Visited:   []gamelink.HuntTarget{{Kind: 1, Value: 0xfedcba9876543210}},
			Total:     1,
		}, nil
	case gamelink.Analyse:
		if cmd.Action == gamelink.AnalysisQuery && g.queryErr != nil {
			return nil, g.queryErr
		}
		if cmd.Action == gamelink.AnalysisQuery && g.queryDelay > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(g.queryDelay):
			}
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		if cmd.Action == gamelink.AnalysisQuery && cmd.ID == 0 && g.parent != "" {
			return gamelink.AnalysisState{Ready: true, Options: gamelink.AnalysisDirectory}, nil
		}
		if cmd.Action == gamelink.AnalysisBegin {
			g.phase = gamelink.AnalysisRecording
			g.directory = fmt.Sprintf("FrameAnalysis-2026-12-23-155000-%016x", cmd.ID)
			if cmd.Options&gamelink.AnalysisDirectory != 0 {
				g.directory = filepath.Join(g.parent, g.directory)
			}
		}
		return gamelink.AnalysisState{Phase: g.phase, Directory: g.directory, Ready: true}, nil
	default:
		return g.gameFixture.RequestSession(ctx, id, msg)
	}
}

func TestPipelineCaptureOptions(t *testing.T) {
	t.Parallel()

	in := analysisStart{Metadata: []string{"commands", "pipelines"}}
	req, err := in.request()
	if err != nil {
		t.Fatal(err)
	}
	const options = 1<<26 | 1<<28
	if req.Command.Options != options {
		t.Fatalf("capture options = %#x, want %#x", req.Command.Options, options)
	}

	out, err := describeAnalysis("", gamelink.AnalysisState{Options: options | gamelink.AnalysisDirectory})
	if err != nil || !slices.Equal(out.Metadata, in.Metadata) {
		t.Fatalf("advertised metadata = %v, error = %v", out.Metadata, err)
	}

	in.Metadata = []string{""}
	if _, err := in.request(); err == nil {
		t.Fatal("empty metadata selected the reserved directory bit")
	}
}

func TestAnalysisWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		game := &analysisFixture{queryDelay: 150 * time.Millisecond}
		game.state = gamelink.State{
			Session: gamelink.SessionID{PID: 42, Generation: 1},
			Status:  gamelink.StatusConnected,
			Info:    gamelink.HelloReply{Capabilities: gamelink.CapabilityAnalysis},
		}
		controller := gamecontrol.New(game, game, nil)
		r := resources{monitor: controller.Monitor(t.Context())}
		defer r.monitor.Close()
		id := target{controller.Sessions()[0].ID}
		job, err := r.startAnalysis(t.Context(), "owner", analysisStart{target: id})
		if err != nil {
			t.Fatal(err)
		}
		query := analysisQuery{target: id, Capture: job.Capture, WaitMS: 300}
		out, err := r.getAnalysis(t.Context(), "owner", query)
		if err != nil || out.Capture != job.Capture || out.Phase != "recording" {
			t.Fatalf("last confirmed capture: %+v %v", out, err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		if _, err := r.getAnalysis(ctx, "owner", query); err == nil {
			t.Fatal("ignored parent deadline")
		}
	})
}

func TestCaptureHistoryDuringRefreshFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		game := &analysisFixture{}
		game.state.Status = gamelink.StatusConnected
		game.state.Info.Capabilities = gamelink.CapabilityAnalysis
		controller := gamecontrol.New(game, game, nil)
		m := controller.Monitor(t.Context())
		defer m.Close()

		session := controller.Sessions()[0].ID
		begin := gamecontrol.AnalysisRequest{
			Session: session,
			Command: gamelink.Analyse{Action: gamelink.AnalysisBegin},
		}
		first, _, err := m.Analyse(t.Context(), "owner", begin)
		if err != nil {
			t.Fatal(err)
		}
		game.phase = gamelink.AnalysisComplete
		current, _, err := m.Analyse(t.Context(), "owner", begin)
		if err != nil {
			t.Fatal(err)
		}

		game.queryDelay = 9 * time.Second
		rows, err := m.Captures(t.Context(), "owner", session, nil)
		if err != nil || len(rows) != 1 || rows[0].ID != first {
			t.Errorf("archived capture during timeout: %+v, %v", rows, err)
		}
		if _, err := m.Captures(t.Context(), "owner", session, []string{current}); err == nil {
			t.Error("ignored timeout without matching history")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		if _, err := m.Captures(ctx, "owner", session, nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("parent deadline: %v", err)
		}

		game.queryErr = &gamelink.RemoteError{Code: "BUSY"}
		rows, err = m.Captures(t.Context(), "owner", session, nil)
		if err != nil || len(rows) != 1 || rows[0].ID != first {
			t.Errorf("archived capture while busy: %+v, %v", rows, err)
		}
		game.queryErr = gamelink.ErrNotConnected
		if _, err := m.Captures(t.Context(), "owner", session, nil); !errors.Is(err, gamecontrol.ErrDisconnected) {
			t.Errorf("disconnected during refresh: %v", err)
		}
	})
}

func TestCaptureBindingMetadata(t *testing.T) {
	const binding = `{"version":1,"frame":0,"draw":1,"slot":"vs-cb0","kind":"cb","bytes":16,"space":1,"binding":2}`
	const record = `{"version":1,"id":7,"hash":123,"entry":"main","features":{"stage":0,"format":2,"inputs":[],"outputs":[],"resources":[{"kind":0,"space":1,"slot":2}],"operations":[1],"resources_known":true}}`
	for _, tc := range []struct {
		name     string
		bindings string
		shader   bool
	}{
		{"record only", binding, true},
		{"unknown shader", binding, false},
		{"partial bindings", binding + "\n{", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			game := &analysisFixture{root: t.TempDir()}
			game.state = gamelink.State{
				Session: gamelink.SessionID{PID: 42, Generation: 1},
				Status:  gamelink.StatusConnected,
				Info:    gamelink.HelloReply{Capabilities: gamelink.CapabilityAnalysis, ImporterFolder: game.root},
			}
			controller := gamecontrol.New(game, game, game)
			m := controller.Monitor(t.Context())
			defer m.Close()
			session := controller.Sessions()[0].ID
			handle, state, err := m.Analyse(
				t.Context(),
				"owner",
				gamecontrol.AnalysisRequest{
					Session: session,
					Command: gamelink.Analyse{Action: gamelink.AnalysisBegin},
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(game.root, state.Directory)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			files := map[string]string{
				"log.txt":           "Vulkan: commands in recording order\n000001 Draw(3, 0)\n",
				"bindings.jsonl":    tc.bindings,
				"000001-vs-cb0.buf": "0123456789abcdef",
			}
			if tc.shader {
				files["shader-draws.tsv"] = "Vulkan\t0\t1\tvs\t7\n"
				files["shader-7.sfc"] = record
			}
			for name, data := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			game.mu.Lock()
			game.phase = gamelink.AnalysisPartial
			game.mu.Unlock()
			ref := gamecontrol.DrawRef{Capture: handle, Draw: "000001"}
			if tc.bindings != binding {
				trace, err := m.TraceOverride(t.Context(), "owner", session, ref, frameanalysis.TraceOptions{})
				if err != nil || len(trace.Observed) != 1 || trace.Observed[0].Native != nil ||
					!slices.Contains(trace.Issues, "BINDING_METADATA_UNAVAILABLE") {
					t.Fatalf("partial metadata leaked or hid the draw: %+v, %v", trace, err)
				}
				return
			}
			buffers, err := m.ConstantBuffers(
				t.Context(),
				"owner",
				session,
				gamecontrol.ConstantRef{DrawRef: ref},
				nil,
				frameanalysis.ConstantOptions{Interpretation: "auto", Count: 1},
			)
			if err != nil {
				t.Fatal(err)
			}
			cb := buffers["vs-cb0"]
			if len(cb.Data) != 16 || tc.shader && (cb.Source.Shader != "000000000000007b" || cb.Declaration == nil) ||
				!tc.shader && cb.Source.Shader != "" {
				t.Fatalf("unexpected constant source: %+v", cb)
			}
		})
	}
}

func TestConfiguredCaptureDirectory(t *testing.T) {
	external := t.TempDir()
	for _, tc := range []struct {
		name, setting, parent string
		reject                bool
	}{
		{"default", "", "FrameAnalysis", false},
		{"relative", "./Dumps/Frames", "Dumps/Frames", false},
		{"beside DLL", ".", ".", false},
		{"external", external, external, false},
		{"unexpected parent", "Frames", external, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			game := &analysisFixture{root: t.TempDir(), parent: tc.parent}
			if !filepath.IsAbs(game.parent) {
				game.parent = filepath.Join(game.root, game.parent)
			}
			ini := filepath.Join(game.root, "d3dx.ini")
			if err := os.WriteFile(ini, []byte("[Hunting]\nanalyse_directory = "+tc.setting+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			game.state.Status = gamelink.StatusConnected
			game.state.Info = gamelink.HelloReply{Capabilities: gamelink.CapabilityAnalysis, ImporterFolder: game.root}
			controller := gamecontrol.New(game, game, game)
			r := resources{monitor: controller.Monitor(t.Context())}
			defer r.monitor.Close()
			id := target{controller.Sessions()[0].ID}
			job, err := r.startAnalysis(t.Context(), "owner", analysisStart{target: id})
			if tc.reject {
				if err == nil || !strings.HasPrefix(err.Error(), "UNTRUSTED_CAPTURE:") {
					t.Fatalf("expected untrusted parent rejection, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !platform.SamePathFold(filepath.Dir(job.Directory), game.parent) {
				t.Fatalf("capture directory %q, want parent %q", job.Directory, game.parent)
			}
			if err := os.MkdirAll(game.directory, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(game.directory, "log.txt"), []byte("draw"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(ini, []byte("[Hunting]\nanalyse_directory = other\n"), 0600); err != nil {
				t.Fatal(err)
			}
			game.phase = gamelink.AnalysisComplete
			files, err := r.monitor.CaptureFiles(t.Context(), "owner", id.Session, job.Capture)
			if err != nil || len(files) != 1 || files[0].Name != "log.txt" {
				t.Fatalf("capture after settings change: %+v, %v", files, err)
			}
		})
	}
}

func TestCaptureAccess(t *testing.T) {
	game := &analysisFixture{root: t.TempDir()}
	game.state = gamelink.State{
		Session: gamelink.SessionID{PID: 42, Generation: 1},
		Status:  gamelink.StatusConnected,
		Info: gamelink.HelloReply{
			Capabilities:   gamelink.CapabilityHunting | gamelink.CapabilityAnalysis,
			ImporterFolder: game.root,
		},
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ep := serve(t,
		listener,
		profile{Config: Config{Permissions: Permissions{Analysis: true}}, Token: "fixture"},
		gamecontrol.New(game, game, game),
	)
	t.Cleanup(ep.close)
	url := "http://" + listener.Addr().String() + "/mcp"
	client := connect(t, url, "fixture", "2025-11-25")
	other := connect(t, url, "fixture", "2025-11-25")
	id := target{invoke[sessionList](t, client, "xxmi_list_sessions", struct{}{}).Sessions[0].ID}
	hunt := invoke[huntResult](
		t,
		client,
		"xxmi_hunt",
		huntAction{huntQuery: huntQuery{target: id, Kind: "vs"}, Action: "begin"},
	)
	if hunt.Visited.Items[0].ID != "fedcba9876543210" {
		t.Fatal("shader hash lost precision")
	}
	denied := func(c *mcp.ClientSession, name string, args any) {
		t.Helper()
		result, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || !result.IsError {
			t.Fatalf("expected %s to be denied, got %v, %v", name, result, err)
		}
	}
	start := analysisStart{target: id, Hunt: hunt.Hunt}
	withMetadata := start
	withMetadata.Metadata = []string{"bindings"}
	withMetadata.Resources = []string{"cb"}
	denied(client, "xxmi_start_analysis", withMetadata)
	denied(other, "xxmi_start_analysis", start)
	out := invoke[analysisResult](t, client, "xxmi_start_analysis", start)
	listing := captureListing{listing: listing{target: id}, Capture: out.Capture}
	dir := filepath.Join(game.root, out.Directory)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(dir, "log.txt"),
		[]byte(`000001 VSSetShader(pVertexShader:0x123) hash=abcd123400001234
000001 VSSetConstantBuffers1(StartSlot:0, NumBuffers:1)
       0: resource=0x1 hash=12345678 first_constant=16 num_constants=16
000001 Draw(VertexCount:3, StartVertexLocation:0)
000002 VSSetConstantBuffers1(StartSlot:0, NumBuffers:1)
       0: resource=0x1 hash=12345678 first_constant=32 num_constants=16
000002 Draw(VertexCount:3, StartVertexLocation:0)
`),
		0600,
	); err != nil {
		t.Fatal(err)
	}
	denied(client, "xxmi_list_analysis_files", listing)
	denied(other, "xxmi_cancel_analysis", captureID{id, out.Capture})
	game.mu.Lock()
	game.phase = gamelink.AnalysisComplete
	game.directory = filepath.Join("..", out.Directory)
	game.mu.Unlock()
	denied(client, "xxmi_list_analysis_files", listing)
	game.mu.Lock()
	game.directory = out.Directory
	game.mu.Unlock()
	captures := invoke[catalog](t, client, "xxmi_list_captures", catalogQuery{target: id})
	if len(captures.Captures) != 1 || captures.Captures[0].Capture != out.Capture {
		t.Errorf("completed capture before querying its final state: %+v", captures)
	}
	denied(other, "xxmi_list_analysis_files", listing)
	files := invoke[page[gamecontrol.CaptureFile]](t, client, "xxmi_list_analysis_files", listing)
	if files.Total != 1 || files.Items[0].Name != "log.txt" {
		t.Fatalf("files: %+v", files)
	}
	dump := filepath.Join(dir, "000001-vb0=00abcdef.buf")
	if err := os.WriteFile(dump, []byte{1, 2, 3}, 0600); err != nil {
		t.Fatal(err)
	}
	cb := make([]byte, 768)
	metadata := `{"version":1,"frame":1,"draw":2,"slot":"vs-cb0","kind":"cb","dump_offset":512,"source_offset":512,"bytes":256,"stride":16,"space":0,"binding":0}`
	if err := os.WriteFile(filepath.Join(dir, "bindings.jsonl"), []byte(metadata), 0600); err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint32(cb[16*17+4:], 10)
	binary.LittleEndian.PutUint32(cb[16*33+4:], 12)
	for _, draw := range []string{"000001", "000002"} {
		if err := os.WriteFile(filepath.Join(dir, draw+"-vs-cb0=12345678.buf"), cb, 0600); err != nil {
			t.Fatal(err)
		}
	}
	query := constantQuery{
		target:          id,
		ConstantOptions: frameanalysis.ConstantOptions{Interpretation: "uint32", First: 1},
		Before:          gamecontrol.ConstantRef{DrawRef: gamecontrol.DrawRef{Capture: out.Capture, Draw: "000001"}},
		After:           gamecontrol.ConstantRef{DrawRef: gamecontrol.DrawRef{Capture: out.Capture, Draw: "000002"}},
	}
	denied(other, "xxmi_diff_cb", query)
	shader := shaderQuery{
		target: id, Capture: out.Capture,
		ShaderOptions: frameanalysis.ShaderOptions{Stage: "vs", Hash: "abcd123400001234"},
	}
	denied(other, "xxmi_inspect_shader", shader)
	passQuery := passSearch{captureListing: listing}
	denied(other, "xxmi_summarize_passes", passQuery)
	passes := invoke[page[frameanalysis.Pass]](t, client, "xxmi_summarize_passes", passQuery)
	if len(passes.Items) != 1 || passes.Items[0].Last != 2 || passes.Items[0].Activity != nil {
		t.Fatalf("legacy summary: %+v", passes)
	}
	hit := invoke[page[match]](
		t,
		client,
		"xxmi_search_bindings",
		bindingSearch{
			drawSearch: drawSearch{
				captureListing: listing,
				Query:          frameanalysis.Query{FirstDraw: 2, LastDraw: 2, Slot: "vs-cb0"},
			},
		},
	)
	if len(hit.Items) != 1 || hit.Items[0].Draw != "000002" {
		t.Fatalf("range: %+v", hit)
	}
	trace := traceQuery{
		target:       id,
		DrawRef:      query.Before.DrawRef,
		Compare:      &query.After.DrawRef,
		TraceOptions: frameanalysis.TraceOptions{Slot: "vs-cb0"},
	}
	denied(other, "xxmi_trace_override", trace)
	changes := invoke[frameanalysis.Trace](t, client, "xxmi_trace_override", trace)
	if changes.Source != "draw" || changes.Difference == nil || changes.Difference.Binding == nil ||
		changes.Difference.Binding.Before.Slot != "vs-cb0" {
		t.Fatalf("draw-only fallback: %+v", changes)
	}
	observation := invoke[frameanalysis.ShaderReport](t, client, "xxmi_inspect_shader", shader)
	if observation.Total != 2 || observation.Draw != "000001" || len(observation.Bindings) == 0 ||
		observation.Record != "" {
		t.Fatalf("legacy shader observation: %+v", observation)
	}
	inspect := bufferQuery{
		captureID: captureID{id, out.Capture},
		BufferOptions: frameanalysis.BufferOptions{
			Resource:       "000001:vs-cb0.buf",
			ByteOffset:     new(uint32),
			First:          17,
			Count:          1,
			Interpretation: "uint32",
		},
	}
	denied(other, "xxmi_inspect_buffer", inspect)
	report := invoke[frameanalysis.BufferReport](t, client, "xxmi_inspect_buffer", inspect)
	if len(report.Records) != 1 || len(report.Records[0]) != 4 || report.Records[0][1].Bits != "0000000a" {
		t.Fatalf("CB record: %+v", report)
	}
	inspect.ByteOffset = nil
	inspect.First = 1
	report = invoke[frameanalysis.BufferReport](t, client, "xxmi_inspect_buffer", inspect)
	if len(report.Records) != 1 || len(report.Records[0]) != 4 || report.Records[0][1].Bits != "0000000a" {
		t.Fatalf("CB record relative to the logged window: %+v", report)
	}
	diff := invoke[frameanalysis.ConstantDiff](t, client, "xxmi_diff_cb", query)
	if len(diff.Buffers) != 1 || diff.Buffers[0].After.Native == nil || diff.Buffers[0].After.Scope != "bound" {
		t.Fatalf("native CB window: %+v", diff.Buffers)
	}
	if len(diff.Changes) != 1 || diff.Changes[0].Component != "y" || diff.Changes[0].ByteOffset != 20 ||
		diff.Changes[0].Delta == nil || *diff.Changes[0].Delta != 2 || diff.Buffers[0].Before.Shader != "abcd123400001234" {
		t.Fatalf("CB window comparison: %+v", diff)
	}
	read := resourceQuery{
		Resource: gamecontrol.Resource{Session: id.Session, Capture: out.Capture, ID: "000001:vb0.buf"},
		Offset:   1,
		Length:   1,
	}
	denied(other, "xxmi_read_resource", read)
	if err := os.Link(dump, filepath.Join(game.root, "external.buf")); err != nil {
		t.Fatal(err)
	}
	denied(client, "xxmi_read_resource", read)
	if err := os.Rename(filepath.Join(game.root, "external.buf"), filepath.Join(dir, "second.buf")); err != nil {
		t.Fatal(err)
	}
	_ = invoke[analysisResult](t, client, "xxmi_start_analysis", start)
	old := invoke[resourceBytes](t, client, "xxmi_read_resource", read)
	if old.Data != "Ag==" || old.Next == nil || *old.Next != 2 {
		t.Fatalf("archived byte range: %+v", old)
	}
	game.mu.Lock()
	game.state.Info.ImporterFolder = filepath.Dir(game.root)
	game.mu.Unlock()
	denied(client, "xxmi_list_analysis_files", listing)
}
