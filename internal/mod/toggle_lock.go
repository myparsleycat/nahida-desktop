package mod

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/platform"
)

const legacyToggleLockFile = "nhd.toggle-lock"

const toggleLockTimeout = 2 * time.Second

var ErrToggleLockNotConfirmed = errors.New("saved toggle lock not confirmed by game")

type toggleLockGameLink interface {
	States() []gamelink.State
	RequestSession(context.Context, gamelink.SessionID, gamelink.Message) (gamelink.Message, error)
}

type ToggleLockTarget struct {
	Session   gamelink.SessionID
	Locks     *gamelink.ToggleLockSnapshot
	Game      string
	Directory string
}

func (m *Mod) ToggleLockTargets(root string) []ToggleLockTarget {
	if m.gameLink == nil || root == "" {
		return nil
	}
	root, err := platform.LongPath(root)
	if err != nil {
		return nil
	}
	var targets []ToggleLockTarget
	for _, state := range m.gameLink.States() {
		if state.Status != gamelink.StatusConnected || state.Info.Capabilities&gamelink.CapabilityToggleLock == 0 {
			continue
		}
		directory, ok := gamelink.ImporterRelativePath(state.Info.ImporterFolder, root)
		if !ok {
			continue
		}
		game := filepath.Base(state.Info.ExePath)
		if game == "." {
			game = state.Importer
		}
		targets = append(targets, ToggleLockTarget{
			Session: state.Session, Game: game, Directory: directory, Locks: state.ToggleLocks,
		})
	}
	return targets
}

func (m *Mod) toggleLockTarget(root string, session gamelink.SessionID) (ToggleLockTarget, bool) {
	targets := m.ToggleLockTargets(root)
	index := slices.IndexFunc(targets, func(t ToggleLockTarget) bool { return t.Session == session })
	if index < 0 {
		return ToggleLockTarget{}, false
	}
	return targets[index], true
}

func (m *Mod) GetToggleLocks(ctx context.Context, session gamelink.SessionID) ([]string, error) {
	reply, err := m.requestToggleLock(ctx, session, gamelink.GetToggleLocks{})
	if err != nil {
		return nil, err
	}
	snapshot, ok := reply.(gamelink.ToggleLocks)
	if !ok {
		return nil, fmt.Errorf("get toggle locks: unexpected reply %T", reply)
	}
	return snapshot.Directories, nil
}

func (m *Mod) SetToggleLock(
	ctx context.Context, session gamelink.SessionID, modPath, unlockDirectory string, locked bool,
) (gamelink.ToggleLockApplied, error) {
	owned, err := m.ownedRoot(ctx, modPath)
	if err != nil {
		return gamelink.ToggleLockApplied{}, err
	}
	if owned.relative == "." || isNTEImporter(owned.game.Importer) {
		return gamelink.ToggleLockApplied{}, errors.New("toggle lock requires an INI-based mod")
	}
	if locked && isDisabled(filepath.Base(modPath)) {
		return gamelink.ToggleLockApplied{}, errors.New("toggle lock requires an enabled mod")
	}
	m.toggleLockMu.Lock()
	defer m.toggleLockMu.Unlock()

	logical := "."
	if session != (gamelink.SessionID{}) {
		target, ok := m.toggleLockTarget(owned.root.path, session)
		if !ok {
			return gamelink.ToggleLockApplied{}, gamelink.ErrNotConnected
		}
		logical = target.Directory
	}
	directory := filepath.Join(logical, owned.relative)
	if unlockDirectory != "" {
		if locked || !filepath.IsLocal(unlockDirectory) || unlockDirectory == "." ||
			(!platform.SameOrChildPath(unlockDirectory, directory) &&
				!platform.SameOrChildPath(directory, unlockDirectory)) {
			return gamelink.ToggleLockApplied{}, errors.New("unlock directory must overlap the selected mod")
		}
		directory = unlockDirectory
	}
	return m.saveAndApplyLock(
		ctx,
		session,
		*owned.game,
		logical,
		gamelink.SetToggleLock{Directory: directory, Locked: locked},
	)
}

func (m *Mod) SetOverlayToggleLock(
	ctx context.Context,
	session gamelink.SessionID,
	request gamelink.SetToggleLock,
) error {
	m.toggleLockMu.Lock()
	defer m.toggleLockMu.Unlock()
	games, err := m.listGames(ctx)
	if err != nil {
		return err
	}
	for _, game := range games {
		if isNTEImporter(game.Importer) {
			continue
		}
		target, ok := m.toggleLockTarget(game.ModFolderPath, session)
		if ok && platform.SameOrChildPath(target.Directory, request.Directory) &&
			!platform.SamePathFold(target.Directory, request.Directory) {
			_, err := m.saveAndApplyLock(ctx, session, game, target.Directory, request)
			return err
		}
	}
	// The overlay also exposes bindings outside registered mod folders.
	_, err = m.applyToggleLock(ctx, session, request)
	return err
}

func (m *Mod) saveAndApplyLock(ctx context.Context, session gamelink.SessionID, game GameConfig, logical string,
	request gamelink.SetToggleLock) (gamelink.ToggleLockApplied, error) {
	relative, err := filepath.Rel(logical, request.Directory)
	if err != nil || !filepath.IsLocal(relative) || relative == "." {
		if !request.Locked && session != (gamelink.SessionID{}) {
			return m.applyToggleLock(ctx, session, request)
		}
		return gamelink.ToggleLockApplied{}, errors.New("invalid mod lock directory")
	}
	// A game can connect while the offline menu is open.
	var connected []ToggleLockTarget
	pid := session.PID
	if session == (gamelink.SessionID{}) {
		connected = m.ToggleLockTargets(game.ModFolderPath)
		if len(connected) > 0 {
			pid = connected[0].Session.PID
		}
	}
	// Save the user's choice before sending. A timeout can still mean the DLL applied the request.
	pendingKey, err := m.saveToggleLock(ctx, game, relative, request.Locked, pid)
	if err != nil {
		return gamelink.ToggleLockApplied{}, err
	}
	applied := gamelink.ToggleLockApplied(request)
	if session == (gamelink.SessionID{}) {
		for _, target := range connected {
			live := request
			live.Directory = filepath.Join(target.Directory, relative)
			if _, err := m.applyToggleLock(ctx, target.Session, live); err != nil {
				return gamelink.ToggleLockApplied{}, errors.Join(ErrToggleLockNotConfirmed, err)
			}
		}
	} else {
		applied, err = m.applyToggleLock(ctx, session, request)
		if err != nil {
			return applied, errors.Join(ErrToggleLockNotConfirmed, err)
		}
	}
	if pid != 0 && pendingKey != "" {
		return applied, m.client.ModToggleLocks.DeletePendingUnlock(ctx, game.ID, pendingKey)
	}
	return applied, nil
}

func (m *Mod) applyToggleLock(
	ctx context.Context,
	session gamelink.SessionID,
	request gamelink.SetToggleLock,
) (gamelink.ToggleLockApplied, error) {
	reply, err := m.requestToggleLock(ctx, session, request)
	if err != nil {
		return gamelink.ToggleLockApplied{}, err
	}
	applied, ok := reply.(gamelink.ToggleLockApplied)
	if !ok || !platform.SamePathFold(applied.Directory, request.Directory) || applied.Locked != request.Locked {
		return gamelink.ToggleLockApplied{}, fmt.Errorf(
			"set toggle lock for %q: unexpected reply %v",
			request.Directory,
			reply,
		)
	}
	return applied, nil
}

func (m *Mod) saveToggleLock(
	ctx context.Context,
	game GameConfig,
	relative string,
	locked bool,
	pid uint32,
) (string, error) {
	rows, _, err := m.loadToggleLocks(ctx, game)
	if err != nil {
		return "", err
	}
	var pendingKey string
	match := slices.IndexFunc(rows, func(row db.ModToggleLockRow) bool {
		return platform.SamePathFold(row.RelativePath, relative)
	})
	if locked {
		_, id, _ := platform.RegularDirectoryIdentity(filepath.Join(game.ModFolderPath, relative))
		row := db.ModToggleLockRow{PathKey: toggleLockKey(relative), RelativePath: relative, DirectoryID: id}
		if pid != 0 {
			row.AppliedPath, row.AppliedPID = relative, pid
		}
		if match >= 0 {
			rows[match] = row
		} else {
			rows = append(rows, row)
		}
	} else {
		// Until the next reload the overlay still sends the DLL's pre-rename path.
		if pid != 0 {
			previous := slices.IndexFunc(rows, func(row db.ModToggleLockRow) bool {
				return row.AppliedPID == pid && platform.SamePathFold(row.AppliedPath, relative)
			})
			if previous >= 0 {
				match = previous
			}
		}
		if match < 0 {
			return "", nil
		}
		if pid != 0 {
			rows[match].AppliedPath, rows[match].AppliedPID = relative, pid
		}
		if rows[match].AppliedPath != "" {
			rows[match].PendingUnlock = true
			pendingKey = rows[match].PathKey
		} else {
			rows = slices.Delete(rows, match, match+1)
		}
	}
	return pendingKey, m.client.ModToggleLocks.Replace(ctx, game.ID, rows)
}

func (m *Mod) SavedToggleLocks(ctx context.Context, root string) ([]string, error) {
	owned, err := m.ownedRoot(ctx, root)
	if err != nil {
		return nil, err
	}
	m.toggleLockMu.Lock()
	defer m.toggleLockMu.Unlock()
	rows, _, err := m.loadToggleLocks(ctx, *owned.game)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(rows))
	for _, row := range rows {
		if !row.PendingUnlock {
			paths = append(paths, row.RelativePath)
		}
	}
	return paths, nil
}

func toggleLockKey(relative string) string {
	return strings.ToLower(filepath.ToSlash(relative))
}

func (m *Mod) loadToggleLocks(ctx context.Context, game GameConfig) ([]db.ModToggleLockRow, bool, error) {
	rows, err := m.client.ModToggleLocks.List(ctx, game.ID)
	if err != nil || len(rows) == 0 {
		return nil, false, err
	}
	release, err := diskio.AcquireDir(ctx, game.ModFolderPath)
	if err != nil {
		return nil, false, err
	}
	defer release()
	changed := false
	seen := make(map[string]int, len(rows))
	resolved := rows[:0]
	for _, row := range rows {
		if !filepath.IsLocal(row.RelativePath) || row.RelativePath == "." ||
			row.AppliedPath != "" && (!filepath.IsLocal(row.AppliedPath) || row.AppliedPath == ".") {
			return nil, false, errors.New("invalid saved toggle lock path")
		}
		next := resolveSavedLock(game.ModFolderPath, row)
		changed = changed || next != row
		if index, ok := seen[next.PathKey]; ok {
			// When a move replaces another saved folder the surviving lock owns the path.
			if !next.PendingUnlock {
				resolved[index] = next
			}
			changed = true
			continue
		}
		seen[next.PathKey] = len(resolved)
		resolved = append(resolved, next)
	}
	return resolved, changed, nil
}

func resolveSavedLock(root string, row db.ModToggleLockRow) db.ModToggleLockRow {
	_, id, _ := platform.RegularDirectoryIdentity(filepath.Join(root, row.RelativePath))
	if id == row.DirectoryID {
		return row
	}
	// Keep the DISABLED prefix. An enabled sibling can be a different mod.
	if row.DirectoryID != "" {
		if moved, err := platform.FindDirectoryByID(root, row.DirectoryID); err == nil {
			row.RelativePath = moved
			row.PathKey = toggleLockKey(moved)
			return row
		}
	}
	if id != "" {
		row.DirectoryID = id
	}
	return row
}

func (m *Mod) RestoreToggleLocks(ctx context.Context, session gamelink.SessionID) error {
	return m.syncToggleLocks(ctx, session, true)
}

func (m *Mod) ReloadToggleLocks(ctx context.Context, session gamelink.SessionID) error {
	return m.syncToggleLocks(ctx, session, false)
}

func (m *Mod) syncToggleLocks(ctx context.Context, session gamelink.SessionID, initial bool) error {
	if m.gameLink == nil {
		return gamelink.ErrNotConnected
	}
	m.toggleLockMu.Lock()
	defer m.toggleLockMu.Unlock()
	games, err := m.listGames(ctx)
	if err != nil {
		return err
	}
	states := m.gameLink.States()
	for _, state := range states {
		if state.Session != session || state.Status != gamelink.StatusConnected ||
			state.Info.Capabilities&gamelink.CapabilityToggleLock == 0 {
			continue
		}
		var failures []error
		for _, game := range games {
			if isNTEImporter(game.Importer) {
				continue
			}
			root, err := platform.LongPath(game.ModFolderPath)
			if err != nil {
				if gameUsesImporter(game, state.Importer) ||
					platform.SameOrChildPath(state.Info.ImporterFolder, game.ModFolderPath) {
					failures = append(failures, err)
				}
				continue
			}
			logical, ok := gamelink.ImporterRelativePath(state.Info.ImporterFolder, root)
			if !ok {
				continue
			}
			if err := m.syncGameLocks(ctx, game, logical, state, states, initial); err != nil {
				failures = append(failures, err)
			}
		}
		return errors.Join(failures...)
	}
	return gamelink.ErrNotConnected
}

func (m *Mod) syncGameLocks(
	ctx context.Context,
	game GameConfig,
	logical string,
	state gamelink.State,
	states []gamelink.State,
	initial bool,
) error {
	rows, changed, err := m.loadToggleLocks(ctx, game)
	if err != nil || len(rows) == 0 {
		return err
	}
	existing := make(map[string]bool)
	if state.ToggleLocks != nil {
		for _, path := range state.ToggleLocks.Directories {
			existing[platform.PathFoldKey(path)] = true
		}
	}
	active := make(map[string]bool, len(rows))
	for _, row := range rows {
		if !row.PendingUnlock && !libraryDisabledPath(".", row.RelativePath) {
			active[row.PathKey] = true
		}
	}
	kept := rows[:0]
	for _, row := range rows {
		if row.PendingUnlock && row.AppliedPID != state.Session.PID {
			// A second instance can connect before the process that owns the pending unlock.
			if slices.ContainsFunc(states, func(s gamelink.State) bool { return s.PID == row.AppliedPID }) {
				kept = append(kept, row)
			} else {
				changed = true
			}
			continue
		}
		// The DLL may have followed a rename during a reload while Desktop was disconnected.
		if row.PendingUnlock && existing[platform.PathFoldKey(filepath.Join(logical, row.RelativePath))] {
			row.AppliedPath = row.RelativePath
		}
		// Only remove a Desktop lock whose previous path has no current owner.
		if row.AppliedPath != "" && !active[toggleLockKey(row.AppliedPath)] {
			directory := filepath.Join(logical, row.AppliedPath)
			if row.AppliedPID == state.Session.PID && existing[platform.PathFoldKey(directory)] {
				if _, err := m.applyToggleLock(
					ctx,
					state.Session,
					gamelink.SetToggleLock{Directory: directory},
				); err != nil {
					return err
				}
			}
			row.AppliedPath, row.AppliedPID = "", 0
			changed = true
		}
		if row.PendingUnlock {
			changed = true
			continue
		}
		if active[row.PathKey] && (initial || !platform.SamePathFold(row.AppliedPath, row.RelativePath)) {
			directory := filepath.Join(logical, row.RelativePath)
			if !existing[platform.PathFoldKey(directory)] {
				request := gamelink.SetToggleLock{Directory: directory, Locked: true}
				if _, err := m.applyToggleLock(ctx, state.Session, request); err != nil {
					return err
				}
			}
			changed = changed || !platform.SamePathFold(row.AppliedPath, row.RelativePath) ||
				row.AppliedPID != state.Session.PID
			row.AppliedPath, row.AppliedPID = row.RelativePath, state.Session.PID
		}
		kept = append(kept, row)
	}
	if changed {
		return m.client.ModToggleLocks.Replace(ctx, game.ID, kept)
	}
	return nil
}

func (m *Mod) requestToggleLock(
	ctx context.Context, session gamelink.SessionID, request gamelink.Message,
) (gamelink.Message, error) {
	if m.gameLink == nil {
		return nil, gamelink.ErrNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, toggleLockTimeout)
	defer cancel()
	return m.gameLink.RequestSession(ctx, session, request)
}
