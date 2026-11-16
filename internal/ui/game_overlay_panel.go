package ui

import (
	"slices"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/setting"
)

const (
	gameOverlayPanelMargin float32 = 16
	gameOverlayPanelMinW   float32 = 560
	gameOverlayPanelMinH   float32 = 420
	gameOverlayPanelMaxW   float32 = 1280
	gameOverlayPanelMaxH   float32 = 860
	// gameOverlayPlaceMax is the stored position's scale: thousandths of the free space left of and above the panel.
	gameOverlayPlaceMax = 1000
	gameOverlayEdge     = 6
	gameOverlayGrip     = 16
)

var (
	gameOverlayPanelKeys = []string{
		setting.KeyGeneralGameOverlayPanelX, setting.KeyGeneralGameOverlayPanelY,
		setting.KeyGeneralGameOverlayPanelWidth, setting.KeyGeneralGameOverlayPanelHeight,
	}
	// gameOverlayPreloadKeys are read as the panel opens, so it first draws with them.
	gameOverlayPreloadKeys = append(slices.Clone(gameOverlayPanelKeys),
		setting.KeyGeneralGameOverlayModView, setting.KeyModSidebarLayout,
		setting.KeyGeneralNameSortPolicy, setting.KeyModSidebarSearchParents)
)

type overlayRect struct{ x, y, w, h float32 }

// overlayPanelDrag is a move or resize of the panel in progress: the panel when it started and its current place.
type overlayPanelDrag struct {
	from, now overlayRect
}

// panelRect places the panel in a window of w×h: the stored size, or a share of the window, and the stored
// position, both kept inside the window.
func (o *GameOverlay) panelRect(w, h float32) overlayRect {
	if d := o.panelDrag; d != nil {
		return clampRect(d.now, w, h)
	}
	s := o.shell
	loaded := s.settingsLoaded(gameOverlayPanelKeys...)
	r := overlayRect{
		w: min(max(w*0.8, gameOverlayPanelMinW), gameOverlayPanelMaxW),
		h: min(max(h*0.8, gameOverlayPanelMinH), gameOverlayPanelMaxH),
	}
	px, py := float32(gameOverlayPlaceMax)/2, float32(gameOverlayPlaceMax)/2
	if loaded {
		if v := s.intSetting(setting.KeyGeneralGameOverlayPanelWidth); v > 0 {
			r.w = float32(v)
		}
		if v := s.intSetting(setting.KeyGeneralGameOverlayPanelHeight); v > 0 {
			r.h = float32(v)
		}
		px = float32(s.intSetting(setting.KeyGeneralGameOverlayPanelX))
		py = float32(s.intSetting(setting.KeyGeneralGameOverlayPanelY))
	}
	r.w, r.h = clampPanelSize(r.w, w, gameOverlayPanelMinW), clampPanelSize(r.h, h, gameOverlayPanelMinH)
	r.x = gameOverlayPanelMargin + max(w-2*gameOverlayPanelMargin-r.w, 0)*px/gameOverlayPlaceMax
	r.y = gameOverlayPanelMargin + max(h-2*gameOverlayPanelMargin-r.h, 0)*py/gameOverlayPlaceMax
	return r
}

// clampPanelSize keeps a panel side inside the window, and at least minimum where the window has room for it.
func clampPanelSize(size, window, minimum float32) float32 {
	room := max(window-2*gameOverlayPanelMargin, 1)
	return min(max(size, minimum), room)
}

func clampRect(r overlayRect, w, h float32) overlayRect {
	r.w, r.h = clampPanelSize(r.w, w, gameOverlayPanelMinW), clampPanelSize(r.h, h, gameOverlayPanelMinH)
	r.x = min(max(r.x, gameOverlayPanelMargin), max(w-gameOverlayPanelMargin-r.w, gameOverlayPanelMargin))
	r.y = min(max(r.y, gameOverlayPanelMargin), max(h-gameOverlayPanelMargin-r.h, gameOverlayPanelMargin))
	return r
}

// dragPanel moves the panel, or with edges resizes it by its right edge, bottom edge or both.
func (o *GameOverlay) dragPanel(e fairy.DragEvent, moveX, moveY, sizeW, sizeH bool) bool {
	w, h := o.winW, o.winH
	switch e.Phase {
	case fairy.DragStart:
		r := o.panelRect(w, h)
		o.panelDrag = &overlayPanelDrag{from: r, now: r}
		return false
	case fairy.DragMove:
		d := o.panelDrag
		if d == nil {
			return false
		}
		r := d.from
		if moveX {
			r.x += e.DX
		}
		if moveY {
			r.y += e.DY
		}
		if sizeW {
			r.w = min(max(r.w+e.DX, gameOverlayPanelMinW), w-gameOverlayPanelMargin-r.x)
		}
		if sizeH {
			r.h = min(max(r.h+e.DY, gameOverlayPanelMinH), h-gameOverlayPanelMargin-r.y)
		}
		next := clampRect(r, w, h)
		changed := d.now != next
		d.now = next
		return changed
	case fairy.DragEnd:
		d := o.panelDrag
		o.panelDrag = nil
		if d == nil {
			return false
		}
		if !e.Canceled {
			o.savePanelRect(d.now, w, h, sizeW || sizeH)
		}
		return true
	}
	return false
}

// savePanelRect stores the panel's place as shares of the free space, which keeps it in place across game
// resolutions, and its size when it was resized.
func (o *GameOverlay) savePanelRect(r overlayRect, w, h float32, sized bool) {
	place := func(at, size, window float32) int {
		free := window - 2*gameOverlayPanelMargin - size
		if free <= 0 {
			return gameOverlayPlaceMax / 2
		}
		return int(min(max((at-gameOverlayPanelMargin)/free, 0), 1)*gameOverlayPlaceMax + 0.5)
	}
	s := o.shell
	set := func(key string, value int) {
		if !s.settingsLoaded(key) || s.intSetting(key) != value {
			s.saveSetting(key, value, &o.toasts)
		}
	}
	if sized {
		set(setting.KeyGeneralGameOverlayPanelWidth, int(r.w+0.5))
		set(setting.KeyGeneralGameOverlayPanelHeight, int(r.h+0.5))
	}
	set(setting.KeyGeneralGameOverlayPanelX, place(r.x, r.w, w))
	set(setting.KeyGeneralGameOverlayPanelY, place(r.y, r.h, h))
}

// resizeHandles are strips along the right and bottom edges of the panel at r and a grip at its corner, outside
// the panel so they do not cover its scroll bars. The game draws only the cursors of the overlay protocol, which
// has no diagonal one, so the corner shows a grip instead.
func (o *GameOverlay) resizeHandles(r overlayRect) []*fairy.El {
	t := kit.T()
	label := T("gameOverlay.panel.resize")
	// The handles sit on the scrim, which closes the panel on click, so a press without a drag stops here.
	noClick := func() {}
	right := fairy.Box().Key("game-overlay.resize-right").Left(r.x+r.w).Top(r.y).Size(gameOverlayEdge, r.h).
		Cursor(fairy.CursorResizeEW).Label(label).OnClick(noClick).
		OnDrag(func(e fairy.DragEvent) bool { return o.dragPanel(e, false, false, true, false) })
	bottom := fairy.Box().Key("game-overlay.resize-bottom").Left(r.x).Top(r.y+r.h).Size(r.w, gameOverlayEdge).
		Cursor(fairy.CursorResizeNS).Label(label).OnClick(noClick).
		OnDrag(func(e fairy.DragEvent) bool { return o.dragPanel(e, false, false, false, true) })
	corner := fairy.Box(fairy.Icon(lucide.GripHorizontal).Size(12, 12).Color(t.MutedForeground)).
		Key("game-overlay.resize-corner").Left(r.x+r.w).Top(r.y+r.h).
		Size(gameOverlayGrip, gameOverlayGrip).Center().Label(label).OnClick(noClick).
		OnDrag(func(e fairy.DragEvent) bool { return o.dragPanel(e, false, false, true, true) })
	return []*fairy.El{right, bottom, corner}
}
