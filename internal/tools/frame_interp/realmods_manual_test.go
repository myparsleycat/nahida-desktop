//go:build manual

package frameinterp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/tools/derivedmod"
)

// TestRealModsAnalyze analyzes the mods listed in NHD_FI_MODS, entries of
// importer=path separated by |, and logs the result.
func TestRealModsAnalyze(t *testing.T) {
	for _, entry := range strings.Split(os.Getenv("NHD_FI_MODS"), "|") {
		importer, path, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		t.Run(path, func(t *testing.T) {
			p, err := analyzeMod(context.Background(), path, importer, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range p.summaries() {
				t.Logf("track %+v", s)
			}
			for _, k := range p.kept {
				t.Logf("kept %+v", k)
			}
			out := os.Getenv("NHD_FI_OUT")
			if out == "" || len(p.tracks) == 0 {
				return
			}
			target, err := manualOutputDir(path, out)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if t.Failed() {
					if err := os.RemoveAll(target); err != nil {
						t.Error(err)
					}
				}
			})
			if err := generate(t.Context(), p, target, nil); err != nil {
				t.Fatal(err)
			}
			if err := selfCheck(t.Context(), p, target, nil); err != nil {
				t.Fatal(err)
			}
			source, _ := derivedmod.ScanTree(context.Background(), path)
			output, _ := derivedmod.ScanTree(context.Background(), target)
			t.Logf(
				"converted to %s: %d -> %d bytes (estimate %d)",
				target, source.Bytes, output.Bytes, p.outputBytes(source.Bytes),
			)
		})
	}
}

func manualOutputDir(source, parent string) (string, error) {
	source, err := platform.FinalPath(source)
	if err != nil {
		return "", err
	}
	parent, err = platform.FinalPath(parent)
	if err != nil {
		return "", err
	}
	if platform.SameOrChildPath(source, parent) {
		return "", errors.New("output directory is inside the source mod")
	}
	return os.MkdirTemp(parent, filepath.Base(source)+"-")
}

func TestRealModsAnalyzeKeepsOriginalAndPreviousOutput(t *testing.T) {
	f := newServiceFixture(t)
	t.Setenv("NHD_FI_MODS", "SRMI="+f.source)
	t.Setenv("NHD_FI_OUT", f.modsRoot)

	TestRealModsAnalyze(t)
	TestRealModsAnalyze(t)

	if got, err := os.ReadFile(filepath.Join(f.source, "mod.ini")); err != nil || string(got) != string(f.ini) {
		t.Fatalf("original changed: %v", err)
	}
	outputs, err := os.ReadDir(f.modsRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(outputs) != 3 {
		t.Fatalf("got %d directories, want original and two separate outputs", len(outputs))
	}
}
