package derivedmod

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

type Header struct {
	Kind           string `json:"kind"`
	Version        int    `json:"version"`
	Converter      string `json:"converter"`
	ModPath        string `json:"modPath"`
	Source         string `json:"source,omitempty"`
	SourceID       string `json:"sourceId,omitempty"`
	GeneratedID    string `json:"generatedId,omitempty"`
	ReenableSource bool   `json:"reenableSource,omitempty"`
}

func (m Header) HasIdentity(version int) bool {
	return m.Version == version && m.Source != "" &&
		m.SourceID != "" && m.GeneratedID != "" && m.SourceID != m.GeneratedID
}

func (k Kind) IsRestoreOverlap(err error) bool {
	return errors.Is(err, infra.ContractError(k.Code("RESTORE_OVERLAP")))
}

func managedFolder(modsRoot, path string) (physical, id string, err error) {
	physical, id, err = platform.RegularDirectoryIdentity(path)
	if err != nil {
		return "", "", err
	}
	if !platform.SameOrChildPath(modsRoot, physical) || platform.SamePathFold(modsRoot, physical) {
		return "", "", fmt.Errorf("folder %q is outside the managed descendants of %q", path, modsRoot)
	}
	return physical, id, nil
}

func requireFolder(modsRoot, path, want string) (string, error) {
	physical, id, err := managedFolder(modsRoot, path)
	if err != nil {
		return "", err
	}
	if id != want {
		return "", fmt.Errorf("%w: %q", platform.ErrDirectoryIdentity, path)
	}
	return physical, nil
}

func MatchesFolder(modsRoot, path, want string) bool {
	_, err := requireFolder(modsRoot, path, want)
	return err == nil
}

func (k Kind) VerifyRestorePair(modsRoot, generated, source string, m Header) error {
	copyPath, err := requireFolder(modsRoot, generated, m.GeneratedID)
	if err != nil {
		return infra.WithCause(infra.ContractError(k.Code("RESTORE_IDENTITY")+":"+generated), err)
	}
	sourcePath, err := requireFolder(modsRoot, source, m.SourceID)
	if err != nil {
		return infra.WithCause(infra.ContractError(k.Code("SOURCE_MISSING")+":"+source), err)
	}
	if platform.SameOrChildPath(copyPath, sourcePath) || platform.SameOrChildPath(sourcePath, copyPath) {
		return fmt.Errorf("%w:%s", infra.ContractError(k.Code("RESTORE_OVERLAP")), source)
	}
	return nil
}

func (s *Lifecycle) CheckSourceSnapshot(ctx context.Context, root, expected string) error {
	scan, err := ScanTree(ctx, root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return infra.WithCause(infra.ContractError(s.kind.Code("SOURCE_CHANGED")+":"+root), err)
		}
		return err
	}
	if scan.Files != expected {
		return infra.ContractError(s.kind.Code("SOURCE_CHANGED") + ":" + root)
	}
	return nil
}

func LocateSource(ctx context.Context, modsRoot string, m Header) (string, bool) {
	if MatchesFolder(modsRoot, m.Source, m.SourceID) {
		return m.Source, true
	}
	path, err := findSiblingFolder(ctx, modsRoot, filepath.Dir(m.Source), m.SourceID)
	return path, err == nil
}

func findSiblingFolder(ctx context.Context, modsRoot, parent, id string) (string, error) {
	physical, err := platform.FinalPath(parent)
	if err != nil {
		return "", err
	}
	if !platform.SameOrChildPath(modsRoot, physical) {
		return "", fmt.Errorf("%w: %q", platform.ErrDirectoryIdentity, parent)
	}
	release, err := diskio.AcquireDir(ctx, physical)
	if err != nil {
		return "", err
	}
	defer release()
	entries, err := os.ReadDir(parent)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(parent, entry.Name())
		if MatchesFolder(modsRoot, path, id) {
			return path, nil
		}
	}
	return "", fmt.Errorf("%w: directory ID %s in %q", os.ErrNotExist, id, parent)
}

func (s *Lifecycle) holdCompression(ctx context.Context, path string) (func(), error) {
	if s.hold == nil {
		return func() {}, nil
	}
	return s.hold.HoldCompression(ctx, path)
}

// SiblingName returns a name for a new folder in parent that no entry there
// has.
func (s *Lifecycle) SiblingName(parent, name string) (string, error) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return filepath.Join(parent, s.fs.GetUniqueName(name, names)), nil
}
