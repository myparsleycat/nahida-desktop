package ui

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/tools"
)

const (
	modSidebarWidthDefault float32 = 256
	modSidebarWidthMin     float32 = 220
	modSidebarWidthMax     float32 = 480
	// modRefreshDelay merges the watcher events of one change, which can reach both the game and the folder
	// watcher, into one rescan.
	modRefreshDelay = 100 * time.Millisecond
)

// modScreen is the state of the mod screen. It lives on the UI thread; loads run in the background and hand
// their results back with fairy.Go, dropping a result that a newer load or another selection made stale.
type modScreen struct {
	started        bool
	games          []mod.GameConfig
	gamesLoaded    bool
	gamesErr       error
	gamesSeq       int
	gameID         string
	onPage         bool
	runningGameSeq int

	characters     []mod.FolderGroup
	charactersSeq  int
	charactersBusy bool
	charactersErr  error
	// subGroups and manualGroups cache folder listings by parent path; a missing entry is loaded when a row
	// needs it.
	subGroups     map[string][]mod.FolderGroup
	manualGroups  map[string][]mod.FolderGroup
	loadingSub    map[string]bool
	loadingManual map[string]bool
	expanded      map[string]bool
	persistent    map[string]bool
	expandedSeq   uint64
	collapsed     map[string]bool

	classifications      []mod.Classification
	classificationsSeq   uint64
	classificationEditor *classificationEditor
	presets              []mod.Preset
	presetsSeq           uint64

	group       *mod.FolderGroup
	listing     *mod.FolderGroup
	listingFull bool
	listingErr  error
	listingSeq  int
	watchGame   context.CancelFunc
	watchGroup  context.CancelFunc

	sidebarSearch string
	folderSort    string
	folderDesc    bool
	hideEmpty     bool
	windowWidth   float32
	sidebarWidth  float32
	resizeFrom    float32
	// scrolledFolder is the selected folder the sidebar last scrolled to or the user clicked.
	scrolledFolder string
	// dropTarget is the key of the element under files being dragged over the window.
	dropTarget string

	folderTreeVer      uint64
	folderRowsKey      folderRowsKey
	folderRowsCache    []folderRow
	folderParentsCache []int

	search   string
	sortType string
	sortDesc bool
	list     bool
	iniShut  map[string]bool
	hover    string

	filterKey modFilterKey
	filtered  []mod.ModInfo
	// downloading and placeholders hold the lowercased paths of the listed mods that downloads are writing,
	// and of those among them that exist only as a download so far.
	downloading  map[string]bool
	placeholders map[string]bool

	// downloadResolved holds the downloads already matched to a folder, downloadPicked the download during
	// which the user chose a folder, and downloadTarget a match waiting for its game's folders.
	downloadResolved map[string]bool
	downloadPicked   string
	downloadTarget   *downloadTarget

	toggleLockRoot      string
	toggleLockSeq       uint64
	toggleLockSearching bool
	toggleLockSessions  []*modToggleLockSession
	pendingEnable       map[string]bool
	stepping            map[string]bool
	gameBanana          gameBananaSource
	bulkBusy            bool
	busyPaths           map[string]bool
	presetBusy          bool

	refreshPending bool
	refreshGame    bool

	folderDraft *folderDraft
	// characterDraft is the dialog that assigns a catalog character to a folder.
	characterDraft *characterDraft
	renameDraft    *renameDraft
	keyEdit        *modKeyEdit
	pasteDraft     *pasteDraft
	openPreset     *mod.Preset
	presetDraft    *presetDraft
	// togglePresets is the toggle preset dialog open on one mod.
	togglePresets *togglePresetsDialog
	// togglePresetMenus holds the toggle preset menus of the mod cards that were opened, by mod path.
	togglePresetMenus map[string]*togglePresetMenu
	// savedTogglePresets records by mod path whether the mod has saved toggle presets. false also covers a lookup
	// still running or failed. savedTogglePresetsGen discards lookups started before the record was last cleared.
	savedTogglePresets    map[string]bool
	savedTogglePresetsGen int
	extractAsks           []extractAsk
	gameDraft             *gameDraft
	gameRename            *gameRenameDraft
	nteLaunch             *nteLaunchDraft
	nteStarting           bool
	// nteProgress is the last NTE bootstrap progress event, which adding or editing an NTE game shows.
	nteProgress *mod.NteBootstrapProgress
	urlDownload *urlDownloadDraft
	// lightbox is the mod whose preview gallery is shown large.
	lightbox *modLightbox

	// modelPreviews holds the mod grid's rendered model previews.
	modelPreviews modelPreviews
	// mergeMode makes a click select a mod for merging instead of toggling it.
	mergeMode     bool
	mergeSelected map[string]bool
	mergeDraft    *mergeDraft

	conflict *conflictDraft
	// bisectBusy is set while a bisect action runs, on whichever screen started it.
	// texture is the texture resizer open on one mod.
	texture *textureWorkspace
	fix     fixRunner
	// fixInspections lists the mods that need a fix; pendingFix is the one whose fixer opens once games load.
	fixInspections tools.FixInspectionSnapshot
	pendingFix     *tools.FixInspectionRecord
	outline        *outlineDraft
	gimi           *gimiDraft
	glossMask      *glossMaskEditor
	// viewer is the model viewer dialog open on one mod.
	viewer *ModelViewer
}

func newModScreen() modScreen {
	return modScreen{
		subGroups:          map[string][]mod.FolderGroup{},
		manualGroups:       map[string][]mod.FolderGroup{},
		loadingSub:         map[string]bool{},
		loadingManual:      map[string]bool{},
		expanded:           map[string]bool{},
		persistent:         map[string]bool{},
		collapsed:          map[string]bool{},
		iniShut:            map[string]bool{},
		togglePresetMenus:  map[string]*togglePresetMenu{},
		savedTogglePresets: map[string]bool{},
		busyPaths:          map[string]bool{},
		pendingEnable:      map[string]bool{},
		stepping:           map[string]bool{},
		mergeSelected:      map[string]bool{},
		downloadResolved:   map[string]bool{},
		folderSort:         "name",
		sortType:           "name",
	}
}

func (s *Shell) registerModEvents(on func(string, func([]any))) {
	on(gamelink.EventState, func([]any) { s.refreshModToggleLocks() })
	on(gamelink.EventToggleLocks, func([]any) { s.refreshModToggleLocks() })
	on("mod:update-game", func([]any) { s.scheduleModRefresh(true) })
	on("mod:update-mods", func([]any) { s.scheduleModRefresh(false) })
	on(mod.EventExpandedGroupsChanged, func([]any) {
		if s.mods.started {
			s.loadExpandedGroups()
		}
	})
	on(mod.EventClassificationsChanged, func([]any) {
		if s.mods.gameID != "" {
			s.loadClassifications()
			s.refreshFolders()
		}
	})
	on(mod.EventPresetsChanged, func([]any) {
		if s.mods.gameID != "" {
			s.loadPresets()
		}
	})
	on(mod.EventTogglePresetsChanged, func([]any) { s.togglePresetsChanged() })
	on("download:completed", func(data []any) {
		info, _ := first(data).(map[string]string)
		if info == nil {
			if raw, ok := first(data).(map[string]any); ok {
				info = map[string]string{}
				for key, value := range raw {
					info[key], _ = value.(string)
				}
			}
		}
		s.modDownloadCompleted(info["path"], info["name"])
	})
	on("mod:nte-bootstrap-progress", func(data []any) {
		if progress, ok := first(data).(mod.NteBootstrapProgress); ok {
			s.mods.nteProgress = &progress
		}
	})
	s.registerFixEvents(on)
}

// background runs work once startup maintenance is done, as the Wails service guard made every Mod call
// wait. Work does not run when the application shuts down first.
func (s *App) background(work func(ctx context.Context)) {
	runAfter(context.Background(), s.deps.Ready, work)
}

func (s *App) backgroundQuery(work func(context.Context)) {
	s.background(work)
}

func (s *Shell) backgroundQuery(work func(context.Context)) {
	runAfter(s.ctx, s.deps.Ready, work)
}

// backgroundRead can read the mod library as soon as importer Mods links are repaired.
func (s *Shell) backgroundRead(work func(context.Context)) {
	ready := s.deps.LibraryReady
	if ready == nil {
		ready = s.deps.Ready
	}
	runAfter(s.ctx, ready, work)
}

func runAfter(ctx context.Context, ready func(context.Context) error, work func(context.Context)) {
	go func() {
		if ready != nil {
			if err := ready(ctx); err != nil {
				return
			}
		}
		if ctx.Err() == nil {
			work(ctx)
		}
	}()
}

func (s *Shell) modError(err error, operation string, fields map[string]any) {
	_ = infra.ReportError(s.deps.Log, err, "Mod", infra.Diagnostic{Operation: operation, Fields: fields})
}

// startMods loads the games the first time the screen shows.
func (s *Shell) startMods() {
	m := &s.mods
	if m.started {
		return
	}
	m.started = true
	// Starts loading the setting before the folders arrive, so the first search already uses the stored value.
	s.settingsLoaded(setting.KeyModSidebarSearchParents)
	s.loadFixLists()
	s.loadExpandedGroups()
	s.loadGames(true)
}

func (s *Shell) loadExpandedGroups() {
	m := &s.mods
	m.expandedSeq++
	seq := m.expandedSeq
	s.backgroundRead(func(ctx context.Context) {
		expanded, err := s.deps.Mod.GetExpandedGroups(ctx)
		if err != nil {
			s.modError(err, "read-expanded-groups", nil)
			return
		}
		s.post(func() {
			if seq != m.expandedSeq {
				return
			}
			persistent := make(map[string]bool, len(expanded))
			for _, path := range expanded {
				persistent[path] = true
				if !m.persistent[path] {
					m.expanded[path] = true
				}
			}
			m.persistent = persistent
			m.folderTreeVer++
		})
	})
}

// syncModRoute records entering or leaving the mod screen. Entering it again checks the running game, so a game
// launched since the last visit becomes the selection.
func (s *Shell) syncModRoute() {
	m := &s.mods
	active := s.router.Current() == RouteMod
	if active == m.onPage {
		return
	}
	m.onPage = active
	if active && m.started {
		s.selectRunningGame(s.modOperations.selection)
	}
}

func (s *Shell) canSelectRunningGame(selection uint64) bool {
	m, tools := &s.mods, &s.tools
	return selection == s.modOperations.selection && s.router.Current() == RouteMod &&
		s.download == nil && !tools.wallpaper.pickingMod &&
		s.confirms.len() == 0 && m.pendingFix == nil && !m.fix.preparing && m.fix.wuwa == nil &&
		m.fix.zzmi == nil && !s.fixRunning() && !m.mergeMode && m.mergeDraft == nil &&
		m.folderDraft == nil && m.characterDraft == nil && m.renameDraft == nil && m.keyEdit == nil &&
		m.pasteDraft == nil && m.openPreset == nil && m.presetDraft == nil && m.togglePresets == nil &&
		m.classificationEditor == nil && m.gameDraft == nil && m.gameRename == nil && m.nteLaunch == nil &&
		m.urlDownload == nil && m.lightbox == nil && m.conflict == nil && m.texture == nil &&
		m.outline == nil && m.gimi == nil && m.glossMask == nil && m.viewer == nil && !m.bulkBusy && len(m.busyPaths) == 0 &&
		tools.bodyShapeDialog == nil && tools.touchDialog == nil && tools.liquidDialog == nil &&
		tools.computeAnimDialog == nil && tools.videoTextureDialog == nil
}

func (s *Shell) selectRunningGame(selection uint64) {
	m := &s.mods
	if !s.canSelectRunningGame(selection) {
		return
	}
	if !m.gamesLoaded {
		// A launch may finish after the first load took its process snapshot.
		if m.started {
			s.loadGames(true)
		}
		return
	}
	m.runningGameSeq++
	seq := m.runningGameSeq
	s.backgroundRead(func(ctx context.Context) {
		running, err := s.deps.Mod.GetPreviousFocusedGame(ctx)
		if err != nil || running == nil {
			return
		}
		s.post(func() {
			if seq == m.runningGameSeq {
				s.applyRunningGame(*running, selection)
			}
		})
	})
}

func (s *Shell) applyRunningGame(id string, selection uint64) {
	if id != s.mods.gameID && s.canSelectRunningGame(selection) && s.gameConfigByID(id) != nil {
		s.setGame(id, false)
	}
}

// loadGames reads the games. On the first load it restores the game the user had open: the game whose window
// was focused last, then the last selected one, then the first.
func (s *Shell) loadGames(restore bool) {
	m := &s.mods
	restore = restore || !m.gamesLoaded
	m.gamesSeq++
	m.gamesErr = nil
	seq := m.gamesSeq
	s.backgroundRead(func(ctx context.Context) {
		games, err := s.deps.Mod.GetGames(ctx)
		if err != nil {
			s.modError(err, "read-games", nil)
		}
		choice := ""
		if restore && len(games) > 0 {
			has := func(id *string) bool {
				return id != nil && slices.ContainsFunc(games, func(g mod.GameConfig) bool { return g.ID == *id })
			}
			if focused, err := s.deps.Mod.GetPreviousFocusedGame(ctx); err == nil && has(focused) {
				choice = *focused
			} else if last, err := s.deps.Mod.GetLastGame(ctx); err == nil && has(last) {
				choice = *last
			}
		}
		fairy.Go(func() {
			if ctx.Err() != nil || seq != m.gamesSeq {
				return
			}
			if err != nil {
				m.gamesErr = err
				return
			}
			before := s.gameConfig()
			m.games, m.gamesLoaded, m.gamesErr = games, true, nil
			s.followModFolder(before)
			switch {
			// A download handed to the screen chooses its own game.
			case choice != "" && s.download == nil:
				s.setGame(choice, false)
			case len(games) > 0 && s.gameConfig() == nil:
				s.setGame(games[0].ID, true)
			case len(games) == 0 && m.gameID != "":
				s.setGame("", true)
			}
		})
	})
}

func (s *Shell) pendingFixGame() *mod.GameConfig {
	m := &s.mods
	record := m.pendingFix
	if record == nil || !m.gamesLoaded || m.fix.preparing {
		return nil
	}
	for i, game := range m.games {
		if !strings.EqualFold(deref(game.Importer), record.Result.Importer) {
			continue
		}
		match := record.GameID == game.ID
		if record.GameID == "" {
			match = platform.SameOrChildPath(game.ModFolderPath, record.ModPath)
		}
		if match {
			return &m.games[i]
		}
	}
	return nil
}

// followModFolder rereads the open game when the backend moved its mod folder with its importer folder, which
// leaves the listings of the old folder and its watcher behind.
func (s *Shell) followModFolder(before *mod.GameConfig) {
	m := &s.mods
	after := s.gameConfig()
	if before == nil || after == nil || before.ID != after.ID ||
		platform.SamePathFold(before.ModFolderPath, after.ModFolderPath) {
		return
	}
	s.refreshModToggleLocks()
	clear(m.subGroups)
	clear(m.manualGroups)
	m.folderTreeVer++
	s.selectGroup(nil)
	s.loadCharacters()
	s.watchModGame(after.ID)
}

func (s *Shell) gameConfig() *mod.GameConfig {
	return s.gameConfigByID(s.mods.gameID)
}

func (s *Shell) gameConfigByID(id string) *mod.GameConfig {
	m := &s.mods
	for i := range m.games {
		if m.games[i].ID == id {
			return &m.games[i]
		}
	}
	return nil
}

func (s *Shell) isNteGame() bool {
	game := s.gameConfig()
	return game != nil && importerOf(*game) == nteImporter
}

func (s *Shell) selectGame(id string) {
	s.modOperations.selection++
	s.setGame(id, true)
}

func (s *Shell) setGame(id string, persist bool) {
	m := &s.mods
	if persist {
		s.background(func(ctx context.Context) {
			if err := s.deps.Mod.SetLastGame(ctx, id); err != nil {
				s.modError(err, "save-last-game", map[string]any{"gameID": id})
			}
		})
	}
	if id == m.gameID && m.charactersSeq > 0 {
		return
	}
	m.gameID = id
	s.refreshModToggleLocks()
	m.characters, m.classifications, m.presets, m.charactersErr = nil, nil, nil, nil
	clear(m.subGroups)
	clear(m.manualGroups)
	m.folderTreeVer++
	m.sidebarSearch = ""
	s.selectGroup(nil)
	s.watchModGame(id)
	if id == "" {
		return
	}
	s.loadCharacters()
	s.loadPresets()
	s.loadClassifications()
}

func (s *Shell) watchModGame(id string) {
	if cancel := s.mods.watchGame; cancel != nil {
		cancel()
		s.mods.watchGame = nil
	}
	if id == "" {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.mods.watchGame = cancel
	runAfter(ctx, s.deps.Ready, func(ctx context.Context) {
		if err := s.deps.Mod.WatchGame(ctx, id); err != nil && !infra.IsCancellationError(err) {
			s.modError(err, "watch-game", map[string]any{"gameID": id})
		}
	})
}

func (s *Shell) loadCharacters() {
	m := &s.mods
	m.charactersSeq++
	seq, gameID := m.charactersSeq, m.gameID
	m.charactersBusy, m.charactersErr = true, nil
	s.backgroundRead(func(ctx context.Context) {
		groups, err := s.deps.Mod.GetCharacters(ctx, gameID, nil)
		if err != nil {
			s.modError(err, "read-characters", map[string]any{"gameID": gameID})
		}
		fairy.Go(func() {
			if seq != m.charactersSeq {
				return
			}
			m.charactersBusy = false
			if err != nil {
				m.charactersErr = err
				return
			}
			m.characters, m.charactersErr = groups, nil
			m.folderTreeVer++
			s.dropMissingSelection()
		})
	})
}

// dropMissingSelection clears a selected folder that is no longer below a listed folder.
func (s *Shell) dropMissingSelection() {
	m := &s.mods
	if m.group == nil {
		return
	}
	for _, top := range m.characters {
		if platform.SameOrChildPath(top.Path, m.group.Path) {
			return
		}
	}
	s.selectGroup(nil)
}

func (s *Shell) loadPresets() {
	m := &s.mods
	m.presetsSeq++
	gameID, seq := m.gameID, m.presetsSeq
	s.backgroundRead(func(ctx context.Context) {
		presets, err := s.deps.Mod.GetPresets(ctx, gameID)
		if err != nil {
			s.modError(err, "read-presets", map[string]any{"gameID": gameID})
			return
		}
		s.post(func() {
			if m.gameID == gameID && m.presetsSeq == seq {
				m.presets = presets
			}
		})
	})
}

func (s *Shell) loadClassifications() {
	m := &s.mods
	m.classificationsSeq++
	gameID, seq := m.gameID, m.classificationsSeq
	s.backgroundRead(func(ctx context.Context) {
		classifications, err := s.deps.Mod.GetClassifications(ctx, gameID)
		if err != nil {
			s.modError(err, "read-classifications", map[string]any{"gameID": gameID})
			return
		}
		s.post(func() {
			if m.gameID == gameID && m.classificationsSeq == seq {
				m.classifications = classifications
			}
		})
	})
}

// subGroupsOf returns the listing below path, loading it the first time.
func (s *Shell) subGroupsOf(path string, manual bool) []mod.FolderGroup {
	m := &s.mods
	cache, loading := m.subGroups, m.loadingSub
	if manual {
		cache, loading = m.manualGroups, m.loadingManual
	}
	groups, ok := cache[path]
	if !ok && !loading[path] {
		s.loadSubGroups(path, manual)
	}
	return groups
}

func (s *Shell) loadSubGroups(path string, manual bool) {
	m := &s.mods
	loading := m.loadingSub
	if manual {
		loading = m.loadingManual
	}
	loading[path] = true
	gameID := m.gameID
	s.backgroundRead(func(ctx context.Context) {
		var groups []mod.FolderGroup
		var err error
		if manual {
			groups, err = s.deps.Mod.GetManualSubGroups(ctx, path, nil)
		} else {
			groups, err = s.deps.Mod.GetSubGroups(ctx, path, nil)
		}
		if err != nil {
			s.modError(err, "read-sub-groups", map[string]any{"path": path, "manual": manual})
		}
		fairy.Go(func() {
			delete(loading, path)
			if m.gameID != gameID {
				return
			}
			if err != nil {
				groups = nil
			}
			if manual {
				m.manualGroups[path] = groups
			} else {
				m.subGroups[path] = groups
			}
			m.folderTreeVer++
		})
	})
}

// refreshFolders rescans the folder tree, keeping the shown listings until the new ones arrive.
func (s *Shell) refreshFolders() {
	m := &s.mods
	if m.gameID == "" {
		return
	}
	s.loadCharacters()
	for path := range m.subGroups {
		s.loadSubGroups(path, false)
	}
	for path := range m.manualGroups {
		s.loadSubGroups(path, true)
	}
}

func (s *Shell) scheduleModRefresh(game bool) {
	m := &s.mods
	if !m.started {
		return
	}
	m.refreshGame = m.refreshGame || game
	if m.refreshPending {
		return
	}
	m.refreshPending = true
	time.AfterFunc(modRefreshDelay, func() {
		fairy.Go(func() {
			game := m.refreshGame
			m.refreshPending, m.refreshGame = false, false
			s.refreshModToggleLocks()
			s.refreshFolders()
			if !game || m.group != nil {
				s.refreshListing()
			}
		})
	})
}

func (s *Shell) modDownloadCompleted(path, name string) {
	m := &s.mods
	if !m.started {
		return
	}
	s.refreshFolders()
	if m.group != nil && platform.SameOrChildPath(m.group.Path, path) {
		s.refreshListing()
	}
	if s.router.Current() == RouteMod && name != "" {
		s.toasts.Show(kit.ToastSuccess, T("page.mod.download_completed", "name", name), "")
	}
}

// modFocused rescans the folders when the window comes back, as changes made meanwhile may have been missed.
func (s *Shell) modFocused() {
	if s.mods.started && s.mods.gameID != "" {
		s.loadCharacters()
	}
}

// selectGroup shows the mods of group, or none.
func (s *Shell) selectGroup(group *mod.FolderGroup) {
	m := &s.mods
	if group != nil {
		s.modOperations.selection++
	}
	if group != nil && m.group != nil && m.group.Path == group.Path {
		m.group = group
		return
	}
	m.group, m.listing, m.listingFull, m.listingErr, m.hover, m.lightbox = group, nil, false, nil, "", nil
	m.search = ""
	m.listingSeq++
	m.modelPreviews.cancelRunning()
	s.setMergeMode(false)
	s.closeModelViewer()
	if group == nil {
		s.watchModGroup("")
		return
	}
	s.watchModGroup(group.Path)
	s.loadListing(true)
}

func (s *Shell) watchModGroup(path string) {
	if cancel := s.mods.watchGroup; cancel != nil {
		cancel()
		s.mods.watchGroup = nil
	}
	if path == "" {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.mods.watchGroup = cancel
	runAfter(ctx, s.deps.Ready, func(ctx context.Context) {
		if err := s.deps.Mod.WatchCharacter(ctx, path); err != nil && !infra.IsCancellationError(err) {
			s.modError(err, "watch-folder", map[string]any{"path": path})
		}
	})
}

// loadListing reads the mods of the selected folder. light shows the quick listing, which reads no INI, while
// the full one is scanned.
func (s *Shell) loadListing(light bool) {
	m := &s.mods
	if m.group == nil {
		return
	}
	m.listingSeq++
	m.listingErr = nil
	seq, path := m.listingSeq, m.group.Path
	s.backgroundQuery(func(ctx context.Context) {
		if light {
			group, err := s.deps.Mod.GetModsLight(ctx, path)
			fairy.Go(func() {
				if ctx.Err() == nil && err == nil && seq == m.listingSeq && !m.listingFull {
					m.listing = &group
				}
			})
		}
		group, err := s.deps.Mod.GetMods(ctx, path)
		if err != nil && !infra.IsCancellationError(err) {
			s.modError(err, "read-mods", map[string]any{"path": path})
		}
		fairy.Go(func() {
			if ctx.Err() != nil || seq != m.listingSeq {
				return
			}
			if err != nil {
				m.listingErr = err
				return
			}
			m.listing, m.listingFull, m.listingErr = &group, true, nil
			s.forgetSavedTogglePresets()
		})
	})
}

func (s *Shell) refreshListing() { s.loadListing(false) }

// applyListing shows a listing read after an action on the folder at path.
func (s *Shell) applyListing(path string, group mod.FolderGroup) {
	m := &s.mods
	if m.group != nil && m.group.Path == path {
		m.listingSeq++
		m.listing, m.listingFull, m.listingErr = &group, true, nil
	}
}

// renameFolderPath follows a folder rename in the expanded, persistent and selected paths.
func (s *Shell) renameFolderPath(oldPath, newPath string) {
	m := &s.mods
	rename := func(path string) string { return replacePathPrefix(path, oldPath, newPath) }
	renameSet := func(set map[string]bool) {
		next := map[string]bool{}
		for path, on := range set {
			next[rename(path)] = on
		}
		clear(set)
		maps.Copy(set, next)
	}
	renameSet(m.expanded)
	renameSet(m.persistent)
	m.folderTreeVer++
	mods := s.deps.Mod
	s.saveExpandedGroups(func(ctx context.Context) error { return mods.MoveExpandedGroups(ctx, oldPath, newPath) })
	if m.group != nil && platform.SameOrChildPath(oldPath, m.group.Path) {
		group := *m.group
		if platform.SamePathFold(group.Path, oldPath) {
			group.IsEnabled = !group.IsEnabled
		}
		group.Path = rename(group.Path)
		m.group = &group
		m.listingSeq++
		s.watchModGroup(group.Path)
		s.loadListing(true)
	}
}

func (s *Shell) saveExpandedGroups(write func(context.Context) error) {
	s.mods.expandedSeq++
	app := s.App
	app.preferences.queue.submit(func() {
		err := write(context.Background())
		if err == nil {
			return
		}
		_ = infra.ReportError(app.deps.Log, err, "Mod", infra.Diagnostic{Operation: "save-expanded-groups"})
		fairy.Go(func() {
			if main := app.main; main != nil && main.mods.started {
				main.loadExpandedGroups()
			}
		})
	})
}

func replacePathPrefix(path, oldPath, newPath string) string {
	if !platform.SameOrChildPath(oldPath, path) {
		return path
	}
	return newPath + path[len(oldPath):]
}

func parentPath(path string) string {
	parent := filepath.Dir(path)
	if parent == path || parent == "." {
		return ""
	}
	return parent
}

// modSidebarWidth is the stored width of the folder sidebar, clamped as the React screen did.
func (s *Shell) modSidebarWidth() float32 {
	m := &s.mods
	if m.sidebarWidth > 0 {
		return m.sidebarWidth
	}
	if !s.settingsLoaded(setting.KeyModCharacterSidebarWidth) {
		return modSidebarWidthDefault
	}
	width := float32(s.intSetting(setting.KeyModCharacterSidebarWidth))
	if width <= 0 {
		width = modSidebarWidthDefault
	}
	return min(max(width, modSidebarWidthMin), modSidebarWidthMax)
}

func (s *Shell) modPage(cx *fairy.Cx) *fairy.El {
	s.startMods()
	picking := s.tools.wallpaper.pickingMod
	if !picking {
		if s.pendingFixGame() != nil {
			s.applyPendingFix()
		}
		s.resolveDownloadTarget()
		s.applyDownloadTarget()
	}
	t := kit.T()
	m := &s.mods
	m.windowWidth, _ = cx.Size()
	m.dropTarget = cx.FileDropTarget()
	content := fairy.Col().Key("mod.content").Grow(1).MinW(0).HFull().Clip().Fill(t.Background.Alpha(0.7))
	if picking {
		content.Child(s.wallpaperModSelectionBar())
	}

	if m.group != nil {
		content.Child(s.modHeader())
	}
	content.Child(s.modBody(cx))
	if !picking && m.group != nil {
		group := m.group
		content.OnFileDrop(func(drop fairy.FileDrop) { s.dropIntoGroup(group.Path, drop.Paths) }).
			DropFill(t.Accent.Alpha(0.08)).DropBorder(t.Accent)
		if m.dropTarget == "mod.content" {
			content.Child(s.modDropHint(group.Name))
		}
	}
	if !picking {
		if s.download != nil {
			content.Child(s.downloadOverlay())
		}
		s.showModDialogs(cx)
	}
	return fairy.Row(s.modSidebar(cx), content).WFull().HFull().OnKey(s.modPageKey)
}

func (s *Shell) modPageKey(k keyboard.KeyEvent) bool {
	if !k.Is(keyboard.KeyEscape, 0) {
		return false
	}
	switch {
	case s.tools.wallpaper.pickingMod:
		s.finishWallpaperModPick(false)
	case s.mods.mergeMode:
		s.setMergeMode(false)
	case s.win != nil && s.win.Focused("mod.folder-search") && s.mods.sidebarSearch != "":
		s.setFolderSearch("")
	case s.mods.search != "":
		s.setModSearch("")
	default:
		return false
	}
	return true
}

// folderDropHint covers a sidebar folder while files dragged over it would be added to it.
func folderDropHint(name string) *fairy.El {
	t := kit.T()
	hint := fairy.Box(fairy.Text(T("page.mod.character-sidebar.add-to-character", "name", name)).FontSize(14).LineHeight(20).
		Bold().Ellipsis()).
		Absolute().
		Inset(0).
		Center().
		PadXY(8, 0).
		Border(2, t.Primary).
		BorderDashed().
		Fill(t.Background.Alpha(0.8)).
		PassThrough()
	return frosted(hint, 4)
}

func (s *Shell) modDropHint(name string) *fairy.El {
	return dropOverlay(T("page.mod.dad_section.title", "name", name), T("page.mod.dad_section.description"))
}

// dropOverlay covers a file list while dragged files would be added to it.
func dropOverlay(title, description string) *fairy.El {
	t := kit.T()
	overlay := fairy.Col(
		fairy.Text(title).FontSize(24).LineHeight(32).Bold().TextAlign(fairy.TextCenter),
		fairy.Text(description).FontSize(14).LineHeight(20).Color(t.MutedForeground).TextAlign(fairy.TextCenter).
			MarginEdges(8, 0, 0, 0),
	).Absolute().Inset(0).Center().Border(2, t.Primary).BorderDashed().Fill(t.Background.Alpha(0.8)).PassThrough()
	return frosted(overlay, 4)
}

func modListingKey(groupPath, modPath string) string { return groupPath + "\x00" + modPath }

func formatModTime(mtime float64, withTime bool) string {
	return formatDateTime(time.UnixMilli(int64(mtime)), withTime)
}
