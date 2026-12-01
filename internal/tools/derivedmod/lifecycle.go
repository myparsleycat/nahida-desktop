package derivedmod

import (
	"context"
	"errors"
	"sync"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modruntime"
	"nahida.live/desktop/internal/platform"
)

const stageResolve = "resolve"

type Kind struct {
	// MetadataKey is the nhd.json key that holds the record of a mod the
	// converter made.
	MetadataKey     string
	Suffix          string
	StagingPrefix   string
	ErrorPrefix     string
	DiagnosticWhere string
	OperationPrefix string
}

func (k Kind) Code(name string) string {
	return k.ErrorPrefix + "_" + name
}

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
	Mod ModToggler
	FS  *platform.FS
}

type Lifecycle struct {
	kind                Kind
	log                 *infra.Log
	games               modruntime.GamePaths
	mod                 ModToggler
	hold                CompressionHolder
	scheduleCompression func(string)
	fs                  *platform.FS
	mu                  sync.Mutex
	checkpoint          func(stage string) error
}

func New(kind Kind, opts Options) *Lifecycle {
	s := &Lifecycle{kind: kind, log: opts.Log, games: opts.GamePaths, mod: opts.Mod, fs: opts.FS}
	s.hold, _ = opts.Mod.(CompressionHolder)
	if scheduler, ok := opts.Mod.(interface{ ScheduleCompression(string) }); ok {
		s.scheduleCompression = scheduler.ScheduleCompression
	}
	if s.fs == nil {
		s.fs = platform.NewFS()
	}
	return s
}

func (s *Lifecycle) SetGamePaths(games modruntime.GamePaths) {
	s.games = games
}

func (s *Lifecycle) SetCheckpoint(checkpoint func(stage string) error) {
	s.checkpoint = checkpoint
}

func (s *Lifecycle) RequireMod() error {
	if s.mod == nil {
		return errors.New("mod service is unavailable")
	}
	return nil
}

type Scope struct {
	// ModPath is the path the caller named, which progress events carry.
	ModPath  string
	Root     string
	ModsRoot string
	Importer string
	Stage    string
	Fields   map[string]any
}

func Run[T any](
	ctx context.Context,
	s *Lifecycle,
	operation, modPath string,
	exclusive bool,
	supported func(string) bool,
	unbound error,
	action func(*Scope) (T, error),
) (T, error) {
	var zero T
	sc := &Scope{ModPath: modPath, Stage: stageResolve, Fields: map[string]any{"modPath": modPath}}
	report := func(err error) error {
		if err == nil || infra.IsCancellationError(err) {
			return err
		}
		// A bare contract error is an expected answer; one carrying causes or
		// rollback state is still a failure worth logging.
		if _, ok := err.(infra.ContractError); ok { //nolint:errorlint // only an unwrapped contract error goes unlogged
			return err
		}
		return infra.ReportError(s.log, err, s.kind.DiagnosticWhere, infra.Diagnostic{
			Operation: s.kind.OperationPrefix + operation,
			Stage:     sc.Stage,
			Fields:    sc.Fields,
		})
	}

	if s.games == nil {
		return zero, report(unbound)
	}
	location, err := modruntime.ResolveMod(ctx, s.games, modPath)
	if err != nil {
		return zero, report(err)
	}
	if location.Importer == "" {
		return zero, infra.ContractError(s.kind.Code("UNBOUND") + ":" + location.Root)
	}
	if !supported(location.Importer) {
		return zero, infra.ContractError(s.kind.Code("UNSUPPORTED_GAME") + ":" + location.Root)
	}
	sc.Root, sc.Importer = location.Root, location.Importer
	sc.Fields["resolvedInput"] = sc.Root
	sc.ModsRoot, err = platform.FinalPath(location.ModsRoot)
	if err != nil {
		return zero, report(err)
	}
	sc.Fields["importer"] = location.Importer

	if exclusive {
		s.mu.Lock()
		defer s.mu.Unlock()
	}
	result, err := action(sc)
	return result, report(err)
}

func (s *Lifecycle) reach(sc *Scope, stage string) error {
	sc.Stage = stage
	if s.checkpoint != nil {
		return s.checkpoint(stage)
	}
	return nil
}
