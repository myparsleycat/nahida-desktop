package fixer4001

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/samber/lo"

	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/pepad"
	"nahida.live/desktop/internal/platform"
)

type toolsRoundTripFunc func(*http.Request) (*http.Response, error)

func (f toolsRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestPEDiversifierInProcessContract(t *testing.T) {
	root := t.TempDir()
	input, output := filepath.Join(root, "input.dll"), filepath.Join(root, "output.dll")
	if err := os.WriteFile(input, pepad.MinimalDLL(pepad.RetThenInt3Padding(64)), 0o600); err != nil {
		t.Fatal(err)
	}
	service := New()
	report, err := service.runPEDiversifier(context.Background(), input, output)
	if err != nil {
		t.Fatal(err)
	}
	if report.DiscoveredRegions == 0 || report.ModifiedRegions == 0 || len(report.Patches) == 0 ||
		report.OutputSHA256 == nil {
		t.Fatalf("report = %#v", report)
	}
	outputHash, err := hashFile(output)
	if err != nil || outputHash != *report.OutputSHA256 || outputHash == report.InputSHA256 {
		t.Fatalf("output hash/report = %q, %#v, %v", outputHash, report, err)
	}
}

func TestFourThousandOneFixerReleaseCacheFiltersAndCaches(t *testing.T) {
	var requests atomic.Int32
	httpClient := &http.Client{Transport: toolsRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		requests.Add(1)
		if request.URL.Path != "/repos/SpectrumQT/XXMI-Libs-Package/releases" {
			t.Fatalf("URL = %s", request.URL)
		}
		if !strings.Contains(request.Header.Get("User-Agent"), "Chrome/138.0.0.0") {
			t.Fatalf("User-Agent = %q", request.Header.Get("User-Agent"))
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     make(http.Header),
			Body: io.NopCloser(
				strings.NewReader(
					`[{"tag_name":"v2"},{"tag_name":"v3-rc.1","prerelease":true},{"tag_name":"main"},{"tag_name":"v1"}]`,
				),
			),
			Request: request,
		}, nil
	})}
	service := NewWithOptions(
		Options{
			HTTP: infra.NewClientWithOptions(infra.ClientOptions{HTTPClient: httpClient, Status: infra.BackendOnline}),
		},
	)
	for range 2 {
		got, err := service.FourThousandOneFixerGetProviderReleases(context.Background(), "SpectrumQT")
		if err != nil || strings.Join(got, ",") != "v2,v1" {
			t.Fatalf("releases = %v, %v", got, err)
		}
	}
	// The refresh cooldown itself is covered by the github package.
	if err := service.FourThousandOneFixerUpdateReleases(context.Background()); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 1 {
		t.Fatalf("refresh inside cooldown refetched: %d", requests.Load())
	}
	if _, err := service.FourThousandOneFixerGetProviderReleases(context.Background(), "../evil"); err == nil ||
		err.Error() != "invalid GitHub provider" {
		t.Fatalf("invalid provider err = %v", err)
	}
}

func TestFourThousandOneFixerReleaseCacheDeduplicatesInFlightFetch(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var requests atomic.Int32
	httpClient := &http.Client{Transport: toolsRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		if requests.Add(1) == 1 {
			close(started)
		}
		<-release
		return &http.Response{
			StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(`[{"tag_name":"v1"}]`)), Request: request,
		}, nil
	})}
	service := NewWithOptions(
		Options{
			HTTP: infra.NewClientWithOptions(infra.ClientOptions{HTTPClient: httpClient, Status: infra.BackendOnline}),
		},
	)
	results := make(chan error, 2)
	go func() {
		_, err := service.FourThousandOneFixerGetProviderReleases(context.Background(), "SpectrumQT")
		results <- err
	}()
	<-started
	go func() {
		_, err := service.FourThousandOneFixerGetProviderReleases(context.Background(), "SpectrumQT")
		results <- err
	}()
	close(release)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1", requests.Load())
	}
}

func TestFourThousandOneFixerBuildErrorClassification(t *testing.T) {
	service := New()
	result := service.failed4001Build(errors.New(`pch.h(1,10): error C1083: 'windows.h'`))
	if !strings.Contains(*result.ErrorMessage, "windows.h") ||
		service.FourThousandOneFixerGetState().Progress != "XXMI_ERR_SDK_NOT_FOUND" {
		t.Fatalf("SDK error result = %#v, state = %#v", result, service.FourThousandOneFixerGetState())
	}

	service.failed4001Build(errors.New(`pch.h(1,10): error C1083: 'project.h'`))
	if got := service.FourThousandOneFixerGetState().Progress; got != "XXMI_ERR_BUILD_FAILED" {
		t.Fatalf("project error code = %q", got)
	}
}

func TestFourThousandOneFixerInstallErrorClassification(t *testing.T) {
	service := New()
	service.failed4001Install(syscall.Errno(32), filepath.Join(t.TempDir(), targetD3D11DLL), "XXMI_ERR_BUILD_FAILED")
	if got := service.FourThousandOneFixerGetState().Progress; got != "XXMI_ERR_DLL_IN_USE" {
		t.Fatalf("sharing violation code = %q", got)
	}
	service.failed4001Install(
		elevatedFileCopyError{err: errors.New("elevated failed")},
		"target",
		"XXMI_ERR_BUILD_FAILED",
	)
	if got := service.FourThousandOneFixerGetState().Progress; got != "XXMI_ERR_ELEVATION_FAILED" {
		t.Fatalf("elevated code = %q", got)
	}
	service.failed4001Install(errors.New("copy failed"), "target", "XXMI_ERR_BUILD_FAILED")
	if got := service.FourThousandOneFixerGetState().Progress; got != "XXMI_ERR_BUILD_FAILED" {
		t.Fatalf("fallback code = %q", got)
	}
}

type fakePEDiversifier struct {
	noCandidates bool
}

func (f fakePEDiversifier) Diversify(_ context.Context, input, output string) (PEDiversificationReport, error) {
	before, err := os.ReadFile(input)
	if err != nil {
		return PEDiversificationReport{}, err
	}
	inputHash, err := hashFile(input)
	if err != nil {
		return PEDiversificationReport{}, err
	}
	if f.noCandidates {
		return PEDiversificationReport{InputSHA256: inputHash}, nil
	}
	after := append(append([]byte(nil), before...), byte(0xcc))
	if err := os.WriteFile(output, after, 0o600); err != nil {
		return PEDiversificationReport{}, err
	}
	outputHash, err := hashFile(output)
	if err != nil {
		return PEDiversificationReport{}, err
	}
	return PEDiversificationReport{
		DiscoveredRegions: 1, ModifiedRegions: 1, InputSHA256: inputHash,
		OutputSHA256: lo.ToPtr(outputHash), Patches: []PEDiversifierPatch{{CandidateID: 0}},
	}, nil
}

func TestFourThousandOneFixerDiversifiesAndRestoresThroughNativeBoundary(t *testing.T) {
	ctx := context.Background()
	client := openToolsTestDB(t)
	importerPath := t.TempDir()
	target := filepath.Join(importerPath, targetD3D11DLL)
	original := []byte("original PE fixture")
	if err := os.WriteFile(target, original, 0o600); err != nil {
		t.Fatal(err)
	}
	service := NewWithOptions(Options{PEDiversifier: fakePEDiversifier{}})
	service.UseClient(client)
	result := service.FourThousandOneFixerDiversifyDllPadding(
		ctx,
		Fixer4001ImporterInput{ImporterKey: "GIMI", ImporterPath: &importerPath},
	)
	if !result.Success || result.BackupPath == nil {
		t.Fatalf("diversify result = %#v", result)
	}
	diversified, err := os.ReadFile(target)
	if err != nil || string(diversified) != string(append(append([]byte(nil), original...), 0xcc)) {
		t.Fatalf("diversified target = %q, %v", diversified, err)
	}
	backup, err := os.ReadFile(*result.BackupPath)
	if err != nil || string(backup) != string(original) {
		t.Fatalf("backup = %q, %v", backup, err)
	}
	state, err := service.FourThousandOneFixerGetDiversificationState(Fixer4001PathInput{ImporterPath: &importerPath})
	if err != nil || !state.HasBackup || state.BackupPath == nil || *state.BackupPath != *result.BackupPath {
		t.Fatalf("diversification state = %#v, %v", state, err)
	}
	restored := service.FourThousandOneFixerRestoreDiversifiedDll(ctx, Fixer4001PathInput{ImporterPath: &importerPath})
	if !restored.Success {
		t.Fatalf("restore result = %#v", restored)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != string(original) {
		t.Fatalf("restored target = %q, %v", got, err)
	}
}

func TestFourThousandOneFixerDiversifierNoCandidates(t *testing.T) {
	t.Parallel()
	importerPath := t.TempDir()
	if err := os.WriteFile(filepath.Join(importerPath, targetD3D11DLL), []byte("PE"), 0o600); err != nil {
		t.Fatal(err)
	}
	service := NewWithOptions(Options{PEDiversifier: fakePEDiversifier{noCandidates: true}})
	result := service.FourThousandOneFixerDiversifyDllPadding(
		context.Background(),
		Fixer4001ImporterInput{ImporterPath: &importerPath},
	)
	if result.Success || service.FourThousandOneFixerGetState().Progress != "XXMI_ERR_OBFUSCATE_NO_CANDIDATES" {
		t.Fatalf("result/state = %#v / %#v", result, service.FourThousandOneFixerGetState())
	}
}

func TestFourThousandOneFixerDiversifyRejectsExistingBackup(t *testing.T) {
	importerPath := t.TempDir()
	target := filepath.Join(importerPath, targetD3D11DLL)
	current := []byte("already diversified")
	if err := os.WriteFile(target, current, 0o600); err != nil {
		t.Fatal(err)
	}
	hash, err := hashFile(target)
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(importerPath, diversifierBackupPre+hash[:7]+"-1234.bak")
	if err := os.WriteFile(backup, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}

	service := NewWithOptions(Options{PEDiversifier: fakePEDiversifier{}})
	result := service.FourThousandOneFixerDiversifyDllPadding(
		context.Background(),
		Fixer4001ImporterInput{ImporterPath: &importerPath},
	)
	if result.Success || result.BackupPath == nil || *result.BackupPath != backup {
		t.Fatalf("diversify result = %#v", result)
	}
	if state := service.FourThousandOneFixerGetState(); state.Progress != "XXMI_OBFUSCATE_BACKUP_EXISTS" {
		t.Fatalf("diversify state = %#v", state)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != string(current) {
		t.Fatalf("target = %q, %v", got, err)
	}
	entries, err := filepath.Glob(filepath.Join(importerPath, diversifierBackupPre+"*.bak"))
	if err != nil || len(entries) != 1 || entries[0] != backup {
		t.Fatalf("backups = %#v, %v", entries, err)
	}
}

func TestFourThousandOneFixerBackupStateAndRestore(t *testing.T) {
	ctx := context.Background()
	client := openToolsTestDB(t)
	importerPath := t.TempDir()
	target := filepath.Join(importerPath, targetD3D11DLL)
	diversified := []byte("diversified-dll")
	original := []byte("original-dll")
	if err := os.WriteFile(target, diversified, 0o600); err != nil {
		t.Fatal(err)
	}
	hash, err := hashFile(target)
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(importerPath, diversifierBackupPre+hash[:7]+"-1234.bak")
	if err := os.WriteFile(backup, original, 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var progress []Fixer4001ProgressEvent
	var terminalState *Fixer4001State
	var service *Service
	service = NewWithOptions(Options{
		FS: platform.NewFS(),
		EventEmit: func(name string, data ...any) {
			if name == fixer4001Event && len(data) == 1 {
				if event, ok := data[0].(Fixer4001ProgressEvent); ok {
					mu.Lock()
					progress = append(progress, event)
					if event.Code == "XXMI_RESTORE_SUCCESS" {
						state := service.FourThousandOneFixerGetState()
						terminalState = &state
					}
					mu.Unlock()
				}
			}
		},
	})
	service.UseClient(client)
	state, err := service.FourThousandOneFixerGetDiversificationState(Fixer4001PathInput{ImporterPath: &importerPath})
	if err != nil || !state.HasBackup || state.BackupPath == nil || *state.BackupPath != backup {
		t.Fatalf("diversification state = %#v, %v", state, err)
	}
	result := service.FourThousandOneFixerRestoreDiversifiedDll(ctx, Fixer4001PathInput{ImporterPath: &importerPath})
	if !result.Success || result.BackupPath == nil || *result.BackupPath != backup {
		t.Fatalf("restore result = %#v", result)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != string(original) {
		t.Fatalf("restored target = %q, %v", got, err)
	}
	if _, err := os.Stat(backup); !os.IsNotExist(err) {
		t.Fatalf("backup remains after restore: %v", err)
	}
	stateAfter := service.FourThousandOneFixerGetState()
	if stateAfter.IsBuilding || stateAfter.ActiveTask != nil || stateAfter.Progress != "XXMI_RESTORE_SUCCESS" {
		t.Fatalf("state after restore = %#v", stateAfter)
	}
	if terminalState == nil || terminalState.IsBuilding || terminalState.ActiveTask != nil {
		t.Fatalf("state when restore completion was emitted = %#v", terminalState)
	}
	if len(progress) < 3 || progress[len(progress)-1].Code != "XXMI_RESTORE_SUCCESS" {
		t.Fatalf("progress = %#v", progress)
	}
}

func TestFourThousandOneFixerDiversifiesProtectedDllWithOnePrompt(t *testing.T) {
	t.Parallel()

	declined := errors.New("the operation was canceled by the user")
	refused := errors.New("target is not a regular file")
	lost := errors.New("read elevated helper response: i/o timeout")
	for _, test := range []struct {
		name     string
		helper   recordingElevatedFiles
		success  bool
		wantOps  []string
		released int
		// replaced is a target the helper replaced although the request was reported as failed.
		replaced bool
	}{
		{name: "approved", success: true, wantOps: []string{"copy backup", "copy target"}, released: 1},
		{name: "declined", helper: recordingElevatedFiles{acquireErr: declined}},
		{
			name: "helper failure", helper: recordingElevatedFiles{applyErr: refused},
			wantOps: []string{"copy backup", "copy target", "remove backup"}, released: 1,
		},
		{
			name: "response lost", helper: recordingElevatedFiles{applies: true, applyErr: lost},
			wantOps: []string{"copy backup", "copy target"}, released: 1, replaced: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			importerPath := t.TempDir()
			target := filepath.Join(importerPath, targetD3D11DLL)
			original := "original PE fixture"
			if err := os.WriteFile(target, []byte(original), 0o600); err != nil {
				t.Fatal(err)
			}
			makeReadOnly(t, target)

			helper := test.helper
			service := NewWithOptions(Options{PEDiversifier: fakePEDiversifier{}, Elevated: &helper})
			result := service.FourThousandOneFixerDiversifyDllPadding(
				t.Context(),
				Fixer4001ImporterInput{ImporterPath: &importerPath},
			)
			if result.Success != test.success {
				t.Fatalf("diversify result = %#v", result)
			}

			// The backup gets a timestamped name, so operations are compared by the file they touch.
			ops := make([]string, 0, len(helper.ops))
			for _, op := range helper.ops {
				file := "target"
				if op.Target != target {
					file = "backup"
					if !strings.HasPrefix(op.Target, filepath.Join(importerPath, diversifierBackupPre)) {
						t.Fatalf("unexpected helper target %q", op.Target)
					}
				}
				ops = append(ops, string(op.Kind)+" "+file)
			}
			if !slices.Equal(ops, test.wantOps) {
				t.Fatalf("helper operations = %q, want %q", ops, test.wantOps)
			}
			if helper.acquires != 1 || helper.releases != test.released {
				t.Fatalf(
					"acquires = %d, releases = %d; want one prompt for the action",
					helper.acquires,
					helper.releases,
				)
			}
			wantTarget := original
			if test.replaced {
				wantTarget = original + "\xcc"
			}
			if got, err := os.ReadFile(target); err != nil || string(got) != wantTarget {
				t.Fatalf("target = %q, %v; want %q", got, err, wantTarget)
			}

			// The original must stay restorable once the diversified DLL is in place.
			if test.replaced {
				backup, err := service.findDiversifierBackup(importerPath)
				if err != nil || backup == nil {
					t.Fatalf("backup of the replaced DLL = %v, %v", backup, err)
				}
				if got, err := os.ReadFile(*backup); err != nil || string(got) != original {
					t.Fatalf("backup = %q, %v; want %q", got, err, original)
				}
			}

			if test.success {
				if result.BackupPath == nil || helper.content[*result.BackupPath] != original ||
					helper.content[target] != original+"\xcc" {
					t.Fatalf("staged content = %q, result = %#v", helper.content, result)
				}
				return
			}
			state := service.FourThousandOneFixerGetState()
			if state.Progress != "XXMI_ERR_ELEVATION_FAILED" ||
				!strings.HasPrefix(state.ErrorMessage, "XXMI_ERR_ELEVATED_COPY_FAILED: ") {
				t.Fatalf("state after failed elevation = %#v", state)
			}
		})
	}
}

func TestFourThousandOneFixerRestoresProtectedDllWithOnePrompt(t *testing.T) {
	t.Parallel()

	importerPath := t.TempDir()
	target := filepath.Join(importerPath, targetD3D11DLL)
	if err := os.WriteFile(target, []byte("diversified-dll"), 0o600); err != nil {
		t.Fatal(err)
	}
	hash, err := hashFile(target)
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(importerPath, diversifierBackupPre+hash[:7]+"-1234.bak")
	if err := os.WriteFile(backup, []byte("original-dll"), 0o600); err != nil {
		t.Fatal(err)
	}

	// A folder that only looks like a backup is not something the helper would remove.
	if err := os.Mkdir(filepath.Join(importerPath, diversifierBackupPre+"folder.bak"), 0o700); err != nil {
		t.Fatal(err)
	}
	makeReadOnly(t, target)

	helper := &recordingElevatedFiles{}
	service := NewWithOptions(Options{Elevated: helper})
	input := Fixer4001PathInput{ImporterPath: &importerPath}
	if access := service.FourThousandOneFixerCheckImporterWriteAccess(input); !access.RequiresElevation {
		t.Fatalf("write access = %#v, want elevation required", access)
	}
	result := service.FourThousandOneFixerRestoreDiversifiedDll(t.Context(), input)
	if !result.Success {
		t.Fatalf("restore result = %#v, state = %#v", result, service.FourThousandOneFixerGetState())
	}

	if got, want := helper.summary(), []string{"copy " + target, "remove " + backup}; !slices.Equal(got, want) {
		t.Fatalf("helper operations = %q, want %q", got, want)
	}
	if helper.content[target] != "original-dll" {
		t.Fatalf("staged content = %q", helper.content)
	}
	if helper.acquires != 1 || helper.releases != 1 {
		t.Fatalf("acquires = %d, releases = %d; want one prompt for the action", helper.acquires, helper.releases)
	}
}

// A diversification writes its backup before it replaces the DLL, so a state read in between sees a backup
// whose hash does not match yet and must leave it in place.
func TestDiversificationStateKeepsUnmatchedBackup(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, targetD3D11DLL)
	if err := os.WriteFile(target, []byte("current"), 0o600); err != nil {
		t.Fatal(err)
	}
	pending := filepath.Join(root, diversifierBackupPre+"1234567-1.bak")
	if err := os.WriteFile(pending, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	service := New()
	state, err := service.FourThousandOneFixerGetDiversificationState(Fixer4001PathInput{ImporterPath: &root})
	if err != nil || state.HasBackup {
		t.Fatalf("diversification state = %#v, %v", state, err)
	}
	if _, err := os.Stat(pending); err != nil {
		t.Fatalf("unmatched backup was removed: %v", err)
	}
}

func TestCleanupStaleD3DBuildsUsesValidatedStateKey(t *testing.T) {
	ctx := context.Background()
	client := openToolsTestDB(t)
	service := New()
	service.UseClient(client)
	validID := "valid_build-1"
	validDir := filepath.Join(os.TempDir(), d3dBuildTempDirName, validID)
	if err := os.MkdirAll(validDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(validDir) })
	for _, key := range []string{d3dBuildStatePrefix + validID, d3dBuildStatePrefix + "../outside"} {
		if err := client.AppState.Upsert(ctx, key, `{}`, time.Now().UTC().Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.CleanupStaleD3DBuilds(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(validDir); !os.IsNotExist(err) {
		t.Fatalf("valid stale directory remains: %v", err)
	}
	states, err := client.AppState.ListByPrefix(ctx, d3dBuildStatePrefix)
	if err != nil || len(states) != 0 {
		t.Fatalf("stale states = %#v, %v", states, err)
	}
}

func TestResolveVSDevCmdAcceptsFileAndBoundedInstallTrees(t *testing.T) {
	root := t.TempDir()
	direct := writeVSDevCmd(t, filepath.Join(root, "direct", vsDevCmdFileName))
	if got := resolveVSDevCmd(direct); got != direct {
		t.Fatalf("direct file = %q, want %q", got, direct)
	}
	if got := resolveVSDevCmd(filepath.Join(root, "direct")); got != direct {
		t.Fatalf("direct dir = %q, want %q", got, direct)
	}

	aux := writeVSDevCmd(t, filepath.Join(root, "aux", "VC", "Auxiliary", "Build", vsDevCmdFileName))
	if got := resolveVSDevCmd(filepath.Join(root, "aux")); got != aux {
		t.Fatalf("aux tree = %q, want %q", got, aux)
	}

	edition := writeVSDevCmd(
		t,
		filepath.Join(root, "edition", "Community", "VC", "Auxiliary", "Build", vsDevCmdFileName),
	)
	if got := resolveVSDevCmd(filepath.Join(root, "edition")); got != edition {
		t.Fatalf("edition tree = %q, want %q", got, edition)
	}

	versioned := writeVSDevCmd(
		t,
		filepath.Join(root, "versioned", "2022", "BuildTools", "VC", "Auxiliary", "Build", vsDevCmdFileName),
	)
	if got := resolveVSDevCmd(filepath.Join(root, "versioned")); got != versioned {
		t.Fatalf("versioned tree = %q, want %q", got, versioned)
	}

	other := filepath.Join(root, "other.bat")
	if err := os.WriteFile(other, []byte("@echo off\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := resolveVSDevCmd(other); got != "" {
		t.Fatalf("non-vcvars file = %q", got)
	}
	if got := resolveVSDevCmd(filepath.Join(root, "missing")); got != "" {
		t.Fatalf("missing path = %q", got)
	}
}

func TestFourThousandOneFixerBuildToolsPathPersistsResolvedFile(t *testing.T) {
	ctx := context.Background()
	client := openToolsTestDB(t)
	service := New()
	service.UseClient(client)
	root := t.TempDir()
	want := writeVSDevCmd(t, filepath.Join(root, "2022", "Community", "VC", "Auxiliary", "Build", vsDevCmdFileName))

	got, err := service.FourThousandOneFixerGetBuildToolsPath(ctx)
	if err != nil || got != "" {
		t.Fatalf("empty get = %q, %v", got, err)
	}

	result, err := service.FourThousandOneFixerSetBuildToolsPath(ctx, root)
	if err != nil || !result.Found || result.Path != want {
		t.Fatalf("set = %#v, %v", result, err)
	}
	stored, err := service.FourThousandOneFixerGetBuildToolsPath(ctx)
	if err != nil || stored != want {
		t.Fatalf("stored = %q, %v", stored, err)
	}

	missing, err := service.FourThousandOneFixerSetBuildToolsPath(ctx, filepath.Join(root, "absent"))
	if err != nil || missing.Found || missing.Path != "" {
		t.Fatalf("missing set = %#v, %v", missing, err)
	}
	stored, err = service.FourThousandOneFixerGetBuildToolsPath(ctx)
	if err != nil || stored != want {
		t.Fatalf("stored after miss = %q, %v", stored, err)
	}

	if err := service.FourThousandOneFixerClearBuildToolsPath(ctx); err != nil {
		t.Fatal(err)
	}
	stored, err = service.FourThousandOneFixerGetBuildToolsPath(ctx)
	if err != nil || stored != "" {
		t.Fatalf("cleared = %q, %v", stored, err)
	}
}

func TestFindVSDevCmdIgnoresVersionlessEditionRoots(t *testing.T) {
	programFiles := t.TempDir()
	programFilesX86 := t.TempDir()
	t.Setenv("ProgramFiles", programFiles)
	t.Setenv("ProgramFiles(x86)", programFilesX86)

	stale := writeVSDevCmd(
		t,
		filepath.Join(
			programFiles,
			"Microsoft Visual Studio",
			"Community",
			"VC",
			"Auxiliary",
			"Build",
			vsDevCmdFileName,
		),
	)
	want := writeVSDevCmd(
		t,
		filepath.Join(
			programFiles,
			"Microsoft Visual Studio",
			"2022",
			"BuildTools",
			"VC",
			"Auxiliary",
			"Build",
			vsDevCmdFileName,
		),
	)
	if got := findVSDevCmd(); got != want {
		t.Fatalf("findVSDevCmd() = %q, want versioned layout %q, not %q", got, want, stale)
	}
}

func TestLocate4001VSDevCmdUsesSavedPathWithoutDefaultFallback(t *testing.T) {
	ctx := context.Background()
	programFiles := t.TempDir()
	t.Setenv("ProgramFiles", programFiles)
	t.Setenv("ProgramFiles(x86)", t.TempDir())
	defaultPath := writeVSDevCmd(t, filepath.Join(programFiles, "Microsoft Visual Studio", "18", "BuildTools",
		"VC", "Auxiliary", "Build", vsDevCmdFileName))
	client := openToolsTestDB(t)
	service := New()
	service.UseClient(client)
	saved := writeVSDevCmd(t, filepath.Join(t.TempDir(), vsDevCmdFileName))

	if _, err := service.FourThousandOneFixerSetBuildToolsPath(ctx, saved); err != nil {
		t.Fatal(err)
	}
	environment, err := service.locateD3DBuildEnvironment(ctx, BuildRequirements{})
	if got := environment.vcvarsPath; err != nil || got != saved {
		t.Fatalf("saved locate = %q, %v", got, err)
	}

	if err := os.Remove(saved); err != nil {
		t.Fatal(err)
	}
	environment, err = service.locateD3DBuildEnvironment(ctx, BuildRequirements{})
	if got := environment.vcvarsPath; err != nil || got != "" {
		t.Fatalf("missing saved locate = %q, %v, want empty without default fallback", got, err)
	}

	if err := service.FourThousandOneFixerClearBuildToolsPath(ctx); err != nil {
		t.Fatal(err)
	}
	environment, err = service.locateD3DBuildEnvironment(ctx, BuildRequirements{})
	if got := environment.vcvarsPath; err != nil || got != defaultPath {
		t.Fatalf("cleared locate = %q, %v, want default %q", got, err, defaultPath)
	}
}

func writeVSDevCmd(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("@echo off\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func TestRestore4001DLLReturnsTargetToItsPreviousState(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, targetD3D11DLL)
	previous := filepath.Join(root, "previous")
	if err := os.WriteFile(previous, []byte("previous"), 0o600); err != nil {
		t.Fatal(err)
	}
	lease := elevated.NewFileLease(nil)
	defer lease.Release()

	if err := os.WriteFile(target, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restore4001DLL(context.Background(), lease, target, previous, false); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "previous" {
		t.Fatalf("target = %q, %v; want the previous DLL", got, err)
	}

	// Without a previous DLL the install created target, so the rollback removes it.
	if err := restore4001DLL(context.Background(), lease, target, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("target stat = %v; want removed", err)
	}
}
