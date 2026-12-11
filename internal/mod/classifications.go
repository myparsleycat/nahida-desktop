package mod

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod/metadata"
)

const classificationsMetadataKey = "classifications"

const EventClassificationsChanged = "mod:classifications-changed"

// classifiedSubGroupDepth is how many levels below a top-level folder can carry an assignment.
// The bound keeps the character listing from walking into mod contents.
const classifiedSubGroupDepth = 2

// ClassificationGroup is one bucket of a classification. An empty ID in a save request creates the group.
type ClassificationGroup struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Classification is a user-defined way to group a game's character folders in the sidebar.
type Classification struct {
	ID     string                `json:"id"`
	GameID string                `json:"gameId"`
	Game   string                `json:"game"`
	Name   string                `json:"name"`
	Active bool                  `json:"active"`
	Groups []ClassificationGroup `json:"groups"`
}

func (m *Mod) GetClassifications(ctx context.Context, gameID string) ([]Classification, error) {
	client, err := m.requireClient()
	if err != nil {
		return nil, err
	}
	rows, err := client.ModClassifications.ListByGame(ctx, gameID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return []Classification{}, nil
	}
	game, err := client.GamePaths.GetByID(ctx, gameID)
	if err != nil {
		return nil, err
	}
	if game == nil {
		return []Classification{}, nil
	}
	return lo.Map(rows, func(row db.ModClassificationWithGroups, _ int) Classification {
		return classificationFromRow(row, game.Game)
	}), nil
}

// SaveClassification creates a classification when id is nil, otherwise renames it. The supplied groups
// replace the stored ones in order: groups with a known ID are kept, the rest are created or deleted.
func (m *Mod) SaveClassification(
	ctx context.Context,
	gameID string,
	id *string,
	name string,
	groups []ClassificationGroup,
) (Classification, error) {
	client, err := m.requireClient()
	if err != nil {
		return Classification{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return Classification{}, errors.New("INVALID_CLASSIFICATION_NAME")
	}
	gameRow, err := client.GamePaths.GetByID(ctx, gameID)
	if err != nil {
		return Classification{}, err
	}
	if gameRow == nil {
		return Classification{}, ErrGameNotFound
	}
	existing, err := client.ModClassifications.ListByGame(ctx, gameID)
	if err != nil {
		return Classification{}, err
	}

	row := db.ModClassificationRow{GameID: gameID, Name: name}
	knownGroups := map[string]struct{}{}
	for _, other := range existing {
		if id != nil && other.ID == *id {
			row.ID = other.ID
			for _, group := range other.Groups {
				knownGroups[group.ID] = struct{}{}
			}
			continue
		}
		if other.Name == name {
			return Classification{}, errors.New("CLASSIFICATION_NAME_EXISTS")
		}
		row.ItemOrder = max(row.ItemOrder, other.ItemOrder+1)
	}
	if id != nil && row.ID == "" {
		return Classification{}, errors.New("CLASSIFICATION_NOT_FOUND")
	}
	if row.ID == "" {
		row.ID = newPresetID()
	}

	groupRows := make([]db.ModClassificationGroupRow, 0, len(groups))
	names := map[string]struct{}{}
	for index, group := range groups {
		groupName := strings.TrimSpace(group.Name)
		if groupName == "" {
			return Classification{}, errors.New("INVALID_CLASSIFICATION_NAME")
		}
		if _, duplicate := names[groupName]; duplicate {
			return Classification{}, errors.New("CLASSIFICATION_GROUP_NAME_EXISTS")
		}
		names[groupName] = struct{}{}
		groupID := group.ID
		if groupID == "" {
			groupID = newPresetID()
		} else if _, known := knownGroups[groupID]; !known {
			return Classification{}, errors.New("CLASSIFICATION_NOT_FOUND")
		}
		delete(knownGroups, groupID)
		groupRows = append(groupRows, db.ModClassificationGroupRow{
			ID: groupID, ClassificationID: row.ID, Name: groupName, ItemOrder: int64(index),
		})
	}

	if err := client.ModClassifications.Save(ctx, row, groupRows); err != nil {
		return Classification{}, err
	}
	m.emitEvent(EventClassificationsChanged)
	saved, err := client.ModClassifications.FindByID(ctx, row.ID)
	if err != nil {
		return Classification{}, err
	}
	if saved == nil {
		return Classification{}, errors.New("CLASSIFICATION_NOT_FOUND")
	}
	return classificationFromRow(*saved, gameRow.Game), nil
}

func (m *Mod) DeleteClassification(ctx context.Context, id string) error {
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	if err := client.ModClassifications.Delete(ctx, id); err != nil {
		return err
	}
	m.emitEvent(EventClassificationsChanged)
	return nil
}

// SetActiveClassification selects the classification the sidebar groups by; nil restores the plain folder list.
func (m *Mod) SetActiveClassification(ctx context.Context, gameID string, id *string) error {
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	if id != nil {
		classification, err := client.ModClassifications.FindByID(ctx, *id)
		if err != nil {
			return err
		}
		if classification == nil || classification.GameID != gameID {
			return errors.New("CLASSIFICATION_NOT_FOUND")
		}
	}
	if err := client.ModClassifications.SetActive(ctx, gameID, id); err != nil {
		return err
	}
	m.emitEvent(EventClassificationsChanged)
	return nil
}

// SetCharacterClassification assigns a character folder to a group, or clears the assignment
// when groupID is nil. The assignment lives in the folder's nhd.json so it survives renames.
func (m *Mod) SetCharacterClassification(
	ctx context.Context,
	folderPath, classificationID string,
	groupID *string,
) (err error) {
	stage := "validate"
	var gameID, gameName string
	defer func() {
		if err != nil {
			err = infra.ReportError(m.log, err, "Mod", infra.Diagnostic{
				Operation: "set-character-classification", Stage: stage,
				Fields: map[string]any{
					"folderPath": folderPath, "gameId": gameID, "game": gameName,
					"classificationId": classificationID, "groupId": lo.FromPtr(groupID),
				},
			})
		}
	}()
	client, err := m.requireClient()
	if err != nil {
		return err
	}
	game, err := m.ownedPath(ctx, folderPath)
	if err != nil {
		return infra.WithCause(errors.New("INVALID_CLASSIFICATION_PATH"), err)
	}
	gameID, gameName = game.ID, game.Game
	relative := manualRelativePath(gameRelativePath(game.ModFolderPath, folderPath))
	if relative == "" || relative == "." || escapesRoot(relative) {
		return errors.New("INVALID_CLASSIFICATION_PATH")
	}
	// A deeper assignment would never be found by the listing, so it is refused rather than silently lost.
	if groupID != nil && strings.Count(relative, "/") > classifiedSubGroupDepth {
		return errors.New("INVALID_CLASSIFICATION_PATH")
	}
	info, err := os.Stat(folderPath)
	if err != nil || !info.IsDir() {
		return infra.WithCause(errors.New("INVALID_CLASSIFICATION_PATH"), err)
	}

	classification, err := client.ModClassifications.FindByID(ctx, classificationID)
	if err != nil {
		return err
	}
	if classification == nil || classification.GameID != game.ID {
		return errors.New("CLASSIFICATION_NOT_FOUND")
	}
	if groupID != nil && !lo.ContainsBy(classification.Groups, func(group db.ModClassificationGroupRow) bool {
		return group.ID == *groupID
	}) {
		return errors.New("CLASSIFICATION_NOT_FOUND")
	}

	stage = "metadata"
	change := func(raw []byte) ([]byte, error) {
		document := make(map[string]json.RawMessage)
		if raw != nil {
			if err := json.Unmarshal(raw, &document); err != nil {
				return nil, fmt.Errorf("decode folder metadata: %w", err)
			}
			if document == nil {
				return nil, errors.New("invalid folder metadata object")
			}
		}
		assignments := decodeClassificationAssignments(document[classificationsMetadataKey])
		if groupID == nil {
			delete(assignments, classificationID)
		} else {
			assignments[classificationID] = *groupID
		}
		if len(assignments) == 0 {
			delete(document, classificationsMetadataKey)
			return json.Marshal(document)
		}
		encoded, err := json.Marshal(assignments)
		if err != nil {
			return nil, err
		}
		document[classificationsMetadataKey] = encoded
		return json.Marshal(document)
	}
	if groupID != nil {
		if err := metadata.Upsert(folderPath, change, m.reportMetadataCleanup); err != nil {
			return err
		}
		m.rememberClassifiedFolder(*game, folderPath)
		m.emitEvent(EventClassificationsChanged)
		return nil
	}
	// Clearing an assignment must not create metadata for a folder that never had any.
	if err := metadata.Update(
		folderPath,
		change,
		m.reportMetadataCleanup,
	); err != nil &&
		!errors.Is(err, os.ErrNotExist) {
		return err
	}
	m.forgetClassifiedFolder(*game, folderPath)
	m.emitEvent(EventClassificationsChanged)
	return nil
}

// loadCharacterClassifications fills each folder's assignments from its nhd.json.
// Games without classifications skip the per-folder reads entirely.
func (m *Mod) loadCharacterClassifications(
	ctx context.Context,
	client *db.Client,
	game GameConfig,
	groups []FolderGroup,
	reports ...func(error),
) []FolderGroup {
	classifications, err := client.ModClassifications.ListByGame(ctx, game.ID)
	if err != nil {
		reportScanFailure(fmt.Errorf("list classifications for %s: %w", game.Game, err), reports)
		return groups
	}
	if len(classifications) == 0 {
		return groups
	}
	return attachClassifications(groups, reports...)
}

func attachClassifications(groups []FolderGroup, reports ...func(error)) []FolderGroup {
	assignments := mapParallel(groups, func(group FolderGroup) map[string]string {
		defer holdScanDisk(group.Path)()
		return readClassificationAssignments(group.Path, reports...)
	})
	for i := range groups {
		groups[i].Classifications = assignments[i]
	}
	return groups
}

// classifiedFolderIndex remembers which nested folders of a game carry an assignment, so listing the
// characters does not search every folder for them again. It lives for the session only; nhd.json stays
// the source of truth.
type classifiedFolderIndex struct {
	root string
	// keys maps a folder to the change count at which it was last seen with an assignment.
	keys map[string]uint64
	// built stays false until a search of the folders finishes without the folders changing under it.
	built       bool
	invalidated uint64
}

// classifiedFolderKey identifies a nested folder across case changes and the DISABLED prefix.
// Top-level folders and folders below the depth limit have no key.
func classifiedFolderKey(root, folderPath string) string {
	parts := strings.Split(manualRelativePath(gameRelativePath(root, folderPath)), "/")
	if len(parts) < 2 || len(parts) > classifiedSubGroupDepth+1 || parts[0] == ".." {
		return ""
	}
	for i := range parts {
		// A name that is nothing but the prefix keeps it, or the key would name the parent folder.
		if stripped := stripDisabled(parts[i]); stripped != "" {
			parts[i] = stripped
		}
	}
	return strings.Join(parts, "/")
}

// classifiedIndex returns the game's index for its current mod root. Callers hold classifiedMu.
func (m *Mod) classifiedIndex(game GameConfig) *classifiedFolderIndex {
	if m.classifiedFolders == nil {
		m.classifiedFolders = map[string]*classifiedFolderIndex{}
	}
	index := m.classifiedFolders[game.ID]
	if index == nil {
		index = &classifiedFolderIndex{}
		m.classifiedFolders[game.ID] = index
	}
	if index.keys == nil || index.root != game.ModFolderPath {
		index.root, index.keys, index.built = game.ModFolderPath, map[string]uint64{}, false
	}
	return index
}

// classifiedFolderKeys returns the indexed folders and the change count they were read at.
// The index is unusable until a search has built it.
func (m *Mod) classifiedFolderKeys(game GameConfig) ([]string, uint64, bool) {
	m.classifiedMu.Lock()
	defer m.classifiedMu.Unlock()
	index := m.classifiedIndex(game)
	if !index.built {
		return nil, m.classifiedChanges, false
	}
	return lo.Keys(index.keys), m.classifiedChanges, true
}

// finishClassifiedSearch drops the folders that were not seen with an assignment since the search began.
// Folders remembered meanwhile stay, and an invalidation meanwhile leaves the index unbuilt.
func (m *Mod) finishClassifiedSearch(game GameConfig, since uint64) {
	m.classifiedMu.Lock()
	defer m.classifiedMu.Unlock()
	index := m.classifiedIndex(game)
	for key, seen := range index.keys {
		if seen <= since {
			delete(index.keys, key)
		}
	}
	index.built = index.invalidated <= since
}

// rememberClassifiedFolder records a folder seen with an assignment.
func (m *Mod) rememberClassifiedFolder(game GameConfig, folderPath string) {
	key := classifiedFolderKey(game.ModFolderPath, folderPath)
	if key == "" {
		return
	}

	m.classifiedMu.Lock()
	defer m.classifiedMu.Unlock()
	m.classifiedChanges++
	m.classifiedIndex(game).keys[key] = m.classifiedChanges
}

// forgetClassifiedFolder removes a folder whose last assignment was cleared, so the next character listing
// does not search every folder for where the assignment went.
func (m *Mod) forgetClassifiedFolder(game GameConfig, folderPath string) {
	key := classifiedFolderKey(game.ModFolderPath, folderPath)
	if key == "" {
		return
	}
	// An enabled and a disabled folder of the same name share a key.
	for _, path := range resolveManualDiskPaths(game.ModFolderPath, key) {
		if len(readClassificationAssignments(path)) > 0 {
			return
		}
	}

	m.classifiedMu.Lock()
	defer m.classifiedMu.Unlock()
	delete(m.classifiedIndex(game).keys, key)
}

// invalidateClassifiedFolders makes the next character listing search the folders again. Folders that were
// moved, copied or edited outside SetCharacterClassification can carry assignments the index never saw.
func (m *Mod) invalidateClassifiedFolders(gameID string) {
	m.classifiedMu.Lock()
	defer m.classifiedMu.Unlock()
	if m.classifiedFolders == nil {
		m.classifiedFolders = map[string]*classifiedFolderIndex{}
	}
	index := m.classifiedFolders[gameID]
	if index == nil {
		index = &classifiedFolderIndex{}
		m.classifiedFolders[gameID] = index
	}
	m.classifiedChanges++
	index.built, index.invalidated = false, m.classifiedChanges
}

// loadClassifiedSubGroups attaches to each top-level folder the nested folders that carry an assignment,
// so the sidebar can list them under their classification group without expanding the parent. Only a
// complete listing of the game's top-level groups may finish the classified search, since it forgets
// folders it did not see.
func (m *Mod) loadClassifiedSubGroups(
	listing groupListing,
	groups []FolderGroup,
	complete bool,
	reports ...func(error),
) []FolderGroup {
	if !listing.classified {
		return groups
	}
	game := listing.game

	keys, since, indexed := m.classifiedFolderKeys(game)
	candidates := lo.FlatMap(keys, func(key string, _ int) []string {
		return resolveManualDiskPaths(game.ModFolderPath, key)
	})
	folders := m.listClassifiedFolders(listing, candidates, reports...)
	live := lo.UniqBy(folders, func(folder FolderGroup) string {
		return classifiedFolderKey(game.ModFolderPath, folder.Path)
	})

	// An indexed folder without an assignment was renamed, moved or cleared since it was indexed,
	// so the assignment may now live in a folder the index does not know.
	if !indexed || len(live) < len(keys) {
		listed := lo.SliceToMap(folders, func(folder FolderGroup) (string, struct{}) {
			return strings.ToLower(folder.Path), struct{}{}
		})
		found, searched := findClassifiedFolders(groups, reports...)
		missed := lo.Reject(found, func(path string, _ int) bool {
			_, ok := listed[strings.ToLower(path)]
			return ok
		})
		folders = append(folders, m.listClassifiedFolders(listing, missed, reports...)...)
		// A folder the search could not read may hold assignments, so the search stays open for the next listing.
		if complete && searched {
			m.finishClassifiedSearch(game, since)
		}
	}

	topLevel := make(map[string]int, len(groups))
	for i := range groups {
		topLevel[strings.ToLower(filepath.Base(groups[i].Path))] = i
	}
	for _, folder := range folders {
		name, _, _ := strings.Cut(gameRelativePath(game.ModFolderPath, folder.Path), "/")
		if i, ok := topLevel[strings.ToLower(name)]; ok {
			groups[i].ClassifiedSubGroups = append(groups[i].ClassifiedSubGroups, folder)
		}
	}
	return groups
}

// findClassifiedFolders searches the folders below each group for assignments, reading only nhd.json. It also
// reports whether every folder could be listed.
func findClassifiedFolders(groups []FolderGroup, reports ...func(error)) ([]string, bool) {
	var failed atomic.Bool
	paths := lo.Flatten(mapParallel(groups, func(group FolderGroup) []string {
		defer holdScanDisk(group.Path)()
		var found []string
		var walk func(dir string, remaining int)
		walk = func(dir string, remaining int) {
			entries, err := os.ReadDir(dir)
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					failed.Store(true)
				}
				reportScanFailure(err, reports)
				return
			}
			for _, entry := range entries {
				if !entry.IsDir() {
					continue
				}
				child := filepath.Join(dir, entry.Name())
				if len(readClassificationAssignments(child, reports...)) > 0 {
					found = append(found, child)
				}
				if remaining > 1 {
					walk(child, remaining-1)
				}
			}
		}
		walk(group.Path, classifiedSubGroupDepth)
		return found
	}))
	return paths, !failed.Load()
}

// listClassifiedFolders builds the sidebar entries for the given folders only, leaving their siblings unread,
// and drops the ones that carry no assignment.
func (m *Mod) listClassifiedFolders(listing groupListing, paths []string, reports ...func(error)) []FolderGroup {
	names := map[string]map[string]struct{}{}
	for _, path := range paths {
		parent := filepath.Dir(path)
		if names[parent] == nil {
			names[parent] = map[string]struct{}{}
		}
		names[parent][strings.ToLower(filepath.Base(path))] = struct{}{}
	}
	parents := lo.Keys(names)
	slices.Sort(parents)

	return lo.Flatten(mapParallel(parents, func(parent string) []FolderGroup {
		listed := m.listSubGroups(listing, parent, func(name string) bool {
			_, ok := names[parent][strings.ToLower(name)]
			return ok
		}, reports...)
		return lo.Filter(listed, func(folder FolderGroup, _ int) bool {
			return len(folder.Classifications) > 0
		})
	}))
}

func readClassificationAssignments(folderPath string, reports ...func(error)) map[string]string {
	raw, err := metadata.Read(folderPath)
	if err != nil {
		reportScanFailure(fmt.Errorf("read classifications for %s: %w", folderPath, err), reports)
		return nil
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		reportScanFailure(fmt.Errorf("decode classifications for %s: %w", folderPath, err), reports)
		return nil
	}
	if found := decodeClassificationAssignments(document[classificationsMetadataKey]); len(found) > 0 {
		return found
	}
	return nil
}

func decodeClassificationAssignments(raw json.RawMessage) map[string]string {
	assignments := map[string]string{}
	if len(raw) == 0 {
		return assignments
	}
	// A malformed value is replaced on the next write rather than blocking assignment forever.
	if err := json.Unmarshal(raw, &assignments); err != nil || assignments == nil {
		return map[string]string{}
	}
	return assignments
}

func classificationFromRow(row db.ModClassificationWithGroups, gameName string) Classification {
	return Classification{
		ID: row.ID, GameID: row.GameID, Game: gameName, Name: row.Name, Active: row.IsActive,
		Groups: lo.Map(row.Groups, func(group db.ModClassificationGroupRow, _ int) ClassificationGroup {
			return ClassificationGroup{ID: group.ID, Name: group.Name}
		}),
	}
}
