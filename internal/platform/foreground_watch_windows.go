//go:build windows

package platform

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

const (
	eventSystemForeground = 0x0003
	wineventOutOfContext  = 0x0000
	wmQuit                = 0x0012
	wmUser                = 0x0400
	pmNoRemove            = 0x0000
)

var (
	procSetWinEventHook    = modUser32.NewProc("SetWinEventHook")
	procUnhookWinEvent     = modUser32.NewProc("UnhookWinEvent")
	procGetMessageW        = modUser32.NewProc("GetMessageW")
	procPeekMessageW       = modUser32.NewProc("PeekMessageW")
	procPostThreadMessageW = modUser32.NewProc("PostThreadMessageW")
	// One callback serves every watch, since the runtime limits how many callbacks a process can create.
	foregroundEventProc = syscall.NewCallback(foregroundEvent)
	foregroundWatches   sync.Map // hook handle -> *foregroundWatch
)

// foregroundWatch belongs to the thread that installed its hook.
type foregroundWatch struct {
	notify func(pid uint32)
	last   uint32
	known  bool
}

type threadMessage struct {
	hwnd     uintptr
	message  uint32
	wParam   uintptr
	lParam   uintptr
	time     uint32
	pt       [2]int32
	lPrivate uint32
}

// WatchForeground calls f with the process that owns the foreground window, once with the current one and then
// whenever it changes, until ctx ends. f runs on a dedicated thread. The returned channel closes after that thread exits.
func WatchForeground(ctx context.Context, f func(pid uint32)) (<-chan struct{}, error) {
	done := make(chan struct{})
	started := make(chan error, 1)
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		// An out-of-context hook delivers its events through this thread's message loop.
		hook, _, err := procSetWinEventHook.Call(
			eventSystemForeground, eventSystemForeground, 0, foregroundEventProc, 0, 0, wineventOutOfContext,
		)
		if hook == 0 {
			started <- fmt.Errorf("SetWinEventHook: %w", err)
			return
		}
		watch := &foregroundWatch{notify: f}
		foregroundWatches.Store(hook, watch)
		defer func() {
			foregroundWatches.Delete(hook)
			_, _, _ = procUnhookWinEvent.Call(hook)
		}()

		// PostThreadMessage fails until the thread has a message queue, which PeekMessage creates.
		var msg threadMessage
		_, _, _ = procPeekMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, wmUser, wmUser, pmNoRemove)
		tid, _, _ := procGetCurrentThreadId.Call()
		stop := context.AfterFunc(ctx, func() { _, _, _ = procPostThreadMessageW.Call(tid, wmQuit, 0, 0) })
		defer stop()
		started <- nil

		watch.report(ForegroundPID())
		for {
			// 0 is WM_QUIT and -1 an error; both end the watch.
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(r) <= 0 {
				return
			}
		}
	}()
	return done, <-started
}

func foregroundEvent(hook, _, _, _, _, _, _ uintptr) uintptr {
	if value, ok := foregroundWatches.Load(hook); ok {
		value.(*foregroundWatch).report(ForegroundPID())
	}
	return 0
}

func (w *foregroundWatch) report(pid uint32) {
	if w.known && pid == w.last {
		return
	}
	w.last, w.known = pid, true
	w.notify(pid)
}
