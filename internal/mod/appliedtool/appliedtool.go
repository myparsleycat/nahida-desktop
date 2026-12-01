// Package appliedtool holds the traces mod tools leave in a mod's nhd.json and
// root folder and detects them. The tool packages write these traces and the mod scanner
// reads them; neither depends on the other.
package appliedtool

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	BodyShape     = "body-shape"
	TouchProfile  = "touch-profile"
	LiquidEmitter = "liquid-emitter"
	ComputeAnim   = "compute-anim"
	VideoTexture  = "video-texture"

	BodyShapeChangeLogFile   = "변경사항.txt"
	BodyShapeChangeLogHeader = "[체형 수정 내역]"

	// Top-level keys of the mod's nhd.json that hold each tool's record.
	TouchProfileKey  = "touchProfile"
	LiquidEmitterKey = "liquidEmitter"
	ComputeAnimKey   = "computeAnim"
	VideoTextureKey  = "videoTexture"

	// Root files that released versions write for these tools; Detect and the tools still read them.
	LegacyTouchProfileFile = ".nahida-touch-profile.json"
	LegacyTouchProfileKind = "nahida-touch-profile"
	LegacyLiquidMarkerFile = ".nahida-liquid.json"
)

// LiquidMarker is the part of the liquid emitter's record that tells whether the mod holds emitters.
type LiquidMarker struct {
	ModKey string `json:"modKey"`
	Empty  bool   `json:"empty"`
}

// Active reports whether the marker belongs to a mod with emitters.
func (m LiquidMarker) Active() bool {
	return m.ModKey != "" && !m.Empty
}

// RecordKeys returns the nhd.json keys of every tool record.
func RecordKeys() []string {
	return []string{TouchProfileKey, LiquidEmitterKey, ComputeAnimKey, VideoTextureKey}
}

type toolRecords struct {
	TouchProfile  json.RawMessage `json:"touchProfile"`
	LiquidEmitter json.RawMessage `json:"liquidEmitter"`
	ComputeAnim   json.RawMessage `json:"computeAnim"`
	VideoTexture  json.RawMessage `json:"videoTexture"`
}

// Detect returns the tools whose output is in modPath, given the contents of
// its nhd.json (nil when it has none). A copy made by another tool keeps the
// earlier tool's edits, so each trace counts on its own. Unlike the tools' own
// inspections, it reads only root files, which keeps it cheap enough for every
// mod of a list. Contents that are not a JSON object count as no records.
func Detect(modPath string, metadata []byte) ([]string, error) {
	var tools []string
	var errs []error
	read := func(name string) []byte {
		raw, err := os.ReadFile(filepath.Join(modPath, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("read %s of %s: %w", name, modPath, err))
		}
		return raw
	}
	var records toolRecords
	if metadata != nil && json.Unmarshal(metadata, &records) != nil {
		records = toolRecords{}
	}

	// The file name is generic, so only the header identifies the tool's log.
	if strings.HasPrefix(string(read(BodyShapeChangeLogFile)), BodyShapeChangeLogHeader) {
		tools = append(tools, BodyShape)
	}

	if present(records.TouchProfile) {
		tools = append(tools, TouchProfile)
	} else {
		var manifest struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(read(LegacyTouchProfileFile), &manifest) == nil && manifest.Kind == LegacyTouchProfileKind {
			tools = append(tools, TouchProfile)
		}
	}

	if present(records.ComputeAnim) {
		tools = append(tools, ComputeAnim)
	}
	if present(records.VideoTexture) {
		tools = append(tools, VideoTexture)
	}

	// The liquid emitter deletes the legacy file when it stores the record, so a file next to a record was
	// written later by an older version and wins.
	liquid := read(LegacyLiquidMarkerFile)
	if liquid == nil {
		liquid = records.LiquidEmitter
	}
	var marker LiquidMarker
	if json.Unmarshal(liquid, &marker) == nil && marker.Active() {
		tools = append(tools, LiquidEmitter)
	}
	return tools, errors.Join(errs...)
}

func present(value json.RawMessage) bool {
	trimmed := bytes.TrimSpace(value)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}
