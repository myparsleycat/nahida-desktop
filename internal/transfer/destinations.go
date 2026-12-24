package transfer

import (
	"context"
	"slices"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/platform"
)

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

		release, err := diskio.Acquire(ctx, paths...)
		if err != nil {
			return nil, nil, err
		}
		physical := slices.Clone(paths)
		for i, path := range paths {
			if resolved, err := platform.PhysicalPath(path); err == nil {
				physical[i] = resolved
			}
		}
		release()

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
