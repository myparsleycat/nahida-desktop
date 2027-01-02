package xxmi

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
