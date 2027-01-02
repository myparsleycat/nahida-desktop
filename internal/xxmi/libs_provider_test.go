package xxmi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/provenance"
)

const providerTestPackage = "xxmi-libs-myparsleycat"

// providerTestRelease is a fork release as the fake GitHub serves it.
type providerTestRelease struct {
	tag  string
	data []byte
	// digest is the published asset digest; empty publishes none.
	digest  string
	noAsset bool
	// size is the published asset size; zero publishes the real one.
	size int64
	// started is closed when the asset download begins, which then waits for proceed to close.
	started, proceed chan struct{}
	// ini is the d3dx.ini the release ships beside the DLL; nil ships none.
	ini       []byte
	iniDigest string
	// companions are the libraries the release ships beside the DLL, by asset name.
	companions map[string][]byte
	// companionDigest is the digest published for every companion; empty publishes the real one.
	companionDigest string
	// attestedTag is the tag the attestation of the DLL names; empty names the release's own tag. unattested
	// publishes no attestation, and unattestedFiles one of the DLL alone, without the d3dx.ini and companions.
	// unattestedFile leaves one companion out of the attestation.
	attestedTag     string
	unattested      bool
	unattestedFiles bool
	unattestedFile  string
	// signed lists the release, by its tag and prerelease flag alone, under the signed SpectrumQT repository
	// instead of the fork.
	signed     bool
	prerelease bool
}

// providerTestAttestation is the bundle the test verifier accepts for a d3d11.dll with data built on tag that
// attests files with it.
func providerTestAttestation(data []byte, tag string, files map[string][]byte) json.RawMessage {
	bundle := hashBytes(data) + " refs/tags/" + tag
	for _, name := range slices.Sorted(maps.Keys(files)) {
		bundle += " " + name + "=" + hashBytes(files[name])
	}
	return json.RawMessage(strconv.Quote(bundle))
}

func providerTestDigest(data []byte) string {
	return "sha256:" + hashBytes(data)
}

func providerTestAssetURL(tag string) string {
	return "https://github.com/myparsleycat/XXMI-Libs-Package-Forked/releases/download/" + tag + "/d3d11.dll"
}

// newProviderTestService returns a built-in service whose GitHub serves releases for the fork, the signed ones
// for SpectrumQT, and no releases for every other repository. downloads counts fetched fork assets.
func newProviderTestService(
	t *testing.T,
	releases []providerTestRelease,
) (service *XXMI, client *db.Client, downloads *atomic.Int32) {
	t.Helper()
	t.Setenv("APPDATA", t.TempDir())
	ctx := context.Background()
	client, err := db.New(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}

	listed := make([]map[string]any, 0, len(releases))
	signedListed := []map[string]any{}
	assets := map[string]providerTestRelease{}
	attestations := map[string][]byte{}
	for _, release := range releases {
		entry := map[string]any{
			"tag_name": release.tag, "prerelease": release.prerelease, "assets": []map[string]any{},
		}
		if release.signed {
			if release.data != nil {
				name := "XXMI-PACKAGE-" + release.tag + ".zip"
				url := github.ReleaseFileURL(libsRepo, release.tag, name)
				entry["body"] = "## Signature\n- YWJjZA=="
				entry["assets"] = []map[string]any{{"name": name, "browser_download_url": url}}
				assets[url] = release
			}
			signedListed = append(signedListed, entry)
			continue
		}
		if !release.unattested {
			files := map[string][]byte{}
			if !release.unattestedFiles {
				maps.Copy(files, release.companions)
				delete(files, release.unattestedFile)
				if release.ini != nil {
					files[providerININame] = release.ini
				}
			}
			attestations["sha256:"+hashBytes(release.data)] = []byte(fmt.Sprintf(`{"attestations":[{"bundle":%s}]}`,
				providerTestAttestation(release.data, cmp.Or(release.attestedTag, release.tag), files)))
		}
		if !release.noAsset {
			listedAssets := []map[string]any{{
				"name": "d3d11.dll", "browser_download_url": providerTestAssetURL(release.tag),
				"digest": release.digest, "size": cmp.Or(release.size, int64(len(release.data))),
			}}
			assets[providerTestAssetURL(release.tag)] = release
			if release.ini != nil {
				iniURL := strings.TrimSuffix(providerTestAssetURL(release.tag), "d3d11.dll") + "d3dx.ini"
				listedAssets = append(listedAssets, map[string]any{
					"name": "d3dx.ini", "browser_download_url": iniURL,
					"digest": release.iniDigest, "size": len(release.ini),
				})
				assets[iniURL] = providerTestRelease{data: release.ini}
			}
			for name, data := range release.companions {
				url := strings.TrimSuffix(providerTestAssetURL(release.tag), "d3d11.dll") + name
				listedAssets = append(listedAssets, map[string]any{
					"name": name, "browser_download_url": url,
					"digest": cmp.Or(release.companionDigest, providerTestDigest(data)), "size": len(data),
				})
				assets[url] = providerTestRelease{data: data}
			}
			entry["assets"] = listedAssets
		}
		listed = append(listed, entry)
	}
	releaseList, err := json.Marshal(listed)
	if err != nil {
		t.Fatal(err)
	}
	signedList, err := json.Marshal(signedListed)
	if err != nil {
		t.Fatal(err)
	}
	downloads = &atomic.Int32{}
	httpClient := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		status, body := http.StatusOK, []byte(`[]`)
		_, digest, attestation := strings.Cut(request.URL.Path, "/attestations/")
		switch {
		case request.URL.Host == "api.github.com" && attestation:
			body = attestations[digest]
			if body == nil {
				status, body = http.StatusNotFound, []byte(`{"message":"Not Found"}`)
			}
		case request.URL.Host == "api.github.com" &&
			strings.Contains(request.URL.Path, "/myparsleycat/XXMI-Libs-Package-Forked/"):
			body = releaseList
		case request.URL.Host == "api.github.com" &&
			strings.Contains(request.URL.Path, "/SpectrumQT/XXMI-Libs-Package/releases"):
			body = signedList
		case request.URL.Host == "api.github.com":
		default:
			asset, ok := assets[request.URL.String()]
			if !ok {
				t.Errorf("unexpected request %s", request.URL)
				status = http.StatusNotFound
			}
			downloads.Add(1)
			if asset.started != nil {
				close(asset.started)
				<-asset.proceed
			}
			body = asset.data
		}
		return &http.Response{
			StatusCode: status, Status: http.StatusText(status), Header: make(http.Header),
			Body: io.NopCloser(bytes.NewReader(body)), Request: request,
		}, nil
	})}
	infraClient := infra.NewClientWithOptions(infra.ClientOptions{HTTPClient: httpClient, Status: infra.BackendOnline})
	download := infra.NewDownload()
	download.UseClient(infraClient)
	service = NewWithOptions(Options{
		HTTP: infraClient, Download: download, Archive: infra.NewArchive(),
		// An unconfigured overview looks for an external launcher, which would walk every drive of the host.
		SearchRoots: func() ([]string, error) { return nil, nil },
	})
	service.verifyProvenance = func(
		_ context.Context, claim provenanceClaim, bundles []json.RawMessage, _ trustSource,
	) (json.RawMessage, error) {
		for _, bundle := range bundles {
			var statement string
			if err := json.Unmarshal(bundle, &statement); err != nil {
				return nil, err
			}
			fields := strings.Fields(statement)
			if claim.asset != customDLLName || len(fields) < 2 || fields[0] != hex.EncodeToString(claim.digest) ||
				!slices.ContainsFunc(claim.signers, func(signer provenanceSigner) bool {
					return signer.build.Workflow == ".github/workflows/zip-release.yml" &&
						slices.Contains(signer.build.Refs, fields[1])
				}) {
				continue
			}
			attested := true
			for name, digest := range claim.subjects {
				attested = attested && slices.Contains(fields[2:], name+"="+hex.EncodeToString(digest))
			}
			if attested {
				return bundle, nil
			}
		}
		return nil, provenance.ErrUnverified
	}
	useTestAppData(t, service)
	service.UseClient(client)
	useBuiltinLauncher(t, service)
	return service, client, downloads
}

func useSignedSharedProvider(t *testing.T, client *db.Client) {
	t.Helper()
	provider := signedLibsProvider
	if err := client.Settings.Upsert(context.Background(), sharedLibsProviderKey, &provider); err != nil {
		t.Fatal(err)
	}
}

// signedLibsUncached reports whether err is nil or leaves only signed SpectrumQT releases uncached, as the fake
// GitHub lists them without serving their packages.
func signedLibsUncached(err error) bool {
	return err == nil || errors.Is(err, ErrLibsNotCached) && !strings.Contains(err.Error(), providerTestPackage)
}

func providerTestCache(t *testing.T, service *XXMI, version string) string {
	t.Helper()
	root, err := service.cacheRoot()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, "packages", providerTestPackage, version)
}

func TestSetSharedLibsProviderCachesLatestVerifiedDLL(t *testing.T) {
	ctx := context.Background()
	latest, older := testCustomDLLImage("0.2.0"), testCustomDLLImage("0.1.0")
	service, client, downloads := newProviderTestService(t, []providerTestRelease{
		{tag: "v0.2.0", data: latest, digest: providerTestDigest(latest)},
		{tag: "v0.1.0", data: older, digest: providerTestDigest(older)},
	})

	overview, err := service.GetOverview(ctx)
	if err != nil || overview.SharedLibsProvider != defaultLibsProvider {
		t.Fatalf("default provider = %q, err = %v", overview.SharedLibsProvider, err)
	}
	if !slices.Equal(overview.LibsProviders, []string{signedLibsProvider, "myparsleycat"}) {
		t.Fatalf("selectable providers = %v", overview.LibsProviders)
	}
	// The release deploys over the signed release it names, which the fake GitHub does not serve.
	if err := service.SetSharedLibsProvider(ctx, "myparsleycat"); !errors.Is(err, ErrLibsNotCached) ||
		!strings.Contains(err.Error(), "download xxmi-libs@0.2.0") {
		t.Fatalf("provider selection: err = %v, want the signed release uncached", err)
	}
	cached := filepath.Join(providerTestCache(t, service, "0.2.0"), customDLLName)
	if data, err := os.ReadFile(cached); err != nil || !bytes.Equal(data, latest) {
		t.Fatalf("cached DLL has %d bytes, err = %v", len(data), err)
	}
	if _, err := os.Stat(providerTestCache(t, service, "0.1.0")); !os.IsNotExist(err) {
		t.Fatalf("older release was cached: %v", err)
	}
	overview, err = service.GetOverview(ctx)
	if err != nil || overview.SharedLibsProvider != "myparsleycat" {
		t.Fatalf("selected provider = %q, err = %v", overview.SharedLibsProvider, err)
	}

	// A verified copy is reused, and a damaged one is replaced by the release it came from.
	if err := service.EnsureLibsProvider(ctx, "myparsleycat", ""); err != nil || downloads.Load() != 1 {
		t.Fatalf("repeat ensure downloaded %d times, err = %v", downloads.Load(), err)
	}
	writeTestFile(t, cached, []byte("damaged"))
	if err := service.EnsureLibsProvider(ctx, "myparsleycat", ""); err != nil || downloads.Load() != 2 {
		t.Fatalf("repair downloaded %d times, err = %v", downloads.Load(), err)
	}
	if data, err := os.ReadFile(cached); err != nil || !bytes.Equal(data, latest) {
		t.Fatalf("repaired DLL has %d bytes, err = %v", len(data), err)
	}

	// An entry whose DLL and metadata were rewritten together is not the verified download either.
	forged := testCustomDLLImage("forged")
	metadata, err := json.Marshal(providerDLLSource{Version: "0.2.0", Tag: "v0.2.0", SHA256: hashBytes(forged)})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, cached, forged)
	writeTestFile(t, filepath.Join(providerTestCache(t, service, "0.2.0"), providerDLLMetadata), metadata)
	if err := service.EnsureLibsProvider(ctx, "myparsleycat", ""); err != nil || downloads.Load() != 3 {
		t.Fatalf("forged entry downloaded %d times, err = %v", downloads.Load(), err)
	}
	if data, err := os.ReadFile(cached); err != nil || !bytes.Equal(data, latest) {
		t.Fatalf("replaced DLL has %d bytes, err = %v", len(data), err)
	}

	// The signed provider downloads no fork release, but still its own, of which the fake GitHub lists none.
	if err := service.SetSharedLibsProvider(ctx, signedLibsProvider); !errors.Is(err, ErrLibsNotCached) ||
		downloads.Load() != 3 {
		t.Fatalf("signed provider downloaded %d fork releases, err = %v", downloads.Load(), err)
	}
	if err := service.SetSharedLibsProvider(ctx, "myparsleycat"); !signedLibsUncached(err) {
		t.Fatal(err)
	}
	if err := service.ResetBuiltinRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	if stored, err := client.Settings.GetValue(ctx, sharedLibsProviderKey); err != nil || stored != nil {
		t.Fatalf("reset kept provider %v, err = %v", stored, err)
	}

	// A reset keeps the package cache and the build provenance cached with it, so the cached DLL is reused.
	if err := service.SetSharedLibsProvider(ctx, "myparsleycat"); !signedLibsUncached(err) || downloads.Load() != 3 {
		t.Fatalf("reselect after reset downloaded %d times, err = %v", downloads.Load(), err)
	}

	// Another release's files and provenance do not pass for this version's entry.
	spec, _ := lookupOverlayPackage(providerTestPackage)
	if _, err := service.ensureProviderDLL(ctx, spec, "0.1.0"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{customDLLName, providerAttestationName} {
		data, err := os.ReadFile(filepath.Join(providerTestCache(t, service, "0.1.0"), name))
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(providerTestCache(t, service, "0.2.0"), name), data)
	}
	metadata, err = json.Marshal(providerDLLSource{Version: "0.2.0", Tag: "v0.1.0", SHA256: hashBytes(older)})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(providerTestCache(t, service, "0.2.0"), providerDLLMetadata), metadata)
	before := downloads.Load()
	if err := service.EnsureLibsProvider(ctx, "myparsleycat", ""); err != nil || downloads.Load() != before+1 {
		t.Fatalf("entry holding another release downloaded %d times, err = %v", downloads.Load()-before, err)
	}
	if data, err := os.ReadFile(cached); err != nil || !bytes.Equal(data, latest) {
		t.Fatalf("replaced DLL has %d bytes, err = %v", len(data), err)
	}
}

func TestSetSharedLibsProviderReplacesSharedCustomDLL(t *testing.T) {
	ctx := context.Background()
	data := testCustomDLLImage("0.2.0")
	service, client, _ := newProviderTestService(t, []providerTestRelease{
		{tag: "v0.2.0", data: data, digest: providerTestDigest(data)},
	})
	service.findProcess = noGameProcess
	folder := filepath.Join(t.TempDir(), "GIMI")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := service.EnableImporter(ctx, "GIMI", folder); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "d3d11.dll")
	writeTestFile(t, source, testCustomDLLImage("custom"))
	dll, err := service.ImportCustomDLL(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SetSharedCustomDLL(ctx, dll.ID); err != nil {
		t.Fatal(err)
	}

	// The importer launches the shared custom DLL over signed libraries the provider has no release for.
	cfg, err := service.GetImporterConfig(ctx, "GIMI")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Migoto.UnsafeMode = true
	cfg.XXMIVersion = VersionPin{Pinned: "1.7.6"}
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}

	// A provider that cannot be selected leaves the custom DLL in place.
	if err := service.SetSharedLibsProvider(ctx, "nobody"); err == nil {
		t.Fatal("unknown provider was selected")
	}
	if stored, err := client.Settings.GetValue(ctx, sharedCustomDLLKey); err != nil || stored == nil ||
		*stored != dll.ID {
		t.Fatalf("shared custom DLL after a rejected provider = %v, err = %v", stored, err)
	}

	// The importer's mod runtimes resolve the release it deploys when they are told, which has to be cached by the
	// time the selection is complete. Moving the importer's pin tells them once before that.
	var cachedWhenTold []bool
	service.UseDLLChanged(func(_ context.Context, importer string) {
		_, err := os.Stat(filepath.Join(providerTestCache(t, service, "0.2.0"), customDLLName))
		cachedWhenTold = append(cachedWhenTold, importer == "GIMI" && err == nil)
	})
	if err := service.SetSharedLibsProvider(ctx, "myparsleycat"); !signedLibsUncached(err) {
		t.Fatal(err)
	}
	if len(cachedWhenTold) == 0 || !cachedWhenTold[len(cachedWhenTold)-1] {
		t.Fatalf("release cached when the importer was told: %v", cachedWhenTold)
	}
	if stored, err := client.Settings.GetValue(ctx, sharedCustomDLLKey); err != nil || stored == nil || *stored != "" {
		t.Fatalf("shared custom DLL after selecting a provider = %v, err = %v", stored, err)
	}
	cfg, err = service.GetImporterConfig(ctx, "GIMI")
	if err != nil || cfg.XXMIVersion != (VersionPin{Follow: "latest"}) {
		t.Fatalf("pin of the importer that launched the custom DLL = %+v, err = %v", cfg.XXMIVersion, err)
	}
}

// A release that cannot be cached does not hold back the selection: another release of the provider, or the next
// launch, may still work.
func TestSetSharedLibsProviderKeepsSelectionOfUncachedRelease(t *testing.T) {
	image := testCustomDLLImage("fork")
	for _, tc := range []struct {
		name    string
		release providerTestRelease
		want    string
	}{
		{
			name:    "digest mismatch",
			release: providerTestRelease{tag: "v0.2.0", data: image, digest: providerTestDigest([]byte("other"))},
			want:    "digest mismatch",
		},
		{
			name:    "no digest",
			release: providerTestRelease{tag: "v0.2.0", data: image},
			want:    "no asset digest",
		},
		{
			name: "not a DLL",
			release: providerTestRelease{
				tag: "v0.2.0", data: []byte("plain text"), digest: providerTestDigest([]byte("plain text")),
			},
			want: "XXMI_CUSTOM_DLL_INVALID",
		},
		{
			name: "oversized asset",
			release: providerTestRelease{
				tag: "v0.2.0", data: image, digest: providerTestDigest(image), size: customDLLSizeLimit + 1,
			},
			want: "exceeds size limit",
		},
		{
			// The published size understates the file, so only the stream itself shows the excess.
			name: "oversized download",
			release: providerTestRelease{
				tag: "v0.2.0", data: make([]byte, customDLLSizeLimit+1), digest: providerTestDigest(image), size: 1,
			},
			want: "download exceeds size limit",
		},
		{
			name:    "no asset",
			release: providerTestRelease{tag: "v0.2.0", noAsset: true},
			want:    "has no d3d11.dll",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			service, client, downloads := newProviderTestService(t, []providerTestRelease{tc.release})
			err := service.SetSharedLibsProvider(ctx, "myparsleycat")
			if !errors.Is(err, ErrLibsNotCached) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %v with %q", err, ErrLibsNotCached, tc.want)
			}
			if tc.release.size > customDLLSizeLimit && downloads.Load() != 0 {
				t.Fatal("an asset published over the size limit was downloaded")
			}
			if stored, err := client.Settings.GetValue(ctx, sharedLibsProviderKey); err != nil || stored == nil ||
				*stored != "myparsleycat" {
				t.Fatalf("selected provider = %v, err = %v", stored, err)
			}
			if _, err := os.Stat(providerTestCache(t, service, "0.2.0")); !os.IsNotExist(err) {
				t.Fatalf("unverified release was cached: %v", err)
			}
		})
	}

	t.Run("unknown provider", func(t *testing.T) {
		ctx := context.Background()
		service, client, _ := newProviderTestService(t, nil)
		err := service.SetSharedLibsProvider(ctx, "nobody")
		if err == nil || errors.Is(err, ErrLibsNotCached) {
			t.Fatalf("unknown provider: err = %v", err)
		}
		if stored, err := client.Settings.GetValue(ctx, sharedLibsProviderKey); err != nil || stored != nil {
			t.Fatalf("unknown provider was selected: %v, err = %v", stored, err)
		}
	})
	t.Run("no releases", func(t *testing.T) {
		service, _, _ := newProviderTestService(t, nil)
		if err := service.SetSharedLibsProvider(
			context.Background(),
			"myparsleycat",
		); !errors.Is(
			err,
			ErrLibsNotCached,
		) {
			t.Fatalf("provider without releases: err = %v", err)
		}
	})
}

func TestProviderInstallRefetchesReleaseListedBeforeItsAssets(t *testing.T) {
	ctx := context.Background()
	image := testCustomDLLImage("fork")
	service, _, _ := newProviderTestService(t, nil)

	uploaded := false
	httpClient := infra.NewClientWithOptions(infra.ClientOptions{
		Status: infra.BackendOnline,
		HTTPClient: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			body := image
			if request.URL.Host == "api.github.com" && strings.Contains(request.URL.Path, "/attestations/") {
				body = fmt.Appendf(
					nil,
					`{"attestations":[{"bundle":%s}]}`,
					providerTestAttestation(image, "v0.2.0", nil),
				)
			} else if request.URL.Host == "api.github.com" &&
				strings.HasPrefix(request.URL.Path, "/repos/SpectrumQT/XXMI-Libs-Package/") {
				body = []byte(`[]`)
			} else if request.URL.Host == "api.github.com" {
				release := map[string]any{"tag_name": "v0.2.0", "assets": []map[string]any{}}
				if uploaded {
					release["assets"] = []map[string]any{{
						"name": "d3d11.dll", "browser_download_url": providerTestAssetURL("v0.2.0"),
						"digest": providerTestDigest(image), "size": len(image),
					}}
				}
				listed, err := json.Marshal([]map[string]any{release})
				if err != nil {
					return nil, err
				}
				body = listed
			}
			return &http.Response{
				StatusCode: http.StatusOK, Header: make(http.Header), Request: request,
				Body: io.NopCloser(bytes.NewReader(body)),
			}, nil
		})},
	})
	download := infra.NewDownload()
	download.UseClient(httpClient)
	store := &releaseCacheTestStore{values: make(map[string]string)}
	useGitHub := func() {
		rate := infra.NewGitHubRateCoordinator()
		rate.UseAppState(store)
		service.github = github.New(github.Options{HTTP: httpClient, Download: download, Rate: rate})
	}

	useGitHub()
	if err := service.SetSharedLibsProvider(ctx, "myparsleycat"); err == nil ||
		!strings.Contains(err.Error(), "has no d3d11.dll") {
		t.Fatalf("error = %v, want a release without its DLL", err)
	}

	// The listing is past the refresh cooldown and well inside its hour, as a retry a few minutes later sees it.
	uploaded = true
	store.backdate(t, "v0.2.0", time.Now().Add(-2*time.Minute).UTC())
	useGitHub()
	if err := service.SetSharedLibsProvider(ctx, "myparsleycat"); !signedLibsUncached(err) {
		t.Fatalf("install after the assets were uploaded: %v", err)
	}
	if _, err := os.Stat(filepath.Join(providerTestCache(t, service, "0.2.0"), "d3d11.dll")); err != nil {
		t.Fatal(err)
	}
}

func TestLibsProviderFollowsSharedUnlessImporterChooses(t *testing.T) {
	ctx := context.Background()
	service, client, _ := newProviderTestService(t, nil)
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	resolve := func(cfg ImporterConfig) string {
		t.Helper()
		spec, err := service.libsProvider(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return spec.id
	}
	if got := resolve(cfg); got != defaultLibsProvider {
		t.Fatalf("unset provider = %q", got)
	}

	fork := "myparsleycat"
	if err := client.Settings.Upsert(ctx, sharedLibsProviderKey, &fork); err != nil {
		t.Fatal(err)
	}
	if got := resolve(cfg); got != fork {
		t.Fatalf("shared provider = %q", got)
	}
	own := cfg
	own.LibsProvider = signedLibsProvider
	if got := resolve(own); got != signedLibsProvider {
		t.Fatalf("importer provider = %q", got)
	}
	legacy := cfg
	legacy.Mode = RuntimeLegacy
	if got := resolve(legacy); got != signedLibsProvider {
		t.Fatalf("legacy runtime provider = %q", got)
	}

	// A provider this build does not know falls back to the default instead of failing launches.
	removed := "removed"
	if err := client.Settings.Upsert(ctx, sharedLibsProviderKey, &removed); err != nil {
		t.Fatal(err)
	}
	if got := resolve(cfg); got != defaultLibsProvider {
		t.Fatalf("unknown shared provider = %q", got)
	}
	cfg.LibsProvider = removed
	if err := ValidateImporterSettings("GIMI", cfg); err == nil {
		t.Fatal("unknown importer provider passed validation")
	}
}

func TestDeployRuntimeFilesWritesProviderDLL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := t.TempDir()
	importer := filepath.Join(base, "GIMI")
	libs := filepath.Join(base, "libs")
	fork := filepath.Join(base, "fork")
	for path, content := range map[string]string{
		filepath.Join(importer, "d3dx.ini"): "[Loader]",
		filepath.Join(libs, "d3d11.dll"):    "official", filepath.Join(libs, "d3dcompiler_47.dll"): "compiler",
		filepath.Join(fork, "d3d11.dll"): "fork", filepath.Join(fork, "dxcompiler.dll"): "dxc",
	} {
		writeTestFile(t, path, []byte(content))
	}
	cfg := ImporterConfig{ImporterFolder: importer, Mode: RuntimeXXMI}
	spec, _ := lookupOverlayPackage(providerTestPackage)
	provider := &providerRelease{
		spec: spec, version: "0.2.0", folder: fork, dll: []byte("fork"),
		files: map[string][]byte{"dxcompiler.dll": []byte("dxc")}, companions: []string{"dxcompiler.dll"},
	}
	deploy := func(cfg ImporterConfig, custom *customRuntimeDLL, provider *providerRelease) runtimeManifest {
		t.Helper()
		if _, err := deployRuntimeFiles(
			ctx, "GIMI", cfg, runtimeFileSource{folder: libs, id: "xxmi-libs@1", custom: custom, provider: provider},
			base, false, noGameProcess,
		); err != nil {
			t.Fatal(err)
		}
		if err := validateDeployedRuntime(importer, RuntimeXXMI); err != nil {
			t.Fatal(err)
		}
		manifest, ok := readXXMIRuntimeManifest(importer)
		if !ok {
			t.Fatal("runtime manifest is missing")
		}
		return manifest
	}

	manifest := deploy(cfg, nil, provider)
	assertFileContent(t, filepath.Join(importer, "d3d11.dll"), "fork")
	assertFileContent(t, filepath.Join(importer, "d3dcompiler_47.dll"), "compiler")
	assertFileContent(t, filepath.Join(importer, "dxcompiler.dll"), "dxc")
	if manifest.Provider != provider.id() || manifest.Source != "xxmi-libs@1" ||
		manifest.Files["d3d11.dll"] != hashBytes([]byte("fork")) ||
		manifest.Files["dxcompiler.dll"] != hashBytes([]byte("dxc")) || len(manifest.UserManaged) != 0 {
		t.Fatalf("provider manifest = %+v", manifest)
	}
	if got := deployedProviderVersion(importer, spec); got != "0.2.0" {
		t.Fatalf("deployed provider version = %q", got)
	}

	// The launch accepts the provider's DLL without unsafe mode, but only against the provider release.
	verified := map[string][]byte{"d3d11.dll": provider.dll, "dxcompiler.dll": provider.files["dxcompiler.dll"]}
	if err := validateXXMIRuntimeFiles(importer, libs, verified); err != nil {
		t.Fatal(err)
	}
	if err := validateXXMIRuntimeFiles(importer, libs, nil); err == nil {
		t.Fatal("provider DLL passed the signed-cache comparison")
	}
	writeTestFile(t, filepath.Join(importer, "d3d11.dll"), []byte("tampered"))
	if err := validateXXMIRuntimeFiles(
		importer,
		libs,
		map[string][]byte{"d3d11.dll": provider.dll},
	); err == nil {
		t.Fatal("tampered provider DLL passed validation")
	}

	writeTestFile(t, filepath.Join(importer, "d3d11.dll"), []byte("fork"))
	writeTestFile(t, filepath.Join(importer, "dxcompiler.dll"), []byte("tampered"))
	if err := validateXXMIRuntimeFiles(importer, libs, verified); err == nil {
		t.Fatal("tampered companion library passed validation")
	}

	// Returning to the signed provider restores the signed DLL and takes the provider's libraries with it.
	manifest = deploy(cfg, nil, nil)
	assertFileContent(t, filepath.Join(importer, "d3d11.dll"), "official")
	if _, err := os.Stat(filepath.Join(importer, "dxcompiler.dll")); !os.IsNotExist(err) {
		t.Fatalf("companion library outlived its provider: %v", err)
	}
	if manifest.Provider != "" || deployedProviderVersion(importer, spec) != "" {
		t.Fatalf("signed manifest = %+v", manifest)
	}
	if err := validateXXMIRuntimeFiles(importer, libs, nil); err != nil {
		t.Fatal(err)
	}

	// A custom DLL is the user's explicit file and wins over the provider's.
	unsafe := cfg
	unsafe.Migoto.UnsafeMode = true
	manifest = deploy(unsafe, &customRuntimeDLL{id: "abcdef123456", data: []byte("custom")}, provider)
	assertFileContent(t, filepath.Join(importer, "d3d11.dll"), "custom")
	assertFileContent(t, filepath.Join(importer, "dxcompiler.dll"), "dxc")
	if manifest.Provider != "" || manifest.Custom != "abcdef123456" || manifest.Files["d3d11.dll"] != "" {
		t.Fatalf("custom manifest = %+v", manifest)
	}
	if got := deployedProviderVersion(importer, spec); got != provider.version {
		t.Fatalf("deployed runtime version with custom DLL = %q, want %q", got, provider.version)
	}
}

func TestSetSharedLibsProviderKeepsSelectionOrder(t *testing.T) {
	ctx := context.Background()
	image := testCustomDLLImage("0.2.0")
	started, proceed := make(chan struct{}), make(chan struct{})
	service, _, _ := newProviderTestService(t, []providerTestRelease{
		{tag: "v0.2.0", data: image, digest: providerTestDigest(image), started: started, proceed: proceed},
	})

	// The fork is still downloading when the user goes back to the signed provider.
	results := make(chan error, 2)
	go func() { results <- service.SetSharedLibsProvider(ctx, "myparsleycat") }()
	<-started
	go func() { results <- service.SetSharedLibsProvider(ctx, signedLibsProvider) }()
	close(proceed)
	for range 2 {
		if err := <-results; !signedLibsUncached(err) {
			t.Fatal(err)
		}
	}
	overview, err := service.GetOverview(ctx)
	if err != nil || overview.SharedLibsProvider != signedLibsProvider {
		t.Fatalf("selected provider = %q, err = %v", overview.SharedLibsProvider, err)
	}
}

// A legacy launch that injects extra DLLs takes the injector of the signed release the importer's pin names.
func TestSetImporterVersionsCachesLegacyExtraDLLInjector(t *testing.T) {
	ctx := context.Background()
	service, _, _ := newProviderTestService(t, []providerTestRelease{{tag: "v1.3.5", signed: true}})
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Mode = RuntimeLegacy
	cfg.ExtraLibraries = ExtraLibraries{Enabled: true, Paths: []string{`C:\extra.dll`}}
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}

	// The signed releases are only listed, so the download fails.
	const signed = "xxmi-libs@1.3.5"
	err = service.SetImporterVersions(ctx, "GIMI", ImporterVersions{XXMI: &VersionPin{Pinned: "1.3.5"}})
	if !errors.Is(err, ErrLibsNotCached) || !strings.Contains(err.Error(), "download "+signed) {
		t.Fatalf("legacy importer pin: err = %v, want %s uncached", err, signed)
	}
	if failure, err := service.SelectedLibsDownloadFailure(ctx, "GIMI"); err != nil || failure == nil ||
		failure.Release != signed {
		t.Fatalf("download failure of the legacy selection = %+v, err = %v", failure, err)
	}
}

// The shared selection covers what every enabled importer that follows it deploys: a self-contained fork release
// for the shared provider, the latest signed release for an importer of the signed provider, and nothing for a
// legacy importer that injects no extra DLLs.
func TestSharedLibsSelectionCachesWhatFollowersDeploy(t *testing.T) {
	ctx := context.Background()
	image := testCustomDLLImage("2.0.0")
	service, client, _ := newProviderTestService(t, []providerTestRelease{
		{
			tag: "v2.0.0", data: image, digest: providerTestDigest(image),
			companions: map[string][]byte{
				providerLoaderName: testCustomDLLImage("loader"), providerCompilerName: testCustomDLLImage("compiler"),
			},
		},
		{tag: "v1.3.5", signed: true},
	})
	follow := func(key string, mode RuntimeMode, provider string) {
		t.Helper()
		cfg, err := DefaultImporterConfig(key, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cfg.Enabled, cfg.Mode, cfg.LibsProvider = true, mode, provider
		cfg.XXMIVersion = VersionPin{Follow: followShared}
		if err := service.SaveImporterConfig(ctx, key, cfg); err != nil {
			t.Fatal(err)
		}
	}

	follow("SRMI", RuntimeLegacy, "")
	if err := service.SetSharedLibsVersion(ctx, "2.0.0"); err != nil {
		t.Fatalf("shared version with a legacy follower: err = %v", err)
	}

	// The signed releases are only listed, so the release of the signed importer fails, and the shared selection
	// shows it and downloads it again.
	const signed = "xxmi-libs@1.3.5"
	follow("GIMI", RuntimeXXMI, signedLibsProvider)
	if err := service.SetSharedLibsVersion(ctx, "2.0.0"); !errors.Is(err, ErrLibsNotCached) ||
		!strings.Contains(err.Error(), "download "+signed) || strings.Contains(err.Error(), providerTestPackage) {
		t.Fatalf("shared self-contained release: err = %v, want only %s uncached", err, signed)
	}
	if stored, err := client.Settings.GetValue(ctx, sharedLibsVersionKey); err != nil || stored == nil ||
		*stored != "2.0.0" {
		t.Fatalf("stored shared version = %v, err = %v", stored, err)
	}
	if failure, err := service.SelectedLibsDownloadFailure(ctx, ""); err != nil || failure == nil ||
		failure.Release != signed {
		t.Fatalf("download failure of the shared selection = %+v, err = %v", failure, err)
	}
	if err := service.DownloadSelectedLibs(ctx, ""); !errors.Is(err, ErrLibsNotCached) ||
		!strings.Contains(err.Error(), signed) {
		t.Fatalf("download of the shared selection: err = %v, want %s uncached", err, signed)
	}

	// Following the latest release caches it as well, which changes the DLL of an importer that follows the shared
	// provider with a version of its own.
	cfg, err := DefaultImporterConfig("ZZMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.Mode, cfg.XXMIVersion = true, RuntimeXXMI, VersionPin{Follow: "latest"}
	if err := service.SaveImporterConfig(ctx, "ZZMI", cfg); err != nil {
		t.Fatal(err)
	}
	cache := providerTestCache(t, service, "2.0.0")
	if err := os.RemoveAll(cache); err != nil {
		t.Fatal(err)
	}
	var told []string
	service.UseDLLChanged(func(_ context.Context, importer string) { told = append(told, importer) })
	if err := service.SetSharedLibsVersion(ctx, ""); !signedLibsUncached(err) {
		t.Fatalf("shared latest release: err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(cache, customDLLName)); err != nil {
		t.Fatalf("latest release was not cached: %v", err)
	}
	if !slices.Contains(told, "ZZMI") {
		t.Fatalf("importers told of the shared selection = %v", told)
	}
}

func TestSetImporterVersionsKeepsConfigSavedDuringDownload(t *testing.T) {
	ctx := context.Background()
	image := testCustomDLLImage("1.3.5-nhd.1")
	started, proceed := make(chan struct{}), make(chan struct{})
	service, _, _ := newProviderTestService(t, []providerTestRelease{
		{tag: "v1.3.5-nhd.1", data: image, digest: providerTestDigest(image), started: started, proceed: proceed},
		{tag: "v1.3.5", signed: true},
	})
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Mode, cfg.LibsProvider = RuntimeXXMI, "myparsleycat"
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}

	result := make(chan error, 1)
	go func() {
		result <- service.SetImporterVersions(ctx, "GIMI", ImporterVersions{XXMI: &VersionPin{Pinned: "1.3.5-nhd.1"}})
	}()
	<-started
	cfg.Migoto.UnsafeMode = true
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	close(proceed)
	// The signed release is only listed, so its download fails.
	if err := <-result; !errors.Is(err, ErrLibsNotCached) {
		t.Fatalf("importer pin: err = %v", err)
	}
	saved, err := service.GetImporterConfig(ctx, "GIMI")
	if err != nil || !saved.Migoto.UnsafeMode || saved.XXMIVersion.Pinned != "1.3.5-nhd.1" {
		t.Fatalf("config after the pin = %+v, err = %v", saved, err)
	}
}

func TestFirstProviderDeploymentKeepsCachedRelease(t *testing.T) {
	ctx := context.Background()
	cached, newer := testCustomDLLImage("0.2.0"), testCustomDLLImage("0.3.0")
	service, client, downloads := newProviderTestService(t, []providerTestRelease{
		{tag: "v0.3.0", data: newer, digest: providerTestDigest(newer)},
		{tag: "v0.2.0", data: cached, digest: providerTestDigest(cached)},
	})
	service.desktopUpdates = &restartTestEngine{}
	spec, _ := lookupOverlayPackage(providerTestPackage)
	if _, err := service.ensureProviderDLL(ctx, spec, "0.2.0"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(providerTestCache(t, service, "2.0.0-rc.1.tmp-1234"), 0o700); err != nil {
		t.Fatal(err)
	}
	resolveIn := func(importer string, skipped *string) string {
		t.Helper()
		latest := "0.3.0"
		if err := client.XXMIPackages.Upsert(ctx, db.XXMIPackageRow{
			Package: providerTestPackage, LatestVersion: &latest, SkippedVersion: skipped,
		}); err != nil {
			t.Fatal(err)
		}
		version, err := service.resolveProviderDLLVersion(ctx, spec, "", importer)
		if err != nil {
			t.Fatal(err)
		}
		return version
	}
	resolve := func(skipped *string) string {
		t.Helper()
		return resolveIn(t.TempDir(), skipped)
	}

	// Nothing of this provider is deployed yet, and the cached release still holds the newer one back.
	if got := resolve(nil); got != "0.2.0" {
		t.Fatalf("release before the update is installed = %q", got)
	}
	skipped := "0.3.0"
	if got := resolve(&skipped); got != "0.2.0" {
		t.Fatalf("release with the update skipped = %q", got)
	}

	// A deployed release that is no longer supported holds nothing back.
	unsupported := t.TempDir()
	writeTestFile(
		t,
		filepath.Join(unsupported, runtimeManifestName),
		[]byte(
			`{"mode":"`+string(
				RuntimeXXMI,
			)+`","source":"xxmi-libs@1","provider":"`+providerTestPackage+`@1.3.4-nhd.36"}`,
		),
	)
	if got := resolveIn(unsupported, nil); got != "0.2.0" {
		t.Fatalf("release with an unsupported one deployed = %q", got)
	}
	if downloads.Load() != 1 {
		t.Fatalf("resolving downloaded %d times", downloads.Load())
	}
	if _, err := service.ensureProviderDLL(ctx, spec, "0.3.0"); err != nil {
		t.Fatal(err)
	}
	if got := resolve(nil); got != "0.3.0" {
		t.Fatalf("release after the update is installed = %q", got)
	}

	// An update cached before entries kept their provenance replaces the deployed release; deploying it fetches the
	// provenance.
	if err := os.Remove(filepath.Join(providerTestCache(t, service, "0.3.0"), providerAttestationName)); err != nil {
		t.Fatal(err)
	}
	deployed := t.TempDir()
	writeTestFile(t, filepath.Join(deployed, runtimeManifestName), []byte(
		`{"mode":"`+string(RuntimeXXMI)+`","source":"xxmi-libs@1","provider":"`+providerTestPackage+`@0.2.0"}`,
	))
	if got := resolveIn(deployed, nil); got != "0.3.0" {
		t.Fatalf("release with the update cached without provenance = %q", got)
	}

	include := "true"
	if err := client.Settings.Upsert(ctx, "xxmi_include_prereleases", &include); err != nil {
		t.Fatal(err)
	}
	if got := resolveIn(deployed, &skipped); got != "0.2.0" {
		t.Fatalf("skipped cached update after changing prerelease setting = %q", got)
	}
}

func TestCustomDLLFollowsConfiguredProvider(t *testing.T) {
	ctx := context.Background()
	olderDLL, newerDLL := testCustomDLLImage("2.0.0"), testCustomDLLImage("2.0.1")
	loader, compiler, companion := testCustomDLLImage("loader"), testCustomDLLImage("compiler"),
		testCustomDLLImage("companion")
	service, client, _ := newProviderTestService(t, []providerTestRelease{
		{
			tag: "v2.0.1", data: newerDLL, digest: providerTestDigest(newerDLL),
			companions: map[string][]byte{
				providerLoaderName: loader, providerCompilerName: compiler, "dxcompiler.dll": companion,
			},
		},
		{
			tag: "v2.0.0", data: olderDLL, digest: providerTestDigest(olderDLL),
			companions: map[string][]byte{providerLoaderName: loader, providerCompilerName: compiler},
		},
		{tag: "v1.4.4", signed: true},
	})
	service.findProcess = noGameProcess
	fork, notify := defaultLibsProvider, launchUpdateNotify
	if err := client.Settings.Upsert(ctx, sharedLibsProviderKey, &fork); err != nil {
		t.Fatal(err)
	}
	if err := client.Settings.Upsert(ctx, "xxmi_auto_update", &notify); err != nil {
		t.Fatal(err)
	}
	spec, _ := lookupLibsProvider(fork)
	if _, err := service.ensureProviderDLL(ctx, spec, "2.0.0"); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "d3d11.dll")
	customDLL := testCustomDLLImage("custom")
	writeTestFile(t, source, customDLL)
	custom, err := service.ImportCustomDLL(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder := cfg.ImporterFolder
	writeTestFile(t, filepath.Join(folder, "d3dx.ini"), []byte("[Loader]"))
	writeTestFile(t, filepath.Join(folder, runtimeManifestName), []byte(`{"mode":"xxmi","source":"xxmi-libs@1.3.4"}`))
	cfg.Enabled, cfg.CustomDLL, cfg.XXMIVersion = true, custom.ID, VersionPin{Follow: followShared}
	cfg.Migoto.UnsafeMode = true
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	pending, err := service.LaunchUpdates(ctx, "GIMI")
	if err != nil || len(pending) != 1 || pending[0].Package != spec.overlayPackage ||
		pending[0].LatestVersion != "2.0.1" {
		t.Fatalf("launch updates under a custom DLL = %+v, err = %v", pending, err)
	}
	if _, err := service.InstallUpdates(ctx, "GIMI", []string{spec.overlayPackage}); err != nil {
		t.Fatal(err)
	}
	deployment, err := service.deployRuntime(ctx, "GIMI", cfg, runtimeDeploy)
	if err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, filepath.Join(folder, customDLLName), string(customDLL))
	assertFileContent(t, filepath.Join(folder, providerCompilerName), string(compiler))
	assertFileContent(t, filepath.Join(folder, "dxcompiler.dll"), string(companion))
	manifest, ok := readXXMIRuntimeManifest(folder)
	if !ok || manifest.Provider != "" || manifest.Custom != custom.ID || manifest.providerVersion(spec) != "2.0.1" {
		t.Fatalf("runtime manifest with custom DLL = %+v", manifest)
	}
	launch, err := service.builtinLaunchSpec(ctx, "GIMI", cfg, "", "YuanShen.exe", "", "", true, deployment.provider)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(
		providerTestCache(t, service, "2.0.1"),
		providerLoaderName,
	); launch.LoaderDLL.Path != want ||
		launch.LoaderDLL.SHA256 != hashBytes(loader) {
		t.Fatalf("loader = %+v, want %q with the provider's hash", launch.LoaderDLL, want)
	}
	if pending, err := service.LaunchUpdates(ctx, "GIMI"); err != nil || len(pending) != 0 {
		t.Fatalf("launch updates after deploying the provider runtime = %+v, err = %v", pending, err)
	}
}

func useTestSharedCustomDLL(t *testing.T, service *XXMI) string {
	t.Helper()
	ctx := context.Background()
	source := filepath.Join(t.TempDir(), "d3d11.dll")
	writeTestFile(t, source, testCustomDLLImage("shared"))
	dll, err := service.ImportCustomDLL(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SetSharedCustomDLL(ctx, dll.ID); err != nil {
		t.Fatal(err)
	}
	return dll.ID
}

func TestRestoreOfficialDLLDetachesSharedCustomDLL(t *testing.T) {
	ctx := context.Background()
	image := testCustomDLLImage("2.0.0")
	service, _, _ := newProviderTestService(t, []providerTestRelease{{
		tag: "v2.0.0", data: image, digest: providerTestDigest(image),
		companions: map[string][]byte{
			providerLoaderName: testCustomDLLImage("loader"), providerCompilerName: testCustomDLLImage("compiler"),
		},
	}})
	service.findProcess = noGameProcess
	useTestSharedCustomDLL(t, service)
	folder := filepath.Join(t.TempDir(), "GIMI")
	writeTestFile(t, filepath.Join(folder, "d3dx.ini"), []byte("[Loader]"))
	if err := service.EnableImporter(ctx, "GIMI", folder); err != nil {
		t.Fatal(err)
	}
	cfg, err := service.GetImporterConfig(ctx, "GIMI")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Migoto.UnsafeMode = true
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}

	if _, err := service.RestoreOfficialDLL(ctx, "GIMI"); err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, filepath.Join(folder, customDLLName), string(image))
	// Unsafe mode is also what other user-managed files need, so turning it on again must not bring the DLL back.
	restored, err := service.GetImporterConfig(ctx, "GIMI")
	if err != nil {
		t.Fatal(err)
	}
	restored.Migoto.UnsafeMode = true
	if id, err := service.customDLLID(ctx, restored); err != nil || id != "" {
		t.Fatalf("custom DLL after restoring = %q, err = %v", id, err)
	}
}

func TestMigrateCustomDLLSignedPinsKeepsSignedLibraries(t *testing.T) {
	ctx := context.Background()
	service, _, _ := newProviderTestService(t, nil)
	shared := useTestSharedCustomDLL(t, service)
	save := func(key, provider, pin string) {
		t.Helper()
		cfg, err := DefaultImporterConfig(key, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cfg.Enabled, cfg.LibsProvider, cfg.XXMIVersion = true, provider, VersionPin{Pinned: pin}
		cfg.Migoto.UnsafeMode = true
		if err := service.SaveImporterConfig(ctx, key, cfg); err != nil {
			t.Fatal(err)
		}
	}
	// GIMI launches the shared custom DLL over the signed release its pin names. SRMI is in unsafe mode with no
	// DLL of its own, so the fork's DLL is what it launches.
	save("GIMI", "", "1.3.5")
	save("SRMI", defaultLibsProvider, "1.3.5")
	save("ZZMI", "", "2.0.0-rc.1")

	if err := service.MigrateCustomDLLSignedPins(ctx); err != nil {
		t.Fatal(err)
	}
	gimi, err := service.GetImporterConfig(ctx, "GIMI")
	if err != nil {
		t.Fatal(err)
	}
	if gimi.LibsProvider != signedLibsProvider || gimi.XXMIVersion.Pinned != "1.3.5" || gimi.CustomDLL != shared {
		t.Fatalf("GIMI provider = %q, version = %+v, custom DLL = %q", gimi.LibsProvider, gimi.XXMIVersion,
			gimi.CustomDLL)
	}
	srmi, err := service.GetImporterConfig(ctx, "SRMI")
	if err != nil || srmi.LibsProvider != defaultLibsProvider {
		t.Fatalf("SRMI provider = %q, err = %v", srmi.LibsProvider, err)
	}
	zzmi, err := service.GetImporterConfig(ctx, "ZZMI")
	if err != nil || zzmi.LibsProvider != "" || zzmi.XXMIVersion.Pinned != "2.0.0-rc.1" {
		t.Fatalf("ZZMI provider = %q, version = %+v, err = %v", zzmi.LibsProvider, zzmi.XXMIVersion, err)
	}
}

func TestCheckUpdatesTracksProviderDLL(t *testing.T) {
	ctx := context.Background()
	latest := testCustomDLLImage("0.2.0")
	service, client, downloads := newProviderTestService(t, []providerTestRelease{
		{tag: "v0.2.0", data: latest, digest: providerTestDigest(latest)},
	})
	useSignedSharedProvider(t, client)
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.LibsProvider = true, "myparsleycat"
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	providerStatus := func() UpdateStatus {
		t.Helper()
		statuses, err := service.CheckUpdates(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		index := slices.IndexFunc(statuses, func(status UpdateStatus) bool {
			return status.Package == providerTestPackage
		})
		if index < 0 {
			t.Fatalf("provider status is missing from %+v", statuses)
		}
		return statuses[index]
	}

	status := providerStatus()
	if status.Importer != "GIMI" || status.LatestVersion != "0.2.0" || status.Installed != "" ||
		!status.Available || status.Shared {
		t.Fatalf("status before install = %+v", status)
	}

	// The signed libraries the release deploys over cannot be downloaded here, so nothing is installed.
	var progress []UpdateProgress
	var installing *UpdateInstallState
	service.eventEmit = func(name string, data ...any) {
		if name != "xxmi:update-progress" || len(data) == 0 {
			return
		}
		if event, ok := data[0].(UpdateProgress); ok {
			progress = append(progress, event)
			if event.Stage == "package" {
				installing = service.UpdateInstallState()
			}
		}
	}
	if installed, err := service.InstallUpdates(
		ctx,
		"GIMI",
		[]string{providerTestPackage},
	); err == nil || len(installed) != 0 || downloads.Load() != 0 {
		t.Fatalf("installed = %v, downloads = %d, err = %v", installed, downloads.Load(), err)
	}
	service.eventEmit = nil

	// A failed install still ends its run, or the UI would show it as installing until the next one.
	if len(progress) != 3 || progress[0].Stage != "start" || progress[1].Stage != "package" ||
		progress[2].Stage != "end" || progress[1].Package != providerTestPackage || progress[1].Index != 1 ||
		!slices.Equal(progress[0].Importers, []string{"GIMI"}) ||
		!slices.Equal(progress[0].Packages, []string{providerTestPackage}) ||
		progress[1].Run != progress[0].Run || progress[2].Run != progress[0].Run {
		t.Fatalf("update progress = %+v", progress)
	}
	if installing == nil || installing.Package != providerTestPackage || installing.Index != 1 ||
		!slices.Equal(installing.Packages, []string{providerTestPackage}) {
		t.Fatalf("active installation = %+v", installing)
	}
	if state := service.UpdateInstallState(); state != nil {
		t.Fatalf("failed installation remains active: %+v", state)
	}
	spec, _ := lookupOverlayPackage(providerTestPackage)
	if _, err := service.ensureProviderDLL(ctx, spec, "0.2.0"); err != nil {
		t.Fatal(err)
	}

	// The cached release is deployed by the next launch, so it is not announced again.
	status = providerStatus()
	if status.Installed != "0.2.0" || status.Available {
		t.Fatalf("status after install = %+v", status)
	}

	// An importer without its own choice reports the shared provider's update as shared.
	cfg.LibsProvider = ""
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	statuses, err := service.CheckUpdates(ctx, false)
	if err != nil || slices.ContainsFunc(statuses, func(status UpdateStatus) bool {
		return status.Package == providerTestPackage
	}) {
		t.Fatalf("signed provider reported the fork: %+v, err = %v", statuses, err)
	}
	fork := "myparsleycat"
	if err := client.Settings.Upsert(ctx, sharedLibsProviderKey, &fork); err != nil {
		t.Fatal(err)
	}
	if status := providerStatus(); !status.Shared || status.Available {
		t.Fatalf("shared status = %+v", status)
	}
	if err := service.SkipVersion(ctx, providerTestPackage, "0.2.0"); err != nil {
		t.Fatal(err)
	}
}

func TestCheckUpdatesAppliesPrereleaseSetting(t *testing.T) {
	ctx := t.Context()
	service, client, _ := newProviderTestService(t, []providerTestRelease{
		{tag: "v2.1.0-rc.2", prerelease: true},
		{tag: "v2.1.0-rc.10", prerelease: true},
		{tag: "v2.0.0"},
	})
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = true
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}

	for _, include := range []bool{false, true, false} {
		value := strconv.FormatBool(include)
		if err := client.Settings.Upsert(ctx, "xxmi_include_prereleases", &value); err != nil {
			t.Fatal(err)
		}
		statuses, err := service.CheckUpdates(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		want := "2.0.0"
		if include {
			want = "2.1.0-rc.10"
		}
		index := slices.IndexFunc(
			statuses,
			func(status UpdateStatus) bool { return status.Package == providerTestPackage },
		)
		if index < 0 || statuses[index].LatestVersion != want {
			t.Fatalf("include prereleases = %t, want %s, statuses = %+v", include, want, statuses)
		}
	}
}

func TestCheckUpdatesKeepsDeployedLibraryVersionAfterDownload(t *testing.T) {
	ctx := t.Context()
	latest := testCustomDLLImage("2.0.2")
	service, _, _ := newProviderTestService(t, []providerTestRelease{
		{
			tag: "v2.0.2", data: latest, digest: providerTestDigest(latest),
			companions: map[string][]byte{providerLoaderName: latest, providerCompilerName: latest},
		},
		{tag: "v1.4.5", signed: true},
	})
	deployed := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		key, provider, source, dll string
	}{
		{"WWMI", defaultLibsProvider, providerTestPackage + "@2.0.1", providerTestPackage + "@2.0.1"},
		{"GIMI", signedLibsProvider, "xxmi-libs@1.4.4", ""},
	} {
		cfg, err := DefaultImporterConfig(tc.key, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cfg.Enabled, cfg.LibsProvider = true, tc.provider
		if err := service.SaveImporterConfig(ctx, tc.key, cfg); err != nil {
			t.Fatal(err)
		}
		manifest, err := json.Marshal(runtimeManifest{
			Mode: RuntimeXXMI, Source: tc.source, Provider: tc.dll, DeployedAt: deployed.Format(time.RFC3339),
		})
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(cfg.ImporterFolder, runtimeManifestName), manifest)
	}
	statuses, err := service.CheckUpdates(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	for pkg, version := range map[string]string{providerTestPackage: "2.0.1", "xxmi-libs": "1.4.4"} {
		index := slices.IndexFunc(statuses, func(status UpdateStatus) bool { return status.Package == pkg })
		if index < 0 || statuses[index].DeployedVersion != version || !statuses[index].DeployedAt.Equal(deployed) ||
			!statuses[index].Available {
			t.Fatalf("update for %s from %s missing in %+v", pkg, version, statuses)
		}
	}
	if installed, err := service.InstallUpdates(
		ctx,
		"WWMI",
		[]string{providerTestPackage},
	); err != nil ||
		!slices.Equal(installed, []string{providerTestPackage}) {
		t.Fatalf("installed = %v, err = %v", installed, err)
	}
	statuses, err = service.CheckUpdates(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(statuses, func(status UpdateStatus) bool { return status.Package == providerTestPackage })
	if index < 0 || statuses[index].DeployedVersion != "2.0.1" || statuses[index].Installed != "2.0.2" ||
		statuses[index].Available {
		t.Fatalf("shared download should clear the update without changing the deployed version: %+v", statuses)
	}
}

func TestCheckUpdatesReportsPinSeparatelyWhenItsReleaseIsWithdrawn(t *testing.T) {
	ctx := t.Context()
	service, _, _ := newProviderTestService(t, []providerTestRelease{{tag: "v1.4.4", signed: true}})
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.LibsProvider = true, signedLibsProvider
	cfg.XXMIVersion = VersionPin{Pinned: "1.4.5", Notify: true}
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(cfg.ImporterFolder, runtimeManifestName), []byte(`{
		"mode":"xxmi","source":"xxmi-libs@1.4.3"
	}`))
	statuses, err := service.CheckUpdates(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(statuses, func(status UpdateStatus) bool { return status.Package == "xxmi-libs" })
	if index < 0 {
		t.Fatalf("signed library status is missing: %+v", statuses)
	}
	status := statuses[index]
	if !status.Available || !status.UpdatesPin || !status.DisplayDowngrade() ||
		status.DeployedVersion != "1.4.3" || status.Installed != "1.4.5" || status.LatestVersion != "1.4.4" {
		t.Fatalf("signed library status = %+v", status)
	}
}

func TestProviderReleaseRequiresProvenanceFromAttestedRelease(t *testing.T) {
	ctx := context.Background()
	images := map[string][]byte{}
	for _, version := range []string{
		"1.3.3-nhd.33", "1.3.4-nhd.36", "1.3.4-nhd.37-hotfix", "1.3.4-nhd.38", "1.3.4-nhd.39", "1.3.4-nhd.40",
		"1.3.4-nhd.41",
	} {
		images[version] = testCustomDLLImage(version)
	}
	dxc := testCustomDLLImage("dxc")
	release := func(version string) providerTestRelease {
		return providerTestRelease{
			tag:        "v" + version,
			data:       images[version],
			digest:     providerTestDigest(images[version]),
			companions: map[string][]byte{"dxcompiler.dll": dxc},
		}
	}
	// Releases before the first attested one are refused even when an attestation would verify.
	before, unsupported := release("1.3.3-nhd.33"), release("1.3.4-nhd.36")
	before.unattested = true
	// A version that cannot be ordered against the first attested release is not exempt.
	unordered := release("1.3.4-nhd.37-hotfix")
	unordered.unattested = true
	retagged := release("1.3.4-nhd.41")
	retagged.attestedTag = "v1.3.4-nhd.39"
	filesUnattested, attested, refreshed := release("1.3.4-nhd.38"), release("1.3.4-nhd.39"),
		release("1.3.4-nhd.40")
	filesUnattested.unattestedFiles, refreshed.unattestedFiles = true, true
	service, _, _ := newProviderTestService(t, []providerTestRelease{
		retagged, refreshed, attested, filesUnattested, unordered, unsupported, before,
	})

	releases, err := service.ListReleases(ctx, providerTestPackage)
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, release := range releases {
		listed = append(listed, release.Version)
	}
	slices.Sort(listed)
	if want := []string{
		"1.3.4-nhd.37-hotfix", "1.3.4-nhd.38", "1.3.4-nhd.39", "1.3.4-nhd.40", "1.3.4-nhd.41",
	}; !slices.Equal(listed, want) {
		t.Errorf("listed releases = %v, want %v", listed, want)
	}

	// A cache entry that never looked for its companion libraries fetches them in a refresh, which holds them to
	// the provenance of the release as a download is.
	cached := providerTestCache(t, service, "1.3.4-nhd.40")
	metadata, err := json.Marshal(providerDLLSource{
		Version: "1.3.4-nhd.40", Tag: "v1.3.4-nhd.40", SHA256: hashBytes(images["1.3.4-nhd.40"]),
		Searched: []string{providerININame},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(cached, customDLLName), images["1.3.4-nhd.40"])
	writeTestFile(t, filepath.Join(cached, providerDLLMetadata), metadata)
	err = service.EnsureLibsProvider(ctx, "myparsleycat", "1.3.4-nhd.40")
	if !errors.Is(err, provenance.ErrUnverified) {
		t.Errorf("refresh of unattested companions: err = %v, want unverified", err)
	}
	if _, err := os.Stat(filepath.Join(cached, "dxcompiler.dll")); !os.IsNotExist(err) {
		t.Errorf("refresh cached an unattested companion: stat err = %v", err)
	}

	for _, test := range []struct {
		version string
		want    string
	}{
		{version: "1.3.3-nhd.33", want: "XXMI_PROVIDER_UNATTESTED"},
		{version: "1.3.4-nhd.36", want: "XXMI_PROVIDER_UNATTESTED"},
		{version: "1.3.4-nhd.37-hotfix", want: provenance.ErrUnverified.Error()},
		{version: "1.3.4-nhd.38", want: provenance.ErrUnverified.Error()},
		{version: "1.3.4-nhd.41", want: provenance.ErrUnverified.Error()},
		{version: "1.3.4-nhd.39"},
	} {
		err := service.EnsureLibsProvider(ctx, "myparsleycat", test.version)
		if test.want == "" && err != nil ||
			test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
			t.Errorf("%s: err = %v, want %q", test.version, err, test.want)
		}
		_, statErr := os.Stat(filepath.Join(providerTestCache(t, service, test.version), customDLLName))
		if cached := test.want == ""; cached != (statErr == nil) {
			t.Errorf("%s: cached DLL stat err = %v, want cached = %t", test.version, statErr, cached)
		}
	}
}

func TestProviderReleasePinsSignedLibraries(t *testing.T) {
	ctx := context.Background()
	newest, first, old := testCustomDLLImage("1.3.5-nhd.2"), testCustomDLLImage("1.3.5-nhd.1"),
		testCustomDLLImage("1.3.4-nhd.40")
	// GitHub can list an older release first, as it did with v1.2.2-nhd.9 ahead of v1.2.2-nhd.10.
	service, client, _ := newProviderTestService(t, []providerTestRelease{
		{tag: "v1.3.5-nhd.1", data: first, digest: providerTestDigest(first)},
		{tag: "v1.3.5-nhd.2", data: newest, digest: providerTestDigest(newest)},
		{tag: "v1.3.4-nhd.40", data: old, digest: providerTestDigest(old)},
	})
	for version, signed := range map[string]string{
		"v1.2.2-nhd.1": "1.2.2", "1.2.2": "1.2.2", "1.3.0-rc1": "1.3.0-rc1", "": "",
	} {
		if got := signedLibsVersion(version); got != signed {
			t.Fatalf("signed libraries of %q = %q, want %q", version, got, signed)
		}
	}

	releases, err := service.GetLibsProviderReleases(ctx, "myparsleycat")
	if err != nil || len(releases) != 3 || releases[0].Version != "1.3.5-nhd.2" {
		t.Fatalf("fork releases = %+v, err = %v", releases, err)
	}
	if _, err := service.GetLibsProviderReleases(ctx, "nobody"); err == nil {
		t.Fatal("an unknown provider listed releases")
	}

	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.LibsProvider = true, "myparsleycat"
	for pin, want := range map[string][2]string{
		// A fork release deploys over the signed libraries it was built on.
		"1.3.4-nhd.40": {"1.3.4-nhd.40", "1.3.4"},
		// A signed version stands for the newest fork release built on it.
		"1.3.5": {"1.3.5-nhd.2", "1.3.5"},
		// Following the latest fork release keeps the signed libraries at its base.
		"": {"1.3.5-nhd.2", "1.3.5"},
	} {
		cfg.XXMIVersion = VersionPin{Pinned: pin}
		if pin == "" {
			cfg.XXMIVersion = VersionPin{Follow: "latest"}
		}
		spec, err := service.libsProvider(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		dll, err := service.resolveProviderDLLVersion(ctx, spec, pin, cfg.ImporterFolder)
		if err != nil || dll != want[0] {
			t.Fatalf("fork release for pin %q = %q, err = %v", pin, dll, err)
		}
		if signed, err := service.resolveLibsVersion(ctx, cfg); err != nil || signed != want[1] {
			t.Fatalf("signed libraries for pin %q = %q, err = %v", pin, signed, err)
		}
	}
	cfg.XXMIVersion = VersionPin{Pinned: "1.1.7"}
	if version, err := service.resolveLibsVersion(ctx, cfg); err == nil {
		t.Fatalf("signed libraries without a fork release resolved to %q", version)
	}

	// A pinned fork importer follows only the fork's releases, and its pin holds the update back.
	cfg.XXMIVersion = VersionPin{Pinned: "1.3.4-nhd.40"}
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	statuses, err := service.CheckUpdates(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range statuses {
		switch status.Package {
		case "xxmi-libs":
			t.Fatalf("fork importer follows the signed libraries: %+v", status)
		case providerTestPackage:
			if !status.Pinned || status.Installed != "1.3.4-nhd.40" || status.LatestVersion != "1.3.5-nhd.2" {
				t.Fatalf("pinned fork status = %+v", status)
			}
		}
	}

	sharedVersion := func() string {
		t.Helper()
		stored, err := client.Settings.GetValue(ctx, sharedLibsVersionKey)
		if err != nil {
			t.Fatal(err)
		}
		if stored == nil {
			return ""
		}
		return *stored
	}
	selectProvider := func(pinned, provider string) string {
		t.Helper()
		if err := client.Settings.Upsert(ctx, sharedLibsVersionKey, &pinned); err != nil {
			t.Fatal(err)
		}
		if err := service.SetSharedLibsProvider(ctx, provider); !signedLibsUncached(err) {
			t.Fatal(err)
		}
		return sharedVersion()
	}

	// The shared version moves to the selected provider's release of the same signed libraries.
	if got := selectProvider("1.3.5", "myparsleycat"); got != "1.3.5-nhd.2" {
		t.Fatalf("shared version under the fork = %q", got)
	}
	if _, err := os.Stat(filepath.Join(providerTestCache(t, service, "1.3.5-nhd.2"), customDLLName)); err != nil {
		t.Fatalf("pinned fork release was not cached: %v", err)
	}
	if got := selectProvider("1.3.4-nhd.40", signedLibsProvider); got != "1.3.4" {
		t.Fatalf("shared version under the signed provider = %q", got)
	}
	if got := selectProvider("1.1.7", "myparsleycat"); got != "" {
		t.Fatalf("shared version without a fork release = %q", got)
	}
}

// Fork releases from 2.0.0 on carry no signed version, so a user-provided DLL that follows one deploys over the
// latest signed release, while a signed version pinned under the fork, even one numbered like a fork release, keeps
// naming that signed release.
func TestUnmarkedProviderReleaseNamesLatestSignedLibraries(t *testing.T) {
	ctx := context.Background()
	unmarked, marked := testCustomDLLImage("2.0.0"), testCustomDLLImage("1.3.5-nhd.31")
	service, client, _ := newProviderTestService(t, []providerTestRelease{
		{tag: "v2.0.0", data: unmarked, digest: providerTestDigest(unmarked)},
		{tag: "v1.3.5-nhd.31", data: marked, digest: providerTestDigest(marked)},
	})
	latest := "1.3.1"
	if err := client.XXMIPackages.Upsert(
		ctx,
		db.XXMIPackageRow{Package: "xxmi-libs", LatestVersion: &latest},
	); err != nil {
		t.Fatal(err)
	}
	fork, _ := lookupLibsProvider(defaultLibsProvider)
	signed, _ := lookupLibsProvider(signedLibsProvider)

	for _, tc := range []struct {
		spec          libsProviderSpec
		version, want string
	}{
		{fork, "v2.0.0", "1.3.1"},
		{fork, "1.3.5-nhd.31", "1.3.5"},
		{fork, "1.2.0", "1.2.0"},
		// The fork has no 2.1.0 release, so the pin names the signed one.
		{fork, "2.1.0", "2.1.0"},
		{signed, "2.0.0", "2.0.0"},
	} {
		if got, err := service.signedLibsOf(ctx, tc.spec, tc.version, ""); err != nil || got != tc.want {
			t.Errorf("signed libraries of %s %q = %q, err = %v, want %q", tc.spec.id, tc.version, got, err, tc.want)
		}
	}

	// The deployed signed libraries stay until the latest one is cached.
	folder := t.TempDir()
	writeTestFile(t, filepath.Join(folder, runtimeManifestName),
		fmt.Appendf(nil, `{"mode":%q,"source":"xxmi-libs@1.2.2"}`, RuntimeXXMI))
	if got, err := service.signedLibsOf(ctx, fork, "2.0.0", folder); err != nil || got != "1.2.2" {
		t.Errorf("signed libraries before the latest one is cached = %q, err = %v", got, err)
	}

	for _, tc := range []struct {
		from, to  libsProviderSpec
		pin, want string
	}{
		{fork, signed, "2.0.0", ""},
		{fork, signed, "1.3.5-nhd.31", "1.3.5"},
		{signed, fork, "1.3.5", "1.3.5-nhd.31"},
		{signed, fork, "2.0.0", ""},
		{fork, fork, "2.0.0", "2.0.0"},
	} {
		if got, err := service.providerPin(ctx, tc.from, tc.to, tc.pin); err != nil || got != tc.want {
			t.Errorf(
				"pin %q moved from %s to %s = %q, err = %v, want %q",
				tc.pin,
				tc.from.id,
				tc.to.id,
				got,
				err,
				tc.want,
			)
		}
	}
}

func TestProviderUpdateKeepsPinWithoutSignedLibraries(t *testing.T) {
	ctx := context.Background()
	newer, pinned := testCustomDLLImage("1.3.5-nhd.1"), testCustomDLLImage("1.3.4-nhd.40")
	service, _, downloads := newProviderTestService(t, []providerTestRelease{
		{tag: "v1.3.5-nhd.1", data: newer, digest: providerTestDigest(newer)},
		{tag: "v1.3.4-nhd.40", data: pinned, digest: providerTestDigest(pinned)},
	})
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.LibsProvider = true, "myparsleycat"
	cfg.XXMIVersion = VersionPin{Pinned: "1.3.4-nhd.40", Notify: true}
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}

	// The fake GitHub has no signed 1.3.5 libraries, which the newer fork release deploys over.
	if _, err := service.InstallUpdates(ctx, "GIMI", []string{providerTestPackage}); err == nil {
		t.Fatal("a fork update was installed without its signed libraries")
	}
	saved, err := service.GetImporterConfig(ctx, "GIMI")
	if err != nil || saved.XXMIVersion.Pinned != "1.3.4-nhd.40" || downloads.Load() != 0 {
		t.Fatalf("pin = %q, downloads = %d, err = %v", saved.XXMIVersion.Pinned, downloads.Load(), err)
	}
}

func TestPruneLibsCacheKeepsProviderSignedLibraries(t *testing.T) {
	ctx := context.Background()
	latest := testCustomDLLImage("1.3.5-nhd.1")
	service, client, _ := newProviderTestService(t, []providerTestRelease{
		{tag: "v1.3.5-nhd.1", data: latest, digest: providerTestDigest(latest)},
	})
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.LibsProvider = true, "myparsleycat"
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}

	// The importer still runs the signed 1.2.0 libraries, and the cached fork release moves the next launch
	// to 1.3.5 while the signed releases are already at 1.4.0.
	manifest, err := json.Marshal(runtimeManifest{Mode: RuntimeXXMI, Source: "xxmi-libs@1.2.0"})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(cfg.ImporterFolder, runtimeManifestName), manifest)
	spec, _ := lookupOverlayPackage(providerTestPackage)
	if _, err := service.ensureProviderDLL(ctx, spec, "1.3.5-nhd.1"); err != nil {
		t.Fatal(err)
	}
	signedLatest, forkLatest := "1.4.0", "1.3.5-nhd.1"
	for pkg, version := range map[string]*string{"xxmi-libs": &signedLatest, providerTestPackage: &forkLatest} {
		if err := client.XXMIPackages.Upsert(ctx, db.XXMIPackageRow{Package: pkg, LatestVersion: version}); err != nil {
			t.Fatal(err)
		}
	}
	root, err := service.cacheRoot()
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "packages", "xxmi-libs")
	for _, version := range []string{"1.1.7", "1.2.0", "1.3.5"} {
		if err := os.MkdirAll(filepath.Join(parent, version), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	entries, err := service.ListCachedLibs(ctx)
	want := []CachedLibs{
		{Provider: signedLibsProvider, Version: "1.3.5", Referenced: true, InUse: true},
		{Provider: signedLibsProvider, Version: "1.2.0", Referenced: true},
		{Provider: signedLibsProvider, Version: "1.1.7"},
		{Provider: defaultLibsProvider, Version: forkLatest, Referenced: true, InUse: true},
	}
	if err != nil || !slices.Equal(entries, want) {
		t.Fatalf("cached libraries = %+v, err = %v, want %+v", entries, err, want)
	}
	removed, err := service.PruneLibsCache(ctx)
	if err != nil || !slices.Equal(removed, []string{"1.1.7"}) {
		t.Fatalf("pruned libraries = %v, err = %v", removed, err)
	}
}

func TestSharedProviderSelectionMovesImporterPins(t *testing.T) {
	ctx := context.Background()
	newest, first := testCustomDLLImage("1.3.5-nhd.2"), testCustomDLLImage("1.3.5-nhd.1")
	service, client, _ := newProviderTestService(t, []providerTestRelease{
		{tag: "v1.3.5-nhd.2", data: newest, digest: providerTestDigest(newest)},
		{tag: "v1.3.5-nhd.1", data: first, digest: providerTestDigest(first)},
	})
	useSignedSharedProvider(t, client)
	for key, pin := range map[string]VersionPin{
		"GIMI": {Pinned: "1.3.5", Notify: true},
		"SRMI": {Pinned: "1.1.7"},
	} {
		cfg, err := DefaultImporterConfig(key, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cfg.Mode, cfg.XXMIVersion = RuntimeXXMI, pin
		if err := service.SaveImporterConfig(ctx, key, cfg); err != nil {
			t.Fatal(err)
		}
	}
	pin := func(key string) VersionPin {
		t.Helper()
		cfg, err := service.GetImporterConfig(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.XXMIVersion
	}

	// An importer's own pin moves with the shared provider it follows, like the shared version does.
	if err := service.SetSharedLibsProvider(ctx, "myparsleycat"); !signedLibsUncached(err) {
		t.Fatal(err)
	}
	if got := pin("GIMI"); got != (VersionPin{Pinned: "1.3.5-nhd.2", Notify: true}) {
		t.Fatalf("pin under the fork = %+v", got)
	}
	if got := pin("SRMI"); got != (VersionPin{Follow: "latest"}) {
		t.Fatalf("pin without a fork release = %+v", got)
	}
	if _, err := os.Stat(filepath.Join(providerTestCache(t, service, "1.3.5-nhd.2"), customDLLName)); err != nil {
		t.Fatalf("moved pin's fork release was not cached: %v", err)
	}

	if err := service.SetSharedLibsProvider(ctx, signedLibsProvider); !signedLibsUncached(err) {
		t.Fatal(err)
	}
	if got := pin("GIMI"); got != (VersionPin{Pinned: "1.3.5", Notify: true}) {
		t.Fatalf("pin under the signed provider = %+v", got)
	}
}

func TestSharedLibsVersionNeedsReleaseOfFollowingProviders(t *testing.T) {
	ctx := context.Background()
	latest, tampered := testCustomDLLImage("1.3.5-nhd.1"), testCustomDLLImage("1.3.5-nhd.2")
	service, client, _ := newProviderTestService(t, []providerTestRelease{
		{tag: "v1.3.5-nhd.2", data: tampered, digest: providerTestDigest([]byte("other"))},
		{tag: "v1.3.5-nhd.1", data: latest, digest: providerTestDigest(latest)},
		{tag: "v1.3.5", signed: true}, {tag: "v1.1.7", signed: true},
	})
	useSignedSharedProvider(t, client)
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.Mode, cfg.LibsProvider = true, RuntimeXXMI, "myparsleycat"
	cfg.XXMIVersion = VersionPin{Follow: followShared}
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}

	// The shared provider is the signed one, but the importer deploys the fork over the shared version. A release
	// that is not listed is refused whichever provider lacks it, before anything is downloaded.
	for _, tc := range []struct{ version, lacking string }{
		{"1.1.7", providerTestPackage},
		{"1.3.5-nhd.99", providerTestPackage},
		{"1.3.6-nhd.1", "xxmi-libs"},
	} {
		err = service.SetSharedLibsVersion(ctx, tc.version)
		if err == nil || errors.Is(err, ErrLibsNotCached) ||
			!strings.Contains(err.Error(), tc.lacking+" has no release") {
			t.Fatalf("shared version %s: err = %v, want no release of %s", tc.version, err, tc.lacking)
		}
	}
	if stored, err := client.Settings.GetValue(ctx, sharedLibsVersionKey); err != nil || stored != nil {
		t.Fatalf("rejected shared version was stored: %v, err = %v", stored, err)
	}
	if err := service.SetImporterVersions(ctx, "GIMI", ImporterVersions{
		XXMI: &VersionPin{Pinned: "1.3.5-nhd.99"},
	}); err == nil || errors.Is(err, ErrLibsNotCached) {
		t.Fatalf("importer pin to an unlisted release: err = %v", err)
	}
	if cfg, err := service.GetImporterConfig(ctx, "GIMI"); err != nil || cfg.XXMIVersion.Pinned != "" {
		t.Fatalf("importer pin after a refused release = %+v, err = %v", cfg.XXMIVersion, err)
	}

	// A release that exists but cannot be cached is still selected.
	if err := service.SetSharedLibsVersion(ctx, "1.3.5-nhd.2"); !errors.Is(err, ErrLibsNotCached) ||
		!strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("shared version with an uncached release: err = %v", err)
	}
	if stored, err := client.Settings.GetValue(ctx, sharedLibsVersionKey); err != nil || stored == nil ||
		*stored != "1.3.5-nhd.2" {
		t.Fatalf("stored shared version = %v, err = %v", stored, err)
	}
	failure, err := service.SelectedLibsDownloadFailure(ctx, "GIMI")
	if err != nil || failure == nil || failure.Release != providerTestPackage+"@1.3.5-nhd.2" {
		t.Fatalf("download failure of the selection = %+v, err = %v", failure, err)
	}

	// The failure belongs to the release, so it goes with a selection of another one, and a download of the
	// selection takes the release selected now. The signed releases are only listed, so 1.3.5 always fails.
	const signed = "xxmi-libs@1.3.5"
	if err := service.SetSharedLibsVersion(ctx, "1.3.5-nhd.1"); !errors.Is(err, ErrLibsNotCached) {
		t.Fatalf("shared version 1.3.5-nhd.1: err = %v", err)
	}
	if failure, err := service.SelectedLibsDownloadFailure(ctx, "GIMI"); err != nil || failure == nil ||
		failure.Release != signed {
		t.Fatalf("download failure after selecting another release = %+v, err = %v", failure, err)
	}
	cache := providerTestCache(t, service, "1.3.5-nhd.1")
	if err := os.RemoveAll(cache); err != nil {
		t.Fatal(err)
	}
	if err := service.DownloadSelectedLibs(ctx, "GIMI"); !errors.Is(err, ErrLibsNotCached) ||
		!strings.Contains(err.Error(), signed) {
		t.Fatalf("download of the selection: err = %v, want %v for %s", err, ErrLibsNotCached, signed)
	}
	if _, err := os.Stat(cache); err != nil {
		t.Fatalf("selected release was not downloaded: %v", err)
	}

	// An importer pin caches the provider release it deploys before the save tells the mod runtimes.
	if err := os.RemoveAll(cache); err != nil {
		t.Fatal(err)
	}
	var cachedWhenTold []bool
	service.UseDLLChanged(func(context.Context, string) {
		_, err := os.Stat(cache)
		cachedWhenTold = append(cachedWhenTold, err == nil)
	})
	if err := service.SetImporterVersions(ctx, "GIMI", ImporterVersions{
		XXMI: &VersionPin{Pinned: "1.3.5-nhd.1"},
	}); !errors.Is(err, ErrLibsNotCached) {
		t.Fatalf("importer pin to 1.3.5-nhd.1: err = %v", err)
	}
	if len(cachedWhenTold) == 0 || slices.Contains(cachedWhenTold, false) {
		t.Fatalf("release cached when the mod runtimes were told: %v", cachedWhenTold)
	}
}

func TestCheckUpdatesComparesSignedLibrariesOfProviderPin(t *testing.T) {
	ctx := context.Background()
	service, client, _ := newProviderTestService(t, nil)
	useSignedSharedProvider(t, client)
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.Mode = true, RuntimeXXMI
	cfg.XXMIVersion = VersionPin{Pinned: "1.2.2-nhd.1", Notify: true}
	if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
		t.Fatal(err)
	}
	latest := "1.2.2"
	if err := client.XXMIPackages.Upsert(ctx, db.XXMIPackageRow{
		Package: "xxmi-libs", LatestVersion: &latest, UpdateCheckTime: time.Now().Unix(),
	}); err != nil {
		t.Fatal(err)
	}

	// A pin left from the fork deploys the signed 1.2.2 libraries under the signed provider.
	statuses, err := service.CheckUpdates(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(statuses, func(status UpdateStatus) bool { return status.Package == "xxmi-libs" })
	if index < 0 || statuses[index].Installed != "1.2.2" || statuses[index].Available {
		t.Fatalf("statuses = %+v", statuses)
	}
}

func TestProviderINIIsCachedWithVerifiedDLL(t *testing.T) {
	ctx := context.Background()
	image, ini := testCustomDLLImage("0.2.0"), []byte("[System]\nfork_option = 1\n")
	spec, _ := lookupOverlayPackage(providerTestPackage)
	cachedINI := func(t *testing.T, service *XXMI) ([]byte, error) {
		t.Helper()
		root, err := service.cacheRoot()
		if err != nil {
			t.Fatal(err)
		}
		release, err := service.verifiedProviderRelease(ctx, root, spec, "0.2.0", trustStored)
		if err != nil {
			return nil, err
		}
		return release.files[providerININame], nil
	}

	t.Run("verified download", func(t *testing.T) {
		service, _, _ := newProviderTestService(t, []providerTestRelease{
			{
				tag:       "v0.2.0",
				data:      image,
				digest:    providerTestDigest(image),
				ini:       ini,
				iniDigest: providerTestDigest(ini),
			},
		})
		if _, err := service.ensureProviderDLL(ctx, spec, "0.2.0"); err != nil {
			t.Fatal(err)
		}
		if got, err := cachedINI(t, service); err != nil || !bytes.Equal(got, ini) {
			t.Fatalf("cached d3dx.ini = %q, err = %v", got, err)
		}

		// A rewritten file could make the DLL load anything, so it is not merged.
		writeTestFile(
			t,
			filepath.Join(providerTestCache(t, service, "0.2.0"), providerININame),
			[]byte("[System]\nproxy_d3d11 = evil.dll\n"),
		)
		if got, err := cachedINI(t, service); err == nil {
			t.Fatalf("rewritten d3dx.ini was accepted: %q", got)
		}

		// The next deployment fetches a rewritten or missing file again instead of leaving its options out.
		for _, damage := range []func() error{
			func() error { return nil },
			func() error { return os.Remove(filepath.Join(providerTestCache(t, service, "0.2.0"), providerININame)) },
		} {
			if err := damage(); err != nil {
				t.Fatal(err)
			}
			if _, err := service.ensureProviderDLL(ctx, spec, "0.2.0"); err != nil {
				t.Fatal(err)
			}
			if got, err := cachedINI(t, service); err != nil || !bytes.Equal(got, ini) {
				t.Fatalf("repaired d3dx.ini = %q, err = %v", got, err)
			}
		}
	})

	t.Run("release without one", func(t *testing.T) {
		service, _, downloads := newProviderTestService(t, []providerTestRelease{
			{tag: "v0.2.0", data: image, digest: providerTestDigest(image)},
		})
		for range 2 {
			if _, err := service.ensureProviderDLL(ctx, spec, "0.2.0"); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := cachedINI(t, service); err != nil || got != nil || downloads.Load() != 1 {
			t.Fatalf("d3dx.ini = %q, err = %v, downloads = %d", got, err, downloads.Load())
		}
	})

	t.Run("entry cached before the lookup", func(t *testing.T) {
		service, _, downloads := newProviderTestService(t, []providerTestRelease{
			{
				tag:       "v0.2.0",
				data:      image,
				digest:    providerTestDigest(image),
				ini:       ini,
				iniDigest: providerTestDigest(ini),
			},
		})
		if _, err := service.ensureProviderDLL(ctx, spec, "0.2.0"); err != nil {
			t.Fatal(err)
		}
		folder := providerTestCache(t, service, "0.2.0")
		metadata, err := json.Marshal(providerDLLSource{Version: "0.2.0", Tag: "v0.2.0", SHA256: hashBytes(image)})
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(folder, providerDLLMetadata), metadata)
		if err := os.Remove(filepath.Join(folder, providerININame)); err != nil {
			t.Fatal(err)
		}

		if _, err := service.ensureProviderDLL(ctx, spec, "0.2.0"); err != nil || downloads.Load() != 3 {
			t.Fatalf("refresh downloaded %d files, err = %v", downloads.Load(), err)
		}
		if got, err := cachedINI(t, service); err != nil || !bytes.Equal(got, ini) {
			t.Fatalf("refreshed d3dx.ini = %q, err = %v", got, err)
		}
		if _, err := service.ensureProviderDLL(ctx, spec, "0.2.0"); err != nil || downloads.Load() != 3 {
			t.Fatalf("checked entry downloaded %d files, err = %v", downloads.Load(), err)
		}
	})

	t.Run("refresh blocked by an open file", func(t *testing.T) {
		service, _, _ := newProviderTestService(t, []providerTestRelease{
			{
				tag:       "v0.2.0",
				data:      image,
				digest:    providerTestDigest(image),
				ini:       ini,
				iniDigest: providerTestDigest(ini),
			},
		})
		if _, err := service.ensureProviderDLL(ctx, spec, "0.2.0"); err != nil {
			t.Fatal(err)
		}
		folder := providerTestCache(t, service, "0.2.0")
		metadata, err := json.Marshal(providerDLLSource{
			Version:  "0.2.0",
			Tag:      "v0.2.0",
			SHA256:   hashBytes(image),
			Searched: append(slices.Clone(spec.legacyCompanions), providerDependenciesName),
		})
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(folder, providerDLLMetadata), metadata)

		// Another process reading the entry does not share it for deletion.
		name, err := syscall.UTF16PtrFromString(filepath.Join(folder, providerDLLMetadata))
		if err != nil {
			t.Fatal(err)
		}
		handle, err := syscall.CreateFile(
			name, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil, syscall.OPEN_EXISTING,
			syscall.FILE_ATTRIBUTE_NORMAL, 0,
		)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = syscall.CloseHandle(handle) }()

		if _, err := service.ensureProviderDLL(ctx, spec, "0.2.0"); err != nil {
			t.Fatal(err)
		}
		if !service.verifiedProviderDLL(ctx, spec, "0.2.0") {
			t.Fatal("failed refresh lost the verified DLL")
		}
	})

	t.Run("unverifiable", func(t *testing.T) {
		for name, digest := range map[string]string{"no digest": "", "digest mismatch": providerTestDigest(image)} {
			service, _, _ := newProviderTestService(t, []providerTestRelease{
				{tag: "v0.2.0", data: image, digest: providerTestDigest(image), ini: ini, iniDigest: digest},
			})
			if _, err := service.ensureProviderDLL(ctx, spec, "0.2.0"); err == nil {
				t.Fatalf("%s: release was cached", name)
			}
			if _, err := os.Stat(providerTestCache(t, service, "0.2.0")); !os.IsNotExist(err) {
				t.Fatalf("%s: rejected release left a cache entry: %v", name, err)
			}
		}
	})
}

func TestLibraryDownloadProgressWaitsForSuccess(t *testing.T) {
	for _, pkg := range []string{"xxmi-libs", providerTestPackage} {
		t.Run(pkg, func(t *testing.T) {
			service := &XXMI{}
			var completed int
			service.eventEmit = func(name string, values ...any) {
				if name != "xxmi:package-progress" {
					return
				}
				event := values[0].(map[string]any)
				if event["stage"] == "download" && event["downloaded"] == event["total"] {
					completed++
				}
			}
			report, finish := service.packageDownloadProgress(t.Context(), pkg, "2.0.0")
			report(0, 100)
			report(100, 100)

			// The response can fail after the final bytes, before EOF.
			report(0, 100)
			report(100, 100)
			if completed != 0 {
				t.Errorf("reported 100%% before the retry succeeded")
			}
			finish(nil)
			if completed != 1 {
				t.Errorf("received %d completion updates, want 1", completed)
			}
		})
	}
}

func TestProviderRefreshReportsDisappearingVerificationFiles(t *testing.T) {
	for _, name := range []string{providerDLLMetadata, providerAttestationName} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			const version = "1.3.5-nhd.17"
			dll := testCustomDLLImage(version)
			ini := []byte("[Loader]\n")
			service, _, _ := newProviderTestService(t, []providerTestRelease{
				{
					tag:       "v" + version,
					data:      dll,
					digest:    providerTestDigest(dll),
					ini:       ini,
					iniDigest: providerTestDigest(ini),
				},
			})
			spec, _ := lookupOverlayPackage(providerTestPackage)
			release, err := service.ensureProviderDLL(ctx, spec, version)
			if err != nil {
				t.Fatal(err)
			}
			written, err := service.refreshProviderFiles(ctx, release, []string{providerININame})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(release.folder, name)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			root, err := service.cacheRoot()
			if err != nil {
				t.Fatal(err)
			}
			if _, err = service.verifiedProviderRelease(ctx, root, spec, version, trustStored); err == nil {
				t.Fatal("verification passed after removing a required file")
			}
			err = providerVerificationError(err, release.folder, written)
			if !IsFileBlock(err) || FileBlockPath(err) != path {
				t.Fatalf("missing written file %s was reported as %v", path, err)
			}
		})
	}
}

func TestProviderCompanionsAreCachedWithVerifiedDLL(t *testing.T) {
	ctx := context.Background()
	const version = "1.3.4-nhd.40"
	image, dxc, dxil := testCustomDLLImage(version), testCustomDLLImage("dxc"), testCustomDLLImage("dxil")
	spec, _ := lookupOverlayPackage(providerTestPackage)
	release := providerTestRelease{
		tag: "v" + version, data: image, digest: providerTestDigest(image),
		companions: map[string][]byte{"dxcompiler.dll": dxc, "dxil.dll": dxil},
	}
	cfg := ImporterConfig{Mode: RuntimeXXMI, LibsProvider: "myparsleycat", ImporterFolder: t.TempDir()}

	t.Run("verified download", func(t *testing.T) {
		service, _, downloads := newProviderTestService(t, []providerTestRelease{release})
		provider, err := service.providerRuntimeRelease(ctx, cfg)
		if err != nil || !bytes.Equal(provider.companionFiles()["dxcompiler.dll"], dxc) ||
			!bytes.Equal(provider.companionFiles()["dxil.dll"], dxil) || downloads.Load() != 3 {
			t.Fatalf("provider = %+v, downloads = %d, err = %v", provider, downloads.Load(), err)
		}

		// The game loads the library, so a rewritten one is fetched again instead of deployed.
		cached := filepath.Join(providerTestCache(t, service, version), "dxcompiler.dll")
		writeTestFile(t, cached, testCustomDLLImage("evil"))
		provider, err = service.providerRuntimeRelease(ctx, cfg)
		if err != nil || !bytes.Equal(provider.companionFiles()["dxcompiler.dll"], dxc) {
			t.Fatalf("repaired provider = %+v, err = %v", provider, err)
		}
	})

	t.Run("entry cached before the lookup", func(t *testing.T) {
		service, _, _ := newProviderTestService(t, []providerTestRelease{release})
		companionsSize := int64(len(dxc) + len(dxil))
		fullSize := int64(len(image)) + companionsSize
		wantTotal := fullSize
		var totals []int64
		var last int64
		service.eventEmit = func(name string, values ...any) {
			if name != "xxmi:package-progress" {
				return
			}
			event := values[0].(map[string]any)
			switch event["stage"] {
			case "download":
				done := event["downloaded"].(int64)
				if done < last || event["total"] != wantTotal {
					t.Errorf("progress after %d bytes = %v", last, event)
				}
				last = done
			case "downloaded":
				totals = append(totals, last)
				last = 0
			}
		}
		if _, err := service.ensureProviderDLL(ctx, spec, version); err != nil {
			t.Fatal(err)
		}
		folder := providerTestCache(t, service, version)
		metadata, err := json.Marshal(providerDLLSource{
			Version: version, Tag: "v" + version, SHA256: hashBytes(image), Searched: []string{providerININame},
		})
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(folder, providerDLLMetadata), metadata)
		for _, name := range spec.legacyCompanions {
			if err := os.Remove(filepath.Join(folder, name)); err != nil {
				t.Fatal(err)
			}
		}

		wantTotal = companionsSize
		provider, err := service.providerRuntimeRelease(ctx, cfg)
		if err != nil || len(provider.companionFiles()) != 2 {
			t.Fatalf("refreshed provider = %+v, err = %v", provider, err)
		}
		if want := []int64{fullSize, companionsSize}; !slices.Equal(totals, want) {
			t.Fatalf("completed downloads = %v, want %v", totals, want)
		}
	})

	// seedEntry caches a release the way a build that did not look for companion libraries or keep the build
	// provenance left it, with the metadata that build wrote.
	seedEntry := func(t *testing.T, service *XXMI, version string, iniChecked bool) {
		t.Helper()
		folder := providerTestCache(t, service, version)
		metadata, err := json.Marshal(map[string]any{
			"version": version, "tag": "v" + version, "sha256": hashBytes(image), "iniChecked": iniChecked,
		})
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(folder, customDLLName), image)
		writeTestFile(t, filepath.Join(folder, providerDLLMetadata), metadata)
	}

	t.Run("lookup that fails", func(t *testing.T) {
		mismatch := release
		mismatch.companionDigest = providerTestDigest(image)
		service, _, _ := newProviderTestService(t, []providerTestRelease{mismatch})
		seedEntry(t, service, version, true)

		// An entry cached without its libraries is not deployed as a release that ships none.
		if provider, err := service.providerRuntimeRelease(ctx, cfg); err == nil {
			t.Fatalf("provider without its companion libraries = %+v", provider)
		}
		if !service.verifiedProviderDLL(ctx, spec, version) {
			t.Fatal("failed refresh lost the verified DLL")
		}
	})

	t.Run("lookup with an unverifiable d3dx.ini", func(t *testing.T) {
		badINI := release
		badINI.ini, badINI.iniDigest = []byte("[System]"), providerTestDigest(image)
		service, _, downloads := newProviderTestService(t, []providerTestRelease{badINI})
		seedEntry(t, service, version, false)

		// The d3dx.ini only adds options, so losing it does not hold back the libraries the DLL needs.
		provider, err := service.providerRuntimeRelease(ctx, cfg)
		if err != nil || len(provider.companionFiles()) != 2 {
			t.Fatalf("provider = %+v, err = %v", provider, err)
		}

		// The entry stays marked as never searched, so the next launch looks for the d3dx.ini again. The
		// libraries it already verified are not downloaded with it.
		before := downloads.Load()
		if _, err := service.ensureProviderDLL(ctx, spec, version); err != nil || downloads.Load() != before+1 {
			t.Fatalf("retry downloaded %d files, want the d3dx.ini alone, err = %v", downloads.Load()-before, err)
		}
		provider, err = service.providerRuntimeRelease(ctx, cfg)
		if err != nil || len(provider.companionFiles()) != 2 {
			t.Fatalf("provider after the retry = %+v, err = %v", provider, err)
		}
	})

	t.Run("entry flagged by an earlier build", func(t *testing.T) {
		service, _, downloads := newProviderTestService(t, []providerTestRelease{release})
		if _, err := service.ensureProviderDLL(ctx, spec, version); err != nil {
			t.Fatal(err)
		}
		metadata, err := json.Marshal(map[string]any{
			"version": version, "tag": "v" + version, "sha256": hashBytes(image), "iniChecked": true,
			"companionsChecked": true,
		})
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(providerTestCache(t, service, version), providerDLLMetadata), metadata)

		// The libraries that build verified stay as cached. Only the dependency manifest it never looked for is
		// searched for, and this release ships none.
		before := downloads.Load()
		if _, err := service.ensureProviderDLL(ctx, spec, version); err != nil || downloads.Load() != before {
			t.Fatalf("flagged entry downloaded %d files, err = %v", downloads.Load()-before, err)
		}
	})

	t.Run("entry cached before the dependency manifest", func(t *testing.T) {
		extra := testCustomDLLImage("extra")
		manifest := providerTestManifest("dxcompiler.dll", "dxil.dll", "extra.dll")
		shipped := release
		shipped.companions = map[string][]byte{
			"dxcompiler.dll": dxc, "dxil.dll": dxil, "extra.dll": extra, providerDependenciesName: manifest,
		}
		service, _, downloads := newProviderTestService(t, []providerTestRelease{shipped})
		if _, err := service.ensureProviderDLL(ctx, spec, version); err != nil {
			t.Fatal(err)
		}

		// A build that did not read the manifest cached the libraries it knew of and nothing else, at a time the
		// release did not ship dxil.dll yet.
		folder := providerTestCache(t, service, version)
		metadata, err := json.Marshal(providerDLLSource{
			Version:  version,
			Tag:      "v" + version,
			SHA256:   hashBytes(image),
			Searched: []string{providerININame, "dxcompiler.dll", "dxil.dll"},
		})
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(folder, providerDLLMetadata), metadata)
		for _, name := range []string{"dxil.dll", "extra.dll", providerDependenciesName} {
			if err := os.Remove(filepath.Join(folder, name)); err != nil {
				t.Fatal(err)
			}
		}

		// The entry is searched for the manifest and the libraries it requires, and the verified one is kept.
		before := downloads.Load()
		if _, err := service.ensureProviderDLL(ctx, spec, version); err != nil || downloads.Load() != before+3 {
			t.Fatalf("refresh downloaded %d files, want the manifest and two libraries, err = %v",
				downloads.Load()-before, err)
		}

		// A listed library that is missing from the cache is fetched again as well.
		if err := os.Remove(filepath.Join(folder, "dxil.dll")); err != nil {
			t.Fatal(err)
		}
		before = downloads.Load()
		if _, err := service.ensureProviderDLL(ctx, spec, version); err != nil || downloads.Load() != before+1 {
			t.Fatalf("refresh downloaded %d files, want dxil.dll alone, err = %v", downloads.Load()-before, err)
		}
		root, err := service.cacheRoot()
		if err != nil {
			t.Fatal(err)
		}
		provider, err := service.verifiedProviderRelease(ctx, root, spec, version, trustStored)
		if err != nil {
			t.Fatal(err)
		}
		if companions := provider.companionFiles(); !bytes.Equal(companions["extra.dll"], extra) ||
			len(companions) != 3 {
			t.Fatalf("companions = %v", slices.Collect(maps.Keys(companions)))
		}
	})

	t.Run("manifest lookup that fails", func(t *testing.T) {
		// legacyEntry caches a release the way a build that did not read the manifest left it, complete with
		// the two libraries it knew of.
		legacyEntry := func(t *testing.T, service *XXMI) {
			t.Helper()
			folder := providerTestCache(t, service, version)
			metadata, err := json.Marshal(map[string]any{
				"version": version, "tag": "v" + version, "sha256": hashBytes(image), "iniChecked": true,
				"companionsChecked": true,
			})
			if err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, filepath.Join(folder, customDLLName), image)
			writeTestFile(t, filepath.Join(folder, "dxcompiler.dll"), dxc)
			writeTestFile(t, filepath.Join(folder, "dxil.dll"), dxil)
			writeTestFile(t, filepath.Join(folder, providerDLLMetadata), metadata)
			writeTestFile(t, filepath.Join(folder, providerAttestationName), providerTestAttestation(
				image, "v"+version, map[string][]byte{"dxcompiler.dll": dxc, "dxil.dll": dxil},
			))
		}

		// With the release out of reach, the entry keeps launching with the libraries it has.
		service, _, _ := newProviderTestService(t, nil)
		legacyEntry(t, service)
		if _, err := service.ensureProviderDLL(ctx, spec, version); err != nil {
			t.Fatalf("unreachable manifest blocked a complete entry: %v", err)
		}
		root, err := service.cacheRoot()
		if err != nil {
			t.Fatal(err)
		}
		if provider, err := service.verifiedProviderRelease(ctx, root, spec, version, trustStored); err != nil ||
			len(provider.companionFiles()) != 2 {
			t.Fatalf("provider = %+v, err = %v", provider, err)
		}

		// A release whose manifest names a file it does not ship is unusable all the same.
		broken := release
		broken.companions = map[string][]byte{
			"dxcompiler.dll": dxc, "dxil.dll": dxil,
			providerDependenciesName: providerTestManifest("dxcompiler.dll", "SPIRV-Tools-shared.dll"),
		}
		service, _, _ = newProviderTestService(t, []providerTestRelease{broken})
		legacyEntry(t, service)
		if _, err := service.ensureProviderDLL(ctx, spec, version); err == nil {
			t.Fatal("entry of a release with an unusable manifest was kept")
		}
	})

	t.Run("entry cached before its provenance", func(t *testing.T) {
		service, _, downloads := newProviderTestService(t, []providerTestRelease{release})
		if _, err := service.ensureProviderDLL(ctx, spec, version); err != nil {
			t.Fatal(err)
		}
		folder := providerTestCache(t, service, version)
		metadata, err := json.Marshal(providerDLLSource{
			Version: version, Tag: "v" + version, SHA256: hashBytes(image),
			Searched: []string{providerININame, providerDependenciesName, "dxcompiler.dll", "dxil.dll"},
		})
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(folder, providerDLLMetadata), metadata)
		removeAttestation := func() {
			t.Helper()
			if err := os.Remove(filepath.Join(folder, providerAttestationName)); err != nil {
				t.Fatal(err)
			}
		}

		// The provenance is fetched for the cached files, which stay.
		removeAttestation()
		before := downloads.Load()
		if _, err := service.ensureProviderDLL(ctx, spec, version); err != nil || downloads.Load() != before {
			t.Fatalf("entry without provenance downloaded %d files, err = %v", downloads.Load()-before, err)
		}
		if !service.verifiedProviderDLL(ctx, spec, version) {
			t.Fatal("fetched provenance was not stored with the entry")
		}

		// Cached files the provenance does not attest are downloaded again.
		removeAttestation()
		writeTestFile(t, filepath.Join(folder, "dxil.dll"), testCustomDLLImage("evil"))
		before = downloads.Load()
		provider, err := service.providerRuntimeRelease(ctx, cfg)
		if err != nil || !bytes.Equal(provider.companionFiles()["dxil.dll"], dxil) || downloads.Load() != before+3 {
			t.Fatalf("provider = %+v, downloaded %d files, err = %v", provider, downloads.Load()-before, err)
		}
	})

	t.Run("repair downloads a verified entry again", func(t *testing.T) {
		service, _, downloads := newProviderTestService(t, []providerTestRelease{release})
		if _, err := service.ensureProviderDLL(ctx, spec, version); err != nil {
			t.Fatal(err)
		}
		before := downloads.Load()
		source, err := service.redownloadProviderRelease(ctx, cfg)
		if err != nil || source != providerTestPackage+"@"+version || downloads.Load() != before+3 {
			t.Fatalf("source = %q, downloaded %d files, err = %v", source, downloads.Load()-before, err)
		}
		if provider, err := service.providerRuntimeRelease(
			ctx,
			cfg,
		); err != nil ||
			len(provider.companionFiles()) != 2 {
			t.Fatalf("provider after the repair = %+v, err = %v", provider, err)
		}

		// A repair that cannot download the release again leaves the verified entry, which still deploys.
		saved, err := DefaultImporterConfig("GIMI", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		saved.Mode, saved.LibsProvider = RuntimeXXMI, "myparsleycat"
		if err := service.SaveImporterConfig(ctx, "GIMI", saved); err != nil {
			t.Fatal(err)
		}
		service.verifyProvenance = func(
			context.Context, provenanceClaim, []json.RawMessage, trustSource,
		) (json.RawMessage, error) {
			return nil, provenance.ErrUnverified
		}
		if _, err := service.redownloadProviderRelease(ctx, saved); err == nil {
			t.Fatal("release without provenance was downloaded again")
		}
		if failure, err := service.SelectedLibsDownloadFailure(ctx, "GIMI"); err != nil || failure != nil {
			t.Fatalf("download failure after a failed repair = %+v, err = %v", failure, err)
		}
	})

	t.Run("unverifiable", func(t *testing.T) {
		mismatch, text := release, release
		mismatch.companionDigest = providerTestDigest(image)
		text.companions = map[string][]byte{"dxil.dll": []byte("plain text")}
		for name, release := range map[string]providerTestRelease{"digest mismatch": mismatch, "not a DLL": text} {
			service, _, _ := newProviderTestService(t, []providerTestRelease{release})
			if _, err := service.ensureProviderDLL(ctx, spec, version); err == nil {
				t.Fatalf("%s: release was cached", name)
			}
			if _, err := os.Stat(providerTestCache(t, service, version)); !os.IsNotExist(err) {
				t.Fatalf("%s: rejected release left a cache entry: %v", name, err)
			}
		}
	})
}

func providerTestManifest(names ...string) []byte {
	files := make([]map[string]any, 0, len(names))
	for _, name := range names {
		files = append(files, map[string]any{"name": name, "for": []string{"dx12"}, "purpose": "test"})
	}
	data, err := json.Marshal(map[string]any{"schema": 1, "files": files})
	if err != nil {
		panic(err)
	}
	return data
}

func TestProviderDependencyManifestRules(t *testing.T) {
	t.Parallel()
	spec, _ := lookupOverlayPackage(providerTestPackage)
	tooMany := make([]string, providerDependenciesMaxFiles+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("lib%d.dll", i)
	}
	oversized := fmt.Appendf(
		nil,
		`{"schema":1,"files":[],"pad":%q}`,
		strings.Repeat("x", providerDependenciesSizeLimit),
	)

	accepted := map[string]struct {
		manifest []byte
		want     []string
		listed   bool
	}{
		"listed": {
			manifest: providerTestManifest("dxcompiler.dll", "SPIRV-Tools-shared.dll"),
			want:     []string{"dxcompiler.dll", "SPIRV-Tools-shared.dll"}, listed: true,
		},
		"unknown fields": {
			manifest: []byte(
				`{"schema":1,"extra":{},"files":[{"name":"a_b-1.dll","for":["vulkan","metal"],"size":3}]}`,
			),
			want:   []string{"a_b-1.dll"},
			listed: true,
		},
		"nothing listed": {manifest: []byte(`{"schema":1,"files":[]}`), want: nil, listed: true},
		"no manifest":    {manifest: nil, want: spec.legacyCompanions},
		"newer schema":   {manifest: []byte(`{"schema":2,"files":"elsewhere"}`), want: spec.legacyCompanions},
	}
	for name, tc := range accepted {
		names, listed, err := spec.dependencies(tc.manifest)
		if err != nil || listed != tc.listed || !slices.Equal(names, tc.want) {
			t.Errorf("%s: names = %v, listed = %t, err = %v", name, names, listed, err)
		}
	}

	refused := map[string][]byte{
		"not JSON":          []byte("dxil.dll"),
		"no schema":         []byte(`{"files":[]}`),
		"older schema":      []byte(`{"schema":0,"files":[]}`),
		"no files":          []byte(`{"schema":1}`),
		"files not a list":  []byte(`{"schema":1,"files":{"name":"a.dll"}}`),
		"oversized":         oversized,
		"too many":          providerTestManifest(tooMany...),
		"folder":            providerTestManifest("sub/a.dll"),
		"parent":            providerTestManifest(`..\a.dll`),
		"absolute":          providerTestManifest(`C:\Windows\a.dll`),
		"not a library":     providerTestManifest("a.exe"),
		"upper extension":   providerTestManifest("a.DLL"),
		"leading dot":       providerTestManifest(".a.dll"),
		"empty":             providerTestManifest(""),
		"device":            providerTestManifest("NUL.dll"),
		"provider DLL":      providerTestManifest("D3D11.dll"),
		"signed compiler":   providerTestManifest("d3dcompiler_47.dll"),
		"duplicate":         providerTestManifest("dxil.dll", "DXIL.dll"),
		"duplicate exactly": providerTestManifest("dxil.dll", "dxil.dll"),
	}
	for name, manifest := range refused {
		if names, _, err := spec.dependencies(manifest); err == nil {
			t.Errorf("%s: manifest was accepted with %v", name, names)
		}
	}
}

func TestProviderDependencyManifestDecidesDeployedLibraries(t *testing.T) {
	ctx := context.Background()
	spec, _ := lookupOverlayPackage(providerTestPackage)
	dxc, spirv := testCustomDLLImage("dxc"), testCustomDLLImage("spirv")
	release := func(version string, companions map[string][]byte) providerTestRelease {
		image := testCustomDLLImage(version)
		return providerTestRelease{
			tag: "v" + version, data: image, digest: providerTestDigest(image), companions: companions,
		}
	}
	t.Run("library a later release drops", func(t *testing.T) {
		service, _, _ := newProviderTestService(t, []providerTestRelease{
			release("1.3.4-nhd.43", map[string][]byte{
				"dxcompiler.dll": dxc, providerDependenciesName: providerTestManifest("dxcompiler.dll"),
			}),
			release("1.3.4-nhd.42", map[string][]byte{
				"dxcompiler.dll": dxc, "SPIRV-Tools-shared.dll": spirv,
				providerDependenciesName: providerTestManifest("dxcompiler.dll", "SPIRV-Tools-shared.dll"),
			}),
		})
		base := t.TempDir()
		importer, libs := filepath.Join(base, "GIMI"), filepath.Join(base, "libs")
		writeTestFile(t, filepath.Join(importer, "d3dx.ini"), []byte("[Loader]"))
		writeTestFile(t, filepath.Join(libs, "d3d11.dll"), []byte("official"))
		writeTestFile(t, filepath.Join(libs, "d3dcompiler_47.dll"), []byte("compiler"))
		deploy := func(version string) {
			t.Helper()
			provider, err := service.ensureProviderDLL(ctx, spec, version)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := deployRuntimeFiles(
				ctx, "GIMI", ImporterConfig{ImporterFolder: importer, Mode: RuntimeXXMI},
				runtimeFileSource{folder: libs, id: "xxmi-libs@1", provider: provider}, base, false, noGameProcess,
			); err != nil {
				t.Fatal(err)
			}
		}

		deploy("1.3.4-nhd.42")
		assertFileContent(t, filepath.Join(importer, "SPIRV-Tools-shared.dll"), string(spirv))
		deploy("1.3.4-nhd.43")
		assertFileContent(t, filepath.Join(importer, "dxcompiler.dll"), string(dxc))
		if _, err := os.Stat(filepath.Join(importer, "SPIRV-Tools-shared.dll")); !os.IsNotExist(err) {
			t.Fatalf("library the newer manifest dropped is still deployed: %v", err)
		}
	})

	t.Run("newer schema", func(t *testing.T) {
		const version = "1.3.4-nhd.44"
		service, _, _ := newProviderTestService(t, []providerTestRelease{
			release(version, map[string][]byte{
				"dxcompiler.dll": dxc, "SPIRV-Tools-shared.dll": spirv,
				providerDependenciesName: []byte(`{"schema":2,"libraries":["SPIRV-Tools-shared.dll"]}`),
			}),
		})
		provider, err := service.ensureProviderDLL(ctx, spec, version)
		if err != nil {
			t.Fatal(err)
		}
		companions := provider.companionFiles()
		if !bytes.Equal(companions["dxcompiler.dll"], dxc) || len(companions) != 1 {
			t.Fatalf("companions = %v", slices.Collect(maps.Keys(companions)))
		}
	})

	t.Run("unusable release", func(t *testing.T) {
		const version = "1.3.4-nhd.45"
		for name, companions := range map[string]map[string][]byte{
			"listed file without an asset": {
				"dxcompiler.dll":         dxc,
				providerDependenciesName: providerTestManifest("dxcompiler.dll", "SPIRV-Tools-shared.dll"),
			},
			"refused manifest": {
				"dxcompiler.dll": dxc, providerDependenciesName: providerTestManifest("dxcompiler.dll", "d3d11.dll"),
			},
		} {
			service, _, downloads := newProviderTestService(t, []providerTestRelease{release(version, companions)})
			if _, err := service.ensureProviderDLL(ctx, spec, version); err == nil {
				t.Fatalf("%s: release was cached", name)
			}
			if downloads.Load() != 1 {
				t.Errorf("%s: fetched %d assets, want only the dependency manifest", name, downloads.Load())
			}
			if _, err := os.Stat(providerTestCache(t, service, version)); !os.IsNotExist(err) {
				t.Fatalf("%s: rejected release left a cache entry: %v", name, err)
			}
		}
	})
}

// A fork release from 2.0.0 on ships the loader and the compiler, so it deploys and launches while SpectrumQT lists
// no release at all. One whose attestation leaves the loader out is not cached.
func TestSelfContainedProviderReleaseNeedsNoSignedLibraries(t *testing.T) {
	ctx := context.Background()
	image := testCustomDLLImage("2.0.0")
	loader, compiler := testCustomDLLImage("loader"), testCustomDLLImage("compiler")
	release := providerTestRelease{
		tag: "v2.0.0", data: image, digest: providerTestDigest(image),
		companions: map[string][]byte{providerLoaderName: loader, providerCompilerName: compiler},
	}

	deploy := func(t *testing.T, candidate providerTestRelease) {
		t.Helper()
		service, client, _ := newProviderTestService(t, []providerTestRelease{candidate})
		if candidate.prerelease {
			on := "true"
			if err := client.Settings.Upsert(ctx, "xxmi_include_prereleases", &on); err != nil {
				t.Fatal(err)
			}
		}

		version := normalizeVersion(candidate.tag)
		spec, _ := lookupLibsProvider(defaultLibsProvider)
		if signed, err := service.signedPin(ctx, spec, version); err != nil || signed != "" {
			t.Errorf("signed pin = %q, err = %v", signed, err)
		}

		service.findProcess = noGameProcess
		folder := filepath.Join(t.TempDir(), "GIMI")
		writeTestFile(t, filepath.Join(folder, "d3dx.ini"), []byte("[Loader]"))
		if err := service.EnableImporter(ctx, "GIMI", folder); err != nil {
			t.Fatal(err)
		}
		cfg, err := service.GetImporterConfig(ctx, "GIMI")
		if err != nil {
			t.Fatal(err)
		}
		deployment, err := service.deployRuntime(ctx, "GIMI", cfg, runtimeDeploy)
		if err != nil {
			t.Fatal(err)
		}

		manifest, ok := readXXMIRuntimeManifest(folder)
		if want := providerTestPackage + "@" + version; !ok || manifest.Source != want || manifest.Provider != want {
			t.Fatalf("runtime manifest = %+v", manifest)
		}
		assertFileContent(t, filepath.Join(folder, customDLLName), string(image))
		assertFileContent(t, filepath.Join(folder, providerCompilerName), string(compiler))
		if _, err := os.Stat(filepath.Join(folder, providerLoaderName)); !os.IsNotExist(err) {
			t.Fatalf("loader was deployed into the importer folder: %v", err)
		}

		// The launch takes the loader from the release and checks the compiler against it.
		launched := deployment.provider.launchFile(providerLoaderName)
		if launched.Path != filepath.Join(providerTestCache(t, service, version), providerLoaderName) ||
			launched.SHA256 != hashBytes(loader) {
			t.Fatalf("loader = %+v", launched)
		}
		assertFileContent(t, launched.Path, string(loader))
		verified := map[string][]byte{
			customDLLName:        deployment.provider.dll,
			providerCompilerName: deployment.provider.files[providerCompilerName],
		}
		if err := validateXXMIRuntimeFiles(folder, "", verified); err != nil {
			t.Fatal(err)
		}
	}

	rc := release
	rc.tag, rc.prerelease = "v2.0.0-rc.1", true
	t.Run("deploys", func(t *testing.T) { deploy(t, release) })
	t.Run("deploys prerelease", func(t *testing.T) { deploy(t, rc) })

	t.Run("pinned prerelease with prerelease updates disabled", func(t *testing.T) {
		service, _, _ := newProviderTestService(t, []providerTestRelease{rc})
		cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cfg.XXMIVersion = VersionPin{Pinned: "2.0.0-rc.1"}
		if err := service.EnsurePinnedLibs(ctx, cfg); err != nil {
			t.Errorf("unexpected signed dependency: %v", err)
		}
		if err := service.EnsureLibsProvider(ctx, defaultLibsProvider, cfg.XXMIVersion.Pinned); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("stored provenance rejected after publication", func(t *testing.T) {
		service, _, _ := newProviderTestService(t, []providerTestRelease{release})
		verify := service.verifyProvenance
		service.verifyProvenance = func(
			ctx context.Context, claim provenanceClaim, bundles []json.RawMessage, source trustSource,
		) (json.RawMessage, error) {
			if source == trustStored {
				return nil, provenance.ErrUnverified
			}
			return verify(ctx, claim, bundles, source)
		}
		err := service.EnsureLibsProvider(ctx, "myparsleycat", "2.0.0")
		if !errors.Is(err, ErrLibsVerification) || !errors.Is(err, provenance.ErrUnverified) {
			t.Fatalf("provider verification error = %v", err)
		}
	})

	t.Run("unattested loader", func(t *testing.T) {
		unattested := release
		unattested.unattestedFile = providerLoaderName
		service, _, _ := newProviderTestService(t, []providerTestRelease{unattested})
		spec, _ := lookupOverlayPackage(providerTestPackage)
		if _, err := service.ensureProviderDLL(ctx, spec, "2.0.0"); !errors.Is(err, provenance.ErrUnverified) {
			t.Fatalf("release with an unattested loader: err = %v", err)
		}
		if _, err := os.Stat(providerTestCache(t, service, "2.0.0")); !os.IsNotExist(err) {
			t.Fatalf("rejected release left a cache entry: %v", err)
		}
	})
}

// SpectrumQT can withdraw the release a marked fork release is built on. The loader and the compiler then come from
// the stable release closest below it. A prerelease is still published.
func TestMarkedProviderReleaseReplacesWithdrawnSignedRelease(t *testing.T) {
	ctx := context.Background()
	service, _, _ := newProviderTestService(t, []providerTestRelease{
		{tag: "v1.4.0", signed: true, prerelease: true}, {tag: "v1.3.4-beta", signed: true, prerelease: true},
		{tag: "v1.3.3", signed: true}, {tag: "v1.3.2", signed: true},
	})
	fork, _ := lookupLibsProvider(defaultLibsProvider)
	for _, tc := range []struct{ version, want string }{
		{"1.4.0-nhd.1", "1.4.0"},
		{"1.3.4-nhd.44", "1.3.3"},
		{"1.3.3-nhd.1", "1.3.3"},
		// No listed release is below it, so the version stays.
		{"1.3.0-nhd.1", "1.3.0"},
	} {
		if got, err := service.signedLibsOf(ctx, fork, tc.version, ""); err != nil || got != tc.want {
			t.Errorf("signed libraries of %q = %q, err = %v, want %q", tc.version, got, err, tc.want)
		}
	}
}

// A release list that could not be refreshed may predate the signed release, so only one that already lists a later
// release shows it withdrawn.
func TestSignedLibsReplacementNeedsCurrentList(t *testing.T) {
	stale := []github.Release{{TagName: "v1.3.3"}, {TagName: "v1.3.2"}}
	later := []github.Release{{TagName: "v1.4.0"}, {TagName: "v1.3.3"}}
	for _, tc := range []struct {
		name      string
		releases  []github.Release
		confirmed bool
		want      string
	}{
		{"unconfirmed list without later release", stale, false, ""},
		{"unconfirmed list with later release", later, false, "1.3.3"},
		{"confirmed list", stale, true, "1.3.3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := signedLibsReplacement(tc.releases, "1.3.4", tc.confirmed); got != tc.want {
				t.Fatalf("replacement = %q, want %q", got, tc.want)
			}
		})
	}
}

// The enhanced runtime variant must not reach a fork release that drops its sampler lines.
func TestProviderVersionAtLeast(t *testing.T) {
	spec, _ := lookupLibsProvider(defaultLibsProvider)
	cases := []struct {
		version string
		want    bool
	}{
		{"1.2.2-nhd.13", true},
		{"v1.2.2-nhd.14", true},
		{"1.2.2-nhd.9", false},
		{"1.2.3-nhd.1", true},
		{"1.3.0-nhd.0", true},
		{"", false},
		{"1.2.2-nhd.x", false},
		// Releases without the mark replaced the marked ones from 2.0.0 on.
		{"2.0.0", true},
		{"v2.1.0-rc.1", true},
		{"2.0.0-rc.01", false},
		{"1.2.2", false},
		{"2.0", false},
	}
	for _, tc := range cases {
		if got := providerVersionAtLeast(spec, tc.version, "1.2.2-nhd.13"); got != tc.want {
			t.Errorf("providerVersionAtLeast(%q) = %v, want %v", tc.version, got, tc.want)
		}
	}
	unmarked := []struct {
		version, minimum string
		want             bool
	}{
		{"2.0.1", "2.0.0", true},
		{"2.0.0-alpha.1", "2.0.0", true},
		{"2.1.0-beta.2+build.3", "2.1.0", true},
		{"2.0.0-rc.1", "2.0.1", false},
		{"2.0.0", "2.0.1", false},
		{"1.2.2-nhd.31", "2.0.0", false},
	}
	for _, tc := range unmarked {
		if got := providerVersionAtLeast(spec, tc.version, tc.minimum); got != tc.want {
			t.Errorf("providerVersionAtLeast(%q, %q) = %v, want %v", tc.version, tc.minimum, got, tc.want)
		}
	}
}

// The sampler slot feature follows the release the next deployment writes, so a pin to an older fork release
// takes the enhanced runtime files away before that release warns about them.
func TestImporterDLLFeaturesFollowDeployedRelease(t *testing.T) {
	ctx := context.Background()
	newer, older := testCustomDLLImage("1.3.4-nhd.39"), testCustomDLLImage("1.3.4-nhd.38")
	service, _, _ := newProviderTestService(t, []providerTestRelease{
		{tag: "v1.3.4-nhd.39", data: newer, digest: providerTestDigest(newer)},
		{tag: "v1.3.4-nhd.38", data: older, digest: providerTestDigest(older)},
	})
	var notified []string
	service.UseDLLChanged(func(_ context.Context, importer string) { notified = append(notified, importer) })
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.LibsProvider = true, "myparsleycat"
	features := func(pin VersionPin) DLLFeatures {
		t.Helper()
		cfg.XXMIVersion = pin
		if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
			t.Fatal(err)
		}
		got, err := service.ImporterDLLFeatures(ctx, "GIMI")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	if got := features(VersionPin{Pinned: "1.3.4-nhd.39"}); !got.VideoTextures || !got.ShaderSamplerSlots || !got.DX12 {
		t.Fatalf("features at the first release with video textures = %+v", got)
	}
	if got := features(VersionPin{Pinned: "1.3.4-nhd.38"}); got.VideoTextures {
		t.Fatalf("features pinned before video textures = %+v", got)
	}
	if got := features(VersionPin{Follow: "latest"}); !got.VideoTextures {
		t.Fatalf("features following the latest release = %+v", got)
	}
	// Each pin change moves the deployed DLL, so the runtimes that depend on it are told each time.
	if len(notified) != 3 {
		t.Fatalf("DLL change notifications = %v", notified)
	}

	// A user-provided DLL has no release; its features come from the developer override only.
	cfg.CustomDLL, cfg.Migoto.UnsafeMode = "", true
	t.Setenv(customDLLFeaturesEnv, "")
	if got := customDLLFeatures("sampler_slots, dx12"); !got.ShaderSamplerSlots || !got.DX12 {
		t.Fatalf("declared custom DLL features = %+v", got)
	}
	if got := customDLLFeatures(""); got.ShaderSamplerSlots || got.DX12 {
		t.Fatalf("undeclared custom DLL features = %+v", got)
	}
}

func TestVideoTexturesStateFollowsDeployedRelease(t *testing.T) {
	ctx := context.Background()
	newer, older := testCustomDLLImage("1.3.4-nhd.39"), testCustomDLLImage("1.3.4-nhd.38")
	service, _, _ := newProviderTestService(t, []providerTestRelease{
		{tag: "v1.3.4-nhd.39", data: newer, digest: providerTestDigest(newer)},
		{tag: "v1.3.4-nhd.38", data: older, digest: providerTestDigest(older)},
	})
	cfg, err := DefaultImporterConfig("GIMI", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.LibsProvider = true, "myparsleycat"
	state := func(pin VersionPin) DLLFeatureState {
		t.Helper()
		cfg.XXMIVersion = pin
		if err := service.SaveImporterConfig(ctx, "GIMI", cfg); err != nil {
			t.Fatal(err)
		}
		return service.VideoTexturesState(ctx, "GIMI")
	}

	if got := state(VersionPin{Pinned: "1.3.4-nhd.38"}); got != DLLFeatureUnsupported {
		t.Fatalf("state pinned before video textures = %q", got)
	}
	if got := state(VersionPin{Pinned: "1.3.4-nhd.39"}); got != DLLFeatureSupported {
		t.Fatalf("state at the first release with video textures = %q", got)
	}
	if got := state(VersionPin{Follow: "latest"}); got != DLLFeatureSupported {
		t.Fatalf("state following the latest release = %q", got)
	}
	if got := customDLLFeatures("video_textures"); !got.VideoTextures {
		t.Fatalf("declared custom DLL features = %+v", got)
	}
}
