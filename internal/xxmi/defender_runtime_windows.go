package xxmi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

func verifiedRuntimeDLL(folder, source string, provider *providerRelease) ([]byte, error) {
	if provider != nil {
		return provider.dll, nil
	}
	version, _ := strings.CutPrefix(source, "xxmi-libs@")
	manifestBytes, err := os.ReadFile(filepath.Join(folder, "Manifest.json"))
	if err != nil {
		return nil, err
	}
	manifest, err := decodeXXMILibraryManifest(manifestBytes, version)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(folder, customDLLName))
	if err != nil {
		return nil, err
	}
	if err := verifyPackageSignature(spectrumPublicKey, manifest.Signatures[customDLLName], data); err != nil {
		return nil, err
	}
	return data, nil
}

func validateOfficialImporterDLL(folder string, want []byte) error {
	root, err := openInstallRoot(folder)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	got, _, err := root.readFile(customDLLName)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return errors.New("deployed d3d11.dll differs from the verified XXMI release")
	}
	return nil
}

func (x *XXMI) deployOfficialImporterDLL(
	ctx context.Context,
	importer string,
	cfg ImporterConfig,
	source runtimeFileSource,
	previous runtimeManifest,
	action runtimeDeploymentAction,
	lease *elevated.FileLease,
	deploy func(string) ([]string, error),
	deferredExclusion *func(bool) error,
) ([]string, error) {
	writeOfficial := func(temporary string) ([]string, error) {
		warnings, err := deploy(temporary)
		if err == nil {
			if err := validateOfficialImporterDLL(cfg.ImporterFolder, source.officialDLL); err != nil {
				return warnings, fmt.Errorf(LaunchBlockerRuntime+": %w", err)
			}
		}
		return warnings, err
	}
	unsafeMode := cfg.Migoto.UnsafeMode
	if action == runtimeRepair || action == runtimeRestoreOfficial {
		current, err := x.GetImporterConfig(ctx, importer)
		if err != nil {
			return nil, err
		}
		unsafeMode = current.Migoto.UnsafeMode
	}
	if unsafeMode && action != runtimeImport {
		if err := x.revokeImporterDLLExclusion(ctx, importer); err != nil {
			return nil, err
		}
	}
	root, err := openInstallRoot(cfg.ImporterFolder)
	if err != nil {
		return nil, err
	}
	got, _, readErr := root.readFile(customDLLName)
	_ = root.Close()
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) && !IsAntivirusBlockedFile(readErr) {
		return nil, readErr
	}
	var pending bool
	if readErr == nil {
		matches := bytes.Equal(got, source.officialDLL)
		if matches && deferredExclusion == nil {
			pending, err = x.hasPendingImporterDLLExclusion(ctx, importer, cfg.ImporterFolder)
			if err != nil {
				return nil, err
			}
			if !pending {
				return writeOfficial("")
			}
		}
		if !matches && preservesUserFile(cfg, previous, nil, customDLLName, hashBytes(got)) {
			return deploy("")
		}
	}
	blocked := IsAntivirusBlockedFile(readErr)
	if blocked && cfg.Migoto.UnsafeMode && previous.Files[customDLLName] == "" {
		return nil, fmt.Errorf(LaunchBlockerRuntime+": %w", readErr)
	}

	folder, err := platform.FinalPath(cfg.ImporterFolder)
	if err != nil {
		return nil, err
	}
	pkg, version, _ := strings.Cut(source.id, "@")
	request := elevated.XXMIDLLExclusion{
		ImporterFolder: folder, Package: pkg, Version: version,
		Staging: installTemporaryName(installWriteTempPrefix), File: customDLLName,
	}
	final := filepath.Join(folder, customDLLName)
	enabled, err := x.approveDLLExclusion(ctx, request, final)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return writeOfficial("")
	}

	x.defenderMu.Lock()
	defer x.defenderMu.Unlock()
	client, err := x.settingsClient()
	if err != nil {
		return nil, err
	}
	enabled, err = defenderExclusionsEnabled(ctx, client)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return writeOfficial("")
	}
	current := cfg
	if action != runtimeImport {
		current, err = x.GetImporterConfig(ctx, importer)
		if err != nil {
			return nil, err
		}
	}
	if err := x.validateImporterExclusionConfig(ctx, cfg, current, action); err != nil {
		return nil, err
	}
	keepFinal := !current.Migoto.UnsafeMode
	importers, err := client.XXMIImporters.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range importers {
		if row.Key == importer {
			continue
		}
		other, err := x.GetImporterConfig(ctx, row.Key)
		if err != nil {
			return nil, err
		}
		otherFolder, err := platform.FinalPath(other.ImporterFolder)
		if other.Enabled && err == nil && platform.SamePathFold(folder, otherFolder) {
			warnings, err := writeOfficial("")
			return warnings, x.reportDefenderFallback(final, err,
				errors.New("automatic Defender exclusions require a dedicated XXMI importer folder"))
		}
	}
	if action != runtimeImport {
		if err := x.reconcileDefenderImporterExclusion(ctx, client, importer, current, keepFinal); err != nil {
			return nil, err
		}
	}
	var startErr error
	if lease != nil {
		startErr = lease.Hold(ctx)
	}
	var finish func(bool) error
	if startErr == nil {
		row := db.AppStateRow{Key: defenderImporterPrefix + importer, Value: folder}
		finish, startErr = x.beginTrackedDLLExclusion(ctx, client, request, row)
	}
	if startErr != nil {
		if err := ctx.Err(); err != nil {
			return nil, errors.Join(err, startErr)
		}
		if infra.IsCancellationError(startErr) {
			return nil, startErr
		}
		noteDefenderElevationDeclined(ctx, startErr)
		warnings, err := writeOfficial("")
		return warnings, x.reportDefenderFallback(final, err, startErr)
	}
	if blocked || pending {
		if err := waitForImporterDLL(ctx, final); err != nil {
			return nil, errors.Join(err, finish(false))
		}
	}
	warnings, err := writeOfficial(request.Staging)
	if err != nil || deferredExclusion == nil {
		keep := err == nil && keepFinal
		finishErr := finish(keep)
		if keep {
			x.reportCleanup(finishErr, "finish-xxmi-importer-defender-exclusion")
			return warnings, nil
		}
		return warnings, errors.Join(err, finishErr)
	}
	*deferredExclusion = func(saved bool) error {
		x.defenderMu.Lock()
		defer x.defenderMu.Unlock()
		if !saved {
			return finish(false)
		}
		return x.commitImporterDLLExclusion(
			context.WithoutCancel(ctx),
			client,
			importer,
			folder,
			source.officialDLL,
			finish,
		)
	}
	return warnings, nil
}

func (x *XXMI) commitImporterDLLExclusion(
	ctx context.Context, client *db.Client, importer, folder string, officialDLL []byte, finish func(bool) error,
) error {
	enabled, err := defenderExclusionsEnabled(ctx, client)
	if err != nil || !enabled {
		return errors.Join(err, finish(false))
	}
	current, err := x.GetImporterConfig(ctx, importer)
	if err != nil {
		return errors.Join(err, finish(false))
	}
	resolved, err := platform.FinalPath(current.ImporterFolder)
	if err != nil || !current.Enabled || current.Mode != RuntimeXXMI || current.Migoto.UnsafeMode ||
		!platform.SamePathFold(folder, resolved) {
		return errors.Join(err, finish(false))
	}
	if err := x.reconcileDefenderImporterExclusion(ctx, client, importer, current, true); err != nil {
		return errors.Join(err, finish(false))
	}
	if err := validateOfficialImporterDLL(current.ImporterFolder, officialDLL); err != nil {
		return errors.Join(err, finish(false))
	}
	return finish(true)
}

func (x *XXMI) validateImporterExclusionConfig(
	ctx context.Context, requested, current ImporterConfig, action runtimeDeploymentAction,
) error {
	changed := !current.Enabled || current.Mode != RuntimeXXMI ||
		!platform.SamePathFold(current.ImporterFolder, requested.ImporterFolder)
	if action == runtimeDeploy {
		custom, err := x.customDLLID(ctx, current)
		if err != nil {
			return err
		}
		changed = changed || custom != "" || current.Migoto.UnsafeMode != requested.Migoto.UnsafeMode
	}
	if changed {
		return errors.New("XXMI importer no longer uses the official DLL at this path")
	}
	return nil
}

func waitForImporterDLL(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		_, err := os.Lstat(path)
		if !IsAntivirusBlockedFile(err) {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return ctx.Err()
			}
			return fmt.Errorf("wait for Defender to release the previous importer DLL: %w", err)
		case <-ticker.C:
		}
	}
}
