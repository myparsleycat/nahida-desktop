package gamebanana

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
)

const (
	cookieSettingKey    = "gamebanana_auth_cookies"
	gameBananaUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/138.0.0.0 Safari/537.36"
)

var submissionModelPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

// GameRegistration links a GameBanana game to its mod importer.
type GameRegistration struct {
	Key      string `json:"key"`
	ID       int    `json:"id"`
	Importer string `json:"importer"`
}

var games = []GameRegistration{
	{Key: "gi", ID: 8552, Importer: "GIMI"},
	{Key: "sr", ID: 18366, Importer: "SRMI"},
	{Key: "hi", ID: 10349, Importer: "HIMI"},
	{Key: "zz", ID: 19567, Importer: "ZZMI"},
	{Key: "ww", ID: 20357, Importer: "WWMI"},
	{Key: "ef", ID: 21842, Importer: "EFMI"},
	{Key: "nte", ID: 23012, Importer: "NTE"},
}

type Crypto interface {
	EncryptString(string) (string, error)
	DecryptString(string) (string, error)
}

type Options struct {
	HTTP              *infra.Client
	Log               *infra.Log
	Crypto            Crypto
	BaseURL           string
	SiteURL           string
	OpenLogin         OpenLoginFunc
	ClearLoginCookies ClearLoginCookiesFunc
}

type ManualRMCSaveResult struct {
	OK        bool   `json:"ok"`
	ErrorCode string `json:"errorCode,omitempty"`
}

type GameSubfeedInput struct {
	GameID int    `json:"gameId"`
	Sort   string `json:"sort,omitempty"`
	Page   int    `json:"page,omitempty"`
}

type ModIndexInput struct {
	CategoryID int    `json:"categoryId"`
	PerPage    int    `json:"perPage,omitempty"`
	Page       int    `json:"page,omitempty"`
	Sort       string `json:"sort,omitempty"`
}

type ModCategoryOverviewInput struct {
	CategoryID int    `json:"categoryId"`
	PerPage    int    `json:"perPage,omitempty"`
	Page       int    `json:"page,omitempty"`
	Sort       string `json:"sort,omitempty"`
	ShowEmpty  *bool  `json:"showEmpty,omitempty"`
	ModSort    string `json:"modSort,omitempty"`
}

type ModOverviewInput struct {
	ItemID    int    `json:"itemId"`
	ModelName string `json:"modelName,omitempty"`
}

type ModPostsInput struct {
	ModID     int    `json:"modId"`
	ModelName string `json:"modelName,omitempty"`
	Page      int    `json:"page,omitempty"`
	PerPage   int    `json:"perPage,omitempty"`
	Sort      string `json:"sort,omitempty"`
}

type ToggleLikeResult struct {
	Liked bool `json:"liked"`
}

type GameBanana struct {
	cookieMu       sync.Mutex
	cookieRevision uint64
	cookieLoaded   bool
	mu             sync.Mutex
	http           *infra.Client
	log            *infra.Log
	crypto         Crypto
	client         *db.Client
	baseURL        string
	siteURL        string
	sessionCookie  string
	lastProfileID  int
	lastModelName  string
	lastModProfile *ModProfile

	loginMu           sync.Mutex
	login             *loginCall
	loggingOut        bool
	shuttingDown      bool
	openLogin         OpenLoginFunc
	clearLoginCookies ClearLoginCookiesFunc
}

func New() *GameBanana {
	return NewWithOptions(Options{})
}

func NewWithOptions(opts Options) *GameBanana {
	baseURL := strings.TrimRight(opts.BaseURL, "/")
	if baseURL == "" {
		baseURL = "https://gamebanana.com/apiv13"
	}
	siteURL := strings.TrimRight(opts.SiteURL, "/")
	if siteURL == "" {
		siteURL = "https://gamebanana.com"
	}
	return &GameBanana{
		http:              opts.HTTP,
		log:               opts.Log,
		crypto:            opts.Crypto,
		baseURL:           baseURL,
		siteURL:           siteURL,
		openLogin:         opts.OpenLogin,
		clearLoginCookies: opts.ClearLoginCookies,
	}
}

func (g *GameBanana) UseClient(client *db.Client) {
	g.mu.Lock()
	g.client = client
	g.mu.Unlock()
}

func (g *GameBanana) GetGames() map[string]int {
	out := make(map[string]int, len(games))
	for _, game := range games {
		out[game.Key] = game.ID
	}
	return out
}

// GetGameRegistry returns the game and importer mapping used by downloads.
func (g *GameBanana) GetGameRegistry() []GameRegistration {
	return append([]GameRegistration(nil), games...)
}

// EnsureSession is the explicit sign-in entry point. It validates the stored
// session and opens the GameBanana login window when it is missing or rejected.
// Data requests never call it: browsing and downloads work without a session.
func (g *GameBanana) EnsureSession(ctx context.Context) error {
	_, err := g.openAuthenticatedSession(ctx)
	return err
}

func (g *GameBanana) SetManualRMCToken(ctx context.Context, input string) (ManualRMCSaveResult, error) {
	cookie, normalized := normalizedRMCCookie(input)
	if !normalized {
		return ManualRMCSaveResult{ErrorCode: "GAMEBANANA_INVALID_RMC"}, nil
	}
	g.loginMu.Lock()
	if g.loggingOut || g.shuttingDown {
		g.loginMu.Unlock()
		return ManualRMCSaveResult{ErrorCode: "GAMEBANANA_MANUAL_RMC_SAVE_FAILED"}, nil
	}
	_, revision, err := g.cookieSnapshot(ctx)
	g.loginMu.Unlock()
	if err != nil {
		g.reportRecovery(err, "load-manual-cookie")
		return ManualRMCSaveResult{ErrorCode: "GAMEBANANA_MANUAL_RMC_SAVE_FAILED"}, nil
	}
	valid, merged, err := g.validateRMCCookie(ctx, cookie)
	if err != nil {
		g.reportRecovery(err, "validate-manual-cookie")
		code := "GAMEBANANA_MANUAL_RMC_SAVE_FAILED"
		if errors.Is(err, ErrAuthCheckFailed) {
			code = errCodeAuthCheckFailed
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(classifyLoginError(err), ErrServerUnreachable) {
			code = errCodeServerUnreachable
		}
		return ManualRMCSaveResult{ErrorCode: code}, nil
	}
	if !valid {
		return ManualRMCSaveResult{ErrorCode: "GAMEBANANA_INVALID_RMC"}, nil
	}
	if merged == "" {
		merged = cookie
	}
	if !g.persistManualCookie(ctx, revision, merged) {
		return ManualRMCSaveResult{ErrorCode: "GAMEBANANA_MANUAL_RMC_SAVE_FAILED"}, nil
	}
	return ManualRMCSaveResult{OK: true}, nil
}

func (g *GameBanana) Logout(ctx context.Context) error {
	g.loginMu.Lock()
	if g.loggingOut {
		g.loginMu.Unlock()
		return ErrLoginCancelled
	}
	g.loggingOut = true
	if g.login != nil {
		g.login.cancel()
		g.login = nil
	}
	g.loginMu.Unlock()
	defer func() {
		g.loginMu.Lock()
		g.loggingOut = false
		g.loginMu.Unlock()
	}()
	cookie, err := g.takeCookie(ctx)
	if err != nil {
		return infra.ReportError(
			g.log,
			err,
			"GameBananaService.logout",
			infra.Diagnostic{Severity: infra.DiagnosticWarn, Operation: "logout", Stage: "invalidate-cookie"},
		)
	}
	var clearErr error
	if g.clearLoginCookies != nil {
		clearErr = g.clearLoginCookies(ctx)
		clearErr = infra.ReportError(
			g.log,
			clearErr,
			"GameBananaService.logout",
			infra.Diagnostic{Severity: infra.DiagnosticWarn, Operation: "logout", Stage: "webview-logout"},
		)
	}
	if cookie != "" {
		_ = infra.ReportError(
			g.log,
			g.logoutWebSession(ctx, cookie),
			"GameBananaService.logout",
			infra.Diagnostic{Severity: infra.DiagnosticWarn, Operation: "logout", Stage: "backend-logout"},
		)
	}
	return clearErr
}

func (g *GameBanana) logoutWebSession(ctx context.Context, cookie string) error {
	_, err := g.request(ctx, http.MethodGet, g.siteURL+"/members/account/logout", nil, requestPolicy{
		Cookie:                  cookie,
		PersistResponseCookies:  false,
		ClearStoredCookieOnAuth: false,
		AuthFallback:            authFallbackNone,
	})
	return err
}

func (g *GameBanana) GetGameOverview(ctx context.Context, gameID int) (*GameOverview, error) {
	var profile *GameProfile
	var top *[]Submission
	var subfeed *Feed
	var profileErr, topErr, subfeedErr error
	var wait sync.WaitGroup
	wait.Add(3)
	go func() {
		defer wait.Done()
		profile, profileErr = getJSON[GameProfile](
			g, ctx,
			fmt.Sprintf("/Game/%d/ProfilePage", gameID),
			nil,
			gameReferer(gameID),
			gameProfileResponseSchema,
		)
	}()
	go func() {
		defer wait.Done()
		top, topErr = getJSON[[]Submission](
			g, ctx,
			fmt.Sprintf("/Game/%d/TopSubs", gameID),
			nil,
			gameReferer(gameID),
			gameTopSubsResponseSchema,
		)
	}()
	go func() {
		defer wait.Done()
		subfeed, subfeedErr = g.GetGameSubfeed(ctx, GameSubfeedInput{GameID: gameID})
	}()
	wait.Wait()
	if profileErr != nil {
		return nil, profileErr
	}
	if topErr != nil {
		return nil, topErr
	}
	if subfeedErr != nil {
		return nil, subfeedErr
	}
	return &GameOverview{Profile: *profile, TopSubs: *top, Subfeed: *subfeed}, nil
}

func (g *GameBanana) GetGameSubfeed(ctx context.Context, input GameSubfeedInput) (*Feed, error) {
	if input.Sort == "" {
		input.Sort = "default"
	}
	if input.Page < 1 {
		input.Page = 1
	}
	query := url.Values{"_sSort": []string{input.Sort}, "_nPage": []string{strconv.Itoa(input.Page)}}
	return getJSON[Feed](
		g, ctx,
		fmt.Sprintf("/Game/%d/Subfeed", input.GameID),
		query,
		gameReferer(input.GameID),
		gameSubfeedResponseSchema,
	)
}

func (g *GameBanana) GetModIndex(ctx context.Context, input ModIndexInput) (*Feed, error) {
	applyModIndexDefaults(&input)
	query := url.Values{
		"_nPerpage":                   []string{strconv.Itoa(input.PerPage)},
		"_aFilters[Generic_Category]": []string{strconv.Itoa(input.CategoryID)},
		"_nPage":                      []string{strconv.Itoa(input.Page)},
		"_sSort":                      []string{input.Sort},
	}
	return getJSON[Feed](
		g, ctx,
		"/Mod/Index",
		query,
		categoryReferer(input.CategoryID),
		modIndexResponseSchema,
	)
}

func (g *GameBanana) GetModCategoryOverview(
	ctx context.Context,
	input ModCategoryOverviewInput,
) (*CategoryOverview, error) {
	indexInput := ModIndexInput{
		CategoryID: input.CategoryID,
		PerPage:    input.PerPage,
		Page:       input.Page,
		Sort:       input.ModSort,
	}
	applyModIndexDefaults(&indexInput)
	if input.Sort == "" {
		input.Sort = "a_to_z"
	}
	showEmpty := true
	if input.ShowEmpty != nil {
		showEmpty = *input.ShowEmpty
	}
	query := url.Values{
		"_idCategoryRow": []string{strconv.Itoa(input.CategoryID)},
		"_sSort":         []string{input.Sort},
		"_bShowEmpty":    []string{strconv.FormatBool(showEmpty)},
	}
	var profile *CategoryProfile
	var index *Feed
	var categories *[]Category
	var profileErr, indexErr, categoriesErr error
	var wait sync.WaitGroup
	wait.Add(3)
	go func() {
		defer wait.Done()
		profile, profileErr = getJSON[CategoryProfile](
			g, ctx,
			fmt.Sprintf("/ModCategory/%d/ProfilePage", input.CategoryID),
			nil,
			categoryReferer(input.CategoryID),
			modCategoryProfileResponseSchema,
		)
	}()
	go func() {
		defer wait.Done()
		index, indexErr = g.GetModIndex(ctx, indexInput)
	}()
	go func() {
		defer wait.Done()
		categories, categoriesErr = getJSON[[]Category](
			g, ctx,
			"/Mod/Categories",
			query,
			categoryReferer(input.CategoryID),
			modCategoriesResponseSchema,
		)
	}()
	wait.Wait()
	if profileErr != nil {
		return nil, profileErr
	}
	if indexErr != nil {
		return nil, indexErr
	}
	if categoriesErr != nil {
		return nil, categoriesErr
	}
	return &CategoryOverview{Profile: *profile, Index: *index, Categories: *categories}, nil
}

func (g *GameBanana) GetModOverview(ctx context.Context, input ModOverviewInput) (*ModOverview, error) {
	model, err := normalizeModelName(input.ModelName)
	if err != nil {
		return nil, err
	}
	var profile *ModProfile
	var config *ModConfig
	var profileErr, configErr error
	var wait sync.WaitGroup
	wait.Add(2)
	go func() {
		defer wait.Done()
		profile, profileErr = g.fetchModProfile(ctx, input.ItemID, model)
	}()
	go func() {
		defer wait.Done()
		config, configErr = g.fetchModConfig(ctx, input.ItemID, model)
	}()
	wait.Wait()
	if profileErr != nil {
		return nil, profileErr
	}
	g.cacheModProfile(input.ItemID, model, profile)
	if configErr != nil {
		return nil, configErr
	}
	return &ModOverview{Profile: *profile, Config: *config}, nil
}

func (g *GameBanana) fetchModProfile(ctx context.Context, itemID int, model string) (*ModProfile, error) {
	return getJSON[ModProfile](
		g, ctx, fmt.Sprintf("/%s/%d/ProfilePage", model, itemID), nil,
		submissionReferer(model, itemID), modelResponseSchema(model, "profile", modProfileSchema),
	)
}

func (g *GameBanana) fetchModConfig(ctx context.Context, itemID int, model string) (*ModConfig, error) {
	return getJSON[ModConfig](
		g, ctx, fmt.Sprintf("/%s/%d/Config", model, itemID), nil,
		submissionReferer(model, itemID), modelResponseSchema(model, "config", modConfigSchema),
	)
}

func (g *GameBanana) cacheModProfile(itemID int, model string, profile *ModProfile) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lastProfileID = itemID
	g.lastModelName = model
	g.lastModProfile = profile.clone()
}

func (g *GameBanana) cachedModProfile(itemID int, model string) *ModProfile {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.lastProfileID != itemID || g.lastModelName != model || g.lastModProfile == nil {
		return nil
	}
	return g.lastModProfile.clone()
}

func (g *GameBanana) ToggleModLike(ctx context.Context, input ModOverviewInput) (result ToggleLikeResult, err error) {
	stage, cacheState, cleanupState := "profile-cache", "miss", "not-started"
	modelName := input.ModelName
	if modelName == "" {
		modelName = "Mod"
	}
	defer func() {
		if err == nil {
			return
		}
		err = infra.ReportError(g.log, err, "GameBanana", infra.Diagnostic{
			Operation: "toggle-mod-like", Stage: stage,
			Fields: map[string]any{
				"itemId": input.ItemID, "modelName": modelName,
				"cacheState": cacheState, "cleanupState": cleanupState,
			},
		})
	}()
	model, err := normalizeModelName(input.ModelName)
	if err != nil {
		return ToggleLikeResult{}, err
	}
	profile := g.cachedModProfile(input.ItemID, model)
	if profile != nil {
		cacheState = "hit"
	}
	if profile == nil {
		stage = "profile-fetch"
		overview, getErr := g.GetModOverview(ctx, ModOverviewInput{ItemID: input.ItemID, ModelName: model})
		if getErr != nil {
			return ToggleLikeResult{}, getErr
		}
		profile = &overview.Profile
	}
	var wasLiked bool
	if profile.AccessorHasLiked != nil {
		wasLiked = *profile.AccessorHasLiked
	} else {
		stage = "config-fetch"
		config, getErr := g.fetchModConfig(ctx, input.ItemID, model)
		if getErr != nil {
			return ToggleLikeResult{}, getErr
		}
		wasLiked = config.Access["Like_Trash"]
	}
	method := http.MethodPost
	if wasLiked {
		method = http.MethodDelete
	}
	stage = "like-mutation"
	_, err = g.request(
		ctx,
		method,
		g.baseURL+fmt.Sprintf("/%s/%d/Like", model, input.ItemID),
		http.Header{"Referer": []string{submissionReferer(model, input.ItemID)}},
		requestPolicy{
			PersistResponseCookies:  true,
			ClearStoredCookieOnAuth: true,
			AuthFallback:            authFallbackNone,
		},
	)
	if err != nil {
		return ToggleLikeResult{}, err
	}
	g.mu.Lock()
	g.lastModProfile = nil
	g.lastProfileID = 0
	g.lastModelName = ""
	g.mu.Unlock()
	cleanupState = "profile-cache-cleared"
	return ToggleLikeResult{Liked: !wasLiked}, nil
}

func (g *GameBanana) GetModPosts(ctx context.Context, input ModPostsInput) (*Posts, error) {
	model, err := normalizeModelName(input.ModelName)
	if err != nil {
		return nil, err
	}
	if input.Page < 1 {
		input.Page = 1
	}
	if input.PerPage < 1 {
		input.PerPage = 15
	}
	if input.Sort == "" {
		input.Sort = "popular"
	}
	query := url.Values{
		"_nPage":    []string{strconv.Itoa(input.Page)},
		"_nPerpage": []string{strconv.Itoa(input.PerPage)},
		"_sSort":    []string{input.Sort},
	}
	return getJSON[Posts](
		g, ctx,
		fmt.Sprintf("/%s/%d/Posts", model, input.ModID),
		query,
		submissionReferer(model, input.ModID),
		modelResponseSchema(model, "posts", modPostsSchema),
	)
}

func getJSON[T any](
	g *GameBanana,
	ctx context.Context,
	path string,
	query url.Values,
	referer string,
	schema responseSchema,
) (*T, error) {
	const method = http.MethodGet
	rawURL := g.baseURL + path
	if len(query) > 0 {
		rawURL += "?" + query.Encode()
	}
	header := make(http.Header)
	if referer != "" {
		header.Set("Referer", referer)
	}
	response, err := g.request(ctx, method, rawURL, header, requestPolicy{
		PersistResponseCookies:  true,
		ClearStoredCookieOnAuth: true,
		AuthFallback:            authFallbackAnonymous,
	})
	if err != nil {
		return nil, err
	}
	var value any
	if err := response.decodeJSON(&value); err != nil {
		return nil, infra.AnnotateError(err, infra.HTTPDiagnostic(method, rawURL, "decode", response.metadata))
	}
	if err := schema.validate(value); err != nil {
		return nil, infra.AnnotateError(err, infra.Diagnostic{
			Severity: infra.DiagnosticError, Operation: "request-json", Stage: "validate-response",
			Fields: map[string]any{"method": method, "endpoint": path},
		})
	}
	var result T
	if err := json.Unmarshal(response.body, &result); err != nil {
		return nil, infra.AnnotateError(fmt.Errorf("GAMEBANANA_SCHEMA_ERROR:decode:%w", err), infra.Diagnostic{
			Severity: infra.DiagnosticError, Operation: "request-json", Stage: "decode-response",
			Fields: map[string]any{"method": method, "endpoint": path},
		})
	}
	return &result, nil
}

func isLoginRequiredBody(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	var record map[string]any
	if err := json.Unmarshal(body, &record); err != nil {
		return false
	}
	return record["_sErrorCode"] == "LOGIN_REQUIRED"
}

type gameBananaHTTPError struct {
	Status int
}

func (e *gameBananaHTTPError) Error() string {
	return fmt.Sprintf("GAMEBANANA_HTTP_ERROR:%d:%s", e.Status, http.StatusText(e.Status))
}

// authFallback decides how a request reacts when GameBanana rejects it for
// authentication: retry once without the saved session, or report the
// requirement without opening the login window.
type authFallback int

const (
	authFallbackNone authFallback = iota
	authFallbackAnonymous
)

type requestPolicy struct {
	Cookie                  string
	PersistResponseCookies  bool
	ClearStoredCookieOnAuth bool
	AuthFallback            authFallback
}

type bufferedResponse struct {
	metadata *http.Response
	body     []byte
}

func (r *bufferedResponse) decodeJSON(target any) error {
	if len(r.body) == 0 {
		return io.EOF
	}
	return json.Unmarshal(r.body, target)
}

func (g *GameBanana) request(
	ctx context.Context,
	method, rawURL string,
	header http.Header,
	policy requestPolicy,
) (_ *bufferedResponse, err error) {
	diagnostic := infra.HTTPDiagnostic(method, rawURL, "request", nil)
	defer func() { err = infra.AnnotateError(err, diagnostic) }()
	if header == nil {
		header = make(http.Header)
	} else {
		header = header.Clone()
	}
	stored, revision, err := g.cookieSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	cookie := policy.Cookie
	if cookie == "" {
		cookie = stored
	}
	if cookie != "" {
		header.Set("Cookie", cookie)
	}
	header.Set("User-Agent", gameBananaUserAgent)
	response, err := g.http.Fetch(
		ctx,
		rawURL,
		infra.FetchOptions{Method: method, Header: header, DisableHTTPErrors: true},
	)
	if err != nil {
		return nil, err
	}
	diagnostic = infra.HTTPDiagnostic(method, rawURL, "response", response)
	if diagnostic.Fields == nil {
		diagnostic.Fields = make(map[string]any)
	}
	diagnostic.Fields["contentType"] = response.Header.Get("Content-Type")
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil {
		return nil, readErr
	}
	if response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500 {
		diagnostic.Fields["reason"] = "server-unavailable"
		return nil, &gameBananaHTTPError{Status: response.StatusCode}
	}
	if response.StatusCode == http.StatusUnauthorized || isLoginRequiredBody(body) {
		diagnostic.Fields["reason"] = "authentication-required"
		if policy.AuthFallback == authFallbackAnonymous && cookie != "" {
			return g.retryAnonymousRequest(ctx, method, rawURL, header, policy, revision)
		}
		// Only the session attached to this request may be dropped; an anonymous
		// caller has none, and clearing would discard a concurrent login.
		if policy.ClearStoredCookieOnAuth && cookie != "" {
			_, clearErr := g.updateCookie(ctx, revision, "")
			g.reportRecovery(clearErr, "remove-cookie")
		}
		return nil, ErrAuthRequired
	}
	if response.StatusCode == http.StatusForbidden {
		diagnostic.Fields["reason"] = "access-denied"
		return nil, ErrAuthCheckFailed
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, &gameBananaHTTPError{Status: response.StatusCode}
	}
	// API responses must be JSON before response cookies can mutate a session.
	if strings.HasPrefix(rawURL, g.baseURL+"/") && response.StatusCode != http.StatusNoContent && !json.Valid(body) {
		diagnostic.Fields["reason"] = "invalid-json-response"
		return nil, ErrAuthCheckFailed
	}
	if policy.PersistResponseCookies {
		if merged := mergeSetCookies(cookie, response.Header.Values("Set-Cookie")); merged != "" && merged != cookie {
			if _, saveErr := g.updateCookie(ctx, revision, merged); saveErr != nil {
				return nil, saveErr
			}
		}
	}
	return &bufferedResponse{metadata: response, body: body}, nil
}

// retryAnonymousRequest drops the rejected session and retries once without
// credentials. Authentication failures never open the login window implicitly;
// only an explicit renderer-driven login does that.
func (g *GameBanana) retryAnonymousRequest(
	ctx context.Context,
	method, rawURL string,
	header http.Header,
	policy requestPolicy,
	revision uint64,
) (*bufferedResponse, error) {
	policy.AuthFallback = authFallbackNone
	policy.Cookie = ""
	// There is no session left to update, and an anonymous response must not
	// overwrite the stored cookie.
	policy.PersistResponseCookies = false
	header = header.Clone()
	header.Del("Cookie")
	_, latest, err := g.cookieSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	// Another request, a status check, or a logout may have dropped the rejected
	// session first. The retry carries no credentials, so it can neither reopen
	// nor replace a session and stays valid for every caller.
	if latest == revision {
		if _, err := g.updateCookie(ctx, revision, ""); err != nil {
			return nil, err
		}
	}
	return g.request(ctx, method, rawURL, header, policy)
}

func (g *GameBanana) validateRMCCookie(ctx context.Context, cookie string) (bool, string, error) {
	valid, session, err := g.resolveMemberSession(ctx, cookie, requestPolicy{
		Cookie:                  cookie,
		PersistResponseCookies:  false,
		ClearStoredCookieOnAuth: false,
		AuthFallback:            authFallbackNone,
	})
	return valid, session.cookie, err
}

// memberSession is the validated identity of a stored or candidate session.
type memberSession struct {
	username string
	cookie   string
}

// resolveMemberSession checks a cookie against the member profile endpoint and
// reports the member identity plus any rotated cookie to persist.
func (g *GameBanana) resolveMemberSession(
	ctx context.Context,
	cookie string,
	policy requestPolicy,
) (bool, memberSession, error) {
	if policy.Cookie == "" {
		policy.Cookie = cookie
	}
	response, err := g.request(
		ctx,
		http.MethodGet,
		g.baseURL+"/Member/Navigator/Personal",
		http.Header{"Cookie": []string{cookie}},
		policy,
	)
	if err != nil {
		if errors.Is(err, ErrAuthFailed) || errors.Is(err, ErrAuthRequired) {
			return false, memberSession{}, nil
		}
		return false, memberSession{}, err
	}
	diagnostic := infra.HTTPDiagnostic(
		http.MethodGet,
		g.baseURL+"/Member/Navigator/Personal",
		"validate-cookie-response",
		response.metadata,
	)
	diagnostic.Fields["contentType"] = response.metadata.Header.Get("Content-Type")
	var value map[string]any
	if err := response.decodeJSON(&value); err != nil {
		diagnostic.Fields["reason"] = "invalid-profile-json"
		return false, memberSession{}, infra.AnnotateError(infra.WithCause(ErrAuthCheckFailed, err), diagnostic)
	}
	username, usernameOK := value["_sUsername"].(string)
	_, profileOK := value["_sProfileUrl"].(string)
	if !usernameOK || !profileOK {
		diagnostic.Stage = "validate-cookie-schema"
		diagnostic.Fields["reason"] = "missing-profile-fields"
		return false, memberSession{}, infra.AnnotateError(ErrAuthCheckFailed, diagnostic)
	}
	return true, memberSession{
		username: username,
		cookie:   mergeSetCookies(cookie, response.metadata.Header.Values("Set-Cookie")),
	}, nil
}

// SessionStatus reports the GameBanana member session stored on this device.
type SessionStatus struct {
	Authenticated bool   `json:"authenticated"`
	Username      string `json:"username,omitempty"`
}

// GetSessionStatus reports the stored session without opening the login window.
// A missing cookie is answered locally, and a rejected cookie is dropped so the
// renderer shows the signed-out state. A rotated cookie is persisted, exactly as
// the login flow does, so later requests keep using the accepted session.
func (g *GameBanana) GetSessionStatus(ctx context.Context) (SessionStatus, error) {
	cookie, revision, err := g.cookieSnapshot(ctx)
	if err != nil {
		return SessionStatus{}, err
	}
	if cookie == "" {
		return SessionStatus{}, nil
	}
	valid, session, err := g.resolveMemberSession(ctx, cookie, requestPolicy{
		Cookie:       cookie,
		AuthFallback: authFallbackNone,
	})
	if err != nil {
		return SessionStatus{}, err
	}
	if !valid {
		if _, err := g.updateCookie(ctx, revision, ""); err != nil {
			return SessionStatus{}, err
		}
		return SessionStatus{}, nil
	}
	if session.cookie != "" && session.cookie != cookie {
		if _, err := g.updateCookie(ctx, revision, session.cookie); err != nil {
			return SessionStatus{}, err
		}
	}
	return SessionStatus{Authenticated: true, Username: session.username}, nil
}

func (g *GameBanana) getCookie(ctx context.Context) (string, error) {
	cookie, _, err := g.cookieSnapshot(ctx)
	return cookie, err
}

func (g *GameBanana) loadCookieLocked(ctx context.Context) (string, error) {
	g.mu.Lock()
	if g.cookieLoaded {
		cookie := g.sessionCookie
		g.mu.Unlock()
		return cookie, nil
	}
	client := g.client
	crypto := g.crypto
	g.mu.Unlock()
	if client == nil || crypto == nil {
		return "", nil
	}
	value, err := client.Settings.GetValue(ctx, cookieSettingKey)
	if err != nil || value == nil || *value == "" {
		g.cookieLoaded = err == nil
		return "", err
	}
	decrypted, decryptErr := crypto.DecryptString(*value)
	if decryptErr != nil {
		g.reportRecovery(infra.WithCause(decryptErr, g.removeCookieLocked(ctx)), "restore-cookie")
		return "", nil
	}
	g.mu.Lock()
	g.sessionCookie = decrypted
	g.cookieLoaded = true
	g.mu.Unlock()
	return decrypted, nil
}

func normalizedRMCCookie(input string) (string, bool) {
	cookie, err := normalizeRMCCookie(input)
	return cookie, err == nil
}

func (g *GameBanana) reportRecovery(err error, stage string) {
	_ = infra.ReportError(
		g.log,
		err,
		"GameBanana",
		infra.Diagnostic{Severity: infra.DiagnosticWarn, Operation: "authentication", Stage: stage},
	)
}

func (g *GameBanana) saveCookie(ctx context.Context, cookie string) error {
	g.cookieMu.Lock()
	defer g.cookieMu.Unlock()
	return g.saveCookieLocked(ctx, cookie)
}

func (g *GameBanana) saveCookieLocked(ctx context.Context, cookie string) error {
	rmc := cookieValue(cookie, "rmc")
	if rmc == "" {
		return ErrInvalidRMC
	}
	g.mu.Lock()
	client := g.client
	crypto := g.crypto
	g.mu.Unlock()
	if client == nil {
		return errors.New("GameBanana cookie store is not configured")
	}
	stored := "rmc=" + rmc
	encrypted, err := crypto.EncryptString(stored)
	if err != nil {
		return err
	}
	if err := client.Settings.Upsert(ctx, cookieSettingKey, &encrypted); err != nil {
		return err
	}
	g.mu.Lock()
	g.sessionCookie = cookie
	g.cookieLoaded = true
	g.mu.Unlock()
	g.cookieRevision++
	return nil
}

func (g *GameBanana) removeCookieLocked(ctx context.Context) error {
	g.mu.Lock()
	g.sessionCookie = ""
	g.cookieLoaded = true
	client := g.client
	g.mu.Unlock()
	g.cookieRevision++
	if client == nil {
		return nil
	}
	return client.Settings.Upsert(ctx, cookieSettingKey, nil)
}

func normalizeRMCCookie(input string) (string, error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return "", ErrInvalidRMC
	}
	var token string
	found := false
	for _, segment := range strings.Split(trimmed, ";") {
		segment = strings.TrimSpace(segment)
		if strings.HasPrefix(segment, "rmc=") {
			token = strings.TrimSpace(strings.TrimPrefix(segment, "rmc="))
			found = true
			break
		}
	}
	if !found {
		token = strings.TrimSpace(strings.TrimPrefix(trimmed, "rmc="))
	}
	if token == "" || strings.ContainsAny(token, "\r\n") {
		return "", ErrInvalidRMC
	}
	return "rmc=" + token, nil
}

func cookieValue(cookie, name string) string {
	for _, segment := range strings.Split(cookie, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(segment), "=")
		if ok && key == name {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func mergeSetCookies(current string, headers []string) string {
	values := make(map[string]string)
	for _, segment := range strings.Split(current, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(segment), "=")
		if ok && key != "" {
			values[key] = strings.TrimSpace(value)
		}
	}
	for _, header := range headers {
		cookie := strings.SplitN(header, ";", 2)[0]
		key, value, ok := strings.Cut(strings.TrimSpace(cookie), "=")
		if ok && key != "" {
			values[key] = strings.TrimSpace(value)
		}
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+"="+values[key])
	}
	return strings.Join(parts, "; ")
}

func normalizeModelName(value string) (string, error) {
	if value == "" {
		value = "Mod"
	}
	if !submissionModelPattern.MatchString(value) {
		return "", errors.New("invalid GameBanana model name")
	}
	return value, nil
}

func applyModIndexDefaults(input *ModIndexInput) {
	if input.PerPage < 1 {
		input.PerPage = 15
	}
	if input.Page < 1 {
		input.Page = 1
	}
	if input.Sort == "" {
		input.Sort = "Generic_Newest"
	}
}

func gameReferer(gameID int) string { return fmt.Sprintf("https://gamebanana.com/games/%d", gameID) }

func categoryReferer(categoryID int) string {
	return fmt.Sprintf("https://gamebanana.com/mods/cats/%d", categoryID)
}

func submissionReferer(model string, itemID int) string {
	return fmt.Sprintf("https://gamebanana.com/%ss/%d", strings.ToLower(model), itemID)
}

func sanitizeLogMessage(msg string) string {
	if msg == "" {
		return msg
	}
	// Never log cookie values or raw Cookie / Set-Cookie headers.
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "rmc=") || strings.Contains(lower, "cookie:") || strings.Contains(lower, "set-cookie") {
		return "gamebanana request failed"
	}
	return msg
}
