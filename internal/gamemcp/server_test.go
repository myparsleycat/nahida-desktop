package gamemcp

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/gamecontrol"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/infra"
)

func serve(t *testing.T, listener net.Listener, p profile, games *gamecontrol.Controller) *endpoint {
	t.Helper()
	s := &Service{games: games}
	ep := s.serve(listener, p)
	t.Cleanup(s.monitor.Close)
	return ep
}

type bearerTransport struct {
	token string
	base  *http.Transport
}

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

func connect(t *testing.T, url, token, version string) *mcp.ClientSession {
	t.Helper()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	httpClient := infra.NewClientWithOptions(infra.ClientOptions{Transport: bearerTransport{token, transport}}).
		HTTPClient()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	session, err := client.Connect(
		t.Context(),
		&mcp.StreamableClientTransport{Endpoint: url, HTTPClient: httpClient, MaxRetries: -1},
		&mcp.ClientSessionOptions{ProtocolVersion: version},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestServerLifecycle(t *testing.T) {
	client, err := db.New(filepath.Join(t.TempDir(), "profile.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	games := gamecontrol.New(gamelink.NewManager(gamelink.Options{}), nil, nil)
	service := New(client.AppState, games)
	t.Cleanup(service.Close)
	if err := service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	config := service.Status().Config
	if config.Enabled || service.Status().Running {
		t.Fatal("server enabled without consent")
	}

	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	config.Port = listener.Addr().(*net.TCPAddr).Port
	config.Enabled = true
	if err := service.Configure(ctx, config, false); err == nil || service.Status().Failure == "" {
		t.Fatal("occupied port must report failure")
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := service.Configure(ctx, config, false); err != nil {
		t.Fatal(err)
	}
	token := service.Token()
	for _, version := range []string{"2025-11-25", "2026-07-28"} {
		session := connect(t, config.URL(), token, version)
		if got := session.InitializeResult().ProtocolVersion; got != version {
			t.Fatalf("negotiated %s, want %s", got, version)
		}
		list, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Tools) == 0 {
			t.Fatal("empty tool list")
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "xxmi_get_access", Arguments: struct{}{}})
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(result.StructuredContent)
		var permissions Permissions
		if err != nil || json.Unmarshal(encoded, &permissions) != nil || permissions != config.Permissions {
			t.Fatalf("unexpected permissions: %s", encoded)
		}
		if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "unknown"}); err == nil {
			t.Fatal("accepted unknown tool")
		}
	}
	if len(service.Status().Clients) == 0 {
		t.Fatal("missing initialized session")
	}
	if err := service.Configure(ctx, config, true); err != nil {
		t.Fatal(err)
	}
	if len(service.Status().Clients) != 0 {
		t.Fatal("old sessions retained after rotation")
	}
	current := service.Token()
	service.Close()
	restored := New(client.AppState, games)
	t.Cleanup(restored.Close)
	if err := restored.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if restored.Token() != current || current == token {
		t.Fatal("rotated credential was not restored")
	}
	assertRequestStatus(t, config.URL(), token, "", http.StatusUnauthorized)
	assertRequestStatus(t, config.URL(), current, "https://example.org", http.StatusForbidden)
	next := connect(t, config.URL(), current, "2025-11-25")
	if _, err := next.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
	if len(restored.Status().Clients) != 0 {
		t.Fatal("disconnected session still active")
	}
	config.Enabled = false
	if err := restored.Configure(ctx, config, false); err != nil {
		t.Fatal(err)
	}
	if restored.Status().Running {
		t.Fatal("listener still running")
	}
}

func assertRequestStatus(t *testing.T, endpoint, token, origin string, want int) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	response, err := infra.NewClientWithOptions(infra.ClientOptions{Transport: transport}).HTTPClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != want {
		t.Fatalf("status %d, want %d", response.StatusCode, want)
	}
}
