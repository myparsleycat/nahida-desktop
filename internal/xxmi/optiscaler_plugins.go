package xxmi

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/semver"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/optiscaler"
)

const (
	mfgPlugin = "MFGUnlocker.asi"
	mfgRecord = ".nahida-mfg.json"
)

var ErrPluginConflict = errors.New("OPTISCALER_PLUGIN_CONFLICT")

type OptiPlugins struct {
	Path              string
	Custom            bool
	Files             []string
	MFGVersion        string
	ManualMFG         bool
	MFGIncomplete     bool
	Update            bool
	MissingStreamline []string
}

type mfgInstall struct {
	Version          string `json:"version"`
	Digest           string `json:"sha256"`
	PreviousLoad     string `json:"previousLoad,omitempty"`
	ReplacingVersion string `json:"replacingVersion,omitempty"`
	ReplacingDigest  string `json:"replacingDigest,omitempty"`
}

func (m mfgInstall) installed(hash string) mfgInstall {
	if hash != "" && m.ReplacingDigest == hash {
		m.Version, m.Digest = m.ReplacingVersion, m.ReplacingDigest
	}
	return m
}

func (p *optiProfile) plugins(ctx context.Context) (OptiPlugins, error) {
	path, managed := p.pluginPath()
	state := OptiPlugins{Path: path, Custom: !managed}
	if !filepath.IsAbs(path) {
		return state, nil
	}
	release, err := diskio.AcquireDir(ctx, path)
	if err != nil {
		return state, err
	}
	defer release()
	var entries []os.DirEntry
	if managed {
		err = p.root.withDirectory(filepath.Join(p.libraries, "plugins"), false, 0, func(dir *os.Root) error {
			var readErr error
			entries, readErr = fs.ReadDir(dir.FS(), ".")
			return readErr
		})
	} else {
		entries, err = os.ReadDir(path)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return state, err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.EqualFold(filepath.Ext(entry.Name()), ".asi") {
			continue
		}
		state.Files = append(state.Files, entry.Name())
		if strings.EqualFold(entry.Name(), mfgPlugin) {
			state.ManualMFG = true
		}
	}
	if p.channel == optiscaler.Stable {
		return state, nil
	}
	if managed {
		data, _, err := p.root.readFile(filepath.Join(p.folder, mfgRecord))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return state, err
		}
		var record mfgInstall
		if json.Unmarshal(data, &record) == nil && record.Digest != "" && semver.IsValid("v"+record.Version) {
			if !state.ManualMFG {
				state.MFGIncomplete = true
			} else {
				hash, err := p.root.optiHash(filepath.Join(p.libraries, "plugins", mfgPlugin))
				if err != nil {
					return state, err
				}
				record = record.installed(hash)
				if hash == record.Digest && hash != "" {
					state.MFGVersion = record.Version
					state.ManualMFG = false
					state.Update = semver.Compare("v"+record.Version, "v"+optiscaler.MFGVersion) < 0
				}
			}
		}
	}
	for _, name := range streamlineFiles() {
		file := filepath.Join(p.libraries, "streamline", name)
		info, err := p.root.root.Lstat(file)
		if err != nil || validateInstallFile(info, file) != nil || info.Size() == 0 {
			state.MissingStreamline = append(state.MissingStreamline, name)
		}
	}
	return state, nil
}

func (x *XXMI) SetMFGUnlocker(
	ctx context.Context,
	key string,
	before OptiScalerProfile,
	install bool,
) (err error) {
	stage := "prepare"
	defer func() {
		if err != nil && !infra.IsCancellationError(err) {
			err = infra.ReportError(x.log, err, "XXMI.SetMFGUnlocker", infra.Diagnostic{
				Operation: "mfg-unlocker",
				Stage:     stage,
				Fields:    map[string]any{"importer": key, "install": install, "version": optiscaler.MFGVersion},
			})
		}
	}()
	return x.editOpti(
		ctx,
		key,
		&before,
		func(cfg ImporterConfig, root *installRoot, base string, sel optiscaler.Selection) (result error) {
			version := cfg.OptiScaler.Version
			if sel.Channel != optiscaler.Nightly {
				if !install {
					return ErrOptiScalerChanged
				}
				sel = optiscaler.Selection{Channel: optiscaler.Nightly}
				version = sel
			}
			var dir string
			if install {
				stage = "optiscaler"
				var err error
				dir, err = x.optiscaler.PrepareLaunch(ctx, sel)
				if err != nil {
					return err
				}
			}
			p, err := root.readOptiProfile(base, sel.Channel, dir)
			if err != nil {
				return err
			}
			if _, managed := p.pluginPath(); !managed {
				return ErrPluginConflict
			}
			var data []byte
			if install {
				stage = "download"
				data, err = x.optiscaler.MFGUnlocker(ctx)
				if err != nil {
					return err
				}
			}
			changes := optiChanges{root: root}
			defer changes.rollback(ctx, &result)
			stage = "deploy"
			if err := p.changeMFG(ctx, &changes, data, optiscaler.MFGVersion); err != nil {
				return err
			}
			stage = "save-version"
			return x.saveOptiVersion(ctx, key, cfg, version)
		},
	)
}

func (p *optiProfile) changeMFG(ctx context.Context, changes *optiChanges, data []byte, version string) error {
	state, err := p.plugins(ctx)
	if err != nil {
		return err
	}
	if state.Custom || state.ManualMFG {
		return ErrPluginConflict
	}
	if err := p.preparePlugins(); err != nil {
		return err
	}
	release, err := diskio.AcquireDir(ctx, filepath.Join(p.root.path, p.folder))
	if err != nil {
		return err
	}
	defer release()
	plugin := filepath.Join(p.libraries, "plugins", mfgPlugin)
	marker := filepath.Join(p.folder, mfgRecord)
	original, snapshot, err := p.root.readFile(plugin)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	old, recordSnapshot, err := p.root.readFile(marker)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var record mfgInstall
	if recordSnapshot != nil {
		if err := json.Unmarshal(old, &record); err != nil {
			return ErrPluginConflict
		}
	}
	if snapshot != nil {
		record = record.installed(snapshot.hash)
		if record.Digest != snapshot.hash || record.Version != state.MFGVersion {
			return ErrPluginConflict
		}
	} else if state.MFGVersion != "" || (recordSnapshot != nil) != state.MFGIncomplete {
		return ErrOptiScalerChanged
	}
	load, _ := p.doc.Option("Plugins", "LoadAsiPlugins")
	var next []byte
	if data == nil {
		if snapshot == nil && !state.MFGIncomplete {
			return ErrOptiScalerChanged
		}
		if provider, _ := p.doc.Option("FrameGen", "FGNvngxReplacement"); strings.EqualFold(provider, "MFGUnlocker") {
			p.doc.SetOption("FrameGen", "FGNvngxReplacement", "auto", false)
		}
		otherPlugins := slices.ContainsFunc(
			state.Files,
			func(name string) bool { return !strings.EqualFold(name, mfgPlugin) },
		)
		if !otherPlugins && strings.EqualFold(load, "true") &&
			slices.Contains([]string{"false", "auto"}, record.PreviousLoad) {
			p.doc.SetOption("Plugins", "LoadAsiPlugins", record.PreviousLoad, false)
		}
	} else {
		if snapshot != nil && semver.Compare("v"+record.Version, "v"+version) > 0 {
			return ErrPluginConflict
		}
		if !strings.EqualFold(load, "true") {
			record.PreviousLoad = strings.ToLower(load)
			if load == "" {
				record.PreviousLoad = "auto"
			}
		}
		p.doc.SetOption("Plugins", "LoadAsiPlugins", "true", false)
		updated := mfgInstall{Version: version, Digest: hashBytes(data), PreviousLoad: record.PreviousLoad}
		next, err = json.Marshal(updated)
		if err != nil {
			return err
		}

		// An interrupted upgrade can leave the old plugin beside the new record.
		staged := next
		if snapshot != nil && record.Digest != updated.Digest {
			updated.ReplacingVersion, updated.ReplacingDigest = record.Version, record.Digest
			staged, err = json.Marshal(updated)
			if err != nil {
				return err
			}
		}
		recordSnapshot, err = changes.checkpoint(ctx, marker, staged, old, recordSnapshot)
		if err != nil {
			return err
		}
		old = staged
	}
	if err := changes.replace(
		ctx,
		filepath.Join(p.folder, optiINI),
		p.doc.Bytes(),
		p.original,
		p.snapshot,
	); err != nil {
		return err
	}
	if err := changes.replace(ctx, plugin, data, original, snapshot); err != nil {
		return err
	}
	return changes.replace(ctx, marker, next, old, recordSnapshot)
}

func streamlineFiles() []string {
	return []string{
		"sl.interposer.dll",
		"sl.common.dll",
		"sl.dlss_g.dll",
		"sl.reflex.dll",
		"sl.pcl.dll",
		"nvngx_dlssg.dll",
	}
}
