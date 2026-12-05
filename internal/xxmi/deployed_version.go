package xxmi

import (
	"context"
	"strings"
)

// DeployedLibsVersion returns the XXMI libraries release deployed for the importer. A self-contained provider
// release reports its own version, which is numbered apart from the signed releases.
func (x *XXMI) DeployedLibsVersion(ctx context.Context, importer string) (string, bool) {
	if external, err := x.usesExternalLauncher(ctx); err != nil {
		return "", false
	} else if external {
		return x.externalDeployedLibsVersion(ctx)
	}
	cfg, err := x.GetImporterConfig(ctx, importer)
	if err != nil || !cfg.Enabled || cfg.Mode != RuntimeXXMI {
		return "", false
	}
	if version, ok := deployedLibsVersion(cfg.ImporterFolder); ok {
		return version, true
	}
	manifest, ok := readXXMIRuntimeManifest(cfg.ImporterFolder)
	if !ok || !selfContainedSource(manifest.Source) {
		return "", false
	}
	_, version, _ := parseProviderSource(manifest.Source)
	return version, true
}

func deployedLibsVersion(folder string) (string, bool) {
	manifest, ok := readXXMIRuntimeManifest(folder)
	if !ok {
		return "", false
	}
	version := manifest.signedLibsVersion()
	return version, version != ""
}

func (m runtimeManifest) signedLibsVersion() string {
	version, ok := strings.CutPrefix(m.Source, "xxmi-libs@")
	if !ok {
		return ""
	}
	return version
}
