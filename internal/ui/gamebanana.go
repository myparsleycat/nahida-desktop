package ui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/gamebanana"
	"nahida.live/desktop/internal/httpcache"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod"
)

const (
	gbModsSortNewest     = "Generic_Newest"
	gbCommentsPerPage    = 15
	gbSearchDebounce     = 300 * time.Millisecond
	gbImageFetchTimeout  = 30 * time.Second
	gbImageMaxBytes      = 32 << 20
	gbMaxVisiblePreviews = 8
)

type gbModOverview struct {
	*gamebanana.ModOverview
	markdown string
}

type gbPost struct {
	gamebanana.Post
	body string
}

type gbPosts struct {
	Metadata gamebanana.FeedMetadata
	Records  []gbPost
}

type gbQueryKey struct {
	resource string
	page     int
	order    string
	search   string
}

// gbQuery is one cached request. key identifies its inputs; a different key starts a new load and drops a
// late answer to the old one. A new generation loads the same key again in the background, keeping what is
// shown, as React Query refetched invalidated queries.
type gbQuery[T any] struct {
	key    gbQueryKey
	gen    int
	seq    int
	cancel context.CancelFunc
	// loading is set while a load runs with nothing to show; a refetch of shown data leaves it unset.
	loading bool
	data    *T
	err     error
	// pages keeps earlier answers by key, shown at once while they load again, as React kept each page in its
	// query cache.
	pages map[gbQueryKey]*T
}

func (q *gbQuery[T]) store(key gbQueryKey, data *T) {
	q.data, q.err = data, nil
	if q.pages == nil || len(q.pages) >= gbQueryCacheSize {
		q.pages = map[gbQueryKey]*T{}
	}
	q.pages[key] = data
}

func (q *gbQuery[T]) retryFailed() {
	if q.err != nil && !q.loading {
		q.key = gbQueryKey{}
		q.err = nil
	}
}

const (
	gbQueryCacheSize = 32
	gbRetries        = 3
)

type gbCrumb struct {
	id   int
	name string
}

type gbSelection struct {
	id    int
	model string
}

func (sel gbSelection) key() string { return sel.model + ":" + strconv.Itoa(sel.id) }

type gameBananaScreen struct {
	*gameBananaOperations
	// generation changes when the session changes, so every query loads again, as the React route
	// invalidated its "gamebanana" queries.
	generation int

	session gbQuery[gamebanana.SessionStatus]

	game              string
	categoryID        int
	breadcrumbs       []gbCrumb
	categorySearch    string
	mod               *gbSelection
	subfeedPage       int
	homeSearch        string
	homeSearchApplied string
	homeSearchSeq     int
	homeSearchHint    bool
	narrowSidebarOpen bool
	homeSearchOrder   string
	homeSearchPage    int
	modsPage          int
	modSearch         string
	modSearchApplied  string
	modSearchSeq      int
	modsSort          string
	modURLOpen        bool
	modURL            string
	modURLError       string
	// syncFromMod picks the game the mod screen shows the next time the screen builds.
	syncFromMod bool
	// savedView is the view as last stored in the renderer state.
	savedView string

	overview          gbQuery[gamebanana.GameOverview]
	subfeed           gbQuery[gamebanana.Feed]
	homeSearchResults gbQuery[gamebanana.Feed]
	categoryMeta      gbQuery[gamebanana.CategoryMetadata]
	categoryMods      gbQuery[gamebanana.Feed]
	modView           gbQuery[gbModOverview]

	commentSort  string
	posts        []gbPosts
	postsKey     string
	postsGen     int
	postsLoading bool
	postsErr     error

	logoutConfirm bool
	manualOpen    bool
	manualValue   string
	manualError   string

	likeOverride *gbLikeOverride
	lightbox     int
	lightboxKey  string
	// pageEdits holds the text typed into a pagination field until it is committed.
	pageEdits map[string]string
}

type gameBananaOperations struct {
	signingIn    bool
	loggingOut   bool
	manualSaving bool
	likePending  map[string]bool
	pendingFile  int
}

type gbLikeOverride struct {
	key   string
	liked bool
}

func newGameBananaScreen(operations *gameBananaOperations) gameBananaScreen {
	return gameBananaScreen{
		gameBananaOperations: operations,
		subfeedPage:          1, homeSearchPage: 1, homeSearchOrder: gamebanana.SearchOrderBestMatch,
		modsPage: 1, modsSort: gbModsSortNewest, commentSort: "popular",
		lightbox: -1, pageEdits: map[string]string{},
	}
}

// gbLoad starts loading q when its key or the screen's generation changed. fetch runs off the UI thread.
func gbLoad[T any](s *Shell, q *gbQuery[T], key gbQueryKey, operation string, fetch func(context.Context) (*T, error)) {
	gen := s.gameBanana.generation
	if q.key == key && q.gen == gen {
		return
	}
	if q.cancel != nil {
		q.cancel()
		q.cancel = nil
	}
	if q.key != key {
		q.data, q.err = q.pages[key], nil
	}
	q.key, q.gen, q.loading = key, gen, q.data == nil
	q.seq++
	seq := q.seq
	reqCtx, cancel := context.WithCancel(s.ctx)
	q.cancel = cancel
	go func() {
		defer cancel()
		data, err := gbFetchRetrying(reqCtx, fetch)
		if err != nil && !infra.IsCancellationError(err) {
			err = infra.ReportError(s.deps.Log, err, "GameBanana", infra.Diagnostic{
				Severity: infra.DiagnosticWarn, Operation: operation,
				Fields: map[string]any{"resource": key.resource, "page": key.page, "order": key.order},
			})
		}
		fairy.Go(func() {
			if s.ctx.Err() != nil || q.seq != seq {
				return
			}
			q.cancel = nil
			q.loading = false
			// A failed refetch keeps the answer already shown.
			if err != nil {
				if q.data == nil {
					q.err = err
				}
				return
			}
			q.store(key, data)
		})
	}()
}

// gbFetchRetrying tries fetch up to three more times with growing delays, as React Query retried failed
// queries. An answer the server will repeat, such as a missing sign-in or an unexpected schema, is not retried.
func gbFetchRetrying[T any](ctx context.Context, fetch func(context.Context) (T, error)) (T, error) {
	var (
		value T
		err   error
	)
	for attempt := range gbRetries + 1 {
		if attempt > 0 && !waitForRetry(ctx, time.Second<<(attempt-1)) {
			return value, ctx.Err()
		}
		if value, err = fetch(ctx); err == nil || !gbRetryable(err) {
			return value, err
		}
	}
	return value, err
}

func gbRetryable(err error) bool {
	if infra.IsCancellationError(err) || errors.Is(err, gamebanana.ErrSearchQueryTooShort) ||
		errors.Is(err, gamebanana.ErrSearchTooBroad) {
		return false
	}
	message := strings.TrimSpace(err.Error())
	return message != gamebanana.ErrAuthRequired.Error() && message != gamebanana.ErrAuthFailed.Error() &&
		!strings.HasPrefix(message, "GAMEBANANA_SCHEMA_ERROR:") &&
		!strings.HasPrefix(message, "GAMEBANANA_HTTP_ERROR:400:") &&
		!strings.HasPrefix(message, "GAMEBANANA_HTTP_ERROR:404:")
}

func (s *Shell) startGameBanana() {
	g := &s.gameBanana
	gbLoad(
		s,
		&g.session,
		gbQueryKey{resource: "session"},
		"session-status",
		func(ctx context.Context) (*gamebanana.SessionStatus, error) {
			status, err := s.deps.GameBanana.GetSessionStatus(ctx)
			return &status, err
		},
	)
	games := s.deps.GameBanana.GetGameRegistry()
	if len(games) == 0 {
		return
	}
	// Coming from the mod screen opens the home of its game even when it is the game shown, as React set the
	// selected game again.
	if g.syncFromMod {
		g.syncFromMod = false
		if key := s.gameBananaKeyForModGame(games); key != "" {
			s.gbSelectGame(key)
		}
	}
	if !gbHasGame(games, g.game) {
		g.game = games[0].Key
	}
	gameID := gbGameID(games, g.game)
	gbLoad(
		s,
		&g.overview,
		gbQueryKey{resource: strconv.Itoa(gameID)},
		"game-overview",
		func(ctx context.Context) (*gamebanana.GameOverview, error) {
			return s.deps.GameBanana.GetGameOverview(ctx, gameID)
		},
	)
	if g.categoryID == 0 && g.mod == nil {
		if query := g.homeSearchApplied; query != "" {
			page, order := g.homeSearchPage, g.homeSearchOrder
			gbLoad(
				s,
				&g.homeSearchResults,
				gbQueryKey{resource: strconv.Itoa(gameID), page: page, order: order, search: query},
				"game-search",
				func(ctx context.Context) (*gamebanana.Feed, error) {
					return s.deps.GameBanana.SearchMods(ctx, gamebanana.SearchModsInput{
						GameID: gameID, Query: query, Order: order, Page: page,
					})
				},
			)
		} else {
			page := g.subfeedPage
			gbLoad(
				s,
				&g.subfeed,
				gbQueryKey{resource: strconv.Itoa(gameID), page: page},
				"game-subfeed",
				func(ctx context.Context) (*gamebanana.Feed, error) {
					return s.deps.GameBanana.GetGameSubfeed(
						ctx,
						gamebanana.GameSubfeedInput{GameID: gameID, Page: page},
					)
				},
			)
		}
	}
	if g.categoryID > 0 {
		id, page, sort, query := g.categoryID, g.modsPage, g.modsSort, g.modSearchApplied
		gbLoad(s, &g.categoryMeta, gbQueryKey{resource: strconv.Itoa(id)}, "category-metadata",
			func(ctx context.Context) (*gamebanana.CategoryMetadata, error) {
				return s.deps.GameBanana.GetModCategoryMetadata(ctx, gamebanana.ModCategoryMetadataInput{
					CategoryID: id,
				})
			})
		gbLoad(
			s,
			&g.categoryMods,
			gbQueryKey{resource: strconv.Itoa(id), page: page, order: sort, search: query},
			"category-mods",
			func(ctx context.Context) (*gamebanana.Feed, error) {
				return s.deps.GameBanana.GetModIndex(ctx, gamebanana.ModIndexInput{
					CategoryID: id, Page: page, Sort: sort, Name: query,
				})
			},
		)
	}
	if g.mod != nil {
		sel := *g.mod
		gbLoad(
			s,
			&g.modView,
			gbQueryKey{resource: sel.key()},
			"mod-overview",
			func(ctx context.Context) (*gbModOverview, error) {
				return s.gbFetchModOverview(ctx, sel)
			},
		)
		s.gbLoadPosts(sel.key()+":"+g.commentSort, sel)
	}
}

// gbLoadPosts loads the first page of comments under a new key. A new generation loads every page shown
// again and swaps them in together, as React refetched each page of an infinite query.
func (s *Shell) gbLoadPosts(key string, sel gbSelection) {
	g := &s.gameBanana
	gen := g.generation
	if g.postsKey == key && g.postsGen == gen {
		return
	}
	pages := 1
	if g.postsKey == key {
		pages = max(len(g.posts), 1)
	} else {
		g.posts, g.postsErr = nil, nil
	}
	g.postsKey, g.postsGen = key, gen
	s.gbFetchPosts(key, gen, sel, 1, pages)
}

func (s *Shell) gbLoadMorePosts() {
	g := &s.gameBanana
	if g.mod == nil || len(g.posts) == 0 || g.postsLoading {
		return
	}
	s.gbFetchPosts(g.postsKey, g.postsGen, *g.mod, len(g.posts)+1, 1)
}

func (s *Shell) gbRetryPosts() {
	g := &s.gameBanana
	if g.postsLoading {
		return
	}
	g.postsKey, g.postsErr = "", nil
}

// gbFetchPosts loads count pages from first on. Pages from 1 replace the list; later ones append.
func (s *Shell) gbFetchPosts(key string, gen int, sel gbSelection, first, count int) {
	g := &s.gameBanana
	g.postsLoading = true
	sort := g.commentSort
	go func() {
		var (
			loaded []gbPosts
			err    error
		)
		for page := first; page < first+count && err == nil; page++ {
			var posts *gamebanana.Posts
			posts, err = gbFetchRetrying(s.ctx, func(ctx context.Context) (*gamebanana.Posts, error) {
				return s.deps.GameBanana.GetModPosts(ctx, gamebanana.ModPostsInput{
					ModID: sel.id, ModelName: sel.model, Page: page, PerPage: gbCommentsPerPage, Sort: sort,
				})
			})
			if err == nil {
				result := gbPosts{Metadata: posts.Metadata, Records: make([]gbPost, 0, len(posts.Records))}
				for _, post := range posts.Records {
					body := gbHTMLToText(post.Text)
					if body == "" {
						body = post.Text
					}
					result.Records = append(result.Records, gbPost{Post: post, body: body})
				}
				loaded = append(loaded, result)
			}
		}
		if err != nil && !infra.IsCancellationError(err) {
			err = infra.ReportError(s.deps.Log, err, "GameBanana", infra.Diagnostic{
				Severity: infra.DiagnosticWarn, Operation: "mod-posts",
				Fields: map[string]any{"itemId": sel.id, "model": sel.model, "page": first},
			})
		}
		fairy.Go(func() {
			if s.ctx.Err() != nil || g.postsKey != key || g.postsGen != gen {
				return
			}
			g.postsLoading = false
			switch {
			case err != nil:
				if len(g.posts) == 0 {
					g.postsErr = err
				}
			case first == 1:
				g.posts, g.postsErr = loaded, nil
			case len(g.posts) == first-1:
				g.posts = append(g.posts, loaded...)
			}
		})
	}()
}

// gbRefresh loads every GameBanana query again in the background: after the session changed, on a retry, and
// when the window comes back to the front, as React Query refetched on focus.
func (s *Shell) gbRefresh() {
	g := &s.gameBanana
	g.generation++
	s.gbRetryFailedImages()
}

func (s *App) gbFetchModOverview(ctx context.Context, sel gbSelection) (*gbModOverview, error) {
	overview, err := s.deps.GameBanana.GetModOverview(ctx, gamebanana.ModOverviewInput{
		ItemID: sel.id, ModelName: sel.model,
	})
	if err != nil {
		return nil, err
	}
	return &gbModOverview{ModOverview: overview, markdown: gbHTMLToMarkdown(overview.Profile.Text)}, nil
}

// gbRefetchMod loads the open mod again and waits for it. It runs off the UI thread.
func (s *App) gbRefetchMod(ctx context.Context, sel gbSelection) error {
	data, err := s.gbFetchModOverview(ctx, sel)
	fairy.Go(func() {
		if main := s.main; main != nil && err == nil {
			g := &main.gameBanana
			if g.mod != nil && *g.mod == sel {
				q := &g.modView
				q.key, q.gen, q.loading = gbQueryKey{resource: sel.key()}, g.generation, false
				q.seq++
				q.store(q.key, data)
			}
		}
	})
	return err
}

func gbHasGame(games []gamebanana.GameRegistration, key string) bool {
	return gbGameID(games, key) != 0
}

func gbGameID(games []gamebanana.GameRegistration, key string) int {
	for _, game := range games {
		if game.Key == key {
			return game.ID
		}
	}
	return 0
}

// gameBananaKeyForModGame returns the GameBanana game of the importer the mod screen's game uses.
func (s *Shell) gameBananaKeyForModGame(games []gamebanana.GameRegistration) string {
	config := s.gameConfig()
	if config == nil || config.Importer == nil {
		return ""
	}
	for _, game := range games {
		if game.Importer == *config.Importer {
			return game.Key
		}
	}
	return ""
}

func (s *Shell) gbSetModSearch(text string) {
	g := &s.gameBanana
	g.modSearch = text
	g.modSearchSeq++
	if strings.TrimSpace(text) == "" {
		s.gbApplyModSearch()
		return
	}
	seq := g.modSearchSeq
	time.AfterFunc(gbSearchDebounce, func() {
		fairy.Go(func() {
			if s.ctx.Err() == nil && s.gameBanana.modSearchSeq == seq {
				s.gbApplyModSearch()
			}
		})
	})
}

func (s *Shell) gbSubmitModSearch() {
	s.gameBanana.modSearchSeq++
	s.gameBanana.categoryMods.retryFailed()
	s.gbApplyModSearch()
}

func (s *Shell) gbApplyModSearch() {
	g := &s.gameBanana
	query := strings.TrimSpace(g.modSearch)
	if g.modSearchApplied == query {
		return
	}
	g.modSearchApplied = query
	g.modsPage = 1
	delete(g.pageEdits, "category")
}

func (s *Shell) gbSetHomeSearch(text string) {
	g := &s.gameBanana
	g.homeSearch = text
	g.homeSearchSeq++
	g.homeSearchHint = false
	if strings.TrimSpace(text) == "" {
		s.gbApplyHomeSearch()
		return
	}
	seq := g.homeSearchSeq
	time.AfterFunc(gbSearchDebounce, func() {
		fairy.Go(func() {
			if s.ctx.Err() == nil && s.gameBanana.homeSearchSeq == seq {
				s.gbApplyHomeSearch()
			}
		})
	})
}

func (s *Shell) gbSubmitHomeSearch() {
	s.gameBanana.homeSearchSeq++
	s.gbApplyHomeSearch()
}

func (s *Shell) gbApplyHomeSearch() {
	g := &s.gameBanana
	query := strings.TrimSpace(g.homeSearch)
	if query == "" {
		g.homeSearchHint = false
		if g.homeSearchApplied != "" {
			g.homeSearchApplied = ""
			g.homeSearchPage = 1
			delete(g.pageEdits, "home-search")
		}
		return
	}
	if len([]rune(query)) < gamebanana.MinSearchQueryLength {
		g.homeSearchHint = true
		if g.homeSearchApplied != "" {
			g.homeSearchApplied = ""
			g.homeSearchPage = 1
			delete(g.pageEdits, "home-search")
		}
		return
	}
	g.homeSearchHint = false
	g.homeSearchResults.retryFailed()
	if g.homeSearchApplied == query {
		return
	}
	g.homeSearchApplied = query
	g.homeSearchPage = 1
	delete(g.pageEdits, "home-search")
}

func (s *Shell) gbSelectGame(key string) {
	g := &s.gameBanana
	g.game = key
	g.categoryID, g.breadcrumbs, g.categorySearch, g.mod = 0, nil, "", nil
	g.subfeedPage, g.modsPage = 1, 1
	g.modSearch, g.modSearchApplied = "", ""
	g.modSearchSeq++
	g.homeSearch, g.homeSearchApplied, g.homeSearchHint, g.homeSearchPage = "", "", false, 1
	g.homeSearchSeq++
	clear(g.pageEdits)
}

func (s *Shell) gbSelectCategory(id int, name string) {
	g := &s.gameBanana
	if g.categoryID == 0 {
		g.breadcrumbs = []gbCrumb{{id, name}}
	} else {
		g.breadcrumbs = append(g.breadcrumbs, gbCrumb{id, name})
	}
	g.categoryID, g.categorySearch, g.mod, g.modsPage = id, "", nil, 1
	g.modSearch, g.modSearchApplied = "", ""
	g.modSearchSeq++
	delete(g.pageEdits, "category")
}

func (s *Shell) gbSelectBreadcrumb(index int) {
	g := &s.gameBanana
	if index < 0 || index >= len(g.breadcrumbs) {
		return
	}
	g.breadcrumbs = g.breadcrumbs[:index+1]
	g.categoryID = g.breadcrumbs[index].id
	g.categorySearch, g.mod, g.modsPage = "", nil, 1
	g.modSearch, g.modSearchApplied = "", ""
	g.modSearchSeq++
	delete(g.pageEdits, "category")
}

func (s *Shell) gbResetToGameHome() {
	g := &s.gameBanana
	g.categoryID, g.breadcrumbs, g.categorySearch, g.mod = 0, nil, "", nil
	g.subfeedPage, g.modsPage = 1, 1
	g.modSearch, g.modSearchApplied = "", ""
	g.modSearchSeq++
	g.homeSearch, g.homeSearchApplied, g.homeSearchHint, g.homeSearchPage = "", "", false, 1
	g.homeSearchSeq++
	clear(g.pageEdits)
}

func (s *Shell) gbSelectMod(id int, model string) {
	if model == "" {
		model = "Mod"
	}
	g := &s.gameBanana
	sel := gbSelection{id: id, model: model}
	// Each mod opens with popular comments, as React mounted its detail panel anew per mod.
	if g.mod == nil || *g.mod != sel {
		g.commentSort = "popular"
	}
	g.mod = &sel
	g.lightbox = -1
}

var gbModPathPattern = regexp.MustCompile(`(?i)^/mods/(\d+)/?$`)

// parseGameBananaModURL accepts an http(s) gamebanana.com mod page without credentials.
func parseGameBananaModURL(value string) (int, bool) {
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return 0, false
	}
	host := strings.ToLower(u.Hostname())
	if host != "gamebanana.com" && host != "www.gamebanana.com" {
		return 0, false
	}
	match := gbModPathPattern.FindStringSubmatch(u.Path)
	if match == nil {
		return 0, false
	}
	id, err := strconv.Atoi(match[1])
	return id, err == nil && id > 0
}

func (s *Shell) gbOpenModURL() {
	g := &s.gameBanana
	id, ok := parseGameBananaModURL(g.modURL)
	if !ok {
		g.modURLError = T("page.gamebanana.open_mod_url.invalid")
		return
	}
	s.gbSelectMod(id, "Mod")
	g.modURL, g.modURLError = "", ""
}

// gbAuthErrorCode maps an error onto the GameBanana sign-in codes the screen distinguishes.
func gbAuthErrorCode(err error) string {
	for _, code := range []error{
		gamebanana.ErrAuthRequired, gamebanana.ErrLoginInitFailed, gamebanana.ErrAuthCheckFailed,
		gamebanana.ErrLoginCancelled, gamebanana.ErrAutoLoginUnsupported, gamebanana.ErrServerUnreachable,
	} {
		if errors.Is(err, code) || (err != nil && strings.TrimSpace(err.Error()) == code.Error()) {
			return code.Error()
		}
	}
	return gamebanana.ErrAuthFailed.Error()
}

// gbAuthCopy returns the toast title and description keys for a sign-in failure code.
func gbAuthCopy(code string) (string, string) {
	const prefix = "page.gamebanana.auth."
	switch code {
	case gamebanana.ErrLoginInitFailed.Error():
		return prefix + "init_failed_title", prefix + "init_failed_description"
	case gamebanana.ErrAuthCheckFailed.Error():
		return prefix + "check_failed_title", prefix + "check_failed_description"
	case gamebanana.ErrAutoLoginUnsupported.Error():
		return prefix + "unsupported_title", prefix + "unsupported_description"
	case gamebanana.ErrServerUnreachable.Error():
		return prefix + "unreachable_title", prefix + "unreachable_description"
	}
	return prefix + "required_title", prefix + "required_description"
}

func (s *App) gbAuthFailureToast(err error) {
	code := gbAuthErrorCode(err)
	// The user closed the login window or a logout won the race; neither is a failure.
	if code == gamebanana.ErrLoginCancelled.Error() {
		return
	}
	title, description := gbAuthCopy(code)
	fairy.Go(func() { s.toast(nil, kit.ToastError, T(title), T(description)) })
}

func (s *App) refreshGameBanana() {
	if main := s.main; main != nil {
		main.gbRefresh()
	}
}

// gbSignIn opens the login window and waits for it. Every action that needs an account signs in through
// it, so the failure toast and the refresh after a new session stay identical. It runs off the UI thread.
func (s *App) gbSignIn(ctx context.Context) bool {
	if err := s.deps.GameBanana.EnsureSession(ctx); err != nil {
		s.gbAuthFailureToast(err)
		return false
	}
	fairy.Go(s.refreshGameBanana)
	return true
}

func (s *App) gbSignInFromToolbar() {
	g := &s.gameBananaOperations
	if g.signingIn || g.loggingOut || g.manualSaving {
		return
	}
	g.signingIn = true
	go func() {
		s.gbSignIn(s.ctx)
		fairy.Go(func() { g.signingIn = false })
	}()
}

func (s *App) gbLogout() {
	g := &s.gameBananaOperations
	if g.loggingOut {
		return
	}
	g.loggingOut = true
	go func() {
		err := s.deps.GameBanana.Logout(s.ctx)
		if err != nil {
			s.gbAuthFailureToast(err)
		}
		fairy.Go(func() {
			g.loggingOut = false
			s.refreshGameBanana()
		})
	}()
}

var gbManualRMCCodes = []string{
	"GAMEBANANA_INVALID_RMC", "GAMEBANANA_SERVER_UNREACHABLE", "GAMEBANANA_MANUAL_RMC_SAVE_FAILED",
	"GAMEBANANA_AUTH_CHECK_FAILED", "GAMEBANANA_LOGIN_INIT_FAILED",
}

func gbManualRMCMessage(code string) string {
	for _, known := range gbManualRMCCodes {
		if code == known {
			return T("page.gamebanana.auth.manual_rmc." + code)
		}
	}
	return T("page.gamebanana.auth.manual_rmc.GAMEBANANA_MANUAL_RMC_SAVE_FAILED")
}

func (s *Shell) gbSaveManualRMC() {
	g := &s.gameBanana
	if g.manualSaving || g.signingIn || g.loggingOut {
		return
	}
	value := strings.TrimSpace(g.manualValue)
	if value == "" {
		g.manualError = T("page.gamebanana.auth.manual_rmc.empty")
		return
	}
	g.manualSaving, g.manualError = true, ""
	a := s.App
	go func() {
		result, err := a.deps.GameBanana.SetManualRMCToken(a.ctx, value)
		if err != nil {
			err = infra.ReportError(s.deps.Log, err, "GameBanana", infra.Diagnostic{Operation: "manual-rmc"})
		}
		fairy.Go(func() {
			g.manualSaving = false
			var failure string
			switch {
			case err != nil:
				failure = gbManualRMCMessage(strings.TrimSpace(err.Error()))
			case !result.OK:
				failure = gbManualRMCMessage(result.ErrorCode)
			default:
				g.manualOpen, g.manualValue = false, ""
				a.refreshGameBanana()
			}
			if a.main == s {
				g.manualError = failure
			} else if failure != "" {
				a.toast(nil, kit.ToastError, failure, "")
			}
		})
	}()
}

// gbToggleLike signs in first when the mod does not offer the like yet, as the React panel did.
func (s *App) gbToggleLike(sel gbSelection, canToggle, signedIn bool) {
	g := &s.gameBananaOperations
	key := sel.key()
	if g.likePending[key] || (!canToggle && signedIn) {
		return
	}
	if g.likePending == nil {
		g.likePending = map[string]bool{}
	}
	g.likePending[key] = true
	go func() {
		ctx := s.ctx
		defer fairy.Go(func() { delete(g.likePending, key) })
		if !canToggle {
			if !s.gbSignIn(ctx) {
				return
			}
			_ = s.gbRefetchMod(ctx, sel)
		}
		result, err := s.deps.GameBanana.ToggleModLike(ctx, gamebanana.ModOverviewInput{
			ItemID: sel.id, ModelName: sel.model,
		})
		if err != nil {
			err = infra.ReportError(s.deps.Log, err, "GameBanana", infra.Diagnostic{
				Operation: "toggle-like", Fields: map[string]any{"itemId": sel.id, "model": sel.model},
			})
			fairy.Go(func() { s.toast(nil, kit.ToastError, T("page.gamebanana.like_failed"), err.Error()) })
			return
		}
		fairy.Go(func() {
			if main := s.main; main != nil && main.gameBanana.mod != nil && *main.gameBanana.mod == sel {
				main.gameBanana.likeOverride = &gbLikeOverride{key: key, liked: result.Liked}
			}
		})
		if s.gbRefetchMod(ctx, sel) == nil {
			fairy.Go(func() {
				if main := s.main; main != nil {
					if override := main.gameBanana.likeOverride; override != nil && override.key == key {
						main.gameBanana.likeOverride = nil
					}
				}
			})
		}
	}()
}

// gbDownload starts a file download, signing in and trying once more when the file needs an account.
func (s *App) gbDownload(itemID, fileID int) {
	g := &s.gameBananaOperations
	if g.pendingFile != 0 {
		return
	}
	g.pendingFile = fileID
	s.background(func(ctx context.Context) {
		props := mod.GameBananaDownloadProps{ItemID: itemID, FileID: fileID, ModelName: "Mod"}
		_, err := s.deps.Mod.DownloadGameBananaFile(ctx, props)
		if err != nil && gbAuthErrorCode(err) == gamebanana.ErrAuthRequired.Error() {
			err = nil
			if s.gbSignIn(ctx) {
				_, err = s.deps.Mod.DownloadGameBananaFile(ctx, props)
			}
		}
		if err != nil && !infra.IsCancellationError(err) {
			err = infra.ReportError(s.deps.Log, err, "GameBanana", infra.Diagnostic{
				Operation: "download", Fields: map[string]any{"itemId": itemID, "fileId": fileID},
			})
			fairy.Go(func() { s.toast(nil, kit.ToastError, T("page.gamebanana.download_failed"), err.Error()) })
		}
		fairy.Go(func() { g.pendingFile = 0 })
	})
}

func (s *Shell) gbOpenExternal(link string) {
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "mailto") {
		return
	}
	go func() {
		if err := s.deps.Platform.OpenExternal(link); err != nil {
			_ = infra.ReportError(s.deps.Log, err, "GameBanana", infra.Diagnostic{
				Operation: "open-external", Fields: map[string]any{"url": infra.SanitizeLogURL(link)},
			})
		}
	}()
}

func gbImageKey(src string) string {
	return "gamebanana:" + src
}

// gbImage returns a remote picture decoded for a w×h box drawn with fit, or nil while it loads or when it failed.
// The image cache keeps a failure until gbRetryFailedImages forgets it.
func (s *Shell) gbImage(src string, w, h float32, fit fairy.Fit) *fairy.Image {
	u, err := url.Parse(src)
	if src == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil
	}
	key := gbImageKey(src)
	img := fairy.Images.Sized(key, w, h, fit, func() ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), gbImageFetchTimeout)
		defer cancel()
		body, err := s.deps.ImageCache.Get(
			ctx,
			src,
			httpcache.Request{MaxBytes: gbImageMaxBytes, Validate: gbImageCheck},
		)
		if err == nil {
			return body, nil
		}
		if _, checked := errors.AsType[*gbImageError](err); checked {
			return nil, err
		}
		if responseErr, ok := errors.AsType[*httpcache.ResponseError](err); ok {
			return nil, &gbImageError{stage: responseErr.Stage, status: responseErr.Status, err: err}
		}
		return nil, &gbImageError{stage: "fetch", err: err}
	})
	// Sized returns the size of src that loaded last while this size fails, so a failure can sit behind an image.
	s.gbNoteImageFailure(key, src, u.Host, w, h, fit)
	return img
}

// gbImageError is a GameBanana image load that failed before decoding, at stage fetch, read, size, response or
// content.
type gbImageError struct {
	stage  string
	status int
	err    error
}

func (e *gbImageError) Error() string { return e.err.Error() }

func (e *gbImageError) Unwrap() error { return e.err }

// gbImageCheck accepts an image response. The cache returns error statuses as responses, and a proxy or filter can
// answer with a page instead of the image; both fail here with the status and content type rather than later as
// an undecodable image, and neither is cached.
func gbImageCheck(status int, header http.Header, body []byte) error {
	fail := func(stage string, err error, fields map[string]any) error {
		fields["status"], fields["contentType"] = status, header.Get("Content-Type")
		return infra.AnnotateError(&gbImageError{stage: stage, status: status, err: err}, infra.Diagnostic{
			Operation: "image-fetch", Stage: stage, Fields: fields,
		})
	}
	if status < 200 || status >= 300 {
		return fail("response", fmt.Errorf("image response: HTTP %d", status), map[string]any{})
	}
	if sniffed, page := sniffPage(body); page {
		return fail("content", errors.New("image response is not an image"),
			map[string]any{"sniffedType": sniffed, "bytes": len(body)})
	}
	return nil
}

// maxGBImageFailures bounds the failed image keys kept; past it the set starts over, and gbRetryFailedImages retries
// only the keys recorded since.
const maxGBImageFailures = 1024

// gbImageRetryInterval is the least time between retries of failed images, as every focus of the window asks for one.
const gbImageRetryInterval = 30 * time.Second

// gbImageFailures holds the images loaded through gbImage that failed since the last retry.
type gbImageFailures struct {
	keys map[string]struct{}
	// logged holds the host and failure class of each failure logged on its own.
	logged map[string]struct{}
	// count is the number of failures in batch, which logs those not logged on their own at the next retry.
	count int
	batch *infra.DiagnosticBatch
	// retried is when gbRetryFailedImages last forgot failures.
	retried time.Time
}

// gbImageFailureClass groups failures that have one cause: the stage and status that rejected a response, a fetch
// error, or a decode error.
func gbImageFailureClass(err error) string {
	if imageErr, ok := errors.AsType[*gbImageError](err); ok {
		return imageErr.stage + ":" + strconv.Itoa(imageErr.status)
	}
	return "decode"
}

// gbNoteImageFailure records a failed load of the image at key for gbRetryFailedImages to retry. The first failure
// of each class on each host is logged at once; one blocked host fails every picture on a page, so the rest are
// logged together at the retry.
func (s *Shell) gbNoteImageFailure(key, src, host string, w, h float32, fit fairy.Fit) {
	f := &s.gbImageFailures
	if _, seen := f.keys[key]; seen {
		return
	}
	err := fairy.Images.SizedErr(key, w, h, fit)
	if err == nil || infra.IsCancellationError(err) {
		return
	}

	if f.keys == nil || len(f.keys) >= maxGBImageFailures {
		f.keys = map[string]struct{}{}
	}
	f.keys[key] = struct{}{}
	fields := func() map[string]any {
		return map[string]any{
			"url": infra.SanitizeLogURL(src), "host": host, "width": w, "height": h,
			"deviceGeneration": fairy.DeviceGeneration(),
		}
	}
	class := host + "|" + gbImageFailureClass(err)
	if _, logged := f.logged[class]; !logged {
		if f.logged == nil {
			f.logged = map[string]struct{}{}
		}
		f.logged[class] = struct{}{}
		_ = infra.ReportError(s.deps.Log, err, "GameBanana.image", infra.Diagnostic{
			Severity: infra.DiagnosticWarn, Operation: "image", Fields: fields(),
		})
		return
	}
	if f.batch == nil {
		f.batch = &infra.DiagnosticBatch{}
	}
	f.batch.Add(infra.AnnotateError(err, infra.Diagnostic{Operation: "image", Fields: fields()}))
	f.count++
}

// gbRetryFailedImages forgets the cached failures of images loaded through gbImage so the next build loads them
// again, at most once per gbImageRetryInterval. It logs the failures that were not logged on their own.
func (s *Shell) gbRetryFailedImages() {
	f := &s.gbImageFailures
	if len(f.keys) == 0 || time.Since(f.retried) < gbImageRetryInterval {
		return
	}

	for key := range f.keys {
		fairy.Images.Forget(key)
	}
	if f.count > 0 {
		f.batch.Report(s.deps.Log, "GameBanana.image", "image")
	}
	*f = gbImageFailures{retried: time.Now()}
}

// gbErrorPresentation explains a load failure as the React screens did.
func gbErrorPresentation(err error) (string, string) {
	if err == nil {
		return T("page.gamebanana.error_description_unknown"), ""
	}
	message := strings.TrimSpace(err.Error())
	switch {
	case message == "":
		return T("page.gamebanana.error_description_unknown"), ""
	case errors.Is(err, gamebanana.ErrSearchTooBroad):
		return T("page.gamebanana.error_description_search_too_broad"), ""
	case message == gamebanana.ErrAuthRequired.Error() || message == gamebanana.ErrAuthFailed.Error():
		return T("page.gamebanana.error_description_auth"), ""
	case strings.HasPrefix(message, "GAMEBANANA_HTTP_ERROR:"):
		parts := strings.SplitN(message, ":", 3)
		status, statusText := parts[1], ""
		if len(parts) > 2 && parts[2] != "" {
			statusText = " " + parts[2]
		}
		return T("page.gamebanana.error_description_http", "status", status, "statusText", statusText), ""
	case strings.HasPrefix(message, "GAMEBANANA_SCHEMA_ERROR:"):
		parts := strings.SplitN(message, ":", 3)
		schema, details := strings.ReplaceAll(parts[1], "_", " "), ""
		if len(parts) > 2 {
			details = strings.TrimSpace(parts[2])
		}
		return T("page.gamebanana.error_description_schema", "context", schema), details
	}
	return T("page.gamebanana.error_description_unknown"), message
}
