package xxmi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/xxmi/gameplatform"
)

const (
	closeAfterLaunchNGSX      = "NGS-X"
	closeAfterLaunchNexonPlug = "NexonPlug"
	closeAfterLaunchBoth      = "Both"
)

var closeAfterLaunchTargets = []string{"", closeAfterLaunchNGSX, closeAfterLaunchNexonPlug, closeAfterLaunchBoth}

// errProcessGone reports that a process from a snapshot exited, or that its PID now belongs to another image.
var errProcessGone = errors.New("process exited or was replaced")

type processEntry struct {
	name   string
	pid    int
	parent int
}

type closeAfterLaunchTiming struct {
	// poll is the interval between process snapshots.
	poll time.Duration
	// settle is how long a target must have been seen before it is terminated, so a process is not cut off while
	// it starts.
	settle time.Duration
	// window bounds the whole watch. Targets that start late or come back within it are terminated as well.
	window time.Duration
}

var defaultCloseAfterLaunchTiming = closeAfterLaunchTiming{
	poll: 500 * time.Millisecond, settle: 3 * time.Second, window: 2 * time.Minute,
}

// startCloseAfterLaunch terminates the target processes of a "Nexon" launch in the background until the game with
// gamePID exits or the watch window ends. ServiceShutdown stops and joins the watch.
func (x *XXMI) startCloseAfterLaunch(key, target string, gamePID int) {
	if target == "" || gamePID <= 0 {
		return
	}
	x.closeAfterMu.Lock()
	defer x.closeAfterMu.Unlock()
	if x.closeAfterCtx.Err() != nil {
		return
	}
	if x.closeAfterActive == 0 {
		x.closeAfterIdle = make(chan struct{})
	}
	x.closeAfterActive++
	settled := sync.OnceFunc(func() {
		x.closeAfterMu.Lock()
		defer x.closeAfterMu.Unlock()
		x.closeAfterActive--
		if x.closeAfterActive == 0 {
			close(x.closeAfterIdle)
			x.closeAfterIdle = nil
		}
	})
	x.closeAfterWG.Go(func() {
		x.closeAfterLaunch(x.closeAfterCtx, key, target, gamePID, defaultCloseAfterLaunchTiming, settled)
		settled()
	})
}

// WaitCloseAfterLaunch blocks until every post-launch watch has handled each selected kind of process and none
// left running is unhandled, or has ended, or ctx is done. Shutdown cancels the watches, so a caller that quits
// the app right after a launch waits here first; targets that come back after this returns are left to the watch.
func (x *XXMI) WaitCloseAfterLaunch(ctx context.Context) {
	x.closeAfterMu.Lock()
	idle := x.closeAfterIdle
	x.closeAfterMu.Unlock()
	if idle == nil {
		return
	}
	select {
	case <-idle:
	case <-ctx.Done():
	}
}

func (x *XXMI) stopCloseAfterLaunch() {
	x.closeAfterMu.Lock()
	x.closeAfterCancel()
	x.closeAfterMu.Unlock()
	x.closeAfterWG.Wait()
}

func (x *XXMI) closeAfterLaunch(
	ctx context.Context,
	key, target string,
	gamePID int,
	timing closeAfterLaunchTiming,
	settled func(),
) {
	diagnostic := func(stage string, fields map[string]any) infra.Diagnostic {
		fields["importer"], fields["target"], fields["gamePid"] = key, target, gamePID
		return infra.Diagnostic{
			Severity: infra.DiagnosticWarn, Operation: "close-after-launch", Stage: stage, Fields: fields,
		}
	}
	var refused infra.DiagnosticBatch
	defer refused.Report(x.log, "XXMI.CloseAfterLaunch", "close-after-launch")
	deadline := time.Now().Add(timing.window)
	seen := map[int]time.Time{}
	// handled holds targets that were terminated or failed to terminate, so neither is tried again while present.
	handled := map[int]bool{}
	kinds := closeAfterLaunchKinds(target)
	handledKinds := map[string]bool{}
	ticker := time.NewTicker(timing.poll)
	defer ticker.Stop()

	for {
		processes, err := x.listProcesses(ctx)
		if err != nil {
			if ctx.Err() == nil {
				_ = infra.ReportError(x.log, err, "XXMI.CloseAfterLaunch", diagnostic("snapshot", map[string]any{}))
			}
			return
		}
		if !slices.ContainsFunc(processes, func(p processEntry) bool { return p.pid == gamePID }) {
			break
		}

		now := time.Now()
		present := map[int]bool{}
		for _, process := range processes {
			kind := closeAfterLaunchKind(process, gamePID)
			if kind == "" || !slices.Contains(kinds, kind) {
				continue
			}
			present[process.pid] = true
			first, ok := seen[process.pid]
			if !ok {
				seen[process.pid] = now
				continue
			}
			if handled[process.pid] || now.Sub(first) < timing.settle {
				continue
			}
			if ctx.Err() != nil {
				return
			}
			err := x.terminateProcess(process)
			if errors.Is(err, errProcessGone) {
				continue
			}
			handled[process.pid] = true
			handledKinds[kind] = true
			if err != nil {
				refused.Add(infra.AnnotateError(err, diagnostic("terminate", map[string]any{
					"pid": process.pid, "image": process.name,
				})))
				continue
			}
			x.log.Info(fmt.Sprintf("Closed %s (PID: %d) after starting %s", process.name, process.pid, key),
				"XXMI.CloseAfterLaunch")
		}
		maps.DeleteFunc(seen, func(pid int, _ time.Time) bool { return !present[pid] })
		maps.DeleteFunc(handled, func(pid int, _ bool) bool { return !present[pid] })
		if len(handledKinds) == len(kinds) && len(handled) == len(present) {
			settled()
		}

		if now.After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func closeAfterLaunchKinds(target string) []string {
	if target == closeAfterLaunchBoth {
		return []string{closeAfterLaunchNGSX, closeAfterLaunchNexonPlug}
	}
	return []string{target}
}

// closeAfterLaunchKind returns the CloseAfterLaunch value that names process, or empty. NGS-X must be a child of the
// game, so the anti-cheat of another Nexon game is left running.
func closeAfterLaunchKind(process processEntry, gamePID int) string {
	switch {
	case process.parent == gamePID && strings.EqualFold(process.name, gameplatform.NGSXImage):
		return closeAfterLaunchNGSX
	case strings.EqualFold(process.name, gameplatform.NexonPlugImage):
		return closeAfterLaunchNexonPlug
	default:
		return ""
	}
}

// terminateProcessEntry terminates process through a handle whose image name still matches the snapshot, so a PID
// reused after the snapshot is left alone.
func terminateProcessEntry(process processEntry) error {
	handle, err := windows.OpenProcess(
		windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE,
		false,
		uint32(process.pid),
	)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return errProcessGone
	}
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	exited := func(timeout uint32) bool {
		event, err := windows.WaitForSingleObject(handle, timeout)
		return err == nil && event == windows.WAIT_OBJECT_0
	}

	buffer := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buffer))
	if err := windows.QueryFullProcessImageName(handle, 0, &buffer[0], &size); err != nil {
		if exited(0) {
			return errProcessGone
		}
		return err
	}
	if !strings.EqualFold(filepath.Base(windows.UTF16ToString(buffer[:size])), process.name) {
		return errProcessGone
	}

	if err := windows.TerminateProcess(handle, 1); err != nil {
		// A process that is already exiting refuses termination with access denied.
		if exited(1000) {
			return errProcessGone
		}
		return err
	}
	return nil
}

func snapshotProcessEntries(ctx context.Context) ([]processEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = windows.CloseHandle(snapshot) }()

	var processes []processEntry
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		processes = append(processes, processEntry{
			name:   windows.UTF16ToString(entry.ExeFile[:]),
			pid:    int(entry.ProcessID),
			parent: int(entry.ParentProcessID),
		})
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, err
	}
	return processes, nil
}
