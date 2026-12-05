package xxmi

import (
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/provenance"
)

const (
	signedLibsProvider    = "spectrumqt"
	defaultLibsProvider   = "myparsleycat"
	sharedLibsProviderKey = "xxmi_libs_provider"
	providerDLLHashesKey  = "xxmi_libs_provider_hashes"
	providerDLLMetadata   = "source.json"

	// providerININame is the d3dx.ini a provider release may ship beside its d3d11.dll. It lists the options
	// that DLL reads, and a launch rebuilds the importer's d3dx.ini from it.
	providerININame      = "d3dx.ini"
	providerINISizeLimit = 1 << 20

	// providerDependenciesName is the manifest a provider release ships to list the libraries its d3d11.dll
	// loads from its own folder. The contract is docs/runtime-dependencies.md of the provider repository.
	providerDependenciesName      = "runtime-dependencies.json"
	providerDependenciesSizeLimit = 64 << 10
	providerDependenciesSchema    = 1
	providerDependenciesMaxFiles  = 16

	providerLoaderName   = "3dmloader.dll"
	providerCompilerName = "d3dcompiler_47.dll"
)

// providerRuntimeFiles are the files of the runtime besides d3d11.dll that a self-contained provider release
// ships: the injector a launch loads and the shader compiler deployed beside the DLL.
var providerRuntimeFiles = []string{providerLoaderName, providerCompilerName}

var providerDependencyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.dll$`)

// errProviderReleaseUnusable marks a provider release whose dependency manifest is refused or names a file the
// release does not ship, as opposed to one that could not be reached.
var errProviderReleaseUnusable = errors.New("unusable provider release")

// libsProviderSpec is a source of the XXMI libraries an importer can run.
type libsProviderSpec struct {
	id   string
	repo github.Repo
	// overlayPackage names the package of a provider whose releases ship d3d11.dll. A release with the version
	// mark is deployed over the signed SpectrumQT package, which supplies the loader and the compiler.
	overlayPackage string
	// versionMark separates the signed libraries version a provider release is built on from the provider's
	// own revision, as in "1.2.2-nhd.1".
	versionMark string
	// unmarkedSince is the first provider release tagged without the version mark. Those releases are versioned
	// apart from the signed releases and ship providerRuntimeFiles, so they deploy without a signed release. A
	// signed runtime or injector that the shared version holds to one of them deploys the latest signed release.
	// A pin below it names a signed release, as pins of the provider may.
	unmarkedSince string
	// smoothMotion is whether the provider's d3d11.dll renders alongside NVIDIA Smooth Motion. Without it,
	// Smooth Motion has to be off for mods to load.
	smoothMotion bool
	// dx12 is whether the provider's d3d11.dll applies mods to a game rendering with DirectX 12. Without it,
	// mods only load with DirectX 11.
	dx12 bool
	// diagnostics is whether the provider's d3d11.dll is one whose logs a logging session collects for reports.
	diagnostics bool
	// shaderSamplerSlotsSince is the first provider release whose d3d11.dll binds INI sampler states to the
	// shader sampler slots (ps-s#, cs-s#); empty when no release does. An older build warns on the overlay
	// and drops those lines, so the feature counts as present only from this release on.
	shaderSamplerSlotsSince string
	// desktopChannelSince is the first provider release whose d3d11.dll reads [Desktop] channel and serves the
	// named pipe of internal/gamelink; empty when no release does.
	desktopChannelSince string
	// videoTexturesSince is the first provider release whose d3d11.dll plays [Resource] sections with
	// type = Video; empty when no release does.
	videoTexturesSince string
	// attestedSince is the first provider release whose d3d11.dll releaseWorkflow attested when it ran on the
	// release tag; empty when no release is attested. From it on, the DLL must carry that build provenance.
	attestedSince string
	// filesAttestedSince is the first provider release whose attestation of the DLL also covers its d3dx.ini,
	// dependency manifest and companion libraries; empty when none does.
	filesAttestedSince string
	releaseWorkflow    string
	// legacyCompanions are the libraries a release without a dependency manifest, or with one of a newer schema
	// than this build reads, may ship for its d3d11.dll to load, as releases did before the manifest.
	legacyCompanions []string
}

// selfContained reports whether a release of spec ships providerRuntimeFiles beside its d3d11.dll.
func (spec libsProviderSpec) selfContained(version string) bool {
	return providerFeatureAt(spec, version, spec.unmarkedSince)
}

// runtimeFiles returns providerRuntimeFiles for a self-contained release of spec, or nil.
func (spec libsProviderSpec) runtimeFiles(version string) []string {
	if spec.selfContained(version) {
		return providerRuntimeFiles
	}
	return nil
}

// dependencies returns the companion libraries a provider release ships, from its dependency manifest or nil
// when it has none. listed is whether the manifest names them, which makes every one of them required.
func (spec libsProviderSpec) dependencies(manifest []byte) (names []string, listed bool, err error) {
	if manifest == nil {
		return slices.Clone(spec.legacyCompanions), false, nil
	}
	if len(manifest) > providerDependenciesSizeLimit {
		return nil, false, errors.New("dependency manifest exceeds size limit")
	}
	var decoded struct {
		Schema int             `json:"schema"`
		Files  json.RawMessage `json:"files"`
	}
	if err := json.Unmarshal(manifest, &decoded); err != nil {
		return nil, false, fmt.Errorf("decode dependency manifest: %w", err)
	}
	if decoded.Schema > providerDependenciesSchema {
		return slices.Clone(spec.legacyCompanions), false, nil
	}
	if decoded.Schema != providerDependenciesSchema {
		return nil, false, fmt.Errorf("unknown dependency manifest schema %d", decoded.Schema)
	}
	var files []struct {
		Name string `json:"name"`
	}
	if len(decoded.Files) > 0 {
		if err := json.Unmarshal(decoded.Files, &files); err != nil {
			return nil, false, fmt.Errorf("decode dependency manifest files: %w", err)
		}
	}
	if files == nil {
		return nil, false, errors.New("dependency manifest lists no files")
	}
	if len(files) > providerDependenciesMaxFiles {
		return nil, false, fmt.Errorf("dependency manifest lists %d files", len(files))
	}

	// Each name becomes a file in the importer folder, so it is held to a plain file name that cannot replace
	// the runtime's own libraries or address a device.
	names = make([]string, 0, len(files))
	fs := platform.NewFS()
	for _, file := range files {
		switch {
		case !providerDependencyPattern.MatchString(file.Name) || !fs.IsValidWindowsFilename(file.Name):
			return nil, false, fmt.Errorf("invalid dependency name %q", file.Name)
		case strings.EqualFold(file.Name, customDLLName) ||
			slices.ContainsFunc(providerRuntimeFiles, func(name string) bool { return strings.EqualFold(file.Name, name) }):
			return nil, false, fmt.Errorf("reserved dependency name %q", file.Name)
		case slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, file.Name) }):
			return nil, false, fmt.Errorf("duplicate dependency name %q", file.Name)
		}
		names = append(names, file.Name)
	}
	return names, true, nil
}

func providerFileSizeLimit(name string) int64 {
	switch name {
	case providerININame:
		return providerINISizeLimit
	case providerDependenciesName:
		return providerDependenciesSizeLimit
	}
	return customDLLSizeLimit
}

var libsProviders = []libsProviderSpec{
	{id: signedLibsProvider, repo: libsRepo},
	{
		id:                      defaultLibsProvider,
		repo:                    github.Repo{Owner: "myparsleycat", Name: "XXMI-Libs-Package-Forked"},
		overlayPackage:          "xxmi-libs-myparsleycat",
		versionMark:             "-nhd.",
		unmarkedSince:           "2.0.0",
		smoothMotion:            true,
		dx12:                    true,
		diagnostics:             true,
		shaderSamplerSlotsSince: "1.2.2-nhd.13",
		desktopChannelSince:     "1.2.2-nhd.30",
		videoTexturesSince:      "1.3.4-nhd.39",
		attestedSince:           "1.3.4-nhd.34",
		filesAttestedSince:      "1.3.4-nhd.37",
		releaseWorkflow:         ".github/workflows/zip-release.yml",
		legacyCompanions:        []string{"dxcompiler.dll", "dxil.dll"},
	},
}

// providerDLLSource records where a cached provider d3d11.dll came from. Its releases are not signed, so the
// hash GitHub published for the asset is what later reads check the file against.
type providerDLLSource struct {
	Version   string `json:"version"`
	Tag       string `json:"tag"`
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
	FetchedAt string `json:"fetchedAt"`
	// Searched names the files beside the DLL the release was searched for. A build that did not know of a
	// file leaves its name out, so the release may ship one that was never downloaded.
	Searched []string `json:"searched,omitempty"`
}

// providerRuntimeDLL is the provider d3d11.dll a deployment writes instead of the signed one.
type providerRuntimeDLL struct {
	// source is the manifest entry, "<overlay package>@<version>".
	source string
	data   []byte
	// companions are the libraries the release ships for the DLL to load, by file name.
	companions map[string][]byte
	// folder is the cache entry of the release. A self-contained release supplies the rest of the runtime from it.
	folder        string
	selfContained bool
}

func lookupLibsProvider(id string) (libsProviderSpec, bool) {
	for _, spec := range libsProviders {
		if spec.id == id {
			return spec, true
		}
	}
	return libsProviderSpec{}, false
}

// libsProviderIDs lists the selectable providers, the signed one first.
func libsProviderIDs() []string {
	ids := make([]string, 0, len(libsProviders))
	for _, spec := range libsProviders {
		ids = append(ids, spec.id)
	}
	return ids
}

func lookupOverlayPackage(pkg string) (libsProviderSpec, bool) {
	for _, spec := range libsProviders {
		if spec.overlayPackage != "" && spec.overlayPackage == pkg {
			return spec, true
		}
	}
	return libsProviderSpec{}, false
}

// signedLibsVersion returns the signed SpectrumQT libraries a libraries version deploys: the release a
// provider version with a version mark is built on, or the version itself. A provider release without the mark
// names no signed release, which signedLibsOf resolves.
func signedLibsVersion(version string) string {
	version = normalizeVersion(version)
	for _, spec := range libsProviders {
		if spec.versionMark == "" {
			continue
		}
		if signed, _, ok := strings.Cut(version, spec.versionMark); ok && signed != "" {
			return signed
		}
	}
	return version
}

// unmarkedProviderRelease reports whether version is a release of spec without the version mark, which names no
// signed release. A pin of the provider may also name a signed release, so only a cached or listed release from
// unmarkedSince on counts. A release list that cannot be read is an error, since either answer may be wrong.
func (x *XXMI) unmarkedProviderRelease(ctx context.Context, spec libsProviderSpec, version string) (bool, error) {
	version = normalizeVersion(version)
	if spec.unmarkedSince == "" || signedLibsVersion(version) != version || !semver.IsValid("v"+version) ||
		semver.Compare("v"+version, "v"+spec.unmarkedSince) < 0 {
		return false, nil
	}
	if root, err := x.cacheRoot(); err == nil {
		if info, err := os.Stat(
			filepath.Join(root, "packages", spec.overlayPackage, version),
		); err == nil &&
			info.IsDir() {
			return true, nil
		}
	}
	releases, err := x.ListReleases(ctx, spec.overlayPackage)
	if err != nil {
		return false, fmt.Errorf("resolve %s %s: %w", spec.overlayPackage, version, err)
	}
	return slices.ContainsFunc(releases, func(release ReleaseInfo) bool {
		return release.Version == version
	}), nil
}

// signedPin returns the signed release a version of spec names, or "" for a provider release without the
// version mark, which names none.
func (x *XXMI) signedPin(ctx context.Context, spec libsProviderSpec, version string) (string, error) {
	unmarked, err := x.unmarkedProviderRelease(ctx, spec, version)
	if err != nil || unmarked {
		return "", err
	}
	return signedLibsVersion(version), nil
}

// signedLibsOf returns the signed libraries a version of spec deploys over. A provider release without the version
// mark is self-contained and names none, so a signed runtime or an injector that follows it takes the latest signed
// release, held back to the one deployed in folder until that is cached.
func (x *XXMI) signedLibsOf(ctx context.Context, spec libsProviderSpec, version, folder string) (string, error) {
	unmarked, err := x.unmarkedProviderRelease(ctx, spec, version)
	if err != nil {
		return "", err
	}
	if !unmarked {
		return x.publishedSignedLibs(ctx, spec, version), nil
	}
	return x.latestSignedLibsVersion(ctx, folder, x.verifiedCachedLibsVersion)
}

func (x *XXMI) ensureProviderSignedLibs(ctx context.Context, spec libsProviderSpec, version string) error {
	signed, err := x.signedLibsToFetch(ctx, spec, version)
	if err != nil || signed == "" {
		return err
	}
	return x.EnsureLibsVersion(ctx, signed)
}

// signedLibsToFetch returns the signed release to download ahead of a deployment of a version of spec, or "" for a
// self-contained provider release, which needs none. A signed runtime that follows such a release downloads the
// signed release it deploys when it is deployed.
func (x *XXMI) signedLibsToFetch(ctx context.Context, spec libsProviderSpec, version string) (string, error) {
	unmarked, err := x.unmarkedProviderRelease(ctx, spec, version)
	if err != nil || unmarked {
		return "", err
	}
	return x.publishedSignedLibs(ctx, spec, version), nil
}

// withdrawnSignedLibsTTL is how long a release found withdrawn is replaced without listing the releases again: the
// time CachedReleases keeps a release list.
const withdrawnSignedLibsTTL = time.Hour

// signedLibsWithdrawal is the release that replaces a withdrawn signed release, and when the list was read.
type signedLibsWithdrawal struct {
	replacement string
	checked     time.Time
}

// publishedSignedLibs returns the signed release a marked provider release is built on. When that release is not
// cached and SpectrumQT no longer publishes it, the stable release closest below it takes its place: a provider
// release brings its own d3d11.dll and takes only the loader and the compiler from it. A list that cannot be read
// keeps the release the version names.
func (x *XXMI) publishedSignedLibs(ctx context.Context, spec libsProviderSpec, version string) string {
	signed := signedLibsVersion(version)
	if spec.overlayPackage == "" || !semver.IsValid("v"+signed) || x.verifiedCachedLibsVersion(signed) {
		return signed
	}
	x.signedLibsMu.Lock()
	withdrawn, ok := x.withdrawnSignedLibs[signed]
	x.signedLibsMu.Unlock()
	if ok && time.Since(withdrawn.checked) < withdrawnSignedLibsTTL {
		return withdrawn.replacement
	}

	// The list includes prereleases, which a provider release can be built on.
	ctx = infra.WithGitHubOperation(ctx, "xxmi-list-releases")
	releases, err := x.github.CachedReleases(infra.WithGitHubStaleFallback(ctx), libsRepo, false)
	if err != nil {
		return signed
	}
	confirmed := false
	if replacement := signedLibsReplacement(releases, signed, true); replacement != "" {
		// A cached list can predate the release.
		if fresh, err := x.github.CachedReleases(ctx, libsRepo, true); err == nil {
			releases, confirmed = fresh, true
		}
	}
	replacement := signedLibsReplacement(releases, signed, confirmed)
	if replacement == "" {
		return signed
	}
	if confirmed {
		x.signedLibsMu.Lock()
		if x.withdrawnSignedLibs == nil {
			x.withdrawnSignedLibs = map[string]signedLibsWithdrawal{}
		}
		x.withdrawnSignedLibs[signed] = signedLibsWithdrawal{replacement: replacement, checked: time.Now()}
		x.signedLibsMu.Unlock()
	}
	x.signedLibsDiagnostic.Report(
		x.log,
		fmt.Errorf("XXMI libraries release %s is no longer published", signed),
		"XXMI.signedLibsOf",
		infra.Diagnostic{
			Severity: infra.DiagnosticWarn, Operation: "resolve-signed-libs", Stage: "replace-withdrawn",
			Fields: map[string]any{
				"package": spec.overlayPackage, "version": version, "signed": signed, "replacement": replacement,
			},
		},
	)
	return replacement
}

// signedLibsReplacement returns the stable release closest below signed when releases do not list signed, or "".
// A list that is not confirmed current may predate signed, so it counts only when it lists a later release.
func signedLibsReplacement(releases []github.Release, signed string, confirmed bool) string {
	replacement, later := "", false
	for _, release := range releases {
		version := normalizeVersion(release.TagName)
		if version == signed {
			return ""
		}
		if !semver.IsValid("v" + version) {
			continue
		}
		order := semver.Compare("v"+version, "v"+signed)
		later = later || order > 0
		if order < 0 && !release.Prerelease && semver.Prerelease("v"+version) == "" &&
			(replacement == "" || semver.Compare("v"+version, "v"+replacement) > 0) {
			replacement = version
		}
	}
	if !confirmed && !later {
		return ""
	}
	return replacement
}

// pinProvider returns the provider whose releases an importer's libraries pin names: the shared provider for the
// shared version, otherwise the importer's own provider.
func (x *XXMI) pinProvider(ctx context.Context, cfg ImporterConfig) (libsProviderSpec, error) {
	if cfg.XXMIVersion.Follow == followShared {
		return x.sharedLibsProvider(ctx)
	}
	return x.libsProvider(ctx, cfg)
}

// EnsurePinnedLibs caches the signed libraries the importer's own pinned libraries version deploys over, of which a
// self-contained provider release needs none.
func (x *XXMI) EnsurePinnedLibs(ctx context.Context, cfg ImporterConfig) error {
	version, err := x.pinnedSignedLibs(ctx, cfg)
	if err != nil || version == "" {
		return err
	}
	return x.EnsureLibsVersion(ctx, version)
}

func (x *XXMI) pinnedSignedLibs(ctx context.Context, cfg ImporterConfig) (string, error) {
	if normalizeVersion(cfg.XXMIVersion.Pinned) == "" {
		return "", nil
	}
	spec, err := x.pinProvider(ctx, cfg)
	if err != nil {
		return "", err
	}
	return x.signedLibsToFetch(ctx, spec, cfg.XXMIVersion.Pinned)
}

// GetLibsProviderReleases lists the libraries versions an importer of the provider can be held to.
func (x *XXMI) GetLibsProviderReleases(ctx context.Context, provider string) ([]ReleaseInfo, error) {
	spec, ok := lookupLibsProvider(strings.TrimSpace(provider))
	if !ok {
		return nil, fmt.Errorf("unknown XXMI libraries provider %q", provider)
	}
	return x.ListReleases(ctx, cmp.Or(spec.overlayPackage, "xxmi-libs"))
}

// SetSharedLibsProvider selects the XXMI libraries provider for importers that do not choose their own, in
// place of a shared custom DLL. The provider's libraries are cached first, so a provider that cannot be
// downloaded is not selected.
func (x *XXMI) SetSharedLibsProvider(ctx context.Context, provider string) (returnErr error) {
	client, err := x.settingsClient()
	if err != nil {
		return err
	}
	provider = strings.TrimSpace(provider)

	x.updateMu.Lock()
	defer x.updateMu.Unlock()
	// The download can take a while, and a later selection must not be overwritten when it finishes.
	x.libsProviderMu.Lock()
	defer x.libsProviderMu.Unlock()

	// The shared version names a release of the provider it was picked from, so it moves along with the
	// provider: to the release built on the same signed libraries, or back to following the latest one.
	stored, err := client.Settings.GetValue(ctx, sharedLibsVersionKey)
	if err != nil {
		return err
	}
	pinned, version := "", ""
	if stored != nil {
		pinned = normalizeVersion(*stored)
	}
	from, err := x.sharedLibsProvider(ctx)
	if err != nil {
		return err
	}
	spec, known := lookupLibsProvider(provider)
	if known && pinned != "" {
		if version, err = x.providerPin(ctx, from, spec, pinned); err != nil {
			return err
		}
	}
	if err := x.EnsureLibsProvider(ctx, provider, version); err != nil {
		return err
	}

	// The shared custom DLL goes before the pins move, so the importers that launched it are moved with the
	// rest. A selection that fails afterwards puts it back.
	x.customDLLMu.Lock()
	customDLL, err := client.Settings.GetValue(ctx, sharedCustomDLLKey)
	if err == nil && customDLL != nil && strings.TrimSpace(*customDLL) != "" {
		err = client.Settings.Upsert(ctx, sharedCustomDLLKey, new(string))
		defer func() {
			x.customDLLMu.Lock()
			defer x.customDLLMu.Unlock()
			if returnErr == nil {
				x.reportCleanup(x.pruneCustomDLLsLocked(ctx), "prune-custom-dll")
				return
			}
			x.reportCleanup(
				client.Settings.Upsert(context.WithoutCancel(ctx), sharedCustomDLLKey, customDLL),
				"restore-shared-custom-dll",
			)
		}()
	}
	x.customDLLMu.Unlock()
	if err != nil {
		return err
	}

	// An importer that follows the shared provider but pins its own version holds a release of it as well.
	rows, err := client.XXMIImporters.List(ctx)
	if err != nil {
		return err
	}
	var followers []string
	for _, row := range rows {
		cfg, err := x.GetImporterConfig(ctx, row.Key)
		if err != nil {
			return err
		}
		if cfg.Mode != RuntimeXXMI || cfg.LibsProvider != "" {
			continue
		}
		followers = append(followers, row.Key)
		own := normalizeVersion(cfg.XXMIVersion.Pinned)
		if own == "" {
			continue
		}
		moved, err := x.providerPin(ctx, from, spec, own)
		if err != nil {
			return err
		}
		if moved == own {
			continue
		}
		if err := x.EnsureLibsProvider(ctx, provider, moved); err != nil {
			return err
		}
		cfg.XXMIVersion.Pinned = moved
		if moved == "" {
			cfg.XXMIVersion = VersionPin{Follow: "latest"}
		}
		if err := x.SaveImporterConfig(ctx, row.Key, cfg); err != nil {
			return err
		}
	}
	if version != pinned {
		if err := client.Settings.Upsert(ctx, sharedLibsVersionKey, &version); err != nil {
			return err
		}
	}
	if err := client.Settings.Upsert(ctx, sharedLibsProviderKey, &provider); err != nil {
		return err
	}
	x.notifyDLLChanged(ctx, followers...)
	return nil
}

// EnsureLibsProvider caches the libraries a provider adds to the signed package, so the next launch deploys
// them without downloading. An empty pin caches the release an importer following the latest one deploys.
func (x *XXMI) EnsureLibsProvider(ctx context.Context, provider, pin string) (returnErr error) {
	stage, version := "resolve-provider", ""
	defer func() {
		returnErr = infra.ReportError(x.log, returnErr, "XXMI.EnsureLibsProvider", infra.Diagnostic{
			Operation: "ensure-libs-provider", Stage: stage,
			Fields: map[string]any{"provider": provider, "pin": pin, "version": version},
		})
	}()
	spec, ok := lookupLibsProvider(provider)
	if !ok {
		return fmt.Errorf("unknown XXMI libraries provider %q", provider)
	}
	if spec.overlayPackage == "" {
		return nil
	}

	stage = "resolve-version"
	version, err := x.resolveProviderDLLVersion(ctx, spec, normalizeVersion(pin), "")
	if err != nil {
		return err
	}
	stage = "download"
	return x.ensureProviderDLL(ctx, spec, version)
}

func (x *XXMI) sharedLibsProvider(ctx context.Context) (libsProviderSpec, error) {
	fallback, _ := lookupLibsProvider(defaultLibsProvider)
	client, err := x.settingsClient()
	if err != nil {
		return fallback, err
	}
	stored, err := client.Settings.GetValue(ctx, sharedLibsProviderKey)
	if err != nil || stored == nil {
		return fallback, err
	}
	if spec, ok := lookupLibsProvider(strings.TrimSpace(*stored)); ok {
		return spec, nil
	}
	return fallback, nil
}

// libsProvider returns the provider whose libraries an importer deploys, which is also the one its updates
// follow. Only the XXMI runtime has one; an importer without its own choice follows the shared provider. A
// user-provided DLL replaces only the provider's d3d11.dll, so the provider's release still decides the libraries
// deployed beside it.
func (x *XXMI) libsProvider(ctx context.Context, cfg ImporterConfig) (libsProviderSpec, error) {
	fallback, _ := lookupLibsProvider(signedLibsProvider)
	if cfg.Mode != RuntimeXXMI {
		return fallback, nil
	}
	if cfg.LibsProvider == "" {
		return x.sharedLibsProvider(ctx)
	}
	if spec, ok := lookupLibsProvider(cfg.LibsProvider); ok {
		return spec, nil
	}
	return fallback, nil
}

// MigrateCustomDLLSignedPins gives the signed provider to importers that launch a user-provided DLL with a pin of
// their own that names a signed release under a provider with its own DLL. Such a DLL used to deploy over the
// signed release the pin names whatever the provider, which may have no release built on it, so following the
// provider would fail launches that worked. An importer reached by the shared custom DLL takes it as its own, as
// a provider of its own stops the shared one from reaching it.
func (x *XXMI) MigrateCustomDLLSignedPins(ctx context.Context) error {
	client, err := x.settingsClient()
	if err != nil {
		return err
	}
	state, err := client.SchemaState.Get(ctx, db.SchemaKeyXXMICustomDLLSignedPins)
	if err != nil {
		return err
	}
	if state != nil && state.Value == "1" {
		return nil
	}
	rows, err := client.XXMIImporters.List(ctx)
	if err != nil {
		return err
	}

	var errs []error
	for _, row := range rows {
		err := func() error {
			cfg, err := x.GetImporterConfig(ctx, row.Key)
			if err != nil {
				return err
			}
			pin := normalizeVersion(cfg.XXMIVersion.Pinned)
			if cfg.Mode != RuntimeXXMI || cfg.XXMIVersion.Follow == followShared || pin == "" {
				return nil
			}
			spec, err := x.libsProvider(ctx, cfg)
			if err != nil {
				return err
			}
			if spec.overlayPackage == "" || strings.Contains(pin, spec.versionMark) ||
				spec.unmarkedSince != "" && semver.Compare("v"+pin, "v"+spec.unmarkedSince) >= 0 {
				return nil
			}
			if custom, err := x.launchesCustomDLL(ctx, cfg); err != nil || !custom {
				return err
			}

			if cfg.LibsProvider == "" && cfg.CustomDLL == "" {
				if cfg.CustomDLL, err = x.customDLLID(ctx, cfg); err != nil {
					return err
				}
			}
			cfg.LibsProvider = signedLibsProvider
			if err := x.SaveImporterConfig(ctx, row.Key, cfg); err != nil {
				return err
			}
			x.log.Info(map[string]any{"importer": row.Key, "pin": pin, "from": spec.id, "customDll": cfg.CustomDLL},
				"XXMI.MigrateCustomDLLSignedPins")
			return nil
		}()
		if err != nil {
			errs = append(errs, infra.AnnotateError(err, infra.Diagnostic{
				Operation: "migrate-custom-dll-signed-pins", Fields: map[string]any{"importer": row.Key},
			}))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return client.SchemaState.Upsert(ctx, db.SchemaKeyXXMICustomDLLSignedPins, "1",
		time.Now().UTC().Format(time.RFC3339Nano))
}

// providerRuntimeDLL returns the cached d3d11.dll of the importer's provider, or nil when the provider
// ships the whole signed package.
func (x *XXMI) providerRuntimeDLL(ctx context.Context, cfg ImporterConfig) (*providerRuntimeDLL, error) {
	spec, err := x.libsProvider(ctx, cfg)
	if err != nil || spec.overlayPackage == "" {
		return nil, err
	}
	pin, _, err := x.libsPin(ctx, cfg)
	if err != nil {
		return nil, err
	}
	version, err := x.resolveProviderDLLVersion(ctx, spec, pin, cfg.ImporterFolder)
	if err != nil {
		return nil, err
	}
	if err := x.ensureProviderDLL(ctx, spec, version); err != nil {
		return nil, err
	}
	root, err := x.cacheRoot()
	if err != nil {
		return nil, err
	}
	_, data, err := x.readVerifiedProviderDLL(ctx, root, spec, version)
	if err != nil {
		return nil, fmt.Errorf(LaunchBlockerRuntime+": %w", err)
	}
	companions, err := x.readVerifiedProviderCompanions(ctx, root, spec, version)
	if err != nil {
		return nil, fmt.Errorf(LaunchBlockerRuntime+": %w", err)
	}
	for _, name := range spec.runtimeFiles(version) {
		if _, err := x.verifiedProviderRuntimeFile(ctx, root, spec, version, name); err != nil {
			return nil, fmt.Errorf(LaunchBlockerRuntime+": %w", err)
		}
	}
	return &providerRuntimeDLL{
		source: spec.overlayPackage + "@" + version, data: data, companions: companions,
		folder:        filepath.Join(root, "packages", spec.overlayPackage, version),
		selfContained: spec.selfContained(version),
	}, nil
}

// deploysSelfContainedProvider reports whether the importer's next deployment writes a self-contained provider
// release, which needs no signed libraries.
func (x *XXMI) deploysSelfContainedProvider(ctx context.Context, cfg ImporterConfig) (bool, error) {
	spec, err := x.libsProvider(ctx, cfg)
	if err != nil || spec.overlayPackage == "" {
		return false, err
	}
	pin, _, err := x.libsPin(ctx, cfg)
	if err != nil {
		return false, err
	}
	version, err := x.resolveProviderDLLVersion(ctx, spec, pin, cfg.ImporterFolder)
	if err != nil {
		return false, err
	}
	return spec.selfContained(version), nil
}

// dllFeatureSupport is whether the d3d11.dll an importer's next deployment writes has a feature only some
// providers ship, such as rendering alongside NVIDIA Smooth Motion.
type dllFeatureSupport struct {
	supported bool
	provider  string
	// reason is why the DLL counts as unsupported, and err the failure behind it, if any.
	reason string
	err    error
}

const (
	dllFeatureCustomDLL           = "custom-dll"
	dllFeatureProviderUnresolved  = "provider-unresolved"
	dllFeatureProviderUnsupported = "provider-unsupported"
)

// dllFeatureSupport reports whether the d3d11.dll the importer's next deployment writes comes from a provider
// with the feature. A user-provided DLL cannot be told, so it counts as unsupported.
func (x *XXMI) dllFeatureSupport(
	ctx context.Context,
	cfg ImporterConfig,
	has func(libsProviderSpec) bool,
) dllFeatureSupport {
	custom, err := x.launchesCustomDLL(ctx, cfg)
	if err != nil {
		return dllFeatureSupport{reason: dllFeatureProviderUnresolved, err: err}
	}
	if custom {
		return dllFeatureSupport{reason: dllFeatureCustomDLL}
	}
	spec, err := x.libsProvider(ctx, cfg)
	if err != nil {
		return dllFeatureSupport{provider: spec.id, reason: dllFeatureProviderUnresolved, err: err}
	}
	if !has(spec) {
		return dllFeatureSupport{provider: spec.id, reason: dllFeatureProviderUnsupported}
	}
	return dllFeatureSupport{provider: spec.id, supported: true}
}

// DLLFeatures are the features of the d3d11.dll an importer's next deployment writes that the mod runtimes
// installed for it pick their files by. A user-provided DLL or a provider that cannot be resolved has none, so
// those importers get the files every d3d11.dll reads.
type DLLFeatures struct {
	ShaderSamplerSlots bool
	DX12               bool
	DesktopChannel     bool
	VideoTextures      bool
}

// customDLLFeaturesEnv lists, comma-separated, the features a user-provided d3d11.dll has: "sampler_slots",
// "dx12", "desktop_channel", and "video_textures". It stands in for the provider release check when a provider build runs before
// its release; nothing reads the DLL itself.
const customDLLFeaturesEnv = "NHD_CUSTOM_DLL_FEATURES"

// ImporterDLLFeatures reports the features of the d3d11.dll the importer's next deployment writes.
func (x *XXMI) ImporterDLLFeatures(ctx context.Context, importer string) (DLLFeatures, error) {
	cfg, err := x.GetImporterConfig(ctx, importer)
	if err != nil {
		return DLLFeatures{}, err
	}
	return x.importerDLLFeatures(ctx, cfg)
}

func (x *XXMI) importerDLLFeatures(ctx context.Context, cfg ImporterConfig) (DLLFeatures, error) {
	support := x.dllFeatureSupport(ctx, cfg, func(libsProviderSpec) bool { return true })
	if support.reason == dllFeatureCustomDLL {
		return customDLLFeatures(os.Getenv(customDLLFeaturesEnv)), nil
	}
	spec, ok := lookupLibsProvider(support.provider)
	if !support.supported || !ok {
		return DLLFeatures{}, nil
	}
	features := DLLFeatures{DX12: spec.dx12}
	if spec.shaderSamplerSlotsSince == "" && spec.desktopChannelSince == "" && spec.videoTexturesSince == "" {
		return features, nil
	}
	// The release the next deployment writes decides, as the deployment resolves it: a pin to an older release
	// must not leave a runtime installed for a feature that release lacks.
	pin, _, err := x.libsPin(ctx, cfg)
	if err != nil {
		return DLLFeatures{}, err
	}
	version, err := x.resolveProviderDLLVersion(ctx, spec, pin, cfg.ImporterFolder)
	if err != nil {
		return DLLFeatures{}, err
	}
	features.ShaderSamplerSlots = providerFeatureAt(spec, version, spec.shaderSamplerSlotsSince)
	features.DesktopChannel = providerFeatureAt(spec, version, spec.desktopChannelSince)
	features.VideoTextures = providerFeatureAt(spec, version, spec.videoTexturesSince)
	return features, nil
}

// DLLFeatureState is how far the d3d11.dll an importer's next deployment writes is known to have a feature.
type DLLFeatureState string

const (
	DLLFeatureSupported   DLLFeatureState = "supported"
	DLLFeatureUnsupported DLLFeatureState = "unsupported"
	// DLLFeatureCustom is a user-provided d3d11.dll that does not declare the feature in NHD_CUSTOM_DLL_FEATURES.
	DLLFeatureCustom DLLFeatureState = "custom"
	// DLLFeatureUnknown is an importer whose configuration or provider release could not be resolved.
	DLLFeatureUnknown DLLFeatureState = "unknown"
)

// VideoTexturesState reports whether the d3d11.dll the importer's next deployment writes plays type = Video
// resources.
func (x *XXMI) VideoTexturesState(ctx context.Context, importer string) DLLFeatureState {
	cfg, err := x.GetImporterConfig(ctx, importer)
	if err != nil {
		return DLLFeatureUnknown
	}
	support := x.dllFeatureSupport(ctx, cfg, func(libsProviderSpec) bool { return true })
	switch support.reason {
	case dllFeatureCustomDLL:
		if customDLLFeatures(os.Getenv(customDLLFeaturesEnv)).VideoTextures {
			return DLLFeatureSupported
		}
		return DLLFeatureCustom
	case dllFeatureProviderUnresolved:
		return DLLFeatureUnknown
	}
	features, err := x.importerDLLFeatures(ctx, cfg)
	if err != nil {
		return DLLFeatureUnknown
	}
	if features.VideoTextures {
		return DLLFeatureSupported
	}
	return DLLFeatureUnsupported
}

// DesktopChannelSupported reports whether a game of the importer started by the built-in launcher loads a d3d11.dll
// that serves the desktop channel of internal/gamelink.
func (x *XXMI) DesktopChannelSupported(ctx context.Context, importer string) (bool, error) {
	cfg, reason, err := x.builtInDLLConfig(ctx, strings.ToUpper(strings.TrimSpace(importer)))
	if err != nil || reason != "" {
		return false, err
	}
	features, err := x.importerDLLFeatures(ctx, cfg)
	return features.DesktopChannel, err
}

func providerFeatureAt(spec libsProviderSpec, version, since string) bool {
	return since != "" && providerVersionAtLeast(spec, version, since)
}

func customDLLFeatures(declared string) DLLFeatures {
	var features DLLFeatures
	for name := range strings.SplitSeq(declared, ",") {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "sampler_slots":
			features.ShaderSamplerSlots = true
		case "dx12":
			features.DX12 = true
		case "desktop_channel":
			features.DesktopChannel = true
		case "video_textures":
			features.VideoTextures = true
		}
	}
	return features
}

// providerVersionAtLeast reports whether a provider release is minimum or newer: the signed libraries version
// it is built on compared first, then the provider's own revision. Releases without the version mark replaced
// the marked ones from unmarkedSince on, so each comes after every marked release and they compare by their own
// version. An unparseable version is older than any.
func providerVersionAtLeast(spec libsProviderSpec, version, minimum string) bool {
	type release struct {
		unmarked bool
		base     []int
		revision int
	}
	parse := func(value string) (release, bool) {
		if spec.versionMark == "" {
			return release{}, false
		}
		signed, revision, marked := strings.Cut(normalizeVersion(value), spec.versionMark)
		base, baseOK := dottedVersion(signed)
		if !marked {
			return release{unmarked: true, base: base}, baseOK && len(base) == 3 && spec.unmarkedSince != "" &&
				semver.Compare("v"+signed, "v"+spec.unmarkedSince) >= 0
		}
		number, err := strconv.Atoi(revision)
		if !baseOK || err != nil || number < 0 {
			return release{}, false
		}
		return release{base: base, revision: number}, true
	}
	got, ok := parse(version)
	min, minOK := parse(minimum)
	if !ok || !minOK {
		return false
	}
	if got.unmarked != min.unmarked {
		return got.unmarked
	}
	if c := slices.Compare(got.base, min.base); c != 0 {
		return c > 0
	}
	return got.revision >= min.revision
}

// sharedDLLFollowers lists the importers whose d3d11.dll comes from the shared provider and custom DLL
// selections.
func (x *XXMI) sharedDLLFollowers(ctx context.Context, client *db.Client) ([]string, error) {
	rows, err := client.XXMIImporters.List(ctx)
	if err != nil {
		return nil, err
	}
	var followers []string
	for _, row := range rows {
		cfg, err := x.GetImporterConfig(ctx, row.Key)
		if err != nil {
			return nil, err
		}
		if cfg.Mode == RuntimeXXMI && cfg.LibsProvider == "" {
			followers = append(followers, row.Key)
		}
	}
	return followers, nil
}

// providerPin moves a pinned libraries version of provider from to provider to: to the release built on the
// same signed libraries, or to "" when to has none and the pin goes back to following the latest release.
func (x *XXMI) providerPin(ctx context.Context, from, to libsProviderSpec, pinned string) (string, error) {
	signed, err := x.signedPin(ctx, from, pinned)
	switch {
	case err != nil:
		return "", err
	case to.overlayPackage == "":
		return signed, nil
	case from.id == to.id:
		return x.providerRelease(ctx, to, pinned)
	case signed == "":
		return "", nil
	}
	return x.providerReleaseOn(ctx, to, signed, false)
}

// providerRelease returns the provider release a pinned libraries version stands for: that release, or the
// newest one built on the signed libraries the pin names. It is "" when the provider has neither.
func (x *XXMI) providerRelease(ctx context.Context, spec libsProviderSpec, pin string) (string, error) {
	if spec.versionMark != "" && strings.Contains(pin, spec.versionMark) {
		return pin, nil
	}
	return x.providerReleaseOn(ctx, spec, pin, true)
}

// providerReleaseOn returns the newest provider release with the version mark built on the signed release
// signed, or "" when there is none. With exact, a release named signed is taken first, as a pin of the
// provider names it.
func (x *XXMI) providerReleaseOn(
	ctx context.Context,
	spec libsProviderSpec,
	signed string,
	exact bool,
) (string, error) {
	releases, err := x.ListReleases(ctx, spec.overlayPackage)
	if err != nil {
		return "", err
	}
	built := ""
	for _, release := range releases {
		if exact && release.Version == signed {
			return signed, nil
		}
		if built == "" && strings.Contains(release.Version, spec.versionMark) &&
			signedLibsVersion(release.Version) == signed {
			built = release.Version
		}
	}
	return built, nil
}

// resolveProviderDLLVersion picks the provider release an importer deploys: the pinned one, or else the
// latest release with the same rules as the signed libraries, where a skipped or not yet cached update keeps
// the deployed one.
func (x *XXMI) resolveProviderDLLVersion(
	ctx context.Context,
	spec libsProviderSpec,
	pin, importerFolder string,
) (string, error) {
	client, err := x.settingsClient()
	if err != nil {
		return "", err
	}
	if pin != "" {
		version, err := x.providerRelease(ctx, spec, pin)
		if err != nil {
			return "", fmt.Errorf("resolve %s for XXMI libraries %s: %w", spec.overlayPackage, pin, err)
		}
		if version == "" {
			return "", fmt.Errorf("%s has no release for XXMI libraries %s", spec.overlayPackage, pin)
		}
		return version, nil
	}
	deployed := x.providerDLLBaseVersion(importerFolder, spec)
	cacheVerified := func(version string) bool { return x.verifiedProviderDLL(ctx, spec, version) }
	pkg, err := client.XXMIPackages.Get(ctx, spec.overlayPackage)
	if err != nil {
		return "", err
	}
	if pkg == nil || pkg.LatestVersion == nil || strings.TrimSpace(*pkg.LatestVersion) == "" {
		releases, err := x.ListReleases(ctx, spec.overlayPackage)
		if err == nil && len(releases) > 0 {
			return selectLibsVersion(releases[0].Version, "", "", deployed, cacheVerified), nil
		}
		if deployed != "" {
			return deployed, nil
		}
		if err != nil {
			return "", fmt.Errorf("resolve latest %s: %w", spec.overlayPackage, err)
		}
		return "", fmt.Errorf("%s has no releases", spec.overlayPackage)
	}
	latest, skipped, downgrade := packageVersions(pkg)
	return selectLibsVersion(latest, skipped, downgrade, deployed, cacheVerified), nil
}

func (x *XXMI) ensureProviderDLL(ctx context.Context, spec libsProviderSpec, version string) error {
	x.packageMu.Lock()
	defer x.packageMu.Unlock()
	return x.ensureProviderDLLLocked(ctx, spec, version, false)
}

// redownloadProviderRelease replaces the cached provider release an importer deploys with a fresh download and
// returns its manifest entry, or "" for an importer that deploys none. The cached files are only ever held to
// the digests they were downloaded with, so a release published again under its version is not fetched
// otherwise. A download that fails leaves the cached entry as it was.
func (x *XXMI) redownloadProviderRelease(ctx context.Context, cfg ImporterConfig) (string, error) {
	spec, err := x.libsProvider(ctx, cfg)
	if err != nil || spec.overlayPackage == "" {
		return "", err
	}
	pin, _, err := x.libsPin(ctx, cfg)
	if err != nil {
		return "", err
	}
	version, err := x.resolveProviderDLLVersion(ctx, spec, pin, cfg.ImporterFolder)
	if err != nil {
		return "", err
	}

	x.packageMu.Lock()
	defer x.packageMu.Unlock()
	return spec.overlayPackage + "@" + version, x.ensureProviderDLLLocked(ctx, spec, version, true)
}

// ensureProviderDLLLocked downloads a provider d3d11.dll into the package cache unless a verified copy is
// already there. redownload fetches the release again even then, with its metadata read from GitHub instead of
// the cached listing. The caller must hold packageMu.
func (x *XXMI) ensureProviderDLLLocked(
	ctx context.Context,
	spec libsProviderSpec,
	version string,
	redownload bool,
) error {
	ctx = infra.WithGitHubOperation(ctx, "xxmi-install-provider-dll")
	if redownload {
		ctx = infra.WithGitHubRefresh(ctx, true)
	}
	version = normalizeVersion(strings.TrimSpace(version))
	if version == "" || version == "." || version == ".." || strings.ContainsAny(version, `\/:*?"<>|`) {
		return fmt.Errorf("invalid %s version", spec.overlayPackage)
	}
	root, err := x.cacheRoot()
	if err != nil {
		return err
	}
	parent := filepath.Join(root, "packages", spec.overlayPackage)
	destination := filepath.Join(parent, version)
	replace := false
	if info, err := os.Lstat(destination); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s cache is not a regular directory", spec.overlayPackage)
		}
		replace = true
		source, _, err := x.readVerifiedProviderDLL(ctx, root, spec, version)
		if err == nil && !redownload {
			stale := x.staleProviderFiles(ctx, root, spec, version, source)
			if len(stale) == 0 {
				return nil
			}

			err := x.refreshProviderFiles(ctx, root, spec, version, destination, source, stale)
			if err == nil || infra.IsCancellationError(err) {
				return err
			}

			// The DLL may not work without its companion libraries, and an entry that was never searched for
			// them reads as a release that ships none. An entry never searched for its dependency manifest is
			// complete as releases before the manifest were, unless the release turns out to break it.
			deferrable := func(name string) bool {
				return name == providerININame ||
					name == providerDependenciesName && !slices.Contains(source.Searched, providerDependenciesName)
			}
			if errors.Is(err, errProviderReleaseUnusable) ||
				slices.ContainsFunc(stale, func(name string) bool { return !deferrable(name) }) {
				return fmt.Errorf("refresh %s %s: %w", spec.overlayPackage, version, err)
			}

			// The verified DLL still launches, so a refresh that could not run only leaves the options of
			// its d3dx.ini, or the libraries a manifest adds, out until a later launch reaches them.
			_ = infra.ReportError(x.log, err, "XXMI.ensureProviderDLL", infra.Diagnostic{
				Severity: infra.DiagnosticWarn, Operation: "ensure-libs-provider", Stage: "refresh",
				Fields: map[string]any{"package": spec.overlayPackage, "version": version},
			})
			return nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return x.downloadProviderRelease(ctx, spec, version, parent, replace)
}

// downloadProviderRelease downloads and verifies the files of a provider release and moves them into the
// package cache. replace drops the entry already there, which is only a copy of the same release. The caller
// must hold packageMu.
func (x *XXMI) downloadProviderRelease(
	ctx context.Context,
	spec libsProviderSpec,
	version, parent string,
	replace bool,
) error {
	destination := filepath.Join(parent, version)
	release, err := x.findProviderRelease(ctx, spec, version)
	if err != nil {
		return err
	}
	isDLL := func(asset github.Asset) bool {
		return asset.Name == customDLLName && asset.BrowserDownloadURL != ""
	}
	assetIndex := slices.IndexFunc(release.Assets, isDLL)

	// GitHub lists a release before its assets finish uploading, and a listing fetched in that window stays
	// cached for an hour.
	if assetIndex < 0 {
		release, err = x.findProviderRelease(infra.WithGitHubRefresh(ctx, true), spec, version)
		if err != nil {
			return err
		}
		assetIndex = slices.IndexFunc(release.Assets, isDLL)
	}
	if assetIndex < 0 {
		return fmt.Errorf("%s release %s has no %s", spec.overlayPackage, version, customDLLName)
	}
	asset := release.Assets[assetIndex]

	// The published size keeps an oversized asset from being downloaded at all. Metadata without one, or
	// with a wrong one, is still held to the limit while the file streams.
	if asset.Size > customDLLSizeLimit {
		return fmt.Errorf("%s %s exceeds size limit", spec.overlayPackage, version)
	}

	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(parent, version+".tmp-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	dllPath := filepath.Join(staging, customDLLName)
	if err := x.downloadPackageFile(
		ctx,
		spec.overlayPackage, version,
		github.FileRequest{
			Repo: spec.repo, URL: asset.BrowserDownloadURL, Destination: dllPath, MaxSize: customDLLSizeLimit,
		},
	); err != nil {
		return fmt.Errorf("download %s %s: %w", spec.overlayPackage, version, err)
	}
	info, err := os.Stat(dllPath)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > customDLLSizeLimit {
		return fmt.Errorf("%s %s is not a regular file or exceeds size limit", spec.overlayPackage, version)
	}
	data, err := os.ReadFile(dllPath)
	if err != nil {
		return err
	}

	// The release is unsigned, so a file GitHub published no digest for cannot be checked at all.
	verified, err := verifyReleaseDigest(*release, customDLLName, data)
	if err != nil {
		return fmt.Errorf("%s %s: %w", spec.overlayPackage, version, err)
	}
	if !verified {
		return fmt.Errorf("%s release %s has no asset digest", spec.overlayPackage, version)
	}
	if err := validateCustomDLLImage(data); err != nil {
		return fmt.Errorf("%s %s: %w", spec.overlayPackage, version, err)
	}
	iniHash, err := x.downloadProviderINI(ctx, spec, version, *release, staging)
	if err != nil {
		return err
	}
	manifestHash, manifest, err := x.downloadProviderDependencies(ctx, spec, version, *release, staging)
	if err != nil {
		return err
	}
	names, listed, err := spec.dependencies(manifest)
	if err != nil {
		return fmt.Errorf(
			"%w: %s %s %s: %w", errProviderReleaseUnusable, spec.overlayPackage, version, providerDependenciesName, err,
		)
	}
	files, err := x.downloadProviderCompanions(ctx, spec, version, *release, staging, names, listed)
	if err != nil {
		return err
	}
	runtime, err := x.downloadProviderCompanions(
		ctx, spec, version, *release, staging, spec.runtimeFiles(version), true,
	)
	if err != nil {
		return err
	}
	maps.Copy(files, runtime)
	files[providerININame], files[providerDependenciesName] = iniHash, manifestHash
	if err := x.verifyProviderProvenance(ctx, spec, version, release.TagName, hashBytes(data), files); err != nil {
		return fmt.Errorf("%s %s: %w", spec.overlayPackage, version, err)
	}
	metadata, err := json.MarshalIndent(providerDLLSource{
		Version: version, Tag: release.TagName, SHA256: hashBytes(data), Size: int64(len(data)),
		FetchedAt: time.Now().UTC().Format(time.RFC3339),
		Searched: slices.Concat(
			[]string{providerININame, providerDependenciesName}, names, spec.runtimeFiles(version),
		),
	}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(staging, providerDLLMetadata), metadata, 0o600); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// The entry is moved aside instead of deleted. A folder with a file some process holds open refuses the
	// move as a whole, where deleting it would take the DLL and leave the rest. The name is not a version,
	// so a leftover is never read as a cached release.
	replaced := destination + "~replaced"
	if replace {
		if err := os.RemoveAll(replaced); err != nil {
			return err
		}
		if err := os.Rename(destination, replaced); err != nil {
			return err
		}
	}
	if err := os.Rename(staging, destination); err != nil {
		if replace {
			err = errors.Join(err, os.Rename(replaced, destination))
		}
		return err
	}
	if replace {
		x.reportCleanup(os.RemoveAll(replaced), "replace-provider-release")
	}
	return x.recordProviderHashes(ctx, spec, version, hashBytes(data), files)
}

func (x *XXMI) findProviderRelease(
	ctx context.Context,
	spec libsProviderSpec,
	version string,
) (*github.Release, error) {
	releases, err := x.github.AllReleases(ctx, spec.repo)
	if err != nil {
		return nil, err
	}
	for i := range releases {
		if normalizeVersion(releases[i].TagName) == version {
			return &releases[i], nil
		}
	}
	return nil, fmt.Errorf("%s release %s not found", spec.overlayPackage, version)
}

// downloadProviderINI downloads the d3dx.ini of a provider release into staging and returns its hash, or ""
// when the release ships none. Its options decide what the DLL loads, so it is held to its published digest
// like the DLL, and one that could not be checked is not downloaded at all.
func (x *XXMI) downloadProviderINI(
	ctx context.Context,
	spec libsProviderSpec,
	version string,
	release github.Release,
	staging string,
) (string, error) {
	hash, _, err := x.downloadProviderTextFile(ctx, spec, version, release, staging, providerININame)
	return hash, err
}

// downloadProviderDependencies downloads the dependency manifest of a provider release into staging and returns
// its hash and content, or "" and nil when the release ships none. It decides which libraries the game loads, so
// it is held to its published digest like them.
func (x *XXMI) downloadProviderDependencies(
	ctx context.Context,
	spec libsProviderSpec,
	version string,
	release github.Release,
	staging string,
) (string, []byte, error) {
	return x.downloadProviderTextFile(ctx, spec, version, release, staging, providerDependenciesName)
}

func (x *XXMI) downloadProviderTextFile(
	ctx context.Context,
	spec libsProviderSpec,
	version string,
	release github.Release,
	staging, name string,
) (string, []byte, error) {
	index := slices.IndexFunc(release.Assets, func(asset github.Asset) bool {
		return asset.Name == name && asset.BrowserDownloadURL != ""
	})
	if index < 0 {
		return "", nil, nil
	}
	asset, limit := release.Assets[index], providerFileSizeLimit(name)
	if asset.Size > limit {
		return "", nil, fmt.Errorf("%s %s %s exceeds size limit", spec.overlayPackage, version, name)
	}
	if asset.Digest == "" {
		return "", nil, fmt.Errorf("%s release %s has no asset digest for %s", spec.overlayPackage, version, name)
	}

	path := filepath.Join(staging, name)
	if err := x.github.DownloadFile(ctx, github.FileRequest{
		Repo: spec.repo, URL: asset.BrowserDownloadURL, Destination: path, MaxSize: limit,
	}); err != nil {
		return "", nil, fmt.Errorf("download %s %s %s: %w", spec.overlayPackage, version, name, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	verified, err := verifyReleaseDigest(release, name, data)
	if err == nil && !verified {
		err = errors.New("no asset digest")
	}
	if err != nil {
		return "", nil, fmt.Errorf("%s %s %s: %w", spec.overlayPackage, version, name, err)
	}
	return hashBytes(data), data, nil
}

// downloadProviderCompanions downloads the named companion libraries of a provider release into staging and
// returns their hashes by file name. A release ships any of them or none, unless required, as files its manifest
// lists or providerRuntimeFiles are, when one it does not ship makes it unusable. They are code that runs like
// the DLL, so each is held to its published digest, and one that could not be checked is not downloaded at all.
func (x *XXMI) downloadProviderCompanions(
	ctx context.Context,
	spec libsProviderSpec,
	version string,
	release github.Release,
	staging string,
	names []string,
	required bool,
) (map[string]string, error) {
	hashes := map[string]string{}
	for _, name := range names {
		index := slices.IndexFunc(release.Assets, func(asset github.Asset) bool {
			return asset.Name == name && asset.BrowserDownloadURL != ""
		})
		if index < 0 && required {
			return nil, fmt.Errorf(
				"%w: %s release %s has no %s asset", errProviderReleaseUnusable, spec.overlayPackage, version, name,
			)
		}
		if index < 0 {
			continue
		}
		asset := release.Assets[index]
		if asset.Size > customDLLSizeLimit {
			return nil, fmt.Errorf("%s %s %s exceeds size limit", spec.overlayPackage, version, name)
		}
		if asset.Digest == "" {
			return nil, fmt.Errorf("%s release %s has no asset digest for %s", spec.overlayPackage, version, name)
		}

		path := filepath.Join(staging, name)
		if err := x.downloadPackageFile(
			ctx,
			spec.overlayPackage, version,
			github.FileRequest{
				Repo: spec.repo, URL: asset.BrowserDownloadURL, Destination: path, MaxSize: customDLLSizeLimit,
			},
		); err != nil {
			return nil, fmt.Errorf("download %s %s %s: %w", spec.overlayPackage, version, name, err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		verified, err := verifyReleaseDigest(release, name, data)
		if err == nil && !verified {
			err = errors.New("no asset digest")
		}
		if err == nil {
			err = validateCustomDLLImage(data)
		}
		if err != nil {
			return nil, fmt.Errorf("%s %s %s: %w", spec.overlayPackage, version, name, err)
		}
		hashes[name] = hashBytes(data)
	}
	return hashes, nil
}

// staleProviderFiles names the files beside a cached provider d3d11.dll that have to be fetched again: the ones
// the release was never searched for, and the ones whose cached copy is no longer the verified download.
func (x *XXMI) staleProviderFiles(
	ctx context.Context,
	root string,
	spec libsProviderSpec,
	version string,
	source providerDLLSource,
) []string {
	stale := slices.DeleteFunc([]string{providerININame, providerDependenciesName}, func(name string) bool {
		return x.providerFileFresh(ctx, root, spec, version, source, name, false)
	})

	// An entry whose manifest is stale deploys the libraries releases shipped before the manifest until the
	// refresh fetches it, so those are what it is checked for.
	var manifest []byte
	if !slices.Contains(stale, providerDependenciesName) {
		var err error
		manifest, err = x.readVerifiedProviderFile(
			ctx, root, spec, version, providerDependenciesName, providerDependenciesSizeLimit,
		)
		if err != nil {
			return append(stale, providerDependenciesName)
		}
	}
	names, listed, err := spec.dependencies(manifest)
	if err != nil {
		return append(stale, providerDependenciesName)
	}
	for _, name := range names {
		if !x.providerFileFresh(ctx, root, spec, version, source, name, listed) {
			stale = append(stale, name)
		}
	}
	for _, name := range spec.runtimeFiles(version) {
		if !x.providerFileFresh(ctx, root, spec, version, source, name, true) {
			stale = append(stale, name)
		}
	}
	return stale
}

// providerFileFresh is whether a file beside a cached provider d3d11.dll was searched for in its release and
// is still the verified download. One the release shipped none of is fresh while absent unless required, as a
// file a dependency manifest lists is.
func (x *XXMI) providerFileFresh(
	ctx context.Context,
	root string,
	spec libsProviderSpec,
	version string,
	source providerDLLSource,
	name string,
	required bool,
) bool {
	if !slices.Contains(source.Searched, name) {
		return false
	}
	data, err := x.readVerifiedProviderFile(ctx, root, spec, version, name, providerFileSizeLimit(name))
	return err == nil && (data != nil || !required)
}

// refreshProviderFiles brings the stale files of a cache entry in line with its release and leaves the verified
// DLL and the other files in place. A stale dependency manifest is fetched first, and the libraries it lists are
// then fetched where the entry lacks them and removed where it no longer lists them. A d3dx.ini that cannot be
// fetched is reported and does not fail the refresh. The metadata is written last, so an entry that was only
// partly refreshed is refreshed again. The caller must hold packageMu.
func (x *XXMI) refreshProviderFiles(
	ctx context.Context,
	root string,
	spec libsProviderSpec,
	version, destination string,
	source providerDLLSource,
	stale []string,
) error {
	release, err := x.findProviderRelease(ctx, spec, version)
	if err != nil {
		return err
	}
	recorded, err := x.providerDLLHashes(ctx)
	if err != nil {
		return err
	}
	staging, err := os.MkdirTemp(filepath.Dir(destination), version+".tmp-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(staging) }()

	// A file this refresh does not look for keeps its cached copy and its record.
	prefix := providerFileHashKey(spec, version, "")
	files := map[string]string{}
	for key, hash := range recorded {
		if name, ok := strings.CutPrefix(key, prefix); ok {
			files[name] = hash
		}
	}

	// fetched tells whether the release ships each file this refresh looked for.
	fetched := map[string]bool{}
	searched := slices.Clone(source.Searched)
	var manifest []byte
	if slices.Contains(stale, providerDependenciesName) {
		var hash string
		hash, manifest, err = x.downloadProviderDependencies(ctx, spec, version, *release, staging)
		if err != nil {
			return err
		}
		files[providerDependenciesName], fetched[providerDependenciesName] = hash, hash != ""
		searched = append(searched, providerDependenciesName)
	} else {
		manifest, err = x.readVerifiedProviderFile(
			ctx, root, spec, version, providerDependenciesName, providerDependenciesSizeLimit,
		)
		if err != nil {
			return err
		}
	}
	names, listed, err := spec.dependencies(manifest)
	if err != nil {
		return fmt.Errorf(
			"%w: %s %s %s: %w", errProviderReleaseUnusable, spec.overlayPackage, version, providerDependenciesName, err,
		)
	}

	// A library the release no longer ships goes with its record, so it is not deployed from this entry.
	runtime := spec.runtimeFiles(version)
	for name := range files {
		if providerDependencyPattern.MatchString(name) && !slices.Contains(names, name) &&
			!slices.Contains(runtime, name) {
			delete(files, name)
			fetched[name] = false
		}
	}
	for _, group := range []struct {
		names    []string
		required bool
	}{{names, listed}, {runtime, true}} {
		missing := slices.DeleteFunc(slices.Clone(group.names), func(name string) bool {
			return x.providerFileFresh(ctx, root, spec, version, source, name, group.required)
		})
		downloaded, err := x.downloadProviderCompanions(
			ctx, spec, version, *release, staging, missing, group.required,
		)
		if err != nil {
			return err
		}
		for _, name := range missing {
			files[name], fetched[name] = downloaded[name], downloaded[name] != ""
		}
		searched = append(searched, missing...)
	}

	// A launch works without the d3dx.ini, so one that cannot be fetched does not hold back the companion
	// libraries. The cached file and its record stay as they are, and the entry counts as never searched for
	// it so that the next refresh looks again.
	if slices.Contains(stale, providerININame) {
		hash, iniErr := x.downloadProviderINI(ctx, spec, version, *release, staging)
		switch {
		case iniErr == nil:
			files[providerININame], fetched[providerININame] = hash, hash != ""
			searched = append(searched, providerININame)
		case infra.IsCancellationError(iniErr):
			return iniErr
		default:
			_ = infra.ReportError(x.log, iniErr, "XXMI.ensureProviderDLL", infra.Diagnostic{
				Severity: infra.DiagnosticWarn, Operation: "ensure-libs-provider", Stage: "refresh-ini",
				Fields: map[string]any{"package": spec.overlayPackage, "version": version},
			})
			searched = slices.DeleteFunc(searched, func(name string) bool { return name == providerININame })
		}
	}
	// The files fetched again are held to the provenance of the cached DLL, as a download of the release is.
	refreshed := map[string]string{}
	for name, present := range fetched {
		if present {
			refreshed[name] = files[name]
		}
	}
	if len(refreshed) > 0 && providerReleaseAttested(spec, version, spec.filesAttestedSince) {
		if err := x.verifyProviderProvenance(
			ctx,
			spec,
			version,
			release.TagName,
			source.SHA256,
			refreshed,
		); err != nil {
			return fmt.Errorf("%s %s: %w", spec.overlayPackage, version, err)
		}
	}

	slices.Sort(searched)
	source.Searched = slices.Compact(searched)
	metadata, err := json.MarshalIndent(source, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(staging, providerDLLMetadata), metadata, 0o600); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// The record goes first: it is the step a cancellation can still fail, and failing it here leaves the
	// cached file and its old record in agreement.
	if err := x.recordProviderHashes(ctx, spec, version, source.SHA256, files); err != nil {
		return err
	}
	for name, present := range fetched {
		cached := filepath.Join(destination, name)
		if !present {
			if err := os.Remove(cached); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		} else if err := platform.ReplaceAtomic(filepath.Join(staging, name), cached); err != nil {
			return err
		}
	}
	return platform.ReplaceAtomic(
		filepath.Join(staging, providerDLLMetadata), filepath.Join(destination, providerDLLMetadata),
	)
}

func providerFileHashKey(spec libsProviderSpec, version, name string) string {
	return spec.overlayPackage + "@" + version + "/" + name
}

// providerDLLHashes returns the hashes of the provider files this installation checked against their published
// digest, keyed "<overlay package>@<version>" for the DLL and providerFileHashKey for the files beside it. They are
// stored outside the package cache, so a cache entry whose DLL and metadata were rewritten together does not
// pass for the verified download.
func (x *XXMI) providerDLLHashes(ctx context.Context) (map[string]string, error) {
	client, err := x.settingsClient()
	if err != nil {
		return nil, err
	}
	stored, err := client.Settings.GetValue(ctx, providerDLLHashesKey)
	if err != nil {
		return nil, err
	}
	hashes := map[string]string{}
	if stored != nil {
		// An unreadable record verifies nothing, and the entries it covered are downloaded again.
		_ = json.Unmarshal([]byte(*stored), &hashes)
	}
	// A stored JSON null decodes into a nil map, which recordProviderHashes could not add to.
	if hashes == nil {
		hashes = map[string]string{}
	}
	return hashes, nil
}

// recordProviderHashes remembers the downloaded and verified files of a provider release. files replaces the
// records of the files beside the DLL by name, so one left out or without a hash, which the release no longer
// ships, loses its record. The caller must hold packageMu.
func (x *XXMI) recordProviderHashes(
	ctx context.Context,
	spec libsProviderSpec,
	version, dll string,
	files map[string]string,
) error {
	client, err := x.settingsClient()
	if err != nil {
		return err
	}
	hashes, err := x.providerDLLHashes(ctx)
	if err != nil {
		return err
	}
	hashes[spec.overlayPackage+"@"+version] = dll
	prefix := providerFileHashKey(spec, version, "")
	maps.DeleteFunc(hashes, func(key, _ string) bool { return strings.HasPrefix(key, prefix) })
	for name, hash := range files {
		if hash != "" {
			hashes[prefix+name] = hash
		}
	}
	encoded, err := json.Marshal(hashes)
	if err != nil {
		return err
	}
	value := string(encoded)
	return client.Settings.Upsert(ctx, providerDLLHashesKey, &value)
}

// readVerifiedProviderDLL returns a cached provider d3d11.dll that is still the file this installation
// downloaded and verified.
func (x *XXMI) readVerifiedProviderDLL(
	ctx context.Context,
	root string,
	spec libsProviderSpec,
	version string,
) (providerDLLSource, []byte, error) {
	source, data, err := readProviderDLL(root, spec, version)
	if err != nil {
		return providerDLLSource{}, nil, err
	}
	hashes, err := x.providerDLLHashes(ctx)
	if err != nil {
		return providerDLLSource{}, nil, err
	}
	if hashes[spec.overlayPackage+"@"+version] != source.SHA256 {
		return providerDLLSource{}, nil, fmt.Errorf(
			"%s %s is not the verified download", spec.overlayPackage, version,
		)
	}
	return source, data, nil
}

// verifiedProviderINI returns the d3dx.ini cached with a deployed provider d3d11.dll, named by the runtime
// manifest as "<overlay package>@<version>". It is nil when the release ships none.
func (x *XXMI) verifiedProviderINI(ctx context.Context, root, source string) ([]byte, error) {
	spec, version, err := parseProviderSource(source)
	if err != nil {
		return nil, err
	}
	return x.readVerifiedProviderINI(ctx, root, spec, version)
}

// readVerifiedProviderINI returns the cached d3dx.ini of a provider release, or nil when no d3dx.ini was
// downloaded for it.
func (x *XXMI) readVerifiedProviderINI(
	ctx context.Context,
	root string,
	spec libsProviderSpec,
	version string,
) ([]byte, error) {
	return x.readVerifiedProviderFile(ctx, root, spec, version, providerININame, providerINISizeLimit)
}

// readVerifiedProviderCompanions returns the cached companion libraries of a provider release by file name,
// each still the file this installation downloaded and verified. They are the ones its cached dependency
// manifest lists, all of which must be there.
func (x *XXMI) readVerifiedProviderCompanions(
	ctx context.Context,
	root string,
	spec libsProviderSpec,
	version string,
) (map[string][]byte, error) {
	manifest, err := x.readVerifiedProviderFile(
		ctx, root, spec, version, providerDependenciesName, providerDependenciesSizeLimit,
	)
	if err != nil {
		return nil, err
	}
	names, listed, err := spec.dependencies(manifest)
	if err != nil {
		return nil, fmt.Errorf("%s %s %s: %w", spec.overlayPackage, version, providerDependenciesName, err)
	}
	companions := map[string][]byte{}
	for _, name := range names {
		data, err := x.readVerifiedProviderFile(ctx, root, spec, version, name, customDLLSizeLimit)
		if err != nil {
			return nil, err
		}
		if data == nil && listed {
			return nil, fmt.Errorf("%s %s has no cached %s", spec.overlayPackage, version, name)
		}
		if data != nil {
			companions[name] = data
		}
	}
	return companions, nil
}

// readVerifiedProviderFile returns a file cached beside a provider d3d11.dll, or nil when none was downloaded
// for the release. A recorded file that is missing is an error like one that was rewritten.
func (x *XXMI) readVerifiedProviderFile(
	ctx context.Context,
	root string,
	spec libsProviderSpec,
	version, name string,
	sizeLimit int64,
) ([]byte, error) {
	hashes, err := x.providerDLLHashes(ctx)
	if err != nil {
		return nil, err
	}
	want, recorded := hashes[providerFileHashKey(spec, version, name)]
	path := filepath.Join(root, "packages", spec.overlayPackage, version, name)
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) && !recorded {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > sizeLimit {
		return nil, fmt.Errorf("%s is not a regular file or exceeds size limit", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !recorded || want != hashBytes(data) {
		return nil, fmt.Errorf("%s is not the verified download", path)
	}
	return data, nil
}

// verifiedProviderRuntimeFile returns the path of a file of providerRuntimeFiles cached with a self-contained
// provider release, after checking that it is the file this installation downloaded and verified.
func (x *XXMI) verifiedProviderRuntimeFile(
	ctx context.Context,
	root string,
	spec libsProviderSpec,
	version, name string,
) (string, error) {
	data, err := x.readVerifiedProviderFile(ctx, root, spec, version, name, customDLLSizeLimit)
	if err != nil {
		return "", err
	}
	if data == nil {
		return "", fmt.Errorf("%s %s has no cached %s", spec.overlayPackage, version, name)
	}
	return filepath.Join(root, "packages", spec.overlayPackage, version, name), nil
}

// runtimeLibsFolder returns the cache folder the deployment a runtime manifest Source names took
// d3dcompiler_47.dll from, and the loader with it: the signed libraries of "xxmi-libs@<version>", or the entry of
// a self-contained provider release. verify checks the files in it first.
func (x *XXMI) runtimeLibsFolder(ctx context.Context, root, source string, verify bool) (string, error) {
	if version, ok := strings.CutPrefix(source, "xxmi-libs@"); ok {
		if !semver.IsValid("v" + version) {
			return "", errors.New("invalid library source")
		}
		folder := filepath.Join(root, "packages", "xxmi-libs", version)
		if verify {
			if err := verifyXXMILibsCache(folder, version); err != nil {
				return "", err
			}
		}
		return folder, nil
	}

	spec, version, err := parseProviderSource(source)
	if err != nil || !spec.selfContained(version) {
		return "", errors.New("invalid library source")
	}
	if verify {
		for _, name := range providerRuntimeFiles {
			if _, err := x.verifiedProviderRuntimeFile(ctx, root, spec, version, name); err != nil {
				return "", err
			}
		}
	}
	return filepath.Join(root, "packages", spec.overlayPackage, version), nil
}

// selfContainedSource reports whether a runtime manifest Source names a self-contained provider release.
func selfContainedSource(source string) bool {
	spec, version, err := parseProviderSource(source)
	return err == nil && spec.selfContained(version)
}

func parseProviderSource(source string) (libsProviderSpec, string, error) {
	pkg, version, ok := strings.Cut(source, "@")
	spec, known := lookupOverlayPackage(pkg)
	if !ok || !known || version == "" || version == "." || version == ".." ||
		strings.ContainsAny(version, `\/:*?"<>|`) {
		return libsProviderSpec{}, "", fmt.Errorf("invalid libraries provider source %q", source)
	}
	return spec, version, nil
}

// readProviderDLL returns a cached provider d3d11.dll after checking its bytes against its own metadata. That
// alone only finds damage; readVerifiedProviderDLL ties the entry to the verified download.
func readProviderDLL(root string, spec libsProviderSpec, version string) (providerDLLSource, []byte, error) {
	folder := filepath.Join(root, "packages", spec.overlayPackage, version)
	metadata, err := os.ReadFile(filepath.Join(folder, providerDLLMetadata))
	if err != nil {
		return providerDLLSource{}, nil, err
	}
	// Builds before Searched recorded a search as one flag per kind of file. The companion flag stands for the
	// two libraries those builds knew of, not for the ones added since.
	var stored struct {
		providerDLLSource
		INIChecked        bool `json:"iniChecked"`
		CompanionsChecked bool `json:"companionsChecked"`
	}
	if err := json.Unmarshal(metadata, &stored); err != nil {
		return providerDLLSource{}, nil, fmt.Errorf("decode %s metadata: %w", spec.overlayPackage, err)
	}
	source := stored.providerDLLSource
	var flagged []string
	if stored.INIChecked {
		flagged = append(flagged, providerININame)
	}
	if stored.CompanionsChecked {
		flagged = append(flagged, "dxcompiler.dll", "dxil.dll")
	}
	for _, name := range flagged {
		if !slices.Contains(source.Searched, name) {
			source.Searched = append(source.Searched, name)
		}
	}
	if source.Version != version || source.SHA256 == "" {
		return providerDLLSource{}, nil, fmt.Errorf("%s metadata mismatch", spec.overlayPackage)
	}
	data, err := os.ReadFile(filepath.Join(folder, customDLLName))
	if err != nil {
		return providerDLLSource{}, nil, err
	}
	if hashBytes(data) != source.SHA256 {
		return providerDLLSource{}, nil, fmt.Errorf("%s hash mismatch", spec.overlayPackage)
	}
	return source, data, nil
}

func (x *XXMI) verifiedProviderDLL(ctx context.Context, spec libsProviderSpec, version string) bool {
	root, err := x.cacheRoot()
	if err != nil {
		return false
	}
	_, _, err = x.readVerifiedProviderDLL(ctx, root, spec, version)
	return err == nil
}

// verifiedProviderDLLFolder returns the cache folder of a deployed provider d3d11.dll, named by the runtime
// manifest as "<overlay package>@<version>", and the names of the companion libraries cached in it, after
// verifying the cached files.
func (x *XXMI) verifiedProviderDLLFolder(ctx context.Context, root, source string) (string, []string, error) {
	spec, version, err := parseProviderSource(source)
	if err != nil {
		return "", nil, err
	}
	if _, _, err := x.readVerifiedProviderDLL(ctx, root, spec, version); err != nil {
		return "", nil, err
	}
	companions, err := x.readVerifiedProviderCompanions(ctx, root, spec, version)
	if err != nil {
		return "", nil, err
	}
	return filepath.Join(root, "packages", spec.overlayPackage, version), slices.Collect(maps.Keys(companions)), nil
}

// deployedProviderVersion returns the provider d3d11.dll version the last deployment wrote, or "".
func deployedProviderVersion(folder string, spec libsProviderSpec) string {
	if folder == "" || spec.overlayPackage == "" {
		return ""
	}
	manifest, ok := readXXMIRuntimeManifest(folder)
	if !ok {
		return ""
	}
	version, _ := strings.CutPrefix(manifest.Provider, spec.overlayPackage+"@")
	if version == manifest.Provider {
		return ""
	}
	return version
}

// providerDLLBaseVersion returns the provider release an importer already has: the deployed one, or for an
// importer that has not deployed this provider yet the newest cached one. A skipped or not yet downloaded
// update is then held back for a first deployment as well.
func (x *XXMI) providerDLLBaseVersion(folder string, spec libsProviderSpec) string {
	if deployed := deployedProviderVersion(folder, spec); deployed != "" {
		return deployed
	}
	return x.newestCachedPackageVersion(spec.overlayPackage)
}

// verifyProviderProvenance checks that the provider's release workflow built the d3d11.dll with the SHA-256 hash
// dll for the release tagged tag, from spec.attestedSince on, and attested files, by name and hash, with it, from
// spec.filesAttestedSince on. A file without a hash, which the release does not ship, needs no attestation.
func (x *XXMI) verifyProviderProvenance(
	ctx context.Context, spec libsProviderSpec, version, tag, dll string, files map[string]string,
) error {
	if !providerReleaseAttested(spec, version, spec.attestedSince) {
		return nil
	}
	digest, err := hex.DecodeString(dll)
	if err != nil {
		return fmt.Errorf("invalid %s hash: %w", customDLLName, err)
	}
	claim := provenanceClaim{
		build: provenance.Build{
			Repository: "https://github.com/" + spec.repo.String(),
			Workflow:   spec.releaseWorkflow,
			Refs:       []string{"refs/tags/" + tag},
		},
		asset:  customDLLName,
		digest: digest,
	}
	if providerReleaseAttested(spec, version, spec.filesAttestedSince) {
		claim.subjects = make(map[string][]byte, len(files))
		for name, hash := range files {
			if hash == "" {
				continue
			}
			if claim.subjects[name], err = hex.DecodeString(hash); err != nil {
				return fmt.Errorf("invalid %s hash: %w", name, err)
			}
		}
	}

	bundles, err := x.github.Attestations(ctx, spec.repo, digest)
	if err != nil {
		return fmt.Errorf("read attestations: %w", err)
	}
	return x.verifyProvenance(ctx, claim, bundles)
}

// providerReleaseAttested reports whether a provider release must carry the attestation releases carry from since
// on. Only a release known to predate since is exempt; one whose version cannot be ordered against it is not.
func providerReleaseAttested(spec libsProviderSpec, version, since string) bool {
	if since == "" {
		return false
	}
	return !providerVersionAtLeast(spec, since, version) || providerVersionAtLeast(spec, version, since)
}
