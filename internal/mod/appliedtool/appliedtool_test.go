package appliedtool

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDetect(t *testing.T) {
	tests := []struct {
		name     string
		files    map[string]string
		metadata string
		want     []string
	}{
		{name: "no traces"},
		{
			name:  "body shape change log",
			files: map[string]string{BodyShapeChangeLogFile: BodyShapeChangeLogHeader + "\n\n- 수정 대상 파일: a.buf\n"},
			want:  []string{BodyShape},
		},
		{
			name:  "another mod's change log",
			files: map[string]string{BodyShapeChangeLogFile: "v1.2 변경사항\n" + BodyShapeChangeLogHeader},
		},
		{
			name:     "touch record",
			metadata: `{"touchProfile":{"runtimeVersion":"1"}}`,
			want:     []string{TouchProfile},
		},
		{
			name:  "legacy touch manifest",
			files: map[string]string{LegacyTouchProfileFile: `{"kind":"nahida-touch-profile"}`},
			want:  []string{TouchProfile},
		},
		{
			name:  "foreign legacy touch manifest",
			files: map[string]string{LegacyTouchProfileFile: `{"kind":"other"}`},
		},
		{
			name:  "broken legacy touch manifest",
			files: map[string]string{LegacyTouchProfileFile: `{`},
		},
		{
			name:     "liquid record",
			metadata: `{"liquidEmitter":{"version":1,"modKey":"0123456789ab"}}`,
			want:     []string{LiquidEmitter},
		},
		{
			name:  "legacy liquid marker",
			files: map[string]string{LegacyLiquidMarkerFile: `{"version":1,"modKey":"0123456789ab"}`},
			want:  []string{LiquidEmitter},
		},
		{
			name:     "legacy marker wins over liquid record",
			files:    map[string]string{LegacyLiquidMarkerFile: `{"version":1,"modKey":"0123456789ab"}`},
			metadata: `{"liquidEmitter":{"version":1,"modKey":"0123456789ab","empty":true}}`,
			want:     []string{LiquidEmitter},
		},
		{
			name:  "broken legacy liquid marker",
			files: map[string]string{LegacyLiquidMarkerFile: `{`},
		},
		{
			name:     "compute animation and video texture records",
			metadata: `{"preview":"a.png","computeAnim":{"version":2},"videoTexture":{"version":1}}`,
			want:     []string{ComputeAnim, VideoTexture},
		},
		{
			name:     "null record",
			metadata: `{"computeAnim":null}`,
		},
		{
			name:     "metadata that is not an object",
			files:    map[string]string{LegacyLiquidMarkerFile: `{"modKey":"0123456789ab"}`},
			metadata: `[1]`,
			want:     []string{LiquidEmitter},
		},
		{
			name: "several tools",
			files: map[string]string{
				BodyShapeChangeLogFile: BodyShapeChangeLogHeader,
				LegacyLiquidMarkerFile: `{"modKey":"0123456789ab"}`,
			},
			metadata: `{"touchProfile":{}}`,
			want:     []string{BodyShape, TouchProfile, LiquidEmitter},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			for name, content := range test.files {
				if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var metadata []byte
			if test.metadata != "" {
				metadata = []byte(test.metadata)
			}
			got, err := Detect(root, metadata)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("Detect = %v, want %v", got, test.want)
			}
		})
	}
}

func TestDetectReportsUnreadableTrace(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, LegacyLiquidMarkerFile), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := Detect(root, nil)
	if err == nil || len(got) != 0 {
		t.Fatalf("Detect = %v, %v", got, err)
	}
}
