package optiscaler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/singleflight"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/setting"
	"nahida.live/desktop/internal/transfer"
)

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
	downloads singleflight.Group
}

func New(opts Options) *OptiScaler { return &OptiScaler{opts: opts} }

func (o *OptiScaler) UseAppData(data *appdata.Store) { o.data.Store(data) }

type Progress struct {
	Version           string
	Downloaded, Total int64
	Done              bool
}

type Status struct {
	Selection
	Latest, Active string
	Versions       []string
	Builds         map[string]string
	Offline        bool
}

func (o *OptiScaler) releases(ctx context.Context, channel Channel, refresh bool) ([]release, error) {
	list, err := o.opts.GitHub.CachedReleases(
		infra.WithGitHubOperation(ctx, "optiscaler-releases"),
		channel.repo(),
		refresh,
	)
	if err != nil {
		return nil, err
	}
	return channel.releases(list)
}

func (o *OptiScaler) Selection(ctx context.Context, override Selection) (Selection, error) {
	if override == (Selection{}) {
		value, err := o.opts.Settings.Get(ctx, setting.KeyXXMIOptiScalerNightly)
		if err == nil && value == "" {
			value, err = o.opts.Settings.Get(ctx, setting.KeyXXMIOptiScalerVersion)
		}
		if err != nil {
			return Selection{}, err
		}
		pin, _ := value.(string)
		override = Selection{Channel: Stable, Pinned: pin}
		if pin == "nightly" {
			override = Selection{Channel: Nightly}
		} else if strings.HasPrefix(pin, "nightly-") {
			override.Channel = Nightly
		}
	}
	if !override.Valid() {
		return Selection{}, errors.New("unsupported OptiScaler version")
	}
	return override, nil
}

func (o *OptiScaler) cacheRoot(name string) (string, error) {
	data := o.data.Load()
	relative := filepath.Join(appdata.XXMIDir, "packages", name)
	root, err := data.Resolve(relative)
	if err != nil {
		return "", err
	}
	base, err := platform.PhysicalPath(data.Root())
	if err != nil {
		return "", err
	}
	resolved, err := platform.PhysicalPath(root)
	if err != nil {
		return "", err
	}
	if !platform.SamePathFold(resolved, filepath.Join(base, relative)) {
		return "", errors.New("invalid OptiScaler cache path")
	}
	return root, nil
}

func (o *OptiScaler) root(s Selection) (string, error) {
	if !s.Valid() {
		return "", errors.New("unsupported OptiScaler version")
	}
	if s.Channel == Nightly {
		return o.cacheRoot(filepath.Join("optiscaler", "nightly"))
	}
	return o.cacheRoot("optiscaler")
}

func installed(root string, channel Channel) ([]string, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var versions []string
	for _, entry := range entries {
		if !entry.IsDir() || !channel.supports(entry.Name()) {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, entry.Name(), manifestName)); err == nil {
			versions = append(versions, entry.Name())
		}
	}
	slices.SortFunc(versions, channel.newer)
	return versions, err
}

func (o *OptiScaler) Status(ctx context.Context, override Selection, refresh bool) (Status, error) {
	sel, err := o.Selection(ctx, override)
	if err != nil {
		return Status{}, err
	}
	root, err := o.root(sel)
	pin := sel.Pinned
	if err != nil {
		return Status{}, err
	}
	versions, err := installed(root, sel.Channel)
	if err != nil {
		return Status{}, err
	}
	status := Status{
		Selection: sel,
		Builds:    map[string]string{},
		Active:    activeVersion(ctx, root, sel.Pinned, versions),
	}

	releases, err := o.releases(ctx, sel.Channel, refresh)
	if err != nil {
		if refresh || infra.IsCancellationError(err) {
			return Status{}, err
		}
		status.Offline = true
	} else {
		status.Latest = releases[0].version
	}
	for i, r := range releases {
		if r.build != "" {
			status.Builds[r.version] = r.build
		}
		if sel.Channel != Nightly || i < 30 {
			versions = append(versions, r.version)
		}
	}
	if pin != "" {
		versions = append(versions, pin)
	}
	slices.SortFunc(versions, sel.Channel.newer)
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

func (o *OptiScaler) SetVersion(ctx context.Context, sel Selection) error {
	release, err := o.HoldVersion()
	if err != nil {
		return err
	}
	defer release()

	previous, err := o.Selection(ctx, Selection{})
	if err != nil {
		return err
	}
	if sel.Pinned != "" || sel.Channel != previous.Channel {
		if _, err := o.PrepareLaunch(ctx, sel); err != nil {
			return err
		}
	}
	version := sel.Pinned
	if sel.Channel == Nightly && version == "" {
		version = "nightly"
	}
	if sel.Channel == Nightly {
		err = o.opts.Settings.Set(ctx, setting.KeyXXMIOptiScalerNightly, version)
	} else {
		err = o.opts.Settings.SetStableOptiScalerVersion(ctx, version)
	}
	if err != nil {
		return err
	}
	o.notify()
	return nil
}

func (o *OptiScaler) Installed(ctx context.Context, sel Selection) (string, error) {
	root, err := o.root(sel)
	if err != nil {
		return "", err
	}
	versions, err := installed(root, sel.Channel)
	if err != nil {
		return "", err
	}
	if active := activeVersion(ctx, root, sel.Pinned, versions); active != "" {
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

func (o *OptiScaler) Install(ctx context.Context, sel Selection) error {
	root, err := o.root(sel)
	if err != nil {
		return err
	}
	_, err = o.resolve(ctx, root, sel)
	return err
}

func (o *OptiScaler) PrepareLaunch(ctx context.Context, sel Selection) (string, error) {
	root, err := o.root(sel)
	if err != nil {
		return "", err
	}
	dir, err := o.resolve(ctx, root, sel)
	if err == nil || sel.Pinned != "" || infra.IsCancellationError(err) || ctx.Err() != nil {
		return dir, err
	}

	versions, listErr := installed(root, sel.Channel)
	if listErr != nil {
		return "", errors.Join(err, listErr)
	}
	if version := activeVersion(ctx, root, sel.Pinned, versions); version != "" {
		return filepath.Join(root, version), nil
	}
	return "", err
}

func (o *OptiScaler) resolve(ctx context.Context, root string, sel Selection) (string, error) {
	pin := sel.Pinned
	if pin != "" {
		dir := filepath.Join(root, pin)
		if verify(ctx, dir, pin) == nil {
			return dir, nil
		}
	}
	releases, err := o.releases(ctx, sel.Channel, false)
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

	url := github.ReleaseFileURL(sel.Channel.repo(), selected.tag, selected.name)
	err = o.sharedDownload(ctx, dir, func(ctx context.Context) error {
		return o.opts.Transfer.RunDownload(ctx, "OptiScaler "+selected.version, dir, url,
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
	})
	return dir, err
}

func (o *OptiScaler) notify() {
	if o.opts.EventEmit != nil {
		o.opts.EventEmit("optiscaler:status")
	}
}

func (o *OptiScaler) sharedDownload(ctx context.Context, destination string, run func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// The transfer queue owns cancellation of the download. Callers only cancel their own wait.
	result := o.downloads.DoChan(destination, func() (any, error) { return nil, run(context.WithoutCancel(ctx)) })
	select {
	case <-ctx.Done():
		return ctx.Err()
	case completed := <-result:
		if err := ctx.Err(); err != nil {
			return err
		}
		return completed.Err
	}
}
