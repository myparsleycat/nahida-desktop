package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// codexTestToken builds an unsigned JWT payload carrying account claims.
func codexTestToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

func TestAdapterRoutesChatGPTLoginThroughCodex(t *testing.T) {
	t.Parallel()
	type capturedRequest struct {
		path   string
		header http.Header
		body   map[string]any
	}
	requests := make(chan capturedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		requests <- capturedRequest{path: request.URL.Path, header: request.Header.Clone(), body: body}
		response.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(response, "data: [DONE]\n\n")
	}))
	defer server.Close()

	adapter := newModelAdapter(modelAdapterConfig{
		settings: AgentSettingsView{
			Provider: providerOpenAI, Protocol: protocolOpenAIResponses,
			Endpoint: "https://api.openai.com/v1", Model: "gpt-5.5",
		},
		credential: providerCredential{
			Type: credentialKindOAuth, Access: "access-token", Refresh: "refresh-token",
			Expires: time.Now().Add(time.Hour).UnixMilli(), AccountID: "acc-1",
		},
		sessionID:     "session-1",
		oauthEndpoint: server.URL,
	}, server.Client())
	if _, err := adapter.Complete(context.Background(), ModelRequest{
		System: "test", Messages: []Message{{Role: "user", Content: "test"}}, MaxOutputTokens: 1024,
	}, func(string, string) {}); err != nil {
		t.Fatal(err)
	}

	captured := <-requests
	if captured.path != "/responses" {
		t.Fatalf("request path = %q", captured.path)
	}
	if value := captured.header.Get("Authorization"); value != "Bearer access-token" {
		t.Fatalf("authorization = %q", value)
	}
	if value := captured.header.Get("ChatGPT-Account-Id"); value != "acc-1" {
		t.Fatalf("account header = %q", value)
	}
	if value := captured.header.Get("originator"); value != codexOriginator {
		t.Fatalf("originator = %q", value)
	}
	if value := captured.header.Get("session-id"); value != "session-1" {
		t.Fatalf("session header = %q", value)
	}
	if _, present := captured.body["max_output_tokens"]; present {
		t.Fatalf("codex request kept the output limit: %#v", captured.body)
	}
	if captured.body["store"] != false {
		t.Fatalf("codex request is not stateless: %#v", captured.body)
	}
	if captured.body["instructions"] != "test" {
		t.Fatalf("instructions = %#v", captured.body["instructions"])
	}
}

func TestAdapterKeepsAPIKeyRequestsOnThePublicEndpoint(t *testing.T) {
	t.Parallel()
	requests := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests <- request.URL.Path
		response.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(response, "data: [DONE]\n\n")
	}))
	defer server.Close()

	adapter := newModelAdapter(modelAdapterConfig{
		settings: AgentSettingsView{
			Provider: providerOpenAI, Protocol: protocolOpenAIResponses,
			Endpoint: server.URL, Model: "gpt-5.5",
		},
		credential: providerCredential{Type: credentialKindAPI, Key: "sk-test"},
	}, server.Client())
	if _, err := adapter.Complete(context.Background(), ModelRequest{
		System: "test", Messages: []Message{{Role: "user", Content: "test"}}, MaxOutputTokens: 1024,
	}, func(string, string) {}); err != nil {
		t.Fatal(err)
	}
	if path := <-requests; path != "/responses" {
		t.Fatalf("request path = %q", path)
	}
}

func TestAdapterRefreshesRejectedOAuthTokenOnce(t *testing.T) {
	t.Parallel()
	attempts := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		token := request.Header.Get("Authorization")
		attempts <- token
		if token != "Bearer fresh-token" {
			response.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprint(response, `{"error":"expired"}`)
			return
		}
		response.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(response, "data: [DONE]\n\n")
	}))
	defer server.Close()

	refreshes := 0
	adapter := newModelAdapter(modelAdapterConfig{
		settings: AgentSettingsView{
			Provider: providerOpenAI, Protocol: protocolOpenAIResponses, Endpoint: server.URL, Model: "gpt-5.5",
		},
		credential: providerCredential{
			Type: credentialKindOAuth, Access: "stale-token", Refresh: "refresh-token",
			Expires: time.Now().Add(time.Hour).UnixMilli(),
		},
		oauthEndpoint: server.URL,
		refresh: func(context.Context, providerCredential) (providerCredential, error) {
			refreshes++
			return providerCredential{
				Type: credentialKindOAuth, Access: "fresh-token", Refresh: "refresh-token",
				Expires: time.Now().Add(time.Hour).UnixMilli(),
			}, nil
		},
	}, server.Client())
	if _, err := adapter.Complete(context.Background(), ModelRequest{
		System: "test", Messages: []Message{{Role: "user", Content: "test"}}, MaxOutputTokens: 1024,
	}, func(string, string) {}); err != nil {
		t.Fatal(err)
	}
	if refreshes != 1 {
		t.Fatalf("refreshes = %d", refreshes)
	}
	if first := <-attempts; first != "Bearer stale-token" {
		t.Fatalf("first attempt = %q", first)
	}
	if second := <-attempts; second != "Bearer fresh-token" {
		t.Fatalf("second attempt = %q", second)
	}
}

func TestAdapterReusesRefreshedTokenForInFlightRejection(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	firstRequest := make(chan struct{})
	secondRequest := make(chan struct{})
	firstCompleted := make(chan struct{})
	var oldRequests, refreshes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") == "Bearer old" {
			wait := firstCompleted
			if oldRequests.Add(1) == 1 {
				close(firstRequest)
				wait = secondRequest
			} else {
				close(secondRequest)
			}
			select {
			case <-wait:
			case <-request.Context().Done():
				return
			}
			response.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprintln(response, "data: [DONE]")
	}))
	defer server.Close()

	adapter := newModelAdapter(modelAdapterConfig{
		settings: AgentSettingsView{Provider: providerCustom, Protocol: protocolOpenAICompatible, Endpoint: server.URL},
		credential: providerCredential{
			Type:    credentialKindOAuth,
			Access:  "old",
			Refresh: "refresh",
			Expires: time.Now().Add(time.Hour).UnixMilli(),
		},
		refresh: func(context.Context, providerCredential) (providerCredential, error) {
			refreshes.Add(1)
			return providerCredential{
				Type:    credentialKindOAuth,
				Access:  "new",
				Refresh: "refresh",
				Expires: time.Now().Add(time.Hour).UnixMilli(),
			}, nil
		},
	}, server.Client())
	firstResult := make(chan error, 1)
	go func() {
		defer close(firstCompleted)
		_, err := adapter.Complete(ctx, ModelRequest{MaxOutputTokens: 32}, func(string, string) {})
		firstResult <- err
	}()
	select {
	case <-firstRequest:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := adapter.Complete(ctx, ModelRequest{MaxOutputTokens: 32}, func(string, string) {}); err != nil {
		t.Fatal(err)
	}
	if err := <-firstResult; err != nil {
		t.Fatal(err)
	}
	if got := refreshes.Load(); got != 1 {
		t.Fatalf("credential refreshed %d times for two rejections of the same token", got)
	}
}

func TestAdapterRefreshesExpiringTokenBeforeRequest(t *testing.T) {
	t.Parallel()
	authorization := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		authorization <- request.Header.Get("Authorization")
		response.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(response, "data: [DONE]\n\n")
	}))
	defer server.Close()

	adapter := newModelAdapter(modelAdapterConfig{
		settings: AgentSettingsView{
			Provider: providerOpenAI, Protocol: protocolOpenAIResponses, Endpoint: server.URL, Model: "gpt-5.5",
		},
		credential: providerCredential{
			Type: credentialKindOAuth, Access: "expiring-token", Refresh: "refresh-token",
			Expires: time.Now().Add(time.Minute).UnixMilli(),
		},
		oauthEndpoint: server.URL,
		refresh: func(context.Context, providerCredential) (providerCredential, error) {
			return providerCredential{
				Type: credentialKindOAuth, Access: "renewed-token", Refresh: "refresh-token",
				Expires: time.Now().Add(time.Hour).UnixMilli(),
			}, nil
		},
	}, server.Client())
	if _, err := adapter.Complete(context.Background(), ModelRequest{
		System: "test", Messages: []Message{{Role: "user", Content: "test"}}, MaxOutputTokens: 1024,
	}, func(string, string) {}); err != nil {
		t.Fatal(err)
	}
	if value := <-authorization; value != "Bearer renewed-token" {
		t.Fatalf("authorization = %q", value)
	}
}

func TestAdapterDoesNotRetryAPIKeyRejection(t *testing.T) {
	t.Parallel()
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		attempts++
		response.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(response, `{"error":"bad key"}`)
	}))
	defer server.Close()

	adapter := newModelAdapter(modelAdapterConfig{
		settings: AgentSettingsView{
			Provider: providerAnthropic, Protocol: protocolAnthropic, Endpoint: server.URL, Model: "claude-sonnet-5",
		},
		credential: providerCredential{Type: credentialKindAPI, Key: "sk-ant"},
		refresh: func(context.Context, providerCredential) (providerCredential, error) {
			t.Fatal("an API key request was refreshed")
			return providerCredential{}, nil
		},
	}, server.Client())
	err := func() error {
		_, err := adapter.Complete(context.Background(), ModelRequest{
			System: "test", Messages: []Message{{Role: "user", Content: "test"}}, MaxOutputTokens: 1024,
		}, func(string, string) {})
		return err
	}()
	if err == nil {
		t.Fatal("Complete unexpectedly accepted a rejected request")
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d", attempts)
	}
}

func TestProviderHeadersIncludeBuiltinDefaults(t *testing.T) {
	t.Parallel()
	tests := []struct {
		provider string
		want     map[string]string
	}{
		{
			provider: providerOpenRouter,
			want:     map[string]string{"HTTP-Referer": "https://nahida.live/", "X-Title": "Nahida Desktop"},
		},
		{
			provider: providerGo,
			want:     map[string]string{"x-opencode-session": "session-9"},
		},
	}
	for _, test := range tests {
		t.Run(test.provider, func(t *testing.T) {
			t.Parallel()
			headers := providerHeaders(test.provider, nil, nil, "session-9", "turn-1")
			for name, want := range test.want {
				if headers[name] != want {
					t.Fatalf("header %s = %q, want %q", name, headers[name], want)
				}
			}
		})
	}
}

func TestProviderHeadersUseConfiguredValuesOnlyForCustom(t *testing.T) {
	t.Parallel()
	configured := []AgentHeaderView{{Name: "X-Title", Value: "Custom Title"}}

	builtin := providerHeaders(providerOpenRouter, configured, nil, "", "")
	if builtin["X-Title"] != "Nahida Desktop" {
		t.Fatalf("built-in X-Title = %q", builtin["X-Title"])
	}
	if builtin["HTTP-Referer"] != "https://nahida.live/" {
		t.Fatalf("HTTP-Referer = %q", builtin["HTTP-Referer"])
	}

	custom := providerHeaders(providerCustom, configured, nil, "", "")
	if custom["X-Title"] != "Custom Title" {
		t.Fatalf("custom X-Title = %q", custom["X-Title"])
	}
	if len(custom) != 1 {
		t.Fatalf("custom headers = %#v", custom)
	}
}

func TestProviderHeadersUseSecretValuesForCustom(t *testing.T) {
	t.Parallel()
	headers := providerHeaders(providerCustom, []AgentHeaderView{
		{Name: "api-key", Secret: true},
	}, map[string]string{"api-key": "header-secret"}, "session-9", "turn-1")
	if headers["api-key"] != "header-secret" {
		t.Fatalf("api-key = %q", headers["api-key"])
	}
}

func TestProviderHeadersSkipEmptySessionReference(t *testing.T) {
	t.Parallel()
	headers := providerHeaders(providerGo, nil, nil, "", "")
	if _, present := headers["x-opencode-session"]; present {
		t.Fatalf("headers = %#v", headers)
	}
}

// oauthTestServer serves the token endpoint of a ChatGPT login.
func oauthTestServer(t *testing.T, accessToken, idToken string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/oauth/token" {
			t.Errorf("unexpected path %q", request.URL.Path)
			response.WriteHeader(http.StatusNotFound)
			return
		}
		if err := request.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		if request.Form.Get("client_id") == "" {
			t.Error("token request carried no client id")
		}
		switch request.Form.Get("grant_type") {
		case "authorization_code":
			if request.Form.Get("code_verifier") == "" {
				t.Error("code exchange carried no PKCE verifier")
			}
		case "refresh_token":
			if request.Form.Get("refresh_token") == "" {
				t.Error("refresh carried no refresh token")
			}
		default:
			t.Errorf("unexpected grant type %q", request.Form.Get("grant_type"))
		}
		response.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(response).Encode(map[string]any{
			"access_token": accessToken, "refresh_token": "refresh-2", "id_token": idToken, "expires_in": 3600,
		})
	}))
	t.Cleanup(server.Close)
	return server
}

// completeLogin drives the browser half of the flow: it reads the callback address and state from
// the authorization URL and calls the loopback listener like a browser would.
func completeLogin(t *testing.T, authorizeURL, code string) error {
	t.Helper()
	parsed, err := url.Parse(authorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	redirect, err := url.Parse(parsed.Query().Get("redirect_uri"))
	if err != nil {
		t.Fatal(err)
	}
	callback := *redirect
	query := callback.Query()
	query.Set("code", code)
	query.Set("state", parsed.Query().Get("state"))
	callback.RawQuery = query.Encode()

	response, err := http.Get(callback.String())
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	return nil
}

func TestProviderLoginStoresAccountCredential(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	idToken := codexTestToken(t, map[string]any{
		"chatgpt_account_id": "acc-42", "email": "user@example.com",
	})
	issuer := oauthTestServer(t, "access-1", idToken)
	service := newSettingsService(t, Options{HTTP: issuer.Client()})
	service.oauth = providerOAuthConfig{
		Issuer: issuer.URL, ClientID: "test-client", CallbackPort: 0, Originator: codexOriginator,
	}

	login, err := service.StartProviderLogin(ctx, providerOpenAI)
	if err != nil {
		t.Fatal(err)
	}
	if login.Provider != providerOpenAI || login.URL == "" {
		t.Fatalf("login = %#v", login)
	}
	if err := completeLogin(t, login.URL, "code-1"); err != nil {
		t.Fatal(err)
	}

	settings, err := service.CompleteProviderLogin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Credential.Kind != credentialKindOAuth || settings.Credential.AccountLabel != "user@example.com" {
		t.Fatalf("credential = %#v", settings.Credential)
	}

	client, err := service.dbClient()
	if err != nil {
		t.Fatal(err)
	}
	credential, err := credentialFor(ctx, client, service.crypto, providerOpenAI)
	if err != nil {
		t.Fatal(err)
	}
	if credential.Access != "access-1" || credential.Refresh != "refresh-2" || credential.AccountID != "acc-42" {
		t.Fatalf("credential = %#v", credential)
	}
	if credential.Expires <= time.Now().UnixMilli() {
		t.Fatalf("credential expiry = %d", credential.Expires)
	}
}

func TestClaudePlanLoginRefreshAndToolStream(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const arguments = `{"id":9007199254740993}`
	toolName := "mcp__" + strings.Repeat("name", 14) + "end"
	var authorizeQuery atomic.Value
	issuer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/v1/oauth/token":
			var fields map[string]string
			if err := json.NewDecoder(request.Body).Decode(&fields); err != nil {
				t.Errorf("decode token request: %v", err)
				response.WriteHeader(http.StatusBadRequest)
				return
			}
			if request.Header.Get("Content-Type") != "application/json" || fields["client_id"] != "test-client" {
				t.Error("invalid token request")
			}
			response.Header().Set("Content-Type", "application/json")
			switch fields["grant_type"] {
			case "authorization_code":
				query := authorizeQuery.Load().(url.Values)
				if fields["state"] != query.Get("state") || fields["redirect_uri"] != query.Get("redirect_uri") ||
					fields["code"] != "test-code" || pkceChallenge(fields["code_verifier"]) != query.Get("code_challenge") {
					t.Error("code exchange did not use the original authorization parameters")
				}
				_, _ = fmt.Fprint(response, `{"access_token":"first","refresh_token":"renew","expires_in":3600,
					"account":{"uuid":"test-id","email_address":"test@example.com"}}`)
			case "refresh_token":
				if fields["refresh_token"] != "renew" {
					t.Error("wrong refresh credential")
				}
				if fields["scope"] != "user:profile user:inference" {
					t.Errorf("Claude refresh scope = %q", fields["scope"])
				}
				_, _ = fmt.Fprint(response, `{"access_token":"second","refresh_token":"rotated","expires_in":3600}`)
			default:
				t.Error("unknown grant type")
				response.WriteHeader(http.StatusBadRequest)
			}
		case "/v1/messages":
			switch request.Header.Get("Authorization") {
			case "Bearer first":
				response.WriteHeader(http.StatusUnauthorized)
				return
			case "Bearer second":
			default:
				t.Error("missing Claude bearer authentication")
				response.WriteHeader(http.StatusUnauthorized)
				return
			}
			if request.Header.Get("anthropic-beta") != claudeOAuthBeta || request.Header.Get("x-api-key") != "" {
				t.Error("invalid Anthropic authentication headers")
			}
			var body struct {
				System []struct{ Text string }
				Tools  []struct{ Name string }
			}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Errorf("decode Messages request: %v", err)
			}
			if len(body.System) != 2 || len(body.Tools) != 1 {
				t.Errorf("unexpected Messages request: %+v", body)
				response.WriteHeader(http.StatusBadRequest)
				return
			}
			name := body.Tools[0].Name
			if !strings.HasPrefix(name, "custom_") || len(name) > 64 {
				t.Errorf("wire tool name = %q", name)
			}
			if want := "Call `" + name + "`."; body.System[1].Text != want {
				t.Errorf("system instructions = %q, want %q", body.System[1].Text, want)
			}
			response.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintln(
				response,
				"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Inspecting\"}}",
			)
			_, _ = fmt.Fprintf(
				response,
				"data: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"name\":%q,\"id\":\"toolu_test\",\"input\":%s}}\n",
				name,
				arguments,
			)
			_, _ = fmt.Fprintln(
				response,
				`data: {"type":"content_block_stop","index":1}`+"\n"+`data: {"type":"message_stop"}`,
			)
		default:
			http.NotFound(response, request)
		}
	}))
	t.Cleanup(issuer.Close)
	service := newSettingsService(t, Options{HTTP: issuer.Client()})
	service.claudeOAuth.Issuer = issuer.URL
	service.claudeOAuth.ClientID = "test-client"
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = busy.Close() })
	service.claudeOAuth.CallbackPort = busy.Addr().(*net.TCPAddr).Port
	service.claudeOAuth.TokenEndpoint = issuer.URL + "/v1/oauth/token"
	_, err = service.UpdateSettings(ctx, UpdateAgentSettingsInput{
		Provider: providerClaudePlan, Model: "claude-sonnet-test", Reasoning: "auto",
		ContextWindowSize: 200000, MaxOutputTokens: 16384,
	})
	if err != nil {
		t.Fatal(err)
	}
	login, err := service.StartProviderLogin(ctx, providerClaudePlan)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.CancelProviderLogin(context.Background()) })
	authorize, err := url.Parse(login.URL)
	if err != nil {
		t.Fatal(err)
	}
	query := authorize.Query()
	authorizeQuery.Store(query)
	if scope := query.Get("scope"); scope != "user:profile user:inference" {
		t.Errorf("Claude authorization scope = %q", scope)
	}
	if authorize.Path != "/oauth/authorize" || query.Get("code_challenge_method") != "S256" ||
		!strings.HasSuffix(query.Get("redirect_uri"), "/callback") {
		t.Fatal("invalid Claude authorization URL")
	}
	if err := completeLogin(t, login.URL, "test-code"); err != nil {
		t.Fatal(err)
	}
	settings, err := service.CompleteProviderLogin(ctx)
	if err != nil || !settings.Configured() || settings.Credential.AccountLabel != "test@example.com" ||
		settings.Model != "claude-sonnet-test" {
		t.Fatalf("settings = %+v, err = %v", settings, err)
	}
	client, err := service.dbClient()
	if err != nil {
		t.Fatal(err)
	}
	credential, err := credentialFor(ctx, client, service.crypto, providerClaudePlan)
	if err != nil {
		t.Fatal(err)
	}
	settings.Endpoint = issuer.URL + "/v1"
	adapter := newModelAdapter(modelAdapterConfig{
		settings: settings, credential: credential, refresh: service.credentialRefresher(client, providerClaudePlan),
	}, issuer.Client())
	var delta string
	result, err := adapter.Complete(ctx, ModelRequest{
		System: "Call `" + toolName + "`.", Messages: []Message{{Role: "user", Content: "Test"}},
		Tools: []ToolDefinition{{Name: toolName}}, MaxOutputTokens: 32,
	}, func(kind, text string) {
		if kind == "assistant-delta" {
			delta += text
		}
	})
	if err != nil || delta != "Inspecting" || len(result.ToolCalls) != 1 || result.ToolCalls[0].Name != toolName ||
		string(result.ToolCalls[0].Arguments) != arguments {
		t.Fatalf("result = %+v, delta = %q, err = %v", result, delta, err)
	}
	credential, err = credentialFor(ctx, client, service.crypto, providerClaudePlan)
	if err != nil || credential.Refresh != "rotated" || credential.Email != "test@example.com" {
		t.Fatal("refresh rotation or account identity was lost")
	}
}

func TestClaudeRefreshKeepsTurnAccount(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service := newSettingsService(t, Options{})
	client, err := service.dbClient()
	if err != nil {
		t.Fatal(err)
	}
	stored := providerCredential{
		Type: credentialKindOAuth, Access: "new", Refresh: "rotated", AccountID: "account-2",
		Expires: time.Now().Add(time.Hour).UnixMilli(),
	}
	credentials := map[string]providerCredential{providerClaudePlan: stored}
	if err := writeCredentials(ctx, client, service.crypto, credentials); err != nil {
		t.Fatal(err)
	}
	refresh := service.credentialRefresher(client, providerClaudePlan)
	current := providerCredential{Type: credentialKindOAuth, Access: "old", Refresh: "original"}
	for _, id := range []string{"account-1", ""} {
		current.AccountID = id
		if _, err := refresh(ctx, current); err == nil {
			t.Errorf("turn with account %q adopted another login", id)
		}
	}
	current.AccountID = stored.AccountID
	if got, err := refresh(ctx, current); err != nil || got.Access != stored.Access {
		t.Fatalf("same-account refresh was not reused: %v", err)
	}
}

func TestClaudeRejectsUnexpectedRefreshGrants(t *testing.T) {
	t.Parallel()
	for name, response := range map[string]string{
		"account": `{"access_token":"new","account":{"uuid":"other"}}`,
		"scope":   `{"access_token":"new","scope":"user:profile user:inference org:create_api_key"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, response)
			}))
			defer issuer.Close()
			config := defaultClaudeOAuth
			config.TokenEndpoint = issuer.URL
			_, err := refreshProviderCredential(t.Context(), issuer.Client(), config, providerCredential{
				Type: credentialKindOAuth, Refresh: "original", AccountID: "first",
			})
			if err == nil {
				t.Fatal("accepted an unexpected refresh grant")
			}
		})
	}
}

func TestProviderLoginRejectsMismatchedState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	issuer := oauthTestServer(t, "access-1", codexTestToken(t, map[string]any{"chatgpt_account_id": "acc-1"}))
	service := newSettingsService(t, Options{HTTP: issuer.Client()})
	service.oauth = providerOAuthConfig{Issuer: issuer.URL, ClientID: "test-client", CallbackPort: 0}

	login, err := service.StartProviderLogin(ctx, providerOpenAI)
	if err != nil {
		t.Fatal(err)
	}
	if err := completeLogin(t, login.URL, "code-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CompleteProviderLogin(ctx); err != nil {
		t.Fatal(err)
	}

	second, err := service.StartProviderLogin(ctx, providerOpenAI)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(second.URL)
	if err != nil {
		t.Fatal(err)
	}
	callback := parsed.Query().Get("redirect_uri") + "?code=code-2&state=forged"
	response, err := http.Get(callback)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("callback status = %d", response.StatusCode)
	}
	if _, err := service.CompleteProviderLogin(ctx); err == nil {
		t.Fatal("CompleteProviderLogin accepted a forged state")
	}
}

func TestProviderLoginRejectsAPIKeyOnlyProvider(t *testing.T) {
	t.Parallel()
	service := newSettingsService(t, Options{})
	if _, err := service.StartProviderLogin(context.Background(), providerAnthropic); err == nil {
		t.Fatal("StartProviderLogin accepted a provider without account login")
	}
}

func TestSignOutProviderRemovesAccountCredential(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service := newSettingsService(t, Options{})
	client, err := service.dbClient()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeCredentials(ctx, client, service.crypto, map[string]providerCredential{
		providerOpenAI: {Type: credentialKindOAuth, Access: "access", Refresh: "refresh", Email: "user@example.com"},
	}); err != nil {
		t.Fatal(err)
	}

	provider, err := service.SignOutProvider(ctx, providerOpenAI)
	if err != nil {
		t.Fatal(err)
	}
	if provider.Credential.Kind != "none" {
		t.Fatalf("credential = %#v", provider.Credential)
	}
	if _, err := service.SignOutProvider(ctx, "unknown-provider"); err == nil {
		t.Fatal("SignOutProvider accepted an unknown provider")
	}
}

func TestCredentialRefresherStoresRefreshedTokens(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	issuer := oauthTestServer(t, "access-2", "")
	service := newSettingsService(t, Options{HTTP: issuer.Client()})
	service.oauth = providerOAuthConfig{Issuer: issuer.URL, ClientID: "test-client"}
	client, err := service.dbClient()
	if err != nil {
		t.Fatal(err)
	}
	stored := providerCredential{
		Type: credentialKindOAuth, Access: "access-1", Refresh: "refresh-1",
		Expires: time.Now().Add(-time.Minute).UnixMilli(),
	}
	if err := writeCredentials(ctx, client, service.crypto, map[string]providerCredential{
		providerOpenAI: stored,
	}); err != nil {
		t.Fatal(err)
	}

	refreshed, err := service.credentialRefresher(client, providerOpenAI)(ctx, stored)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.Access != "access-2" {
		t.Fatalf("refreshed = %#v", refreshed)
	}
	credentials, err := readCredentials(ctx, client, service.crypto)
	if err != nil {
		t.Fatal(err)
	}
	if credentials[providerOpenAI].Access != "access-2" || credentials[providerOpenAI].Refresh != "refresh-2" {
		t.Fatalf("stored = %#v", credentials[providerOpenAI])
	}
}

func TestCredentialRefresherDoesNotRestoreSignedOutLogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	issuer := oauthTestServer(t, "access-2", "")
	service := newSettingsService(t, Options{HTTP: issuer.Client()})
	service.oauth = providerOAuthConfig{Issuer: issuer.URL, ClientID: "test-client"}
	client, err := service.dbClient()
	if err != nil {
		t.Fatal(err)
	}
	stored := providerCredential{
		Type: credentialKindOAuth, Access: "access-1", Refresh: "refresh-1",
		Expires: time.Now().Add(-time.Minute).UnixMilli(),
	}
	if err := writeCredentials(ctx, client, service.crypto, map[string]providerCredential{
		providerOpenAI: stored,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.SignOutProvider(ctx, providerOpenAI); err != nil {
		t.Fatal(err)
	}

	refreshed, err := service.credentialRefresher(client, providerOpenAI)(ctx, stored)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.Access != "access-2" {
		t.Fatalf("refreshed = %#v", refreshed)
	}
	credentials, err := readCredentials(ctx, client, service.crypto)
	if err != nil {
		t.Fatal(err)
	}
	if credential, ok := credentials[providerOpenAI]; ok {
		t.Fatalf("signed-out credential was restored: %#v", credential)
	}
}

func TestRefreshProviderCredentialRequiresLogin(t *testing.T) {
	t.Parallel()
	if _, err := refreshProviderCredential(
		context.Background(),
		http.DefaultClient,
		defaultOpenAIOAuth,
		providerCredential{Type: credentialKindAPI, Key: "sk"},
	); err == nil {
		t.Fatal("refreshProviderCredential accepted an API key credential")
	}
}

func TestRefreshProviderCredentialKeepsAccountIdentity(t *testing.T) {
	t.Parallel()
	issuer := oauthTestServer(t, "access-2", codexTestToken(t, map[string]any{"chatgpt_account_id": "acc-7"}))
	refreshed, err := refreshProviderCredential(context.Background(), issuer.Client(), providerOAuthConfig{
		Issuer: issuer.URL, ClientID: "test-client",
	}, providerCredential{
		Type: credentialKindOAuth, Access: "access-1", Refresh: "refresh-1",
		Expires: time.Now().Add(-time.Minute).UnixMilli(), AccountID: "acc-old", Email: "user@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.Access != "access-2" || refreshed.Refresh != "refresh-2" || refreshed.AccountID != "acc-7" {
		t.Fatalf("refreshed = %#v", refreshed)
	}
	if refreshed.Expires <= time.Now().UnixMilli() {
		t.Fatalf("refreshed expiry = %d", refreshed.Expires)
	}
}

func TestRefreshProviderCredentialKeepsStoredIdentityWithoutNewClaims(t *testing.T) {
	t.Parallel()
	issuer := oauthTestServer(t, "access-2", "")
	refreshed, err := refreshProviderCredential(context.Background(), issuer.Client(), providerOAuthConfig{
		Issuer: issuer.URL, ClientID: "test-client",
	}, providerCredential{
		Type: credentialKindOAuth, Access: "access-1", Refresh: "refresh-1",
		Expires: time.Now().Add(-time.Minute).UnixMilli(), AccountID: "acc-old", Email: "user@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.AccountID != "acc-old" || refreshed.Email != "user@example.com" {
		t.Fatalf("refreshed = %#v", refreshed)
	}
}

func TestRefreshProviderCredentialKeepsStoredRefreshToken(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(response, `{"access_token":"access-2","expires_in":3600}`)
	}))
	defer server.Close()

	refreshed, err := refreshProviderCredential(context.Background(), server.Client(), providerOAuthConfig{
		Issuer: server.URL, ClientID: "test-client",
	}, providerCredential{
		Type: credentialKindOAuth, Access: "access-1", Refresh: "refresh-1", Email: "user@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.Access != "access-2" {
		t.Fatalf("refreshed = %#v", refreshed)
	}
	if refreshed.Refresh != "refresh-1" {
		t.Fatalf("refresh token = %q", refreshed.Refresh)
	}
	if refreshed.Email != "user@example.com" {
		t.Fatalf("email = %q", refreshed.Email)
	}
}

func TestCredentialRefresherReusesFreshStoredTokens(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var tokenRequests atomic.Int32
	issuer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		tokenRequests.Add(1)
		response.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(response, `{"access_token":"access-2","refresh_token":"refresh-2","expires_in":3600}`)
	}))
	defer issuer.Close()

	service := newSettingsService(t, Options{HTTP: issuer.Client()})
	service.oauth = providerOAuthConfig{Issuer: issuer.URL, ClientID: "test-client"}
	client, err := service.dbClient()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeCredentials(ctx, client, service.crypto, map[string]providerCredential{
		providerOpenAI: {
			Type: credentialKindOAuth, Access: "access-2", Refresh: "refresh-2",
			Expires: time.Now().Add(time.Hour).UnixMilli(),
		},
	}); err != nil {
		t.Fatal(err)
	}

	refreshed, err := service.credentialRefresher(client, providerOpenAI)(ctx, providerCredential{
		Type: credentialKindOAuth, Access: "access-1", Refresh: "refresh-1",
		Expires: time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.Access != "access-2" {
		t.Fatalf("refreshed = %#v", refreshed)
	}
	if tokenRequests.Load() != 0 {
		t.Fatalf("token requests = %d", tokenRequests.Load())
	}
}

func TestAdapterDeclaresAnthropicVersionWithoutKey(t *testing.T) {
	t.Parallel()
	headers := make(chan http.Header, 1)
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		headers <- request.Header.Clone()
		response.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(response, "data: [DONE]\n\n")
	}))
	defer server.Close()

	adapter := newModelAdapter(modelAdapterConfig{
		settings: AgentSettingsView{
			Provider: providerCustom, Protocol: protocolAnthropic, Endpoint: server.URL, Model: "claude-sonnet-5",
		},
	}, server.Client())
	if _, err := adapter.Complete(context.Background(), ModelRequest{
		System: "test", Messages: []Message{{Role: "user", Content: "test"}}, MaxOutputTokens: 1024,
	}, func(string, string) {}); err != nil {
		t.Fatal(err)
	}
	captured := <-headers
	if captured.Get("anthropic-version") != anthropicVersion {
		t.Fatalf("anthropic-version = %q", captured.Get("anthropic-version"))
	}
	if captured.Get("Authorization") != "" {
		t.Fatalf("authorization = %q", captured.Get("Authorization"))
	}
}

func TestCatalogCacheSurvivesMissingAppData(t *testing.T) {
	t.Parallel()
	service := newSettingsService(t, Options{})
	if _, err := service.catalogCachePath(); err == nil {
		t.Fatal("catalogCachePath returned a path without application data")
	}
	service.loadCatalogCache()
	if catalog().Source == "" {
		t.Fatal("embedded catalog was not loaded")
	}
}
