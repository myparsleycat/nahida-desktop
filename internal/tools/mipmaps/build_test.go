package mipmaps

import (
	"bytes"
	"image"
	"testing"

	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

func TestRemoveRestoresTexture(t *testing.T) {
	texture := image.NewNRGBA(image.Rect(0, 0, minSide, minSide))
	for i := range texture.Pix {
		texture.Pix[i] = uint8(i / 7 % 256)
	}
	original, err := gimifx.EncodeDDS(gimifx.FormatBC7, []*image.NRGBA{texture})
	if err != nil {
		t.Fatal(err)
	}
	// Another tool may have marked the texture.
	copy(original[markerAt:], "LMDT")
	added, err := Add(t.Context(), "BodyDiffuse.dds", original)
	if err != nil {
		t.Fatal(err)
	}
	if state := stateOf("BodyDiffuse.dds", added); state != StateAdded {
		t.Fatalf("state = %s", state)
	}
	if removed, err := remove(added); err != nil || !bytes.Equal(removed, original) {
		t.Fatalf("remove: %v, same bytes: %t", err, bytes.Equal(removed, original))
	}
}
