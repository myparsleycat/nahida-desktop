package ui

import (
	"context"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/auth"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/feedback"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/tools"
	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
	"nahida.live/desktop/internal/xxmi"
)

// App holds the UI services shared by the windows in the process.
type App struct {
	deps             Deps
	font             string
	main             *Shell
	pendingToasts    []appToast
	wuwaNotice       uint64
	wuwaInstallShown bool
	wuwaInstalling   bool

	ctx                             context.Context
	backend                         infra.BackendStatus
	session                         *auth.Session
	sessionKnown, hasToken          bool
	login                           loginState
	agentLogin                      *agentLogin
	agentSettingsSaving             bool
	preferences                     settingValues
	networkOperations               networkOperations
	feedbackUpload                  *feedbackUpload
	drivePasting                    bool
	backupWriting                   int
	gameBananaOperations            gameBananaOperations
	cancel                          context.CancelFunc
	themeChoice                     string
	blur                            bool
	gameOverlayShortcut             func(keyboard.Chord) error
	agentAvailable                  bool
	paths                           []pathPrompt
	download                        *pathPrompt
	downloadExtractPrompts          []downloadExtractPrompt
	modOperations                   modOperations
	toolOperations                  toolOperations
	xxmiOperations                  *xxmiOperations
	desktopChannels                 map[string]*query[bool]
	modVideos                       previewVideos
	previewImageFailures            map[string]bool
	modPreviewPaths                 map[string]modPreviewPath
	viewers                         map[*ModelViewer]struct{}
	wallpaperBudget                 wallpaperRenderBudget
	toonStyles, characterToonStyles viewerToonRecords
	characterItemsCache             map[characterItemsKey]cachedCharacterItems
}

type modOperations struct {
	// selection changes when the user picks a game or folder while an importer launch is pending.
	selection  uint64
	toggling   map[string]string
	exclusive  map[string]bool
	bisect     *tools.BisectSnapshot
	bisectBusy bool
}

type appToast struct {
	kind          kit.ToastKind
	title, detail string
}

func NewApp(deps Deps, font string) *App {
	ctx, cancel := context.WithCancel(context.Background())
	a := &App{deps: deps, font: font, themeChoice: setting.ThemeSystem, blur: true,
		ctx:             ctx,
		preferences:     newSettingValues(),
		cancel:          cancel,
		modOperations:   modOperations{toggling: map[string]string{}, exclusive: map[string]bool{}},
		xxmiOperations:  newXXMIOperations(),
		desktopChannels: map[string]*query[bool]{},
	}
	a.modVideos.acquireCopyIO = diskio.Acquire
	if deps.XXMI != nil {
		deps.XXMI.UseCompatibilityPrompt(a.confirmCompatibility)
	}
	go a.runSettings(ctx)
	a.registerXXMIOperationEvents()
	a.registerToolOperationEvents()
	deps.Events.On(feedback.EventProgress, func(data []any) {
		if progress, ok := first(data).(feedback.Progress); ok && a.feedbackUpload != nil {
			a.feedbackUpload.update(progress)
		}
	})
	deps.Events.On("fn:toast", func(data []any) {
		if toast, ok := first(data).(platform.Toast); ok {
			a.toast(nil, kit.ToastInfo, toast.Title, toast.Body)
		}
	})
	deps.Events.On("pathSelector:modeSelect", func(data []any) { a.promptPath(first(data)) })
	deps.Events.On("mod:archiveExtractPrompt", func(data []any) {
		prompt, _ := first(data).(map[string]string)
		if id := prompt["requestId"]; id != "" {
			a.downloadExtractPrompts = append(a.downloadExtractPrompts, downloadExtractPrompt{id, prompt["fileName"]})
		}
	})
	deps.Events.On("mod:archiveExtractPromptDismissed", func(data []any) {
		prompt, _ := first(data).(map[string]string)
		a.removeDownloadExtractPrompt(prompt["requestId"])
	})
	deps.Events.On("setting:update", func(data []any) {
		update, _ := first(data).(map[string]any)
		key, _ := update["key"].(string)
		a.settingChanged(key, update["value"])
	})
	deps.Events.On("language:update", func(data []any) {
		if lang, ok := first(data).(string); ok {
			SetLanguage(lang)
		}
	})
	deps.Events.On("renderer:reload", func([]any) { a.reloadPreferences() })
	deps.Events.On(mod.EventTogglePresetsChanged, a.togglePresetViewsChanged)
	deps.Events.On("xxmi:updates", func([]any) { invalidateAll(a.desktopChannels) })
	deps.Events.On(xxmi.EventUpdateInstall, func(data []any) {
		if active, ok := first(data).(bool); ok && !active && a.main != nil {
			a.main.refreshXXMI()
		}
	})
	deps.Events.On("tools:bisectState", func(data []any) {
		if snapshot, ok := first(data).(tools.BisectSnapshot); ok {
			a.setBisect(&snapshot)
		}
	})
	deps.Events.On(gamelink.EventState, func([]any) {
		for viewer := range a.viewers {
			viewer.refreshGameLinked()
		}
	})
	deps.Events.On(modelviewer.EventLiveMeshes, func(data []any) {
		if update, ok := first(data).(modelviewer.ModelViewerLiveUpdate); ok {
			for viewer := range a.viewers {
				viewer.applyLiveMeshes(update)
			}
		}
	})
	deps.Events.On("backend:status", func(data []any) {
		status, ok := first(data).(string)
		if !ok {
			return
		}
		previous := a.backend
		a.backend = infra.BackendStatus(status)
		// A token stored while the server was unreachable gives a session once it answers again, as React
		// fetched the session again when the status turned online.
		if a.backend == infra.BackendOnline && previous != infra.BackendOnline && a.session == nil && a.hasToken {
			go a.loadSession()
		}
		if a.main != nil && !a.main.backendDown() {
			a.main.refreshDrives(true)
		}
	})
	deps.Events.On("auth:update", func(data []any) {
		session, _ := first(data).(*auth.Session)
		a.setSession(session, session != nil)
	})
	return a
}

func (a *App) Load(ctx context.Context) {
	if lang, err := a.deps.Settings.GetLanguage(ctx); err == nil {
		SetLanguage(lang)
	} else {
		a.report(err, "read-language")
	}
	if theme, err := a.deps.Settings.GetTheme(ctx); err == nil {
		a.themeChoice = theme
	} else {
		a.report(err, "read-theme")
	}
	if value, err := a.deps.Settings.Get(ctx, setting.KeyGeneralBackdropBlur); err == nil {
		a.setBlur(value)
	} else {
		a.report(err, "read-backdrop-blur")
	}
	a.backend = infra.BackendStatus(a.deps.Auth.GetBackendStatus())
	go a.loadSession()
	a.refreshAgent()
	if a.deps.XXMI != nil && a.deps.XXMI.HasPendingResume() {
		a.xxmiOperations.guard.resuming = true
		a.backgroundXXMI(a.resumeCompatibility)
	}
}

// loadSession reads the session, retrying once when a token is stored and the server came online meanwhile.
func (s *App) loadSession() {
	ctx := s.ctx
	session, err := s.deps.Auth.GetSession(ctx)
	if err != nil {
		s.report(err, "read-session")
	}
	hasToken, err := s.deps.Auth.HasToken(ctx)
	if err != nil {
		s.report(err, "read-token")
	}
	backend := infra.BackendStatus(s.deps.Auth.GetBackendStatus())
	if session == nil && hasToken && backend == infra.BackendOnline {
		if session, err = s.deps.Auth.GetSession(ctx); err != nil {
			s.report(err, "restore-session")
		}
	}
	fairy.Go(func() {
		if ctx.Err() != nil {
			return
		}
		if s.backend == infra.BackendUnknown {
			s.backend = backend
		}
		s.setSession(session, session != nil || hasToken)
	})
}

func (s *App) setSession(session *auth.Session, hasToken bool) {
	s.session, s.sessionKnown, s.hasToken = session, true, hasToken
	if s.main != nil {
		s.main.sessionChanged()
	}
}

func (a *App) Close() {
	a.preferences.queue.close()
	a.cancel()
	<-a.preferences.done
}

func (a *App) SaveSetting(key string, value any) {
	a.saveSetting(key, value, nil)
}

func (a *App) RunInBackground(ctx context.Context) (bool, error) {
	if pending := a.preferences.saving[setting.KeyGeneralRunInBackground]; pending != nil {
		if value, ok := pending.value.(bool); ok {
			return value, nil
		}
	}
	return a.deps.Settings.GetRunInBackground(ctx)
}

func (a *App) WindowColors() (dark bool, background, text fairy.Color) {
	dark = a.Dark()
	t := Theme(dark, a.blur, a.font)
	return dark, t.Background, t.Foreground
}

func (a *App) toast(toasts *kit.Toaster, variant kit.ToastKind, title, message string) {
	if toasts == nil && a.main != nil {
		toasts = &a.main.toasts
	}
	if toasts != nil {
		toasts.Show(variant, title, message)
		return
	}
	const maxPendingToasts = 5
	if len(a.pendingToasts) == maxPendingToasts {
		a.pendingToasts = a.pendingToasts[1:]
	}
	a.pendingToasts = append(a.pendingToasts, appToast{variant, title, message})
}

func waitForRetry(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
