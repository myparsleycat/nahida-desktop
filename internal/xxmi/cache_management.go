package xxmi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"nahida.live/desktop/internal/compatibility"

	"nahida.live/desktop/internal/diskio"
)

type CachedLibs struct {
	Provider   string `json:"provider"`
	Version    string `json:"version"`
	Referenced bool   `json:"referenced"`
	// InUse marks the version selected for a launch; Referenced also protects older deployed versions.
	InUse bool `json:"inUse"`
}

type LegacyRuntimeInfo struct {
	ID     string              `json:"id"`
	Source LegacyRuntimeSource `json:"source"`
}

type cachedLibsReferences struct {
	releases   map[string]bool
	unresolved map[string]bool
}

func (r cachedLibsReferences) add(release libsRelease, inUse bool) {
	if release.version != "" {
		id := strings.ToLower(release.id())
		r.releases[id] = inUse || r.releases[id]
	}
}

func (x *XXMI) ListCachedLibs(ctx context.Context) ([]CachedLibs, error) {
	root, err := x.cacheRoot()
	if err != nil {
		return nil, err
	}
	return x.listCachedLibs(ctx, root)
}

func (x *XXMI) listCachedLibs(ctx context.Context, root string) ([]CachedLibs, error) {
	result := []CachedLibs{}
	var listingErr error
	for _, provider := range libsProviders {
		cached, err := listProviderCachedLibs(root, provider)
		result = append(result, cached...)
		listingErr = errors.Join(listingErr, err)
	}
	if len(result) == 0 {
		return result, listingErr
	}

	referenced, err := x.libsCacheReferences(ctx)
	if err != nil {
		for i := range result {
			result[i].Referenced = true
		}
		return result, errors.Join(listingErr, err)
	}
	for i := range result {
		entry := &result[i]
		spec, _ := lookupLibsProvider(entry.Provider)
		release := libsRelease{spec: spec, version: entry.Version}
		inUse, known := referenced.releases[strings.ToLower(release.id())]
		entry.InUse = inUse
		entry.Referenced = known || referenced.unresolved[spec.id]
	}
	return result, listingErr
}

func listProviderCachedLibs(root string, provider libsProviderSpec) ([]CachedLibs, error) {
	parent := filepath.Join(root, "packages", provider.packageID())
	info, err := os.Lstat(parent)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || isInstallReparsePoint(info) {
		return nil, fmt.Errorf("invalid XXMI libraries cache directory %q", parent)
	}
	entries, err := os.ReadDir(parent)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	cached := make([]CachedLibs, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || strings.Contains(entry.Name(), ".tmp-") {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !isInstallReparsePoint(info) {
			cached = append(cached, CachedLibs{Provider: provider.id, Version: entry.Name()})
		}
	}
	slices.SortFunc(cached, func(a, b CachedLibs) int {
		if order, ok := compatibility.Compare(b.Version, a.Version); ok && order != 0 {
			return order
		}
		_, _, validA := compatibility.Version(a.Version)
		_, _, validB := compatibility.Version(b.Version)
		if validA != validB {
			if validA {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.Version, a.Version)
	})
	return cached, nil
}

func (x *XXMI) PruneLibsCache(ctx context.Context) ([]string, error) {
	x.updateMu.Lock()
	defer x.updateMu.Unlock()
	x.customDLLMu.Lock()
	defer x.customDLLMu.Unlock()
	x.packageMu.Lock()
	defer x.packageMu.Unlock()

	acquired := make([]string, 0, len(importerPackages))
	defer func() {
		for _, key := range acquired {
			x.releaseImporter(key)
		}
	}()
	for key := range importerPackages {
		if !x.acquireImporter(key) {
			return nil, errors.New("XXMI_BUSY")
		}
		acquired = append(acquired, key)
	}

	cacheRoot, err := x.cacheRoot()
	if err != nil {
		return nil, err
	}
	entries, err := x.listCachedLibs(ctx, cacheRoot)
	if err != nil {
		return nil, err
	}
	removed := []string{}
	if len(entries) == 0 {
		return removed, nil
	}
	client, err := x.settingsClient()
	if err != nil {
		return nil, err
	}
	root, err := openInstallRoot(cacheRoot)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.root.Close() }()
	for _, entry := range entries {
		if entry.Referenced {
			continue
		}
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		spec, _ := lookupLibsProvider(entry.Provider)
		x.defenderMu.Lock()
		err := x.removeDefenderCacheExclusions(ctx, client, defenderCachePrefix+spec.packageID()+":"+entry.Version+":")
		x.defenderMu.Unlock()
		if err != nil {
			return removed, err
		}
		relative := filepath.Join("packages", spec.packageID(), entry.Version)
		release, err := diskio.AcquireDir(ctx, filepath.Join(cacheRoot, relative))
		if err != nil {
			return removed, err
		}
		err = root.removeAll(relative)
		release()
		if err != nil {
			return removed, err
		}
		removed = append(removed, entry.Version)
	}
	return removed, nil
}

func (x *XXMI) libsCacheReferences(ctx context.Context) (cachedLibsReferences, error) {
	referenced := cachedLibsReferences{releases: map[string]bool{}, unresolved: map[string]bool{}}
	client, err := x.settingsClient()
	if err != nil {
		return referenced, err
	}
	rows, err := client.XXMIImporters.List(ctx)
	if err != nil {
		return referenced, err
	}
	signed, _ := lookupLibsProvider(signedLibsProvider)
	// The shared selection can be cached before any importer is configured.
	configs := []ImporterConfig{{Enabled: true, Mode: RuntimeXXMI, XXMIVersion: VersionPin{Follow: followShared}}}
	for _, row := range rows {
		cfg, err := x.GetImporterConfig(ctx, row.Key)
		if err != nil {
			return referenced, err
		}
		configs = append(configs, cfg)
	}

	for _, cfg := range configs {
		if err := ctx.Err(); err != nil {
			return referenced, err
		}
		if cfg.ImporterFolder != "" {
			data, err := os.ReadFile(filepath.Join(cfg.ImporterFolder, runtimeManifestName))
			switch {
			case err == nil:
				var manifest runtimeManifest
				if json.Unmarshal(data, &manifest) != nil {
					for _, spec := range libsProviders {
						referenced.unresolved[spec.id] = true
					}
				} else {
					referenced.add(libsRelease{spec: signed, version: manifest.signedLibsVersion()}, false)
					for _, source := range []string{manifest.Source, manifest.Provider, manifest.ProviderRuntime} {
						if spec, version, err := parseProviderSource(source); err == nil {
							referenced.add(libsRelease{spec: spec, version: version}, false)
						}
					}
				}
			case !errors.Is(err, os.ErrNotExist):
				return referenced, err
			}
		}

		pin, _, err := x.libsPin(ctx, cfg)
		if err != nil {
			return referenced, err
		}
		var pinProvider libsProviderSpec
		if pin != "" {
			pinProvider, err = x.pinProvider(ctx, cfg)
			if err != nil {
				return referenced, err
			}
			referenced.add(libsRelease{spec: pinProvider, version: pin}, false)
		}

		releases, err := x.libsReleases(ctx, cfg)
		for _, release := range releases {
			referenced.add(release, cfg.Enabled)
		}
		if err != nil {
			provider, providerErr := x.libsProvider(ctx, cfg)
			if providerErr != nil {
				return referenced, providerErr
			}
			referenced.unresolved[provider.id] = true
		}
		// A pin can still name a signed dependency when the fork release or the legacy injector is unavailable.
		if pin != "" && len(releases) == 0 && !pinProvider.selfContained(pin) {
			version, err := x.signedLibsOf(ctx, pinProvider, pin, cfg.ImporterFolder)
			if err != nil {
				referenced.unresolved[signed.id] = true
			}
			referenced.add(libsRelease{spec: signed, version: version}, false)
		}
	}
	return referenced, ctx.Err()
}

func (x *XXMI) GetLegacyRuntimes(ctx context.Context) ([]LegacyRuntimeInfo, error) {
	root, err := x.cacheRoot()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(root, "packages", "legacy-3dmigoto"))
	if errors.Is(err, os.ErrNotExist) {
		return []LegacyRuntimeInfo{}, nil
	}
	if err != nil {
		return nil, err
	}
	result := make([]LegacyRuntimeInfo, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !entry.IsDir() || len(entry.Name()) != 12 || strings.Trim(entry.Name(), "0123456789abcdef") != "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, "packages", "legacy-3dmigoto", entry.Name(), "source.json"))
		if err != nil {
			return nil, err
		}
		var source LegacyRuntimeSource
		if err := json.Unmarshal(data, &source); err != nil {
			return nil, err
		}
		result = append(result, LegacyRuntimeInfo{ID: entry.Name(), Source: source})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Source.FetchedAt > result[j].Source.FetchedAt })
	return result, nil
}
