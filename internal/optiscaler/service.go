package optiscaler

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/mod/semver"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/transfer"
)

var repo = github.Repo{Owner: "optiscaler", Name: "OptiScaler"}

type Options struct {
	GitHub    *github.Client
	Archive   *infra.Archive
	Transfer  *transfer.Transfer
	Settings  *setting.Setting
	Log       *infra.Log
	EventEmit func(string, ...any)
}

type OptiScaler struct {
	opts      Options
	data      atomic.Pointer[appdata.Store]
	versionMu sync.Mutex
}

func New(opts Options) *OptiScaler { return &OptiScaler{opts: opts} }

func (o *OptiScaler) UseAppData(data *appdata.Store) { o.data.Store(data) }

type Progress struct {
	Version           string
	Downloaded, Total int64
	Done              bool
}

type Status struct {
	Pinned, Latest, Active string
	Versions               []string
	Offline                bool
}

type release struct {
	version, name, digest string
	size                  int64
}

// The external library layout relies on the 0.9.3+ OptiDllPath handling.
func supported(version string) bool {
	v := "v" + version
	return semver.IsValid(v) && semver.Canonical(v) == v && semver.Prerelease(v) == "" &&
		semver.MajorMinor(v) == "v0.9" && semver.Compare(v, "v0.9.3") >= 0
}

func newer(a, b string) int { return semver.Compare("v"+b, "v"+a) }

func stableReleases(list []github.Release) []release {
	var out []release
	for _, item := range list {
		version, ok := strings.CutPrefix(item.TagName, "v")
		if !ok || item.Draft || item.Prerelease || !supported(version) {
			continue
		}
		for _, asset := range item.Assets {
			name := strings.ToLower(asset.Name)
			digest, found := strings.CutPrefix(asset.Digest, "sha256:")
			if !strings.HasPrefix(name, "optiscaler_"+version+"-") || !strings.HasSuffix(name, ".7z") ||
				filepath.Base(name) != name || !found || len(digest) != 64 || asset.Size <= 0 || asset.Size > 256<<20 {
				continue
			}
			if _, err := hex.DecodeString(digest); err != nil {
				continue
			}
			out = append(out, release{version, asset.Name, strings.ToLower(digest), asset.Size})
			break
		}
	}
	slices.SortFunc(out, func(a, b release) int { return newer(a.version, b.version) })
	return out
}

func (o *OptiScaler) releases(ctx context.Context, refresh bool) ([]release, error) {
	ctx = infra.WithGitHubOperation(ctx, "optiscaler-releases")
	list, err := o.opts.GitHub.CachedReleases(ctx, repo, refresh)
	if err != nil {
		return nil, err
	}
	found := stableReleases(list)
	if len(found) == 0 {
		return nil, errors.New("no supported OptiScaler release")
	}
	return found, nil
}

func (o *OptiScaler) selection(ctx context.Context) (root, pin string, err error) {
	data := o.data.Load()
	root, err = data.Resolve(filepath.Join(appdata.XXMIDir, "packages", "optiscaler"))
	if err != nil {
		return "", "", err
	}
	base, err := platform.PhysicalPath(data.Root())
	if err != nil {
		return "", "", err
	}
	resolved, err := platform.PhysicalPath(root)
	if err != nil {
		return "", "", err
	}
	if !platform.SamePathFold(resolved, filepath.Join(base, appdata.XXMIDir, "packages", "optiscaler")) {
		return "", "", errors.New("invalid OptiScaler cache path")
	}

	value, err := o.opts.Settings.Get(ctx, setting.KeyXXMIOptiScalerVersion)
	if err != nil {
		return "", "", err
	}
	pin, _ = value.(string)
	if pin != "" && !supported(pin) {
		return "", "", errors.New("unsupported OptiScaler version")
	}
	return root, pin, nil
}

func installed(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var versions []string
	for _, entry := range entries {
		if !entry.IsDir() || !supported(entry.Name()) {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, entry.Name(), manifestName)); err == nil {
			versions = append(versions, entry.Name())
		}
	}
	slices.SortFunc(versions, newer)
	return versions, err
}

func (o *OptiScaler) Status(ctx context.Context, refresh bool) (Status, error) {
	root, pin, err := o.selection(ctx)
	if err != nil {
		return Status{}, err
	}
	versions, err := installed(root)
	if err != nil {
		return Status{}, err
	}
	status := Status{Pinned: pin, Active: activeVersion(ctx, root, pin, versions)}

	releases, err := o.releases(ctx, refresh)
	if err != nil {
		if refresh || infra.IsCancellationError(err) {
			return Status{}, err
		}
		status.Offline = true
	} else {
		status.Latest = releases[0].version
	}
	for _, r := range releases {
		versions = append(versions, r.version)
	}
	if pin != "" {
		versions = append(versions, pin)
	}
	slices.SortFunc(versions, newer)
	status.Versions = slices.Compact(versions)
	return status, nil
}

// HoldVersion excludes launcher resets for the entire download and version write.
func (o *OptiScaler) HoldVersion() (release func(), err error) {
	if !o.versionMu.TryLock() {
		return nil, errors.New("XXMI_BUSY")
	}
	return o.versionMu.Unlock, nil
}

func (o *OptiScaler) SetVersion(ctx context.Context, version string) error {
	release, err := o.HoldVersion()
	if err != nil {
		return err
	}
	defer release()

	if version != "" {
		if !supported(version) {
			return errors.New("unsupported OptiScaler version")
		}
		root, _, err := o.selection(ctx)
		if err != nil {
			return err
		}
		if _, err = o.resolve(ctx, root, version); err != nil {
			return err
		}
	}
	if err := o.opts.Settings.Set(ctx, setting.KeyXXMIOptiScalerVersion, version); err != nil {
		return err
	}
	o.notify()
	return nil
}

func (o *OptiScaler) Installed(ctx context.Context) (string, error) {
	root, pin, err := o.selection(ctx)
	if err != nil {
		return "", err
	}
	versions, err := installed(root)
	if err != nil {
		return "", err
	}
	if active := activeVersion(ctx, root, pin, versions); active != "" {
		return filepath.Join(root, active), nil
	}
	return "", errors.New("OPTISCALER_NOT_INSTALLED")
}

func activeVersion(ctx context.Context, root, pin string, versions []string) string {
	for _, version := range versions {
		if (pin == "" || pin == version) && verify(ctx, filepath.Join(root, version), version) == nil {
			return version
		}
	}
	return ""
}

func (o *OptiScaler) Install(ctx context.Context) error {
	root, pin, err := o.selection(ctx)
	if err != nil {
		return err
	}
	_, err = o.resolve(ctx, root, pin)
	return err
}

func (o *OptiScaler) PrepareLaunch(ctx context.Context) (string, error) {
	root, pin, err := o.selection(ctx)
	if err != nil {
		return "", err
	}
	dir, err := o.resolve(ctx, root, pin)
	if err == nil || pin != "" || infra.IsCancellationError(err) || ctx.Err() != nil {
		return dir, err
	}

	versions, listErr := installed(root)
	if listErr != nil {
		return "", errors.Join(err, listErr)
	}
	if version := activeVersion(ctx, root, pin, versions); version != "" {
		return filepath.Join(root, version), nil
	}
	return "", err
}

func (o *OptiScaler) resolve(ctx context.Context, root, pin string) (string, error) {
	if pin != "" {
		dir := filepath.Join(root, pin)
		if verify(ctx, dir, pin) == nil {
			return dir, nil
		}
	}
	releases, err := o.releases(ctx, false)
	if err != nil {
		return "", err
	}
	selected := releases[0]
	if pin != "" {
		i := slices.IndexFunc(releases, func(r release) bool { return r.version == pin })
		if i < 0 {
			return "", fmt.Errorf("OptiScaler %s unavailable", pin)
		}
		selected = releases[i]
	}
	dir := filepath.Join(root, selected.version)
	if pin == "" && verify(ctx, dir, selected.version) == nil {
		return dir, nil
	}

	url := github.ReleaseFileURL(repo, "v"+selected.version, selected.name)
	err = o.opts.Transfer.RunDownload(ctx, "OptiScaler "+selected.version, dir, url,
		func(ctx context.Context, progress func(int64, int64)) error {
			if verify(ctx, dir, selected.version) == nil {
				return nil
			}
			return o.download(ctx, root, dir, selected, url, progress)
		}, func(err error) error {
			if err == nil {
				o.notify()
				return nil
			}
			return infra.ReportError(o.opts.Log, err, "OptiScaler.Install", infra.Diagnostic{
				Operation: "optiscaler", Stage: "install",
				Fields: map[string]any{"version": selected.version, "path": dir, "url": infra.SanitizeLogURL(url)},
			})
		})
	return dir, err
}

func (o *OptiScaler) notify() {
	if o.opts.EventEmit != nil {
		o.opts.EventEmit("optiscaler:status")
	}
}
