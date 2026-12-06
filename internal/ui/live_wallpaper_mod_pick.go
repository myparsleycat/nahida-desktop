package ui

import (
	"slices"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/platform"
)

func (p *liveWallpaperTool) showModSource(cx *fairy.Cx, s *Shell) {
	if !p.modSourceOpen {
		return
	}
	close := func() { p.modSourceOpen = false }
	const source = "components.path-selector-dialog."
	body := fairy.Row(
		pathSourceChoice(lucide.Grid3x3, T(source+"mod_manager.title"), s.deps.Mod == nil, func() {
			close()
			p.pickingMod, p.pickedMods = true, nil
			s.navigate(RouteMod)
		}, T(wallpaperText+"pick_library")),
		pathSourceChoice(lucide.FolderOpen, T(source+"explorer.title"), s.deps.Dialog == nil, func() {
			close()
			p.pickModFolder(s)
		}, T(wallpaperText+"pick_folder")),
	).Gap(12).PadXY(0, 16)
	kit.ShowDialog(cx, kit.DialogProps{
		Title:           T(wallpaperText + "add"),
		Body:            body,
		Width:           384,
		Actions:         []*fairy.El{kit.Button(T("g.cancel"), close, kit.Ghost)},
		OnClose:         close,
		HideCloseButton: true,
		Key:             "wallpaper.mod-source",
	})
}

func (p *liveWallpaperTool) pickedModIndex(path string) int {
	return slices.IndexFunc(p.pickedMods, func(selected string) bool {
		return platform.SamePathFold(path, selected)
	})
}

func (p *liveWallpaperTool) togglePickedMod(path string) {
	if index := p.pickedModIndex(path); index >= 0 {
		p.pickedMods = slices.Delete(p.pickedMods, index, index+1)
	} else if path != "" && len(p.pickedMods) < maxWallpaperLayers-len(p.preset.Scene.Layers) {
		p.pickedMods = append(p.pickedMods, path)
	}
}

func (s *Shell) wallpaperModSelectionBar() *fairy.El {
	t := kit.T()
	p := &s.tools.wallpaper
	downloading := slices.ContainsFunc(p.pickedMods, s.isModDownloading)
	limit := maxWallpaperLayers - len(p.preset.Scene.Layers)
	status := T(wallpaperText + "pick_hint")
	switch {
	case downloading:
		status = T(wallpaperText + "pick_downloading")
	case s.isNteGame():
		status = T(wallpaperText + "pick_unsupported")
	case len(p.pickedMods) >= limit:
		status = T(wallpaperText+"pick_limit", "limit", maxWallpaperLayers)
	}
	items := make([]kit.MenuItem, 0, len(p.pickedMods))
	for _, path := range p.pickedMods {
		items = append(items, kit.MenuItem{
			Label: modname.DisplayName(path), Icon: lucide.X,
			OnClick: func() { p.togglePickedMod(path) },
		})
	}
	selection := kit.DropdownMenu("wallpaper.picked-mods", kit.Button(
		T(wallpaperText+"pick_count", "count", len(items)), nil, kit.Ghost, kit.Small,
		kit.Icon(lucide.ChevronDown), kit.Disabled(len(items) == 0),
	), items)
	return fairy.Row(
		fairy.Col(
			fairy.Text(T(wallpaperText+"add")).SemiBold(),
			fairy.Text(status).FontSize(12).Color(t.MutedForeground).Ellipsis().TooltipWhenTruncated(),
		).Gap(2).MinW(0).Grow(1),
		selection,
		kit.Button(T("g.cancel"), func() { s.finishWallpaperModPick(false) }, kit.Ghost, kit.Small),
		kit.Button(T("g.confirm"), func() { s.finishWallpaperModPick(true) }, kit.Default, kit.Small,
			kit.Disabled(len(items) == 0 || downloading)),
	).Gap(8).Align(fairy.Center).PadXY(12, 8).Shrink(0).Fill(t.Muted)
}

func (s *Shell) finishWallpaperModPick(add bool) {
	p := &s.tools.wallpaper
	if add && (len(p.pickedMods) == 0 || slices.ContainsFunc(p.pickedMods, s.isModDownloading)) {
		return
	}
	paths := p.pickedMods
	p.pickingMod, p.pickedMods = false, nil
	if !s.travel(s.router.Back) || s.router.Current() != RouteTools || s.tools.active != toolWallpaper {
		s.navigatePath(string(RouteTools) + "/" + string(toolWallpaper))
	}
	if add {
		p.addLayers(s, paths)
	}
}

func (s *Shell) wallpaperModTile(tile *fairy.El, info mod.ModInfo) *fairy.El {
	p := &s.tools.wallpaper
	selected := p.pickedModIndex(info.Path) >= 0
	full := len(p.pickedMods) >= maxWallpaperLayers-len(p.preset.Scene.Layers)
	tile.Checked(selected).Selected(selected).Disabled(s.isNteGame() || (full && !selected))
	if selected {
		tile.Ring(2, kit.T().Primary)
	}
	return tile
}
