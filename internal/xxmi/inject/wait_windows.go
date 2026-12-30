//go:build windows

package inject

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func CreateLaunchEvent(name string) (windows.Handle, error) {
	ptr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}

	// The helper may run under another administrator account.
	descriptor, err := windows.SecurityDescriptorFromString("D:(A;;0x100002;;;AU)")
	if err != nil {
		return 0, err
	}
	attributes := windows.SecurityAttributes{SecurityDescriptor: descriptor}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	event, err := windows.CreateEvent(&attributes, 1, 0, ptr)
	if err != nil && event != 0 {
		_ = windows.CloseHandle(event)
		return 0, err
	}
	return event, err
}

const (
	processWait = `Local\nahida-xxmi-process-`
	windowWait  = `Local\nahida-xxmi-window-`
)

// Each phase runs once. The helper sets its event while waiting. Resetting it from
// Desktop requests cancellation without interrupting the helper's other work.
func (spec *LaunchSpec) WatchWait(onWait func(context.CancelFunc)) (func(), error) {
	var id [16]byte
	_, _ = rand.Read(id[:])
	spec.WaitID = hex.EncodeToString(id[:])
	process, err := CreateLaunchEvent(processWait + spec.WaitID)
	if err != nil {
		return nil, err
	}
	window, err := CreateLaunchEvent(windowWait + spec.WaitID)
	if err != nil {
		_ = windows.CloseHandle(process)
		return nil, err
	}

	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			_ = windows.CloseHandle(process)
			_ = windows.CloseHandle(window)
		}()
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		var active windows.Handle
		var cancel chan struct{}
		for {
			select {
			case <-stop:
				if active != 0 {
					onWait(nil)
				}
				return
			case <-cancel:
				_ = windows.ResetEvent(active)
				cancel = nil
			case <-ticker.C:
				var next windows.Handle
				for _, event := range []windows.Handle{process, window} {
					state, err := windows.WaitForSingleObject(event, 0)
					if err == nil && state == windows.WAIT_OBJECT_0 {
						next = event
						break
					}
				}
				if active == next {
					continue
				}
				if active != 0 {
					onWait(nil)
				}
				active = next
				cancel = nil
				if active != 0 {
					request := make(chan struct{})
					cancel = request
					onWait(sync.OnceFunc(func() { close(request) }))
				}
			}
		}
	}()
	return func() {
		close(stop)
		<-done
	}, nil
}

type waitEvent windows.Handle

func (spec LaunchSpec) beginWait(prefix string) (waitEvent, error) {
	if spec.WaitID == "" {
		return 0, nil
	}
	name, err := windows.UTF16PtrFromString(prefix + spec.WaitID)
	if err != nil {
		return 0, err
	}
	event, err := windows.OpenEvent(windows.SYNCHRONIZE|windows.EVENT_MODIFY_STATE, false, name)
	if err != nil {
		return 0, err
	}
	if err := windows.SetEvent(event); err != nil {
		_ = windows.CloseHandle(event)
		return 0, err
	}
	return waitEvent(event), nil
}

func (e waitEvent) end() {
	if e != 0 {
		_ = windows.ResetEvent(windows.Handle(e))
		_ = windows.CloseHandle(windows.Handle(e))
	}
}

func (e waitEvent) canceled() bool {
	if e == 0 {
		return false
	}
	state, err := windows.WaitForSingleObject(windows.Handle(e), 0)
	return err == nil && state == uint32(windows.WAIT_TIMEOUT)
}
