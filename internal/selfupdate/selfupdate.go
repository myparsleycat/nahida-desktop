// Package selfupdate replaces the running executable with a newer GitHub release of the application. A
// verified release is staged beside the executable, and a copy of the executable started in helper mode
// swaps it in once the application has exited.
package selfupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sigstore/sigstore-go/pkg/root"
	"golang.org/x/mod/semver"

	"nahida.live/desktop/internal/compatibility"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/provenance"
)

// The asset names are the release contract of build/windows/publish-updater.ps1 and .github/workflows/release.yml.
const (
	assetName     = "nahida-desktop-windows-amd64.exe"
	checksumAsset = "SHA256SUMS"
	bundleAsset   = "nahida-desktop-windows-amd64.sigstore.json"
	// versionSubject is the file the release workflow attests to hold the release version.
	versionSubject     = "nahida-desktop-release-version"
	stagingPrefix      = "nahida-update-"
	readyFileName      = "helper.ready"
	maxChecksumBytes   = 64 << 10
	maxBundleBytes     = 1 << 20
	maxExecutableBytes = 1 << 30
	helperReadyTimeout = 30 * time.Second
)

var (
	ErrNoPendingRelease = errors.New("no update release has been checked")
	ErrNotReady         = errors.New("no update is staged for installation")
	// ErrRestartPending reports that the staged update belongs to a swap helper waiting for this process to exit.
	ErrRestartPending   = errors.New("an update restart is already in progress")
	ErrHelperNotReady   = errors.New("update helper did not signal readiness")
	ErrChecksumMismatch = errors.New("update checksum mismatch")
)

var releaseRepo = github.Repo{Owner: "myparsleycat", Name: "nahida-desktop"}

var releaseBuild = provenance.Build{
	Repository: "https://github.com/myparsleycat/nahida-desktop",
	Workflow:   ".github/workflows/release.yml",
	Refs:       []string{"refs/heads/main", "refs/heads/v3"},
}

type Options struct {
	// Version is the running version; empty uses platform.AppVersion.
	Version string
	GitHub  *github.Client
	// Provenance loads the Sigstore trust that release provenance is verified against.
	Provenance *provenance.Trust
	Log        *infra.Log
	// Quit starts the application's normal shutdown once the swap helper waits for this process to exit.
	Quit func()
	// HelperLog is the file the swap helper appends its progress to; empty writes no helper log.
	HelperLog            string
	CheckCompatibility   func(context.Context, compatibility.Manifest) error
	PrepareCompatibility func(context.Context, compatibility.Manifest) (string, error)
	AbortCompatibility   func()
}

// Engine implements infra.UpdateEngine.
type Engine struct {
	version              string
	helperLog            string
	github               *github.Client
	log                  *infra.Log
	quit                 func()
	checkCompatibility   func(context.Context, compatibility.Manifest) error
	prepareCompatibility func(context.Context, compatibility.Manifest) (string, error)
	abortCompatibility   func()

	executable   func() (string, error)
	spawn        func(executable string, env []string) (helperProcess, error)
	loadTrust    func(ctx context.Context) (root.TrustedMaterial, error)
	verify       func(trusted root.TrustedMaterial, bundle []byte, version string, digest, declaration []byte) error
	readyTimeout time.Duration

	mu        sync.Mutex
	pending   *pendingRelease
	candidate *pendingRelease

	downloadMu    sync.Mutex
	staged        string
	stagedRelease *pendingRelease
	// Reserve the staged file during approval and until the swap helper releases it.
	restarting bool
}

type pendingRelease struct {
	tag         string
	digest      []byte
	manifest    compatibility.Manifest
	declaration [sha256.Size]byte
	info        infra.UpdateRelease
}

type helperProcess interface {
	Abort()
	Detach()
}

func New(opts Options) (*Engine, error) {
	if opts.GitHub == nil {
		return nil, errors.New("self-update GitHub client is not configured")
	}
	if opts.Quit == nil {
		return nil, errors.New("self-update quit is not configured")
	}
	if opts.Provenance == nil {
		return nil, errors.New("self-update provenance verification is not configured")
	}
	version := strings.TrimSpace(opts.Version)
	if version == "" {
		version = platform.AppVersion
	}
	return &Engine{
		version:              version,
		helperLog:            opts.HelperLog,
		github:               opts.GitHub,
		log:                  opts.Log,
		quit:                 opts.Quit,
		checkCompatibility:   opts.CheckCompatibility,
		prepareCompatibility: opts.PrepareCompatibility,
		abortCompatibility:   opts.AbortCompatibility,
		executable:           currentExecutable,
		spawn:                spawnHelper,
		loadTrust: func(ctx context.Context) (root.TrustedMaterial, error) {
			return opts.Provenance.Load(ctx)
		},
		verify: func(trusted root.TrustedMaterial, bundle []byte, version string, digest, declaration []byte) error {
			build, err := provenance.Verify(trusted, releaseBuild, bundle, digest)
			if err != nil {
				return err
			}
			if err := provenance.RequireRelease(
				build.Statement,
				assetName,
				digest,
				versionSubject,
				version,
			); err != nil {
				return err
			}
			if declaration != nil {
				hash := sha256.Sum256(declaration)
				return provenance.RequireSubject(build.Statement, compatibility.File, hash[:])
			}
			return nil
		},
		readyTimeout: helperReadyTimeout,
	}, nil
}

// Check tries releases above the running version in descending version order, skipping invalid checksums and
// provenance. It returns the first verified release, nil when there are no candidates, or the newest
// candidate's error if all candidates are defective. The caller's infra.WithGitHub* context values decide
// whether the shared GitHub client caches or refreshes the release list.
func (e *Engine) Check(ctx context.Context, includePrerelease bool) (*infra.UpdateRelease, error) {
	pending, err := e.findRelease(ctx, includePrerelease, "", e.checkCompatibility)
	if err != nil {
		// Updater keeps the previous offer available when a refresh fails.
		return nil, err
	}
	e.mu.Lock()
	e.pending = pending
	e.mu.Unlock()
	if pending == nil {
		return nil, nil
	}
	info := pending.info
	return &info, nil
}

// CheckRelease probes compatibility without replacing either update selection.
func (e *Engine) CheckRelease(
	ctx context.Context,
	includePrerelease bool,
	check func(context.Context, compatibility.Manifest) error,
) error {
	release, err := e.findRelease(ctx, includePrerelease, "", check)
	if err != nil {
		return err
	}
	if release == nil {
		return ErrNoPendingRelease
	}
	return nil
}

func (e *Engine) CompatibleRelease(
	ctx context.Context,
	includePrerelease bool,
	check func(context.Context, compatibility.Manifest) error,
) (compatibility.Manifest, error) {
	candidate, err := e.findRelease(ctx, includePrerelease, "", check)
	if candidate == nil {
		return compatibility.Manifest{}, err
	}
	e.mu.Lock()
	e.candidate = candidate
	e.mu.Unlock()
	return candidate.manifest, nil
}

func (e *Engine) findRelease(
	ctx context.Context,
	includePrerelease bool,
	exact string,
	check func(context.Context, compatibility.Manifest) error,
) (*pendingRelease, error) {
	releases, err := e.github.AllReleases(ctx, releaseRepo)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	candidates := releaseCandidates(releases, e.version, includePrerelease)
	loadTrust := sync.OnceValues(func() (root.TrustedMaterial, error) { return e.loadTrust(ctx) })
	var skipped []error
	defer func() {
		for _, err := range skipped {
			e.warn(err, "", nil)
		}
	}()
	for _, release := range candidates {
		tag := release.TagName
		if exact != "" && tag != exact {
			continue
		}
		pending, defective, err := e.checkRelease(ctx, release, loadTrust)
		if err != nil && !defective {
			return nil, err
		}
		if err == nil && check != nil {
			err = check(ctx, pending.manifest)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if err != nil {
			skipped = append(skipped, err)
			continue
		}

		return pending, nil
	}
	if len(skipped) == 0 {
		return nil, nil
	}
	newestErr := skipped[0]
	skipped = skipped[1:]
	return nil, newestErr
}

func (e *Engine) checkRelease(
	ctx context.Context,
	release github.Release,
	loadTrust func() (root.TrustedMaterial, error),
) (*pendingRelease, bool, error) {
	tag := release.TagName
	version := strings.TrimPrefix(tag, "v")
	manifest := compatibility.Manifest{Component: compatibility.Desktop, Source: compatibility.Fork, Version: version}
	declared := hasAsset(release, compatibility.File)
	if !declared && compatibility.Required(manifest.Component, manifest.Source, version) {
		return nil, true, fmt.Errorf("release %s has no %s", tag, compatibility.File)
	}
	sumsURL := github.ReleaseFileURL(releaseRepo, tag, checksumAsset)
	sums, err := e.github.FetchFile(ctx, releaseRepo, sumsURL, maxChecksumBytes)
	if err != nil {
		return nil, false, infra.AnnotateError(
			fmt.Errorf("read %s of %s: %w", checksumAsset, tag, err),
			infra.Diagnostic{
				Operation: "self-update", Stage: "checksum",
				Fields: map[string]any{"tag": tag, "url": infra.SanitizeLogURL(sumsURL)},
			},
		)
	}
	digest, err := checksumFor(sums, assetName)
	if err != nil {
		return nil, true, infra.AnnotateError(fmt.Errorf("release %s: %w", tag, err), infra.Diagnostic{
			Operation: "self-update", Stage: "checksum",
			Fields: map[string]any{"tag": tag, "asset": assetName, "url": infra.SanitizeLogURL(sumsURL)},
		})
	}

	bundleURL := github.ReleaseFileURL(releaseRepo, tag, bundleAsset)
	provenanceFields := map[string]any{
		"tag": tag, "asset": assetName, "digest": hex.EncodeToString(digest), "url": infra.SanitizeLogURL(bundleURL),
	}
	bundle, err := e.github.FetchFile(ctx, releaseRepo, bundleURL, maxBundleBytes)
	diagnostic := infra.Diagnostic{Operation: "self-update", Stage: "provenance", Fields: provenanceFields}
	if err != nil {
		return nil, false, infra.AnnotateError(fmt.Errorf("read %s of %s: %w", bundleAsset, tag, err), diagnostic)
	}

	trusted, err := loadTrust()
	if ctxErr := ctx.Err(); ctxErr != nil {
		err = ctxErr
	} else if err != nil {
		err = fmt.Errorf("%w: %w", provenance.ErrUnverified, err)
	}
	if err != nil {
		return nil, false, infra.AnnotateError(fmt.Errorf("release %s: %w", tag, err), diagnostic)
	}
	var declaration []byte
	if declared {
		url := github.ReleaseFileURL(releaseRepo, tag, compatibility.File)
		declaration, err = e.github.FetchFile(ctx, releaseRepo, url, compatibility.MaxSize)
		if err != nil {
			return nil, false, fmt.Errorf("read %s of %s: %w", compatibility.File, tag, err)
		}
		manifest, err = compatibility.Parse(declaration, manifest.Component, manifest.Source, version)
		if err != nil {
			return nil, true, fmt.Errorf("release %s: %w", tag, err)
		}
	}
	if err := e.verify(trusted, bundle, version, digest, declaration); err != nil {
		defective := !infra.IsCancellationError(err) && !errors.Is(err, context.DeadlineExceeded)
		return nil, defective, infra.AnnotateError(fmt.Errorf("release %s: %w", tag, err), diagnostic)
	}
	info := infra.UpdateRelease{Version: version, Notes: release.Body}
	if release.Prerelease {
		info.Channel = infra.UpdateChannelPrerelease
	}
	return &pendingRelease{
		tag: tag, digest: digest, manifest: manifest, declaration: sha256.Sum256(declaration), info: info,
	}, false, nil
}

func releaseCandidates(releases []github.Release, current string, includePrerelease bool) []github.Release {
	current = canonicalVersion(current)
	var candidates []github.Release
	for _, release := range releases {
		if release.Draft || release.Prerelease && !includePrerelease {
			continue
		}
		tag := canonicalVersion(release.TagName)
		if semver.Compare(tag, current) <= 0 {
			continue
		}
		if !hasAsset(release, assetName) || !hasAsset(release, checksumAsset) || !hasAsset(release, bundleAsset) {
			continue
		}
		candidates = append(candidates, release)
	}
	slices.SortStableFunc(candidates, func(a, b github.Release) int {
		return semver.Compare(canonicalVersion(b.TagName), canonicalVersion(a.TagName))
	})
	return candidates
}

func canonicalVersion(version string) string {
	return "v" + strings.TrimPrefix(strings.TrimSpace(version), "v")
}

func hasAsset(release github.Release, name string) bool {
	for _, asset := range release.Assets {
		if asset.Name == name {
			return true
		}
	}
	return false
}

// checksumFor reads the digest of name from sha256sum output, whose lines are "<hex>  <name>" with an
// optional "*" binary-mode marker before the name.
func checksumFor(sums []byte, name string) ([]byte, error) {
	for line := range strings.Lines(string(sums)) {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != name {
			continue
		}
		digest, err := hex.DecodeString(fields[0])
		if err != nil || len(digest) != sha256.Size {
			return nil, fmt.Errorf("malformed %s entry for %s", checksumAsset, name)
		}
		return digest, nil
	}
	return nil, fmt.Errorf("%s has no entry for %s", checksumAsset, name)
}

// DownloadAndInstall stages the release found by the last Check beside the executable, on its volume, so the
// helper's swap is a rename. A previously staged release stays in place until the new one is verified.
func (e *Engine) DownloadAndInstall(ctx context.Context, progress func(written, total int64)) error {
	e.downloadMu.Lock()
	defer e.downloadMu.Unlock()

	e.mu.Lock()
	pending := e.pending
	e.mu.Unlock()
	if e.restarting {
		return ErrRestartPending
	}
	if pending == nil {
		return ErrNoPendingRelease
	}
	staged, err := e.stage(ctx, pending, progress)
	if err != nil {
		return err
	}
	if e.staged != "" {
		e.removeStaging(filepath.Dir(e.staged))
	}
	e.staged, e.stagedRelease = staged, pending
	return nil
}

func (e *Engine) stage(
	ctx context.Context,
	pending *pendingRelease,
	progress func(written, total int64),
) (string, error) {
	target, err := e.executable()
	if err != nil {
		return "", infra.AnnotateError(fmt.Errorf("resolve executable: %w", err), infra.Diagnostic{
			Operation: "self-update", Stage: "resolve-executable",
		})
	}
	e.sweepStaging(filepath.Dir(target), filepath.Dir(e.staged))

	dir, err := os.MkdirTemp(filepath.Dir(target), stagingPrefix+"*")
	if err != nil {
		return "", infra.AnnotateError(fmt.Errorf("create update staging directory: %w", err), infra.Diagnostic{
			Operation: "self-update", Stage: "stage", Fields: map[string]any{"executable": target},
		})
	}
	staged := filepath.Join(dir, assetName)
	assetURL := github.ReleaseFileURL(releaseRepo, pending.tag, assetName)
	fields := map[string]any{"tag": pending.tag, "url": infra.SanitizeLogURL(assetURL), "staged": staged}
	err = e.github.DownloadFile(ctx, github.FileRequest{
		Repo: releaseRepo, URL: assetURL, Destination: staged, MaxSize: maxExecutableBytes, Progress: progress,
	})
	if err != nil {
		e.removeStaging(dir)
		return "", infra.AnnotateError(fmt.Errorf("download update %s: %w", pending.tag, err), infra.Diagnostic{
			Operation: "self-update", Stage: "download", Fields: fields,
		})
	}
	if err := verifyDigest(ctx, staged, pending.digest); err != nil {
		e.removeStaging(dir)
		return "", infra.AnnotateError(err, infra.Diagnostic{Operation: "self-update", Stage: "verify", Fields: fields})
	}
	return staged, nil
}

func verifyDigest(ctx context.Context, path string, want []byte) error {
	release, err := diskio.Acquire(ctx, path)
	if err != nil {
		return err
	}
	defer release()

	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open staged update: %w", err)
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return fmt.Errorf("hash staged update: %w", err)
	}
	if !bytes.Equal(hash.Sum(nil), want) {
		return fmt.Errorf("%w: %s", ErrChecksumMismatch, filepath.Base(path))
	}
	return nil
}

// sweepStaging removes staging directories an earlier process left beside the executable, keeping the one
// this engine still holds.
func (e *Engine) sweepStaging(parent, keep string) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		e.warn(err, "sweep-staging", map[string]any{"directory": parent})
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), stagingPrefix) {
			continue
		}
		dir := filepath.Join(parent, entry.Name())
		if keep != "" && platform.SamePathFold(dir, keep) {
			continue
		}
		e.removeStaging(dir)
	}
}

func (e *Engine) removeStaging(dir string) {
	if err := os.RemoveAll(dir); err != nil {
		e.warn(err, "remove-staging", map[string]any{"directory": dir})
	}
}

func (e *Engine) warn(err error, stage string, fields map[string]any) {
	warnSelfUpdate(e.log, err, stage, fields)
}

func warnSelfUpdate(log *infra.Log, err error, stage string, fields map[string]any) {
	_ = infra.ReportError(log, err, "SelfUpdate", infra.Diagnostic{
		Severity: infra.DiagnosticWarn, Operation: "self-update", Stage: stage, Fields: fields,
	})
}

// Restart starts the swap helper and, once it reports that it is waiting for this process, asks the
// application to quit. The application keeps running when the helper cannot be started.
func (e *Engine) Restart(ctx context.Context) error {
	e.downloadMu.Lock()
	if e.restarting {
		e.downloadMu.Unlock()
		return ErrRestartPending
	}
	if e.staged == "" {
		e.downloadMu.Unlock()
		return ErrNotReady
	}
	e.restarting = true
	staged, release := e.staged, e.stagedRelease
	e.downloadMu.Unlock()

	var token string
	var err error
	if e.prepareCompatibility != nil {
		token, err = e.prepareCompatibility(ctx, release.manifest)
	} else if e.checkCompatibility != nil {
		err = e.checkCompatibility(ctx, release.manifest)
	}
	if err == nil {
		err = verifyDigest(ctx, staged, release.digest)
	}
	if err == nil {
		err = e.restart(ctx, staged, token)
	}
	if err == nil {
		return nil
	}
	if token != "" && e.abortCompatibility != nil {
		e.abortCompatibility()
	}
	e.downloadMu.Lock()
	e.restarting = false
	e.downloadMu.Unlock()
	return err
}

// RestartForCompatibility stages only the build approved as part of the combined update.
// A failed handoff leaves any independently staged application update available.
func (e *Engine) RestartForCompatibility(ctx context.Context, version, token string) error {
	if token == "" {
		return errors.New("missing update resume token")
	}
	e.mu.Lock()
	approved := e.candidate
	e.mu.Unlock()
	if approved == nil || approved.info.Version != version {
		return ErrNoPendingRelease
	}
	e.downloadMu.Lock()
	defer e.downloadMu.Unlock()
	if e.restarting {
		return ErrRestartPending
	}
	ctx = infra.WithGitHubRefresh(ctx, true)
	pending, err := e.findRelease(ctx, approved.info.Channel == infra.UpdateChannelPrerelease, approved.tag, nil)
	if err != nil {
		return err
	}
	if pending == nil || pending.declaration != approved.declaration || !bytes.Equal(pending.digest, approved.digest) {
		return fmt.Errorf("approved desktop release %s changed or is unavailable", version)
	}
	staged, err := e.stage(ctx, pending, nil)
	if err != nil {
		return err
	}
	if err := e.restart(ctx, staged, token); err != nil {
		e.removeStaging(filepath.Dir(staged))
		return err
	}
	e.restarting = true
	return nil
}

func (e *Engine) restart(ctx context.Context, staged, token string) error {
	if token != "" {
		if decoded, err := hex.DecodeString(token); err != nil || len(decoded) != 32 {
			return errors.New("invalid update resume token")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	target, err := e.executable()
	if err != nil {
		return infra.AnnotateError(fmt.Errorf("resolve executable: %w", err), infra.Diagnostic{
			Operation: "self-update", Stage: "resolve-executable",
		})
	}

	fields := map[string]any{"executable": target, "staged": staged}
	readyPath := filepath.Join(filepath.Dir(staged), readyFileName)
	_ = os.Remove(readyPath)
	defer func() { _ = os.Remove(readyPath) }()
	env := append(os.Environ(),
		envHelper+"=1",
		envTarget+"="+target,
		envStaged+"="+staged,
		envParentPID+"="+strconv.Itoa(os.Getpid()),
		envReady+"="+readyPath,
		envLog+"="+e.helperLog,
		envResume+"="+token,
	)
	process, err := e.spawn(target, env)
	if err != nil {
		return infra.AnnotateError(fmt.Errorf("start update helper: %w", err), infra.Diagnostic{
			Operation: "self-update", Stage: "spawn-helper", Fields: fields,
		})
	}
	if err := waitForReady(ctx, readyPath, e.readyTimeout); err != nil {
		process.Abort()
		return infra.AnnotateError(err, infra.Diagnostic{
			Operation: "self-update", Stage: "helper-ready", Fields: fields,
		})
	}
	process.Detach()
	if e.staged != "" && e.staged != staged {
		e.removeStaging(filepath.Dir(e.staged))
	}

	// The helper keeps its claim even if the shutdown is vetoed: it still swaps the executable when this
	// process exits within its wait.
	e.quit()
	return nil
}

func waitForReady(ctx context.Context, path string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		payload, err := os.ReadFile(path)
		switch {
		case err == nil:
			status := strings.TrimSpace(string(payload))
			if status == helperReady {
				return nil
			}
			if detail, failed := strings.CutPrefix(status, helperErrorPrefix); failed {
				return fmt.Errorf("%w: %s", ErrHelperNotReady, strings.TrimSpace(detail))
			}
		case !errors.Is(err, os.ErrNotExist):
			return fmt.Errorf("%w: read readiness signal: %w", ErrHelperNotReady, err)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w within %s", ErrHelperNotReady, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
