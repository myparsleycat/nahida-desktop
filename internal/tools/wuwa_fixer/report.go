package wuwafixer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strings"

	"nahida.live/desktop/internal/platform"
	fixtool "nahida.live/desktop/internal/tools/fix_tool"
)

type Mode string

const (
	PreviewMode  Mode = "preview"
	ApplyMode    Mode = "apply"
	VerifyMode   Mode = "verify"
	ResolveMode  Mode = "resolve"
	RollbackMode Mode = "rollback"
)

type Diagnostic struct {
	Severity string `json:"severity"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	Path     string `json:"path"`
	Section  string `json:"section"`
	Line     int    `json:"line"`
	EndLine  int    `json:"end_line"`
}

type VerifyReport struct {
	Target   string `json:"target_dir"`
	Total    int    `json:"total_files"`
	Errors   int    `json:"files_with_errors"`
	Warnings int    `json:"files_with_warnings"`
	Files    []struct {
		Path        string       `json:"path"`
		Diagnostics []Diagnostic `json:"diagnostics"`
	} `json:"files"`
}

type Slot struct {
	ID      string `json:"item_id"`
	Path    string `json:"abs_ini_path"`
	Section string `json:"section_name"`
	Rule    string `json:"rule_id"`
	Lines   []struct {
		Number  int    `json:"line_number"`
		Current string `json:"current_slot"`
		Shifted string `json:"if_shifted_slot"`
	} `json:"affected_lines"`
}

type Result struct {
	Fix    *FixReport
	Verify *VerifyReport
	Log    string
	inputs inputs
}

type Progress struct {
	Current int
	Total   int
}

func readEvents(r io.Reader, mode Mode, target string, progress func(Progress)) (Result, error) {
	var result Result
	var finish *bool
	var log strings.Builder
	decoder := json.NewDecoder(r)
	for {
		var event struct {
			Event   string          `json:"event"`
			Message string          `json:"message"`
			Success *bool           `json:"success"`
			Current int             `json:"current"`
			Total   int             `json:"total"`
			Report  json.RawMessage `json:"report"`
		}
		err := decoder.Decode(&event)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return result, err
		}
		if result.Fix != nil || (finish != nil && event.Event != "fix_report") {
			return result, errors.New("unexpected event after Wuwa completion")
		}
		switch event.Event {
		case "":
			return result, errors.New("missing Wuwa event type")
		case "progress", "start":
			if progress != nil {
				progress(Progress{Current: event.Current, Total: event.Total})
			}
		case "finish":
			if event.Success == nil {
				return result, errors.New("missing Wuwa completion status")
			}
			finish = event.Success
		case "fix_report":
			if mode != PreviewMode && mode != ApplyMode {
				return result, errors.New("unexpected Wuwa fix report")
			}
			var report FixReport
			if err := json.Unmarshal(event.Report, &report); err != nil {
				return result, err
			}
			if err := report.validate(target, mode); err != nil {
				return result, err
			}
			result.Fix = &report
		case "verify_report":
			if mode != VerifyMode || result.Verify != nil {
				return result, errors.New("unexpected Wuwa verification report")
			}
			var report VerifyReport
			if err := json.Unmarshal(event.Report, &report); err != nil {
				return result, err
			}
			if err := report.validate(target); err != nil {
				return result, err
			}
			result.Verify = &report
		}
		if event.Message != "" && log.Len() < 64<<10 {
			log.WriteString(event.Message)
			log.WriteByte('\n')
		}
	}
	result.Log = log.String()
	if finish == nil {
		return result, errors.New("missing Wuwa completion")
	}
	if result.Verify != nil && *finish != (result.Verify.Errors == 0) {
		return result, errors.New("inconsistent Wuwa verification status")
	}
	if !*finish {
		return result, errReported
	}
	if (mode == PreviewMode || mode == ApplyMode) && result.Fix == nil || mode == VerifyMode && result.Verify == nil {
		return result, errors.New("missing Wuwa report")
	}
	if result.Fix != nil && (*result.Fix.Cancelled || *result.Fix.Summary.Failures != 0) {
		return result, errors.New("incomplete Wuwa execution")
	}
	return result, nil
}

var errReported = errors.New("operation failed in Wuwa Mod Fixer")

func (report *VerifyReport) validate(target string) error {
	if !platform.SamePathFold(report.Target, target) || report.Files == nil || report.Total != len(report.Files) {
		return errors.New("incomplete Wuwa verification")
	}
	var errorFiles, warningFiles int
	for _, file := range report.Files {
		if _, err := previewPath(target, file.Path); err != nil {
			return err
		}
		var hasError, hasWarning bool
		for _, diagnostic := range file.Diagnostics {
			switch diagnostic.Severity {
			case "error":
				hasError = true
			case "warning":
				hasWarning = true
			}
		}
		if hasError {
			errorFiles++
		}
		if hasWarning {
			warningFiles++
		}
	}
	if report.Errors != errorFiles || report.Warnings != warningFiles {
		return errors.New("inconsistent Wuwa diagnostic counts")
	}
	return nil
}

func (report *FixReport) validate(target string, mode Mode) error {
	if !platform.SamePathFold(report.Target, target) || report.DryRun != (mode == PreviewMode) ||
		report.Cancelled == nil ||
		report.Summary.Failures == nil ||
		report.Packages == nil {
		return errors.New("incomplete Wuwa fix report")
	}
	var modified, skipped, failed int
	for _, pkg := range report.Packages {
		modified += len(pkg.INIs)
		skipped += len(pkg.Skipped)
		failed += len(pkg.Failed)
		changed := len(pkg.INIs)+len(pkg.Assets) > 0
		switch pkg.Status {
		case "preview_clean", "preview_modified":
			if mode != PreviewMode || changed != (pkg.Status == "preview_modified") {
				return errors.New("inconsistent Wuwa preview")
			}
		case "fixed", "skipped":
			if mode != ApplyMode || changed != (pkg.Status == "fixed") {
				return errors.New("unexpected Wuwa apply status")
			}
		case "failed", "partial_error":
			if len(pkg.Failed) == 0 {
				return errors.New("missing Wuwa package failure")
			}
		default:
			return errors.New("unknown Wuwa package status")
		}
		if len(pkg.Failed) > 0 && pkg.Status != "failed" && pkg.Status != "partial_error" {
			return errors.New("unreported Wuwa INI failure")
		}
		if !platform.SameOrChildPath(target, pkg.Root) {
			return errors.New("reported Wuwa package outside target")
		}
		for _, paths := range [][]string{pkg.INIs, pkg.Failed, pkg.Skipped} {
			for _, path := range paths {
				if _, err := previewPath(target, path); err != nil {
					return err
				}
			}
		}
		for _, asset := range pkg.Assets {
			if asset.Kind != "modified" && asset.Kind != "created" {
				return errors.New("unknown Wuwa asset change")
			}
			if _, err := previewPath(target, asset.Path); err != nil {
				return err
			}
		}
	}
	summary := report.Summary
	if modified != summary.Success || skipped != summary.Skipped || failed != *summary.Failures ||
		(!*report.Cancelled && modified+skipped+failed != summary.Total) {
		return errors.New("inconsistent Wuwa file counts")
	}
	seen := make(map[string]bool, len(report.Summary.Slots))
	for _, slot := range report.Summary.Slots {
		if seen[slot.ID] || slot.ID == "" || strings.ContainsAny(slot.ID, ",\r\n") || report.Summary.Session == "" {
			return errors.New("invalid Wuwa slot session")
		}
		if _, err := previewPath(target, slot.Path); err != nil {
			return err
		}
		seen[slot.ID] = true
	}
	return nil
}

type commandLog struct {
	text strings.Builder
}

func (log *commandLog) Write(data []byte) (int, error) {
	const limit = 64 << 10
	if remaining := limit - log.text.Len(); remaining > 0 {
		log.text.Write(data[:min(remaining, len(data))])
		if len(data) > remaining {
			log.text.WriteString("\n…\n")
		}
	}
	return len(data), nil
}

func runCommand(
	run *fixtool.Run,
	binary, target string,
	mode Mode,
	args []string,
	progress func(Progress),
) (Result, error) {
	var result Result
	var stderr commandLog
	var readErr error
	err := run.ReadOutput(binary, append(args, "--format", "json"), &stderr, func(reader io.Reader) error {
		result, readErr = readEvents(reader, mode, target, progress)
		// A malformed event must not terminate a process while it is writing files.
		if readErr != nil {
			_, err := io.Copy(io.Discard, reader)
			return err
		}
		return nil
	})
	result.Log = strings.ToValidUTF8(stderr.text.String(), "�") + result.Log
	if run.Context().Err() != nil {
		return result, context.Canceled
	}
	var exit *exec.ExitError
	if result.Verify != nil && result.Verify.Errors > 0 && errors.Is(readErr, errReported) && errors.As(err, &exit) &&
		exit.ExitCode() == 1 {
		return result, nil
	}
	return result, errors.Join(err, readErr)
}
