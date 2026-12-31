package xxmi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/compatibility"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/platform"
)

type releaseIdentity struct {
	Component string
	Source    string
	Version   string
}

func (id releaseIdentity) required() bool {
	return compatibility.Required(id.Component, id.Source, id.Version)
}

func (id releaseIdentity) legacy() compatibility.Manifest {
	m := compatibility.Manifest{Component: id.Component, Source: id.Source, Version: id.Version}
	if id.Component == compatibility.DLL {
		if spec, ok := lookupLibsProvider(id.Source); ok {
			if spec.dx12 {
				m.Provides = append(m.Provides, "dx12")
			}
			for feature, minimum := range map[string]string{"sampler_slots": spec.shaderSamplerSlotsSince, "desktop_channel": spec.desktopChannelSince, "video_textures": spec.videoTexturesSince} {
				if minimum != "" && providerFeatureAt(spec, id.Version, minimum) {
					m.Provides = append(m.Provides, feature)
				}
			}
		}
	}
	slices.Sort(m.Provides)
	return m
}

func (id releaseIdentity) repository() (github.Repo, *packageAttestation, string, error) {
	if id.Component == compatibility.DLL {
		spec, ok := lookupLibsProvider(id.Source)
		if ok && spec.overlayPackage != "" {
			return spec.repo, nil, customDLLName, nil
		}
	} else if key, ok := strings.CutPrefix(id.Component, "importer:"); ok {
		if base, ok := lookupImporterPackage(key); ok {
			if spec, ok := base.withSource(id.Source); ok && spec.attestation != nil {
				return spec.repo, spec.attestation, fmt.Sprintf(spec.assetFormat, id.Version), nil
			}
		}
	}
	return github.Repo{}, nil, "", fmt.Errorf("unregistered release %s/%s", id.Component, id.Source)
}

func distributionName(release github.Release, original string) (string, error) {
	ext := filepath.Ext(original)
	next := strings.TrimSuffix(original, ext) + "-nhd" + ext
	if releaseAssetURL(release, next) == "" {
		return original, nil
	}
	if releaseAssetURL(release, original) != "" {
		return "", fmt.Errorf("ambiguous assets %s and %s", next, original)
	}
	return next, nil
}

type signedDeclaration struct {
	Tag    string
	Asset  string
	Digest string
	Data   []byte
	Bundle []byte
}

func (id releaseIdentity) claim(s signedDeclaration) (provenanceClaim, error) {
	_, att, original, err := id.repository()
	if err != nil {
		return provenanceClaim{}, err
	}
	ext := filepath.Ext(original)
	if normalizeVersion(s.Tag) != id.Version ||
		s.Asset != original && s.Asset != strings.TrimSuffix(original, ext)+"-nhd"+ext {
		return provenanceClaim{}, errors.New("mismatched compatibility release")
	}
	hash := sha256.Sum256(s.Data)
	digest, err := hex.DecodeString(s.Digest)
	if err != nil || len(digest) != sha256.Size {
		return provenanceClaim{}, errors.New("invalid asset digest")
	}
	if att == nil {
		spec, _ := lookupLibsProvider(id.Source)
		claim, err := providerClaim(
			spec,
			s.Tag,
			s.Digest,
			map[string]string{compatibility.File: hex.EncodeToString(hash[:])},
		)
		claim.asset = s.Asset
		return claim, err
	}
	return provenanceClaim{
		signers: []provenanceSigner{{build: att.build, versionSubject: att.versionSubject}},
		asset:   s.Asset, digest: digest, version: id.Version, subjects: map[string][]byte{compatibility.File: hash[:]},
	}, nil
}

func (x *XXMI) declarationPath(id releaseIdentity) (string, error) {
	root, err := x.cacheRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(
		root,
		"compatibility",
		hashBytes([]byte(id.Component+"\x00"+id.Source+"\x00"+id.Version))+".json",
	), nil
}

func (x *XXMI) loadDeclaration(id releaseIdentity) (signedDeclaration, error) {
	var s signedDeclaration
	path, err := x.declarationPath(id)
	if err != nil {
		return s, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	if len(data) > 2*maxAttestationBytes {
		return s, errors.New("oversize cached declaration")
	}
	if err = json.Unmarshal(data, &s); err != nil {
		return s, err
	}
	return s, nil
}

func (x *XXMI) readDeclaration(ctx context.Context, id releaseIdentity) (signedDeclaration, error) {
	s, err := x.loadDeclaration(id)
	if err != nil {
		return s, err
	}
	claim, err := id.claim(s)
	if err != nil {
		return s, err
	}
	_, err = x.verifyProvenance(ctx, claim, []json.RawMessage{s.Bundle}, trustOffline)
	return s, err
}

func (x *XXMI) releaseDeclaration(
	ctx context.Context,
	id releaseIdentity,
	release github.Release,
) (signedDeclaration, error) {
	var s signedDeclaration
	repo, att, original, err := id.repository()
	if err != nil {
		return s, err
	}
	s.Tag = release.TagName
	s.Asset, err = distributionName(release, original)
	if err != nil {
		return s, err
	}
	for _, asset := range release.Assets {
		if asset.Name == s.Asset && strings.HasPrefix(asset.Digest, "sha256:") {
			s.Digest = strings.TrimPrefix(asset.Digest, "sha256:")
		}
	}
	url := releaseAssetURL(release, compatibility.File)
	if url == "" || s.Digest == "" {
		return s, fmt.Errorf("%s %s: missing %s or asset digest", id.Component, id.Version, compatibility.File)
	}
	if cached, readErr := x.readDeclaration(ctx, id); readErr == nil {
		if cached.Digest != s.Digest || cached.Asset != s.Asset || cached.Tag != s.Tag {
			return s, errors.New("signed release asset changed for an existing tag")
		}
		if _, err := verifyReleaseDigest(release, compatibility.File, cached.Data); err != nil {
			return s, err
		}
		return cached, nil
	}
	s.Data, err = x.github.FetchFile(ctx, repo, url, compatibility.MaxSize)
	if err != nil {
		return s, err
	}
	if _, err = verifyReleaseDigest(release, compatibility.File, s.Data); err != nil {
		return s, err
	}
	if _, err = compatibility.Parse(s.Data, id.Component, id.Source, id.Version); err != nil {
		return s, err
	}
	claim, err := id.claim(s)
	if err != nil {
		return s, err
	}
	if att == nil {
		spec, _ := lookupLibsProvider(id.Source)
		s.Bundle, err = x.fetchProviderProvenance(ctx, spec, claim)
	} else {
		bundleURL := releaseAssetURL(release, fmt.Sprintf(att.bundleFormat, id.Version))
		if bundleURL == "" {
			return s, errors.New("missing compatibility attestation")
		}
		var raw []byte
		raw, err = x.github.FetchFile(ctx, repo, bundleURL, maxAttestationBytes)
		if err == nil {
			s.Bundle, err = x.verifyProvenance(ctx, claim, []json.RawMessage{raw}, trustRefreshed)
		}
	}
	if err != nil {
		return s, err
	}
	path, err := x.declarationPath(id)
	if err != nil {
		return s, err
	}
	data, err := json.Marshal(s)
	if err != nil {
		return s, err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return s, err
	}
	return s, platform.WriteFileAtomic(path, data, 0600)
}

func (x *XXMI) declaration(ctx context.Context, id releaseIdentity, installed bool) (compatibility.Manifest, error) {
	if !id.required() {
		return id.legacy(), nil
	}
	s, err := x.signedRelease(ctx, id, installed)
	if err != nil {
		return compatibility.Manifest{}, err
	}
	return compatibility.Parse(s.Data, id.Component, id.Source, id.Version)
}

func (x *XXMI) signedRelease(ctx context.Context, id releaseIdentity, installed bool) (signedDeclaration, error) {
	if installed {
		if s, err := x.readDeclaration(ctx, id); err == nil {
			return s, nil
		}
	}
	repo, _, _, err := id.repository()
	if err != nil {
		return signedDeclaration{}, err
	}
	releases, err := x.github.CachedReleases(ctx, repo, false)
	if err != nil {
		return signedDeclaration{}, err
	}
	i := slices.IndexFunc(
		releases,
		func(r github.Release) bool { return !r.Draft && normalizeVersion(r.TagName) == id.Version },
	)
	if i < 0 {
		return signedDeclaration{}, fmt.Errorf("%s %s: release unavailable", id.Component, id.Version)
	}
	return x.releaseDeclaration(ctx, id, releases[i])
}
