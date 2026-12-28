package computeanim

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"nahida.live/desktop/internal/tools/frameswap"
)

// positionRecords returns four 40-byte records whose positions move with
// the frame.
func positionRecords(frame int) []byte {
	out := make([]byte, 0, 4*40)
	for v := range 4 {
		words := []float32{float32(v) + 0.5*float32(frame), float32(v), 0, 0, 0, 1, 1, 0, 0, 1}
		for _, w := range words {
			out = binary.LittleEndian.AppendUint32(out, math.Float32bits(w))
		}
	}
	return out
}

func indices16(values ...uint16) []byte {
	out := make([]byte, 0, 2*len(values))
	for _, v := range values {
		out = binary.LittleEndian.AppendUint16(out, v)
	}
	return out
}

// meshINI declares a two-frame mesh selected in [CommandList<mesh>]. Its
// frames share four vertices but split one, so unification needs five.
func meshINI(mesh, position, after string) string {
	return `
[CommandList` + mesh + `]
if $swapvar == 0
	vb0 = ` + position + `.0
	ib = Resource` + mesh + `IB.0
else if $swapvar == 1
	vb0 = ` + position + `.1
	ib = Resource` + mesh + `IB.1
endif
` + after + meshResources(mesh, position)
}

func meshResources(mesh, position string) string {
	return `

[` + position + `.0]
type = Buffer
stride = 40
filename = ` + mesh + `0.buf

[` + position + `.1]
type = Buffer
stride = 40
filename = ` + mesh + `1.buf

[Resource` + mesh + `IB.0]
type = Buffer
format = DXGI_FORMAT_R16_UINT
filename = ` + mesh + `0.ib

[Resource` + mesh + `IB.1]
type = Buffer
format = DXGI_FORMAT_R16_UINT
filename = ` + mesh + `1.ib
`
}

func meshFiles(mesh string) map[string][]byte {
	return map[string][]byte{
		mesh + "0.buf": positionRecords(0),
		mesh + "1.buf": positionRecords(1),
		mesh + "0.ib":  indices16(0, 1, 2, 0, 2, 3),
		mesh + "1.ib":  indices16(0, 1, 2, 3, 2, 1),
	}
}

const clockINI = `[Constants]
global $fps = 2

[Present]
$swapvar = (time * $fps % 2) // 1
`

func writeTestMod(t *testing.T, files map[string][]byte) string {
	t.Helper()
	root := t.TempDir()
	for name, data := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func generateTestMod(t *testing.T, p *plan) string {
	t.Helper()
	target := t.TempDir()
	if err := generate(context.Background(), p, target, nil); err != nil {
		t.Fatal(err)
	}
	if err := selfCheck(context.Background(), p, target, nil); err != nil {
		t.Fatal(err)
	}
	return target
}

func keptReason(p *plan, part string) string {
	for _, k := range p.kept {
		if strings.HasSuffix(k.Part, part) {
			return k.Reason
		}
	}
	return ""
}

func withBodySkinningPass(files map[string][]byte, ini, commands string) string {
	files["skin.buf"] = make([]byte, 4*4)
	return ini + "\n[TextureOverrideBodyPosition]\nhash = 99887766\nhandling = skip\nvb2 = ResourceBodyBlend\n" + commands +
		"\n[ResourceBodyBlend]\ntype = Buffer\nstride = 4\nfilename = skin.buf\n"
}

func TestDiscoverVertexCountsAndReferences(t *testing.T) {
	tests := []struct {
		name             string
		importer         string
		skinningCommands string
		ini              string
		extra            map[string][]byte
		check            func(t *testing.T, p *plan)
	}{
		{
			name:     "count in a calling section is raised",
			importer: "SRMI",
			ini: clockINI + `
[TextureOverrideBody]
hash = 11111111
handling = skip
run = CommandListBody
drawindexed = auto
$\SRMI\vertcount = 4
` + meshINI("Body", "ResourceBodyPosition", ""),
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if len(p.tracks) != 1 || p.tracks[0].unify.count != 5 {
					t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
				}
				text := readTestINI(t, generateTestMod(t, p))
				if !strings.Contains(text, `$\SRMI\vertcount = 5`) {
					t.Fatalf("vertex count not raised:\n%s", text)
				}
			},
		},
		{
			name:             "draw of another mesh keeps its count",
			importer:         "SRMI",
			skinningCommands: "run = CommandListBody",
			ini: clockINI + meshINI("Body", "ResourceBodyPosition", `draw = 4, 0
vb0 = ResourceOther
draw = 4, 0
`) + `
[ResourceOther]
type = Buffer
stride = 40
filename = other.buf
`,
			extra: map[string][]byte{"other.buf": positionRecords(0)[:3*40]},
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if len(p.tracks) != 1 {
					t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
				}
				text := readTestINI(t, generateTestMod(t, p))
				if !regexp.MustCompile(`draw = 5, 0\r?\nvb0 = ResourceOther\r?\ndraw = 4, 0`).MatchString(text) {
					t.Fatalf("draw counts:\n%s", text)
				}
			},
		},
		{
			name:     "count shared by two meshes keeps both",
			importer: "SRMI",
			ini: clockINI + `
[TextureOverrideBody]
hash = 11111111
run = CommandListBody
run = CommandListHair
$\SRMI\vertcount = 4
` + meshINI("Body", "ResourceBodyPosition", "") + meshINI("Hair", "ResourceHairPosition", ""),
			extra: meshFiles("Hair"),
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if len(p.tracks) != 0 {
					t.Fatalf("tracks %+v", p.summaries())
				}
				for _, part := range []string{"ResourceBodyPosition.0", "ResourceHairPosition.0"} {
					if reason := keptReason(p, part); reason != ReasonVertexCountAmbiguous {
						t.Fatalf("%s kept for %q, want %s", part, reason, ReasonVertexCountAmbiguous)
					}
				}
			},
		},
		{
			name:     "undefined resource is ignored",
			importer: "SRMI",
			ini: clockINI + meshINI("Body", "ResourceBodyPosition", `$\SRMI\vertcount = 4`) + `
[TextureOverrideBodyLow]
hash = 33333333
vb2 = ResourceBodyBlend
Resource\SRMI\BlendBuffer = ref ResourceBodyBlendCS
`,
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if len(p.tracks) != 1 {
					t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
				}
				text := readTestINI(t, generateTestMod(t, p))
				if !strings.Contains(text, "vb2 = ResourceBodyBlend\n") {
					t.Fatalf("undefined resource line changed:\n%s", text)
				}
			},
		},
		{
			name:     "resource without its file keeps the mesh",
			importer: "SRMI",
			ini: clockINI + meshINI("Body", "ResourceBodyPosition", "draw = 4, 0") + `
[TextureOverrideBodyLow]
hash = 33333333
vb2 = ResourceBodyBlend

[ResourceBodyBlend]
type = Buffer
stride = 20
filename = BodyBlend.buf
`,
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if reason := keptReason(p, "ResourceBodyPosition.0"); reason != ReasonResourceMissing {
					t.Fatalf("kept for %q, tracks %+v", reason, p.summaries())
				}
			},
		},
		{
			name:     "per-frame buffer read outside the selection keeps the mesh",
			importer: "GIMI",
			ini: clockINI + meshINI("Body", "ResourceBodyPosition", "draw = 4, 0") + `
[TextureOverrideBodyShadow]
hash = 22222222
ib = ResourceBodyIB.1
`,
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if reason := keptReason(p, "ResourceBodyPosition.0"); reason != ReasonUnsupportedReference {
					t.Fatalf("kept for %q, tracks %+v", reason, p.summaries())
				}
			},
		},
		{
			name:     "replaced disabled INIs are not copied",
			importer: "GIMI",
			ini: `; Merged Mod: .\01\Body.ini` + "\n" + clockINI + meshINI(
				"Body",
				"ResourceBodyPosition",
				`$\SRMI\vertcount = 4`,
			),
			extra: map[string][]byte{"01/DISABLEDBody.ini": []byte(`[ResourceAlt]
type = Buffer
stride = 40
filename = ..\Body1.buf
`)},
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if len(p.tracks) != 1 {
					t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
				}
				_, err := os.Stat(filepath.Join(generateTestMod(t, p), "01", "DISABLEDBody.ini"))
				if !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("replaced INI copied: %v", err)
				}
			},
		},
		{
			name:     "count shared with a kept mesh keeps the converting one",
			importer: "SRMI",
			ini: clockINI + `
[TextureOverrideBody]
hash = 11111111
run = CommandListBody
run = CommandListHair
$\SRMI\vertcount = 4
` + meshINI("Body", "ResourceBodyPosition", "") + meshINI("Hair", "ResourceHairPosition", ""),
			extra: func() map[string][]byte {
				files := meshFiles("Hair")
				files["Hair1.ib"] = indices16(0, 1, 2)
				return files
			}(),
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if reason := keptReason(p, "ResourceHairPosition.0"); reason != ReasonTopologyVaries {
					t.Fatalf("hair kept for %q", reason)
				}
				if reason := keptReason(p, "ResourceBodyPosition.0"); reason != ReasonVertexCountAmbiguous {
					t.Fatalf("body kept for %q, tracks %+v", reason, p.summaries())
				}
			},
		},
		{
			name:             "count after a run follows the bindings of the run section",
			importer:         "SRMI",
			skinningCommands: "run = CommandListBind",
			ini: clockINI + `
[CommandListBind]
vb0 = ResourceOther
run = CommandListBody
draw = 4, 0

[ResourceOther]
type = Buffer
stride = 40
filename = other.buf
` + meshINI("Body", "ResourceBodyPosition", ""),
			extra: map[string][]byte{"other.buf": positionRecords(0)[:3*40]},
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if len(p.tracks) != 1 {
					t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
				}
				text := readTestINI(t, generateTestMod(t, p))
				if !regexp.MustCompile(`run = CommandListBody\r?\ndraw = 5, 0`).MatchString(text) {
					t.Fatalf("draw count:\n%s", text)
				}
			},
		},
		{
			name:             "count in a command list the selection runs is raised",
			importer:         "SRMI",
			skinningCommands: "run = CommandListBody",
			ini: clockINI + meshINI("Body", "ResourceBodyPosition", "run = CommandListBodyDraw") + `
[CommandListBodyDraw]
draw = 4, 0
`,
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if len(p.tracks) != 1 {
					t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
				}
				text := readTestINI(t, generateTestMod(t, p))
				if !regexp.MustCompile(`\[CommandListBodyDraw\]\r?\ndraw = 5, 0`).MatchString(text) {
					t.Fatalf("draw count:\n%s", text)
				}
			},
		},
		{
			name:             "count inside a kept frame selection keeps the track",
			importer:         "SRMI",
			skinningCommands: "run = CommandListBody",
			ini: clockINI + meshINI("Body", "ResourceBodyPosition", `draw = 4, 0
if $swapvar == 0
	ps-t0 = ResourceTex.0
	draw = 4, 0
else if $swapvar == 1
	ps-t0 = ResourceTex.1
	draw = 4, 0
endif`) + `
[ResourceTex.0]
filename = missing0.dds

[ResourceTex.1]
filename = missing1.dds
`,
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if reason := keptReason(p, "ResourceBodyPosition.0"); reason != ReasonVertexCountAmbiguous {
					t.Fatalf("kept for %q, tracks %+v", reason, p.summaries())
				}
			},
		},
		{
			name:     "count after an unknown position binding keeps the track",
			importer: "SRMI",
			ini: clockINI + meshINI("Body", "ResourceBodyPosition", `draw = 4, 0
Resource\SRMI\PositionBuffer = ref ResourceBodyCS
$\SRMI\vertcount = 4`) + `
[ResourceBodyCS]
type = StructuredBuffer
stride = 40
filename = bodycs.buf
`,
			extra: map[string][]byte{"bodycs.buf": positionRecords(0)},
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if reason := keptReason(p, "ResourceBodyPosition.0"); reason != ReasonVertexCountAmbiguous {
					t.Fatalf("kept for %q, tracks %+v", reason, p.summaries())
				}
			},
		},
		{
			name:     "mesh named by frame number only takes no other mesh's buffers",
			importer: "GIMI",
			ini: clockINI + meshINI("Body", "ResourceBody", `$\SRMI\vertcount = 4`) + `
[TextureOverrideHair]
hash = 33333333
vb0 = ResourceHairVB
ib = ResourceBodyHairIB

[ResourceHairVB]
type = Buffer
stride = 40
filename = hair.buf

[ResourceBodyHairIB]
type = Buffer
format = DXGI_FORMAT_R16_UINT
filename = hair.ib
`,
			extra: map[string][]byte{"hair.buf": positionRecords(0), "hair.ib": indices16(0, 1, 2)},
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if len(p.tracks) != 1 {
					t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
				}
				for _, part := range p.tracks[0].indices {
					if strings.EqualFold(part.name, "ResourceBodyHairIB") {
						t.Fatal("track took ResourceBodyHairIB")
					}
				}
			},
		},
		{
			name:             "count in a command list another mesh's section runs keeps the track",
			importer:         "SRMI",
			skinningCommands: "run = CommandListBody",
			ini: clockINI + meshINI("Body", "ResourceBodyPosition", "run = CommandListDraw") + `
[CommandListDraw]
draw = 4, 0

[TextureOverrideOther]
hash = 44444444
run = CommandListDraw
`,
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if reason := keptReason(p, "ResourceBodyPosition.0"); reason != ReasonVertexCountAmbiguous {
					t.Fatalf("kept for %q, tracks %+v", reason, p.summaries())
				}
			},
		},
		{
			name:             "command list run after another mesh's binding keeps its count",
			importer:         "SRMI",
			skinningCommands: "run = CommandListBody",
			ini: clockINI + meshINI("Body", "ResourceBodyPosition", `draw = 4, 0
vb0 = ResourceOther
run = CommandListDraw`) + `
[CommandListDraw]
draw = 4, 0
` + otherINI,
			extra: map[string][]byte{"other.buf": positionRecords(0)[:3*40]},
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if len(p.tracks) != 1 {
					t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
				}
				text := readTestINI(t, generateTestMod(t, p))
				if !regexp.MustCompile(`\[CommandListDraw\]\r?\ndraw = 4, 0`).MatchString(text) ||
					!strings.Contains(text, "draw = 5, 0") {
					t.Fatalf("draw counts:\n%s", text)
				}
			},
		},
		{
			name:     "binding in an if without else keeps the track",
			importer: "GIMI",
			ini: clockINI + `
[TextureOverrideBody]
hash = 11111111
if $x == 1
	vb0 = ResourceOther
endif
draw = 4, 0
run = CommandListBody
` + meshINI("Body", "ResourceBodyPosition", "") + otherINI,
			extra: map[string][]byte{"other.buf": positionRecords(0)[:3*40]},
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if reason := keptReason(p, "ResourceBodyPosition.0"); reason != ReasonVertexCountAmbiguous {
					t.Fatalf("kept for %q, tracks %+v", reason, p.summaries())
				}
			},
		},
		{
			name:     "largest frame count is raised when frame counts differ",
			importer: "SRMI",
			ini: clockINI + `
[TextureOverrideBody]
hash = 11111111
handling = skip
run = CommandListBody
drawindexed = auto
$\SRMI\vertcount = 5
` + meshINI("Body", "ResourceBodyPosition", ""),
			extra: fiveVertexFrame(),
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if len(p.tracks) != 1 || p.tracks[0].unify.count != 6 {
					t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
				}
				text := readTestINI(t, generateTestMod(t, p))
				if !strings.Contains(text, `$\SRMI\vertcount = 6`) {
					t.Fatalf("vertex count not raised:\n%s", text)
				}
			},
		},
		{
			name:     "smaller frame count keeps the track when frame counts differ",
			importer: "SRMI",
			ini: clockINI + `
[TextureOverrideBody]
hash = 11111111
run = CommandListBody
$\SRMI\vertcount = 4
` + meshINI("Body", "ResourceBodyPosition", ""),
			extra: fiveVertexFrame(),
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if reason := keptReason(p, "ResourceBodyPosition.0"); reason != ReasonVertexCountAmbiguous {
					t.Fatalf("kept for %q, tracks %+v", reason, p.summaries())
				}
			},
		},
		{
			name:             "binding in an unbalanced command list keeps the track",
			importer:         "SRMI",
			skinningCommands: "run = CommandListBody",
			ini: clockINI + meshINI("Body", "ResourceBodyPosition", `draw = 4, 0
run = CommandListDraw`) + `
[CommandListDraw]
if $x == 1
vb0 = ResourceOther
draw = 4, 0
` + otherINI,
			extra: map[string][]byte{"other.buf": positionRecords(0)[:3*40]},
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if reason := keptReason(p, "ResourceBodyPosition.0"); reason != ReasonVertexCountAmbiguous {
					t.Fatalf("kept for %q, tracks %+v", reason, p.summaries())
				}
			},
		},
		{
			name:             "count in a hash section the selection also runs keeps the track",
			importer:         "SRMI",
			skinningCommands: "run = CommandListBody",
			ini: clockINI + meshINI("Body", "ResourceBodyPosition", "run = TextureOverrideOther") + `
[TextureOverrideOther]
hash = 44444444
draw = 4, 0
`,
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if reason := keptReason(p, "ResourceBodyPosition.0"); reason != ReasonVertexCountAmbiguous {
					t.Fatalf("kept for %q, tracks %+v", reason, p.summaries())
				}
			},
		},
		{
			name:             "count after a custom shader binding another mesh keeps the track",
			importer:         "SRMI",
			skinningCommands: "run = CommandListBody",
			ini: clockINI + meshINI("Body", "ResourceBodyPosition", `draw = 4, 0
run = CustomShaderOutline
draw = 4, 0`) + `
[CustomShaderOutline]
vb0 = ResourceOther
draw = 3, 0
` + otherINI,
			extra: map[string][]byte{"other.buf": positionRecords(0)[:3*40]},
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if reason := keptReason(p, "ResourceBodyPosition.0"); reason != ReasonVertexCountAmbiguous {
					t.Fatalf("kept for %q, tracks %+v", reason, p.summaries())
				}
			},
		},
		{
			name:     "smaller frame count keeps the track when unification adds no vertex",
			importer: "SRMI",
			ini: clockINI + `
[TextureOverrideBody]
hash = 11111111
run = CommandListBody
$\SRMI\vertcount = 4
` + meshINI("Body", "ResourceBodyPosition", ""),
			extra: map[string][]byte{
				"Body1.buf": append(positionRecords(1), positionRecords(2)[:40]...),
				"Body1.ib":  indices16(0, 1, 2, 4, 2, 3),
			},
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if reason := keptReason(p, "ResourceBodyPosition.0"); reason != ReasonVertexCountAmbiguous {
					t.Fatalf("kept for %q, tracks %+v", reason, p.summaries())
				}
			},
		},
		{
			name:     "another INI binding its own resource of the same name",
			importer: "GIMI",
			ini:      serviceModINI,
			extra: map[string][]byte{
				"other/other.ini": []byte(`[ResourceBodyPosition.0]
type = Buffer
stride = 40
filename = other.buf

[TextureOverrideOther]
hash = 44444444
vb0 = ResourceBodyPosition.0
`),
				"other/other.buf": positionRecords(0),
			},
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if len(p.tracks) != 1 || len(p.kept) != 0 {
					t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
				}
				generateTestMod(t, p)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := meshFiles("Body")
			ini := tt.ini
			if tt.skinningCommands != "" {
				ini = withBodySkinningPass(files, ini, tt.skinningCommands)
			}
			files["mod.ini"] = []byte(ini)
			for name, data := range tt.extra {
				files[name] = data
			}
			p, err := analyzeMod(context.Background(), writeTestMod(t, files), tt.importer, nil)
			if err != nil {
				t.Fatal(err)
			}
			tt.check(t, p)
		})
	}
}

func TestDuplicateSectionsOwnTheirGameBinding(t *testing.T) {
	files := meshFiles("Body")
	files["mod.ini"] = []byte(
		clockINI + "\n[TextureOverrideBody]\nhash = 11111111\ndraw = 4, 0\nrun = CommandListBody\n" +
			"\n[TextureOverrideBody]\nhash = 22222222\ndraw = 4, 0\n" + meshINI("Body", "ResourceBodyPosition", ""),
	)
	mod, err := loadMod(t.Context(), writeTestMod(t, files))
	if err != nil {
		t.Fatal(err)
	}
	tracks, kept := discover(mod, "GIMI")
	if len(tracks) != 1 {
		t.Fatalf("kept: %+v", kept)
	}
	owned, _, _ := tracks[0].countCandidates()
	if len(owned) != 1 || !strings.Contains(mod.files[0].Text.Lines[owned[0]-1], "11111111") {
		t.Fatalf("draw lines attributed to the track: %v", owned)
	}
}

const otherINI = `
[ResourceOther]
type = Buffer
stride = 40
filename = other.buf
`

// fiveVertexFrame gives the second frame of Body a fifth vertex and indices
// that make unification need six.
func fiveVertexFrame() map[string][]byte {
	return map[string][]byte{
		"Body1.buf": append(positionRecords(1), positionRecords(2)[:40]...),
		"Body1.ib":  indices16(0, 1, 2, 3, 4, 1),
	}
}

func readTestINI(t *testing.T, root string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "mod.ini"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRecordsPresentStages(t *testing.T) {
	for _, stage := range []string{"pre", "post"} {
		t.Run(stage, func(t *testing.T) {
			files := meshFiles("Body")
			files["mod.ini"] = []byte(strings.Replace(serviceModINI, "$swapvar =", stage+" $swapvar =", 1))
			p, err := analyzeMod(t.Context(), writeTestMod(t, files), "GIMI", nil)
			if err != nil || len(p.tracks) != 1 {
				t.Fatalf("analyze: %+v, %v", p, err)
			}
			ini := readTestINI(t, generateTestMod(t, p))
			_, present, _ := strings.Cut(ini, "[Present]")
			present, _, _ = strings.Cut(present, "\n[")
			prefix := ""
			if stage == "post" {
				prefix = "post "
			}
			phase := strings.Index(present, prefix+"$nhd_ca_phase_swapvar =")
			run := strings.Index(present, stage+" run = CommandListNhdFI_Render_Body")
			reset := strings.Index(present, "post $nhd_ca_active_body = 0")
			if phase < 0 || run <= phase || reset <= run {
				t.Fatalf("phase, dispatch and reset must run in order:\n%s", present)
			}
			if !strings.Contains(ini, "vb0 = ResourceNhdFI_Body_Out") {
				t.Fatalf("vb0 does not bind the vertex output:\n%s", ini)
			}
			bind := strings.Index(ini, "cs-u5 = ref ResourceNhdFI_Body_Work")
			unbind := strings.Index(ini, "cs-u5 = null")
			copyOutput := strings.Index(ini, "ResourceNhdFI_Body_Out = copy ResourceNhdFI_Body_Work")
			if bind < 0 || unbind <= bind || copyOutput <= unbind {
				t.Fatalf("working UAV must be unbound before copying to the vertex buffer:\n%s", ini)
			}
		})
	}
}

const counterModINI = `[Constants]
global $period = 4
global $start = 2
global $end = 3
global $swapvar = 3
global $counter = 0

[Present]
if $counter % $period == 0
    if $swapvar < $end
        $swapvar = $swapvar + 1
    else
        $swapvar = $start
    endif
endif
post $counter=$counter+1

[TextureOverrideBody]
hash = 11111111
run = CommandListBody

[CommandListBody]
if $swapvar == 2
    vb0 = ResourceBody.2
else if $swapvar == 3
    vb0 = ResourceBody.3
endif

[ResourceBody.2]
type = Buffer
stride = 40
filename = Body0.buf

[ResourceBody.3]
type = Buffer
stride = 40
filename = Body1.buf
`

func TestSRMIFrameTexcoords(t *testing.T) {
	files := meshFiles("Body")
	ini := meshINI("Body", "ResourceBodyPosition", `$\SRMI\vertcount = 4`)
	for _, frame := range []string{"0", "1"} {
		bind := "vb0 = ResourceBodyPosition." + frame
		ini = strings.Replace(ini, bind, bind+"\nvb1 = ResourceBodyTexcoord."+frame, 1)
		variant := "ResourceBody_Texcoord." + frame
		bindIB := "ib = ResourceBodyIB." + frame
		ini = strings.Replace(ini, bindIB, bindIB+"\nif $fps\nvb1 = "+variant+"\nendif", 1)
		ini += "\n[" + variant + "]\ntype = Buffer\nstride = 4\nfilename = " + variant + ".buf\n"
		files[variant+".buf"] = indices16(1, 2, 3, 4, 5, 6, 7, 9)
		ini += fmt.Sprintf(
			"\n[ResourceBodyTexcoord.%s]\ntype = Buffer\nstride = 4\nfilename = uv%s.buf\n",
			frame,
			frame,
		)
	}
	files["uv0.buf"] = indices16(1, 2, 3, 4, 5, 6, 7, 8)
	files["uv1.buf"] = indices16(9, 10, 11, 12, 13, 14, 15, 16)
	ini += "\n[TextureOverrideBody]\nhash = aabbccdd\nhandling = skip\nrun = CommandListBody\ndrawindexed = 6,0,0\nvb0 = ResourceOther\n[ResourceOther]\ntype = Buffer\nstride = 40\nfilename = other.buf\n"
	files["other.buf"] = positionRecords(0)
	files["mod.ini"] = []byte(clockINI + ini)
	p, err := analyzeMod(t.Context(), writeTestMod(t, files), "SRMI", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.tracks) != 1 {
		t.Fatalf("expected an animated body, kept %+v", p.kept)
	}

	target := generateTestMod(t, p)
	out, err := loadMod(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	file := out.files[0]
	if !strings.Contains(readTestINI(t, target), "vb1 = ResourceBodyTexcoord.1") {
		t.Fatal("second frame lost its texture-coordinate binding")
	}
	for frame, want := range [][]byte{
		indices16(1, 2, 3, 4, 5, 6, 1, 2, 7, 8),
		indices16(9, 10, 11, 12, 13, 14, 15, 16, 11, 12),
	} {
		key := fmt.Sprintf("resourcebodytexcoord.%d", frame)
		resource := file.Resources[key]
		if resource == nil {
			t.Fatalf("missing %s", key)
		}
		got, err := os.ReadFile(resource.Path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("frame %d texcoords %x, want %x", frame, got, want)
		}
	}
	first := file.Resources["resourcebodytexcoord.0"].Filename
	second := file.Resources["resourcebodytexcoord.1"].Filename
	bad := strings.Replace(readTestINI(t, target), "filename = "+second, "filename = "+first, 1)
	if err := os.WriteFile(filepath.Join(target, "mod.ini"), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := selfCheck(t.Context(), p, target, nil); err == nil {
		t.Fatal("self-check accepted the first frame's UV buffer for the second frame")
	}
}

func TestFrameTexcoordRecords(t *testing.T) {
	for _, tc := range []struct {
		importer string
		stride   int
	}{
		{"ZZMI", 36},
		{"GIMI", 12},
		{"GIMI", 20},
		{"SRMI", 20},
	} {
		t.Run(fmt.Sprintf("%s/%d", tc.importer, tc.stride), func(t *testing.T) {
			files := meshFiles("Body")
			files["mod.ini"] = []byte(clockINI + meshINI("Body", "ResourceBodyPosition", "") + fmt.Sprintf(`
[TextureOverrideBodyBlend]
hash = 11111111
handling = skip
run = CommandListBody
drawindexed = auto

[TextureOverrideBodyTexcoord]
hash = 33333333
if $swapvar == 0
    vb1 = ResourceBodyTexcoord.0
else if $swapvar == 1
    vb1 = ResourceBodyTexcoord.1
endif

[ResourceBodyTexcoord.0]
type = Buffer
stride = %[1]d
filename = uv0.buf

[ResourceBodyTexcoord.1]
type = Buffer
stride = %[1]d
filename = uv1.buf
`, tc.stride))
			files["uv0.buf"] = make([]byte, 4*tc.stride)
			files["uv1.buf"] = make([]byte, 4*tc.stride)
			files["uv1.buf"][2*tc.stride-1] = 1
			p, err := analyzeMod(t.Context(), writeTestMod(t, files), tc.importer, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.tracks) != 1 {
				t.Fatalf("expected an animated body, kept %+v", p.kept)
			}
			out, err := loadMod(t.Context(), generateTestMod(t, p))
			if err != nil {
				t.Fatal(err)
			}
			second := out.files[0].Resources["resourcebodytexcoord.1"]
			if second == nil {
				t.Fatal("missing second frame's texture coordinates")
			}
			records, err := os.ReadFile(second.Path)
			if err != nil {
				t.Fatal(err)
			}
			want := slices.Concat(files["uv1.buf"], files["uv1.buf"][tc.stride:2*tc.stride])
			if !bytes.Equal(records, want) {
				t.Fatal("second frame lost the split vertex's texture coordinates")
			}
		})
	}
}

func TestZZMISharedTexcoordsWithMergedVertex(t *testing.T) {
	files := meshFiles("Body")
	files["Body1.buf"] = files["Body1.buf"][:3*40]
	files["Body1.ib"] = indices16(0, 1, 2, 0, 2, 1)
	files["blend0.buf"] = make([]byte, 4*32)
	files["blend1.buf"] = make([]byte, 3*32)
	files["uv.buf"] = indices16(1, 2, 3, 4, 5, 6, 7, 8)
	ini := clockINI + `
[TextureOverrideBodyTexcoord]
hash = 11111111
vb1 = ResourceBodyTexcoord.0

[ResourceBodyTexcoord.0]
type = Buffer
stride = 4
filename = uv.buf

[TextureOverrideBodyIB]
hash = 22222222
handling = skip

[TextureOverrideBodyA]
hash = 22222222
match_first_index = 0
if $swapvar == 0
    ib = ResourceBodyIB.0
else if $swapvar == 1
    ib = ResourceBodyIB.1
endif
run = CommandList\ZZMI\SetTextures
drawindexed = 6, 0, 0

[TextureOverrideBodyBlend]
hash = 33333333
run = CommandListBody

[CommandListBody]
`
	resources := meshResources("Body", "ResourceBodyPosition")
	for frame, count := range []int{4, 3} {
		if frame > 0 {
			ini += "else "
		}
		ini += fmt.Sprintf(`if $swapvar == %[1]d
    handling = skip
    vb2 = ResourceBodyBlend.%[1]d
    if DRAW_TYPE == 1
        vb0 = ResourceBodyPosition.%[1]d
        draw = %[2]d, 0
    endif
`, frame, count)
		resources += fmt.Sprintf(`
[ResourceBodyBlend.%[1]d]
type = Buffer
stride = 32
filename = blend%[1]d.buf
`, frame)
	}
	files["mod.ini"] = []byte(ini + "endif\n" + resources)
	p, err := analyzeMod(t.Context(), writeTestMod(t, files), "ZZMI", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.tracks) != 1 {
		t.Fatalf("expected an animated body, kept %+v", p.kept)
	}
	generateTestMod(t, p)

	files["mod.ini"] = append(
		files["mod.ini"],
		[]byte("\n[TextureOverrideOther]\nhash = 44444444\nvb1 = ResourceBodyTexcoord.0\n")...)
	p, err = analyzeMod(t.Context(), writeTestMod(t, files), "ZZMI", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.tracks) != 0 {
		t.Fatal("remapped a texture coordinate buffer also used by another mesh")
	}
}

func TestSRMISharedFrameTexcoords(t *testing.T) {
	for _, tc := range []struct {
		name                                             string
		staticOwner, originalOrder, gamePosition, toggle bool
	}{
		{name: "two remapped meshes"},
		{name: "static position consumer", staticOwner: true},
		{name: "game position consumer", staticOwner: true, gamePosition: true},
		{name: "game position in sibling toggle branch", staticOwner: true, gamePosition: true, toggle: true},
		{name: "original vertex order", originalOrder: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := meshFiles("Body")
			maps.Copy(files, meshFiles("Hair"))
			files["Hair0.ib"] = indices16(3, 2, 1, 3, 1, 0)
			ini := clockINI
			for _, mesh := range []string{"Body", "Hair"} {
				group := meshINI(mesh, "Resource"+mesh+"Position", "draw = 4, 0")
				for frame := range 2 {
					bind := fmt.Sprintf("vb0 = Resource%sPosition.%d", mesh, frame)
					group = strings.Replace(
						group,
						bind,
						bind+fmt.Sprintf("\nvb1 = ResourceSharedTexcoord.%d", frame),
						1,
					)
				}
				if tc.originalOrder {
					group = strings.ReplaceAll(group, "ib = Resource"+mesh+"IB.1", "ib = Resource"+mesh+"IB.0")
				}
				if tc.staticOwner && mesh == "Hair" {
					group = strings.ReplaceAll(group, "vb0 = ResourceHairPosition.1", "vb0 = ResourceHairPosition.0")
					group = strings.ReplaceAll(group, "ib = ResourceHairIB.1", "ib = ResourceHairIB.0")
					if tc.gamePosition {
						group = strings.ReplaceAll(group, "vb0 = ResourceHairPosition.0", "")
						if tc.toggle {
							ini += "\n[TextureOverrideMeshes]\nhash = 99887766\nif $toggle\nrun = CommandListBody\nelse\nrun = CommandListHair\nendif\ndrawindexed = 6,0,0\n"
						} else {
							group = strings.Replace(
								group,
								"[CommandListHair]",
								"[TextureOverrideScenery]\nhash = 99887766",
								1,
							)
						}
					}
				}
				ini += group
			}
			for frame := range 2 {
				ini += fmt.Sprintf(
					"\n[ResourceSharedTexcoord.%d]\ntype = Buffer\nstride = 4\nfilename = uv%d.buf\n",
					frame,
					frame,
				)
			}
			files["uv0.buf"] = indices16(1, 2, 3, 4, 5, 6, 7, 8)
			files["uv1.buf"] = indices16(9, 10, 11, 12, 13, 14, 15, 16)
			files["mod.ini"] = []byte(ini)
			p, err := analyzeMod(t.Context(), writeTestMod(t, files), "SRMI", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.originalOrder {
				if len(p.tracks) != 2 {
					t.Fatalf("expected both tracks to convert, kept %+v", p.kept)
				}
				target := generateTestMod(t, p)
				out, err := loadMod(t.Context(), target)
				if err != nil {
					t.Fatal(err)
				}
				for frame := range 2 {
					name := fmt.Sprintf("ResourceSharedTexcoord.%d", frame)
					r := out.files[0].Resources[frameswap.ResourceKey(name)]
					if r == nil || strings.Count(readTestINI(t, target), "vb1 = "+name) != 2 {
						t.Fatalf("lost shared UV binding %s", name)
					}
					got, err := os.ReadFile(r.Path)
					if err != nil || !bytes.Equal(got, files[fmt.Sprintf("uv%d.buf", frame)]) {
						t.Fatalf("frame %d UV changed: %x, %v", frame, got, err)
					}
				}
				return
			}
			if got := keptReason(p, "ResourceBodyPosition.0"); got != ReasonUnsupportedReference {
				t.Errorf("body kept for %q, want shared UV reference", got)
			}
			if !tc.staticOwner && keptReason(p, "ResourceHairPosition.0") != ReasonUnsupportedReference {
				t.Errorf("shared hair converted: %+v", p.kept)
			}
		})
	}
}

func TestToggleKeepsIndependentTexcoords(t *testing.T) {
	files := meshFiles("Body")
	maps.Copy(files, meshFiles("Hair"))
	ini := strings.Replace(clockINI, "global $fps = 2", "global $fps = 2\nglobal $toggle = 0", 1) + `
[TextureOverrideMeshes]
hash = 11111111
handling = skip
if $toggle == 1
 run = CommandListBody
else
 run = CommandListHair
endif
drawindexed = 6,0,0
`
	for index, mesh := range []string{"Body", "Hair"} {
		group := meshINI(mesh, "Resource"+mesh+"Position", "")
		for frame := range 2 {
			bind := fmt.Sprintf("vb0 = Resource%sPosition.%d", mesh, frame)
			uv := fmt.Sprintf("Resource%sTexcoord.%d", mesh, frame)
			group = strings.Replace(group, bind, bind+"\nvb1 = "+uv, 1)
			group += fmt.Sprintf("\n[%s]\ntype = Buffer\nstride = 4\nfilename = %s.buf\n", uv, uv)
			files[uv+".buf"] = indices16(1, 2, 3, 4, 5, 6, 7, uint16(8+frame))
		}
		ini += group + fmt.Sprintf(
			"\n[TextureOverride%sVertexLimitRaise]\nhash = %08x\noverride_vertex_count = 4\n",
			mesh,
			index+2,
		)
	}
	files["mod.ini"] = []byte(ini)
	p, err := analyzeMod(t.Context(), writeTestMod(t, files), "SRMI", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.tracks) != 2 {
		t.Fatalf("independent tracks kept: %+v", p.kept)
	}
	generateTestMod(t, p)
}

func TestEqualFrameCountsPartialDraw(t *testing.T) {
	for _, tc := range []struct{ name, draw string }{
		{"partial draw", "draw = 1,3"},
		{"indexed base", "drawindexed = 3,0,1"},
		{"indexed instanced base", "drawindexedinstanced = 3,2,0,1,0"},
		{"pre call", "pre run = CommandListDetail\n\n[CommandListDetail]\ndraw = 1,3"},
		{"post call", "post run = CommandListDetail\n\n[CommandListDetail]\ndraw = 1,3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := meshFiles("Body")
			files["mod.ini"] = []byte(
				clockINI + meshINI("Body", "ResourceBodyPosition", `$\SRMI\vertcount = 4`+"\n"+tc.draw),
			)
			p, err := analyzeMod(t.Context(), writeTestMod(t, files), "SRMI", nil)
			if err != nil {
				t.Fatal(err)
			}
			if reason := keptReason(p, "ResourceBodyPosition.0"); reason != ReasonVertexCountAmbiguous {
				t.Fatalf("partial draw kept for %q", reason)
			}
		})
	}
}

func TestDisabledINICopy(t *testing.T) {
	const localReference = "[CommandListAlt]\nib = \\Object\\resourceBODYib.0\n"
	for _, tt := range []struct {
		name     string
		ini      []byte
		keepINI  bool
		ownFiles bool
	}{
		{
			name: "names a removed frame", ownFiles: true,
			ini: []byte("[ResourceAlt]\nfilename = Body1.buf\n[ResourceOwn]\nfilename = Own.buf\n" +
				"[ResourceShared]\nfilename = Shared.buf\n"),
		},
		{name: "references a rewritten resource", ini: []byte(localReference)},
		{
			name: "declares its own unrelated file", keepINI: true,
			ini: []byte(localReference + "[ResourceBodyIB.0]\nfilename = Other.buf\n"),
		},
		{name: "unreadable UTF-16", ini: []byte{0xff, 0xfe, '[', 0}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			files := meshFiles("Body")
			files["mod.ini"] = []byte(clockINI + meshINI("Body", "ResourceBodyPosition", `$\SRMI\vertcount = 4`))
			files["DISABLED_mod.ini"] = tt.ini
			if tt.keepINI {
				files["Other.buf"] = positionRecords(0)
			}
			if tt.ownFiles {
				files["Own.buf"] = positionRecords(0)
				files["Shared.buf"] = positionRecords(0)
				files["extra.ini"] = []byte("[ResourceShared]\nfilename = Shared.buf\n")
			}
			p, err := analyzeMod(t.Context(), writeTestMod(t, files), "GIMI", nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.tracks) != 1 {
				t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
			}
			target := generateTestMod(t, p)
			absent := []string{"Body0.buf", "Body1.buf", "Body0.ib", "Body1.ib"}
			if tt.keepINI {
				for _, name := range []string{"DISABLED_mod.ini", "Other.buf"} {
					data, err := os.ReadFile(filepath.Join(target, name))
					if err != nil || !bytes.Equal(data, files[name]) {
						t.Errorf("copy of %s differs from source: %v", name, err)
					}
				}
			} else {
				absent = append(absent, "DISABLED_mod.ini")
			}
			if tt.ownFiles {
				absent = append(absent, "Own.buf")
				if _, err := os.Stat(filepath.Join(target, "Shared.buf")); err != nil {
					t.Errorf("Shared.buf is named by an enabled INI and must stay: %v", err)
				}
			}
			for _, name := range absent {
				if _, err := os.Stat(filepath.Join(target, name)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("expected %s to be absent: %v", name, err)
				}
			}
		})
	}
}

func TestEstimateRetainedBuffer(t *testing.T) {
	files := meshFiles("Body")
	files["mod.ini"] = []byte(clockINI + meshINI("Body", "ResourceBodyPosition", `$\SRMI\vertcount = 4`))
	estimate := func(resource string) int64 {
		files["alt.ini"] = []byte(
			"[ResourcePosition]\ntype = Buffer\nstride = 40\nfilename = " + resource + "\n",
		)
		p, err := analyzeMod(t.Context(), writeTestMod(t, files), "SRMI", nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.tracks) != 1 {
			t.Fatalf("kept: %+v", p.kept)
		}
		return p.outputBytes(10000)
	}
	if delta := estimate("Body0.buf") - estimate("Other.buf"); delta != int64(len(files["Body0.buf"])) {
		t.Fatalf("retaining Body0.buf changed estimate by %d bytes, want %d", delta, len(files["Body0.buf"]))
	}
}

func TestDrawWithReorderedPositions(t *testing.T) {
	for _, tc := range []struct {
		name, commands, extra, otherINI string
		convert                         bool
	}{
		{name: "external setup leaves an attribute bound", extra: "[TextureOverrideBody]\nhash = aabbccdd\nhandling = skip\nrun = CommandList\\Detail\\Setup\nrun = CommandListBody\ndrawindexed = auto", otherINI: "namespace = Detail\n[CommandListSetup]\nvb2 = ResourceWeights\n[ResourceWeights]\ntype = Buffer\nstride = 4\nfilename = weights.buf"},
		{name: "cleared external setup attribute", extra: "[TextureOverrideBody]\nhash = aabbccdd\nhandling = skip\nrun = CommandList\\Detail\\Setup\nrun = CommandListBody\nvb2 = null\ndrawindexed = auto", otherINI: "namespace = Detail\n[CommandListSetup]\nrun = CommandListWeights\n[CommandListWeights]\nvb2 = ResourceWeights\n[ResourceWeights]\ntype = Buffer\nstride = 4\nfilename = weights.buf", convert: true},
		{name: "earlier override binds weights", extra: "[TextureOverrideWeights]\nhash = aabbccdd\nmatch_priority = 0\nvb2 = ResourceWeights\n[ResourceWeights]\ntype = Buffer\nstride = 4\nfilename = weights.buf\n[TextureOverrideBody]\nhash = aabbccdd\nmatch_priority = 1\nhandling = skip\nrun = CommandListBody\ndrawindexed = auto"},
		{name: "abort before skip", extra: "[TextureOverrideBody]\nhash = aabbccdd\nrun = CommandListBody\nif $fps\nhandling = abort\nendif\nhandling = skip\ndrawindexed = auto"},
		{name: "explicit pre run includes nested post", extra: "[TextureOverrideBody]\nhash = aabbccdd\npre run = CommandListWrapper\n[CommandListWrapper]\npost run = CommandListBody"},
		{name: "cleared attribute", commands: "vb2 = null\ndrawindexed = auto", convert: true},
		{name: "else inherits remaining frame", extra: "[TextureOverrideBody]\nhash = aabbccdd\nhandling = skip\nif $swapvar == 0\nrun = CommandListBody\nelse\nrun = CommandListBody\ndraw = 1,3\nendif", convert: true},
		{name: "whole instanced draw", commands: "drawinstanced = 4,2,0,7"},
		{name: "whole draw", commands: "draw = 4,0"},
		{name: "unmapped detail indices", commands: "ib = ResourceDetail\ndrawindexed = 3,0,0", extra: "[ResourceDetail]\ntype = Buffer\nformat = DXGI_FORMAT_R16_UINT\nfilename = detail.ib"},
		{name: "implicit draw with detail indices", extra: "[TextureOverrideBody]\nhash = aabbccdd\nrun = CommandListBody\nib = ResourceDetail\n[ResourceDetail]\ntype = Buffer\nformat = DXGI_FORMAT_R16_UINT\nfilename = detail.ib"},
		{name: "game positions with remapped indices", extra: "[TextureOverrideScenery]\nhash = 99887766\nif $swapvar == 0\nib = ResourceBodyIB.0\nelse if $swapvar == 1\nib = ResourceBodyIB.1\nendif\ndrawindexed = 6,0,0"},
		{name: "implicit draw has unknown base vertex", extra: "[TextureOverrideBody]\nhash = aabbccdd\nrun = CommandListBody"},
		{name: "namespaced draw uses reordered position", extra: "[TextureOverrideBody]\nhash = aabbccdd\nhandling = skip\nrun = CommandListBody\nrun = CommandList\\Detail\\Draw", otherINI: "namespace = Detail\n[CommandListDraw]\ndraw = 1,3"},
		{name: "partial draw on preserved frame", commands: "$temp = 0\nif $swapvar == 1\ndraw = 1,3\nendif", convert: true},
		{name: "partial draw on remapped frame", commands: "$temp = 0\nif $swapvar == 0\ndraw = 1,3\nendif"},
		{name: "same hash nonindexed draw", extra: "[TextureOverrideBodyIB]\nhash = aabbccdd\nhandling = skip\nrun = CommandListBody\n[TextureOverrideBodyA]\nhash = aabbccdd\nmatch_first_index = 0\ndraw = 1,3"},
		{name: "same hash in another INI", extra: "[TextureOverrideBodyIB]\nhash = aabbccdd\nhandling = skip\nrun = CommandListBody", otherINI: "[TextureOverrideBodyA]\nhash = aabbccdd\nmatch_first_index = 0\ndrawindexed = 3,0,1"},
		{name: "same hash indexed draw", extra: "[TextureOverrideBodyIB]\nhash = aabbccdd\nhandling = skip\nrun = CommandListBody\n[TextureOverrideBodyA]\nhash = aabbccdd\nmatch_first_index = 0\ndrawindexed = 3,0,1"},
		{name: "pre draw in preserved range", commands: "pre draw = 1,0", convert: true},
		{name: "post draw in preserved range", commands: "post draw = 1,0", convert: true},
		{name: "remapped index buffer", commands: "drawindexed = 3,0,0", convert: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := meshFiles("Body")
			if tc.otherINI != "" {
				files["detail.ini"] = []byte(tc.otherINI)
			}
			files["weights.buf"] = make([]byte, 4*4)
			files["detail.ib"] = indices16(0, 1, 3)
			files["mod.ini"] = []byte(clockINI + meshINI("Body", "ResourceBodyPosition", tc.commands) +
				"\n[TextureOverrideBodyVertexLimitRaise]\nhash = 12345678\noverride_vertex_count = 4\n" + tc.extra)
			p, err := analyzeMod(t.Context(), writeTestMod(t, files), "SRMI", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.convert {
				if len(p.tracks) != 1 {
					t.Fatalf("kept %+v", p.kept)
				}
				generateTestMod(t, p)
			} else if reason := keptReason(p, "ResourceBodyPosition.0"); reason != ReasonVertexCountAmbiguous {
				t.Fatalf("unsafe draw kept for %q", reason)
			}
		})
	}
}

func TestReorderedSkinningBuffers(t *testing.T) {
	files := meshFiles("Body")
	ini := meshINI("Body", "ResourceBodyPosition", "")
	for frame := range 2 {
		name := fmt.Sprintf("ResourceBodyPosition.%d", frame)
		ini = strings.Replace(ini, "vb0 = "+name, "vb0 = "+name+"\nResource\\SRMI\\PositionBuffer = ref "+name+"CS", 1)
		ini += fmt.Sprintf("\n[%sCS]\ntype = StructuredBuffer\nstride = 40\nfilename = Body%d.buf\n", name, frame)
	}
	files["weights.buf"] = make([]byte, 4*32)
	files["mod.ini"] = []byte(
		clockINI + ini + "\n[TextureOverrideBody]\nhash = aabbccdd\nhandling = skip\nrun = CommandListBody\nResource\\SRMI\\BlendBuffer = ref ResourceWeights\n$\\SRMI\\vertex_count = 4\n[ResourceWeights]\ntype = StructuredBuffer\nstride = 32\nfilename = weights.buf\n",
	)
	p, err := analyzeMod(t.Context(), writeTestMod(t, files), "SRMI", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.tracks) != 0 {
		t.Fatal("raised the skinning count with an unmapped blend buffer")
	}
}

func TestStaticAttributeConsumedByAnotherMesh(t *testing.T) {
	files := meshFiles("Body")
	files["Body0.ib"] = indices16(2, 1, 0, 2, 0, 3)
	files["Body1.ib"] = indices16(2, 1, 0, 3, 0, 1)
	files["shared.buf"] = indices16(1, 1, 2, 2, 2, 2, 2, 2)
	ini := meshINI("Body", "ResourceBodyPosition", "")
	files["mod.ini"] = []byte(
		clockINI + ini + "\n[TextureOverrideBodyVertexLimitRaise]\nhash = 77777777\noverride_vertex_count = 4\n[TextureOverrideBody]\nhash = aabbccdd\nhandling = skip\nrun = CommandListBody\nvb2 = ResourceBodyBlend\ndrawindexed = auto\n[TextureOverrideOther]\nhash = 12345678\nhandling = skip\nvb2 = ResourceBodyBlend\ndraw = 1,0\n[ResourceBodyBlend]\ntype = Buffer\nstride = 4\nfilename = shared.buf\n",
	)
	p, err := analyzeMod(t.Context(), writeTestMod(t, files), "SRMI", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.tracks) != 0 {
		t.Fatal("remapped the other mesh's blend buffer")
	}
}

func TestInactiveFrameWithOuterDraw(t *testing.T) {
	files := meshFiles("Body")
	clock := strings.Replace(
		clockINI,
		"global $fps = 2",
		"global $fps = 2\nglobal $enabled = 0\nglobal $swapvar = 0",
		1,
	)
	clock = strings.Replace(
		clock,
		"$swapvar = (time * $fps % 2) // 1",
		"if $enabled == 1\n$swapvar = (time * $fps % 2 + 1) // 1\nendif",
		1,
	)
	mesh := strings.NewReplacer("$swapvar == 1", "$swapvar == 2", "$swapvar == 0", "$swapvar == 1").
		Replace(meshINI("Body", "ResourceBodyPosition", ""))
	files["mod.ini"] = []byte(withBodySkinningPass(files, clock+mesh, "run = CommandListBody\ndraw = 4,0"))
	p, err := analyzeMod(t.Context(), writeTestMod(t, files), "SRMI", nil)
	if err != nil {
		t.Fatal(err)
	}
	if keptReason(p, "ResourceBodyPosition.0") != ReasonVertexCountAmbiguous {
		t.Fatalf("inactive frame can reach the resized draw: %+v", p.kept)
	}
}

func TestReorderedMeshWithIndependentAttributeClock(t *testing.T) {
	for _, slot := range []string{"vb1", "vb2", "vb7", "vb31"} {
		t.Run(slot, func(t *testing.T) {
			files := meshFiles("Body")
			ini := clockINI + "\n$uv = (time * $fps % 3) // 1\n" + meshINI("Body", "ResourceBodyPosition", "") +
				"\n[TextureOverrideBodyVertexLimitRaise]\nhash = 77777777\noverride_vertex_count = 4\n[TextureOverrideMesh]\nhash = aabbccdd\nhandling = skip\nrun = CommandListBody\nrun = CommandListUV\ndrawindexed = 6,0,0\n[CommandListUV]\n"
			var defs string
			for frame := range 3 {
				if frame > 0 {
					ini += "else "
				}
				name := fmt.Sprintf("ResourceBody%s.%d", slot, frame)
				ini += fmt.Sprintf("if $uv == %d\n%s = %s\n", frame, slot, name)
				defs += fmt.Sprintf("\n[%s]\ntype = Buffer\nstride = 4\nfilename = %s.buf\n", name, name)
				files[name+".buf"] = indices16(1, 2, 3, 4, 5, 6, 7, uint16(frame+8))
			}
			files["mod.ini"] = []byte(ini + "endif\n" + defs)
			p, err := analyzeMod(t.Context(), writeTestMod(t, files), "SRMI", nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.tracks) != 0 || len(p.kept) == 0 {
				t.Fatalf("unmapped vertex attribute accepted: %+v", p.kept)
			}
		})
	}
}

func TestCommandListsSelectSameFrame(t *testing.T) {
	files := meshFiles("Body")
	for frame := range 2 {
		files[fmt.Sprintf("uv%d.buf", frame)] = indices16(1, 2, 3, 4, 5, 6, 7, 8)
	}
	ini := clockINI + `
$texture = (time * $fps % 2) // 1

[TextureOverrideBody]
hash = 12345678
if $texture == 0
    ps-t0 = ResourceSkin.0
else if $texture == 1
    ps-t0 = ResourceSkin.1
endif
run = CommandListPos
run = CommandListUV
run = CommandListIB
drawindexed = 6,0,0
`
	for _, part := range []struct{ section, slot, resource, layout, path string }{
		{"Pos", "vb0", "Position", "stride = 40", "Body%d.buf"},
		{"UV", "vb1", "Texcoord", "stride = 4", "uv%d.buf"},
		{"IB", "ib", "IB", "format = DXGI_FORMAT_R16_UINT", "Body%d.ib"},
	} {
		ini += "\n[CommandList" + part.section + "]\n"
		var defs string
		for frame := range 2 {
			if frame > 0 {
				ini += "else "
			}
			name := fmt.Sprintf("ResourceBody%s.%d", part.resource, frame)
			ini += fmt.Sprintf("if $swapvar == %d\n%s = %s\n", frame, part.slot, name)
			defs += fmt.Sprintf(
				"\n[%s]\ntype = Buffer\n%s\nfilename = %s\n",
				name,
				part.layout,
				fmt.Sprintf(part.path, frame),
			)
		}
		ini += "endif\n" + defs
	}
	ini += "\n[ResourceSkin.0]\nfilename = skin0.dds\n[ResourceSkin.1]\nfilename = skin1.dds\n"
	files["skin0.dds"], files["skin1.dds"] = []byte{0}, []byte{1}
	files["mod.ini"] = []byte(ini)
	mod, err := loadMod(t.Context(), writeTestMod(t, files))
	if err != nil {
		t.Fatal(err)
	}
	discover(mod, "SRMI")
	file := mod.files[0]
	states := file.bindingFlow().gameDrawBindings(file.callGraph().byName["textureoverridebody"])
	if len(states) != 2 {
		t.Fatalf("draw can use %d buffer combinations, want two frames", len(states))
	}
	for state := range states {
		_, frame, _ := strings.Cut(state.buffers[posSlot], ".")
		if state.buffers[uvSlot] != "ResourceBodyTexcoord."+frame || state.buffers[ibSlot] != "ResourceBodyIB."+frame {
			t.Fatalf("draw combines different frames: %v", state.buffers)
		}
	}
}

func TestSplitSkinningOverrides(t *testing.T) {
	for _, tc := range []struct {
		name, change, replacement string
	}{
		{name: "full draws"},
		{name: "offset", change: "draw = 5,0", replacement: "draw = 5,1"},
		{name: "selector write", change: "handling = skip\n    drawindexed", replacement: "$\\Example\\Master\\active = 0\n    handling = skip\n    drawindexed"},
		{name: "different guard", change: "== 1\n    handling", replacement: "== 2\n    handling"},
		{name: "conditional skip", change: "handling = skip\n    drawindexed", replacement: "if $other\nhandling = skip\nendif\n    drawindexed"},
		{name: "local texture command", change: "[CommandListPosition]", replacement: "[CommandList\\global\\ORFix\\ORFix]\ndrawindexed = 6,0,2\n[CommandListPosition]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := meshFiles("Body")
			maps.Copy(files, fiveVertexFrame())
			files["blend0.buf"] = make([]byte, 4*4)
			files["blend1.buf"] = make([]byte, 5*4)
			ini := clockINI + meshResources("Body", "ResourceBodyPosition") + `
[TextureOverrideBodyPosition]
hash = 11111111
run = CommandListPosition

[CommandListPosition]
if $swapvar == 0
    vb0 = ResourceBodyPosition.0
else if $swapvar == 1
    vb0 = ResourceBodyPosition.1
endif

[TextureOverrideBodyBlend]
hash = 22222222
run = CommandListBlend

[CommandListBlend]
if $swapvar == 0
    vb1 = ResourceBodyBlend.0
    handling = skip
    draw = 4,0
else if $swapvar == 1
    vb1 = ResourceBodyBlend.1
    handling = skip
    draw = 5,0
endif

[ResourceBodyBlend.0]
type = Buffer
stride = 4
filename = blend0.buf

[ResourceBodyBlend.1]
type = Buffer
stride = 4
filename = blend1.buf

[TextureOverrideBodyIB]
hash = 33333333
if $\Example\Master\active == 1
    handling = skip
    drawindexed = auto
endif

[TextureOverrideBodyA]
hash = 33333333
match_first_index = 0
if $\Example\Master\active == 1
    if $swapvar == 0
        ib = ResourceBodyIB.0
    else if $swapvar == 1
        ib = ResourceBodyIB.1
    endif
    run = CommandList\global\ORFix\ORFix
endif
`
			if tc.change != "" {
				ini = strings.Replace(ini, tc.change, tc.replacement, 1)
			}
			files["mod.ini"] = []byte(ini)
			p, err := analyzeMod(t.Context(), writeTestMod(t, files), "GIMI", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.change != "" {
				if len(p.tracks) != 0 {
					t.Fatal("accepted an unverified draw")
				}
				return
			}
			if len(p.tracks) != 1 {
				t.Fatalf("expected one animated mesh, kept %+v", p.kept)
			}
			if got := readTestINI(t, generateTestMod(t, p)); !strings.Contains(got, "draw = 6,0") {
				t.Fatalf("missing unified draw count in %s", got)
			}
		})
	}
}

func TestSRMIFixedSkinningCounts(t *testing.T) {
	for _, tc := range []struct {
		name, draw, after, stage string
		partial                  bool
	}{
		{name: "whole mesh", draw: "4,0"},
		{name: "explicit pre skinning draw", draw: "4,0", stage: "pre "},
		{name: "offset", draw: "4,1", partial: true},
		{name: "additional partial draw", draw: "4,0", after: "draw = 1,3", partial: true},
		{name: "partial instanced draw", draw: "4,0", after: "drawinstanced = 1,1,3,0", partial: true},
		{name: "post draw", draw: "4,0", after: "post draw = 1,3", partial: true},
		{name: "another buffer", draw: "4,0", after: "vb0 = ResourceOther\ndraw = 1,3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := meshFiles("Body")
			maps.Copy(files, fiveVertexFrame())
			files["other.buf"] = append(positionRecords(0), positionRecords(1)...)
			ini := meshINI("Body", "ResourceBodyPosition", tc.after)
			for _, frame := range []string{"0", "1"} {
				bind := "vb0 = ResourceBodyPosition." + frame
				blend := "ResourceBodyBlend." + frame
				count := len(files["Body"+frame+".buf"]) / 40
				files[blend+".buf"] = make([]byte, count*4)
				ini += "\n[" + blend + "]\ntype = Buffer\nstride = 4\nfilename = " + blend + ".buf\n"
				lines := []string{
					bind,
					"vb2 = " + blend,
					tc.stage + "draw = " + tc.draw,
					`Resource\SRMI\PositionBuffer = ref ResourceBodyPosition.` + frame,
					`$\SRMI\vertex_count = 4`,
				}
				ini = strings.Replace(ini, bind, strings.Join(lines, "\n"), 1)
			}
			files["mod.ini"] = []byte(clockINI + ini + `
[TextureOverrideBodyBlend]
hash = 11111111
handling = skip
run = CommandListBody

[TextureOverrideBodyVertexLimitDraw]
hash = 12345678
override_vertex_count = 4

[TextureOverrideOtherVertexLimitDraw]
hash = 87654321
override_vertex_count = 4

[ResourceOther]
type = Buffer
stride = 40
filename = other.buf
`)
			p, err := analyzeMod(t.Context(), writeTestMod(t, files), "SRMI", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.partial {
				if reason := keptReason(p, "ResourceBodyPosition.0"); reason != ReasonVertexCountAmbiguous {
					t.Errorf("partial draw kept for %q", reason)
				}
				return
			}
			if len(p.tracks) != 1 {
				t.Fatalf("expected an animated body, kept %+v", p.kept)
			}
			got := readTestINI(t, generateTestMod(t, p))
			for _, want := range []string{tc.stage + "draw = 6,0", `$\SRMI\vertex_count = 6`, "hash = 12345678\noverride_vertex_count = 6", "hash = 87654321\noverride_vertex_count = 4"} {
				if !strings.Contains(got, want) {
					t.Fatalf("missing %q in output:\n%s", want, got)
				}
			}
		})
	}
}

func TestTimeFrameRemap(t *testing.T) {
	for _, tc := range []struct {
		name, rules string
		want        []int
	}{
		{"repeat", "if $swapvar == 6\n$swapvar = 7\nendif", []int{0, 2, 2}},
		{"independent", "if $swapvar == 5\n$swapvar = 6\nendif\nif $swapvar == 7\n$swapvar = 5\nendif", []int{1, 1, 0}},
		{"chained", "if $swapvar == 5\n$swapvar = 6\nendif\nif $swapvar == 6\n$swapvar = 5\nendif", []int{0, 0, 2}},
		{"exclusive", "if $swapvar == 5\n$swapvar = 6\nelif $swapvar == 6\n$swapvar = 5\nendif", []int{1, 0, 2}},
		{"nested range", `if $swapvar >= $start && $swapvar < 7
	if $swapvar != 6
		$swapvar = $swapvar + 1
	endif
else
	$swapvar = $start
endif`, []int{1, 1, 0}},
		{"dynamic", "if $toggle\n$swapvar = 6\nendif", nil},
		{"out of range", "if $swapvar == 6\n$swapvar = 8\nendif", nil},
		{"fractional", "if $swapvar == 6\n$swapvar = 6.5\nendif", nil},
		{"mixed stages", "if $swapvar == 6\npost $swapvar = 5\nendif", nil},
		{"external write", "if $swapvar == 6\n$swapvar = 5\nendif\n[KeyChange]\n$swapvar = 6", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := meshFiles("Body")
			files["Body2.buf"] = positionRecords(2)

			// The last vertex moves only in the middle frame.
			copy(files["Body2.buf"][3*40:], files["Body0.buf"][3*40:])

			ini := `[Constants]
global $start = 5
global $swapvar = 5
global persist $toggle = 1
[Present]
$swapvar = (time * 40 % 3 + $start) // 1
` + tc.rules + `
[TextureOverrideBody]
hash = 11111111
if $swapvar == 5
vb0 = ResourceBodyPosition.0
else if $swapvar == 6
vb0 = ResourceBodyPosition.1
else if $swapvar == 7
vb0 = ResourceBodyPosition.2
endif
ib = ResourceBodyIB.0
drawindexed = auto
[ResourceBodyPosition.2]
type = Buffer
stride = 40
filename = Body2.buf
` + meshResources("Body", "ResourceBodyPosition")
			files["mod.ini"] = []byte(ini)
			p, err := analyzeMod(t.Context(), writeTestMod(t, files), "SRMI", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == nil {
				if len(p.tracks) != 0 || keptReason(p, "$swapvar") != ReasonClockWrittenElsewhere {
					t.Fatalf("unsafe remap: %+v", p.kept)
				}
				return
			}
			if len(p.tracks) != 1 || len(p.kept) != 0 {
				t.Fatalf("tracks %+v kept %+v", p.summaries(), p.kept)
			}
			target := generateTestMod(t, p)
			got, err := os.ReadFile(filepath.Join(target, outputDir, "Body_frames.buf"))
			if err != nil {
				t.Fatal(err)
			}
			var want []byte
			size := 4 * 40
			if !slices.Contains(tc.want, 1) {
				size = 3 * 40
			}
			for _, frame := range tc.want {
				want = append(want, files[fmt.Sprintf("Body%d.buf", frame)][:size]...)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("expected frame sequence %v (%d bytes), got %d bytes", tc.want, len(want), len(got))
			}
		})
	}
}

func TestConditionalTimeClockInitialPose(t *testing.T) {
	clock := strings.Replace(
		clockINI,
		"[Present]",
		"global $swapvar = 1\nglobal $enabled = 0\n[Present]\nif $enabled",
		1,
	) + "endif\n"
	files := meshFiles("Body")
	files["mod.ini"] = []byte(
		clock + strings.ReplaceAll(
			meshINI("Body", "ResourceBodyPosition", ""),
			"ib = ResourceBodyIB.1",
			"ib = ResourceBodyIB.0",
		),
	)
	p, err := analyzeMod(t.Context(), writeTestMod(t, files), "SRMI", nil)
	if err != nil || len(p.tracks) != 1 {
		t.Fatalf("analyze: %v, plan %+v", err, p)
	}
	target := generateTestMod(t, p)
	base, err := os.ReadFile(filepath.Join(target, outputDir, "Body_base.buf"))
	if err != nil || !bytes.Equal(base, files["Body1.buf"]) {
		t.Errorf("base differs from frame 1: %v", err)
	}
	if !strings.Contains(readTestINI(t, target), "global $nhd_ca_phase_swapvar = 1\n") {
		t.Error("expected phase 1 while the clock is disabled")
	}
}

const accumulatorINI = `[Constants]
global $cursor = 0
global $swapvar = 0
global $mode = 0
[Present]
$cursor = $cursor + 0.5
`

func TestAccumulatorUnsafeTransitions(t *testing.T) {
	for _, tc := range []struct{ name, reset, draw string }{
		{"indexed offset", "", "drawindexed = 3,0,1"},
		{"instanced offset", "", "drawindexedinstanced = 3,1,0,1,0"},
		{"reset after increment", "if $cursor >= 1\n$cursor = 0\nendif", "drawindexed = auto"},
		{"mode boundary", "if $mode == 0 && $cursor >= 1\n$cursor = 0\nendif", "drawindexed = auto"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := meshFiles("Body")
			files["Body0.ib"], files["Body1.ib"] = indices16(0, 1, 2), indices16(0, 1, 2)
			files["mod.ini"] = []byte(accumulatorINI + tc.reset + "\n$swapvar = $cursor//1\n" +
				meshINI("Body", "ResourceBodyPosition", tc.draw))
			p, err := analyzeMod(t.Context(), writeTestMod(t, files), "GIMI", nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.tracks) != 0 || len(p.kept) == 0 {
				t.Fatalf("unsafe transition: tracks %+v, kept %+v", p.summaries(), p.kept)
			}
		})
	}
}

func TestMotionReorderedTriangles(t *testing.T) {
	var workspace motionWorkspace
	a := motionFrame{
		points:  [][3]float32{{0, 0, 0}, {1, 0, 0}, {0, 1, 0}, {10, 0, 0}, {11, 0, 0}, {10, 1, 0}},
		indices: [][]uint32{{0, 1, 2, 3, 4, 5}},
	}
	b := a
	b.indices = [][]uint32{{3, 4, 5, 0, 1, 2}}
	if step := workspace.between(a, b); len(step.data) != 0 {
		t.Fatal("stationary triangles moved when their draw order changed")
	}
	b.points = append([][3]float32(nil), a.points...)
	for i := range b.points {
		b.points[i][2] = 0.1
	}
	a.texcoord = []byte{1, 2, 3, 4, 5, 6}
	b.texcoord = a.texcoord
	if step := workspace.between(a, b); len(step.data) != 0 {
		t.Fatal("translated triangles with reordered indices lost their UV correspondence")
	}
}

func TestMotionLocalCorrespondence(t *testing.T) {
	a := motionFrame{
		points:  [][3]float32{{0, 0, 0}, {1, 0, 0}, {0, 1, 0}, {1, 1, 0}, {1, 0, 0}},
		indices: [][]uint32{{0, 1, 2, 2, 4, 3}},
	}
	b := motionFrame{
		points:  [][3]float32{{0, 0, 0.1}, {1, 0, 0.05}, {0, 1, 0}, {1, 1, 2}, {1, 0, -0.05}},
		indices: a.indices,
	}
	var workspace motionWorkspace
	step := workspace.between(a, b)

	// Reuse the first three vertices after the split seam has disappeared.
	a.points = a.points[:3]
	a.indices = [][]uint32{{0, 1, 2}}
	b = motionFrame{points: [][3]float32{{0, 0, 1}, {1, 0, 1}, {0, 1, 1}}, indices: a.indices}
	if next := workspace.between(a, b); len(next.data) != 3*motionStride {
		t.Fatalf("want all three vertices to translate after the split, got %x", next.data)
	}
	if len(step.data) != motionStride || binary.LittleEndian.Uint32(step.data) != 0 ||
		binary.LittleEndian.Uint32(step.data[12:]) != math.Float32bits(0.1) {
		t.Fatalf("want only the small, unambiguous motion at vertex 0, got %x", step.data)
	}
}

func TestMotionThinTriangle(t *testing.T) {
	a := motionFrame{points: [][3]float32{{0, 0, 0}, {2, 0, 0}, {1, 0.01, 0}}, indices: [][]uint32{{0, 1, 2}}}
	b := motionFrame{points: [][3]float32{{0, 0, 0}, {2, 0, 0}, {1, -0.01, 0}}, indices: a.indices}
	if step := new(motionWorkspace).between(a, b); len(step.data) != 0 {
		t.Fatal("interpolation folded a thin triangle across its base")
	}
}

func TestAccumulatorKeepsFrameBindings(t *testing.T) {
	ini := `[Constants]
global $cursor = 0
global $pose = 0
global $speed = 2
global $limit = 4
global $enabled = 1
[Present]
if $enabled
    if ($cursor + (1/$speed)) < $limit
        $cursor = $cursor + (1/$speed)
    else
        $cursor = 0
    endif
endif
$pose = $cursor//1

[CommandListMesh]
`
	files := map[string][]byte{}
	var skin, resources string
	for i, count := range []int{4, 5, 4, 4, 4} {
		if i != 0 {
			ini += "else "
			skin += "else "
		}
		ini += fmt.Sprintf(
			"if $pose == %[1]d\n    vb0 = ResourceMeshPosition.%[1]d\n    ib = ResourceMeshIB.%[1]d\n",
			i,
		)
		skin += fmt.Sprintf("if $pose == %d\n    vb1 = ResourceMeshBlend.%d\n    draw = %d, 0\n", i, i, count)
		resources += fmt.Sprintf(`
[ResourceMeshPosition.%[1]d]
type = Buffer
stride = 40
filename = p%[1]d.buf
[ResourceMeshIB.%[1]d]
type = Buffer
format = DXGI_FORMAT_R16_UINT
filename = i%[1]d.ib
[ResourceMeshBlend.%[1]d]
type = Buffer
stride = 32
filename = b%[1]d.buf
`, i)
		pos := positionRecords(i)
		ib := indices16(0, 1, 2)
		switch i {
		case 0, 2:
			ib = indices16(0, 1, 2, 0, 2, 3)
		case 1:
			pos = append(pos, pos[:40]...)
			ib = indices16(0, 1, 2, 4, 2, 3)
		}
		files[fmt.Sprintf("p%d.buf", i)] = pos
		files[fmt.Sprintf("i%d.ib", i)] = ib
		files[fmt.Sprintf("b%d.buf", i)] = make([]byte, count*32)
	}
	files["mod.ini"] = []byte(ini + "endif\n[CommandListSkin]\n" + skin + "endif\n" + resources)
	root := writeTestMod(t, files)
	p, err := analyzeMod(t.Context(), root, "GIMI", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.tracks) != 1 || len(p.kept) != 0 {
		t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
	}
	if steps := p.tracks[0].motion; len(steps) != 2 || steps[0].frame != 0 || steps[1].frame != 1 {
		t.Fatal("only 0 through 2 is continuous: the next frame changes topology and the last step resets the cursor")
	}
	target := generateTestMod(t, p)
	converted, err := loadMod(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	if size := converted.Files[0].Resources["resourcemeshposition.0"].Array; size != "5" {
		t.Fatalf("working buffer capacity %q, want 5", size)
	}
	for name, want := range files {
		if name == "mod.ini" {
			continue
		}
		got, err := os.ReadFile(filepath.Join(target, name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("source buffer %s changed: %v", name, err)
		}
	}

	files["mod.ini"] = bytes.Replace(
		files["mod.ini"],
		[]byte("stride = 40\nfilename = p1.buf"),
		[]byte("stride = 20\nfilename = p1.buf"),
		1,
	)
	p, err = analyzeMod(t.Context(), writeTestMod(t, files), "GIMI", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.tracks) != 0 || keptReason(p, "ResourceMeshPosition.0") != ReasonLayoutUnknown {
		t.Fatalf("mixed strides: tracks %+v, kept %+v", p.summaries(), p.kept)
	}
}

func TestConvertCounterAnimation(t *testing.T) {
	init := positionRecords(1)
	root := writeTestMod(t, map[string][]byte{
		"mod.ini": []byte(counterModINI), "Body0.buf": positionRecords(0), "Body1.buf": init,
	})
	p, err := analyzeMod(t.Context(), root, "GIMI", nil)
	if err != nil {
		t.Fatal(err)
	}
	if tracks := p.summaries(); len(tracks) != 1 || tracks[0].Frames != 2 || tracks[0].Clock != "$swapvar" {
		t.Fatalf("tracks %+v, kept %+v", tracks, p.kept)
	}
	target := generateTestMod(t, p)
	base, err := os.ReadFile(filepath.Join(target, outputDir, "Body_base.buf"))
	if err != nil || !bytes.Equal(base, init) {
		t.Fatalf("base buffer differs from the initial pose: %v", err)
	}
	ini := readTestINI(t, target)
	if !strings.Contains(ini, "global $nhd_ca_phase_swapvar = 1\n") {
		t.Fatalf("initial phase differs from the initial pose:\n%s", ini)
	}
	_, present, _ := strings.Cut(ini, "[Present]\n")
	present, _, _ = strings.Cut(present, "\n[")
	before, after, found := strings.Cut(present, "$nhd_ca_phase_swapvar = ")
	phase, rest, _ := strings.Cut(after, "\n")
	if !found || !strings.Contains(before, "    endif\nendif\n") ||
		!strings.Contains(rest, "post $counter=$counter+1\n") ||
		!strings.Contains(rest, "pre run = CommandListNhdFI_Render_Body\n") {
		t.Fatalf("phase must follow frame selection and precede dispatch and counter advance:\n%s", present)
	}
	expr, ok := frameswap.ParseExpr(phase)
	if !ok {
		t.Fatalf("invalid phase %q", phase)
	}
	for tick, want := range []float64{0, 0.25, 0.5, 0.75, 1, 1.25, 1.5, 1.75, 0} {
		frame := 2 + (tick/4)%2
		got, ok := expr.Eval(map[string]float64{"swapvar": float64(frame), "counter": float64(tick)})
		if !ok || got != want {
			t.Errorf("Present %d, frame %d: phase %v, want %v", tick, frame, got, want)
		}
	}
}

func TestCounterAnimationKeptReason(t *testing.T) {
	for _, tt := range []struct {
		name, old, replacement, reason string
	}{
		{"fractional period", "global $period = 4", "global $period = 0.5", ReasonClockUnsupported},
		{"zero period", "global $period = 4", "global $period = 0", ReasonClockUnsupported},
		{"period one", "global $period = 4", "global $period = 1", ReasonClockUnsupported},
		{"start expression", "        $swapvar = $start\n", "        $swapvar = $start + 1\n", ReasonClockUnsupported},
		{"initial frame outside range", "global $swapvar = 3", "global $swapvar = 0", ReasonClockUnsupported},
		{"counter rewritten", "run = CommandListBody", "run = CommandListBody\n$counter = 0", ReasonClockWrittenElsewhere},
		{"frame rewritten", "run = CommandListBody", "run = CommandListBody\n$swapvar = 2", ReasonClockWrittenElsewhere},
		{"mutable period", "run = CommandListBody", "run = CommandListBody\n$period = 2", ReasonClockRangeMutable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ini := strings.Replace(counterModINI, tt.old, tt.replacement, 1)
			root := writeTestMod(t, map[string][]byte{
				"mod.ini": []byte(ini), "Body0.buf": positionRecords(0), "Body1.buf": positionRecords(1),
			})
			p, err := analyzeMod(t.Context(), root, "GIMI", nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.tracks) != 0 || len(p.kept) != 1 || p.kept[0].Reason != tt.reason {
				t.Fatalf("tracks %+v, kept %+v, want %s", p.summaries(), p.kept, tt.reason)
			}
		})
	}
}

func TestDiscoverClockNamespace(t *testing.T) {
	for _, tc := range []struct {
		name, namespace, other string
		reject                 bool
	}{
		{"master comparison", "", `[Present]
if $\Mod\Master\swapvar==1
    $active = 1
endif`, false},
		{"unrelated write", `namespace = Mod\Body`, `[Present]
$\Mod\Master\swapvar = 1`, false},
		{"qualified write", `namespace = Mod\Body`, `[Present]
post $\mod\body\SwapVar = 1`, true},
		{"shared namespace", `namespace = Mod\Body`, `namespace = Mod\Body
[Present]
$swapvar = 1`, true},
		{"local initializer", `namespace = Mod\Body`, `namespace = Mod\Body
[CommandListHelper]
local $swapvar = 0`, false},
		{"nested local write", `namespace = Mod\Body`, `namespace = Mod\Body
[CommandListHelper]
local $SwapVar
if $active
    post $swapvar = 1
endif`, false},
		{"global in sibling branch", `namespace = Mod\Body`, `namespace = Mod\Body
[CommandListHelper]
if $active
    local $swapvar
else
    $swapvar = 1
endif`, true},
		{"explicit global masked by local", `namespace = Mod\Body`, `namespace = Mod\Body
[CommandListHelper]
local $swapvar
$\Mod\Body\swapvar = 1`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := meshFiles("Body")
			files["mod.ini"] = []byte(tc.namespace + "\n" + serviceModINI)
			files["other.ini"] = []byte(tc.other)
			p, err := analyzeMod(t.Context(), writeTestMod(t, files), "ZZMI", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.reject {
				if keptReason(p, "$swapvar") != ReasonClockWrittenElsewhere {
					t.Fatalf("expected a conflicting clock write, kept %+v", p.kept)
				}
			} else if len(p.tracks) != 1 {
				t.Fatalf("expected an animated body, kept %+v", p.kept)
			}
		})
	}
}

func TestDiscoverRejectsReassignedFrameRange(t *testing.T) {
	files := meshFiles("Body")
	ini := strings.Replace(serviceModINI, "[Present]", "global $n = 2\n$n = 1 + 2\n\n[Present]", 1)
	files["mod.ini"] = []byte(strings.Replace(ini, "% 2", "% $n", 1))
	p, err := analyzeMod(t.Context(), writeTestMod(t, files), "GIMI", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.tracks) != 0 || len(p.kept) != 1 || p.kept[0].Reason != ReasonClockRangeMutable {
		t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
	}
}

func TestDiscoverReservesNaturalTrackIDs(t *testing.T) {
	files := make(map[string][]byte)
	for i, mesh := range []string{"Body_A", "BodyA", "BodyA2"} {
		for name, data := range meshFiles(mesh) {
			files[name] = data
		}
		ini := strings.ReplaceAll(serviceModINI, "Body", mesh)
		hash := strings.Repeat(string(rune('3'+i)), 8)
		ini = strings.Replace(ini, "11111111", hash, 1)
		files[string(rune('a'+i))+".ini"] = []byte(ini)
	}
	p, err := analyzeMod(t.Context(), writeTestMod(t, files), "GIMI", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"BodyA", "BodyA3", "BodyA2"}
	if len(p.tracks) != len(want) {
		t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
	}
	target := generateTestMod(t, p)
	for i, id := range want {
		if got := p.tracks[i].id; got != id {
			t.Fatalf("track %d: got %q, want %q", i, got, id)
		}
		if _, err := os.Stat(filepath.Join(target, outputDir, id+".hlsl")); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDiscoverHyphenatedResourceNames(t *testing.T) {
	tests := []struct {
		name, mesh, other, id, reason string
	}{
		{name: "hyphen", mesh: "Obj-Body", id: "ObjBody"},
		{name: "digit after hyphen", mesh: "Obj-2Body", id: "Obj2Body"},
		{
			name:   "namespaced reference from another INI",
			mesh:   "Obj-Body",
			other:  "[TextureOverrideOther]\nhash = 33333333\nvb0 = Resource\\ns\\Obj-BodyPosition.0\n",
			reason: ReasonExternalReference,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := meshFiles(tt.mesh)
			files["mod.ini"] = []byte(strings.ReplaceAll(serviceModINI, "Body", tt.mesh))
			if tt.other != "" {
				files["other.ini"] = []byte(tt.other)
			}
			p, err := analyzeMod(t.Context(), writeTestMod(t, files), "GIMI", nil)
			if err != nil {
				t.Fatal(err)
			}

			if tt.reason != "" {
				if len(p.tracks) != 0 || len(p.kept) != 1 || p.kept[0].Reason != tt.reason {
					t.Fatalf("tracks %+v, kept %+v, want %s", p.summaries(), p.kept, tt.reason)
				}
				return
			}
			if len(p.tracks) != 1 || len(p.kept) != 0 || p.tracks[0].id != tt.id {
				t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
			}
			generateTestMod(t, p)
		})
	}
}

// gimiObjectINI is the GIMI object template merged into frames: vb0 under
// the vertex buffer hash, the draw under the index buffer hash, and the
// indices under a match_first_index override of that hash.
func gimiObjectINI(bodyExtra, skip string, headIndices bool) string {
	ini := clockINI + `
[TextureOverrideBody]
hash = 11111111
run = CommandListBody

[TextureOverrideBodyIB]
hash = 22222222
run = CommandListBodyIB

[CommandListBody]
if $swapvar == 0
	vb0 = ResourceBody.0
` + bodyExtra + `else if $swapvar == 1
	vb0 = ResourceBody.1
` + strings.ReplaceAll(bodyExtra, ".0", ".1") + `endif

[CommandListBodyIB]
if $swapvar == 0
` + skip + `	drawindexed = auto
else if $swapvar == 1
` + skip + `	drawindexed = auto
endif
`
	if headIndices {
		ini += `
[TextureOverrideBodyHead]
hash = 22222222
match_first_index = 0
run = CommandListBodyHead

[CommandListBodyHead]
if $swapvar == 0
	ib = ResourceBodyHeadIB.0
else if $swapvar == 1
	ib = ResourceBodyHeadIB.1
endif
`
	}
	for frame := range 2 {
		ini += fmt.Sprintf(`
[ResourceBody.%[1]d]
type = Buffer
stride = 40
filename = Body%[1]d.buf

[ResourceBodyHeadIB.%[1]d]
type = Buffer
format = DXGI_FORMAT_R16_UINT
filename = Body%[1]d.ib
`, frame)
	}
	return ini
}

func TestGIMIObjectDrawLink(t *testing.T) {
	const skip = "\thandling = skip\n"
	for _, tt := range []struct {
		name   string
		ini    string
		reason string
	}{
		{
			name: "numbered vertex and index overrides",
			ini: strings.NewReplacer("[TextureOverrideBody]", "[TextureOverrideBody12]",
				"[TextureOverrideBodyIB]", "[TextureOverrideBodyIB12]").Replace(gimiObjectINI("", skip, true)),
		},
		{name: "indices under the index buffer hash", ini: gimiObjectINI("", skip, true)},
		{name: "indices with positions", ini: gimiObjectINI("\tib = ResourceBodyHeadIB.0\n", skip, false)},
		{name: "game draw not skipped", ini: gimiObjectINI("", "", true), reason: ReasonNoIndexBuffer},
		{
			name:   "non-indexed draw",
			ini:    gimiObjectINI("\tdraw = 1, 0\n", skip, true),
			reason: ReasonVertexCountGrows,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			files := meshFiles("Body")
			maps.Copy(files, fiveVertexFrame())
			files["mod.ini"] = []byte(tt.ini)
			p, err := analyzeMod(t.Context(), writeTestMod(t, files), "GIMI", nil)
			if err != nil {
				t.Fatal(err)
			}

			if tt.reason != "" {
				if len(p.tracks) != 0 || keptReason(p, "ResourceBody.0") != tt.reason {
					t.Fatalf("tracks %+v, kept %+v, want %s", p.summaries(), p.kept, tt.reason)
				}
				return
			}
			if len(p.tracks) != 1 || len(p.kept) != 0 || p.tracks[0].unify.count != 6 {
				t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
			}
			ini := readTestINI(t, generateTestMod(t, p))
			for _, want := range []string{"vb0 = ResourceNhdFI_Body_Out", "filename = ComputeAnim/Body_bodyheadib0.ib"} {
				if !strings.Contains(ini, want) {
					t.Errorf("converted INI lacks %q:\n%s", want, ini)
				}
			}
			if strings.Contains(ini, "[ResourceBodyHeadIB.1]") {
				t.Errorf("converted INI keeps the second frame's indices:\n%s", ini)
			}
		})
	}
}

func TestGIMIPackedRecords(t *testing.T) {
	for _, tt := range []struct {
		name string
		badW bool
	}{
		{name: "packed object"},
		{name: "inconsistent second frame", badW: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			files := meshFiles("Body")
			ini := gimiObjectINI("", "\thandling = skip\n", true)
			files["mod.ini"] = []byte(strings.ReplaceAll(ini, "stride = 40", "stride = 24"))
			for frame := range 2 {
				var data []byte
				for v := range 4 {
					for _, word := range []uint32{
						uint32(encodeHalf(float32(v + frame))), 0x3c000000, 0x7f7f0000, 0, 0, 0x7f00007f,
					} {
						data = binary.LittleEndian.AppendUint32(data, word)
					}
				}
				if frame == 1 && tt.badW {
					data[3*24+7] = 0
				}
				files[fmt.Sprintf("Body%d.buf", frame)] = data
			}

			p, err := analyzeMod(t.Context(), writeTestMod(t, files), "GIMI", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tt.badW {
				if len(p.tracks) != 0 || len(p.kept) != 1 || p.kept[0].Reason != ReasonLayoutUnknown ||
					!strings.HasSuffix(p.kept[0].Detail, "Body1.buf frame 1") {
					t.Fatalf("tracks %+v, kept %+v, want layout rejection for Body1.buf frame 1", p.summaries(), p.kept)
				}
				return
			}
			if len(p.tracks) != 1 || len(p.kept) != 0 || !p.tracks[0].layout.packed {
				t.Fatalf("want one packed track, got tracks %+v, kept %+v", p.summaries(), p.kept)
			}
			generateTestMod(t, p)
		})
	}
}

func TestEFMIDispatchLimitCountsAllVertices(t *testing.T) {
	limit := maxDispatchGroups * threadsPerGroup
	for _, vertices := range []int{limit - 1, limit, limit + 1} {
		track := track{
			layout: recordLayout{kind: layoutEFMI, stride: 16},
			counts: []int{vertices, vertices},
			unify:  &unified{count: vertices, animated: []uint32{0}},
		}
		wantReason, wantGroups := "", maxDispatchGroups
		if vertices > limit {
			wantReason, wantGroups = ReasonTrackTooLarge, maxDispatchGroups+1
		}
		if reason, detail := track.checkShaderLimits(); reason != wantReason {
			t.Errorf("%d vertices: got %q (%s), want %q", vertices, reason, detail, wantReason)
		}
		if groups := track.dispatchGroups(); groups != wantGroups {
			t.Errorf("%d vertices: got %d dispatch groups, want %d", vertices, groups, wantGroups)
		}
	}
}
