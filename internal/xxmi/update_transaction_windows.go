package xxmi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

const updateJournalKey = "xxmi.pendingUpdate"

var ErrUpdateRollback = errors.New("XXMI_UPDATE_RECOVERY_REQUIRED")

type updateJournal struct {
	ID        string          `json:"id"`
	Committed bool            `json:"committed"`
	Packages  []updatePackage `json:"packages"`
}

type updatePackage struct {
	Key    string `json:"key"`
	Folder string `json:"folder"`
}

type updateBatch struct {
	client        *db.Client
	changes       db.XXMIUpdate
	journal       updateJournal
	notifications map[string]configChanges
	pruneCustom   bool
	resume        func([]ImportedImporter)
}

type updateBatchKey struct{}

func pendingUpdate(ctx context.Context) *updateBatch {
	batch, _ := ctx.Value(updateBatchKey{}).(*updateBatch)
	return batch
}

// The caller holds updateMu. A package's local commit publishes its new tree but keeps its backup
// until the shared settings transaction commits the whole update.
func (x *XXMI) withUpdateRollback(ctx context.Context, keys []string, apply func(context.Context) error) error {
	client, err := x.settingsClient()
	if err != nil {
		return err
	}
	if err := x.recoverPendingUpdate(ctx, client); err != nil {
		return err
	}
	batch := &updateBatch{
		client:  client,
		journal: updateJournal{ID: installTemporaryName("")},
		changes: db.XXMIUpdate{
			Previous:   make(map[string]*db.XXMIImporterRow, len(keys)),
			Configs:    make(map[string]string),
			Selected:   make(map[string]string),
			Downgraded: make(map[string]string),
		},
		notifications: make(map[string]configChanges),
	}
	for _, key := range keys {
		key = strings.ToUpper(strings.TrimSpace(key))
		if batch.changes.Previous[key], err = client.XXMIImporters.Get(ctx, key); err != nil {
			return err
		}
	}
	defer func() {
		if batch.resume != nil {
			batch.resume(nil)
		}
	}()
	err = apply(context.WithValue(ctx, updateBatchKey{}, batch))
	if err == nil {
		err = x.commitUpdate(ctx, batch)
	}
	if len(batch.journal.Packages) > 0 {
		cleanup := x.recoverPendingUpdate(context.WithoutCancel(ctx), client)
		if err != nil {
			if cleanup != nil {
				return errors.Join(ErrUpdateRollback, err, cleanup)
			}
			return err
		}
		x.reportCleanup(cleanup, "finish-xxmi-update")
	}
	if err != nil {
		return err
	}
	if len(batch.changes.Configs) > 0 {
		x.wakeRunningWatch()
	}
	if batch.changes.SharedVersion != nil {
		followers, err := x.sharedVersionFollowers(ctx, client)
		x.reportCleanup(err, "refresh-shared-version-followers")
		for _, key := range followers {
			if !batch.notifications[key].dll {
				x.notifyDLLChanged(ctx, key)
			}
		}
	}
	for key, changes := range batch.notifications {
		if changes.selection && batch.resume == nil {
			x.notifyImportersChanged(ctx)
		}
		if changes.dll {
			x.notifyDLLChanged(ctx, key)
		}
		x.syncSettingsINI(ctx, key, "XXMI.SaveImporterConfig")
	}
	return nil
}

func (b *updateBatch) register(ctx context.Context, key string, t *importerInstallTransaction) error {
	if _, ok := b.changes.Previous[key]; !ok {
		return fmt.Errorf("package %q is outside the update", key)
	}
	folder := filepath.Join(t.parent.path, t.liveName)
	for _, pkg := range b.journal.Packages {
		if pkg.Key == key || platform.SamePathFold(pkg.Folder, folder) {
			return fmt.Errorf("duplicate package in update: %s", key)
		}
	}
	b.journal.Packages = append(b.journal.Packages, updatePackage{Key: key, Folder: folder})
	row, err := b.journal.row()
	if err != nil {
		return err
	}
	t.batchID = b.journal.ID
	return b.client.AppState.Upsert(ctx, row.Key, row.Value, row.UpdatedAt)
}

func (j updateJournal) row() (*db.AppStateRow, error) {
	data, err := json.Marshal(j)
	if err != nil {
		return nil, err
	}
	return &db.AppStateRow{
		Key:       updateJournalKey,
		Value:     string(data),
		UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}, nil
}

func (x *XXMI) commitUpdate(ctx context.Context, b *updateBatch) error {
	if len(b.journal.Packages) != 0 {
		b.journal.Committed = true
		row, err := b.journal.row()
		if err != nil {
			return err
		}
		b.changes.Journal = row
	}
	x.customDLLMu.Lock()
	defer x.customDLLMu.Unlock()
	x.defenderMu.Lock()
	defer x.defenderMu.Unlock()
	var releases []dependencyChange
	for key, changes := range b.notifications {
		if changes.dependencies == nil {
			continue
		}
		if !x.acquireImporter(key) {
			return errors.New("XXMI_BUSY")
		}
		defer x.releaseImporter(key)
		releases = append(releases, *changes.dependencies)
	}
	err := x.writeImporterConfigs(ctx, releases, func() error {
		for key, draft := range b.changes.Configs {
			var cfg ImporterConfig
			if err := json.Unmarshal([]byte(draft), &cfg); err != nil {
				return err
			}
			if err := x.reconcileConfigExclusion(ctx, b.client, key, cfg); err != nil {
				return err
			}
		}
		return ctx.Err()
	}, func() error {
		return b.client.XXMIImporters.CommitUpdate(context.WithoutCancel(ctx), b.changes)
	})
	if err != nil {
		return err
	}
	if b.pruneCustom {
		x.reportCleanup(x.pruneCustomDLLsLocked(ctx), "prune-custom-dll")
	}
	return nil
}

func (x *XXMI) RecoverPendingUpdate(ctx context.Context) error {
	x.updateMu.Lock()
	defer x.updateMu.Unlock()
	client, err := x.settingsClient()
	if err != nil {
		return err
	}
	return x.recoverPendingUpdate(ctx, client)
}

func (x *XXMI) CheckPendingUpdate(ctx context.Context, importer string) error {
	x.mu.RLock()
	client := x.client
	x.mu.RUnlock()
	if client == nil {
		return nil
	}
	journal, err := readUpdateJournal(ctx, client)
	if err != nil {
		return err
	}
	if journal != nil {
		for _, pkg := range journal.Packages {
			if strings.EqualFold(importer, pkg.Key) && (!journal.Committed || !pkg.installed()) {
				return ErrUpdateRollback
			}
		}
	}
	return nil
}

func (pkg updatePackage) installed() bool {
	info, err := os.Lstat(pkg.Folder)
	return err == nil && info.IsDir() && !isInstallReparsePoint(info)
}

func readUpdateJournal(ctx context.Context, client *db.Client) (*updateJournal, error) {
	data, err := client.AppState.GetValue(ctx, updateJournalKey)
	if err != nil || data == nil {
		return nil, err
	}
	var journal updateJournal
	if err := json.Unmarshal([]byte(*data), &journal); err != nil {
		return nil, err
	}
	if journal.ID == "" || len(journal.Packages) == 0 {
		return nil, errors.New("invalid XXMI update journal")
	}
	for _, pkg := range journal.Packages {
		if spec, ok := lookupImporterPackage(pkg.Key); !ok || spec.key != pkg.Key || !filepath.IsAbs(pkg.Folder) {
			return nil, errors.New("invalid package in XXMI update journal")
		}
	}
	return &journal, nil
}

func (x *XXMI) recoverPendingUpdate(ctx context.Context, client *db.Client) (result error) {
	defer func() {
		x.mu.Lock()
		defer x.mu.Unlock()
		if IsFileBlock(result) {
			x.recoveryBlock = result
		} else if !infra.IsCancellationError(result) {
			x.recoveryBlock = nil
		}
	}()
	journal, err := readUpdateJournal(ctx, client)
	if err != nil || journal == nil {
		return err
	}
	restore, release := x.importerAccessRestorer(nil)
	defer release()
	var recoveryErr error
	for _, pkg := range slices.Backward(journal.Packages) {
		if journal.Committed && !pkg.installed() {
			recoveryErr = errors.Join(recoveryErr, fmt.Errorf("committed package unavailable at %q", pkg.Folder))
			continue
		}
		t, err := openImporterInstallTransaction(pkg.Folder, "", pkg.Key, restore)
		if err == nil {
			err = errors.Join(t.recoverInterrupted(journal.ID, journal.Committed), t.Close())
		}
		if err != nil {
			recoveryErr = errors.Join(recoveryErr, fmt.Errorf("recover %s update: %w", pkg.Key, err))
		}
	}
	if recoveryErr != nil {
		return recoveryErr
	}
	return client.AppState.Delete(ctx, updateJournalKey)
}

// Never discard files edited between an interrupted installation and recovery. Preserved user
// entries move back to the old tree by rename, so checking a package never scans the user's mods.
func (t *importerInstallTransaction) packageDigest(ctx context.Context, name string) (string, error) {
	dir, err := t.parent.openChild(name)
	if err != nil {
		return "", err
	}
	defer func() { _ = dir.Close() }()
	release, err := diskio.AcquireDir(ctx, dir.path)
	if err != nil {
		return "", err
	}
	defer release()
	ignore := make(map[string]struct{}, len(t.preserved))
	for _, path := range t.preserved {
		ignore[filepath.ToSlash(path)] = struct{}{}
	}
	tree := sha256.New()
	err = fs.WalkDir(dir.root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, skip := ignore[path]; skip {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if isInstallReparsePoint(info) {
			return errInstallReparsePoint
		}
		_, _ = fmt.Fprintf(tree, "%q:%d\n", path, info.Size())
		if entry.IsDir() {
			return nil
		}
		file, err := dir.root.Open(filepath.FromSlash(path))
		if err != nil {
			return err
		}
		_, err = io.Copy(tree, &contextReader{ctx: ctx, reader: file})
		return errors.Join(err, file.Close())
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(tree.Sum(nil)), nil
}
