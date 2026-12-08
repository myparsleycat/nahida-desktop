package ui

import (
	"context"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
)

const (
	gameOverlayFolderSearchKey         = "game-overlay.folder-search"
	gameOverlayFoldersKey              = "game-overlay.folders"
	gameOverlaySidebarW        float32 = 248
)

// overlayPrefs are the overlay's sort and filter choices, which outlive a change of game.
type overlayPrefs struct {
	folderSort string
	folderDesc bool
	hideEmpty  bool
	sortType   string
	sortDesc   bool
}

// newOverlayPrefs starts from the main window's mod screen choices.
func (s *Shell) newOverlayPrefs() overlayPrefs {
	m := &s.mods
	return overlayPrefs{
		folderSort: m.folderSort, folderDesc: m.folderDesc, hideEmpty: m.hideEmpty,
		sortType: m.sortType, sortDesc: m.sortDesc,
	}
}

func (o *GameOverlay) sidebarView() *fairy.El {
	t := kit.T()
	m := &o.mods
	rows := o.folderTree().rows()
	grid := o.shell.folderGridLayout()

	// A folder selected other than by a click on it, such as on opening or by the search, is scrolled into view.
	if m.group != "" && !platform.SamePathFold(m.scrolledFolder, m.group) {
		if i := folderLineIndex(rows, m.group, grid, gameOverlaySidebarW); i >= 0 {
			m.scrolledFolder = m.group
			o.win.ScrollToRow(gameOverlayFoldersKey, i)
		}
	}

	var list *fairy.El
	switch {
	case len(rows) == 0:
		list = emptyState(T("gameOverlay.mods.noMatch"))
	case grid:
		list = folderGridEl(gameOverlayFoldersKey, rows, gameOverlaySidebarW, o.folderSection, o.folderCell)
	default:
		list = fairy.VirtualListMeasured(len(rows), folderRowHeight,
			func(i int) string { return rows[i].rowKey() },
			func(i int) *fairy.El {
				if rows[i].section {
					return o.folderSection(rows[i])
				}
				return o.shell.folderRowEl(rows[i], o.folderItem(rows[i]))
			},
		).Key(gameOverlayFoldersKey).Grow(1).MinH(0)
	}
	sidebar := fairy.Col(o.folderToolbar())
	if onScreen := o.onScreenSidebarButton(); onScreen != nil {
		sidebar.Child(onScreen)
	}
	return sidebar.Child(list.Grow(1).MinH(0)).W(gameOverlaySidebarW).Shrink(0).
		BorderEdges(0, 1, 0, 0, t.Border)
}

func (o *GameOverlay) folderSection(row folderRow) *fairy.El {
	key := row.key
	return folderSectionEl(row, func() {
		m := &o.mods
		if m.collapsed == nil {
			m.collapsed = map[string]bool{}
		}
		m.collapsed[key] = !m.collapsed[key]
	})
}

func (o *GameOverlay) folderCell(row folderRow, size float32) *fairy.El {
	return o.shell.folderCellEl(row, size, o.folderItem(row))
}

// folderItem leaves out video previews, whose players belong to the main window. Rows take focus and show an
// expand button, since a hidden modifier click is the only other way to open a folder in game.
func (o *GameOverlay) folderItem(row folderRow) folderItem {
	g := row.group
	it := folderItem{
		selected: platform.SamePathFold(g.Path, o.mods.group), expanded: o.mods.expanded[g.Path],
		preview: imagePreview(g.Preview), previewVersion: o.shell.mods.previewVersion,
		onClick:  func() { o.clickFolder(row) },
		decorate: func(item *fairy.El) { item.Focusable() },
	}
	if g.HasSubGroups || o.groupFolder(g.Path) {
		it.expand = func() { o.toggleExpanded(g.Path) }
	}
	return it
}

func (o *GameOverlay) folderToolbar() *fairy.El {
	return folderToolbarEl(gameOverlayFolderSearchKey, o.mods.sidebarSearch, o.setFolderSearch, o.folderMenu())
}

// folderMenu is the main window's sidebar menu without the actions that edit folders or classifications.
func (o *GameOverlay) folderMenu() *fairy.El {
	items := []kit.MenuItem{folderSortItem(&o.prefs.folderSort, &o.prefs.folderDesc)}
	if len(o.mods.classifications) > 0 {
		items = append(items, kit.MenuItem{
			Label: T("page.mod.character-sidebar.classification.label"), Icon: lucide.Tags, SubmenuWidth: 192,
			Submenu: classificationMenuItems(o.mods.classifications, o.setClassification),
		})
	}
	items = append(items, kit.MenuItem{Separator: true}, folderHideEmptyItem(&o.prefs.hideEmpty),
		o.shell.folderLayoutItem(&o.toasts))
	label := T("page.mod.character-sidebar.more-options")
	return kit.DropdownMenu("game-overlay.folder-menu", kit.IconButton(lucide.Ellipsis, nil, kit.Ghost,
		kit.Tooltip(label)).Label(label), items, kit.Width(224), kit.AlignEnd)
}

// setFolderSearch filters the folders. When a pause in typing leaves one folder matching, it is selected.
func (o *GameOverlay) setFolderSearch(value string) {
	m := &o.mods
	m.sidebarSearch = value
	if o.searchTimer != nil {
		o.searchTimer.Stop()
	}
	panelSeq := o.panelSeq
	o.searchTimer = selectSingleMatch(value, func() string {
		if !o.panel || o.panelSeq != panelSeq {
			return ""
		}
		return m.sidebarSearch
	}, o.folderTree().rows, func(g mod.FolderGroup) { o.selectCharacter(g.Path) }, o.post)
}

// scrollToFolder shows the folder at path once the sidebar lists it again after a search.
func (o *GameOverlay) scrollToFolder(path string) {
	o.post(func() {
		rows := o.folderTree().rows()
		if i := folderLineIndex(rows, path, o.shell.folderGridLayout(), gameOverlaySidebarW); i >= 0 {
			o.win.ScrollToRow(gameOverlayFoldersKey, i)
		}
	})
}

// setClassification groups the sidebar by a classification of the game, which the main window shares.
func (o *GameOverlay) setClassification(id *string) {
	if o.game == nil {
		return
	}
	game := o.game.ID
	o.background(func(ctx context.Context) {
		err := o.shell.deps.Mod.SetActiveClassification(ctx, game, id)
		o.post(func() {
			if err != nil {
				o.report(err, "set-active-classification", nil)
				o.toasts.Show(kit.ToastError, classificationErrorText(err), "")
			}
			if o.game != nil && o.game.ID == game {
				o.mods.classificationsRead = false
				o.loadCharacters(false)
			}
			if main := &o.shell.mods; main.started && main.gameID == game {
				o.shell.loadClassifications()
			}
		})
	})
}
