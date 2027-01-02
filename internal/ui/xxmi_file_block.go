package ui

import (
	"errors"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/xxmi"
)

const blockPrefix = "page.setting.xxmi.builtin.fileBlock."

func fileBlockMessage(err error) (message, path string) {
	if missing, ok := errors.AsType[*xxmi.MissingWrittenFileError](err); ok && !platform.IsAntivirusBlockedFile(err) {
		return T(blockPrefix + "suspected"), missing.Path
	}
	return T(blockPrefix + "blocked"), xxmi.FileBlockPath(err)
}

func (s *Shell) openProtectionHistory() {
	if err := s.deps.Platform.OpenExternal("windowsdefender://fullhistory/"); err != nil {
		_ = infra.ReportError(s.deps.Log, err, "XXMI", infra.Diagnostic{Operation: "open-protection-history"})
		s.toast(nil, kit.ToastWarning, T(blockPrefix+"openFailed"), "")
	}
}

func (a *App) showFileBlock(err error, operation, action string, retry func()) bool {
	if !xxmi.IsFileBlock(err) || infra.IsCancellationError(err) {
		return false
	}
	_, failed := errors.AsType[*xxmi.RuntimeRestoreRollbackError](err)
	if failed || errors.Is(err, xxmi.ErrUpdateRollback) {
		return false
	}
	s := a.main
	if a.deps.ShowMain != nil {
		s = a.deps.ShowMain()
	}
	if s == nil || s.ctx.Err() != nil {
		return false
	}
	message, path := fileBlockMessage(err)
	_ = infra.ReportError(
		a.deps.Log,
		err,
		"XXMI",
		infra.Diagnostic{Operation: operation, Fields: map[string]any{"path": path}},
	)
	dialog := Confirmation{
		key: "xxmi.file-block", Title: T(blockPrefix + action), Description: message, Width: 460,
		ConfirmLabel: T("g.retry"),
		Body: func() *fairy.El {
			body := fairy.Col().Gap(10)
			if path != "" {
				body.Child(fairy.Text(path).Selectable().Wrap().FontSize(13))
			}
			return body.Child(
				kit.Button(T(blockPrefix+"history"), s.openProtectionHistory, kit.Ghost, kit.Small).
					AlignSelf(fairy.Start),
			)
		},
	}
	if _, sent := errors.AsType[*xxmi.LaunchDispatchedError](err); sent {
		dialog.Title = T(blockPrefix + "sent")
		dialog.Description = message + " " + T(blockPrefix+"alreadyStarted")
		retry = nil
	}
	if retry == nil {
		dialog.DismissOnly = true
		dialog.CancelLabel = T("g.close")
	} else {
		if service := a.deps.XXMI; service != nil {
			if folder := service.DefenderExclusionFolder(err); folder != "" {
				dialog.Description += "\n\n" + T(blockPrefix+"exclusionPrompt", "folder", folder)
				dialog.ConfirmLabel = T(blockPrefix + "excludeAndRetry")
				dialog.Failed = T(blockPrefix + "exclusionFailed")
				dialog.Run = func() error {
					if readyErr := a.waitReady(s.ctx); readyErr != nil {
						return readyErr
					}
					if windowErr := s.ctx.Err(); windowErr != nil {
						return windowErr
					}
					return infra.ReportError(
						a.deps.Log,
						service.AddDefenderFolderExclusion(a.ctx, folder, err),
						"XXMI",
						infra.Diagnostic{
							Operation: "add-defender-folder-exclusion",
							Fields:    map[string]any{"folder": folder},
						},
					)
				}
			}
		}
		dialog.OnResult = func(confirmed bool) {
			if confirmed && s.ctx.Err() == nil && a.main == s && a.ctx.Err() == nil {
				retry()
			}
		}
	}
	s.confirms.enqueue(dialog)
	return true
}
