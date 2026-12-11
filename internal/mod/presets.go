package mod

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
)

const modPresetVersion int64 = 2

const EventPresetsChanged = "mod:presets-changed"

type Preset struct {
	ID          string  `json:"id"`
	GameID      string  `json:"gameId"`
	Game        string  `json:"game"`
	Name        string  `json:"name"`
	Description *string `json:"description"`
	CreatedAt   string  `json:"createdAt"`
	UpdatedAt   string  `json:"updatedAt"`
	Version     int64   `json:"version"`
	IsLegacy    bool    `json:"isLegacy"`
}

type PresetConflictCandidate struct {
	ActualPath   string `json:"actualPath"`
	RelativePath string `json:"relativePath"`
	FolderName   string `json:"folderName"`
	IsEnabled    bool   `json:"isEnabled"`
}

type PresetConflict struct {
	ModKey     string                    `json:"modKey"`
	Candidates []PresetConflictCandidate `json:"candidates"`
}

type MissingPresetItem struct {
	ModKey               string `json:"modKey"`
	ExpectedFolderName   string `json:"expectedFolderName"`
	ExpectedRelativePath string `json:"expectedRelativePath"`
}

type ApplyPresetResult struct {
	PresetID string              `json:"presetId"`
	Applied  []string            `json:"applied"`
	Skipped  []string            `json:"skipped"`
	Missing  []MissingPresetItem `json:"missing"`
	// Failed lists the mods whose enabled state could not be changed.
	Failed []string `json:"failed"`
}

type presetSnapshotItem struct {
	ModKey            string
	RelativePath      string
	GroupRelativePath string
	FolderName        string
	IsEnabled         bool
	ActualPath        string
}

func (m *Mod) GetPresets(ctx context.Context, gameID string) ([]Preset, error) {
	client, err := m.requireClient()
	if err != nil {
		return nil, err
	}
	rows, err := client.ModPresets.ListByGame(ctx, gameID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return []Preset{}, nil
	}
	game, err := client.GamePaths.GetByID(ctx, gameID)
	if err != nil {
		return nil, err
	}
	if game == nil {
		return []Preset{}, nil
	}
	result := make([]Preset, len(rows))
	for i := range rows {
		result[i] = presetFromRow(rows[i], game.Game)
	}
	compare := m.nameCompare(ctx)
	slices.SortStableFunc(result, func(a, b Preset) int { return compare(a.Name, b.Name) })
	return result, nil
}

func (m *Mod) GetPresetCreateConflicts(ctx context.Context, gameID string) ([]PresetConflict, error) {
	items, err := m.presetSnapshot(ctx, gameID, false)
	if err != nil {
		return nil, err
	}
	return snapshotConflicts(items, m.nameCompare(ctx)), nil
}

func (m *Mod) CreatePreset(
	ctx context.Context,
	gameID, name string,
	description *string,
	resolveConflicts bool,
) (Preset, error) {
	client, err := m.requireClient()
	if err != nil {
		return Preset{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return Preset{}, errors.New("INVALID_PRESET_NAME")
	}
	description = cleanOptional(description)
	game, err := client.GamePaths.GetByID(ctx, gameID)
	if err != nil {
		return Preset{}, err
	}
	if game == nil {
		return Preset{}, ErrGameNotFound
	}
	existing, err := client.ModPresets.FindByGameAndName(ctx, gameID, name)
	if err != nil {
		return Preset{}, err
	}
	if existing != nil {
		return Preset{}, errors.New("PRESET_NAME_EXISTS")
	}
	items, err := m.presetSnapshot(ctx, gameID, true)
	if err != nil {
		return Preset{}, err
	}
	compare := m.nameCompare(ctx)
	conflicts := snapshotConflicts(items, compare)
	if len(conflicts) > 0 && !resolveConflicts {
		return Preset{}, errors.New("PRESET_CONFLICTS_EXIST")
	}
	if len(conflicts) > 0 {
		if err := resolveSnapshotConflicts(conflicts); err != nil {
			return Preset{}, err
		}
		items, err = m.presetSnapshot(ctx, gameID, true)
		if err != nil {
			return Preset{}, err
		}
		if len(snapshotConflicts(items, compare)) > 0 {
			return Preset{}, errors.New("PRESET_CONFLICT_RESOLUTION_FAILED")
		}
	}
	id := newPresetID()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	row := db.ModPresetRow{
		ID: id, GameID: gameID, Name: name, Description: description, ItemCount: int64(len(items)),
		CreatedAt: now, UpdatedAt: now, Version: modPresetVersion,
	}
	dbItems := make([]db.ModPresetItemRow, len(items))
	for i, item := range items {
		dbItems[i] = db.ModPresetItemRow{
			PresetID: id, ModKey: item.ModKey, RelativePath: item.RelativePath,
			GroupRelativePath: item.GroupRelativePath, FolderName: item.FolderName,
			IsEnabled: item.IsEnabled, ItemOrder: int64(i),
		}
	}
	if err := client.ModPresets.InsertSnapshot(ctx, row, dbItems); err != nil {
		return Preset{}, err
	}
	m.emitEvent(EventPresetsChanged)
	return presetFromRow(row, game.Game), nil
}

func (m *Mod) ApplyPreset(ctx context.Context, presetID string) (ApplyPresetResult, error) {
	client, err := m.requireClient()
	if err != nil {
		return ApplyPresetResult{}, err
	}
	preset, err := client.ModPresets.FindByID(ctx, presetID)
	if err != nil {
		return ApplyPresetResult{}, err
	}
	if preset == nil {
		return ApplyPresetResult{}, fmt.Errorf("preset %s not found", presetID)
	}
	if preset.Version < modPresetVersion {
		return ApplyPresetResult{}, errors.New("LEGACY_PRESET_NOT_SUPPORTED")
	}
	stored, err := client.ModPresetItems.ListByPresetID(ctx, presetID)
	if err != nil {
		return ApplyPresetResult{}, err
	}
	current, err := m.presetSnapshot(ctx, preset.GameID, false)
	if err != nil {
		return ApplyPresetResult{}, err
	}
	byKey := make(map[string]presetSnapshotItem, len(current))
	byRelative := make(map[string]presetSnapshotItem, len(current))
	for _, item := range current {
		byKey[item.ModKey] = item
		byRelative[strings.ToLower(item.RelativePath)] = item
	}
	result := ApplyPresetResult{
		PresetID: presetID, Applied: []string{}, Skipped: []string{}, Missing: []MissingPresetItem{},
		Failed: []string{},
	}
	defer func() {
		if len(result.Applied) > 0 {
			m.emitEvent("mod:update-mods")
		}
	}()
	sort.Slice(stored, func(i, j int) bool { return stored[i].ItemOrder < stored[j].ItemOrder })
	for _, wanted := range stored {
		item, ok := byKey[wanted.ModKey]
		if !ok {
			item, ok = byRelative[strings.ToLower(wanted.RelativePath)]
		}
		if !ok {
			result.Missing = append(result.Missing, MissingPresetItem{
				ModKey: wanted.ModKey, ExpectedFolderName: wanted.FolderName,
				ExpectedRelativePath: wanted.RelativePath,
			})
			continue
		}
		if item.IsEnabled == wanted.IsEnabled {
			result.Skipped = append(result.Skipped, item.RelativePath)
			continue
		}
		// A mod an active download still writes keeps its state, which the preset reports as not applied.
		if m.isActiveDownloadDestination(item.ActualPath) {
			result.Failed = append(result.Failed, item.RelativePath)
			continue
		}
		var actionErr error
		if wanted.IsEnabled {
			_, actionErr = m.Enable(ctx, item.ActualPath)
		} else {
			_, actionErr = m.Disable(ctx, item.ActualPath)
		}
		if actionErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				// A cancelled action whose rollback also failed carries that failure, which is still recorded.
				if !infra.IsCancellationError(actionErr) {
					m.logActionError(actionErr, "Mod:applyPreset:"+item.ActualPath)
					result.Failed = append(result.Failed, item.RelativePath)
				}
				return result, ctxErr
			}
			if infra.IsCancellationError(actionErr) {
				return result, actionErr
			}
			if actionErr.Error() == "MOD_DOWNLOAD_IN_PROGRESS" {
				result.Failed = append(result.Failed, item.RelativePath)
				continue
			}
			m.logActionError(actionErr, "Mod:applyPreset:"+item.ActualPath)
			result.Failed = append(result.Failed, item.RelativePath)
			continue
		}
		result.Applied = append(result.Applied, item.RelativePath)
	}
	return result, nil
}

func (m *Mod) DeletePreset(ctx context.Context, presetID string) error {
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	if err := client.ModPresets.Delete(ctx, presetID); err != nil {
		return err
	}
	m.emitEvent(EventPresetsChanged)
	return nil
}

func (m *Mod) UpdatePresetName(ctx context.Context, presetID, newName string) error {
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	preset, err := client.ModPresets.FindByID(ctx, presetID)
	if err != nil {
		return err
	}
	if preset == nil {
		return fmt.Errorf("preset %s not found", presetID)
	}
	newName = strings.TrimSpace(newName)
	if newName == "" {
		return errors.New("INVALID_PRESET_NAME")
	}
	existing, err := client.ModPresets.FindByGameAndName(ctx, preset.GameID, newName)
	if err != nil {
		return err
	}
	if existing != nil && existing.ID != presetID {
		return errors.New("PRESET_NAME_EXISTS")
	}
	if err := client.ModPresets.UpdateName(
		ctx,
		presetID,
		newName,
		time.Now().UTC().Format(time.RFC3339Nano),
	); err != nil {
		return err
	}
	m.emitEvent(EventPresetsChanged)
	return nil
}

// presetSnapshot lists the mods below a game's folder. A strict snapshot fails on a folder it cannot read, so a
// new preset never silently leaves those mods out; otherwise the folder is skipped and reported.
func (m *Mod) presetSnapshot(ctx context.Context, gameID string, strict bool) ([]presetSnapshotItem, error) {
	gamePath, err := m.GetGamePath(ctx, gameID)
	if err != nil {
		return nil, err
	}
	if gamePath == nil {
		return nil, ErrGameNotFound
	}
	release, err := diskio.AcquireDir(ctx, *gamePath)
	if err != nil {
		return nil, err
	}
	defer release()
	diagnostics := &infra.DiagnosticBatch{}
	defer diagnostics.Report(m.log, "Mod", "presetSnapshot")
	paths := map[string]string{}
	err = filepath.WalkDir(*gamePath, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if path == *gamePath || (strict && !errors.Is(walkErr, fs.ErrNotExist)) {
				return walkErr
			}
			diagnostics.Add(walkErr)
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type().IsRegular() && strings.EqualFold(filepath.Ext(path), ".ini") {
			parent := filepath.Dir(path)
			key := strings.ToLower(filepath.Clean(parent))
			if _, exists := paths[key]; !exists {
				paths[key] = parent
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	items := make([]presetSnapshotItem, 0, len(paths))
	for _, modPath := range paths {
		groupPath := filepath.Dir(modPath)
		groupRelative := normalizedGameRelativePath(*gamePath, groupPath)
		relative := normalizedGameRelativePath(*gamePath, modPath)
		items = append(items, presetSnapshotItem{
			ModKey: groupRelative + "::" + relative, RelativePath: relative,
			GroupRelativePath: groupRelative, FolderName: stripDisabled(filepath.Base(modPath)),
			IsEnabled: !isDisabled(filepath.Base(modPath)), ActualPath: modPath,
		})
	}
	less := newLocaleLess()
	sort.SliceStable(items, func(i, j int) bool { return less(items[i].RelativePath, items[j].RelativePath) })
	return items, nil
}

func snapshotConflicts(items []presetSnapshotItem, compare func(a, b string) int) []PresetConflict {
	byKey := map[string][]presetSnapshotItem{}
	for _, item := range items {
		byKey[item.ModKey] = append(byKey[item.ModKey], item)
	}
	result := []PresetConflict{}
	for key, values := range byKey {
		if len(values) < 2 {
			continue
		}
		slices.SortStableFunc(
			values,
			func(a, b presetSnapshotItem) int { return compare(a.RelativePath, b.RelativePath) },
		)
		conflict := PresetConflict{ModKey: key, Candidates: make([]PresetConflictCandidate, len(values))}
		for i, item := range values {
			conflict.Candidates[i] = PresetConflictCandidate{
				ActualPath: item.ActualPath, RelativePath: item.RelativePath,
				FolderName: item.FolderName, IsEnabled: item.IsEnabled,
			}
		}
		result = append(result, conflict)
	}
	slices.SortStableFunc(result, func(a, b PresetConflict) int { return compare(a.ModKey, b.ModKey) })
	return result
}

func resolveSnapshotConflicts(conflicts []PresetConflict) error {
	for _, conflict := range conflicts {
		enabled := 0
		for _, candidate := range conflict.Candidates {
			if candidate.IsEnabled {
				enabled++
			}
		}
		disabledSeen := 0
		for _, candidate := range conflict.Candidates {
			if candidate.IsEnabled {
				continue
			}
			disabledSeen++
			if enabled == 0 && disabledSeen == 1 {
				continue
			}
			baseName := restoreDisabledPrefix(filepath.Base(candidate.ActualPath), candidate.FolderName)
			if _, err := renameUnique(candidate.ActualPath, baseName); err != nil {
				return err
			}
		}
	}
	return nil
}

func presetFromRow(row db.ModPresetRow, gameName string) Preset {
	return Preset{
		ID: row.ID, GameID: row.GameID, Game: gameName, Name: row.Name, Description: row.Description,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt, Version: row.Version,
		IsLegacy: row.Version < modPresetVersion,
	}
}

func newPresetID() string {
	buffer := make([]byte, 16)
	rand.Read(buffer)
	return base64.RawURLEncoding.EncodeToString(buffer)
}
