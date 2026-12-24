package transfer

import (
	"slices"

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

func (t *Transfer) ActiveDownloadPaths() DownloadPaths {
	t.mu.RLock()
	defer t.mu.RUnlock()
	var paths DownloadPaths
	for _, item := range t.entries {
		paths = append(paths, item.activeDownloadPaths()...)
	}
	return paths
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
