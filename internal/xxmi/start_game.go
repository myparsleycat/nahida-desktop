package xxmi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/reshade"
)

// LaunchAttempt tracks completed pre-launch actions across user retries of one launch request.
type LaunchAttempt struct {
	importer, gameFolder, importerFolder string
	hook                                 CommandHook
	deletesDone                          bool
}

type LaunchOptions struct {
	Attempt              *LaunchAttempt                                            `json:"-"`
	ConfirmPackageRepair func(ctx context.Context, importer, version string) error `json:"-"`
	AskDependencies      dependencyQuestion                                        `json:"-"`
	// OnWait receives a cancel function scoped to one process or window wait, then nil when it ends.
	OnWait             func(context.CancelFunc) `json:"-"`
	Resumed            bool                     `json:"-"`
	KeepLogging        bool                     `json:"keepLogging"`
	IgnoreSmoothMotion bool                     `json:"ignoreSmoothMotion"`
	KeepShaderCacheOff bool                     `json:"keepShaderCacheOff"`
}

func (x *XXMI) StartGame(ctx context.Context, importer string) error {
	return x.startGame(ctx, importer, LaunchOptions{})
}

// StartGameUnattended keeps logging and shader cache settings and stops if a package repair needs approval.
func (x *XXMI) StartGameUnattended(ctx context.Context, importer string) error {
	return x.startGame(ctx, importer, LaunchOptions{KeepLogging: true, KeepShaderCacheOff: true})
}

func (x *XXMI) StartGameWithOptions(ctx context.Context, importer string, options LaunchOptions) error {
	return x.startGame(ctx, importer, options)
}

func (x *XXMI) startGame(ctx context.Context, importer string, options LaunchOptions) error {
	importer = strings.ToUpper(strings.TrimSpace(importer))
	if !x.acquireImporter(importer) {
		return errors.New("XXMI_BUSY")
	}
	defer x.releaseImporter(importer)
	x.setLaunching(importer, true)
	defer x.setLaunching(importer, false)
	watch := infra.NewStallWatch(x.log, "XXMI.StartGame", "launch-game", map[string]any{"importer": importer})
	defer watch.Stop()

	watch.Stage("launcher-mode")
	external, err := x.usesExternalLauncher(ctx)
	if err != nil {
		return err
	}
	watch.Stage("read-launch-guards")
	guards, err := x.launchGuards(ctx)
	if err != nil {
		return err
	}
	if !options.KeepLogging && guards.logging {
		watch.Stage("check-logging")
		if err := x.rejectLogging(ctx, importer, external); err != nil {
			return err
		}
	}
	if external {
		if options.IgnoreSmoothMotion {
			guards.smoothMotion = false
		}
		watch.ExternalStage("external-launch")
		return x.startExternalGame(ctx, importer, guards, options.OnWait)
	}
	watch.Stage("read-config")
	cfg, err := x.GetImporterConfig(ctx, importer)
	if err != nil {
		return err
	}
	if !options.KeepShaderCacheOff && guards.shaderCache {
		watch.Stage("check-shader-cache")
		if err := x.rejectShaderCache(ctx, importer, cfg); err != nil {
			return err
		}
	}
	return x.launchBuiltinGameLocked(ctx, importer, cfg, options, watch)
}

// The legacy loader injects on its own schedule, so other modules cannot be ordered ahead of it.
func (cfg ImporterConfig) SupportsPreload() bool {
	return cfg.Mode != RuntimeLegacy || cfg.InjectionMethod == "Native"
}

func (cfg ImporterConfig) usesReShade() bool {
	return cfg.ReShade.Enabled && cfg.SupportsPreload()
}

// LaunchPresetEffects returns the effect packages the importer's ReShade preset needs and lacks. It
// is empty for a launch that does not inject ReShade.
func (x *XXMI) LaunchPresetEffects(ctx context.Context, importer string) (reshade.PresetEffects, error) {
	importer = strings.ToUpper(strings.TrimSpace(importer))
	none := reshade.PresetEffects{Packages: []reshade.EffectPackage{}, Unknown: []string{}}
	external, err := x.usesExternalLauncher(ctx)
	if err != nil || external {
		return none, err
	}
	cfg, err := x.GetImporterConfig(ctx, importer)
	if err != nil || !cfg.usesReShade() {
		return none, err
	}

	effects, err := x.reshade.LaunchPresetEffects(ctx, importer)
	if err != nil {
		return none, infra.ReportError(x.log, err, "XXMI.LaunchPresetEffects", infra.Diagnostic{
			Operation: "launch-preset-effects", Fields: map[string]any{"importer": importer},
		})
	}
	return effects, nil
}

func configuredGameExecutable(folder string, configured []string) string {
	folder = strings.TrimSpace(folder)
	var first string
	for _, name := range configured {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		candidate := filepath.Clean(name)
		if !filepath.IsAbs(candidate) {
			if !filepath.IsAbs(folder) {
				continue
			}
			candidate = filepath.Join(folder, candidate)
		}
		if first == "" {
			first = candidate
		}
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return candidate
		}
	}
	return first
}
