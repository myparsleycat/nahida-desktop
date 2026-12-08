package xxmi

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sigstore/sigstore-go/pkg/root"

	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/provenance"
)

func TestProviderBranchReleaseClaim(t *testing.T) {
	t.Parallel()
	spec, ok := lookupOverlayPackage(providerTestPackage)
	if !ok {
		t.Fatal("XXMI provider is not configured")
	}
	const tag = "v2.3.0"
	claim, err := providerClaim(spec, tag, strings.Repeat("ab", 32), nil)
	if err != nil {
		t.Fatal(err)
	}
	if claim.version != tag {
		t.Fatalf("release tag = %q, want %q", claim.version, tag)
	}
	if !slices.ContainsFunc(claim.signers, func(signer provenanceSigner) bool {
		return signer.build.Repository == "https://github.com/myparsleycat/XXMI-Libs-Package-Forked" &&
			signer.build.Workflow == ".github/workflows/release.yml" &&
			slices.Equal(signer.build.Refs, []string{"refs/heads/master"}) &&
			signer.versionSubject == "xxmi-release-tag" &&
			signer.tagRepo == (github.Repo{Owner: "myparsleycat", Name: "XXMI-Libs-Package-Forked"})
	}) {
		t.Fatalf("XXMI release claim cannot verify the master workflow and its signed tag: %+v", claim.signers)
	}
}

func TestVerifyBranchReleaseProvenance(t *testing.T) {
	t.Parallel()
	trustedJSON, err := os.ReadFile("../provenance/testdata/sigstore-trusted-root.json")
	if err != nil {
		t.Fatal(err)
	}
	trusted, err := root.NewTrustedRootFromJSON(trustedJSON)
	if err != nil {
		t.Fatal(err)
	}
	// Desktop v3.61.0 uses the same branch-signed version subject as the XXMI release workflow.
	bundle, err := os.ReadFile("testdata/nahida-desktop-v3.61.0.sigstore.json")
	if err != nil {
		t.Fatal(err)
	}
	digest, err := hex.DecodeString("578bbb2bf0b3cf8b2ffb7c1803f2264bf5767ac6825c0a06038edcaf8b9fd845")
	if err != nil {
		t.Fatal(err)
	}
	const version = "3.61.0"
	const signedCommit = "ad786d57a0c08bdbcbb06e5f0b6ee5a607ae9273"
	repo := github.Repo{Owner: "myparsleycat", Name: "nahida-desktop"}
	repository := "https://github.com/" + repo.String()
	signers := []provenanceSigner{
		{build: provenance.Build{
			Repository: repository, Workflow: ".github/workflows/zip-release.yml",
			Refs: []string{"refs/tags/" + version},
		}},
		{
			build: provenance.Build{
				Repository: repository, Workflow: ".github/workflows/release.yml", Refs: []string{"refs/heads/main"},
			},
			versionSubject: "nahida-desktop-release-version",
			tagRepo:        repo,
		},
	}
	for _, test := range []struct {
		name        string
		version     string
		tagCommit   string
		source      trustSource
		legacyOnly  bool
		wantSuccess bool
	}{
		{name: "old verifier rejects branch signer", version: version, source: trustOffline, legacyOnly: true},
		{
			name: "download with matching source commit", version: version, tagCommit: signedCommit,
			source: trustRefreshed, wantSuccess: true,
		},
		{
			name: "download after tag moved", version: version, tagCommit: strings.Repeat("a", 40),
			source: trustRefreshed,
		},
		{name: "cached signed release", version: version, source: trustOffline, wantSuccess: true},
		{name: "cached bundle reused for another release", version: "3.62.0", source: trustOffline},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			claim := provenanceClaim{
				signers: signers, asset: "nahida-desktop-windows-amd64.exe", digest: digest, version: test.version,
			}
			if test.legacyOnly {
				claim.signers = claim.signers[:1]
			}
			httpClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if test.tagCommit == "" || req.URL.Path != "/repos/"+repo.String()+"/git/ref/tags/"+test.version {
					return nil, fmt.Errorf("unexpected tag lookup at %s", req.URL)
				}
				body := fmt.Sprintf(`{"object":{"type":"commit","sha":%q}}`, test.tagCommit)
				return &http.Response{
					StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: req,
				}, nil
			})}
			service := &XXMI{github: github.New(github.Options{HTTP: infra.NewClientWithOptions(infra.ClientOptions{
				HTTPClient: httpClient, Status: infra.BackendOnline,
			})})}
			got, err := service.verifyProvenanceBundles(
				t.Context(), trusted, claim, []json.RawMessage{bundle}, test.source,
			)
			if test.wantSuccess {
				if err != nil || string(got) != string(bundle) {
					t.Fatalf("verify published branch bundle: %v", err)
				}
			} else if !errors.Is(err, provenance.ErrUnverified) || got != nil {
				t.Fatalf("verify published branch bundle: got bundle = %t, err = %v", got != nil, err)
			}
		})
	}
}
