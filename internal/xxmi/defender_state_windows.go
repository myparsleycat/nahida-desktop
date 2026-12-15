package xxmi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

const (
	defenderAutoExclusionsKey = "xxmi_defender_auto_recovery"
	defenderPrefix            = "xxmi:defender-"
	defenderImporterPrefix    = defenderPrefix + "importer:"
	defenderCachePrefix       = defenderPrefix + "cache:"
	defenderPendingPrefix     = defenderPrefix + "pending:"
)

func defenderExclusionsEnabled(ctx context.Context, client *db.Client) (bool, error) {
	value, err := client.Settings.GetValue(ctx, defenderAutoExclusionsKey)
	if err != nil {
		return false, err
	}
	return value != nil && *value == "true", nil
}

var (
	ErrDefenderCleanupPending = errors.New("XXMI_DEFENDER_CLEANUP_PENDING")
	ErrDefenderOperation      = errors.New("XXMI_DEFENDER_OPERATION_FAILED")
)

type defenderCancellation struct{ error }

func (e defenderCancellation) Unwrap() error { return e.error }

func (defenderCancellation) DiagnosticSource() error { return context.Canceled }

func defenderOperationError(ctx context.Context, err error) error {
	if err == nil || infra.IsCancellationError(err) {
		return err
	}
	if errors.Is(err, windows.ERROR_CANCELLED) {
		if attempt := exclusionAttempt(ctx); attempt != nil {
			attempt.elevationDeclined.Store(true)
		}
		var joined interface{ Unwrap() []error }
		if !errors.As(err, &joined) {
			return defenderCancellation{err}
		}
	}
	return fmt.Errorf("%w: %w", ErrDefenderOperation, err)
}

func (x *XXMI) SetDefenderAutoExclusions(ctx context.Context, enabled bool) error {
	var saved bool
	defer func() {
		if saved && x.eventEmit != nil {
			x.eventEmit("xxmi:defender-auto-exclusions-changed")
		}
	}()
	if !enabled {
		x.packageMu.Lock()
		defer x.packageMu.Unlock()
	}
	x.defenderMu.Lock()
	defer x.defenderMu.Unlock()
	client, err := x.settingsClient()
	if err != nil {
		return err
	}
	value := strconv.FormatBool(enabled)
	if err := client.Settings.Upsert(ctx, defenderAutoExclusionsKey, &value); err != nil {
		return err
	}

	saved = true
	if enabled {
		return nil
	}
	err = x.removeDefenderImporterExclusions(ctx, client)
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
			return defenderOperationError(ctx, err)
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

func defenderCacheExclusion(request elevated.XXMIDLLExclusion) (db.AppStateRow, error) {
	request.Staging = ""
	key := defenderCachePrefix + request.Package + ":" + request.Version + ":" + request.File
	value, err := json.Marshal(request)
	if err != nil {
		return db.AppStateRow{}, err
	}
	return db.AppStateRow{Key: key, Value: string(value)}, nil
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
			ctx,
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
		if _, err := x.retryPendingDefenderExclusion(ctx, client, key, ""); err != nil {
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
	if _, err := x.retryPendingDefenderExclusion(ctx, client, key, ""); err != nil {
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

func (x *XXMI) beginDLLWriteExclusion(
	ctx context.Context, client *db.Client, request elevated.XXMIDLLExclusion, row db.AppStateRow,
	directory *os.Root, destination string,
) (func(bool) error, error) {
	// CheckExclusion needs a file at the final path, even before a new installation is published.
	placeholder, err := openInstallTempFile(directory, request.File, 0o600)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("prepare Defender exclusion path %s: %w", destination, err)
	}
	finish, err := x.beginTrackedDLLExclusion(ctx, client, request, row)
	if placeholder != nil {
		err = errors.Join(err, placeholder.cleanup(true))
	}
	if err != nil {
		if finish != nil {
			err = errors.Join(err, finish(false))
		}
		return nil, fmt.Errorf("prepare Microsoft Defender DLL exclusions for %s: %w", destination, err)
	}
	return finish, nil
}

// An importer still settles its existing ownership record when Defender is unavailable.
func (x *XXMI) beginTrackedDLLExclusion(
	ctx context.Context, client *db.Client, request elevated.XXMIDLLExclusion, final db.AppStateRow,
) (func(bool) error, error) {
	var skipExclusion bool
	if request.Staging != "" || request.ImporterFolder != "" {
		var verifiedImporterFolder string
		// An importer with no staging path already holds its verified DLL open.
		if request.Staging == "" {
			verifiedImporterFolder = request.ImporterFolder
		}
		var err error
		skipExclusion, err = x.retryPendingDefenderExclusion(ctx, client, final.Key, verifiedImporterFolder)
		if err != nil {
			return nil, err
		}
	}
	key := defenderPendingPrefix + final.Key + ":" + uuid.NewString()
	pending := pendingDLLExclusion{Target: request}
	pendingSaved := false
	var finish elevated.FinishXXMIDLLExclusion
	attempt := exclusionAttempt(ctx)
	if !skipExclusion && (attempt == nil || !attempt.unavailable.Load()) {
		var err error
		finish, err = x.defender.exclude(
			ctx,
			request,
			func(ownership elevated.XXMIDLLExclusionOwnership, confirmed bool) error {
				pending.Ownership = ownership
				pending.Confirmed = confirmed
				if ownership == (elevated.XXMIDLLExclusionOwnership{}) {
					if !pendingSaved {
						return nil
					}
					err := client.AppState.Delete(context.WithoutCancel(ctx), key)
					pendingSaved = err != nil
					return err
				}
				row, err := pending.row(key)
				if err != nil {
					return err
				}
				err = client.AppState.Upsert(context.WithoutCancel(ctx), row.Key, row.Value, row.UpdatedAt)
				pendingSaved = pendingSaved || err == nil
				return err
			},
		)
		if errors.Is(err, elevated.ErrDefenderUnavailable) && !pendingSaved {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if attempt != nil {
				attempt.unavailable.Store(true)
			}
			if x.eventEmit != nil {
				x.eventEmit("xxmi:defender-unavailable")
			}
			_ = infra.ReportError(x.log, err, "XXMI", infra.Diagnostic{
				Operation: "apply-defender-exclusion", Stage: "prepare", Severity: infra.DiagnosticWarn,
				Fields: map[string]any{
					"package": request.Package, "version": request.Version, "file": request.File,
					"importerFolder": request.ImporterFolder,
				},
			})
			if request.ImporterFolder == "" {
				return nil, nil
			}
		} else if err != nil {
			if pendingSaved && x.eventEmit != nil {
				x.eventEmit("xxmi:defender-auto-exclusions-changed")
			}
			return nil, defenderOperationError(ctx, err)
		}
	}
	return func(keep bool) error {
		if pendingSaved && x.eventEmit != nil {
			defer x.eventEmit("xxmi:defender-auto-exclusions-changed")
		}
		cleanupCtx := context.WithoutCancel(ctx)
		var finishErr error
		var retained bool
		if finish != nil {
			settled, err := finish(keep)
			if settled == nil {
				return err
			}
			finishErr = err
			pending.Confirmed = true
			pending.Ownership = settled.Remaining
			retained = settled.Retained
		}
		if keep && request.ImporterFolder != "" {
			defer x.wakeDefenderWatch()
			if !retained {
				owned, err := client.AppState.Get(cleanupCtx, final.Key)
				if err != nil {
					return errors.Join(finishErr, err)
				}
				if owned != nil {
					exclusion, err := readDefenderImporterExclusion(*owned)
					if err != nil {
						return errors.Join(finishErr, err)
					}
					retained = platform.SamePathFold(exclusion.Folder, request.ImporterFolder)
				}
			}
		}
		if retained {
			final.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			if pending.Ownership == (elevated.XXMIDLLExclusionOwnership{}) {
				var deleteKeys []string
				if pendingSaved {
					deleteKeys = []string{key}
				}
				err := client.AppState.ApplyBatch(cleanupCtx, []db.AppStateRow{final}, deleteKeys)
				return errors.Join(finishErr, err)
			}
			row, err := pending.row(key)
			if err != nil {
				return errors.Join(finishErr, err)
			}
			err = client.AppState.ApplyBatch(cleanupCtx, []db.AppStateRow{final, row}, nil)
			return errors.Join(finishErr, err)
		}
		if pendingSaved || pending.Ownership != (elevated.XXMIDLLExclusionOwnership{}) {
			return errors.Join(finishErr, pending.persist(cleanupCtx, client, key))
		}
		return finishErr
	}, nil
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

func (x *XXMI) retryPendingDefenderExclusion(
	ctx context.Context, client *db.Client, key, verifiedImporterFolder string,
) (deferred bool, err error) {
	rows, err := pendingDefenderExclusions(ctx, client, key, true)
	if err != nil {
		return false, err
	}
	var unavailable error
	for _, row := range rows {
		if !row.Ownership.Final {
			continue
		}
		removeErr := x.removePendingDefenderExclusion(ctx, client, row, elevated.XXMIDLLExclusionOwnership{Final: true})
		if errors.Is(removeErr, windows.ERROR_CANCELLED) || infra.IsCancellationError(removeErr) {
			return false, errors.Join(err, unavailable, removeErr)
		}
		if errors.Is(removeErr, elevated.ErrDefenderUnavailable) && verifiedImporterFolder != "" &&
			row.Target.File == customDLLName && platform.SamePathFold(row.Target.ImporterFolder, verifiedImporterFolder) {
			unavailable = removeErr
			continue
		}
		err = errors.Join(err, removeErr)
	}
	if err != nil || unavailable == nil {
		return false, errors.Join(err, unavailable)
	}
	_ = infra.ReportError(x.log, unavailable, "XXMI", infra.Diagnostic{
		Operation: "remove-pending-defender-exclusion", Stage: "retry", Severity: infra.DiagnosticWarn,
		Fields: map[string]any{"key": key, "importerFolder": verifiedImporterFolder},
	})
	return true, ctx.Err()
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
	err = defenderOperationError(ctx, err)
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
