package computeanim

import (
	"nahida.live/desktop/internal/tools/derivedmod"
)

const manifestVersion = 2

// manifest is the record kept in the nhd.json of every folder the converter
// makes.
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
	var m manifest
	generated, err := kind.ReadRecord(root, &m)
	if !generated {
		m = manifest{}
	}
	return m, generated, err
}

func readManifestHeader(root string) (derivedmod.Header, bool, error) {
	m, generated, err := readManifest(root)
	return m.Header, generated, err
}

func writeManifest(root string, m manifest, create bool) error {
	return kind.WriteRecord(root, m, create)
}
