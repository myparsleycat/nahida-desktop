package xxmi

import (
	"context"
	"errors"
	"fmt"
	"os"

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

func (x *XXMI) validateDeployment(
	ctx context.Context,
	key string,
	cfg ImporterConfig,
	provider *providerRelease,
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
	pkg, err := x.declaration(ctx, g.pkg, true)
	if err != nil {
		return err
	}
	if g.pkg.required() {
		record, err := readPackageVerification(cfg.ImporterFolder)
		if err != nil {
			return err
		}
		s, err := x.readDeclaration(ctx, g.pkg)
		if err != nil {
			return err
		}
		if record == nil || record.Digest != s.Digest || record.Source != g.pkg.Source {
			return fmt.Errorf("%s: installed package differs from signed release", key)
		}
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
