package ui

import "testing"

func TestLaunchDialog(t *testing.T) {
	tests := []struct {
		name    string
		message string
		want    string
	}{
		{"game folder", "XXMI_GAME_FOLDER_NOT_CONFIGURED: missing executable", dialogGameFolder},
		{"APMI process", "APMI_GAME_PROCESS_SELECTION_REQUIRED: set the Game process name", dialogAPMIProcess},
		{"runtime", "XXMI_RUNTIME_CORRUPTED: decode runtime manifest: unexpected EOF", dialogRuntimeRepair},
		{"resource tier", "WWMI_RESOURCE_TIER_DECISION_REQUIRED", dialogResourceTier},
		{"DirectX 11", "XXMI_D3D11_MODE_NOTICE_REQUIRED", dialogD3D11Mode},
		{"logging", "XXMI_LOGGING_ENABLED", dialogLogging},
		{"shader cache", "XXMI_SHADER_CACHE_DISABLED", dialogShaderCache},
		{"wounded effect", "WWMI_WOUNDED_FX_DECISION_REQUIRED", dialogWWMIWounded},
		{"DCR", "GIMI_DCR_ENABLED", dialogDCR},
		{"smooth motion", "NVIDIA_SMOOTH_MOTION_ENABLED", dialogSmoothMotion},
		{"combined", "GIMI_DCR_ENABLED\nNVIDIA_SMOOTH_MOTION_ENABLED", dialogLaunchBlockers},
		{
			"runtime before combined",
			"GIMI_DCR_ENABLED\nXXMI_RUNTIME_CORRUPTED: missing DLL\nNVIDIA_SMOOTH_MOTION_ENABLED",
			dialogRuntimeRepair,
		},
		{"unknown", "XXMI_BUSY", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := launchDialog(tt.message); got != tt.want {
				t.Errorf("launchDialog(%q) = %q, want %q", tt.message, got, tt.want)
			}
		})
	}
}
