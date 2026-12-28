package mod

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/platform"
)

// CaptureOwners resolves only recorded INIs that belong to a managed card.
func (m *Mod) CaptureOwners(ctx context.Context, importer string, paths []string) map[string]string {
	importers, err := m.enabledImporters(ctx)
	if err != nil {
		return nil
	}
	root, ok := importerModFolder(importers, importer)
	if !ok {
		return nil
	}
	physical, err := platform.FinalPath(root)
	if err != nil {
		return nil
	}
	folder := filepath.Dir(root)
	candidates := make([]string, 0, len(paths))
	for _, name := range paths {
		if ctx.Err() != nil {
			return nil
		}
		if !filepath.IsLocal(name) || strings.Contains(name, ":") || !strings.EqualFold(filepath.Ext(name), ".ini") {
			continue
		}
		path := filepath.Join(folder, name)
		if !platform.SameOrChildPath(root, path) {
			continue
		}
		resolved, err := platform.FinalPath(path)
		if err == nil && platform.SameOrChildPath(physical, resolved) {
			candidates = append(candidates, name)
		}
	}
	owners, err := m.INIOwners(ctx, folder, root, candidates)
	if err != nil {
		return nil
	}
	result := make(map[string]string)
	groups := make(map[string]bool)
	cards := make(map[string]string)
	for name, owner := range owners {
		if owner.Path == "" {
			continue
		}
		group := filepath.Dir(owner.Path)
		if !groups[group] {
			groups[group] = true
			listing, err := m.GetModsLight(ctx, group)
			if err != nil {
				continue
			}
			for _, item := range listing.Mods {
				if item.IsEnabled {
					cards[platform.PathFoldKey(item.Path)] = platform.PathFoldKey(group) + "/" + item.ID
				}
			}
		}
		if id := cards[platform.PathFoldKey(owner.Path)]; id != "" {
			result[strings.ToLower(name)] = id
		}
	}
	return result
}

type INIOwner struct {
	Path      string
	Directory string
}

// INIOwners prefers the most specific listed card. Temporary sidebar expansion
// can expose a group that has no entry in the saved library settings.
func (m *Mod) INIOwners(
	ctx context.Context,
	importer, root string,
	inis []string,
	listings ...*FolderGroup,
) (map[string]INIOwner, error) {
	owners := make(map[string]INIOwner, len(inis))
	for _, ini := range inis {
		owners[ini] = INIOwner{}
	}
	logical, ok := gamelink.ImporterRelativePath(importer, root)
	if !ok || len(inis) == 0 {
		return owners, nil
	}
	game, err := m.ownedPath(ctx, root)
	if err != nil {
		return nil, err
	}
	manual, err := m.loadManualSubGroups(ctx)
	if err != nil {
		return nil, err
	}
	expanded, err := m.GetExpandedGroups(ctx)
	if err != nil {
		return nil, err
	}
	classifications, err := m.GetClassifications(ctx, game.ID)
	if err != nil {
		return nil, err
	}
	var active string
	groups := map[string]bool{}
	for _, classification := range classifications {
		if classification.Active {
			active = classification.ID
			for _, group := range classification.Groups {
				groups[group.ID] = true
			}
		}
	}
	manualPaths := map[string]bool{}
	for _, path := range manual[game.ID] {
		manualPaths[path] = true
	}
	expandedPaths := map[string]bool{}
	for _, path := range expanded {
		expandedPaths[platform.PathFoldKey(path)] = true
	}
	listed := map[string]bool{}
	for _, listing := range listings {
		if listing != nil {
			for i := range listing.Mods {
				listed[platform.PathFoldKey(listing.Mods[i].Path)] = true
			}
		}
	}
	classified := map[string]bool{}
	dirs := map[string]INIOwner{}
	for ini := range owners {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path := gamelink.ModPath(importer, root, logical, ini)
		if path == "" {
			continue
		}
		dir := filepath.Dir(path)
		relative, err := filepath.Rel(root, dir)
		if err != nil || !filepath.IsLocal(relative) || relative == "." {
			continue
		}
		release, err := diskio.AcquireDir(ctx, dir)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(path)
		release()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if owner, ok := dirs[dir]; ok {
			owners[ini] = owner
			continue
		}
		parts := strings.Split(relative, string(filepath.Separator))
		parent := root
		depth := 2
		foundCard := false
		for i, part := range parts {
			parent = filepath.Join(parent, part)
			key := platform.PathFoldKey(parent)
			if listed[key] {
				depth, foundCard = i+1, true
			}
			if foundCard {
				continue
			}
			if expandedPaths[key] {
				depth = i + 3
				continue
			}
			if i == 0 {
				continue
			}
			if active != "" && i <= classifiedSubGroupDepth {
				if _, known := classified[key]; !known {
					release := holdScanDisk(parent)
					classified[key] = groups[readClassificationAssignments(parent)[active]]
					release()
				}
			}
			if classified[key] ||
				len(manualPaths) > 0 && manualPaths[manualRelativePath(gameRelativePath(root, parent))] {
				depth = i + 2
			}
		}
		if depth > len(parts) {
			continue
		}
		card := filepath.Join(parts[:depth]...)
		owner := INIOwner{Path: filepath.Join(root, card), Directory: filepath.Join(logical, card)}
		dirs[dir], owners[ini] = owner, owner
	}
	return owners, nil
}
