package stfixlink

import (
	"strings"
	"testing"

	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

func TestUnlinkRestoresMod(t *testing.T) {
	const mod = `[TextureOverrideLaylaBody]
hash = 1a2b3c4d
match_first_index = 100
ib = ResourceLaylaBodyIB
ps-t0 = ResourceLaylaBodyDiffuse
ps-t69 = ResourceLaylaBodyMask
run = CommandList\TexFx\TexFX.0
drawindexed = 300, 0, 0
ps-t69 = null

[ResourceLaylaBodyIB]
filename = LaylaBody.ib`
	doc := gimifx.ParseDocument([]byte(mod))
	if err := link(doc); err != nil {
		t.Fatal(err)
	}
	linked := doc.String()
	if err := link(doc); err != nil || linked == mod || doc.String() != linked {
		t.Fatalf("link is not a stable change: %v\n%s", err, doc.String())
	}
	if err := unlink(doc); err != nil || doc.String() != mod {
		t.Fatalf("unlink: %v\n%s", err, doc.String())
	}
}

func TestLinkWithRampAndGloss(t *testing.T) {
	const source = "[TextureOverrideBody]\nib = ResourceBodyIB\nps-t69 = ResourceMask\n" +
		"run = CommandList\\TexFx\\TexFX.0\ndrawindexed = auto\n[ResourceBodyIB]\n" +
		"[TextureOverrideOther]\nib = ResourceOtherIB\nps-t88 = ResourceOther\n" +
		"; keep the next call after the bind\nrun = CommandListOther\ndrawindexed = auto\n"
	materials := [2]uint8{5, 10}
	masks := []gimifx.GlossMask{{Slot: 88, Resource: "ResourceGloss"}}
	doc := gimifx.ParseDocument([]byte(source))
	doc.SetRampBlend(doc.Parts()[0], &materials)
	doc.SetGloss(doc.Draws()[0], "test", masks)
	withoutSTFix := doc.String()
	if err := link(doc); err != nil {
		t.Fatal(err)
	}
	linked := doc.String()
	want := []string{
		"CommandList\\STFix\\PartPost",
		"x160 = 1",
		"ps-t88 = ResourceGloss",
		"drawindexed = auto",
		"ps-t88 = null",
	}
	rest := linked
	for _, command := range want {
		var ok bool
		if _, rest, ok = strings.Cut(rest, command); !ok {
			t.Fatalf("missing or misplaced %q in:\n%s", command, linked)
		}
	}

	other := gimifx.ParseDocument([]byte(source))
	if err := link(other); err != nil {
		t.Fatal(err)
	}
	onlySTFix := other.String()
	other.SetGloss(other.Draws()[0], "test", masks)
	other.SetRampBlend(other.Parts()[0], &materials)
	if got := other.String(); got != linked {
		t.Fatalf("effects depend on application order:\n%s\n%s", linked, got)
	}
	other.SetRampBlend(other.Parts()[0], nil)
	other.SetGloss(other.Draws()[0], "", nil)
	if got := other.String(); got != onlySTFix {
		t.Fatalf("removing the mask and ramp changed STFix:\n%s", got)
	}
	if err := unlink(doc); err != nil {
		t.Fatal(err)
	}
	if got := doc.String(); got != withoutSTFix {
		t.Fatalf("unlink changed remaining effects:\n%s\nwant:\n%s", got, withoutSTFix)
	}
}

func TestToggleBranchRoundTrip(t *testing.T) {
	const source = "; \xbf\xdc\xb0\xfb\r\n[TextureOverrideBody]\r\nmatch_first_index = 7\r\nrun = CommandListBody\n" +
		"[CommandListBody]\r\nif $active\r\n\tif $variant\r\n\t\trun = CommandListOther\r\n" +
		"\telse if $visible\r\n\t\tps-t69 = ResourceMask\r\n\t\trun = CommandList\\TexFx\\TexFX.0\n" +
		"\tendif\r\nendif\r\n; keep the STFix note"
	doc := gimifx.ParseDocument([]byte(source))
	if err := link(doc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc.String(), "!(($variant))") {
		t.Errorf("STFix must exclude the earlier branch:\n%s", doc.Bytes())
	}
	if err := unlink(doc); err != nil {
		t.Fatal(err)
	}
	if got := doc.String(); got != source {
		t.Fatalf("toggle round trip = %q", got)
	}
}
