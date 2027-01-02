package xxmi

import (
	"cmp"
	"context"
	"crypto/sha256"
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

	"nahida.live/desktop/internal/compatibility"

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
	providerDLLMetadata   = "source.json"

	// providerAttestationName is the Sigstore bundle cached with a provider release: the build provenance that
	// attests its d3d11.dll and the files beside it.
	providerAttestationName = "attestation.json"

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
	// unmarkedSince is the first base version without the version mark, including its prereleases. These are versioned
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
	// attestedSince is the first provider release whose DLL and companion files have build provenance.
	// Earlier releases are not deployed.
	attestedSince         string
	tagReleaseWorkflow    string
	branchReleaseWorkflow string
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
	case providerAttestationName:
		return maxAttestationBytes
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
		attestedSince:           "1.3.4-nhd.37",
		tagReleaseWorkflow:      ".github/workflows/zip-release.yml",
		branchReleaseWorkflow:   ".github/workflows/release.yml",
		legacyCompanions:        []string{"dxcompiler.dll", "dxil.dll"},
	},
}

// providerDLLSource records where a cached provider d3d11.dll came from and what the cache entry holds beside it.
type providerDLLSource struct {
	Asset       string `json:"asset,omitempty"`
	Declaration string `json:"declaration,omitempty"`
	Version     string `json:"version"`
	Tag         string `json:"tag"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
	FetchedAt   string `json:"fetchedAt"`
	// Searched names the files beside the DLL the release was searched for. A build that did not know of a
	// file leaves its name out, so the release may ship one that was never downloaded.
	Searched []string `json:"searched,omitempty"`
	// Files names the files beside the DLL the entry holds, so one that goes missing is fetched again. Entries
	// written before the field have none.
	Files []string `json:"files,omitempty"`
}

// providerRelease is the package cache entry of a provider release, read in full.
type providerRelease struct {
	provides []string
	spec     libsProviderSpec
	version  string
	folder   string
	source   providerDLLSource
	dll      []byte
	// files are the files cached beside the DLL, by name: its d3dx.ini, dependency manifest, companion libraries
	// and, for a self-contained release, providerRuntimeFiles.
	files map[string][]byte
	// companions names the libraries the release ships for the DLL to load. listed is whether its dependency
	// manifest names them, which makes each one required.
	companions []string
	listed     bool
}

// id is the entry's runtime manifest name, "<overlay package>@<version>".
func (r *providerRelease) id() string {
	return r.spec.overlayPackage + "@" + r.version
}

func (r *providerRelease) selfContained() bool {
	return r.spec.selfContained(r.version)
}

// companionFiles returns the cached companion libraries by file name.
func (r *providerRelease) companionFiles() map[string][]byte {
	companions := map[string][]byte{}
	for _, name := range r.companions {
		if data, ok := r.files[name]; ok {
			companions[name] = data
		}
	}
	return companions
}

// fresh reports whether the entry holds what the release ships of a file beside the DLL: the release was searched
// for it, and the entry has it unless the release ships none. A required file must be there.
func (r *providerRelease) fresh(name string, required bool) bool {
	if !slices.Contains(r.source.Searched, name) {
		return false
	}
	if _, ok := r.files[name]; ok {
		return true
	}
	return !required && !slices.Contains(r.source.Files, name)
}

// stale names the files beside the DLL that have to be fetched again.
func (r *providerRelease) stale() []string {
	stale := slices.DeleteFunc([]string{providerININame, providerDependenciesName}, func(name string) bool {
		return r.fresh(name, false)
	})
	for _, name := range r.companions {
		if !r.fresh(name, r.listed) {
			stale = append(stale, name)
		}
	}
	for _, name := range r.spec.runtimeFiles(r.version) {
		if !r.fresh(name, true) {
			stale = append(stale, name)
		}
	}
	return stale
}

// claim returns what the build provenance of the release must attest: its DLL and every file cached beside it.
func (r *providerRelease) claim() (provenanceClaim, error) {
	hashes := make(map[string]string, len(r.files))
	for name, data := range r.files {
		hashes[name] = hashBytes(data)
	}
	return r.source.claim(r.spec, hashBytes(r.dll), hashes)
}

func (s providerDLLSource) claim(
	spec libsProviderSpec,
	digest string,
	files map[string]string,
) (provenanceClaim, error) {
	if s.Declaration != "" {
		files = maps.Clone(files)
		files[compatibility.File] = s.Declaration
	}
	claim, err := providerClaim(spec, s.Tag, digest, files)
	if s.Asset != "" {
		if s.Asset != "d3d11-nhd.dll" && s.Asset != customDLLName {
			return provenanceClaim{}, errors.New("invalid DLL release asset")
		}
		claim.asset = s.Asset
	}
	return claim, err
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
	if !spec.selfContained(version) {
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

	// A pin still names the same release after prerelease updates are disabled.
	ctx = infra.WithGitHubOperation(ctx, "xxmi-list-releases")
	releases, err := x.github.CachedReleases(infra.WithGitHubStaleFallback(ctx), spec.repo, false)
	if err != nil {
		return false, fmt.Errorf("resolve %s %s: %w", spec.overlayPackage, version, err)
	}
	return slices.ContainsFunc(releases, func(release github.Release) bool {
		return normalizeVersion(release.TagName) == version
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

// ErrLibsNotCached marks a libraries selection that was saved while the releases it deploys could not be
// downloaded. A launch downloads them again.
var ErrLibsNotCached = errors.New("XXMI_LIBS_NOT_CACHED")

// reportUncachedSelection logs a saved selection whose releases could not be resolved or downloaded, at stage, and
// marks it with ErrLibsNotCached.
func (x *XXMI) reportUncachedSelection(err error, operation, stage string) error {
	if err == nil || infra.IsCancellationError(err) {
		return err
	}
	err = infra.ReportError(x.log, err, "XXMI.reportUncachedSelection", infra.Diagnostic{
		Severity: infra.DiagnosticWarn, Operation: operation, Stage: stage,
	})
	return fmt.Errorf("%w: %w", ErrLibsNotCached, err)
}

// recordLibsDownload keeps the outcome of a download of a libraries release, "<package>@<version>", for
// SelectedLibsDownloadFailure. A cancelled download changes nothing.
func (x *XXMI) recordLibsDownload(release string, err error) {
	if infra.IsCancellationError(err) {
		return
	}
	x.libsDownloadMu.Lock()
	defer x.libsDownloadMu.Unlock()
	if err == nil {
		delete(x.libsDownloadFailures, release)
		return
	}
	if x.libsDownloadFailures == nil {
		x.libsDownloadFailures = map[string]error{}
	}
	x.libsDownloadFailures[release] = err
}

// libsRelease is a release a deployment takes its libraries from: one of a provider with its own DLL, or of the
// signed libraries for the zero spec.
type libsRelease struct {
	spec    libsProviderSpec
	version string
}

func (r libsRelease) id() string {
	return r.spec.packageID() + "@" + r.version
}

func (spec libsProviderSpec) packageID() string {
	return cmp.Or(spec.overlayPackage, "xxmi-libs")
}

// selectedLibsReleases returns the libraries releases the next launches that follow the importer's libraries
// selection take, without repeats. For an empty importer they are those of the shared selection itself, which has
// no deployed release to keep while a newer one is not cached, and those of every enabled importer that follows the
// shared provider or version. A launch whose releases cannot be resolved does not hold back the others; its error
// is returned with the releases of the rest.
func (x *XXMI) selectedLibsReleases(ctx context.Context, importer string) ([]libsRelease, error) {
	var cfgs []ImporterConfig
	if importer != "" {
		cfg, err := x.GetImporterConfig(ctx, importer)
		if err != nil {
			return nil, err
		}
		cfgs = []ImporterConfig{cfg}
	} else {
		client, err := x.settingsClient()
		if err != nil {
			return nil, err
		}
		rows, err := client.XXMIImporters.List(ctx)
		if err != nil {
			return nil, err
		}
		cfgs = []ImporterConfig{{Mode: RuntimeXXMI, XXMIVersion: VersionPin{Follow: followShared}}}
		for _, row := range rows {
			cfg, err := x.GetImporterConfig(ctx, row.Key)
			if err != nil {
				return nil, err
			}
			if cfg.Enabled &&
				(cfg.Mode == RuntimeXXMI && cfg.LibsProvider == "" || cfg.XXMIVersion.Follow == followShared) {
				cfgs = append(cfgs, cfg)
			}
		}
	}

	var releases []libsRelease
	var errs []error
	for _, cfg := range cfgs {
		selected, err := x.libsReleases(ctx, cfg)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, release := range selected {
			if !slices.ContainsFunc(releases, func(other libsRelease) bool { return other.id() == release.id() }) {
				releases = append(releases, release)
			}
		}
	}
	return releases, errors.Join(errs...)
}

// libsReleases returns the libraries releases a launch of cfg takes: those its deployment writes, resolved as
// deployRuntime resolves them, or for the legacy runtime the signed release whose injector loads extra DLLs.
func (x *XXMI) libsReleases(ctx context.Context, cfg ImporterConfig) ([]libsRelease, error) {
	if cfg.Mode != RuntimeXXMI {
		if !legacyUsesXXMIInjector(cfg) {
			return nil, nil
		}
		version, err := x.legacyInjectorVersion(ctx, cfg)
		if err != nil {
			return nil, err
		}
		return []libsRelease{{version: version}}, nil
	}
	spec, err := x.libsProvider(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if spec.overlayPackage == "" {
		signed, err := x.resolveLibsVersion(ctx, cfg)
		if err != nil {
			return nil, err
		}
		return []libsRelease{{version: signed}}, nil
	}

	pin, _, err := x.libsPin(ctx, cfg)
	if err != nil {
		return nil, err
	}
	version, err := x.resolveProviderDLLVersion(ctx, spec, pin, cfg.ImporterFolder)
	if err != nil {
		return nil, err
	}
	releases := []libsRelease{{spec: spec, version: version}}
	if spec.selfContained(version) {
		return releases, nil
	}
	signed, err := x.signedLibsOf(ctx, spec, version, cfg.ImporterFolder)
	if err != nil {
		return nil, err
	}
	return append(releases, libsRelease{version: signed}), nil
}

// LibsDownloadFailure is a libraries release a selection deploys whose last download failed.
type LibsDownloadFailure struct {
	// Release is "<package>@<version>".
	Release string
	Err     error
}

// SelectedLibsDownloadFailure returns the first release selectedLibsReleases returns for the importer whose last
// download failed, or else the error of a launch whose releases cannot be resolved, or nil when there is neither.
func (x *XXMI) SelectedLibsDownloadFailure(ctx context.Context, importer string) (*LibsDownloadFailure, error) {
	releases, resolveErr := x.selectedLibsReleases(ctx, importer)
	x.libsDownloadMu.Lock()
	defer x.libsDownloadMu.Unlock()
	for _, release := range releases {
		if err := x.libsDownloadFailures[release.id()]; err != nil {
			return &LibsDownloadFailure{Release: release.id(), Err: err}, nil
		}
	}
	return nil, resolveErr
}

// DownloadSelectedLibs caches the releases selectedLibsReleases returns for the importer and tells the importers
// whose DLL it can change: the importer, or for the shared selection the importers that follow the shared provider
// or version. A release that cannot be resolved or downloaded returns ErrLibsNotCached.
func (x *XXMI) DownloadSelectedLibs(ctx context.Context, importer string) (returnErr error) {
	defer func() {
		returnErr = infra.ReportError(x.log, returnErr, "XXMI.DownloadSelectedLibs", infra.Diagnostic{
			Operation: "download-selected-libs", Fields: map[string]any{"importer": importer},
		})
	}()
	// A release that is not cached resolves to the one deployed before, so a download can change the DLL.
	followers := []string{importer}
	if importer == "" {
		var err error
		if followers, err = x.sharedSelectionFollowers(ctx); err != nil {
			return err
		}
	}

	downloadErr := x.reportUncachedSelection(
		x.downloadSelectedLibs(ctx, importer),
		"download-selected-libs",
		"download",
	)
	x.notifyDLLChanged(ctx, followers...)
	return downloadErr
}

// cacheSharedSelection caches the releases the saved shared selection deploys, then tells the importers that follow
// it, as a release that is not cached yet resolves to the one deployed before. A release that cannot be resolved or
// downloaded returns ErrLibsNotCached.
func (x *XXMI) cacheSharedSelection(ctx context.Context, operation string) error {
	followers, err := x.sharedSelectionFollowers(ctx)
	if err != nil {
		return err
	}
	cacheErr := x.downloadSelectedLibs(ctx, "")
	x.notifyDLLChanged(ctx, followers...)
	return x.reportUncachedSelection(cacheErr, operation, "download")
}

// sharedSelectionFollowers lists the importers whose d3d11.dll follows part of the shared libraries selection: the
// shared provider and custom DLL, or the shared version.
func (x *XXMI) sharedSelectionFollowers(ctx context.Context) ([]string, error) {
	client, err := x.settingsClient()
	if err != nil {
		return nil, err
	}
	providerFollowers, err := x.sharedDLLFollowers(ctx, client)
	if err != nil {
		return nil, err
	}
	versionFollowers, err := x.sharedVersionFollowers(ctx, client)
	if err != nil {
		return nil, err
	}
	return slices.Compact(slices.Sorted(slices.Values(slices.Concat(providerFollowers, versionFollowers)))), nil
}

// downloadSelectedLibs caches the releases selectedLibsReleases returns for the importer.
func (x *XXMI) downloadSelectedLibs(ctx context.Context, importer string) error {
	releases, err := x.selectedLibsReleases(ctx, importer)
	return errors.Join(err, x.downloadLibsReleases(ctx, releases))
}

func (x *XXMI) downloadLibsReleases(ctx context.Context, releases []libsRelease) error {
	errs := make([]error, 0, len(releases))
	for _, release := range releases {
		var err error
		if release.spec.overlayPackage != "" {
			_, err = x.ensureProviderDLL(ctx, release.spec, release.version)
		} else {
			err = x.EnsureLibsVersion(ctx, release.version)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("download %s: %w", release.id(), err))
			if infra.IsCancellationError(err) || IsFileBlock(err) {
				break
			}
		}
	}
	return errors.Join(errs...)
}

// SetSharedLibsProvider selects the XXMI libraries provider for importers that do not choose their own, in
// place of a shared custom DLL, then caches the libraries releases the selection deploys. A download that fails
// leaves the provider selected and returns ErrLibsNotCached.
func (x *XXMI) SetSharedLibsProvider(ctx context.Context, provider string) error {
	spec, ok := lookupLibsProvider(strings.TrimSpace(provider))
	if !ok {
		return fmt.Errorf("unknown XXMI libraries provider %q", provider)
	}
	if err := x.setSharedLibsProvider(ctx, spec); err != nil {
		return err
	}
	return x.cacheSharedSelection(ctx, "set-shared-libs-provider")
}

// checkLibsPin returns an error when spec has no release for the libraries version pin. A verified cached release
// counts as one, as deploying it needs no download.
func (x *XXMI) checkLibsPin(ctx context.Context, spec libsProviderSpec, pin string) error {
	repo, pkg, version := libsRepo, "xxmi-libs", signedLibsVersion(pin)
	if spec.overlayPackage != "" {
		resolved, err := x.resolveProviderDLLVersion(ctx, spec, pin, "")
		if err != nil {
			return err
		}
		repo, pkg, version = spec.repo, spec.overlayPackage, resolved
		if x.verifiedProviderDLL(ctx, spec, version) {
			return nil
		}
	} else if x.verifiedCachedLibsVersion(version) {
		return nil
	}

	ctx = infra.WithGitHubOperation(ctx, "xxmi-list-releases")
	releases, err := x.github.AllReleases(infra.WithGitHubStaleFallback(ctx), repo)
	if err != nil {
		return fmt.Errorf("resolve %s for XXMI libraries %s: %w", pkg, pin, err)
	}
	if !slices.ContainsFunc(releases, func(release github.Release) bool {
		return normalizeVersion(release.TagName) == version
	}) {
		return fmt.Errorf("%s has no release for XXMI libraries %s", pkg, pin)
	}
	return nil
}

// setSharedLibsProvider saves the shared provider and moves the pins that name releases of the previous one.
func (x *XXMI) setSharedLibsProvider(
	ctx context.Context,
	spec libsProviderSpec,
) (returnErr error) {
	client, err := x.settingsClient()
	if err != nil {
		return err
	}

	x.updateMu.Lock()
	defer x.updateMu.Unlock()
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
	if pinned != "" {
		if version, err = x.providerPin(ctx, from, spec, pinned); err != nil {
			return err
		}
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
	for _, row := range rows {
		cfg, err := x.GetImporterConfig(ctx, row.Key)
		if err != nil {
			return err
		}
		if cfg.Mode != RuntimeXXMI || cfg.LibsProvider != "" {
			continue
		}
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
	if err := client.Settings.Upsert(ctx, sharedLibsProviderKey, &spec.id); err != nil {
		return err
	}
	return nil
}

// EnsureLibsProvider caches the libraries a provider adds to the signed package, so the next launch deploys
// them without downloading. An empty pin caches the release an importer following the latest one deploys.
func (x *XXMI) EnsureLibsProvider(ctx context.Context, provider, pin string) (returnErr error) {
	stage, version := "resolve-provider", ""
	defer func() {
		returnErr = infra.AnnotateError(returnErr, infra.Diagnostic{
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
	_, err = x.ensureProviderDLL(ctx, spec, version)
	return err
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

// libsProvider returns the configured provider. An XXMI importer without its own choice follows the shared provider.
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
			if spec.overlayPackage == "" || strings.Contains(pin, spec.versionMark) || spec.selfContained(pin) {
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

// providerRuntimeRelease returns the verified release that supplies the provider's runtime files.
func (x *XXMI) providerRuntimeRelease(ctx context.Context, cfg ImporterConfig) (*providerRelease, error) {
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
	release, err := x.ensureProviderDLL(ctx, spec, version)
	if err != nil {
		return nil, err
	}
	id := releaseIdentity{compatibility.DLL, spec.id, version}
	if id.required() {
		m, err := x.declaration(ctx, id, true)
		if err != nil {
			return nil, err
		}
		release.provides = m.Provides
	}
	return release, nil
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
	if id := (releaseIdentity{compatibility.DLL, spec.id, version}); id.required() {
		m, err := x.declaration(ctx, id, true)
		if err != nil {
			return DLLFeatures{}, err
		}
		return customDLLFeatures(strings.Join(m.Provides, ",")), nil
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
// base version. Prereleases share runtime and feature requirements with the corresponding stable release.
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
		version, revision, marked := strings.Cut(normalizeVersion(value), spec.versionMark)
		if !marked {
			if spec.unmarkedSince == "" || !semver.IsValid("v"+version) {
				return release{}, false
			}
			if i := strings.IndexAny(version, "-+"); i >= 0 {
				version = version[:i]
			}
			base, ok := dottedVersion(version)
			return release{unmarked: true, base: base}, ok && len(base) == 3 &&
				semver.Compare("v"+version, "v"+spec.unmarkedSince) >= 0
		}

		base, baseOK := dottedVersion(version)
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
	if from.id == to.id && to.overlayPackage != "" {
		return x.providerRelease(ctx, to, pinned)
	}
	signed, err := x.signedPin(ctx, from, pinned)
	switch {
	case err != nil:
		return "", err
	case to.overlayPackage == "":
		return signed, nil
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
	unmarked, err := x.unmarkedProviderRelease(ctx, spec, pin)
	if err != nil {
		return "", err
	}
	if unmarked {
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

// Downloading a dependency only stages it. A failed multi-package update must
// not activate that DLL on the next launch.
func (x *XXMI) selectedProviderVersion(spec libsProviderSpec, state *db.XXMIPackageRow, deployed string) string {
	base := x.providerDLLBaseVersion(deployed, spec)
	if x.desktopUpdates == nil || spec.id != compatibility.Fork {
		return base
	}
	if base != deployed && compatibility.Required(compatibility.DLL, spec.id, base) {
		base = ""
	}
	if state == nil || state.SelectedVersion == nil {
		return base
	}
	selected := normalizeVersion(*state.SelectedVersion)
	if selected == "" || !providerReleaseAttested(spec, selected) {
		return base
	}
	if deployed == "" || !providerReleaseAttested(spec, deployed) {
		return selected
	}
	_, skipped, downgrade := packageVersions(state)
	return selectLibsVersion(selected, skipped, downgrade, deployed, func(string) bool { return true })
}

func (x *XXMI) providerUpdateCached(ctx context.Context, spec libsProviderSpec, version string) bool {
	return (x.desktopUpdates == nil || !compatibility.Required(compatibility.DLL, spec.id, version)) &&
		x.verifiedProviderDLL(ctx, spec, version)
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

	include, err := includePrereleases(ctx, client)
	if err != nil {
		return "", err
	}
	pkg, err := packageUpdateState(ctx, client, spec.overlayPackage, include)
	if err != nil {
		return "", err
	}
	deployed := x.selectedProviderVersion(spec, pkg, deployedProviderVersion(importerFolder, spec))
	cacheVerified := func(version string) bool { return x.providerUpdateCached(ctx, spec, version) }
	latest, skipped, downgrade := packageVersions(pkg)
	if latest == "" {
		releases, err := x.ListReleases(ctx, spec.overlayPackage)
		if err == nil && len(releases) > 0 {
			return selectLibsVersion(releases[0].Version, skipped, downgrade, deployed, cacheVerified), nil
		}
		if deployed != "" {
			return deployed, nil
		}
		if err != nil {
			return "", fmt.Errorf("resolve latest %s: %w", spec.overlayPackage, err)
		}
		return "", fmt.Errorf("%s has no releases", spec.overlayPackage)
	}
	return selectLibsVersion(latest, skipped, downgrade, deployed, cacheVerified), nil
}

func (x *XXMI) ensureProviderDLL(ctx context.Context, spec libsProviderSpec, version string) (*providerRelease, error) {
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
	_, err = x.ensureProviderDLLLocked(ctx, spec, version, true)
	return spec.overlayPackage + "@" + version, err
}

// ensureProviderDLLLocked returns the verified cache entry of a provider release, downloading the release unless a
// verified entry is already there. redownload fetches the release again even then, with its metadata read from
// GitHub instead of the cached listing. The caller must hold packageMu.
func (x *XXMI) ensureProviderDLLLocked(
	ctx context.Context,
	spec libsProviderSpec,
	version string,
	redownload bool,
) (_ *providerRelease, returnErr error) {
	ctx = infra.WithGitHubOperation(ctx, "xxmi-install-provider-dll")
	if redownload {
		ctx = infra.WithGitHubRefresh(ctx, true)
	}
	version = normalizeVersion(strings.TrimSpace(version))
	defer func() {
		// A download again that fails leaves the cached entry as it was, which deploys as before.
		if returnErr == nil || !redownload {
			x.recordLibsDownload(spec.overlayPackage+"@"+version, returnErr)
		}
	}()
	if version == "" || version == "." || version == ".." || strings.ContainsAny(version, `\/:*?"<>|`) {
		return nil, fmt.Errorf("invalid %s version", spec.overlayPackage)
	}
	if !providerReleaseAttested(spec, version) {
		return nil, fmt.Errorf("XXMI_PROVIDER_UNATTESTED: %s %s has no build provenance for its files",
			spec.overlayPackage, version)
	}
	root, err := x.cacheRoot()
	if err != nil {
		return nil, err
	}
	parent := filepath.Join(root, "packages", spec.overlayPackage)
	destination := filepath.Join(parent, version)
	replace := false
	if info, err := os.Lstat(destination); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%s cache is not a regular directory", spec.overlayPackage)
		}
		replace = true
		release, err := x.verifiedProviderRelease(ctx, root, spec, version, trustStored)
		if errors.Is(err, errProviderAttestationMissing) {
			release, err = x.attestCachedProviderRelease(ctx, root, spec, version)
		}
		if infra.IsCancellationError(err) || IsFileBlock(err) {
			return nil, err
		}
		// A download needs the same network and attestations. Local file errors can be replaced.
		pathErr, hasPath := errors.AsType[*os.PathError](err)
		cacheFileError := hasPath && platform.SamePathFold(filepath.Dir(pathErr.Path), destination)
		if errors.Is(err, github.ErrRateLimited) || !cacheFileError && infra.IsUnreachable(err) {
			return nil, fmt.Errorf("attest cached %s %s: %w", spec.overlayPackage, version, err)
		}
		if err != nil {
			_ = infra.ReportError(x.log, err, "XXMI.ensureProviderDLL", infra.Diagnostic{
				Severity: infra.DiagnosticWarn, Operation: "ensure-libs-provider", Stage: "verify-cache",
				Fields: map[string]any{"package": spec.overlayPackage, "version": version, "folder": destination},
			})
		}
		if err == nil && !redownload {
			stale := release.stale()
			if len(stale) == 0 {
				return release, nil
			}

			written, err := x.refreshProviderFiles(ctx, release, stale)
			if err == nil {
				release, err := x.verifiedProviderRelease(ctx, root, spec, version, trustStored)
				if err != nil {
					return nil, providerVerificationError(err, destination, written)
				}
				return release, nil
			}
			if infra.IsCancellationError(err) || IsFileBlock(err) {
				return nil, err
			}

			// The DLL may not work without its companion libraries, and an entry that was never searched for
			// them reads as a release that ships none. An entry never searched for its dependency manifest is
			// complete as releases before the manifest were, unless the release turns out to break it.
			deferrable := func(name string) bool {
				return name == providerININame ||
					name == providerDependenciesName &&
						!slices.Contains(release.source.Searched, providerDependenciesName)
			}
			if errors.Is(err, errProviderReleaseUnusable) ||
				slices.ContainsFunc(stale, func(name string) bool { return !deferrable(name) }) {
				return nil, fmt.Errorf("refresh %s %s: %w", spec.overlayPackage, version, err)
			}

			// The verified DLL still launches, so a refresh that could not run only leaves the options of
			// its d3dx.ini, or the libraries a manifest adds, out until a later launch reaches them.
			_ = infra.ReportError(x.log, err, "XXMI.ensureProviderDLL", infra.Diagnostic{
				Severity: infra.DiagnosticWarn, Operation: "ensure-libs-provider", Stage: "refresh",
				Fields: map[string]any{"package": spec.overlayPackage, "version": version},
			})
			return release, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return x.downloadProviderRelease(ctx, spec, version, root, parent, replace)
}

// downloadProviderRelease downloads and verifies the files of a provider release and moves them into the
// package cache. replace drops the entry already there, which is only a copy of the same release. The caller
// must hold packageMu.
func (x *XXMI) downloadProviderRelease(
	ctx context.Context,
	spec libsProviderSpec,
	version, root, parent string,
	replace bool,
) (*providerRelease, error) {
	destination := filepath.Join(parent, version)
	release, err := x.findProviderRelease(ctx, spec, version)
	if err != nil {
		return nil, err
	}
	isDLL := func(asset github.Asset) bool {
		return (asset.Name == customDLLName || asset.Name == "d3d11-nhd.dll") && asset.BrowserDownloadURL != ""
	}
	assetIndex := slices.IndexFunc(release.Assets, isDLL)

	// GitHub lists a release before its assets finish uploading, and a listing fetched in that window stays
	// cached for an hour.
	if assetIndex < 0 {
		release, err = x.findProviderRelease(infra.WithGitHubRefresh(ctx, true), spec, version)
		if err != nil {
			return nil, err
		}
		assetIndex = slices.IndexFunc(release.Assets, isDLL)
	}
	if assetIndex < 0 {
		return nil, fmt.Errorf("%s release %s has no %s", spec.overlayPackage, version, customDLLName)
	}
	asset := release.Assets[assetIndex]
	metadataSource := providerDLLSource{Tag: release.TagName, Asset: asset.Name, Version: version}
	id := releaseIdentity{compatibility.DLL, spec.id, version}
	if id.required() || asset.Name != customDLLName {
		declaration, err := x.releaseDeclaration(ctx, id, *release)
		if err != nil {
			return nil, err
		}
		metadataSource.Declaration = hashBytes(declaration.Data)
	}
	if err := checkProviderDLLAsset(asset); err != nil {
		return nil, fmt.Errorf("download %s %s %s: %w", spec.overlayPackage, version, customDLLName, err)
	}

	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, err
	}
	staging, err := os.MkdirTemp(parent, version+".tmp-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(staging) }()

	manifestHash, manifest, err := x.downloadProviderDependencies(ctx, spec, version, *release, staging)
	if err != nil {
		return nil, err
	}
	names, listed, err := spec.dependencies(manifest)
	if err != nil {
		return nil, fmt.Errorf(
			"%w: %s %s %s: %w", errProviderReleaseUnusable, spec.overlayPackage, version, providerDependenciesName, err,
		)
	}
	companions, searched, err := spec.companionAssets(*release, version, names, listed, nil)
	if err != nil {
		return nil, err
	}
	iniHash, err := x.downloadProviderINI(ctx, spec, version, *release, staging)
	if err != nil {
		return nil, err
	}
	dlls, err := x.downloadProviderDLLs(ctx, spec, version, append([]github.Asset{asset}, companions...))
	if err != nil {
		return nil, err
	}

	data := dlls[asset.Name]
	delete(dlls, asset.Name)
	files := map[string]string{providerININame: iniHash, providerDependenciesName: manifestHash}
	for name, dll := range dlls {
		files[name] = hashBytes(dll)
	}
	dllHash := hashBytes(data)
	claim, err := metadataSource.claim(spec, dllHash, files)
	if err != nil {
		return nil, err
	}
	bundle, err := x.fetchProviderProvenance(ctx, spec, claim)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", spec.overlayPackage, version, err)
	}
	if err := writeVerifiedDLL(ctx, staging, customDLLName, data); err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(dlls)) {
		if err := writeVerifiedDLL(ctx, staging, name, dlls[name]); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(filepath.Join(staging, providerAttestationName), bundle, 0o600); err != nil {
		return nil, err
	}
	metadata, err := json.MarshalIndent(providerDLLSource{
		Version:     version,
		Tag:         release.TagName,
		SHA256:      dllHash,
		Size:        int64(len(data)),
		Asset:       asset.Name,
		Declaration: metadataSource.Declaration,
		FetchedAt:   time.Now().UTC().Format(time.RFC3339),
		Searched:    append([]string{providerININame, providerDependenciesName}, searched...),
		Files:       providerFileNames(files),
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(staging, providerDLLMetadata), metadata, 0o600); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// The entry is moved aside instead of deleted. A folder with a file some process holds open refuses the
	// move as a whole, where deleting it would take the DLL and leave the rest. The name is not a version,
	// so a leftover is never read as a cached release.
	replaced := destination + "~replaced"
	if replace {
		if err := os.RemoveAll(replaced); err != nil {
			return nil, err
		}
		if err := os.Rename(destination, replaced); err != nil {
			return nil, err
		}
	}
	if err := os.Rename(staging, destination); err != nil {
		if replace {
			err = errors.Join(err, os.Rename(replaced, destination))
		}
		return nil, err
	}
	verified, err := x.verifiedProviderRelease(ctx, root, spec, version, trustStored)
	if err != nil {
		written := map[string]bool{customDLLName: true, providerAttestationName: true, providerDLLMetadata: true}
		for name := range dlls {
			written[name] = true
		}
		err = providerVerificationError(err, destination, written)
		rollback := os.Rename(destination, staging)
		if replace {
			rollback = errors.Join(rollback, os.Rename(replaced, destination))
		}
		if rollback != nil {
			return nil, errors.Join(ErrUpdateRollback, err, rollback)
		}
		return nil, err
	}
	if replace {
		x.reportCleanup(os.RemoveAll(replaced), "replace-provider-release")
	}
	return verified, nil
}

func providerVerificationError(err error, folder string, written map[string]bool) error {
	if written[providerAttestationName] && errors.Is(err, errProviderAttestationMissing) {
		err = &MissingWrittenFileError{Path: filepath.Join(folder, providerAttestationName), Err: err}
	}
	return fmt.Errorf(LaunchBlockerRuntime+": %w", writtenFileError(err, folder, written))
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
		return "", nil, fmt.Errorf(
			"%w: %s release %s has no asset digest for %s",
			ErrLibsVerification,
			spec.overlayPackage,
			version,
			name,
		)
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
		return "", nil, fmt.Errorf("%w: %s %s %s: %w", ErrLibsVerification, spec.overlayPackage, version, name, err)
	}
	return hashBytes(data), data, nil
}

func checkProviderDLLAsset(asset github.Asset) error {
	if asset.Size > customDLLSizeLimit {
		return fmt.Errorf("%s exceeds size limit", asset.Name)
	}
	if asset.Digest == "" {
		return fmt.Errorf("%w: release has no asset digest for %s", ErrLibsVerification, asset.Name)
	}
	return nil
}

// searched includes optional libraries absent from the release so the cache won't look for them on every launch.
func (spec libsProviderSpec) companionAssets(
	release github.Release, version string, names []string, listed bool, cached *providerRelease,
) (assets []github.Asset, searched []string, err error) {
	for _, group := range []struct {
		names    []string
		required bool
	}{{names, listed}, {spec.runtimeFiles(version), true}} {
		for _, name := range group.names {
			if cached != nil && cached.fresh(name, group.required) {
				continue
			}
			searched = append(searched, name)
			index := slices.IndexFunc(release.Assets, func(asset github.Asset) bool {
				return asset.Name == name && asset.BrowserDownloadURL != ""
			})
			if index < 0 && !group.required {
				continue
			}
			if index < 0 {
				return nil, nil, fmt.Errorf(
					"%w: %s release %s has no %s asset", errProviderReleaseUnusable, spec.overlayPackage, version, name,
				)
			}
			asset := release.Assets[index]
			if err := checkProviderDLLAsset(asset); err != nil {
				return nil, nil, fmt.Errorf("%s %s %s: %w", spec.overlayPackage, version, name, err)
			}
			assets = append(assets, asset)
		}
	}
	return assets, searched, nil
}

func (x *XXMI) downloadProviderDLLs(
	ctx context.Context, spec libsProviderSpec, version string, assets []github.Asset,
) (_ map[string][]byte, returnErr error) {
	if len(assets) == 0 {
		return nil, nil
	}
	var total int64
	for _, asset := range assets {
		if asset.Size <= 0 {
			total = 0
			break
		}
		total += asset.Size
	}

	report, finish := x.packageDownloadProgress(ctx, spec.overlayPackage, version)
	defer func() { finish(returnErr) }()
	dlls := make(map[string][]byte, len(assets))
	var completed int64
	for _, asset := range assets {
		remaining := (256 << 20) - completed
		if remaining == 0 || asset.Size > remaining {
			return nil, fmt.Errorf("%s %s exceeds the package DLL size limit", spec.overlayPackage, version)
		}
		data, err := x.github.DownloadBytes(ctx, github.FileRequest{
			Repo: spec.repo, URL: asset.BrowserDownloadURL, MaxSize: min(remaining, customDLLSizeLimit),
			Progress: func(done, length int64) {
				if length > 0 && length != asset.Size || done > asset.Size {
					total = 0
				}
				report(completed+done, total)
			},
		})
		if err != nil {
			return nil, fmt.Errorf("download %s %s %s: %w", spec.overlayPackage, version, asset.Name, err)
		}
		if err = verifyAssetDigest(asset.Digest, data); err == nil {
			err = validateCustomDLLImage(data)
		}
		if err != nil {
			return nil, fmt.Errorf("%s %s %s: %w: %w",
				spec.overlayPackage, version, asset.Name, ErrLibsVerification, err)
		}
		dlls[asset.Name] = data
		completed += int64(len(data))
		if total > 0 && int64(len(data)) != asset.Size {
			total = 0
			report(completed, total)
		}
	}
	return dlls, nil
}

// refreshProviderFiles brings the stale files of a cache entry in line with its release and leaves the DLL and the
// other files in place. A stale dependency manifest is fetched first, and the libraries it lists are then fetched
// where the entry lacks them and removed where it no longer lists them. A d3dx.ini that cannot be fetched is
// reported and does not fail the refresh. The files fetched are verified with the rest against the build provenance
// of the release, which replaces the cached bundle. The metadata is written last, so an entry that was only partly
// refreshed is refreshed again. On success it returns only the files it wrote. The caller must hold packageMu.
func (x *XXMI) refreshProviderFiles(
	ctx context.Context,
	release *providerRelease,
	stale []string,
) (map[string]bool, error) {
	spec, version := release.spec, release.version
	published, err := x.findProviderRelease(ctx, spec, version)
	if err != nil {
		return nil, err
	}
	staging, err := os.MkdirTemp(filepath.Dir(release.folder), version+".tmp-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(staging) }()

	// A file this refresh does not look for keeps its cached copy.
	files := make(map[string]string, len(release.files))
	for name, data := range release.files {
		files[name] = hashBytes(data)
	}

	// fetched tells whether the release ships each file this refresh looked for.
	fetched := map[string]bool{}
	searched := slices.Clone(release.source.Searched)
	manifest := release.files[providerDependenciesName]
	if slices.Contains(stale, providerDependenciesName) {
		var hash string
		hash, manifest, err = x.downloadProviderDependencies(ctx, spec, version, *published, staging)
		if err != nil {
			return nil, err
		}
		files[providerDependenciesName], fetched[providerDependenciesName] = hash, hash != ""
		searched = append(searched, providerDependenciesName)
	}
	names, listed, err := spec.dependencies(manifest)
	if err != nil {
		return nil, fmt.Errorf(
			"%w: %s %s %s: %w", errProviderReleaseUnusable, spec.overlayPackage, version, providerDependenciesName, err,
		)
	}

	// A library the release no longer ships goes, so it is not deployed from this entry.
	runtime := spec.runtimeFiles(version)
	for name := range files {
		if providerDependencyPattern.MatchString(name) && !slices.Contains(names, name) &&
			!slices.Contains(runtime, name) {
			delete(files, name)
			fetched[name] = false
		}
	}
	assets, missing, err := spec.companionAssets(*published, version, names, listed, release)
	if err != nil {
		return nil, err
	}
	dlls, err := x.downloadProviderDLLs(ctx, spec, version, assets)
	if err != nil {
		return nil, err
	}
	for _, name := range missing {
		data, present := dlls[name]
		fetched[name] = present
		if present {
			files[name] = hashBytes(data)
		} else {
			delete(files, name)
		}
	}
	searched = append(searched, missing...)

	// A launch works without the d3dx.ini, so one that cannot be fetched does not hold back the companion
	// libraries. The cached file stays as it is, and the entry counts as never searched for it so that the next
	// refresh looks again.
	if slices.Contains(stale, providerININame) {
		hash, iniErr := x.downloadProviderINI(ctx, spec, version, *published, staging)
		switch {
		case iniErr == nil:
			files[providerININame], fetched[providerININame] = hash, hash != ""
			searched = append(searched, providerININame)
		case infra.IsCancellationError(iniErr), IsFileBlock(iniErr):
			return nil, iniErr
		default:
			_ = infra.ReportError(x.log, iniErr, "XXMI.ensureProviderDLL", infra.Diagnostic{
				Severity: infra.DiagnosticWarn, Operation: "ensure-libs-provider", Stage: "refresh-ini",
				Fields: map[string]any{"package": spec.overlayPackage, "version": version},
			})
			searched = slices.DeleteFunc(searched, func(name string) bool { return name == providerININame })
		}
	}

	attested := slices.Contains(slices.Collect(maps.Values(fetched)), true)
	if attested {
		claim, err := release.source.claim(spec, hashBytes(release.dll), files)
		if err != nil {
			return nil, err
		}
		bundle, err := x.fetchProviderProvenance(ctx, spec, claim)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", spec.overlayPackage, version, err)
		}
		for _, name := range slices.Sorted(maps.Keys(dlls)) {
			if err := writeVerifiedDLL(ctx, staging, name, dlls[name]); err != nil {
				return nil, err
			}
		}
		if err := os.WriteFile(filepath.Join(staging, providerAttestationName), bundle, 0o600); err != nil {
			return nil, err
		}
	}
	source := release.source
	slices.Sort(searched)
	source.Searched = slices.Compact(searched)
	source.Files = providerFileNames(files)
	metadata, err := json.MarshalIndent(source, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(staging, providerDLLMetadata), metadata, 0o600); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	for name, present := range fetched {
		cached := filepath.Join(release.folder, name)
		if !present {
			if err := os.Remove(cached); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		} else if err := platform.ReplaceAtomic(filepath.Join(staging, name), cached); err != nil {
			return nil, err
		}
	}
	if attested {
		if err := platform.ReplaceAtomic(
			filepath.Join(staging, providerAttestationName), filepath.Join(release.folder, providerAttestationName),
		); err != nil {
			return nil, err
		}
	}
	if err := platform.ReplaceAtomic(
		filepath.Join(staging, providerDLLMetadata), filepath.Join(release.folder, providerDLLMetadata),
	); err != nil {
		return nil, err
	}
	maps.DeleteFunc(fetched, func(_ string, present bool) bool { return !present })
	fetched[providerDLLMetadata] = true
	if attested {
		fetched[providerAttestationName] = true
	}
	return fetched, nil
}

// providerClaim is what the build provenance of the provider release tagged tag must attest: its d3d11.dll and the
// files beside it, by SHA-256 hash. A file without a hash, which the release does not ship, is left out.
func providerClaim(spec libsProviderSpec, tag, dll string, files map[string]string) (provenanceClaim, error) {
	digest, err := hex.DecodeString(dll)
	if err != nil {
		return provenanceClaim{}, fmt.Errorf("invalid %s hash: %w", customDLLName, err)
	}
	claim := provenanceClaim{
		signers: []provenanceSigner{{
			build: provenance.Build{
				Repository: "https://github.com/" + spec.repo.String(),
				Workflow:   spec.tagReleaseWorkflow,
				Refs:       []string{"refs/tags/" + tag},
			},
		}},
		asset:    customDLLName,
		digest:   digest,
		version:  tag,
		subjects: make(map[string][]byte, len(files)),
	}
	if spec.branchReleaseWorkflow != "" {
		claim.signers = append(claim.signers, provenanceSigner{
			build: provenance.Build{
				Repository: "https://github.com/" + spec.repo.String(),
				Workflow:   spec.branchReleaseWorkflow,
				Refs:       []string{"refs/heads/master"},
			},
			versionSubject: "xxmi-release-tag",
			tagRepo:        spec.repo,
		})
	}
	for name, hash := range files {
		if hash == "" {
			continue
		}
		if claim.subjects[name], err = hex.DecodeString(hash); err != nil {
			return provenanceClaim{}, fmt.Errorf("invalid %s hash: %w", name, err)
		}
	}
	return claim, nil
}

// fetchProviderProvenance reads the attestations GitHub holds for the d3d11.dll of claim and returns the one that
// verifies as its build provenance.
func (x *XXMI) fetchProviderProvenance(
	ctx context.Context,
	spec libsProviderSpec,
	claim provenanceClaim,
) (json.RawMessage, error) {
	bundles, err := x.github.Attestations(ctx, spec.repo, claim.digest)
	if err != nil {
		return nil, fmt.Errorf("read attestations: %w", err)
	}
	return x.verifyProviderProvenance(ctx, claim, bundles, trustRefreshed)
}

func (x *XXMI) verifyProviderProvenance(
	ctx context.Context, claim provenanceClaim, bundles []json.RawMessage, source trustSource,
) (json.RawMessage, error) {
	bundle, err := x.verifyProvenance(ctx, claim, bundles, source)
	if errors.Is(err, provenance.ErrUnverified) {
		return nil, fmt.Errorf("%w: %w", ErrLibsVerification, err)
	}
	return bundle, err
}

// providerFileNames returns the sorted names of the files that have a hash.
func providerFileNames(files map[string]string) []string {
	names := make([]string, 0, len(files))
	for name, hash := range files {
		if hash != "" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// errProviderAttestationMissing marks a provider cache entry written before entries kept their build provenance.
var errProviderAttestationMissing = errors.New("provider cache entry has no attestation")

// verifiedProviderRelease reads the package cache entry of a provider release and verifies its files against the
// build provenance cached with them, taking the Sigstore trusted root from source.
func (x *XXMI) verifiedProviderRelease(
	ctx context.Context,
	root string,
	spec libsProviderSpec,
	version string,
	source trustSource,
) (*providerRelease, error) {
	release, err := x.readProviderCache(root, spec, version)
	if err != nil {
		return nil, err
	}
	bundle, err := readProviderFile(release.folder, providerAttestationName)
	if err != nil {
		return nil, err
	}
	if bundle == nil {
		return nil, fmt.Errorf("%w: %s", errProviderAttestationMissing, release.id())
	}
	claim, err := release.claim()
	if err != nil {
		return nil, err
	}
	if _, err := x.verifyProviderProvenance(ctx, claim, []json.RawMessage{bundle}, source); err != nil {
		return nil, fmt.Errorf("%s: %w", release.id(), err)
	}
	return release, nil
}

// attestCachedProviderRelease fetches the build provenance of a cache entry written before entries kept it,
// verifies the cached files against it and stores it with them. The caller must hold packageMu.
func (x *XXMI) attestCachedProviderRelease(
	ctx context.Context,
	root string,
	spec libsProviderSpec,
	version string,
) (*providerRelease, error) {
	release, err := x.readProviderCache(root, spec, version)
	if err != nil {
		return nil, err
	}
	claim, err := release.claim()
	if err != nil {
		return nil, err
	}
	bundle, err := x.fetchProviderProvenance(ctx, spec, claim)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", release.id(), err)
	}
	release.source.Files = slices.Sorted(maps.Keys(release.files))
	metadata, err := json.MarshalIndent(release.source, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := platform.WriteFileAtomic(
		filepath.Join(release.folder, providerAttestationName),
		bundle,
		0o600,
	); err != nil {
		return nil, err
	}
	if err := platform.WriteFileAtomic(
		filepath.Join(release.folder, providerDLLMetadata),
		metadata,
		0o600,
	); err != nil {
		return nil, err
	}
	return release, nil
}

// readProviderRelease reads the package cache entry of a provider release. It checks only that the entry is one of
// version; verifiedProviderRelease ties its files to the release's build provenance.
func readProviderRelease(root string, spec libsProviderSpec, version string) (*providerRelease, error) {
	folder := filepath.Join(root, "packages", spec.overlayPackage, version)
	metadata, err := os.ReadFile(filepath.Join(folder, providerDLLMetadata))
	if err != nil {
		return nil, err
	}
	// Builds before Searched recorded a search as one flag per kind of file. The companion flag stands for the
	// two libraries those builds knew of, not for the ones added since.
	var stored struct {
		providerDLLSource
		INIChecked        bool `json:"iniChecked"`
		CompanionsChecked bool `json:"companionsChecked"`
	}
	if err := json.Unmarshal(metadata, &stored); err != nil {
		return nil, fmt.Errorf("decode %s metadata: %w", spec.overlayPackage, err)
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
	if compatibility.Required(compatibility.DLL, spec.id, version) && len(source.Declaration) != sha256.Size*2 {
		return nil, fmt.Errorf("%s %s: missing declaration digest", spec.id, version)
	}
	if source.Version != version || normalizeVersion(source.Tag) != version {
		return nil, fmt.Errorf("%s metadata mismatch", spec.overlayPackage)
	}

	release := &providerRelease{
		spec:    spec,
		version: version,
		folder:  folder,
		source:  source,
		files:   map[string][]byte{},
	}
	if release.dll, err = readProviderFile(folder, customDLLName); err != nil {
		return nil, err
	}
	if release.dll == nil {
		return nil, &os.PathError{Op: "read", Path: filepath.Join(folder, customDLLName), Err: os.ErrNotExist}
	}
	read := func(names ...string) error {
		for _, name := range names {
			data, err := readProviderFile(folder, name)
			if err != nil {
				return err
			}
			if data != nil {
				release.files[name] = data
			}
		}
		return nil
	}
	if err := read(providerININame, providerDependenciesName); err != nil {
		return nil, err
	}
	// An entry without a dependency manifest holds the libraries releases shipped before the manifest.
	release.companions, release.listed, err = spec.dependencies(release.files[providerDependenciesName])
	if err != nil {
		return nil, fmt.Errorf("%s %s %s: %w", spec.overlayPackage, version, providerDependenciesName, err)
	}
	if err := read(slices.Concat(release.companions, spec.runtimeFiles(version))...); err != nil {
		return nil, err
	}
	return release, nil
}

// readProviderFile returns a file of a provider cache entry, or nil when the entry has none.
func readProviderFile(folder, name string) ([]byte, error) {
	path := filepath.Join(folder, name)
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > providerFileSizeLimit(name) {
		return nil, fmt.Errorf("%s is not a regular file or exceeds size limit", path)
	}
	return os.ReadFile(path)
}

// runtimeLibsFolder returns the signed libraries cache that a deployment from "xxmi-libs@<version>" took
// d3dcompiler_47.dll from, and the loader with it. A self-contained provider
// release supplies those files from its verified providerRelease instead.
func runtimeLibsFolder(root, source string) (string, error) {
	version, ok := strings.CutPrefix(source, "xxmi-libs@")
	if !ok || !semver.IsValid("v"+version) {
		return "", errors.New("invalid library source")
	}
	return filepath.Join(root, "packages", "xxmi-libs", version), nil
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

func (x *XXMI) verifiedProviderDLL(ctx context.Context, spec libsProviderSpec, version string) bool {
	root, err := x.cacheRoot()
	if err != nil {
		return false
	}
	// An entry that has not stored its build provenance yet counts: deploying it fetches and checks that provenance
	// first.
	_, err = x.verifiedProviderRelease(ctx, root, spec, version, trustOffline)
	return err == nil || errors.Is(err, errProviderAttestationMissing)
}

// deployedProviderVersion returns the version of the provider's deployed runtime.
func deployedProviderVersion(folder string, spec libsProviderSpec) string {
	if folder == "" || spec.overlayPackage == "" {
		return ""
	}
	manifest, ok := readXXMIRuntimeManifest(folder)
	if !ok {
		return ""
	}
	return manifest.providerVersion(spec)
}

func (m runtimeManifest) providerVersion(spec libsProviderSpec) string {
	provider, version, err := parseProviderSource(cmp.Or(m.Provider, m.ProviderRuntime, m.Source))
	if err != nil || provider.id != spec.id {
		return ""
	}
	return version
}

// providerDLLBaseVersion returns the provider release an importer already has: the deployed one, or for an
// importer that has not deployed this provider yet the newest cached one. A skipped or not yet downloaded
// update is then held back for a first deployment as well. A release that is no longer supported counts as none.
func (x *XXMI) providerDLLBaseVersion(deployed string, spec libsProviderSpec) string {
	if deployed != "" && providerReleaseAttested(spec, deployed) {
		return deployed
	}
	if cached := x.newestCachedPackageVersion(
		spec.overlayPackage,
	); cached != "" &&
		providerReleaseAttested(spec, cached) {
		return cached
	}
	return ""
}

// providerReleaseAttested reports whether a provider release is one whose files its release workflow attests, as it does
// from spec.attestedSince on. Only a release known to predate that is not; one whose version cannot be ordered
// against it is held to the attestation.
func providerReleaseAttested(spec libsProviderSpec, version string) bool {
	if spec.attestedSince == "" {
		return false
	}
	return !providerVersionAtLeast(spec, spec.attestedSince, version) ||
		providerVersionAtLeast(spec, version, spec.attestedSince)
}
