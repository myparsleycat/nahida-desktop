package fixinspection

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
	wuwafixer "nahida.live/desktop/internal/tools/wuwa_fixer"
	"nahida.live/desktop/internal/transfer"
)

type testPreviewer struct {
	version string
	prepare func(context.Context, bool) error
	preview func(wuwafixer.PreviewTool, string) (wuwafixer.Preview, error)
	calls   atomic.Int32
	result  wuwafixer.Preview
	err     error
	start   chan struct{}
	during  func()
}

func (p *testPreviewer) PreparePreview(ctx context.Context, refresh bool) (wuwafixer.PreviewTool, error) {
	if p.prepare != nil {
		if err := p.prepare(ctx, refresh); err != nil {
			return wuwafixer.PreviewTool{}, err
		}
	}
	return wuwafixer.PreviewTool{Version: p.version}, nil
}

func (p *testPreviewer) Preview(
	ctx context.Context,
	tool wuwafixer.PreviewTool,
	path string,
) (wuwafixer.Preview, error) {
	p.calls.Add(1)
	if p.preview != nil {
		return p.preview(tool, path)
	}
	if p.during != nil {
		p.during()
	}
	if p.start != nil {
		close(p.start)
		<-ctx.Done()
	}
	return p.result, p.err
}

func TestWuwaInspectionPersistence(t *testing.T) {
	ctx := t.Context()
	client := openToolsTestDB(t)
	path := t.TempDir()
	if err := os.WriteFile(filepath.Join(path, "모드.ini"), []byte("hash=123"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "DISABLED_BACKUP_모드.ini"), []byte("hash=456"), 0600); err != nil {
		t.Fatal(err)
	}
	path, id, err := platform.RegularDirectoryIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	modList := mod.WuwaMods{
		Registered: true,
		Mods:       []mod.WuwaMod{{GameID: "game", Relative: "group/mod", Active: true, Path: path, DirectoryID: id}},
	}
	tool := &testPreviewer{version: "v4", result: wuwafixer.Preview{Signature: "first", INIs: 2}}
	open := func() *Service {
		s := New()
		s.UseClient(client)
		s.wuwa.tool = tool
		s.wuwa.list = func(context.Context) (mod.WuwaMods, error) { return modList, nil }
		t.Cleanup(func() { _ = s.Shutdown() })
		return s
	}
	s := open()
	inspect := func(calls int32, count int) {
		t.Helper()
		if err := s.inspectWuwa(ctx, wuwaRequest{full: true}); err != nil {
			t.Fatal(err)
		}
		if snap := s.fixInspectionSnapshot(); len(snap.Wuwa) != count || tool.calls.Load() != calls {
			t.Fatalf("calls=%d warnings=%+v", tool.calls.Load(), snap)
		}
	}
	inspect(1, 1)
	s = open()
	inspect(1, 1)
	if s.fixInspectionSnapshot().WuwaNotice != 0 {
		t.Fatal("restored warning opened as new")
	}
	first := s.fixInspectionSnapshot().Wuwa[0]
	if err := s.DismissWuwa(ctx, first); err != nil {
		t.Fatal(err)
	}
	s = open()
	inspect(1, 0)
	saved := modList.Mods
	modList.Mods = nil
	modList.Unavailable = map[string][]string{"game": {"group"}}
	inspect(1, 0)
	modList.Mods = saved
	modList.Unavailable = nil
	modList.Mods[0].Active = false
	inspect(1, 0)
	modList.Mods[0].Active = true
	inspect(2, 0)
	tool.version = "new-rules"
	inspect(3, 0)
	tool.version = "new-tool"
	tool.result.Signature = "different"
	inspect(4, 1)
	if err := s.DismissWuwa(ctx, first); err != nil {
		t.Fatal(err)
	}
	tool.version = "retry"
	tool.err = errors.New("incomplete preview")
	inspect(5, 1)
	tool.err = nil
	disabled := filepath.Join(path, "DISABLED nested")
	if err := os.Mkdir(disabled, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(disabled, "test.ini"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	inspect(5, 0)
	if err := os.Rename(disabled, filepath.Join(path, "nested")); err != nil {
		t.Fatal(err)
	}
	tool.result = wuwafixer.Preview{}
	inspect(6, 0)
	modList.Registered = false
	inspect(6, 0)
	rows, err := client.AppState.ListByPrefix(ctx, wuwaPrefix)
	if err != nil || len(rows) != 0 {
		t.Fatalf("orphaned cache: %v %v", rows, err)
	}
}

func TestWuwaDHashNotificationChange(t *testing.T) {
	targets := wuwaTestMods(t)
	synctest.Test(t, func(t *testing.T) {
		s := New()
		s.UseClient(openToolsTestDB(t))
		t.Cleanup(func() { _ = s.Shutdown() })
		tool := &testPreviewer{version: "v4"}
		tool.preview = func(tool wuwafixer.PreviewTool, path string) (wuwafixer.Preview, error) {
			if platform.SamePathFold(path, targets[0].Path) {
				if tool.DisableDHash {
					return wuwafixer.Preview{}, nil
				}
				return wuwafixer.Preview{Signature: "dhash", INIs: 1}, nil
			}
			if tool.DisableDHash {
				return wuwafixer.Preview{Signature: "general", INIs: 1}, nil
			}
			return wuwafixer.Preview{Signature: "mixed", INIs: 2}, nil
		}
		s.StartWuwa(tool, func(context.Context) (mod.WuwaMods, error) {
			return mod.WuwaMods{Registered: true, Mods: targets}, nil
		}, true)
		check := func(count, inis int) {
			t.Helper()
			synctest.Wait()
			time.Sleep(2 * time.Second)
			synctest.Wait()
			got := s.fixInspectionSnapshot().Wuwa
			if len(got) != count || got[count-1].Mod != targets[1] || got[count-1].Preview.INIs != inis {
				t.Fatalf("want %d warnings, %d INIs for mixed mod, got %+v", count, inis, got)
			}
		}
		check(1, 1)
		s.SetWuwaDHashNotification(true)
		check(2, 2)
		s.SetWuwaDHashNotification(false)
		check(1, 1)
	})
}

type cancelAfterWuwaCommit struct {
	context.Context
	cancel context.CancelFunc
	queue  *wuwaQueue
}

func (c cancelAfterWuwaCommit) Err() error {
	if len(c.queue.cache) != 0 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestWuwaCanceledPublication(t *testing.T) {
	s := New()
	s.UseClient(openToolsTestDB(t))
	t.Cleanup(func() { _ = s.Shutdown() })
	targets := wuwaTestMods(t)
	s.wuwa.tool = &testPreviewer{version: "v4", result: wuwafixer.Preview{Signature: "fix"}}
	s.wuwa.list = func(context.Context) (mod.WuwaMods, error) {
		return mod.WuwaMods{Registered: true, Mods: targets}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := s.inspectWuwa(cancelAfterWuwaCommit{ctx, cancel, &s.wuwa}, wuwaRequest{full: true})
	if !errors.Is(err, context.Canceled) || len(s.fixInspectionSnapshot().Wuwa) != 0 {
		t.Fatalf("canceled publication: %v, %v", err, s.fixInspectionSnapshot())
	}
	for range 2 {
		if err := s.inspectWuwa(t.Context(), wuwaRequest{full: true}); err != nil {
			t.Fatal(err)
		}
		if got := s.fixInspectionSnapshot(); got.WuwaNotice != 1 || len(got.Wuwa) != len(targets) {
			t.Fatalf("expected one notice after retry, got %+v", got)
		}
	}
}

func TestWuwaDownloadAfterDiscovery(t *testing.T) {
	s := New()
	s.UseClient(openToolsTestDB(t))
	t.Cleanup(func() { _ = s.Shutdown() })
	transfers := transfer.New()
	t.Cleanup(func() { _ = transfers.ServiceShutdown() })
	m := mod.NewWithOptions(mod.Options{Transfer: transfers})
	m.UseClient(s.client)
	t.Cleanup(func() { _ = m.ServiceShutdown() })
	root := t.TempDir()
	importer := "WWMI"
	if err := s.client.GamePaths.Insert(
		t.Context(),
		db.GamePathRow{Game: "Wuwa", Importer: &importer, ModFolderPath: root},
	); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", "c"} {
		path := filepath.Join(root, "group", name)
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "mod.ini"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	start := func(name string) {
		t.Helper()
		if _, err := transfers.Create(
			transfer.CreateParams{
				PID:              name,
				Name:             name,
				Type:             "download",
				InitialStatus:    transfer.StatusProgress,
				ManualStart:      true,
				DestinationPaths: []string{filepath.Join(root, "group", name, "mod.ini")},
			},
		); err != nil {
			t.Fatal(err)
		}
	}
	tool := &testPreviewer{version: "v4", result: wuwafixer.Preview{Signature: "fix"}}
	tool.prepare = func(context.Context, bool) error { start("a"); return nil }
	tool.during = func() { tool.during = nil; start("b") }
	s.wuwa.tool = tool
	s.wuwa.list = m.ListWuwaMods
	if err := s.inspectWuwa(t.Context(), wuwaRequest{full: true}); err != nil {
		t.Fatal(err)
	}
	if got := s.fixInspectionSnapshot().Wuwa; len(got) != 1 || filepath.Base(got[0].Mod.Path) != "c" ||
		tool.calls.Load() != 2 {
		t.Fatalf("preview calls=%d, warnings=%v", tool.calls.Load(), got)
	}
}

func TestWuwaDownloadEndsWithoutFileEvent(t *testing.T) {
	targets := wuwaTestMods(t)
	synctest.Test(t, func(t *testing.T) {
		s := New()
		s.UseClient(openToolsTestDB(t))
		t.Cleanup(func() { _ = s.Shutdown() })
		tool := &testPreviewer{version: "v4", result: wuwafixer.Preview{Signature: "fix"}}
		var downloading atomic.Bool
		downloading.Store(true)
		s.StartWuwa(tool, func(context.Context) (mod.WuwaMods, error) {
			targets[0].Downloading = downloading.Load()
			return mod.WuwaMods{Registered: true, Mods: targets}, nil
		}, true)
		synctest.Wait()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if warnings := s.fixInspectionSnapshot().Wuwa; len(warnings) != 1 || warnings[0].Mod != targets[1] {
			t.Fatalf("during download: %v", warnings)
		}
		downloading.Store(false)
		time.Sleep(time.Minute)
		synctest.Wait()
		if warnings := s.fixInspectionSnapshot().Wuwa; len(warnings) != 2 || tool.calls.Load() != 2 {
			t.Fatalf("after download: calls=%d warnings=%v", tool.calls.Load(), warnings)
		}
	})
}

func TestWuwaWarningDirectoryIdentity(t *testing.T) {
	ctx := t.Context()
	s := New()
	s.UseClient(openToolsTestDB(t))
	t.Cleanup(func() { _ = s.Shutdown() })
	m := mod.New()
	m.UseClient(s.client)
	t.Cleanup(func() { _ = m.ServiceShutdown() })
	root := t.TempDir()
	importer := "WWMI"
	if err := s.client.GamePaths.Insert(
		ctx,
		db.GamePathRow{Game: "Wuwa", Importer: &importer, ModFolderPath: root},
	); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "group", "first")
	create := func(path string) {
		t.Helper()
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "test.ini"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	create(path)
	tool := &testPreviewer{version: "v4", result: wuwafixer.Preview{Signature: "fix"}}
	s.wuwa.tool = tool
	s.wuwa.list = m.ListWuwaMods
	inspect := func(count int) []WuwaWarning {
		t.Helper()
		if err := s.inspectWuwa(ctx, wuwaRequest{full: true}); err != nil {
			t.Fatal(err)
		}
		warnings := s.fixInspectionSnapshot().Wuwa
		if len(warnings) != count {
			t.Fatalf("expected %d warnings, got %v", count, warnings)
		}
		return warnings
	}
	original := inspect(1)[0]
	if err := os.Rename(path, filepath.Join(root, "saved")); err != nil {
		t.Fatal(err)
	}
	create(path)
	tool.err = errors.New("incomplete preview")
	inspect(0)
	tool.err = nil
	replacement := inspect(1)[0]
	if err := s.DismissWuwa(ctx, original); err != nil {
		t.Fatal(err)
	}
	if len(s.fixInspectionSnapshot().Wuwa) != 1 {
		t.Error("dismissal from an old notification hid the replacement")
	}
	if err := s.DismissWuwa(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	renamed := filepath.Join(root, "group", "renamed")
	if err := os.Rename(path, renamed); err != nil {
		t.Fatal(err)
	}
	inspect(0)
	tool.version = "new-rules"
	tool.result.Signature = "different"
	inspect(1)

	tool.version = "retry"
	tool.err = errors.New("interrupted preview")
	tool.during = func() {
		if err := os.Rename(renamed, filepath.Join(root, "moved")); err != nil {
			t.Fatal(err)
		}
		create(renamed)
	}
	inspect(0)
}

func TestWuwaPreparationFailureFiltersWarnings(t *testing.T) {
	s := New()
	s.UseClient(openToolsTestDB(t))
	t.Cleanup(func() { _ = s.Shutdown() })
	targets := wuwaTestMods(t)
	tool := &testPreviewer{version: "v4", result: wuwafixer.Preview{Signature: "fix"}}
	s.wuwa.tool = tool
	s.SetWuwaDHashNotification(true)
	s.wuwa.list = func(context.Context) (mod.WuwaMods, error) {
		return mod.WuwaMods{Registered: true, Mods: targets}, nil
	}
	if err := s.inspectWuwa(t.Context(), wuwaRequest{full: true}); err != nil {
		t.Fatal(err)
	}
	tool.prepare = func(context.Context, bool) error { return os.ErrNotExist }
	targets[0].Active = false
	if err := s.inspectWuwa(t.Context(), wuwaRequest{full: true}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("prepare error: %v", err)
	}
	if got := s.fixInspectionSnapshot().Wuwa; len(got) != 1 || got[0].Mod != targets[1] {
		t.Fatalf("expected only the active mod, got %v", got)
	}
	reopened := New()
	reopened.UseClient(s.client)
	t.Cleanup(func() { _ = reopened.Shutdown() })
	reopened.wuwa.tool = tool
	reopened.wuwa.list = s.wuwa.list
	if err := reopened.inspectWuwa(t.Context(), wuwaRequest{full: true}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("prepare error: %v", err)
	}
	if got := reopened.fixInspectionSnapshot().Wuwa; len(got) != 0 {
		t.Fatalf("restored warnings from a scan that included dHash: %v", got)
	}
}

func TestWuwaInterruptedRulesRefresh(t *testing.T) {
	targets := wuwaTestMods(t)
	synctest.Test(t, func(t *testing.T) {
		s := New()
		s.UseClient(openToolsTestDB(t))
		t.Cleanup(func() { _ = s.Shutdown() })
		started := make(chan struct{})
		tool := &testPreviewer{version: "v4", result: wuwafixer.Preview{Signature: "fix"}}
		tool.prepare = func(ctx context.Context, refresh bool) error {
			if !refresh {
				return os.ErrNotExist
			}
			select {
			case <-started:
				return nil
			default:
				close(started)
				<-ctx.Done()
				return ctx.Err()
			}
		}
		s.StartWuwa(tool, func(context.Context) (mod.WuwaMods, error) {
			return mod.WuwaMods{Registered: true, Mods: targets}, nil
		}, true)
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("rule refresh did not start")
		}
		s.QueueWuwaChange("")
		synctest.Wait()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := s.fixInspectionSnapshot().Wuwa; len(got) != len(targets) {
			t.Fatalf("missing warnings after interrupted refresh: %v", got)
		}
	})
}

func wuwaTestMods(t *testing.T) []mod.WuwaMod {
	t.Helper()
	root, err := platform.FinalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var targets []mod.WuwaMod
	for _, name := range []string{"first", "second"} {
		path := filepath.Join(root, name)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "mod.ini"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		_, id, err := platform.RegularDirectoryIdentity(path)
		if err != nil {
			t.Fatal(err)
		}
		targets = append(
			targets,
			mod.WuwaMod{GameID: "game", Relative: name, Path: path, Active: true, DirectoryID: id},
		)
	}
	return targets
}

func TestWuwaChangeWhilePreviewing(t *testing.T) {
	s := New()
	s.UseClient(openToolsTestDB(t))
	t.Cleanup(func() { _ = s.Shutdown() })
	targets := wuwaTestMods(t)
	q := &s.wuwa
	q.enabled = true
	q.wake = make(chan struct{}, 1)
	q.list = func(context.Context) (mod.WuwaMods, error) { return mod.WuwaMods{Registered: true, Mods: targets}, nil }
	tool := &testPreviewer{version: "v4", result: wuwafixer.Preview{Signature: "first"}}
	q.tool = tool
	tool.during = func() {
		tool.during = nil
		for _, name := range []string{"mod.ini", "asset.buf", "mod.ini"} {
			s.QueueWuwaChange(filepath.Join(targets[0].Path, name))
		}
	}
	if err := s.inspectWuwa(t.Context(), wuwaRequest{full: true}); err != nil {
		t.Fatal(err)
	}
	if len(s.warnings) != 1 || s.warnings[0].Mod != targets[1] {
		t.Fatalf("published stale warning: %v", s.warnings)
	}
	req := q.pending
	q.pending = wuwaRequest{}
	tool.result.Signature = "latest"
	if err := s.inspectWuwa(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if len(s.warnings) != 2 || tool.calls.Load() != 3 || s.warnings[0].Preview.Signature != "latest" ||
		s.warnings[1].Preview.Signature != "first" {
		t.Fatalf("calls=%d warnings=%v", tool.calls.Load(), s.warnings)
	}
}

func TestWuwaContinuousChangesOnlyDelayBusyMod(t *testing.T) {
	targets := wuwaTestMods(t)
	synctest.Test(t, func(t *testing.T) {
		s := New()
		s.UseClient(openToolsTestDB(t))
		t.Cleanup(func() { _ = s.Shutdown() })
		tool := &testPreviewer{version: "v4", result: wuwafixer.Preview{Signature: "fix"}}
		s.StartWuwa(tool, func(context.Context) (mod.WuwaMods, error) {
			return mod.WuwaMods{Registered: true, Mods: targets}, nil
		}, true)
		synctest.Wait()
		for range 30 {
			time.Sleep(500 * time.Millisecond)
			s.QueueWuwaChange(filepath.Join(targets[1].Path, "mod.ini"))
			synctest.Wait()
		}
		if warnings := s.fixInspectionSnapshot().Wuwa; len(warnings) != 1 || warnings[0].Mod != targets[0] ||
			tool.calls.Load() != 1 {
			t.Fatalf("during writes: calls=%d warnings=%v", tool.calls.Load(), warnings)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if warnings := s.fixInspectionSnapshot().Wuwa; len(warnings) != 2 || tool.calls.Load() != 2 {
			t.Fatalf("after writes: calls=%d warnings=%v", tool.calls.Load(), warnings)
		}
	})
}

func TestWuwaInstallPromptWaitsForDisplay(t *testing.T) {
	s := New()
	s.UseClient(openToolsTestDB(t))
	t.Cleanup(func() { _ = s.Shutdown() })
	registered := false
	s.wuwa.tool = &testPreviewer{}
	s.wuwa.list = func(context.Context) (mod.WuwaMods, error) { return mod.WuwaMods{Registered: registered}, nil }
	check := func(want bool) {
		t.Helper()
		if err := s.inspectWuwa(t.Context(), wuwaRequest{full: true}); err != nil {
			t.Fatal(err)
		}
		if s.fixInspectionSnapshot().InstallWuwa != want {
			t.Fatalf("expected install prompt=%t", want)
		}
	}
	check(false)
	registered = true
	check(true)
	check(true)
	if err := s.WuwaInstallShown(t.Context()); err != nil {
		t.Fatal(err)
	}
	registered = false
	check(false)
	registered = true
	check(false)
}

func TestWuwaDisableDiscardsLatePreview(t *testing.T) {
	s := New()
	s.UseClient(openToolsTestDB(t))
	t.Cleanup(func() { _ = s.Shutdown() })
	targets := wuwaTestMods(t)
	tool := &testPreviewer{start: make(chan struct{}), version: "v4", result: wuwafixer.Preview{Signature: "late"}}
	s.StartWuwa(tool, func(context.Context) (mod.WuwaMods, error) {
		return mod.WuwaMods{Registered: true, Mods: targets[:1]}, nil
	}, true)
	select {
	case <-tool.start:
	case <-time.After(5 * time.Second):
		t.Fatal("preview did not start")
	}
	s.SetWuwaEnabled(false)
	rows, err := s.client.AppState.ListByPrefix(t.Context(), wuwaPrefix)
	if err != nil || len(rows) != 0 || len(s.fixInspectionSnapshot().Wuwa) != 0 {
		t.Fatalf("late result: %v %v", rows, err)
	}
}
