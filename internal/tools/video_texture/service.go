package videotexture

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/mod/semver"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod/appliedtool"
	"nahida.live/desktop/internal/modruntime"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/derivedmod"
	"nahida.live/desktop/internal/tools/frameswap"
)

var kind = derivedmod.Kind{
	ManifestFile:    appliedtool.VideoTextureManifestFile,
	ManifestKind:    appliedtool.VideoTextureManifestKind,
	Suffix:          " (Video)",
	StagingPrefix:   "DISABLED .nhd-vt-",
	ErrorPrefix:     "VIDEO_TEXTURE",
	DiagnosticWhere: "VideoTexture",
	OperationPrefix: "video-texture-",
}

type Options struct {
	Log             *infra.Log
	GamePaths       modruntime.GamePaths
	Mod             derivedmod.ModToggler
	FS              *platform.FS
	EventEmit       func(string, ...any)
	Download        *infra.Download
	Archive         *infra.Archive
	Support         func(context.Context, string) string
	EncoderOverride string
}

type Service struct {
	lifecycle       *derivedmod.Lifecycle
	log             *infra.Log
	fs              *platform.FS
	emit            func(string, ...any)
	download        *infra.Download
	archive         *infra.Archive
	support         func(context.Context, string) string
	encoderOverride string
	appData         *appdata.Store
	encoderMu       sync.Mutex
	cacheMu         sync.Mutex
	cached          *cachedPlan
}

type cachedPlan struct {
	root, digest string
	plan         *plan
}

func NewWithOptions(opts Options) *Service {
	if opts.FS == nil {
		opts.FS = platform.NewFS()
	}
	return &Service{
		lifecycle: derivedmod.New(kind, derivedmod.Options{
			Log: opts.Log, GamePaths: opts.GamePaths, Mod: opts.Mod, FS: opts.FS,
		}),
		log: opts.Log, fs: opts.FS, emit: opts.EventEmit, download: opts.Download, archive: opts.Archive,
		support: opts.Support, encoderOverride: opts.EncoderOverride,
	}
}

func (s *Service) UseClient(client *db.Client) {
	if client != nil {
		s.lifecycle.SetGamePaths(client.GamePaths)
	}
}

func (s *Service) UseAppData(data *appdata.Store) {
	s.appData = data
}

func run[T any](
	ctx context.Context,
	s *Service,
	operation, modPath string,
	exclusive bool,
	action func(*derivedmod.Scope) (T, error),
) (T, error) {
	return derivedmod.Run(
		ctx, s.lifecycle, operation, modPath, exclusive, func(importer string) bool { return importer != "" },
		infra.ContractError(kind.Code("UNBOUND")+":"+modPath), action,
	)
}

func (s *Service) progress(sc *derivedmod.Scope) reportFunc {
	if s.emit == nil {
		return nil
	}
	return func(progress Progress) {
		progress.ModPath = sc.ModPath
		s.emit(ProgressEvent, progress)
	}
}

func (s *Service) Analyze(ctx context.Context, modPath string) (Analysis, error) {
	return run(ctx, s, "analyze", modPath, false, func(sc *derivedmod.Scope) (Analysis, error) {
		analysis, p, err := s.analyze(ctx, sc, "")
		if err == nil && analysis.CanApply {
			s.cacheMu.Lock()
			s.cached = &cachedPlan{root: sc.Root, digest: analysis.Digest, plan: p}
			s.cacheMu.Unlock()
		}
		return analysis, err
	})
}

func (s *Service) analyze(ctx context.Context, sc *derivedmod.Scope, digest string) (Analysis, *plan, error) {
	sc.Stage = "analyze"
	m, generated, err := readManifest(sc.Root)
	if err != nil {
		return Analysis{}, nil, err
	}
	scan, err := derivedmod.ScanTree(ctx, sc.Root)
	if err != nil {
		return Analysis{}, nil, err
	}
	status, err := s.EncoderStatus(ctx)
	if err != nil {
		if infra.IsCancellationError(err) {
			return Analysis{}, nil, err
		}
		_ = infra.ReportError(s.log, err, kind.DiagnosticWhere, infra.Diagnostic{
			Operation: kind.OperationPrefix + "encoder-status", Stage: sc.Stage, Fields: sc.Fields,
		})
		status = EncoderStatus{PinnedVersion: pinnedEncoder.version, DownloadBytes: pinnedEncoder.size}
	}
	analysis := Analysis{
		ModPath: sc.Root, Importer: sc.Importer, Videos: []VideoSummary{}, Kept: []Kept{},
		DLL: "unknown", Encoder: status,
	}
	if s.support != nil {
		analysis.DLL = s.support(ctx, sc.Importer)
	}
	if err := ctx.Err(); err != nil {
		return Analysis{}, nil, err
	}
	if generated {
		analysis.Generated = inspectGenerated(ctx, sc, m)
		analysis.Videos = append(analysis.Videos, m.Videos...)
		analysis.Kept = append(analysis.Kept, m.Kept...)
		analysis.SourceBytes = m.SourceBytes
		analysis.RemovedBytes = m.RemovedBytes
		analysis.CounterClocks = slices.ContainsFunc(analysis.Videos, func(v VideoSummary) bool {
			return v.Clock == clockCounter
		})
		return analysis, nil, ctx.Err()
	}
	if scan.Compressed {
		return Analysis{}, nil, infra.ContractError(kind.Code("SOURCE_COMPRESSED") + ":" + sc.Root)
	}
	p := s.takePlan(sc.Root, digest, scan.Files)
	if p == nil {
		mod, err := loadMod(ctx, sc.Root)
		if err != nil {
			return Analysis{}, nil, err
		}
		if slices.ContainsFunc(mod.Files, hasMarker) {
			analysis.Generated = &Generated{}
			return analysis, nil, nil
		}
		p, err = analyzeMod(ctx, mod, s.fs, s.progress(sc))
		if err != nil {
			return Analysis{}, nil, err
		}
		if err := s.lifecycle.CheckSourceSnapshot(ctx, sc.Root, scan.Files); err != nil {
			return Analysis{}, nil, err
		}
		p.files = scan.Files
		if digest == "" && len(p.videos) == 0 && len(p.kept) == 0 {
			return Analysis{}, nil, infra.ContractError(kind.Code("NO_ANIMATION") + ":" + sc.Root)
		}
	}
	analysis.Videos, analysis.Kept = p.summaries(), slices.Clone(p.kept)
	analysis.SourceBytes, analysis.RemovedBytes = scan.Bytes, p.removedBytes
	analysis.CounterClocks, analysis.Digest = p.counterClocks, p.digest(scan.Files)
	analysis.CanApply = len(p.videos) > 0 && analysis.DLL != "unsupported"
	return analysis, p, nil
}

func hasMarker(file *frameswap.File) bool {
	return slices.ContainsFunc(file.Text.Lines, func(line string) bool {
		return strings.HasPrefix(strings.TrimSpace(line), marker)
	})
}

func inspectGenerated(ctx context.Context, sc *derivedmod.Scope, m manifest) *Generated {
	version := "v" + m.Converter
	g := &Generated{
		Source:     m.Source,
		Outdated:   !semver.IsValid(version) || semver.Compare(version, "v"+ConverterVersion) < 0,
		Timing:     m.Timing,
		AssumedFPS: m.AssumedFPS,
	}
	if m.HasIdentity(manifestVersion) && derivedmod.MatchesFolder(sc.ModsRoot, sc.Root, m.GeneratedID) {
		if located, ok := derivedmod.LocateSource(ctx, sc.ModsRoot, m.Header); ok {
			g.Source = located
			err := kind.VerifyRestorePair(sc.ModsRoot, sc.Root, located, m.Header)
			g.Restorable = err == nil
			g.Overlap = kind.IsRestoreOverlap(err)
		}
	}
	return g
}

func (s *Service) takePlan(root, digest, files string) *plan {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	c := s.cached
	if c == nil || digest == "" {
		return nil
	}
	s.cached = nil
	if c.digest != digest || c.plan.files != files || !sameModPath(c.root, root) {
		return nil
	}
	return c.plan
}

func (s *Service) Forget(modPath string) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.cached != nil && sameModPath(s.cached.root, modPath) {
		s.cached = nil
	}
}

func sameModPath(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	if final, err := platform.FinalPath(left); err == nil {
		left = final
	}
	if final, err := platform.FinalPath(right); err == nil {
		right = final
	}
	return platform.SamePathFold(left, right)
}

func normalizeInput(input ApplyInput) (ApplyInput, error) {
	if input.Timing == "" {
		input.Timing = timingOriginal
	}
	if input.Timing != timingOriginal && input.Timing != timingTime {
		return input, fmt.Errorf("invalid video timing %q", input.Timing)
	}
	if input.AssumedFPS == 0 {
		input.AssumedFPS = 60
	}
	if math.IsNaN(input.AssumedFPS) || input.AssumedFPS < 1 || input.AssumedFPS > 1000 {
		return input, fmt.Errorf("assumed FPS must be between 1 and 1000")
	}
	return input, nil
}

func (s *Service) Apply(ctx context.Context, input ApplyInput) (Result, error) {
	return run(ctx, s, "apply", input.ModPath, true, func(sc *derivedmod.Scope) (Result, error) {
		if err := s.lifecycle.RequireMod(); err != nil {
			return Result{}, err
		}
		input, err := normalizeInput(input)
		if err != nil {
			return Result{}, err
		}
		analysis, p, err := s.analyze(ctx, sc, input.Digest)
		if err != nil {
			return Result{}, err
		}
		switch {
		case analysis.Generated != nil:
			return Result{}, infra.ContractError(kind.Code("GENERATED_MOD") + ":" + sc.Root)
		case analysis.Digest != input.Digest:
			return Result{}, infra.ContractError(kind.Code("SOURCE_CHANGED") + ":" + sc.Root)
		case analysis.DLL == "unsupported":
			return Result{}, infra.ContractError(ErrorDLLUnsupported + ":" + sc.Importer)
		case !analysis.CanApply:
			return Result{}, infra.ContractError(kind.Code("NO_ANIMATION") + ":" + sc.Root)
		}
		bin, ok := s.encoder()
		if !ok {
			return Result{}, infra.ContractError(ErrorEncoderMissing + ":" + pinnedEncoder.version)
		}
		return s.convert(ctx, sc, p, analysis, input, bin)
	})
}

func (s *Service) convert(
	ctx context.Context, sc *derivedmod.Scope, p *plan, analysis Analysis, input ApplyInput, bin encoderBin,
) (Result, error) {
	report := s.progress(sc)
	m := manifest{
		Videos:       analysis.Videos,
		Kept:         analysis.Kept,
		SourceBytes:  analysis.SourceBytes,
		RemovedBytes: analysis.RemovedBytes,
		Timing:       input.Timing,
		AssumedFPS:   input.AssumedFPS,
	}
	result, err := s.lifecycle.Convert(ctx, sc, derivedmod.Conversion{
		Files: p.files, Version: manifestVersion, Converter: ConverterVersion,
		Write: func(ctx context.Context, target string) error {
			return generate(ctx, p, target, input, bin, report)
		},
		Check: func(ctx context.Context, target string) error {
			return selfCheck(ctx, p, target, bin, report)
		},
		WriteManifest: func(path string, header derivedmod.Header, create bool) error {
			m.Header = header
			return writeManifest(path, m, create)
		},
		Progress: func(stage string, done, total int) { report.send(stage, done, total, 0, len(p.videos)) },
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

func (s *Service) Restore(ctx context.Context, modPath string) (Result, error) {
	return run(ctx, s, "restore", modPath, true, func(sc *derivedmod.Scope) (Result, error) {
		result, err := s.lifecycle.Restore(ctx, sc, manifestVersion, readManifestHeader)
		return Result{
			ModPath: result.SourcePath, ModName: result.ModName, SourcePath: result.SourcePath,
			SourceEnabled: result.SourceEnabled, CleanupPendingPath: result.CleanupPendingPath,
		}, err
	})
}
