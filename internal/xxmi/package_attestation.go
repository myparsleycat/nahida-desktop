package xxmi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sigstore/sigstore-go/pkg/root"

	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/provenance"
)

const maxAttestationBytes = 1 << 20

// packageAttestation is the GitHub build provenance a package source publishes with each release, as a Sigstore
// bundle asset beside the package.
type packageAttestation struct {
	build provenance.Build
	// bundleFormat names the bundle asset of a version.
	bundleFormat string
	// versionSubject is the file the release workflow attests to hold the release version.
	versionSubject string
}

type provenanceSigner struct {
	build provenance.Build
	// versionSubject, when set, names the attested file that holds version.
	versionSubject string
	// tagRepo requires the signed source commit to match the GitHub tag on download.
	tagRepo github.Repo
}

// provenanceClaim is what the build provenance of a downloaded file must attest.
type provenanceClaim struct {
	signers []provenanceSigner
	asset   string
	digest  []byte
	version string
	// subjects are other files the same statement must attest, as SHA-256 digests by name.
	subjects map[string][]byte
}

// trustSource is where verifyBuildProvenance takes the Sigstore trusted root from.
type trustSource int

const (
	// trustRefreshed refreshes the trusted root first, for files just downloaded.
	trustRefreshed trustSource = iota
	// trustStored takes the root the last refresh stored, so cached files are verified without the network.
	trustStored
	// trustOffline takes the stored root like trustStored but fails instead of refreshing when none is stored.
	trustOffline
)

// UseProvenance sets the Sigstore trust that downloaded files' build provenance is verified against.
func (x *XXMI) UseProvenance(trust *provenance.Trust) {
	x.provenanceTrust = trust
}

// verifyBuildProvenance checks that one of bundles is build provenance for claim and returns that bundle.
func (x *XXMI) verifyBuildProvenance(
	ctx context.Context,
	claim provenanceClaim,
	bundles []json.RawMessage,
	source trustSource,
) (json.RawMessage, error) {
	if len(bundles) == 0 {
		return nil, fmt.Errorf("%w: %s has no attestation", provenance.ErrUnverified, claim.asset)
	}
	if x.provenanceTrust == nil {
		return nil, errors.New("build provenance verification is not configured")
	}
	var load func(context.Context) (*root.TrustedRoot, error)
	switch source {
	case trustRefreshed:
		load = x.provenanceTrust.Load
	case trustStored:
		load = x.provenanceTrust.Cached
	case trustOffline:
		load = x.provenanceTrust.Stored
	}
	trusted, err := load(ctx)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("%w: %w", provenance.ErrUnverified, err)
	}
	return x.verifyProvenanceBundles(ctx, trusted, claim, bundles, source)
}

func (x *XXMI) verifyProvenanceBundles(
	ctx context.Context,
	trusted root.TrustedMaterial,
	claim provenanceClaim,
	bundles []json.RawMessage,
	source trustSource,
) (json.RawMessage, error) {
	var errs []error
	for _, signer := range claim.signers {
		var tagCommit string
		for _, bundle := range bundles {
			build, err := provenance.Verify(trusted, signer.build, bundle, claim.digest)
			if err == nil {
				err = claim.verifySubjects(signer, build)
			}
			if err == nil && signer.tagRepo != (github.Repo{}) && source == trustRefreshed {
				if tagCommit == "" {
					tagCommit, err = x.github.ResolveTagCommit(ctx, signer.tagRepo, claim.version)
					if err != nil {
						return nil, fmt.Errorf("resolve release tag %s: %w", claim.version, err)
					}
				}
				if build.SourceCommit != tagCommit {
					err = fmt.Errorf("%w: release tag %s points to %s, signed build used %s",
						provenance.ErrUnverified, claim.version, tagCommit, build.SourceCommit)
				}
			}
			if err == nil {
				return bundle, nil
			}
			errs = append(errs, err)
		}
	}
	return nil, errors.Join(errs...)
}

func (c provenanceClaim) verifySubjects(signer provenanceSigner, build provenance.VerifiedBuild) error {
	if signer.versionSubject != "" {
		if err := provenance.RequireRelease(
			build.Statement,
			c.asset,
			c.digest,
			signer.versionSubject,
			c.version,
		); err != nil {
			return err
		}
	} else if err := provenance.RequireSubject(build.Statement, c.asset, c.digest); err != nil {
		return err
	}
	if signer.tagRepo != (github.Repo{}) && build.SourceCommit == "" {
		return fmt.Errorf("%w: release %s has no signed source commit", provenance.ErrUnverified, c.version)
	}
	for name, digest := range c.subjects {
		if err := provenance.RequireSubject(build.Statement, name, digest); err != nil {
			return err
		}
	}
	return nil
}
