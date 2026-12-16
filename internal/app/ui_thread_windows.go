package app

import (
	"math"
	goruntime "runtime"

	"github.com/myparsleycat/fairy"
	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/infra"
)

func runUI(log *infra.Log, start func() error) error {
	// Fairy releases its thread lock before Main returns. Keep the same thread until we restore its priority.
	goruntime.LockOSThread()

	const (
		threadPriorityAboveNormal = 1
		threadPriorityErrorReturn = math.MaxInt32
	)
	kernel32 := windows.NewLazySystemDLL("kernel32.dll")
	thread := uintptr(windows.CurrentThread())
	report := func(stage string, err error) {
		_ = infra.ReportError(log, err, "App", infra.Diagnostic{
			Severity: infra.DiagnosticWarn, Operation: "ui-thread-priority", Stage: stage,
		})
	}
	set := kernel32.NewProc("SetThreadPriority")
	setPriority := func(priority uintptr, stage string) bool {
		ok, _, err := set.Call(thread, priority)
		if ok == 0 {
			report(stage, err)
			return false
		}
		return true
	}

	raised := false
	previous, _, err := kernel32.NewProc("GetThreadPriority").Call(thread)
	if previous == threadPriorityErrorReturn {
		report("read", err)
	} else if int32(previous) < threadPriorityAboveNormal {
		raised = setPriority(threadPriorityAboveNormal, "raise")
	}
	defer func() {
		// On restore failure, let the thread exit with this goroutine instead of returning it to the scheduler.
		if !raised || setPriority(previous, "restore") {
			goruntime.UnlockOSThread()
		}
	}()

	return fairy.Main(start)
}
