package xxmi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"nahida.live/desktop/internal/modini"
	"nahida.live/desktop/internal/optiscaler"
	"nahida.live/desktop/internal/platform"
)

type optiProfile struct {
	root      *installRoot
	channel   optiscaler.Channel
	folder    string
	libraries string
	doc       *modini.Document
	original  []byte
	snapshot  *installFileSnapshot
}

func optiFolders(base string, channel optiscaler.Channel) (folder, libraries string) {
	if channel == optiscaler.Nightly {
		folder = filepath.Join(base, "nightly")
		return folder, filepath.Join(folder, "OptiScaler")
	}
	return base, base
}

func (r *installRoot) readOptiProfile(base string, channel optiscaler.Channel, dir string) (*optiProfile, error) {
	folder, libraries := optiFolders(base, channel)
	p := &optiProfile{root: r, channel: channel, folder: folder, libraries: libraries}
	data, snapshot, err := r.readFile(filepath.Join(p.folder, optiINI))
	if err == nil {
		p.original, p.snapshot, p.doc = data, snapshot, modini.Parse(data)
		return p, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if dir != "" {
		data, err = os.ReadFile(filepath.Join(dir, optiINI))
		if err != nil {
			return nil, err
		}
	}
	p.doc = modini.Parse(data)
	p.doc.SetOption("Plugins", "LoadAsiPlugins", "false", false)
	if channel == optiscaler.Nightly {
		stable, _, err := r.readFile(filepath.Join(base, optiINI))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for i, value := range readOptiSettings(modini.Parse(stable)) {
			field := OptiScalerField(i)
			if field >= OptiFrameGen && field <= OptiFGOutput || field >= OptiLoadASI || value == "auto" ||
				!field.Valid(value, channel) {
				continue
			}
			p.doc.SetOption(optiFields[i].section, field.Key(), value, false)
		}
	}
	return p, nil
}

func (p *optiProfile) pluginPath() (string, bool) {
	path, _ := p.doc.Option("Plugins", "Path")
	managed, _ := p.doc.Option("NahidaDesktop", "ManagedPluginPath")
	target := filepath.Join(p.root.path, p.libraries, "plugins")
	if path == "" || strings.EqualFold(path, "auto") || platform.SamePathFold(path, target) ||
		platform.SamePathFold(path, managed) {
		return target, true
	}
	if !filepath.IsAbs(path) && p.channel == optiscaler.Nightly {
		path = filepath.Join(p.root.path, p.folder, path)
	}
	return path, false
}

func (p *optiProfile) preparePlugins() error {
	path, managed := p.pluginPath()
	if !managed {
		p.doc.RemoveOption("NahidaDesktop", "ManagedPluginPath")
		return nil
	}
	if err := p.root.mkdirAll(filepath.Join(p.libraries, "plugins"), 0700); err != nil {
		return err
	}
	p.doc.SetOption("Plugins", "Path", path, false)
	p.doc.SetOption("NahidaDesktop", "ManagedPluginPath", path, false)
	return nil
}

func (r *installRoot) writeOptiFile(
	ctx context.Context,
	name string,
	data []byte,
	snapshot *installFileSnapshot,
) error {
	if snapshot == nil {
		snapshot = &installFileSnapshot{}
	}
	err := r.writeFileAtomic(ctx, name, bytes.NewReader(data), 0600, snapshot)
	if errors.Is(err, os.ErrExist) {
		return ErrOptiScalerChanged
	}
	return err
}

func (p *optiProfile) save(ctx context.Context) error {
	if p.snapshot != nil && !p.doc.Changed() {
		return nil
	}
	return p.root.writeOptiFile(ctx, filepath.Join(p.folder, optiINI), p.doc.Bytes(), p.snapshot)
}

type OptiScalerProfile struct {
	base      string
	Selection optiscaler.Selection
	Values    OptiScalerSettings
	Plugins   OptiPlugins
}

func (x *XXMI) OptiScalerSettings(ctx context.Context, key string) (OptiScalerProfile, error) {
	spec, ok := lookupImporterPackage(key)
	if !ok {
		return OptiScalerProfile{}, errors.New("unknown XXMI importer")
	}
	cfg, err := x.GetImporterConfig(ctx, spec.key)
	if err != nil {
		return OptiScalerProfile{}, err
	}
	sel, err := x.optiscaler.Selection(ctx, cfg.OptiScaler.Version)
	if err != nil {
		return OptiScalerProfile{}, err
	}
	base, folder, err := x.optiLocation(ctx, spec.key, cfg.GameFolder)
	if err != nil {
		return OptiScalerProfile{}, err
	}
	result := OptiScalerProfile{Selection: sel, base: filepath.Join(base, folder)}
	root, err := openInstallRoot(base)
	if errors.Is(err, os.ErrNotExist) {
		_, libs := optiFolders(result.base, sel.Channel)
		result.Values = readOptiSettings(modini.Parse(nil))
		result.Values[OptiLoadASI] = "false"
		result.Plugins.Path = filepath.Join(libs, "plugins")
		if sel.Channel == optiscaler.Nightly {
			result.Plugins.MissingStreamline = streamlineFiles()
		}
		return result, nil
	}
	if err != nil {
		return OptiScalerProfile{}, err
	}
	defer func() { _ = root.Close() }()
	profile, err := root.readOptiProfile(folder, sel.Channel, "")
	if err != nil {
		return OptiScalerProfile{}, err
	}
	result.Values = readOptiSettings(profile.doc)
	result.Plugins, err = profile.plugins(ctx)
	return result, err
}

func (x *XXMI) editOpti(
	ctx context.Context,
	key string,
	before *OptiScalerProfile,
	edit func(ImporterConfig, *installRoot, string, optiscaler.Selection) error,
) error {
	spec, ok := lookupImporterPackage(key)
	if !ok {
		return errors.New("unknown XXMI importer")
	}
	key = spec.key
	if !x.acquireImporter(key) {
		return errors.New("XXMI_BUSY")
	}
	defer x.releaseImporter(key)
	release, err := x.optiscaler.HoldVersion()
	if err != nil {
		return err
	}
	defer release()
	cfg, err := x.GetImporterConfig(ctx, key)
	if err != nil {
		return err
	}
	running, err := x.runningImporters(ctx, map[string][]string{key: cfg.gameProcessNames(key)})
	if err != nil {
		return err
	}
	if running[key] {
		return errors.New("XXMI_GAME_RUNNING")
	}
	sel, err := x.optiscaler.Selection(ctx, cfg.OptiScaler.Version)
	if err != nil {
		return err
	}
	base, folder, err := x.optiLocation(ctx, key, cfg.GameFolder)
	if err != nil {
		return err
	}
	if before != nil && (sel != before.Selection || !platform.SamePathFold(before.base, filepath.Join(base, folder))) {
		return ErrOptiScalerChanged
	}
	root, err := ensureInstallRoot(base)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return edit(cfg, root, folder, sel)
}

// Older importer editors rewrite the entire config and discard unknown fields.
func optiVersionKey(key string) string {
	return "xxmi_opti_scaler_version_" + strings.ToLower(strings.TrimSpace(key))
}

func (x *XXMI) saveOptiVersion(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	version optiscaler.Selection,
) error {
	if cfg.OptiScaler.Version == version {
		return nil
	}
	client, err := x.settingsClient()
	if err != nil {
		return err
	}
	if version == (optiscaler.Selection{}) {
		return client.Settings.Delete(ctx, optiVersionKey(key))
	}
	data, err := json.Marshal(version)
	if err != nil {
		return err
	}
	return client.Settings.Upsert(ctx, optiVersionKey(key), new(string(data)))
}

func (x *XXMI) SetOptiScalerVersion(ctx context.Context, key string, version optiscaler.Selection) error {
	return x.editOpti(ctx, key, nil, func(cfg ImporterConfig, _ *installRoot, _ string, _ optiscaler.Selection) error {
		if version != (optiscaler.Selection{}) {
			if _, err := x.optiscaler.PrepareLaunch(ctx, version); err != nil {
				return err
			}
		}
		return x.saveOptiVersion(ctx, key, cfg, version)
	})
}

func (x *XXMI) SaveOptiScalerSettings(
	ctx context.Context,
	key string,
	before OptiScalerProfile,
	after OptiScalerSettings,
) (string, error) {
	var path string
	err := x.editOpti(
		ctx,
		key,
		&before,
		func(_ ImporterConfig, root *installRoot, folder string, sel optiscaler.Selection) error {
			dir, err := x.optiscaler.Installed(ctx, sel)
			if err != nil {
				return err
			}
			p, err := root.readOptiProfile(folder, sel.Channel, dir)
			if err != nil {
				return err
			}
			if err := mergeOptiSettings(p.doc, before.Values, after, sel.Channel); err != nil {
				return err
			}
			if err := p.preparePlugins(); err != nil {
				return err
			}
			path = filepath.Join(root.path, p.folder, optiINI)
			return p.save(ctx)
		},
	)
	return path, err
}

func (x *XXMI) OptiScalerFolder(
	ctx context.Context,
	key string,
	before OptiScalerProfile,
	streamline bool,
) (string, error) {
	var path string
	err := x.editOpti(
		ctx,
		key,
		&before,
		func(_ ImporterConfig, root *installRoot, folder string, current optiscaler.Selection) error {
			p, err := root.readOptiProfile(folder, current.Channel, "")
			if err != nil {
				return err
			}
			if streamline {
				if current.Channel != optiscaler.Nightly {
					return ErrOptiScalerChanged
				}
				path = filepath.Join(root.path, p.libraries, "streamline")
				return root.mkdirAll(filepath.Join(p.libraries, "streamline"), 0700)
			}
			var managed bool
			path, managed = p.pluginPath()
			if !managed {
				if !filepath.IsAbs(path) {
					return ErrPluginConflict
				}
				info, err := os.Stat(path)
				if err != nil {
					return err
				}
				if !info.IsDir() {
					return ErrPluginConflict
				}
				return nil
			}
			return root.mkdirAll(filepath.Join(p.libraries, "plugins"), 0700)
		},
	)
	return path, err
}
