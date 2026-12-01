package videotexture

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/mod/appliedtool"
	"nahida.live/desktop/internal/mod/metadata"
	"nahida.live/desktop/internal/tools/derivedmod"
)

// The record is how Restore finds the original and how the mod list shows the
// tool, and it shares nhd.json with the keys of other features.
func TestManifestRecordRoundTrip(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, metadata.FileName), []byte(`{"preview":"a.png"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	want := manifest{
		Header: derivedmod.Header{
			Version: manifestVersion, Converter: ConverterVersion, ModPath: root,
			Source: "source", SourceID: "1", GeneratedID: "2",
		},
		Videos: []VideoSummary{}, Kept: []Kept{}, Timing: timingOriginal, AssumedFPS: 60,
	}
	if err := writeManifest(root, want, true); err != nil {
		t.Fatal(err)
	}
	var contract infra.ContractError
	if err := writeManifest(root, want, true); !errors.As(err, &contract) ||
		!strings.HasPrefix(string(contract), kind.Code("OUTPUT_CONFLICT")+":") {
		t.Fatalf("second create = %v", err)
	}
	got, generated, err := readManifest(root)
	if err != nil || !generated || got.Header != want.Header || got.Timing != want.Timing {
		t.Fatalf("readManifest = %+v, %v, %v", got, generated, err)
	}
	raw, err := metadata.Read(root)
	if err != nil {
		t.Fatal(err)
	}
	if tools, err := appliedtool.Detect(
		root,
		raw,
	); err != nil ||
		!slices.Equal(tools, []string{appliedtool.VideoTexture}) {
		t.Fatalf("Detect = %v, %v", tools, err)
	}
	if preview, err := metadata.ReadKey(root, "preview"); err != nil || string(preview) != `"a.png"` {
		t.Fatalf("preview = %s, %v", preview, err)
	}

	// The mod list shows the tool for any record, so a mistyped one must not
	// make the folder a source to convert.
	if err := metadata.Write(root, []byte(`{"videoTexture":{"version":"x"}}`)); err != nil {
		t.Fatal(err)
	}
	if _, generated, err := readManifest(root); err != nil || !generated {
		t.Fatalf("readManifest of a mistyped record = %v, %v", generated, err)
	}
}
