package ui

import (
	"cmp"
	"context"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/tools"
)

const wuwaActivityPrefix = "titlebar.activity.wuwa."

func (s *Shell) wuwaActivity() *titlebarActivity {
	snap := s.mods.fixInspections
	if snap.InstallWuwa && (!s.wuwaInstallShown || s.activity.wuwaInstall) {
		return &titlebarActivity{
			id:     "wuwa-install",
			icon:   lucide.Wrench,
			status: activityWarning,
			label:  T(wuwaActivityPrefix + "setup"),
			popover: &activityPopover{
				title:       "Wuwa Mod Fixer",
				description: T(wuwaActivityPrefix + "install"),
				autoOpen:    !s.wuwaInstallShown,
				opened: func() {
					s.wuwaInstallShown = true
					s.activity.wuwaInstall = true
					s.background(func(ctx context.Context) {
						if err := s.deps.Tools.WuwaInstallShown(ctx); err != nil {
							s.report(err, "wuwa-install-shown")
						}
					})
				},
				dismiss: &activityButton{
					label: T("titlebar.activity.modFix.dismiss"),
					run:   func() { s.activity.wuwaInstall = false },
				},
				action: &activityButton{
					label:    T(wuwaPrefix + "install.action"),
					icon:     lucide.Download,
					disabled: s.wuwaInstalling,
					run:      s.installWuwaFromNotification,
				},
			},
		}
	}
	count := len(snap.Wuwa)
	if count == 0 {
		return nil
	}
	id := "wuwa-fix:" + strconv.FormatUint(snap.WuwaNotice, 10)
	popover := &activityPopover{
		autoOpen: snap.WuwaNotice > s.wuwaNotice,
		opened:   func() { s.wuwaNotice = snap.WuwaNotice },
	}
	item := &titlebarActivity{
		id:      id,
		label:   T("titlebar.activity.modFix.label"),
		icon:    lucide.Wrench,
		status:  activityWarning,
		popover: popover,
	}
	if count == 1 {
		warning := snap.Wuwa[0]
		name := filepath.Base(warning.Mod.Path)
		item.detail = truncateName(name, 8)
		popover.title = T("page.mod.fix_needed_toast.title", "name", name, "tool", "Wuwa Mod Fixer")
		popover.description = wuwaCounts(warning)
		popover.action = &activityButton{
			label: T("page.mod.fix_needed_toast.action"), icon: lucide.Wrench, run: func() {
				delete(s.activity.open, id)
				s.openWuwaWarning(warning)
			},
		}
		popover.dismiss = &activityButton{
			label: T("titlebar.activity.modFix.dismiss"),
			run:   func() { s.dismissWuwaWarning(warning) },
		}
	} else {
		item.detail = T(wuwaActivityPrefix+"count", "count", count)
		popover.title = T(wuwaActivityPrefix+"title", "count", count)
		popover.action = &activityButton{label: T(wuwaActivityPrefix + "list"), icon: lucide.List, run: func() {
			delete(s.activity.open, id)
			s.activity.wuwaList = true
		}}
	}
	return item
}

func (s *Shell) installWuwaFromNotification() {
	if s.wuwaInstalling {
		return
	}
	s.wuwaInstalling = true
	s.background(func(ctx context.Context) {
		_, err := s.deps.Tools.WuwaFixerInstallOrUpdate(ctx)
		fairy.Go(func() {
			s.wuwaInstalling = false
			if err != nil {
				s.fixerFailed(err, "wuwa-fixer-install", "")
				return
			}
			s.activity.wuwaInstall = false
		})
	})
}

func wuwaCounts(w tools.WuwaWarning) string {
	return T(wuwaActivityPrefix+"files", "inis", w.Preview.INIs, "assets", w.Preview.Assets)
}

func (s *Shell) wuwaWarningDialog(cx *fairy.Cx) {
	if !s.activity.wuwaList {
		return
	}
	warnings := slices.Clone(s.mods.fixInspections.Wuwa)
	if len(warnings) == 0 {
		s.activity.wuwaList = false
		return
	}
	compare := s.nameCompare()
	slices.SortFunc(warnings, func(a, b tools.WuwaWarning) int {
		return cmp.Or(
			compare(filepath.Base(a.Mod.Path), filepath.Base(b.Mod.Path)),
			compare(a.Mod.Game, b.Mod.Game),
			compare(a.Mod.Relative, b.Mod.Relative),
		)
	})
	rows := fairy.Col().Gap(12)
	for _, warning := range warnings {
		name := filepath.Base(warning.Mod.Path)
		info := fairy.Col(
			fairy.Text(name).SemiBold().Wrap(),
			fairy.Text(warning.Mod.Game+" · "+warning.Mod.Relative).FontSize(12).Color(kit.T().MutedForeground).Wrap(),
			fairy.Text(wuwaCounts(warning)).FontSize(12).Color(kit.T().MutedForeground),
		).Gap(4).Grow(1).MinW(0)
		rows.Child(fairy.Row(
			info,
			kit.Button(
				T("titlebar.activity.modFix.dismiss"),
				func() { s.dismissWuwaWarning(warning) },
				kit.Ghost,
				kit.Small,
			),
			kit.Button(
				T("page.mod.fix_needed_toast.action"),
				func() { s.openWuwaWarning(warning) },
				kit.Ghost,
				kit.Small,
				kit.Icon(lucide.Wrench),
			),
		).Key(warning.Mod.Path).Align(fairy.Center).Gap(8))
	}
	closeList := func() { s.activity.wuwaList = false }
	kit.ShowDialog(cx, kit.DialogProps{
		Key:   "wuwa-warnings",
		Width: 640,
		Title: T(wuwaActivityPrefix+"title", "count", len(warnings)),
		Body: rows.MaxH(420).
			ScrollY(),
		OnClose: closeList,
		Actions: []*fairy.El{kit.Button(T("g.close"), closeList, kit.Ghost)},
	})
}

func (s *Shell) dismissWuwaWarning(warning tools.WuwaWarning) {
	s.background(func(ctx context.Context) {
		if err := s.deps.Tools.DismissWuwa(ctx, warning); err != nil {
			s.report(err, "wuwa-warning-dismiss")
			fairy.Go(func() { s.toasts.Show(kit.ToastError, T("shell.setting_save_failed"), "") })
		}
	})
}

func (s *Shell) openWuwaWarning(warning tools.WuwaWarning) {
	s.backgroundQuery(func(ctx context.Context) {
		path, err := s.deps.Mod.ResolveWuwaMod(ctx, warning.Mod)
		if err != nil {
			s.report(err, "wuwa-warning-resolve")
		}
		fairy.Go(func() {
			if ctx.Err() != nil {
				return
			}
			if err != nil || !slices.Contains(s.mods.fixInspections.Wuwa, warning) {
				s.toasts.Show(kit.ToastWarning, T(wuwaActivityPrefix+"unavailable"), "")
				return
			}
			s.activity.wuwaList = false
			s.openFixInspection(
				tools.FixInspectionRecord{
					ModPath:     path,
					DirectoryID: warning.Mod.DirectoryID,
					GameID:      warning.Mod.GameID,
					Result:      tools.FixInspectionResult{Importer: "WWMI"},
				},
			)
		})
	})
}
