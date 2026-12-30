//go:build windows

package inject

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowlessChild(t *testing.T) {
	if os.Getenv("NAHIDA_WINDOWLESS_CHILD") != "1" {
		return
	}
	time.Sleep(30 * time.Second)
}

func TestLateWindowPassesOnlyForARunningInjectedGame(t *testing.T) {
	t.Parallel()
	child := exec.Command(os.Args[0], "-test.run=^TestWindowlessChild$")
	child.Env = append(os.Environ(), "NAHIDA_WINDOWLESS_CHILD=1")
	child.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	}()
	ctx := t.Context()
	pid := child.Process.Pid

	var spec LaunchSpec
	if late, err := spec.waitForWindow(ctx, pid, 50*time.Millisecond, alwaysInjected); err != nil || !late {
		t.Fatalf("running injected game: late = %t, err = %v; want a late window", late, err)
	}
	late, err := spec.waitForWindow(ctx, pid, 50*time.Millisecond, func() bool { return false })
	if !errors.Is(err, errWindowTimeout) || late {
		t.Fatalf("game without its DLL: late = %t, err = %v; want the window timeout", late, err)
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	stop, err := spec.WatchWait(func(stopWait context.CancelFunc) {
		if stopWait != nil {
			stopWait()
			stopWait()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	late, err = spec.waitForWindow(ctx, pid, time.Minute, alwaysInjected)
	stop()
	game := gameProcess{pid: pid}
	defer game.close()
	if !errors.Is(err, context.Canceled) || late || game.exited() {
		t.Fatalf("canceled wait: late = %t, err = %v, want cancellation with live child", late, err)
	}

	stop, err = spec.WatchWait(func(stopWait context.CancelFunc) {
		if stopWait != nil {
			if err := child.Process.Kill(); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	late, err = spec.waitForWindow(ctx, pid, time.Minute, alwaysInjected)
	stop()
	if !errors.Is(err, ErrGameExited) || late {
		t.Fatalf("exit during window wait: late = %t, err = %v", late, err)
	}
	_ = child.Wait()
	reset, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer waitEvent(reset).end()
	if _, err := game.checkWindow(waitEvent(reset)); !errors.Is(err, context.Canceled) {
		t.Errorf("cancellation and exit in the same poll: got %v, want cancellation", err)
	}
	withoutHandle := gameProcess{pid: pid}
	defer withoutHandle.close()
	if _, err := withoutHandle.checkWindow(0); !errors.Is(err, ErrGameExited) {
		t.Errorf("exit without an initial process handle: got %v, want early exit", err)
	}

	late, err = (LaunchSpec{}).waitForWindow(ctx, pid, 50*time.Millisecond, alwaysInjected)
	if ClassifyError(err) != "XXMI_GAME_EXITED" || late {
		t.Fatalf("exited game: late = %t, err = %v; want early exit", late, err)
	}
}

func TestWaitCancellationStaysWithItsPhase(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var spec LaunchSpec
	requests := make(chan context.CancelFunc, 2)
	stop, err := spec.WatchWait(func(cancel context.CancelFunc) {
		if cancel != nil {
			requests <- cancel
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	process, err := spec.beginWait(processWait)
	if err != nil {
		t.Fatal(err)
	}
	var stale context.CancelFunc
	select {
	case stale = <-requests:
	case <-ctx.Done():
		process.end()
		t.Fatal(ctx.Err())
	}
	process.end()
	window, err := spec.beginWait(windowWait)
	if err != nil {
		t.Fatal(err)
	}
	defer window.end()
	stale()
	select {
	case <-requests:
		if window.canceled() {
			t.Fatal("previous cancellation reached window wait")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
