package xxmi

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestCloseAfterLaunch(t *testing.T) {
	const gamePID = 100
	game := processEntry{name: "AzurPromilia.exe", pid: gamePID}
	otherNGSX := processEntry{name: "grap-core64.aes", pid: 300, parent: 999}
	plugs := []processEntry{
		{name: "NexonPlug.exe", pid: 400, parent: 1},
		{name: "NexonPlug.exe", pid: 401, parent: 400},
	}
	timing := closeAfterLaunchTiming{poll: time.Second, settle: 3 * time.Second, window: 20 * time.Second}

	tests := []struct {
		name   string
		target string
		// processes lists the host processes at a time since the watch started.
		processes func(elapsed time.Duration) []processEntry
		// failPIDs are refused termination and keep running.
		failPIDs map[int]bool
		// wantPIDs lists every termination attempt in order.
		wantPIDs []int
		// wantFirstAt is the earliest time since the start the first termination may happen at.
		wantFirstAt time.Duration
		// wantEndBy bounds when the watch must return.
		wantEndBy time.Duration
	}{
		{
			name:   "NGS-X of the game starting late is closed after settling and again when it returns",
			target: closeAfterLaunchNGSX,
			processes: func(elapsed time.Duration) []processEntry {
				list := slices.Concat([]processEntry{game, otherNGSX}, plugs)
				if elapsed >= 5*time.Second {
					list = append(list, processEntry{name: "GRAP-CORE64.AES", pid: 200, parent: gamePID})
				}
				if elapsed >= 12*time.Second {
					list = append(list, processEntry{name: "grap-core64.aes", pid: 201, parent: gamePID})
				}
				return list
			},
			wantPIDs:    []int{200, 201},
			wantFirstAt: 8 * time.Second,
			wantEndBy:   timing.window + timing.poll,
		},
		{
			name:   "NexonPlug closes every instance",
			target: closeAfterLaunchNexonPlug,
			processes: func(time.Duration) []processEntry {
				return slices.Concat([]processEntry{game, otherNGSX}, plugs)
			},
			wantPIDs:    []int{400, 401},
			wantFirstAt: timing.settle,
			wantEndBy:   timing.window + timing.poll,
		},
		{
			name:   "Both closes NGS-X of the game and every NexonPlug instance",
			target: closeAfterLaunchBoth,
			processes: func(time.Duration) []processEntry {
				return slices.Concat(
					[]processEntry{game, otherNGSX, {name: "grap-core64.aes", pid: 200, parent: gamePID}}, plugs,
				)
			},
			wantPIDs:    []int{200, 400, 401},
			wantFirstAt: timing.settle,
			wantEndBy:   timing.window + timing.poll,
		},
		{
			name:   "a refused termination neither stops the watch nor repeats",
			target: closeAfterLaunchBoth,
			processes: func(time.Duration) []processEntry {
				return slices.Concat(
					[]processEntry{game, {name: "grap-core64.aes", pid: 200, parent: gamePID}}, plugs,
				)
			},
			failPIDs:    map[int]bool{200: true},
			wantPIDs:    []int{200, 400, 401},
			wantFirstAt: timing.settle,
			wantEndBy:   timing.window + timing.poll,
		},
		{
			name:   "game exit ends the watch before a target settles",
			target: closeAfterLaunchNGSX,
			processes: func(elapsed time.Duration) []processEntry {
				if elapsed >= 2*time.Second {
					return nil
				}
				return []processEntry{game, {name: "grap-core64.aes", pid: 200, parent: gamePID}}
			},
			wantEndBy: 3 * time.Second,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				exited := map[int]bool{}
				var attempts []int
				var firstAt time.Duration

				x := New()
				x.listProcesses = func(context.Context) ([]processEntry, error) {
					return slices.DeleteFunc(tt.processes(time.Since(start)), func(p processEntry) bool {
						return exited[p.pid]
					}), nil
				}
				x.terminateProcess = func(process processEntry) error {
					if len(attempts) == 0 {
						firstAt = time.Since(start)
					}
					attempts = append(attempts, process.pid)
					if tt.failPIDs[process.pid] {
						return errors.New("access denied")
					}
					exited[process.pid] = true
					return nil
				}

				x.closeAfterLaunch(t.Context(), "APMI", tt.target, gamePID, timing, func() {})

				if !slices.Equal(attempts, tt.wantPIDs) {
					t.Fatalf("termination attempts %v, want %v", attempts, tt.wantPIDs)
				}
				if len(attempts) > 0 && firstAt < tt.wantFirstAt {
					t.Fatalf("first termination at %v, want at or after %v", firstAt, tt.wantFirstAt)
				}
				if elapsed := time.Since(start); elapsed > tt.wantEndBy {
					t.Fatalf("watch ended after %v, want by %v", elapsed, tt.wantEndBy)
				}
			})
		})
	}
}

func TestWaitCloseAfterLaunch(t *testing.T) {
	const gamePID = 100
	game := processEntry{name: "AzurPromilia.exe", pid: gamePID}
	plug := processEntry{name: "NexonPlug.exe", pid: 400, parent: 1}
	ngsx := processEntry{name: "grap-core64.aes", pid: 200, parent: gamePID}

	tests := []struct {
		name    string
		targets []string
		// processes lists the host processes at a time since the launch.
		processes func(elapsed time.Duration) []processEntry
		// wantAfter and wantBefore bound when the wait returns.
		wantAfter, wantBefore time.Duration
	}{
		{
			name:    "returns once every selected kind is closed while the game keeps running",
			targets: []string{closeAfterLaunchBoth},
			processes: func(elapsed time.Duration) []processEntry {
				if elapsed >= 10*time.Second {
					return []processEntry{game, plug, ngsx}
				}
				return []processEntry{game, plug}
			},
			wantAfter:  13 * time.Second,
			wantBefore: 15 * time.Second,
		},
		{
			name:    "waits for every watch and returns when a target never appears and the game exits",
			targets: []string{closeAfterLaunchNexonPlug, closeAfterLaunchNGSX},
			processes: func(elapsed time.Duration) []processEntry {
				if elapsed >= 30*time.Second {
					return nil
				}
				return []processEntry{game, plug}
			},
			wantAfter:  30 * time.Second,
			wantBefore: 31 * time.Second,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				var mu sync.Mutex
				exited := map[int]bool{}
				x := New()
				x.listProcesses = func(context.Context) ([]processEntry, error) {
					mu.Lock()
					defer mu.Unlock()
					return slices.DeleteFunc(tt.processes(time.Since(start)), func(p processEntry) bool {
						return exited[p.pid]
					}), nil
				}
				x.terminateProcess = func(process processEntry) error {
					mu.Lock()
					defer mu.Unlock()
					exited[process.pid] = true
					return nil
				}

				x.WaitCloseAfterLaunch(t.Context())
				if elapsed := time.Since(start); elapsed != 0 {
					t.Fatalf("wait without a watch took %v", elapsed)
				}

				for _, target := range tt.targets {
					x.startCloseAfterLaunch("APMI", target, gamePID)
				}
				x.WaitCloseAfterLaunch(t.Context())
				elapsed := time.Since(start)
				x.stopCloseAfterLaunch()
				if elapsed < tt.wantAfter || elapsed >= tt.wantBefore {
					t.Fatalf("wait returned at %v, want in [%v, %v)", elapsed, tt.wantAfter, tt.wantBefore)
				}
			})
		})
	}
}
