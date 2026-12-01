package derivedmod

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/platform"
)

const (
	stageRetire = "disable-copy"
	stageEnable = "enable-source"
	stageDelete = "delete-copy"
)

type RestoreResult struct {
	ModName            string
	SourcePath         string
	SourceEnabled      bool
	CleanupPendingPath string
}

// Restore deletes a mod the converter made and enables its original again,
// unless the original was already disabled before the conversion.
//
// The converted mod is disabled through the mod service before the original
// is enabled, which removes the ShaderFixes it installed; a failure to enable
// the original enables it again, so the restore can be retried.
func (s *Lifecycle) Restore(
	ctx context.Context,
	sc *Scope,
	version int,
	readHeader func(root string) (Header, bool, error),
) (RestoreResult, error) {
	if err := s.RequireMod(); err != nil {
		return RestoreResult{}, err
	}
	m, generated, err := readHeader(sc.Root)
	if err != nil {
		return RestoreResult{}, err
	}
	if !generated {
		return RestoreResult{}, infra.ContractError(s.kind.Code("NOT_GENERATED") + ":" + sc.Root)
	}
	if !m.HasIdentity(version) || !MatchesFolder(sc.ModsRoot, sc.Root, m.GeneratedID) {
		return RestoreResult{}, infra.ContractError(s.kind.Code("RESTORE_IDENTITY") + ":" + sc.Root)
	}
	sc.Fields["source"] = m.Source
	source, ok := LocateSource(ctx, sc.ModsRoot, m)
	if !ok {
		if err := ctx.Err(); err != nil {
			return RestoreResult{}, err
		}
		return RestoreResult{}, infra.ContractError(s.kind.Code("SOURCE_MISSING") + ":" + m.Source)
	}
	sc.Fields["located"] = source
	enabled := !modname.IsDisabled(filepath.Base(source))

	sc.Stage = stageRetire
	wasEnabled := !modname.IsDisabled(filepath.Base(sc.Root))
	releaseCopy, err := s.holdCompression(ctx, sc.Root)
	if err != nil {
		return RestoreResult{}, err
	}
	defer releaseCopy()
	if err := s.kind.VerifyRestorePair(sc.ModsRoot, sc.Root, source, m); err != nil {
		return RestoreResult{}, err
	}
	retired, err := s.mod.Disable(ctx, sc.Root)
	if err != nil {
		return RestoreResult{}, err
	}
	sc.Fields["retired"] = retired
	rollback := func(cause error) (RestoreResult, error) {
		var backErr error
		if wasEnabled && MatchesFolder(sc.ModsRoot, retired, m.GeneratedID) {
			var restored string
			restored, backErr = s.mod.Enable(context.WithoutCancel(ctx), retired)
			if backErr == nil {
				_, backErr = requireFolder(sc.ModsRoot, restored, m.GeneratedID)
			}
			sc.Fields["copyRestored"] = backErr == nil
		}
		return RestoreResult{}, errors.Join(cause, backErr)
	}
	release, err := s.holdCompression(ctx, retired)
	if err != nil {
		return rollback(err)
	}
	defer release()

	if err := s.kind.VerifyRestorePair(sc.ModsRoot, retired, source, m); err != nil {
		return rollback(err)
	}
	restored := source
	if m.ReenableSource && !enabled {
		sc.Stage = stageEnable
		if restored, err = s.mod.Enable(ctx, source); err != nil {
			return rollback(err)
		}
		enabled = true
		sc.Fields["restoredSource"] = restored
	}

	result := RestoreResult{
		ModName: filepath.Base(restored), SourcePath: restored, SourceEnabled: enabled,
	}
	sc.Stage = stageDelete
	target := platform.DirectoryRef{Path: retired, ID: m.GeneratedID}
	preserve := platform.DirectoryRef{Path: restored, ID: m.SourceID}
	if err := removeOwnedFolder(context.WithoutCancel(ctx), sc.ModsRoot, target, preserve); err != nil {
		switch {
		case errors.Is(err, platform.ErrDirectoryOverlap):
			return result, infra.ContractError(s.kind.Code("RESTORE_OVERLAP") + ":" + restored)
		case errors.Is(err, platform.ErrDirectoryIdentity), errors.Is(err, os.ErrNotExist):
			if !MatchesFolder(sc.ModsRoot, restored, m.SourceID) {
				return RestoreResult{}, infra.WithCause(
					infra.ContractError(s.kind.Code("SOURCE_MISSING")+":"+restored),
					err,
				)
			}
			return result, infra.WithCause(infra.ContractError(s.kind.Code("RESTORE_IDENTITY")+":"+retired), err)
		default:
			result.CleanupPendingPath = retired
			return result, err
		}
	}
	return result, nil
}
