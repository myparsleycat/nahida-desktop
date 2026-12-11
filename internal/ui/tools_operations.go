package ui

import (
	"context"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/tools"
	fixtool "nahida.live/desktop/internal/tools/fix_tool"
)

type toolOperations struct {
	fix          *fixRun
	computeAnim  *computeAnimRun
	videoTexture *videoTextureRun
	texture      *textureRun

	blenderAddon string
}

type toolRun struct {
	path, name, action string
	cancel             context.CancelFunc
	cancelling         bool
}

func (run *toolRun) stop() {
	if run.cancel != nil && !run.cancelling {
		run.cancelling = true
		run.cancel()
	}
}

func toolRunActions(run *toolRun) []*fairy.El {
	if run.cancel == nil {
		return nil
	}
	return []*fairy.El{kit.Button(T("g.cancel"), run.stop, kit.Ghost, kit.Disabled(run.cancelling))}
}

func (a *App) registerToolOperationEvents() {
	a.deps.Events.On(fixtool.LogEventName, a.onFixToolLog)
	a.deps.Events.On(tools.ComputeAnimProgressEvent, a.onComputeAnimProgress)
	a.deps.Events.On(tools.VideoTextureProgressEvent, a.onVideoTextureProgress)
	a.deps.Events.On(tools.VideoTextureEncoderProgressEvent, a.onVideoTextureEncoderProgress)
	a.deps.Events.On(textureUpscaleProgressEvent, a.onTextureUpscaleProgress)
}

func (s *Shell) toolOperationDialogs(cx *fairy.Cx) {
	s.fixLogDialog(cx)
	s.computeAnimRunDialog(cx)
	s.videoTextureRunDialog(cx)
	s.textureRunDialog(cx)
}

func (s *Shell) hasUnsavedToolChanges() bool {
	manager := &s.tools.fixTool
	if !manager.saving && (manager.presetName != "" || len(manager.picked) != 0) {
		return true
	}
	for _, profile := range []*touchProfile{&s.tools.touch, s.tools.touchDialog} {
		if profile != nil && !profile.applying && (profile.edited || profile.draft != nil && profile.applied == nil) {
			return true
		}
	}
	return false
}
