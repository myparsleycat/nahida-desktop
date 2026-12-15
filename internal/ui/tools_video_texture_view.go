package ui

import (
	"slices"
	"strconv"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/tools"
	videotexture "nahida.live/desktop/internal/tools/video_texture"
)

func (s *Shell) videoTextureDialog(cx *fairy.Cx) {
	vt := s.tools.videoTextureDialog
	if vt == nil {
		return
	}
	a, busy := vt.analysis, vt.busy()
	loadCode := vt.loadErrorCode()
	loadNotice := slices.Contains(videoTextureNoticeCodes, loadCode)
	body := fairy.Col().Gap(16)
	if vt.created {
		body.Child(xxmiAlert(lucide.CircleCheck, false, "", T(videoTexturePrefix+"created")))
	}
	if a != nil {
		switch a.DLL {
		case "unsupported":
			body.Child(xxmiAlert(lucide.TriangleAlert, true, "", T(videoTexturePrefix+"dll.unsupported")))
		case "custom", "unknown":
			body.Child(xxmiAlert(lucide.TriangleAlert, false, "", T(videoTexturePrefix+"dll."+a.DLL)).
				Border(1, kit.T().Warning))
		}
		body.Child(vt.encoderBlock(a.Encoder))
	}
	switch {
	case loadNotice:
		body.Child(xxmiAlert(lucide.Info, false, "", videoTextureErrorMessage(vt.loadErr)))
	case vt.loadErr != nil:
		body.Child(xxmiAlert(lucide.TriangleAlert, true, T(videoTexturePrefix+"load_error"),
			videoTextureErrorMessage(vt.loadErr)))
	case a == nil:
		body.Child(videoTextureProgressBlock(vt.progress, T(videoTexturePrefix+"analyzing")))
	case a.Generated != nil:
		body.Child(videoTextureGenerated(a.Generated))
		if a.Generated.Outdated && a.Generated.Restorable {
			body.Child(xxmiAlert(lucide.Info, false, T(videoTexturePrefix+"generated.outdated_title"),
				T(videoTexturePrefix+"generated.outdated")))
		}
	default:
		if len(a.Videos) == 0 {
			body.Child(xxmiAlert(lucide.Info, false, "", T(videoTexturePrefix+"nothing_to_convert")))
		} else {
			body.Child(videoTexturePlan(a))
			if a.CounterClocks {
				body.Child(vt.timingBlock())
			}
		}
	}
	if a != nil {
		if len(a.Videos) > 0 {
			body.Child(vt.videosSection(a.Videos))
		}
		if len(a.Kept) > 0 {
			body.Child(vt.keptSection(a.Kept))
		}
	}
	if vt.run != nil && vt.run.encoderProgress == nil {
		body.Child(videoTextureProgressBlock(vt.run.progress, T(videoTexturePrefix+"stage.start")))
	}

	closeLabel := T("g.close")
	closeAction := vt.requestClose
	closeDisabled := busy != ""
	if vt.run != nil && vt.run.cancel != nil {
		closeLabel, closeAction = T(videoTexturePrefix+"stop"), vt.run.stop
		closeDisabled = vt.run.cancelling
	}
	actions := []*fairy.El{kit.Button(closeLabel, closeAction, kit.Ghost, kit.Disabled(closeDisabled))}
	switch {
	case vt.loadErr != nil:
		switch {
		case vt.canEnableSource(loadCode):
			actions = append(actions, kit.Button(T(videoTexturePrefix+"enable_and_analyze"), vt.enableSource,
				kit.Icon(lucide.Play), kit.Loading(busy == "enable"), kit.Disabled(busy != "")))
		case !loadNotice || loadCode == videotexture.ErrorUnsupportedINI || loadCode == videotexture.ErrorSourceCompressed:
			actions = append(actions, kit.Button(T(videoTexturePrefix+"retry"), vt.retry, kit.Ghost,
				kit.Icon(lucide.RefreshCw), kit.Disabled(busy != "")))
		}
	case a != nil && a.Generated != nil:
		outdated := a.Generated.Outdated && a.Generated.Restorable
		actions = append(actions, kit.Button(T(videoTexturePrefix+"generated.restore"), func() { vt.ask = "restore" },
			kit.Ghost, kit.Icon(lucide.RotateCcw), kit.Loading(busy == "restore"),
			kit.Disabled(busy != "" || !a.Generated.Restorable)))
		if outdated {
			actions = append(actions, kit.Button(T(videoTexturePrefix+"generated.reconvert"),
				func() { vt.ask = "reconvert" }, kit.Icon(lucide.RefreshCw), kit.Loading(busy == "reconvert"),
				kit.Disabled(busy != "" || !a.Encoder.Installed || a.DLL == "unsupported")))
		}
	case a != nil:
		actions = append(actions, kit.Button(T(videoTexturePrefix+"apply"), vt.apply, kit.Icon(lucide.Clapperboard),
			kit.Loading(busy == "apply"), kit.Disabled(busy != "" || !a.CanApply || !a.Encoder.Installed)))
	}
	kit.ShowDialog(cx, kit.DialogProps{
		Title:           toolName(toolInfo{nameKey: videoTexturePrefix + "title", beta: true}),
		Description:     vt.modName,
		Body:            body,
		BodyKey:         "video-texture:" + vt.modPath,
		Width:           640,
		Actions:         actions,
		OnClose:         vt.requestClose,
		HideCloseButton: busy != "",
		Key:             "video-texture",
	})

	if vt.ask == "restore" || vt.ask == "reconvert" {
		question := videoTexturePrefix + "generated." + vt.ask
		reconvert := vt.ask == "reconvert"
		dismiss := func() { vt.ask = "" }
		kit.ShowDialog(cx, kit.DialogProps{
			Title:       T(question + "_title"),
			Description: T(question + "_description"),
			Actions: []*fairy.El{
				kit.Button(T("g.cancel"), dismiss, kit.Ghost),
				kit.Button(T(question+"_confirm"), func() { vt.restore(reconvert) }, kit.Destructive),
			},
			OnClose: dismiss,
			Width:   480,
			Key:     "video-texture." + vt.ask,
		})
	}
}

func videoTexturePlan(a *tools.VideoTextureAnalysis) *fairy.El {
	t := kit.T()
	return fairy.Col(
		fairy.Text(T(videoTexturePrefix+"plan.convert", "count", len(a.Videos))).FontSize(14).Medium().Wrap(),
		fairy.Text(T(videoTexturePrefix+"plan.removed", "size", formatSize(a.RemovedBytes))).FontSize(13).Wrap(),
		fairy.Text(T(videoTexturePrefix+"plan.encoding")).FontSize(13).Color(t.MutedForeground).Wrap(),
	).Gap(4).Pad(12).Radius(6).Fill(t.Muted.Alpha(0.5))
}

func (vt *videoTextureTool) encoderBlock(status tools.VideoTextureEncoderStatus) *fairy.El {
	t := kit.T()
	block := fairy.Col().Gap(6)
	if vt.run != nil && vt.run.encoderProgress != nil {
		return videoEncoderProgress(vt.run)
	}
	if status.Installed {
		return block.Child(fairy.Text("FFmpeg " + status.Version).FontSize(13).Color(t.MutedForeground))
	}
	action := T("g.download")
	if status.Outdated {
		action = T(videoTexturePrefix + "encoder.update")
	}
	return block.Child(fairy.Row(
		fairy.Text(T(videoTexturePrefix+"encoder.required", "version", status.PinnedVersion, "size", formatSize(status.DownloadBytes))).
			FontSize(13).
			Wrap().
			Grow(1),
		kit.Button(action, vt.installEncoder, kit.Ghost, kit.Icon(lucide.Download), kit.Disabled(vt.busy() != "")),
	).Gap(8).Align(fairy.Center),
		fairy.Text(T(videoTexturePrefix+"encoder.source")).FontSize(12).Color(t.MutedForeground).Wrap())
}

func videoEncoderProgress(run *videoTextureRun) *fairy.El {
	t := kit.T()
	p := run.encoderProgress
	label := videoTextureCode("encoder.stage", p.Stage)
	status := kit.LatticeWorking
	if p.Stage == "download" {
		status = kit.LatticeDownloading
		if p.Total > 0 {
			label += " ·· " + formatSize(p.Done) + " / " + formatSize(p.Total)
		}
	}
	var frac float64
	bar := kit.Progress(0).Pulse(2, 0.5)
	if p.Total > 0 {
		frac = min(float64(p.Done)/float64(p.Total), 1)
		bar = kit.Progress(frac)
	}
	return fairy.Col(
		kit.LatticeStatus(kit.LatticeStatusProps{
			ID:       "tools.video-texture.encoder",
			Status:   status,
			Label:    label,
			Grid:     5,
			Progress: frac,
			Color:    t.MutedForeground,
			Size:     16,
			FontSize: 13,
		}).Color(t.MutedForeground),
		bar,
	).Gap(8)
}

func (vt *videoTextureTool) timingBlock() *fairy.El {
	disabled := kit.Disabled(vt.busy() != "")
	p := videoTexturePrefix + "timing."
	mode := kit.Select("video-texture.timing", vt.timing, []kit.Item{
		{Value: "original", Label: T(p + "original")}, {Value: "time", Label: T(p + "time")},
	}, func(value string) { vt.timing = value }, disabled, kit.Label(T(p+"title")))
	block := fairy.Col(kit.Field(T(p+"title"), mode)).Gap(4)
	for _, option := range []string{"original", "time"} {
		block.Child(fairy.Text(T(p+option+"_description", "option", T(p+option))).
			FontSize(12).Color(kit.T().MutedForeground).Wrap())
	}
	if vt.timing == "time" {
		fps := kit.Select("video-texture.fps", strconv.Itoa(vt.assumedFPS), []kit.Item{
			{Value: "60", Label: "60"}, {Value: "120", Label: "120"}, {Value: "144", Label: "144"},
		}, func(value string) { vt.assumedFPS, _ = strconv.Atoi(value) }, disabled, kit.Label(T(p+"fps")))
		block.Child(kit.Field(T(p+"fps"), fps))
	}
	return block
}

func videoTextureGenerated(g *videotexture.Generated) *fairy.El {
	t := kit.T()
	info := fairy.Col(fairy.Text(videoTextureGeneratedText(g)).FontSize(13).Wrap()).Gap(4)
	if g.Source != "" {
		label := "generated.source_label"
		if !g.Restorable && !g.Overlap {
			label = "generated.expected_source_label"
		}
		info.Child(fairy.Row(
			fairy.Text(T(videoTexturePrefix+label)).FontSize(12).Color(t.MutedForeground).Shrink(0),
			fairy.Text(g.Source).FontSize(12).Color(t.MutedForeground).Wrap().Selectable().Grow(1).MinW(0),
		).Gap(8))
	}
	return info
}

func (vt *videoTextureTool) videosSection(videos []tools.VideoTextureSummary) *fairy.El {
	t := kit.T()
	rows := make([]*fairy.El, 0, len(videos))
	for _, v := range videos {
		rate := T(videoTexturePrefix+"videos.fps", "fps", strconv.FormatFloat(v.FPS, 'f', -1, 64))
		if v.Clock == "counter" {
			rate = T(videoTexturePrefix+"videos.period", "count", v.Period)
		}
		info := fairy.Row(
			fairy.Text(T(videoTexturePrefix+"videos.frames", "frames", v.Frames)).FontSize(12),
			fairy.Text(strconv.Itoa(v.Width)+" × "+strconv.Itoa(v.Height)).FontSize(12),
			fairy.Text(rate).FontSize(12),
		).Gap(10).Wrap().RowGap(4).Align(fairy.Center).Color(t.MutedForeground)
		if v.Alpha == "stacked" {
			info.Child(kit.Badge(T(videoTexturePrefix+"videos.stacked"), kit.Outline))
		}
		if v.ColorSpace == "Linear" {
			info.Child(kit.Badge("Linear", kit.Outline))
		}
		for _, warning := range v.Warnings {
			message := videoTextureCode("warning", warning)
			info.Child(kit.Badge("", kit.Icon(lucide.TriangleAlert), kit.WithTone(kit.ToneWarning)).
				Label(message).Tooltip(message))
		}
		rows = append(rows, fairy.Col(
			fairy.Text(v.ID).FontSize(13).Medium().Wrap(),
			fairy.Text(v.INI+" · ["+v.Section+"] "+v.Slot).FontSize(12).Color(t.MutedForeground).Wrap(),
			info,
		).Gap(4).PadXY(12, 8))
	}
	title := T(videoTexturePrefix+"videos.title") + " (" + strconv.Itoa(len(videos)) + ")"
	return kit.Collapsible("video-texture.videos", title, vt.showVideos, func(open bool) { vt.showVideos = open },
		computeAnimList(rows))
}

func (vt *videoTextureTool) keptSection(kept []tools.VideoTextureKept) *fairy.El {
	t := kit.T()
	rows := make([]*fairy.El, 0, len(kept))
	for _, k := range kept {
		reason := fairy.Text(videoTextureCode("reason", k.Reason)).FontSize(12).Color(t.MutedForeground).Wrap()
		row := fairy.Col(fairy.Text(k.Part).FontSize(12).Medium().Wrap(), reason).Gap(2).PadXY(12, 8)
		if k.Detail != "" {
			row.Child(fairy.Text(k.Detail).FontSize(12).Color(t.MutedForeground).Wrap().Selectable())
		}
		rows = append(rows, row)
	}
	title := T(videoTexturePrefix+"kept.title") + " (" + strconv.Itoa(len(kept)) + ")"
	return kit.Collapsible("video-texture.kept", title, vt.showKept, func(open bool) { vt.showKept = open },
		computeAnimList(rows))
}

func videoTextureProgressBlock(p *tools.VideoTextureProgress, idle string) *fairy.El {
	t := kit.T()
	label := idle
	status := kit.LatticeScanning
	color := t.MutedForeground
	var frac float64
	bar := kit.Progress(0).Pulse(2, 0.5)
	if p != nil {
		label = videoTextureCode("stage", p.Stage)
		switch p.Stage {
		case "analyze", "decode", "self_check":
			status = kit.LatticeScanning
		case "complete":
			status = kit.LatticeDone
			color = fairy.Color{}
		default:
			status = kit.LatticeWorking
		}
		if p.Video > 0 && p.Videos > 0 {
			label += " · " + T(videoTexturePrefix+"stage.video", "video", p.Video, "videos", p.Videos)
		}
		if p.Total > 0 {
			done := min(p.Done, p.Total)
			if p.Stage == "encode" || p.Stage == "decode" {
				label += " · " + T(videoTexturePrefix+"stage.frame", "frame", done, "frames", p.Total)
			} else if p.Video == 0 {
				label += " · " + strconv.Itoa(done) + "/" + strconv.Itoa(p.Total)
			}
			frac = min(float64(done)/float64(p.Total), 1)
			bar = kit.Progress(frac)
		}
	}
	return fairy.Col(
		kit.LatticeStatus(kit.LatticeStatusProps{
			ID:       "tools.video-texture.progress",
			Status:   status,
			Label:    label,
			Grid:     5,
			Progress: frac,
			Color:    color,
			Size:     16,
			FontSize: 12,
		}).Color(t.MutedForeground),
		bar,
	).Gap(8).Pad(12).Radius(6).Fill(t.Muted.Alpha(0.5))
}
