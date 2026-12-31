package modelviewer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nahida.live/desktop/internal/infra"
)

func parseModINI(text string) []modINISection {
	return parseModelViewerINI(text, "").Sections
}

func TestParseModelViewerINIMatchesElectronCommentsAndDuplicateSections(t *testing.T) {
	parsed := parseModelViewerINI(
		"\ufeff[KeyToggle]\nkey = no_ctrl K ; keep\n$Mode = 0, 1 ; trim\n[KeyToggle]\nback = L ; keep\n$Reset = 0 ; trim\n",
		"mod.ini",
	)
	if len(parsed.Sections) != 1 {
		t.Fatalf("sections = %#v", parsed.Sections)
	}
	lines := parsed.Sections[0].Lines
	want := []string{"key = no_ctrl K ; keep", "$Mode = 0, 1", "back = L ; keep", "$Reset = 0"}
	if len(lines) != len(want) {
		t.Fatalf("lines = %#v", lines)
	}
	for index := range want {
		if lines[index] != want[index] {
			t.Fatalf("line %d = %q, want %q", index, lines[index], want[index])
		}
	}
	meta := parsed.Lines["KeyToggle"]
	if len(meta) != 4 || meta[0].INIPath != "mod.ini" || meta[0].LineNo != 2 || meta[0].Section != "KeyToggle" {
		t.Fatalf("metadata = %#v", meta)
	}
}

func TestViewerINIResourcePathAndLineOrigin(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{`"skin;hat.dds"`, "skin;hat.dds"},
		{"'skin;hat.dds'", "skin;hat.dds"},
		{"Girl's Hair.dds", "Girl's Hair.dds"},
		{"Rock 'n Roll.dds", "Rock 'n Roll.dds"},
	} {
		parsed := parseModelViewerINI(
			"; note\r\n[ResourceHat] trailing text\nfilename = "+tc.value+" ; alternate\n",
			"hat.ini",
		)
		if len(parsed.Sections) != 1 || parsed.Sections[0].Value("filename") != tc.want {
			t.Fatalf("resource for %q = %#v", tc.value, parsed.Sections)
		}
		if lines := parsed.Lines["ResourceHat"]; len(lines) != 1 || lines[0].LineNo != 3 {
			t.Fatalf("source lines = %#v", lines)
		}
	}
}

func TestDiscoverModelViewerINIsOrderDepthAndLimit(t *testing.T) {
	root := t.TempDir()
	writeINI := func(relative string) {
		t.Helper()
		path := filepath.Join(root, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("[Constants]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeINI("b.ini")
	writeINI("a.ini")
	writeINI("DISABLEDskip.ini")
	writeINI(filepath.Join("DISABLED backup", "hidden.ini"))
	for index := range maxModelViewerINIFiles {
		writeINI(filepath.Join("one", fmt.Sprintf("c%02d.ini", index)))
	}
	// A merged mod nests each variant's INI as part/variant/part/mod.ini.
	writeINI(filepath.Join("deep", "variant", "part", "kept.ini"))
	writeINI(filepath.Join("deep", "variant", "part", "four", "ignored.ini"))
	paths, err := discoverModelViewerActiveINIs(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != maxModelViewerINIFiles {
		t.Fatalf("paths = %#v", paths)
	}
	last := fmt.Sprintf("c%02d.ini", maxModelViewerINIFiles-4)
	if filepath.Base(paths[0]) != "a.ini" || filepath.Base(paths[1]) != "b.ini" ||
		filepath.Base(paths[2]) != "kept.ini" || filepath.Base(paths[maxModelViewerINIFiles-1]) != last {
		t.Fatalf("order = %#v", paths)
	}
	for _, path := range paths {
		if base := filepath.Base(path); base == "ignored.ini" || base == "DISABLEDskip.ini" || base == "hidden.ini" {
			t.Fatalf("unexpected path %q", path)
		}
	}
}

func TestDiscoverModelViewerINIsKeepsAllRootFilesAtThreshold(t *testing.T) {
	root := t.TempDir()
	for index := range maxModelViewerINIFiles + 1 {
		path := filepath.Join(root, fmt.Sprintf("%02d.ini", index))
		if err := os.WriteFile(path, []byte("[Constants]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	paths, err := discoverModelViewerActiveINIs(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != maxModelViewerINIFiles+1 {
		t.Fatalf("paths = %#v", paths)
	}
}

func TestLoadModViewerScopesMultipleINIsAndRebasesResources(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "part")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	ini := func(variable string) string {
		return `[Constants]
global persist $` + variable + ` = 0
[KeyToggle]
type = cycle
$` + variable + ` = 0, 1
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
Resource\GIMI\Diffuse = ref ResourceDiffuse
if $` + variable + ` == 1
drawindexed = 3, 0, 0
endif
` + viewerBodyResources + `
[ResourceDiffuse]
filename = diffuse.png
`
	}
	if err := os.WriteFile(filepath.Join(root, "A.ini"), []byte(ini("Mode")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "B.ini"), []byte(ini("variant")), 0o600); err != nil {
		t.Fatal(err)
	}
	writeViewerGeometry(t, root)
	writeViewerGeometry(t, sub)
	writeModelViewerTestPNG(t, filepath.Join(root, "diffuse.png"), color.NRGBA{R: 255, A: 255})
	writeModelViewerTestPNG(t, filepath.Join(sub, "diffuse.png"), color.NRGBA{B: 255, A: 255})
	fixture := loadViewerDir(t, root)
	if len(fixture.result.Meshes) != 2 {
		t.Fatalf("meshes = %#v", fixture.result.Meshes)
	}
	if findViewerVariable(fixture.result, "A::Mode") == nil || findViewerVariable(fixture.result, "B::variant") == nil {
		t.Fatalf("variables = %#v", fixture.result.Variables)
	}
	if fixture.result.DefaultState["A::Mode"] != "0" || fixture.result.DefaultState["B::variant"] != "0" {
		t.Fatalf("defaultState = %#v", fixture.result.DefaultState)
	}
	if len(fixture.result.Textures) != 2 || texKey(fixture.result.Meshes[0]) == texKey(fixture.result.Meshes[1]) {
		t.Fatalf("textures = %#v meshes = %#v", fixture.result.Textures, fixture.result.Meshes)
	}
}

// A namespace spreads one mod over INIs that reach each other's command lists,
// resources and variables by plain name, while a UI in another namespace
// cycles those variables through $\Namespace\name. Assignments that INIs found
// before the declaring one make at runtime leave the declared default alone.
func TestLoadModViewerMergesINIsSharingANamespace(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"aui.ini": `namespace = LibUI
[KeyOutfit]
key = 1
type = cycle
$\Lib\outfit = 0, 1, 2
[CommandListReset]
$\Lib\outfit = 0
`,
		"mod.ini": `namespace = Lib
[TextureOverrideBody]
hash = 12345678
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
run = CommandList\Lib\Body
[CommandListWear]
$outfit = 2
`,
		"Main/draw.ini": `namespace = Lib
[CommandListBody]
Resource\KatFX\Diffuse = ref ResourceSkin
if $outfit >= 2
drawindexed = 3, 0, 0
endif
[TextureOverrideHead]
hash = 87654321
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
`,
		"Main/res.ini": `namespace = Lib
[ResourcePos]
filename = ../pos.buf
stride = 40
[ResourceTc]
filename = ../tc.buf
stride = 20
[ResourceBodyIB]
filename = ../body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceSkin]
filename = skin.png
`,
		"Main/const.ini": `namespace = Lib
[Constants]
global persist $outfit = 1
`,
	}
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeViewerGeometry(t, root)
	writeModelViewerTestPNG(t, filepath.Join(root, "Main", "skin.png"), color.NRGBA{R: 255, A: 255})

	fixture := loadViewerDir(t, root)
	result := fixture.result
	if len(result.Meshes) != 2 || result.Meshes[0].Component != "Body" ||
		!strings.Contains(texKey(result.Meshes[0]), "skin.png") {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	variable := findViewerVariable(result, "const::outfit")
	if variable == nil || len(variable.Values) != 3 || result.DefaultState["const::outfit"] != "1" {
		t.Fatalf("variables = %#v defaultState = %#v", result.Variables, result.DefaultState)
	}
	if evaluateViewerTransport(result, nil).Meshes[0].Visible {
		t.Fatalf("mesh drawn only when outfit >= 2 is visible at outfit 1: %#v", result.Meshes[0].Conditions)
	}

	// A tool hooking a draw edits the INI declaring its TextureOverride, or the
	// INI of its namespace declaring the command list it runs.
	for _, mesh := range result.Meshes {
		want := map[string]string{"Body": "mod.ini", "Head": "draw.ini"}[mesh.Component]
		source, ok := fixture.service.DrawSource(result.MemorySessionID, mesh.ID)
		if !ok || filepath.Base(source.INIPath) != want {
			t.Fatalf("draw source of %s = %#v", mesh.Component, source)
		}
		var unit []string
		for _, iniPath := range source.UnitINIPaths {
			unit = append(unit, filepath.Base(iniPath))
		}
		if !slices.Equal(unit, []string{"mod.ini", "const.ini", "draw.ini", "res.ini"}) {
			t.Fatalf("namespace INIs of %s = %v", mesh.Component, unit)
		}
	}
}

// A mod can draw from a command list of a draw INI in another namespace, bind
// a vertex buffer a shape key INI fills, and set textures through a material
// INI's fileless resource. Unresolved, the buffers fell to the bare IB fallback
// and rendered as untextured triangle soup.
func TestLoadModViewerFollowsSectionsOfOtherNamespaces(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"mod.ini": `namespace = Lib
[TextureOverrideBody]
hash = 12345678
ib = ResourceBodyIB
vb0 = Resource\LibShape\Shaped
vb1 = ResourceTc
run = CommandList\LibDraw\Body
[ResourceBodyIB]
filename = body.ib
format = DXGI_FORMAT_R32_UINT
[ResourceTc]
filename = tc.buf
stride = 20
[ResourceUnusedIB]
filename = bodyb.ib
format = DXGI_FORMAT_R32_UINT
`,
		"Shape/shape.ini": `namespace = LibShape
[ResourceBase]
filename = ../pos.buf
stride = 40
[ResourceShaped]
[Present]
cs-u5 = copy ResourceBase
ResourceShaped = ref cs-u5
`,
		"Draw/draw.ini": `namespace = LibDraw
[CommandListBody]
run = CommandList\LibMat\Skin
ps-t0 = ref Resource\LibMat\MissingDiffuse
ps-t1 = ref Resource\libmat\LightMap.0
if $\LibConst\outfit >= 2
drawindexed = 3, 0, 0
endif
`,
		"Draw/mat.ini": `namespace = LibMat
[ResourceD]
[ResourceSkin]
filename = skin.png
[ResourceTan]
filename = tan.png
[ResourceLightMap.0]
filename = light.png
[CommandListSkin]
if $\LibConst\tan == 1
ResourceD = ResourceTan
else
ResourceD = ResourceSkin
endif
run = CommandListSetTex
[CommandListSetTex]
ps-t0 = ResourceD
`,
		"const.ini": `namespace = LibConst
[Constants]
global persist $outfit = 2
global persist $tan = 0
[KeyOutfit]
key = 1
type = cycle
$outfit = 1, 2
[KeyTan]
key = 2
type = cycle
$tan = 0, 1
`,
	}
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeViewerGeometry(t, root)
	writeModelViewerTestPNG(t, filepath.Join(root, "Draw", "skin.png"), color.NRGBA{R: 255, A: 255})
	writeModelViewerTestPNG(t, filepath.Join(root, "Draw", "tan.png"), color.NRGBA{G: 255, A: 255})
	writeModelViewerTestPNG(t, filepath.Join(root, "Draw", "light.png"), color.NRGBA{B: 255, A: 255})

	fixture := loadViewerDir(t, root)
	result := fixture.result
	if len(result.Meshes) != 1 || result.Meshes[0].Component != "Body" {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	if !evaluateViewerTransport(result, nil).Meshes[0].Visible ||
		evaluateViewerTransport(result, map[string]any{"const::outfit": "1"}).Meshes[0].Visible {
		t.Fatalf("mesh does not follow $\\LibConst\\outfit: %#v", result.Meshes[0].Conditions)
	}
	for tan, want := range map[string]string{"0": "skin.png", "1": "tan.png"} {
		mesh := evaluateViewerTransport(result, map[string]any{"const::tan": tan}).Meshes[0]
		if !strings.Contains(mesh.TexKey, want) {
			t.Fatalf("texture at tan %s = %q, variants = %#v", tan, mesh.TexKey, result.Meshes[0].TextureVariants)
		}
		if !strings.HasSuffix(mesh.LightMapKey, "light.png") {
			t.Fatalf("light map at tan %s = %q", tan, mesh.LightMapKey)
		}
	}

	// A tool hooking the draw finds it in the draw INI of the other namespace.
	source, ok := fixture.service.DrawSource(result.MemorySessionID, result.Meshes[0].ID)
	var unit []string
	for _, iniPath := range source.UnitINIPaths {
		unit = append(unit, filepath.Base(iniPath))
	}
	if !ok || filepath.Base(source.INIPath) != "mod.ini" ||
		!slices.Equal(unit, []string{"mod.ini", "shape.ini", "draw.ini", "mat.ini"}) {
		t.Fatalf("draw source = %#v", source)
	}
}

// A character bundle keeps each form in a folder of its own, with INIs that
// often share a file name and variable names.
func TestLoadModViewerSeparatesFormsWithSameININame(t *testing.T) {
	root := t.TempDir()
	forms := []string{"Hsin Part 2", "Hsin-ULT Part 2"}
	for _, form := range forms {
		dir := filepath.Join(root, form)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		ini := `[Constants]
global persist $swapvar = 0
[KeyToggle]
type = cycle
$swapvar = 0, 1
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $swapvar == 0
drawindexed = 3, 0, 0
endif
` + viewerBodyResources
		if err := os.WriteFile(filepath.Join(dir, "SlapMod.ini"), []byte(ini), 0o600); err != nil {
			t.Fatal(err)
		}
		writeViewerGeometry(t, dir)
	}

	fixture := loadViewerDir(t, root)
	result := fixture.result
	if len(result.Forms) != 2 || result.Forms[0].ID != forms[0] || result.Forms[1].ID != forms[1] {
		t.Fatalf("forms = %#v", result.Forms)
	}
	if len(result.Meshes) != 2 || result.Meshes[0].ID == result.Meshes[1].ID {
		t.Fatalf("meshes = %#v", result.Meshes)
	}
	for _, mesh := range result.Meshes {
		source, ok := fixture.service.DrawSource(result.MemorySessionID, mesh.ID)
		if !ok || filepath.Base(filepath.Dir(source.INIPath)) != mesh.Form {
			t.Fatalf("mesh %s of form %q draws from %#v", mesh.ID, mesh.Form, source)
		}
	}
	for _, form := range forms {
		variable := findViewerVariable(result, form+"/SlapMod::swapvar")
		if variable == nil || variable.Form != form {
			t.Fatalf("variables = %#v", result.Variables)
		}
	}

	// Saving toggles splits the state by these prefixes and writes each
	// remainder to the INI as its own variable name.
	if len(result.INIs) != len(forms) {
		t.Fatalf("inis = %#v", result.INIs)
	}
	for _, ini := range result.INIs {
		variable := findViewerVariable(result, ini.Prefix+"swapvar")
		if variable == nil || filepath.Base(filepath.Dir(ini.Path)) != variable.Form {
			t.Fatalf("ini %#v does not declare a variable of its form: %#v", ini, result.Variables)
		}
	}
}

// A namespace merge keeps each merged mod in a folder of its own and draws it
// only at its value of the master INI's swap variable, so that variable picks
// the form. Forms a variable only partly gates still show together, and so do
// forms whose swap variable opens on a value that draws none of them.
func TestLoadModViewerPicksFormsByNamespaceMergeSwap(t *testing.T) {
	sub := func(slot string, ungated bool) string {
		ini := `[TextureOverrideBody]
hash = 12345678
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $\M\Master\swapvar == ` + slot + `
drawindexed = 3, 0, 0
endif
`
		if ungated {
			ini += `[TextureOverrideHead]
hash = 87654321
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
`
		}
		return ini + viewerBodyResources
	}
	for _, test := range []struct {
		name      string
		initial   string
		ungated   bool
		addonHash string
		labels    []string
	}{
		{name: "every draw gated", initial: "0", labels: []string{"B", "A"}},
		{name: "shared addon", initial: "0", addonHash: "87654321", labels: []string{"B", "A"}},
		{name: "overlapping replacement", initial: "0", addonHash: "12345678"},
		{name: "one draw ungated", initial: "0", ungated: true},
		{name: "default draws no form", initial: "2"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			files := map[string]string{
				"Master.ini": `namespace = M\Master
[Constants]
global persist $swapvar = ` + test.initial + `
[KeySwap]
key = h
type = cycle
$swapvar = 0, 1
`,
				"Pre_A/A.ini": sub("1", test.ungated),
				"Pre_B/B.ini": sub("0", false),
			}
			if test.addonHash != "" {
				files["Extra/Face.ini"] = `[Constants]
global persist $face = 1
[KeyFace]
key = f
type = cycle
$face = 0, 1
[TextureOverrideFace]
hash = ` + test.addonHash + `
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
if $face == 1
drawindexed = 3, 0, 0
endif
` + viewerBodyResources
			}
			for name, content := range files {
				path := filepath.Join(root, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if name != "Master.ini" {
					writeViewerGeometry(t, filepath.Dir(path))
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			result := loadViewerDir(t, root).result
			if test.labels == nil {
				var ids []string
				for _, form := range result.Forms {
					ids = append(ids, form.ID)
				}
				want := []string{"Pre_A", "Pre_B"}
				if test.addonHash != "" {
					want = []string{"Extra", "Pre_A", "Pre_B"}
				}
				if result.FormVariable != "" || !slices.Equal(ids, want) {
					t.Fatalf("form variable = %q, forms = %#v", result.FormVariable, result.Forms)
				}
				return
			}
			variable := findViewerVariable(result, result.FormVariable)
			if variable == nil || len(result.Forms) != 2 {
				t.Fatalf("form variable = %q, forms = %#v", result.FormVariable, result.Forms)
			}
			if test.addonHash != "" {
				face := findViewerVariable(result, "Face::face")
				if face == nil || face.Form != "" {
					t.Fatalf("shared face control = %#v", face)
				}
			}
			for at, want := range []struct{ id, value string }{{"Pre_B", "0"}, {"Pre_A", "1"}} {
				form := result.Forms[at]
				if form.ID != want.id || fmt.Sprint(form.Value) != want.value || form.Label != test.labels[at] ||
					variable.Values[at].Label != test.labels[at] {
					t.Fatalf("forms = %#v, values = %#v", result.Forms, variable.Values)
				}
				if test.addonHash != "" {
					state := ApplyViewerVariableSelection(result.DefaultState, *variable, form.Value)
					_, meshes := EvaluateViewerState(result, state, form.ID)
					var visible []string
					for i, mesh := range meshes {
						if mesh.Visible {
							visible = append(visible, result.Meshes[i].Component)
						}
					}
					slices.Sort(visible)
					if !slices.Equal(visible, []string{"Body", "Face"}) {
						t.Fatalf("form %s shows %v", form.ID, visible)
					}
				}
			}
		})
	}
}

func TestModelViewerUnusedResourceDoesNotConsumeLoadBudget(t *testing.T) {
	root := t.TempDir()
	budget, err := newModelViewerLoadBudget(root)
	if err != nil {
		t.Fatal(err)
	}
	resources := []modelViewerResource{
		{Name: "Used", Filename: "missing.buf", Stride: 40},
		{Name: "Unused", Filename: `..\..\escape.buf`, Stride: 40},
	}
	if err := budget.validateReferencedResources(root, resources, map[string]bool{"used": true}); err != nil {
		t.Fatalf("unused resource affected budget: %v", err)
	}
}

func TestLoadModViewerKeepsMenuVariablesWithoutMeshGating(t *testing.T) {
	root := t.TempDir()
	fixture := loadViewerFixture(t, root, `[Constants]
global persist $menu = 0
global persist $other = 0
global $clickedSlot
[KeyMenu]
type = cycle
$menu = 0,1
[KeyOther]
type = cycle
$other = 0,1
[CommandListClickedSlot]
if $clickedSlot == 1
    $menu = 1 - $menu
elif $clickedSlot == 2
    $other = 1 - $other
endif
[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
`+viewerBodyResources)
	if findViewerVariable(fixture.result, "menu") == nil || findViewerVariable(fixture.result, "other") == nil {
		t.Fatalf("variables = %#v", fixture.result.Variables)
	}
}

func TestLoadModViewerUsesElectronGeometryErrors(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(root, "empty.ini"),
		[]byte("[Constants]\nglobal $unused = 0\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	service := NewWithOptions(Options{Protocol: infra.NewProtocol()})
	_, err := service.LoadModViewer(context.Background(), root)
	if err == nil || err.Error() != "No mesh geometry found across 1 ini file(s)." {
		t.Fatalf("err = %v", err)
	}

	root = t.TempDir()
	ini := `[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
drawindexed = 3, 0, 0
` + viewerBodyResources
	if err := os.WriteFile(filepath.Join(root, "missing.ini"), []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	service = NewWithOptions(Options{Protocol: infra.NewProtocol()})
	_, err = service.LoadModViewer(context.Background(), root)
	if err == nil || !strings.Contains(err.Error(), "No mesh data could be extracted") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadModViewerReportsGeometryFailure(t *testing.T) {
	root := t.TempDir()
	var buf bytes.Buffer
	log := infra.NewLogWithOptions(infra.LogOptions{Writer: &buf, DisableFile: true})
	service := NewWithOptions(Options{Protocol: infra.NewProtocol(), Log: log})
	if err := os.WriteFile(
		filepath.Join(root, "empty.ini"),
		[]byte("[Constants]\nglobal $unused = 0\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	_, err := service.LoadModViewer(context.Background(), root)
	if err == nil {
		t.Fatal("expected geometry error")
	}
	for line := range strings.SplitSeq(buf.String(), "\n") {
		_, payload, ok := strings.Cut(line, "] ")
		if !ok {
			continue
		}
		var record struct {
			Operation string `json:"operation"`
			Stage     string `json:"stage"`
			Error     string `json:"error"`
		}
		if json.Unmarshal([]byte(payload), &record) == nil &&
			record.Operation == "load-model-viewer" && record.Stage == "prepare-payload" {
			if record.Error != err.Error() {
				t.Fatalf("logged geometry error = %q, want %q", record.Error, err.Error())
			}
			return
		}
	}
	t.Fatalf("missing model viewer geometry failure diagnostic: %q", buf.String())
}
