package videotexture

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/derivedmod"
)

const manifestVersion = 1

type manifest struct {
	derivedmod.Header
	Videos       []VideoSummary `json:"videos"`
	Kept         []Kept         `json:"kept"`
	SourceBytes  int64          `json:"sourceBytes"`
	RemovedBytes int64          `json:"removedBytes"`
	Timing       string         `json:"timing"`
	AssumedFPS   float64        `json:"assumedFPS"`
}

func readManifest(root string) (manifest, bool, error) {
	raw, err := os.ReadFile(filepath.Join(root, kind.ManifestFile))
	if errors.Is(err, os.ErrNotExist) {
		return manifest{}, false, nil
	}
	if err != nil {
		return manifest{}, false, err
	}
	var m manifest
	if json.Unmarshal(raw, &m) != nil {
		m = manifest{}
	}
	return m, m.Kind == kind.ManifestKind, nil
}

func readManifestHeader(root string) (derivedmod.Header, bool, error) {
	m, generated, err := readManifest(root)
	return m.Header, generated, err
}

func writeManifest(root string, m manifest, create bool) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	path := filepath.Join(root, kind.ManifestFile)
	if create {
		return derivedmod.WriteNew(kind, path, func(w io.Writer) error {
			_, err := w.Write(raw)
			return err
		})
	}
	return platform.WriteFileAtomic(path, raw, 0o644)
}
