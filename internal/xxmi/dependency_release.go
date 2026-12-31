package xxmi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"nahida.live/desktop/internal/compatibility"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/platform"
)

const (
	dependencyManifest = "dependencies.json"
	dependencyLimit    = 32 << 20
)

var dependencyID = regexp.MustCompile("^[a-z][a-z0-9_]*$")
var dependencyVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

type DependencyPackage struct {
	ID   string   `json:"id"`
	Name string   `json:"name"`
	APIs []string `json:"apis"`
}

type dependencyCatalog struct {
	Schema    int
	Component string
	Source    string
	Version   string
	Asset     string
	Packages  []DependencyPackage
}

type dependencyRelease struct {
	Manifest []byte
	Digest   string
}

func (cfg ImporterConfig) DependencyRenderer(key string) string {
	if !rendererBeyondD3D11(key, cfg) {
		return "dx11"
	}
	if key == "ZZMI" {
		return "dx12"
	}
	return "default"
}

func (cfg *ImporterConfig) SetDependency(key, id string, enabled bool) {
	renderer := cfg.DependencyRenderer(key)
	if cfg.Dependencies == nil {
		cfg.Dependencies = make(map[string]map[string]bool)
	}
	if cfg.Dependencies[renderer] == nil {
		cfg.Dependencies[renderer] = make(map[string]bool)
	}
	cfg.Dependencies[renderer][id] = enabled
}

func dependencyIdentity(key string, cfg ImporterConfig) releaseIdentity {
	source, _ := PackageSource(key, cfg)
	id := releaseIdentity{Component: "importer:" + key, Source: source}
	if v := selectedInstalledPackage(key, cfg); v != nil {
		id.Version = normalizeVersion(*v)
	}
	return id
}

func parseDependencies(data []byte, id releaseIdentity) (dependencyCatalog, error) {
	var catalog dependencyCatalog
	if err := json.Unmarshal(data, &catalog); err != nil {
		return catalog, err
	}
	key := strings.TrimPrefix(id.Component, "importer:")
	if catalog.Schema != 1 || catalog.Component != "deps:"+key || catalog.Source != id.Source ||
		!dependencyVersion.MatchString(catalog.Version) || len(catalog.Packages) == 0 ||
		catalog.Asset != key+"-DEPS-v"+catalog.Version+".zip" {
		return catalog, errors.New("invalid importer dependency manifest")
	}
	ids, folders := map[string]bool{}, map[string]bool{}
	for _, pkg := range catalog.Packages {
		name := strings.ToLower(pkg.Name)
		if !dependencyID.MatchString(pkg.ID) || ids[pkg.ID] || folders[name] ||
			!new(platform.FS).IsValidWindowsFilename(pkg.Name) ||
			len(pkg.APIs) == 0 {
			return catalog, fmt.Errorf("invalid dependency %q", pkg.ID)
		}
		for i, api := range pkg.APIs {
			if (api != "dx11" && api != "dx12" && api != "vulkan") || slices.Contains(pkg.APIs[:i], api) {
				return catalog, fmt.Errorf("invalid dependency API %q", api)
			}
		}
		ids[pkg.ID], folders[name] = true, true
	}
	return catalog, nil
}

func (x *XXMI) verifyDependencies(
	ctx context.Context,
	id releaseIdentity,
	s signedDeclaration,
	dep dependencyRelease,
) (dependencyCatalog, error) {
	catalog, err := parseDependencies(dep.Manifest, id)
	if err != nil {
		return catalog, err
	}
	digest, err := hex.DecodeString(dep.Digest)
	if err != nil || len(digest) != sha256.Size {
		return catalog, errors.New("invalid DEPS digest")
	}
	claim, err := id.claim(s)
	if err != nil {
		return catalog, err
	}
	manifestHash := sha256.Sum256(dep.Manifest)
	claim.subjects[dependencyManifest] = manifestHash[:]
	claim.subjects[catalog.Asset] = digest
	_, err = x.verifyProvenance(ctx, claim, []json.RawMessage{s.Bundle}, trustOffline)
	return catalog, err
}

type dependencySource struct {
	dependencyCatalog
	digest string
	dir    string
	tag    string
	repo   github.Repo
}

func (x *XXMI) dependencySource(ctx context.Context, id releaseIdentity) (dependencySource, error) {
	var source dependencySource
	if id.Version == "" || id.Source != compatibility.Fork {
		return source, nil
	}
	repo, _, _, err := id.repository()
	if err != nil {
		return source, err
	}
	root, err := x.cacheRoot()
	if err != nil {
		return source, err
	}
	dir := filepath.Join(root, "dependencies", hashBytes([]byte(id.Component+"\x00"+id.Source+"\x00"+id.Version)))
	path := filepath.Join(dir, "release.json")
	if data, readErr := os.ReadFile(path); readErr == nil && len(data) < 1<<20 {
		var dep dependencyRelease
		if json.Unmarshal(data, &dep) == nil {
			if s, e := x.loadDeclaration(id); e == nil {
				if catalog, e := x.verifyDependencies(ctx, id, s, dep); e == nil {
					return dependencySource{catalog, dep.Digest, dir, s.Tag, repo}, nil
				}
			}
		}
	}
	releases, err := x.github.CachedReleases(ctx, repo, false)
	if err != nil {
		return source, err
	}
	for _, r := range releases {
		if r.Draft || normalizeVersion(r.TagName) != id.Version {
			continue
		}
		url := releaseAssetURL(r, dependencyManifest)
		if url == "" {
			return source, nil
		}
		s, err := x.releaseDeclaration(ctx, id, r)
		if err != nil {
			return source, err
		}
		data, err := x.github.FetchFile(ctx, repo, url, 256<<10)
		if err != nil {
			return source, err
		}
		if _, err := verifyReleaseDigest(r, dependencyManifest, data); err != nil {
			return source, err
		}
		catalog, err := parseDependencies(data, id)
		if err != nil {
			return source, err
		}
		dep := dependencyRelease{Manifest: data}
		for _, a := range r.Assets {
			if a.Name == catalog.Asset && strings.HasPrefix(a.Digest, "sha256:") {
				dep.Digest = strings.TrimPrefix(a.Digest, "sha256:")
			}
		}
		if _, err = x.verifyDependencies(ctx, id, s, dep); err != nil {
			return source, err
		}
		encoded, err := json.Marshal(dep)
		if err != nil {
			return source, err
		}
		if err = os.MkdirAll(dir, 0700); err != nil {
			return source, err
		}
		if err = platform.WriteFileAtomic(path, encoded, 0600); err != nil {
			return source, err
		}
		return dependencySource{catalog, dep.Digest, dir, s.Tag, repo}, nil
	}
	return source, fmt.Errorf("%s %s: release unavailable", id.Component, id.Version)
}

func (x *XXMI) dependencyFiles(ctx context.Context, s dependencySource) (map[string]map[string][]byte, error) {
	path := filepath.Join(s.dir, s.Asset)
	var data []byte
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Size() <= dependencyLimit {
		cached, readErr := os.ReadFile(path)
		if readErr == nil && hashBytes(cached) == s.digest {
			data = cached
		}
	}
	if data == nil {
		var err error
		data, err = x.github.DownloadBytes(
			ctx,
			github.FileRequest{
				Repo:    s.repo,
				URL:     github.ReleaseFileURL(s.repo, s.tag, s.Asset),
				MaxSize: dependencyLimit,
			},
		)
		if err != nil {
			return nil, err
		}
		if hashBytes(data) != s.digest {
			return nil, errors.New("DEPS archive digest mismatch")
		}
		if err = platform.WriteFileAtomic(path, data, 0600); err != nil {
			return nil, err
		}
	}
	return s.unpack(ctx, data)
}

func (c dependencyCatalog) unpack(ctx context.Context, data []byte) (map[string]map[string][]byte, error) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	ids := map[string]string{}
	for _, p := range c.Packages {
		ids[p.Name] = p.ID
	}
	files := map[string]map[string][]byte{}
	names := map[string]bool{}
	remaining := int64(dependencyLimit)
	for _, f := range archive.File {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := strings.TrimSuffix(f.Name, "/")
		folder, _, hasPath := strings.Cut(name, "/")
		id := ids[folder]
		folded := strings.ToLower(name)
		if id == "" || names[folded] || !fs.ValidPath(name) || !filepath.IsLocal(name) || f.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("invalid DEPS entry %q", f.Name)
		}
		names[folded] = true
		for part := range strings.SplitSeq(name, "/") {
			if !new(platform.FS).IsValidWindowsFilename(part) {
				return nil, fmt.Errorf("invalid DEPS filename %q", part)
			}
		}
		if f.FileInfo().IsDir() {
			continue
		}
		if !hasPath {
			return nil, fmt.Errorf("invalid DEPS file %q", f.Name)
		}
		content, err := readZipEntry(f, remaining)
		if err != nil {
			return nil, err
		}
		remaining -= int64(len(content))
		if files[id] == nil {
			files[id] = map[string][]byte{}
		}
		files[id][filepath.FromSlash(name)] = content
	}
	if len(files) != len(ids) {
		return nil, errors.New("missing DEPS package")
	}
	return files, nil
}
