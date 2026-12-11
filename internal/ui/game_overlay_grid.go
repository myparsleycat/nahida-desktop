package ui

import (
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/kit"
	"github.com/myparsleycat/fairy/motion"

	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/setting"
)

const (
	gameOverlayCardW   float32 = 200
	gameOverlayCardH   float32 = 248
	gameOverlayCardGap float32 = 10
)

// modGridView reports whether the mods show as preview cards rather than rows.
func (o *GameOverlay) modGridView() bool {
	s := o.app
	return !s.settingsLoaded(setting.KeyGeneralGameOverlayModView) ||
		s.stringSetting(setting.KeyGeneralGameOverlayModView) != "list"
}

// modViewKey names the list or grid of the selected folder, so another folder starts at the top.
func (o *GameOverlay) modViewKey() string {
	if o.modGridView() {
		return "game-overlay.grid:" + o.mods.group
	}
	return "game-overlay.mods:" + o.mods.group
}

// modViewControls are the sort and view controls of the main window's mod header.
func (o *GameOverlay) modViewControls() *fairy.El {
	grid := o.modGridView()
	next, viewIcon, viewLabel := "grid", lucide.LayoutGrid, T("page.mod.view.grid")
	if grid {
		next, viewIcon, viewLabel = "list", lucide.List, T("page.mod.view.list")
	}
	return fairy.Row(
		modSortMenu("game-overlay.sort", &o.prefs.sortType, &o.prefs.sortDesc),
		kit.IconButton(viewIcon, func() {
			o.app.saveSetting(setting.KeyGeneralGameOverlayModView, next, &o.toasts)
		}, kit.Tooltip(viewLabel)).Label(viewLabel),
	).Gap(4).Align(fairy.Center).Shrink(0)
}

func (o *GameOverlay) modGrid(mods []mod.ModInfo) *fairy.El {
	if m := &o.mods; m.listing != m.cardShownListing {
		m.cardShownListing = m.listing
		pruneCardShown(m.cardShown, m.listing)
	}
	return fairy.VirtualGrid(len(mods), gameOverlayCardW, gameOverlayCardH, gameOverlayCardGap,
		func(i int) *fairy.El { return o.modCard(mods[i]) }).GridFill().Key(o.modViewKey()).PadEdges(0, 12, 12, 12)
}

// modCard is a mod of the grid: its preview over its blurred backdrop, and its name with the toggles button.
// Video previews show as an icon, since the preview players belong to the main window.
func (o *GameOverlay) modCard(info mod.ModInfo) *fairy.El {
	t := kit.T()
	s := o.app
	missing := missingDependencies(info)
	busy := s.modOperations.toggling[info.Path] != ""
	tint := modTint(t.Dark, info.IsEnabled, len(missing) > 0)

	fallback := fairy.Icon(lucide.Image).Size(32, 32).Color(t.MutedForeground.Alpha(0.5))
	var shown cardPreview
	content := fallback
	switch {
	case imagePreview(info.Preview) != nil:
		shown = s.heldCardPreview(info, &o.mods.cardShown)
		content = s.previewImage(info, shown, fallback)
	case info.Preview != nil && isPreviewVideo(*info.Preview):
		content = fairy.Icon(lucide.Film).Size(32, 32).Color(t.MutedForeground)
	}
	preview := fairy.Box(content).Grow(1).MinH(0).WFull().Center().Radius(4).Clip()

	title := fairy.Row().H(32).Shrink(0).Gap(4).Align(fairy.Center).PadEdges(0, 0, 0, 4)
	if o.isModActive(info.Path) {
		title.Child(fairy.Box().Size(7, 7).Radius(4).Fill(t.Success).Shrink(0).
			Tooltip(T("gameOverlay.active.badge")))
	}
	if len(missing) > 0 {
		title.Child(fairy.Icon(lucide.TriangleAlert).Size(14, 14).Shrink(0).Color(t.Destructive).
			Tooltip(T("page.mod.dialog.missing-dependencies.badge") + "\n" + strings.Join(missing, ", ")))
	}
	title.Child(fairy.Text(info.Name).FontSize(13).LineHeight(18).Medium().Ellipsis().Grow(1).MinW(0).
		TooltipWhenTruncated())
	if busy {
		title.Child(kit.Spinner(16))
	}
	if len(modToggles(info)) > 0 {
		title.Child(kit.IconButton(lucide.SlidersHorizontal, func() { o.openToggles(info) }, kit.Ghost, kit.Small,
			kit.Tooltip(T("gameOverlay.mods.toggles"))).Label(T("gameOverlay.mods.toggles")))
	}

	card := fairy.Col().Child(modCardBackdrop(shown), preview, title).Key("game-overlay.card:" + info.Path).
		WFull().HFull().Pad(4).Gap(4).Radius(6).Clip().Fill(tint).
		HoverFill(tint.Mix(pick(t.Dark, fairy.Hex(0xffffff), fairy.Hex(0x000000)), 0.1)).Animate(motion.Fast).
		Cursor(fairy.CursorPointer).Focusable().Label(info.Name).Checked(info.IsEnabled).
		OnClick(func() { o.toggleMod(info, o.win.Mods()&keyboard.ModCtrl != 0) }).
		OnKey(func(k keyboard.KeyEvent) bool { return o.modKey(info, k) })
	if busy {
		card.Cursor(fairy.CursorWait)
	}
	return card
}
