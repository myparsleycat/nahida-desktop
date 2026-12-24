package mod

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/transfer"
)

type WuwaMod struct {
	GameID      string
	Game        string
	DirectoryID string
	Path        string
	Relative    string
	Active      bool
	Downloading bool
}

type WuwaMods struct {
	Registered  bool
	Mods        []WuwaMod
	Unavailable map[string][]string
	transfers   *transfer.Transfer
}

func (mods WuwaMods) GuardDownloads(ctx context.Context) (transfer.DownloadPaths, func(), error) {
	return mods.transfers.GuardActiveDownloadPaths(ctx)
}

func (m *Mod) wuwaGames(ctx context.Context) ([]GameConfig, []string, error) {
	games, err := m.listGames(ctx)
	if err != nil {
		return nil, nil, err
	}
	var result []GameConfig
	var unresolved []string
	seen := map[string]bool{}
	for _, game := range games {
		if !gameUsesImporter(game, "WWMI") {
			continue
		}
		root, err := platform.FinalPath(game.ModFolderPath)
		if err != nil {
			unresolved = append(unresolved, game.ModFolderPath)
			game.ModFolderPath = ""
		} else {
			key := strings.ToLower(root)
			if seen[key] {
				continue
			}
			seen[key] = true
			game.ModFolderPath = root
		}
		result = append(result, game)
	}
	return result, unresolved, nil
}

func (m *Mod) ListWuwaMods(ctx context.Context) (WuwaMods, error) {
	games, _, err := m.wuwaGames(ctx)
	if err != nil || len(games) == 0 {
		return WuwaMods{}, err
	}
	groups, err := m.loadManualSubGroups(ctx)
	if err != nil {
		return WuwaMods{}, err
	}
	expanded, err := m.storedExpandedGroups(ctx)
	if err != nil {
		return WuwaMods{}, err
	}
	listing := wuwaListing{
		result:   WuwaMods{Registered: true, Unavailable: map[string][]string{}, transfers: m.transfer},
		expanded: map[string]bool{},
	}
	defer listing.failures.Report(m.log, "Mod", "WuwaModFixer.list")
	release, err := diskio.AcquireDir(ctx, expanded...)
	if err != nil {
		return WuwaMods{}, err
	}
	for _, path := range expanded {
		if physical, err := platform.FinalPath(path); err == nil {
			listing.expanded[strings.ToLower(physical)] = true
		}
	}
	release()
	for _, game := range games {
		if game.ModFolderPath == "" {
			listing.result.Unavailable[game.ID] = []string{""}
			continue
		}
		listing.game = game
		listing.manual = make(map[string]bool, len(groups[game.ID]))
		for _, path := range groups[game.ID] {
			listing.manual[path] = true
		}
		release, err := diskio.AcquireDir(ctx, game.ModFolderPath)
		if err != nil {
			return WuwaMods{}, err
		}
		listing.listGroup(ctx, game.ModFolderPath, "", true)
		release()
		if err := ctx.Err(); err != nil {
			return WuwaMods{}, err
		}
	}

	paths, unlock, err := listing.result.GuardDownloads(ctx)
	if err != nil {
		return WuwaMods{}, err
	}
	unlock()
	for i := range listing.result.Mods {
		item := &listing.result.Mods[i]
		item.Downloading = item.Active && paths.Overlaps(item.Path)
	}
	return listing.result, nil
}

type wuwaListing struct {
	game     GameConfig
	expanded map[string]bool
	manual   map[string]bool
	result   WuwaMods
	failures infra.DiagnosticBatch
}

func (l *wuwaListing) unavailable(relative string, err error) {
	l.failures.Add(err)
	l.result.Unavailable[l.game.ID] = append(l.result.Unavailable[l.game.ID], relative)
}

func (l *wuwaListing) listGroup(ctx context.Context, dir, relative string, active bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		l.unavailable(relative, err)
		return
	}
	siblings := modname.EntrySiblings(entries)
	childrenAreGroups := relative == "" || l.expanded[strings.ToLower(dir)]
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		if !entry.IsDir() {
			continue
		}
		rel := filepath.Join(relative, siblings.Display(entry.Name()))
		info, err := entry.Info()
		if err != nil {
			l.unavailable(rel, err)
			continue
		}
		if isReparsePoint(info) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		enabled := active && !modname.IsDisabled(entry.Name())
		if childrenAreGroups || l.manual[manualRelativePath(rel)] {
			l.listGroup(ctx, path, rel, enabled)
			continue
		}
		physical, id, err := platform.RegularDirectoryIdentity(path)
		if err != nil {
			l.unavailable(rel, err)
			continue
		}
		if !platform.SamePathFold(physical, path) {
			l.unavailable(rel, platform.ErrDirectoryIdentity)
			continue
		}
		l.result.Mods = append(l.result.Mods, WuwaMod{
			GameID: l.game.ID, Game: l.game.Game, DirectoryID: id, Path: path, Relative: rel, Active: enabled,
		})
	}
}

func (m *Mod) ResolveWuwaMod(ctx context.Context, target WuwaMod) (string, error) {
	current, err := m.ListWuwaMods(ctx)
	if err != nil {
		return "", err
	}
	for _, item := range current.Mods {
		if item.Active && !item.Downloading && item.GameID == target.GameID && item.DirectoryID == target.DirectoryID &&
			platform.SamePathFold(item.Path, target.Path) {
			return item.Path, nil
		}
	}
	return "", errors.New("selected Wuwa mod is no longer available")
}

func (m *Mod) WatchWuwaMods(ctx context.Context, change func(string)) {
	c := m.compression
	c.watchMu.Lock()
	c.wuwaChange = change
	c.watchMu.Unlock()
	if err := c.replaceWatcher(ctx); err != nil {
		c.logError(err, "watch-wuwa", "", "")
	}
}

func (m *Mod) wuwaGamesChanged(ctx context.Context) {
	c := m.compression
	c.watchMu.Lock()
	change := c.wuwaChange
	c.watchMu.Unlock()
	if change != nil {
		if err := c.replaceWatcher(ctx); err != nil {
			c.logError(err, "watch-wuwa", "", "")
			change("")
		}
	}
}

func (m *Mod) wuwaFolderChanged(path string) {
	if physical, err := platform.FinalPath(path); err == nil {
		path = physical
	}
	c := m.compression
	c.watchMu.Lock()
	defer c.watchMu.Unlock()
	if c.wuwaChange == nil {
		return
	}
	for _, root := range c.wuwaRoots {
		if platform.SameOrChildPath(root, path) {
			c.wuwaChange(path)
			return
		}
	}
}
