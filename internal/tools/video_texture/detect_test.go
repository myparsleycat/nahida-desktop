package videotexture

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nahida.live/desktop/internal/platform"
)

const clockFixture = `[Constants]
global $auxTime = 0
global $slow = 0
global $fast = 0
global $rate = 12
global $toggle = 0

[Present]
if $auxTime % 4 == 0
	if $slow < 1
		$slow = $slow + 1
	else
		$slow = 0
	endif
endif
if $auxTime % 2 == 0
	if $fast < 1
		$fast = $fast + 1
	else
		$fast = 0
	endif
endif
post $auxTime = $auxTime + 1
$glow = (time * $rate % 2 + 3) // 1

[KeyToggle]
key = F4
type = cycle
$toggle = 0,1

`

const unchangedFixture = `[TextureOverrideVertex]
if $slow == 0
	vb0 = ResourceV1
elif $slow == 1
	vb0 = ResourceV2
endif

[TextureOverrideQualified]
if $slow == 0
	ps-t0 = \Card\ResourceX1-1
elif $slow == 1
	ps-t0 = \Card\ResourceV1
endif

[TextureOverrideToggle]
if $toggle == 0
	this = ResourceV1
elif $toggle == 1
	this = ResourceV2
endif

[TextureOverrideStatic]
this = ResourceX1-1

`

const resourceFixture = `[ResourceX1-1]
filename = X1-1.dds

[ResourceX1-2]
type = Texture2D
filename = X1-2.dds

; Keep this comment
[ResourceTint1]
filename = frames\Tint1.dds
[ResourceTint2]
filename = frames\Tint2.dds

[ResourceFast1]
filename = Fast1.dds
[ResourceFast2]
filename = Fast2.dds
[ResourceFast]
filename = Fast.dds

[ResourceGlow2]
filename = frames/Glow2.dds
[ResourceGlow1]
filename = frames/Glow1.dds

[ResourceV1]
filename = V1.dds
[ResourceV2]
filename = V2.dds
`

func TestDetectAndEmit(t *testing.T) {
	t.Parallel()
	root := videoFixture(t)
	mod, err := loadMod(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	p, err := analyzeMod(t.Context(), mod, platform.NewFS(), nil)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := []string{"ResourceX1", "ResourceTint", "ResourceFastVideo", "ResourceGlow"}
	var ids []string
	for _, v := range p.videos {
		ids = append(ids, v.ID)
	}
	if !slices.Equal(ids, wantIDs) {
		t.Fatalf("videos = %v, want %v; kept = %+v", ids, wantIDs, p.kept)
	}
	if len(p.kept) != 2 || p.kept[0] != (Kept{
		Part: "Card.ini: [TextureOverrideVertex] vb0", Reason: ReasonSlotNotTexture,
	}) || p.kept[1] != (Kept{
		Part: "Card.ini: [TextureOverrideQualified] ps-t0", Reason: ReasonSlotFormUnsupported,
		Detail: `ps-t0 = \Card\ResourceX1-1`,
	}) {
		t.Fatalf("unexpected kept parts: %+v", p.kept)
	}
	for i, want := range [][]string{
		{WarningSharedFramesKept}, {WarningSharedFramesKept}, {WarningStackedForHeight, WarningWidthPadded}, {},
	} {
		if !slices.Equal(p.videos[i].Warnings, want) {
			t.Errorf("%s warnings = %v, want %v", ids[i], p.videos[i].Warnings, want)
		}
	}
	if glow := p.videos[3]; glow.FPS != 12 || glow.Alpha != alphaStacked || glow.ColorSpace != colorSRGB {
		t.Errorf("time clock summary = %+v", glow.VideoSummary)
	}
	if !p.counterClocks {
		t.Error("counter clocks were not reported")
	}

	dropped := []string{
		"X1-2.dds",
		"frames/Tint1.dds",
		"Fast1.dds",
		"Fast2.dds",
		"frames/Glow1.dds",
		"frames/Glow2.dds",
	}
	var removedBytes int64
	for _, path := range dropped {
		full := filepath.Join(root, filepath.FromSlash(path))
		if !p.dropped[platform.PathFoldKey(full)] {
			t.Errorf("expected to drop %s", path)
		}
		info, err := os.Stat(full)
		if err != nil {
			t.Fatal(err)
		}
		removedBytes += info.Size()
	}
	if len(p.dropped) != len(dropped) || p.removedBytes != removedBytes {
		t.Fatalf("dropped = %v (%d bytes), want %v (%d bytes)", p.dropped, p.removedBytes, dropped, removedBytes)
	}

	input, err := normalizeInput(ApplyInput{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.emitINI(mod.Files[0], input)
	if err != nil {
		t.Fatal(err)
	}
	want := fixtureBytes("; NameCard\n; nahida-video-texture 1.0.0\n" +
		"; Animated textures play from type = Video resources (XXMI DLL 1.3.4-nhd.39 or newer).\n" +
		"\n" + clockFixture + `[TextureOverrideSlow]
this = ResourceX1
ps-t0 = ResourceTint
handling = skip

[TextureOverrideShared]
this = ResourceX1

[TextureOverrideFast]
this = ResourceFastVideo

[TextureOverrideTime]
this = ResourceGlow

` + unchangedFixture + `; 2 frames, one every 4 game frames
[ResourceX1]
type = Video
filename = X1.mp4
clock = frame_number
speed = 0.25
color_space = Linear
[ResourceX1-1]
filename = X1-1.dds


; Keep this comment
; 2 frames, one every 4 game frames
[ResourceTint]
type = Video
filename = frames\Tint.mp4
clock = frame_number
speed = 0.25
color_space = Linear
[ResourceTint2]
filename = frames\Tint2.dds

; 2 frames, one every 2 game frames
[ResourceFastVideo]
type = Video
filename = FastVideo2.mp4
clock = frame_number
speed = 0.5
alpha = stacked
color_space = Linear
[ResourceFast]
filename = Fast.dds

; 2 frames at 12 fps
[ResourceGlow]
type = Video
filename = frames/Glow.mp4
alpha = stacked

[ResourceV1]
filename = V1.dds
[ResourceV2]
filename = V2.dds
`)
	if !bytes.Equal(got, want) {
		t.Errorf("rewritten INI differs:\ngot:\n%s\nwant:\n%s", got, want)
	}
	input.Timing, input.AssumedFPS = timingTime, 120
	got, err = p.emitINI(mod.Files[0], input)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(got, []byte("clock =")) || bytes.Contains(got, []byte("speed =")) ||
		!bytes.Contains(got, []byte("; 2 frames at 30 fps")) || !bytes.Contains(got, []byte("; 2 frames at 60 fps")) {
		t.Errorf("unexpected time-mode playback keys:\n%s", got)
	}
}

func videoFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	source := "; NameCard\n\n" + clockFixture + `[TextureOverrideSlow]
if $slow == 0
	this = ResourceX1-1
	ps-t0 = ResourceTint1
	handling = skip
elif $slow == 1
	this = ResourceX1-2
	ps-t0 = ResourceTint2
	handling = skip
endif

[TextureOverrideShared]
if $slow == 0
	this = ResourceX1-1
elif $slow == 1
	this = ResourceX1-2
endif

[TextureOverrideFast]
if $fast == 0
	this = ResourceFast1
elif $fast == 1
	this = ResourceFast2
endif

[TextureOverrideTime]
if $glow == 3
	this = ResourceGlow1
elif $glow == 4
	this = ResourceGlow2
endif

` + unchangedFixture + resourceFixture
	if err := os.WriteFile(filepath.Join(root, "Card.ini"), fixtureBytes(source), 0o600); err != nil {
		t.Fatal(err)
	}
	disabled := "[TextureOverrideStill]\nps-t0 = \\Card\\ResourceTint2\n"
	if err := os.WriteFile(filepath.Join(root, "DISABLED extras.ini"), []byte(disabled), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "frames"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"X1-1.dds", "X1-2.dds", "frames/Tint1.dds", "frames/Tint2.dds", "Fast.dds", "V1.dds", "V2.dds"} {
		writeDDS(t, filepath.Join(root, path), 4, 4, 255, false)
	}
	for _, path := range []string{"Fast1.dds", "Fast2.dds"} {
		writeDDS(t, filepath.Join(root, path), 3, 3, 255, false)
	}
	writeDDS(t, filepath.Join(root, "frames/Glow1.dds"), 4, 4, 255, true)
	writeDDS(t, filepath.Join(root, "frames/Glow2.dds"), 4, 4, 128, true)
	if err := os.WriteFile(filepath.Join(root, "FastVideo.mp4"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func fixtureBytes(source string) []byte {
	source = strings.ReplaceAll(source, "\n", "\r\n")
	source = strings.Replace(source, "key = F4\r\n", "key = F4\n", 1)
	return append([]byte{0xef, 0xbb, 0xbf}, source...)
}

func writeDDS(t *testing.T, path string, width, height int, alpha byte, srgb bool) {
	t.Helper()
	header := 128
	if srgb {
		header += 20
	}
	data := make([]byte, header+width*height*4)
	put := func(offset int, value uint32) { binary.LittleEndian.PutUint32(data[offset:], value) }
	copy(data, "DDS ")
	put(4, 124)
	put(8, 0x100f)
	put(12, uint32(height))
	put(16, uint32(width))
	put(20, uint32(width*4))
	put(76, 32)
	put(108, 0x1000)
	if srgb {
		put(80, 4)
		copy(data[84:], "DX10")
		put(128, 29)
		put(132, 3)
		put(140, 1)
	} else {
		put(80, 0x41)
		put(88, 32)
		put(92, 0xff)
		put(96, 0xff00)
		put(100, 0xff0000)
		put(104, 0xff000000)
	}
	for offset := header; offset < len(data); offset += 4 {
		copy(data[offset:], []byte{40, 70, 110, alpha})
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
