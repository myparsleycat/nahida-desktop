package xxmi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
)

const signedLibrarySizeLimit = 64 << 20

var ErrLibsVerification = errors.New("XXMI_LIBS_VERIFICATION_FAILED")

var xxmiLibraryFiles = []string{"3dmloader.dll", "d3d11.dll", "d3dcompiler_47.dll"}

type xxmiLibraryManifest struct {
	Version    string            `json:"version"`
	Signatures map[string]string `json:"signatures"`
}

func (x *XXMI) EnsureLibsVersion(ctx context.Context, version string) error {
	x.packageMu.Lock()
	defer x.packageMu.Unlock()
	return x.ensureLibsVersionLocked(ctx, version)
}

// ensureLibsVersionLocked shares the package lock with importer installation.
func (x *XXMI) ensureLibsVersionLocked(ctx context.Context, version string) (returnErr error) {
	ctx = withDLLExclusionAttempt(ctx)
	ctx = infra.WithGitHubOperation(ctx, "xxmi-install-libraries")
	// Callers name the signed release itself; signedLibsOf maps a provider release to it.
	version = normalizeVersion(version)
	defer func() { x.recordLibsDownload("xxmi-libs@"+version, returnErr) }()
	if version == "" || version == "." || version == ".." || strings.ContainsAny(version, `\/:*?"<>|`) ||
		signedLibsVersion(version) != version {
		return errors.New("invalid XXMI libraries version")
	}
	root, err := x.cacheRoot()
	if err != nil {
		return err
	}
	parent := filepath.Join(root, "packages", "xxmi-libs")
	destination := filepath.Join(parent, version)
	if info, err := os.Lstat(destination); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("XXMI libraries cache is not a regular directory")
		}
		if verifyXXMILibsCache(destination, version) == nil {
			return x.reconcileVerifiedCacheDLLs(ctx, "xxmi-libs", version, xxmiLibraryFiles)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	releases, err := x.github.AllReleases(ctx, libsRepo)
	if err != nil {
		return err
	}
	var release *github.Release
	for i := range releases {
		if normalizeVersion(releases[i].TagName) == version {
			release = &releases[i]
			break
		}
	}
	if release == nil {
		return fmt.Errorf("XXMI libraries release %s not found", version)
	}
	signature := releaseSignature(release.Body)
	if signature == "" {
		return fmt.Errorf("%w: XXMI libraries release %s is unsigned", ErrLibsVerification, version)
	}
	assetName := "XXMI-PACKAGE-v" + version + ".zip"
	zipURL := releaseAssetURL(*release, assetName)
	if zipURL == "" {
		return fmt.Errorf("XXMI libraries asset %s not found", assetName)
	}
	progress, finish := x.packageDownloadProgress(ctx, "xxmi-libs", version)
	zipBytes, err := x.github.DownloadBytes(ctx, github.FileRequest{
		Repo: libsRepo, URL: zipURL, MaxSize: 256 << 20, Progress: progress,
	})
	finish(err)
	if err != nil {
		return fmt.Errorf("download XXMI libraries %s: %w", version, err)
	}
	if err := verifyPackageSignature(spectrumPublicKey, signature, zipBytes); err != nil {
		return fmt.Errorf("%w: XXMI libraries %s: %w", ErrLibsVerification, version, err)
	}
	manifestURL := releaseAssetURL(*release, "Manifest.json")
	var manifestBytes []byte
	if manifestURL != "" {
		manifestBytes, err = x.github.FetchFile(ctx, libsRepo, manifestURL, 1<<20)
		if err != nil {
			return err
		}
	}
	reader, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return err
	}
	if manifestBytes == nil {
		for _, entry := range reader.File {
			if entry.Name == "Manifest.json" {
				manifestBytes, err = readZipEntry(entry, 1<<20)
				if err != nil {
					return err
				}
				break
			}
		}
	}
	if len(manifestBytes) == 0 {
		return errors.New("XXMI libraries Manifest.json is missing")
	}
	manifest, err := decodeXXMILibraryManifest(manifestBytes, version)
	if err != nil {
		return err
	}
	entries := make(map[string][]byte, len(xxmiLibraryFiles))
	for _, entry := range reader.File {
		name := filepath.Base(entry.Name)
		if name != entry.Name {
			return fmt.Errorf("unexpected XXMI libraries archive path %q", entry.Name)
		}
		if !containsString(xxmiLibraryFiles, name) {
			continue
		}
		if _, exists := entries[name]; exists {
			return fmt.Errorf("duplicate XXMI library %q", name)
		}
		data, err := readZipEntry(entry, signedLibrarySizeLimit)
		if err != nil {
			return err
		}
		if err := verifyPackageSignature(spectrumPublicKey, manifest.Signatures[name], data); err != nil {
			return fmt.Errorf("%w: verify XXMI library %s: %w", ErrLibsVerification, name, err)
		}
		entries[name] = data
	}
	for _, name := range xxmiLibraryFiles {
		if _, exists := entries[name]; !exists {
			return fmt.Errorf("XXMI library %q is missing from the archive", name)
		}
	}
	return x.installSignedLibsCache(ctx, root, version, manifestBytes, entries)
}

func (x *XXMI) installSignedLibsCache(
	ctx context.Context, root, version string, manifest []byte, libraries map[string][]byte,
) (returnErr error) {
	parent := filepath.Join(root, "packages", "xxmi-libs")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(parent, version+".tmp-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	install := libsInstall{x: x, pkg: "xxmi-libs", version: version, staging: staging}
	defer install.settle(&returnErr)
	for _, name := range xxmiLibraryFiles {
		if err := install.writeVerifiedDLL(ctx, name, libraries[name]); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(staging, "Manifest.json"), manifest, 0o600); err != nil {
		return err
	}
	if err := verifyXXMILibsCache(staging, version); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return replaceCorruptLibsCache(root, staging, filepath.Join(parent, version), version)
}

func replaceCorruptLibsCache(root, staging, destination, version string) error {
	backup := ""
	if info, err := os.Lstat(destination); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("XXMI libraries cache is not a regular directory")
		}
		if verifyXXMILibsCache(destination, version) == nil {
			return nil
		}
		backupRoot := filepath.Join(root, "backups")
		if err := os.MkdirAll(backupRoot, 0o700); err != nil {
			return err
		}
		backup = filepath.Join(backupRoot, fmt.Sprintf("xxmi-libs-%s-corrupt-%d", version, time.Now().UnixNano()))
		if err := os.Rename(destination, backup); err != nil {
			return fmt.Errorf("back up corrupt XXMI libraries cache: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(staging, destination); err != nil {
		if backup != "" {
			return errors.Join(err, os.Rename(backup, destination))
		}
		return err
	}
	return nil
}

func verifyXXMILibsCache(folder, version string) error {
	data, err := os.ReadFile(filepath.Join(folder, "Manifest.json"))
	if err != nil {
		return err
	}
	manifest, err := decodeXXMILibraryManifest(data, version)
	if err != nil {
		return err
	}
	for _, name := range xxmiLibraryFiles {
		data, err := os.ReadFile(filepath.Join(folder, name))
		if err != nil {
			return err
		}
		if err := verifyPackageSignature(spectrumPublicKey, manifest.Signatures[name], data); err != nil {
			return fmt.Errorf("%w: XXMI library %s: %w", ErrLibsVerification, name, err)
		}
	}
	return nil
}

func decodeXXMILibraryManifest(data []byte, version string) (xxmiLibraryManifest, error) {
	var manifest xxmiLibraryManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return manifest, fmt.Errorf("%w: decode XXMI library manifest: %w", ErrLibsVerification, err)
	}
	if normalizeVersion(manifest.Version) != version {
		return manifest, fmt.Errorf(
			"%w: XXMI library manifest version mismatch: %q",
			ErrLibsVerification,
			manifest.Version,
		)
	}
	return manifest, nil
}

func releaseAssetURL(release github.Release, name string) string {
	for _, asset := range release.Assets {
		if asset.Name == name {
			return asset.BrowserDownloadURL
		}
	}
	return ""
}

func readZipEntry(entry *zip.File, maxBytes int64) ([]byte, error) {
	if entry.UncompressedSize64 > uint64(maxBytes) || !entry.Mode().IsRegular() {
		return nil, fmt.Errorf("invalid archive entry %q", entry.Name)
	}
	reader, err := entry.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	data, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("archive entry %q exceeds size limit", entry.Name)
	}
	return data, nil
}

func containsString(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}
