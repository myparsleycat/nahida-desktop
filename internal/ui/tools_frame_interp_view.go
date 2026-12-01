package ui

import (
	"strconv"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/tools"
)

func (s *Shell) frameInterpDialog(cx *fairy.Cx) {
	ft := s.tools.frameInterpDialog
	if ft == nil {
		return
	}
	t := kit.T()
	a := ft.analysis
	body := fairy.Col().Gap(16)
	switch {
	case ft.loadErr != nil:
		body.Child(xxmiAlert(lucide.TriangleAlert, true, T(frameInterpPrefix+"load_error"),
			frameInterpErrorMessage(ft.loadErr)))
	case a == nil:
		row := fairy.Row(kit.Spinner(16).Color(t.MutedForeground),
			fairy.Text(T(frameInterpPrefix+"analyzing")).FontSize(13).Color(t.MutedForeground)).
			Gap(8).Align(fairy.Center)
		body.Child(row)
		if ft.progress != nil {
			body.Child(frameInterpProgressBlock(ft.progress))
		}
	case a.Generated != nil:
		body.Child(fairy.Text(frameInterpGeneratedText(a.Generated)).FontSize(13).Wrap())
		if a.Generated.Outdated && a.Generated.Restorable {
			body.Child(xxmiAlert(lucide.Info, false, T(frameInterpPrefix+"generated.outdated_title"),
				T(frameInterpPrefix+"generated.outdated")))
		}
		body.Child(frameInterpTracks(a.Tracks))
	default:
		body.Child(frameInterpSummary(a))
		body.Child(frameInterpTracks(a.Tracks))
		if len(a.Kept) > 0 {
			body.Child(frameInterpKept(a.Kept))
		}
		if !a.CanApply {
			body.Child(fairy.Text(T(frameInterpPrefix + "nothing_to_convert")).FontSize(13).
				Color(t.MutedForeground).Wrap())
		}
	}
	if ft.busy == "apply" {
		body.Child(frameInterpProgressBlock(ft.progress))
	}

	closeLabel := T("g.close")
	closeAction := ft.requestClose
	if ft.busy == "apply" {
		closeLabel, closeAction = T("g.cancel"), ft.stop
	}
	closeDisabled := ft.busy != "" && (ft.busy != "apply" || ft.cancel == nil || ft.cancelling)
	actions := []*fairy.El{kit.Button(closeLabel, closeAction, kit.Outline, kit.Disabled(closeDisabled))}
	switch {
	case ft.loadErr != nil:
		actions = append(actions, kit.Button(T(frameInterpPrefix+"retry"), ft.retry, kit.Outline,
			kit.Icon(lucide.RefreshCw), kit.Disabled(ft.busy != "")))
		if ft.canEnableSource() {
			actions = append(actions, kit.Button(T(frameInterpPrefix+"enable_and_analyze"), ft.enableSource,
				kit.Icon(lucide.Play), kit.Loading(ft.busy == "enable"), kit.Disabled(ft.busy != "")))
		}
	case a != nil && a.Generated != nil:
		outdated := a.Generated.Outdated && a.Generated.Restorable
		restoreStyle := kit.Default
		if outdated {
			restoreStyle = kit.Outline
		}
		actions = append(actions, kit.Button(T(frameInterpPrefix+"generated.restore"), func() { ft.ask = "restore" },
			restoreStyle, kit.Icon(lucide.RotateCcw), kit.Loading(ft.busy == "restore" && !outdated),
			kit.Disabled(ft.busy != "" || !a.Generated.Restorable)))
		if outdated {
			actions = append(actions, kit.Button(T(frameInterpPrefix+"generated.reconvert"),
				func() { ft.ask = "reconvert" }, kit.Icon(lucide.RefreshCw), kit.Loading(ft.busy == "restore"),
				kit.Disabled(ft.busy != "")))
		}
	case a != nil:
		actions = append(actions, kit.Button(T(frameInterpPrefix+"apply"), ft.apply, kit.Icon(lucide.Film),
			kit.Loading(ft.busy == "apply"), kit.Disabled(ft.busy != "" || !a.CanApply)))
	}
	kit.ShowDialog(cx, kit.DialogProps{
		Title:       toolName(toolInfo{nameKey: frameInterpPrefix + "title", beta: true}),
		Description: ft.modName,
		Body:        body,
		BodyKey:     "frame-interp:" + ft.modPath,
		Width:       640,
		Actions:     actions,
		OnClose:     ft.requestClose,
		Key:         "frame-interp",
	})

	if ft.ask == "restore" || ft.ask == "reconvert" {
		question := frameInterpPrefix + "generated." + ft.ask
		reconvert := ft.ask == "reconvert"
		dismiss := func() { ft.ask = "" }
		kit.ShowDialog(cx, kit.DialogProps{
			Title:       T(question + "_title"),
			Description: T(question + "_description"),
			Actions: []*fairy.El{
				kit.Button(T("g.cancel"), dismiss, kit.Outline),
				kit.Button(T(question+"_confirm"), func() { ft.restore(reconvert) }, kit.Destructive),
			},
			OnClose: dismiss,
			Width:   480,
			Key:     "frame-interp." + ft.ask,
		})
	}
}

func frameInterpSummary(a *tools.FrameInterpAnalysis) *fairy.El {
	t := kit.T()
	item := func(label, value string) *fairy.El {
		return fairy.Col(
			fairy.Text(label).FontSize(12).Color(t.MutedForeground),
			fairy.Text(value).FontSize(14).Medium(),
		).Gap(2).Grow(1).Basis(0).MinW(0)
	}
	return fairy.Row(
		item(T(frameInterpPrefix+"summary.game"), a.Importer),
		item(T(frameInterpPrefix+"summary.tracks"), strconv.Itoa(len(a.Tracks))),
		item(T(frameInterpPrefix+"summary.kept"), strconv.Itoa(len(a.Kept))),
		item(T(frameInterpPrefix+"summary.size"), formatSize(a.SourceBytes)+" → "+formatSize(a.OutputBytes)),
	).Gap(12).Pad(12).Radius(6).Fill(t.Muted.Alpha(0.5))
}

func frameInterpSection(title string, rows ...*fairy.El) *fairy.El {
	t := kit.T()
	list := fairy.Col().Border(1, t.Border).Radius(6)
	for index, row := range rows {
		if index > 0 {
			row.BorderEdges(1, 0, 0, 0, t.Border)
		}
		list.Child(row)
	}
	return fairy.Col(fairy.Text(title).FontSize(13).Medium(), list).Gap(8)
}

func frameInterpTracks(tracks []tools.FrameInterpTrack) *fairy.El {
	t := kit.T()
	title := T(frameInterpPrefix + "tracks.title")
	if len(tracks) == 0 {
		return fairy.Col(fairy.Text(title).FontSize(13).Medium(),
			fairy.Text(T(frameInterpPrefix+"tracks.empty")).FontSize(12).Color(t.MutedForeground)).Gap(8)
	}
	rows := make([]*fairy.El, 0, len(tracks))
	for _, track := range tracks {
		info := fairy.Row(
			fairy.Text(T(frameInterpPrefix+"tracks.frames", "frames", track.Frames)).FontSize(12),
			fairy.Text(T(frameInterpPrefix+"tracks.vertices", "moving", track.Moving, "total", track.Vertices)).
				FontSize(12),
		).Gap(12).Color(t.MutedForeground)
		for _, warning := range track.Warnings {
			info.Child(kit.Badge(frameInterpCode("warning", warning), kit.Outline, kit.WithTone(kit.ToneWarning)))
		}
		rows = append(rows, fairy.Col(
			fairy.Row(
				fairy.Text(track.Component).FontSize(13).Medium().Ellipsis().MinW(0),
				fairy.Text(track.INI).FontSize(12).Color(t.MutedForeground).Ellipsis().MinW(0),
			).Gap(8).Align(fairy.Center),
			info.Wrap().RowGap(4),
		).Gap(4).PadXY(12, 8))
	}
	return frameInterpSection(title, rows...)
}

func frameInterpKept(kept []tools.FrameInterpKept) *fairy.El {
	t := kit.T()
	rows := make([]*fairy.El, 0, len(kept))
	for _, k := range kept {
		reason := fairy.Text(frameInterpCode("reason", k.Reason)).FontSize(12).Color(t.MutedForeground).Wrap()
		row := fairy.Col(fairy.Text(k.Part).FontSize(12).Medium().Wrap(), reason).Gap(2).PadXY(12, 8)
		if k.Detail != "" {
			row.Tooltip(k.Detail)
		}
		rows = append(rows, row)
	}
	return frameInterpSection(T(frameInterpPrefix+"kept.title"), rows...)
}

func frameInterpProgressBlock(p *tools.FrameInterpProgress) *fairy.El {
	t := kit.T()
	label := T(frameInterpPrefix + "stage.start")
	bar := kit.Progress(0).Pulse(2, 0.5)
	if p != nil {
		label = frameInterpCode("stage", p.Stage)
		fraction := 0.0
		if p.Total > 0 {
			label += " " + strconv.Itoa(min(p.Done, p.Total)) + "/" + strconv.Itoa(p.Total)
			fraction = min(float64(p.Done)/float64(p.Total), 1)
			bar = kit.Progress(fraction)
		}
		// An analysis stage covers one candidate mesh; the bar spans them all.
		if p.Tracks > 0 {
			label += " · " + T(frameInterpPrefix+"stage.track", "track", p.Track, "tracks", p.Tracks)
			bar = kit.Progress((float64(p.Track-1) + fraction) / float64(p.Tracks))
		}
	}
	return fairy.Col(fairy.Text(strings.TrimSpace(label)).FontSize(12).Color(t.MutedForeground), bar).
		Gap(8).Pad(12).Radius(6).Fill(t.Muted.Alpha(0.5))
}
