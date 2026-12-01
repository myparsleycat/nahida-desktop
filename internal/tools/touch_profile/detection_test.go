package touchprofile

import (
	"os"
	"path/filepath"
	"testing"

	"nahida.live/desktop/internal/mod/appliedtool"
	"nahida.live/desktop/internal/mod/metadata"
)

// The record and the legacy file sit at the mod root, which is not the folder
// of an INI kept in a subfolder.
func TestTouchProfileTracesAtModRootRefuseConversion(t *testing.T) {
	tests := []struct {
		name  string
		file  string
		data  string
		allow bool
	}{
		{name: "untouched mod", allow: true},
		{name: "record", file: metadata.FileName, data: `{"preview":"a.png","touchProfile":{"runtimeVersion":"1"}}`},
		{name: "legacy file", file: appliedtool.LegacyTouchProfileFile, data: `{"kind":"nahida-touch-profile"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			modRoot := t.TempDir()
			iniDir := filepath.Join(modRoot, "Body")
			if err := os.MkdirAll(iniDir, 0o755); err != nil {
				t.Fatal(err)
			}
			iniPath := filepath.Join(iniDir, "mod.ini")
			if err := os.WriteFile(iniPath, []byte("[Constants]\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if test.file != "" {
				if err := os.WriteFile(filepath.Join(modRoot, test.file), []byte(test.data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := assertTouchProfileBundleAllowed(modRoot, iniDir, []string{iniPath})
			if (err == nil) != test.allow {
				t.Fatalf("assertTouchProfileBundleAllowed = %v, want allowed %v", err, test.allow)
			}
		})
	}
}
