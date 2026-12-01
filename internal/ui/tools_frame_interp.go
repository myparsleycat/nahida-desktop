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
	frameinterp "nahida.live/desktop/internal/tools/frame_interp"
)

const frameInterpPrefix = "page.tools.frame_interp."

var frameInterpErrorPattern = regexp.MustCompile(`FRAME_INTERP_([A-Z_]+)(?::([^\n]*))?`)

// frameInterpTool is the frame interpolation dialog for one mod folder;
// moving to the folder it created or restored makes a new one.
type frameInterpTool struct {
	shell   *Shell
	modPath string
	modName string

	analysis   *tools.FrameInterpAnalysis
	loadErr    error
	cancelLoad context.CancelFunc
	// autoApply starts the conversion once the analysis allows it, for a
	// reconversion.
	autoApply bool
	// busy names the request running: "apply", "restore" or "enable".
	busy string
	// progress is the last progress event for modPath, while loading or
	// converting.
	progress   *tools.FrameInterpProgress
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

var frameInterpNoticeCodes = []string{
	frameinterp.ErrorNoAnimation, frameinterp.ErrorUnsupportedGame, frameinterp.ErrorUnbound,
	frameinterp.ErrorGeneratedMod, frameinterp.ErrorSourceCompressed, frameinterp.ErrorUnsupportedINI,
}

func (s *Shell) supportsFrameInterp() bool {
	game := s.gameConfig()
	return game != nil && s.deps.Tools != nil &&
		slices.ContainsFunc(s.deps.Tools.FrameInterpImporters(), func(name string) bool {
			return strings.EqualFold(name, deref(game.Importer))
		})
}

// openFrameInterpDialog shows the frame interpolation dialog for the mod at modPath.
func (s *Shell) openFrameInterpDialog(modPath, modName string) {
	if s.tools.frameInterpDialog != nil || s.deps.Tools == nil {
		return
	}
	s.tools.frameInterpDialog = newFrameInterpTool(s, modPath, modName, false)
}

func newFrameInterpTool(s *Shell, modPath, modName string, autoApply bool) *frameInterpTool {
	ft := &frameInterpTool{shell: s, modPath: modPath, modName: modName, autoApply: autoApply}
	ft.load()
	return ft
}

func (ft *frameInterpTool) requestClose() {
	if ft.busy != "" {
		return
	}
	ft.dispose()
	if ft.shell.tools.frameInterpDialog == ft {
		ft.shell.tools.frameInterpDialog = nil
	}
}

// dispose stops the analysis and drops the plan the service kept for it.
func (ft *frameInterpTool) dispose() {
	ft.closed = true
	if ft.cancelLoad != nil {
		ft.cancelLoad()
	}
	ft.shell.deps.Tools.FrameInterpForget(ft.modPath)
}

func (ft *frameInterpTool) load() {
	path := ft.modPath
	s := ft.shell
	ctx, cancel := context.WithCancel(context.Background())
	ft.cancelLoad = cancel
	s.background(func(context.Context) {
		defer cancel()
		result, err := s.deps.Tools.FrameInterpAnalyze(ctx, path)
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
			ft.showTracks = slices.ContainsFunc(result.Tracks, func(track tools.FrameInterpTrack) bool {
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

func (ft *frameInterpTool) retry() {
	if ft.busy != "" {
		return
	}
	ft.analysis, ft.loadErr, ft.progress = nil, nil, nil
	ft.load()
}

// enableSource enables the disabled mod whose compressed files the analysis
// could not read, which restores them, and analyzes it again.
func (ft *frameInterpTool) enableSource() {
	if ft.busy != "" {
		return
	}
	ft.busy = "enable"
	path := ft.modPath
	s := ft.shell
	s.background(func(ctx context.Context) {
		enabled, err := s.deps.Mod.Toggle(ctx, path)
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

func (ft *frameInterpTool) canEnableSource(code string) bool {
	return code == frameinterp.ErrorSourceCompressed && modname.IsDisabled(filepath.Base(ft.modPath))
}

func (ft *frameInterpTool) loadErrorCode() string {
	if ft.loadErr == nil {
		return ""
	}
	match := frameInterpErrorPattern.FindStringSubmatch(ft.loadErr.Error())
	if match == nil {
		return ""
	}
	return "FRAME_INTERP_" + match[1]
}

// moveTo follows the dialog to the mod a conversion created or a restore
// enabled, and returns the dialog it opened there, or nil when this one was
// closed.
func (ft *frameInterpTool) moveTo(modPath, modName string, autoApply bool) *frameInterpTool {
	s := ft.shell
	s.refreshListing()
	if ft.closed || s.tools.frameInterpDialog != ft {
		return nil
	}
	ft.dispose()
	next := newFrameInterpTool(s, modPath, modName, autoApply)
	s.tools.frameInterpDialog = next
	return next
}

func (ft *frameInterpTool) report(err error, action string) error {
	if infra.IsCancellationError(err) {
		return err
	}
	// The service leaves a bare contract error unlogged as an expected answer.
	if _, ok := err.(infra.ContractError); ok { //nolint:errorlint // only an unwrapped contract error goes unlogged
		return err
	}
	return infra.ReportError(ft.shell.deps.Log, err, "FrameInterp."+action, infra.Diagnostic{
		Operation: "frame-interp-" + action, Fields: map[string]any{"modPath": ft.modPath},
	})
}

func (ft *frameInterpTool) apply() {
	a := ft.analysis
	if ft.busy != "" || a == nil || !a.CanApply {
		return
	}
	ft.busy, ft.progress, ft.cancel, ft.cancelling = "apply", nil, nil, false
	input := tools.FrameInterpApplyInput{ModPath: ft.modPath, Digest: a.Digest}
	s := ft.shell
	s.background(func(parent context.Context) {
		ctx, cancel := context.WithCancel(parent)
		defer cancel()
		fairy.Go(func() {
			if ft.busy == "apply" {
				ft.cancel = cancel
			}
		})
		result, err := s.deps.Tools.FrameInterpApply(ctx, input)
		fairy.Go(func() {
			ft.busy, ft.cancel, ft.cancelling, ft.progress = "", nil, false, nil
			switch {
			case infra.IsCancellationError(err):
				s.toasts.Show(kit.ToastInfo, T(frameInterpPrefix+"cancelled"), "")
			case err != nil:
				s.toasts.Show(kit.ToastError, frameInterpErrorMessage(ft.report(err, "apply")), "")
				if strings.Contains(err.Error(), frameinterp.ErrorSourceChanged) {
					ft.analysis = nil
					ft.load()
				}
			default:
				if next := ft.moveTo(result.ModPath, result.ModName, false); next != nil {
					next.created = true
				} else {
					s.toasts.Show(kit.ToastSuccess, T(frameInterpPrefix+"created"), result.ModPath)
				}
			}
		})
	})
}

func (ft *frameInterpTool) stop() {
	if ft.cancel != nil && !ft.cancelling {
		ft.cancelling = true
		ft.cancel()
	}
}

// restore deletes the converted mod and moves the dialog to its original;
// a reconversion then converts the original again.
func (ft *frameInterpTool) restore(reconvert bool) {
	ft.ask = ""
	if ft.busy != "" {
		return
	}
	ft.busy = "restore"
	path := ft.modPath
	s := ft.shell
	s.background(func(ctx context.Context) {
		result, err := s.deps.Tools.FrameInterpRestore(ctx, path)
		fairy.Go(func() {
			ft.busy = ""
			if err != nil {
				reported := ft.report(err, "restore")
				if result.CleanupPendingPath != "" {
					s.toasts.Show(kit.ToastWarning, T(frameInterpPrefix+"cleanup_pending"), result.CleanupPendingPath)
				} else {
					s.toasts.Show(kit.ToastError, frameInterpErrorMessage(reported), "")
				}
				if result.ModPath != "" {
					ft.moveTo(result.ModPath, result.ModName, false)
				}
				return
			}
			if !reconvert {
				message := T(frameInterpPrefix + "restored")
				if !result.SourceEnabled {
					message = T(frameInterpPrefix + "restored_disabled")
				}
				s.toasts.Show(kit.ToastSuccess, message, result.ModPath)
			}
			ft.moveTo(result.ModPath, result.ModName, reconvert)
		})
	})
}

// onProgress takes a progress event of the folder the dialog is working on.
func (ft *frameInterpTool) onProgress(event tools.FrameInterpProgress) {
	if platform.SamePathFold(event.ModPath, ft.modPath) && (ft.busy == "apply" || ft.analysis == nil) {
		ft.progress = &event
	}
}

func frameInterpErrorMessage(err error) string {
	message := err.Error()
	if errors.Is(err, mod.ErrModFolderLocked) {
		return lockedFolderMessage(message, "page.mod.hooks.use-mod-mutations.toggle-mutation.")
	}
	match := frameInterpErrorPattern.FindStringSubmatch(message)
	if match == nil {
		return message
	}
	key := frameInterpPrefix + "error." + strings.ToLower(match[1])
	if !catalog.Has(key) {
		return message
	}
	return T(key, "detail", strings.TrimSpace(match[2]))
}

// frameInterpCode returns the text of a reason, warning or stage code under
// group, or the code itself when no text exists for it.
func frameInterpCode(group, code string) string {
	key := frameInterpPrefix + group + "." + strings.ReplaceAll(strings.ToLower(code), "-", "_")
	if !catalog.Has(key) {
		return code
	}
	return T(key)
}

func frameInterpGeneratedText(g *frameinterp.Generated) string {
	switch {
	case g.Restorable:
		return T(frameInterpPrefix + "generated.description")
	case g.Legacy:
		return T(frameInterpPrefix + "generated.legacy")
	case g.Overlap:
		return T(frameInterpPrefix + "generated.source_overlap")
	case g.Source != "":
		return T(frameInterpPrefix + "generated.source_missing")
	}
	return T(frameInterpPrefix + "generated.copy")
}
