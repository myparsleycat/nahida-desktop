package mod

import (
	"encoding/json"
	"os"
	"path/filepath"

	"nahida.live/desktop/internal/mod/metadata"
)

// downloadKeys are the nhd.json keys of metadata.DirectDownload and metadata.GameBananaDownload.
var downloadKeys = []string{"id", "source", "downloadedAt", "mod", "author", "file"}

// writeDownloadMetadataToPaths records the download in the nhd.json of every folder it produced. A downloaded
// folder gets a new document. A folder that only received loose files existed before, so its other keys are
// kept and only the download keys are replaced.
func writeDownloadMetadataToPaths[T any](paths []string, report func(error), makeDocument func() T) error {
	dirs := make([]string, 0, len(paths))
	downloaded := make(map[string]bool, len(paths))
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		dir := path
		if !info.IsDir() {
			dir = filepath.Dir(path)
		}
		if _, ok := downloaded[dir]; !ok {
			dirs = append(dirs, dir)
		}
		downloaded[dir] = downloaded[dir] || info.IsDir()
	}

	return metadata.UpsertBatch(dirs, func(dir string, current []byte) ([]byte, error) {
		raw, err := json.Marshal(makeDocument())
		if err != nil || downloaded[dir] {
			return raw, err
		}
		// Unmarshal checks the whole input first, so contents that are not an object leave the map nil.
		var existing map[string]json.RawMessage
		_ = json.Unmarshal(current, &existing)
		if existing == nil {
			return raw, nil
		}
		var document map[string]json.RawMessage
		if err := json.Unmarshal(raw, &document); err != nil {
			return nil, err
		}
		for _, key := range downloadKeys {
			delete(existing, key)
		}
		for key, value := range document {
			existing[key] = value
		}
		return json.Marshal(existing)
	}, report)
}
