package togglepersist

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"nahida.live/desktop/internal/appdata"
)

func (t *Service) UseAppData(data *appdata.Store) { t.persist.appData = data }

func (importer persistImporter) historyPath() string {
	id := sha256.Sum256([]byte(fileKey(importer.Folder)))
	return filepath.Join(appdata.ToolsDir, "toggle-persist", fmt.Sprintf("%x.json", id))
}

func (e *persistEngine) saveHistory(importer persistImporter, values map[string]savedAssignment) {
	if e.appData == nil {
		return
	}
	raw, err := json.Marshal(values)
	if err == nil {
		err = e.appData.WriteFile(importer.historyPath(), raw, 0o600)
	}
	if err != nil {
		e.logError("Error saving persist history for "+importer.Folder+": "+err.Error(), err)
	}
}

func (e *persistEngine) restoreHistory(importer persistImporter, values map[string]savedAssignment) {
	if e.appData == nil {
		return
	}
	var previous map[string]savedAssignment
	raw, err := e.appData.ReadFile(importer.historyPath())
	if err == nil {
		err = json.Unmarshal(raw, &previous)
	}
	if errors.Is(err, os.ErrNotExist) {
		e.saveHistory(importer, values)
		return
	}
	if err != nil {
		e.logError("Error loading persist history for "+importer.Folder+": "+err.Error(), err)
	}
	for key, current := range values {
		if err != nil {
			current.ChangedAt = time.Time{}
		} else if old, ok := previous[key]; ok && old.Value == current.Value && old.ChangedAt.Before(current.ChangedAt) {
			current.ChangedAt = old.ChangedAt
		}
		values[key] = current
	}
}
