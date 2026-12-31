package ui

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/gamebanana"
	"nahida.live/desktop/internal/httpcache"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/setting"
)

func TestParseGameBananaModURL(t *testing.T) {
	for _, tc := range []struct {
		input string
		id    int
	}{
		{"https://gamebanana.com/mods/12345", 12345},
		{" http://www.GameBanana.com/mods/7/?tab=files#x ", 7},
		{"https://user:pass@gamebanana.com/mods/1", 0},
		{"https://gamebanana.com.evil.test/mods/1", 0},
		{"https://gamebanana.com/tools/1", 0},
		{"gamebanana.com/mods/1", 0},
		{"javascript:alert(1)", 0},
	} {
		id, ok := parseGameBananaModURL(tc.input)
		if id != tc.id || ok != (tc.id > 0) {
			t.Errorf("parseGameBananaModURL(%q) = %d, %v; want %d", tc.input, id, ok, tc.id)
		}
	}
}

func TestGameBananaDescriptionDropsUnsafeContent(t *testing.T) {
	source := `<h2>Install</h2><p>Copy <b>all</b> files<br>then <a href="javascript:alert(1)">run</a> ` +
		`<a href="https://example.com/x">docs</a></p><script>alert(1)</script><iframe src="https://e.test"></iframe>` +
		`<ul><li>one</li><li>two*</li></ul><img src="https://images.gamebanana.com/a.png" alt="shot">`
	got := gbHTMLToMarkdown(source)
	for _, want := range []string{
		"## Install", "Copy **all** files", "then run [docs](https://example.com/x)", "- one", `- two\*`,
		"![shot](https://images.gamebanana.com/a.png)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	for _, unsafe := range []string{"javascript:", "alert", "e.test"} {
		if strings.Contains(got, unsafe) {
			t.Errorf("kept %q in %q", unsafe, got)
		}
	}
}

func TestGameBananaDescriptionKeepsStructure(t *testing.T) {
	source := `<ol><li>first</li><li>second</li></ol><blockquote>quoted</blockquote><hr>` +
		`<table><tr><th>Key</th><th>Action</th></tr><tr><td>F1</td><td>a|b</td></tr></table>` +
		`<pre>line 1
line 2</pre><p><del>old</del> <code>x</code></p><h5>Small</h5>`
	got := gbHTMLToMarkdown(source)
	for _, want := range []string{
		"1. first\n2. second", "> quoted", "---", "| Key | Action |\n| --- | --- |\n| F1 | a\\|b |",
		"```\nline 1\nline 2\n```", "~~old~~ `x`", "##### Small",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
}

func gbTestPNG(t *testing.T, size int) []byte {
	t.Helper()
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, size, size))); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

// gbImageTestShell serves picture, or 403 while available is false, to a Shell that logs to the returned buffer.
func gbImageTestShell(t *testing.T, picture []byte, available *atomic.Bool) (*Shell, *bytes.Buffer, string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !available.Load() {
			http.Error(w, "blocked", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(picture)
	}))
	t.Cleanup(server.Close)
	var output bytes.Buffer
	s := &Shell{App: &App{deps: Deps{
		ImageCache: httpcache.New(httpcache.Options{
			Client: infra.NewClientWithOptions(infra.ClientOptions{HTTPClient: server.Client()}),
		}),
		Log: infra.NewLogWithOptions(infra.LogOptions{Writer: &output, DisableFile: true}),
	}}}
	return s, &output, server.URL
}

func gbWait(t *testing.T, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestGameBananaImageRetriesFailureOnRefresh(t *testing.T) {
	t.Parallel()
	var available atomic.Bool
	s, output, origin := gbImageTestShell(t, gbTestPNG(t, 8), &available)
	sources := []string{origin + "/a.png", origin + "/b.png"}
	t.Cleanup(func() {
		for _, src := range sources {
			fairy.Images.Forget(gbImageKey(src))
		}
	})
	load := func(src string) *fairy.Image { return s.gbImage(src, 8, 8, fairy.FitContain) }

	for _, src := range sources {
		gbWait(t, "failure of "+src, func() bool {
			return load(src) == nil && fairy.Images.SizedErr(gbImageKey(src), 8, 8, fairy.FitContain) != nil
		})
		load(src)
	}
	if got := strings.Count(output.String(), "[GameBanana.image]"); got != 1 {
		t.Fatalf("logged %d image failures, want 1 for the host and status:\n%s", got, output.String())
	}
	if !strings.Contains(output.String(), `"status":403`) {
		t.Fatalf("image failure log lacks the HTTP status:\n%s", output.String())
	}

	available.Store(true)
	if load(sources[0]) != nil {
		t.Fatal("failed image loaded before a refresh")
	}
	s.gbRefresh()
	for _, src := range sources {
		gbWait(t, "image after refresh: "+src, func() bool { return load(src) != nil })
	}
	if !strings.Contains(output.String(), `"failureCount":1`) {
		t.Fatalf("refresh did not log the failure that was not logged on its own:\n%s", output.String())
	}
}

func TestGameBananaImageRetriesFailureBehindLoadedSize(t *testing.T) {
	t.Parallel()
	var available atomic.Bool
	available.Store(true)
	s, output, origin := gbImageTestShell(t, gbTestPNG(t, 256), &available)
	src := origin + "/c.png"
	t.Cleanup(func() { fairy.Images.Forget(gbImageKey(src)) })
	load := func(size float32) *fairy.Image { return s.gbImage(src, size, size, fairy.FitContain) }

	gbWait(t, "small image", func() bool { return load(16) != nil })
	available.Store(false)
	gbWait(t, "large image failure", func() bool {
		return load(128) != nil && fairy.Images.SizedErr(gbImageKey(src), 128, 128, fairy.FitContain) != nil
	})
	load(128)
	if got := strings.Count(output.String(), "[GameBanana.image]"); got != 1 {
		t.Fatalf("logged %d image failures behind the small image, want 1:\n%s", got, output.String())
	}

	available.Store(true)
	s.gbRefresh()
	gbWait(t, "large image after refresh", func() bool {
		img := load(128)
		if img == nil {
			return false
		}
		width, _ := img.Size()
		return width >= 128
	})
}

func TestGameBananaImageCheckRejectsNonImageResponses(t *testing.T) {
	t.Parallel()
	picture := gbTestPNG(t, 8)
	for _, tc := range []struct {
		name        string
		status      int
		contentType string
		body        []byte
		ok          bool
	}{
		{"forbidden", http.StatusForbidden, "text/html", []byte("<html>blocked</html>"), false},
		{"block page with OK status", http.StatusOK, "image/jpeg", []byte("<!DOCTYPE html><html>blocked</html>"), false},
		{"JSON error with OK status", http.StatusOK, "application/json", []byte(`{"error":"denied"}`), false},
		{"PNG", http.StatusOK, "image/png", picture, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := gbImageCheck(tc.status, http.Header{"Content-Type": {tc.contentType}}, tc.body)
			if (err == nil) != tc.ok {
				t.Fatalf("gbImageCheck() error = %v, want success %v", err, tc.ok)
			}
		})
	}
}

func TestGameBananaSearchStateTransitions(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &Shell{
		ctx:        ctx,
		gameBanana: newGameBananaScreen(&gameBananaOperations{}),
	}

	s.gameBanana.modsPage = 4
	s.gameBanana.pageEdits["category"] = "9"
	s.gbSetModSearch("  furina  ")
	if s.gameBanana.modSearchApplied != "" {
		t.Fatalf("modSearchApplied changed before debounce/submit: %q", s.gameBanana.modSearchApplied)
	}
	s.gbSubmitModSearch()
	if s.gameBanana.modSearchApplied != "furina" || s.gameBanana.modsPage != 1 {
		t.Fatalf("after submit: applied=%q page=%d", s.gameBanana.modSearchApplied, s.gameBanana.modsPage)
	}
	if _, exists := s.gameBanana.pageEdits["category"]; exists {
		t.Fatal("stale category page edit was not cleared on search")
	}

	s.gameBanana.modsPage = 3
	s.gbSetModSearch("   ")
	if s.gameBanana.modSearchApplied != "" || s.gameBanana.modsPage != 1 {
		t.Fatalf("clearing category search did not reset immediately: applied=%q page=%d",
			s.gameBanana.modSearchApplied, s.gameBanana.modsPage)
	}

	s.gameBanana.homeSearchPage = 5
	s.gameBanana.pageEdits["home-search"] = "8"
	s.gbSetHomeSearch("a")
	s.gbSubmitHomeSearch()
	if !s.gameBanana.homeSearchHint || s.gameBanana.homeSearchApplied != "" {
		t.Fatalf("1-char home search: hint=%v applied=%q", s.gameBanana.homeSearchHint, s.gameBanana.homeSearchApplied)
	}

	s.gbSetHomeSearch("  hu tao ")
	s.gbSubmitHomeSearch()
	if s.gameBanana.homeSearchHint || s.gameBanana.homeSearchApplied != "hu tao" || s.gameBanana.homeSearchPage != 1 {
		t.Fatalf("2+ char home search: hint=%v applied=%q page=%d",
			s.gameBanana.homeSearchHint, s.gameBanana.homeSearchApplied, s.gameBanana.homeSearchPage)
	}
	if _, exists := s.gameBanana.pageEdits["home-search"]; exists {
		t.Fatal("stale home-search page edit was not cleared on search")
	}

	s.gameBanana.homeSearchPage = 2
	s.gbSetHomeSearch("")
	if s.gameBanana.homeSearchApplied != "" || s.gameBanana.homeSearchPage != 1 || s.gameBanana.homeSearchHint {
		t.Fatalf("clearing home search did not reset immediately: applied=%q page=%d hint=%v",
			s.gameBanana.homeSearchApplied, s.gameBanana.homeSearchPage, s.gameBanana.homeSearchHint)
	}

	s.gameBanana.modSearch, s.gameBanana.modSearchApplied = "furina", "furina"
	s.gameBanana.homeSearch, s.gameBanana.homeSearchApplied, s.gameBanana.homeSearchHint = "skin", "skin", true
	s.gbSelectGame("sr")
	if s.gameBanana.modSearch != "" || s.gameBanana.modSearchApplied != "" ||
		s.gameBanana.homeSearch != "" || s.gameBanana.homeSearchApplied != "" || s.gameBanana.homeSearchHint {
		t.Fatalf("gbSelectGame did not reset search state: %+v", s.gameBanana)
	}
}

type gbFailedSearchTransport struct {
	searches atomic.Int32
}

func (tr *gbFailedSearchTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/apiv13/Util/Search/Results" {
		tr.searches.Add(1)
	}
	return &http.Response{StatusCode: http.StatusBadRequest, Body: http.NoBody}, nil
}

func TestGameBananaFailedSearch(t *testing.T) {
	var transport gbFailedSearchTransport
	var output bytes.Buffer
	client := infra.NewClientWithOptions(infra.ClientOptions{Transport: &transport, Status: infra.BackendOnline})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s := &Shell{
		App: &App{deps: Deps{
			GameBanana: gamebanana.NewWithOptions(gamebanana.Options{HTTP: client}),
			Log:        infra.NewLogWithOptions(infra.LogOptions{Writer: &output, DisableFile: true}),
		}},
		ctx:        ctx,
		gameBanana: newGameBananaScreen(&gameBananaOperations{}),
	}
	g := &s.gameBanana
	const query = "private-search-text"
	g.homeSearch = query
	s.gbSubmitHomeSearch()

	phase := 0
	stop := context.AfterFunc(ctx, fairy.Quit)
	defer stop()
	err := fairy.Main(func() error {
		view := func(*fairy.Cx) *fairy.El {
			s.startGameBanana()
			if g.overview.loading || g.homeSearchResults.loading || g.categoryMeta.loading || g.categoryMods.loading {
				return fairy.Box()
			}
			switch phase {
			case 0:
				s.gbSubmitHomeSearch()
			case 1:
				s.gbSetHomeSearch("")
				g.homeSearch = query
				s.gbApplyHomeSearch()
			case 2:
				s.gbSelectCategory(18140, "Skins")
				g.modSearch = query
				s.gbSubmitModSearch()
			case 3:
				fairy.Quit()
			}
			phase++
			s.startGameBanana()
			return fairy.Box()
		}
		_, err := fairy.NewWindow(fairy.Options{Headless: true, Width: 24, Height: 24, View: view})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil || phase < 4 || transport.searches.Load() != 3 {
		t.Errorf("phase %d, searches = %d, want initial search and two retries", phase, transport.searches.Load())
	}
	if strings.Contains(output.String(), query) {
		t.Error("search text leaked into diagnostics")
	}
}

func TestGameBananaRetryableSkipsClientErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		err       error
		retryable bool
	}{
		{"short query", gamebanana.ErrSearchQueryTooShort, false},
		{"broad query", gamebanana.ErrSearchTooBroad, false},
		{"auth required", gamebanana.ErrAuthRequired, false},
		{"schema error", errors.New("GAMEBANANA_SCHEMA_ERROR:mod_search:root: expected object"), false},
		{"bad request", errors.New("GAMEBANANA_HTTP_ERROR:400:Bad Request"), false},
		{"not found", errors.New("GAMEBANANA_HTTP_ERROR:404:Not Found"), false},
		{"canceled", context.Canceled, false},
		{"rate limit", errors.New("GAMEBANANA_HTTP_ERROR:429:Too Many Requests"), true},
		{"server error", errors.New("GAMEBANANA_HTTP_ERROR:503:Service Unavailable"), true},
		{"network error", errors.New("dial tcp: timeout"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := gbRetryable(tc.err); got != tc.retryable {
				t.Fatalf("gbRetryable(%v) = %v, want %v", tc.err, got, tc.retryable)
			}
		})
	}
}

func TestGameBananaRestoreViewSyncsAppliedSearch(t *testing.T) {
	t.Parallel()
	settings, err := setting.Open(t.Context(), filepath.Join(t.TempDir(), "settings.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = settings.Close() })
	raw := `{"state":{"selectedGame":"gi","selectedCategoryId":18140,"categoryBreadcrumbs":[{"id":18140,"name":"Skins"}],"modSearch":"  furina  ","homeSearch":"  hu tao  ","homeSearchOrder":"date","homeSearchPage":3,"modsPage":2},"version":1}`
	if err := settings.SetRendererState(t.Context(), gbViewStateKey, &raw); err != nil {
		t.Fatal(err)
	}
	s := &Shell{
		App:        &App{deps: Deps{Settings: settings}},
		gameBanana: newGameBananaScreen(&gameBananaOperations{}),
	}
	s.restoreGameBananaView(t.Context())
	if s.gameBanana.modsPage != 1 {
		t.Errorf("legacy category search restored page %d, want 1", s.gameBanana.modsPage)
	}
	if s.gameBanana.modSearchApplied != "furina" {
		t.Fatalf("modSearchApplied = %q, want %q", s.gameBanana.modSearchApplied, "furina")
	}
	if s.gameBanana.homeSearchApplied != "hu tao" ||
		s.gameBanana.homeSearchOrder != gamebanana.SearchOrderDate ||
		s.gameBanana.homeSearchPage != 3 {
		t.Fatalf("restored home search = applied:%q order:%q page:%d",
			s.gameBanana.homeSearchApplied, s.gameBanana.homeSearchOrder, s.gameBanana.homeSearchPage)
	}

	short := `{"state":{"selectedGame":"gi","homeSearch":"a","homeSearchOrder":"invalid"},"version":1}`
	if err := settings.SetRendererState(t.Context(), gbViewStateKey, &short); err != nil {
		t.Fatal(err)
	}
	s2 := &Shell{
		App:        &App{deps: Deps{Settings: settings}},
		gameBanana: newGameBananaScreen(&gameBananaOperations{}),
	}
	s2.restoreGameBananaView(t.Context())
	if s2.gameBanana.homeSearchApplied != "" || s2.gameBanana.homeSearchOrder != gamebanana.SearchOrderBestMatch {
		t.Fatalf("short/invalid restored home search = applied:%q order:%q",
			s2.gameBanana.homeSearchApplied, s2.gameBanana.homeSearchOrder)
	}
}

func TestGameBananaSavedSearchPages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, home, category string
		homePage, modsPage   int
	}{
		{"unchanged", "  hu tao  ", "  furina  ", 3, 2},
		{"home draft", "skin", "furina", 1, 2},
		{"category draft", "hu tao", "outfit", 3, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			settings, err := setting.Open(t.Context(), filepath.Join(t.TempDir(), "settings.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = settings.Close() })
			app := NewApp(Deps{Settings: settings, Events: NewEvents()}, "")
			screen := &Shell{App: app, gameBanana: newGameBananaScreen(&gameBananaOperations{})}
			g := &screen.gameBanana
			g.homeSearch, g.homeSearchApplied, g.homeSearchPage = tc.home, "hu tao", 3
			g.categoryID, g.modSearch, g.modSearchApplied, g.modsPage = 18140, tc.category, "furina", 2
			screen.saveGameBananaView()
			app.Close()

			restored := &Shell{
				App:        &App{deps: Deps{Settings: settings}},
				gameBanana: newGameBananaScreen(&gameBananaOperations{}),
			}
			restored.restoreGameBananaView(t.Context())
			got := &restored.gameBanana
			if got.homeSearchApplied != strings.TrimSpace(tc.home) || got.homeSearchPage != tc.homePage ||
				got.modSearchApplied != strings.TrimSpace(tc.category) || got.modsPage != tc.modsPage {
				t.Errorf("restored home %q page %d, category %q page %d",
					got.homeSearchApplied, got.homeSearchPage, got.modSearchApplied, got.modsPage)
			}
		})
	}
}
