package fixinspection

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/derivedmod"
	wuwafixer "nahida.live/desktop/internal/tools/wuwa_fixer"
)

const (
	wuwaPrefix       = "wuwa-fix:v1:"
	wuwaInstallShown = "wuwa-fix:installation-shown"
)

type WuwaWarning struct {
	Mod     mod.WuwaMod
	Preview wuwafixer.Preview
}

type WuwaPreviewer interface {
	PreparePreview(context.Context, bool) (wuwafixer.PreviewTool, error)
	Preview(context.Context, wuwafixer.PreviewTool, string) (wuwafixer.Preview, error)
}

type wuwaEntry struct {
	Path         string
	ID           string
	Files        string
	Version      string
	DisableDHash bool `json:",omitempty"`
	Preview      wuwafixer.Preview
	Dismissed    bool
	// Process-local only. Restoring a persisted warning must not reopen the popup.
	unpublished bool
}

type wuwaDirectory struct {
	game string
	id   string
}

type wuwaRequest struct {
	full    bool
	refresh bool
	// True marks the event path. False marks an ancestor containing a changed child.
	paths map[string]bool
}

func (r wuwaRequest) touches(path string) bool {
	if len(r.paths) == 0 {
		return false
	}
	key := fixInspectionKey(path)
	if _, ok := r.paths[key]; ok {
		return true
	}
	for parent := filepath.Dir(key); !platform.SamePathFold(key, parent); parent = filepath.Dir(key) {
		if r.paths[parent] {
			return true
		}
		key = parent
	}
	return false
}

type wuwaQueue struct {
	mu           sync.Mutex
	enabled      bool
	includeDHash bool
	paused       bool
	wake         chan struct{}
	pending      wuwaRequest
	previewing   bool
	rulesChecked bool
	cancel       context.CancelFunc
	done         chan struct{}
	list         func(context.Context) (mod.WuwaMods, error)
	tool         WuwaPreviewer
	downloads    []string

	// Serialize dismissals with the short database commit, never with a file scan or process.
	storeMu sync.Mutex
	cache   map[string]wuwaEntry
}

func (t *Service) StartWuwa(tool WuwaPreviewer, list func(context.Context) (mod.WuwaMods, error), enabled bool) {
	t.fixInspectionMu.Lock()
	defer t.fixInspectionMu.Unlock()
	q := &t.wuwa
	q.mu.Lock()
	defer q.mu.Unlock()
	if t.fixInspectionClosed || q.wake != nil {
		return
	}
	q.list = list
	q.tool = tool
	q.wake = make(chan struct{}, 1)
	q.enabled = enabled
	t.fixInspectionWG.Add(1)
	go t.watchWuwa(t.fixInspectionCtx)
	q.schedule("", true)
}

func (q *wuwaQueue) schedule(path string, refresh bool) {
	if !q.enabled || q.paused || q.wake == nil {
		return
	}
	if path == "" {
		q.pending.full = true
	} else {
		if q.pending.paths == nil {
			q.pending.paths = make(map[string]bool)
		}
		key := fixInspectionKey(path)
		q.pending.paths[key] = true
		for parent := filepath.Dir(key); ; parent = filepath.Dir(parent) {
			if _, indexed := q.pending.paths[parent]; indexed {
				break
			}
			q.pending.paths[parent] = false
		}
	}
	q.pending.refresh = q.pending.refresh || refresh
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (t *Service) QueueWuwaChange(path string) {
	q := &t.wuwa
	q.mu.Lock()
	defer q.mu.Unlock()
	if path == "" && q.cancel != nil {
		q.cancel()
	}
	q.schedule(path, false)
}

func (t *Service) QueueWuwaRules(refresh bool) {
	q := &t.wuwa
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.previewing && q.cancel != nil {
		q.cancel()
	}
	q.schedule("", refresh)
}

func (t *Service) SetWuwaEnabled(enabled bool) {
	q := &t.wuwa
	q.mu.Lock()
	q.enabled = enabled
	done := q.stop()
	q.mu.Unlock()
	if done != nil {
		<-done
	}
	if enabled {
		t.QueueWuwaRules(true)
	} else {
		t.publishWuwa(nil, false, false)
	}
}

func (t *Service) SetWuwaDHashNotification(enabled bool) {
	q := &t.wuwa
	q.mu.Lock()
	if q.includeDHash == enabled {
		q.mu.Unlock()
		return
	}
	q.includeDHash = enabled
	if !q.enabled {
		q.mu.Unlock()
		return
	}
	done := q.stop()
	q.mu.Unlock()
	if done != nil {
		<-done
	}
	t.publishWuwa(nil, false, false)
	t.QueueWuwaRules(false)
}

func (q *wuwaQueue) stop() chan struct{} {
	q.pending = wuwaRequest{}
	if q.cancel != nil {
		q.cancel()
	}
	return q.done
}

func (t *Service) pauseWuwa(paused bool) {
	q := &t.wuwa
	q.mu.Lock()
	q.paused = paused
	done := q.stop()
	q.mu.Unlock()
	if done != nil {
		<-done
	}
	if !paused {
		t.QueueWuwaRules(false)
	}
}

func (t *Service) watchWuwa(ctx context.Context) {
	defer t.fixInspectionWG.Done()
	q := &t.wuwa
	ticker := time.NewTicker(time.Hour)
	var retry <-chan time.Time
	var delay time.Duration
	var diagnostic infra.DiagnosticThrottle
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			t.QueueWuwaRules(true)
		case <-retry:
			retry = nil
			q.mu.Lock()
			for _, path := range q.downloads {
				q.schedule(path, false)
			}
			q.mu.Unlock()
		case <-q.wake:
			q.mu.Lock()
			req := q.pending
			if !q.enabled || q.paused || (!req.full && len(req.paths) == 0) {
				q.mu.Unlock()
				continue
			}
			q.pending = wuwaRequest{}
			if req.refresh {
				q.rulesChecked = false
			}
			job, cancel := context.WithCancel(ctx)
			q.cancel = cancel
			q.done = make(chan struct{})
			q.mu.Unlock()

			// New events stay in pending so only the affected mods wait for another quiet window.
			select {
			case <-job.Done():
			case <-time.After(fixInspectionSettleDelay):
				err := t.inspectWuwa(job, req)
				if len(q.downloads) == 0 {
					retry, delay = nil, 0
				} else if retry == nil {
					delay = min(max(2*delay, 5*time.Second), time.Minute)
					retry = time.After(delay)
				}
				diagnostic.Report(
					t.log,
					err,
					"Tools",
					infra.Diagnostic{
						Severity:  infra.DiagnosticWarn,
						Operation: "WuwaModFixer.inspect",
						Stage:     "background",
					},
				)
			}
			cancel()
			q.mu.Lock()
			close(q.done)
			q.previewing = false
			q.done = nil
			q.cancel = nil
			q.mu.Unlock()
		}
	}
}

func wuwaKey(target mod.WuwaMod) string {
	return wuwaPrefix + target.GameID + "/" + strings.ToLower(filepath.ToSlash(target.Relative))
}

func (t *Service) loadWuwa(ctx context.Context) (map[string]wuwaEntry, error) {
	q := &t.wuwa
	q.storeMu.Lock()
	defer q.storeMu.Unlock()
	if q.cache == nil {
		rows, err := t.client.AppState.ListByPrefix(ctx, wuwaPrefix)
		if err != nil {
			return nil, err
		}
		q.cache = make(map[string]wuwaEntry, len(rows))
		for _, row := range rows {
			var entry wuwaEntry
			if err := json.Unmarshal([]byte(row.Value), &entry); err == nil {
				q.cache[row.Key] = entry
			}
		}
	}
	return maps.Clone(q.cache), nil
}

func (t *Service) inspectWuwa(ctx context.Context, req wuwaRequest) error {
	q := &t.wuwa
	targets, err := q.list(ctx)
	if err != nil {
		return err
	}
	cache, err := t.loadWuwa(ctx)
	if err != nil {
		return err
	}
	q.downloads = q.downloads[:0]
	if !targets.Registered {
		q.rulesChecked = false
		return t.commitWuwa(ctx, mod.WuwaMods{}, nil)
	}
	tool, prepareErr := q.tool.PreparePreview(ctx, !q.rulesChecked)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	q.rulesChecked = !infra.IsCancellationError(prepareErr)
	if prepareErr == nil && tool.Version == "" {
		shown, err := t.client.AppState.Get(ctx, wuwaInstallShown)
		if err == nil {
			t.publishWuwa(nil, shown == nil, false)
		}
		return err
	}
	q.mu.Lock()
	q.previewing = true
	tool.DisableDHash = !q.includeDHash
	q.mu.Unlock()
	next := make(map[string]wuwaEntry, len(cache))
	var failures infra.DiagnosticBatch
	defer failures.Report(t.log, "Tools", "WuwaModFixer.preview")
	for _, target := range targets.Mods {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !target.Active || target.Downloading {
			continue
		}
		key := wuwaKey(target)
		prev := cache[key]
		if prev.ID != target.DirectoryID || prev.DisableDHash != tool.DisableDHash {
			prev = wuwaEntry{}
		}
		force := req.touches(target.Path)
		if prepareErr == nil && !force && !req.full && prev.Version == tool.Version && prev.Files != "" &&
			platform.SamePathFold(prev.Path, target.Path) {
			next[key] = prev
			continue
		}
		q.mu.Lock()
		stale := q.pending.touches(target.Path)
		q.mu.Unlock()
		entry := prev
		if prepareErr == nil && !stale {
			entry, err = t.previewWuwa(ctx, tool, targets, target, prev, force)
			if err != nil {
				if errors.Is(err, context.Canceled) && ctx.Err() == nil {
					t.QueueWuwaChange(target.Path)
				} else if !infra.IsCancellationError(err) {
					failures.Add(fmt.Errorf("preview mod %q: %w", target.Path, err))
				}
				if errors.Is(err, derivedmod.ErrMixedTree) || errors.Is(err, platform.ErrDirectoryIdentity) {
					continue
				}
				entry = prev
			}
		}
		if entry.Files == "" {
			continue
		}
		physical, id, err := platform.RegularDirectoryIdentity(target.Path)
		if err != nil {
			failures.Add(fmt.Errorf("verify mod %q: %w", target.Path, err))
			continue
		}
		if id != target.DirectoryID || !platform.SamePathFold(target.Path, physical) {
			t.QueueWuwaChange(target.Path)
			continue
		}
		next[key] = entry
	}
	return errors.Join(prepareErr, t.commitWuwa(ctx, targets, next))
}

func (t *Service) previewWuwa(
	ctx context.Context,
	tool wuwafixer.PreviewTool,
	targets mod.WuwaMods,
	target mod.WuwaMod,
	prev wuwaEntry,
	force bool,
) (wuwaEntry, error) {
	path := target.Path
	scan, err := derivedmod.ScanActiveTree(ctx, path)
	if err != nil {
		return wuwaEntry{}, err
	}
	if scan.Compressed {
		return wuwaEntry{}, nil
	}
	if !force && platform.SamePathFold(prev.Path, path) && prev.Files == scan.Files &&
		prev.Version == tool.Version {
		return prev, nil
	}
	entry := wuwaEntry{
		Path: path, ID: target.DirectoryID, Files: scan.Files, Version: tool.Version,
		DisableDHash: tool.DisableDHash,
	}
	if scan.HasINI {
		paths, release, err := targets.GuardDownloads(ctx)
		if err != nil {
			return wuwaEntry{}, err
		}
		release()
		if paths.Overlaps(path) {
			t.wuwa.downloads = append(t.wuwa.downloads, path)
			return wuwaEntry{}, nil
		}
		entry.Preview, err = t.wuwa.tool.Preview(ctx, tool, path)
		if err != nil {
			return wuwaEntry{}, err
		}
		after, err := derivedmod.ScanActiveTree(ctx, path)
		if err != nil {
			return wuwaEntry{}, err
		}
		if after != scan {
			t.QueueWuwaChange(path)
			return wuwaEntry{}, nil
		}
	}
	return entry, nil
}

func (t *Service) commitWuwa(ctx context.Context, targets mod.WuwaMods, next map[string]wuwaEntry) error {
	paths, release, err := targets.GuardDownloads(ctx)
	if err != nil {
		return err
	}
	defer release()
	q := &t.wuwa
	q.storeMu.Lock()
	defer q.storeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	q.mu.Lock()
	pending := q.pending
	pending.paths = maps.Clone(pending.paths)
	q.mu.Unlock()
	var warnings []WuwaWarning
	var rows []db.AppStateRow
	var remove []string
	notice := false
	// The database key follows the relative path, but dismissals follow the directory across renames.
	previous := make(map[wuwaDirectory]string, len(q.cache))
	for key, entry := range q.cache {
		game, _, _ := strings.Cut(strings.TrimPrefix(key, wuwaPrefix), "/")
		previous[wuwaDirectory{game, entry.ID}] = key
	}
	for _, target := range targets.Mods {
		key := wuwaKey(target)
		dir := wuwaDirectory{target.GameID, target.DirectoryID}
		old, known := q.cache[previous[dir]]
		delete(previous, dir)
		if target.Active && (target.Downloading || paths.Overlaps(target.Path)) {
			q.downloads = append(q.downloads, target.Path)
			delete(next, key)
		}
		entry, ok := next[key]
		if !ok || pending.touches(target.Path) {
			if !known {
				delete(next, key)
				continue
			}
			if !ok || old.DisableDHash != entry.DisableDHash || !platform.SamePathFold(old.Path, target.Path) {
				old.Files = ""
				old.Path = target.Path
			}
			entry = old
		}
		same := entry.Preview.Signature == old.Preview.Signature
		entry.Dismissed = same && old.Dismissed
		entry.unpublished = entry.Preview.Signature != "" && (!same || old.unpublished)
		if target.Active && !target.Downloading && entry.Files != "" && entry.Preview.Signature != "" &&
			!entry.Dismissed {
			warnings = append(warnings, WuwaWarning{Mod: target, Preview: entry.Preview})
			notice = notice || entry.unpublished
		}
		next[key] = entry
	}
	for key, old := range q.cache {
		if _, ok := next[key]; ok {
			continue
		}
		game, relative, _ := strings.Cut(strings.TrimPrefix(key, wuwaPrefix), "/")
		if previous[wuwaDirectory{game, old.ID}] == key &&
			slices.ContainsFunc(targets.Unavailable[game], func(group string) bool {
				return group == "" || platform.SameOrChildPath(group, relative)
			}) {
			old.Files = ""
			next[key] = old
		} else {
			remove = append(remove, key)
		}
	}
	for key, entry := range next {
		if entry != q.cache[key] {
			row, err := wuwaRow(key, entry)
			if err != nil {
				return err
			}
			rows = append(rows, row)
		}
	}
	if err := t.client.AppState.ApplyBatch(ctx, rows, remove); err != nil {
		return err
	}
	q.cache = next
	if err := ctx.Err(); err != nil {
		return err
	}
	if t.publishWuwa(warnings, false, notice) && notice {
		for _, warning := range warnings {
			key := wuwaKey(warning.Mod)
			entry := q.cache[key]
			entry.unpublished = false
			q.cache[key] = entry
		}
	}
	return ctx.Err()
}

func wuwaRow(key string, entry wuwaEntry) (db.AppStateRow, error) {
	value, err := json.Marshal(entry)
	return db.AppStateRow{Key: key, Value: string(value), UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano)}, err
}

func (t *Service) DismissWuwa(ctx context.Context, warning WuwaWarning) error {
	q := &t.wuwa
	q.storeMu.Lock()
	defer q.storeMu.Unlock()
	key := wuwaKey(warning.Mod)
	entry, ok := q.cache[key]
	if !ok || entry.ID != warning.Mod.DirectoryID || entry.Preview.Signature != warning.Preview.Signature ||
		entry.Dismissed {
		return nil
	}
	entry.Dismissed = true
	row, err := wuwaRow(key, entry)
	if err != nil {
		return err
	}
	if err = t.client.AppState.ApplyBatch(ctx, []db.AppStateRow{row}, nil); err != nil {
		return err
	}
	q.cache[key] = entry
	t.fixInspectionMu.Lock()
	t.warnings = slices.DeleteFunc(t.warnings, func(item WuwaWarning) bool { return wuwaKey(item.Mod) == key })
	t.fixInspectionRevision++
	t.fixInspectionMu.Unlock()
	t.emitFixInspectionSnapshot()
	return nil
}

func (t *Service) WuwaInstallShown(ctx context.Context) error {
	return t.client.AppState.Upsert(ctx, wuwaInstallShown, "1", time.Now().UTC().Format(time.RFC3339Nano))
}

func (t *Service) publishWuwa(warnings []WuwaWarning, install, notice bool) bool {
	t.fixInspectionMu.Lock()
	if t.fixInspectionClosed || (!notice && t.installWuwa == install && slices.Equal(t.warnings, warnings)) {
		t.fixInspectionMu.Unlock()
		return false
	}
	t.warnings = warnings
	t.installWuwa = install
	if notice {
		t.wuwaNotice++
	}
	t.fixInspectionRevision++
	t.fixInspectionMu.Unlock()
	t.emitFixInspectionSnapshot()
	return true
}
