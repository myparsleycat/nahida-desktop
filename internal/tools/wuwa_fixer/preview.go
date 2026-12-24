package wuwafixer

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/semver"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/platform"
)

type Preview struct {
	Signature string
	INIs      int
	Assets    int
}

type previewReport struct {
	Target    string `json:"target_dir"`
	DryRun    bool   `json:"dry_run"`
	Cancelled *bool  `json:"cancelled"`
	Summary   struct {
		Failures *int `json:"failure_count"`
	} `json:"summary"`
	Packages []struct {
		Root   string   `json:"root_dir"`
		Status string   `json:"status"`
		Fixers []string `json:"applied_fixers"`
		INIs   []string `json:"modified_inis"`
		Failed []string `json:"failed_inis"`
		Assets []struct {
			Path string `json:"path"`
			Kind string `json:"kind"`
		} `json:"asset_changes"`
	} `json:"packages"`
}

func readPreview(reader io.Reader, target string) (Preview, error) {
	decoder := json.NewDecoder(reader)
	var report *previewReport
	for {
		var event struct {
			Event   string         `json:"event"`
			Success *bool          `json:"success"`
			Report  *previewReport `json:"report"`
		}
		err := decoder.Decode(&event)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Preview{}, err
		}
		if event.Event == "" || report != nil {
			return Preview{}, errors.New("unexpected Wuwa preview event")
		}
		if event.Event == "finish" && event.Success != nil && !*event.Success {
			return Preview{}, errors.New("unsuccessful Wuwa preview")
		}
		if event.Event == "fix_report" {
			if event.Report == nil {
				return Preview{}, errors.New("missing Wuwa preview report")
			}
			report = event.Report
		}
	}
	if report == nil || !report.DryRun || report.Cancelled == nil || *report.Cancelled ||
		report.Summary.Failures == nil || *report.Summary.Failures != 0 || report.Packages == nil ||
		!platform.SamePathFold(report.Target, target) {
		return Preview{}, errors.New("incomplete Wuwa preview")
	}

	// Worker completion order and timestamps can differ between identical previews.
	var changes []string
	inis, assets := map[string]struct{}{}, map[string]struct{}{}
	for _, pkg := range report.Packages {
		if len(pkg.Failed) != 0 || !platform.SameOrChildPath(target, pkg.Root) {
			return Preview{}, errors.New("invalid Wuwa package or failed INI")
		}
		if pkg.Status == "preview_clean" {
			if len(pkg.INIs) != 0 || len(pkg.Assets) != 0 {
				return Preview{}, errors.New("unexpected changes in clean Wuwa package")
			}
			continue
		}
		if pkg.Status != "preview_modified" || (len(pkg.INIs) == 0 && len(pkg.Assets) == 0) {
			return Preview{}, errors.New("invalid Wuwa preview package")
		}
		root, err := filepath.Rel(target, pkg.Root)
		if err != nil {
			return Preview{}, err
		}
		prefix := strings.ToLower(root) + "\x00"
		for _, fixer := range pkg.Fixers {
			changes = append(changes, prefix+"fixer:"+fixer)
		}
		for _, ini := range pkg.INIs {
			rel, err := previewPath(target, ini)
			if err != nil {
				return Preview{}, err
			}
			changes = append(changes, prefix+"ini:"+rel)
			inis[rel] = struct{}{}
		}
		for _, asset := range pkg.Assets {
			if asset.Kind != "modified" && asset.Kind != "created" {
				return Preview{}, errors.New("unknown Wuwa asset change")
			}
			rel, err := previewPath(target, asset.Path)
			if err != nil {
				return Preview{}, err
			}
			changes = append(changes, prefix+asset.Kind+":"+rel)
			assets[rel] = struct{}{}
		}
	}
	result := Preview{INIs: len(inis), Assets: len(assets)}
	if len(changes) > 0 {
		slices.Sort(changes)
		result.Signature = fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(slices.Compact(changes), "\n"))))
	}
	return result, nil
}

func previewPath(target, path string) (string, error) {
	rel, err := filepath.Rel(target, path)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return "", fmt.Errorf("reported Wuwa change outside mod: %q", path)
	}
	return strings.ToLower(rel), nil
}

type PreviewTool struct {
	binary     string
	config     string
	binaryInfo os.FileInfo
	configInfo os.FileInfo
	Version    string
}

func (t *Service) PreparePreview(ctx context.Context, refresh bool) (PreviewTool, error) {
	t.files.RLock()
	installed, err := t.wuwaGetInstalledBinaryInfo(ctx)
	t.files.RUnlock()
	if err != nil {
		return PreviewTool{}, err
	}
	if !installed.Exists {
		return PreviewTool{}, nil
	}
	if installed.Version == nil || compareToolVersions(*installed.Version, "4.0.0") < 0 {
		return PreviewTool{}, errors.New("automatic preview requires Wuwa Mod Fixer v4.0.0 or later")
	}
	if refresh {
		if _, err := t.wuwaEnsureLatestConfig(ctx); err != nil && ctx.Err() == nil {
			t.reportWuwaRecovery(err, "preview-config")
		}
	}
	t.files.RLock()
	defer t.files.RUnlock()
	return t.previewTool(ctx)
}

func (t *Service) previewTool(ctx context.Context) (PreviewTool, error) {
	installed, err := t.wuwaGetInstalledBinaryInfo(ctx)
	if err != nil {
		return PreviewTool{}, err
	}
	if !installed.Exists || installed.Version == nil || installed.BinaryPath == nil {
		return PreviewTool{}, os.ErrNotExist
	}
	binary := *installed.BinaryPath
	version := extractWuwaVersion(filepath.Base(binary))
	dir, err := t.wuwaToolDir()
	if err != nil {
		return PreviewTool{}, err
	}
	if version == nil || !platform.SamePathFold(filepath.Dir(binary), dir) ||
		*version != "v"+strings.TrimPrefix(*installed.Version, "v") ||
		!semver.IsValid(*version) ||
		semver.Compare(*version, "v4.0.0") < 0 {
		return PreviewTool{}, errors.New("incompatible Wuwa preview binary")
	}
	path, err := t.wuwaConfigPath()
	if err != nil {
		return PreviewTool{}, err
	}
	binaryInfo, err := os.Lstat(binary)
	if err != nil {
		return PreviewTool{}, err
	}
	configInfo, err := os.Lstat(path)
	if err != nil {
		return PreviewTool{}, err
	}
	if !binaryInfo.Mode().IsRegular() || !configInfo.Mode().IsRegular() || configInfo.Size() > wuwaMaxConfigSize {
		return PreviewTool{}, errors.New("invalid Wuwa preview files")
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return PreviewTool{}, err
	}
	if err := validatePreviewConfig(body, *version); err != nil {
		return PreviewTool{}, err
	}
	return PreviewTool{
		binary:     binary,
		config:     path,
		binaryInfo: binaryInfo,
		configInfo: configInfo,
		Version:    fmt.Sprintf("%s:%x", *version, sha256.Sum256(body)),
	}, nil
}

func validatePreviewConfig(body []byte, version string) error {
	var config struct {
		Version struct {
			Minimum string `json:"min_required_version"`
			Current string `json:"current_version"`
		} `json:"version"`
		Characters map[string]json.RawMessage `json:"characters"`
		Settings   map[string]json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal(body, &config); err != nil {
		return err
	}
	minimum := "v" + strings.TrimPrefix(config.Version.Minimum, "v")
	if !semver.IsValid(minimum) || semver.Compare(version, minimum) < 0 || config.Version.Current == "" ||
		len(config.Characters) == 0 ||
		config.Settings == nil {
		return errors.New("invalid or incompatible Wuwa preview rules")
	}
	return nil
}

func (t *Service) Preview(ctx context.Context, tool PreviewTool, target string) (Preview, error) {
	run, err := t.runner.BeginPreview(ctx)
	if err != nil {
		return Preview{}, err
	}
	defer t.runner.Finish(run)
	release, err := diskio.AcquireDir(run.Context(), target)
	if err != nil {
		return Preview{}, err
	}
	defer release()
	t.files.RLock()
	defer t.files.RUnlock()
	for _, file := range []struct {
		path string
		info os.FileInfo
	}{{tool.binary, tool.binaryInfo}, {tool.config, tool.configInfo}} {
		info, err := os.Lstat(file.path)
		if err != nil {
			return Preview{}, err
		}
		if !os.SameFile(info, file.info) || info.Size() != file.info.Size() ||
			!info.ModTime().Equal(file.info.ModTime()) {
			return Preview{}, errors.New("inputs changed during Wuwa preview")
		}
	}
	args, err := buildWuwaCLIArgs(target, tool.config, WuwaFixerOptions{})
	if err != nil {
		return Preview{}, err
	}
	var result Preview
	err = run.ReadOutput(tool.binary, append(args, "--dry-run", "--format", "json"), func(reader io.Reader) error {
		var readErr error
		result, readErr = readPreview(reader, target)
		return readErr
	})
	if err != nil {
		return Preview{}, err
	}
	return result, nil
}
