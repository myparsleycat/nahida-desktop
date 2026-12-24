package mod

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/xxmi"
)

func TestZstdCoordinatorParallelCompressionAndRestore(t *testing.T) {
	base := t.TempDir()
	importer := filepath.Join(base, "Importer")
	root := filepath.Join(importer, "Mods")
	want := bytes.Repeat([]byte("coordinator-parallel"), 64*1024)
	var paths []string
	for _, name := range []string{"Enabled", "DISABLED Parallel"} {
		folder := filepath.Join(root, name)
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		for i := range 8 {
			path := filepath.Join(folder, fmt.Sprintf("%d.bin", i))
			if err := os.WriteFile(path, want, 0o644); err != nil {
				t.Fatal(err)
			}
			if name == "Enabled" {
				if err := compressZstdFile(t.Context(), path, ignoreCompressionMutations); err != nil {
					t.Fatal(err)
				}
			}
			paths = append(paths, path)
		}
	}
	settings, err := setting.Open(t.Context(), filepath.Join(base, "compression.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.SetCompressionConfig(t.Context(), "zstd", 1); err != nil {
		t.Fatal(err)
	}
	if err := settings.SetCompressionEnabled(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	var checks atomic.Int32
	m := NewWithOptions(Options{
		Settings: settings,
		XXMI:     compressionImporterSource{{Key: "A", ImporterFolder: importer}},
		EventEmit: func(name string, data ...any) {
			if name == compressionEvent && data[0].(CompressionState).Status == "checking" {
				checks.Add(1)
			}
		},
	})
	m.UseClient(settings.Client())
	t.Cleanup(func() { _ = m.ServiceShutdown(); _ = settings.Close() })
	if err := m.StartCompression(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitForCompression(t, m.compression)
	for i, path := range paths {
		if i >= 8 {
			path += managedZstdExtension
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("reconcile output: %v", err)
		}
	}
	before := checks.Load()
	time.Sleep(compressionWatchDebounce + 300*time.Millisecond)
	if checks.Load() != before {
		t.Fatal("self changes restarted compression")
	}
	if _, err := m.SetCompressionEnabled(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	waitForCompression(t, m.compression)
	for _, path := range paths {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("restored %s: %v", path, err)
		}
	}
	before = checks.Load()
	time.Sleep(compressionWatchDebounce + 300*time.Millisecond)
	if checks.Load() != before {
		t.Fatal("self changes restarted restore")
	}
	if state := m.compression.snapshot(); state.Status != "idle" || state.Enabled || state.Error != "" {
		t.Fatalf("state = %+v", state)
	}
}

func TestZstdCoordinatorReconcilesLinkedModsFolder(t *testing.T) {
	ctx := t.Context()
	base := t.TempDir()
	stored := filepath.Join(base, "Stored")
	importer := filepath.Join(base, "Importer")
	want := bytes.Repeat([]byte("linked-mods-folder"), 64*1024)
	for _, name := range []string{"DISABLED Full", "DISABLED Scoped"} {
		if err := os.MkdirAll(filepath.Join(stored, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stored, name, "payload.bin"), want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(importer, 0o755); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(importer, "Mods")
	createJunction(t, stored, linked)

	settings, err := setting.Open(ctx, filepath.Join(base, "compression.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.SetCompressionConfig(ctx, "zstd", 1); err != nil {
		t.Fatal(err)
	}
	if err := settings.SetCompressionEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	m := NewWithOptions(Options{
		Settings: settings,
		XXMI:     compressionImporterSource{{Key: "A", ImporterFolder: importer}},
	})
	m.UseClient(settings.Client())
	t.Cleanup(func() {
		_ = m.ServiceShutdown()
		_ = settings.Close()
	})
	c := m.compression
	if err := c.loadState(ctx); err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(stored, "DISABLED Full", "payload.bin")
	scoped := filepath.Join(stored, "DISABLED Scoped", "payload.bin")
	exists := func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}

	// A mod action reports the path through the link, lowercased by the pending scope set.
	c.reconcile(ctx, compressionWork{scopes: []string{strings.ToLower(filepath.Join(linked, "DISABLED Scoped"))}})
	if !exists(scoped+managedZstdExtension) || exists(full+managedZstdExtension) {
		t.Fatalf("scope pass: scoped=%v full=%v, status %+v",
			exists(scoped+managedZstdExtension), exists(full+managedZstdExtension), c.snapshot())
	}

	c.reconcile(ctx, compressionWork{full: true})
	if !exists(full + managedZstdExtension) {
		t.Fatalf("full pass did not compress through the linked root, status %+v", c.snapshot())
	}

	// The watcher reports physical paths, so restoring through the link must mark those.
	// The compression passes above marked the same file, so their marks are dropped first.
	c.selfChangeMu.Lock()
	clear(c.selfChanges)
	c.selfChangeMu.Unlock()
	if err := c.restoreBeforeEnable(ctx, filepath.Join(linked, "DISABLED Scoped")); err != nil {
		t.Fatal(err)
	}
	if !exists(scoped) {
		t.Fatal("restore before enable did not restore the payload")
	}
	physical, err := platform.FinalPath(filepath.Dir(scoped))
	if err != nil {
		t.Fatal(err)
	}
	if !c.isSelfChange(filepath.Join(physical, "payload.bin")) {
		t.Fatal("restore was not marked under the physical path the watcher reports")
	}

	if _, err := m.SetCompressionEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	waitForCompression(t, c)
	for _, path := range []string{full, scoped} {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("restored %s: %v", path, err)
		}
	}
}

func TestExistingCompressionScopesResolveLinkedPathsInsideRoots(t *testing.T) {
	base := t.TempDir()
	stored := filepath.Join(base, "Stored")
	external := filepath.Join(base, "External")
	for _, dir := range []string{filepath.Join(stored, "Character", "Mod"), filepath.Join(external, "Escaped")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linked := filepath.Join(base, "Mods")
	createJunction(t, stored, linked)
	createJunction(t, external, filepath.Join(stored, "Character", "Outside"))
	root, err := platform.FinalPath(stored)
	if err != nil {
		t.Fatal(err)
	}

	got := existingCompressionScopes([]string{
		filepath.Join(linked, "Character"),
		filepath.Join(root, "Character", "Mod"),
		filepath.Join(linked, "Character", "Outside", "Escaped"),
		filepath.Join(linked, "Missing"),
	}, []string{root})

	if len(got) != 1 || !platform.SamePathFold(got[0], filepath.Join(root, "Character")) {
		t.Fatalf("scopes = %v, want only %q", got, filepath.Join(root, "Character"))
	}
}

func TestZstdActivationRestoresEveryFileBeforeRename(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "DISABLED Parallel")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat([]byte("activate-parallel"), 16384)
	for i := range 12 {
		path := filepath.Join(folder, fmt.Sprintf("%d.bin", i))
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := compressZstdFile(t.Context(), path, ignoreCompressionMutations); err != nil {
			t.Fatal(err)
		}
	}
	m := New()
	m.compression.state = CompressionState{Enabled: true, Method: "zstd", ThresholdMiB: 1, Status: "idle"}
	t.Cleanup(func() { _ = m.ServiceShutdown() })
	if _, err := m.enableWithShaders(t.Context(), folder); err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		path := filepath.Join(root, "Parallel", fmt.Sprintf("%d.bin", i))
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("activation output %s: %v", path, err)
		}
		if _, err := os.Stat(path + managedZstdExtension); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("archive remains: %v", err)
		}
	}
}

func TestZstdCoordinatorWaitsForCanceledWorkers(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(fmt.Sprintf("shutdown=%t", shutdown), func(t *testing.T) {
			m := New()
			c := m.compression
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			c.state = CompressionState{Enabled: true, Method: "zstd", Status: "compressing"}
			c.cancel, c.done = cancel, make(chan struct{})
			started, canceled := make(chan struct{}, 2), make(chan struct{}, 2)
			release := make(chan struct{})
			var once sync.Once
			defer once.Do(func() { close(release) })
			folder := t.TempDir()
			go func() {
				defer close(c.done)
				c.opMu.Lock()
				defer c.opMu.Unlock()
				_ = runZstdWorkers(ctx, []compressionFile{{}, {}}, 2, func(compressionFile) error {
					started <- struct{}{}
					<-ctx.Done()
					canceled <- struct{}{}
					<-release
					return ctx.Err()
				}, func(string, int64, bool) {}, ignoreCompressionFileErrors)
			}()
			for range 2 {
				awaitZstdSignal(t, started)
			}
			done := make(chan error, 1)
			go func() {
				if shutdown {
					done <- c.stop()
				} else {
					done <- c.restoreBeforeEnable(t.Context(), folder)
				}
			}()
			for range 2 {
				awaitZstdSignal(t, canceled)
			}
			select {
			case err := <-done:
				t.Fatalf("returned before workers: %v", err)
			default:
			}
			once.Do(func() { close(release) })
			if err := awaitZstdResult(t, done); err != nil {
				t.Fatal(err)
			}
			if err := c.stop(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type blockingCompressionSettings struct {
	*setting.Setting
	started chan struct{}
	release chan struct{}
}

type failingCompressionSettings struct {
	*setting.Setting
	err error
}

type failingDisableCompressionSettings struct {
	*setting.Setting
	err error
}

type retryableCompressionSettings struct {
	*setting.Setting
	err      error
	failures int
}

func (s *retryableCompressionSettings) SetCompressionConfig(ctx context.Context, method string, threshold int) error {
	if s.failures > 0 {
		s.failures--
		return s.err
	}
	return s.Setting.SetCompressionConfig(ctx, method, threshold)
}

func (s *failingDisableCompressionSettings) SetCompressionEnabled(ctx context.Context, enabled bool) error {
	if !enabled {
		return s.err
	}
	return s.Setting.SetCompressionEnabled(ctx, enabled)
}

type cancelableCompressionImporterSource struct {
	mu       sync.Mutex
	calls    int
	started  chan struct{}
	canceled chan struct{}
}

func (s *cancelableCompressionImporterSource) GetEnabledImporters(ctx context.Context) ([]xxmi.EnabledImporter, error) {
	s.mu.Lock()
	s.calls++
	first := s.calls == 1
	s.mu.Unlock()
	if !first {
		return nil, nil
	}
	close(s.started)
	<-ctx.Done()
	close(s.canceled)
	return nil, ctx.Err()
}

func (s *failingCompressionSettings) GetCompressionMethod(context.Context) (string, error) {
	return "", s.err
}

func (s *blockingCompressionSettings) SetCompressionConfig(ctx context.Context, method string, threshold int) error {
	close(s.started)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.release:
	}
	return s.Setting.SetCompressionConfig(ctx, method, threshold)
}

func TestCompressionDesiredSettingIsPersistedBeforeReconciliation(t *testing.T) {
	ctx := context.Background()
	settings, err := setting.Open(ctx, filepath.Join(t.TempDir(), "compression.db"))
	if err != nil {
		t.Fatal(err)
	}
	m := NewWithOptions(Options{Settings: settings})
	m.UseClient(settings.Client())
	t.Cleanup(func() {
		_ = m.ServiceShutdown()
		_ = settings.Close()
	})

	if err := m.StartCompression(ctx); err != nil {
		t.Fatal(err)
	}
	waitForCompression(t, m.compression)
	state, err := m.GetCompressionState(ctx)
	if err != nil || state.Method != "xpress4k" || state.Enabled || state.Status != "idle" {
		t.Fatalf("initial state = %+v, err=%v", state, err)
	}

	state, err = m.SetCompressionConfig(ctx, CompressionConfig{Method: "zstd", ThresholdMiB: 4})
	if err != nil || state.Method != "zstd" || state.ThresholdMiB != 4 {
		t.Fatalf("configured state = %+v, err=%v", state, err)
	}
	if _, err := m.SetCompressionEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	waitForCompression(t, m.compression)
	state, err = m.GetCompressionState(ctx)
	if err != nil || !state.Enabled || state.Status != "idle" || state.TargetEnabled != nil {
		t.Fatalf("enabled state = %+v, err=%v", state, err)
	}
	persisted, err := settings.GetCompressionEnabled(ctx)
	if err != nil || !persisted {
		t.Fatalf("persisted enabled = %v, err=%v", persisted, err)
	}
	if _, err := m.SetCompressionConfig(ctx, CompressionConfig{Method: "xpress4k", ThresholdMiB: 1}); err == nil {
		t.Fatal("configuration must remain locked while compression is enabled")
	}

	if _, err := m.SetCompressionEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	waitForCompression(t, m.compression)
	state, err = m.GetCompressionState(ctx)
	if err != nil || state.Enabled || state.Status != "idle" || !state.CanConfigure {
		t.Fatalf("disabled state = %+v, err=%v", state, err)
	}
}

func TestCompressionCapabilitiesAllowOnlyInterruptingEnable(t *testing.T) {
	trueValue, falseValue := true, false
	tests := []struct {
		name      string
		status    string
		target    *bool
		canToggle bool
	}{
		{name: "idle", status: "idle", canToggle: true},
		{name: "checking enable", status: "checking", target: &trueValue, canToggle: true},
		{name: "compressing", status: "compressing", target: &trueValue, canToggle: true},
		{name: "checking disable", status: "checking", target: &falseValue},
		{name: "decompressing", status: "decompressing", target: &falseValue},
		{name: "startup checking", status: "checking"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			coordinator := newCompressionCoordinator(New())
			coordinator.state.Status = test.status
			coordinator.state.TargetEnabled = test.target
			coordinator.deriveCapabilitiesLocked()
			if coordinator.state.CanToggle != test.canToggle {
				t.Fatalf(
					"CanToggle = %v, want %v for state %+v",
					coordinator.state.CanToggle,
					test.canToggle,
					coordinator.state,
				)
			}
		})
	}
}

func TestCompressionCheckingUsesCurrentEnabledTarget(t *testing.T) {
	coordinator := newCompressionCoordinator(New())
	coordinator.state.Enabled = true
	coordinator.state.Status = "idle"
	coordinator.state.TargetEnabled = nil

	coordinator.resetCheckingLocked()
	coordinator.deriveCapabilitiesLocked()

	state := coordinator.state
	if state.Status != "checking" || state.TargetEnabled == nil || !*state.TargetEnabled || !state.CanToggle {
		t.Fatalf("checking state = %+v", state)
	}
}

func TestCompressionToggleOffCancelsActiveEnableAndRestores(t *testing.T) {
	ctx := context.Background()
	settings, err := setting.Open(ctx, filepath.Join(t.TempDir(), "compression.db"))
	if err != nil {
		t.Fatal(err)
	}
	importers := &cancelableCompressionImporterSource{
		started: make(chan struct{}), canceled: make(chan struct{}),
	}
	m := NewWithOptions(Options{Settings: settings, XXMI: importers})
	m.UseClient(settings.Client())
	t.Cleanup(func() {
		_ = m.ServiceShutdown()
		_ = settings.Close()
	})
	if err := m.compression.loadState(ctx); err != nil {
		t.Fatal(err)
	}
	m.compression.mu.Lock()
	m.compression.state.Status = "idle"
	m.compression.deriveCapabilitiesLocked()
	m.compression.mu.Unlock()

	if _, err := m.SetCompressionEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-importers.started:
	case <-time.After(2 * time.Second):
		t.Fatal("compression did not start")
	}
	persistedDuringWork, err := settings.GetCompressionEnabled(ctx)
	if err != nil || !persistedDuringWork {
		t.Fatalf("desired setting was not persisted before reconciliation: enabled=%v err=%v", persistedDuringWork, err)
	}
	state, err := m.GetCompressionState(ctx)
	if err != nil || state.TargetEnabled == nil || !*state.TargetEnabled || !state.CanToggle {
		t.Fatalf("active compression state = %+v, err=%v", state, err)
	}

	toggleDone := make(chan error, 1)
	go func() {
		_, err := m.SetCompressionEnabled(ctx, false)
		toggleDone <- err
	}()
	select {
	case err := <-toggleDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("toggle off deadlocked while waiting for compression cancellation")
	}
	select {
	case <-importers.canceled:
	default:
		t.Fatal("active compression context was not canceled")
	}

	waitForCompression(t, m.compression)
	state, err = m.GetCompressionState(ctx)
	if err != nil || state.Enabled || state.Status != "idle" || state.TargetEnabled != nil || state.Error != "" {
		t.Fatalf("restored compression state = %+v, err=%v", state, err)
	}
	persisted, err := settings.GetCompressionEnabled(ctx)
	if err != nil || persisted {
		t.Fatalf("persisted enabled = %v, err=%v", persisted, err)
	}
}

func TestStartCompressionDeletesObsoleteStateInOneCleanup(t *testing.T) {
	ctx := context.Background()
	settings, err := setting.Open(ctx, filepath.Join(t.TempDir(), "compression.db"))
	if err != nil {
		t.Fatal(err)
	}
	client := settings.Client()
	for _, key := range []string{
		legacyCompressionTransitionKey,
		legacyCompressionRootsKey,
		legacyCompressionLedgerPrefix + "first",
		legacyCompressionLedgerPrefix + "second",
		"unrelated",
	} {
		if err := client.AppState.Upsert(ctx, key, "value", time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	m := NewWithOptions(Options{Settings: settings})
	m.UseClient(client)
	t.Cleanup(func() {
		_ = m.ServiceShutdown()
		_ = settings.Close()
	})
	if err := m.StartCompression(ctx); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		legacyCompressionTransitionKey,
		legacyCompressionRootsKey,
		legacyCompressionLedgerPrefix + "first",
		legacyCompressionLedgerPrefix + "second",
	} {
		value, err := client.AppState.GetValue(ctx, key)
		if err != nil || value != nil {
			t.Fatalf("obsolete state %q = %v, err=%v", key, value, err)
		}
	}
	value, err := client.AppState.GetValue(ctx, "unrelated")
	if err != nil || value == nil {
		t.Fatalf("unrelated state = %v, err=%v", value, err)
	}
}

func TestCompressionToggleOffResumesEnableWhenSettingSaveFails(t *testing.T) {
	ctx := context.Background()
	settings, err := setting.Open(ctx, filepath.Join(t.TempDir(), "compression.db"))
	if err != nil {
		t.Fatal(err)
	}
	importers := &cancelableCompressionImporterSource{
		started: make(chan struct{}), canceled: make(chan struct{}),
	}
	wantErr := errors.New("save desired state")
	failingSettings := &failingDisableCompressionSettings{Setting: settings, err: wantErr}
	m := NewWithOptions(Options{Settings: failingSettings, XXMI: importers})
	m.UseClient(settings.Client())
	t.Cleanup(func() {
		_ = m.ServiceShutdown()
		_ = settings.Close()
	})
	if err := m.compression.loadState(ctx); err != nil {
		t.Fatal(err)
	}
	m.compression.mu.Lock()
	m.compression.state.Status = "idle"
	m.compression.deriveCapabilitiesLocked()
	m.compression.mu.Unlock()

	if _, err := m.SetCompressionEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-importers.started:
	case <-time.After(2 * time.Second):
		t.Fatal("compression did not start")
	}
	if _, err := m.SetCompressionEnabled(ctx, false); !errors.Is(err, wantErr) {
		t.Fatalf("toggle off error = %v", err)
	}
	select {
	case <-importers.canceled:
	default:
		t.Fatal("active compression context was not canceled")
	}
	waitForCompression(t, m.compression)
	state, err := m.GetCompressionState(ctx)
	if err != nil || !state.Enabled || state.Status != "idle" || state.TargetEnabled != nil || state.Error != "" {
		t.Fatalf("resumed compression state = %+v, err=%v", state, err)
	}
	persisted, err := settings.GetCompressionEnabled(ctx)
	if err != nil || !persisted {
		t.Fatalf("persisted enabled = %v, err=%v", persisted, err)
	}
}

func TestStartCompressionPublishesLoadFailure(t *testing.T) {
	ctx := context.Background()
	settings, err := setting.Open(ctx, filepath.Join(t.TempDir(), "compression.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = settings.Close() })
	wantErr := errors.New("load compression settings")
	var published []CompressionState
	m := NewWithOptions(Options{
		Settings: &failingCompressionSettings{Setting: settings, err: wantErr},
		EventEmit: func(name string, data ...any) {
			if name == compressionEvent {
				published = append(published, data[0].(CompressionState))
			}
		},
	})

	if err := m.StartCompression(ctx); !errors.Is(err, wantErr) {
		t.Fatalf("StartCompression error = %v", err)
	}
	if len(published) != 1 {
		t.Fatalf("published states = %d, want 1", len(published))
	}
	if got := published[0]; got.Status != "error" || got.Error != "MOD_COMPRESSION_FAILED" {
		t.Fatalf("published failure state = %+v", got)
	}
}

func TestCompressionProgressThrottlesEventsWithoutDroppingCounters(t *testing.T) {
	var published []CompressionState
	m := NewWithOptions(Options{EventEmit: func(name string, data ...any) {
		if name == compressionEvent {
			published = append(published, data[0].(CompressionState))
		}
	}})
	c := m.compression
	c.resetProgress("compressing", true, "zstd", 4)
	c.progress("first.bin", 10, false)
	c.progress("second.bin", 20, true)

	if len(published) != 1 {
		t.Fatalf("events inside throttle interval = %d, want initial state only", len(published))
	}
	if got := c.snapshot(); got.ProcessedFiles != 2 || got.ProcessedBytes != 30 || got.CurrentFileName != "second.bin" {
		t.Fatalf("internal progress = %+v", got)
	}
	c.mu.Lock()
	c.lastProgressEmit = time.Now().Add(-compressionProgressEvery)
	c.mu.Unlock()
	c.progress("third.bin", 30, false)
	if len(published) != 2 {
		t.Fatalf("events after throttle interval = %d, want 2", len(published))
	}
	if got := published[1]; got.ProcessedFiles != 3 || got.ProcessedBytes != 60 || got.CurrentFileName != "third.bin" {
		t.Fatalf("published progress = %+v", got)
	}
}

func TestCompressionConfigRejectsConcurrentToggle(t *testing.T) {
	ctx := context.Background()
	settings, err := setting.Open(ctx, filepath.Join(t.TempDir(), "compression.db"))
	if err != nil {
		t.Fatal(err)
	}
	blocking := &blockingCompressionSettings{
		Setting: settings, started: make(chan struct{}), release: make(chan struct{}),
	}
	m := NewWithOptions(Options{Settings: blocking})
	m.UseClient(settings.Client())
	t.Cleanup(func() { _ = settings.Close() })
	if err := m.compression.loadState(ctx); err != nil {
		t.Fatal(err)
	}
	m.compression.mu.Lock()
	m.compression.state.Status = "idle"
	m.compression.deriveCapabilitiesLocked()
	m.compression.mu.Unlock()

	configDone := make(chan error, 1)
	go func() {
		_, err := m.SetCompressionConfig(ctx, CompressionConfig{Method: "zstd", ThresholdMiB: 4})
		configDone <- err
	}()
	<-blocking.started
	if _, err := m.SetCompressionEnabled(ctx, true); err == nil || err.Error() != "COMPRESSION_TOGGLE_LOCKED" {
		t.Fatalf("concurrent toggle error = %v", err)
	}
	close(blocking.release)
	if err := <-configDone; err != nil {
		t.Fatal(err)
	}
	method, err := settings.GetCompressionMethod(ctx)
	if err != nil || method != "zstd" {
		t.Fatalf("method = %q, err=%v", method, err)
	}
}

func TestCompressionConfigCanRetryAfterSaveFailure(t *testing.T) {
	ctx := context.Background()
	settings, err := setting.Open(ctx, filepath.Join(t.TempDir(), "compression.db"))
	if err != nil {
		t.Fatal(err)
	}
	retryable := &retryableCompressionSettings{
		Setting: settings, err: errors.New("temporary config failure"), failures: 1,
	}
	m := NewWithOptions(Options{Settings: retryable})
	m.UseClient(settings.Client())
	t.Cleanup(func() { _ = settings.Close() })
	if err := m.compression.loadState(ctx); err != nil {
		t.Fatal(err)
	}
	m.compression.mu.Lock()
	m.compression.state.Status = "idle"
	m.compression.deriveCapabilitiesLocked()
	m.compression.mu.Unlock()

	state, err := m.SetCompressionConfig(ctx, CompressionConfig{Method: "zstd", ThresholdMiB: 4})
	if err == nil || err.Error() != "MOD_COMPRESSION_CONFIG_FAILED" {
		t.Fatalf("first config error = %v", err)
	}
	if state.Status != "error" || !state.CanConfigure {
		t.Fatalf("failed config state = %+v", state)
	}
	state, err = m.SetCompressionConfig(ctx, CompressionConfig{Method: "zstd", ThresholdMiB: 4})
	if err != nil || state.Status != "idle" || state.Method != "zstd" || state.ThresholdMiB != 4 {
		t.Fatalf("retried config state = %+v, err=%v", state, err)
	}
}

func TestCompressionScopesMergeAndFullWorkDominates(t *testing.T) {
	scopes := map[string]struct{}{}
	root := filepath.Join(`C:\`, "Mods")
	first := filepath.Join(root, "First")
	addCompressionScope(scopes, filepath.Join(first, "nested"))
	addCompressionScope(scopes, first)
	addCompressionScope(scopes, filepath.Join(root, "Second"))
	if len(scopes) != 2 {
		t.Fatalf("scopes = %v", scopes)
	}
	if _, ok := scopes[strings.ToLower(first)]; !ok {
		t.Fatalf("parent scope was not retained: %v", scopes)
	}

	c := newCompressionCoordinator(New())
	c.pendingScopes = scopes
	c.pendingFull = true
	work := c.takePendingLocked()
	if !work.full || len(work.scopes) != 2 || c.pendingFull || len(c.pendingScopes) != 0 {
		t.Fatalf("work=%+v pendingFull=%v pendingScopes=%v", work, c.pendingFull, c.pendingScopes)
	}
}

func TestCompressionDeclinedFilesForgetOnlyFilesMissingFromScannedRoots(t *testing.T) {
	base := t.TempDir()
	scanned := filepath.Join(base, "Mods", "Character")
	kept := compressionFile{path: filepath.Join(scanned, "Mod", "README.txt"), size: 9000}
	removed := compressionFile{path: filepath.Join(scanned, "Deleted", "README.txt"), size: 9000}
	outside := compressionFile{path: filepath.Join(base, "Mods", "Other", "README.txt"), size: 9000}
	declined := compressionDeclinedFiles{}
	for _, file := range []compressionFile{kept, removed, outside} {
		declined.add(file)
	}

	declined.retain([]string{strings.ToUpper(scanned)}, []compressionFile{kept})

	if !declined.contains(kept) || declined.contains(removed) || !declined.contains(outside) {
		t.Fatalf("declined = %v", slices.Collect(maps.Keys(declined.files)))
	}
}

func TestCompressionSelfChangeExpires(t *testing.T) {
	c := newCompressionCoordinator(New())
	path := filepath.Join(t.TempDir(), "payload.bin")
	c.markSelfChanges(path)
	if !c.isSelfChange(path) {
		t.Fatal("fresh self change was not filtered")
	}
	c.selfChangeMu.Lock()
	c.selfChanges[strings.ToLower(filepath.Clean(path))] = time.Now().Add(-time.Second)
	c.selfChangeMu.Unlock()
	if c.isSelfChange(path) {
		t.Fatal("expired self change remained filtered")
	}
}

func TestZstdTempsDoNotRestartWatcher(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	importer := filepath.Join(base, "Importer")
	folder := filepath.Join(importer, "Mods", "DISABLED Watched")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, "payload.bin")
	if err := os.WriteFile(path, bytes.Repeat([]byte("watcher-zstd"), 16*1024), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := compressZstdFile(ctx, path, ignoreCompressionMutations); err != nil {
		t.Fatal(err)
	}
	settings, err := setting.Open(ctx, filepath.Join(base, "compression.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.SetCompressionConfig(ctx, "zstd", 1); err != nil {
		t.Fatal(err)
	}
	if err := settings.SetCompressionEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	m := NewWithOptions(Options{
		Settings: settings,
		XXMI:     compressionImporterSource{{Key: "A", ImporterFolder: importer}},
	})
	m.UseClient(settings.Client())
	t.Cleanup(func() {
		_ = m.ServiceShutdown()
		_ = settings.Close()
	})
	if err := m.StartCompression(ctx); err != nil {
		t.Fatal(err)
	}
	waitForCompression(t, m.compression)
	time.Sleep(compressionWatchDebounce + 300*time.Millisecond)
	m.compression.mu.Lock()
	running := m.compression.running
	pending := m.compression.pendingFull || len(m.compression.pendingScopes) > 0 || m.compression.debounceTimer != nil
	m.compression.mu.Unlock()
	if running || pending {
		t.Fatalf("validation restarted watcher: running=%v pending=%v", running, pending)
	}
}

type externalCompressionImporterSource struct {
	settings       *setting.Setting
	importerFolder string
}

func (s externalCompressionImporterSource) GetEnabledImporters(ctx context.Context) ([]xxmi.EnabledImporter, error) {
	stored, err := s.settings.Client().Settings.GetValue(ctx, "xxmi.disabledImporters")
	if err != nil {
		return nil, err
	}
	var disabled []string
	if stored != nil {
		if err := json.Unmarshal([]byte(*stored), &disabled); err != nil {
			return nil, err
		}
	}
	if slices.Contains(disabled, "GIMI") {
		return nil, nil
	}
	return []xxmi.EnabledImporter{{Key: "GIMI", ImporterFolder: s.importerFolder}}, nil
}

func TestExternalImporterEnableRefreshesCompression(t *testing.T) {
	ctx := t.Context()
	base := t.TempDir()
	importer := filepath.Join(base, "GIMI")
	folder := filepath.Join(importer, "Mods", "DISABLED Watched")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	settings, err := setting.Open(ctx, filepath.Join(base, "compression.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.SetCompressionConfig(ctx, "zstd", 1); err != nil {
		t.Fatal(err)
	}
	if err := settings.SetCompressionEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	service := xxmi.New()
	data, err := appdata.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service.UseAppData(data)
	service.UseClient(settings.Client())
	if err := service.SetExternalImporterEnabled(ctx, "GIMI", false); err != nil {
		t.Fatal(err)
	}
	m := NewWithOptions(Options{
		Settings: settings,
		XXMI:     externalCompressionImporterSource{settings: settings, importerFolder: importer},
	})
	m.UseClient(settings.Client())
	service.UseImportersChanged(m.RefreshCompressionImporters)
	t.Cleanup(func() {
		_ = m.ServiceShutdown()
		_ = settings.Close()
	})
	if err := m.StartCompression(ctx); err != nil {
		t.Fatal(err)
	}
	waitForCompression(t, m.compression)

	payload := bytes.Repeat([]byte("reenabled-importer"), 128*1024)
	existing := filepath.Join(folder, "existing.bin")
	if err := os.WriteFile(existing, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := service.SetExternalImporterEnabled(ctx, "GIMI", true); err != nil {
		t.Fatal(err)
	}
	waitForCompression(t, m.compression)
	if _, err := os.Stat(existing + managedZstdExtension); err != nil {
		t.Fatalf("re-enabled importer's existing file was not compressed: %v", err)
	}

	added := filepath.Join(folder, "added.bin")
	if err := os.WriteFile(added, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(added + managedZstdExtension); err == nil {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("re-enabled importer's new file was not compressed by the watcher")
}

func TestCompressionWatcherMergesMultipleModScopes(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	importer := filepath.Join(base, "Importer")
	modsRoot := filepath.Join(importer, "Mods")
	folders := []string{
		filepath.Join(modsRoot, "DISABLED First"),
		filepath.Join(modsRoot, "DISABLED Second"),
	}
	for _, folder := range folders {
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	settings, err := setting.Open(ctx, filepath.Join(base, "compression.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.SetCompressionConfig(ctx, "zstd", 1); err != nil {
		t.Fatal(err)
	}
	if err := settings.SetCompressionEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	m := NewWithOptions(Options{
		Settings: settings,
		XXMI:     compressionImporterSource{{Key: "A", ImporterFolder: importer}},
	})
	m.UseClient(settings.Client())
	t.Cleanup(func() {
		_ = m.ServiceShutdown()
		_ = settings.Close()
	})
	if err := m.StartCompression(ctx); err != nil {
		t.Fatal(err)
	}
	waitForCompression(t, m.compression)

	wwmi := "WWMI"
	locked := filepath.Join(base, wwmi, "Mods")
	if err := os.MkdirAll(locked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := m.client.GamePaths.Insert(
		ctx,
		db.GamePathRow{Game: "Wuwa", Importer: &wwmi, ModFolderPath: locked},
	); err != nil {
		t.Fatal(err)
	}
	lockModDirectory(t, locked)
	m.WatchWuwaMods(ctx, func(string) {})

	for _, folder := range folders {
		if err := os.WriteFile(
			filepath.Join(folder, "payload.bin"),
			bytes.Repeat([]byte("scope"), 256*1024),
			0o644,
		); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		complete := true
		for _, folder := range folders {
			if _, err := os.Stat(filepath.Join(folder, "payload.bin"+managedZstdExtension)); err != nil {
				complete = false
				break
			}
		}
		if complete {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("watcher did not process every changed mod scope")
}

type blockingReconcileImporterSource struct {
	inner   compressionImporterSource
	mu      sync.Mutex
	calls   int
	once    sync.Once
	started chan struct{}
	release chan struct{}
}

// GetEnabledImporters lets the first call (watcher setup) through and blocks
// the second one (the reconcile pass) until the test releases it.
func (s *blockingReconcileImporterSource) GetEnabledImporters(
	ctx context.Context,
) ([]xxmi.EnabledImporter, error) {
	s.mu.Lock()
	s.calls++
	blocking := s.calls > 1
	s.mu.Unlock()
	if !blocking {
		return s.inner.GetEnabledImporters(ctx)
	}
	s.once.Do(func() { close(s.started) })
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.release:
	}
	return s.inner.GetEnabledImporters(ctx)
}

func TestWaitCompressionPassWaitsForInitialReconcile(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	settings, err := setting.Open(ctx, filepath.Join(base, "compression.db"))
	if err != nil {
		t.Fatal(err)
	}
	importer := filepath.Join(base, "Importer")
	if err := os.MkdirAll(filepath.Join(importer, "Mods"), 0o755); err != nil {
		t.Fatal(err)
	}
	source := &blockingReconcileImporterSource{
		inner:   compressionImporterSource{{Key: "A", ImporterFolder: importer}},
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	m := NewWithOptions(Options{Settings: settings, XXMI: source})
	m.UseClient(settings.Client())
	t.Cleanup(func() {
		_ = m.ServiceShutdown()
		_ = settings.Close()
	})
	if err := m.StartCompression(ctx); err != nil {
		t.Fatal(err)
	}
	awaitZstdSignal(t, source.started)

	waited := make(chan error, 1)
	go func() { waited <- m.WaitCompressionPass(ctx) }()
	select {
	case err := <-waited:
		t.Fatalf("wait returned before reconciliation finished: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := m.WaitCompressionPass(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait with canceled context = %v", err)
	}
	close(source.release)
	if err := awaitZstdResult(t, waited); err != nil {
		t.Fatal(err)
	}
	if state := m.compression.snapshot(); state.Status != "idle" {
		t.Fatalf("state = %+v", state)
	}
}

func waitForCompression(t *testing.T, coordinator *compressionCoordinator) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		coordinator.mu.Lock()
		running, done := coordinator.running, coordinator.done
		coordinator.mu.Unlock()
		if !running {
			return
		}
		select {
		case <-done:
		case <-time.After(10 * time.Millisecond):
		}
	}
	coordinator.mu.Lock()
	state, pendingFull, pendingScopes := coordinator.state, coordinator.pendingFull, maps.Clone(
		coordinator.pendingScopes,
	)
	coordinator.mu.Unlock()
	t.Fatalf(
		"compression worker did not stop: state=%+v pendingFull=%v pendingScopes=%v",
		state,
		pendingFull,
		pendingScopes,
	)
}

func TestMarkSelfChangesReusesExpiryTimer(t *testing.T) {
	coordinator := newCompressionCoordinator(nil)
	coordinator.markSelfChanges(`C:\mods\first.bin`)
	coordinator.selfChangeMu.Lock()
	firstTimer := coordinator.selfChangeTimer
	firstGeneration := coordinator.selfChangeGeneration
	coordinator.selfChangeMu.Unlock()

	coordinator.markSelfChanges(`C:\mods\second.bin`)
	coordinator.selfChangeMu.Lock()
	secondTimer := coordinator.selfChangeTimer
	secondGeneration := coordinator.selfChangeGeneration
	if coordinator.selfChangeTimer != nil {
		coordinator.selfChangeTimer.Stop()
		coordinator.selfChangeTimer = nil
	}
	coordinator.selfChangeMu.Unlock()

	if firstTimer == nil || firstTimer != secondTimer {
		t.Fatal("self-change timer was replaced for a later expiration")
	}
	if firstGeneration != secondGeneration {
		t.Fatalf("timer generation changed from %d to %d", firstGeneration, secondGeneration)
	}
}

func TestPreemptedCompressionRunQueuesItsWorkAgain(t *testing.T) {
	c := New().compression
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errCompressionPreempted)
	c.running = true

	c.run(ctx, make(chan struct{}), compressionWork{full: true})

	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.pendingFull {
		t.Fatal("preempted full pass was dropped")
	}
}
