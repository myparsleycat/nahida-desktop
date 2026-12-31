package xxmi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"nahida.live/desktop/internal/compatibility"
)

func (x *XXMI) checkRuntimeSelection(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	provider *providerRelease,
	source string,
) error {
	g, err := x.selection(ctx, key, cfg)
	if err != nil {
		return err
	}
	if g.pkg.Version == "" {
		return nil
	}
	pkg, err := x.declaration(ctx, g.pkg, true)
	if err != nil {
		return err
	}
	if g.custom != "" {
		return compatibility.Pair(x.desktop, pkg)
	}
	if provider != nil {
		g.dll = releaseIdentity{compatibility.DLL, provider.spec.id, provider.version}
	} else {
		g.dll = releaseIdentity{
			compatibility.DLL,
			signedLibsProvider,
			runtimeManifest{Source: source}.signedLibsVersion(),
		}
	}
	dll, err := x.declaration(ctx, g.dll, true)
	if err != nil {
		return err
	}
	return checkCombination(x.desktop, dll, pkg, false)
}

func (x *XXMI) packageForLaunch(
	ctx context.Context,
	cfg ImporterConfig,
	spec importerPackageSpec,
) (releaseIdentity, error) {
	if _, err := os.Stat(filepath.Join(cfg.ImporterFolder, spec.versionFile)); err != nil {
		return releaseIdentity{}, fmt.Errorf("XXMI_IMPORTER_NOT_INSTALLED: %w", err)
	}
	record, readErr := readPackageVerification(cfg.ImporterFolder)
	version, source := resolveInstalledPackage(cfg.ImporterFolder, spec, record)
	if version == nil || source != spec.id {
		return releaseIdentity{}, fmt.Errorf("XXMI_IMPORTER_NOT_INSTALLED: package from %s is not installed", spec.id)
	}
	id := releaseIdentity{"importer:" + spec.key, source, normalizeVersion(*version)}
	if x.desktopUpdates == nil || cfg.Mode != RuntimeXXMI || !id.required() {
		return id, nil
	}
	_, err := x.verifiedPackage(ctx, id, record, readErr)
	return id, err
}

func (x *XXMI) verifiedPackage(
	ctx context.Context, id releaseIdentity, record *PackageVerification, readErr error,
) (compatibility.Manifest, error) {
	if err := record.check(id, readErr); err != nil {
		return compatibility.Manifest{}, err
	}
	s, err := x.signedRelease(ctx, id, true)
	if err != nil {
		return compatibility.Manifest{}, err
	}
	if record.Digest != s.Digest {
		return compatibility.Manifest{}, fmt.Errorf("%s: %w: digest mismatch", id.Component, ErrPackageMismatch)
	}
	return compatibility.Parse(s.Data, id.Component, id.Source, id.Version)
}

func (x *XXMI) validateDeployment(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	provider *providerRelease,
	expected releaseIdentity,
) error {
	if x.desktopUpdates == nil || cfg.Mode != RuntimeXXMI {
		return nil
	}
	g, err := x.selection(ctx, key, cfg)
	if err != nil {
		return err
	}
	if g.pkg.Version == "" {
		return errors.New("XXMI_IMPORTER_NOT_INSTALLED")
	}
	if g.pkg != expected && (expected.required() || g.pkg.required()) {
		return fmt.Errorf("%w: package changed during launch", ErrPackageMismatch)
	}
	deployed, ok := readXXMIRuntimeManifest(cfg.ImporterFolder)
	if !ok {
		return errors.New("missing deployed runtime manifest")
	}
	if id := deployed.UserManaged[customDLLName]; id != "" {
		g.custom = id
	} else {
		g.custom = ""
		if provider != nil {
			g.dll.Source = provider.spec.id
			g.dll.Version = deployed.providerVersion(provider.spec)
			if g.dll.Version != provider.version {
				return errors.New("deployed DLL differs from selected version")
			}
		} else {
			g.dll.Version = deployed.signedLibsVersion()
		}
	}
	var pkg compatibility.Manifest
	if g.pkg.required() {
		record, readErr := readPackageVerification(cfg.ImporterFolder)
		pkg, err = x.verifiedPackage(ctx, g.pkg, record, readErr)
		if err != nil {
			return err
		}
	} else {
		pkg = g.pkg.legacy()
	}
	if g.custom != "" {
		if err = x.desktop.Check(pkg); err != nil {
			return err
		}
		if err = pkg.Check(x.desktop); err != nil {
			return err
		}
		approval, err := x.customApproval(g, x.desktop, pkg)
		if err != nil || approval == "" {
			return err
		}
		if _, err = os.Stat(approval); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if x.compatibilityPrompt == nil {
			return errors.New("custom DLL requires confirmation")
		}
		choice, err := x.compatibilityPrompt(
			ctx,
			CompatibilityPlan{
				Changes: []CompatibilityChange{{Importer: key, Component: compatibility.DLL, Reason: "custom"}},
			},
		)
		if err != nil {
			return err
		}
		if !choice.Approved {
			return context.Canceled
		}

		return saveCustomApproval(approval)
	}
	dll, err := x.declaration(ctx, g.dll, true)
	if err != nil {
		return err
	}
	if g.dll.required() {
		s, err := x.readDeclaration(ctx, g.dll)
		if err != nil {
			return err
		}
		if provider == nil || provider.source.Declaration != hashBytes(s.Data) ||
			s.Digest != deployed.Files[customDLLName] {
			return fmt.Errorf("%s: installed DLL differs from signed release", key)
		}
	}
	return checkCombination(x.desktop, dll, pkg, false)
}
