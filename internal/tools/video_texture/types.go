package videotexture

const (
	ConverterVersion     = "1.0.1"
	ProgressEvent        = "tools:video-texture-progress"
	EncoderProgressEvent = "tools:video-texture-encoder-progress"
)

const (
	ErrorUnbound          = "VIDEO_TEXTURE_UNBOUND"
	ErrorUnsupportedGame  = "VIDEO_TEXTURE_UNSUPPORTED_GAME"
	ErrorNoAnimation      = "VIDEO_TEXTURE_NO_ANIMATION"
	ErrorGeneratedMod     = "VIDEO_TEXTURE_GENERATED_MOD"
	ErrorNotGenerated     = "VIDEO_TEXTURE_NOT_GENERATED"
	ErrorSourceMissing    = "VIDEO_TEXTURE_SOURCE_MISSING"
	ErrorSourceChanged    = "VIDEO_TEXTURE_SOURCE_CHANGED"
	ErrorRestoreIdentity  = "VIDEO_TEXTURE_RESTORE_IDENTITY"
	ErrorRestoreOverlap   = "VIDEO_TEXTURE_RESTORE_OVERLAP"
	ErrorRollbackPending  = "VIDEO_TEXTURE_ROLLBACK_PENDING"
	ErrorSourceCompressed = "VIDEO_TEXTURE_SOURCE_COMPRESSED"
	ErrorUnsupportedINI   = "VIDEO_TEXTURE_UNSUPPORTED_INI"
	ErrorVerifyFailed     = "VIDEO_TEXTURE_VERIFY_FAILED"
	ErrorDLLUnsupported   = "VIDEO_TEXTURE_DLL_UNSUPPORTED"
	ErrorEncoderMissing   = "VIDEO_TEXTURE_ENCODER_MISSING"
	ErrorEncoderFailed    = "VIDEO_TEXTURE_ENCODER_FAILED"
	ErrorEncoderChecksum  = "VIDEO_TEXTURE_ENCODER_CHECKSUM"
	ErrorEncoderInvalid   = "VIDEO_TEXTURE_ENCODER_INVALID"
)

const (
	WarningSharedFramesKept = "SHARED_FRAMES_KEPT"
	WarningStackedForHeight = "STACKED_FOR_HEIGHT"
	WarningWidthPadded      = "WIDTH_PADDED"
	WarningMipmapsDropped   = "MIPMAPS_DROPPED"
)

const (
	ReasonSlotNotTexture           = "SLOT_NOT_TEXTURE"
	ReasonSlotFormUnsupported      = "SLOT_FORM_UNSUPPORTED"
	ReasonResourceKeysUnsupported  = "RESOURCE_KEYS_UNSUPPORTED"
	ReasonResourceNotDDS           = "RESOURCE_NOT_DDS"
	ReasonTextureLayoutUnsupported = "TEXTURE_LAYOUT_UNSUPPORTED"
	ReasonTextureFormatUnsupported = "TEXTURE_FORMAT_UNSUPPORTED"
	ReasonTextureSizeMismatch      = "TEXTURE_SIZE_MISMATCH"
	ReasonColorSpaceMixed          = "COLOR_SPACE_MIXED"
	ReasonVideoTooLarge            = "VIDEO_TOO_LARGE"
)

const (
	clockCounter   = "counter"
	clockTime      = "time"
	timingOriginal = "original"
	timingTime     = "time"
	alphaNone      = "none"
	alphaStacked   = "stacked"
	colorSRGB      = "sRGB"
	colorLinear    = "Linear"
)

type Kept struct {
	Part   string `json:"part"`
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

type VideoSummary struct {
	ID         string   `json:"id"`
	INI        string   `json:"ini"`
	Section    string   `json:"section"`
	Slot       string   `json:"slot"`
	File       string   `json:"file"`
	Frames     int      `json:"frames"`
	Width      int      `json:"width"`
	Height     int      `json:"height"`
	Clock      string   `json:"clock"`
	Period     int      `json:"period"`
	FPS        float64  `json:"fps"`
	Alpha      string   `json:"alpha"`
	ColorSpace string   `json:"colorSpace"`
	Warnings   []string `json:"warnings"`
}

type Generated struct {
	Source     string `json:"source"`
	Restorable bool   `json:"restorable"`
	Overlap    bool   `json:"overlap"`
	Outdated   bool   `json:"outdated"`
	// Timing and AssumedFPS are the ApplyInput values the copy was made with.
	Timing     string  `json:"timing"`
	AssumedFPS float64 `json:"assumedFPS"`
}

type Analysis struct {
	ModPath       string         `json:"modPath"`
	Importer      string         `json:"importer"`
	Generated     *Generated     `json:"generated,omitempty"`
	Videos        []VideoSummary `json:"videos"`
	Kept          []Kept         `json:"kept"`
	SourceBytes   int64          `json:"sourceBytes"`
	RemovedBytes  int64          `json:"removedBytes"`
	CounterClocks bool           `json:"counterClocks"`
	DLL           string         `json:"dll"`
	Encoder       EncoderStatus  `json:"encoder"`
	Digest        string         `json:"digest"`
	CanApply      bool           `json:"canApply"`
}

type ApplyInput struct {
	ModPath    string  `json:"modPath"`
	Digest     string  `json:"digest"`
	Timing     string  `json:"timing"`
	AssumedFPS float64 `json:"assumedFPS"`
}

type Result struct {
	ModPath            string   `json:"modPath"`
	ModName            string   `json:"modName"`
	SourcePath         string   `json:"sourcePath"`
	Analysis           Analysis `json:"analysis"`
	SourceEnabled      bool     `json:"sourceEnabled"`
	CleanupPendingPath string   `json:"cleanupPendingPath,omitempty"`
}

type Progress struct {
	ModPath string `json:"modPath"`
	Stage   string `json:"stage"`
	Done    int    `json:"done"`
	Total   int    `json:"total"`
	Video   int    `json:"video"`
	Videos  int    `json:"videos"`
}

type EncoderStatus struct {
	Installed     bool   `json:"installed"`
	Version       string `json:"version"`
	PinnedVersion string `json:"pinnedVersion"`
	DownloadBytes int64  `json:"downloadBytes"`
	Outdated      bool   `json:"outdated"`
}

type EncoderProgress struct {
	Stage string `json:"stage"`
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
}

type reportFunc func(Progress)

func (report reportFunc) send(stage string, done, total, video, videos int) {
	if report != nil {
		report(Progress{Stage: stage, Done: done, Total: total, Video: video, Videos: videos})
	}
}
