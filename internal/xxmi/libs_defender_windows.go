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

func (r *libsInstall) writeVerifiedDLL(ctx context.Context, name string, data []byte) (returnErr error) {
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
	stage, err := openInstallRoot(r.staging)
	if err != nil {
		return err
	}
	defer func() { _ = stage.Close() }()
	temporary, err := openInstallTempFile(stage.root, name, 0o600)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, temporary.close()) }()
	if enabled {
		finish, err := r.x.beginCacheDLLExclusion(ctx, request, destination)
		if err != nil {
			return err
		}
		if finish != nil {
			r.finish = append(r.finish, finish)
		}
		if err := temporary.verify(stage.root); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err = temporary.file.Write(data)
	return err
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
	client, err := x.settingsClient()
	if err != nil {
		return false, err
	}
	enabled, err := defenderExclusionsEnabled(ctx, client)
	if err != nil {
		return false, err
	}
	if enabled {
		if confirmation != nil && confirmation.elevationDeclined.Load() {
			return false, windows.ERROR_CANCELLED
		}
		return true, nil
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
	ctx context.Context, request elevated.XXMIDLLExclusion, destination string,
) (finish func(bool) error, returnErr error) {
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
	parent, err := openInstallRoot(filepath.Dir(filepath.Dir(destination)))
	if err != nil {
		return nil, err
	}
	defer func() { _ = parent.Close() }()
	directory, err := parent.openChild(request.Version)
	created := false
	if errors.Is(err, os.ErrNotExist) {
		mkdirErr := parent.root.Mkdir(request.Version, 0o700)
		if mkdirErr != nil && !errors.Is(mkdirErr, os.ErrExist) {
			return nil, mkdirErr
		}
		created = mkdirErr == nil
		directory, err = parent.openChild(request.Version)
	}
	if err != nil {
		return nil, err
	}
	var createdInfo os.FileInfo
	defer func() {
		_ = directory.Close()
		if createdInfo == nil {
			return
		}
		current, err := parent.root.Lstat(request.Version)
		if err == nil {
			if !os.SameFile(createdInfo, current) {
				err = fmt.Errorf("directory changed while verifying Defender exclusions: %s", directory.path)
			} else {
				err = parent.root.Remove(request.Version)
			}
		}
		if err != nil {
			returnErr = errors.Join(returnErr, err)
			if finish != nil {
				returnErr = errors.Join(returnErr, finish(false))
				finish = nil
			}
		}
	}()
	if created {
		createdInfo, err = directory.root.Stat(".")
		if err != nil {
			return nil, err
		}
	}
	return x.beginDLLWriteExclusion(ctx, client, request, row, directory.root, destination)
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
	if err != nil || finish == nil {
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
