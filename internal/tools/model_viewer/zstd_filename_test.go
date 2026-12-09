package modelviewer

import "testing"

func TestModelViewerCompressedTextureFilenameRecognition(t *testing.T) {
	t.Parallel()
	for _, filename := range []string{
		"Diffuse.dds", "Diffuse.dds.zst", "Diffuse.PNG.ZST", "Diffuse.jpg",
	} {
		if !hashImageExtRE.MatchString(filename) {
			t.Errorf("hash image extension did not accept %q", filename)
		}
	}
	for _, filename := range []string{"Mesh.buf.zst", "Diffuse.dds.zst", "Diffuse.DDS.ZST"} {
		if got := modelViewerResourceExtension(filename); got == "" {
			t.Errorf("compressed resource extension missing for %q", filename)
		}
	}
	if got := modelViewerResourceExtension("Diffuse.dds.zst"); got != ".dds" {
		t.Fatalf("compressed DDS extension = %q", got)
	}
	if !wwmiRecoveryFileRE.MatchString("Components-0-1 t=beef1234.dds.zst") {
		t.Fatal("WWMI recovery matcher rejected a compressed DDS dump")
	}
}
