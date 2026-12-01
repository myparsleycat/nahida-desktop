package frameinterp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/mod/semver"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modname"
	"nahida.live/desktop/internal/modruntime"
	"nahida.live/desktop/internal/platform"
)

const (
	diagnosticWhere = "FrameInterp"
	operationPrefix = "frame-interp-"

	stageResolve  = "resolve"
	stageCommit   = "commit"
	stageManifest = "manifest"
	stageRetire   = "disable-copy"
	stageEnable   = "enable-source"
	stageDelete   = "delete-copy"

	// managedZstdExtension is the suffix background compression gives the
	// files it compresses in disabled mods.
	managedZstdExtension = ".nzst"

	disabledPrefix = "DISABLED "
	// shaderFixesMarker is the mod service's record of the ShaderFixes it
	// installed for one folder. A copy that kept the source's record would
	// lose them when the source is disabled.
	shaderFixesMarker = ".nahida-shader-fixes.json"
)

var importers = []string{"GIMI", "SRMI", "ZZMI", "EFMI"}

type ModToggler interface {
	Enable(context.Context, string) (string, error)
	Disable(context.Context, string) (string, error)
}

// CompressionHolder keeps background compression out of a folder while the
// converter writes it under a disabled name.
type CompressionHolder interface {
	HoldCompression(ctx context.Context, path string) (release func(), err error)
}

type Options struct {
	Log       *infra.Log
	GamePaths modruntime.GamePaths
	// Mod enables and disables mods; when it is also a CompressionHolder,
	// staging folders are kept from compression.
	Mod       ModToggler
	FS        *platform.FS
	EventEmit func(string, ...any)
}

type Service struct {
	log                 *infra.Log
	games               modruntime.GamePaths
	mod                 ModToggler
	hold                CompressionHolder
	scheduleCompression func(string)
	fs                  *platform.FS
	emit                func(string, ...any)
	mu                  sync.Mutex
	// cached is the last plan Analyze made, which Apply takes instead of
	// analyzing again while the folder's files are unchanged.
	cacheMu sync.Mutex
	cached  *cachedPlan
	// checkpoint is replaced in tests to fail a conversion after a stage.
	checkpoint func(stage string) error
}

type cachedPlan struct {
	root, digest string
	plan         *plan
}

func NewWithOptions(opts Options) *Service {
	s := &Service{log: opts.Log, games: opts.GamePaths, mod: opts.Mod, fs: opts.FS, emit: opts.EventEmit}
	s.hold, _ = opts.Mod.(CompressionHolder)
	if scheduler, ok := opts.Mod.(interface{ ScheduleCompression(string) }); ok {
		s.scheduleCompression = scheduler.ScheduleCompression
	}
	if s.fs == nil {
		s.fs = platform.NewFS()
	}
	return s
}

func (s *Service) UseClient(client *db.Client) {
	if client != nil {
		s.games = client.GamePaths
	}
}

// Importers returns the games whose mods the converter reads.
func Importers() []string { return slices.Clone(importers) }

func supportedImporter(importer string) bool {
	return slices.ContainsFunc(importers, func(name string) bool { return strings.EqualFold(name, importer) })
}

type scope struct {
	// modPath is the path the caller named, which progress events carry.
	modPath  string
	root     string
	modsRoot string
	importer string
	stage    string
	fields   map[string]any
}

func run[T any](
	ctx context.Context,
	s *Service,
	operation, modPath string,
	exclusive bool,
	action func(*scope) (T, error),
) (T, error) {
	var zero T
	sc := &scope{modPath: modPath, stage: stageResolve, fields: map[string]any{"modPath": modPath}}
	report := func(err error) error {
		if err == nil || infra.IsCancellationError(err) {
			return err
		}
		// A bare contract error is an expected answer; one carrying causes or
		// rollback state is still a failure worth logging.
		if _, ok := err.(infra.ContractError); ok { //nolint:errorlint // only an unwrapped contract error goes unlogged
			return err
		}
		return infra.ReportError(s.log, err, diagnosticWhere, infra.Diagnostic{
			Operation: operationPrefix + operation,
			Stage:     sc.stage,
			Fields:    sc.fields,
		})
	}

	if s.games == nil {
		return zero, report(errors.New("frame interpolation is not bound to a database"))
	}
	location, err := modruntime.ResolveMod(ctx, s.games, modPath)
	if err != nil {
		return zero, report(err)
	}
	if location.Importer == "" {
		return zero, infra.ContractError(ErrorUnbound + ":" + location.Root)
	}
	if !supportedImporter(location.Importer) {
		return zero, infra.ContractError(ErrorUnsupportedGame + ":" + location.Root)
	}
	sc.root, sc.importer = location.Root, location.Importer
	sc.fields["resolvedInput"] = sc.root
	sc.modsRoot, err = platform.FinalPath(location.ModsRoot)
	if err != nil {
		return zero, report(err)
	}
	sc.fields["importer"] = location.Importer

	if exclusive {
		s.mu.Lock()
		defer s.mu.Unlock()
	}
	result, err := action(sc)
	return result, report(err)
}

func (s *Service) progress(sc *scope) reportFunc {
	return func(track, tracks int, stage string, done, total int) {
		if s.emit != nil {
			s.emit(ProgressEvent, Progress{
				ModPath: sc.modPath, Stage: stage, Done: done, Total: total, Track: track, Tracks: tracks,
			})
		}
	}
}

func (s *Service) reach(sc *scope, stage string) error {
	sc.stage = stage
	if s.checkpoint != nil {
		return s.checkpoint(stage)
	}
	return nil
}

// Analyze reports what converting the mod at modPath would do, or, for a
// folder the converter made, what it holds and where its original is. The
// plan of a mod that can be converted is kept for Apply until Forget or the
// next analysis.
func (s *Service) Analyze(ctx context.Context, modPath string) (Analysis, error) {
	return run(ctx, s, "analyze", modPath, false, func(sc *scope) (Analysis, error) {
		analysis, p, err := s.analyze(ctx, sc, "")
		if err == nil && analysis.CanApply {
			s.keepPlan(sc.root, analysis.Digest, p)
		}
		return analysis, err
	})
}

// analyze takes the plan kept by Analyze when it reported digest and the
// folder is unchanged, and otherwise analyzes the folder again.
func (s *Service) analyze(ctx context.Context, sc *scope, digest string) (Analysis, *plan, error) {
	sc.stage = StageAnalyze
	m, generated, err := readManifest(sc.root)
	if err != nil {
		return Analysis{}, nil, err
	}
	scan, err := scanTree(ctx, sc.root)
	if err != nil {
		return Analysis{}, nil, err
	}
	if generated {
		var source string
		found, overlap := false, false
		switch {
		case m.Version == 1:
			source = m.Source
		case m.hasIdentity() && matchesFolder(sc.modsRoot, sc.root, m.GeneratedID):
			source = m.Source
			if located, ok := locateSource(ctx, sc.modsRoot, m); ok {
				source = located
				err := verifyRestorePair(sc.modsRoot, sc.root, source, m)
				found = err == nil
				overlap = errors.Is(err, errRestoreOverlap)
			}
			if err := ctx.Err(); err != nil {
				return Analysis{}, nil, err
			}
		}
		return Analysis{
			ModPath:  sc.root,
			Importer: sc.importer,
			Generated: &Generated{
				Source:     source,
				Restorable: found,
				Legacy:     m.Version == 1,
				Overlap:    overlap,
				Outdated:   outdated(m.Converter),
			},
			Tracks:      nonNil(m.Tracks),
			Kept:        nonNil(m.Kept),
			OutputBytes: scan.bytes,
		}, nil, nil
	}

	// Enabling the mod restores compressed files.
	if scan.compressed {
		return Analysis{}, nil, infra.ContractError(ErrorSourceCompressed + ":" + sc.root)
	}
	p := s.takePlan(sc.root, digest, scan.files)
	if p == nil {
		if p, err = analyzeMod(ctx, sc.root, sc.importer, s.progress(sc)); err != nil {
			return Analysis{}, nil, err
		}
		if err := checkSourceSnapshot(ctx, sc.root, scan.files); err != nil {
			return Analysis{}, nil, err
		}
		p.files = scan.files
		// A converted mod whose manifest was lost still holds the converter's
		// lines, and converting it again would stack a second conversion.
		if slices.ContainsFunc(p.mod.files, func(file *iniFile) bool { return hasMarker(file.text) }) {
			return Analysis{
				ModPath:   sc.root,
				Importer:  sc.importer,
				Generated: &Generated{},
				Tracks:    []TrackSummary{},
				Kept:      []Kept{},
			}, nil, nil
		}
		if len(p.tracks) == 0 && len(p.kept) == 0 {
			return Analysis{}, nil, infra.ContractError(ErrorNoAnimation + ":" + sc.root)
		}
	}
	return Analysis{
		ModPath:     sc.root,
		Importer:    sc.importer,
		Tracks:      p.summaries(),
		Kept:        nonNil(p.kept),
		SourceBytes: scan.bytes,
		OutputBytes: p.outputBytes(scan.bytes),
		Digest:      p.digest(scan.files),
		CanApply:    len(p.tracks) > 0,
	}, p, nil
}

// takePlan returns and forgets the plan the last Analyze made of the folder
// at root when it reported digest and the folder's files have not changed
// since.
func (s *Service) takePlan(root, digest, files string) *plan {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	c := s.cached
	if c == nil || digest == "" {
		return nil
	}
	s.cached = nil
	if c.digest != digest || c.plan.files != files || !samePhysicalPath(c.root, root) {
		return nil
	}
	return c.plan
}

func (s *Service) keepPlan(root, digest string, p *plan) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	s.cached = &cachedPlan{root: root, digest: digest, plan: p}
}

// Forget drops the plan kept from analyzing the mod at modPath.
func (s *Service) Forget(modPath string) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.cached != nil && samePhysicalPath(s.cached.root, modPath) {
		s.cached = nil
	}
}

// outdated reports a manifest written by an earlier converter, whose output
// this version writes differently.
func outdated(converter string) bool {
	version := "v" + converter
	return !semver.IsValid(version) || semver.Compare(version, "v"+ConverterVersion) < 0
}

func (m manifest) hasIdentity() bool {
	return m.Version == manifestVersion && m.Source != "" &&
		m.SourceID != "" && m.GeneratedID != "" && m.SourceID != m.GeneratedID
}

var errRestoreOverlap = infra.ContractError(ErrorRestoreOverlap)

func managedFolder(modsRoot, path string) (physical, id string, err error) {
	physical, id, err = platform.RegularDirectoryIdentity(path)
	if err != nil {
		return "", "", err
	}
	if !platform.SameOrChildPath(modsRoot, physical) || platform.SamePathFold(modsRoot, physical) {
		return "", "", fmt.Errorf("folder %q is outside the managed descendants of %q", path, modsRoot)
	}
	return physical, id, nil
}

func requireFolder(modsRoot, path, want string) (string, error) {
	physical, id, err := managedFolder(modsRoot, path)
	if err != nil {
		return "", err
	}
	if id != want {
		return "", fmt.Errorf("%w: %q", platform.ErrDirectoryIdentity, path)
	}
	return physical, nil
}

func matchesFolder(modsRoot, path, want string) bool {
	_, err := requireFolder(modsRoot, path, want)
	return err == nil
}

func verifyRestorePair(modsRoot, generated, source string, m manifest) error {
	copyPath, err := requireFolder(modsRoot, generated, m.GeneratedID)
	if err != nil {
		return infra.WithCause(infra.ContractError(ErrorRestoreIdentity+":"+generated), err)
	}
	sourcePath, err := requireFolder(modsRoot, source, m.SourceID)
	if err != nil {
		return infra.WithCause(infra.ContractError(ErrorSourceMissing+":"+source), err)
	}
	if platform.SameOrChildPath(copyPath, sourcePath) || platform.SameOrChildPath(sourcePath, copyPath) {
		return fmt.Errorf("%w:%s", errRestoreOverlap, source)
	}
	return nil
}

func checkSourceSnapshot(ctx context.Context, root, expected string) error {
	scan, err := scanTree(ctx, root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return infra.WithCause(infra.ContractError(ErrorSourceChanged+":"+root), err)
		}
		return err
	}
	if scan.files != expected {
		return infra.ContractError(ErrorSourceChanged + ":" + root)
	}
	return nil
}

func locateSource(ctx context.Context, modsRoot string, m manifest) (string, bool) {
	if matchesFolder(modsRoot, m.Source, m.SourceID) {
		return m.Source, true
	}
	path, err := findSiblingFolder(ctx, modsRoot, filepath.Dir(m.Source), m.SourceID)
	return path, err == nil
}

func findSiblingFolder(ctx context.Context, modsRoot, parent, id string) (string, error) {
	physical, err := platform.FinalPath(parent)
	if err != nil {
		return "", err
	}
	if !platform.SameOrChildPath(modsRoot, physical) {
		return "", fmt.Errorf("%w: %q", platform.ErrDirectoryIdentity, parent)
	}
	release, err := diskio.AcquireDir(ctx, physical)
	if err != nil {
		return "", err
	}
	defer release()
	entries, err := os.ReadDir(parent)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(parent, entry.Name())
		if matchesFolder(modsRoot, path, id) {
			return path, nil
		}
	}
	return "", fmt.Errorf("%w: directory ID %s in %q", os.ErrNotExist, id, parent)
}

func (s *Service) holdCompression(ctx context.Context, path string) (func(), error) {
	if s.hold == nil {
		return func() {}, nil
	}
	return s.hold.HoldCompression(ctx, path)
}

// siblingName returns a name for a new folder in parent that no entry there
// has.
func (s *Service) siblingName(parent, name string) (string, error) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return filepath.Join(parent, s.fs.GetUniqueName(name, names)), nil
}

// Apply converts the mod at input.ModPath into a new mod next to it and
// disables the original.
//
// The output is written and checked under a disabled staging name, so the
// game never loads a partial mod, and the original is disabled only once
// the output is in place. On failure it attempts to remove the output and
// restore the original's state.
func (s *Service) Apply(ctx context.Context, input ApplyInput) (Result, error) {
	return run(ctx, s, "apply", input.ModPath, true, func(sc *scope) (Result, error) {
		if s.mod == nil {
			return Result{}, errors.New("mod service is unavailable")
		}
		analysis, p, err := s.analyze(ctx, sc, input.Digest)
		if err != nil {
			return Result{}, err
		}
		switch {
		case analysis.Generated != nil:
			return Result{}, infra.ContractError(ErrorGeneratedMod + ":" + sc.root)
		case analysis.Digest != input.Digest:
			return Result{}, infra.ContractError(ErrorSourceChanged + ":" + sc.root)
		case !analysis.CanApply:
			return Result{}, infra.ContractError(ErrorNoAnimation + ":" + sc.root)
		}
		return s.convert(ctx, sc, p, analysis)
	})
}

func (s *Service) convert(ctx context.Context, sc *scope, p *plan, analysis Analysis) (Result, error) {
	_, sourceID, err := managedFolder(sc.modsRoot, sc.root)
	if err != nil {
		return Result{}, err
	}
	parent := filepath.Dir(sc.root)
	base := modname.StripDisabled(filepath.Base(sc.root))
	wasDisabled := modname.IsDisabled(filepath.Base(sc.root))
	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	staging, err := s.siblingName(parent, "DISABLED .nhd-fi-"+hex.EncodeToString(suffix[:]))
	if err != nil {
		return Result{}, err
	}
	// The disabled name keeps the game from loading a partial mod, and puts
	// the folder in the compressor's reach, which would rename its files.
	release, err := s.holdCompression(ctx, staging)
	if err != nil {
		return Result{}, err
	}
	defer release()
	if err := os.Mkdir(staging, 0o755); err != nil {
		return Result{}, err
	}
	sc.fields["staging"] = staging
	_, generatedID, err := managedFolder(sc.modsRoot, staging)
	if err != nil {
		return Result{}, err
	}

	var target, disabled string
	undo := func(cause error) error {
		return s.undoConvert(ctx, sc, cause, staging, target, generatedID, disabled, sourceID)
	}

	progress := s.progress(sc).track(0, 0)
	if err := s.reach(sc, StageWrite); err != nil {
		return Result{}, undo(err)
	}
	stagingPath, err := requireFolder(sc.modsRoot, staging, generatedID)
	if err != nil {
		return Result{}, undo(err)
	}
	if err := generate(ctx, p, stagingPath, progress); err != nil {
		return Result{}, undo(err)
	}
	if err := s.reach(sc, StageSelfCheck); err != nil {
		return Result{}, undo(err)
	}
	if _, err := requireFolder(sc.modsRoot, staging, generatedID); err != nil {
		return Result{}, undo(err)
	}
	if err := selfCheck(ctx, p, stagingPath, progress); err != nil {
		var contract infra.ContractError
		if infra.IsCancellationError(err) || (errors.As(err, &contract) &&
			strings.HasPrefix(string(contract), ErrorSourceChanged+":")) {
			return Result{}, undo(err)
		}
		return Result{}, undo(infra.WithCause(infra.ContractError(ErrorVerifyFailed+":"+err.Error()), err))
	}
	if err := s.reach(sc, stageCommit); err != nil {
		return Result{}, undo(err)
	}
	finalPath, err := s.siblingName(parent, base+generatedSuffix)
	if err != nil {
		return Result{}, undo(err)
	}
	m := newManifest(p, finalPath)
	m.Source, m.SourceID, m.ReenableSource = sc.root, sourceID, !wasDisabled
	m.GeneratedID = generatedID
	stagingPath, err = requireFolder(sc.modsRoot, staging, generatedID)
	if err != nil {
		return Result{}, undo(err)
	}
	if err := writeManifest(stagingPath, m, true); err != nil {
		return Result{}, undo(err)
	}
	// Enabling through the mod service installs the output's ShaderFixes
	// under a key of its own.
	ready, err := s.siblingName(parent, disabledPrefix+filepath.Base(finalPath))
	if err != nil {
		return Result{}, undo(err)
	}
	releaseReady, err := s.holdCompression(ctx, ready)
	if err != nil {
		return Result{}, undo(err)
	}
	defer releaseReady()
	readyPath, err := platform.FinalEntryPath(ready)
	if err != nil {
		return Result{}, undo(err)
	}
	if !platform.SamePathFold(filepath.Dir(stagingPath), filepath.Dir(readyPath)) {
		return Result{}, undo(fmt.Errorf("%w: %q", platform.ErrDirectoryIdentity, ready))
	}
	if err := os.Rename(stagingPath, readyPath); err != nil {
		return Result{}, undo(err)
	}
	staging = ready
	sc.fields["staging"] = staging
	if _, err := requireFolder(sc.modsRoot, staging, generatedID); err != nil {
		return Result{}, undo(err)
	}
	if err := checkSourceSnapshot(ctx, sc.root, p.files); err != nil {
		return Result{}, undo(err)
	}
	if !matchesFolder(sc.modsRoot, sc.root, sourceID) {
		return Result{}, undo(infra.ContractError(ErrorSourceChanged + ":" + sc.root))
	}
	enabled, err := s.mod.Enable(ctx, ready)
	if err != nil {
		return Result{}, undo(err)
	}
	target = enabled
	staging = ""
	sc.fields["target"] = target
	if _, err := requireFolder(sc.modsRoot, target, generatedID); err != nil {
		return Result{}, undo(err)
	}

	if err := s.reach(sc, StageDisable); err != nil {
		return Result{}, undo(err)
	}
	progress(StageDisable, 0, 0)
	if err := checkSourceSnapshot(ctx, sc.root, p.files); err != nil {
		return Result{}, undo(err)
	}
	if !matchesFolder(sc.modsRoot, sc.root, sourceID) {
		return Result{}, undo(infra.ContractError(ErrorSourceChanged + ":" + sc.root))
	}
	source := sc.root
	if !wasDisabled {
		// Disabling renames through the mod service, which takes its own disk
		// slot and schedules compression of the original's files.
		if source, err = s.mod.Disable(ctx, sc.root); err != nil {
			return Result{}, undo(err)
		}
		disabled = source
		sc.fields["disabledSource"] = source
		if _, err := requireFolder(sc.modsRoot, source, sourceID); err != nil {
			return Result{}, undo(err)
		}
	}
	if err := s.reach(sc, stageManifest); err != nil {
		return Result{}, undo(err)
	}
	m.ModPath, m.Source = target, source
	targetPath, err := requireFolder(sc.modsRoot, target, generatedID)
	if err != nil {
		return Result{}, undo(err)
	}
	if err := writeManifest(targetPath, m, false); err != nil {
		return Result{}, undo(err)
	}
	if s.scheduleCompression != nil {
		s.scheduleCompression(targetPath)
	}

	progress(StageComplete, 1, 1)
	return Result{ModPath: target, ModName: filepath.Base(target), SourcePath: source, Analysis: analysis}, nil
}

// undoConvert deletes what a failed conversion wrote and enables the
// original again when the conversion disabled it. An output the mod service
// enabled is disabled through it first, which removes the ShaderFixes it
// installed.
func (s *Service) undoConvert(
	ctx context.Context, sc *scope, cause error, staging, target, generatedID, disabled, sourceID string,
) error {
	ctx = context.WithoutCancel(ctx)
	state := map[string]any{"outputRemoved": true, "sourceEnabled": disabled == ""}
	var undoErrs []error
	if target != "" {
		retired, release, err := s.retireRollback(ctx, sc.modsRoot, target, generatedID)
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
	source := sc.root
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
			sc.modsRoot,
			platform.DirectoryRef{Path: path, ID: generatedID},
			preserve,
		); err != nil {
			if platform.SamePathFold(path, target) {
				err = rollbackPending(path, err)
			}
			undoErrs = append(undoErrs, err)
			state["outputRemoved"] = false
		}
	}
	if disabled != "" {
		if _, err := requireFolder(sc.modsRoot, disabled, sourceID); err != nil {
			undoErrs = append(undoErrs, err)
		} else if restored, err := s.mod.Enable(ctx, disabled); err != nil {
			undoErrs = append(undoErrs, err)
		} else if _, err := requireFolder(sc.modsRoot, restored, sourceID); err != nil {
			undoErrs = append(undoErrs, err)
		} else {
			state["sourceEnabled"] = true
		}
	}
	if len(undoErrs) == 0 && infra.IsCancellationError(cause) {
		return cause
	}
	state["stage"] = sc.stage
	errs := append([]error{cause}, undoErrs...)
	for i, undoErr := range undoErrs {
		var contract infra.ContractError
		if errors.As(undoErr, &contract) && strings.HasPrefix(string(contract), ErrorRollbackPending+":") {
			errs[0], errs[i+1] = errs[i+1], errs[0]
			break
		}
	}
	return infra.AnnotateError(errors.Join(errs...), infra.Diagnostic{Fields: state})
}

func rollbackPending(path string, err error) error {
	return errors.Join(infra.ContractError(ErrorRollbackPending+":"+path), err)
}

func (s *Service) retireRollback(ctx context.Context, root, target, id string) (string, func(), error) {
	if _, err := requireFolder(root, target, id); err != nil {
		located, findErr := findSiblingFolder(ctx, root, filepath.Dir(target), id)
		if findErr != nil {
			return "", nil, rollbackPending(target, errors.Join(err, findErr))
		}
		target = located
	}
	release, err := s.holdCompression(ctx, target)
	if err != nil {
		return "", nil, rollbackPending(target, err)
	}
	defer release()
	if _, err := requireFolder(root, target, id); err != nil {
		return "", nil, rollbackPending(target, err)
	}
	retired, err := s.mod.Disable(ctx, target)
	if err != nil {
		return "", nil, rollbackPending(target, err)
	}
	if _, err := requireFolder(root, retired, id); err != nil {
		return retired, nil, rollbackPending(retired, err)
	}
	releaseRetired, err := s.holdCompression(ctx, retired)
	if err != nil {
		return retired, nil, rollbackPending(retired, err)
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

// Restore deletes a mod the converter made and enables its original again,
// unless the original was already disabled before the conversion.
//
// The converted mod is disabled through the mod service before the original
// is enabled, which removes the ShaderFixes it installed; a failure to enable
// the original enables it again, so the restore can be retried.
func (s *Service) Restore(ctx context.Context, modPath string) (Result, error) {
	return run(ctx, s, "restore", modPath, true, func(sc *scope) (Result, error) {
		if s.mod == nil {
			return Result{}, errors.New("mod service is unavailable")
		}
		m, generated, err := readManifest(sc.root)
		if err != nil {
			return Result{}, err
		}
		if !generated {
			return Result{}, infra.ContractError(ErrorNotGenerated + ":" + sc.root)
		}
		if !m.hasIdentity() || !matchesFolder(sc.modsRoot, sc.root, m.GeneratedID) {
			return Result{}, infra.ContractError(ErrorRestoreIdentity + ":" + sc.root)
		}
		sc.fields["source"] = m.Source
		source, ok := locateSource(ctx, sc.modsRoot, m)
		if !ok {
			if err := ctx.Err(); err != nil {
				return Result{}, err
			}
			return Result{}, infra.ContractError(ErrorSourceMissing + ":" + m.Source)
		}
		sc.fields["located"] = source
		enabled := !modname.IsDisabled(filepath.Base(source))

		sc.stage = stageRetire
		wasEnabled := !modname.IsDisabled(filepath.Base(sc.root))
		releaseCopy, err := s.holdCompression(ctx, sc.root)
		if err != nil {
			return Result{}, err
		}
		defer releaseCopy()
		if err := verifyRestorePair(sc.modsRoot, sc.root, source, m); err != nil {
			return Result{}, err
		}
		retired, err := s.mod.Disable(ctx, sc.root)
		if err != nil {
			return Result{}, err
		}
		sc.fields["retired"] = retired
		rollback := func(cause error) (Result, error) {
			var backErr error
			if wasEnabled && matchesFolder(sc.modsRoot, retired, m.GeneratedID) {
				var restored string
				restored, backErr = s.mod.Enable(context.WithoutCancel(ctx), retired)
				if backErr == nil {
					_, backErr = requireFolder(sc.modsRoot, restored, m.GeneratedID)
				}
				sc.fields["copyRestored"] = backErr == nil
			}
			return Result{}, errors.Join(cause, backErr)
		}
		release, err := s.holdCompression(ctx, retired)
		if err != nil {
			return rollback(err)
		}
		defer release()

		if err := verifyRestorePair(sc.modsRoot, retired, source, m); err != nil {
			return rollback(err)
		}
		restored := source
		if m.ReenableSource && !enabled {
			sc.stage = stageEnable
			if restored, err = s.mod.Enable(ctx, source); err != nil {
				return rollback(err)
			}
			enabled = true
			sc.fields["restoredSource"] = restored
		}

		result := Result{
			ModPath: restored, ModName: filepath.Base(restored), SourcePath: restored, SourceEnabled: enabled,
		}
		sc.stage = stageDelete
		target := platform.DirectoryRef{Path: retired, ID: m.GeneratedID}
		preserve := platform.DirectoryRef{Path: restored, ID: m.SourceID}
		if err := removeOwnedFolder(context.WithoutCancel(ctx), sc.modsRoot, target, preserve); err != nil {
			switch {
			case errors.Is(err, platform.ErrDirectoryOverlap):
				return result, infra.ContractError(ErrorRestoreOverlap + ":" + restored)
			case errors.Is(err, platform.ErrDirectoryIdentity), errors.Is(err, os.ErrNotExist):
				if !matchesFolder(sc.modsRoot, restored, m.SourceID) {
					return Result{}, infra.WithCause(infra.ContractError(ErrorSourceMissing+":"+restored), err)
				}
				return result, infra.WithCause(infra.ContractError(ErrorRestoreIdentity+":"+retired), err)
			default:
				result.CleanupPendingPath = retired
				return result, err
			}
		}
		return result, nil
	})
}

func samePhysicalPath(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	return platform.SamePathFold(physicalPath(left), physicalPath(right))
}

func physicalPath(path string) string {
	if final, err := platform.FinalPath(path); err == nil {
		return final
	}
	return path
}

func nonNil[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}
