// Package computeanim converts frame-swap animation mods to interpolate
// vertex positions between frames with a compute shader.
package computeanim

import (
	"nahida.live/desktop/internal/tools/derivedmod"
	"nahida.live/desktop/internal/tools/frameswap"
)

const (
	ProgressEvent   = "tools:compute-anim-progress"
	generatedSuffix = " (Interpolated)"
	// ConverterVersion is recorded in the manifest of every converted mod.
	ConverterVersion = "1.6.1"
	// outputDir holds the converter's files inside the converted mod, next to
	// the INI that uses them.
	outputDir = "ComputeAnim"
	// iniParam is the IniParams row the shaders read the phase from.
	iniParam = 187
	// maxFramesBytes bounds the packed frames of one track below the D3D11
	// resource size limit of small GPUs.
	maxFramesBytes    = 512 << 20
	threadsPerGroup   = 64
	maxDispatchGroups = 65535
)

// Error codes carried by infra.ContractError as CODE:detail.
const (
	ErrorUnsupportedGame  = "COMPUTE_ANIM_UNSUPPORTED_GAME"
	ErrorNoAnimation      = "COMPUTE_ANIM_NO_ANIMATION"
	ErrorGeneratedMod     = "COMPUTE_ANIM_GENERATED_MOD"
	ErrorNotGenerated     = "COMPUTE_ANIM_NOT_GENERATED"
	ErrorSourceMissing    = "COMPUTE_ANIM_SOURCE_MISSING"
	ErrorSourceChanged    = "COMPUTE_ANIM_SOURCE_CHANGED"
	ErrorOutputConflict   = "COMPUTE_ANIM_OUTPUT_CONFLICT"
	ErrorInvalidMetadata  = "COMPUTE_ANIM_INVALID_METADATA"
	ErrorRestoreIdentity  = "COMPUTE_ANIM_RESTORE_IDENTITY"
	ErrorRestoreOverlap   = "COMPUTE_ANIM_RESTORE_OVERLAP"
	ErrorRollbackPending  = "COMPUTE_ANIM_ROLLBACK_PENDING"
	ErrorSourceCompressed = "COMPUTE_ANIM_SOURCE_COMPRESSED"
	ErrorUnsupportedINI   = "COMPUTE_ANIM_UNSUPPORTED_INI"
	ErrorVerifyFailed     = "COMPUTE_ANIM_VERIFY_FAILED"
	ErrorUnbound          = "COMPUTE_ANIM_UNBOUND"
)

// Reasons a part of a mod keeps swapping frames.
const (
	ReasonClockUnsupported         = frameswap.ReasonClockUnsupported
	ReasonClockRangeMutable        = frameswap.ReasonClockRangeMutable
	ReasonClockWrittenElsewhere    = frameswap.ReasonClockWrittenElsewhere
	ReasonTooFewFrames             = frameswap.ReasonTooFewFrames
	ReasonSelectionNotUniform      = frameswap.ReasonSelectionNotUniform
	ReasonSelectionRangeMismatch   = frameswap.ReasonSelectionRangeMismatch
	ReasonResourceMissing          = frameswap.ReasonResourceMissing
	ReasonRoleConflict             = "ROLE_CONFLICT"
	ReasonUnknownComponent         = "UNKNOWN_COMPONENT"
	ReasonLayoutUnknown            = "LAYOUT_UNKNOWN"
	ReasonBufferSizeMismatch       = "BUFFER_SIZE_MISMATCH"
	ReasonNoIndexBuffer            = "NO_INDEX_BUFFER"
	ReasonTopologyVaries           = "TOPOLOGY_VARIES"
	ReasonNoMotion                 = "NO_MOTION"
	ReasonIndexOutOfRange          = "INDEX_OUT_OF_RANGE"
	ReasonUnreferencedVertices     = "UNREFERENCED_VERTICES"
	ReasonAttributeVaries          = "ATTRIBUTE_VARIES"
	ReasonAttributeCountMismatch   = "ATTRIBUTE_COUNT_MISMATCH"
	ReasonPositionConsumed         = "POSITION_CONSUMED_ELSEWHERE"
	ReasonUnsupportedReference     = "UNSUPPORTED_REFERENCE"
	ReasonExternalReference        = "EXTERNAL_REFERENCE"
	ReasonVertexCountUnmatched     = "VERTEX_COUNT_UNMATCHED"
	ReasonVertexCountGrows         = "VERTEX_COUNT_GROWS"
	ReasonVertexCountAmbiguous     = "VERTEX_COUNT_AMBIGUOUS"
	ReasonLayoutChangeRequired     = "LAYOUT_CHANGE_REQUIRED"
	ReasonShapeKeysPerFrame        = "WWMI_SHAPEKEY_PER_FRAME"
	ReasonSharedVertexRange        = "SHARED_VERTEX_RANGE"
	ReasonTrackTooLarge            = "TRACK_TOO_LARGE"
	ReasonUnbalancedSection        = frameswap.ReasonUnbalancedSection
	ReasonIndexFormatUnsupported   = "INDEX_FORMAT_UNSUPPORTED"
	ReasonDuplicateTrackComponents = "DUPLICATE_COMPONENT"
)

const (
	WarningUnifiedGrowth = "UNIFIED_GROWTH"
	WarningSharedMotion  = "SHARED_MOTION"
)

// Kept is a part of the mod that keeps swapping frames, and why.
type Kept struct {
	Part   string `json:"part"`
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

// MotionRange includes the first and last source poses of consecutive transitions.
type MotionRange struct {
	Start     int  `json:"start"`
	End       int  `json:"end"`
	MinMoving int  `json:"minMoving"`
	MaxMoving int  `json:"maxMoving"`
	Shared    bool `json:"shared,omitempty"`
}

// TrackSummary describes one converted mesh.
type TrackSummary struct {
	ID        string `json:"id"`
	INI       string `json:"ini"`
	Component string `json:"component"`
	Clock     string `json:"clock"`
	Frames    int    `json:"frames"`
	// For interval interpolation, the vertex counts are per-frame maxima.
	Intervals int           `json:"intervals,omitempty"`
	Ranges    []MotionRange `json:"ranges,omitempty"`
	Vertices  int           `json:"vertices"`
	Moving    int           `json:"moving"`
	Warnings  []string      `json:"warnings,omitempty"`
}

// Generated describes a mod this tool made.
type Generated struct {
	Source     string `json:"source"`
	Restorable bool   `json:"restorable"`
	Overlap    bool   `json:"overlap,omitempty"`
	// Outdated is set when an earlier converter version made the mod.
	Outdated bool `json:"outdated"`
}

// Analysis is what converting a mod would do.
type Analysis struct {
	ModPath   string         `json:"modPath"`
	Importer  string         `json:"importer"`
	Generated *Generated     `json:"generated,omitempty"`
	Tracks    []TrackSummary `json:"tracks"`
	Kept      []Kept         `json:"kept"`
	// SourceBytes is the size of the mod's files and OutputBytes the expected
	// size of the converted mod.
	SourceBytes int64 `json:"sourceBytes"`
	OutputBytes int64 `json:"outputBytes"`
	// Digest names the decisions and the files they read; Apply refuses a mod
	// whose digest changed since.
	Digest   string `json:"digest"`
	CanApply bool   `json:"canApply"`
}

// ApplyInput asks to convert the mod at ModPath, as analyzed with Digest.
type ApplyInput struct {
	ModPath string `json:"modPath"`
	Digest  string `json:"digest"`
}

// Result is a converted mod.
type Result struct {
	ModPath    string   `json:"modPath"`
	ModName    string   `json:"modName"`
	SourcePath string   `json:"sourcePath"`
	Analysis   Analysis `json:"analysis"`
	// SourceEnabled is set by a restore that left the original enabled.
	SourceEnabled      bool   `json:"sourceEnabled"`
	CleanupPendingPath string `json:"cleanupPendingPath,omitempty"`
}

// Progress is the payload of ProgressEvent.
type Progress struct {
	ModPath string `json:"modPath"`
	Stage   string `json:"stage"`
	Done    int    `json:"done"`
	Total   int    `json:"total"`
	// Track is the 1-based candidate track an analysis stage covers, of
	// Tracks; both are 0 for a stage over the whole mod.
	Track  int `json:"track,omitempty"`
	Tracks int `json:"tracks,omitempty"`
}

// Progress stages.
const (
	StageAnalyze   = "analyze"
	StageRead      = "read"
	StageUnify     = "unify"
	StageVerify    = "verify-attributes"
	StageWrite     = derivedmod.StageWrite
	StageSelfCheck = derivedmod.StageSelfCheck
	StageDisable   = derivedmod.StageDisable
	StageComplete  = derivedmod.StageComplete
)
