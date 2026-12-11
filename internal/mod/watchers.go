package mod

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/watcher"
)

const watcherSettleDelay = 800 * time.Millisecond

func (m *Mod) watcherReporter(path string) func(error) {
	throttle := &infra.DiagnosticThrottle{}
	return func(err error) {
		throttle.Report(
			m.log,
			err,
			"Mod",
			infra.Diagnostic{
				Severity:        infra.DiagnosticWarn,
				Operation:       "watch",
				Stage:           "read",
				ThrottleSubject: path,
				Fields:          map[string]any{"path": path},
			},
		)
	}
}

const (
	watcherReadyInterval = 200 * time.Millisecond
	watcherReadyAttempts = 10
)

type managedWatcher struct {
	root    string
	depth   int
	watcher *watcher.Watcher

	mu        sync.Mutex
	timer     *time.Timer
	token     uint64
	closed    bool
	wg        sync.WaitGroup
	eventName string
	emit      func(string, ...any)
	report    func(error)
	// changed runs for every raw event, before the settled event is emitted.
	changed func()
}

func (m *Mod) WatchGame(ctx context.Context, gameID string) error {
	m.watchMu.Lock()
	defer m.watchMu.Unlock()

	path, err := m.GetGamePath(ctx, gameID)
	if err != nil {
		return err
	}
	if path == nil {
		return nil
	}
	watcher, err := newManagedWatcher(*path, 1, "mod:update-game", m.emitEvent, m.watcherReporter(*path))
	if err != nil {
		return err
	}
	watcher.onChange(func() {
		m.invalidateClassifiedFolders(gameID)
		m.InvalidateLibraries()
	})
	return m.replaceWatcher(ctx, true, watcher)
}

func (m *Mod) WatchCharacter(ctx context.Context, characterPath string) error {
	m.watchMu.Lock()
	defer m.watchMu.Unlock()

	game, err := m.ownedPath(ctx, characterPath)
	if err != nil {
		return err
	}
	watcher, err := newManagedWatcher(
		characterPath,
		1,
		"mod:update-mods",
		m.emitEvent,
		m.watcherReporter(characterPath),
	)
	if err != nil {
		return err
	}
	watcher.onChange(func() {
		m.invalidateClassifiedFolders(game.ID)
		m.InvalidateLibraries()
	})
	return m.replaceWatcher(ctx, false, watcher)
}

func (m *Mod) ServiceShutdown() error {
	m.watchMu.Lock()
	game, character := m.gameWatcher, m.characterWatcher
	m.gameWatcher, m.characterWatcher = nil, nil
	m.watchMu.Unlock()
	return errors.Join(closeManagedWatcher(game), closeManagedWatcher(character), m.compression.stop())
}

func (m *Mod) replaceWatcher(ctx context.Context, game bool, next *managedWatcher) error {
	if err := ctx.Err(); err != nil {
		return errors.Join(err, closeManagedWatcher(next))
	}
	var previous *managedWatcher
	if game {
		previous, m.gameWatcher = m.gameWatcher, next
	} else {
		previous, m.characterWatcher = m.characterWatcher, next
	}
	return closeManagedWatcher(previous)
}

func (m *Mod) emitEvent(name string, data ...any) {
	if m.emit != nil {
		m.emit(name, data...)
	}
}

func newManagedWatcher(
	root string,
	depth int,
	eventName string,
	emit func(string, ...any),
	reports ...func(error),
) (*managedWatcher, error) {
	root, err := validDirectory(root)
	if err != nil {
		return nil, err
	}
	managed := &managedWatcher{root: root, depth: depth, eventName: eventName, emit: emit}
	managed.report = func(err error) {
		for _, report := range reports {
			if err != nil {
				report(err)
			}
		}
	}
	service, err := watcher.WatchTree([]string{root}, watcher.TreeConfig{
		Depth:   depth,
		Ops:     watcher.All,
		OnError: managed.report,
	}, func(event watcher.Event) {
		managed.schedule(event)
	})
	if err != nil {
		return nil, err
	}
	managed.watcher = service
	return managed, nil
}

func (m *managedWatcher) onChange(changed func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.changed = changed
}

func (m *managedWatcher) schedule(event watcher.Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	if m.changed != nil {
		m.changed()
	}
	m.token++
	token := m.token
	if m.timer != nil && m.timer.Stop() {
		m.wg.Done()
	}
	m.wg.Add(1)
	var timer *time.Timer
	timer = time.AfterFunc(watcherSettleDelay, func() {
		defer m.wg.Done()
		m.mu.Lock()
		if m.timer == timer {
			m.timer = nil
		}
		current := !m.closed && token == m.token
		m.mu.Unlock()
		if !current {
			return
		}

		waitForWatchedPath(
			event,
			func() bool { return m.isCurrent(token) },
			watcherReadyInterval,
			watcherReadyAttempts,
			getWatchedPathSnapshot,
			time.Sleep,
			m.report,
		)
		if m.isCurrent(token) {
			m.emit(m.eventName)
		}
	})
	m.timer = timer
}

func (m *managedWatcher) isCurrent(token uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.closed && token == m.token
}

func (m *managedWatcher) close() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	m.closed = true
	m.token++
	if m.timer != nil && m.timer.Stop() {
		m.wg.Done()
	}
	m.timer = nil
	m.mu.Unlock()

	err := m.watcher.Close()
	m.wg.Wait()
	return err
}

func closeManagedWatcher(managed *managedWatcher) error {
	return managed.close()
}

type watchedPathSnapshot struct {
	kind             fs.FileMode
	fileCount        int
	directoryCount   int
	totalSize        int64
	latestModifiedAt int64
}

func waitForWatchedPath(
	event watcher.Event,
	isCurrent func() bool,
	interval time.Duration,
	attempts int,
	snapshot func(string) (*watchedPathSnapshot, error),
	sleep func(time.Duration),
	reports ...func(error),
) {
	if event.Op == watcher.Remove {
		return
	}
	var lastErr error
	defer func() {
		for _, report := range reports {
			if report != nil && lastErr != nil && !errors.Is(lastErr, fs.ErrNotExist) {
				report(lastErr)
			}
		}
	}()
	for range attempts {
		if !isCurrent() {
			lastErr = nil
			return
		}
		current, err := snapshot(event.Path)
		lastErr = err
		if err != nil {
			if !isTransientWatcherError(err) {
				return
			}
			sleep(interval)
			continue
		}
		if current == nil {
			return
		}

		sleep(interval)
		if !isCurrent() {
			lastErr = nil
			return
		}
		next, err := snapshot(event.Path)
		lastErr = err
		if err == nil && next != nil && *current == *next {
			return
		}
		if err != nil && !isTransientWatcherError(err) {
			return
		}
		sleep(interval)
	}
}

func getWatchedPathSnapshot(path string) (*watchedPathSnapshot, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	snapshot := &watchedPathSnapshot{
		kind:             info.Mode().Type(),
		latestModifiedAt: info.ModTime().UnixNano(),
	}
	if info.Mode().IsRegular() {
		snapshot.fileCount = 1
		snapshot.totalSize = info.Size()
		return snapshot, nil
	}
	if !info.IsDir() {
		return nil, nil
	}

	snapshot.directoryCount = 1
	defer holdScanDisk(path)()
	pending := []string{path}
	for len(pending) > 0 {
		index := len(pending) - 1
		current := pending[index]
		pending = pending[:index]
		entries, err := os.ReadDir(current)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			entryPath := filepath.Join(current, entry.Name())
			// Stat opens the file, which reports the size of a file still being written; the directory
			// listing can lag behind it.
			entryInfo, err := os.Stat(entryPath)
			if err != nil {
				return nil, err
			}
			if modifiedAt := entryInfo.ModTime().UnixNano(); modifiedAt > snapshot.latestModifiedAt {
				snapshot.latestModifiedAt = modifiedAt
			}
			if entryInfo.IsDir() {
				snapshot.directoryCount++
				// A junction is not followed: it can lead outside the watched folder or back above it.
				if entry.Type()&(fs.ModeSymlink|fs.ModeIrregular) == 0 {
					pending = append(pending, entryPath)
				}
				continue
			}
			if entryInfo.Mode().IsRegular() {
				snapshot.fileCount++
				snapshot.totalSize += entryInfo.Size()
			}
		}
	}
	return snapshot, nil
}

func isTransientWatcherError(err error) bool {
	return errors.Is(err, fs.ErrNotExist) ||
		errors.Is(err, fs.ErrPermission) ||
		errors.Is(err, syscall.EBUSY)
}
