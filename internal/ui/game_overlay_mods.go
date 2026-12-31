package ui

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/kit"
	"github.com/myparsleycat/fairy/motion"

	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
)

const (
	gameOverlaySearchKey   = "game-overlay.search"
	gameOverlayModRowH     = 56
	gameOverlayThumbSize   = 40
	gameOverlayToggleWidth = 96
)

// overlayMods is the mods tab: the game's folders as a tree and the mods of the selected one.
type overlayMods struct {
	characters []mod.FolderGroup
	loaded     bool
	seq        int
	// subGroups and manualGroups cache folder listings by parent path; a missing entry is read when a row needs
	// it. expanded holds the folders that list their sub folders.
	subGroups    map[string][]mod.FolderGroup
	manualGroups map[string][]mod.FolderGroup
	loadingSub   map[string]bool
	expanded     map[string]bool
	// persistent holds the folders the user keeps as groups; clicking one opens or closes it instead of listing
	// its sub folders as mods, as in the main window.
	persistent map[string]bool
	// collapsed holds the classification sections that are shut.
	collapsed       map[string]bool
	classifications []mod.Classification
	sidebarSearch   string
	// classificationsRead is set once the classifications are read; opening the panel or choosing one reads
	// them again.
	classificationsRead bool
	// cardShown holds the preview each grid card last drew, pruned against cardShownListing.
	cardShown        map[string]shownCardPreview
	cardShownListing *mod.FolderGroup
	// scrolledFolder is the selected folder the sidebar last scrolled to or the user clicked.
	scrolledFolder string
	// group is the path of the selected folder.
	group       string
	listing     *mod.FolderGroup
	listingFull bool
	listingSeq  int
	search      string
	// detail is the path of the mod whose toggles show; empty for the list. detailSeq changes with every screen so
	// writes started for an earlier one are dropped.
	detail    string
	detailSeq int

	filterKey overlayFilterKey
	filtered  []mod.ModInfo
}

type overlayFilterKey struct {
	listing  *mod.FolderGroup
	search   string
	sortType string
	desc     bool
	nameSort string
}

// loadCharacters reads the game's top folders and, with listing, the mods of the selected one. Sub folders are
// read again as their rows show, since their counts may have changed too.
func (o *GameOverlay) loadCharacters(listing bool) {
	if !o.panel || o.game == nil {
		return
	}
	m := &o.mods
	m.seq++
	seq, game, first, classify := m.seq, o.game.ID, !m.loaded, !m.classificationsRead
	o.backgroundRead(func(ctx context.Context) {
		var persistent []string
		var expansionErr error
		if first {
			persistent, expansionErr = o.app.deps.Mod.GetExpandedGroups(ctx)
		}
		groups, err := o.app.deps.Mod.GetCharacters(ctx, game, nil)
		var classifications []mod.Classification
		var classErr error
		if classify {
			classifications, classErr = o.app.deps.Mod.GetClassifications(ctx, game)
		}
		o.post(func() {
			if seq != m.seq {
				return
			}
			if expansionErr != nil {
				o.report(expansionErr, "read-expanded-groups", nil)
			}
			switch {
			case classErr != nil:
				o.report(classErr, "read-classifications", nil)
			case classify:
				m.classifications, m.classificationsRead = classifications, true
			}
			if err != nil {
				o.report(err, "read-characters", nil)
				o.toasts.Show(kit.ToastError, T("gameOverlay.mods.readFailed"), "")
				return
			}
			m.characters, m.loaded = groups, true
			for path := range m.subGroups {
				o.readSubGroups(path, false)
			}
			for path := range m.manualGroups {
				o.readSubGroups(path, true)
			}
			if first {
				o.useExpansion(persistent)
			}
			if group := o.pickCharacter(); (group != "" || m.group != "") && !platform.SamePathFold(group, m.group) {
				m.group, m.listing, m.listingFull = group, nil, false
				o.setDetail("")
				listing = true
			}
			if listing {
				o.loadListing()
			}
		})
	})
}

// useExpansion opens the group folders, or the folders the main window has open for this game.
func (o *GameOverlay) useExpansion(persistent []string) {
	m := &o.mods
	m.expanded, m.persistent = map[string]bool{}, map[string]bool{}
	for _, path := range persistent {
		m.expanded[path], m.persistent[path] = true, true
	}
	if main := o.app.main; main != nil && o.game != nil && main.mods.gameID == o.game.ID && main.mods.started {
		m.expanded = maps.Clone(main.mods.expanded)
	}
}

// groupFolder reports whether a click on the folder opens or closes it instead of selecting it.
func (o *GameOverlay) groupFolder(path string) bool {
	return o.mods.persistent[path] || o.mods.expanded[path]
}

// topFolder returns the top folder that holds path, or false when none does.
func (o *GameOverlay) topFolder(path string) (mod.FolderGroup, bool) {
	for _, g := range o.mods.characters {
		if path != "" && platform.SameOrChildPath(g.Path, path) {
			return g, true
		}
	}
	return mod.FolderGroup{}, false
}

// pickCharacter keeps the selected folder while a top folder still holds it, and otherwise prefers the folder
// the main window shows for this game, then the first top folder with enabled mods. A group folder is not picked,
// since its sub folders would list as mods.
func (o *GameOverlay) pickCharacter() string {
	m := &o.mods
	if m.group == gameOverlayOnScreenGroup && o.supportsActiveMods() {
		return gameOverlayOnScreenGroup
	}
	if _, ok := o.topFolder(m.group); ok && !m.persistent[m.group] {
		return m.group
	}
	if main := o.app.main; main != nil && main.mods.group != nil && o.game != nil && main.mods.gameID == o.game.ID {
		if top, ok := o.topFolder(main.mods.group.Path); ok {
			o.expandTo(top.Path, main.mods.group.Path)
			return main.mods.group.Path
		}
	}
	i := slices.IndexFunc(m.characters, func(g mod.FolderGroup) bool { return g.EnabledModCount > 0 })
	if i < 0 && len(m.characters) > 0 {
		i = 0
	}
	if i < 0 || o.groupFolder(m.characters[i].Path) {
		return ""
	}
	return m.characters[i].Path
}

// expandTo opens the folders from top down to the parent of path.
func (o *GameOverlay) expandTo(top, path string) {
	for parent := filepath.Dir(path); platform.SameOrChildPath(top, parent); parent = filepath.Dir(parent) {
		o.mods.expanded[parent] = true
		if platform.SamePathFold(parent, top) || parent == filepath.Dir(parent) {
			return
		}
	}
}

func (o *GameOverlay) folderTree() folderTree {
	m := &o.mods
	return folderTree{
		characters: m.characters, classification: activeClassification(m.classifications),
		expanded: m.expanded, persistent: m.persistent, collapsed: m.collapsed,
		search: m.sidebarSearch, sort: o.prefs.folderSort, desc: o.prefs.folderDesc, hideEmpty: o.prefs.hideEmpty,
		searchParents: o.app.folderSearchParents(), compare: o.app.nameCompare(), subGroups: o.subGroupsOf,
	}
}

// subGroupsOf returns the cached sub folders of path and reads them when they are not cached yet.
func (o *GameOverlay) subGroupsOf(path string, manual bool) []mod.FolderGroup {
	m := &o.mods
	cache := &m.subGroups
	if manual {
		cache = &m.manualGroups
	}
	if groups, ok := (*cache)[path]; ok {
		return groups
	}
	o.readSubGroups(path, manual)
	return nil
}

// readSubGroups reads the sub folders of path into the cache, keeping the cached ones until they arrive.
func (o *GameOverlay) readSubGroups(path string, manual bool) {
	m := &o.mods
	cache := &m.subGroups
	if manual {
		cache = &m.manualGroups
	}
	key := fmt.Sprint(manual, "|", path)
	if m.loadingSub[key] {
		return
	}
	if m.loadingSub == nil {
		m.loadingSub = map[string]bool{}
	}
	m.loadingSub[key] = true
	gen := o.gameSeq
	o.backgroundRead(func(ctx context.Context) {
		var groups []mod.FolderGroup
		var err error
		if manual {
			groups, err = o.app.deps.Mod.GetManualSubGroups(ctx, path, nil)
		} else {
			groups, err = o.app.deps.Mod.GetSubGroups(ctx, path, nil)
		}
		o.post(func() {
			if gen != o.gameSeq {
				return
			}
			delete(m.loadingSub, key)
			if err != nil {
				o.report(err, "read-sub-groups", map[string]any{"path": path, "manual": manual})
				groups = nil
			}
			if *cache == nil {
				*cache = map[string][]mod.FolderGroup{}
			}
			(*cache)[path] = groups
		})
	})
}

func (o *GameOverlay) toggleExpanded(path string) {
	m := &o.mods
	if m.expanded == nil {
		m.expanded = map[string]bool{}
	}
	m.expanded[path] = !m.expanded[path]
}

// clickFolder follows the main window's sidebar: Alt toggles the row's parent open, a click on an open or group
// folder opens or closes it, Ctrl opens and selects it, and any other click selects it.
func (o *GameOverlay) clickFolder(row folderRow) {
	m := &o.mods
	g := row.group
	mods := o.win.Mods()
	searching := strings.TrimSpace(m.sidebarSearch) != ""
	if m.expanded == nil {
		m.expanded = map[string]bool{}
	}
	if mods&keyboard.ModAlt != 0 {
		o.toggleExpanded(cmp.Or(row.collapsePath, g.Path))
		return
	}
	if !searching && mods&keyboard.ModCtrl == 0 && o.groupFolder(g.Path) {
		o.toggleExpanded(g.Path)
		return
	}
	if mods&keyboard.ModCtrl != 0 {
		m.expanded[g.Path] = true
	}
	if row.collapsePath != "" && searching && m.persistent[row.collapsePath] {
		m.expanded[row.collapsePath] = true
	}
	m.scrolledFolder = g.Path
	o.selectCharacter(g.Path)
	if searching {
		m.sidebarSearch = ""
		o.scrollToFolder(g.Path)
	}
}

func (o *GameOverlay) selectCharacter(path string) {
	m := &o.mods
	if platform.SamePathFold(path, m.group) {
		return
	}
	m.group, m.listing, m.listingFull, m.search = path, nil, false, ""
	o.setDetail("")
	o.loadListing()
}

// loadListing reads the selected folder's mods: the quick listing first when nothing shows yet, then the full
// scan with dependencies and toggle keys.
func (o *GameOverlay) loadListing() {
	m := &o.mods
	path := m.group
	m.listingSeq++
	if path == "" || path == gameOverlayOnScreenGroup {
		return
	}
	seq := m.listingSeq
	quick := m.listing == nil
	o.background(func(ctx context.Context) {
		if quick {
			group, err := o.app.deps.Mod.GetModsLight(ctx, path)
			if err == nil {
				o.post(func() {
					if seq == m.listingSeq && m.listing == nil {
						m.listing = &group
					}
				})
			}
		}
		group, err := o.app.deps.Mod.GetMods(ctx, path)
		o.post(func() {
			if seq != m.listingSeq {
				return
			}
			if err != nil {
				o.report(err, "read-mods", map[string]any{"groupPath": path})
				o.toasts.Show(kit.ToastError, T("gameOverlay.mods.readFailed"), "")
				return
			}
			o.applyListing(path, group)
		})
	})
}

func (o *GameOverlay) applyListing(path string, group mod.FolderGroup) {
	m := &o.mods
	if !platform.SamePathFold(path, m.group) {
		return
	}
	if m.detail != "" {
		if next, ok := continueDetail(m.listing, &group, m.detail); !ok {
			o.closeToggles()
		} else if !platform.SamePathFold(next, m.detail) {
			o.setDetail(next)
		}
	}
	m.listing, m.listingFull = &group, true
	o.readToggleValues()
}

// filteredMods orders the listing as the main window's mod screen does.
func (o *GameOverlay) filteredMods() []mod.ModInfo {
	m := &o.mods
	if m.listing == nil {
		return nil
	}
	key := overlayFilterKey{m.listing, m.search, o.prefs.sortType, o.prefs.sortDesc, o.app.nameSortPolicy()}
	if key == m.filterKey {
		return m.filtered
	}
	m.filterKey = key
	m.filtered = orderMods(
		m.listing.Mods,
		strings.TrimSpace(m.search),
		o.prefs.sortType,
		o.prefs.sortDesc,
		nil,
		o.app.nameCompare(),
	)
	return m.filtered
}

// findMod returns the listing entry at path.
func (o *GameOverlay) findMod(path string) (mod.ModInfo, bool) {
	if o.mods.group == gameOverlayOnScreenGroup {
		return findModInfo(o.active.mods, path)
	}
	if o.mods.listing == nil {
		return mod.ModInfo{}, false
	}
	return findModInfo(o.mods.listing.Mods, path)
}

func findModInfo(mods []mod.ModInfo, path string) (mod.ModInfo, bool) {
	for _, info := range mods {
		if platform.SamePathFold(info.Path, path) {
			return info, true
		}
	}
	return mod.ModInfo{}, false
}

// continueDetail returns the path that carries detail into next when another window or the file watcher toggled the
// mod's folder. Toggling only changes the DISABLED prefix, which ModInfo.ID ignores; when either listing holds two
// mods with that ID they cannot be told apart, so no new path is returned.
func continueDetail(prev, next *mod.FolderGroup, detail string) (string, bool) {
	if next == nil {
		return "", false
	}
	if _, ok := findModInfo(next.Mods, detail); ok {
		return detail, true
	}
	if prev == nil {
		return "", false
	}
	before, ok := findModInfo(prev.Mods, detail)
	if !ok {
		return "", false
	}
	unique := func(mods []mod.ModInfo) (string, bool) {
		path := ""
		for _, info := range mods {
			if info.ID != before.ID {
				continue
			}
			if path != "" {
				return "", false
			}
			path = info.Path
		}
		return path, path != ""
	}
	if _, ok := unique(prev.Mods); !ok {
		return "", false
	}
	return unique(next.Mods)
}

func (o *GameOverlay) modsView() *fairy.El {
	m := &o.mods
	if !m.loaded {
		return fairy.Box(kit.Spinner(20)).Grow(1).Center()
	}
	if len(m.characters) == 0 {
		return emptyState(T("gameOverlay.characters.empty"))
	}

	left := o.sidebarView()
	var right *fairy.El
	if info, ok := o.findMod(m.detail); m.detail != "" && ok {
		right = o.togglesView(info)
	} else {
		if m.detail != "" && m.group != gameOverlayOnScreenGroup {
			o.closeToggles()
		}
		if m.group == gameOverlayOnScreenGroup {
			right = o.activeModsView()
		} else {
			right = o.modListView()
		}
	}
	return fairy.Row(left, right.Grow(1).MinW(0)).Grow(1).MinH(0)
}

func (o *GameOverlay) modListView() *fairy.El {
	t := kit.T()
	m := &o.mods
	placeholder := T("gameOverlay.mods.search")
	searchRow := fairy.Row(
		fairy.Icon(lucide.Search).Size(16, 16).Color(t.MutedForeground),
		fairy.Input(m.search, o.setModSearch).Key(gameOverlaySearchKey).FontSize(14).LineHeight(20).
			Placeholder(placeholder).PlaceholderColor(t.MutedForeground).Label(placeholder).
			AutoFocus().Grow(1).MinW(0),
	).H(32).PadXY(10, 0).Gap(8).Align(fairy.Center).FocusWithin()
	if m.search != "" {
		clearLabel := T("g.clear")
		searchRow.Child(kit.IconButton(lucide.X, func() { o.setModSearch("") }, kit.XS,
			kit.Tooltip(clearLabel)).Label(clearLabel))
	}
	search := kit.FieldBox(searchRow).Grow(1).MinW(0)
	head := fairy.Row(search, o.modViewControls()).PadXY(12, 8).Gap(12).Align(fairy.Center).
		Shrink(0)

	grid := o.modGridView()
	var list *fairy.El
	switch mods := o.filteredMods(); {
	case m.group == "":
		list = emptyState(T("gameOverlay.mods.selectFolder"))
	case m.listing == nil:
		list = fairy.Box(kit.Spinner(20)).Grow(1).Center()
	case len(m.listing.Mods) == 0:
		list = emptyState(T("gameOverlay.mods.empty"))
	case len(mods) == 0:
		list = emptyState(T("gameOverlay.mods.noMatch"))
	case grid:
		list = o.modGrid(mods)
	default:
		list = fairy.VirtualList(len(mods), gameOverlayModRowH, func(i int) *fairy.El {
			return o.modRow(mods[i])
		}).Key(o.modViewKey()).PadEdges(0, 8, 8, 8)
	}
	return fairy.Col(head, list.Grow(1).MinH(0)).Color(t.Foreground)
}

func (o *GameOverlay) setModSearch(value string) {
	if o.mods.search == value {
		return
	}
	o.mods.search = value
	if o.mods.group != "" {
		o.win.ScrollToRowInstant(o.modViewKey(), 0)
	}
}

func (o *GameOverlay) modRow(info mod.ModInfo) *fairy.El {
	t := kit.T()
	missing := len(missingDependencies(info)) > 0
	busy := o.app.modOperations.toggling[info.Path] != ""
	tint := modTint(t.Dark, info.IsEnabled, missing)

	fallback := fairy.Icon(lucide.Package).Size(18, 18).Color(t.MutedForeground)
	thumb := fairy.Box(o.app.previewThumb(imagePreview(info.Preview), nil,
		func(file string) string { return modPreviewKey(info, file) }, gameOverlayThumbSize, 6, fallback)).
		Size(gameOverlayThumbSize, gameOverlayThumbSize).Radius(6).Fill(t.Muted).Clip().Shrink(0).Center()
	nameRow := fairy.Row().Gap(6).Align(fairy.Center)
	if o.isModActive(info.Path) {
		nameRow.Child(fairy.Box().Size(7, 7).Radius(4).Fill(t.Success).Shrink(0).
			Tooltip(T("gameOverlay.active.badge")))
	}
	nameRow.Child(fairy.Text(info.Name).FontSize(13).LineHeight(18).Medium().Ellipsis().MinW(0).TooltipWhenTruncated())
	text := fairy.Col(nameRow).Grow(1).MinW(0).Gap(2)
	if missing {
		text.Child(fairy.Row(
			fairy.Icon(lucide.TriangleAlert).Size(12, 12).Shrink(0),
			fairy.Text(T("page.mod.dialog.missing-dependencies.title")).FontSize(11).LineHeight(14).Ellipsis().MinW(0),
		).Gap(4).Align(fairy.Center).Color(t.MutedForeground))
	}

	row := fairy.Row(thumb, text).Key("game-overlay.mod:"+info.Path).H(gameOverlayModRowH-4).PadXY(8, 4).Gap(10).
		Align(fairy.Center).Radius(8).Fill(tint).
		HoverFill(tint.Mix(pick(t.Dark, fairy.Hex(0xffffff), fairy.Hex(0x000000)), 0.1)).Animate(motion.Fast).
		Cursor(fairy.CursorPointer).Focusable().Label(info.Name).Checked(info.IsEnabled).
		OnClick(func() { o.toggleMod(info, o.win.Mods()&keyboard.ModCtrl != 0) }).
		OnKey(func(k keyboard.KeyEvent) bool { return o.modKey(info, k) })
	if len(modToggles(info)) > 0 {
		row.Child(kit.IconButton(lucide.SlidersHorizontal, func() { o.openToggles(info) }, kit.Ghost, kit.Small,
			kit.Tooltip(T("gameOverlay.mods.toggles"))).Label(T("gameOverlay.mods.toggles")))
	}
	if busy {
		row.Child(kit.Spinner(16)).Cursor(fairy.CursorWait)
	}
	return row
}

// modKey toggles the focused mod alone with Ctrl+Enter and opens its toggles with the right arrow; Enter and
// Space click it.
func (o *GameOverlay) modKey(info mod.ModInfo, k keyboard.KeyEvent) bool {
	switch {
	case k.Is(keyboard.KeyEnter, keyboard.ModCtrl):
		o.toggleMod(info, true)
	case k.Is(keyboard.KeyRight, 0) && len(modToggles(info)) > 0:
		o.openToggles(info)
	default:
		return false
	}
	return true
}

// imagePreview leaves out a video preview, since the preview players belong to the main window.
func imagePreview(path *string) *string {
	if path == nil || !isPreviewImage(*path) {
		return nil
	}
	return path
}

// toggleMod enables or disables a mod; exclusive also disables the other mods of its folder. Enabling a mod
// with a missing dependency asks first.
func (o *GameOverlay) toggleMod(info mod.ModInfo, exclusive bool) {
	m := &o.mods
	groupPath, panelSeq, listingSeq := m.group, o.panelSeq, m.listingSeq
	if groupPath == gameOverlayOnScreenGroup {
		groupPath = filepath.Dir(info.Path)
		o.runToggle(info, groupPath, exclusive)
		return
	}
	path := info.Path
	current := func() bool {
		return o.panel && o.panelSeq == panelSeq && m.listingSeq == listingSeq &&
			platform.SamePathFold(groupPath, m.group)
	}
	check := func(scanned mod.ModInfo) {
		enable := func() {
			if current() {
				o.runToggle(scanned, groupPath, exclusive)
			}
		}
		if scanned.IsEnabled {
			return
		}
		if missing := missingDependencies(scanned); len(missing) > 0 {
			o.confirms.enqueue(missingDependenciesConfirmation(scanned.Name, missing, enable))
			return
		}
		enable()
	}
	if info.IsEnabled {
		o.runToggle(info, groupPath, exclusive)
		return
	}
	if m.listingFull {
		if scanned, ok := o.findMod(path); ok {
			check(scanned)
		}
		return
	}

	o.background(func(ctx context.Context) {
		group, err := o.app.deps.Mod.GetMods(ctx, groupPath)
		o.post(func() {
			if !current() {
				return
			}
			if err != nil {
				o.report(err, "read-mods", map[string]any{"groupPath": groupPath})
				o.toasts.Show(kit.ToastError, T("gameOverlay.mods.readFailed"), "")
				return
			}
			o.applyListing(groupPath, group)
			if index := slices.IndexFunc(group.Mods, func(info mod.ModInfo) bool {
				return platform.SamePathFold(info.Path, path)
			}); index >= 0 {
				check(group.Mods[index])
			}
		})
	})
}

// runToggle renames the mod folder. It shares the main window's record of running toggles, so the two windows
// do not rename the same folder at once.
func (o *GameOverlay) runToggle(info mod.ModInfo, groupPath string, exclusive bool) {
	m := &o.app.modOperations
	if _, busy := m.toggling[info.Path]; busy {
		return
	}
	if m.exclusive[groupPath] || exclusive && slices.Contains(slices.Collect(maps.Values(m.toggling)), groupPath) {
		o.toasts.Show(kit.ToastInfo, T("page.mod.hooks.use-mod-mutations.toggle-mutation.busy"), "")
		return
	}
	m.toggling[info.Path] = groupPath
	if exclusive {
		m.exclusive[groupPath] = true
	}
	o.workers.Go(func() {
		ctx := o.ctx
		err := ctx.Err()
		if err == nil && o.app.deps.Ready != nil {
			err = o.app.deps.Ready(ctx)
		}
		var toggled string
		if err == nil {
			if exclusive {
				toggled, err = o.app.deps.Mod.ExclusiveToggle(ctx, info.Path)
			} else {
				toggled, err = o.app.deps.Mod.Toggle(ctx, info.Path)
			}
		}
		var group mod.FolderGroup
		var readErr error
		if err == nil {
			group, readErr = o.app.deps.Mod.GetMods(ctx, groupPath)
		}
		fairy.Go(func() {
			delete(m.toggling, info.Path)
			if exclusive {
				delete(m.exclusive, groupPath)
			}
			if main := o.app.main; main != nil {
				main.scheduleModRefresh(false)
			}
			if o.ctx.Err() != nil {
				return
			}
			if err != nil {
				if !expectedFolderError(err) {
					o.report(err, "toggle-mod", map[string]any{"modPath": info.Path, "exclusive": exclusive})
				}
				showFolderError(&o.toasts, err, "page.mod.hooks.use-mod-mutations.toggle-mutation.")
				return
			}
			if toggled != "" && platform.SamePathFold(o.mods.detail, info.Path) &&
				!platform.SamePathFold(toggled, info.Path) {
				o.setDetail(toggled)
			}
			o.modsNeedReload()
			if readErr != nil {
				o.report(readErr, "read-mods", map[string]any{"groupPath": groupPath})
			} else {
				o.applyListing(groupPath, group)
			}
			o.activeModsChanged()
			o.loadCharacters(false)
		})
	})
}
