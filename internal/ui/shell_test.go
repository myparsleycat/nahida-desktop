package ui

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"nahida.live/desktop/internal/auth"
	"nahida.live/desktop/internal/feedback"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/xxmi"
)

func TestReplacementWindowReadsQueuedRendererState(t *testing.T) {
	t.Parallel()
	settings, err := setting.Open(t.Context(), filepath.Join(t.TempDir(), "settings.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = settings.Close() })
	synctest.Test(t, func(t *testing.T) {
		a := NewApp(Deps{Settings: settings, Events: NewEvents()}, "")
		defer a.Close()
		blocked := make(chan struct{})
		release := sync.OnceFunc(func() { close(blocked) })
		defer release()
		a.preferences.queue.submit(func() { <-blocked })
		old := a.NewShell()
		draft := "saved draft"
		old.setRendererState(menuMakerDraftsKey, &draft)
		old.Close()
		current := a.NewShell()
		defer current.Close()

		got := make(chan string, 1)
		go func() {
			values, err := current.rendererState(t.Context(), menuMakerDraftsKey)
			if err != nil {
				t.Error(err)
			}
			got <- values[menuMakerDraftsKey]
		}()
		synctest.Wait()
		select {
		case value := <-got:
			t.Fatalf("read returned %q before the prior window's write completed", value)
		default:
		}
		release()
		if value := <-got; value != draft {
			t.Fatalf("replacement window read %q, want %q", value, draft)
		}
	})
}

func TestAppShutdownDrainsRendererWritesAndRejectsLateWrites(t *testing.T) {
	t.Parallel()
	settings, err := setting.Open(t.Context(), filepath.Join(t.TempDir(), "settings.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = settings.Close() })
	a := NewApp(Deps{Settings: settings, Events: NewEvents()}, "")
	key, draft, late := menuMakerDraftsKey, "accepted draft", "late draft"
	a.setRendererState(key, &draft)
	a.Close()
	a.setRendererState(key, &late)
	rows, err := settings.RendererStateWithPrefix(t.Context(), key)
	if err != nil || rows[key] != draft {
		t.Fatalf("renderer state after shutdown = %v, %v", rows, err)
	}
}

func TestAppShutdownPersistsAcceptedBackgroundModeWhileStartupIsPending(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	settings, err := setting.Open(ctx, filepath.Join(t.TempDir(), "settings.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = settings.Close() })
	if err := settings.SetRunInBackground(ctx, true); err != nil {
		t.Fatal(err)
	}
	a := NewApp(Deps{Settings: settings, Events: NewEvents(), Ready: func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}}, "")
	t.Cleanup(a.Close)
	a.SaveSetting(setting.KeyGeneralRunInBackground, false)
	if background, err := a.RunInBackground(ctx); err != nil || background {
		t.Fatalf("background mode for the current close = %v, %v", background, err)
	}
	a.Close()
	if background, err := settings.GetRunInBackground(ctx); err != nil || background {
		t.Fatalf("background mode for the next launch = %v, %v", background, err)
	}
}

func TestReplacementWindowCanCancelFeedback(t *testing.T) {
	t.Parallel()
	started, cancelled := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/feedback/upload-rules" {
			t.Errorf("unexpected feedback request %s", request.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		close(started)
		<-request.Context().Done()
		close(cancelled)
	}))
	t.Cleanup(server.Close)
	events := NewEvents()
	client := infra.NewClientWithOptions(infra.ClientOptions{BackendURL: server.URL})
	service := feedback.New(feedback.Options{Remote: client})
	a := NewApp(Deps{Feedback: service, Events: events}, "")
	t.Cleanup(a.Close)
	first := a.NewShell()
	first.settings.feedback = feedbackSection{category: "desktop", body: "Fixture", rules: &feedback.Rules{}}
	first.submitFeedback()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("feedback did not reach the local server")
	}

	first.Close()
	next := a.NewShell()
	defer next.Close()
	if deliver := events.dispatch(
		feedback.EventProgress,
		[]any{feedback.Progress{UploadedBytes: 1, TotalBytes: 2}},
	); deliver != nil {
		deliver()
	}
	activities := next.titlebarActivities()
	if len(activities) == 0 || activities[0].id != "feedback:upload" || activities[0].detail != "50%" {
		t.Fatalf("replacement did not show feedback upload progress: %+v", activities)
	}
	activities[0].popover.action.run()
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("replacement window did not cancel the original feedback request")
	}
}

func TestMainWindowReopenUsesCurrentStartPage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	settings, err := setting.Open(ctx, filepath.Join(t.TempDir(), "settings.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = settings.Close() })

	ready := make(chan struct{})
	a := NewApp(Deps{Settings: settings, Events: NewEvents(), Ready: func(ctx context.Context) error {
		select {
		case <-ready:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}, "")
	t.Cleanup(a.Close)
	a.setSession(&auth.Session{}, true)
	s := a.NewShell()
	s.LoadStartPage(ctx)
	s.router.Navigate(RouteTools)
	s.router.Navigate(RouteSetting)
	s.router.Back()
	s.Close()

	if err := settings.Set(ctx, setting.KeyGeneralDefaultStartPage, "/drive/drive/root"); err != nil {
		t.Fatal(err)
	}
	s = a.NewShell()
	s.LoadStartPage(ctx)
	if got := s.router.Current(); got != RouteDrive {
		t.Fatalf("reopened route = %q, want %q", got, RouteDrive)
	}
	if s.router.Back() || s.router.Forward() {
		t.Fatal("the reopened window can navigate through the previous window's history")
	}

	s.setSession(nil, false)
	s.LoadStartPage(ctx)
	if got := s.router.Current(); got != RouteMod {
		t.Fatalf("signed-out start route = %q, want %q", got, RouteMod)
	}

	if err := settings.SetRunInBackground(ctx, false); err != nil {
		t.Fatal(err)
	}
	s.setSetting(setting.KeyGeneralRunInBackground, true)
	if background, err := s.RunInBackground(ctx); err != nil || !background {
		t.Fatalf("background mode while the setting is saving = %v, %v", background, err)
	}
	key := setting.KeyGeneralDefaultStartPage
	s.setSetting(key, string(RouteTools))
	s.setSetting(key, string(RouteTransfer))
	a.settingChanged(key, string(RouteTools))
	s.Close()
	s = a.NewShell()
	t.Cleanup(s.Close)
	s.LoadStartPage(ctx)
	if got := s.router.Current(); got != RouteTransfer {
		t.Fatalf("start route while the setting is saving = %q, want %q", got, RouteTransfer)
	}
	close(ready)
	flushed := make(chan struct{})
	a.preferences.queue.submit(func() { close(flushed) })
	select {
	case <-flushed:
	case <-time.After(5 * time.Second):
		t.Fatal("the settings queue did not finish after the window closed")
	}
	if got, err := settings.Get(ctx, key); err != nil || asString(got) != string(RouteTransfer) {
		t.Fatalf("saved start page = %v, %v; want %q", got, err, RouteTransfer)
	}
}

func TestQueuedNavigationCannotReachClosedOrReplacementShell(t *testing.T) {
	t.Parallel()
	events := NewEvents()
	a := &App{deps: Deps{Events: events}}
	old := a.NewShell()
	queued := events.dispatch("fn:navi", []any{string(RouteTransfer)})
	old.Close()
	if dispatch := events.dispatch("fn:navi", nil); dispatch != nil {
		t.Fatal("closed shell remained subscribed to navigation")
	}
	current := a.NewShell()
	t.Cleanup(current.Close)
	queued()
	if old.router.Current() != RouteMod || current.router.Current() != RouteMod {
		t.Fatal("navigation queued for the old window was applied after it closed")
	}
	events.dispatch("fn:navi", []any{string(RouteTransfer)})()
	if current.router.Current() != RouteTransfer {
		t.Fatal("replacement shell did not receive new navigation")
	}
}

func TestMainWindowCloseCancelsPageQueries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := &App{deps: Deps{Events: NewEvents()}}
		s := a.NewShell()
		started, finished := make(chan struct{}), make(chan struct{})
		s.backgroundQuery(func(ctx context.Context) {
			close(started)
			<-ctx.Done()
			close(finished)
		})
		<-started
		s.Close()
		<-finished
	})
}

func TestMainWindowCloseCancelsImporterChecks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		check := make(chan context.Context, 1)
		release := make(chan struct{})
		defer close(release)
		a := &App{deps: Deps{Events: NewEvents(), Ready: func(ctx context.Context) error {
			check <- ctx
			<-release
			return context.Canceled
		}}}
		s := a.NewShell()
		s.startImporter("GIMI")
		ctx := <-check
		s.Close()
		if ctx.Err() == nil {
			t.Fatal("the closed window's importer check can continue its launch sequence")
		}
	})
}

func TestReopenedMainWindowCanCancelPendingLogin(t *testing.T) {
	t.Parallel()
	opened := make(chan struct{})
	service := auth.NewWithOptions(auth.Options{
		HTTP: infra.NewClientWithOptions(infra.ClientOptions{BackendURL: "https://auth.example.test"}),
		Shell: platform.NewShell(platform.ShellOptions{OpenURL: func(string) error {
			close(opened)
			return nil
		}}),
		Do: func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(
					`{"state":"first","pageUrl":"https://auth.example.test/login"}`,
				)),
				Request: req,
			}, nil
		},
	})
	a := NewApp(Deps{Events: NewEvents(), Auth: service}, "")
	t.Cleanup(a.Close)
	s := a.NewShell()
	s.startLogin()
	select {
	case <-opened:
	case <-time.After(5 * time.Second):
		t.Fatal("login did not reach the browser")
	}
	s.Close()

	s = a.NewShell()
	defer s.Close()
	if !s.login.busy {
		t.Fatal("the replacement window lost the active login")
	}
	s.stopLogin()
	if s.login.busy {
		t.Fatal("the replacement window did not cancel the login")
	}
}

func TestClosedMainWindowCancelsPendingFolderWatch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		started := make(chan context.Context, 2)
		release := make(chan struct{})
		defer close(release)
		a := &App{deps: Deps{Events: NewEvents(), Ready: func(ctx context.Context) error {
			started <- ctx
			<-release
			return context.Canceled
		}}}
		s := a.NewShell()
		s.selectGroup(&mod.FolderGroup{Path: "previous-folder"})
		requests := [...]context.Context{<-started, <-started}
		s.Close()
		for _, ctx := range requests {
			if ctx.Err() == nil {
				t.Fatal("work queued by the closed window can still start a watch or scan of its folder")
			}
		}
	})
}

func TestMainWindowReopenSeesActiveXXMIInstall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		checking := make(chan struct{}, 1)
		finish := make(chan struct{})
		allowFinish := sync.OnceFunc(func() { close(finish) })
		defer allowFinish()
		service := xxmi.NewWithOptions(xxmi.Options{EventEmit: func(name string, data ...any) {
			if name == xxmi.EventUpdateInstall && data[0] == true {
				checking <- struct{}{}
				<-finish
			}
		}})
		a := &App{deps: Deps{Events: NewEvents(), XXMI: service}}
		s := a.NewShell()
		done := make(chan error, 1)
		go func() {
			_, err := service.InstallUpdates(t.Context(), "GIMI", []string{"xxmi-libs"})
			done <- err
		}()

		<-checking
		s.Close()
		s = a.NewShell()
		defer s.Close()
		if !s.installingUpdates() || !s.updatingImporter("GIMI") {
			t.Fatal("the reopened window lost an installation still preparing its packages")
		}
		allowFinish()
		if err := <-done; err == nil {
			t.Fatal("installation without a settings store unexpectedly completed")
		}
		if s.installingUpdates() {
			t.Fatal("a failed installation left the reopened window busy")
		}
	})
}

func TestMainWindowCloseKeepsPendingDownloadRequest(t *testing.T) {
	t.Parallel()
	events := NewEvents()
	a := NewApp(Deps{Events: events}, "")
	t.Cleanup(a.Close)
	s := a.NewShell()
	events.dispatch("pathSelector:modeSelect", []any{map[string]any{"selectionId": "pending"}})()
	s.choosePathInModManager("pending")
	s.Close()

	s = a.NewShell()
	t.Cleanup(s.Close)
	if len(s.paths) != 1 || s.paths[0].id != "pending" || s.download != nil {
		t.Fatal("closing the window lost the unfinished download location request")
	}
}

func TestDownloadExtractPromptsSurviveClosedMainWindow(t *testing.T) {
	t.Parallel()
	events := NewEvents()
	a := NewApp(Deps{Events: events}, "")
	t.Cleanup(a.Close)
	prompt := func(id string) {
		if dispatch := events.dispatch(
			"mod:archiveExtractPrompt",
			[]any{map[string]string{"requestId": id}},
		); dispatch != nil {
			dispatch()
		}
	}

	old := a.NewShell()
	prompt("first")
	old.Close()
	prompt("canceled")
	prompt("last")
	if dispatch := events.dispatch(
		"mod:archiveExtractPromptDismissed",
		[]any{map[string]string{"requestId": "canceled"}},
	); dispatch != nil {
		dispatch()
	}

	s := a.NewShell()
	t.Cleanup(s.Close)
	if prompts := a.downloadExtractPrompts; len(prompts) != 2 || prompts[0].requestID != "first" ||
		prompts[1].requestID != "last" {
		t.Fatalf("pending download extraction requests after reopening = %+v, want first and last", prompts)
	}
}
