package mod

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestOverrideHashInventory(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"parts/body.ini":          "\ufeff[TextureOverrideA]\nhash = 0x001aBcDe ; original\n[ShaderOverridePS]\nhash=0123456789abcdef\n[ResourceTest]\nhash=ffffffff\n",
		"disabled-old.ini":        "[TextureOverrideOld]\nhash=ffffffff",
		"DISABLED parts/test.ini": "[TextureOverrideOld]\nhash=eeeeeeee",
		"main.ini":                "[TextureOverrideBody]\nhash=001abcde",
	} {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := readOverrideHashes(t.Context(), dir)
	if err != nil || !slices.Equal(got, []string{"001abcde", "0123456789abcdef"}) {
		t.Fatalf("unexpected inventory: %v %v", got, err)
	}
}
