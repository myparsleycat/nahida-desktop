package ui

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/kit"
	"github.com/myparsleycat/fairy/motion"

	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
)

const (
	folderRowHeight     float32 = 56
	folderSectionHeight float32 = 32
	// classifiedSubGroupDepth mirrors internal/mod/classifications.go: how many levels below a top-level folder
	// can carry an assignment.
	classifiedSubGroupDepth = 2
)

// folderRow is a line of the folder sidebar: a classification section header or a folder.
type folderRow struct {
	section    bool
	key        string
	name       string
	unassigned bool
	count      int
	shut       bool

	group        mod.FolderGroup
	depth        int
	parentName   string
	collapsePath string
}

func (r folderRow) rowKey() string {
	if r.section {
		return "section:" + r.key
	}
	return "mod.folder:" + r.group.Path
}

func (s *Shell) activeClassification() *mod.Classification {
	return activeClassification(s.mods.classifications)
}

func activeClassification(classifications []mod.Classification) *mod.Classification {
	for i := range classifications {
		if classifications[i].Active {
			return &classifications[i]
		}
	}
	return nil
}

// folderSearchParents reads KeyModSidebarSearchParents, taking its default of on until the setting is loaded.
func (s *App) folderSearchParents() bool {
	return !s.settingsLoaded(setting.KeyModSidebarSearchParents) || s.boolSetting(setting.KeyModSidebarSearchParents)
}

// folderStickyParents reads KeyModSidebarStickyParents, taking its default of on until the setting is loaded.
func (s *Shell) folderStickyParents() bool {
	return !s.settingsLoaded(setting.KeyModSidebarStickyParents) || s.boolSetting(setting.KeyModSidebarStickyParents)
}

// folderParents returns, for each sidebar row, the row of the folder it is listed under, or -1 for sections,
// top-level folders and folders whose parent a search left out.
func folderParents(rows []folderRow) []int {
	parents := make([]int, len(rows))
	var open []int // the folders above the row that may still have rows listed under them, innermost last
	for i, row := range rows {
		for len(open) > 0 && (row.section || rows[open[len(open)-1]].group.Path != row.collapsePath) {
			open = open[:len(open)-1]
		}
		parents[i] = -1
		if row.section {
			continue
		}
		if len(open) > 0 {
			parents[i] = open[len(open)-1]
		}
		open = append(open, i)
	}
	return parents
}

func modCount(g mod.FolderGroup) int { return g.ModCount }

// folderTree is what the folder sidebar lists and how. The mod screen and the game overlay each keep their own.
type folderTree struct {
	characters     []mod.FolderGroup
	classification *mod.Classification
	expanded       map[string]bool
	persistent     map[string]bool
	collapsed      map[string]bool
	search         string
	sort           string
	desc           bool
	hideEmpty      bool
	searchParents  bool
	compare        func(a, b string) int
	// subGroups returns the cached sub folders of path, or the manual groups below it, starting a read when they
	// are not cached.
	subGroups func(path string, manual bool) []mod.FolderGroup
}

func (s *Shell) folderTree() folderTree {
	m := &s.mods
	return folderTree{
		characters: m.characters, classification: s.activeClassification(),
		expanded: m.expanded, persistent: m.persistent, collapsed: m.collapsed,
		search: m.sidebarSearch, sort: m.folderSort, desc: m.folderDesc, hideEmpty: m.hideEmpty,
		searchParents: s.folderSearchParents(), compare: s.nameCompare(), subGroups: s.subGroupsOf,
	}
}

type folderRowsKey struct {
	ver            uint64
	classification *mod.Classification
	search         string
	sort           string
	desc           bool
	hideEmpty      bool
	searchParents  bool
	nameSort       string
}

func (s *Shell) folderRows() []folderRow {
	rows, _ := s.cachedFolderRows()
	return rows
}

func (s *Shell) cachedFolderRows() ([]folderRow, []int) {
	m := &s.mods
	key := folderRowsKey{
		ver:            m.folderTreeVer,
		classification: s.activeClassification(),
		search:         m.sidebarSearch,
		sort:           m.folderSort,
		desc:           m.folderDesc,
		hideEmpty:      m.hideEmpty,
		searchParents:  s.folderSearchParents(),
		nameSort:       s.nameSortPolicy(),
	}
	if m.folderRowsCache != nil && m.folderRowsKey == key {
		return m.folderRowsCache, m.folderParentsCache
	}
	rows := s.folderTree().rows()
	parents := folderParents(rows)
	m.folderRowsKey, m.folderRowsCache, m.folderParentsCache = key, rows, parents
	return rows, parents
}

// visible filters and sorts folders as the sidebar menu asks.
func (m folderTree) visible(groups []mod.FolderGroup) []mod.FolderGroup {
	out := make([]mod.FolderGroup, 0, len(groups))
	for _, g := range groups {
		if !m.hideEmpty || modCount(g) > 0 || g.HasSubGroups || g.HasManualSubGroups {
			out = append(out, g)
		}
	}
	slices.SortStableFunc(out, func(a, b mod.FolderGroup) int {
		var c int
		switch m.sort {
		case "mod-count":
			c = cmp.Compare(a.ModCount, b.ModCount)
		case "enabled-mod-count":
			c = cmp.Compare(a.EnabledModCount, b.EnabledModCount)
		default:
			c = m.compare(a.Name, b.Name)
		}
		if m.desc {
			return -c
		}
		return c
	})
	return out
}

// rows lists expanded folders and keeps matching folders when searching, with their parents if enabled.
func (m folderTree) rows() []folderRow {
	query := strings.ToLower(strings.TrimSpace(m.search))
	searching := query != ""
	matches := func(g mod.FolderGroup) bool { return strings.Contains(strings.ToLower(g.Name), query) }
	classification := m.classification

	var classified []mod.FolderGroup
	classifiedPaths := map[string]bool{}
	if classification != nil {
		ids := map[string]bool{}
		for _, g := range classification.Groups {
			ids[g.ID] = true
		}
		for _, g := range m.characters {
			for _, sub := range g.ClassifiedSubGroups {
				if ids[sub.Classifications[classification.ID]] {
					classified = append(classified, sub)
					classifiedPaths[sub.Path] = true
				}
			}
		}
	}

	var rows []folderRow
	var visit func(g mod.FolderGroup, depth int, parentName, collapsePath string)
	visit = func(g mod.FolderGroup, depth int, parentName, collapsePath string) {
		showSub := m.expanded[g.Path] || searching && m.persistent[g.Path]
		var children []mod.FolderGroup
		switch {
		case showSub:
			children = m.subGroups(g.Path, false)
		case g.HasManualSubGroups:
			children = m.subGroups(g.Path, true)
		}
		if searching && !showSub {
			children = slices.DeleteFunc(slices.Clone(children), func(c mod.FolderGroup) bool { return !matches(c) })
		}
		children = slices.DeleteFunc(slices.Clone(children), func(c mod.FolderGroup) bool {
			return classifiedPaths[c.Path]
		})
		children = m.visible(children)
		showParent := !searching || matches(g)
		if !showParent && len(children) == 0 {
			return
		}
		// An expanded folder passes its children unfiltered, so a parent listed for its matches is taken back
		// when none of them is listed.
		lead := !showParent && m.searchParents
		start := len(rows)
		if showParent || lead {
			rows = append(rows, folderRow{group: g, depth: depth, parentName: parentName, collapsePath: collapsePath})
		}
		for _, child := range children {
			visit(child, depth+1, g.Name, g.Path)
		}
		if lead && len(rows) == start+1 {
			rows = rows[:start]
		}
	}

	if classification == nil {
		for _, g := range m.visible(m.characters) {
			visit(g, 0, "", "")
		}
		return rows
	}

	listed := append(slices.Clone(m.characters), classified...)
	byPath := map[string]mod.FolderGroup{}
	for _, g := range listed {
		byPath[g.Path] = g
	}
	type section struct {
		key, name string
		groups    []mod.FolderGroup
	}
	sections := make([]*section, 0, len(classification.Groups)+1)
	byID := map[string]*section{}
	for _, g := range classification.Groups {
		sec := &section{key: classification.ID + ":" + g.ID, name: g.Name}
		sections = append(sections, sec)
		byID[g.ID] = sec
	}
	unassigned := &section{key: classification.ID + ":"}
	for _, g := range listed {
		if sec := byID[g.Classifications[classification.ID]]; sec != nil {
			sec.groups = append(sec.groups, g)
		} else {
			unassigned.groups = append(unassigned.groups, g)
		}
	}
	sections = append(sections, unassigned)
	for _, sec := range sections {
		visible := m.visible(sec.groups)
		if sec == unassigned && len(visible) == 0 {
			continue
		}
		// Searching ignores collapse so matches inside a collapsed section stay reachable.
		shut := !searching && m.collapsed[sec.key]
		header := len(rows)
		rows = append(rows, folderRow{
			section: true, key: sec.key, name: sec.name, unassigned: sec == unassigned, count: len(visible), shut: shut,
		})
		if shut {
			continue
		}
		for _, g := range visible {
			parent := ""
			if classifiedPaths[g.Path] {
				parent = listedParentName(g.Path, byPath)
			}
			visit(g, 0, parent, "")
		}
		if searching && len(rows) == header+1 {
			rows = rows[:header]
		}
	}
	return rows
}

// listedParentName names the parent of a classified sub folder. A listed parent keeps the DISABLED prefix the
// backend left in its name when a sibling has the same name without it.
func listedParentName(path string, listed map[string]mod.FolderGroup) string {
	parent := parentPath(path)
	if g, ok := listed[parent]; ok {
		return g.Name
	}
	if parent == "" {
		return ""
	}
	return modname.StripDisabled(parentBase(parent))
}

func parentBase(path string) string {
	i := strings.LastIndexAny(path, `\/`)
	return path[i+1:]
}

// canAssignClassification reports whether the backend accepts an assignment for the folder at path.
func canAssignClassification(modRoot, path string) bool {
	split := func(value string) []string {
		return strings.FieldsFunc(strings.ToLower(value), func(r rune) bool { return r == '\\' || r == '/' })
	}
	root, target := split(modRoot), split(path)
	levels := len(target) - len(root)
	return levels >= 1 && levels <= classifiedSubGroupDepth+1 && slices.Equal(root, target[:len(root)])
}

func (s *Shell) modSidebar(cx *fairy.Cx) *fairy.El {
	t := kit.T()
	m := &s.mods
	width := s.modSidebarWidth()
	rows, parents := s.cachedFolderRows()

	// A folder selected other than by a click on it, such as by a download or the search, is scrolled into
	// view once it is listed.
	if m.group != nil && m.scrolledFolder != m.group.Path {
		if i := s.folderListIndex(rows, m.group.Path); i >= 0 {
			m.scrolledFolder = m.group.Path
			s.win.ScrollToRow("mod.folders", i)
		}
	}

	var list *fairy.El
	switch {
	case m.charactersErr != nil && len(m.characters) == 0 && !m.charactersBusy:
		list = fairy.Col(
			fairy.Text(T("page.mod.load_folders_failed")).FontSize(13).LineHeight(18).Color(t.Destructive).
				Wrap().TextAlign(fairy.TextCenter),
			kit.Button(T("g.retry"), s.loadCharacters, kit.Ghost, kit.Small, kit.Icon(lucide.RefreshCw)),
		).Key("mod.folders").Grow(1).MinH(0).Center().Gap(8).Pad(16)
	case m.charactersBusy && len(m.characters) == 0 && s.folderGridLayout():
		list = folderGridSkeleton(width)
	case m.charactersBusy && len(m.characters) == 0:
		skeleton := fairy.Col().Key("mod.folders").Grow(1)
		for range 8 {
			skeleton.Child(fairy.Row(
				kit.Skeleton().Size(40, 40).Radius(20),
				kit.Skeleton().H(16).Grow(1),
				kit.Skeleton().Size(32, 16),
			).H(folderRowHeight).PadEdges(8, 16, 8, 8).Gap(12).Align(fairy.Center))
		}
		list = skeleton
	case s.folderGridLayout():
		list = s.folderGrid(rows)
	default:
		list = fairy.VirtualListMeasured(len(rows), folderRowHeight,
			func(i int) string { return rows[i].rowKey() },
			func(i int) *fairy.El { return s.folderRowView(rows[i]) },
		).Key("mod.folders").Grow(1).MinH(0)
		if s.folderStickyParents() {
			list.StickyRows(func(i int) int { return parents[i] })
		}
	}

	handleHover := fairy.Local[bool]("mod.sidebar.resize")
	line := fairy.Box().W(1).HFull().Fill(t.Border).Animate(motion.Fast)
	switch {
	case s.win.Focused("mod.sidebar.resize"):
		line.Fill(t.Primary)
	case *handleHover:
		line.Fill(t.Primary.Alpha(0.7))
	}
	handle := fairy.Box(line).Key("mod.sidebar.resize").
		Absolute().Top(0).Bottom(0).Right(-2).W(5).Center().Cursor(fairy.CursorResizeEW).
		Role(fairy.RoleSeparator).Label(T("page.mod.sidebar.resize")).Focusable().
		RangeValue(float64(width), float64(modSidebarWidthMin), float64(modSidebarWidthMax), 16, nil).
		OnHover(func(on bool) bool { *handleHover = on; return true }).
		OnKey(s.resizeModSidebarKey).
		OnDrag(func(e fairy.DragEvent) bool { s.resizeModSidebar(e); return true })

	return fairy.Col(
		s.folderToolbar(),
		list.ScrollEdgeFade(24),
		s.gameSelector(),
		handle,
	).Key("mod.sidebar").W(width).Shrink(0).HFull().BorderEdges(0, 1, 0, 0, t.Border).
		Fill(t.Background.Alpha(0.5))
}

func (s *Shell) resizeModSidebar(e fairy.DragEvent) {
	m := &s.mods
	switch e.Phase {
	case fairy.DragStart:
		m.resizeFrom = s.modSidebarWidth()
		m.sidebarWidth = m.resizeFrom
	case fairy.DragMove:
		m.sidebarWidth = min(max(float32(int(m.resizeFrom+e.DX)), modSidebarWidthMin), modSidebarWidthMax)
	case fairy.DragEnd:
		if e.Canceled {
			m.sidebarWidth = 0
			return
		}
		s.setSetting(setting.KeyModCharacterSidebarWidth, int(m.sidebarWidth))
		m.sidebarWidth = 0
	}
}

func (s *Shell) folderToolbar() *fairy.El {
	return folderToolbarEl("mod.folder-search", s.mods.sidebarSearch, s.setFolderSearch, s.folderMenu())
}

// folderToolbarEl is the sidebar's search input under key, followed by its menu.
func folderToolbarEl(key, value string, onChange func(string), menu *fairy.El) *fairy.El {
	search := kit.TextField(value, onChange, kit.Icon(lucide.Search),
		kit.InputKey(key), kit.Placeholder(T("g.search")), kit.Label(T("g.search"))).Grow(1).MinW(0)
	return fairy.Row(search, menu).H(48).Shrink(0).PadXY(8, 0).Gap(4).Align(fairy.Center)
}

// setFolderSearch filters the folders. When a pause in typing leaves one folder matching, it is selected.
func (s *Shell) setFolderSearch(value string) {
	m := &s.mods
	m.sidebarSearch = value
	if strings.TrimSpace(value) == "" {
		return
	}
	s.markDownloadPick()
	selectSingleMatch(value, func() string { return m.sidebarSearch }, s.folderRows,
		func(g mod.FolderGroup) { s.selectGroup(&g) }, fairy.Go)
}

// selectSingleMatch waits for a pause in typing value and then picks the only folder of rows whose name contains
// it, while current still returns value.
func selectSingleMatch(
	value string,
	current func() string,
	rows func() []folderRow,
	pick func(mod.FolderGroup),
	post func(func()),
) *time.Timer {
	query := strings.ToLower(strings.TrimSpace(value))
	if query == "" {
		return nil
	}
	return time.AfterFunc(300*time.Millisecond, func() {
		post(func() {
			if current() != value {
				return
			}
			var match *mod.FolderGroup
			for _, row := range rows() {
				if row.section || !strings.Contains(strings.ToLower(row.group.Name), query) {
					continue
				}
				if match != nil {
					return
				}
				group := row.group
				match = &group
			}
			if match != nil {
				pick(*match)
			}
		})
	})
}

func (s *Shell) folderMenu() *fairy.El {
	m := &s.mods
	game := s.gameConfig()
	searchParents, stickyParents := s.folderSearchParents(), s.folderStickyParents()
	classificationItems := append(classificationMenuItems(m.classifications, s.setActiveClassification),
		kit.MenuItem{Separator: true}, kit.MenuItem{
			Label: T("page.mod.character-sidebar.classification.manage"), Icon: lucide.Settings2,
			Disabled: m.gameID == "", OnClick: s.openClassificationEditor,
		})
	items := []kit.MenuItem{
		{
			Label: T("page.mod.character-sidebar.create-folder"), Icon: lucide.FolderPlus, Disabled: game == nil,
			OnClick: func() {
				if game := s.gameConfig(); game != nil {
					s.openFolderDraft(mod.FolderGroup{Name: game.Game, Path: game.ModFolderPath})
				}
			},
		},
		{Separator: true},
		folderSortItem(&m.folderSort, &m.folderDesc),
		{
			Label: T("page.mod.character-sidebar.classification.label"), Icon: lucide.Tags, SubmenuWidth: 192,
			Submenu: classificationItems,
		},
		{Separator: true},
		folderHideEmptyItem(&m.hideEmpty),
		{
			Label:   T("page.mod.character-sidebar.search-parent-folders"),
			Icon:    lucide.FolderTree,
			Checked: searchParents,
			OnClick: func() { s.setSetting(setting.KeyModSidebarSearchParents, !searchParents) },
		},
		{
			Label:    T("page.mod.character-sidebar.sticky-parent-folders"),
			Icon:     lucide.Pin,
			Checked:  stickyParents,
			Disabled: s.folderGridLayout(),
			OnClick:  func() { s.setSetting(setting.KeyModSidebarStickyParents, !stickyParents) },
		},
		s.folderLayoutItem(&s.toasts),
	}
	label := T("page.mod.character-sidebar.more-options")
	return kit.DropdownMenu("mod.folder-menu", kit.IconButton(lucide.Ellipsis, nil, kit.Tooltip(label)).
		Label(label), items, kit.Width(224), kit.AlignEnd)
}

// folderSortItem is the sidebar menu's sort submenu over a sort field and direction.
func folderSortItem(sort *string, desc *bool) kit.MenuItem {
	sortItem := func(key, label string) kit.MenuItem {
		return kit.MenuItem{Label: label, Radio: true, Checked: *sort == key, OnClick: func() { *sort = key }}
	}
	return kit.MenuItem{
		Label:        T("page.mod.character-sidebar.sort.label"),
		Icon:         lucide.ArrowUpDown,
		SubmenuWidth: 192,
		Submenu: []kit.MenuItem{
			{Label: T("page.mod.character-sidebar.sort.field"), Heading: true},
			sortItem("name", T("page.mod.character-sidebar.sort.name")),
			sortItem("mod-count", T("page.mod.character-sidebar.sort.mod-count")),
			sortItem("enabled-mod-count", T("page.mod.character-sidebar.sort.enabled-mod-count")),
			{Separator: true},
			{Label: T("page.mod.character-sidebar.sort.direction"), Heading: true},
			{
				Label: T("page.mod.character-sidebar.sort.ascending"), Icon: lucide.ArrowUp, Radio: true,
				Checked: !*desc, OnClick: func() { *desc = false },
			},
			{
				Label: T("page.mod.character-sidebar.sort.descending"), Icon: lucide.ArrowDown, Radio: true,
				Checked: *desc, OnClick: func() { *desc = true },
			},
		},
	}
}

func folderHideEmptyItem(hide *bool) kit.MenuItem {
	return kit.MenuItem{
		Label: T("page.mod.character-sidebar.hide-empty-folders"), Icon: lucide.FolderX, Checked: *hide,
		OnClick: func() { *hide = !*hide },
	}
}

// classificationMenuItems lists the classifications to group the sidebar by, and none; set receives the chosen
// ID, or nil for none.
func classificationMenuItems(classifications []mod.Classification, set func(id *string)) []kit.MenuItem {
	active := slices.ContainsFunc(classifications, func(c mod.Classification) bool { return c.Active })
	items := []kit.MenuItem{{
		Label: T("page.mod.character-sidebar.classification.none"), Radio: true,
		Checked: !active, OnClick: func() { set(nil) },
	}}
	for _, c := range classifications {
		id := c.ID
		items = append(items, kit.MenuItem{
			Label: c.Name, Radio: true, Checked: c.Active, OnClick: func() { set(&id) },
		})
	}
	return items
}

func (s *Shell) setActiveClassification(id *string) {
	gameID := s.mods.gameID
	s.background(func(ctx context.Context) {
		err := s.deps.Mod.SetActiveClassification(ctx, gameID, id)
		if err != nil {
			s.modError(err, "set-active-classification", map[string]any{"gameID": gameID})
			s.post(func() {
				s.showClassificationError(err)
				s.loadClassifications()
			})
		}
	})
}

func (s *Shell) showClassificationError(err error) {
	s.toasts.Show(kit.ToastError, classificationErrorText(err), "")
}

func classificationErrorText(err error) string {
	code := "failed"
	for _, candidate := range []string{
		"INVALID_CLASSIFICATION_NAME", "CLASSIFICATION_NAME_EXISTS", "CLASSIFICATION_GROUP_NAME_EXISTS",
		"CLASSIFICATION_NOT_FOUND", "INVALID_CLASSIFICATION_PATH",
	} {
		if strings.Contains(err.Error(), candidate) {
			code = candidate
			break
		}
	}
	return T("page.mod.hooks.use-mod-mutations.classification." + code)
}

func (s *Shell) folderRowView(row folderRow) *fairy.El {
	m := &s.mods
	if row.section {
		key := row.key
		return folderSectionEl(row, func() {
			m.collapsed[key] = !m.collapsed[key]
			m.folderTreeVer++
		})
	}
	g := row.group
	item := s.folderRowEl(row, s.folderItem(row))
	return kit.ContextMenu("mod.folder:"+g.Path, item, func() []kit.MenuItem { return s.folderMenuItems(g) },
		kit.Width(224))
}

// folderItem is how a folder line of the sidebar looks and acts, apart from its row.
type folderItem struct {
	selected, expanded bool
	preview            *string
	onClick            func()
	// expand, when set, adds a button that opens or closes the folder to the row.
	expand func()
	// decorate adds the mod screen's file drop to the line before it is indented.
	decorate func(item *fairy.El)
}

// folderItem gives a folder of the mod screen its selection, preview, click and file drop.
func (s *Shell) folderItem(row folderRow) folderItem {
	t := kit.T()
	m := &s.mods
	g := row.group
	var expand func()
	if g.HasSubGroups || g.HasManualSubGroups || m.expanded[g.Path] || m.persistent[g.Path] {
		path := g.Path
		expand = func() { s.toggleExpanded(path) }
	}
	return folderItem{
		selected: m.group != nil && m.group.Path == g.Path, expanded: m.expanded[g.Path],
		preview: g.Preview,
		onClick: func() { s.clickFolder(row) },
		expand:  expand,
		decorate: func(item *fairy.El) {
			item.OnFileDrop(func(drop fairy.FileDrop) { s.dropOnFolder(g, drop.Paths) }).
				DropFill(t.Accent.Alpha(0.12)).DropBorder(t.Accent)
			if m.dropTarget == row.rowKey() {
				item.Child(folderDropHint(g.Name))
			}
		},
	}
}

// folderSectionEl is the header of a classification section, which toggle opens or shuts.
func folderSectionEl(row folderRow, toggle func()) *fairy.El {
	t := kit.T()
	name := row.name
	if row.unassigned {
		name = T("page.mod.character-sidebar.classification.unassigned")
	}
	chevron := lucide.ChevronDown
	if row.shut {
		chevron = lucide.ChevronRight
	}
	return fairy.Row(
		fairy.Icon(chevron).Size(16, 16),
		fairy.Text(name).Ellipsis().Grow(1).MinW(0),
		fairy.Text(itoa(row.count)),
	).H(folderSectionHeight).WFull().PadXY(8, 0).Gap(4).Align(fairy.Center).FontSize(12).SemiBold().
		Color(t.MutedForeground).HoverColor(t.Foreground).Cursor(fairy.CursorPointer).Focusable().
		Expanded(!row.shut).OnClick(toggle)
}

func (it folderItem) expandButton() *fairy.El {
	icon := lucide.ChevronRight
	label := T("page.mod.character-sidebar.expand-subgroups")
	if it.expanded {
		icon = lucide.ChevronDown
		label = T("page.mod.character-sidebar.collapse-subgroups")
	}
	return kit.IconButton(icon, it.expand, kit.Ghost, kit.XS, kit.Tooltip(label)).Label(label).Checked(it.expanded)
}

func (s *App) folderRowEl(row folderRow, it folderItem) *fairy.El {
	t := kit.T()
	g := row.group
	disabled := !g.IsEnabled
	ink := t.Foreground
	if disabled {
		ink = t.MutedForeground
	}
	avatar := fairy.Box(s.previewThumb(it.preview, g.PreviewVersion, nil, 40, 20, fairy.Text("?").Bold())).
		Size(40, 40).Shrink(0).Radius(20).Fill(t.Muted).Center().Clip()
	if disabled {
		avatar.Opacity(0.5)
	}
	name := fairy.Col(fairy.Text(g.Name).Ellipsis().Color(ink).FontSize(14).LineHeight(20)).Grow(1).MinW(0)
	if row.depth == 0 && row.parentName != "" {
		name.Child(fairy.Text(row.parentName).Ellipsis().FontSize(12).LineHeight(16).Color(t.MutedForeground))
	}
	count := fairy.Text(itoa(g.EnabledModCount) + " / " + itoa(g.ModCount)).
		FontSize(12).
		LineHeight(16).
		Color(t.MutedForeground).
		NoWrap()

	indent := float32(8)
	if row.depth > 0 {
		indent = float32(row.depth*16 + 8)
	}
	item := fairy.Row()
	if it.expand != nil {
		item.Child(it.expandButton())
	}
	item.Child(avatar, name, count).Key(row.rowKey()).H(folderRowHeight).WFull().
		PadEdges(8, 16, 8, indent).Gap(12).Align(fairy.Center).HoverFill(hoverFill(t)).Animate(motion.Fast).
		Cursor(fairy.CursorPointer).Focusable().Selected(it.selected).Expanded(it.expanded).Label(g.Name).
		OnClick(it.onClick)
	if it.decorate != nil {
		it.decorate(item)
	}
	if it.selected {
		item.Fill(t.Muted)
	}
	if row.depth > 0 {
		item = fairy.Box(
			fairy.Box().
				Absolute().
				Top(0).
				Bottom(0).
				Left(float32((row.depth-1)*16+16)).
				W(1).
				Fill(t.Border.Alpha(t.Border.A*0.5)),
			item,
		).WFull()
	}
	return item
}

// clickFolder selects the folder. Alt toggles its parent open, Ctrl also expands it, and the row's chevron
// button expands or collapses its sub folders.
func (s *Shell) clickFolder(row folderRow) {
	m := &s.mods
	g := row.group
	mods := s.win.Mods()
	searching := strings.TrimSpace(m.sidebarSearch) != ""
	if mods&keyboard.ModAlt != 0 {
		s.toggleExpanded(cmp.Or(row.collapsePath, g.Path))
		return
	}
	if mods&keyboard.ModCtrl != 0 {
		m.expanded[g.Path] = true
		m.folderTreeVer++
	}
	if row.collapsePath != "" && searching && m.persistent[row.collapsePath] {
		m.expanded[row.collapsePath] = true
		m.folderTreeVer++
	}
	s.markDownloadPick()
	m.scrolledFolder = g.Path
	s.selectGroup(&g)
	if searching {
		m.sidebarSearch = ""
		path := g.Path
		fairy.Go(func() {
			if i := s.folderListIndex(s.folderRows(), path); i >= 0 {
				s.win.ScrollToRow("mod.folders", i)
			}
		})
	}
}

// toggleExpanded opens or closes the sub folders of the folder at path. A folder closed from its pinned row lies
// above the rows left in view, so a closed folder is scrolled into view.
func (s *Shell) toggleExpanded(path string) {
	m := &s.mods
	m.expanded[path] = !m.expanded[path]
	m.folderTreeVer++
	if m.expanded[path] {
		return
	}
	if i := s.folderListIndex(s.folderRows(), path); i >= 0 {
		s.win.ScrollToRow("mod.folders", i)
	}
}

func (s *Shell) folderMenuItems(g mod.FolderGroup) []kit.MenuItem {
	m := &s.mods
	togglingFolder := m.busyPaths[g.Path]
	busy := m.bulkBusy || togglingFolder
	items := []kit.MenuItem{
		{
			Label:    T("page.mod.all_enabled"),
			Icon:     lucide.Circle,
			Loading:  m.bulkBusy,
			Disabled: busy,
			OnClick:  func() { s.setAllMods(g.Path, true) },
		},
		{
			Label:    T("page.mod.all_disabled"),
			Icon:     lucide.CircleOff,
			Loading:  m.bulkBusy,
			Disabled: busy,
			OnClick:  func() { s.setAllMods(g.Path, false) },
		},
	}
	if !s.isNteGame() {
		label, icon := T("page.mod.character-sidebar.disable-folder"), lucide.CircleOff
		if !g.IsEnabled {
			label, icon = T("page.mod.character-sidebar.enable-folder"), lucide.Circle
		}
		items = append(items, kit.MenuItem{
			Label: label, Icon: icon, Loading: togglingFolder, Disabled: busy,
			OnClick: func() { s.toggleFolder(g) },
		})
	}
	items = append(items,
		kit.MenuItem{Separator: true},
		kit.MenuItem{
			Label: T("page.mod.character-sidebar.open-in-explorer"), Icon: lucide.Folder,
			OnClick: func() { s.openPath(g.Path) },
		},
		kit.MenuItem{
			Label: T("page.mod.character-sidebar.create-folder"), Icon: lucide.FolderPlus,
			OnClick: func() { s.openFolderDraft(g) },
		},
		kit.MenuItem{
			Label: T("page.mod.character-sidebar.delete-folder"), Icon: lucide.Trash, Danger: true,
			OnClick: func() { s.deleteFolder(g) },
		},
		kit.MenuItem{Separator: true},
	)
	if !m.persistent[g.Path] {
		label, icon := T("page.mod.character-sidebar.expand-subgroups"), lucide.FolderTree
		if m.expanded[g.Path] {
			label, icon = T("page.mod.character-sidebar.collapse-subgroups"), lucide.FolderMinus
		}
		items = append(
			items,
			kit.MenuItem{Label: label, Icon: icon, OnClick: func() { s.toggleExpanded(g.Path) }},
		)
	}
	persist, persistIcon := T("page.mod.character-sidebar.persist-subgroups"), lucide.FolderTree
	if m.persistent[g.Path] {
		persist, persistIcon = T("page.mod.character-sidebar.unpersist-subgroups"), lucide.FolderMinus
	}
	items = append(
		items,
		kit.MenuItem{Label: persist, Icon: persistIcon, OnClick: func() { s.togglePersistent(g.Path) }},
	)
	if g.IsManualSubGroup {
		items = append(items, kit.MenuItem{
			Label: T("page.mod.character-sidebar.unmark-manual-subgroup"), Icon: lucide.FolderMinus,
			OnClick: func() { s.setManualSubGroup(g.Path, false) },
		})
	}
	if !s.isNteGame() {
		items = append(items, kit.MenuItem{Separator: true}, kit.MenuItem{
			Label: T("page.mod.character-sidebar.set-character"), Icon: lucide.User,
			OnClick: func() { s.openCharacterDraft(g) },
		})
	}
	if sub := s.classificationMenu(g); sub != nil {
		items = append(items, kit.MenuItem{Separator: true}, *sub)
	}
	if fixer := s.modFixerMenu(g.Path); fixer != nil {
		items = append(items, kit.MenuItem{Separator: true}, *fixer)
	}
	return items
}

// classificationMenu assigns the folder to one group per classification. A folder too deep to assign keeps the
// menu while it carries an assignment, so it can be cleared.
func (s *Shell) classificationMenu(g mod.FolderGroup) *kit.MenuItem {
	m := &s.mods
	canAssign := true
	if game := s.gameConfig(); game != nil {
		canAssign = canAssignClassification(game.ModFolderPath, g.Path)
	}
	assigned := false
	for _, c := range m.classifications {
		if g.Classifications[c.ID] != "" {
			assigned = true
		}
	}
	if len(m.classifications) == 0 || !canAssign && !assigned {
		return nil
	}
	var subs []kit.MenuItem
	for _, c := range m.classifications {
		current := g.Classifications[c.ID]
		known := slices.ContainsFunc(c.Groups, func(item mod.ClassificationGroup) bool { return item.ID == current })
		classificationID := c.ID
		items := []kit.MenuItem{{
			Label: T("page.mod.character-sidebar.classification.unassigned"), Radio: true, Checked: !known,
			OnClick: func() { s.assignClassification(g.Path, classificationID, nil) },
		}}
		for _, item := range c.Groups {
			id := item.ID
			items = append(items, kit.MenuItem{
				Label: item.Name, Radio: true, Checked: known && current == id, Disabled: !canAssign,
				OnClick: func() { s.assignClassification(g.Path, classificationID, &id) },
			})
		}
		subs = append(subs, kit.MenuItem{Label: c.Name, Submenu: items})
	}
	return &kit.MenuItem{Label: T("page.mod.character-sidebar.classification.assign"), Icon: lucide.Tags, Submenu: subs}
}

func (s *Shell) assignClassification(path, classificationID string, groupID *string) {
	s.background(func(ctx context.Context) {
		err := s.deps.Mod.SetCharacterClassification(ctx, path, classificationID, groupID)
		if err != nil {
			s.post(func() {
				s.showClassificationError(err)
				if strings.Contains(err.Error(), "CLASSIFICATION_NOT_FOUND") {
					s.loadClassifications()
				}
			})
		}
	})
}

func (s *Shell) togglePersistent(path string) {
	m := &s.mods
	expanded := !m.persistent[path]
	if expanded {
		m.persistent[path] = true
		m.expanded[path] = true
	} else {
		delete(m.persistent, path)
	}
	m.folderTreeVer++
	mods := s.deps.Mod
	s.saveExpandedGroups(func(ctx context.Context) error { return mods.SetGroupExpanded(ctx, path, expanded) })
}

func (s *Shell) setAllMods(path string, enabled bool) {
	m := &s.mods
	if m.bulkBusy {
		return
	}
	m.bulkBusy = true
	s.background(func(ctx context.Context) {
		var err error
		if enabled {
			err = s.deps.Mod.EnableAll(ctx, path)
		} else {
			err = s.deps.Mod.DisableAll(ctx, path)
		}
		fairy.Go(func() {
			m.bulkBusy = false
			if err != nil {
				s.toasts.Show(kit.ToastError, err.Error(), "")
			}
			if m.group != nil && m.group.Path == path {
				s.refreshListing()
			}
			if _, ok := m.subGroups[path]; ok {
				s.loadSubGroups(path, false)
			}
		})
	})
}

// toggleFolder renames the folder with or without the DISABLED prefix and follows the new path at once, as the
// route drops a selection missing from the listed folders.
func (s *Shell) toggleFolder(g mod.FolderGroup) {
	m := &s.mods
	m.busyPaths[g.Path] = true
	s.background(func(ctx context.Context) {
		newPath, err := s.deps.Mod.ToggleFolder(ctx, g.Path)
		if err != nil {
			s.modError(
				err,
				"toggle-folder",
				map[string]any{"groupPath": g.Path, "groupName": g.Name, "enable": !g.IsEnabled},
			)
		}
		fairy.Go(func() {
			delete(m.busyPaths, g.Path)
			if err != nil {
				s.showModToggleError(err)
				return
			}
			for i := range m.characters {
				if m.characters[i].Path == g.Path {
					m.characters[i].Path, m.characters[i].IsEnabled = newPath, !m.characters[i].IsEnabled
				}
			}
			m.folderTreeVer++
			s.renameFolderPath(g.Path, newPath)
			s.refreshFolders()
			s.refreshFixInspections()
		})
	})
}

func (s *Shell) setManualSubGroup(path string, enabled bool) {
	m := &s.mods
	s.background(func(ctx context.Context) {
		err := s.deps.Mod.SetManualSubGroup(ctx, path, enabled)
		fairy.Go(func() {
			if err != nil {
				s.toasts.Show(kit.ToastError, err.Error(), "")
				return
			}
			if !enabled && m.group != nil && m.group.Path == path {
				parent := parentPath(path)
				s.selectGroup(&mod.FolderGroup{Name: modname.StripDisabled(parentBase(parent)), Path: parent,
					IsEnabled: !modname.IsDisabled(parentBase(parent))})
			}
			clear(m.manualGroups)
			m.folderTreeVer++
			s.refreshFolders()
			s.refreshListing()
		})
	})
}

func (s *Shell) deleteFolder(g mod.FolderGroup) {
	s.confirmTrash(g.Path, T("page.mod.dialog.delete-folder.title"),
		T("page.mod.dialog.delete-folder.description", "name", g.Name),
		T("page.mod.dialog.delete-folder.#.failed"), func() {
			if parent := parentPath(g.Path); parent != "" {
				if _, ok := s.mods.subGroups[parent]; ok {
					s.loadSubGroups(parent, false)
				}
			}
			s.refreshFolders()
			s.refreshFixInspections()
		})
}

// dropOnFolder sets a single dropped preview image or video as the folder's preview, and imports dropped
// folders or archives as mods into the folder.
func (s *Shell) dropOnFolder(g mod.FolderGroup, paths []string) {
	if len(paths) == 1 && isPreviewMedia(paths[0]) {
		s.dropFolderPreview(g, paths)
		return
	}
	s.dropIntoGroup(g.Path, paths)
}

// dropFolderPreview makes a dropped image or video the folder's preview, asking first when it has its own.
func (s *Shell) dropFolderPreview(g mod.FolderGroup, paths []string) {
	if len(paths) != 1 || !isPreviewMedia(paths[0]) {
		s.toasts.Show(kit.ToastWarning, T("page.mod.toast.preview-drop.unsupported"), "")
		return
	}
	path := paths[0]
	if !hasOwnPreview(g.Path, g.Preview) {
		s.saveFolderPreview(g, path)
		return
	}
	s.Confirm(Confirmation{
		Title:       T("page.mod.dialog.overwrite-preview.title"),
		Description: T("page.mod.dialog.overwrite-preview.description", "name", g.Name),
		OnResult: func(confirmed bool) {
			if confirmed {
				s.saveFolderPreview(g, path)
			}
		},
	})
}

func (s *Shell) saveFolderPreview(g mod.FolderGroup, file string) {
	m := &s.mods
	s.background(func(ctx context.Context) {
		_, err := s.deps.Mod.PastePreview(ctx, g.Path, file, "path", g.Preview)
		if err != nil {
			s.modError(err, "drop-folder-preview", map[string]any{"path": g.Path, "file": file})
		}
		fairy.Go(func() {
			if err != nil {
				s.toasts.Show(kit.ToastError, T("page.mod.toast.preview-drop.error"), "")
				return
			}
			if parent := parentPath(g.Path); parent != "" {
				if _, ok := m.subGroups[parent]; ok {
					s.loadSubGroups(parent, false)
				}
				if _, ok := m.manualGroups[parent]; ok {
					s.loadSubGroups(parent, true)
				}
			}
			s.refreshFolders()
			s.refreshListing()
		})
	})
}

type folderDraft struct {
	parent mod.FolderGroup
	name   string
	busy   bool
}

func (s *Shell) openFolderDraft(parent mod.FolderGroup) {
	s.mods.folderDraft = &folderDraft{parent: parent}
}

// folderNameError checks a trimmed folder name before it is sent; the backend checks the Windows naming rules.
func folderNameError(name string) string {
	switch {
	case name == "":
		return T("page.mod.dialog.create-folder.#.invalid-name")
	case len([]rune(name)) > 255:
		return T("page.mod.dialog.create-folder.#.too-long")
	}
	return ""
}

func (s *Shell) folderDraftDialog(cx *fairy.Cx) {
	m := &s.mods
	d := m.folderDraft
	if d == nil {
		return
	}
	// Reads d.name when called: the Enter or click that commits an IME composition submits before this view is
	// built again, so a name captured during the build lacks the last composed syllable.
	submit := func(string) {
		name := strings.TrimSpace(d.name)
		if d.busy || folderNameError(name) != "" {
			return
		}
		d.busy = true
		parent := d.parent.Path
		s.background(func(ctx context.Context) {
			path, err := s.deps.FS.Mkdir(parent, name)
			fairy.Go(func() {
				d.busy = false
				if err != nil {
					s.showCreateFolderError(err)
					return
				}
				m.folderDraft = nil
				m.expanded[parent] = true
				m.folderTreeVer++
				if _, ok := m.subGroups[parent]; ok {
					s.loadSubGroups(parent, false)
				}
				s.refreshFolders()
				s.selectGroup(&mod.FolderGroup{Name: name, Path: path, IsEnabled: true})
			})
		})
	}
	name := strings.TrimSpace(d.name)
	invalid := ""
	if d.name != "" {
		invalid = folderNameError(name)
	}
	field := kit.TextField(d.name, func(v string) { d.name = v },
		kit.Placeholder(T("page.mod.dialog.create-folder.name-placeholder")), kit.Invalid(invalid != ""),
		kit.Disabled(d.busy))
	field.AutoFocus().OnSubmit(submit)
	body := fairy.Col(field).Gap(6)
	if invalid != "" {
		body.Child(fairy.Text(invalid).FontSize(12).Color(kit.T().Destructive))
	}
	close := func() {
		if !d.busy {
			m.folderDraft = nil
		}
	}
	kit.ShowDialog(cx, kit.DialogProps{
		Title:       T("page.mod.dialog.create-folder.title"),
		Description: T("page.mod.dialog.create-folder.description", "name", d.parent.Name),
		Body:        body,
		Actions: []*fairy.El{
			kit.Button(T("g.cancel"), close, kit.Ghost, kit.Disabled(d.busy)),
			kit.Button(T("g.create"), func() { submit(d.name) }, kit.Loading(d.busy),
				kit.Disabled(name == "" || invalid != "")),
		},
		OnClose: close,
		Key:     "mod.create-folder",
	})
}

func (s *Shell) showCreateFolderError(err error) {
	switch {
	case errors.Is(err, platform.ErrInvalidGroupName), strings.Contains(err.Error(), "INVALID_WINDOWS_FILENAME"):
		s.toasts.Show(kit.ToastError, T("page.mod.dialog.create-folder.#.invalid-name"), "")
	case strings.Contains(err.Error(), "ALREADY_EXISTS"):
		s.toasts.Show(kit.ToastWarning, T("page.mod.dialog.create-folder.#.already-exists"), "")
	default:
		s.toasts.Show(kit.ToastError, T("page.mod.dialog.create-folder.#.failed"), "")
	}
}

// switchModSearch moves focus between the folder search and the mod search, starting at the folder search.
func (s *Shell) switchModSearch() {
	if s.win.Focused("mod.folder-search") && s.mods.group != nil {
		s.win.Focus("mod.search")
		return
	}
	s.win.Focus("mod.folder-search")
}
