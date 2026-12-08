//go:build windows

package platform

import (
	"path/filepath"
	"slices"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modUser32                      = windows.NewLazySystemDLL("user32.dll")
	modKernel32                    = windows.NewLazySystemDLL("kernel32.dll")
	procGetForegroundWindow        = modUser32.NewProc("GetForegroundWindow")
	procGetWindowThreadProcessId   = modUser32.NewProc("GetWindowThreadProcessId")
	procQueryFullProcessImageNameW = modKernel32.NewProc("QueryFullProcessImageNameW")
)

// PROCESS_NAME_WIN32 is zero in the Windows SDK. Keep the named constant here
// because the Electron Rust implementation passes that symbolic value too.
const processNameWin32 uintptr = 0

func (n *Native) StartFocusTracking() {
	if n == nil {
		return
	}
	n.focus.mu.Lock()
	if n.focus.started {
		n.focus.mu.Unlock()
		return
	}
	n.focus.started = true
	n.focus.mu.Unlock()
	go func() {
		for {
			if pid := ForegroundPID(); pid != 0 {
				n.focus.push(pid)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
}

// ForegroundPID returns the process that owns the foreground window, or 0 when there is none.
func ForegroundPID() uint32 {
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return 0
	}
	var pid uint32
	_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return pid
}

// focusHistoryLimit bounds the distinct processes remembered. Switching back and forth between the same
// windows does not use it up, so a process leaves only after this many others were focused since.
const focusHistoryLimit = 64

func (t *focusTracker) push(pid uint32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.history) > 0 && t.history[len(t.history)-1] == pid {
		return
	}
	t.history = append(slices.DeleteFunc(t.history, func(seen uint32) bool { return seen == pid }), pid)
	if len(t.history) > focusHistoryLimit {
		t.history = slices.Delete(t.history, 0, len(t.history)-focusHistoryLimit)
	}
}

// PreviousPIDs returns the processes focused before, most recent first, excluding currentPID.
func (n *Native) PreviousPIDs(currentPID uint32) []uint32 {
	if n == nil {
		return nil
	}
	n.focus.mu.Lock()
	defer n.focus.mu.Unlock()
	previous := slices.DeleteFunc(slices.Clone(n.focus.history), func(pid uint32) bool { return pid == currentPID })
	slices.Reverse(previous)
	return previous
}

func (n *Native) ProcessName(pid uint32) string {
	return processName(pid)
}

// processName returns the executable base name of a process, or an empty
// string when the process cannot be queried, for example because it runs with
// higher privileges or has already exited.
func processName(pid uint32) string {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	var buffer [1024]uint16
	size := uint32(len(buffer))
	r1, _, _ := procQueryFullProcessImageNameW.Call(
		uintptr(handle),
		processNameWin32,
		uintptr(unsafe.Pointer(&buffer[0])),
		uintptr(unsafe.Pointer(&size)),
	)
	if r1 == 0 {
		return ""
	}
	full := windows.UTF16ToString(buffer[:size])
	return filepath.Base(full)
}
