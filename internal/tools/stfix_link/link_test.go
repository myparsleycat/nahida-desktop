package stfixlink

import (
	"slices"
	"strings"
	"testing"
)

func TestUnlinkRestoresMod(t *testing.T) {
	mod := strings.Split(`[TextureOverrideLaylaBody]
hash = 1a2b3c4d
match_first_index = 100
ib = ResourceLaylaBodyIB
ps-t0 = ResourceLaylaBodyDiffuse
ps-t69 = ResourceLaylaBodyMask
run = CommandList\TexFx\TexFX.0
drawindexed = 300, 0, 0
ps-t69 = null

[ResourceLaylaBodyIB]
filename = LaylaBody.ib`, "\n")
	linked := link(mod)
	if slices.Equal(linked, mod) || !slices.Equal(link(linked), linked) {
		t.Fatalf("link is not a stable change:\n%s", strings.Join(linked, "\n"))
	}
	restored, err := unlink(linked)
	if err != nil || !slices.Equal(restored, mod) {
		t.Fatalf("unlink: %v\n%s", err, strings.Join(restored, "\n"))
	}
}
