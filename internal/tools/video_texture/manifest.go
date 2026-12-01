package videotexture

import (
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
