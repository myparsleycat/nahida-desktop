package xxmi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/xxmi/optimizer"
)

type OptimizeModsInput struct {
	Importer   string `json:"importer"`
	DryRun     bool   `json:"dryRun"`
	ResetCache bool   `json:"resetCache"`
}

func (x *XXMI) OptimizeMods(ctx context.Context, input OptimizeModsInput) (optimizer.Report, error) {
	diagnostics := &infra.DiagnosticBatch{}
	defer diagnostics.Report(x.log, "XXMI.OptimizeMods", "optimize-mods")
	return x.optimizeMods(ctx, input, func(_ string, err error) { diagnostics.Add(err) })
}

func (x *XXMI) optimizeMods(
	ctx context.Context, input OptimizeModsInput, unreadable func(path string, err error),
) (optimizer.Report, error) {
	cfg, err := x.GetImporterConfig(ctx, input.Importer)
	if err != nil {
		return optimizer.Report{}, err
	}
	if err := validateLocalFolder("importer folder", cfg.ImporterFolder, true); err != nil {
		return optimizer.Report{}, err
	}
	data, err := os.ReadFile(filepath.Join(cfg.ImporterFolder, "d3dx.ini"))
	if errors.Is(err, os.ErrNotExist) {
		return optimizer.Report{}, errors.New("XXMI_IMPORTER_NOT_INSTALLED")
	}
	if err != nil {
		return optimizer.Report{}, err
	}
	patterns := iniOptimizerExclusions(data)

	root, err := x.cacheRoot()
	if err != nil {
		return optimizer.Report{}, err
	}
	prefix, err := x.disabledPrefix(ctx)
	if err != nil {
		return optimizer.Report{}, err
	}
	return optimizer.Optimize(ctx, optimizer.Options{
		Importer: input.Importer, ImporterFolder: cfg.ImporterFolder,
		CachePath: filepath.Join(root, "cache", "ini-optimizer", input.Importer+".json"),
		Exclude:   patterns, Prefix: prefix, DryRun: input.DryRun,
		ResetCache: input.ResetCache || cfg.IniOptimizer.ResetCache,
		Unreadable: unreadable,
	})
}

func iniOptimizerExclusions(data []byte) []string {
	patterns := []string{}
	section := ""
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.TrimSpace(strings.Trim(line, "[]")))
			continue
		}
		if section != "include" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if ok && strings.EqualFold(strings.TrimSpace(key), "exclude_recursive") {
			if pattern := strings.TrimSpace(strings.SplitN(value, ";", 2)[0]); pattern != "" {
				patterns = append(patterns, pattern)
			}
		}
	}
	if len(patterns) == 0 {
		return []string{"DISABLED*"}
	}
	return patterns
}

func (x *XXMI) disabledPrefix(ctx context.Context) (string, error) {
	prefix := "DISABLED "
	x.mu.RLock()
	client := x.client
	x.mu.RUnlock()
	style, err := client.Settings.GetValue(ctx, "mod_disabled_prefix_style")
	if err != nil {
		return "", err
	}
	if style != nil && *style == "underscore" {
		prefix = "DISABLED_"
	}
	return prefix, nil
}
