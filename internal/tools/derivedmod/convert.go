package derivedmod

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/platform"
)

const (
	StageWrite     = "write"
	StageSelfCheck = "self-check"
	StageCommit    = "commit"
	StageDisable   = "disable"
	StageManifest  = "manifest"
	StageComplete  = "complete"

	disabledPrefix = "DISABLED "
)

type Conversion struct {
	Files         string
	Version       int
	Converter     string
	Write         func(ctx context.Context, stagingPath string) error
	Check         func(ctx context.Context, stagingPath string) error
	WriteManifest func(path string, header Header, create bool) error
	Progress      func(stage string, done, total int)
}

type ConversionResult struct {
	ModPath    string
	SourcePath string
}

func (s *Lifecycle) Convert(ctx context.Context, sc *Scope, conversion Conversion) (ConversionResult, error) {
	if err := s.RequireMod(); err != nil {
		return ConversionResult{}, err
	}
	_, sourceID, err := managedFolder(sc.ModsRoot, sc.Root)
	if err != nil {
		return ConversionResult{}, err
	}
	parent := filepath.Dir(sc.Root)
	base := modname.StripDisabled(filepath.Base(sc.Root))
	wasDisabled := modname.IsDisabled(filepath.Base(sc.Root))
	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	staging, err := s.SiblingName(parent, s.kind.StagingPrefix+hex.EncodeToString(suffix[:]))
	if err != nil {
		return ConversionResult{}, err
	}
	// The disabled name keeps the game from loading a partial mod, and puts
	// the folder in the compressor's reach, which would rename its files.
	release, err := s.holdCompression(ctx, staging)
	if err != nil {
		return ConversionResult{}, err
	}
	defer release()
	if err := os.Mkdir(staging, 0o755); err != nil {
		return ConversionResult{}, err
	}
	sc.Fields["staging"] = staging
	_, generatedID, err := managedFolder(sc.ModsRoot, staging)
	if err != nil {
		return ConversionResult{}, err
	}

	var target, disabled string
	undo := func(cause error) error {
		return s.undoConvert(ctx, sc, cause, staging, target, generatedID, disabled, sourceID)
	}

	if err := s.reach(sc, StageWrite); err != nil {
		return ConversionResult{}, undo(err)
	}
	stagingPath, err := requireFolder(sc.ModsRoot, staging, generatedID)
	if err != nil {
		return ConversionResult{}, undo(err)
	}
	if err := conversion.Write(ctx, stagingPath); err != nil {
		return ConversionResult{}, undo(err)
	}
	if err := s.reach(sc, StageSelfCheck); err != nil {
		return ConversionResult{}, undo(err)
	}
	if _, err := requireFolder(sc.ModsRoot, staging, generatedID); err != nil {
		return ConversionResult{}, undo(err)
	}
	if err := conversion.Check(ctx, stagingPath); err != nil {
		var contract infra.ContractError
		if infra.IsCancellationError(err) || (errors.As(err, &contract) &&
			strings.HasPrefix(string(contract), s.kind.Code("SOURCE_CHANGED")+":")) {
			return ConversionResult{}, undo(err)
		}
		return ConversionResult{}, undo(
			infra.WithCause(infra.ContractError(s.kind.Code("VERIFY_FAILED")+":"+err.Error()), err),
		)
	}
	if err := s.reach(sc, StageCommit); err != nil {
		return ConversionResult{}, undo(err)
	}
	finalPath, err := s.SiblingName(parent, base+s.kind.Suffix)
	if err != nil {
		return ConversionResult{}, undo(err)
	}
	m := Header{
		Kind: s.kind.ManifestKind, Version: conversion.Version, Converter: conversion.Converter,
		ModPath: finalPath, Source: sc.Root, SourceID: sourceID, GeneratedID: generatedID, ReenableSource: !wasDisabled,
	}
	stagingPath, err = requireFolder(sc.ModsRoot, staging, generatedID)
	if err != nil {
		return ConversionResult{}, undo(err)
	}
	if err := conversion.WriteManifest(stagingPath, m, true); err != nil {
		return ConversionResult{}, undo(err)
	}
	// Enabling through the mod service installs the output's ShaderFixes
	// under a key of its own.
	ready, err := s.SiblingName(parent, disabledPrefix+filepath.Base(finalPath))
	if err != nil {
		return ConversionResult{}, undo(err)
	}
	releaseReady, err := s.holdCompression(ctx, ready)
	if err != nil {
		return ConversionResult{}, undo(err)
	}
	defer releaseReady()
	readyPath, err := platform.FinalEntryPath(ready)
	if err != nil {
		return ConversionResult{}, undo(err)
	}
	if !platform.SamePathFold(filepath.Dir(stagingPath), filepath.Dir(readyPath)) {
		return ConversionResult{}, undo(fmt.Errorf("%w: %q", platform.ErrDirectoryIdentity, ready))
	}
	if err := os.Rename(stagingPath, readyPath); err != nil {
		return ConversionResult{}, undo(err)
	}
	staging = ready
	sc.Fields["staging"] = staging
	if _, err := requireFolder(sc.ModsRoot, staging, generatedID); err != nil {
		return ConversionResult{}, undo(err)
	}
	if err := s.CheckSourceSnapshot(ctx, sc.Root, conversion.Files); err != nil {
		return ConversionResult{}, undo(err)
	}
	if !MatchesFolder(sc.ModsRoot, sc.Root, sourceID) {
		return ConversionResult{}, undo(infra.ContractError(s.kind.Code("SOURCE_CHANGED") + ":" + sc.Root))
	}
	enabled, err := s.mod.Enable(ctx, ready)
	if err != nil {
		return ConversionResult{}, undo(err)
	}
	target = enabled
	staging = ""
	sc.Fields["target"] = target
	if _, err := requireFolder(sc.ModsRoot, target, generatedID); err != nil {
		return ConversionResult{}, undo(err)
	}

	if err := s.reach(sc, StageDisable); err != nil {
		return ConversionResult{}, undo(err)
	}
	if conversion.Progress != nil {
		conversion.Progress(StageDisable, 0, 0)
	}
	if err := s.CheckSourceSnapshot(ctx, sc.Root, conversion.Files); err != nil {
		return ConversionResult{}, undo(err)
	}
	if !MatchesFolder(sc.ModsRoot, sc.Root, sourceID) {
		return ConversionResult{}, undo(infra.ContractError(s.kind.Code("SOURCE_CHANGED") + ":" + sc.Root))
	}
	source := sc.Root
	if !wasDisabled {
		// Disabling renames through the mod service, which takes its own disk
		// slot and schedules compression of the original's files.
		if source, err = s.mod.Disable(ctx, sc.Root); err != nil {
			return ConversionResult{}, undo(err)
		}
		disabled = source
		sc.Fields["disabledSource"] = source
		if _, err := requireFolder(sc.ModsRoot, source, sourceID); err != nil {
			return ConversionResult{}, undo(err)
		}
	}
	if err := s.reach(sc, StageManifest); err != nil {
		return ConversionResult{}, undo(err)
	}
	m.ModPath, m.Source = target, source
	targetPath, err := requireFolder(sc.ModsRoot, target, generatedID)
	if err != nil {
		return ConversionResult{}, undo(err)
	}
	if err := conversion.WriteManifest(targetPath, m, false); err != nil {
		return ConversionResult{}, undo(err)
	}
	if s.scheduleCompression != nil {
		s.scheduleCompression(targetPath)
	}

	if conversion.Progress != nil {
		conversion.Progress(StageComplete, 1, 1)
	}
	return ConversionResult{ModPath: target, SourcePath: source}, nil
}

// undoConvert deletes what a failed conversion wrote and enables the
// original again when the conversion disabled it. An output the mod service
// enabled is disabled through it first, which removes the ShaderFixes it
// installed.
func (s *Lifecycle) undoConvert(
	ctx context.Context, sc *Scope, cause error, staging, target, generatedID, disabled, sourceID string,
) error {
	ctx = context.WithoutCancel(ctx)
	state := map[string]any{"outputRemoved": true, "sourceEnabled": disabled == ""}
	var undoErrs []error
	if target != "" {
		retired, release, err := s.retireRollback(ctx, sc.ModsRoot, target, generatedID)
		state["shadersReleased"] = retired != ""
		target = retired
		if err != nil {
			undoErrs = append(undoErrs, err)
			state["outputRemoved"] = false
			target = ""
		} else {
			defer release()
		}
	}
	source := sc.Root
	if disabled != "" {
		source = disabled
	}
	preserve := platform.DirectoryRef{Path: source, ID: sourceID}
	for _, path := range []string{staging, target} {
		if path == "" {
			continue
		}
		if err := removeOwnedFolder(
			ctx,
			sc.ModsRoot,
			platform.DirectoryRef{Path: path, ID: generatedID},
			preserve,
		); err != nil {
			if platform.SamePathFold(path, target) {
				err = s.rollbackPending(path, err)
			}
			undoErrs = append(undoErrs, err)
			state["outputRemoved"] = false
		}
	}
	if disabled != "" {
		if _, err := requireFolder(sc.ModsRoot, disabled, sourceID); err != nil {
			undoErrs = append(undoErrs, err)
		} else if restored, err := s.mod.Enable(ctx, disabled); err != nil {
			undoErrs = append(undoErrs, err)
		} else if _, err := requireFolder(sc.ModsRoot, restored, sourceID); err != nil {
			undoErrs = append(undoErrs, err)
		} else {
			state["sourceEnabled"] = true
		}
	}
	if len(undoErrs) == 0 && infra.IsCancellationError(cause) {
		return cause
	}
	state["stage"] = sc.Stage
	errs := append([]error{cause}, undoErrs...)
	for i, undoErr := range undoErrs {
		var contract infra.ContractError
		if errors.As(undoErr, &contract) && strings.HasPrefix(string(contract), s.kind.Code("ROLLBACK_PENDING")+":") {
			errs[0], errs[i+1] = errs[i+1], errs[0]
			break
		}
	}
	return infra.AnnotateError(errors.Join(errs...), infra.Diagnostic{Fields: state})
}

func (s *Lifecycle) rollbackPending(path string, err error) error {
	return errors.Join(infra.ContractError(s.kind.Code("ROLLBACK_PENDING")+":"+path), err)
}

func (s *Lifecycle) retireRollback(ctx context.Context, root, target, id string) (string, func(), error) {
	if _, err := requireFolder(root, target, id); err != nil {
		located, findErr := findSiblingFolder(ctx, root, filepath.Dir(target), id)
		if findErr != nil {
			return "", nil, s.rollbackPending(target, errors.Join(err, findErr))
		}
		target = located
	}
	release, err := s.holdCompression(ctx, target)
	if err != nil {
		return "", nil, s.rollbackPending(target, err)
	}
	defer release()
	if _, err := requireFolder(root, target, id); err != nil {
		return "", nil, s.rollbackPending(target, err)
	}
	retired, err := s.mod.Disable(ctx, target)
	if err != nil {
		return "", nil, s.rollbackPending(target, err)
	}
	if _, err := requireFolder(root, retired, id); err != nil {
		return retired, nil, s.rollbackPending(retired, err)
	}
	releaseRetired, err := s.holdCompression(ctx, retired)
	if err != nil {
		return retired, nil, s.rollbackPending(retired, err)
	}
	return retired, releaseRetired, nil
}

func removeOwnedFolder(ctx context.Context, root string, target, preserve platform.DirectoryRef) error {
	release, err := diskio.AcquireDir(ctx, target.Path)
	if err != nil {
		return err
	}
	defer release()
	return platform.RemoveVerifiedDirectory(root, target, preserve)
}
