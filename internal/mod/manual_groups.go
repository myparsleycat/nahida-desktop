package mod

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

type manualSubGroups map[string][]string

func (m *Mod) SetManualSubGroup(ctx context.Context, modPath string, enabled bool) error {
	game, err := m.ownedPath(ctx, modPath)
	if err != nil {
		return infra.WithCause(errors.New("INVALID_MANUAL_SUBGROUP_PATH"), err)
	}
	relative := manualRelativePath(gameRelativePath(game.ModFolderPath, modPath))
	if relative == "" || escapesRoot(relative) {
		return errors.New("INVALID_MANUAL_SUBGROUP_PATH")
	}
	info, err := os.Stat(modPath)
	if err != nil || !info.IsDir() {
		return infra.WithCause(errors.New("INVALID_MANUAL_SUBGROUP_PATH"), err)
	}

	m.mu.Lock()
	groups, err := m.loadManualSubGroups(ctx)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	current := make(map[string]struct{}, len(groups[game.ID]))
	for _, value := range groups[game.ID] {
		current[value] = struct{}{}
	}
	if enabled {
		current[relative] = struct{}{}
	} else {
		delete(current, relative)
	}
	next := make([]string, 0, len(current))
	for value := range current {
		next = append(next, value)
	}
	sortLocaleStrings(next)
	if len(next) == 0 {
		delete(groups, game.ID)
	} else {
		groups[game.ID] = next
	}
	err = m.saveManualSubGroups(ctx, groups)
	m.mu.Unlock()
	if err != nil {
		return err
	}
	m.wuwaFolderChanged(modPath)
	m.emitEvent(EventExpandedGroupsChanged)
	return nil
}

func (m *Mod) GetManualSubGroups(
	ctx context.Context,
	folderPath string,
	searchModPreview *bool,
) ([]FolderGroup, error) {
	diagnostics := &infra.DiagnosticBatch{}
	defer diagnostics.Report(m.log, "Mod", "GetManualSubGroups")

	game, err := m.ownedPath(ctx, folderPath)
	if err != nil {
		return nil, err
	}
	search, err := m.resolvePreviewSetting(ctx, searchModPreview)
	if err != nil {
		return nil, err
	}
	parentRelative := manualRelativePath(gameRelativePath(game.ModFolderPath, folderPath))
	if escapesRoot(parentRelative) {
		return []FolderGroup{}, nil
	}
	children, err := m.manualChildPaths(ctx, *game, parentRelative)
	if err != nil || len(children) == 0 {
		return []FolderGroup{}, err
	}
	groups := listGroups(folderPath, search, diagnostics.Add)
	result := make([]FolderGroup, 0, len(groups))
	for _, group := range groups {
		relative := joinManualPath(parentRelative, filepath.Base(group.Path))
		if _, ok := children[relative]; ok {
			group.IsManualSubGroup = true
			result = append(result, group)
		}
	}
	client, err := m.requireClient()
	if err != nil {
		return nil, err
	}
	result = m.loadCharacterClassifications(ctx, client, *game, result, diagnostics.Add)
	for _, group := range result {
		if len(group.Classifications) > 0 {
			m.rememberClassifiedFolder(*game, group.Path)
		}
	}
	return result, nil
}

func decorateGroups(
	game GameConfig,
	manual manualSubGroups,
	parentRelative string,
	groups []FolderGroup,
) []FolderGroup {
	children := manualChildren(manual, game, parentRelative)
	for i := range groups {
		relative := joinManualPath(parentRelative, filepath.Base(groups[i].Path))
		_, groups[i].IsManualSubGroup = children[relative]
		ownChildren := manualChildren(manual, game, relative)
		groups[i].HasManualSubGroups = len(ownChildren) > 0
		for manualPath := range ownChildren {
			for _, diskPath := range resolveManualDiskPaths(game.ModFolderPath, manualPath) {
				if !hasModContent(diskPath) {
					continue
				}
				if groups[i].ModCount > 0 {
					groups[i].ModCount--
				}
				if !isDisabled(filepath.Base(diskPath)) && groups[i].EnabledModCount > 0 {
					groups[i].EnabledModCount--
				}
			}
		}
	}
	return groups
}

func (m *Mod) filterManualMods(
	ctx context.Context,
	game GameConfig,
	groupPath string,
	group FolderGroup,
) FolderGroup {
	relative := manualRelativePath(gameRelativePath(game.ModFolderPath, groupPath))
	if escapesRoot(relative) {
		return group
	}
	children, childErr := m.manualChildPaths(ctx, game, relative)
	m.logShaderError(childErr, "manual-subgroups:read")
	group.HasManualSubGroups = len(children) > 0
	if len(children) == 0 {
		return group
	}
	mods := make([]ModInfo, 0, len(group.Mods))
	for _, info := range group.Mods {
		fullRelative := joinManualPath(relative, filepath.Base(info.Path))
		if _, hidden := children[fullRelative]; !hidden {
			mods = append(mods, info)
		}
	}
	group.Mods = mods
	group.ModCount = len(mods)
	group.EnabledModCount = 0
	for _, info := range mods {
		if info.IsEnabled {
			group.EnabledModCount++
		}
	}
	return group
}

func (m *Mod) manualChildPaths(
	ctx context.Context,
	game GameConfig,
	parentRelative string,
) (map[string]struct{}, error) {
	groups, err := m.loadManualSubGroups(ctx)
	if err != nil {
		return nil, err
	}
	return manualChildren(groups, game, parentRelative), nil
}

func manualChildren(groups manualSubGroups, game GameConfig, parentRelative string) map[string]struct{} {
	parentRelative = manualRelativePath(parentRelative)
	prefix := ""
	if parentRelative != "" {
		prefix = parentRelative + "/"
	}
	result := map[string]struct{}{}
	for _, candidate := range groups[game.ID] {
		if !strings.HasPrefix(candidate, prefix) || strings.Contains(candidate[len(prefix):], "/") {
			continue
		}
		if len(resolveManualDiskPaths(game.ModFolderPath, candidate)) > 0 {
			result[candidate] = struct{}{}
		}
	}
	return result
}

func (m *Mod) loadManualSubGroups(ctx context.Context) (manualSubGroups, error) {
	value, err := m.settingValue(ctx, manualSubGroupsSettingKey)
	if err != nil || value == nil {
		return manualSubGroups{}, err
	}
	return decodeManualSubGroups(*value), nil
}

func decodeManualSubGroups(value string) manualSubGroups {
	var stored map[string][]string
	if err := json.Unmarshal([]byte(value), &stored); err != nil {
		return manualSubGroups{}
	}
	result := manualSubGroups{}
	for game, paths := range stored {
		normalized := lo.Uniq(lo.FilterMap(paths, func(path string, _ int) (string, bool) {
			relative := manualRelativePath(path)
			return relative, relative != ""
		}))
		if len(normalized) == 0 {
			continue
		}
		sortLocaleStrings(normalized)
		result[game] = normalized
	}
	return result
}

func (m *Mod) saveManualSubGroups(ctx context.Context, groups manualSubGroups) error {
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(groups)
	if err != nil {
		return err
	}
	value := string(raw)
	return client.Settings.Upsert(ctx, manualSubGroupsSettingKey, &value)
}

func resolveManualDiskPaths(root, relative string) []string {
	current := []string{filepath.Clean(root)}
	for _, storedSegment := range strings.Split(manualRelativePath(relative), "/") {
		if storedSegment == "" {
			continue
		}
		next := []string{}
		for _, parent := range current {
			entries, err := os.ReadDir(parent)
			if err != nil {
				continue
			}
			for _, entry := range entries {
				if entry.IsDir() && manualSegmentMatches(entry.Name(), storedSegment) {
					next = append(next, filepath.Join(parent, entry.Name()))
				}
			}
		}
		current = next
	}
	return current
}

func manualSegmentMatches(entryName, storedSegment string) bool {
	return strings.EqualFold(entryName, storedSegment) || strings.EqualFold(stripDisabled(entryName), storedSegment)
}

// gameRelativePath returns target relative to root, matching by physical location when target is spelled
// through a different junction than root. A target outside root yields a path that escapesRoot reports.
func gameRelativePath(root, target string) string {
	relative, err := filepath.Rel(root, target)
	if err == nil && !escapesRoot(filepath.ToSlash(relative)) {
		return filepath.ToSlash(relative)
	}
	if physicalRoot, rootErr := platform.PhysicalPath(root); rootErr == nil {
		if mapped, ok := physicalRelativePath(physicalRoot, target); ok {
			return filepath.ToSlash(mapped)
		}
	}
	if err != nil {
		return ".."
	}
	return filepath.ToSlash(relative)
}

func normalizedGameRelativePath(root, target string) string {
	return normalizeRelativePath(gameRelativePath(root, target))
}

func manualRelativePath(value string) string {
	parts := strings.FieldsFunc(value, func(r rune) bool { return r == '/' || r == '\\' })
	for i := range parts {
		parts[i] = strings.ToLower(parts[i])
		// Bulk and exclusive toggles rename subgroup folders too, so the key ignores the DISABLED prefix. A
		// name that is nothing but the prefix keeps it, or the key would name the parent folder.
		if stripped := stripDisabled(parts[i]); stripped != "" {
			parts[i] = stripped
		}
	}
	return strings.Join(parts, "/")
}

func joinManualPath(parent, child string) string {
	if parent == "" {
		return manualRelativePath(child)
	}
	return manualRelativePath(parent + "/" + child)
}
