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

type dllExclusionAttempt struct {
	elevationDeclined atomic.Bool
	unavailable       atomic.Bool
}

type dllExclusionKey struct{}

func withDLLExclusionAttempt(ctx context.Context) context.Context {
	if exclusionAttempt(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, dllExclusionKey{}, new(dllExclusionAttempt))
}

func exclusionAttempt(ctx context.Context) *dllExclusionAttempt {
	attempt, _ := ctx.Value(dllExclusionKey{}).(*dllExclusionAttempt)
	return attempt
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
	if r.x.defender.exclude != nil {
		request := elevated.XXMIDLLExclusion{
			Package: r.pkg, Version: r.version, Staging: filepath.Base(r.staging), File: name,
		}
		destination := filepath.Join(filepath.Dir(r.staging), r.version, name)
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
		return nil, nil
	}
	attempt := exclusionAttempt(ctx)
	if attempt != nil && attempt.elevationDeclined.Load() {
		return nil, defenderCancellation{windows.ERROR_CANCELLED}
	}
	row, err := defenderCacheExclusion(request)
	if err != nil {
		return nil, err
	}
	if attempt != nil && attempt.unavailable.Load() {
		_, err = x.retryPendingDefenderExclusion(ctx, client, row.Key, "")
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
		attempt := exclusionAttempt(ctx)
		if attempt != nil && (attempt.elevationDeclined.Load() || attempt.unavailable.Load()) {
			break
		}
		request := elevated.XXMIDLLExclusion{Package: pkg, Version: version, File: name}
		err := x.reconcileCachedDLLExclusion(ctx, client, request, pending)
		if errors.Is(err, windows.ERROR_CANCELLED) || errors.Is(err, context.Canceled) {
			return err
		}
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
