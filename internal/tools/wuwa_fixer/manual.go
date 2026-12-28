package wuwafixer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/derivedmod"
)

var (
	ErrUpdateRequired = errors.New("requires Wuwa Mod Fixer v4.0.0 or later")
	ErrChanged        = errors.New("inputs changed since the last Wuwa Mod Fixer run")
)

type inputs struct {
	tool    PreviewTool
	target  platform.DirectoryRef
	options WuwaFixerOptions
	files   string
}

type Request struct {
	Target    platform.DirectoryRef
	Mode      Mode
	Options   WuwaFixerOptions
	Previous  *Result
	Decisions map[string]string
}

func (t *Service) reserveTarget(ctx context.Context, target platform.DirectoryRef) (func(), error) {
	release, err := t.transfer.ReserveDownloadPath(ctx, target.Path)
	if err != nil {
		return nil, err
	}
	if release == nil {
		return nil, infra.ContractError("The selected mod is being downloaded")
	}
	dir, err := target.Hold()
	if err != nil {
		release()
		return nil, err
	}
	return func() { _ = dir.Close(); release() }, nil
}

func (t *Service) RunManual(ctx context.Context, req Request, progress func(Progress)) (Result, error) {
	run, err := t.runner.Begin(ctx)
	if err != nil {
		return Result{}, err
	}
	defer t.runner.Finish(run)
	ctx = run.Context()
	target := req.Target
	release, err := t.reserveTarget(ctx, target)
	if err != nil {
		return Result{}, err
	}
	defer release()

	t.files.RLock()
	defer t.files.RUnlock()
	var tool PreviewTool
	if req.Mode == VerifyMode {
		tool, err = t.executable(ctx)
	} else {
		tool, err = t.previewTool(ctx)
	}
	if err != nil {
		return Result{}, err
	}
	in := inputs{tool: tool, target: target, options: req.Options}
	if req.Mode != VerifyMode {
		scan, err := derivedmod.ScanIsolatedTree(ctx, target.Path)
		if err != nil {
			return Result{}, err
		}
		in.files = scan.Files
	}
	if req.Previous != nil {
		if req.Mode != ApplyMode && req.Mode != ResolveMode {
			return Result{}, ErrChanged
		}
		old := req.Previous.inputs
		if old.target.ID != target.ID ||
			!platform.SamePathFold(old.target.Path, target.Path) ||
			old.files != in.files ||
			old.options != req.Options ||
			old.tool.Version != tool.Version ||
			!sameToolFile(old.tool.binaryInfo, tool.binaryInfo) ||
			!sameToolFile(old.tool.configInfo, tool.configInfo) {
			return Result{}, ErrChanged
		}
	}
	args, err := req.arguments(tool.config)
	if err != nil {
		return Result{}, err
	}
	if len(args) == 0 {
		return Result{}, nil
	}
	if (req.Mode == ApplyMode || req.Mode == ResolveMode) && t.onModChanged != nil {
		defer t.onModChanged(target.Path)
	}
	result, err := func() (Result, error) {
		free, err := diskio.AcquireDir(ctx, target.Path)
		if err != nil {
			return Result{}, err
		}
		defer free()
		return runCommand(run, tool.binary, target.Path, req.Mode, args, progress)
	}()
	if err != nil {
		return result, err
	}
	if req.Mode == ApplyMode && len(result.Fix.Summary.Slots) > 0 {
		scan, err := derivedmod.ScanIsolatedTree(ctx, target.Path)
		if err != nil {
			return result, err
		}
		in.files = scan.Files
	}
	result.inputs = in
	return result, nil
}

func (req Request) arguments(config string) ([]string, error) {
	switch req.Mode {
	case VerifyMode:
		return []string{"--cli", "--path", req.Target.Path, "--verify"}, nil
	case ResolveMode:
		if req.Previous == nil || req.Previous.Fix == nil || req.Previous.Fix.DryRun {
			return nil, ErrChanged
		}
		return req.Previous.Fix.resolveArgs(config, req.Decisions)
	case ApplyMode, PreviewMode:
		if req.Previous != nil && (req.Previous.Fix == nil || !req.Previous.Fix.DryRun) {
			return nil, ErrChanged
		}
		args, err := buildWuwaCLIArgs(req.Target.Path, config, req.Options)
		if err != nil {
			return nil, err
		}
		if req.Mode == PreviewMode {
			args = append(args, "--dry-run")
		}
		return args, nil
	default:
		return nil, errors.New("invalid Wuwa operation")
	}
}

func (report *FixReport) resolveArgs(config string, decisions map[string]string) ([]string, error) {
	summary := report.Summary
	if len(summary.Slots) == 0 || len(decisions) != len(summary.Slots) {
		return nil, errors.New("incomplete slot decisions")
	}
	var shift, keep []string
	for _, slot := range summary.Slots {
		switch decisions[slot.ID] {
		case "shift":
			shift = append(shift, slot.ID)
		case "keep":
			keep = append(keep, slot.ID)
		case "skip":
		default:
			return nil, errors.New("invalid slot decision")
		}
	}
	if len(shift)+len(keep) == 0 {
		return nil, nil
	}

	// The CLI resolves by timestamp alone, even if a different mod generated the same timestamp.
	if _, err := time.Parse("2006-01-02 15-04-05", summary.Session); err != nil {
		return nil, err
	}
	name := strings.Replace(summary.Session, " ", "-", 1) + ".json"
	path := filepath.Join(os.Getenv("LOCALAPPDATA"), "com.moonholder.wuwa-mod-fixer", "slot_sessions", name)
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read slot session: %w", err)
	}
	var record struct {
		Session string `json:"session_ts"`
		Root    string `json:"root"`
		Items   []Slot `json:"items"`
	}
	if err := json.Unmarshal(body, &record); err != nil {
		return nil, err
	}
	if record.Session != summary.Session || !platform.SamePathFold(report.Target, record.Root) ||
		!reflect.DeepEqual(record.Items, summary.Slots) {
		return nil, ErrChanged
	}
	for _, item := range record.Items {
		physical, err := platform.FinalPath(item.Path)
		if err != nil || !platform.SameOrChildPath(report.Target, physical) {
			return nil, ErrChanged
		}
	}
	args := []string{"--cli", "--config", config, "--resolve-session", summary.Session}
	if len(shift) > 0 {
		args = append(args, "--shift-ids", strings.Join(shift, ","))
	}
	if len(keep) > 0 {
		args = append(args, "--keep-ids", strings.Join(keep, ","))
	}
	return args, nil
}
