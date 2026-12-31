package gamebanana

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
)

type passCrypto struct{}

func (passCrypto) EncryptString(value string) (string, error) { return value, nil }

func (passCrypto) DecryptString(value string) (string, error) { return value, nil }

func TestSetManualRMCTokenValidatesAndPersistsOnlyRMC(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/apiv13/Member/Navigator/Personal" || request.Header.Get("Cookie") != "rmc=secret" {
			t.Fatalf("path = %q, cookie = %q", request.URL.Path, request.Header.Get("Cookie"))
		}
		w.Header().Add("Set-Cookie", "session=temporary; Path=/; HttpOnly")
		_, _ = io.WriteString(
			w,
			`{"_sUsername":"member","_sProfileUrl":"https://gamebanana.com/members/1","_sAvatarUrl":"avatar"}`,
		)
	}))
	defer server.Close()
	service, client := gameBananaTestService(t, server)
	result, err := service.SetManualRMCToken(context.Background(), " rmc=secret ")
	if err != nil || !result.OK {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
	stored, err := client.Settings.GetValue(context.Background(), cookieSettingKey)
	if err != nil || stored == nil || *stored != "rmc=secret" {
		t.Fatalf("stored = %v, error = %v", stored, err)
	}
}

func TestManualSessionRestoresRotatedCookies(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Cookie") {
		case "did=device; sess=initial":
			w.Header().Add("Set-Cookie", "sess=rotated; Path=/; HttpOnly")
			w.Header().Add("Set-Cookie", "other=temporary; Path=/")
		case "did=device; sess=rotated":
			w.Header().Add("Set-Cookie", "sess=renewed; Path=/; HttpOnly")
		default:
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, validMemberJSON)
	}))
	defer server.Close()
	service, client := gameBananaTestService(t, server)
	service.crypto = prefixCrypto{}
	ctx := t.Context()
	result, err := service.SetManualRMCToken(ctx, "sess=initial; other=ignored; did=device")
	if err != nil || !result.OK {
		t.Fatalf("manual login = %+v, %v", result, err)
	}

	restored := NewWithOptions(Options{HTTP: service.http, Crypto: service.crypto, BaseURL: service.baseURL})
	restored.UseClient(client)
	status, err := restored.GetSessionStatus(ctx)
	if err != nil || !status.Authenticated || status.Username != "member" {
		t.Fatalf("restored status = %+v, %v", status, err)
	}
	saved, err := client.Settings.GetValue(ctx, cookieSettingKey)
	if err != nil || saved == nil || *saved != "enc:did=device; sess=renewed" {
		t.Fatalf("renewed session was not persisted with encryption: %v", err)
	}
}

func TestManualLoginCandidates(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		status      int
		want        string
	}{
		{"cookie header", "Cookie: other=ignored; rmc=first", http.StatusOK, "rmc=first"},
		{"cookie attributes", "rmc=first; Path=/; HttpOnly; Secure", http.StatusOK, "rmc=first"},
		{"preferred rmc", "did=device; rmc=first; sess=second", http.StatusOK, "rmc=first"},
		{"rejected rmc", "did=device; rmc=first; sess=second", http.StatusUnauthorized, "did=device; sess=second"},
		{"temporary failure", "did=device; rmc=first; sess=second", http.StatusServiceUnavailable, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				cookie := r.Header.Get("Cookie")
				if cookie == "rmc=first" {
					w.WriteHeader(tc.status)
				} else if tc.status != http.StatusUnauthorized || cookie != tc.want {
					t.Error("unexpected fallback")
				}
				_, _ = io.WriteString(w, validMemberJSON)
			}))
			defer server.Close()
			service, _ := gameBananaTestService(t, server)
			result, err := service.SetManualRMCToken(t.Context(), tc.input)
			if err != nil || result.OK != (tc.want != "") ||
				(!result.OK && result.ErrorCode != errCodeServerUnreachable) {
				t.Fatalf("manual login = %+v, %v", result, err)
			}
			if got, err := service.getCookie(t.Context()); err != nil || got != tc.want {
				t.Fatalf("wrong stored session, err = %v", err)
			}
		})
	}
}

func TestSetManualRMCTokenMapsContextDeadlineToServerUnreachable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		<-request.Context().Done()
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()

	result, err := service.SetManualRMCToken(ctx, "secret")
	if err != nil {
		t.Fatal(err)
	}
	if result.OK || result.ErrorCode != errCodeServerUnreachable {
		t.Fatalf("result = %+v, want %s", result, errCodeServerUnreachable)
	}
}

func TestGetGameOverviewFetchesComponentsConcurrently(t *testing.T) {
	started := make(chan struct{}, 3)
	release := make(chan struct{})
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		current := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			maximum := maxInFlight.Load()
			if current <= maximum || maxInFlight.CompareAndSwap(maximum, current) {
				break
			}
		}
		started <- struct{}{}
		<-release
		switch request.URL.Path {
		case "/apiv13/Game/8552/ProfilePage":
			_, _ = io.WriteString(
				w,
				`{"_idRow":8552,"_sName":"Game","_sProfileUrl":"https://gamebanana.com/games/8552","_aModRootCategories":[]}`,
			)
		case "/apiv13/Game/8552/TopSubs":
			_, _ = io.WriteString(w, `[]`)
		case "/apiv13/Game/8552/Subfeed":
			_, _ = io.WriteString(
				w,
				`{"_aMetadata":{"_nRecordCount":0,"_nPerpage":15,"_bIsComplete":true},"_aRecords":[]}`,
			)
		default:
			t.Errorf("unexpected URL %s", request.URL)
			http.NotFound(w, request)
		}
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)
	done := make(chan error, 1)
	go func() {
		_, err := service.GetGameOverview(context.Background(), 8552)
		done <- err
	}()
	for range 3 {
		select {
		case <-started:
		case <-time.After(time.Second):
			close(release)
			t.Fatal("overview component requests did not start concurrently")
		}
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if maxInFlight.Load() < 3 {
		t.Fatalf("max in-flight requests = %d, want 3", maxInFlight.Load())
	}
}

func TestToggleModLikeLogsStageAndContextOnFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{}`)
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)
	var output bytes.Buffer
	service.log = infra.NewLogWithOptions(infra.LogOptions{Writer: &output, DisableFile: true})

	if _, err := service.ToggleModLike(context.Background(), ModOverviewInput{ItemID: 42}); err == nil {
		t.Fatal("ToggleModLike succeeded with malformed profile")
	}
	logged := output.String()
	for _, want := range []string{"[GameBanana]", `"operation":"toggle-mod-like"`, "profile-fetch", "cacheState", "cleanupState", `"itemId":42`, `"endpoint":"/Mod/42/ProfilePage"`} {
		if !strings.Contains(logged, want) {
			t.Fatalf("log %q does not contain %q", logged, want)
		}
	}
	if strings.Count(logged, "GAMEBANANA_SCHEMA_ERROR") != 1 {
		t.Fatalf("failure was not logged exactly once: %q", logged)
	}
}

func TestGameBananaRequestsUseBrowserUserAgent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if got := request.Header.Get("User-Agent"); got != gameBananaUserAgent {
			t.Fatalf("User-Agent = %q, want %q", got, gameBananaUserAgent)
		}
		_, _ = io.WriteString(w, validMemberJSON)
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)

	valid, _, err := service.validateCookie(context.Background(), "rmc=secret")
	if err != nil || !valid {
		t.Fatalf("valid=%v err=%v", valid, err)
	}
}

func TestGetGameSubfeedAppliesDefaultsAndGamesMatchSource(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/apiv13/Game/8552/Subfeed" || request.URL.Query().Get("_sSort") != "default" ||
			request.URL.Query().Get("_nPage") != "1" {
			t.Fatalf("URL = %s", request.URL)
		}
		_, _ = io.WriteString(w, `{"_aMetadata":{"_nRecordCount":0,"_nPerpage":15,"_bIsComplete":true},"_aRecords":[]}`)
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)
	if _, err := service.GetGameSubfeed(context.Background(), GameSubfeedInput{GameID: 8552}); err != nil {
		t.Fatal(err)
	}
	if service.GetGames()["nte"] != 23012 {
		t.Fatalf("games = %v", service.GetGames())
	}
	for _, game := range service.GetGameRegistry() {
		if service.GetGames()[game.Key] != game.ID {
			t.Fatalf("registry entry %+v differs from games map", game)
		}
		if importer := importerForGameBananaID(game.ID); importer == nil || *importer != game.Importer {
			t.Fatalf("registry entry %+v differs from download importer", game)
		}
	}
}

func TestResponseSchemasRejectMalformedPayloads(t *testing.T) {
	const (
		validGameProfile = `{"_idRow":8552,"_sName":"Game","_sProfileUrl":"https://gamebanana.com/games/8552","_aModRootCategories":[]}`
		validModIndex    = `{"_aMetadata":{"_nRecordCount":0,"_nPerpage":15,"_bIsComplete":true},"_aRecords":[]}`
		validModProfile  = `{"_idRow":10,"_sName":"Mod","_sProfileUrl":"https://gamebanana.com/mods/10","_aSubmitter":{"_sName":"author"},"_aGame":{"_idRow":8552,"_sName":"Game"},"_aCategory":{"_sName":"Category"}}`
	)
	tests := []struct {
		name      string
		context   string
		responses map[string]string
		invoke    func(*GameBanana) error
	}{
		{
			name:    "game profile",
			context: "game_profile",
			responses: map[string]string{
				"/apiv13/Game/8552/ProfilePage": `{}`,
			},
			invoke: func(service *GameBanana) error {
				_, err := service.GetGameOverview(context.Background(), 8552)
				return err
			},
		},
		{
			name:    "game top submissions",
			context: "game_top_submissions",
			responses: map[string]string{
				"/apiv13/Game/8552/ProfilePage": validGameProfile,
				"/apiv13/Game/8552/TopSubs":     `{}`,
			},
			invoke: func(service *GameBanana) error {
				_, err := service.GetGameOverview(context.Background(), 8552)
				return err
			},
		},
		{
			name:    "game subfeed",
			context: "game_subfeed",
			responses: map[string]string{
				"/apiv13/Game/8552/Subfeed": `{"_aMetadata":{},"_aRecords":[{}]}`,
			},
			invoke: func(service *GameBanana) error {
				_, err := service.GetGameSubfeed(context.Background(), GameSubfeedInput{GameID: 8552})
				return err
			},
		},
		{
			name:    "mod index",
			context: "mod_index",
			responses: map[string]string{
				"/apiv13/Mod/Index": `{"_aMetadata":{},"_aRecords":[{}]}`,
			},
			invoke: func(service *GameBanana) error {
				_, err := service.GetModIndex(context.Background(), ModIndexInput{CategoryID: 7})
				return err
			},
		},
		{
			name:    "mod search",
			context: "mod_search",
			responses: map[string]string{
				"/apiv13/Util/Search/Results": `{"_aMetadata":{},"_aRecords":[{}]}`,
			},
			invoke: func(service *GameBanana) error {
				_, err := service.SearchMods(context.Background(), SearchModsInput{GameID: 8552, Query: "furina"})
				return err
			},
		},
		{
			name:    "mod category profile",
			context: "mod_category_profile",
			responses: map[string]string{
				"/apiv13/ModCategory/7/ProfilePage": `{}`,
			},
			invoke: func(service *GameBanana) error {
				_, err := service.GetModCategoryOverview(context.Background(), ModCategoryOverviewInput{CategoryID: 7})
				return err
			},
		},
		{
			name:    "mod categories",
			context: "mod_categories",
			responses: map[string]string{
				"/apiv13/ModCategory/7/ProfilePage": `{"_idRow":7,"_sName":"Category"}`,
				"/apiv13/Mod/Index":                 validModIndex,
				"/apiv13/Mod/Categories":            `[{}]`,
			},
			invoke: func(service *GameBanana) error {
				_, err := service.GetModCategoryOverview(context.Background(), ModCategoryOverviewInput{CategoryID: 7})
				return err
			},
		},
		{
			name:    "mod profile",
			context: "mod_profile",
			responses: map[string]string{
				"/apiv13/Mod/10/ProfilePage": `{}`,
			},
			invoke: func(service *GameBanana) error {
				_, err := service.GetModOverview(context.Background(), ModOverviewInput{ItemID: 10})
				return err
			},
		},
		{
			name:    "mod config",
			context: "mod_config",
			responses: map[string]string{
				"/apiv13/Mod/10/ProfilePage": validModProfile,
				"/apiv13/Mod/10/Config":      `{"_aAccess":{"Like_Trash":"yes"}}`,
			},
			invoke: func(service *GameBanana) error {
				_, err := service.GetModOverview(context.Background(), ModOverviewInput{ItemID: 10})
				return err
			},
		},
		{
			name:    "mod posts",
			context: "mod_posts",
			responses: map[string]string{
				"/apiv13/Mod/10/Posts": `{"_aMetadata":{},"_aRecords":[{}]}`,
			},
			invoke: func(service *GameBanana) error {
				_, err := service.GetModPosts(context.Background(), ModPostsInput{ModID: 10})
				return err
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				body, ok := test.responses[request.URL.Path]
				if !ok {
					http.NotFound(w, request)
					return
				}
				_, _ = io.WriteString(w, body)
			}))
			defer server.Close()
			service, _ := gameBananaTestService(t, server)

			err := test.invoke(service)
			prefix := "GAMEBANANA_SCHEMA_ERROR:" + test.context + ":"
			if err == nil || !strings.HasPrefix(err.Error(), prefix) {
				t.Fatalf("error = %v, want prefix %q", err, prefix)
			}
			details := strings.TrimPrefix(err.Error(), prefix)
			if details == "" || strings.Count(details, " | ") > 2 {
				t.Fatalf("schema issue details = %q, want 1 to 3 issues", details)
			}
		})
	}
}

func TestToggleModLikeUsesCachedProfileState(t *testing.T) {
	var requestsMu sync.Mutex
	requests := make([]string, 0, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		requestsMu.Lock()
		requests = append(requests, request.Method+" "+request.URL.Path)
		requestsMu.Unlock()
		switch request.URL.Path {
		case "/apiv13/Mod/10/ProfilePage":
			_, _ = io.WriteString(
				w,
				`{"_idRow":10,"_sName":"Mod","_sProfileUrl":"https://gamebanana.com/mods/10","_bAccessorHasLiked":true,"_aSubmitter":{"_sName":"author"},"_aGame":{"_idRow":8552,"_sName":"Game"},"_aCategory":{"_sName":"Category"}}`,
			)
		case "/apiv13/Mod/10/Config":
			_, _ = io.WriteString(w, `{}`)
		case "/apiv13/Mod/10/Like":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, request)
		}
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)
	if _, err := service.GetModOverview(context.Background(), ModOverviewInput{ItemID: 10}); err != nil {
		t.Fatal(err)
	}
	result, err := service.ToggleModLike(context.Background(), ModOverviewInput{ItemID: 10})
	if err != nil {
		t.Fatal(err)
	}
	requestsMu.Lock()
	requests = append([]string(nil), requests...)
	requestsMu.Unlock()
	if result.Liked || len(requests) != 3 || requests[2] != "DELETE /apiv13/Mod/10/Like" {
		t.Fatalf("result = %+v, requests = %v", result, requests)
	}
}

func TestToggleModLikeRequiresLoginWithoutOpeningWindow(t *testing.T) {
	var likeCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/apiv13/Mod/10/ProfilePage":
			_, _ = io.WriteString(
				w,
				`{"_idRow":10,"_sName":"Mod","_sProfileUrl":"https://gamebanana.com/mods/10","_bAccessorHasLiked":false,"_aSubmitter":{"_sName":"author"},"_aGame":{"_idRow":8552,"_sName":"Game"},"_aCategory":{"_sName":"Category"}}`,
			)
		case "/apiv13/Mod/10/Config":
			_, _ = io.WriteString(w, `{}`)
		case "/apiv13/Mod/10/Like":
			likeCalls++
			if request.Method != http.MethodPost {
				t.Fatalf("method = %s", request.Method)
			}
			_, _ = io.WriteString(w, `{"_sErrorCode":"LOGIN_REQUIRED"}`)
		default:
			http.NotFound(w, request)
		}
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)
	var opens atomic.Int32
	service.openLogin = func(context.Context, CookieValidator) (string, error) {
		opens.Add(1)
		return "", ErrLoginCancelled
	}
	_, err := service.ToggleModLike(context.Background(), ModOverviewInput{ItemID: 10})
	if !errors.Is(err, ErrAuthRequired) {
		t.Fatalf("error = %v, want %s", err, ErrAuthRequired)
	}
	if likeCalls != 1 {
		t.Fatalf("like calls = %d, want 1", likeCalls)
	}
	if opens.Load() != 0 {
		t.Fatalf("login window opened %d times, want 0", opens.Load())
	}
}

func TestRequestDropsRejectedSessionAndRetriesAnonymous(t *testing.T) {
	var subfeedCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/apiv13/Game/8552/Subfeed" {
			http.NotFound(w, request)
			return
		}
		subfeedCalls++
		if request.Header.Get("Cookie") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(
			w,
			`{"_aMetadata":{"_nRecordCount":0,"_nPerpage":15,"_bIsComplete":true},"_aRecords":[]}`,
		)
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)
	if err := service.saveCookie(context.Background(), "rmc=expired"); err != nil {
		t.Fatal(err)
	}
	var opens atomic.Int32
	service.openLogin = func(context.Context, CookieValidator) (string, error) {
		opens.Add(1)
		return "", ErrLoginCancelled
	}
	if _, err := service.GetGameSubfeed(context.Background(), GameSubfeedInput{GameID: 8552}); err != nil {
		t.Fatal(err)
	}
	if subfeedCalls != 2 {
		t.Fatalf("subfeed calls = %d, want 2", subfeedCalls)
	}
	if opens.Load() != 0 {
		t.Fatalf("login window opened %d times, want 0", opens.Load())
	}
	cookie, err := service.getCookie(context.Background())
	if err != nil || cookie != "" {
		t.Fatalf("rejected session = %q, error = %v", cookie, err)
	}
}

func TestRequestReportsAuthRequiredWhenAnonymousRetryFails(t *testing.T) {
	var subfeedCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/apiv13/Game/8552/Subfeed" {
			http.NotFound(w, request)
			return
		}
		subfeedCalls++
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"_sErrorCode":"LOGIN_REQUIRED"}`)
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)
	if err := service.saveCookie(context.Background(), "rmc=expired"); err != nil {
		t.Fatal(err)
	}
	var opens atomic.Int32
	service.openLogin = func(context.Context, CookieValidator) (string, error) {
		opens.Add(1)
		return "", ErrLoginCancelled
	}
	_, err := service.GetGameSubfeed(context.Background(), GameSubfeedInput{GameID: 8552})
	if !errors.Is(err, ErrAuthRequired) {
		t.Fatalf("error = %v, want %s", err, ErrAuthRequired)
	}
	if subfeedCalls != 2 {
		t.Fatalf("subfeed calls = %d, want 2", subfeedCalls)
	}
	if opens.Load() != 0 {
		t.Fatalf("login window opened %d times, want 0", opens.Load())
	}
}

func TestAnonymousRetryPreservesRotatedSession(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/apiv13/Member/Navigator/Personal" {
			w.Header().Set("Set-Cookie", "sess=renewed; Path=/; HttpOnly")
			_, _ = io.WriteString(w, validMemberJSON)
			return
		}
		if reads.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		} else if r.Header.Get("Cookie") != "" {
			t.Error("anonymous retry sent the renewed session")
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := service.saveCookie(ctx, "did=device; sess=initial"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := service.GetGameSubfeed(ctx, GameSubfeedInput{GameID: 1})
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	status, err := service.GetSessionStatus(ctx)
	close(release)
	if err != nil || !status.Authenticated {
		t.Fatalf("session status = %+v, %v", status, err)
	}
	if err := <-done; !errors.Is(err, ErrAuthRequired) || reads.Load() != 2 {
		t.Fatalf("reads = %d, error = %v", reads.Load(), err)
	}
	if cookie, err := service.getCookie(ctx); err != nil || cookie != "did=device; sess=renewed" {
		t.Fatalf("anonymous retry lost the renewed session: %v", err)
	}
}

func TestConcurrentRequestRetriesAnonymousAfterSiblingDropsSession(t *testing.T) {
	var siblingCalls atomic.Int32
	siblingStarted := make(chan struct{})
	sessionDropped := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/apiv13/sibling" && siblingCalls.Add(1) == 1 {
			// Hold the rejection until the sibling request has dropped the session,
			// so this request reaches its anonymous retry with the cookie already gone.
			close(siblingStarted)
			<-sessionDropped
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"_sErrorCode":"LOGIN_REQUIRED"}`)
			return
		}
		if request.Header.Get("Cookie") == "" {
			if request.URL.Path == "/apiv13/owner" {
				close(sessionDropped)
			}
			_, _ = io.WriteString(w, `{}`)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"_sErrorCode":"LOGIN_REQUIRED"}`)
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := service.saveCookie(ctx, "rmc=expired"); err != nil {
		t.Fatal(err)
	}

	sibling := make(chan error, 1)
	go func() {
		_, err := service.request(ctx, http.MethodGet, server.URL+"/apiv13/sibling", nil, authFallbackAnonymous)
		sibling <- err
	}()
	<-siblingStarted

	_, err := service.request(ctx, http.MethodGet, server.URL+"/apiv13/owner", nil, authFallbackAnonymous)
	if err != nil {
		t.Fatalf("session-dropping request = %v", err)
	}
	if err := <-sibling; err != nil {
		t.Fatalf("sibling request = %v, want the anonymous retry to succeed", err)
	}
	if calls := siblingCalls.Load(); calls != 2 {
		t.Fatalf("sibling calls = %d, want 2", calls)
	}
	cookie, err := service.getCookie(ctx)
	if err != nil || cookie != "" {
		t.Fatalf("stored session = %q, error = %v", cookie, err)
	}
}

func TestAnonymousReadIgnoresGuestCookies(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Set-Cookie", "did=device; Path=/")
		w.Header().Add("Set-Cookie", "sess=guest; Path=/")
		_, _ = io.WriteString(w, `{"_aMetadata":{"_nRecordCount":0,"_bIsComplete":true,"_nPerpage":15},"_aRecords":[]}`)
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)
	if _, err := service.GetGameSubfeed(t.Context(), GameSubfeedInput{GameID: 1}); err != nil {
		t.Fatal(err)
	}
	if cookie, err := service.getCookie(t.Context()); err != nil || cookie != "" {
		t.Fatalf("anonymous read created a session: %v", err)
	}
}

func TestAnonymousAuthRequiredResponseKeepsStoredSessionWritable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"_sErrorCode":"LOGIN_REQUIRED"}`)
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)
	ctx := context.Background()
	_, revision, err := service.cookieSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}

	_, err = service.request(ctx, http.MethodGet, server.URL+"/apiv13/anonymous", nil, authFallbackAnonymous)
	if !errors.Is(err, ErrAuthRequired) {
		t.Fatalf("error = %v, want %s", err, ErrAuthRequired)
	}

	applied, err := service.updateCookie(ctx, revision, "rmc=accepted")
	if err != nil || !applied {
		t.Fatalf("session accepted during the anonymous request = %v, %v", applied, err)
	}
}

func TestNormalizeManualCookieKeepsElectronFallbackWithoutRMCSegment(t *testing.T) {
	if cookie := manualAuthCookies("secret; other=value").rmc; cookie != "rmc=secret; other=value" {
		t.Fatalf("cookie = %q", cookie)
	}
}

func TestGetGameSubfeedNormalizesSingleScreenshotPreview(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		_, _ = io.WriteString(w, `{"_aMetadata":{"_nRecordCount":1,"_nPerpage":15,"_bIsComplete":true},"_aRecords":[{
			"_idRow":710296,
			"_sModelName":"Mod",
			"_sName":"mod",
			"_aSubmitter":{"_sName":"author"},
			"_aPreviewContent":{"screenshot":{"_sBaseUrl":"https://images.gamebanana.com/img/ss/mods","_sFile":"abc.jpg","_sFile530":"abc_530.webp"}}
		}]}`)
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)
	result, err := service.GetGameSubfeed(context.Background(), GameSubfeedInput{GameID: 8552})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Records) != 1 || result.Records[0].Preview == nil {
		t.Fatalf("records = %+v", result.Records)
	}
	screenshots := result.Records[0].Preview.Screenshots
	if len(screenshots) != 1 || screenshots[0].File530 != "abc_530.webp" {
		t.Fatalf("screenshots = %+v", screenshots)
	}
}

func TestGetModPostsDecodesNumericIDAndStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apiv13/Mod/10/Posts" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(
			w,
			`{"_aMetadata":{"_nRecordCount":1,"_nPerpage":15,"_bIsComplete":true},"_aRecords":[{"_idRow":"42","_nStatus":3.0,"_sText":"removed"}]}`,
		)
	}))
	t.Cleanup(server.Close)
	service, _ := gameBananaTestService(t, server)
	posts, err := service.GetModPosts(t.Context(), ModPostsInput{ModID: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(posts.Records) != 1 || posts.Records[0].ID != 42 || posts.Records[0].Status != "3" {
		t.Fatalf("posts = %+v", posts.Records)
	}
}

func TestGetModOverviewNormalizesPreviewShapes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/apiv13/Mod/10/ProfilePage":
			_, _ = io.WriteString(
				w,
				`{"_idRow":"10","_sName":"Mod","_sProfileUrl":"https://gamebanana.com/mods/10","_aSubmitter":{"_sName":"author"},"_aGame":{"_idRow":"8552","_sName":"Game"},"_aCategory":{"_sName":"Category"},"_aPreviewContent":{"screenshot":{"_sBaseUrl":"https://images.gamebanana.com/img/ss/mods","_sFile":"abc.jpg"}},"_aFiles":[{"_idRow":"20","_sDownloadUrl":"https://gamebanana.com/dl/20","_sFile":"mod.zip","_tsDateAdded":1,"_nDownloadCount":1}]}`,
			)
		case "/apiv13/Mod/10/Config":
			_, _ = io.WriteString(w, `{}`)
		default:
			http.NotFound(w, request)
		}
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)
	overview, err := service.GetModOverview(context.Background(), ModOverviewInput{ItemID: 10})
	if err != nil {
		t.Fatal(err)
	}
	if overview.Profile.Preview == nil {
		t.Fatal("mod profile did not include a preview")
	}
	screenshots := overview.Profile.Preview.Screenshots
	if len(screenshots) != 1 || screenshots[0].File != "abc.jpg" {
		t.Fatalf("screenshots = %+v", screenshots)
	}
	screenshots[0].File = "changed.jpg"
	payload, err := service.GetDownloadFilePayload(context.Background(), DownloadFileInput{ItemID: 10, FileID: 20})
	if err != nil {
		t.Fatal(err)
	}
	if payload.PreviewURL == nil || *payload.PreviewURL != "https://images.gamebanana.com/img/ss/mods/abc.jpg" {
		t.Fatalf("preview URL = %v", payload.PreviewURL)
	}
}

func TestGetModIndexAppliesNameFilter(t *testing.T) {
	var seenQueries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apiv13/Mod/Index" {
			http.NotFound(w, r)
			return
		}
		seenQueries = append(seenQueries, r.URL.RawQuery)
		_, _ = io.WriteString(w, `{"_aMetadata":{"_nRecordCount":0,"_nPerpage":15,"_bIsComplete":true},"_aRecords":[]}`)
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)

	if _, err := service.GetModIndex(t.Context(), ModIndexInput{
		CategoryID: 18140, Page: 2, Sort: "Generic_MostLiked", Name: `  Furina_M 100% \ skin  `,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.GetModIndex(t.Context(), ModIndexInput{
		CategoryID: 18140, Name: "   ",
	}); err != nil {
		t.Fatal(err)
	}
	if len(seenQueries) != 2 {
		t.Fatalf("requests = %d, want 2", len(seenQueries))
	}
	withName, err := url.ParseQuery(seenQueries[0])
	if err != nil {
		t.Fatal(err)
	}
	if got := withName.Get("_aFilters[Generic_Name]"); got != `contains,Furina\_M 100\% \\ skin` {
		t.Fatalf("Generic_Name = %q", got)
	}
	if withName.Get("_aFilters[Generic_Category]") != "18140" ||
		withName.Get("_nPage") != "2" ||
		withName.Get("_sSort") != "Generic_MostLiked" {
		t.Fatalf("unexpected query = %v", withName)
	}
	withoutName, err := url.ParseQuery(seenQueries[1])
	if err != nil {
		t.Fatal(err)
	}
	if withoutName.Has("_aFilters[Generic_Name]") {
		t.Fatalf("whitespace-only name sent Generic_Name filter: %v", withoutName)
	}
}

func TestGetModIndexPaginatesLiteralCommaMatches(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if got := query.Get("_aFilters[Generic_Name]"); got != "contains,4k_ default" {
			t.Errorf("Generic_Name = %q", got)
		}
		switch query.Get("_nPage") {
		case "1":
			_, _ = io.WriteString(w, `{"_aMetadata":{"_nRecordCount":3,"_nPerpage":2,"_bIsComplete":false},"_aRecords":[
				{"_idRow":1,"_sModelName":"Mod","_sName":"4k+ default","_aSubmitter":{"_sName":"a"}},
				{"_idRow":2,"_sModelName":"Mod","_sName":"4K, Default","_aSubmitter":{"_sName":"a"}}
			]}`)
		case "2":
			_, _ = io.WriteString(w, `{"_aMetadata":{"_nRecordCount":3,"_nPerpage":2,"_bIsComplete":true},"_aRecords":[
				{"_idRow":3,"_sModelName":"Mod","_sName":"Skin (4k, default)","_aSubmitter":{"_sName":"a"}}
			]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)
	for page, want := range []Number{2, 3} {
		feed, err := service.GetModIndex(t.Context(), ModIndexInput{
			CategoryID: 18140, Name: "4k, default", Page: page + 1, PerPage: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(feed.Records) != 1 || feed.Records[0].ID != want ||
			feed.Metadata.PerPage != 1 || feed.Metadata.RecordCount != 2 || feed.Metadata.IsComplete != (page == 1) {
			t.Errorf("page %d = %+v", page+1, feed)
		}
	}
}

func TestGetModIndexBoundsCommaSearch(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, `{"_aMetadata":{"_nRecordCount":100,"_nPerpage":1,"_bIsComplete":false},"_aRecords":[
			{"_idRow":1,"_sModelName":"Mod","_sName":"Skin","_aSubmitter":{"_sName":"a"}}
		]}`)
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)

	feed, err := service.GetModIndex(t.Context(), ModIndexInput{CategoryID: 18140, Name: ","})
	if !errors.Is(err, ErrSearchTooBroad) || feed != nil || requests.Load() != maxCommaSearchPages {
		t.Fatalf("feed = %+v, err = %v after %d requests", feed, err, requests.Load())
	}
}

func TestGetModCategoryMetadataFetchesProfileAndCategoriesOnly(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	var modIndexCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apiv13/ModCategory/18140/ProfilePage":
			started <- struct{}{}
			<-release
			_, _ = io.WriteString(
				w,
				`{"_idRow":18140,"_sName":"Skins","_sProfileUrl":"https://gamebanana.com/mods/cats/18140"}`,
			)
		case "/apiv13/Mod/Categories":
			started <- struct{}{}
			<-release
			_, _ = io.WriteString(w, `[{"_idRow":25471,"_sName":"Furina"}]`)
		case "/apiv13/Mod/Index":
			modIndexCalls.Add(1)
			http.NotFound(w, r)
		default:
			t.Errorf("unexpected URL %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)

	done := make(chan struct {
		meta *CategoryMetadata
		err  error
	}, 1)
	go func() {
		meta, err := service.GetModCategoryMetadata(t.Context(), ModCategoryMetadataInput{CategoryID: 18140})
		done <- struct {
			meta *CategoryMetadata
			err  error
		}{meta, err}
	}()
	for range 2 {
		select {
		case <-started:
		case <-time.After(time.Second):
			close(release)
			t.Fatal("metadata requests did not start concurrently")
		}
	}
	close(release)
	res := <-done
	if res.err != nil {
		t.Fatal(res.err)
	}
	if modIndexCalls.Load() != 0 {
		t.Fatalf("Mod/Index called %d times, want 0", modIndexCalls.Load())
	}
	if res.meta.Profile.Name != "Skins" || len(res.meta.Categories) != 1 || res.meta.Categories[0].Name != "Furina" {
		t.Fatalf("metadata = %+v", res.meta)
	}
}

func TestSearchMods(t *testing.T) {
	var requests atomic.Int32
	var lastQuery url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/apiv13/Util/Search/Results" {
			http.NotFound(w, r)
			return
		}
		lastQuery = r.URL.Query()
		_, _ = io.WriteString(w, `{"_aMetadata":{"_nRecordCount":1,"_nPerpage":15,"_bIsComplete":true},"_aRecords":[{
			"_idRow":479526,"_sModelName":"Mod","_sName":"Furina Bikini","_aSubmitter":{"_sName":"author"}
		}]}`)
	}))
	defer server.Close()
	service, _ := gameBananaTestService(t, server)

	t.Run("validation rejects short query, bad order, and bad game without network", func(t *testing.T) {
		if _, err := service.SearchMods(t.Context(), SearchModsInput{GameID: 8552, Query: " a "}); !errors.Is(
			err,
			ErrSearchQueryTooShort,
		) {
			t.Fatalf("short query error = %v, want %v", err, ErrSearchQueryTooShort)
		}
		if _, err := service.SearchMods(t.Context(), SearchModsInput{GameID: 8552, Query: "아"}); !errors.Is(
			err,
			ErrSearchQueryTooShort,
		) {
			t.Fatalf("single rune error = %v, want %v", err, ErrSearchQueryTooShort)
		}
		if _, err := service.SearchMods(
			t.Context(),
			SearchModsInput{GameID: 8552, Query: "furina", Order: "views"},
		); err == nil {
			t.Fatal("invalid order succeeded")
		}
		if _, err := service.SearchMods(t.Context(), SearchModsInput{GameID: 0, Query: "furina"}); err == nil {
			t.Fatal("invalid game ID succeeded")
		}
		if requests.Load() != 0 {
			t.Fatalf("validation sent %d HTTP requests, want 0", requests.Load())
		}
	})

	t.Run("defaults and explicit pagination/order", func(t *testing.T) {
		feed, err := service.SearchMods(t.Context(), SearchModsInput{GameID: 8552, Query: "  furina  "})
		if err != nil {
			t.Fatal(err)
		}
		if len(feed.Records) != 1 || feed.Records[0].Name != "Furina Bikini" {
			t.Fatalf("records = %+v", feed.Records)
		}
		if lastQuery.Get("_sModelName") != "Mod" ||
			lastQuery.Get("_idGameRow") != "8552" ||
			lastQuery.Get("_sSearchString") != "furina" ||
			lastQuery.Get("_sOrder") != SearchOrderBestMatch ||
			lastQuery.Get("_nPage") != "1" {
			t.Fatalf("query = %v", lastQuery)
		}

		if _, err := service.SearchMods(t.Context(), SearchModsInput{
			GameID: 8552, Query: "hu tao", Order: SearchOrderDate, Page: 3,
		}); err != nil {
			t.Fatal(err)
		}
		if lastQuery.Get("_sSearchString") != "hu tao" ||
			lastQuery.Get("_sOrder") != SearchOrderDate ||
			lastQuery.Get("_nPage") != "3" {
			t.Fatalf("query = %v", lastQuery)
		}
	})
}

func TestNormalizePreviewMediaKeepsExistingScreenshotsArray(t *testing.T) {
	value := map[string]any{"screenshots": []any{map[string]any{"_sFile": "a.jpg"}}}
	normalized, ok := normalizePreviewMedia(value).(map[string]any)
	if !ok || len(normalized["screenshots"].([]any)) != 1 {
		t.Fatalf("normalized = %v", normalized)
	}
	if normalized := normalizePreviewMedia([]any{}); len(normalized.(map[string]any)["screenshots"].([]any)) != 0 {
		t.Fatalf("normalized = %v", normalized)
	}
	if normalized := normalizePreviewMedia(map[string]any{"_sFile": "a.jpg"}); len(normalized.(map[string]any)) != 1 {
		t.Fatalf("normalized = %v", normalized)
	}
}

func gameBananaTestService(t *testing.T, server *httptest.Server) (*GameBanana, *db.Client) {
	t.Helper()
	client, err := db.New(filepath.Join(t.TempDir(), "settings.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	httpClient := infra.NewClientWithOptions(
		infra.ClientOptions{HTTPClient: server.Client(), Status: infra.BackendOnline},
	)
	service := NewWithOptions(
		Options{HTTP: httpClient, Crypto: passCrypto{}, BaseURL: server.URL + "/apiv13", SiteURL: server.URL},
	)
	service.UseClient(client)
	return service, client
}
