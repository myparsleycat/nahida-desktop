package frameinterp

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"nahida.live/desktop/internal/mod/appliedtool"
	"nahida.live/desktop/internal/platform"
)

const manifestVersion = 2

// manifest is written to the root of every folder the converter makes.
type manifest struct {
	Kind           string         `json:"kind"`
	Version        int            `json:"version"`
	Converter      string         `json:"converter"`
	ModPath        string         `json:"modPath"`
	Source         string         `json:"source,omitempty"`
	SourceID       string         `json:"sourceId,omitempty"`
	GeneratedID    string         `json:"generatedId,omitempty"`
	ReenableSource bool           `json:"reenableSource,omitempty"`
	Tracks         []TrackSummary `json:"tracks"`
	Kept           []Kept         `json:"kept"`
}

func newManifest(p *plan, modPath string) manifest {
	return manifest{
		Kind:      appliedtool.FrameInterpManifestKind,
		Version:   manifestVersion,
		Converter: ConverterVersion,
		ModPath:   modPath,
		Tracks:    p.summaries(),
		Kept:      append([]Kept{}, p.kept...),
	}
}

// readManifest returns the manifest of the folder at root, or false when it
// has none.
func readManifest(root string) (manifest, bool, error) {
	raw, err := os.ReadFile(filepath.Join(root, appliedtool.FrameInterpManifestFile))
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
	return m, m.Kind == appliedtool.FrameInterpManifestKind, nil
}

func writeManifest(root string, m manifest, create bool) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	path := filepath.Join(root, appliedtool.FrameInterpManifestFile)
	if create {
		return writeNewOutput(path, func(w io.Writer) error {
			_, err := w.Write(raw)
			return err
		})
	}
	return platform.WriteFileAtomic(path, raw, 0o644)
}
