package ui

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/myparsleycat/fairy"
	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/xxmi"
)

func TestCancelCompatibilityDuringDesktopUpdate(t *testing.T) {
	testCancelNestedConfirmation(t, func(ctx context.Context, a *App) error {
		choice, err := a.confirmCompatibility(ctx, xxmi.CompatibilityPlan{Restart: true})
		if err == nil && !choice.Approved {
			return context.Canceled
		}
		return err
	})
}

func TestCancelPackageRepairDuringLaunch(t *testing.T) {
	testCancelNestedConfirmation(t, func(ctx context.Context, a *App) error {
		return a.confirmPackageRepair(ctx, "WWMI", "1.2.2.2")
	})
}

func testCancelNestedConfirmation(t *testing.T, ask func(context.Context, *App) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, fairy.Quit)
	defer stop()
	a := App{ctx: ctx, deps: Deps{Events: NewEvents()}}
	shell := a.NewShell()
	defer shell.Close()
	var dismissed bool
	if err := fairy.Main(func() error {
		shell.confirms.enqueue(Confirmation{
			Run: func() error {
				return ask(ctx, &a)
			},
			OnResult: func(approved bool) {
				dismissed = !approved
				fairy.Quit()
			},
		})
		shell.confirms.run(shell.confirms.items[0])
		view := func(*fairy.Cx) *fairy.El {
			q := shell.confirms.active()
			if len(q.items) > 0 && q.items[0].Run == nil {
				prompt := q.items[0]
				q.remove(prompt.id)
				prompt.OnResult(false)
			}
			return fairy.Box()
		}
		_, err := fairy.NewWindow(fairy.Options{Headless: true, Width: 24, Height: 24, View: view})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil || !dismissed || shell.confirms.len() != 0 {
		t.Fatal("cancelling the nested prompt did not dismiss the pending operation")
	}
}

func TestLaunchUpdateOutcome(t *testing.T) {
	const prefix = "page.setting.xxmi.builtin."
	for _, tc := range []struct {
		err    error
		launch bool
		title  string
	}{
		{nil, true, ""},
		{context.Canceled, false, ""},
		{errors.New("download failed"), true, T(prefix+"launchUpdateFailed", "importer", "GIMI")},
		{fmt.Errorf("install: %w", xxmi.ErrUpdateSelectionChanged), false, T(prefix + "updateSelectionChanged")},
		{errors.Join(xxmi.ErrUpdateRollback, errors.New("restore failed")), false, T(prefix + "updateRecoveryRequired")},
	} {
		a := &App{}
		launch := a.continueAfterLaunchUpdate("GIMI", tc.err)
		if launch != tc.launch || tc.title == "" && len(a.pendingToasts) != 0 ||
			tc.title != "" && (len(a.pendingToasts) != 1 || a.pendingToasts[0].title != tc.title) {
			t.Errorf("update error %v: launch=%v, toasts=%+v", tc.err, launch, a.pendingToasts)
		}
	}
}

func TestLibsSelectionRetriesUnappliedRequest(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, fairy.Quit)
	defer stop()
	a := App{ctx: ctx, deps: Deps{Events: NewEvents(), XXMI: xxmi.New()}}
	shell := a.NewShell()
	defer shell.Close()
	a.main = shell

	const action = "set-shared-version"
	var calls atomic.Int32
	var accepted bool
	if err := fairy.Main(func() error {
		view := func(*fairy.Cx) *fairy.El {
			q := &shell.confirms.confirmQueue
			if !accepted && len(q.items) == 1 {
				prompt := q.items[0]
				q.remove(prompt.id)
				prompt.OnResult(true)
				accepted = true
			}
			if accepted && !shell.xxmi.busy[action] && !shell.xxmi.busy["libs-download:"+sharedLibsScope] {
				fairy.Quit()
			}
			return fairy.Box()
		}
		if _, err := fairy.NewWindow(fairy.Options{Headless: true, Width: 24, Height: 24, View: view}); err != nil {
			return err
		}
		shell.applyLibsSelection(sharedLibsScope, action, func(context.Context) error {
			if calls.Add(1) == 1 {
				return windows.ERROR_VIRUS_INFECTED
			}
			return nil
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !accepted || calls.Load() != 2 {
		t.Fatalf("selection retry approved=%v, apply calls=%d", accepted, calls.Load())
	}
}

func TestLaunchDialog(t *testing.T) {
	tests := []struct {
		name    string
		message string
		want    string
	}{
		{"game folder", "XXMI_GAME_FOLDER_NOT_CONFIGURED: missing executable", dialogGameFolder},
		{"APMI process", "APMI_GAME_PROCESS_SELECTION_REQUIRED: set the Game process name", dialogAPMIProcess},
		{"runtime", "XXMI_RUNTIME_CORRUPTED: decode runtime manifest: unexpected EOF", dialogRuntimeRepair},
		{"resource tier", "WWMI_RESOURCE_TIER_DECISION_REQUIRED", dialogResourceTier},
		{"DirectX 11", "XXMI_D3D11_MODE_NOTICE_REQUIRED", dialogD3D11Mode},
		{"logging", "XXMI_LOGGING_ENABLED", dialogLogging},
		{"shader cache", "XXMI_SHADER_CACHE_DISABLED", dialogShaderCache},
		{"wounded effect", "WWMI_WOUNDED_FX_DECISION_REQUIRED", dialogWWMIWounded},
		{"DCR", "GIMI_DCR_ENABLED", dialogDCR},
		{"smooth motion", "NVIDIA_SMOOTH_MOTION_ENABLED", dialogSmoothMotion},
		{"combined", "GIMI_DCR_ENABLED\nNVIDIA_SMOOTH_MOTION_ENABLED", dialogLaunchBlockers},
		{
			"runtime before combined",
			"GIMI_DCR_ENABLED\nXXMI_RUNTIME_CORRUPTED: missing DLL\nNVIDIA_SMOOTH_MOTION_ENABLED",
			dialogRuntimeRepair,
		},
		{"unknown", "XXMI_BUSY", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := launchDialog(tt.message); got != tt.want {
				t.Errorf("launchDialog(%q) = %q, want %q", tt.message, got, tt.want)
			}
		})
	}
}

func TestLaunchFailureDoesNotOfferRepairForSecurityErrors(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
	}{
		{"blocked", &fs.PathError{Op: "statat", Path: "d3d11.dll", Err: windows.ERROR_VIRUS_INFECTED}},
		{"removed", &fs.PathError{Op: "statat", Path: "d3d11.dll", Err: windows.ERROR_VIRUS_DELETED}},
		{"Defender state unknown", xxmi.ErrDefenderOperation},
		{"verification failed", xxmi.ErrLibsVerification},
	} {
		t.Run(tt.name, func(t *testing.T) {
			app := App{xxmiOperations: newXXMIOperations()}
			app.launchFailed(launchRequest{importer: "ZZMI"}, fmt.Errorf("%s: %w", xxmi.LaunchBlockerRuntime, tt.err))
			if guard := &app.xxmiOperations.guard; guard.importer != "" {
				t.Fatalf("opened %s dialog for %s after %v", guard.dialog, guard.importer, tt.err)
			}
		})
	}
}

func TestReopenedImporterDoesNotOverwritePreviousSave(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	data, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	settings, err := setting.Open(ctx, filepath.Join(t.TempDir(), "settings.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = settings.Close() })
	service := xxmi.New()
	service.UseClient(settings.Client())
	service.UseAppData(data)
	const key = "GIMI"
	base, err := service.GetImporterConfig(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	base.Enabled = false
	base.Migoto.EnableHunting, base.Migoto.MuteWarnings = false, false
	if err := service.SaveImporterConfig(ctx, key, base); err != nil {
		t.Fatal(err)
	}

	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	a := App{
		ctx: ctx,
		deps: Deps{Events: NewEvents(), Settings: settings, XXMI: service, Ready: func(ctx context.Context) error {
			if calls.Add(1) == 1 {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
			return ctx.Err()
		}},
	}

	phase := 0
	stop := context.AfterFunc(ctx, fairy.Quit)
	defer stop()
	if err := fairy.Main(func() error {
		old := a.NewShell()
		first := base
		first.Migoto.EnableHunting = true
		old.saveImporter(&importerContext{key: key, p: &old.xxmi.importer, c: first}, nil)
		select {
		case <-started:
		case <-ctx.Done():
			return ctx.Err()
		}
		old.Close()
		current := a.NewShell()
		view := func(*fairy.Cx) *fairy.El {
			switch phase {
			case 0:
				if current.importerConfig(key).current {
					phase++
					close(release)
				}
			case 1:
				if !a.xxmiOperations.busy["save-importer:"+key] {
					saved := current.importerConfig(key)
					if saved.current {
						second := saved.value
						second.Migoto.MuteWarnings = true
						current.saveImporter(&importerContext{key: key, p: &current.xxmi.importer, c: second}, nil)
						phase++
					}
				}
			case 2:
				if !a.xxmiOperations.busy["save-importer:"+key] {
					phase++
					current.Close()
					fairy.Quit()
				}
			}
			return fairy.Box()
		}
		_, err := fairy.NewWindow(fairy.Options{Headless: true, Width: 24, Height: 24, View: view})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if phase != 3 {
		t.Fatalf("save sequence stopped at phase %d", phase)
	}
	cfg, err := service.GetImporterConfig(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Migoto.EnableHunting || !cfg.Migoto.MuteWarnings {
		t.Fatalf("saved config lost an edit: EnableHunting=%t, MuteWarnings=%t",
			cfg.Migoto.EnableHunting, cfg.Migoto.MuteWarnings)
	}
}

func TestFileBlockRetryStopsAtLaunchDispatch(t *testing.T) {
	a := &App{ctx: t.Context()}
	s := &Shell{App: a, ctx: t.Context()}
	a.main = s
	retries := 0
	retry := func() { retries++ }
	block := &fs.PathError{Op: "open", Path: "runtime.dll", Err: windows.ERROR_VIRUS_INFECTED}
	if a.showFileBlock(fs.ErrNotExist, "start-game", "launch", retry) {
		t.Fatal("ordinary missing file prompted for a retry")
	}
	if !a.showFileBlock(block, "start-game", "launch", retry) || s.confirms.len() != 1 {
		t.Fatal("expected a single launch preparation dialog")
	}
	prep := s.confirms.items[0]
	if prep.DismissOnly || prep.OnResult == nil {
		t.Fatal("preparation cannot be retried")
	}
	prep.OnResult(false)
	if retries != 0 {
		t.Fatal("dismissal retried the launch")
	}
	prep.OnResult(true)
	if retries != 1 {
		t.Fatal("confirmation did not retry once")
	}
	s.confirms.remove(prep.id)

	sent := fmt.Errorf("waiting for game: %w", &xxmi.LaunchDispatchedError{Err: block})
	if !a.showFileBlock(sent, "start-game", "launch", retry) || s.confirms.len() != 1 {
		t.Fatal("expected a single notice after launch dispatch")
	}
	if notice := s.confirms.items[0]; !notice.DismissOnly || notice.OnResult != nil {
		t.Fatal("a second launch was offered after dispatch")
	}
}

func TestFileBlockRetryWaitsForConfirmedFolderExclusion(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	store, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder, err := store.EnsureDir(appdata.XXMIDir)
	if err != nil {
		t.Fatal(err)
	}
	client, err := db.New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	service := xxmi.NewWithOptions(xxmi.Options{
		AddDefenderFolderExclusion: func(context.Context, string) (bool, error) {
			if calls.Add(1) == 1 {
				return false, errors.New("policy denied")
			}
			return true, nil
		},
		RemoveDefenderFolderExclusion: func(context.Context, string) error { return nil },
	})
	service.UseAppData(store)
	service.UseClient(client)
	a := &App{ctx: ctx, deps: Deps{XXMI: service}}
	s := &Shell{App: a, ctx: ctx}
	a.main = s
	blocked := &fs.PathError{Op: "write", Path: filepath.Join(folder, "d3d11.dll"), Err: windows.ERROR_VIRUS_DELETED}
	retried := false
	retry := func() { retried = true; fairy.Quit() }
	stop := context.AfterFunc(ctx, fairy.Quit)
	defer stop()
	var sawFailure bool
	if err := fairy.Main(func() error {
		if !a.showFileBlock(blocked, "launch", "launch", retry) || len(s.confirms.items) != 1 {
			return errors.New("missing approval dialog")
		}
		q := &s.confirms.confirmQueue
		dialog := q.items[0]
		if dialog.Run == nil || !strings.Contains(dialog.Description, folder) || calls.Load() != 0 {
			return errors.New("folder approval did not wait for the user")
		}
		view := func(*fairy.Cx) *fairy.El {
			if !sawFailure && len(q.items) == 1 && q.items[0].err != nil {
				sawFailure = true
				q.run(q.items[0])
			}
			return fairy.Box()
		}
		if _, err := fairy.NewWindow(fairy.Options{Headless: true, Width: 24, Height: 24, View: view}); err != nil {
			return err
		}
		q.run(dialog)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !sawFailure || !retried || calls.Load() != 2 || len(s.confirms.items) != 0 {
		t.Fatalf("failure shown=%v, retried=%v, registrations=%d, dialogs=%d",
			sawFailure, retried, calls.Load(), len(s.confirms.items))
	}
}
