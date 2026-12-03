package xxmi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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
	data, err := os.ReadFile(filepath.Join(folder, runtimeManifestName))
	if err != nil {
		return "", false
	}
	var manifest runtimeManifest
	if json.Unmarshal(data, &manifest) != nil || manifest.Mode != RuntimeXXMI {
		return "", false
	}
	version, ok := strings.CutPrefix(manifest.Source, "xxmi-libs@")
	return version, ok && version != ""
}
