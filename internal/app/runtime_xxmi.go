package app

import (
	"context"
	"errors"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/xxmi"
)

func (rt *runtime) bindXXMI() {
	rt.xxmi.UseImportersChanged(func(ctx context.Context) {
		if err := errors.Join(rt.mod.SyncImporterModFolders(ctx), rt.mod.InvalidateImporterGames(ctx)); err != nil {
			_ = infra.ReportError(rt.log, err, "XXMI.importersChanged", infra.Diagnostic{
				Severity:  infra.DiagnosticWarn,
				Operation: "mod.sync-importer-mod-folders",
				Stage:     "importer-selection",
			})
		}
		rt.mod.RefreshCompressionImporters(ctx)
		rt.mod.InvalidateLibraries()
		if err := rt.tools.StartToggleViewerWatcher(ctx); err != nil {
			_ = infra.ReportError(rt.log, err, "XXMI.importersChanged", infra.Diagnostic{
				Severity:  infra.DiagnosticError,
				Operation: "toggle-viewer.watcher",
				Stage:     "importer-selection",
			})
		}
	})
	rt.xxmi.UseDLLChanged(func(ctx context.Context, importer string) {
		if err := rt.modRuntime.Refresh(ctx, importer); err != nil {
			_ = infra.ReportError(rt.log, err, "XXMI.dllChanged", infra.Diagnostic{
				Severity:  infra.DiagnosticWarn,
				Operation: "mod-runtime-refresh",
				Stage:     "dll-selection",
				Fields:    map[string]any{"importer": importer},
			})
		}
	})
	rt.xxmi.UseModRuntimeUpdate(rt.modRuntime.Refresh)
	rt.xxmi.UseRunningChanged(rt.gameLink.Wake)
	watchers := importerWatchers{
		suspendTools: rt.tools.SuspendImporterWatchers,
		suspendMods:  rt.mod.SuspendImporterWatchers,
	}
	rt.xxmi.UseImporterMaintenance(watchers.suspend)
}

type importerWatchers struct {
	suspendTools, suspendMods func(context.Context) (func([]xxmi.ImportedImporter) error, error)
}

func (w importerWatchers) suspend(ctx context.Context) (func([]xxmi.ImportedImporter) error, error) {
	resumeTools, err := w.suspendTools(ctx)
	if err != nil {
		return nil, err
	}
	resumeMods, err := w.suspendMods(ctx)
	if err != nil {
		return nil, errors.Join(err, resumeTools(nil))
	}
	return func(moved []xxmi.ImportedImporter) error {
		return errors.Join(resumeMods(moved), resumeTools(moved))
	}, nil
}
