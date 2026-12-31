package ui

import (
	"context"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/mod"
)

// overlayPresets is the presets tab: the game's mod presets.
type overlayPresets struct {
	items   []mod.Preset
	loaded  bool
	loadErr error
	seq     int
	// busy is the ID of the preset being applied.
	busy string
}

func (o *GameOverlay) PresetsChanged() {
	if o.panel && (o.tab == gameOverlayTabPresets || o.presets.loaded) {
		o.loadPresets()
	}
}

func (o *GameOverlay) loadPresets() {
	if o.game == nil {
		return
	}
	p := &o.presets
	p.seq++
	p.loadErr = nil
	seq, game := p.seq, o.game.ID
	o.backgroundRead(func(ctx context.Context) {
		presets, err := o.app.deps.Mod.GetPresets(ctx, game)
		o.post(func() {
			if seq != p.seq {
				return
			}
			if err != nil {
				p.loadErr = err
				o.report(err, "read-presets", nil)
				o.toasts.Show(kit.ToastError, T("gameOverlay.presets.readFailed"), "")
				return
			}
			p.items, p.loaded, p.loadErr = presets, true, nil
		})
	})
}

func (o *GameOverlay) applyPreset(preset mod.Preset) {
	p := &o.presets
	if p.busy != "" {
		return
	}
	p.busy = preset.ID
	o.background(func(ctx context.Context) {
		result, err := o.app.deps.Mod.ApplyPreset(ctx, preset.ID)
		fairy.Go(func() {
			p.busy = ""
			if main := o.app.main; main != nil {
				main.scheduleModRefresh(false)
			}
			if o.ctx.Err() != nil {
				return
			}
			if err != nil {
				o.report(err, "apply-preset", map[string]any{"presetId": preset.ID, "preset": preset.Name})
				o.toasts.Show(kit.ToastError, presetApplyError(err), "")
				return
			}
			showPresetApplyResult(&o.toasts, result)
			if len(result.Applied)+len(result.Failed) > 0 {
				o.modsNeedReload()
			}
			o.loadCharacters(true)
		})
	})
}

func (o *GameOverlay) presetsView() *fairy.El {
	t := kit.T()
	p := &o.presets
	switch {
	case !p.loaded && p.loadErr != nil:
		return fairy.Col(
			fairy.Text(T("gameOverlay.presets.readFailed")).FontSize(13).LineHeight(18).Color(t.Destructive).
				Wrap().TextAlign(fairy.TextCenter),
			kit.Button(T("g.retry"), o.loadPresets, kit.Ghost, kit.Small, kit.Icon(lucide.RefreshCw)),
		).Grow(1).Center().Gap(10).Pad(16)
	case !p.loaded:
		return fairy.Box(kit.Spinner(20)).Grow(1).Center()
	case len(p.items) == 0:
		return emptyState(T("gameOverlay.presets.empty"))
	}
	list := fairy.Col().Gap(6).Pad(12)
	for _, preset := range p.items {
		text := fairy.Col(fairy.Text(preset.Name).FontSize(13).LineHeight(18).Medium().Ellipsis().MinW(0).
			TooltipWhenTruncated()).Grow(1).MinW(0).Gap(2)
		if preset.Description != nil && *preset.Description != "" {
			text.Child(fairy.Text(*preset.Description).FontSize(12).LineHeight(16).Color(t.MutedForeground).
				Ellipsis().MinW(0).TooltipWhenTruncated())
		}
		row := fairy.Row(text).Key("game-overlay.preset:"+preset.ID).PadXY(12, 8).Gap(10).Align(fairy.Center).
			Radius(8).Border(1, t.Border)
		if preset.IsLegacy {
			row.Child(kit.Badge(T("gameOverlay.presets.legacy"), kit.Outline))
		}
		row.Child(kit.Button(T("g.apply"), func() { o.applyPreset(preset) }, kit.Ghost, kit.Small,
			kit.Disabled(preset.IsLegacy || p.busy != "" && p.busy != preset.ID), kit.Loading(p.busy == preset.ID)))
		list.Child(row)
	}
	return list.ScrollY()
}
