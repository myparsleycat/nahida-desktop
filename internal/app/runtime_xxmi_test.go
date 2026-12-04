package app

import (
	"context"
	"errors"
	"slices"
	"testing"

	"nahida.live/desktop/internal/xxmi"
)

func TestImporterWatchersResumeToolsAfterModSuspendFailure(t *testing.T) {
	t.Parallel()

	suspendErr := errors.New("suspend mods")
	resumeErr := errors.New("resume tools")
	watchers := importerWatchers{
		suspendTools: func(context.Context) (func([]xxmi.ImportedImporter) error, error) {
			return func(moved []xxmi.ImportedImporter) error {
				if len(moved) != 0 {
					t.Errorf("rollback passed moves to tools: %v", moved)
				}
				return resumeErr
			}, nil
		},
		suspendMods: func(context.Context) (func([]xxmi.ImportedImporter) error, error) {
			return nil, suspendErr
		},
	}

	resume, err := watchers.suspend(t.Context())
	if resume != nil || !errors.Is(err, suspendErr) || !errors.Is(err, resumeErr) {
		t.Fatalf("expected no resume callback and both suspend and rollback errors, got %v", err)
	}
}

func TestImporterWatchersResumeAfterMove(t *testing.T) {
	t.Parallel()

	moves := []xxmi.ImportedImporter{{Key: "GIMI", PreviousFolder: "before", ImporterFolder: "after"}}
	var steps []string
	watcher := func(name string, resumeErr error) func(context.Context) (func([]xxmi.ImportedImporter) error, error) {
		return func(context.Context) (func([]xxmi.ImportedImporter) error, error) {
			steps = append(steps, "suspend "+name)
			return func(moved []xxmi.ImportedImporter) error {
				steps = append(steps, "resume "+name)
				if !slices.Equal(moved, moves) {
					t.Errorf("%s got moves %v, want %v", name, moved, moves)
				}
				return resumeErr
			}, nil
		}
	}
	resumeErr := errors.New("resume mods")
	watchers := importerWatchers{suspendTools: watcher("tools", nil), suspendMods: watcher("mods", resumeErr)}

	resume, err := watchers.suspend(t.Context())
	if err != nil || resume == nil {
		t.Fatalf("expected a resume callback after suspend, got %v", err)
	}
	if err := resume(moves); !errors.Is(err, resumeErr) {
		t.Fatalf("resume error = %v, want %v", err, resumeErr)
	}
	if want := []string{"suspend tools", "suspend mods", "resume mods", "resume tools"}; !slices.Equal(steps, want) {
		t.Fatalf("watcher calls = %v, want %v", steps, want)
	}
}
