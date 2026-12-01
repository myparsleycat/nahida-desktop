package frameinterp

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/derivedmod"
)

const manifestVersion = 2

// manifest is written to the root of every folder the converter makes.
type manifest struct {
	derivedmod.Header
	Tracks []TrackSummary `json:"tracks"`
	Kept   []Kept         `json:"kept"`
}

func newManifest(p *plan) manifest {
	return manifest{
		Tracks: p.summaries(),
		Kept:   append([]Kept{}, p.kept...),
	}
}

// readManifest returns the manifest of the folder at root, or false when it
// has none.
func readManifest(root string) (manifest, bool, error) {
	raw, err := os.ReadFile(filepath.Join(root, frameInterpKind.ManifestFile))
	if errors.Is(err, os.ErrNotExist) {
		return manifest{}, false, nil
	}
	if err != nil {
		return manifest{}, false, err
	}
	// A file that does not decode is not the converter's, like one of
	// another kind.
	var m manifest
	if json.Unmarshal(raw, &m) != nil {
		m = manifest{}
	}
	return m, m.Kind == frameInterpKind.ManifestKind, nil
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
	path := filepath.Join(root, frameInterpKind.ManifestFile)
	if create {
		return derivedmod.WriteNew(frameInterpKind, path, func(w io.Writer) error {
			_, err := w.Write(raw)
			return err
		})
	}
	return platform.WriteFileAtomic(path, raw, 0o644)
}
