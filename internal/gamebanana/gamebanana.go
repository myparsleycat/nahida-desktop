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
	"strconv"
	"strings"
	"sync"
	"time"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
)

const (
	cookieSettingKey      = "gamebanana_auth_cookies"
	gameBananaUserAgent   = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/138.0.0.0 Safari/537.36"
	MinSearchQueryLength  = 2
	maxCommaSearchPages   = 10
	SearchOrderBestMatch  = "best_match"
	SearchOrderPopularity = "popularity"
	SearchOrderDate       = "date"
)

var submissionModelPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

// Generic_Name uses LIKE patterns and splits on commas before interpreting escapes.
var modNamePattern = strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`, ",", "_")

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
	Name       string `json:"name,omitempty"`
}

type ModCategoryMetadataInput struct {
	CategoryID int    `json:"categoryId"`
	Sort       string `json:"sort,omitempty"`
	ShowEmpty  *bool  `json:"showEmpty,omitempty"`
}

type ModCategoryOverviewInput struct {
	CategoryID int    `json:"categoryId"`
	PerPage    int    `json:"perPage,omitempty"`
	Page       int    `json:"page,omitempty"`
	Sort       string `json:"sort,omitempty"`
	ShowEmpty  *bool  `json:"showEmpty,omitempty"`
	ModSort    string `json:"modSort,omitempty"`
	Name       string `json:"name,omitempty"`
}

type SearchModsInput struct {
	GameID int    `json:"gameId"`
	Query  string `json:"query"`
	Order  string `json:"order,omitempty"`
	Page   int    `json:"page,omitempty"`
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
	cookies := manualAuthCookies(input)
	pair := cookies.pair()
	if cookies.rmc == "" && pair == "" {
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
	var valid bool
	var merged string
	if cookies.rmc != "" {
		valid, merged, err = g.validateCookie(ctx, cookies.rmc)
	}
	if !valid && err == nil && pair != "" {
		valid, merged, err = g.validateCookie(ctx, pair)
	}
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
	_, err := g.fetch(ctx, http.MethodGet, g.siteURL+"/members/account/logout", nil, cookie)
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
	input.Name = strings.TrimSpace(input.Name)
	if !strings.Contains(input.Name, ",") {
		return g.fetchModIndex(ctx, input)
	}

	// Each comma matches one candidate character. Count only literal matches, in server order.
	name := strings.ToLower(input.Name)
	candidates := input
	candidates.PerPage = 50
	result := &Feed{Metadata: FeedMetadata{PerPage: Number(input.PerPage), IsComplete: true}}
	var scanned Number
	for candidates.Page = 1; candidates.Page <= maxCommaSearchPages; candidates.Page++ {
		feed, err := g.fetchModIndex(ctx, candidates)
		if err != nil {
			return nil, err
		}
		for _, record := range feed.Records {
			if !strings.Contains(strings.ToLower(record.Name), name) {
				continue
			}
			page := int(result.Metadata.RecordCount)/input.PerPage + 1
			if page == input.Page {
				result.Records = append(result.Records, record)
			} else if page > input.Page {
				result.Metadata.IsComplete = false
			}
			result.Metadata.RecordCount++
		}
		scanned += Number(len(feed.Records))
		if feed.Metadata.IsComplete || len(feed.Records) == 0 ||
			(feed.Metadata.RecordCount >= 0 && scanned >= feed.Metadata.RecordCount) {
			return result, nil
		}
		if !result.Metadata.IsComplete {
			// The next page exists, but the total is unknown until the last candidate page.
			result.Metadata.RecordCount = -1
			return result, nil
		}
	}
	return nil, ErrSearchTooBroad
}

func (g *GameBanana) fetchModIndex(ctx context.Context, input ModIndexInput) (*Feed, error) {
	query := url.Values{
		"_nPerpage":                   []string{strconv.Itoa(input.PerPage)},
		"_aFilters[Generic_Category]": []string{strconv.Itoa(input.CategoryID)},
		"_nPage":                      []string{strconv.Itoa(input.Page)},
		"_sSort":                      []string{input.Sort},
	}
	if input.Name != "" {
		query.Set("_aFilters[Generic_Name]", "contains,"+modNamePattern.Replace(input.Name))
	}
	return getJSON[Feed](
		g, ctx,
		"/Mod/Index",
		query,
		categoryReferer(input.CategoryID),
		modIndexResponseSchema,
	)
}

func (g *GameBanana) SearchMods(ctx context.Context, input SearchModsInput) (*Feed, error) {
	if input.GameID <= 0 {
		return nil, errors.New("invalid GameBanana game ID")
	}
	queryText := strings.TrimSpace(input.Query)
	if len([]rune(queryText)) < MinSearchQueryLength {
		return nil, ErrSearchQueryTooShort
	}
	order := input.Order
	if order == "" {
		order = SearchOrderBestMatch
	}
	switch order {
	case SearchOrderBestMatch, SearchOrderPopularity, SearchOrderDate:
	default:
		return nil, errors.New("invalid GameBanana search order")
	}
	if input.Page < 1 {
		input.Page = 1
	}
	query := url.Values{
		"_sModelName":    []string{"Mod"},
		"_idGameRow":     []string{strconv.Itoa(input.GameID)},
		"_sSearchString": []string{queryText},
		"_sOrder":        []string{order},
		"_nPage":         []string{strconv.Itoa(input.Page)},
	}
	return getJSON[Feed](
		g, ctx,
		"/Util/Search/Results",
		query,
		gameReferer(input.GameID),
		modSearchResponseSchema,
	)
}

func (g *GameBanana) GetModCategoryMetadata(
	ctx context.Context,
	input ModCategoryMetadataInput,
) (*CategoryMetadata, error) {
	var profile *CategoryProfile
	var categories *[]Category
	var profileErr, categoriesErr error
	var wait sync.WaitGroup
	wait.Add(2)
	go func() {
		defer wait.Done()
		profile, profileErr = g.fetchModCategoryProfile(ctx, input.CategoryID)
	}()
	go func() {
		defer wait.Done()
		categories, categoriesErr = g.fetchModCategories(ctx, input)
	}()
	wait.Wait()
	if profileErr != nil {
		return nil, profileErr
	}
	if categoriesErr != nil {
		return nil, categoriesErr
	}
	return &CategoryMetadata{Profile: *profile, Categories: *categories}, nil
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
		Name:       input.Name,
	}
	metaInput := ModCategoryMetadataInput{
		CategoryID: input.CategoryID,
		Sort:       input.Sort,
		ShowEmpty:  input.ShowEmpty,
	}
	var profile *CategoryProfile
	var index *Feed
	var categories *[]Category
	var profileErr, indexErr, categoriesErr error
	var wait sync.WaitGroup
	wait.Add(3)
	go func() {
		defer wait.Done()
		profile, profileErr = g.fetchModCategoryProfile(ctx, input.CategoryID)
	}()
	go func() {
		defer wait.Done()
		index, indexErr = g.GetModIndex(ctx, indexInput)
	}()
	go func() {
		defer wait.Done()
		categories, categoriesErr = g.fetchModCategories(ctx, metaInput)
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

func (g *GameBanana) fetchModCategoryProfile(ctx context.Context, categoryID int) (*CategoryProfile, error) {
	return getJSON[CategoryProfile](
		g, ctx,
		fmt.Sprintf("/ModCategory/%d/ProfilePage", categoryID),
		nil,
		categoryReferer(categoryID),
		modCategoryProfileResponseSchema,
	)
}

func (g *GameBanana) fetchModCategories(ctx context.Context, input ModCategoryMetadataInput) (*[]Category, error) {
	sort := input.Sort
	if sort == "" {
		sort = "a_to_z"
	}
	showEmpty := true
	if input.ShowEmpty != nil {
		showEmpty = *input.ShowEmpty
	}
	query := url.Values{
		"_idCategoryRow": []string{strconv.Itoa(input.CategoryID)},
		"_sSort":         []string{sort},
		"_bShowEmpty":    []string{strconv.FormatBool(showEmpty)},
	}
	return getJSON[[]Category](
		g, ctx,
		"/Mod/Categories",
		query,
		categoryReferer(input.CategoryID),
		modCategoriesResponseSchema,
	)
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
		authFallbackNone,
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
	response, err := g.request(ctx, method, rawURL, header, authFallbackAnonymous)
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
	fallback authFallback,
) (*bufferedResponse, error) {
	cookie, revision, err := g.cookieSnapshot(ctx)
	if err != nil {
		return nil, infra.AnnotateError(err, infra.HTTPDiagnostic(method, rawURL, "load-cookie", nil))
	}
	response, err := g.fetch(ctx, method, rawURL, header, cookie)
	if cookie == "" {
		return response, err
	}
	if errors.Is(err, ErrAuthRequired) {
		_, clearErr := g.updateCookie(ctx, revision, "")
		if fallback == authFallbackAnonymous {
			if clearErr != nil {
				return nil, infra.AnnotateError(clearErr, infra.HTTPDiagnostic(method, rawURL, "remove-cookie", nil))
			}
			return g.fetch(ctx, method, rawURL, header, "")
		}
		g.reportRecovery(clearErr, "remove-cookie")
	}
	if err != nil {
		return nil, err
	}
	if merged := mergeSetCookies(cookie, response.metadata.Cookies()); merged != cookie {
		if _, err := g.updateCookie(ctx, revision, merged); err != nil {
			return nil, infra.AnnotateError(err, infra.HTTPDiagnostic(method, rawURL, "save-cookie", response.metadata))
		}
	}
	return response, nil
}

func (g *GameBanana) fetch(
	ctx context.Context,
	method, rawURL string,
	header http.Header,
	cookie string,
) (_ *bufferedResponse, err error) {
	diagnostic := infra.HTTPDiagnostic(method, rawURL, "request", nil)
	defer func() { err = infra.AnnotateError(err, diagnostic) }()
	if header == nil {
		header = make(http.Header)
	} else {
		header = header.Clone()
	}
	if cookie != "" {
		header.Set("Cookie", cookie)
	} else {
		header.Del("Cookie")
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
	return &bufferedResponse{metadata: response, body: body}, nil
}

func (g *GameBanana) validateCookie(ctx context.Context, cookie string) (bool, string, error) {
	valid, session, err := g.resolveMemberSession(ctx, cookie)
	return valid, session.cookie, err
}

// memberSession is the validated identity of a stored or candidate session.
type memberSession struct {
	username string
	cookie   string
}

// resolveMemberSession checks a cookie against the member profile endpoint and
// reports the member identity plus any rotated cookie to persist.
func (g *GameBanana) resolveMemberSession(ctx context.Context, cookie string) (bool, memberSession, error) {
	response, err := g.fetch(ctx, http.MethodGet, g.baseURL+"/Member/Navigator/Personal", nil, cookie)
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
	username, _ := value["_sUsername"].(string)
	profile, _ := value["_sProfileUrl"].(string)
	if strings.TrimSpace(username) == "" || strings.TrimSpace(profile) == "" {
		diagnostic.Stage = "validate-cookie-schema"
		diagnostic.Fields["reason"] = "missing-profile-fields"
		return false, memberSession{}, infra.AnnotateError(ErrAuthCheckFailed, diagnostic)
	}
	merged := mergeSetCookies(cookie, response.metadata.Cookies())
	if merged == "" {
		return false, memberSession{}, nil
	}
	return true, memberSession{username: username, cookie: merged}, nil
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
	valid, session, err := g.resolveMemberSession(ctx, cookie)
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
	stored := parseAuthCookies(cookie).persistent()
	if stored == "" {
		return ErrInvalidRMC
	}
	g.mu.Lock()
	client := g.client
	crypto := g.crypto
	g.mu.Unlock()
	if client == nil {
		return errors.New("GameBanana cookie store is not configured")
	}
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

func manualAuthCookies(input string) authCookies {
	input = strings.TrimSpace(input)
	if input == "" || strings.ContainsAny(input, "\r\n") {
		return authCookies{}
	}
	if key, value, ok := strings.Cut(input, ":"); ok {
		switch strings.ToLower(key) {
		case "cookie", "set-cookie":
			input = strings.TrimSpace(value)
		}
	}
	input = strings.TrimSpace(strings.TrimSuffix(input, ";"))
	if cookies := parseAuthCookies(input); cookies != (authCookies{}) {
		return cookies
	}
	if cookie, err := http.ParseSetCookie(input); err == nil && cookie.Name == "rmc" {
		var cookies authCookies
		cookies.apply(cookie)
		return cookies
	}

	// Older clients also accepted a bare rmc value followed by cookie fields.
	first, _, _ := strings.Cut(input, ";")
	name, value, named := strings.Cut(first, "=")
	if name == "" || named && (name == "rmc" || name == "did" || name == "sess" || strings.Trim(value, "=") != "") {
		return authCookies{}
	}
	if _, err := http.ParseCookie("rmc=" + input); err != nil {
		return authCookies{}
	}
	return authCookies{rmc: "rmc=" + input}
}

type authCookies struct {
	rmc, device, session string
}

func parseAuthCookies(header string, updates ...*http.Cookie) authCookies {
	cookies, err := http.ParseCookie(header)
	if err != nil {
		return authCookies{}
	}
	var result authCookies
	for _, cookie := range cookies {
		result.apply(cookie)
	}
	for _, cookie := range updates {
		result.apply(cookie)
	}
	return result
}

func (c *authCookies) apply(cookie *http.Cookie) {
	var field string
	if cookie.Value != "" && cookie.MaxAge >= 0 &&
		(cookie.MaxAge > 0 || cookie.Expires.IsZero() || cookie.Expires.After(time.Now())) {
		field = (&http.Cookie{Name: cookie.Name, Value: cookie.Value, Quoted: cookie.Quoted}).String()
	}
	switch cookie.Name {
	case "rmc":
		c.rmc = field
	case "did":
		c.device = field
	case "sess":
		c.session = field
	}
}

func (c authCookies) persistent() string {
	if c.rmc != "" {
		return c.rmc
	}
	return c.pair()
}

func (c authCookies) pair() string {
	if c.device != "" && c.session != "" {
		return c.device + "; " + c.session
	}
	return ""
}

func mergeSetCookies(current string, updates []*http.Cookie) string {
	if len(updates) == 0 {
		return current
	}
	cookies := parseAuthCookies(current, updates...)
	if cookies.rmc == "" {
		return cookies.persistent()
	}
	merged := cookies.rmc
	if cookies.device != "" {
		merged += "; " + cookies.device
	}
	if cookies.session != "" {
		merged += "; " + cookies.session
	}
	return merged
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
