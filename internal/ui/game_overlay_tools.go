package ui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/agent"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/tools"
)

const gameOverlayTabTools = "tools"

type overlayDiagnostics struct {
	loaded  bool
	loading bool
	failed  bool
	seq     int
	reply   gamelink.DiagnosticsReply
}

func (o *GameOverlay) supportsNativeReload() bool {
	return o.hasCapability(gamelink.CapabilityReload)
}

func (o *GameOverlay) diagnosticCount() int {
	if !o.diag.loaded || o.diag.loading || o.diag.failed {
		return 0
	}
	return len(o.diag.reply.Diagnostics)
}

func (o *GameOverlay) loadDiagnostics() {
	if !o.supportsNativeReload() {
		return
	}
	d := &o.diag
	d.seq++
	seq := d.seq
	d.loading = true
	request := o.opts.Request

	o.runAfter(nil, func(ctx context.Context) {
		reqCtx, cancel := context.WithTimeout(ctx, gameOverlayRequestDuration)
		reply, err := request(reqCtx, gamelink.GetDiagnostics{})
		cancel()
		o.post(func() {
			if seq != d.seq {
				return
			}
			d.loading = false
			diag, ok := reply.(gamelink.DiagnosticsReply)
			if err == nil && !ok {
				err = fmt.Errorf("unexpected reply %T to GetDiagnostics", reply)
			}
			d.failed = err != nil
			if err != nil {
				o.report(err, "read-diagnostics", nil)
				return
			}
			d.loaded, d.reply = true, diag
		})
	})
}

func (o *GameOverlay) loadBisectState() {
	if o.app.deps.Tools == nil {
		return
	}
	o.background(func(context.Context) {
		snapshot := o.app.deps.Tools.BisectGetState()
		o.post(func() { o.app.setBisect(snapshot) })
	})
}

// BisectChanged updates the shared bisect snapshot and refreshes the overlay HUD banner.
func (o *GameOverlay) BisectChanged(snapshot tools.BisectSnapshot) {
	o.app.setBisect(&snapshot)
	if o.opts.RequestFrame != nil {
		o.opts.RequestFrame()
	}
}

func (o *GameOverlay) activeBisectBanner() string {
	if o.app == nil {
		return ""
	}
	snapshot := o.app.modOperations.bisect
	if snapshot == nil || !snapshot.Active || snapshot.Status != "round" {
		return ""
	}
	if !o.gameKnown || o.game == nil || snapshot.GameID != o.game.ID {
		return ""
	}
	return T("gameOverlay.tools.bisectHudBanner", "round", snapshot.Round, "remaining", len(snapshot.Candidates))
}

func (o *GameOverlay) runOverlayBisect(
	operation string,
	action func(context.Context) (tools.BisectSnapshot, error),
) {
	if o.app.modOperations.bisectBusy || o.app.deps.Tools == nil || !o.gameKnown || o.game == nil {
		return
	}
	gameID := o.game.ID
	if snapshot := o.app.modOperations.bisect; bisectHasSession(snapshot) && snapshot.GameID != gameID {
		return
	}
	o.app.modOperations.bisectBusy = true
	o.workers.Go(func() {
		ctx := o.ctx
		err := ctx.Err()
		if err == nil && o.app.deps.Ready != nil {
			err = o.app.deps.Ready(ctx)
		}
		var snapshot tools.BisectSnapshot
		if err == nil {
			snapshot, err = action(ctx)
		}
		var current *tools.BisectSnapshot
		if err != nil {
			current = o.app.deps.Tools.BisectGetState()
		}
		fairy.Go(func() {
			o.app.modOperations.bisectBusy = false
			if err != nil {
				o.app.setBisect(current)
				if ctx.Err() != nil {
					return
				}
				if errors.Is(err, tools.ErrBisectStateChanged) {
					o.toasts.Show(kit.ToastWarning, T("page.tools.mod_bisect.state_changed"), "")
					return
				}
				o.report(err, operation, nil)
				msg := err.Error()
				if errors.Is(err, tools.ErrBisectOutOfSync) || current != nil && current.OutOfSync {
					msg = T("page.tools.mod_bisect.out_of_sync")
				}
				o.toasts.Show(kit.ToastError, msg, "")
				return
			}
			o.app.setBisect(&snapshot)
			if ctx.Err() == nil && o.gameKnown && o.game != nil && o.game.ID == gameID {
				o.triggerReloadAfterBisect()
			}
		})
	})
}

func (o *GameOverlay) cancelOverlayBisect(version uint64) {
	o.runOverlayBisect("bisect-cancel", func(ctx context.Context) (tools.BisectSnapshot, error) {
		return o.app.deps.Tools.BisectCancelVersion(ctx, version)
	})
}

func (o *GameOverlay) triggerReloadAfterBisect() {
	if o.supportsNativeReload() && o.opts.RequestReloadNow != nil {
		o.opts.RequestReloadNow()
		return
	}
	o.reloadPending = true
}

func (o *GameOverlay) fixDiagnosticWithAgent(single *gamelink.Diagnostic) {
	var prompt strings.Builder
	scope := agent.AgentScope{Type: "global"}

	if single != nil {
		scope = o.agentScopeForIni(single.IniPath)
		fmt.Fprintf(&prompt, "Please fix this 3DMigoto INI diagnostic reported during config load:\n")
		if single.IniPath != "" {
			if single.Line > 0 {
				fmt.Fprintf(&prompt, "- File: %s:%d\n", single.IniPath, single.Line)
			} else {
				fmt.Fprintf(&prompt, "- File: %s\n", single.IniPath)
			}
		}
		if single.Section != "" {
			fmt.Fprintf(&prompt, "- Section: [%s]\n", single.Section)
		}
		fmt.Fprintf(&prompt, "- Message: %s\n", single.Message)
	} else {
		diags := o.diag.reply.Diagnostics
		if len(diags) == 0 {
			return
		}
		fmt.Fprintf(&prompt, "Please inspect and fix these 3DMigoto INI diagnostics reported during config load:\n")
		for i, d := range diags {
			if i >= 20 {
				fmt.Fprintf(&prompt, "...and %d more diagnostics.\n", len(diags)-i)
				break
			}
			loc := d.IniPath
			if d.Line > 0 && loc != "" {
				loc = fmt.Sprintf("%s:%d", loc, d.Line)
			}
			if loc != "" {
				fmt.Fprintf(&prompt, "- [%s] %s\n", loc, d.Message)
			} else {
				fmt.Fprintf(&prompt, "- %s\n", d.Message)
			}
		}
	}

	if o.opts.ClosePanel != nil {
		o.opts.ClosePanel()
	}
	if o.opts.OpenAgent != nil {
		o.opts.OpenAgent(scope, prompt.String())
	}
	if o.opts.OpenApp != nil {
		o.opts.OpenApp()
	}
}

func (o *GameOverlay) agentScopeForIni(relIni string) agent.AgentScope {
	if o.game == nil || o.game.ModFolderPath == "" || relIni == "" {
		return agent.AgentScope{Type: "global"}
	}
	importerFolder, modRoot := o.link.Info.ImporterFolder, o.game.ModFolderPath
	logicalRoot, _ := gamelink.ImporterRelativePath(importerFolder, modRoot)
	absIni := gamelink.ModPath(importerFolder, modRoot, logicalRoot, relIni)
	if absIni == "" {
		return agent.AgentScope{Type: "global"}
	}
	dir := filepath.Dir(absIni)
	if platform.SamePathFold(dir, o.game.ModFolderPath) {
		return agent.AgentScope{Type: "global"}
	}
	return agent.AgentScope{Type: "mod", ModPath: dir, ModName: filepath.Base(dir)}
}

func (o *GameOverlay) toolsView() *fairy.El {
	t := kit.T()
	content := fairy.Col(
		o.overlayBisectSection(),
		o.overlayDiagnosticsSection(),
	).Gap(16).Pad(14).ScrollY().Grow(1).MinH(0)
	return content.Color(t.Foreground)
}

func (o *GameOverlay) overlayBisectSection() *fairy.El {
	t := kit.T()
	const prefix = "page.tools.mod_bisect."
	snapshot := o.app.modOperations.bisect
	hasSession := bisectHasSession(snapshot)
	busy := o.app.modOperations.bisectBusy
	status := tools.BisectStatus("idle")
	if snapshot != nil && snapshot.Status != "" {
		status = snapshot.Status
	}

	section := fairy.Col(
		fairy.Row(
			fairy.Col(
				fairy.Text(T(prefix+"title")).FontSize(14).LineHeight(20).SemiBold(),
				fairy.Text(T("gameOverlay.tools.bisectDescription")).FontSize(12).LineHeight(16).
					Color(t.MutedForeground),
			).Gap(2).Grow(1).MinW(0),
			kit.Badge(T(prefix+"status."+string(status)), kit.Outline),
		).Gap(8).Align(fairy.Center),
	).Gap(10).Pad(12).Radius(8).Fill(t.Muted.Alpha(0.35))

	if !o.gameKnown || o.game == nil {
		return section
	}
	if deref(o.game.Importer) == nteImporter {
		section.Child(fairy.Text(T(prefix + "nte_tooltip")).FontSize(12).Color(t.MutedForeground).Wrap())
		return section
	}

	if hasSession && snapshot.GameID != o.game.ID {
		section.Child(fairy.Text(T("gameOverlay.tools.bisectOtherGame", "game", snapshot.Game)).
			FontSize(12).Color(t.MutedForeground).Wrap())
		return section
	}
	if !hasSession {
		gameID := o.game.ID
		section.Child(fairy.Row(
			kit.Button(T(prefix+"start"), func() {
				o.runOverlayBisect("bisect-start", func(ctx context.Context) (tools.BisectSnapshot, error) {
					return o.app.deps.Tools.BisectStart(ctx, gameID, nil)
				})
			}, kit.Default, kit.Small, kit.Disabled(busy || status == "reverting")),
		).Gap(8))
		return section
	}

	version := snapshot.Version
	switch status {
	case "round":
		section.Child(
			fairy.Text(T(prefix+"round_title", "round", snapshot.Round, "batchSize", snapshot.BatchSize,
				"remaining", len(snapshot.Candidates))).FontSize(13).Medium(),
			fairy.Text(T(prefix+"disabled_count", "count", len(snapshot.CurrentBatch))).FontSize(12).
				Color(t.MutedForeground),
		)
		if snapshot.OutOfSync {
			section.Child(fairy.Text(T(prefix + "out_of_sync")).FontSize(12).Color(t.Destructive).Wrap())
		}
		disabled := busy || snapshot.OutOfSync
		section.Child(fairy.Row(
			kit.Button(T(prefix+"problem_fixed"), func() {
				o.runOverlayBisect("bisect-respond", func(ctx context.Context) (tools.BisectSnapshot, error) {
					return o.app.deps.Tools.BisectRespond(ctx, version, true)
				})
			}, kit.Default, kit.Small, kit.Disabled(disabled)),
			kit.Button(T(prefix+"still_broken"), func() {
				o.runOverlayBisect("bisect-respond", func(ctx context.Context) (tools.BisectSnapshot, error) {
					return o.app.deps.Tools.BisectRespond(ctx, version, false)
				})
			}, kit.Destructive, kit.Small, kit.Disabled(disabled)),
			kit.Button(T(prefix+"undo"), func() {
				o.runOverlayBisect("bisect-undo", func(ctx context.Context) (tools.BisectSnapshot, error) {
					return o.app.deps.Tools.BisectUndoLastRound(ctx, version)
				})
			}, kit.Ghost, kit.Small, kit.Disabled(disabled || snapshot.UndoStackDepth == 0)),
			kit.Button(T(prefix+"cancel"), func() {
				if snapshot.Round > 1 {
					o.confirms.enqueue(Confirmation{
						Title:        T(prefix + "cancel_confirm_title"),
						Description:  T(prefix+"cancel_confirm_description", "round", snapshot.Round),
						ConfirmLabel: T(prefix + "cancel_confirm_action"),
						CancelLabel:  T(prefix + "continue_bisect"),
						Danger:       true,
						OnResult: func(confirmed bool) {
							if confirmed {
								o.cancelOverlayBisect(version)
							}
						},
					})
					return
				}
				o.cancelOverlayBisect(version)
			}, kit.Ghost, kit.Small, kit.Disabled(busy)),
		).Gap(8).Wrap())
	case "done":
		if snapshot.FinalBadPath != nil {
			bad := *snapshot.FinalBadPath
			base := filepath.Base(bad)
			style := "DISABLED "
			if o.app.stringSetting(setting.KeyModDisabledPrefixStyle) == "underscore" {
				style = "DISABLED_"
			}
			section.Child(
				fairy.Text(T(prefix+"done_title")).FontSize(13).Medium().Color(t.Success),
				fairy.Text(T(prefix+"done_description", "path", bisectRelative(snapshot.ModRootPath, bad))).
					FontSize(12).Color(t.MutedForeground).Wrap(),
				fairy.Text(T(prefix+"keep_disabled_hint", "from", base, "to", style+base)).
					FontSize(11).Color(t.MutedForeground).Wrap(),
				fairy.Row(
					kit.Button(T(prefix+"keep_disabled"), func() {
						o.runOverlayBisect("bisect-finalize", func(ctx context.Context) (tools.BisectSnapshot, error) {
							return o.app.deps.Tools.BisectFinalize(ctx, version, []string{bad})
						})
					}, kit.Default, kit.Small, kit.Disabled(busy)),
					kit.Button(T(prefix+"re_enable_all"), func() {
						o.runOverlayBisect("bisect-finalize", func(ctx context.Context) (tools.BisectSnapshot, error) {
							return o.app.deps.Tools.BisectFinalize(ctx, version, nil)
						})
					}, kit.Ghost, kit.Small, kit.Disabled(busy)),
				).Gap(8).Wrap(),
			)
		} else {
			section.Child(
				fairy.Text(T(prefix+"bisect_inconclusive")).FontSize(12).Color(t.MutedForeground).Wrap(),
				kit.Button(T(prefix+"cancel"), func() { o.cancelOverlayBisect(version) },
					kit.Ghost, kit.Small, kit.Disabled(busy)).AlignSelf(fairy.Start),
			)
		}
	default:
		section.Child(fairy.Text(T(prefix + "status." + string(status))).FontSize(12).Color(t.MutedForeground))
	}
	return section
}

func (o *GameOverlay) overlayDiagnosticsSection() *fairy.El {
	t := kit.T()
	d := &o.diag
	header := fairy.Row(
		fairy.Col(
			fairy.Text(T("gameOverlay.tools.diagnosticsTitle")).FontSize(14).LineHeight(20).SemiBold(),
			o.diagnosticsSummaryEl(),
		).Gap(2).Grow(1).MinW(0),
	).Gap(8).Align(fairy.Center)

	if o.supportsNativeReload() {
		if o.diagnosticCount() > 0 && o.app.agentAvailable {
			header.Child(kit.Button(T("gameOverlay.tools.fixAllWithAgent"), func() {
				o.fixDiagnosticWithAgent(nil)
			}, kit.Ghost, kit.Small, kit.Icon(lucide.Sparkles)))
		}
		if o.opts.RequestReloadNow != nil {
			header.Child(kit.Button(T("gameOverlay.reload.now"), o.opts.RequestReloadNow,
				kit.Ghost, kit.Small, kit.Icon(lucide.RefreshCw)))
		}
		refreshLabel := T("gameOverlay.active.refresh")
		header.Child(kit.IconButton(lucide.RefreshCw, o.loadDiagnostics, kit.Ghost, kit.Small,
			kit.Tooltip(refreshLabel), kit.Disabled(d.loading)).Label(refreshLabel))
	}

	section := fairy.Col(header).Gap(10).Pad(12).Radius(8).Fill(t.Muted.Alpha(0.35))
	if !o.supportsNativeReload() {
		section.Child(fairy.Text(T("gameOverlay.tools.diagnosticsUnsupported")).
			FontSize(12).Color(t.MutedForeground).Wrap())
		return section
	}
	if d.loading {
		section.Child(fairy.Box(kit.Spinner(18)).Pad(12).Center())
		return section
	}
	if d.failed {
		section.Child(fairy.Text(T("gameOverlay.tools.diagnosticsReadFailed")).
			FontSize(12).Color(t.Destructive).Wrap())
		return section
	}
	if !d.loaded {
		return section
	}
	if len(d.reply.Diagnostics) == 0 {
		section.Child(fairy.Row(
			fairy.Icon(lucide.CircleCheck).Size(15, 15).Color(t.Primary).Shrink(0),
			fairy.Text(T("gameOverlay.tools.diagnosticsClean")).FontSize(12).Color(t.MutedForeground),
		).Gap(6).Align(fairy.Center))
		return section
	}

	for i := range d.reply.Diagnostics {
		diag := d.reply.Diagnostics[i]
		levelLabel := T("gameOverlay.tools.levelWarning")
		levelVariant := kit.Outline
		if diag.Level >= gamelink.DiagnosticError {
			levelLabel = T("gameOverlay.tools.levelError")
			levelVariant = kit.Destructive
		}
		loc := diag.IniPath
		if loc != "" && diag.Line > 0 {
			loc = fmt.Sprintf("%s:%d", loc, diag.Line)
		}
		top := fairy.Row(kit.Badge(levelLabel, levelVariant)).Gap(6).Align(fairy.Center)
		if loc != "" {
			top.Child(fairy.Text(loc).Font(monoFont).FontSize(11).Color(t.MutedForeground).Ellipsis().Grow(1).MinW(0))
		} else {
			top.Child(fairy.Box().Grow(1))
		}
		if o.app.agentAvailable {
			item := diag
			top.Child(kit.Button(T("gameOverlay.tools.fixWithAgent"), func() {
				o.fixDiagnosticWithAgent(&item)
			}, kit.Ghost, kit.Small, kit.Icon(lucide.Sparkles)))
		}
		card := fairy.Col(
			top,
			fairy.Text(diag.Message).Font(monoFont).FontSize(12).LineHeight(17).Wrap(),
		).Gap(4).Pad(8).Radius(6).Fill(t.Popover.Alpha(0.7))
		section.Child(card)
	}
	return section
}

func (o *GameOverlay) diagnosticsSummaryEl() *fairy.El {
	t := kit.T()
	if !o.diag.loaded || o.diag.loading || o.diag.failed {
		return fairy.Text(T("gameOverlay.tools.diagnosticsDescription")).
			FontSize(12).LineHeight(16).Color(t.MutedForeground)
	}
	return fairy.Text(T("gameOverlay.tools.diagnosticsSummary",
		"inis", o.diag.reply.LoadedInis,
		"ms", o.diag.reply.LoadDurationMs,
		"count", len(o.diag.reply.Diagnostics),
	)).FontSize(12).LineHeight(16).Color(t.MutedForeground)
}
