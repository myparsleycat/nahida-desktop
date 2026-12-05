package xxmi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sigstore/sigstore-go/pkg/root"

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

// provenanceClaim is what the build provenance of a downloaded file must attest.
type provenanceClaim struct {
	build  provenance.Build
	asset  string
	digest []byte
	// versionSubject, when set, names the attested file that holds version.
	versionSubject string
	version        string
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

	var errs []error
	for _, bundle := range bundles {
		statement, err := provenance.Verify(trusted, claim.build, bundle, claim.digest)
		if err == nil && claim.versionSubject != "" {
			err = provenance.RequireRelease(statement, claim.asset, claim.digest, claim.versionSubject, claim.version)
		} else if err == nil {
			err = provenance.RequireSubject(statement, claim.asset, claim.digest)
		}
		for name, digest := range claim.subjects {
			if err != nil {
				break
			}
			err = provenance.RequireSubject(statement, name, digest)
		}
		if err == nil {
			return bundle, nil
		}
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}
