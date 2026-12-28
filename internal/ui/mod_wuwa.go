package ui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/derivedmod"
	wuwafixer "nahida.live/desktop/internal/tools/wuwa_fixer"
)

const wuwaManual = wuwaPrefix + "manual."

type wuwaOutput struct {
	mode       wuwafixer.Mode
	result     wuwafixer.Result
	failure    string
	rows       []wuwaRow
	showLog    bool
	allSkipped bool
}

type wuwaRow struct {
	label string
	text  string
}

func (s *Shell) runWuwaFixer(w *wuwaFixer, mode wuwafixer.Mode) {
	if w.busy || s.fixRunning() || w.backupsBusy {
		return
	}
	req := wuwafixer.Request{Target: w.directoryRef(), Mode: mode, Options: w.options}
	if mode == wuwafixer.ApplyMode && w.fix.mode == wuwafixer.PreviewMode && w.fix.failure == "" {
		req.Previous = &w.fix.result
	}
	if mode == wuwafixer.ResolveMode {
		req.Previous = &w.fix.result
		req.Decisions = w.decisions
	}
	ctx, cancel := context.WithCancel(s.App.ctx)
	w.busy, w.cancel, w.progress = true, cancel, wuwafixer.Progress{}
	target := w.target
	go func() {
		defer cancel()
		err := s.waitReady(ctx)
		if err == nil && w.fromAlert {
			_, err = s.deps.Mod.ResolveWuwaMod(ctx, target)
		}
		var result wuwafixer.Result
		if err == nil {
			var last time.Time
			result, err = s.deps.Tools.WuwaFixerExecute(ctx, req, func(p wuwafixer.Progress) {
				if p.Current < p.Total && time.Since(last) < 70*time.Millisecond {
					return
				}
				last = time.Now()
				fairy.Go(func() {
					if w.busy && s.mods.fix.wuwa == w && ctx.Err() == nil {
						w.progress = p
					}
				})
			})
		}
		write := mode == wuwafixer.ApplyMode || mode == wuwafixer.ResolveMode
		output := wuwaOutput{mode: mode, result: result}
		if err != nil {
			switch {
			case infra.IsCancellationError(err):
				output.failure = "cancelled"
			case errors.Is(err, derivedmod.ErrMixedTree):
				output.failure = "linked"
			case errors.Is(err, wuwafixer.ErrUpdateRequired):
				output.failure = "minimum"
			case errors.Is(err, wuwafixer.ErrChanged), errors.Is(err, platform.ErrDirectoryIdentity):
				output.failure = "changed"
			case write:
				output.failure = "interrupted"
			default:
				output.failure = "failed"
			}
			if !infra.IsCancellationError(err) {
				_ = s.reportFixRun(err, "wuwa-"+string(mode), target.Path)
				output.result.Log += err.Error()
			}
		}
		output.rows = wuwaRows(result, target.Path)
		fairy.Go(func() {
			w.busy, w.cancel = false, nil
			if write && s.main != nil {
				s.main.refreshListing()
			}
			if s.mods.fix.wuwa != w {
				return
			}
			if mode == wuwafixer.VerifyMode {
				w.verify = output
				return
			}
			if write {
				w.verify = wuwaOutput{}
				if output.failure == "interrupted" || output.failure == "cancelled" {
					s.loadWuwaBackups(w)
				}
			}
			if mode == wuwafixer.ResolveMode {
				w.fix.rows = append(w.fix.rows, wuwaRow{label: "package", text: T(wuwaManual + "decisions")})
				skipped := true
				for _, slot := range w.fix.result.Fix.Summary.Slots {
					action := w.decisions[slot.ID]
					skipped = skipped && action == "skip"
					rel, _ := filepath.Rel(target.Path, slot.Path)
					w.fix.rows = append(w.fix.rows, wuwaRow{action, rel + " [" + slot.Section + "]"})
				}
				w.fix.allSkipped = skipped && err == nil
				w.decisions = nil
				w.fix.mode = mode
				w.fix.failure = output.failure
				w.fix.result.Log += output.result.Log
				return
			}
			w.fix = output
			if err == nil && mode == wuwafixer.ApplyMode && len(result.Fix.Summary.Slots) > 0 {
				w.decisions = make(map[string]string)
			}
		})
	}()
}

func wuwaRows(result wuwafixer.Result, root string) []wuwaRow {
	var rows []wuwaRow
	relative := func(path string) string {
		if rel, err := filepath.Rel(root, path); err == nil && rel != "." {
			return filepath.ToSlash(rel)
		}
		return filepath.Base(path)
	}
	diagnostics := func(path string, list []wuwafixer.Diagnostic) {
		for _, d := range list {
			name := path
			if d.Path != "" {
				name = relative(d.Path)
			}
			if d.Line > 0 {
				name += fmt.Sprintf(":%d", d.Line)
				if d.EndLine > d.Line {
					name += fmt.Sprintf("–%d", d.EndLine)
				}
			}
			if d.Section != "" {
				name += " [" + d.Section + "]"
			}
			rows = append(rows, wuwaRow{d.Severity, name + " · " + d.Code + " " + d.Message})
		}
	}
	if report := result.Verify; report != nil {
		for _, file := range report.Files {
			diagnostics(relative(file.Path), file.Diagnostics)
		}
	}
	if report := result.Fix; report != nil {
		if report.DryRun || (report.Summary.Failures != nil && *report.Summary.Failures > 0) {
			for _, slot := range report.Summary.Slots {
				rows = append(rows, wuwaRow{"slot_pending", relative(slot.Path) + " [" + slot.Section + "]"})
			}
		}
		for _, pkg := range report.Packages {
			name := relative(pkg.Root)
			if len(pkg.Fixers) > 0 {
				name += " · " + strings.Join(pkg.Fixers, ", ")
			}
			rows = append(rows, wuwaRow{"package", name})
			for _, path := range pkg.INIs {
				rows = append(rows, wuwaRow{"modified", relative(path)})
			}
			for _, asset := range pkg.Assets {
				rows = append(rows, wuwaRow{asset.Kind, relative(asset.Path)})
			}
			for _, path := range pkg.Skipped {
				rows = append(rows, wuwaRow{"skipped", relative(path)})
			}
			for _, path := range pkg.Failed {
				rows = append(rows, wuwaRow{"error", relative(path)})
			}
			diagnostics(relative(pkg.Root), pkg.Diagnostics)
		}
	}
	return rows
}

func (s *Shell) wuwaOptionsDialog(cx *fairy.Cx, w *wuwaFixer, close func()) {
	const p = wuwaManual
	t := kit.T()
	unknown := T("g.unknown")
	versions := fairy.Row(kit.Badge(T(wuwaPrefix+"options.tool_version", "version", derefOr(w.prepare.InstalledVersion, unknown)), kit.Secondary),
		fairy.Text(T(wuwaPrefix+"options.config_version", "version", derefOr(w.prepare.ConfigVersion, unknown))).
			FontSize(12).
			Color(t.MutedForeground),
	).
		Gap(8).
		Align(fairy.Center).
		Wrap()
	body := fairy.Col(versions, fairy.Text(w.target.Path).Selectable().Wrap().FontSize(12).Color(t.MutedForeground)).
		Gap(10)
	blocked := w.prepare.RequiresUpdate || w.prepare.RulesUnavailable
	tabs := []kit.Item{
		{Value: "fix", Label: T(wuwaPrefix + "tabs.fix"), Disabled: blocked},
		{Value: "verify", Label: T(p + "verify"), Disabled: w.prepare.RequiresUpdate},
		{Value: "rollback", Label: T(wuwaPrefix + "tabs.rollback")},
	}
	if w.decisions == nil {
		body.Child(kit.Tabs(w.tab, tabs, func(tab string) {
			w.tab = tab
			if tab == "rollback" {
				s.loadWuwaBackups(w)
			}
		}).Disabled(w.busy || w.backupsBusy))
	}
	width, height := cx.Size()
	panelHeight := max(float32(150), min(height-312, 355))
	closeButton := kit.Button(T("g.close"), close, kit.Ghost)
	actions := []*fairy.El{closeButton}
	switch {
	case w.busy && w.cancel != nil:
		status := fairy.Col(fairy.Text(T("page.mod.log-dialog.running")).FontSize(13)).Gap(10)
		if w.progress.Total > 0 {
			status.Child(kit.Progress(float64(w.progress.Current) / float64(w.progress.Total)))
			status.Child(fairy.Text(fmt.Sprintf("%d / %d", w.progress.Current, w.progress.Total)).FontSize(12))
		}
		body.Child(status.Pad(16))
		actions = []*fairy.El{kit.Button(T("g.cancel"), w.cancel, kit.Destructive)}
	case w.decisions != nil:
		slots := w.fix.result.Fix.Summary.Slots
		body.Child(fairy.Text(T(p + "resolve_hint")).FontSize(13).Color(t.Warning).Wrap())
		body.Child(fairy.VirtualListMeasured(len(slots), 100, nil, func(i int) *fairy.El {
			slot := slots[i]
			rel, _ := filepath.Rel(w.target.Path, slot.Path)
			lines := []string{rel + "  [" + slot.Section + "]"}
			for _, line := range slot.Lines {
				lines = append(lines, fmt.Sprintf("%d · %s → %s", line.Number, line.Current, line.Shifted))
			}
			return fairy.Col(
				fairy.Text(strings.Join(lines, "\n")).Font(monoFont).FontSize(12).Wrap(),
				kit.Select(
					"wuwa.slot."+slot.ID,
					w.decisions[slot.ID],
					wuwaSlotItems(false),
					func(value string) { w.decisions[slot.ID] = value },
					kit.Placeholder(T(p+"choose")),
				),
			).Gap(6).Pad(8)
		}).H(panelHeight).Key("wuwa.slots"))
		actions = []*fairy.El{
			kit.Button(T(p+"skip_all"), func() {
				for _, slot := range slots {
					w.decisions[slot.ID] = "skip"
				}
			}, kit.Ghost),
			kit.Button(
				T(p+"confirm"),
				func() { s.runWuwaFixer(w, wuwafixer.ResolveMode) },
				kit.Disabled(len(w.decisions) != len(slots)),
			),
		}
	case w.tab == "rollback":
		body.Child(s.wuwaRollback(w))
	case w.tab == "verify":
		body.Child(w.verify.panel(panelHeight, T(p+"verify_hint")))
		actions = append(actions, kit.Button(T(p+"verify_run"), func() { s.runWuwaFixer(w, wuwafixer.VerifyMode) }))
	default:
		opts := w.optionsPanel()
		result := w.fix.panel(panelHeight, T(p+"preview_hint"))
		if width >= 760 {
			body.Child(fairy.Row(opts.Grow(1).MinW(0), result.Grow(1).MinW(0)).Gap(16).Align(fairy.Start))
		} else {
			body.Child(opts)
			body.Child(result)
		}
		preview := func() { s.runWuwaFixer(w, wuwafixer.PreviewMode) }
		apply := func() { s.runWuwaFixer(w, wuwafixer.ApplyMode) }
		if w.fix.mode == wuwafixer.PreviewMode && w.fix.failure == "" {
			report := w.fix.result.Fix
			actions = []*fairy.El{
				kit.Button(T(p+"preview"), preview, kit.Ghost),
				kit.Button(
					T(p+"apply"),
					apply,
					kit.Disabled(!hasWuwaChanges(report) && len(report.Summary.Slots) == 0),
				),
				closeButton,
			}
		} else {
			actions = []*fairy.El{
				kit.Button(T(p+"preview"), preview),
				kit.Button(T(p+"direct"), apply, kit.Ghost),
				closeButton,
			}
		}
	}
	kit.ShowDialog(
		cx,
		kit.DialogProps{
			Title:           T(wuwaPrefix + "options.title"),
			Body:            body,
			BodyKey:         "mod.wuwa-options." + w.tab,
			Width:           920,
			Actions:         actions,
			OnClose:         close,
			HideCloseButton: w.busy || w.decisions != nil,
			Key:             "mod.wuwa-options",
		},
	)
}

func hasWuwaChanges(report *wuwafixer.FixReport) bool {
	for _, pkg := range report.Packages {
		if len(pkg.INIs)+len(pkg.Assets) > 0 {
			return true
		}
	}
	return false
}

func wuwaSlotItems(ask bool) []kit.Item {
	var items []kit.Item
	if ask {
		items = append(items, kit.Item{Value: "ask", Label: T(wuwaManual + "ask")})
	}
	for _, key := range []string{"shift", "keep", "skip"} {
		items = append(items, kit.Item{Value: key, Label: T(wuwaManual + key)})
	}
	return items
}

func (w *wuwaFixer) optionsPanel() *fairy.El {
	const p = wuwaManual
	const o = wuwaPrefix + "options."
	t := kit.T()
	opt := &w.options
	reset := func() { w.fix = wuwaOutput{} }
	hint := func(key string) *fairy.El { return fairy.Text(T(key)).FontSize(12).Color(t.MutedForeground).Wrap() }
	toggle := func(label string, checked bool, change func(bool)) *fairy.El {
		return fairy.Row(fairy.Text(label).FontSize(13).Medium().Wrap().Grow(1).MinW(0),
			kit.Switch(checked, func(v bool) { change(v); reset() }).Label(label)).Gap(12).Align(fairy.Center)
	}
	opts := fairy.Col(toggle(T(p+"dhash"), !opt.DisableDHash, func(v bool) { opt.DisableDHash = !v }), hint(p+"dhash_hint"),
		fairy.Text(T(p+"policy")).FontSize(13).Medium(),
		kit.Select("wuwa.policy", opt.SlotOverlap, wuwaSlotItems(true), func(v string) { opt.SlotOverlap = v; reset() }),
	).
		Gap(10)
	chevron := lucide.ChevronDown
	if w.extra {
		chevron = lucide.ChevronUp
	}
	opts.Child(
		kit.Button(T(p+"extra"), func() { w.extra = !w.extra }, kit.Ghost, kit.Small, kit.Icon(chevron)).
			Expanded(w.extra),
	)
	if !w.extra {
		return opts
	}
	texture := "default"
	if opt.DerivedHashes {
		texture = "derived_hashes"
	} else if opt.StableTexture {
		texture = "stable_texture"
	}
	opts.Child(
		kit.Select(
			"wuwa.texture",
			texture,
			[]kit.Item{
				{Value: "default", Label: T(p + "default")},
				{Value: "derived_hashes", Label: T(o + "derived_hashes.label")},
				{Value: "stable_texture", Label: T(o + "stable_texture.label")},
			},
			func(v string) {
				opt.DerivedHashes = v == "derived_hashes"
				opt.StableTexture = v == "stable_texture"
				reset()
			},
		),
	)
	if texture != "default" {
		opts.Child(hint(o + texture + ".description"))
	}
	opts.Child(toggle(T(o+"rendering_33.label"), opt.Rendering33, func(v bool) { opt.Rendering33 = v }))
	if opt.Rendering33 {
		opts.Child(hint(o + "rendering_33.warning").Color(t.Warning))
		opts.Child(hint(o + "rendering_33.description"))
	}
	opts.Child(toggle(T(o+"aemeath_mech.label"), opt.AemeathMech, func(v bool) { opt.AemeathMech = v }))
	if opt.AemeathMech {
		opts.Child(hint(o + "aemeath_mech.description").Color(t.Warning))
	}
	opts.Child(fairy.Text(T(o + "aero_fix.label")).FontSize(13).Medium().Wrap())
	opts.Child(
		kit.Select(
			"wuwa.aero",
			opt.AeroFix,
			[]kit.Item{
				{Value: "none", Label: T(o + "aero_fix.options.none")},
				{Value: "1", Label: T(o + "aero_fix.options.texcoord_override")},
				{Value: "2", Label: T(o + "aero_fix.options.texture_mirror_flip")},
			},
			func(v string) { opt.AeroFix = v; reset() },
		),
	)
	if opt.AeroFix != "none" {
		opts.Child(hint(o + "aero_fix.description"))
		opts.Child(hint(o + "aero_fix.warning").Color(t.Warning))
		opts.Child(hint(o + "aero_fix.tip"))
	}
	return opts
}

func (out *wuwaOutput) panel(height float32, empty string) *fairy.El {
	const p = wuwaManual
	t := kit.T()
	panel := fairy.Col().Gap(9).Pad(14).Radius(10).Fill(t.Muted.Alpha(0.5))
	if out.mode == "" {
		return panel.Child(fairy.Text(empty).FontSize(13).Wrap().Color(t.MutedForeground))
	}
	if out.failure != "" {
		panel.Child(fairy.Text(T(p + out.failure)).Color(t.Destructive).FontSize(13).Wrap())
	}
	if report := out.result.Fix; report != nil {
		summary := report.Summary
		title := "applied"
		if report.DryRun {
			title = "preview"
		}
		if out.failure == "" {
			panel.Child(fairy.Text(T(p + title)).Medium())
		}
		panel.Child(
			fairy.Text(T(p+"summary", "total", summary.Total, "success", summary.Success, "skipped", summary.Skipped, "failed", *summary.Failures)).
				FontSize(12).
				Wrap(),
		)
		if out.allSkipped {
			panel.Child(fairy.Text(T(p + "all_skipped")).FontSize(12).Wrap())
		} else if !report.DryRun && len(summary.Slots) > 0 && out.failure != "" {
			panel.Child(fairy.Text(T(p + "unresolved")).Color(t.Warning).FontSize(12).Wrap())
		}
		if report.DryRun && len(summary.Slots) > 0 {
			panel.Child(fairy.Text(T(p+"pending", "n", len(summary.Slots))).FontSize(12).Color(t.Warning).Wrap())
		}
		if summary.Total == 0 && out.failure == "" && !hasWuwaChanges(report) {
			panel.Child(fairy.Text(T(p + "no_ini")).FontSize(13).Wrap())
		} else if !hasWuwaChanges(report) && len(summary.Slots) == 0 && out.failure == "" {
			panel.Child(fairy.Text(T(p + "unchanged")).FontSize(13))
		}
	}
	if report := out.result.Verify; report != nil {
		if report.Total == 0 && out.failure == "" {
			panel.Child(fairy.Text(T(p + "no_ini")).FontSize(13).Wrap())
		}
		panel.Child(
			fairy.Text(T(p+"verified", "total", report.Total, "errors", report.Errors, "warnings", report.Warnings)).
				FontSize(13).
				Wrap(),
		)
	}
	if out.result.Log != "" {
		panel.Child(
			kit.Button(T(p+"log"), func() { out.showLog = !out.showLog }, kit.Ghost, kit.Small).Expanded(out.showLog),
		)
	}
	if out.showLog {
		panel.Child(
			fairy.Col(fairy.Text(out.result.Log).Font(monoFont).FontSize(11).Wrap().Selectable()).
				MaxH(height).
				ScrollY(),
		)
	} else if len(out.rows) > 0 {
		panel.Child(fairy.VirtualListMeasured(len(out.rows), 32, nil, func(i int) *fairy.El {
			row := out.rows[i]
			ink := t.Foreground
			switch row.label {
			case "package":
				return fairy.Text(row.text).Medium().FontSize(13).Wrap().PadXY(0, 7)
			case "error":
				ink = t.Destructive
			case "warning", "slot_pending":
				ink = t.Warning
			case "skipped", "info":
				ink = t.MutedForeground
			}
			return fairy.Text(T(p+row.label)+"  ·  "+row.text).Color(ink).FontSize(12).Wrap().Selectable().PadXY(0, 5)
		}).H(min(height, float32(len(out.rows))*40+25)).Key("wuwa.report"))
	}
	return panel
}
