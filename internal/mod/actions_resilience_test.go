package mod

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fmt"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/transfer"
)

type flakyActionSettings struct {
	testSettings
	disableFailures int
	enableFailures  int
}

func TestDisableUnmanagedDoesNotRequireRegisteredGame(t *testing.T) {
	source := filepath.Join(t.TempDir(), "Custom Mod")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}

	disabled, err := New().DisableUnmanaged(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(disabled) != "DISABLED Custom Mod" {
		t.Fatalf("disabled path = %q", disabled)
	}
	if info, statErr := os.Stat(disabled); statErr != nil || !info.IsDir() {
		t.Fatalf("disabled directory = %#v, %v", info, statErr)
	}
}

func (s *flakyActionSettings) GetDisabledPrefixStyle(context.Context) (string, error) {
	if s.disableFailures > 0 {
		s.disableFailures--
		return "", errors.New("simulated disable failure")
	}
	return "space", nil
}

func (s *flakyActionSettings) NameSortIgnoresSpacing(context.Context) (bool, error) {
	return true, nil
}

func (s *flakyActionSettings) GetCopyShaderFixesOnEnable(context.Context) (bool, error) {
	if s.enableFailures > 0 {
		s.enableFailures--
		return false, errors.New("simulated enable failure")
	}
	return false, nil
}

func TestRetryExclusiveToggleOperationRetriesPermissionFailures(t *testing.T) {
	service := New()
	attempts := 0
	result, err := service.retryExclusiveToggleOperation(context.Background(), "mod", func() (string, error) {
		attempts++
		if attempts < 3 {
			return "", os.ErrPermission
		}
		return "done", nil
	})
	if err != nil || result != "done" {
		t.Fatalf("retry result = %q, %v", result, err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
}

func TestLockedFolderErrorPreservesRenameCauseInLog(t *testing.T) {
	path := t.TempDir()
	cause := &os.LinkError{Op: "rename", Old: path, New: path + " disabled", Err: windows.ERROR_SHARING_VIOLATION}
	err := New().lockedFolderError(cause, path)
	if !errors.Is(err, ErrModFolderLocked) || err.Error() != ErrModFolderLocked.Error() {
		t.Fatalf("locked folder error = %v, want %v", err, ErrModFolderLocked)
	}

	var output bytes.Buffer
	log := infra.NewLogWithOptions(infra.LogOptions{Writer: &output, DisableFile: true})
	_ = infra.ReportError(log, err, "Mod", infra.Diagnostic{})
	if !strings.Contains(output.String(), cause.Err.Error()) {
		t.Fatalf("log lacks the rename failure cause:\n%s", output.String())
	}
}

func TestExclusiveToggleContinuesAfterSiblingFailureAndSkipsDotDirectory(t *testing.T) {
	ctx := context.Background()
	service, root := newTestMod(t, testSettings{})
	settings := &flakyActionSettings{disableFailures: 1}
	service.settings = settings
	var logs bytes.Buffer
	service.log = infra.NewLogWithOptions(infra.LogOptions{Writer: &logs, DisableFile: true})

	modsRoot := filepath.Join(root, "mods")
	group := filepath.Join(modsRoot, "Group")
	for _, name := range []string{".Hidden", "A", "B", "DISABLED Target"} {
		path := filepath.Join(group, name)
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "mod.ini"), []byte("[Constants]"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.AddGame(ctx, "Game", modsRoot, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	result, err := service.ExclusiveToggle(ctx, filepath.Join(group, "DISABLED Target"))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(result) != "Target" {
		t.Fatalf("exclusive result = %q", result)
	}
	if _, err := os.Stat(filepath.Join(group, "A")); err != nil {
		t.Fatalf("failed sibling should remain enabled: %v", err)
	}
	if _, err := os.Stat(filepath.Join(group, "DISABLED B")); err != nil {
		t.Fatalf("later sibling was not disabled: %v", err)
	}
	if _, err := os.Stat(filepath.Join(group, ".Hidden")); err != nil {
		t.Fatalf("dot-directory should be ignored: %v", err)
	}
	if !strings.Contains(logs.String(), "Mod:exclusiveToggle:disable:") ||
		!strings.Contains(logs.String(), "simulated disable failure") {
		t.Fatalf("exclusive logs = %s", logs.String())
	}
}

func TestDisableAllContinuesAfterFailureAndSkipsDotDirectory(t *testing.T) {
	ctx := context.Background()
	service, root := newTestMod(t, testSettings{})
	service.settings = &flakyActionSettings{disableFailures: 1}
	var logs bytes.Buffer
	service.log = infra.NewLogWithOptions(infra.LogOptions{Writer: &logs, DisableFile: true})

	modsRoot := filepath.Join(root, "mods")
	group := filepath.Join(modsRoot, "Group")
	for _, name := range []string{".Hidden", "A", "B"} {
		if err := os.MkdirAll(filepath.Join(group, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.AddGame(ctx, "Game", modsRoot, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	if err := service.DisableAll(ctx, group); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(group, "A")); err != nil {
		t.Fatalf("failed mod should remain enabled: %v", err)
	}
	if _, err := os.Stat(filepath.Join(group, "DISABLED B")); err != nil {
		t.Fatalf("later mod was not disabled: %v", err)
	}
	if _, err := os.Stat(filepath.Join(group, ".Hidden")); err != nil {
		t.Fatalf("dot-directory should be ignored: %v", err)
	}
	if !strings.Contains(logs.String(), "Mod:disableAll:") ||
		!strings.Contains(logs.String(), "simulated disable failure") {
		t.Fatalf("disableAll logs = %s", logs.String())
	}
}

func TestEnableAllContinuesAfterFailure(t *testing.T) {
	ctx := context.Background()
	service, root := newTestMod(t, testSettings{})
	service.settings = &flakyActionSettings{enableFailures: 1}
	var logs bytes.Buffer
	service.log = infra.NewLogWithOptions(infra.LogOptions{Writer: &logs, DisableFile: true})

	modsRoot := filepath.Join(root, "mods")
	group := filepath.Join(modsRoot, "Group")
	for _, name := range []string{"DISABLED A", "DISABLED B"} {
		if err := os.MkdirAll(filepath.Join(group, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.AddGame(ctx, "Game", modsRoot, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	if err := service.EnableAll(ctx, group); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(group, "DISABLED A")); err != nil {
		t.Fatalf("failed mod should remain disabled: %v", err)
	}
	if _, err := os.Stat(filepath.Join(group, "B")); err != nil {
		t.Fatalf("later mod was not enabled: %v", err)
	}
	if !strings.Contains(logs.String(), "Mod:enableAll:") ||
		!strings.Contains(logs.String(), "simulated enable failure") {
		t.Fatalf("enableAll logs = %s", logs.String())
	}
}

func TestActiveDownloadDestinationRejectsDirectModActions(t *testing.T) {
	ctx := context.Background()
	service, root := newTestMod(t, testSettings{})
	modsRoot := filepath.Join(root, "mods")
	group := filepath.Join(modsRoot, "Group")
	active := filepath.Join(group, "Active")
	if err := os.MkdirAll(active, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := service.AddGame(ctx, "Game", modsRoot, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	registerActiveModDownload(t, service, "active", active)

	for name, action := range map[string]func() error{
		"disable": func() error {
			_, err := service.Disable(ctx, active)
			return err
		},
		"enable": func() error {
			_, err := service.Enable(ctx, active)
			return err
		},
		"toggle": func() error {
			_, err := service.Toggle(ctx, active)
			return err
		},
		"exclusive toggle": func() error {
			_, err := service.ExclusiveToggle(ctx, active)
			return err
		},
		"rename": func() error {
			_, err := service.Rename(ctx, active, "Renamed")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := action()
			if err == nil || err.Error() != "MOD_DOWNLOAD_IN_PROGRESS" {
				t.Fatalf("action error = %v", err)
			}
			if _, statErr := os.Stat(active); statErr != nil {
				t.Fatalf("active download folder changed: %v", statErr)
			}
		})
	}
}

func TestModActionStaysBlockedUntilDownloadRunnerFinalizes(t *testing.T) {
	ctx := context.Background()
	service, root := newTestMod(t, testSettings{})
	modsRoot := filepath.Join(root, "mods")
	active := filepath.Join(modsRoot, "Group", "Active")
	if err := os.MkdirAll(active, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := service.AddGame(ctx, "Game", modsRoot, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	service.transfer = transfer.New()
	if _, err := service.transfer.Create(transfer.CreateParams{
		PID: "finalizing", Type: "download", Name: "finalizing",
		InitialStatus: transfer.StatusPending, DestinationPaths: []string{active}, ManualStart: true,
	}); err != nil {
		t.Fatal(err)
	}
	finalizing := make(chan struct{})
	releaseRunner := make(chan struct{})
	if err := service.transfer.RegisterRunner(
		"finalizing",
		func(_ context.Context, transfers *transfer.Transfer, pid string) error {
			completed := transfer.StatusCompleted
			if err := transfers.Update(pid, transfer.Updates{Status: &completed}); err != nil {
				return err
			}
			close(finalizing)
			<-releaseRunner
			return nil
		},
	); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- service.transfer.ProcessQueue(ctx) }()
	select {
	case <-finalizing:
	case <-time.After(time.Second):
		t.Fatal("download runner did not reach finalization barrier")
	}
	if _, err := service.Rename(ctx, active, "Renamed"); err == nil || err.Error() != "MOD_DOWNLOAD_IN_PROGRESS" {
		t.Fatalf("rename during finalization error = %v", err)
	}
	close(releaseRunner)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("download runner did not finish")
	}
	if renamed, err := service.Rename(ctx, active, "Renamed"); err != nil || filepath.Base(renamed) != "Renamed" {
		t.Fatalf("rename after finalization = %q, %v", renamed, err)
	}
}

func TestBulkAndExclusiveActionsSkipActiveDownloadDestinations(t *testing.T) {
	ctx := context.Background()
	service, root := newTestMod(t, testSettings{})
	modsRoot := filepath.Join(root, "mods")
	group := filepath.Join(modsRoot, "Group")
	for _, name := range []string{"Active", "Other", "DISABLED Active Disabled", "DISABLED Other Disabled", "DISABLED Target"} {
		if err := os.MkdirAll(filepath.Join(group, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.AddGame(ctx, "Game", modsRoot, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	registerActiveModDownload(t, service, "active-enabled", filepath.Join(group, "Active"))
	registerActiveModDownload(t, service, "active-disabled", filepath.Join(group, "DISABLED Active Disabled"))

	if err := service.DisableAll(ctx, group); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(group, "Active")); err != nil {
		t.Fatalf("active download was disabled: %v", err)
	}
	if _, err := os.Stat(filepath.Join(group, "DISABLED Other")); err != nil {
		t.Fatalf("ordinary mod was not disabled: %v", err)
	}

	target := filepath.Join(group, "DISABLED Target")
	if _, err := service.ExclusiveToggle(ctx, target); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(group, "Active")); err != nil {
		t.Fatalf("exclusive toggle disabled active download: %v", err)
	}
	if _, err := os.Stat(filepath.Join(group, "Target")); err != nil {
		t.Fatalf("exclusive target was not enabled: %v", err)
	}

	if err := service.EnableAll(ctx, group); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(group, "DISABLED Active Disabled")); err != nil {
		t.Fatalf("active disabled download was enabled: %v", err)
	}
	if _, err := os.Stat(filepath.Join(group, "Other Disabled")); err != nil {
		t.Fatalf("ordinary disabled mod was not enabled: %v", err)
	}
}

func registerActiveModDownload(t *testing.T, service *Mod, pid, destinationPath string) {
	t.Helper()
	if service.transfer == nil {
		service.transfer = transfer.New()
	}
	if _, err := service.transfer.Create(transfer.CreateParams{
		PID: pid, Type: "download", Name: pid, InitialStatus: transfer.StatusProgress,
		DestinationPaths: []string{destinationPath}, ManualStart: true,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDisableRestoresShaderFixesWhenRenameFails(t *testing.T) {
	for _, installed := range []bool{true, false} {
		t.Run(fmt.Sprintf("installed=%v", installed), func(t *testing.T) {
			h := newShaderFixesHarness(t)
			modPath := filepath.Join(h.modsPath, "Group", "Mod")
			writeFile(t, filepath.Join(modPath, "ShaderFixes", "a.ini"), "shader")
			if installed {
				if _, err := h.service.HandleShaders(modPath, true); err != nil {
					t.Fatal(err)
				}
			}
			m := &Mod{shaders: h.service, settings: &flakyActionSettings{disableFailures: 1}}

			if _, err := m.disableWithShaders(context.Background(), modPath); err == nil {
				t.Fatal("disable should fail")
			}
			// Restoring must bring back what was installed and must not install what never was.
			if got := exists(filepath.Join(h.importerPath, "ShaderFixes", "a.ini")); got != installed {
				t.Fatalf("global shader copy exists = %v, want %v", got, installed)
			}
			if !exists(modPath) {
				t.Fatal("mod folder should keep its enabled name")
			}
		})
	}
}

// rendezvousSettings holds the first sibling disable until a second one arrives. Two toggles of one group
// can only both arrive when they read the sibling list at the same time, which the group lock prevents.
type rendezvousSettings struct {
	testSettings
	calls  atomic.Int32
	second chan struct{}
}

func (s *rendezvousSettings) GetDisabledPrefixStyle(context.Context) (string, error) {
	switch s.calls.Add(1) {
	case 1:
		select {
		case <-s.second:
		case <-time.After(200 * time.Millisecond):
		}
	case 2:
		close(s.second)
	}
	return "space", nil
}

func TestConcurrentExclusiveTogglesLeaveOneModEnabled(t *testing.T) {
	ctx := context.Background()
	service, root := newTestMod(t, testSettings{style: "space"})
	service.settings = &rendezvousSettings{second: make(chan struct{})}
	modsRoot := filepath.Join(root, "mods")
	group := filepath.Join(modsRoot, "Character")
	for _, name := range []string{"DISABLED A", "DISABLED B", "C"} {
		if err := os.MkdirAll(filepath.Join(group, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.AddGame(ctx, "Game", modsRoot, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	errs := make(chan error, 2)
	for _, name := range []string{"DISABLED A", "DISABLED B"} {
		go func() {
			<-start
			_, err := service.ExclusiveToggle(ctx, filepath.Join(group, name))
			errs <- err
		}()
	}
	close(start)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}

	entries, err := os.ReadDir(group)
	if err != nil {
		t.Fatal(err)
	}
	var enabled []string
	for _, entry := range entries {
		if !isDisabled(entry.Name()) {
			enabled = append(enabled, entry.Name())
		}
	}
	if len(enabled) != 1 {
		t.Fatalf("enabled mods = %v, want exactly one", enabled)
	}
}
