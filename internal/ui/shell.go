package ui

import (
	"context"
	"net/url"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/agent"
	"nahida.live/desktop/internal/auth"
	"nahida.live/desktop/internal/backup"
	"nahida.live/desktop/internal/blenderlink"
	"nahida.live/desktop/internal/drive"
	"nahida.live/desktop/internal/feedback"
	"nahida.live/desktop/internal/gamebanana"
	"nahida.live/desktop/internal/gamemcp"
	"nahida.live/desktop/internal/httpcache"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/modruntime"
	"nahida.live/desktop/internal/optiscaler"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/reshade"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/tools"
	"nahida.live/desktop/internal/transfer"
	"nahida.live/desktop/internal/xxmi"
)

type Deps struct {
	Events    *Events
	Settings  *setting.Setting
	Updater   *infra.Updater
	Auth      *auth.Auth
	Agent     *agent.Service
	GameMCP   *gamemcp.Service
	Mod       *mod.Mod
	Feedback  *feedback.Service
	Dialog    *platform.Dialog
	Platform  *platform.Shell
	AppStatus platform.AppStatus
	FS        *platform.FS
	Tools     *tools.Tools
	Transfer  *transfer.Transfer
	// GameBanana browses gamebanana.com and signs in through the login window the app wires into it.
	GameBanana *gamebanana.GameBanana
	// ImageCache fetches remote images through the HTTP cache on disk.
	ImageCache *httpcache.Cache
	XXMI       *xxmi.XXMI
	OptiScaler *optiscaler.OptiScaler
	ReShade    *reshade.ReShade
	// Drive lists, uploads to and downloads from the nahida.live drive.
	Drive     *drive.Drive
	Turnstile func(context.Context, string) (string, error)
	Backup    *backup.Backup
	// ModRuntime manages the mod runtimes the importer pages install.
	ModRuntime *modruntime.Manager
	// BlenderLink returns the Blender live link server, or nil before the app data folder is known.
	BlenderLink func() *blenderlink.Manager
	// Input reports whether the elevated input helper is enabled and running.
	Input *platform.Input
	Log   *infra.Log
	// Restart relaunches the application.
	Restart func() error
	// ShowMain opens the main window on the UI thread, including after a background restart.
	ShowMain func() *Shell
	// Ready waits for startup maintenance, which every Mod call and the recycle bin wait for, as the Wails
	// service guard made them.
	Ready func(context.Context) error
	// LibraryReady waits only until importer Mods links are repaired, which read-only mod loads need.
	LibraryReady func(context.Context) error
	// Dev shows the development screen.
	Dev bool
	// CDNTrace reads Cloudflare's trace for the development screen.
	CDNTrace *infra.CDNTrace
	// Wallpaper manages live wallpaper presets and desktop playback.
	Wallpaper WallpaperHost
}

// Shell is the main window's frame: title bar, navigation, the current screen, toasts and dialogs. Its
// state belongs to the UI thread; background work hands results back with fairy.Go.
type Shell struct {
	*App
	router       Router
	ctx          context.Context
	cancel       context.CancelFunc
	unsubscribes []func()
	// pendingStart is a start page that needs the session, kept until the session is known. Any navigation
	// drops it.
	pendingStart Route
	// pageFailure is the screen whose build panicked, shown as the error screen until a retry or navigation.
	pageFailure      *pageFailure
	pageErrorDetails bool

	toasts kit.Toaster
	// progress holds the loading toasts that progress events update in place, by the event's subject.
	progress                        map[string]kit.ToastID
	confirms                        shellConfirmations
	dark                            bool
	confirmingClose, discardOnClose bool

	updater       infra.UpdaterStatus
	updateOffered bool
	// updateDismissing holds the prompt after Later until a status without it arrives, so a status read before
	// the dismissal reached the backend does not offer the update again.
	updateDismissing bool
	updateBusy       bool
	// offeredRoute is the route the update offer last saw, so leaving the sign-in screen offers a held update.
	offeredRoute Route
	transfer     *transfer.WindowProgress
	activity     activityState

	settings        settingsScreen
	mods            modScreen
	transfers       transferScreen
	xxmi            xxmiScreen
	gameBanana      gameBananaScreen
	drive           driveScreen
	backup          backupScreen
	development     developmentScreen
	tools           toolsScreen
	agent           agentScreen
	driveVideos     previewVideos
	gbImageFailures gbImageFailures
	// modCardShown keeps, by mod path, the preview each grid card last drew; see modCardPreview.
	modCardShown map[string]shownCardPreview
	// modCardShownListing is the listing modCardShown was last pruned against.
	modCardShownListing *mod.FolderGroup
	// deviceGen is the graphics device generation the last build saw, for logging a recreated device.
	deviceGen uint64
	// win is the main window, for handlers that read the clipboard, the modifier keys or move focus.
	win *fairy.Window
}

// NewShell creates the pages and event subscriptions for one main window.
func (a *App) NewShell() *Shell {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Shell{
		App: a, ctx: ctx, cancel: cancel, router: NewRouter(RouteMod),
		progress: map[string]kit.ToastID{}, activity: newActivityState(),
	}
	s.settings = newSettingsScreen()
	s.mods = newModScreen()
	s.transfers = newTransferScreen()
	if a.xxmiOperations == nil {
		a.xxmiOperations = newXXMIOperations()
	}
	s.xxmi = newXXMIScreen(a.xxmiOperations)
	s.gameBanana = newGameBananaScreen(&a.gameBananaOperations)
	s.drive = newDriveScreen()
	on := func(name string, handler func([]any)) {
		s.unsubscribes = append(s.unsubscribes, a.deps.Events.On(name, handler))
	}
	s.registerModEvents(on)
	s.registerXXMIEvents(on)
	s.registerBackupEvents(on)
	s.registerToolEvents(on)
	s.registerBlenderLiveEvents(on)
	s.registerAgentEvents(on)
	on("setting:update", func(data []any) {
		update, _ := first(data).(map[string]any)
		key, _ := update["key"].(string)
		s.settingChanged(key)
	})
	on("renderer:reload", func([]any) { s.reloadSettings() })
	on("mod:compressionProgress", func(data []any) {
		if state, ok := first(data).(mod.CompressionState); ok {
			s.settings.compression = &state
		}
	})
	on("github:token-rejected", func([]any) { s.settings.network.github = nil })
	on("updater:status-changed", func(data []any) {
		if status, ok := first(data).(infra.UpdaterStatus); ok {
			s.setUpdater(status)
		}
	})
	on("transfer:update", func(data []any) {
		snapshots, _ := first(data).([]transfer.Snapshot)
		s.setTransfers(snapshots)
		s.driveTransfersChanged(snapshots)
	})
	on(elevatedStatusEvent, func(data []any) {
		if status, ok := first(data).(platform.ElevatedHelperStatus); ok {
			s.setElevatedHelper(status)
		}
	})
	on("fn:navi", func(data []any) {
		path, _ := first(data).(string)
		s.NavigatePath(path)
	})
	a.main = s
	return s
}

func (s *Shell) post(update func()) {
	fairy.Go(func() {
		if s.ctx.Err() == nil {
			update()
		}
	})
}

func first(data []any) any {
	if len(data) == 0 {
		return nil
	}
	return data[0]
}

// Load reads the state the first frame needs and starts loading the rest. Call it before the window opens.
func (s *Shell) Load(ctx context.Context, restoreGameBanana bool) {
	s.LoadStartPage(ctx)
	if restoreGameBanana {
		s.restoreGameBananaView(ctx)
	}
	if status, err := s.deps.Updater.GetStatus(ctx); err == nil {
		s.setUpdater(status)
	}
	s.loadActivities()
}

// LoadStartPage starts a new navigation history when the main window is created.
func (s *Shell) LoadStartPage(ctx context.Context) {
	key := setting.KeyGeneralDefaultStartPage
	path := s.stringSetting(key)
	if write := s.preferences.saving[key]; write != nil {
		path = asString(write.value)
	} else {
		value, err := s.deps.Settings.Get(ctx, key)
		if err != nil {
			s.report(err, "read-start-page")
		} else {
			path = asString(value)
		}
	}

	route, ok := RouteOf(path)
	s.pendingStart = ""
	if !ok {
		route = RouteMod
	} else if route.requiresSession() && !s.signedIn() {
		if !s.sessionKnown || (s.hasToken && s.backend != infra.BackendOnline) {
			s.pendingStart = route
		}
		route = RouteMod
	}
	s.router = NewRouter(route)
}

func asString(value any) string {
	if p, ok := value.(*string); ok && p != nil {
		return *p
	}
	text, _ := value.(string)
	return text
}

// OnFocus refreshes state that can change without an event while the window is in the background.
func (s *Shell) OnFocus(focused bool) {
	if !focused {
		return
	}
	go func() {
		if status, err := s.deps.Updater.GetStatus(context.Background()); err == nil {
			fairy.Go(func() { s.setUpdater(status) })
		}
	}()
	s.gbRetryFailedImages()
	s.refreshAgent()
	s.modFocused()
	s.refreshFixInspections()
	switch s.router.Current() {
	case RouteXXMI:
		if e := s.xxmi.optiEditor; s.xxmi.page == xxmiOptiScalerPage && e != nil && e.draft == nil {
			e.settings.invalidate()
		}
	case RouteGameBanana:
		s.gbRefresh()
	case RouteDrive, RouteShare:
		if s.signedIn() && !s.backendDown() {
			s.refreshDrives(false)
		}
	case RouteBackup:
		s.backupFocused()
	default:
	}
}

// refreshAgent shows the agent screen once a provider is configured.
func (s *App) refreshAgent() {
	go func() {
		settings, err := s.deps.Agent.GetSettings(context.Background())
		available := err == nil && settings.Configured()
		fairy.Go(func() { s.agentAvailable = available })
	}()
}

// OnKey handles navigation and page shortcuts that the focused control did not use.
func (s *Shell) OnKey(k keyboard.KeyEvent) bool {
	switch {
	case k.Is(keyboard.KeyBrowserBack, 0), k.Is(keyboard.KeyLeft, keyboard.ModAlt):
		return s.travelBack()
	case k.Is(keyboard.KeyBrowserForward, 0), k.Is(keyboard.KeyRight, keyboard.ModAlt):
		return s.travelForward()
	case k.Is(keyboard.KeyEscape, 0) && s.router.Current() == RouteMod:
		return s.modPageKey(k)
	case k.Is('F', keyboard.ModCtrl):
		return s.focusPageSearch()
	case (s.router.Current() == RouteDrive || s.router.Current() == RouteShare) && s.signedIn():
		return s.driveKey(s.driveView(s.router.Current()), k)
	case s.router.Current() == RouteAgent:
		return s.agentPageKey(k)
	case s.router.Current() == RouteTools && s.tools.active == toolWallpaper &&
		s.deps.Wallpaper != nil && s.confirms.len() == 0:
		return s.tools.wallpaper.sceneKey(s, k)
	}
	return false
}

func (s *Shell) focusInputKey(key string) bool {
	if s.win == nil {
		return false
	}
	s.win.Focus(key)
	s.win.EditInput(key, fairy.EditSelectAll)
	return true
}

func (s *Shell) focusPageSearch() bool {
	switch s.router.Current() {
	case RouteMod:
		s.switchModSearch()
		return true
	case RouteDrive, RouteShare:
		if s.signedIn() && !s.driveDialogOpen() {
			return s.focusInputKey(driveSearchKey)
		}
	case RouteGameBanana:
		g := &s.gameBanana
		if g.mod != nil || g.manualOpen || g.logoutConfirm {
			return false
		}
		if g.categoryID > 0 {
			return s.focusInputKey("gamebanana.mod-search")
		}
		return s.focusInputKey("gamebanana.home-search")
	case RouteTransfer:
		if s.transfers.errorText == nil {
			return s.focusInputKey("transfer.search")
		}
	case RouteXXMI:
		switch s.xxmi.page {
		case xxmiReShadePage:
			return s.focusInputKey("reshade.effect-search")
		case xxmiManagePage, xxmiOptiScalerPage:
		default:
			if s.xxmi.importer.tab == importerTabD3DX {
				return s.focusInputKey("xxmi.d3dx-search")
			}
		}
	default:
	}
	return false
}

// travelBack moves to the previous history entry after confirming any unsaved changes.
func (s *Shell) travelBack() bool {
	dest, ok := s.router.PeekBack()
	if !ok {
		return false
	}
	return s.travelTo(dest, s.router.Back)
}

// travelForward moves to the next history entry after confirming any unsaved changes.
func (s *Shell) travelForward() bool {
	dest, ok := s.router.PeekForward()
	if !ok {
		return false
	}
	return s.travelTo(dest, s.router.Forward)
}

func (s *Shell) travelTo(dest string, move func() bool) bool {
	target, _ := RouteOf(dest)
	step := func() bool {
		if !move() {
			return false
		}
		s.restoreLocation(s.router.Location())
		return true
	}
	if s.leaveCurrentView(target, func() { step() }) {
		return true
	}
	return step()
}

// leaveCurrentView asks before dropping unsaved edits on the active screen and runs proceed once the user
// confirms. It reports whether it took over the navigation.
func (s *Shell) leaveCurrentView(target Route, proceed func()) bool {
	switch s.router.Current() {
	case RouteXXMI:
		return s.leaveImporterPage(proceed)
	case RouteSetting:
		return s.leaveSettingsSection(proceed)
	case RouteTools:
		return s.leaveActiveTool(target, proceed)
	default:
		return false
	}
}

// location is the frontend path of what the screen shows, which the router keeps as a history entry.
func (s *Shell) location() string {
	route := s.router.Current()
	sub := ""
	switch route {
	case RouteSetting:
		sub = string(s.settings.section)
	case RouteTools:
		sub = string(s.tools.active)
	case RouteBackup:
		sub = s.backup.section
	case RouteXXMI:
		sub = s.xxmi.page
	case RouteDrive, RouteShare:
		sub = s.driveView(route).folder
	default:
	}
	if sub == "" {
		return string(route)
	}
	return string(route) + "/" + sub
}

// restoreLocation shows the part of a route that path names: the settings section, tool, backup section, XXMI
// page or drive folder.
func (s *Shell) restoreLocation(path string) {
	switch route, _ := RouteOf(path); route {
	case RouteSetting:
		s.openSettings(settingsSectionOf(path))
	case RouteXXMI:
		s.navigateXXMI(path)
	case RouteDrive, RouteShare:
		s.navigateDrive(route, path)
	case RouteBackup:
		s.backup.section = backupSectionOf(path)
	case RouteTools:
		s.navigateTools(path)
	default:
	}
}

func (s *Shell) navigate(route Route) {
	if route != s.router.Current() && s.leaveCurrentView(route, func() { s.navigate(route) }) {
		return
	}
	s.pendingStart = ""
	s.router.Navigate(route)
}

// NavigatePath opens a frontend path, including a settings section such as /setting/network.
func (s *Shell) NavigatePath(path string) {
	rawPath := path
	path, query, _ := strings.Cut(path, "?")
	route, ok := RouteOf(path)
	if !ok {
		return
	}
	if route != s.router.Current() && s.leaveCurrentView(route, func() { s.NavigatePath(rawPath) }) {
		return
	}
	if route == RouteGameBanana {
		if values, err := url.ParseQuery(query); err == nil {
			if id, ok := parseInt(values.Get("mod")); ok && id > 0 {
				s.gbSelectMod(id, "Mod")
			}
		}
	}
	s.restoreLocation(path)
	if route == RouteAgent {
		if values, err := url.ParseQuery(query); err == nil && values.Get("session") != "" {
			s.openAgentSession(values.Get("session"))
		}
	}
	s.navigate(route)
}

func (s *Shell) signedIn() bool { return s.session != nil }

func (s *Shell) sessionChanged() {
	session, hasToken := s.session, s.hasToken
	// A stored token while the server is unreachable keeps the start page waiting for the session, which the
	// backend:status handler loads once the server answers.
	if s.pendingStart != "" && (session != nil || !hasToken || s.backend == infra.BackendOnline) {
		if session != nil {
			s.router = NewRouter(s.pendingStart)
		}
		s.pendingStart = ""
	}
	if session == nil && s.router.Current().requiresSession() {
		s.navigate(RouteMod)
	}
	if session == nil {
		s.closeDriveImport()
		s.drive, s.backup = newDriveScreen(), backupScreen{}
	}
}

// setUpdater records the updater state and offers a downloaded update once; Later dismisses it on the backend.
func (s *Shell) setUpdater(status infra.UpdaterStatus) {
	s.updater = status
	s.observeUpdateCheck(status)
	if !status.ShouldPromptForUpdate {
		s.updateDismissing = false
	}
	if !status.UpdateDownloaded {
		s.updateOffered = false
		return
	}
	s.offerUpdate()
}

// offerUpdateOnRouteChange offers a held update once the sign-in screen is left. View calls it every frame
// because the router has no change notification.
func (s *Shell) offerUpdateOnRouteChange() {
	if route := s.router.Current(); route != s.offeredRoute {
		s.offeredRoute = route
		s.offerUpdate()
	}
}

// offerUpdate asks about a downloaded update the backend wants prompted. The sign-in screen holds it until the
// user leaves, as the React root rendered the update dialog outside /auth only.
func (s *Shell) offerUpdate() {
	status := s.updater
	if status.UpdateDownloaded && status.ShouldPromptForUpdate && !s.updateOffered && !s.updateDismissing &&
		s.router.Current() != RouteAuth {
		s.promptUpdate()
	}
}

// Dark reports whether the shell shows the dark theme: the theme setting, or the Windows app mode when it
// follows the system.
func (s *App) Dark() bool {
	switch s.themeChoice {
	case setting.ThemeDark:
		return true
	case setting.ThemeLight:
		return false
	}
	return fairy.SystemDark()
}

// WindowColors returns the colours the main window opens with.
func (s *Shell) WindowColors() (dark bool, background, text fairy.Color) {
	dark, background, text = s.App.WindowColors()
	s.dark = dark
	return
}

func (s *App) report(err error, stage string) {
	_ = infra.ReportError(s.deps.Log, err, "Shell", infra.Diagnostic{Operation: "shell", Stage: stage})
}

// showProgress shows the loading toast for key, or updates the one already showing, as the React screens did
// with toast.loading and a fixed id. Call it on the UI thread.
func (s *Shell) showProgress(key, title string) {
	if id, ok := s.progress[key]; ok {
		s.toasts.Update(id, kit.ToastLoading, title, "")
		return
	}
	s.progress[key] = s.toasts.Loading(title, "")
}

// endProgress removes the loading toast for key. Call it on the UI thread.
func (s *Shell) endProgress(key string) {
	if id, ok := s.progress[key]; ok {
		s.toasts.Dismiss(id)
		delete(s.progress, key)
	}
}
