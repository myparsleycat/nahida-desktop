package xxmi

// Launch blocker codes identify errors that the UI can resolve through a dialog.
const (
	LaunchBlockerDCR          = "GIMI_DCR_ENABLED"
	LaunchBlockerSmoothMotion = "NVIDIA_SMOOTH_MOTION_ENABLED"
	LaunchBlockerWWMIWounded  = "WWMI_WOUNDED_FX_DECISION_REQUIRED"
	LaunchBlockerResourceTier = "WWMI_RESOURCE_TIER_DECISION_REQUIRED"
	LaunchBlockerD3D11Mode    = "XXMI_D3D11_MODE_NOTICE_REQUIRED"
	LaunchBlockerLogging      = "XXMI_LOGGING_ENABLED"
	LaunchBlockerShaderCache  = "XXMI_SHADER_CACHE_DISABLED"
	LaunchBlockerGameFolder   = "XXMI_GAME_FOLDER_NOT_CONFIGURED"
	LaunchBlockerAPMIProcess  = "APMI_GAME_PROCESS_SELECTION_REQUIRED"
	LaunchBlockerRuntime      = "XXMI_RUNTIME_CORRUPTED"
)
