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

	autoApply bool

	busy string

	progress   *tools.VideoTextureProgress
	cancel     context.CancelFunc
	cancelling bool

	ask    string
	closed bool

	created         bool
	showVideos      bool
	showKept        bool
	timing          string
	assumedFPS      int
	encoderProgress *tools.VideoTextureEncoderProgress
}

var videoTextureNoticeCodes = []string{
	videotexture.ErrorNoAnimation, videotexture.ErrorUnsupportedGame, videotexture.ErrorUnbound,
	videotexture.ErrorGeneratedMod, videotexture.ErrorSourceCompressed, videotexture.ErrorUnsupportedINI,
}

func (s *Shell) openVideoTextureDialog(modPath, modName string) {
	if s.tools.videoTextureDialog != nil || s.deps.Tools == nil {
		return
	}
	s.tools.videoTextureDialog = newVideoTextureTool(s, modPath, modName, false)
}

func newVideoTextureTool(s *Shell, modPath, modName string, autoApply bool) *videoTextureTool {
	vt := &videoTextureTool{
		shell:      s,
		modPath:    modPath,
		modName:    modName,
		autoApply:  autoApply,
		timing:     "original",
		assumedFPS: 60,
	}
	vt.load()
	return vt
}

func (vt *videoTextureTool) requestClose() {
	if vt.busy != "" {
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
	ctx, cancel := context.WithCancel(context.Background())
	vt.cancelLoad = cancel
	s.background(func(context.Context) {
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
			if vt.autoApply {
				vt.autoApply = false
				if result.Generated == nil {
					vt.apply()
				}
			}
		})
	})
}

func (vt *videoTextureTool) retry() {
	if vt.busy != "" {
		return
	}
	vt.analysis, vt.loadErr, vt.progress = nil, nil, nil
	vt.load()
}

func (vt *videoTextureTool) enableSource() {
	if vt.busy != "" {
		return
	}
	vt.busy = "enable"
	path := vt.modPath
	s := vt.shell
	s.background(func(ctx context.Context) {
		enabled, err := s.deps.Mod.Toggle(ctx, path)
		if err != nil {
			s.modError(err, "enable-video-texture-source", map[string]any{"modPath": path})
		}
		fairy.Go(func() {
			vt.busy = ""
			if err != nil {
				s.showModToggleError(err)
				return
			}
			if next := vt.moveTo(enabled, filepath.Base(enabled), vt.autoApply); next != nil {
				next.useTiming(vt.timing, vt.assumedFPS)
			}
		})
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

func (vt *videoTextureTool) moveTo(modPath, modName string, autoApply bool) *videoTextureTool {
	s := vt.shell
	s.refreshListing()
	if vt.closed || s.tools.videoTextureDialog != vt {
		return nil
	}
	vt.dispose()
	next := newVideoTextureTool(s, modPath, modName, autoApply)
	s.tools.videoTextureDialog = next
	return next
}

func (vt *videoTextureTool) report(err error, action string) error {
	if infra.IsCancellationError(err) {
		return err
	}

	if _, ok := err.(infra.ContractError); ok { //nolint:errorlint // only an unwrapped contract error goes unlogged
		return err
	}
	return infra.ReportError(vt.shell.deps.Log, err, "VideoTexture."+action, infra.Diagnostic{
		Operation: "video-texture-" + action, Fields: map[string]any{"modPath": vt.modPath},
	})
}

func (vt *videoTextureTool) apply() {
	a := vt.analysis
	if vt.busy != "" || a == nil || !a.CanApply || !a.Encoder.Installed {
		return
	}
	vt.busy, vt.progress, vt.cancel, vt.cancelling = "apply", nil, nil, false
	input := tools.VideoTextureApplyInput{
		ModPath: vt.modPath, Digest: a.Digest, Timing: vt.timing, AssumedFPS: float64(vt.assumedFPS),
	}
	s := vt.shell
	ctx, cancel := context.WithCancel(context.Background())
	vt.cancel = cancel
	s.background(func(context.Context) {
		defer cancel()
		result, err := s.deps.Tools.VideoTextureApply(ctx, input)
		fairy.Go(func() {
			vt.busy, vt.cancel, vt.cancelling, vt.progress = "", nil, false, nil
			switch {
			case infra.IsCancellationError(err):
				s.toasts.Show(kit.ToastInfo, T(videoTexturePrefix+"cancelled"), "")
			case err != nil:
				s.toasts.Show(kit.ToastError, videoTextureErrorMessage(vt.report(err, "apply")), "")
				if strings.Contains(err.Error(), videotexture.ErrorSourceChanged) ||
					strings.Contains(err.Error(), videotexture.ErrorDLLUnsupported) ||
					strings.Contains(err.Error(), videotexture.ErrorEncoderMissing) {
					vt.analysis = nil
					vt.load()
				}
			default:
				if next := vt.moveTo(result.ModPath, result.ModName, false); next != nil {
					next.created = true
				} else {
					s.toasts.Show(kit.ToastSuccess, T(videoTexturePrefix+"created"), result.ModPath)
				}
			}
		})
	})
}

func (vt *videoTextureTool) installEncoder() {
	if vt.busy != "" || vt.analysis == nil {
		return
	}
	s := vt.shell
	ctx, cancel := context.WithCancel(context.Background())
	vt.busy, vt.cancel, vt.cancelling = "install", cancel, false
	vt.encoderProgress = &tools.VideoTextureEncoderProgress{Stage: "download", Total: vt.analysis.Encoder.DownloadBytes}
	s.background(func(parent context.Context) {
		defer cancel()
		installed, err := s.deps.Tools.VideoTextureInstallEncoder(ctx)
		status, statusErr := s.deps.Tools.VideoTextureEncoderStatus(parent)
		fairy.Go(func() {
			vt.busy, vt.cancel, vt.cancelling, vt.encoderProgress = "", nil, false, nil
			if vt.closed {
				return
			}
			if statusErr == nil {
				vt.analysis.Encoder = status
			} else {
				if err == nil {
					vt.analysis.Encoder = installed
				}
				s.toasts.Show(kit.ToastError, videoTextureErrorMessage(vt.report(statusErr, "encoder-status")), "")
			}
			if err != nil && !infra.IsCancellationError(err) {
				s.toasts.Show(kit.ToastError, videoTextureErrorMessage(vt.report(err, "install-encoder")), "")
			}
		})
	})
}

func (vt *videoTextureTool) stop() {
	if vt.cancel != nil && !vt.cancelling {
		vt.cancelling = true
		vt.cancel()
	}
}

func (vt *videoTextureTool) restore(reconvert bool) {
	vt.ask = ""
	a := vt.analysis
	if vt.busy != "" || a == nil || a.Generated == nil || !a.Generated.Restorable ||
		reconvert && (!a.Generated.Outdated || !a.Encoder.Installed || a.DLL == "unsupported") {
		return
	}
	vt.busy = "restore"
	if reconvert {
		vt.busy = "reconvert"
	}
	timing, assumedFPS := a.Generated.Timing, int(math.Round(a.Generated.AssumedFPS))
	path := vt.modPath
	s := vt.shell
	s.background(func(ctx context.Context) {
		result, err := s.deps.Tools.VideoTextureRestore(ctx, path)
		fairy.Go(func() {
			vt.busy = ""
			if err != nil {
				reported := vt.report(err, "restore")
				if result.CleanupPendingPath != "" {
					s.toasts.Show(kit.ToastWarning, T(videoTexturePrefix+"cleanup_pending"), result.CleanupPendingPath)
				} else {
					s.toasts.Show(kit.ToastError, videoTextureErrorMessage(reported), "")
				}
				if result.ModPath != "" {
					vt.moveTo(result.ModPath, result.ModName, false)
				}
				return
			}
			if !reconvert {
				message := T(videoTexturePrefix + "restored")
				if !result.SourceEnabled {
					message = T(videoTexturePrefix + "restored_disabled")
				}
				s.toasts.Show(kit.ToastSuccess, message, result.ModPath)
			}
			if next := vt.moveTo(result.ModPath, result.ModName, reconvert); next != nil && reconvert {
				next.useTiming(timing, assumedFPS)
			}
		})
	})
}

func (vt *videoTextureTool) useTiming(timing string, assumedFPS int) {
	if timing == "original" || timing == "time" {
		vt.timing = timing
	}
	if slices.Contains([]int{60, 120, 144}, assumedFPS) {
		vt.assumedFPS = assumedFPS
	}
}

func (vt *videoTextureTool) onProgress(event tools.VideoTextureProgress) {
	if platform.SamePathFold(event.ModPath, vt.modPath) && (vt.busy == "apply" || vt.analysis == nil) {
		vt.progress = &event
	}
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
