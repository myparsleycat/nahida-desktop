package gamemcp

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamecontrol/frameanalysis"
	"nahida.live/desktop/internal/gamelink"
)

type shaderLink struct {
	gameFixture
	body    []byte
	corrupt bool
	stale   bool
}

func (g *shaderLink) RequestSession(
	_ context.Context,
	_ gamelink.SessionID,
	message gamelink.Message,
) (gamelink.Message, error) {
	switch m := message.(type) {
	case gamelink.ShaderQuery:
		if !m.Inspect {
			return gamelink.ShaderPage{Generation: 2}, nil
		}
		return gamelink.ShaderPage{
			Generation: 1,
			Total:      1,
			Evaluated:  1,
			Artifact:   1,
			Size:       uint32(len(g.body)),
			Rows:       []gamelink.ShaderRow{{ID: 1, Hash: m.Hash, Stage: "ps", Status: "ready"}},
		}, nil
	case gamelink.ShaderRule:
		if m.Validate {
			if len(m.Scope) == 0 && g.stale {
				return nil, errors.New("STALE_SNAPSHOT")
			}
			return gamelink.ShaderPage{
				Generation: 4,
				Total:      1,
				Expected:   1,
				Evaluated:  1,
				Rows:       []gamelink.ShaderRow{{ID: m.Include[0]}},
			}, nil
		}
		return gamelink.ShaderPage{Generation: 4, Artifact: 1, Size: uint32(len(g.body)), Stage: "ps"}, nil
	case gamelink.ShaderArtifact:
		if len(m.Data) > 0 {
			m.Offset += uint32(len(m.Data))
			m.Data = nil
			return m, nil
		}
		m.Data = g.body[m.Offset:min(len(g.body), int(m.Offset)+256<<10)]
		if g.corrupt && m.Offset != 0 {
			m.Offset = 0
		}
		return m, nil
	}
	return nil, errors.New("unexpected shader message")
}

func TestShaderDraft(t *testing.T) {
	ctx := t.Context()
	g := &shaderLink{
		body: append([]byte("match_mode = family\nmatch_fingerprint = sff1-"), bytes.Repeat([]byte("a"), 260<<10)...),
	}
	g.state = gamelink.State{
		Session: gamelink.SessionID{PID: 45, Generation: 1},
		Status:  gamelink.StatusConnected,
		Info:    gamelink.HelloReply{Capabilities: gamelink.CapabilityShaderAnalysis},
	}
	c := gamecontrol.New(g, g, nil)
	store, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c.UseLibrary(store, nil)
	r := resources{monitor: c.Monitor(ctx), permissions: Permissions{Read: true, Control: true, Analysis: true}}
	defer r.monitor.Close()
	session := target{c.Sessions()[0].ID}
	selectRecord := func() string {
		t.Helper()
		b, err := r.monitor.Shaders("owner", session.Session)
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		id, err := b.Import([]byte("captured shader"))
		if err != nil {
			t.Fatal(err)
		}
		handle, err := b.Handle(id)
		if err != nil {
			t.Fatal(err)
		}
		return handle
	}
	first := selectRecord()
	if second := selectRecord(); second != first {
		t.Error("the same capture record changed identity between inspection and validation")
	}
	examples := shaderExamples{target: session, Mode: "family", Include: []string{first}}
	g.corrupt = true
	if _, err := r.generateShaderRule(ctx, "owner", examples); err == nil {
		t.Fatal("accepted an out-of-order artifact")
	}
	g.corrupt = false
	rule, err := r.generateShaderRule(ctx, "owner", examples)
	if err != nil {
		t.Fatal(err)
	}
	export := shaderExport{target: session, Rule: rule.Rule, Section: "FingerprintOverrideTest", Confirm: true}
	if _, err := r.exportShaderRule(ctx, "other", export); err == nil {
		t.Fatal("exported another client's rule")
	}
	g.stale = true
	draft, err := r.exportShaderRule(ctx, "owner", export)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(draft.Path)
	if err != nil || !bytes.Equal(got, append([]byte("[FingerprintOverrideTest]\n"), g.body...)) {
		t.Fatalf("incomplete selector (%d bytes): %v", len(got), err)
	}
	r.monitor.Release("owner")
	if _, err := r.exportShaderRule(ctx, "owner", export); err == nil {
		t.Fatal("exported after disconnect")
	}
}

func TestShaderSearchCapacity(t *testing.T) {
	g := &shaderLink{body: []byte("match_mode = strict\n")}
	g.state = gamelink.State{
		Session: gamelink.SessionID{PID: 45, Generation: 1},
		Status:  gamelink.StatusConnected,
		Info:    gamelink.HelloReply{Capabilities: gamelink.CapabilityShaderAnalysis},
	}
	c := gamecontrol.New(g, g, nil)
	m := c.Monitor(t.Context())
	defer m.Close()
	b, err := m.Shaders("client", c.Sessions()[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	first, err := b.Handle(1)
	if err != nil {
		t.Fatal(err)
	}
	rule, _, err := b.Generate(t.Context(), gamecontrol.ShaderExamples{Include: []string{first}})
	if err != nil {
		t.Fatal(err)
	}
	for id := uint64(2); id <= 20000; id++ {
		if _, err := b.Handle(id); err != nil {
			t.Fatalf("shader %d: %v", id, err)
		}
	}
	if _, err = b.Validate(t.Context(), rule, nil, 0, 0, 1); err != nil {
		t.Fatalf("rule lost its original after pagination: %v", err)
	}
}

func liveShaderLink() *shaderLink {
	g := &shaderLink{
		body: []byte(
			`{"version":1,"id":1,"hash":42,"entry":"","features":{"stage":4,"format":0,"inputs":[],"outputs":[],"operations":[1,2,3],"resources_known":true,"resources":[]}}`,
		),
	}
	g.state = gamelink.State{
		Importer: "GIMI",
		Session:  gamelink.SessionID{PID: 45, Generation: 1},
		Status:   gamelink.StatusConnected,
		Info:     gamelink.HelloReply{RenderAPI: gamelink.RenderD3D11, Capabilities: gamelink.CapabilityShaderAnalysis},
	}
	return g
}

func TestLiveShaderSections(t *testing.T) {
	g := liveShaderLink()
	c := gamecontrol.New(g, g, nil)
	r := resources{monitor: c.Monitor(t.Context()), permissions: Permissions{Read: true, Analysis: true}}
	defer r.monitor.Close()
	query := shaderQuery{
		target:        target{c.Sessions()[0].ID},
		ShaderOptions: frameanalysis.ShaderOptions{Hash: "000000000000002a", Stage: "ps", Include: []string{"usage"}},
	}
	got, err := r.inspectShader(t.Context(), "owner", query)
	if err != nil {
		t.Fatal(err)
	}
	if got.Usage == nil || got.Fingerprint != nil {
		t.Fatalf("usage-only result: %+v", got)
	}
	query.Include = []string{"fingerprint"}
	got, err = r.inspectShader(t.Context(), "owner", query)
	if err != nil {
		t.Fatal(err)
	}
	if got.Fingerprint == nil || got.ID == "" || got.Usage != nil {
		t.Fatalf("fingerprint-only result: %+v", got)
	}
}

func TestShaderBaselinePrefixedHash(t *testing.T) {
	g := liveShaderLink()
	store, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := gamecontrol.New(g, g, nil)
	c.UseLibrary(store, nil)
	r := resources{monitor: c.Monitor(t.Context()), permissions: Permissions{Read: true, Control: true, Analysis: true}}
	defer r.monitor.Close()
	q := matchQuery{Action: "save_baseline", Session: c.Sessions()[0].ID, Hashes: []string{"0x2A"}}
	saved, err := r.matchHashes(t.Context(), "owner", q)
	if err != nil {
		t.Fatal(err)
	}
	q.Action, q.Baseline = "match_shaders", saved.Baselines[0].ID
	got, err := r.matchHashes(t.Context(), "owner", q)
	if err != nil || got.ShaderReference == "" {
		t.Fatalf("lookup of saved shader: %+v %v", got, err)
	}
}
