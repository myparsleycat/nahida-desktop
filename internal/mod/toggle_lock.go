package mod

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/platform"
)

const legacyToggleLockFile = "nhd.toggle-lock"

const toggleLockTimeout = 2 * time.Second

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
	modPath, err = platform.LongPath(modPath)
	if err != nil {
		return gamelink.ToggleLockApplied{}, err
	}
	if locked && isDisabled(filepath.Base(modPath)) {
		return gamelink.ToggleLockApplied{}, errors.New("toggle lock requires an enabled mod")
	}
	if m.gameLink != nil {
		for _, state := range m.gameLink.States() {
			if state.Session != session || state.Status != gamelink.StatusConnected ||
				state.Info.Capabilities&gamelink.CapabilityToggleLock == 0 {
				continue
			}
			directory, ok := gamelink.ImporterRelativePath(state.Info.ImporterFolder, modPath)
			if !ok || directory == "." {
				return gamelink.ToggleLockApplied{}, errors.New("mod is outside the selected importer")
			}
			if unlockDirectory != "" {
				if locked || !filepath.IsLocal(unlockDirectory) || unlockDirectory == "." ||
					(!platform.SameOrChildPath(unlockDirectory, directory) &&
						!platform.SameOrChildPath(directory, unlockDirectory)) {
					return gamelink.ToggleLockApplied{}, errors.New("unlock directory must overlap the selected mod")
				}
				directory = unlockDirectory
			}
			reply, err := m.requestToggleLock(
				ctx,
				session,
				gamelink.SetToggleLock{Directory: directory, Locked: locked},
			)
			if err != nil {
				return gamelink.ToggleLockApplied{}, err
			}
			applied, ok := reply.(gamelink.ToggleLockApplied)
			if !ok || !platform.SamePathFold(applied.Directory, directory) || applied.Locked != locked {
				return gamelink.ToggleLockApplied{}, fmt.Errorf(
					"set toggle lock for %q: unexpected reply %v",
					directory,
					reply,
				)
			}
			return applied, nil
		}
	}
	return gamelink.ToggleLockApplied{}, gamelink.ErrNotConnected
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
