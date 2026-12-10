package ui

import (
	"fmt"
	"io/fs"
	"testing"

	"golang.org/x/sys/windows"

	"nahida.live/desktop/internal/xxmi"
)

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

func TestLaunchFailureDoesNotOfferRepairForAntivirusBlock(t *testing.T) {
	for _, tt := range []struct {
		name string
		code windows.Errno
	}{
		{"blocked", windows.ERROR_VIRUS_INFECTED},
		{"removed", windows.ERROR_VIRUS_DELETED},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var shell Shell
			cause := &fs.PathError{Op: "statat", Path: "d3d11.dll", Err: tt.code}
			shell.launchFailed("ZZMI", fmt.Errorf("%s: %w", xxmi.LaunchBlockerRuntime, cause))
			if importer := shell.xxmi.guard.importer; importer != "" {
				t.Fatalf("opened %s dialog for %s after antivirus block", shell.xxmi.guard.dialog, importer)
			}
		})
	}
}
