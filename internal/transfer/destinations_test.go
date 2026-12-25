package transfer

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"

	"nahida.live/desktop/internal/platform"
)

func TestReservedPathSkipsOnlyConflictingDownloads(t *testing.T) {
	service := New()
	t.Cleanup(func() { _ = service.ServiceShutdown() })
	root, err := platform.FinalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "A")
	release, err := service.ReserveDownloadPath(t.Context(), path)
	if err != nil || release == nil {
		t.Fatalf("reserve: %v", err)
	}
	var order []string
	for _, params := range []CreateParams{
		{PID: "child", Type: "download", DestinationPaths: []string{filepath.Join(path, "mod.ini")}},
		{PID: "sibling", Type: "download", DestinationPaths: []string{filepath.Join(root, "A2")}},
		{PID: "renamed", Type: "download", DestinationPaths: []string{path}},
		{PID: "parent", Type: "download", DestinationPaths: []string{root}},
		{PID: "upload", Type: "upload", DestinationPaths: []string{path}},
	} {
		params.InitialStatus = StatusPending
		if _, err := service.Create(params); err != nil {
			t.Fatal(err)
		}
		if err := service.RegisterRunner(params.PID, func(_ context.Context, queue *Transfer, pid string) error {
			order = append(order, pid)
			done := StatusCompleted
			return queue.UpdateRunning(pid, Updates{Status: &done})
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.ProcessQueue(t.Context()); err != nil || !slices.Equal(order, []string{"sibling", "upload"}) {
		t.Fatalf("while reserved: %v, %v", order, err)
	}
	if err := service.Cancel("parent"); err != nil {
		t.Fatal(err)
	}
	if err := service.Update("renamed", Updates{DestinationPaths: []string{filepath.Join(root, "B")}}); err != nil {
		t.Fatal(err)
	}
	err = service.ProcessQueue(t.Context())
	if err != nil || !slices.Equal(order, []string{"sibling", "upload", "renamed"}) {
		t.Fatalf("after retargeting: %v, %v", order, err)
	}
	release()
	err = service.ProcessQueue(t.Context())
	if err != nil || !slices.Equal(order, []string{"sibling", "upload", "renamed", "child"}) {
		t.Fatalf("after release: %v, %v", order, err)
	}
}

func TestReservedPathManualStartWaitsWithoutPausingAnotherTransfer(t *testing.T) {
	path, err := platform.FinalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		service := New()
		defer func() { _ = service.ServiceShutdown() }()
		release, err := service.ReserveDownloadPath(t.Context(), path)
		if err != nil || release == nil {
			t.Fatalf("reserve: %v", err)
		}
		createTestTransfer(t, service, "running", StatusProgress, true)
		if _, err := service.Create(CreateParams{
			PID:              "blocked",
			Type:             "download",
			InitialStatus:    StatusPaused,
			DestinationPaths: []string{path},
			RestartData:      true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := service.RegisterRunner("blocked", func(_ context.Context, queue *Transfer, pid string) error {
			done := StatusCompleted
			return queue.UpdateRunning(pid, Updates{Status: &done})
		}); err != nil {
			t.Fatal(err)
		}
		if err := service.Resume("blocked"); err != nil {
			t.Fatal(err)
		}
		if err := service.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if active, _ := service.Get("running"); active.Status != StatusProgress {
			t.Fatalf("unrelated transfer became %s", active.Status)
		}
		if blocked, _ := service.Get("blocked"); blocked.Status != StatusPending {
			t.Fatalf("blocked transfer became %s", blocked.Status)
		}
		release()
		synctest.Wait()
		if resumed, _ := service.Get("blocked"); resumed.Status != StatusCompleted {
			t.Fatalf("transfer did not wake after release: %s", resumed.Status)
		}
	})
}
