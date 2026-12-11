package ui

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools"
	"nahida.live/desktop/internal/tools/computeanim"
)

const computeAnimPrefix = "page.tools.compute_anim."

var computeAnimErrorPattern = regexp.MustCompile(`COMPUTE_ANIM_([A-Z_]+)(?::([^\n]*))?`)

// computeAnimTool is the animation interpolation dialog for one mod folder;
// moving to the folder it created or restored makes a new one.
type computeAnimTool struct {
	shell   *Shell
	modPath string
	modName string

	analysis   *tools.ComputeAnimAnalysis
	loadErr    error
	cancelLoad context.CancelFunc
	progress   *tools.ComputeAnimProgress
	run        *computeAnimRun
	// ask names the question shown over the dialog: "restore", "reconvert"
	// or "".
	ask    string
	closed bool
	// created marks the dialog a conversion moved to its new mod.
	created    bool
	showTracks bool
	showKept   bool
}

type computeAnimRun struct {
	toolRun
	progress *tools.ComputeAnimProgress
}

func (ft *computeAnimTool) busy() string {
	if ft.run != nil {
		return ft.run.action
	}
	return ""
}

var computeAnimNoticeCodes = []string{
	computeanim.ErrorNoAnimation, computeanim.ErrorUnsupportedGame, computeanim.ErrorUnbound,
	computeanim.ErrorGeneratedMod, computeanim.ErrorSourceCompressed, computeanim.ErrorUnsupportedINI,
}

func (s *Shell) supportsComputeAnim() bool {
	game := s.gameConfig()
	return game != nil && s.deps.Tools != nil &&
		slices.ContainsFunc(s.deps.Tools.ComputeAnimImporters(), func(name string) bool {
			return strings.EqualFold(name, deref(game.Importer))
		})
}

// openComputeAnimDialog shows the animation interpolation dialog for the mod at modPath.
func (s *Shell) openComputeAnimDialog(modPath, modName string) {
	if s.tools.computeAnimDialog != nil || s.toolOperations.computeAnim != nil || s.deps.Tools == nil {
		return
	}
	s.tools.computeAnimDialog = newComputeAnimTool(s, modPath, modName)
}

func newComputeAnimTool(s *Shell, modPath, modName string) *computeAnimTool {
	ft := &computeAnimTool{shell: s, modPath: modPath, modName: modName}
	ft.load()
	return ft
}

func (ft *computeAnimTool) requestClose() {
	if ft.busy() != "" {
		return
	}
	ft.dispose()
	if ft.shell.tools.computeAnimDialog == ft {
		ft.shell.tools.computeAnimDialog = nil
	}
}

// dispose stops the analysis and drops the plan the service kept for it.
func (ft *computeAnimTool) dispose() {
	ft.closed = true
	if ft.cancelLoad != nil {
		ft.cancelLoad()
	}
	ft.shell.deps.Tools.ComputeAnimForget(ft.modPath)
}

func (ft *computeAnimTool) load() {
	path := ft.modPath
	s := ft.shell
	ctx, cancel := context.WithCancel(s.ctx)
	ft.cancelLoad = cancel
	runAfter(ctx, s.deps.Ready, func(ctx context.Context) {
		defer cancel()
		result, err := s.deps.Tools.ComputeAnimAnalyze(ctx, path)
		fairy.Go(func() {
			if ft.closed {
				return
			}
			ft.progress = nil
			if err != nil {
				ft.loadErr = ft.report(err, "analyze")
				return
			}
			ft.analysis, ft.loadErr = &result, nil
			ft.showTracks = slices.ContainsFunc(result.Tracks, func(track tools.ComputeAnimTrack) bool {
				return len(track.Warnings) > 0
			})
			ft.showKept = !result.CanApply
		})
	})
}

func (ft *computeAnimTool) retry() {
	if ft.busy() != "" {
		return
	}
	ft.analysis, ft.loadErr, ft.progress = nil, nil, nil
	ft.load()
}

// enableSource enables the disabled mod whose compressed files the analysis
// could not read, which restores them, and analyzes it again.
func (ft *computeAnimTool) enableSource() {
	path, a := ft.modPath, ft.shell.App
	ft.start("enable", func(ctx context.Context, _ func(string)) (tools.ComputeAnimResult, error) {
		enabled, err := a.deps.Mod.Toggle(ctx, path)
		return tools.ComputeAnimResult{ModPath: enabled, ModName: filepath.Base(enabled)}, err
	})
}

func (ft *computeAnimTool) canEnableSource(code string) bool {
	return code == computeanim.ErrorSourceCompressed && modname.IsDisabled(filepath.Base(ft.modPath))
}

func (ft *computeAnimTool) loadErrorCode() string {
	if ft.loadErr == nil {
		return ""
	}
	match := computeAnimErrorPattern.FindStringSubmatch(ft.loadErr.Error())
	if match == nil {
		return ""
	}
	return "COMPUTE_ANIM_" + match[1]
}

// moveTo follows the dialog to the mod a conversion created or a restore enabled.
func (ft *computeAnimTool) moveTo(modPath, modName string) *computeAnimTool {
	s := ft.shell
	ft.dispose()
	next := newComputeAnimTool(s, modPath, modName)
	s.tools.computeAnimDialog = next
	return next
}

func (ft *computeAnimTool) report(err error, action string) error {
	return reportComputeAnim(ft.shell.App, err, action, ft.modPath)
}

func reportComputeAnim(a *App, err error, action, path string) error {
	if infra.IsCancellationError(err) {
		return err
	}
	// The service leaves a bare contract error unlogged as an expected answer.
	if _, ok := err.(infra.ContractError); ok { //nolint:errorlint // only an unwrapped contract error goes unlogged
		return err
	}
	return infra.ReportError(a.deps.Log, err, "ComputeAnim."+action, infra.Diagnostic{
		Operation: "compute-anim-" + action, Fields: map[string]any{"modPath": path},
	})
}

func (ft *computeAnimTool) apply() {
	if ft.analysis == nil || !ft.analysis.CanApply {
		return
	}
	input := tools.ComputeAnimApplyInput{ModPath: ft.modPath, Digest: ft.analysis.Digest}
	service := ft.shell.deps.Tools
	ft.start("apply", func(ctx context.Context, _ func(string)) (tools.ComputeAnimResult, error) {
		return service.ComputeAnimApply(ctx, input)
	})
}

func (ft *computeAnimTool) restore(reconvert bool) {
	ft.ask = ""
	service, path := ft.shell.deps.Tools, ft.modPath
	action := "restore"
	if reconvert {
		action = "reconvert"
	}
	ft.start(action, func(ctx context.Context, afterRestore func(string)) (tools.ComputeAnimResult, error) {
		restored, err := service.ComputeAnimRestore(ctx, path)
		if err != nil || !reconvert {
			return restored, err
		}
		afterRestore(restored.ModPath)
		analysis, err := service.ComputeAnimAnalyze(ctx, restored.ModPath)
		if err != nil {
			return restored, err
		}
		result, err := service.ComputeAnimApply(ctx, tools.ComputeAnimApplyInput{
			ModPath: restored.ModPath, Digest: analysis.Digest,
		})
		if err != nil {
			return restored, err
		}
		return result, nil
	})
}

func (ft *computeAnimTool) start(
	action string, work func(context.Context, func(string)) (tools.ComputeAnimResult, error),
) {
	a := ft.shell.App
	if a.toolOperations.computeAnim != nil {
		return
	}
	path := ft.modPath
	ctx, cancel := context.WithCancel(a.ctx)
	run := &computeAnimRun{toolRun: toolRun{path: path, name: ft.modName, action: action}}
	if action == "apply" {
		run.cancel = cancel
	}
	ft.run, a.toolOperations.computeAnim = run, run
	go func() {
		defer cancel()
		var result tools.ComputeAnimResult
		err := a.waitReady(ctx)
		if err == nil {
			result, err = work(ctx, func(path string) {
				fairy.Go(func() { run.path, run.cancel = path, cancel })
			})
		}
		if err != nil {
			err = reportComputeAnim(a, err, action, path)
		}
		fairy.Go(func() { a.finishComputeAnim(run, result, err) })
	}()
}

func (a *App) finishComputeAnim(run *computeAnimRun, result tools.ComputeAnimResult, err error) {
	a.toolOperations.computeAnim = nil
	var ft *computeAnimTool
	if main := a.main; main != nil {
		main.refreshListing()
		if dialog := main.tools.computeAnimDialog; dialog != nil && dialog.run == run {
			ft = dialog
			ft.run = nil
		}
	}
	converted := (run.action == "apply" || run.action == "reconvert") && err == nil
	switch {
	case infra.IsCancellationError(err):
		a.toast(nil, kit.ToastInfo, T(computeAnimPrefix+"cancelled"), "")
	case result.CleanupPendingPath != "":
		a.toast(nil, kit.ToastWarning, T(computeAnimPrefix+"cleanup_pending"), result.CleanupPendingPath)
	case err != nil:
		if run.action == "enable" && a.main != nil {
			a.main.showModToggleError(err)
		} else {
			a.toast(nil, kit.ToastError, computeAnimErrorMessage(err), "")
		}
	case run.action == "restore":
		message := T(computeAnimPrefix + "restored")
		if !result.SourceEnabled {
			message = T(computeAnimPrefix + "restored_disabled")
		}
		a.toast(nil, kit.ToastSuccess, message, result.ModPath)
	case converted && ft == nil:
		a.toast(nil, kit.ToastSuccess, T(computeAnimPrefix+"created"), result.ModPath)
	}
	if ft == nil {
		return
	}
	if result.ModPath != "" {
		next := ft.moveTo(result.ModPath, result.ModName)
		next.created = converted
	} else if err != nil && strings.Contains(err.Error(), computeanim.ErrorSourceChanged) {
		ft.retry()
	}
}

func (a *App) onComputeAnimProgress(data []any) {
	event, ok := first(data).(tools.ComputeAnimProgress)
	if !ok {
		return
	}
	if run := a.toolOperations.computeAnim; run != nil && platform.SamePathFold(event.ModPath, run.path) {
		run.progress = &event
		return
	}
	if a.main != nil {
		if dialog := a.main.tools.computeAnimDialog; dialog != nil && dialog.analysis == nil &&
			platform.SamePathFold(event.ModPath, dialog.modPath) {
			dialog.progress = &event
		}
	}
}

func (s *Shell) computeAnimRunDialog(cx *fairy.Cx) {
	run := s.toolOperations.computeAnim
	if run == nil {
		return
	}
	if dialog := s.tools.computeAnimDialog; dialog != nil && dialog.run == run && s.router.Current() == RouteMod {
		return
	}
	kit.ShowDialog(cx, kit.DialogProps{
		Title:           T(computeAnimPrefix + "title"),
		Description:     run.name,
		Body:            computeAnimProgressBlock(run.progress, T(computeAnimPrefix+"stage.start")),
		Actions:         toolRunActions(&run.toolRun),
		Width:           500,
		HideCloseButton: true,
		Key:             "compute-anim.active",
	})
}

func computeAnimErrorMessage(err error) string {
	message := err.Error()
	if errors.Is(err, mod.ErrModFolderLocked) {
		return lockedFolderMessage(message, "page.mod.hooks.use-mod-mutations.toggle-mutation.")
	}
	match := computeAnimErrorPattern.FindStringSubmatch(message)
	if match == nil {
		return message
	}
	key := computeAnimPrefix + "error." + strings.ToLower(match[1])
	if !catalog.Has(key) {
		return message
	}
	return T(key, "detail", strings.TrimSpace(match[2]))
}

// computeAnimCode returns the text of a reason, warning or stage code under
// group, or the code itself when no text exists for it.
func computeAnimCode(group, code string) string {
	key := computeAnimPrefix + group + "." + strings.ReplaceAll(strings.ToLower(code), "-", "_")
	if !catalog.Has(key) {
		return code
	}
	return T(key)
}

func computeAnimGeneratedText(g *computeanim.Generated) string {
	switch {
	case g.Restorable:
		return T(computeAnimPrefix + "generated.description")
	case g.Overlap:
		return T(computeAnimPrefix + "generated.source_overlap")
	case g.Source != "":
		return T(computeAnimPrefix + "generated.source_missing")
	}
	return T(computeAnimPrefix + "generated.copy")
}
