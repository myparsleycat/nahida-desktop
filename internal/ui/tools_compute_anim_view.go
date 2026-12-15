package ui

import (
	"slices"
	"strconv"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/tools"
	"nahida.live/desktop/internal/tools/computeanim"
)

func (s *Shell) computeAnimDialog(cx *fairy.Cx) {
	ft := s.tools.computeAnimDialog
	if ft == nil {
		return
	}
	a, busy := ft.analysis, ft.busy()
	loadCode := ft.loadErrorCode()
	loadNotice := slices.Contains(computeAnimNoticeCodes, loadCode)
	body := fairy.Col().Gap(16)
	if ft.created {
		body.Child(xxmiAlert(lucide.CircleCheck, false, "", T(computeAnimPrefix+"created")))
	}
	if ft.run != nil {
		body.Child(computeAnimProgressBlock(ft.run.progress, T(computeAnimPrefix+"stage.start")))
	}
	switch {
	case loadNotice:
		body.Child(xxmiAlert(lucide.Info, false, "", computeAnimErrorMessage(ft.loadErr)))
	case ft.loadErr != nil:
		body.Child(xxmiAlert(lucide.TriangleAlert, true, T(computeAnimPrefix+"load_error"),
			computeAnimErrorMessage(ft.loadErr)))
	case a == nil:
		body.Child(computeAnimProgressBlock(ft.progress, T(computeAnimPrefix+"analyzing")))
	case a.Generated != nil:
		body.Child(computeAnimGenerated(a.Generated))
		if a.Generated.Outdated && a.Generated.Restorable {
			body.Child(xxmiAlert(lucide.Info, false, T(computeAnimPrefix+"generated.outdated_title"),
				T(computeAnimPrefix+"generated.outdated")))
		}
		if len(a.Tracks) > 0 {
			body.Child(ft.tracksSection(a.Tracks))
		}
	case !a.CanApply:
		body.Child(xxmiAlert(lucide.Info, false, "", T(computeAnimPrefix+"nothing_to_convert")))
		body.Child(ft.keptSection(a.Kept))
	default:
		body.Child(computeAnimPlan(a))
		body.Child(ft.tracksSection(a.Tracks))
		if len(a.Kept) > 0 {
			body.Child(ft.keptSection(a.Kept))
		}
	}

	closeLabel := T("g.close")
	closeAction := ft.requestClose
	closeDisabled := busy != ""
	if ft.run != nil && ft.run.cancel != nil {
		closeLabel, closeAction = T(computeAnimPrefix+"stop"), ft.run.stop
		closeDisabled = ft.run.cancelling
	}
	actions := []*fairy.El{kit.Button(closeLabel, closeAction, kit.Ghost, kit.Disabled(closeDisabled))}
	switch {
	case ft.loadErr != nil:
		switch {
		case ft.canEnableSource(loadCode):
			actions = append(actions, kit.Button(T(computeAnimPrefix+"enable_and_analyze"), ft.enableSource,
				kit.Icon(lucide.Play), kit.Loading(busy == "enable"), kit.Disabled(busy != "")))
		case !loadNotice || loadCode == computeanim.ErrorUnsupportedINI || loadCode == computeanim.ErrorSourceCompressed:
			actions = append(actions, kit.Button(T(computeAnimPrefix+"retry"), ft.retry, kit.Ghost,
				kit.Icon(lucide.RefreshCw), kit.Disabled(busy != "")))
		}
	case a != nil && a.Generated != nil:
		outdated := a.Generated.Outdated && a.Generated.Restorable
		actions = append(actions, kit.Button(T(computeAnimPrefix+"generated.restore"), func() { ft.ask = "restore" },
			kit.Ghost, kit.Icon(lucide.RotateCcw), kit.Loading(busy == "restore" && !outdated),
			kit.Disabled(busy != "" || !a.Generated.Restorable)))
		if outdated {
			actions = append(actions, kit.Button(T(computeAnimPrefix+"generated.reconvert"),
				func() { ft.ask = "reconvert" }, kit.Icon(lucide.RefreshCw), kit.Loading(busy == "reconvert"),
				kit.Disabled(busy != "")))
		}
	case a != nil && a.CanApply:
		actions = append(actions, kit.Button(T(computeAnimPrefix+"apply"), ft.apply, kit.Icon(lucide.Film),
			kit.Loading(busy == "apply"), kit.Disabled(busy != "")))
	}
	kit.ShowDialog(cx, kit.DialogProps{
		Title:           toolName(toolInfo{nameKey: computeAnimPrefix + "title", beta: true}),
		Description:     ft.modName,
		Body:            body,
		BodyKey:         "compute-anim:" + ft.modPath,
		Width:           640,
		Actions:         actions,
		OnClose:         ft.requestClose,
		HideCloseButton: busy != "",
		Key:             "compute-anim",
	})

	if ft.ask == "restore" || ft.ask == "reconvert" {
		question := computeAnimPrefix + "generated." + ft.ask
		reconvert := ft.ask == "reconvert"
		dismiss := func() { ft.ask = "" }
		kit.ShowDialog(cx, kit.DialogProps{
			Title:       T(question + "_title"),
			Description: T(question + "_description"),
			Actions: []*fairy.El{
				kit.Button(T("g.cancel"), dismiss, kit.Ghost),
				kit.Button(T(question+"_confirm"), func() { ft.restore(reconvert) }, kit.Destructive),
			},
			OnClose: dismiss,
			Width:   480,
			Key:     "compute-anim." + ft.ask,
		})
	}
}

// computeAnimPlan states what converting the analyzed mod does.
func computeAnimPlan(a *tools.ComputeAnimAnalysis) *fairy.El {
	t := kit.T()
	plan := fairy.Col(
		fairy.Text(T(computeAnimPrefix+"plan.convert", "count", len(a.Tracks))).FontSize(14).Medium().Wrap(),
	).Gap(4).Pad(12).Radius(6).Fill(t.Muted.Alpha(0.5))
	if len(a.Kept) > 0 {
		plan.Child(fairy.Text(T(computeAnimPrefix+"plan.partial", "count", len(a.Kept))).FontSize(13).Wrap())
	}
	return plan.Child(fairy.Text(T(computeAnimPrefix+"plan.effect", "size", formatSize(a.OutputBytes))).
		FontSize(13).Color(t.MutedForeground).Wrap())
}

func computeAnimGenerated(g *computeanim.Generated) *fairy.El {
	t := kit.T()
	info := fairy.Col(fairy.Text(computeAnimGeneratedText(g)).FontSize(13).Wrap()).Gap(4)
	if g.Source != "" {
		label := "generated.source_label"
		if !g.Restorable && !g.Overlap {
			label = "generated.expected_source_label"
		}
		info.Child(fairy.Row(
			fairy.Text(T(computeAnimPrefix+label)).FontSize(12).Color(t.MutedForeground).Shrink(0),
			fairy.Text(g.Source).FontSize(12).Color(t.MutedForeground).Wrap().Selectable().Grow(1).MinW(0),
		).Gap(8))
	}
	return info
}

func computeAnimList(rows []*fairy.El) *fairy.El {
	t := kit.T()
	list := fairy.Col().Border(1, t.Border).Radius(6)
	for index, row := range rows {
		if index > 0 {
			row.BorderEdges(1, 0, 0, 0, t.Border)
		}
		list.Child(row)
	}
	return list
}

func (ft *computeAnimTool) tracksSection(tracks []tools.ComputeAnimTrack) *fairy.El {
	t := kit.T()
	rows := make([]*fairy.El, 0, len(tracks))
	for _, track := range tracks {
		info := fairy.Row(
			fairy.Text(T(computeAnimPrefix+"tracks.frames", "frames", track.Frames)).FontSize(12),
		).Gap(12).Color(t.MutedForeground)
		if track.Intervals > 0 {
			info.Child(fairy.Text(T(computeAnimPrefix+"tracks.intervals", "intervals", track.Intervals,
				"moving", track.Moving)).FontSize(12))
		} else {
			info.Child(fairy.Text(T(computeAnimPrefix+"tracks.vertices", "moving", track.Moving,
				"total", track.Vertices)).FontSize(12))
		}
		for _, warning := range track.Warnings {
			badge := kit.Badge(computeAnimCode("warning", warning), kit.Outline, kit.WithTone(kit.ToneWarning))
			if detail := computeAnimCode("warning_detail", warning); detail != warning {
				badge.Tooltip(detail)
			}
			info.Child(badge)
		}
		row := fairy.Col(
			fairy.Row(
				fairy.Text(track.Component).FontSize(13).Medium().Ellipsis().MinW(0),
				fairy.Text(track.INI).FontSize(12).Color(t.MutedForeground).Ellipsis().MinW(0),
			).Gap(8).Align(fairy.Center),
			info.Wrap().RowGap(4),
		).Gap(4).PadXY(12, 8)
		for _, r := range track.Ranges {
			moving := strconv.Itoa(r.MinMoving)
			if r.MaxMoving != r.MinMoving {
				moving += "–" + strconv.Itoa(r.MaxMoving)
			}
			label := "tracks.individual"
			if r.Shared {
				label = "tracks.shared"
			}
			row.Child(fairy.Text(T(computeAnimPrefix+label, "start", r.Start, "end", r.End,
				"intervals", r.End-r.Start, "moving", moving)).FontSize(12).Color(t.MutedForeground).Wrap())
		}
		rows = append(rows, row)
	}
	title := T(computeAnimPrefix+"tracks.title") + " (" + strconv.Itoa(len(tracks)) + ")"
	return kit.Collapsible("compute-anim.tracks", title, ft.showTracks, func(open bool) { ft.showTracks = open },
		computeAnimList(rows))
}

func (ft *computeAnimTool) keptSection(kept []tools.ComputeAnimKept) *fairy.El {
	t := kit.T()
	rows := make([]*fairy.El, 0, len(kept))
	for _, k := range kept {
		reason := fairy.Text(computeAnimCode("reason", k.Reason)).FontSize(12).Color(t.MutedForeground).Wrap()
		row := fairy.Col(fairy.Text(k.Part).FontSize(12).Medium().Wrap(), reason).Gap(2).PadXY(12, 8)
		if k.Detail != "" {
			row.Tooltip(k.Detail)
		}
		rows = append(rows, row)
	}
	title := T(computeAnimPrefix+"kept.title") + " (" + strconv.Itoa(len(kept)) + ")"
	return kit.Collapsible("compute-anim.kept", title, ft.showKept, func(open bool) { ft.showKept = open },
		computeAnimList(rows))
}

// computeAnimProgressBlock shows p, or idle while no progress event arrived yet.
func computeAnimProgressBlock(p *tools.ComputeAnimProgress, idle string) *fairy.El {
	t := kit.T()
	label := idle
	status := kit.LatticeScanning
	color := t.MutedForeground
	var frac float64
	bar := kit.Progress(0).Pulse(2, 0.5)
	if p != nil {
		label = computeAnimCode("stage", p.Stage)
		switch p.Stage {
		case "analyze", "read", "verify_attributes", "self_check":
			status = kit.LatticeScanning
		case "complete":
			status = kit.LatticeDone
			color = fairy.Color{}
		default:
			status = kit.LatticeWorking
		}
		fraction := 0.0
		if p.Total > 0 {
			label += " " + strconv.Itoa(min(p.Done, p.Total)) + "/" + strconv.Itoa(p.Total)
			fraction = min(float64(p.Done)/float64(p.Total), 1)
			frac = fraction
			bar = kit.Progress(fraction)
		}
		// An analysis stage covers one candidate mesh; the bar spans them all.
		if p.Tracks > 0 {
			label += " · " + T(computeAnimPrefix+"stage.track", "track", p.Track, "tracks", p.Tracks)
			frac = min(max((float64(p.Track-1)+fraction)/float64(p.Tracks), 0), 1)
			bar = kit.Progress(frac)
		}
	}
	return fairy.Col(
		kit.LatticeStatus(kit.LatticeStatusProps{
			ID:       "tools.compute-anim.progress",
			Status:   status,
			Label:    strings.TrimSpace(label),
			Grid:     5,
			Progress: frac,
			Color:    color,
			Size:     16,
			FontSize: 12,
		}).Color(t.MutedForeground),
		bar,
	).Gap(8).Pad(12).Radius(6).Fill(t.Muted.Alpha(0.5))
}
