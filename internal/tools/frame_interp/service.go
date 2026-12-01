package frameinterp

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/mod/semver"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod/appliedtool"
	"nahida.live/desktop/internal/modruntime"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/derivedmod"
)

// shaderFixesMarker is the mod service's record of the ShaderFixes it
// installed for one folder. A copy that kept the source's record would
// lose them when the source is disabled.
const shaderFixesMarker = ".nahida-shader-fixes.json"

var frameInterpKind = derivedmod.Kind{
	ManifestFile:    appliedtool.FrameInterpManifestFile,
	ManifestKind:    appliedtool.FrameInterpManifestKind,
	Suffix:          generatedSuffix,
	StagingPrefix:   "DISABLED .nhd-fi-",
	ErrorPrefix:     "FRAME_INTERP",
	DiagnosticWhere: "FrameInterp",
	OperationPrefix: "frame-interp-",
}

var importers = []string{"GIMI", "SRMI", "ZZMI", "EFMI"}

type ModToggler = derivedmod.ModToggler

type CompressionHolder = derivedmod.CompressionHolder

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
	lifecycle *derivedmod.Lifecycle
	emit      func(string, ...any)
	// cached is the last plan Analyze made, which Apply takes instead of
	// analyzing again while the folder's files are unchanged.
	cacheMu sync.Mutex
	cached  *cachedPlan
}

type cachedPlan struct {
	root, digest string
	plan         *plan
}

func NewWithOptions(opts Options) *Service {
	return &Service{
		lifecycle: derivedmod.New(frameInterpKind, derivedmod.Options{
			Log: opts.Log, GamePaths: opts.GamePaths, Mod: opts.Mod, FS: opts.FS,
		}),
		emit: opts.EventEmit,
	}
}

func (s *Service) UseClient(client *db.Client) {
	if client != nil {
		if s.lifecycle == nil {
			s.lifecycle = derivedmod.New(frameInterpKind, derivedmod.Options{})
		}
		s.lifecycle.SetGamePaths(client.GamePaths)
	}
}

// Importers returns the games whose mods the converter reads.
func Importers() []string { return slices.Clone(importers) }

func supportedImporter(importer string) bool {
	return slices.ContainsFunc(importers, func(name string) bool { return strings.EqualFold(name, importer) })
}

func run[T any](
	ctx context.Context,
	s *Service,
	operation, modPath string,
	exclusive bool,
	action func(*derivedmod.Scope) (T, error),
) (T, error) {
	lifecycle := s.lifecycle
	if lifecycle == nil {
		lifecycle = derivedmod.New(frameInterpKind, derivedmod.Options{})
	}
	return derivedmod.Run(
		ctx, lifecycle, operation, modPath, exclusive, supportedImporter,
		errors.New("frame interpolation is not bound to a database"), action,
	)
}

func (s *Service) progress(sc *derivedmod.Scope) reportFunc {
	return func(track, tracks int, stage string, done, total int) {
		if s.emit != nil {
			s.emit(ProgressEvent, Progress{
				ModPath: sc.ModPath, Stage: stage, Done: done, Total: total, Track: track, Tracks: tracks,
			})
		}
	}
}

// Analyze reports what converting the mod at modPath would do, or, for a
// folder the converter made, what it holds and where its original is. The
// plan of a mod that can be converted is kept for Apply until Forget or the
// next analysis.
func (s *Service) Analyze(ctx context.Context, modPath string) (Analysis, error) {
	return run(ctx, s, "analyze", modPath, false, func(sc *derivedmod.Scope) (Analysis, error) {
		analysis, p, err := s.analyze(ctx, sc, "")
		if err == nil && analysis.CanApply {
			s.keepPlan(sc.Root, analysis.Digest, p)
		}
		return analysis, err
	})
}

// analyze takes the plan kept by Analyze when it reported digest and the
// folder is unchanged, and otherwise analyzes the folder again.
func (s *Service) analyze(ctx context.Context, sc *derivedmod.Scope, digest string) (Analysis, *plan, error) {
	sc.Stage = StageAnalyze
	m, generated, err := readManifest(sc.Root)
	if err != nil {
		return Analysis{}, nil, err
	}
	scan, err := derivedmod.ScanTree(ctx, sc.Root)
	if err != nil {
		return Analysis{}, nil, err
	}
	if generated {
		var source string
		found, overlap := false, false
		switch {
		case m.Version == 1:
			source = m.Source
		case m.HasIdentity(manifestVersion) && derivedmod.MatchesFolder(sc.ModsRoot, sc.Root, m.GeneratedID):
			source = m.Source
			if located, ok := derivedmod.LocateSource(ctx, sc.ModsRoot, m.Header); ok {
				source = located
				err := frameInterpKind.VerifyRestorePair(sc.ModsRoot, sc.Root, source, m.Header)
				found = err == nil
				overlap = frameInterpKind.IsRestoreOverlap(err)
			}
			if err := ctx.Err(); err != nil {
				return Analysis{}, nil, err
			}
		}
		return Analysis{
			ModPath:  sc.Root,
			Importer: sc.Importer,
			Generated: &Generated{
				Source:     source,
				Restorable: found,
				Legacy:     m.Version == 1,
				Overlap:    overlap,
				Outdated:   outdated(m.Converter),
			},
			Tracks:      nonNil(m.Tracks),
			Kept:        nonNil(m.Kept),
			OutputBytes: scan.Bytes,
		}, nil, nil
	}

	// Enabling the mod restores compressed files.
	if scan.Compressed {
		return Analysis{}, nil, infra.ContractError(ErrorSourceCompressed + ":" + sc.Root)
	}
	p := s.takePlan(sc.Root, digest, scan.Files)
	if p == nil {
		if p, err = analyzeMod(ctx, sc.Root, sc.Importer, s.progress(sc)); err != nil {
			return Analysis{}, nil, err
		}
		if err := s.lifecycle.CheckSourceSnapshot(ctx, sc.Root, scan.Files); err != nil {
			return Analysis{}, nil, err
		}
		p.files = scan.Files
		// A converted mod whose manifest was lost still holds the converter's
		// lines, and converting it again would stack a second conversion.
		if slices.ContainsFunc(p.mod.files, func(file *iniFile) bool { return hasMarker(file.Text) }) {
			return Analysis{
				ModPath:   sc.Root,
				Importer:  sc.Importer,
				Generated: &Generated{},
				Tracks:    []TrackSummary{},
				Kept:      []Kept{},
			}, nil, nil
		}
		if len(p.tracks) == 0 && len(p.kept) == 0 {
			return Analysis{}, nil, infra.ContractError(ErrorNoAnimation + ":" + sc.Root)
		}
	}
	return Analysis{
		ModPath:     sc.Root,
		Importer:    sc.Importer,
		Tracks:      p.summaries(),
		Kept:        nonNil(p.kept),
		SourceBytes: scan.Bytes,
		OutputBytes: p.outputBytes(scan.Bytes),
		Digest:      p.digest(scan.Files),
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

// Apply converts the mod at input.ModPath into a new mod next to it and
// disables the original.
//
// The output is written and checked under a disabled staging name, so the
// game never loads a partial mod, and the original is disabled only once
// the output is in place. On failure it attempts to remove the output and
// restore the original's state.
func (s *Service) Apply(ctx context.Context, input ApplyInput) (Result, error) {
	return run(ctx, s, "apply", input.ModPath, true, func(sc *derivedmod.Scope) (Result, error) {
		if err := s.lifecycle.RequireMod(); err != nil {
			return Result{}, err
		}
		analysis, p, err := s.analyze(ctx, sc, input.Digest)
		if err != nil {
			return Result{}, err
		}
		switch {
		case analysis.Generated != nil:
			return Result{}, infra.ContractError(frameInterpKind.Code("GENERATED_MOD") + ":" + sc.Root)
		case analysis.Digest != input.Digest:
			return Result{}, infra.ContractError(frameInterpKind.Code("SOURCE_CHANGED") + ":" + sc.Root)
		case !analysis.CanApply:
			return Result{}, infra.ContractError(ErrorNoAnimation + ":" + sc.Root)
		}
		return s.convert(ctx, sc, p, analysis)
	})
}

func (s *Service) convert(ctx context.Context, sc *derivedmod.Scope, p *plan, analysis Analysis) (Result, error) {
	progress := s.progress(sc).track(0, 0)
	m := newManifest(p)
	result, err := s.lifecycle.Convert(ctx, sc, derivedmod.Conversion{
		Files: p.files, Version: manifestVersion, Converter: ConverterVersion,
		Write: func(ctx context.Context, stagingPath string) error {
			return generate(ctx, p, stagingPath, progress)
		},
		Check: func(ctx context.Context, stagingPath string) error {
			return selfCheck(ctx, p, stagingPath, progress)
		},
		WriteManifest: func(path string, header derivedmod.Header, create bool) error {
			m.Header = header
			return writeManifest(path, m, create)
		},
		Progress: progress,
	})
	if err != nil {
		return Result{}, err
	}
	return Result{
		ModPath:    result.ModPath,
		ModName:    filepath.Base(result.ModPath),
		SourcePath: result.SourcePath,
		Analysis:   analysis,
	}, nil
}

// Restore deletes a mod the converter made and enables its original again,
// unless the original was already disabled before the conversion.
func (s *Service) Restore(ctx context.Context, modPath string) (Result, error) {
	return run(ctx, s, "restore", modPath, true, func(sc *derivedmod.Scope) (Result, error) {
		result, err := s.lifecycle.Restore(ctx, sc, manifestVersion, readManifestHeader)
		return Result{
			ModPath: result.SourcePath, ModName: result.ModName, SourcePath: result.SourcePath,
			SourceEnabled: result.SourceEnabled, CleanupPendingPath: result.CleanupPendingPath,
		}, err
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
