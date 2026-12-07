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
	// autoApply starts the conversion once the analysis allows it, for a
	// reconversion.
	autoApply bool
	// busy names the request running: "apply", "restore" or "enable".
	busy string
	// progress is the last progress event for modPath, while loading or
	// converting.
	progress   *tools.ComputeAnimProgress
	cancel     context.CancelFunc
	cancelling bool
	// ask names the question shown over the dialog: "restore", "reconvert"
	// or "".
	ask    string
	closed bool
	// created marks the dialog a conversion moved to its new mod.
	created    bool
	showTracks bool
	showKept   bool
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
	if s.tools.computeAnimDialog != nil || s.deps.Tools == nil {
		return
	}
	s.tools.computeAnimDialog = newComputeAnimTool(s, modPath, modName, false)
}

func newComputeAnimTool(s *Shell, modPath, modName string, autoApply bool) *computeAnimTool {
	ft := &computeAnimTool{shell: s, modPath: modPath, modName: modName, autoApply: autoApply}
	ft.load()
	return ft
}

func (ft *computeAnimTool) requestClose() {
	if ft.busy != "" {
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
	ctx, cancel := context.WithCancel(context.Background())
	ft.cancelLoad = cancel
	s.background(func(context.Context) {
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
			if ft.autoApply {
				ft.autoApply = false
				if result.Generated == nil {
					ft.apply()
				}
			}
		})
	})
}

func (ft *computeAnimTool) retry() {
	if ft.busy != "" {
		return
	}
	ft.analysis, ft.loadErr, ft.progress = nil, nil, nil
	ft.load()
}

// enableSource enables the disabled mod whose compressed files the analysis
// could not read, which restores them, and analyzes it again.
func (ft *computeAnimTool) enableSource() {
	if ft.busy != "" {
		return
	}
	ft.busy = "enable"
	path := ft.modPath
	s := ft.shell
	s.background(func(ctx context.Context) {
		enabled, err := s.deps.Mod.Toggle(ctx, path)
		if err != nil {
			s.modError(err, "enable-compute-animation-source", map[string]any{"modPath": path})
		}
		fairy.Go(func() {
			ft.busy = ""
			if err != nil {
				s.showModToggleError(err)
				return
			}
			ft.moveTo(enabled, filepath.Base(enabled), false)
		})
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

// moveTo follows the dialog to the mod a conversion created or a restore
// enabled, and returns the dialog it opened there, or nil when this one was
// closed.
func (ft *computeAnimTool) moveTo(modPath, modName string, autoApply bool) *computeAnimTool {
	s := ft.shell
	s.refreshListing()
	if ft.closed || s.tools.computeAnimDialog != ft {
		return nil
	}
	ft.dispose()
	next := newComputeAnimTool(s, modPath, modName, autoApply)
	s.tools.computeAnimDialog = next
	return next
}

func (ft *computeAnimTool) report(err error, action string) error {
	if infra.IsCancellationError(err) {
		return err
	}
	// The service leaves a bare contract error unlogged as an expected answer.
	if _, ok := err.(infra.ContractError); ok { //nolint:errorlint // only an unwrapped contract error goes unlogged
		return err
	}
	return infra.ReportError(ft.shell.deps.Log, err, "ComputeAnim."+action, infra.Diagnostic{
		Operation: "compute-anim-" + action, Fields: map[string]any{"modPath": ft.modPath},
	})
}

func (ft *computeAnimTool) apply() {
	a := ft.analysis
	if ft.busy != "" || a == nil || !a.CanApply {
		return
	}
	ft.busy, ft.progress, ft.cancel, ft.cancelling = "apply", nil, nil, false
	input := tools.ComputeAnimApplyInput{ModPath: ft.modPath, Digest: a.Digest}
	s := ft.shell
	s.background(func(parent context.Context) {
		ctx, cancel := context.WithCancel(parent)
		defer cancel()
		fairy.Go(func() {
			if ft.busy == "apply" {
				ft.cancel = cancel
			}
		})
		result, err := s.deps.Tools.ComputeAnimApply(ctx, input)
		fairy.Go(func() {
			ft.busy, ft.cancel, ft.cancelling, ft.progress = "", nil, false, nil
			switch {
			case infra.IsCancellationError(err):
				s.toasts.Show(kit.ToastInfo, T(computeAnimPrefix+"cancelled"), "")
			case err != nil:
				s.toasts.Show(kit.ToastError, computeAnimErrorMessage(ft.report(err, "apply")), "")
				if strings.Contains(err.Error(), computeanim.ErrorSourceChanged) {
					ft.analysis = nil
					ft.load()
				}
			default:
				if next := ft.moveTo(result.ModPath, result.ModName, false); next != nil {
					next.created = true
				} else {
					s.toasts.Show(kit.ToastSuccess, T(computeAnimPrefix+"created"), result.ModPath)
				}
			}
		})
	})
}

func (ft *computeAnimTool) stop() {
	if ft.cancel != nil && !ft.cancelling {
		ft.cancelling = true
		ft.cancel()
	}
}

// restore deletes the converted mod and moves the dialog to its original;
// a reconversion then converts the original again.
func (ft *computeAnimTool) restore(reconvert bool) {
	ft.ask = ""
	if ft.busy != "" {
		return
	}
	ft.busy = "restore"
	path := ft.modPath
	s := ft.shell
	s.background(func(ctx context.Context) {
		result, err := s.deps.Tools.ComputeAnimRestore(ctx, path)
		fairy.Go(func() {
			ft.busy = ""
			if err != nil {
				reported := ft.report(err, "restore")
				if result.CleanupPendingPath != "" {
					s.toasts.Show(kit.ToastWarning, T(computeAnimPrefix+"cleanup_pending"), result.CleanupPendingPath)
				} else {
					s.toasts.Show(kit.ToastError, computeAnimErrorMessage(reported), "")
				}
				if result.ModPath != "" {
					ft.moveTo(result.ModPath, result.ModName, false)
				}
				return
			}
			if !reconvert {
				message := T(computeAnimPrefix + "restored")
				if !result.SourceEnabled {
					message = T(computeAnimPrefix + "restored_disabled")
				}
				s.toasts.Show(kit.ToastSuccess, message, result.ModPath)
			}
			ft.moveTo(result.ModPath, result.ModName, reconvert)
		})
	})
}

// onProgress takes a progress event of the folder the dialog is working on.
func (ft *computeAnimTool) onProgress(event tools.ComputeAnimProgress) {
	if platform.SamePathFold(event.ModPath, ft.modPath) && (ft.busy == "apply" || ft.analysis == nil) {
		ft.progress = &event
	}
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
