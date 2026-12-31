package xxmi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

const packageVerificationName = ".nahida-package-verification.json"

const packageRepairHelp = ". Check the d3dx.ini overwrite setting, then use Tools > Maintenance > Repair package"

var (
	ErrPackageRepairRequired = errors.New("package digest missing" + packageRepairHelp)
	ErrPackageRecordMissing  = errors.New("package verification record missing" + packageRepairHelp)
	ErrPackageRecordInvalid  = errors.New("invalid package verification record" + packageRepairHelp)
	ErrPackageMismatch       = errors.New("installed package differs from signed release")
	ErrPackageRepairChanged  = errors.New("package selection or installation changed during repair")
)

type PackageRepairError struct {
	Err error
}

func (e *PackageRepairError) Error() string {
	return "repair importer package: " + e.Err.Error()
}

func (e *PackageRepairError) Unwrap() error {
	return e.Err
}

type PackageVerification struct {
	Digest  string `json:"digest,omitempty"`
	Version string `json:"version"`
	Method  string `json:"method"`
	// Source is the package source the release came from; a record without one is of the official source.
	Source string `json:"source,omitempty"`
}

func (record *PackageVerification) check(id releaseIdentity, readErr error) error {
	switch {
	case readErr != nil:
		return fmt.Errorf("%w: %w", ErrPackageRecordInvalid, readErr)
	case record == nil:
		return ErrPackageRecordMissing
	case record.Source != id.Source:
		return fmt.Errorf("%w: source mismatch", ErrPackageMismatch)
	case normalizeVersion(record.Version) != id.Version:
		return fmt.Errorf("%w: version mismatch", ErrPackageMismatch)
	case record.Digest == "" && record.Method == "provenance":
		return ErrPackageRepairRequired
	case record.Digest == "":
		return fmt.Errorf("%w: missing digest for %s", ErrPackageRecordInvalid, record.Method)
	}
	return nil
}

func (x *XXMI) GetImporterPackageVerification(ctx context.Context, key string) (*PackageVerification, error) {
	cfg, err := x.GetImporterConfig(ctx, key)
	if err != nil {
		return nil, err
	}
	spec, ok := lookupImporterPackage(key)
	if !ok {
		return nil, fmt.Errorf("unknown importer %q", key)
	}
	record, err := readPackageVerification(cfg.ImporterFolder)
	if err != nil || record == nil {
		return nil, err
	}
	installed, source := installedImporterPackage(cfg.ImporterFolder, spec)
	if record.Source == "" {
		record.Source = spec.id
	}
	if installed == nil || *installed != record.Version || record.Source != source {
		return nil, nil
	}
	return record, nil
}

// readPackageVerification returns the record the last installation into the importer folder left, or nil when
// there is none. It may be of another version than the package files now in the folder.
func readPackageVerification(importerFolder string) (*PackageVerification, error) {
	root, err := openInstallRoot(importerFolder)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	data, _, err := root.readFile(packageVerificationName)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) > 4096 {
		return nil, errors.New("package verification record exceeds size limit")
	}
	var record PackageVerification
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, fmt.Errorf("decode package verification record: %w", err)
	}
	switch record.Method {
	case "provenance", "ecdsa", "digest", "none":
	default:
		return nil, errors.New("invalid package verification method")
	}
	return &record, nil
}
