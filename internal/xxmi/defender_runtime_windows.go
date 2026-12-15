package xxmi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/db"
	"nahida.live/desktop/internal/elevated"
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
		return nil, fmt.Errorf("%w: %w", ErrLibsVerification, err)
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

func lockOfficialImporterDLL(root *installRoot, path string, want []byte) (_ *os.File, returnErr error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	// Keep the verified file from being replaced while Defender checks its path.
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(handle), path)
	defer func() {
		if returnErr != nil {
			returnErr = errors.Join(returnErr, file.Close())
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if err := validateInstallFile(info, path); err != nil {
		return nil, err
	}
	installed, err := root.root.Lstat(customDLLName)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, installed) {
		return nil, errors.New("deployed d3d11.dll changed while preparing launch")
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(len(want))+1))
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(data, want) {
		return nil, errors.New("deployed d3d11.dll differs from the verified XXMI release")
	}
	return file, nil
}

func (x *XXMI) deployOfficialImporterDLL(
	ctx context.Context,
	importer string,
	cfg ImporterConfig,
	source runtimeFileSource,
	previous runtimeManifest,
	action runtimeDeploymentAction,
	lease *elevated.FileLease,
	deploy func(*installTempFile) ([]string, error),
	deferredExclusion *func(bool) error,
) ([]string, error) {
	writeOfficial := func(temporary *installTempFile) ([]string, error) {
		warnings, err := deploy(temporary)
		if err == nil {
			if err := validateOfficialImporterDLL(cfg.ImporterFolder, source.officialDLL); err != nil {
				return warnings, fmt.Errorf(LaunchBlockerRuntime+": %w", err)
			}
		}
		return warnings, err
	}
	root, err := openInstallRoot(cfg.ImporterFolder)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	got, _, readErr := root.readFile(customDLLName)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) && !IsAntivirusBlockedFile(readErr) {
		return nil, readErr
	}
	matches := readErr == nil && bytes.Equal(got, source.officialDLL)
	if readErr == nil && !matches && preservesUserFile(cfg, previous, nil, customDLLName, hashBytes(got)) {
		if action != runtimeImport {
			if err := x.revokeImporterDLLExclusion(ctx, importer); err != nil {
				return nil, err
			}
		}
		return deploy(nil)
	}
	blocked := IsAntivirusBlockedFile(readErr)
	if blocked && cfg.Migoto.UnsafeMode && previous.Files[customDLLName] == "" {
		return nil, fmt.Errorf(LaunchBlockerRuntime+": %w", readErr)
	}

	x.defenderMu.Lock()
	defer x.defenderMu.Unlock()
	client, err := x.settingsClient()
	if err != nil {
		return nil, err
	}
	enabled, err := defenderExclusionsEnabled(ctx, client)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return writeOfficial(nil)
	}
	if attempt := exclusionAttempt(ctx); attempt != nil && attempt.elevationDeclined.Load() {
		return nil, defenderCancellation{windows.ERROR_CANCELLED}
	}

	folder, err := platform.FinalPath(cfg.ImporterFolder)
	if err != nil {
		return nil, err
	}
	pkg, version, _ := strings.Cut(source.id, "@")
	request := elevated.XXMIDLLExclusion{
		ImporterFolder: folder, Package: pkg, Version: version,
		File: customDLLName,
	}
	final := filepath.Join(folder, customDLLName)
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
			return nil, errors.New("automatic Defender exclusions require a dedicated XXMI importer folder")
		}
	}
	if action != runtimeImport {
		if err := x.reconcileDefenderImporterExclusion(ctx, client, importer, current, true); err != nil {
			return nil, err
		}
	}
	row, err := newDefenderImporterExclusion(importer, folder, hashBytes(source.officialDLL))
	if err != nil {
		return nil, err
	}
	if lease != nil {
		if err := lease.Hold(ctx); err != nil {
			return nil, err
		}
	}
	if blocked {
		if err := waitForImporterDLL(ctx, final); err != nil {
			return nil, err
		}
	}
	var staged *installTempFile
	var lockedDLL *os.File
	if matches {
		lockedDLL, err = lockOfficialImporterDLL(root, final, source.officialDLL)
	} else {
		staged, err = openInstallTempFile(root.root, "", 0o600)
		if err == nil {
			request.Staging = staged.name
		}
	}
	if err != nil {
		return nil, runtimeFileError(err, final)
	}
	var finish func(bool) error
	if staged == nil {
		finish, err = x.beginTrackedDLLExclusion(ctx, client, request, row)
	} else {
		finish, err = x.beginDLLWriteExclusion(ctx, client, request, row, root.root, final)
	}
	if err != nil {
		if lockedDLL != nil {
			return nil, errors.Join(err, lockedDLL.Close())
		}
		return nil, errors.Join(err, staged.cleanup(false))
	}
	warnings, err := writeOfficial(staged)
	if lockedDLL != nil {
		err = errors.Join(err, lockedDLL.Close())
	}
	if staged != nil {
		err = errors.Join(err, staged.cleanup(false))
	}
	if err != nil || deferredExclusion == nil {
		keep := err == nil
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
	if err != nil || !current.Enabled || current.Mode != RuntimeXXMI ||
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
