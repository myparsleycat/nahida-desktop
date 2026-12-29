package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sigstore/sigstore-go/pkg/root"

	"nahida.live/desktop/internal/compatibility"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/provenance"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// releaseServer answers the GitHub API and release downloads in process, without a network.
type releaseServer struct {
	mu       sync.Mutex
	releases []github.Release
	files    map[string]string
}

func (s *releaseServer) RoundTrip(request *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	s.mu.Lock()
	switch {
	case request.URL.Host == "api.github.com" && request.URL.Path == "/repos/myparsleycat/nahida-desktop/releases":
		_ = json.NewEncoder(recorder).Encode(s.releases)
	case request.URL.Host == "github.com":
		tag, name := path.Split(strings.TrimPrefix(request.URL.Path, "/myparsleycat/nahida-desktop/releases/download/"))
		body, found := s.files[tag+name]
		if !found {
			recorder.WriteHeader(http.StatusNotFound)
		}
		_, _ = recorder.WriteString(body)
	default:
		recorder.WriteHeader(http.StatusNotFound)
	}
	s.mu.Unlock()
	response := recorder.Result()
	response.Request = request
	return response, nil
}

func (s *releaseServer) setFile(tag, name, body string) {
	s.mu.Lock()
	s.files[tag+"/"+name] = body
	s.mu.Unlock()
}

func newTestEngine(t *testing.T, version string, transport http.RoundTripper) (*Engine, string) {
	t.Helper()
	noRetries := 0
	client := infra.NewClientWithOptions(infra.ClientOptions{
		HTTPClient: &http.Client{Transport: transport}, Status: infra.BackendOnline, RetryLimit: &noRetries,
	})
	engine, err := New(Options{
		Version: version, GitHub: github.New(github.Options{HTTP: client}),
		Provenance: provenance.NewTrust(client, t.TempDir(), nil),
		Quit:       func() { t.Error("unexpected quit") },
	})
	if err != nil {
		t.Fatal(err)
	}
	engine.loadTrust = func(context.Context) (root.TrustedMaterial, error) { return nil, nil }
	engine.verify = func(_ root.TrustedMaterial, bundle []byte, version string, digest, declaration []byte) error {
		if string(bundle) != "attests "+hex.EncodeToString(digest)+" for "+version+string(declaration) {
			return provenance.ErrUnverified
		}
		return nil
	}
	target := filepath.Join(t.TempDir(), "nahida-desktop.exe")
	if err := os.WriteFile(target, []byte("running build"), 0o600); err != nil {
		t.Fatal(err)
	}
	engine.executable = func() (string, error) { return target, nil }
	return engine, target
}

func testRelease(tag string, prerelease bool, assets ...string) github.Release {
	release := github.Release{TagName: tag, Prerelease: prerelease, Body: "notes for " + tag}
	for _, name := range assets {
		release.Assets = append(release.Assets, github.Asset{Name: name})
	}
	return release
}

func checksumLine(body, name string) string {
	digest := sha256.Sum256([]byte(body))
	return hex.EncodeToString(digest[:]) + "  " + name + "\r\n"
}

// attestation is a provenance bundle that the test engine accepts for an executable with the given content
// released as version.
func attestation(body, version string) string {
	digest := sha256.Sum256([]byte(body))
	return "attests " + hex.EncodeToString(digest[:]) + " for " + version
}

func TestCheckSelectsNewestInstallableRelease(t *testing.T) {
	t.Parallel()
	server := &releaseServer{
		releases: []github.Release{
			testRelease("v3.47.0-beta.1", true, assetName, checksumAsset, bundleAsset),
			testRelease("v3.46.0", false, checksumAsset, bundleAsset, assetName),
			testRelease("v3.45.0", false, assetName, checksumAsset, bundleAsset),
		},
		files: map[string]string{},
	}
	for _, tag := range []string{"v3.47.0-beta.1", "v3.46.0", "v3.45.0"} {
		server.setFile(tag, checksumAsset, checksumLine("installer", "nahida-desktop-windows-amd64-installer.exe")+
			checksumLine(tag, assetName))
		server.setFile(tag, bundleAsset, attestation(tag, strings.TrimPrefix(tag, "v")))
	}

	for _, test := range []struct {
		name       string
		version    string
		prerelease bool
		want       *infra.UpdateRelease
	}{
		{
			name: "stable", version: "3.45.0",
			want: &infra.UpdateRelease{Version: "3.46.0", Notes: "notes for v3.46.0"},
		},
		{
			name: "prerelease", version: "3.45.0", prerelease: true,
			want: &infra.UpdateRelease{
				Version: "3.47.0-beta.1", Channel: infra.UpdateChannelPrerelease, Notes: "notes for v3.47.0-beta.1",
			},
		},
		{
			name: "stable after its prerelease", version: "3.46.0-beta.2",
			want: &infra.UpdateRelease{Version: "3.46.0", Notes: "notes for v3.46.0"},
		},
		{name: "up to date", version: "3.46.0"},
		{name: "prerelease up to date", version: "3.47.0-beta.1", prerelease: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			engine, _ := newTestEngine(t, test.version, server)
			got, err := engine.Check(t.Context(), test.prerelease)
			if err != nil {
				t.Fatal(err)
			}
			if (got == nil) != (test.want == nil) || got != nil && *got != *test.want {
				t.Fatalf("release = %+v, want %+v", got, test.want)
			}
			if test.want == nil {
				if engine.pending != nil {
					t.Fatalf("up-to-date check kept pending release %+v", engine.pending)
				}
				return
			}
			want := sha256.Sum256([]byte("v" + test.want.Version))
			if engine.pending == nil || engine.pending.tag != "v"+test.want.Version ||
				string(engine.pending.digest) != string(want[:]) {
				t.Fatalf("pending = %+v", engine.pending)
			}
		})
	}
}

func TestCheckRejectsReleaseWithoutChecksumLine(t *testing.T) {
	t.Parallel()
	server := &releaseServer{
		releases: []github.Release{testRelease("v3.46.0", false, assetName, checksumAsset, bundleAsset)},
		files:    map[string]string{},
	}
	server.setFile("v3.46.0", checksumAsset, checksumLine("installer", "nahida-desktop-windows-amd64-installer.exe"))
	engine, _ := newTestEngine(t, "3.45.0", server)

	release, err := engine.Check(t.Context(), false)
	if err == nil || release != nil || engine.pending != nil {
		t.Fatalf("release = %+v, err = %v, pending = %+v", release, err, engine.pending)
	}
}

func TestCheckRejectsReleaseWithoutCompatibility(t *testing.T) {
	t.Parallel()
	const tag = "v3.68.0"
	server := &releaseServer{
		releases: []github.Release{testRelease(tag, false, assetName, checksumAsset, bundleAsset)},
		files:    map[string]string{},
	}
	server.setFile(tag, checksumAsset, checksumLine(tag, assetName))
	server.setFile(tag, bundleAsset, attestation(tag, "3.68.0"))
	engine, _ := newTestEngine(t, "3.67.0", server)

	if release, err := engine.Check(t.Context(), false); err == nil || release != nil || engine.pending != nil {
		t.Fatalf("release without a declaration = %+v, err = %v, pending = %+v", release, err, engine.pending)
	}
}

func TestRestartForCompatibilityUsesOnlyTheApprovedBuild(t *testing.T) {
	t.Parallel()
	const version = "3.68.0"
	const tag = "v" + version
	const declaration = `{"schema":1,"component":"nahida-desktop","source":"myparsleycat",` +
		`"version":"3.68.0","provides":[],"requires":[]}`
	server := &releaseServer{
		releases: []github.Release{testRelease(tag, false, assetName, checksumAsset, bundleAsset, compatibility.File)},
		files:    map[string]string{},
	}
	server.setFile(tag, checksumAsset, checksumLine(tag, assetName))
	server.setFile(tag, bundleAsset, attestation(tag, version)+declaration)
	server.setFile(tag, compatibility.File, declaration)
	server.setFile(tag, assetName, tag)
	engine, _ := newTestEngine(t, "3.67.0", server)
	conflict := errors.New("requires a package update")
	engine.checkCompatibility = func(context.Context, compatibility.Manifest) error { return conflict }
	if _, err := engine.Check(t.Context(), false); !errors.Is(err, conflict) {
		t.Fatalf("ordinary update = %v, want compatibility conflict", err)
	}
	candidate, err := engine.CompatibleRelease(t.Context(), false, nil)
	if err != nil || candidate.Version != version {
		t.Fatalf("combined update = %+v, %v", candidate, err)
	}
	if err := engine.DownloadAndInstall(t.Context(), nil); !errors.Is(err, ErrNoPendingRelease) {
		t.Fatalf("ordinary download after combined check = %v", err)
	}

	token := strings.Repeat("ab", 32)
	quit := false
	engine.quit = func() { quit = true }
	engine.spawn = func(_ string, env []string) (helperProcess, error) {
		var ready, resume string
		for _, entry := range env {
			key, value, _ := strings.Cut(entry, "=")
			switch key {
			case envReady:
				ready = value
			case envResume:
				resume = value
			}
		}
		if resume != token {
			t.Fatal("missing update resume token")
		}
		return &fakeHelper{}, signalHelper(ready, helperReady)
	}
	server.setFile(tag, compatibility.File, declaration+"\n")
	server.setFile(tag, bundleAsset, attestation(tag, version)+declaration+"\n")
	if err := engine.RestartForCompatibility(t.Context(), version, token); err == nil || quit {
		t.Fatalf("changed declaration allowed to restart, err = %v", err)
	}
	server.setFile(tag, compatibility.File, declaration)
	server.setFile(tag, bundleAsset, attestation(tag, version)+declaration)
	if err := engine.RestartForCompatibility(t.Context(), version, token); err != nil || !quit {
		t.Fatalf("approved restart = %v, quit = %v", err, quit)
	}
}

func TestCheckRejectsUnattestedRelease(t *testing.T) {
	t.Parallel()
	server := &releaseServer{
		releases: []github.Release{testRelease("v3.46.0", false, assetName, checksumAsset, bundleAsset)},
		files:    map[string]string{},
	}
	server.setFile("v3.46.0", checksumAsset, checksumLine("replaced build", assetName))
	server.setFile("v3.46.0", bundleAsset, attestation("released build", "3.46.0"))
	engine, _ := newTestEngine(t, "3.45.0", server)

	release, err := engine.Check(t.Context(), false)
	if !errors.Is(err, provenance.ErrUnverified) || release != nil {
		t.Fatalf("release = %+v, err = %v", release, err)
	}
	if err := engine.DownloadAndInstall(t.Context(), nil); !errors.Is(err, ErrNoPendingRelease) {
		t.Fatalf("download after rejected check err = %v, want ErrNoPendingRelease", err)
	}
}

func TestCheckSkipsDefectiveRelease(t *testing.T) {
	t.Parallel()
	const older, newer = "v3.46.0", "v3.47.0"
	for _, test := range []struct {
		name     string
		checksum string
	}{
		{name: "unattested build", checksum: checksumLine(newer, assetName)},
		{name: "missing checksum", checksum: checksumLine(newer, "installer.exe")},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			server := &releaseServer{
				releases: []github.Release{
					testRelease(older, false, assetName, checksumAsset, bundleAsset),
					testRelease(newer, false, assetName, checksumAsset, bundleAsset),
				},
				files: map[string]string{},
			}
			server.setFile(older, checksumAsset, checksumLine(older, assetName))
			server.setFile(older, bundleAsset, attestation(older, "3.46.0"))
			server.setFile(newer, checksumAsset, test.checksum)
			server.setFile(newer, bundleAsset, attestation("other build", "3.47.0"))
			var newerRequested bool
			transport := transportFunc(func(req *http.Request) (*http.Response, error) {
				newerRequested = newerRequested || strings.Contains(req.URL.Path, "/download/"+newer+"/")
				return server.RoundTrip(req)
			})
			engine, _ := newTestEngine(t, "3.45.0", transport)
			loads := 0
			engine.loadTrust = func(context.Context) (root.TrustedMaterial, error) {
				loads++
				return nil, nil
			}

			release, err := engine.Check(t.Context(), false)
			if !newerRequested {
				t.Errorf("newest release %s was never tried", newer)
			}
			if release == nil || release.Version != "3.46.0" || err != nil ||
				engine.pending == nil || engine.pending.tag != older {
				t.Errorf("release = %+v, err = %v, pending = %+v, want %s", release, err, engine.pending, older)
			}
			if loads != 1 {
				t.Errorf("trust loads = %d, want 1", loads)
			}
		})
	}
}

func TestCheckStopsOnTrustLoadFailure(t *testing.T) {
	t.Parallel()
	const older, newer = "v3.46.0", "v3.47.0"
	server := &releaseServer{
		releases: []github.Release{
			testRelease(newer, false, assetName, checksumAsset, bundleAsset),
			testRelease(older, false, assetName, checksumAsset, bundleAsset),
		},
		files: map[string]string{},
	}
	for _, tag := range []string{older, newer} {
		server.setFile(tag, checksumAsset, checksumLine(tag, assetName))
		server.setFile(tag, bundleAsset, attestation(tag, strings.TrimPrefix(tag, "v")))
	}
	var olderRequested bool
	transport := transportFunc(func(req *http.Request) (*http.Response, error) {
		olderRequested = olderRequested || strings.Contains(req.URL.Path, "/download/"+older+"/")
		return server.RoundTrip(req)
	})
	engine, _ := newTestEngine(t, "3.45.0", transport)
	trustErr := errors.New("trust mirror unavailable")
	engine.loadTrust = func(context.Context) (root.TrustedMaterial, error) { return nil, trustErr }

	release, err := engine.Check(t.Context(), false)
	if !errors.Is(err, trustErr) || !errors.Is(err, provenance.ErrUnverified) || release != nil ||
		engine.pending != nil || olderRequested {
		t.Fatalf(
			"release = %+v, err = %v, pending = %+v, older requested = %t",
			release,
			err,
			engine.pending,
			olderRequested,
		)
	}
}

func TestReleaseCandidatesSkipIncompleteReleases(t *testing.T) {
	t.Parallel()
	releases := []github.Release{
		testRelease("nightly", false, assetName, checksumAsset, bundleAsset),
		testRelease("v3.46.1", false, checksumAsset, bundleAsset),
		testRelease("v3.46.0", false, assetName, bundleAsset),
		testRelease("v3.45.2", false, assetName, checksumAsset),
		{
			TagName: "v3.46.2",
			Draft:   true,
			Assets:  []github.Asset{{Name: assetName}, {Name: checksumAsset}, {Name: bundleAsset}},
		},
		testRelease("v3.45.1", false, assetName, checksumAsset, bundleAsset),
	}
	candidates := releaseCandidates(releases, "3.45.0", true)
	if len(candidates) != 1 || candidates[0].TagName != "v3.45.1" {
		t.Fatalf("candidates = %+v, want only v3.45.1", candidates)
	}
}

func TestDownloadAndInstallKeepsOnlyVerifiedBuilds(t *testing.T) {
	t.Parallel()
	server := &releaseServer{
		releases: []github.Release{testRelease("v3.46.0", false, assetName, checksumAsset, bundleAsset)},
		files:    map[string]string{},
	}
	server.setFile("v3.46.0", checksumAsset, checksumLine("new build", assetName))
	server.setFile("v3.46.0", bundleAsset, attestation("new build", "3.46.0"))
	server.setFile("v3.46.0", assetName, "new build")
	engine, target := newTestEngine(t, "3.45.0", server)
	stale := filepath.Join(filepath.Dir(target), stagingPrefix+"stale")
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Check(t.Context(), false); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := engine.Check(ctx, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted refresh = %v", err)
	}
	if err := engine.DownloadAndInstall(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	staged := engine.staged
	if content, err := os.ReadFile(staged); err != nil || string(content) != "new build" {
		t.Fatalf("staged %s = %q, %v", staged, content, err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale staging directory survived: %v", err)
	}

	// A tampered download is discarded and leaves the verified build staged.
	server.setFile("v3.46.0", assetName, "tampered build")
	if err := engine.DownloadAndInstall(t.Context(), nil); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("tampered download error = %v", err)
	}
	if engine.staged != staged {
		t.Fatalf("staged = %s, want %s", engine.staged, staged)
	}
	if content, err := os.ReadFile(staged); err != nil || string(content) != "new build" {
		t.Fatalf("verified build after tampered download = %q, %v", content, err)
	}
	if dirs := stagingDirs(t, filepath.Dir(target)); len(dirs) != 1 || dirs[0] != filepath.Dir(staged) {
		t.Fatalf("staging directories = %v", dirs)
	}
}

func stagingDirs(t *testing.T, parent string) []string {
	t.Helper()
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), stagingPrefix) {
			dirs = append(dirs, filepath.Join(parent, entry.Name()))
		}
	}
	return dirs
}

type fakeHelper struct{ aborted, detached bool }

func (h *fakeHelper) Abort() { h.aborted = true }

func (h *fakeHelper) Detach() { h.detached = true }

func TestRestartQuitsOnlyAfterHelperIsReady(t *testing.T) {
	t.Parallel()
	engine, target := newTestEngine(t, "3.45.0", &releaseServer{files: map[string]string{}})
	dir := filepath.Join(filepath.Dir(target), stagingPrefix+"test")
	staged := filepath.Join(dir, assetName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte("new build"), 0o600); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte("new build"))
	engine.stagedRelease = &pendingRelease{tag: "v3.46.0", digest: hash[:]}
	engine.staged = staged
	quits := 0
	engine.quit = func() { quits++ }

	resume := strings.Repeat("ab", 32)
	reserved := false
	engine.prepareCompatibility = func(context.Context, compatibility.Manifest) (string, error) {
		if reserved {
			return "", errors.New("restart already reserved")
		}
		reserved = true
		return resume, nil
	}
	engine.abortCompatibility = func() { reserved = false }
	helper := func(spawnErr error, status string) *fakeHelper {
		process := &fakeHelper{}
		engine.spawn = func(executable string, env []string) (helperProcess, error) {
			values := map[string]string{}
			for _, entry := range env {
				key, value, _ := strings.Cut(entry, "=")
				values[key] = value
			}
			if executable != target || values[envHelper] != "1" || values[envTarget] != target ||
				values[envStaged] != staged || values[envParentPID] == "" || values[envResume] != resume {
				t.Errorf("helper started as %s with incorrect update arguments", executable)
			}
			if spawnErr != nil {
				return nil, spawnErr
			}
			if err := os.WriteFile(values[envReady], []byte(status), 0o600); err != nil {
				t.Error(err)
			}
			return process, nil
		}
		return process
	}

	spawnErr := errors.New("job denied breakaway")
	helper(spawnErr, "")
	if err := engine.Restart(t.Context()); !errors.Is(err, spawnErr) || quits != 0 {
		t.Fatalf("failed spawn: err = %v, quits = %d", err, quits)
	}

	failed := helper(nil, "error: staged update is unavailable")
	if err := engine.Restart(t.Context()); !errors.Is(err, ErrHelperNotReady) || quits != 0 || !failed.aborted {
		t.Fatalf("failed helper: err = %v, quits = %d, aborted = %t", err, quits, failed.aborted)
	}

	ready := helper(nil, "ready")
	if err := engine.Restart(t.Context()); err != nil || quits != 1 || !ready.detached || ready.aborted || !reserved {
		t.Fatalf("ready helper: err = %v, quits = %d, helper = %+v", err, quits, ready)
	}

	// The helper owns the staged build until this process exits.
	if err := engine.DownloadAndInstall(context.Background(), nil); !errors.Is(err, ErrRestartPending) {
		t.Fatalf("download during restart = %v", err)
	}
	if err := engine.Restart(t.Context()); !errors.Is(err, ErrRestartPending) || quits != 1 {
		t.Fatalf("second restart = %v, quits = %d", err, quits)
	}
	if _, err := os.Stat(staged); err != nil {
		t.Fatalf("staged build handed to the helper: %v", err)
	}
}
