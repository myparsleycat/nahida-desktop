package ui

import (
	"context"
	"errors"
	"math"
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
	videotexture "nahida.live/desktop/internal/tools/video_texture"
)

const videoTexturePrefix = "page.tools.video_texture."

var videoTextureErrorPattern = regexp.MustCompile(`VIDEO_TEXTURE_([A-Z_]+)(?::([^\n]*))?`)

type videoTextureTool struct {
	shell   *Shell
	modPath string
	modName string

	analysis   *tools.VideoTextureAnalysis
	loadErr    error
	cancelLoad context.CancelFunc

	progress *tools.VideoTextureProgress
	run      *videoTextureRun

	ask    string
	closed bool

	created    bool
	showVideos bool
	showKept   bool
	timing     string
	assumedFPS int
}

type videoTextureRun struct {
	toolRun
	progress        *tools.VideoTextureProgress
	encoderProgress *tools.VideoTextureEncoderProgress
}

type videoTextureOutcome struct {
	tools.VideoTextureResult
	encoder          *tools.VideoTextureEncoderStatus
	encoderStatusErr error
}

func (vt *videoTextureTool) busy() string {
	if vt.run != nil {
		return vt.run.action
	}
	return ""
}

var videoTextureNoticeCodes = []string{
	videotexture.ErrorNoAnimation, videotexture.ErrorUnsupportedGame, videotexture.ErrorUnbound,
	videotexture.ErrorGeneratedMod, videotexture.ErrorSourceCompressed, videotexture.ErrorUnsupportedINI,
}

func (s *Shell) openVideoTextureDialog(modPath, modName string) {
	if s.tools.videoTextureDialog != nil || s.toolOperations.videoTexture != nil || s.deps.Tools == nil {
		return
	}
	s.tools.videoTextureDialog = newVideoTextureTool(s, modPath, modName)
}

func newVideoTextureTool(s *Shell, modPath, modName string) *videoTextureTool {
	vt := &videoTextureTool{
		shell:      s,
		modPath:    modPath,
		modName:    modName,
		timing:     "original",
		assumedFPS: 60,
	}
	vt.load()
	return vt
}

func (vt *videoTextureTool) requestClose() {
	if vt.busy() != "" {
		return
	}
	vt.dispose()
	if vt.shell.tools.videoTextureDialog == vt {
		vt.shell.tools.videoTextureDialog = nil
	}
}

func (vt *videoTextureTool) dispose() {
	vt.closed = true
	if vt.cancelLoad != nil {
		vt.cancelLoad()
	}
	vt.shell.deps.Tools.VideoTextureForget(vt.modPath)
}

func (vt *videoTextureTool) load() {
	path := vt.modPath
	s := vt.shell
	ctx, cancel := context.WithCancel(s.ctx)
	vt.cancelLoad = cancel
	runAfter(ctx, s.deps.Ready, func(ctx context.Context) {
		defer cancel()
		result, err := s.deps.Tools.VideoTextureAnalyze(ctx, path)
		fairy.Go(func() {
			if vt.closed {
				return
			}
			vt.progress = nil
			if err != nil {
				vt.loadErr = vt.report(err, "analyze")
				return
			}
			vt.analysis, vt.loadErr = &result, nil
			vt.showVideos = slices.ContainsFunc(result.Videos, func(track tools.VideoTextureSummary) bool {
				return len(track.Warnings) > 0
			})
			vt.showKept = !result.CanApply
		})
	})
}

func (vt *videoTextureTool) retry() {
	if vt.busy() != "" {
		return
	}
	vt.analysis, vt.loadErr, vt.progress = nil, nil, nil
	vt.load()
}

func (vt *videoTextureTool) enableSource() {
	path, a := vt.modPath, vt.shell.App
	vt.start("enable", func(ctx context.Context, _ func(string)) (videoTextureOutcome, error) {
		enabled, err := a.deps.Mod.Toggle(ctx, path)
		return videoTextureOutcome{VideoTextureResult: tools.VideoTextureResult{
			ModPath: enabled, ModName: filepath.Base(enabled),
		}}, err
	})
}

func (vt *videoTextureTool) canEnableSource(code string) bool {
	return code == videotexture.ErrorSourceCompressed && vt.shell.deps.Mod != nil &&
		modname.IsDisabled(filepath.Base(vt.modPath))
}

func (vt *videoTextureTool) loadErrorCode() string {
	if vt.loadErr == nil {
		return ""
	}
	match := videoTextureErrorPattern.FindStringSubmatch(vt.loadErr.Error())
	if match == nil {
		return ""
	}
	return "VIDEO_TEXTURE_" + match[1]
}

func (vt *videoTextureTool) moveTo(modPath, modName string) *videoTextureTool {
	s := vt.shell
	vt.dispose()
	next := newVideoTextureTool(s, modPath, modName)
	s.tools.videoTextureDialog = next
	return next
}

func (vt *videoTextureTool) report(err error, action string) error {
	return reportVideoTexture(vt.shell.App, err, action, vt.modPath)
}

func reportVideoTexture(a *App, err error, action, path string) error {
	if infra.IsCancellationError(err) {
		return err
	}

	if _, ok := err.(infra.ContractError); ok { //nolint:errorlint // only an unwrapped contract error goes unlogged
		return err
	}
	return infra.ReportError(a.deps.Log, err, "VideoTexture."+action, infra.Diagnostic{
		Operation: "video-texture-" + action, Fields: map[string]any{"modPath": path},
	})
}

func (vt *videoTextureTool) apply() {
	a := vt.analysis
	if a == nil || !a.CanApply || !a.Encoder.Installed {
		return
	}
	input := tools.VideoTextureApplyInput{
		ModPath: vt.modPath, Digest: a.Digest, Timing: vt.timing, AssumedFPS: float64(vt.assumedFPS),
	}
	service := vt.shell.deps.Tools
	vt.start("apply", func(ctx context.Context, _ func(string)) (videoTextureOutcome, error) {
		result, err := service.VideoTextureApply(ctx, input)
		return videoTextureOutcome{VideoTextureResult: result}, err
	})
}

func (vt *videoTextureTool) installEncoder() {
	if vt.analysis == nil {
		return
	}
	a, path := vt.shell.App, vt.modPath
	vt.start("install", func(ctx context.Context, _ func(string)) (videoTextureOutcome, error) {
		installed, err := a.deps.Tools.VideoTextureInstallEncoder(ctx)
		status, statusErr := a.deps.Tools.VideoTextureEncoderStatus(a.ctx)
		if statusErr == nil {
			return videoTextureOutcome{encoder: &status}, err
		}
		result := videoTextureOutcome{encoderStatusErr: reportVideoTexture(a, statusErr, "encoder-status", path)}
		if err == nil {
			result.encoder = &installed
		}
		return result, err
	})
}

func (vt *videoTextureTool) restore(reconvert bool) {
	vt.ask = ""
	a := vt.analysis
	if a == nil || a.Generated == nil || !a.Generated.Restorable ||
		reconvert && (!a.Generated.Outdated || !a.Encoder.Installed || a.DLL == "unsupported") {
		return
	}
	action := "restore"
	if reconvert {
		action = "reconvert"
	}
	timing, assumedFPS := a.Generated.Timing, math.Round(a.Generated.AssumedFPS)
	if timing != "time" {
		timing = "original"
	}
	if !slices.Contains([]float64{60, 120, 144}, assumedFPS) {
		assumedFPS = 60
	}
	service, path := vt.shell.deps.Tools, vt.modPath
	vt.start(action, func(ctx context.Context, afterRestore func(string)) (videoTextureOutcome, error) {
		restored, err := service.VideoTextureRestore(ctx, path)
		if err != nil || !reconvert {
			return videoTextureOutcome{VideoTextureResult: restored}, err
		}
		afterRestore(restored.ModPath)
		analysis, err := service.VideoTextureAnalyze(ctx, restored.ModPath)
		if err != nil {
			return videoTextureOutcome{VideoTextureResult: restored}, err
		}
		result, err := service.VideoTextureApply(ctx, tools.VideoTextureApplyInput{
			ModPath: restored.ModPath, Digest: analysis.Digest, Timing: timing, AssumedFPS: assumedFPS,
		})
		if err != nil {
			return videoTextureOutcome{VideoTextureResult: restored}, err
		}
		return videoTextureOutcome{VideoTextureResult: result}, nil
	})
}

func (vt *videoTextureTool) start(
	action string, work func(context.Context, func(string)) (videoTextureOutcome, error),
) {
	a := vt.shell.App
	if a.toolOperations.videoTexture != nil {
		return
	}
	path := vt.modPath
	ctx, cancel := context.WithCancel(a.ctx)
	run := &videoTextureRun{toolRun: toolRun{path: path, name: vt.modName, action: action}}
	if action == "apply" || action == "install" {
		run.cancel = cancel
	}
	if action == "install" {
		run.encoderProgress = &tools.VideoTextureEncoderProgress{
			Stage: "download",
			Total: vt.analysis.Encoder.DownloadBytes,
		}
	}
	vt.run, a.toolOperations.videoTexture = run, run
	go func() {
		defer cancel()
		var result videoTextureOutcome
		err := a.waitReady(ctx)
		if err == nil {
			result, err = work(ctx, func(path string) {
				fairy.Go(func() { run.path, run.cancel = path, cancel })
			})
		}
		if err != nil {
			err = reportVideoTexture(a, err, action, path)
		}
		fairy.Go(func() { a.finishVideoTexture(run, result, err) })
	}()
}

func (a *App) finishVideoTexture(run *videoTextureRun, result videoTextureOutcome, err error) {
	a.toolOperations.videoTexture = nil
	var vt *videoTextureTool
	if main := a.main; main != nil {
		main.refreshListing()
		if dialog := main.tools.videoTextureDialog; dialog != nil && dialog.run == run {
			vt = dialog
			vt.run = nil
		}
	}
	converted := (run.action == "apply" || run.action == "reconvert") && err == nil
	switch {
	case infra.IsCancellationError(err):
		a.toast(nil, kit.ToastInfo, T(videoTexturePrefix+"cancelled"), "")
	case result.CleanupPendingPath != "":
		a.toast(nil, kit.ToastWarning, T(videoTexturePrefix+"cleanup_pending"), result.CleanupPendingPath)
	case err != nil:
		if run.action == "enable" && a.main != nil {
			a.main.showModToggleError(err)
		} else {
			a.toast(nil, kit.ToastError, videoTextureErrorMessage(err), "")
		}
	case run.action == "restore":
		message := T(videoTexturePrefix + "restored")
		if !result.SourceEnabled {
			message = T(videoTexturePrefix + "restored_disabled")
		}
		a.toast(nil, kit.ToastSuccess, message, result.ModPath)
	case converted && vt == nil:
		a.toast(nil, kit.ToastSuccess, T(videoTexturePrefix+"created"), result.ModPath)
	}
	if statusErr := result.encoderStatusErr; statusErr != nil && !infra.IsCancellationError(statusErr) {
		a.toast(nil, kit.ToastError, videoTextureErrorMessage(statusErr), "")
	}
	if vt == nil {
		return
	}
	if result.ModPath != "" {
		next := vt.moveTo(result.ModPath, result.ModName)
		next.created = converted
	} else if result.encoder != nil {
		vt.analysis.Encoder = *result.encoder
	} else if err != nil && (strings.Contains(err.Error(), videotexture.ErrorSourceChanged) ||
		strings.Contains(err.Error(), videotexture.ErrorDLLUnsupported) ||
		strings.Contains(err.Error(), videotexture.ErrorEncoderMissing)) {
		vt.retry()
	}
}

func (a *App) onVideoTextureProgress(data []any) {
	event, ok := first(data).(tools.VideoTextureProgress)
	if !ok {
		return
	}
	if run := a.toolOperations.videoTexture; run != nil && platform.SamePathFold(event.ModPath, run.path) {
		run.progress = &event
		return
	}
	if a.main != nil {
		if dialog := a.main.tools.videoTextureDialog; dialog != nil && dialog.analysis == nil &&
			platform.SamePathFold(event.ModPath, dialog.modPath) {
			dialog.progress = &event
		}
	}
}

func (a *App) onVideoTextureEncoderProgress(data []any) {
	run := a.toolOperations.videoTexture
	if event, ok := first(data).(tools.VideoTextureEncoderProgress); ok && run != nil && run.action == "install" {
		run.encoderProgress = &event
	}
}

func (s *Shell) videoTextureRunDialog(cx *fairy.Cx) {
	run := s.toolOperations.videoTexture
	if run == nil {
		return
	}
	if dialog := s.tools.videoTextureDialog; dialog != nil && dialog.run == run && s.router.Current() == RouteMod {
		return
	}
	body := videoTextureProgressBlock(run.progress, T(videoTexturePrefix+"stage.start"))
	if run.encoderProgress != nil {
		body = videoEncoderProgress(run)
	}
	kit.ShowDialog(cx, kit.DialogProps{
		Title:           T(videoTexturePrefix + "title"),
		Description:     run.name,
		Body:            body,
		Actions:         toolRunActions(&run.toolRun),
		Width:           500,
		HideCloseButton: true,
		Key:             "video-texture.active",
	})
}

func videoTextureErrorMessage(err error) string {
	message := err.Error()
	if errors.Is(err, mod.ErrModFolderLocked) {
		return lockedFolderMessage(message, "page.mod.hooks.use-mod-mutations.toggle-mutation.")
	}
	match := videoTextureErrorPattern.FindStringSubmatch(message)
	if match == nil {
		return T(videoTexturePrefix + "error.generic")
	}
	key := videoTexturePrefix + "error." + strings.ToLower(match[1])
	if !catalog.Has(key) {
		return T(videoTexturePrefix + "error.generic")
	}
	return T(key, "detail", strings.TrimSpace(match[2]))
}

func videoTextureCode(group, code string) string {
	key := videoTexturePrefix + group + "." + strings.ReplaceAll(strings.ToLower(code), "-", "_")
	if !catalog.Has(key) {
		return code
	}
	return T(key)
}

func videoTextureGeneratedText(g *videotexture.Generated) string {
	switch {
	case g.Restorable:
		return T(videoTexturePrefix + "generated.description")
	case g.Overlap:
		return T(videoTexturePrefix + "generated.source_overlap")
	case g.Source != "":
		return T(videoTexturePrefix + "generated.source_missing")
	}
	return T(videoTexturePrefix + "generated.copy")
}
