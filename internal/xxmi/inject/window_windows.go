//go:build windows

package inject

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	errWindowTimeout = errors.New("XXMI_GAME_START_TIMEOUT: game window did not appear")
	ErrGameExited    = errors.New("XXMI_GAME_EXITED")
)

var (
	windowUser32        = syscall.NewLazyDLL("user32.dll")
	windowEnum          = windowUser32.NewProc("EnumWindows")
	windowProcessID     = windowUser32.NewProc("GetWindowThreadProcessId")
	windowVisible       = windowUser32.NewProc("IsWindowVisible")
	windowIconic        = windowUser32.NewProc("IsIconic")
	windowCallback      = syscall.NewCallback(findVisibleWindow)
	windowSearches      sync.Map
	windowSearchCounter atomic.Uint64
)

type visibleWindowSearch struct {
	pid   uint32
	found bool
}

// A late window is allowed only for a running game whose DLLs were loaded.
func (spec LaunchSpec) waitForWindow(
	ctx context.Context,
	pid int,
	timeout time.Duration,
	injected func() bool,
) (late bool, err error) {
	wait, err := spec.beginWait(windowWait)
	if err != nil {
		return false, err
	}
	defer wait.end()

	game := gameProcess{pid: pid}
	defer game.close()
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if visible, err := game.checkWindow(wait); err != nil || visible {
			return false, err
		}
		if !time.Now().Before(deadline) {
			if injected() && !game.exited() {
				return true, nil
			}
			return false, errWindowTimeout
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-ticker.C:
		}
	}
}

func alwaysInjected() bool { return true }

type gameProcess struct {
	pid    int
	handle windows.Handle
}

func (game *gameProcess) checkWindow(wait waitEvent) (bool, error) {
	if wait.canceled() {
		return false, context.Canceled
	}
	if game.exited() {
		return false, ErrGameExited
	}
	return hasVisibleWindow(game.pid), nil
}

func (game *gameProcess) exited() bool {
	if game.handle == 0 {
		process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(game.pid))
		if err != nil {
			// Access denied does not prove the game exited. A missing PID returns ERROR_INVALID_PARAMETER.
			return errors.Is(err, windows.ERROR_INVALID_PARAMETER)
		}
		game.handle = process
	}
	state, err := windows.WaitForSingleObject(game.handle, 0)
	return err == nil && state == windows.WAIT_OBJECT_0
}

func (game *gameProcess) close() {
	if game.handle != 0 {
		_ = windows.CloseHandle(game.handle)
	}
}

func hasVisibleWindow(pid int) bool {
	search := &visibleWindowSearch{pid: uint32(pid)}
	id := windowSearchCounter.Add(1)
	windowSearches.Store(id, search)
	defer windowSearches.Delete(id)
	_, _, _ = windowEnum.Call(windowCallback, uintptr(id))
	return search.found
}

func findVisibleWindow(hwnd, lparam uintptr) uintptr {
	value, ok := windowSearches.Load(uint64(lparam))
	if !ok {
		return 0
	}
	search := value.(*visibleWindowSearch)
	var pid uint32
	_, _, _ = windowProcessID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid != search.pid {
		return 1
	}
	visible, _, _ := windowVisible.Call(hwnd)
	iconic, _, _ := windowIconic.Call(hwnd)
	if visible != 0 && iconic == 0 {
		search.found = true
		return 0
	}
	return 1
}
