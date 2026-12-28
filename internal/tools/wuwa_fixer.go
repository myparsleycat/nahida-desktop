package tools

import (
	"context"

	"nahida.live/desktop/internal/platform"
	wuwafixer "nahida.live/desktop/internal/tools/wuwa_fixer"
)

type (
	GitHubRateState        = wuwafixer.GitHubRateState
	WuwaFixerOptions       = wuwafixer.WuwaFixerOptions
	WuwaBackupFile         = wuwafixer.WuwaBackupFile
	WuwaBackupGroup        = wuwafixer.WuwaBackupGroup
	WuwaBackupSize         = wuwafixer.WuwaBackupSize
	WuwaFixerStatus        = wuwafixer.WuwaFixerStatus
	WuwaFixerPrepareResult = wuwafixer.WuwaFixerPrepareResult
)

func (t *Tools) WuwaFixerGetRateStatus(ctx context.Context) (*GitHubRateState, error) {
	return t.wuwa.WuwaFixerGetRateStatus(ctx)
}

func (t *Tools) WuwaFixerGetStatus(ctx context.Context, importer *string) (WuwaFixerStatus, error) {
	return t.wuwa.WuwaFixerGetStatus(ctx, importer)
}

func (t *Tools) WuwaFixerPrepareRun(ctx context.Context, importer *string) (WuwaFixerPrepareResult, error) {
	return t.wuwa.WuwaFixerPrepareRun(ctx, importer)
}

func (t *Tools) WuwaFixerInstallOrUpdate(ctx context.Context) (WuwaFixerStatus, error) {
	return t.wuwa.WuwaFixerInstallOrUpdate(ctx)
}

func (t *Tools) WuwaFixerExecute(
	ctx context.Context,
	req wuwafixer.Request,
	progress func(wuwafixer.Progress),
) (wuwafixer.Result, error) {
	return t.wuwa.RunManual(ctx, req, progress)
}

func (t *Tools) WuwaFixerBackups(ctx context.Context, target platform.DirectoryRef) (wuwafixer.BackupOverview, error) {
	return t.wuwa.Backups(ctx, target)
}

func (t *Tools) WuwaFixerChangeBackups(ctx context.Context, target platform.DirectoryRef, req wuwafixer.Restore) error {
	return t.wuwa.ChangeBackups(ctx, target, req)
}

func (t *Tools) WuwaFixerRun(ctx context.Context, modPath string, options WuwaFixerOptions) error {
	return t.wuwa.WuwaFixerRun(ctx, modPath, options)
}

func (t *Tools) WuwaFixerScanBackups(ctx context.Context, target platform.DirectoryRef) ([]WuwaBackupGroup, error) {
	return t.wuwa.WuwaFixerScanBackups(ctx, target)
}

func (t *Tools) WuwaFixerGetBackupSize(ctx context.Context, target platform.DirectoryRef) (WuwaBackupSize, error) {
	return t.wuwa.WuwaFixerGetBackupSize(ctx, target)
}

func (t *Tools) WuwaFixerRollbackToGroup(ctx context.Context, target platform.DirectoryRef, groupKey string) error {
	return t.wuwa.WuwaFixerRollbackToGroup(ctx, target, groupKey)
}

func (t *Tools) WuwaFixerCleanBackups(ctx context.Context, target platform.DirectoryRef) error {
	return t.wuwa.WuwaFixerCleanBackups(ctx, target)
}

func (t *Tools) StartWuwaAutoUpdateCheck() {
	t.wuwa.StartWuwaAutoUpdateCheck()
}

func (t *Tools) stopWuwaAutoUpdateCheck() error {
	return t.wuwa.Shutdown()
}
