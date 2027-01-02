package xxmi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/elevated"
	"nahida.live/desktop/internal/github"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

func (x *XXMI) installBuiltinImporterPackage(
	ctx context.Context, spec importerPackageSpec, cfg ImporterConfig, input InstallImporterPackageInput,
	lease *elevated.FileLease, watch *infra.StallWatch,
) (returnErr error) {
	ctx = infra.WithGitHubOperation(ctx, "xxmi-install-importer-package")
	stage := "validate"
	if watch == nil {
		watch = infra.NewStallWatch(x.log, "XXMI.installImporterPackage", "install-importer-package", map[string]any{
			"importer": spec.key, "version": installDiagnosticValue(input.Version),
		})
		defer watch.Stop()
	}
	watch.Stage(stage)
	setStage := func(next string) {
		stage = next
		watch.Stage(next)
	}
	rollbackState := "not-started"
	defer func() {
		if returnErr == nil {
			return
		}
		fields := map[string]any{
			"importer": spec.key, "version": input.Version, "importer_path": cfg.ImporterFolder,
			"rollback": rollbackState, "packageSource": spec.id,
		}
		x.describeImporterFolderInUse(ctx, returnErr, fields, watch)
		returnErr = infra.ReportError(x.log, returnErr, "XXMI.installBuiltinImporterPackage", infra.Diagnostic{
			Operation: "install-importer-package", Stage: stage, Fields: fields,
		})
	}()
	if err := ValidateImporterSettings(spec.key, cfg); err != nil {
		return err
	}
	if err := validateImporterFolderTarget(cfg.ImporterFolder); err != nil {
		return err
	}
	if input.repair != nil {
		if err := x.checkPackageRepair(ctx, spec, cfg, input.repair); err != nil {
			return err
		}
	}
	version := normalizeVersion(input.Version)
	if version == "" {
		return errors.New("invalid importer package version")
	}
	setStage("download")
	workDir, err := os.MkdirTemp("", "nahida-xxmi-importer-")
	if err != nil {
		return err
	}
	defer func() {
		watch.Stage("remove-work-dir")
		x.reportCleanup(os.RemoveAll(workDir), "InstallImporterPackage")
	}()
	archive := input.archive
	if archive == nil {
		archive = &packageArchive{path: filepath.Join(workDir, "package.zip")}
		if err := x.preparePackage(ctx, spec, input, archive); err != nil {
			return err
		}
	}
	zipPath, verification := archive.path, archive.verification
	if input.archive != nil {
		info, err := os.Lstat(zipPath)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > 1<<30 {
			return errors.New("invalid staged package")
		}
		data, err := os.ReadFile(zipPath)
		if err != nil {
			return err
		}
		if hashBytes(data) != verification.Digest {
			return errors.New("staged package changed before installation")
		}
	}
	if verification.Source != spec.id || verification.Version != version {
		return errors.New("package selection changed during update")
	}
	setStage("extract")
	extractedPath, err := x.archive.Extract(
		ctx,
		zipPath,
		filepath.Join(workDir, "extracted"),
		infra.ExtractOptions{},
		nil,
	)
	if err != nil {
		return err
	}
	stagingDir := filepath.Join(workDir, "staging")
	if err := copyTreeContext(ctx, extractedPath, stagingDir); err != nil {
		return err
	}
	stagedVersion, err := parseImporterVersionFile(filepath.Join(stagingDir, spec.versionFile), spec.versionPattern)
	if IsFileBlock(err) {
		return err
	}
	if err != nil || normalizeVersion(stagedVersion) != version {
		return fmt.Errorf("importer package version mismatch: expected %s", version)
	}
	setStage("prepare-transaction")
	if err := os.MkdirAll(filepath.Dir(cfg.ImporterFolder), 0o700); err != nil {
		return err
	}
	restoreAccess, releaseAccess := x.importerAccessRestorer(lease)
	defer releaseAccess()
	transaction, err := beginImporterInstallTransaction(ctx, cfg.ImporterFolder, "", spec.key, restoreAccess)
	if err != nil {
		return err
	}
	// The watch names cleanup stages apart from the failed one, which stays in stage for the error report.
	defer func() {
		watch.Stage("cleanup-transaction")
		x.reportCleanup(transaction.Close(), "InstallImporterPackage")
	}()
	prepared := false
	committed := false
	defer func() {
		if !prepared || committed {
			return
		}
		watch.Stage("rollback")
		rollbackState = "rolling-back"
		if err := transaction.rollback(); err != nil {
			rollbackState = "rollback-failed"
			returnErr = errors.Join(ErrUpdateRollback, returnErr, err)
			return
		}
		rollbackState = "rolled-back"
	}()
	stageRoot, err := transaction.prepare(ctx)
	if err != nil {
		prepared = transaction.state != ""
		return err
	}
	prepared = true
	iniBackup, err := transaction.readLiveFile("d3dx.ini")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = stageRoot.Close()
		return err
	}
	if iniBackup != nil {
		if _, err := x.backupImporterINI(spec.key, iniBackup); err != nil {
			_ = stageRoot.Close()
			return err
		}
	}
	setStage("pre-install")
	packageRoot, err := openInstallRoot(stagingDir)
	if err != nil {
		_ = stageRoot.Close()
		return err
	}
	defer func() { _ = packageRoot.Close() }()
	if _, err := transaction.dropDeletes(packageRoot, "PreInstall"); err != nil {
		_ = stageRoot.Close()
		return err
	}
	setStage("copy-package")
	if err := copyTreeRoots(ctx, packageRoot, stageRoot, shouldSkipImporterMods); err != nil {
		_ = stageRoot.Close()
		return err
	}
	if _, err := stageRoot.root.Stat(spec.versionFile); err != nil {
		_ = stageRoot.Close()
		path := filepath.Join(stageRoot.path, spec.versionFile)
		if errors.Is(err, os.ErrNotExist) {
			return &MissingWrittenFileError{Path: path, Err: err}
		}
		if platform.IsAntivirusBlockedFile(err) {
			return &os.PathError{Op: "stat", Path: path, Err: err}
		}
		return err
	}
	setStage("post-install")
	if err := transaction.applyDeletes(ctx, stageRoot, stageRoot, "PostInstall"); err != nil {
		_ = stageRoot.Close()
		return err
	}
	transaction.keepLiveINI = input.repair != nil
	if !transaction.keepLiveINI && !cfg.OverwriteINI && iniBackup != nil {
		if err := stageRoot.writeFileAtomic(ctx, "d3dx.ini", bytes.NewReader(iniBackup), 0o600, nil); err != nil {
			_ = stageRoot.Close()
			return err
		}
	}
	if len(input.D3DX) > 0 {
		if err := x.applyD3DXOptions(ctx, spec.key, stageRoot.path, input.D3DX); err != nil {
			_ = stageRoot.Close()
			return err
		}
	}
	verificationData, err := json.Marshal(verification)
	if err != nil {
		_ = stageRoot.Close()
		return err
	}
	if err := stageRoot.writeFileAtomic(
		ctx,
		packageVerificationName,
		bytes.NewReader(verificationData),
		0o600,
		nil,
	); err != nil {
		_ = stageRoot.Close()
		return err
	}
	if _, err := stageRoot.root.Stat("Mods"); errors.Is(err, os.ErrNotExist) {
		if err := stageRoot.root.Mkdir("Mods", 0o755); err != nil {
			_ = stageRoot.Close()
			return err
		}
	} else if err != nil {
		_ = stageRoot.Close()
		return err
	}
	if err := stageRoot.Close(); err != nil {
		return err
	}
	setStage("commit")
	if input.repair != nil {
		if !os.SameFile(transaction.liveIdentity, input.repair.folder) {
			return ErrPackageRepairChanged
		}
		current, err := x.GetImporterConfig(ctx, spec.key)
		if err != nil {
			return err
		}
		if err := x.checkPackageRepair(ctx, spec, current, input.repair); err != nil {
			return err
		}
	}
	if _, _, err := transaction.commit(ctx, nil); err != nil {
		return err
	}
	if input.Config != nil {
		setStage("save-config")
		// Importer maintenance is still active; resuming it restarts the importer consumers.
		if _, err := x.saveImporterConfig(ctx, spec.key, cfg, nil); err != nil {
			return err
		}
	}
	committed = true
	rollbackState = "committed"
	if transaction.batchID != "" {
		return nil
	}
	watch.Stage("finish-transaction")
	x.reportCleanup(transaction.finish(), "InstallImporterPackage")
	return nil
}

// describeImporterFolderInUse fills the processes of an importer folder in use into err and adds them and the
// searched folder to the diagnostic fields.
func (x *XXMI) describeImporterFolderInUse(
	ctx context.Context, err error, fields map[string]any, watch *infra.StallWatch,
) {
	inUse, ok := errors.AsType[*ImporterFolderInUseError](err)
	if !ok || inUse.folder == "" {
		return
	}
	if watch != nil {
		watch.Stage("identify-locking-processes")
	}
	x.identifyImporterLockingProcesses(ctx, inUse)
	fields["resolved_importer_path"] = inUse.folder
	if len(inUse.Processes) > 0 {
		fields["locking_processes"] = inUse.Processes
	}
}

func (x *XXMI) identifyImporterLockingProcesses(ctx context.Context, inUse *ImporterFolderInUseError) {
	if x.findImporterLockingProcesses == nil || ctx.Err() != nil {
		return
	}
	const budget = 2 * time.Second

	acquireCtx, cancelAcquire := context.WithTimeout(ctx, budget)
	release, err := diskio.AcquireDir(acquireCtx, inUse.folder)
	cancelAcquire()
	if err != nil {
		return
	}
	defer release()

	// A lookup that passes its deadline keeps whatever it already found; only cancelling the install discards it.
	lookupCtx, cancelLookup := context.WithTimeout(ctx, budget)
	defer cancelLookup()
	processes := x.findImporterLockingProcesses(lookupCtx, inUse.folder)
	if ctx.Err() == nil {
		inUse.Processes = processes
	}
}

func verifyReleaseDigest(release github.Release, assetName string, data []byte) (bool, error) {
	for _, asset := range release.Assets {
		if asset.Name != assetName || asset.Digest == "" {
			continue
		}
		err := verifyAssetDigest(asset.Digest, data)
		return err == nil, err
	}
	return false, nil
}

func verifyAssetDigest(digest string, data []byte) error {
	want, ok := strings.CutPrefix(digest, "sha256:")
	if !ok {
		return errors.New("unsupported release asset digest")
	}
	got := sha256.Sum256(data)
	if !strings.EqualFold(want, hex.EncodeToString(got[:])) {
		return errors.New("release asset digest mismatch")
	}
	return nil
}

type packageArchive struct {
	path         string
	verification PackageVerification
}

func (x *XXMI) preparePackage(
	ctx context.Context,
	spec importerPackageSpec,
	input InstallImporterPackageInput,
	archive *packageArchive,
) error {
	zipPath := archive.path
	version := normalizeVersion(input.Version)
	releases, err := x.github.AllReleases(ctx, spec.repo)
	if err != nil {
		return err
	}
	var release *github.Release
	for i := range releases {
		if normalizeVersion(releases[i].TagName) == version {
			release = &releases[i]
			break
		}
	}
	if release == nil {
		return fmt.Errorf("importer %s release %s not found", spec.key, version)
	}
	assetName := fmt.Sprintf(spec.assetFormat, version)
	id := releaseIdentity{"importer:" + spec.key, spec.id, version}
	var declaration signedDeclaration
	if id.required() {
		declaration, err = x.releaseDeclaration(ctx, id, *release)
		if err != nil {
			return err
		}
		assetName = declaration.Asset
	}
	assetURL := releaseAssetURL(*release, assetName)
	if assetURL == "" {
		return fmt.Errorf("importer %s asset %s not found", spec.key, assetName)
	}
	var signature, bundleURL string
	digested := false
	switch {
	case spec.attestation != nil:
		bundleURL = releaseAssetURL(*release, fmt.Sprintf(spec.attestation.bundleFormat, version))
	case spec.digestTrusted:
		digested = releaseAssetDigested(*release, assetName)
	default:
		signature = releaseSignature(release.Body)
	}
	if signature == "" && bundleURL == "" && !digested && !input.AllowUnsigned {
		return errors.New("XXMI_UNSIGNED_RELEASE")
	}

	if err := x.downloadPackageFile(
		ctx,
		ImporterPackageID(spec.key, spec.id), version,
		github.FileRequest{Repo: spec.repo, URL: assetURL, Destination: zipPath},
	); err != nil {
		return err
	}

	zipInfo, err := os.Stat(zipPath)
	if err != nil {
		return err
	}
	if !zipInfo.Mode().IsRegular() || zipInfo.Size() > 1<<30 {
		return errors.New("importer package is not a regular file or exceeds size limit")
	}
	zipBytes, err := os.ReadFile(zipPath)
	if err != nil {
		return err
	}
	verification := PackageVerification{Version: version, Source: spec.id}
	switch {
	case declaration.Digest != "":
		if hashBytes(zipBytes) != declaration.Digest {
			return errors.New("package does not match its attested compatibility declaration")
		}
		verification.Method = "provenance"
		verification.Digest = declaration.Digest
	case bundleURL != "":
		bundle, err := x.github.FetchFile(ctx, spec.repo, bundleURL, maxAttestationBytes)
		if err == nil {
			digest := sha256.Sum256(zipBytes)
			_, err = x.verifyProvenance(ctx, provenanceClaim{
				signers: []provenanceSigner{{
					build: spec.attestation.build, versionSubject: spec.attestation.versionSubject,
				}},
				asset: assetName, digest: digest[:], version: version,
			}, []json.RawMessage{bundle}, trustRefreshed)
		}
		if err != nil {
			return infra.AnnotateError(err, infra.Diagnostic{
				Operation: "install-importer-package", Stage: "verify-provenance",
				Fields: map[string]any{"bundle_url": infra.SanitizeLogURL(bundleURL)},
			})
		}
		verification.Method = "provenance"
	case signature != "":
		if err := verifyPackageSignature(spec.publicKey, signature, zipBytes); err != nil {
			return err
		}
		verification.Method = "ecdsa"
	default:
		verifiedDigest, err := verifyReleaseDigest(*release, assetName, zipBytes)
		if err != nil {
			return err
		}
		if !verifiedDigest && !input.AllowUnsigned {
			return errors.New("XXMI_UNSIGNED_RELEASE")
		}
		verification.Method = "none"
		if verifiedDigest {
			verification.Method = "digest"
		}
	}

	if input.archive != nil && verification.Digest == "" {
		verification.Digest = hashBytes(zipBytes)
	}
	archive.verification = verification
	return nil
}
