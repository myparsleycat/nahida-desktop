package mod

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/watcher"
)

func TestWuwaWatchRegisteredGameAndManualGroups(t *testing.T) {
	ctx := t.Context()
	m, root := newTestMod(t, testSettings{})
	t.Cleanup(func() { _ = m.ServiceShutdown() })
	importer := "WWMI"
	mods := filepath.Join(root, "Mods")
	for _, dir := range []string{"group/sub/first", "group/second", "DISABLED group2/third", "group/DISABLED fourth"} {
		if err := os.MkdirAll(filepath.Join(mods, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.client.GamePaths.Insert(
		ctx,
		db.GamePathRow{Game: "Wuwa", Importer: &importer, ModFolderPath: mods},
	); err != nil {
		t.Fatal(err)
	}
	if err := m.SetManualSubGroup(ctx, filepath.Join(mods, "group", "sub"), true); err != nil {
		t.Fatal(err)
	}
	list, err := m.ListWuwaMods(ctx)
	if err != nil || len(list.Mods) != 4 {
		t.Fatalf("mods=%+v err=%v", list, err)
	}
	pending := map[string]bool{}
	for _, item := range list.Mods {
		if item.Active {
			pending[filepath.Join(item.Path, "test.ini")] = true
		}
	}
	if len(pending) != 2 {
		t.Fatalf("active: %v", pending)
	}
	events := make(chan string, 32)
	unlock := lockModDirectory(t, mods)
	m.WatchWuwaMods(ctx, func(path string) {
		select {
		case events <- path:
		default:
		}
	})
	select {
	case <-events:
	default:
		t.Fatal("missing initial inspection")
	}
	unlock()
	select {
	case <-events:
	case <-time.After(5 * time.Second):
		t.Fatal("no rescan after the WWMI root was unlocked")
	}
	for _, rel := range []string{"group/sub/first/test.ini", "group/second/test.ini"} {
		if err := os.WriteFile(filepath.Join(mods, rel), []byte("a"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.After(5 * time.Second)
	for len(pending) > 0 {
		select {
		case event := <-events:
			for path := range pending {
				if platform.SamePathFold(event, path) {
					delete(pending, path)
				}
			}
		case <-deadline:
			t.Fatalf("missing file events: %v", pending)
		}
	}
}

func TestWuwaWatchRecreatedRoot(t *testing.T) {
	m, root := newTestMod(t, testSettings{})
	t.Cleanup(func() { _ = m.ServiceShutdown() })
	mods := filepath.Join(root, "Mods")
	if err := os.Mkdir(mods, 0700); err != nil {
		t.Fatal(err)
	}
	importer := "WWMI"
	if err := m.client.GamePaths.Insert(t.Context(), db.GamePathRow{
		Game: "Wuwa", Importer: &importer, ModFolderPath: mods,
	}); err != nil {
		t.Fatal(err)
	}

	events := make(chan string, 16)
	m.WatchWuwaMods(t.Context(), func(path string) {
		select {
		case events <- path:
		default:
		}
	})
	waitFor := func(want string) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case path := <-events:
				if (want == "" && path == "") || platform.SamePathFold(path, want) {
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for WWMI change (empty path means full scan): %q", want)
			}
		}
	}
	waitFor("")

	if err := os.Remove(mods); err != nil {
		t.Fatal(err)
	}
	waitFor("")
	if err := os.Mkdir(mods, 0700); err != nil {
		t.Fatal(err)
	}
	waitFor("")

	physical, err := platform.FinalPath(mods)
	if err != nil {
		t.Fatal(err)
	}
	ini := filepath.Join(physical, "mod.ini")
	if err := os.WriteFile(ini, nil, 0600); err != nil {
		t.Fatal(err)
	}
	waitFor(ini)
}

func TestWuwaExpandedGroupAndDownloadThroughJunction(t *testing.T) {
	ctx := t.Context()
	m, root := newTestMod(t, testSettings{})
	t.Cleanup(func() { _ = m.ServiceShutdown() })
	mods := filepath.Join(root, "Mods")
	storage := filepath.Join(root, "mod storage")
	for _, name := range []string{"A", "B"} {
		if err := os.MkdirAll(filepath.Join(storage, "category", "character", name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	createJunction(t, storage, mods)
	t.Cleanup(func() {
		if err := os.Remove(mods); err != nil {
			t.Error(err)
		}
	})
	importer := "WWMI"
	if err := m.client.GamePaths.Insert(
		ctx,
		db.GamePathRow{Game: "Wuwa", Importer: &importer, ModFolderPath: mods},
	); err != nil {
		t.Fatal(err)
	}
	category := filepath.Join(mods, "category")
	before, err := m.ListWuwaMods(ctx)
	if err != nil || len(before.Mods) != 1 {
		t.Fatalf("initial list=%+v err=%v", before, err)
	}
	offline := filepath.Join(root, "offline")
	if err := os.Rename(storage, offline); err != nil {
		t.Fatal(err)
	}
	changes := make(chan string, 1)
	m.WatchWuwaMods(ctx, func(path string) {
		select {
		case changes <- path:
		default:
		}
	})
	select {
	case <-changes:
	default:
		t.Fatal("watcher did not start")
	}
	if err := os.Rename(offline, storage); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changes:
	case <-time.After(5 * time.Second):
		t.Fatal("no rescan after junction target returned")
	}
	if err := m.SetGroupExpanded(ctx, category, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changes:
	default:
		t.Error("changing group boundaries did not schedule inspection")
	}
	if _, err := m.ResolveWuwaMod(ctx, before.Mods[0]); err == nil {
		t.Error("stale parent can still be opened in Fixer")
	}

	registerActiveModDownload(t, m, "downloading", filepath.Join(category, "character", "B", "pending.ini"))
	t.Cleanup(func() { _ = m.transfer.ServiceShutdown() })
	after, err := m.ListWuwaMods(ctx)
	if err != nil || len(after.Mods) != 2 || filepath.Base(after.Mods[0].Path) != "A" || after.Mods[0].Downloading ||
		filepath.Base(after.Mods[1].Path) != "B" || !after.Mods[1].Downloading {
		t.Fatalf("expanded list=%+v err=%v", after, err)
	}
	if _, err := m.ResolveWuwaMod(ctx, after.Mods[1]); err == nil {
		t.Error("downloading mod can be opened in Fixer")
	}
	selected := after.Mods[0]
	if _, err := m.ResolveWuwaMod(ctx, selected); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(selected.Path, filepath.Join(root, "original")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(selected.Path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ResolveWuwaMod(ctx, selected); err == nil {
		t.Error("a replacement directory can be opened from the original warning")
	}
}

func TestWuwaInaccessibleGroupKeepsSiblings(t *testing.T) {
	ctx := t.Context()
	m, root := newTestMod(t, testSettings{})
	t.Cleanup(func() { _ = m.ServiceShutdown() })
	mods := filepath.Join(root, "Mods")
	for _, group := range []string{"active", "DISABLED other"} {
		if err := os.MkdirAll(filepath.Join(mods, group, "mod"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	importer := "WWMI"
	if err := m.client.GamePaths.Insert(
		ctx,
		db.GamePathRow{Game: "Wuwa", Importer: &importer, ModFolderPath: mods},
	); err != nil {
		t.Fatal(err)
	}
	lockModDirectory(t, filepath.Join(mods, "DISABLED other"))
	list, err := m.ListWuwaMods(ctx)
	if err != nil || len(list.Mods) != 1 || !list.Mods[0].Active {
		t.Fatalf("list with locked sibling=%+v err=%v", list, err)
	}
}

func lockModDirectory(t *testing.T, path string) func() {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(
		name,
		windows.GENERIC_READ,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}
	unlock := sync.OnceFunc(func() { _ = windows.CloseHandle(handle) })
	t.Cleanup(unlock)
	return unlock
}

func TestWaitForWatchedPathRequiresTwoMatchingSnapshots(t *testing.T) {
	first := watchedPathSnapshot{kind: 0, fileCount: 1, totalSize: 1, latestModifiedAt: 1}
	second := watchedPathSnapshot{kind: 0, fileCount: 1, totalSize: 2, latestModifiedAt: 2}
	snapshots := []watchedPathSnapshot{first, second, second, second}
	calls := 0
	sleeps := 0

	waitForWatchedPath(
		watcher.Event{Path: "mod.ini", Op: watcher.Write},
		func() bool { return true },
		time.Millisecond,
		10,
		func(string) (*watchedPathSnapshot, error) {
			result := snapshots[calls]
			calls++
			return &result, nil
		},
		func(time.Duration) { sleeps++ },
	)

	if calls != 4 || sleeps != 3 {
		t.Fatalf("calls = %d, sleeps = %d", calls, sleeps)
	}
}

func TestWaitForWatchedPathSkipsRemovedPaths(t *testing.T) {
	called := false
	waitForWatchedPath(
		watcher.Event{Path: "removed", Op: watcher.Remove},
		func() bool { return true },
		time.Millisecond,
		10,
		func(string) (*watchedPathSnapshot, error) {
			called = true
			return nil, nil
		},
		func(time.Duration) { called = true },
	)
	if called {
		t.Fatal("remove event should not wait for a path snapshot")
	}
}

func TestGetWatchedPathSnapshotRecursesLikeElectron(t *testing.T) {
	root := t.TempDir()
	subdir := filepath.Join(root, "nested")
	if err := os.Mkdir(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "one.bin"), []byte("123"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subdir, "two.bin"), []byte("4567"), 0o600); err != nil {
		t.Fatal(err)
	}

	snapshot, err := getWatchedPathSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot == nil || snapshot.kind != fs.ModeDir || snapshot.fileCount != 2 ||
		snapshot.directoryCount != 2 || snapshot.totalSize != 7 || snapshot.latestModifiedAt == 0 {
		t.Fatalf("snapshot = %#v", snapshot)
	}
}

func TestWatchGameKeepsPreviousWatcherWhenGamePathIsMissing(t *testing.T) {
	service, _ := newTestMod(t, testSettings{})
	previous := &managedWatcher{}
	service.gameWatcher = previous

	if err := service.WatchGame(context.Background(), "missing"); err != nil {
		t.Fatal(err)
	}
	if service.gameWatcher != previous {
		t.Fatal("missing game path replaced the existing watcher")
	}
	service.gameWatcher = nil
}
