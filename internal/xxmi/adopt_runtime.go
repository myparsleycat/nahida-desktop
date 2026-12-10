package xxmi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

// AdoptUserRuntime records the d3d11.dll in folder as the importer's user-managed library and turns unsafe mode
// on. It fails with XXMI_IMPORTER_CHANGED when the importer no longer uses folder, and a failed adoption leaves
// the runtime manifest as it was.
func (x *XXMI) AdoptUserRuntime(ctx context.Context, importer, folder string) error {
	external, err := x.usesExternalLauncher(ctx)
	if err != nil {
		return err
	}
	if external {
		importers, err := x.externalEnabledImporters(ctx)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(importers, func(enabled EnabledImporter) bool {
			return strings.EqualFold(enabled.Key, importer) && platform.SamePathFold(enabled.ImporterFolder, folder)
		}) {
			return ErrImporterChanged
		}
		return x.enableExternalUnsafeMode(ctx, importer)
	}
	cfg, err := x.GetImporterConfig(ctx, importer)
	if err != nil {
		return err
	}
	if !cfg.Enabled {
		return errors.New("XXMI_NOT_CONFIGURED")
	}
	if cfg.Mode != RuntimeXXMI {
		return errors.New("XXMI_LEGACY_RUNTIME_UNSUPPORTED")
	}
	if !platform.SamePathFold(cfg.ImporterFolder, folder) {
		return ErrImporterChanged
	}
	root, err := openInstallRoot(cfg.ImporterFolder)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	dll, _, err := root.readFile("d3d11.dll")
	if err != nil {
		return err
	}
	manifest := runtimeManifest{Mode: RuntimeXXMI, Files: map[string]string{}}
	original, info, err := root.readFile(runtimeManifestName)
	if err == nil {
		if err := json.Unmarshal(original, &manifest); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if manifest.UserManaged == nil {
		manifest.UserManaged = map[string]string{}
	}
	manifest.UserManaged["d3d11.dll"] = hashBytes(dll)
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	if err := root.writeFileAtomic(ctx, runtimeManifestName, bytes.NewReader(encoded), 0o600, info); err != nil {
		return err
	}

	cfg.Migoto.UnsafeMode = true
	err = x.saveImporterConfigIf(ctx, importer, cfg, func(previous *ImporterConfig) error {
		if previous == nil || !previous.Enabled || !platform.SamePathFold(previous.ImporterFolder, folder) {
			return ErrImporterChanged
		}
		return nil
	})
	if err == nil {
		return nil
	}
	restoreCtx := context.WithoutCancel(ctx)
	var restoreErr error
	if info == nil {
		restoreErr = root.removeAll(runtimeManifestName)
	} else {
		restoreErr = root.writeFileAtomic(restoreCtx, runtimeManifestName, bytes.NewReader(original), 0o600, nil)
	}
	if restoreErr != nil {
		return infra.WithCause(err, infra.AnnotateError(restoreErr, infra.Diagnostic{
			Stage: "restore-runtime-manifest", Fields: map[string]any{"importer_folder": cfg.ImporterFolder},
		}))
	}
	return err
}

// ErrImporterChanged reports that the importer no longer uses the folder an operation was started for.
var ErrImporterChanged = errors.New("XXMI_IMPORTER_CHANGED")

// RestoreOfficialDLL replaces a user-provided d3d11.dll with the one of the importer's libraries provider and turns
// unsafe mode back off. The provider and version selections stay as they are, except that an importer reached by
// the shared custom DLL takes the shared provider and version as its own, so turning unsafe mode on again does
// not bring that DLL back. A replaced user DLL is kept in the XXMI backup folder by the runtime deployment.
func (x *XXMI) RestoreOfficialDLL(ctx context.Context, importer string) (warnings []string, returnErr error) {
	stage := "acquire"
	folder := ""
	rollback := ""
	defer func() {
		returnErr = infra.ReportError(x.log, returnErr, "XXMI.RestoreOfficialDLL", infra.Diagnostic{
			Operation: "restore-official-dll", Stage: stage,
			Fields: map[string]any{"importer": importer, "importer_folder": folder, "rollback": rollback},
		})
	}()
	if !x.acquireImporter(importer) {
		return nil, errors.New("XXMI_BUSY")
	}
	defer x.releaseImporter(importer)

	stage = "load-config"
	external, err := x.usesExternalLauncher(ctx)
	if err != nil {
		return nil, err
	}
	if external {
		return nil, errors.New("XXMI_EXTERNAL_LAUNCHER_UNSUPPORTED")
	}
	cfg, err := x.GetImporterConfig(ctx, importer)
	if err != nil {
		return nil, err
	}
	folder = cfg.ImporterFolder
	if !cfg.Enabled {
		return nil, errors.New("XXMI_NOT_CONFIGURED")
	}
	if cfg.Mode != RuntimeXXMI {
		return nil, errors.New("XXMI_LEGACY_RUNTIME_UNSUPPORTED")
	}
	if cfg.LibsProvider == "" {
		client, err := x.settingsClient()
		if err != nil {
			return nil, err
		}
		sharedDLL, err := client.Settings.GetValue(ctx, sharedCustomDLLKey)
		if err != nil {
			return nil, err
		}
		if sharedDLL != nil && strings.TrimSpace(*sharedDLL) != "" {
			spec, err := x.sharedLibsProvider(ctx)
			if err != nil {
				return nil, err
			}
			if cfg.XXMIVersion.Follow == followShared {
				pin, _, err := x.libsPin(ctx, cfg)
				if err != nil {
					return nil, err
				}
				cfg.XXMIVersion = VersionPin{Follow: "latest"}
				if pin != "" {
					cfg.XXMIVersion = VersionPin{Pinned: pin}
				}
			}
			cfg.LibsProvider = spec.id
		}
	}

	// Without unsafe mode the deployment no longer preserves user-managed files, so it backs up the custom
	// DLL and writes the provider's in its place.
	stage = "deploy-runtime"
	wasUnsafe := cfg.Migoto.UnsafeMode
	cfg.Migoto.UnsafeMode, cfg.CustomDLL = false, ""
	deployment, err := x.deployRuntime(ctx, importer, cfg, runtimeRestoreOfficial, nil)
	defer func() {
		restore := deployment.restore
		if returnErr == nil || restore == nil || len(restore.changes) == 0 {
			return
		}
		var rollbackErr error
		if wasUnsafe {
			rollbackErr = x.revokeImporterDLLExclusion(context.WithoutCancel(ctx), importer)
		}
		if rollbackErr == nil {
			rollbackErr = restore.rollback(ctx)
		}
		rollback = "restored"
		if rollbackErr != nil {
			rollback = "failed"
			returnErr = errors.Join(returnErr, &RuntimeRestoreRollbackError{
				BackupFolder: restore.backupFolder, Err: rollbackErr,
			})
		}
	}()
	if err != nil {
		return nil, err
	}
	warnings = deployment.warnings

	stage = "save-config"
	err = x.SaveImporterConfig(ctx, importer, cfg)
	if deployment.finishExclusion != nil {
		finishErr := deployment.finishExclusion(err == nil)
		if err == nil {
			x.reportCleanup(finishErr, "restore-official-defender-exclusion")
		} else {
			err = errors.Join(err, finishErr)
		}
	}
	if err != nil {
		return nil, err
	}
	x.log.Info(map[string]any{"importer": importer, "importer_folder": folder, "warnings": warnings},
		"XXMI.RestoreOfficialDLL")
	return warnings, nil
}

// launchesCustomDLL reports whether the importer's next launch runs a user-provided d3d11.dll: the selected
// custom DLL, or a file in the importer folder that unsafe mode keeps. It follows the configuration instead of
// the last deployment, so a changed selection shows before the game is launched again.
func (x *XXMI) launchesCustomDLL(ctx context.Context, cfg ImporterConfig) (bool, error) {
	id, err := x.customDLLID(ctx, cfg)
	if err != nil || id != "" {
		return id != "", err
	}
	if cfg.Mode != RuntimeXXMI || !cfg.Migoto.UnsafeMode {
		return false, nil
	}

	// Ask the deployment's own rule about the file as it is now: the manifest only knows the last deployment,
	// and the user may have replaced the DLL since.
	manifest, ok := readXXMIRuntimeManifest(cfg.ImporterFolder)
	if !ok {
		// A folder nothing was deployed to yet has no manifest, and the deployment keeps the DLL already in it.
		_, err := os.Stat(filepath.Join(cfg.ImporterFolder, runtimeManifestName))
		if !errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
	}
	current, err := os.ReadFile(filepath.Join(cfg.ImporterFolder, customDLLName))
	if err != nil {
		return false, nil //nolint:nilerr // an unreadable DLL is not a kept one; the launch reports the failure.
	}
	return preservesUserFile(cfg, manifest, nil, customDLLName, hashBytes(current)), nil
}

// usesCustomDLL reports whether the last deployment left a user-provided d3d11.dll in the importer folder.
func usesCustomDLL(folder string) bool {
	manifest, ok := readXXMIRuntimeManifest(folder)
	return ok && manifest.UserManaged[customDLLName] != ""
}

func readXXMIRuntimeManifest(folder string) (runtimeManifest, bool) {
	data, err := os.ReadFile(filepath.Join(folder, runtimeManifestName))
	if err != nil {
		return runtimeManifest{}, false
	}
	var manifest runtimeManifest
	if json.Unmarshal(data, &manifest) != nil || manifest.Mode != RuntimeXXMI {
		return runtimeManifest{}, false
	}
	return manifest, true
}
