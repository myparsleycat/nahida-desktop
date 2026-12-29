package tools

import (
	"context"

	"nahida.live/desktop/internal/mod"
	fixinspection "nahida.live/desktop/internal/tools/fix_inspection"
)

type (
	FixInspectionResult   = fixinspection.FixInspectionResult
	FixInspectionRecord   = fixinspection.FixInspectionRecord
	FixInspectionSnapshot = fixinspection.FixInspectionSnapshot
	WuwaWarning           = fixinspection.WuwaWarning
)

func (t *Tools) StartWuwaInspections(ctx context.Context, mods *mod.Mod, enabled, includeDHash bool) {
	t.fixInspection.SetWuwaDHashNotification(includeDHash)
	if enabled {
		mods.WatchWuwaMods(ctx, t.fixInspection.QueueWuwaChange)
	}
	t.fixInspection.StartWuwa(t.wuwa, mods.ListWuwaMods, enabled)
}

func (t *Tools) SetWuwaDHashNotification(enabled bool) {
	t.fixInspection.SetWuwaDHashNotification(enabled)
}

func (t *Tools) SetWuwaInspections(ctx context.Context, mods *mod.Mod, enabled bool) {
	if enabled {
		mods.WatchWuwaMods(ctx, t.fixInspection.QueueWuwaChange)
		t.fixInspection.SetWuwaEnabled(true)
	} else {
		t.fixInspection.SetWuwaEnabled(false)
		mods.WatchWuwaMods(ctx, nil)
	}
}

func (t *Tools) DismissWuwa(ctx context.Context, warning WuwaWarning) error {
	return t.fixInspection.DismissWuwa(ctx, warning)
}

func (t *Tools) WuwaInstallShown(ctx context.Context) error {
	return t.fixInspection.WuwaInstallShown(ctx)
}

func (t *Tools) InspectModForFix(ctx context.Context, modPath, importer string) (*FixInspectionResult, error) {
	return t.fixInspection.InspectModForFix(ctx, modPath, importer)
}

// DiagnoseModForFix inspects a mod for applicable local fixes without registering a fix warning.
func (t *Tools) DiagnoseModForFix(ctx context.Context, modPath, importer string) (*FixInspectionResult, error) {
	return t.fixInspection.DiagnoseModForFix(ctx, modPath, importer)
}

func (t *Tools) RefreshFixInspections(ctx context.Context) FixInspectionSnapshot {
	return t.fixInspection.RefreshFixInspections(ctx)
}

func (t *Tools) DismissFixInspection(modPath string) {
	t.fixInspection.DismissFixInspection(modPath)
}

func (t *Tools) QueueFixInspections(paths []string) {
	t.fixInspection.QueueFixInspections(paths)
}

func (t *Tools) shutdownFixInspections() error {
	return t.fixInspection.Shutdown()
}
