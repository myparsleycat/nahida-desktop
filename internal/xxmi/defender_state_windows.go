package xxmi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

const (
	defenderPrefix         = "xxmi:defender-"
	defenderImporterPrefix = defenderPrefix + "importer:"
	defenderCachePrefix    = defenderPrefix + "cache:"
	defenderPendingPrefix  = defenderPrefix + "pending:"
	defenderFolderKey      = defenderPrefix + "xxmi-folder"
	defenderReviewKey      = defenderFolderKey + ":review"
)

type DefenderFolderReview struct {
	Folder      string
	requestedAt string
}

var (
	ErrDefenderCleanupPending = errors.New("XXMI_DEFENDER_CLEANUP_PENDING")
	ErrDefenderOperation      = errors.New("XXMI_DEFENDER_OPERATION_FAILED")
)

type defenderCancellation struct{ error }

func (e defenderCancellation) Unwrap() error { return e.error }

func (defenderCancellation) DiagnosticSource() error { return context.Canceled }

func defenderOperationError(err error) error {
	if err == nil || infra.IsCancellationError(err) {
		return err
	}
	if errors.Is(err, windows.ERROR_CANCELLED) {
		var joined interface{ Unwrap() []error }
		if !errors.As(err, &joined) {
			return defenderCancellation{err}
		}
	}
	return fmt.Errorf("%w: %w", ErrDefenderOperation, err)
}

func (x *XXMI) DefenderExclusionFolder(err error) string {
	var dispatched *LaunchDispatchedError
	var rollback *RuntimeRestoreRollbackError
	if x.defender.addFolder == nil || x.defender.removeFolder == nil || errors.As(err, &dispatched) ||
		errors.As(err, &rollback) ||
		errors.Is(err, ErrUpdateRollback) ||
		infra.IsCancellationError(err) {
		return ""
	}
	folder, errRoot := x.cacheRoot()
	path := FileBlockPath(err)
	if errRoot != nil || !filepath.IsAbs(path) || !platform.SameOrChildPath(folder, path) {
		return ""
	}
	return folder
}

func (x *XXMI) AddDefenderFolderExclusion(ctx context.Context, folder string, block error) error {
	changed := false
	if x.eventEmit != nil {
		defer func() {
			if changed {
				x.eventEmit("xxmi:defender-auto-exclusions-changed")
			}
		}()
	}
	x.defenderMu.Lock()
	defer x.defenderMu.Unlock()
	if expected := x.DefenderExclusionFolder(block); expected == "" || !platform.SamePathFold(expected, folder) {
		return errors.New("the approved XXMI exclusion target changed")
	}
	resolved, err := platform.FinalPath(folder)
	if err != nil {
		return err
	}
	// Walk upward from the failed file because a quarantined file or a staging directory may already be gone.
	for parent := filepath.Dir(FileBlockPath(block)); platform.SameOrChildPath(folder, parent); parent = filepath.Dir(parent) {
		finalParent, err := platform.FinalPath(parent)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !platform.SameOrChildPath(resolved, finalParent) {
			return errors.New("the blocked file belongs to a directory outside the XXMI folder")
		}
		break
	}

	client, err := x.settingsClient()
	if err != nil {
		return err
	}
	records, err := client.AppState.ListByPrefix(ctx, defenderFolderKey)
	if err != nil {
		return err
	}
	var owned, unresolved bool
	for _, record := range records {
		if !platform.SamePathFold(record.Value, folder) {
			return errors.New("the recorded XXMI exclusion folder changed")
		}
		switch record.Key {
		case defenderFolderKey:
			owned = true
		case defenderReviewKey:
			unresolved = true
		}
	}
	// A lost helper response cannot establish ownership. Only a confirmed change may be removed by Nahida.
	requestedAt := time.Now().UTC().Format(time.RFC3339Nano)
	if !owned {
		if err := client.AppState.Upsert(ctx, defenderReviewKey, folder, requestedAt); err != nil {
			return err
		}
		changed = true
	}
	added, err := x.defender.addFolder(ctx, folder)
	if err != nil || owned {
		return defenderOperationError(err)
	}
	recordCtx := context.WithoutCancel(ctx)
	if !added {
		if unresolved {
			return nil
		}
		return client.AppState.Delete(recordCtx, defenderReviewKey)
	}
	record := db.AppStateRow{Key: defenderFolderKey, Value: folder, UpdatedAt: requestedAt}
	err = client.AppState.ApplyBatch(recordCtx, []db.AppStateRow{record}, []string{defenderReviewKey})
	if err == nil {
		return nil
	}
	if rollback := x.defender.removeFolder(recordCtx, folder); rollback != nil {
		return errors.Join(err, rollback)
	}
	return errors.Join(err, client.AppState.Delete(recordCtx, defenderReviewKey))
}

func (x *XXMI) AcknowledgeDefenderReview(ctx context.Context, review DefenderFolderReview) error {
	x.defenderMu.Lock()
	defer x.defenderMu.Unlock()
	client, err := x.settingsClient()
	if err != nil {
		return err
	}
	record, err := client.AppState.Get(ctx, defenderReviewKey)
	if err != nil || record == nil || record.UpdatedAt != review.requestedAt {
		return err
	}
	return client.AppState.Delete(ctx, defenderReviewKey)
}

func (x *XXMI) removeDefenderFolderExclusion(ctx context.Context, client *db.Client) error {
	record, err := client.AppState.Get(ctx, defenderFolderKey)
	if err != nil || record == nil {
		return err
	}
	if x.defender.removeFolder == nil {
		return errors.New("cannot remove Microsoft Defender exclusion without the elevated helper")
	}
	if err := x.defender.removeFolder(ctx, record.Value); err != nil {
		return defenderOperationError(err)
	}
	return client.AppState.Delete(context.WithoutCancel(ctx), record.Key)
}

func (x *XXMI) RemoveDefenderExclusions(ctx context.Context) error {
	if x.eventEmit != nil {
		defer x.eventEmit("xxmi:defender-auto-exclusions-changed")
	}
	x.packageMu.Lock()
	defer x.packageMu.Unlock()
	x.defenderMu.Lock()
	defer x.defenderMu.Unlock()
	client, err := x.settingsClient()
	if err != nil {
		return err
	}

	err = x.removeDefenderFolderExclusion(ctx, client)
	if !errors.Is(err, windows.ERROR_CANCELLED) && !errors.Is(err, context.Canceled) {
		err = errors.Join(err, x.removeDefenderImporterExclusions(ctx, client))
	}
	if !errors.Is(err, windows.ERROR_CANCELLED) && !errors.Is(err, context.Canceled) {
		err = errors.Join(err, x.removeDefenderCacheExclusions(ctx, client, defenderCachePrefix))
	}
	if err == nil || infra.IsCancellationError(err) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrDefenderCleanupPending, err)
}

func (x *XXMI) removeDefenderCacheExclusions(ctx context.Context, client *db.Client, prefix string) error {
	if err := x.removePendingDefenderCacheStaging(ctx, client, prefix); err != nil {
		return err
	}
	if err := x.removePendingDefenderExclusions(ctx, client, prefix); err != nil {
		return err
	}
	rows, err := client.AppState.ListByPrefix(ctx, prefix)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if x.defender.removeCache == nil {
			return errors.New("cannot remove Microsoft Defender exclusion without the elevated helper")
		}
		var request elevated.XXMIDLLExclusion
		if err := json.Unmarshal([]byte(row.Value), &request); err != nil {
			return err
		}
		if err := x.defender.removeCache(ctx, request); err != nil {
			return defenderOperationError(err)
		}
		if err := client.AppState.Delete(ctx, row.Key); err != nil {
			return err
		}
	}
	return nil
}

func (x *XXMI) removePendingDefenderCacheStaging(ctx context.Context, client *db.Client, prefix string) error {
	rows, err := pendingDefenderExclusions(ctx, client, prefix, false)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Confirmed && row.Ownership.Staging {
			if err := x.removePendingDefenderExclusion(
				ctx,
				client,
				row,
				elevated.XXMIDLLExclusionOwnership{Staging: true},
			); err != nil {
				return err
			}
		}
	}
	return nil
}

type defenderImporterExclusion struct {
	Folder string
	SHA256 string
}

func newDefenderImporterExclusion(importer, folder, hash string) (db.AppStateRow, error) {
	value, err := json.Marshal(defenderImporterExclusion{Folder: folder, SHA256: hash})
	return db.AppStateRow{Key: defenderImporterPrefix + importer, Value: string(value)}, err
}

func readDefenderImporterExclusion(row db.AppStateRow) (defenderImporterExclusion, error) {
	if !strings.HasPrefix(row.Value, "{") {
		return defenderImporterExclusion{Folder: row.Value}, nil
	}
	var exclusion defenderImporterExclusion
	err := json.Unmarshal([]byte(row.Value), &exclusion)
	return exclusion, err
}

func (x *XXMI) removeDefenderImporterExclusions(ctx context.Context, client *db.Client) error {
	pendingErr := x.removePendingDefenderExclusions(ctx, client, defenderImporterPrefix)
	if errors.Is(pendingErr, windows.ERROR_CANCELLED) || errors.Is(pendingErr, context.Canceled) {
		return pendingErr
	}
	rows, err := client.AppState.ListByPrefix(ctx, defenderImporterPrefix)
	if err != nil {
		return errors.Join(pendingErr, err)
	}
	for _, row := range rows {
		if err := x.removeDefenderImporterExclusion(ctx, client, row); err != nil {
			return errors.Join(pendingErr, err)
		}
	}
	return pendingErr
}

func (x *XXMI) removeDefenderImporterExclusion(ctx context.Context, client *db.Client, row db.AppStateRow) error {
	if x.defender.removeImporter == nil {
		return errors.New("cannot remove Microsoft Defender exclusion without the elevated helper")
	}
	exclusion, err := readDefenderImporterExclusion(row)
	if err != nil {
		return err
	}
	if err := x.defender.removeImporter(ctx, exclusion.Folder); err != nil {
		return defenderOperationError(
			fmt.Errorf("remove Microsoft Defender DLL exclusion from %s: %w", exclusion.Folder, err),
		)
	}
	if err := client.AppState.Delete(ctx, row.Key); err != nil {
		return err
	}
	x.wakeDefenderWatch()
	return nil
}

func (x *XXMI) reconcileDefenderImporterExclusion(
	ctx context.Context, client *db.Client, importer string, cfg ImporterConfig, keep bool,
) error {
	key := defenderImporterPrefix + importer
	if !keep {
		if err := x.retryPendingDefenderExclusion(ctx, client, key); err != nil {
			return err
		}
	}
	rows, err := client.AppState.ListByPrefix(ctx, defenderImporterPrefix)
	if err != nil || len(rows) == 0 {
		return err
	}
	var resolved string
	if cfg.Enabled {
		resolved, _ = platform.FinalPath(cfg.ImporterFolder)
	}
	for _, row := range rows {
		exclusion, err := readDefenderImporterExclusion(row)
		if err != nil {
			return err
		}
		sameFolder := resolved != "" && platform.SamePathFold(resolved, exclusion.Folder)
		if row.Key == key && keep && sameFolder || row.Key != key && !sameFolder {
			continue
		}
		if err := x.removeDefenderImporterExclusion(ctx, client, row); err != nil {
			return err
		}
	}
	return nil
}

func (x *XXMI) revokeImporterDLLExclusion(ctx context.Context, importer string) error {
	if x.defender.removeImporter == nil {
		return nil
	}
	x.defenderMu.Lock()
	defer x.defenderMu.Unlock()
	client, err := x.settingsClient()
	if err != nil {
		return err
	}
	return x.removeOwnedImporterDLLExclusion(ctx, client, importer)
}

func (x *XXMI) removeOwnedImporterDLLExclusion(ctx context.Context, client *db.Client, importer string) error {
	key := defenderImporterPrefix + importer
	if err := x.retryPendingDefenderExclusion(ctx, client, key); err != nil {
		return err
	}
	row, err := client.AppState.Get(ctx, key)
	if err != nil || row == nil {
		return err
	}
	return x.removeDefenderImporterExclusion(ctx, client, *row)
}

func (x *XXMI) saveSharedCustomDLL(ctx context.Context, client *db.Client, id string, followers []string) error {
	x.defenderMu.Lock()
	defer x.defenderMu.Unlock()
	if id != "" {
		for _, importer := range followers {
			cfg, err := x.GetImporterConfig(ctx, importer)
			if err != nil {
				return err
			}
			if cfg.Migoto.UnsafeMode && cfg.CustomDLL == "" {
				if err := x.removeOwnedImporterDLLExclusion(ctx, client, importer); err != nil {
					return err
				}
			}
		}
	}
	return client.Settings.Upsert(ctx, sharedCustomDLLKey, &id)
}

type pendingDLLExclusion struct {
	Target    elevated.XXMIDLLExclusion
	Ownership elevated.XXMIDLLExclusionOwnership
	Confirmed bool
}

func (p pendingDLLExclusion) row(key string) (db.AppStateRow, error) {
	value, err := json.Marshal(p)
	return db.AppStateRow{Key: key, Value: string(value), UpdatedAt: time.Now().UTC().Format(time.RFC3339)}, err
}

func (p pendingDLLExclusion) persist(ctx context.Context, client *db.Client, key string) error {
	if p.Ownership == (elevated.XXMIDLLExclusionOwnership{}) {
		return client.AppState.Delete(ctx, key)
	}
	row, err := p.row(key)
	if err != nil {
		return err
	}
	return client.AppState.Upsert(ctx, row.Key, row.Value, row.UpdatedAt)
}

type pendingDefenderRow struct {
	key string
	pendingDLLExclusion
}

func pendingDefenderExclusions(
	ctx context.Context,
	client *db.Client,
	key string,
	exact bool,
) ([]pendingDefenderRow, error) {
	prefix := defenderPendingPrefix + key
	rows, err := client.AppState.ListByPrefix(ctx, prefix)
	if err != nil {
		return nil, err
	}
	var pending []pendingDefenderRow
	for _, row := range rows {
		if !strings.HasPrefix(row.Key, prefix) ||
			exact && row.Key != prefix && !strings.HasPrefix(row.Key, prefix+":") {
			continue
		}
		entry := pendingDefenderRow{key: row.Key}
		if err := json.Unmarshal([]byte(row.Value), &entry.pendingDLLExclusion); err != nil {
			return nil, err
		}
		pending = append(pending, entry)
	}
	return pending, nil
}

func (x *XXMI) retryPendingDefenderExclusion(ctx context.Context, client *db.Client, key string) error {
	rows, err := pendingDefenderExclusions(ctx, client, key, true)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if !row.Ownership.Final {
			continue
		}
		removeErr := x.removePendingDefenderExclusion(ctx, client, row, elevated.XXMIDLLExclusionOwnership{Final: true})
		err = errors.Join(err, removeErr)
		if errors.Is(removeErr, windows.ERROR_CANCELLED) || infra.IsCancellationError(removeErr) {
			break
		}
	}
	return err
}

func (x *XXMI) removePendingDefenderExclusions(ctx context.Context, client *db.Client, prefix string) error {
	rows, err := pendingDefenderExclusions(ctx, client, prefix, false)
	if err != nil {
		return err
	}
	for _, row := range rows {
		removeErr := x.removePendingDefenderExclusion(ctx, client, row, row.Ownership)
		err = errors.Join(err, removeErr)
		if errors.Is(removeErr, windows.ERROR_CANCELLED) || infra.IsCancellationError(removeErr) {
			break
		}
	}
	return err
}

func (x *XXMI) removePendingDefenderExclusion(
	ctx context.Context, client *db.Client, row pendingDefenderRow, remove elevated.XXMIDLLExclusionOwnership,
) error {
	// A plan, including records from versions that did not distinguish plans from results, cannot authorize removal.
	if !row.Confirmed || row.Ownership == (elevated.XXMIDLLExclusionOwnership{}) {
		return client.AppState.Delete(ctx, row.key)
	}
	if x.defender.removePending == nil {
		return errors.New("cannot recover pending Microsoft Defender exclusion without the elevated helper")
	}
	remaining, err := x.defender.removePending(ctx, row.Target, remove)
	err = defenderOperationError(err)
	if remaining == nil {
		return err
	}
	if remove.Final {
		row.Ownership.Final = remaining.Final
	}
	if remove.Staging {
		row.Ownership.Staging = remaining.Staging
	}
	return errors.Join(err, row.persist(context.WithoutCancel(ctx), client, row.key))
}
