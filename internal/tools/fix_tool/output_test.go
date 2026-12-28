package fixtool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

func TestManualRunPreemptsPreview(t *testing.T) {
	service := New()
	preview, err := service.BeginPreview(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if service.CancelRun() {
		t.Fatal("manual cancel reached preview")
	}
	go func() {
		<-preview.Context().Done()
		service.Finish(preview)
	}()
	manual, err := service.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(preview.Context().Err(), context.Canceled) {
		t.Fatal("preview not cancelled")
	}
	if _, err := service.Begin(t.Context()); err == nil {
		t.Fatal("another manual run started")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := service.BeginPreview(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("queued preview: %v", err)
	}
	service.Finish(manual)
	next, err := service.BeginPreview(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	service.Finish(next)
}

func TestReadOutput(t *testing.T) {
	if os.Getenv("NHD_TEST_OUTPUT") == "1" {
		fmt.Fprintln(os.Stderr, "diagnostic")
		if _, err := fmt.Fprint(os.Stdout, strings.Repeat("x", 128*1024)); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	t.Setenv("NHD_TEST_OUTPUT", "1")
	service := New()
	run, err := service.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer service.Finish(run)
	var stderr strings.Builder
	err = run.ReadOutput(os.Args[0], []string{"-test.run=^TestReadOutput$"}, &stderr, func(r io.Reader) error {
		got, err := io.ReadAll(r)
		if err == nil && string(got) != strings.Repeat("x", 128*1024) {
			t.Errorf("unexpected stdout (%d bytes)", len(got))
		}
		return err
	})
	if err != nil || strings.TrimSpace(stderr.String()) != "diagnostic" {
		t.Fatalf("stderr %q, err %v", stderr.String(), err)
	}
}
