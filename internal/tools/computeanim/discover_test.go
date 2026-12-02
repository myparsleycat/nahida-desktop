package computeanim

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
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
` + after + `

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

func TestDiscoverVertexCountsAndReferences(t *testing.T) {
	tests := []struct {
		name     string
		importer string
		ini      string
		extra    map[string][]byte
		check    func(t *testing.T, p *plan)
	}{
		{
			name:     "count in a calling section is raised",
			importer: "SRMI",
			ini: clockINI + `
[TextureOverrideBody]
hash = 11111111
run = CommandListBody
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
			name:     "draw of another mesh keeps its count",
			importer: "GIMI",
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
			ini: clockINI + meshINI("Body", "ResourceBodyPosition", "draw = 4, 0") + `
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
			name:     "files of a disabled INI stay in the copy",
			importer: "GIMI",
			ini:      clockINI + meshINI("Body", "ResourceBodyPosition", "draw = 4, 0"),
			extra: map[string][]byte{"DISABLED_mod.ini": []byte(`[ResourceAlt]
type = Buffer
stride = 40
filename = Body1.buf
`)},
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if len(p.tracks) != 1 {
					t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
				}
				target := generateTestMod(t, p)
				for _, name := range []string{"DISABLED_mod.ini", "Body1.buf"} {
					if _, err := os.Stat(filepath.Join(target, name)); err != nil {
						t.Fatal(err)
					}
				}
			},
		},
		{
			name:     "replaced disabled INIs are not copied",
			importer: "GIMI",
			ini: `; Merged Mod: .\01\Body.ini` + "\n" + clockINI + meshINI(
				"Body",
				"ResourceBodyPosition",
				"draw = 4, 0",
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
			name:     "count after a run follows the bindings of the run section",
			importer: "GIMI",
			ini: clockINI + `
[TextureOverrideBody]
hash = 11111111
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
			name:     "count in a command list the selection runs is raised",
			importer: "GIMI",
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
			name:     "count inside a kept frame selection keeps the track",
			importer: "GIMI",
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
			ini: clockINI + meshINI("Body", "ResourceBody", "draw = 4, 0") + `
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
			name:     "count in a command list another mesh's section runs keeps the track",
			importer: "GIMI",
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
			name:     "command list run after another mesh's binding keeps its count",
			importer: "GIMI",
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
run = CommandListBody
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
			name:     "binding in an unbalanced command list keeps the track",
			importer: "GIMI",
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
			name:     "count in a hash section the selection also runs keeps the track",
			importer: "GIMI",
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
			name:     "count after a custom shader binding another mesh keeps the track",
			importer: "GIMI",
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
			name:     "sections sharing a name keep their own game binding",
			importer: "GIMI",
			ini: clockINI + `
[TextureOverrideBody]
hash = 11111111
draw = 4, 0
run = CommandListBody

[TextureOverrideBody]
hash = 22222222
draw = 4, 0
` + meshINI("Body", "ResourceBodyPosition", ""),
			check: func(t *testing.T, p *plan) {
				t.Helper()
				if len(p.tracks) != 1 {
					t.Fatalf("tracks %+v, kept %+v", p.summaries(), p.kept)
				}
				text := readTestINI(t, generateTestMod(t, p))
				first := regexp.MustCompile(`hash = 11111111\r?\ndraw = 5, 0`)
				second := regexp.MustCompile(`hash = 22222222\r?\ndraw = 4, 0`)
				if !first.MatchString(text) || !second.MatchString(text) {
					t.Fatalf("draw counts:\n%s", text)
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
			files["mod.ini"] = []byte(tt.ini)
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
