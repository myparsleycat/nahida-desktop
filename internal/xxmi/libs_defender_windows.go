package xxmi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/infra"
)

type DLLExclusion struct {
	Provider, Version, Path string
}

type DLLExclusionDecision uint8

const (
	DLLExclusionCanceled DLLExclusionDecision = iota
	DLLExclusionApproved
	DLLExclusionSkipped
)

type dllExclusionConfirmation struct {
	confirm           func(context.Context, DLLExclusion) DLLExclusionDecision
	skipped           bool
	elevationDeclined atomic.Bool
}

type dllExclusionKey struct{}

func WithDLLExclusionConfirmation(
	ctx context.Context, confirm func(context.Context, DLLExclusion) DLLExclusionDecision,
) context.Context {
	return context.WithValue(ctx, dllExclusionKey{}, &dllExclusionConfirmation{confirm: confirm})
}

func withDLLExclusionAttempt(ctx context.Context) context.Context {
	if _, ok := ctx.Value(dllExclusionKey{}).(*dllExclusionConfirmation); ok {
		return ctx
	}
	return WithDLLExclusionConfirmation(ctx, nil)
}

func noteDefenderElevationDeclined(ctx context.Context, err error) {
	if errors.Is(err, windows.ERROR_CANCELLED) {
		if attempt, ok := ctx.Value(dllExclusionKey{}).(*dllExclusionConfirmation); ok {
			attempt.elevationDeclined.Store(true)
		}
	}
}

type libsDefender struct {
	exclude func(context.Context, elevated.XXMIDLLExclusion, elevated.RecordXXMIDLLExclusion) (
		elevated.FinishXXMIDLLExclusion, error,
	)
	removePending func(context.Context, elevated.XXMIDLLExclusion, elevated.XXMIDLLExclusionOwnership) (
		*elevated.XXMIDLLExclusionOwnership, error,
	)
	removeCache    func(context.Context, elevated.XXMIDLLExclusion) error
	removeImporter func(context.Context, string) error
}

type libsInstall struct {
	x                     *XXMI
	pkg, version, staging string
	finish                []func(bool) error
}

func (r *libsInstall) settle(err *error) {
	keep := *err == nil
	for _, finish := range r.finish {
		finishErr := finish(keep)
		if keep {
			r.x.reportCleanup(finishErr, "finish-xxmi-cache-defender-exclusion")
		} else {
			*err = errors.Join(*err, finishErr)
		}
	}
}

func (r *libsInstall) writeVerifiedDLL(ctx context.Context, name string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	request := elevated.XXMIDLLExclusion{
		Package: r.pkg, Version: r.version, Staging: filepath.Base(r.staging), File: name,
	}
	destination := filepath.Join(filepath.Dir(r.staging), r.version, name)
	enabled, err := r.x.approveDLLExclusion(ctx, request, destination)
	if err != nil {
		return err
	}
	var exclusionErr error
	if enabled {
		finish, err := r.x.beginCacheDLLExclusion(ctx, request)
		if infra.IsCancellationError(err) {
			return err
		}
		if err != nil {
			noteDefenderElevationDeclined(ctx, err)
			exclusionErr = err
		} else {
			r.finish = append(r.finish, finish)
		}
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(err, exclusionErr)
	}
	file, err := os.OpenFile(filepath.Join(r.staging, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, err = file.Write(data)
		err = errors.Join(err, file.Close())
	}
	return r.x.reportDefenderFallback(destination, err, exclusionErr)
}

func (x *XXMI) reportDefenderFallback(path string, writeErr, exclusionErr error) error {
	if exclusionErr == nil {
		return writeErr
	}
	exclusionErr = fmt.Errorf("apply Microsoft Defender DLL exclusion to %s: %w", path, exclusionErr)
	if writeErr != nil {
		return errors.Join(writeErr, exclusionErr)
	}
	_ = infra.ReportError(x.log, exclusionErr, "XXMI", infra.Diagnostic{
		Operation: "apply-defender-exclusion", Severity: infra.DiagnosticWarn,
	})
	return nil
}

func (x *XXMI) approveDLLExclusion(ctx context.Context, request elevated.XXMIDLLExclusion, path string) (bool, error) {
	if x.defender.exclude == nil {
		return false, nil
	}
	x.defenderConsentMu.Lock()
	defer x.defenderConsentMu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	confirmation, _ := ctx.Value(dllExclusionKey{}).(*dllExclusionConfirmation)
	if confirmation != nil && confirmation.elevationDeclined.Load() {
		return false, nil
	}
	client, err := x.settingsClient()
	if err != nil {
		return false, err
	}
	enabled, err := defenderExclusionsEnabled(ctx, client)
	if err != nil || enabled {
		return enabled, err
	}
	if confirmation == nil || confirmation.confirm == nil || confirmation.skipped {
		return false, nil
	}
	provider := "SpectrumQT"
	if spec, ok := lookupOverlayPackage(request.Package); ok {
		provider = spec.id
	}
	switch confirmation.confirm(ctx, DLLExclusion{Provider: provider, Version: request.Version, Path: path}) {
	case DLLExclusionApproved:
		if err := ctx.Err(); err != nil {
			return false, err
		}
		return true, x.SetDefenderAutoExclusions(ctx, true)
	case DLLExclusionSkipped:
		confirmation.skipped = true
		return false, ctx.Err()
	default:
		return false, context.Canceled
	}
}

func (x *XXMI) beginCacheDLLExclusion(
	ctx context.Context, request elevated.XXMIDLLExclusion,
) (func(bool) error, error) {
	x.defenderMu.Lock()
	defer x.defenderMu.Unlock()
	client, err := x.settingsClient()
	if err != nil {
		return nil, err
	}
	enabled, err := defenderExclusionsEnabled(ctx, client)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, context.Canceled
	}
	row, err := defenderCacheExclusion(request)
	if err != nil {
		return nil, err
	}
	return x.beginTrackedDLLExclusion(ctx, client, request, row)
}

func (x *XXMI) reconcileVerifiedCacheDLLs(ctx context.Context, pkg, version string, names []string) error {
	if x.defender.exclude == nil {
		return nil
	}
	x.defenderMu.Lock()
	defer x.defenderMu.Unlock()
	client, err := x.settingsClient()
	if err != nil {
		return err
	}
	enabled, err := defenderExclusionsEnabled(ctx, client)
	if err != nil || !enabled {
		return err
	}
	rows, err := pendingDefenderExclusions(ctx, client, defenderCachePrefix+pkg+":"+version+":", false)
	if err != nil || len(rows) == 0 {
		return err
	}
	byFile := make(map[string][]pendingDefenderRow)
	for _, row := range rows {
		if row.Ownership.Final && row.Target.Package == pkg && row.Target.Version == version &&
			row.Target.ImporterFolder == "" {
			byFile[row.Target.File] = append(byFile[row.Target.File], row)
		}
	}
	for _, name := range names {
		pending := byFile[name]
		if len(pending) == 0 || !strings.EqualFold(filepath.Ext(name), ".dll") {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		attempt, _ := ctx.Value(dllExclusionKey{}).(*dllExclusionConfirmation)
		if attempt != nil && attempt.elevationDeclined.Load() {
			break
		}
		request := elevated.XXMIDLLExclusion{Package: pkg, Version: version, File: name}
		err := x.reconcileCachedDLLExclusion(ctx, client, request, pending)
		noteDefenderElevationDeclined(ctx, err)
		x.reportCleanup(err, "reconcile-xxmi-cache-defender-exclusion")
	}
	return ctx.Err()
}

func (x *XXMI) reconcileCachedDLLExclusion(
	ctx context.Context, client *db.Client, request elevated.XXMIDLLExclusion, pending []pendingDefenderRow,
) error {
	final, err := defenderCacheExclusion(request)
	if err != nil {
		return err
	}
	finish, err := x.beginTrackedDLLExclusion(ctx, client, request, final)
	if err != nil {
		return err
	}
	if err := finish(true); err != nil {
		return err
	}

	var upserts []db.AppStateRow
	var deleteKeys []string
	var priorFinal bool
	for _, row := range pending {
		priorFinal = priorFinal || row.Confirmed
		if !row.Confirmed || !row.Ownership.Staging {
			deleteKeys = append(deleteKeys, row.key)
			continue
		}
		row.Ownership.Final = false
		entry, err := row.row(row.key)
		if err != nil {
			return err
		}
		upserts = append(upserts, entry)
	}
	if priorFinal {
		final.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		upserts = append(upserts, final)
	}
	return client.AppState.ApplyBatch(context.WithoutCancel(ctx), upserts, deleteKeys)
}

func IsAntivirusBlockedFile(err error) bool {
	return errors.Is(err, windows.ERROR_VIRUS_INFECTED) || errors.Is(err, windows.ERROR_VIRUS_DELETED)
}
