package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod/metadata"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/platform"
)

const agentModIDMetadataKey = "agentModId"

type modLocation struct {
	AgentScope
	directoryID string
	roots       []SandboxRoot
}

func decodeModTrackingID(raw json.RawMessage, dir string) (string, error) {
	if raw == nil {
		return "", nil
	}
	var id string
	if err := json.Unmarshal(raw, &id); err != nil {
		return "", fmt.Errorf("decode %s in %s: %w", agentModIDMetadataKey, filepath.Join(dir, metadata.FileName), err)
	}
	return strings.TrimSpace(id), nil
}

func readModTrackingID(ctx context.Context, dir string) (string, error) {
	release, err := diskio.AcquireDir(ctx, dir)
	if err != nil {
		return "", err
	}
	defer release()
	raw, err := metadata.ReadKey(dir, agentModIDMetadataKey)
	if err != nil {
		return "", err
	}
	return decodeModTrackingID(raw, dir)
}

func modDirectoryID(ctx context.Context, dir string) string {
	release, err := diskio.AcquireDir(ctx, dir)
	if err != nil {
		return ""
	}
	defer release()
	file, err := os.Open(dir)
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()
	id, _ := platform.FileIdentity(file)
	return id
}

// Another session may have initialized the folder or detached the same copy since the lookup.
func (s *Service) assignModTrackingID(ctx context.Context, dir, copiedID string) (string, error) {
	release, err := diskio.AcquireDir(ctx, dir)
	if err != nil {
		return "", err
	}
	defer release()
	var id string
	err = metadata.UpdateKey(dir, agentModIDMetadataKey, func(raw json.RawMessage) (json.RawMessage, error) {
		current, err := decodeModTrackingID(raw, dir)
		if err != nil {
			return nil, err
		}
		if current != "" && current != copiedID {
			id = current
			return raw, nil
		}
		id = uuid.NewString()
		return json.Marshal(id)
	}, s.reportModMetadataCleanup(dir))
	if err != nil {
		return "", err
	}
	return id, nil
}

func (s *Service) reportModMetadataCleanup(modPath string) func(error) {
	return func(err error) {
		_ = infra.ReportError(s.log, err, "Agent", infra.Diagnostic{
			Severity: infra.DiagnosticWarn, Operation: "agent-session", Stage: "cleanup-mod-metadata",
			Fields: map[string]any{"modPath": modPath},
		})
	}
}

func (s *Service) reportModMetadataWarning(stage, modPath string, err error) {
	if err == nil || infra.IsCancellationError(err) {
		return
	}
	_ = infra.ReportError(s.log, err, "Agent", infra.Diagnostic{
		Severity: infra.DiagnosticWarn, Operation: "agent-session", Stage: stage,
		Fields: map[string]any{"modPath": modPath},
	})
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func samePhysicalDir(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	if platform.SamePathFold(a, b) {
		return true
	}
	finalA, errA := platform.FinalPath(a)
	finalB, errB := platform.FinalPath(b)
	if errA == nil && errB == nil {
		return platform.SamePathFold(finalA, finalB)
	}
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

func readTrackingDir(ctx context.Context, dir string) (string, []string, bool, error) {
	release, err := diskio.AcquireDir(ctx, dir)
	if err != nil {
		return "", nil, false, err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return "", nil, false, err
	}
	physical, err := platform.FinalPath(dir)
	if err != nil {
		return "", nil, false, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", nil, false, err
	}
	children := make([]string, 0)
	hasMetadata := false
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return "", nil, false, err
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if entry.Type().IsRegular() {
			if strings.EqualFold(name, metadata.FileName) {
				hasMetadata = true
			}
			continue
		}
		child := filepath.Join(dir, name)
		if entry.IsDir() {
			children = append(children, child)
			continue
		}
		info, statErr := os.Stat(child)
		if statErr != nil {
			continue
		}
		if info.IsDir() {
			children = append(children, child)
		} else if info.Mode().IsRegular() && strings.EqualFold(name, metadata.FileName) {
			hasMetadata = true
		}
	}
	return physical, children, hasMetadata, nil
}

func findModByTrackingID(
	ctx context.Context,
	recorded modLocation,
	gameRoots []SandboxRoot,
) (platform.DirectoryRef, error) {
	physicalRoots := make([]string, 0, len(gameRoots))
	queue := make([]string, 0, len(gameRoots))
	for _, root := range gameRoots {
		if physical, err := platform.FinalPath(root.Path); err == nil {
			physicalRoots = append(physicalRoots, physical)
		}
	}
	withinGameRoots := func(dir string) bool {
		for _, root := range physicalRoots {
			if pathWithin(root, dir) {
				return true
			}
		}
		return false
	}

	// A toggle normally only changes the last component. Check these siblings first,
	// but only a matching directory identity can end the search early.
	parent := filepath.Dir(recorded.ModPath)
	base := modname.StripDisabled(filepath.Base(recorded.ModPath))
	if physical, err := platform.FinalPath(parent); err == nil && withinGameRoots(physical) {
		_, children, _, _ := readTrackingDir(ctx, parent)
		for _, child := range children {
			if strings.EqualFold(modname.StripDisabled(filepath.Base(child)), base) {
				queue = append(queue, child)
			}
		}
	}
	for _, root := range gameRoots {
		queue = append(queue, root.Path)
	}

	var candidate platform.DirectoryRef
	var preferred, ambiguous bool
	visited := make(map[string]struct{})
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return platform.DirectoryRef{}, err
		}
		dir := queue[0]
		queue = queue[1:]
		physical, children, hasMetadata, err := readTrackingDir(ctx, dir)
		if err != nil {
			continue
		}
		key := platform.PathFoldKey(physical)
		if _, seen := visited[key]; seen {
			continue
		}
		visited[key] = struct{}{}
		if withinGameRoots(physical) {
			queue = append(queue, children...)
		}
		if !hasMetadata {
			continue
		}
		entry, err := entryPath(dir)
		if err != nil || !withinGameRoots(entry) || slices.ContainsFunc(physicalRoots, func(root string) bool {
			return platform.SamePathFold(root, entry)
		}) {
			continue
		}
		id, err := readModTrackingID(ctx, dir)
		if err != nil || id != recorded.ModID {
			continue
		}
		match := platform.DirectoryRef{Path: dir, ID: modDirectoryID(ctx, dir)}
		if recorded.directoryID != "" {
			if match.ID == recorded.directoryID {
				return match, nil
			}
			if match.ID == "" || platform.SameFileIdentityVolume(recorded.directoryID, match.ID) {
				continue
			}
		}

		// Across volumes and on filesystems without stable IDs, a name match
		// outranks a rename, but directory enumeration order cannot break ties.
		matchesName := strings.EqualFold(modname.StripDisabled(filepath.Base(dir)), base)
		if candidate.Path == "" || matchesName && !preferred {
			candidate, preferred, ambiguous = match, matchesName, false
		} else if matchesName == preferred {
			ambiguous = true
		}
	}
	if ambiguous {
		return platform.DirectoryRef{}, errors.New(
			"selected mod folder is unavailable: multiple folders match the original mod",
		)
	}
	return candidate, ctx.Err()
}

func (s *Service) resolveTrackedMod(
	ctx context.Context,
	recorded modLocation,
	gameRoots []SandboxRoot,
) (modLocation, error) {
	validate := func(scope AgentScope, expectedID string) (modLocation, bool) {
		validated, roots, err := s.resolveModInGameRoots(ctx, scope, gameRoots)
		if err != nil {
			return modLocation{}, false
		}
		id, err := readModTrackingID(ctx, validated.ModPath)
		if err != nil {
			s.reportModMetadataWarning("read-mod-tracking-id", validated.ModPath, err)
			return modLocation{}, false
		}
		if id != recorded.ModID {
			return modLocation{}, false
		}
		directoryID := modDirectoryID(ctx, validated.ModPath)
		if expectedID != "" && directoryID != expectedID {
			return modLocation{}, false
		}
		return modLocation{AgentScope: validated, directoryID: directoryID, roots: roots}, true
	}
	if mod, ok := validate(recorded.AgentScope, recorded.directoryID); ok {
		return mod, nil
	}

	found, err := findModByTrackingID(ctx, recorded, gameRoots)
	if err != nil {
		return modLocation{}, err
	}
	if found.Path != "" {
		scope := AgentScope{Type: "mod", ModID: recorded.ModID, ModPath: found.Path}
		if mod, ok := validate(scope, found.ID); ok {
			return mod, nil
		}
	}
	return modLocation{}, infra.AnnotateError(
		errors.New("selected mod folder is unavailable: original mod folder could not be found"),
		infra.Diagnostic{
			Operation: "agent-session", Stage: "resolve-mod-folder",
			Fields: map[string]any{"modId": recorded.ModID, "modPath": recorded.ModPath, "modName": recorded.ModName},
		},
	)
}

func (mod modLocation) updateLocation(ctx context.Context, client *db.Client, row *db.AgentSessionRow) error {
	if row.ModDirectoryID == mod.directoryID && platform.SamePathFold(derefString(row.ModPath), mod.ModPath) &&
		derefString(row.ModName) == mod.ModName {
		return nil
	}
	if err := client.AgentSessions.UpdateModLocation(
		ctx,
		mod.ModID,
		mod.directoryID,
		mod.ModPath,
		mod.ModName,
	); err != nil {
		return err
	}
	row.ModDirectoryID, row.ModPath, row.ModName = mod.directoryID, &mod.ModPath, &mod.ModName
	return nil
}

func (s *Service) selectMod(
	ctx context.Context,
	client *db.Client,
	scope AgentScope,
	gameRoots []SandboxRoot,
) (modLocation, error) {
	if scope.ModID != "" {
		row, err := client.AgentSessions.FindLatestModID(ctx, scope.ModID)
		if err != nil {
			return modLocation{}, err
		}
		recorded := modLocation{AgentScope: scope}
		if row != nil {
			recorded = modLocation{AgentScope: rowScope(*row), directoryID: row.ModDirectoryID}
		}
		mod, err := s.resolveTrackedMod(ctx, recorded, gameRoots)
		if err != nil || row == nil {
			return mod, err
		}
		return mod, mod.updateLocation(ctx, client, row)
	}

	validated, roots, err := s.resolveModInGameRoots(ctx, scope, gameRoots)
	if err != nil {
		return modLocation{}, err
	}
	mod := modLocation{AgentScope: validated, directoryID: modDirectoryID(ctx, validated.ModPath), roots: roots}
	id, err := readModTrackingID(ctx, mod.ModPath)
	if err != nil {
		s.reportModMetadataWarning("read-mod-tracking-id", mod.ModPath, err)
		return mod, ctx.Err()
	}
	if id != "" {
		row, err := client.AgentSessions.FindLatestModID(ctx, id)
		if err != nil {
			return modLocation{}, err
		}
		if row == nil {
			mod.ModID = id
			return mod, nil
		}
		original := row.ModDirectoryID != "" && row.ModDirectoryID == mod.directoryID
		if !original && !platform.SameFileIdentityVolume(row.ModDirectoryID, mod.directoryID) {
			recorded := modLocation{AgentScope: rowScope(*row), directoryID: row.ModDirectoryID}
			owner, err := s.resolveTrackedMod(ctx, recorded, gameRoots)
			if err != nil {
				return modLocation{}, err
			}
			original = samePhysicalDir(owner.ModPath, mod.ModPath)
		}
		if original {
			mod.ModID = id
			return mod, mod.updateLocation(ctx, client, row)
		}
	}

	mod.ModID, err = s.assignModTrackingID(ctx, mod.ModPath, id)
	if err != nil {
		s.reportModMetadataWarning("write-mod-tracking-id", mod.ModPath, err)
		return mod, ctx.Err()
	}
	return mod, nil
}

func bindModSession(ctx context.Context, client *db.Client, row *db.AgentSessionRow, mod modLocation) error {
	// Pending approvals and prior tool calls already refer to the old, path-based root.
	updated := *row
	updated.ModID, updated.ModDirectoryID = mod.ModID, mod.directoryID
	name := strings.TrimSpace(derefString(row.ModName))
	if name == "" {
		name = modname.DisplayName(mod.ModPath)
	}
	updated.ModRootID = rootID(name, mod.ModPath)
	updated.ModPath, updated.ModName = &mod.ModPath, &mod.ModName
	if err := client.AgentSessions.BindModIdentity(ctx, updated); err != nil {
		return err
	}
	*row = updated
	return nil
}

func (s *Service) resolveSessionScope(
	ctx context.Context,
	client *db.Client,
	row db.AgentSessionRow,
) (db.AgentSessionRow, []SandboxRoot, error) {
	gameRoots, err := s.loadGameRoots(ctx, client)
	if err != nil {
		return row, nil, err
	}
	if row.ScopeType != "mod" {
		_, roots, scopeErr := s.resolveScopeWithRoots(ctx, rowScope(row), gameRoots)
		return row, roots, scopeErr
	}

	var mod modLocation
	if row.ModID == "" {
		mod, err = s.selectMod(ctx, client, rowScope(row), gameRoots)
		if err == nil && mod.ModID != "" {
			err = bindModSession(ctx, client, &row, mod)
		}
	} else {
		mod, err = s.resolveTrackedMod(
			ctx,
			modLocation{AgentScope: rowScope(row), directoryID: row.ModDirectoryID},
			gameRoots,
		)
		if err == nil {
			err = mod.updateLocation(ctx, client, &row)
		}
	}
	if err != nil {
		return row, nil, err
	}
	if row.ModRootID != "" {
		mod.roots[0].ID = row.ModRootID
	}
	return row, mod.roots, nil
}

func (s *Service) backfillModTrackingIDs(ctx context.Context, client *db.Client) {
	rows, err := client.AgentSessions.ListUnboundMods(ctx)
	if err != nil {
		s.reportModMetadataWarning("list-unbound-mods", "", err)
		return
	}
	if len(rows) == 0 {
		return
	}
	gameRoots, err := s.loadGameRoots(ctx, client)
	if err != nil {
		s.reportModMetadataWarning("load-game-roots", "", err)
		return
	}
	locations := make(map[string]modLocation)
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		path := derefString(row.ModPath)
		key := platform.PathFoldKey(path)
		mod, ok := locations[key]
		if !ok {
			mod, err = s.selectMod(ctx, client, rowScope(row), gameRoots)
			if err != nil {
				s.reportModMetadataWarning("backfill-mod-tracking-id", path, err)
				continue
			}
			locations[key] = mod
		}
		if mod.ModID != "" {
			if err := bindModSession(ctx, client, &row, mod); err != nil {
				s.reportModMetadataWarning("bind-mod-identity", path, err)
			}
		}
	}
}
