package xxmi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"nahida.live/desktop/internal/platform"
)

const runtimeManifestName = ".nahida-runtime.json"

var errNoCachedLegacyRuntime = errors.New("no legacy runtime is cached")

type runtimeManifest struct {
	Mode        RuntimeMode       `json:"mode"`
	Source      string            `json:"source"`
	Files       map[string]string `json:"files"`
	UserManaged map[string]string `json:"userManaged,omitempty"`
	// Custom is the cached custom d3d11.dll this deployment wrote. The file is listed in UserManaged.
	Custom string `json:"custom,omitempty"`
	// Provider identifies the release that supplied the deployed d3d11.dll, as
	// "<overlay package>@<version>". The file is listed in Files.
	Provider string   `json:"provider,omitempty"`
	Provides []string `json:"provides,omitempty"`
	// ProviderRuntime identifies the overlay used with a custom DLL when Source is the signed base release.
	ProviderRuntime string `json:"providerRuntime,omitempty"`
	DeployedAt      string `json:"deployedAt"`
}

// deployedCustomDLL reports whether hash still belongs to the custom DLL the manifest recorded, as opposed
// to a file the user changed afterwards. A custom DLL ID is the start of its hash.
func (m runtimeManifest) deployedCustomDLL(name, hash string) bool {
	return name == customDLLName && m.Custom != "" && strings.HasPrefix(hash, m.Custom)
}

// preservesUserFile reports whether unsafe mode keeps the file in the importer folder instead of writing the
// desired one. A custom DLL is written once per selection, so later changes to it are kept like any other
// third-party file, and clearing the selection only replaces the file while it is still that custom DLL.
func preservesUserFile(
	cfg ImporterConfig,
	previous runtimeManifest,
	custom *customRuntimeDLL,
	name, currentHash string,
) bool {
	if !cfg.Migoto.UnsafeMode || previous.Mode != "" && previous.Mode != cfg.Mode {
		return false
	}
	if previous.UserManaged[name] == "" && currentHash == previous.Files[name] {
		return false
	}
	if name != customDLLName {
		return true
	}
	if custom != nil {
		return previous.Custom == custom.id
	}
	return !previous.deployedCustomDLL(name, currentHash)
}

// keepsUndeployedFiles reports whether a deployment leaves the files the previous one recorded and this one does
// not write instead of removing them. A custom DLL stands in for the provider's d3d11.dll and is often a build
// that loads the same companion libraries, which the user may also have replaced. A kept file the user did not
// change stays recorded as deployed, so returning to the provider replaces it with the provider's current copy.
func keepsUndeployedFiles(cfg ImporterConfig, previous runtimeManifest, custom *customRuntimeDLL) bool {
	return custom != nil && previous.Mode == cfg.Mode
}

func (x *XXMI) DeployRuntime(ctx context.Context, key string) ([]string, error) {
	key = strings.ToUpper(strings.TrimSpace(key))
	if !x.acquireImporter(key) {
		return nil, errors.New("XXMI_BUSY")
	}
	defer x.releaseImporter(key)
	cfg, err := x.GetImporterConfig(ctx, key)
	if err != nil {
		return nil, err
	}
	deployment, err := x.deployRuntime(ctx, key, cfg, runtimeDeploy)
	return deployment.warnings, err
}

type runtimeDeployment struct {
	warnings     []string
	sourceFolder string
	written      map[string]bool
	restore      *runtimeRestore
	// provider is the verified provider release the deployment took its files from, or nil.
	provider *providerRelease
}

type runtimeDeploymentAction uint8

const (
	runtimeDeploy runtimeDeploymentAction = iota
	runtimeRepair
	runtimeRestoreOfficial
	runtimeImport
)

func (x *XXMI) deployRuntime(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	action runtimeDeploymentAction,
) (runtimeDeployment, error) {
	cacheRoot, err := x.cacheRoot()
	if err != nil {
		return runtimeDeployment{}, err
	}
	var sourceFolder, sourceID string
	var custom *customRuntimeDLL
	var provider *providerRelease
	switch cfg.Mode {
	case RuntimeXXMI:
		id, err := x.customDLLID(ctx, cfg)
		if err != nil {
			return runtimeDeployment{}, err
		}
		if id != "" {
			_, data, err := readCustomDLL(cacheRoot, id)
			if err != nil {
				return runtimeDeployment{}, fmt.Errorf("XXMI_CUSTOM_DLL_MISSING: %w", err)
			}
			custom = &customRuntimeDLL{id: id, data: data}
		}

		provider, err = x.providerRuntimeRelease(ctx, cfg)
		if err != nil {
			return runtimeDeployment{}, err
		}
		if provider != nil && provider.selfContained() {
			sourceFolder, sourceID = provider.folder, provider.id()
			break
		}

		var version string
		if provider != nil {
			version, err = x.signedLibsOf(ctx, provider.spec, provider.version, cfg.ImporterFolder)
		} else {
			version, err = x.resolveLibsVersion(ctx, cfg)
		}
		if err != nil {
			return runtimeDeployment{}, err
		}
		sourceFolder = filepath.Join(cacheRoot, "packages", "xxmi-libs", version)
		if err := x.EnsureLibsVersion(ctx, version); err != nil {
			if info, statErr := os.Stat(sourceFolder); statErr == nil && info.IsDir() {
				return runtimeDeployment{}, fmt.Errorf(LaunchBlockerRuntime+": %w", err)
			}
			return runtimeDeployment{}, err
		}
		sourceID = "xxmi-libs@" + version
	case RuntimeLegacy:
		id := cfg.LegacyRuntime
		parent := filepath.Join(cacheRoot, "packages", "legacy-3dmigoto")
		if id == "" {
			id, err = newestLegacyRuntime(parent)
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, errNoCachedLegacyRuntime) {
				id, err = x.UpdateLegacyRuntime(ctx)
			}
			if err != nil {
				return runtimeDeployment{}, err
			}
		}
		if len(id) != 12 || strings.Trim(id, "0123456789abcdef") != "" {
			return runtimeDeployment{}, errors.New("invalid legacy runtime ID")
		}
		sourceID = "legacy@" + id
		sourceFolder = filepath.Join(parent, id)
		data, err := os.ReadFile(filepath.Join(sourceFolder, "source.json"))
		if err != nil {
			return runtimeDeployment{}, fmt.Errorf(LaunchBlockerRuntime+": %w", err)
		}
		var source LegacyRuntimeSource
		if err := json.Unmarshal(data, &source); err != nil {
			return runtimeDeployment{}, err
		}
		if err := verifyLegacyRuntimeCache(sourceFolder, source.ZipSHA256); err != nil {
			return runtimeDeployment{}, fmt.Errorf(LaunchBlockerRuntime+": %w", err)
		}
	default:
		return runtimeDeployment{}, fmt.Errorf("invalid runtime mode %q", cfg.Mode)
	}
	if x.desktopUpdates != nil && cfg.Mode == RuntimeXXMI && action == runtimeDeploy {
		if err := x.checkRuntimeSelection(ctx, key, cfg, provider, sourceID); err != nil {
			return runtimeDeployment{}, err
		}
	}
	before, _ := readXXMIRuntimeManifest(cfg.ImporterFolder)
	source := runtimeFileSource{folder: sourceFolder, id: sourceID, provider: provider, custom: custom}
	source.written = make(map[string]bool)
	if action == runtimeRestoreOfficial {
		source.restore = &runtimeRestore{folder: cfg.ImporterFolder}
	}
	warnings, err := x.writeImporterRuntime(ctx, key, cfg, source, cacheRoot, before, action)
	if err != nil {
		return runtimeDeployment{warnings: warnings, restore: source.restore}, err
	}
	// A deployment that writes another d3d11.dll than the last one changes what the importer's mod runtimes
	// may use, which no setting announced when an update was the cause.
	if source.restore == nil {
		if after, ok := readXXMIRuntimeManifest(cfg.ImporterFolder); ok &&
			(after.Provider != before.Provider || after.Custom != before.Custom) {
			x.notifyDLLChanged(ctx, key)
		}
	}
	return runtimeDeployment{
		warnings: warnings, sourceFolder: sourceFolder, provider: provider, written: source.written,
		restore: source.restore,
	}, nil
}

func (x *XXMI) writeImporterRuntime(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	source runtimeFileSource,
	cacheRoot string,
	before runtimeManifest,
	action runtimeDeploymentAction,
) ([]string, error) {
	if cfg.Enabled && cfg.Mode == RuntimeXXMI && source.custom == nil {
		if source.officialDLL == nil {
			dll, err := verifiedRuntimeDLL(source.folder, source.id, source.provider)
			if err != nil {
				return nil, fmt.Errorf(LaunchBlockerRuntime+": %w", err)
			}
			source.officialDLL = dll
		}
		root, err := openInstallRoot(cfg.ImporterFolder)
		if err != nil {
			return nil, err
		}
		current, _, err := root.readFile(customDLLName)
		_ = root.Close()
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err == nil && !bytes.Equal(current, source.officialDLL) &&
			preservesUserFile(cfg, before, nil, customDLLName, hashBytes(current)) {
			source.officialDLL = nil
		}
	}
	if source.officialDLL == nil && action != runtimeImport {
		if err := x.revokeImporterDLLExclusion(ctx, key); err != nil {
			return nil, err
		}
	}
	warnings, err := deployRuntimeFiles(ctx, key, cfg, source, cacheRoot, action == runtimeRepair, x.findProcess)
	if err == nil && source.officialDLL != nil {
		if err = validateOfficialImporterDLL(cfg.ImporterFolder, source.officialDLL); err != nil {
			return warnings, fmt.Errorf(
				LaunchBlockerRuntime+": %w",
				writtenFileError(err, cfg.ImporterFolder, source.written),
			)
		}
	}
	return warnings, err
}

func validateLaunchRuntime(cfg ImporterConfig, deployment runtimeDeployment) error {
	if err := validateDeployedRuntime(cfg.ImporterFolder, cfg.Mode); err != nil {
		return writtenFileError(err, cfg.ImporterFolder, deployment.written)
	}
	if cfg.Migoto.UnsafeMode {
		return nil
	}
	if cfg.Mode == RuntimeLegacy {
		return validateLegacyRuntimeFiles(cfg.ImporterFolder, deployment.sourceFolder)
	}
	verified := map[string][]byte{}
	if provider := deployment.provider; provider != nil {
		verified[customDLLName] = provider.dll
		maps.Copy(verified, provider.companionFiles())
		if provider.selfContained() {
			verified[providerCompilerName] = provider.files[providerCompilerName]
		}
	}
	if deployment.provider == nil || !deployment.provider.selfContained() {
		version := filepath.Base(deployment.sourceFolder)
		if err := verifyXXMILibsCache(deployment.sourceFolder, version); err != nil {
			return err
		}
	}
	return writtenFileError(
		validateXXMIRuntimeFiles(cfg.ImporterFolder, deployment.sourceFolder, verified),
		cfg.ImporterFolder,
		deployment.written,
	)
}

func (x *XXMI) resolveLibsVersion(ctx context.Context, cfg ImporterConfig) (string, error) {
	pin, _, err := x.libsPin(ctx, cfg)
	if err != nil {
		return "", err
	}

	// A provider overlay uses the signed base release it was built on.
	provider, err := x.libsProvider(ctx, cfg)
	if err != nil {
		return "", err
	}
	if provider.overlayPackage != "" {
		version, err := x.resolveProviderDLLVersion(ctx, provider, pin, cfg.ImporterFolder)
		if err != nil {
			return "", err
		}
		return x.signedLibsOf(ctx, provider, version, cfg.ImporterFolder)
	}
	if pin != "" {
		// The shared version may name a release of a provider with its own DLL; the signed release it names is
		// deployed here.
		spec, err := x.pinProvider(ctx, cfg)
		if err != nil {
			return "", err
		}
		return x.signedLibsOf(ctx, spec, pin, cfg.ImporterFolder)
	}
	return x.latestSignedLibsVersion(ctx, cfg.ImporterFolder, x.verifiedCachedLibsVersion)
}

func (x *XXMI) latestSignedLibsVersion(
	ctx context.Context,
	folder string,
	cacheVerified func(string) bool,
) (string, error) {
	deployed := ""
	if folder != "" {
		deployed, _ = deployedLibsVersion(folder)
	}
	x.mu.RLock()
	client := x.client
	x.mu.RUnlock()
	if client == nil {
		return "", errors.New("XXMI settings store is not configured")
	}
	include, err := includePrereleases(ctx, client)
	if err != nil {
		return "", err
	}
	pkg, err := packageUpdateState(ctx, client, "xxmi-libs", include)
	if err != nil {
		return "", err
	}
	if x.desktopUpdates != nil && (deployed != "" || pkg != nil && pkg.SelectedVersion != nil) {
		if selected := x.selectedSignedVersion(pkg, deployed, cacheVerified); selected != "" {
			return selected, nil
		}
	}
	latest, skipped, downgrade := packageVersions(pkg)
	if latest == "" {
		releases, err := x.ListReleases(ctx, "xxmi-libs")
		if err == nil && len(releases) > 0 {
			return selectLibsVersion(releases[0].Version, skipped, downgrade, deployed, cacheVerified), nil
		}
		if deployed != "" {
			return deployed, nil
		}
		if cached := x.newestCachedPackageVersion("xxmi-libs"); cached != "" {
			return cached, nil
		}
		if err != nil {
			return "", fmt.Errorf("resolve latest XXMI libraries: %w", err)
		}
		return "", errors.New("XXMI libraries latest version is unknown")
	}
	return selectLibsVersion(latest, skipped, downgrade, deployed, cacheVerified), nil
}

// selectLibsVersion picks the release to deploy over deployed. A latest release below a deployed stable one is
// selected only when it is downgrade, the release the user installed as a downgrade, because older releases
// stay in the cache after an update. A deployed prerelease is kept over an older release, as updateDirection
// never offers that downgrade.
func selectLibsVersion(latest, skipped, downgrade, deployed string, cacheVerified func(string) bool) string {
	if deployed == "" || latest == deployed {
		return latest
	}
	if latest == "" || latest == skipped {
		return deployed
	}
	if semver.IsValid("v"+latest) && semver.IsValid("v"+deployed) &&
		semver.Compare("v"+latest, "v"+deployed) < 0 &&
		(latest != downgrade || semver.Prerelease("v"+deployed) != "") {
		return deployed
	}
	if !cacheVerified(latest) {
		return deployed
	}
	return latest
}

func (x *XXMI) verifiedCachedLibsVersion(version string) bool {
	root, err := x.cacheRoot()
	return err == nil && verifyXXMILibsCache(filepath.Join(root, "packages", "xxmi-libs", version), version) == nil
}

func newestLegacyRuntime(parent string) (string, error) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return "", err
	}
	newest := ""
	var newestTime time.Time
	for _, entry := range entries {
		if !entry.IsDir() || strings.Contains(entry.Name(), ".tmp-") || strings.Contains(entry.Name(), ".corrupt-") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if info.ModTime().After(newestTime) {
			newest, newestTime = entry.Name(), info.ModTime()
		}
	}
	if newest == "" {
		return "", errNoCachedLegacyRuntime
	}
	return newest, nil
}

type runtimeFileSource struct {
	folder, id  string
	custom      *customRuntimeDLL
	provider    *providerRelease
	officialDLL []byte
	restore     *runtimeRestore
	written     map[string]bool
}

func deployRuntimeFiles(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	source runtimeFileSource,
	cacheRoot string,
	repair bool,
	findProcess func(context.Context, string) (int, error),
) ([]string, error) {
	custom, provider := source.custom, source.provider
	root, err := openInstallRoot(cfg.ImporterFolder)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	if source.restore != nil {
		source.restore.folderInfo, err = root.root.Stat(".")
		if err != nil {
			return nil, err
		}
	}
	if _, err := os.Stat(filepath.Join(cfg.ImporterFolder, "d3dx.ini")); err != nil {
		return nil, fmt.Errorf("XXMI_IMPORTER_NOT_INSTALLED: %w", err)
	}
	previous := runtimeManifest{Files: map[string]string{}}
	manifestPresent := false
	var corruptManifest []byte
	if data, _, err := root.readFile(runtimeManifestName); err == nil {
		if err := json.Unmarshal(data, &previous); err != nil {
			if !repair {
				return nil, fmt.Errorf(LaunchBlockerRuntime+": decode runtime manifest: %w", err)
			}
			// Keep the bytes. The verified cache supplies the replacement manifest
			// after this copy is stored with the other runtime backups.
			corruptManifest = data
			previous = runtimeManifest{Files: map[string]string{}}
		} else {
			manifestPresent = true
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	desired := map[string][]byte{}
	if cfg.Mode == RuntimeXXMI {
		if provider != nil {
			desired[customDLLName] = provider.dll
			maps.Copy(desired, provider.companionFiles())
			if provider.selfContained() {
				desired[providerCompilerName] = provider.files[providerCompilerName]
			}
		} else if source.officialDLL != nil {
			desired[customDLLName] = source.officialDLL
		}
		if custom != nil {
			desired[customDLLName] = custom.data
		}
		for _, name := range []string{customDLLName, providerCompilerName} {
			if _, ok := desired[name]; ok {
				continue
			}
			data, err := os.ReadFile(filepath.Join(source.folder, name))
			if err != nil {
				return nil, err
			}
			desired[name] = data
		}
	} else {
		data, err := os.ReadFile(filepath.Join(source.folder, "source.json"))
		if err != nil {
			return nil, err
		}
		var legacy LegacyRuntimeSource
		if err := json.Unmarshal(data, &legacy); err != nil {
			return nil, err
		}
		for name := range legacy.Files {
			if filepath.Base(name) != name {
				return nil, fmt.Errorf("invalid runtime filename %q", name)
			}
			data, err := os.ReadFile(filepath.Join(source.folder, name))
			if err != nil {
				return nil, err
			}
			desired[name] = data
		}
	}
	if !manifestPresent && cfg.Mode == RuntimeXXMI {
		if err := bootstrapExternalRuntime(root, &previous, cfg.DeployedSignatures, spectrumPublicKey); err != nil {
			return nil, err
		}
	}
	warnings := []string{}
	manifest := runtimeManifest{
		Mode:        cfg.Mode,
		Source:      source.id,
		Files:       map[string]string{},
		UserManaged: map[string]string{},
		DeployedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	if custom != nil {
		manifest.Custom = custom.id
	}
	changing, err := runtimeFilesNeedDeployment(root, previous, desired, cfg, custom)
	if err != nil {
		return nil, err
	}
	if changing {
		spec, ok := lookupImporterPackage(key)
		if !ok {
			return nil, fmt.Errorf("unknown importer %q", key)
		}
		if err := waitForGameProcesses(ctx, append(append([]string{}, spec.gameExeNames...), spec.processNames...),
			5*time.Second, findProcess); err != nil {
			return nil, err
		}
	}
	backupFolder := ""
	backup := func(name string, data []byte) error {
		if backupFolder == "" {
			backupRoot := filepath.Join(cacheRoot, "backups")
			if err := os.MkdirAll(backupRoot, 0o700); err != nil {
				return err
			}
			folder, err := os.MkdirTemp(backupRoot, key+" "+time.Now().Format("2006-01-02 15-04-05")+"-")
			if err != nil {
				return err
			}
			backupFolder = folder
			if source.restore != nil {
				source.restore.backupFolder = folder
			}
		}
		return os.WriteFile(filepath.Join(backupFolder, name), data, 0o600)
	}
	if corruptManifest != nil {
		if err := backup(runtimeManifestName, corruptManifest); err != nil {
			return nil, fmt.Errorf("back up corrupt runtime manifest: %w", err)
		}
		warnings = append(warnings, "Backed up corrupt runtime manifest")
	}
	keepUndeployed := keepsUndeployedFiles(cfg, previous, custom)
	for name, previousHash := range previous.Files {
		if _, keep := desired[name]; keep {
			continue
		}
		current, _, err := root.readFile(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if keepUndeployed {
			if hash := hashBytes(current); hash == previousHash {
				manifest.Files[name] = hash
			} else {
				manifest.UserManaged[name] = hash
			}
			continue
		}
		if hashBytes(current) != previousHash {
			if err := backup(name, current); err != nil {
				return nil, err
			}
			warnings = append(warnings, "Backed up modified runtime file "+name)
		}
		if err := root.removeAll(name); err != nil {
			return nil, runtimeFileError(err, filepath.Join(cfg.ImporterFolder, name))
		}
		source.restore.record(name, current, "")
	}
	for name := range previous.UserManaged {
		if _, tracked := previous.Files[name]; tracked {
			continue
		}
		if _, keep := desired[name]; keep {
			continue
		}
		current, _, err := root.readFile(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if keepUndeployed {
			manifest.UserManaged[name] = hashBytes(current)
			continue
		}
		if err := backup(name, current); err != nil {
			return nil, err
		}
		if err := root.removeAll(name); err != nil {
			return nil, runtimeFileError(err, filepath.Join(cfg.ImporterFolder, name))
		}
		source.restore.record(name, current, "")
		warnings = append(warnings, "Backed up modified runtime file "+name)
	}
	if cfg.Mode == RuntimeXXMI {
		if current, _, err := root.readFile("nvapi64.dll"); err == nil {
			if err := backup("nvapi64.dll", current); err != nil {
				return nil, err
			}
			if err := root.removeAll("nvapi64.dll"); err != nil {
				return nil, runtimeFileError(err, filepath.Join(cfg.ImporterFolder, "nvapi64.dll"))
			}
			source.restore.record("nvapi64.dll", current, "")
			warnings = append(warnings, "Backed up deprecated nvapi64.dll")
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	for name, desiredBytes := range desired {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		wantedHash := hashBytes(desiredBytes)
		current, info, err := root.readFile(name)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		// A custom DLL is user-managed even though this deployment wrote it: it is not a signed runtime file.
		deployed := manifest.Files
		if custom != nil && name == customDLLName {
			deployed = manifest.UserManaged
		}
		if err == nil && hashBytes(current) == wantedHash {
			deployed[name] = wantedHash
			continue
		}
		if err == nil && preservesUserFile(cfg, previous, custom, name, hashBytes(current)) {
			warnings = append(warnings, "Preserved third-party runtime file "+name)
			manifest.UserManaged[name] = hashBytes(current)
			continue
		}
		// Custom DLLs are user-managed; their cached copies may be pruned after a selection change.
		if err == nil && hashBytes(current) != previous.Files[name] {
			if err := backup(name, current); err != nil {
				return nil, err
			}
			warnings = append(warnings, "Backed up modified runtime file "+name)
		}
		if err := root.writeFileAtomic(ctx, name, bytes.NewReader(desiredBytes), 0o600, info); err != nil {
			return nil, runtimeFileError(err, filepath.Join(cfg.ImporterFolder, name))
		}
		if source.written != nil {
			source.written[name] = true
		}
		source.restore.record(name, current, wantedHash)
		deployed[name] = wantedHash
	}

	if provider != nil {
		if manifest.Files[customDLLName] != "" {
			manifest.Provider = provider.id()
			manifest.Provides = provider.provides
		} else if custom != nil && !provider.selfContained() {
			manifest.ProviderRuntime = provider.id()
		}
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	current, info, err := root.readFile(runtimeManifestName)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := root.writeFileAtomic(ctx, runtimeManifestName, bytes.NewReader(data), 0o600, info); err != nil {
		return nil, runtimeFileError(err, filepath.Join(cfg.ImporterFolder, runtimeManifestName))
	}
	if source.restore != nil {
		source.restore.record(runtimeManifestName, current, hashBytes(data))
	}
	if source.written != nil {
		source.written[runtimeManifestName] = true
	}
	return warnings, nil
}

func runtimeFileError(err error, path string) error {
	fs := platform.NewFS()
	lock := fs.IsLockedPathError(err, path)
	if !lock.IsLocked {
		return err
	}
	if len(lock.Processes) > 0 {
		return fmt.Errorf("XXMI_RUNTIME_LOCKED: %s is held by %s: %w", path, fs.FormatProcessList(lock.Processes), err)
	}
	return fmt.Errorf("XXMI_RUNTIME_LOCKED: %s: %w", path, err)
}

func bootstrapExternalRuntime(
	root *installRoot,
	manifest *runtimeManifest,
	signatures map[string]string,
	publicKey string,
) error {
	for _, name := range []string{"d3d11.dll", "d3dcompiler_47.dll"} {
		signature := signatures[name]
		if signature == "" {
			continue
		}
		current, _, err := root.readFile(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if verifyPackageSignature(publicKey, signature, current) == nil {
			manifest.Files[name] = hashBytes(current)
		}
	}
	return nil
}

func runtimeFilesNeedDeployment(
	root *installRoot,
	previous runtimeManifest,
	desired map[string][]byte,
	cfg ImporterConfig,
	custom *customRuntimeDLL,
) (bool, error) {
	keepUndeployed := keepsUndeployedFiles(cfg, previous, custom)
	for name := range previous.Files {
		if _, keep := desired[name]; keep || keepUndeployed {
			continue
		}
		if _, _, err := root.readFile(name); err == nil {
			return true, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	for name := range previous.UserManaged {
		if _, keep := desired[name]; keep || keepUndeployed {
			continue
		}
		if _, _, err := root.readFile(name); err == nil {
			return true, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	if cfg.Mode == RuntimeXXMI {
		if _, _, err := root.readFile("nvapi64.dll"); err == nil {
			return true, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	for name, wanted := range desired {
		current, _, err := root.readFile(name)
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if hashBytes(current) == hashBytes(wanted) ||
			preservesUserFile(cfg, previous, custom, name, hashBytes(current)) {
			continue
		}
		return true, nil
	}
	return false, nil
}

func waitForGameProcesses(
	ctx context.Context,
	names []string,
	deadline time.Duration,
	probe func(context.Context, string) (int, error),
) error {
	limit := time.NewTimer(deadline)
	defer limit.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		running := false
		for _, name := range names {
			pid, err := probe(ctx, name)
			if err != nil {
				return err
			}
			if pid != 0 {
				running = true
				break
			}
		}
		if !running {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-limit.C:
			return errors.New("XXMI_GAME_RUNNING")
		case <-ticker.C:
		}
	}
}

func validateDeployedRuntime(folder string, mode RuntimeMode) error {
	root, err := openInstallRoot(folder)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	data, _, err := root.readFile(runtimeManifestName)
	if err != nil {
		return err
	}
	if len(data) > 1<<20 {
		return errors.New("runtime manifest exceeds size limit")
	}
	var manifest runtimeManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return err
	}
	if manifest.Mode != mode || manifest.Source == "" || len(manifest.Files)+len(manifest.UserManaged) == 0 {
		return errors.New("runtime manifest does not match the selected mode")
	}
	for name, expected := range manifest.Files {
		if filepath.Base(name) != name || expected == "" {
			return fmt.Errorf("invalid runtime manifest entry %q", name)
		}
		data, _, err := root.readFile(name)
		if err != nil {
			return fmt.Errorf("read deployed %s: %w", name, err)
		}
		if hashBytes(data) != expected {
			return fmt.Errorf("deployed %s hash mismatch", name)
		}
	}
	return nil
}

// validateXXMIRuntimeFiles compares the deployed runtime libraries with verified, the contents of a verified
// provider release by name, and the ones verified does not hold with the signed libraries cache in cacheFolder.
func validateXXMIRuntimeFiles(importerFolder, cacheFolder string, verified map[string][]byte) error {
	root, err := openInstallRoot(importerFolder)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	names := slices.Collect(maps.Keys(verified))
	for _, name := range []string{customDLLName, providerCompilerName} {
		if _, ok := verified[name]; !ok {
			names = append(names, name)
		}
	}
	for _, name := range names {
		deployed, _, err := root.readFile(name)
		if err != nil {
			return fmt.Errorf("read deployed %s: %w", name, err)
		}
		want, ok := verified[name]
		source := "the provider release"
		if !ok {
			source = cacheFolder
			if want, err = os.ReadFile(filepath.Join(cacheFolder, name)); err != nil {
				return fmt.Errorf("read cached %s from %s: %w", name, cacheFolder, err)
			}
		}
		if !bytes.Equal(deployed, want) {
			return fmt.Errorf("deployed %s differs from the verified copy in %s", name, source)
		}
	}
	return nil
}

func validateLegacyRuntimeFiles(importerFolder, cacheFolder string) error {
	data, err := os.ReadFile(filepath.Join(cacheFolder, "source.json"))
	if err != nil {
		return err
	}
	var source LegacyRuntimeSource
	if err := json.Unmarshal(data, &source); err != nil {
		return err
	}
	if err := verifyLegacyRuntimeCache(cacheFolder, source.ZipSHA256); err != nil {
		return err
	}
	root, err := openInstallRoot(importerFolder)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for name, expected := range source.Files {
		deployed, _, err := root.readFile(name)
		if err != nil {
			return fmt.Errorf("read deployed %s: %w", name, err)
		}
		if hashBytes(deployed) != expected {
			return fmt.Errorf("deployed %s differs from legacy runtime source", name)
		}
	}
	return nil
}

func hashBytes(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

// isHashID reports whether id is the 12-digit hashBytes prefix that names custom DLL and importer icon cache entries.
func isHashID(id string) bool {
	return len(id) == 12 && strings.Trim(id, "0123456789abcdef") == ""
}
