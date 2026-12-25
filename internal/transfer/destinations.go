package transfer

import (
	"context"
	"fmt"
	"slices"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/platform"
)

// ReserveDownloadPath protects a physical directory for the exclusive fix tool.
// A nil release means a download or another reservation already owns the path.
func (t *Transfer) ReserveDownloadPath(ctx context.Context, path string) (func(), error) {
	if t == nil {
		return func() {}, nil
	}
	paths, unlock, err := t.GuardActiveDownloadPaths(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if paths.Overlaps(path) {
		return nil, nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.reservedPath != "" {
		return nil, nil
	}
	t.reservedPath = path
	return func() {
		t.mu.Lock()
		t.reservedPath = ""
		for _, item := range t.entries {
			item.blocked = false
		}
		t.mu.Unlock()
		t.signalQueue()
	}, nil
}

func (t *Transfer) downloadBlocked(ctx context.Context, pid string) (bool, error) {
	for {
		t.mu.RLock()
		item := t.entries[pid]
		if t.reservedPath == "" || item == nil || item.record.Type != "download" ||
			len(item.record.DestinationPaths) == 0 {
			t.mu.RUnlock()
			return false, ctx.Err()
		}
		paths := item.record.DestinationPaths
		t.mu.RUnlock()

		physical, err := physicalDownloadPaths(ctx, paths)
		if err != nil {
			return false, err
		}
		t.mu.Lock()
		if slices.Equal(paths, item.record.DestinationPaths) {
			blocked := t.reservedPath != "" && physical.Overlaps(t.reservedPath)
			item.blocked = blocked
			t.mu.Unlock()
			return blocked, ctx.Err()
		}
		t.mu.Unlock()
	}
}

// DeferDownload yields the queue after a runner publishes its final destinations.
// Until the runner resumes, cancellation and shutdown own the staged files.
func (t *Transfer) DeferDownload(ctx context.Context, pid string, discard func()) (bool, error) {
	blocked, err := t.downloadBlocked(ctx, pid)
	if err != nil || !blocked {
		return false, err
	}
	t.destinationMu.Lock()
	defer t.destinationMu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	item := t.entries[pid]
	if item == nil {
		return false, fmt.Errorf("transfer %q not found", pid)
	}
	setStatus(&item.record.Snapshot, StatusPending)
	item.discard = discard
	return true, nil
}

func (t *Transfer) IsActiveDownloadDestination(path string) bool {
	t.destinationMu.RLock()
	defer t.destinationMu.RUnlock()
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.isActiveDownloadDestinationLocked(path)
}

// GuardDownloadDestinations takes a stable snapshot of active destination
// conflicts and prevents transfer registration or state changes until release.
// Callers must invoke release after the protected filesystem operations finish.
func (t *Transfer) GuardDownloadDestinations(paths []string) (blocked []bool, release func()) {
	if t == nil {
		return make([]bool, len(paths)), func() {}
	}
	t.destinationMu.RLock()
	t.mu.RLock()
	blocked = make([]bool, len(paths))
	for index, path := range paths {
		blocked[index] = t.isActiveDownloadDestinationLocked(path)
	}
	t.mu.RUnlock()
	return blocked, t.destinationMu.RUnlock
}

type DownloadPaths []string

func (paths DownloadPaths) Overlaps(path string) bool {
	return slices.ContainsFunc(paths, func(destination string) bool {
		return platform.SameOrChildPath(path, destination) || platform.SameOrChildPath(destination, path)
	})
}

func (item *entry) activeDownloadPaths() DownloadPaths {
	if item.record.Type == "download" &&
		(isOpen(item.record.Status) || item.record.Status == StatusPaused || item.cancel != nil) {
		return item.record.DestinationPaths
	}
	return nil
}

func (t *Transfer) activeDownloadPaths() DownloadPaths {
	t.mu.RLock()
	defer t.mu.RUnlock()
	var paths DownloadPaths
	for _, item := range t.entries {
		paths = append(paths, item.activeDownloadPaths()...)
	}
	slices.Sort(paths)
	return paths
}

// GuardActiveDownloadPaths keeps the destinations stable until release. Resolve junctions
// before taking the guard so a transfer holding a disk slot can still finish.
func (t *Transfer) GuardActiveDownloadPaths(ctx context.Context) (DownloadPaths, func(), error) {
	if t == nil {
		return nil, func() {}, nil
	}
	for {
		t.destinationMu.RLock()
		paths := t.activeDownloadPaths()
		if len(paths) == 0 {
			return nil, t.destinationMu.RUnlock, nil
		}
		t.destinationMu.RUnlock()

		physical, err := physicalDownloadPaths(ctx, paths)
		if err != nil {
			return nil, nil, err
		}

		t.destinationMu.RLock()
		if slices.Equal(paths, t.activeDownloadPaths()) {
			return physical, t.destinationMu.RUnlock, nil
		}
		t.destinationMu.RUnlock()
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
	}
}

func physicalDownloadPaths(ctx context.Context, paths DownloadPaths) (DownloadPaths, error) {
	release, err := diskio.Acquire(ctx, paths...)
	if err != nil {
		return nil, err
	}
	defer release()
	physical := slices.Clone(paths)
	for i, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if resolved, err := platform.PhysicalPath(path); err == nil {
			physical[i] = resolved
		}
	}
	return physical, nil
}

func (t *Transfer) isActiveDownloadDestinationLocked(path string) bool {
	for _, item := range t.entries {
		if item.activeDownloadPaths().Overlaps(path) {
			return true
		}
	}
	return false
}

func destinationTargetPaths(targets []DestinationTarget) []string {
	paths := make([]string, len(targets))
	for index, target := range targets {
		paths[index] = target.Path
	}
	return paths
}
