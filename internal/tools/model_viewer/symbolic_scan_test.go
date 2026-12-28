package modelviewer

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestWWMIConditionalDrawArguments(t *testing.T) {
	t.Parallel()
	var ini strings.Builder
	ini.WriteString(`[Constants]
global $offset = 9
global $count = 3
global $base = 0
[TextureOverrideCloth]
ib = ResourceIndex
vb0 = ResourcePosition
run = CommandListSelect
run = CustomShaderReflection
run = CommandListSubmit
[CustomShaderReflection]
ps = reflect.hlsl
depth_write_mask = zero
blend[0] = ADD ONE ONE
mask = 0
drawindexed = 9, 24, 0
$base = 2
[CommandListSubmit]
drawindexed = $count, $offset, $base
[CommandListSelect]
`)
	for fit := 1; fit <= 16; fit++ {
		fmt.Fprintf(&ini, "if $fit == %d\n$count = %d\n$offset = %d\nendif\n", fit, 3+3*fit, 9+3*fit)
	}
	sections := parseModINI(ini.String())
	records, _, err := collectModelViewerSymbolicDrawRecords(
		t.Context(),
		sections,
		modelViewerConditionVariables{defaults: collectModelViewerDefaultVariables(sections)},
		modelViewerWWMIProfile,
	)
	if err != nil {
		t.Fatal(err)
	}
	for fit := range 17 {
		var draws []modelViewerDrawInstruction
		for _, record := range records {
			if modelViewerDNFSatisfied(record.conditions, map[string]string{"fit": modelViewerString(fit)}) {
				draws = append(draws, record.draw)
			}
		}
		if len(draws) != 1 || draws[0].IndexCount != 3+3*fit || draws[0].StartIndex != 9+3*fit ||
			draws[0].BaseVertex != 2 {
			t.Fatalf("fit %d draws %+v", fit, draws)
		}
	}
}

func TestWWMIDrawExcludesOverwrittenArguments(t *testing.T) {
	t.Parallel()
	var ini strings.Builder
	ini.WriteString(`[TextureOverrideBody]
ib = ResourceIndex
vb0 = ResourcePosition
$count = 3
`)
	state := make(map[string]string)
	for i := range 8 {
		fmt.Fprintf(&ini, "if $a%d == 1 && $b%d == 1\n$count = %d\nendif\n", i, i, 6+3*i)
		state[fmt.Sprintf("a%d", i)] = "1"
		state[fmt.Sprintf("b%d", i)] = "1"
	}
	ini.WriteString("drawindexed = $count,0,0")
	records, _, err := collectModelViewerSymbolicDrawRecords(
		t.Context(),
		parseModINI(ini.String()),
		modelViewerConditionVariables{},
		modelViewerWWMIProfile,
	)
	if err != nil {
		t.Fatal(err)
	}
	var counts []int
	for _, record := range records {
		if modelViewerDNFSatisfied(record.conditions, state) {
			counts = append(counts, record.draw.IndexCount)
		}
	}
	if !reflect.DeepEqual(counts, []int{27}) {
		t.Fatalf("visible index counts %v, want [27]", counts)
	}
}

func TestWWMIRestoreFormatBoundTextures(t *testing.T) {
	t.Parallel()
	sections := parseModINI(`[TextureOverrideCloth]
ib = ResourceIndex
vb0 = ResourcePosition
if ps-t2->format == 77 && ps-t7->format == 61 && ps-t0->format == 98 && ps-t5->format == 99
ps-t0 = ref ResourceFirstNormal
ps-t5 = ref ResourceFirstColor
ResourceSaved0 = ref ps-t0
ResourceSaved5 = ref ps-t5
ps-t0 = ref ResourceSecondNormal
ps-t5 = ref ResourceSecondColor
drawindexed = 3, 0, 0
ps-t0 = ref ResourceSaved0
ps-t5 = ref ResourceSaved5
drawindexed = 3, 3, 0
endif
[ResourceFirstNormal]
filename = one-n.dds
[ResourceFirstColor]
filename = one-c.dds
[ResourceSecondNormal]
filename = two-n.dds
[ResourceSecondColor]
filename = two-c.dds
[ResourceSaved0]
[ResourceSaved5]`)
	records, _, err := collectModelViewerSymbolicDrawRecords(
		t.Context(),
		sections,
		modelViewerConditionVariables{},
		modelViewerWWMIProfile,
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("draws=%d", len(records))
	}
	for i, want := range []string{"Second", "First"} {
		textures := make(map[string]string)
		for _, tex := range records[i].textureHistory {
			textures[tex.role] = tex.resource
		}
		if textures["normal_map"] != want+"Normal" || textures["diffuse"] != want+"Color" {
			t.Fatalf("draw %d textures %v, want %s pair", i, textures, want)
		}
	}
}

func TestIndependentOverrideRunBudget(t *testing.T) {
	t.Parallel()
	sections := parseModINI("[TextureOverrideLayers]\n" +
		strings.Repeat("run = CommandListLayer\n", maxModelViewerDirectRunExpansions) +
		`[CommandListLayer]
$layer = 1
[TextureOverrideEye]
run = CommandListShared
drawindexed = 3,0,0
[CommandListShared]
ib = ResourceIndex
vb0 = ResourcePosition`)
	records, err := collectModelViewerDirectDrawRecords(sections, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].state.vb0 != "Position" || records[0].state.ib != "Index" {
		t.Fatalf("eye draw lost its shared buffers: %+v", records)
	}
}

func TestNestedEffectKeepsParentSelection(t *testing.T) {
	t.Parallel()
	var terms []string
	for i := range 16 {
		terms = append(terms, fmt.Sprintf("$a%d == 1", i))
	}
	guard := strings.Join(terms, " || ")
	sections := parseModINI(`[TextureOverrideOutfit]
ib = ResourceIndex
vb0 = ResourcePosition
if $outfit == 1
if ` + guard + "\nif " + strings.ReplaceAll(guard, "$a", "$b") + `
drawindexed = 3,0,0
endif
endif
endif`)
	records, err := collectModelViewerDirectDrawRecords(sections, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 ||
		modelViewerDNFSatisfied(records[0].conditions, map[string]string{"outfit": "0", "a0": "1", "b0": "1"}) {
		t.Fatalf("effect escaped the selected outfit: %+v", records)
	}
}

func TestModelViewerSymbolicLongFrameChain(t *testing.T) {
	t.Parallel()

	var ini strings.Builder
	ini.WriteString("[TextureOverrideBody]\nib = ResourceIB\nif $frame == 0\nvb0 = ResourcePos0\n")
	const last = maxModelViewerDNFGroups + 2
	for frame := 1; frame <= last; frame++ {
		fmt.Fprintf(&ini, "else if $frame == %d\nvb0 = ResourcePos%d\n", frame, frame)
	}
	fmt.Fprintf(&ini, "else\nvb0 = ResourcePos%d\nendif\ndrawindexed = 3, 0, 0\n", last+1)
	records, err := collectModelViewerDirectDrawRecords(parseModINI(ini.String()), nil)
	if err != nil {
		t.Fatal(err)
	}
	for frame := range last + 2 {
		state := map[string]string{"frame": fmt.Sprint(frame)}
		var draws []string
		for _, record := range records {
			if modelViewerDNFSatisfied(record.conditions, state) {
				draws = append(draws, record.state.vb0)
			}
		}
		if want := fmt.Sprintf("Pos%d", frame); !reflect.DeepEqual(draws, []string{want}) {
			t.Fatalf("frame %d: draws = %v, want [%s]", frame, draws, want)
		}
	}
}

func TestModelViewerTextureAlternatives(t *testing.T) {
	t.Parallel()

	var terms []string
	for i := range 18 {
		terms = append(terms, fmt.Sprintf("($a%d == 1 && $b%d == 1)", i, i))
	}
	sections := parseModINI(`[TextureOverrideBody]
vb0 = ResourcePos
ib = ResourceIB
if ` + strings.Join(terms, " || ") + `
ps-t0 = ResourceDiffuse
endif
drawindexed = 3,0,0
if $show
drawindexed = 3,3,0
endif
[ResourceDiffuse]
filename = Body.dds`)
	records, err := collectModelViewerDirectDrawRecords(sections, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("draws = %d, want 2", len(records))
	}
	for _, record := range records {
		if len(record.textureHistory) != 1 {
			t.Fatalf("texture history = %v", record.textureHistory)
		}
		when := record.textureHistory[0].conditions
		state := map[string]string{"a17": "1", "b17": "1", "show": "1"}
		if !modelViewerDNFSatisfied(when, state) {
			t.Fatal("last matching pair should select texture")
		}
		state["a17"] = "0"
		if modelViewerDNFSatisfied(when, state) {
			t.Fatal("partial match selected texture")
		}
	}
}

func TestModelViewerSlotTextureBindings(t *testing.T) {
	t.Parallel()

	var restores strings.Builder
	restores.WriteString("ps-t1 = ResourceBase\n")
	var terms []string
	for i := range 18 {
		terms = append(terms, fmt.Sprintf("($a%[1]d == 1 && $b%[1]d == 1) || ($a%[1]d != 1 && $c%[1]d == 1)", i))
		fmt.Fprintf(&restores, "if $a%d && $b%d\nps-t1 = ResourceBase\nendif\n", i, i)
	}
	var frames strings.Builder
	for frame := range 1100 {
		fmt.Fprintf(&frames, "if $frame == %d\nps-t1 = ResourceBase\nendif\n", frame)
	}
	compact := `if $mode == 0 && (` + strings.Join(terms, " || ") + `)
ps-t1 = ResourceBase
endif
`

	overlap := compact + `if $mode == 1 && $x
ps-t1 = ResourceBase
endif
if $mode == 1 && $y
ps-t1 = ResourceBase
endif`

	type selection struct {
		state map[string]string
		want  string
	}
	for _, test := range []struct {
		name   string
		body   string
		checks []selection
	}{
		{
			name: "repeated restores",
			body: restores.String() + `if $swap
ps-t1 = ResourceOther
endif
if $restore
ps-t1 = ResourceBase
endif`,
			checks: []selection{
				{map[string]string{"swap": "0", "restore": "0"}, "Base"},
				{map[string]string{"swap": "1", "restore": "0"}, "Other"},
				{map[string]string{"swap": "1", "restore": "1"}, "Base"},
			},
		},
		{
			name: "compact alternatives",
			body: compact + `if $mode == 1
ps-t1 = ResourceBase
endif`,
			checks: []selection{
				{map[string]string{"mode": "0", "a17": "1", "b17": "1"}, "Base"},
				{map[string]string{"mode": "0", "a17": "0", "c17": "1"}, "Base"},
				{map[string]string{"mode": "0", "a17": "1", "c17": "1"}, ""},
				{map[string]string{"mode": "1"}, "Base"},
				{map[string]string{"mode": "2"}, ""},
			},
		},
		{
			name: "compact alternatives with overlapping writes",
			body: overlap,
			checks: []selection{
				{map[string]string{"mode": "0", "a17": "1", "b17": "1"}, "Base"},
				{map[string]string{"mode": "1", "x": "1", "y": "0"}, "Base"},
				{map[string]string{"mode": "1", "x": "1", "y": "1"}, "Base"},
				{map[string]string{"mode": "1", "x": "0", "y": "0"}, ""},
			},
		},
		{
			name:   "overlapping writes preserve unconditional binding",
			body:   "ps-t1 = ResourceBase\n" + overlap,
			checks: []selection{{map[string]string{"mode": "2"}, "Base"}},
		},
		{
			name: "disjoint frames",
			body: frames.String(),
			checks: []selection{
				{map[string]string{"frame": "0"}, "Base"},
				{map[string]string{"frame": "1099"}, "Base"},
				{map[string]string{"frame": "1100"}, ""},
			},
		},
		{
			name: "undeclared save target",
			body: `ps-t1 = ResourceBase
ResourceMissing = ref ps-t1
ps-t1 = ResourceOther
ps-t1 = ref ResourceMissing`,
			checks: []selection{{nil, "Other"}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			sections := parseModINI(`[TextureOverrideBody]
vb0 = ResourcePos
ib = ResourceIB
` + test.body + `
drawindexed = 3,0,0
[ResourceBase]
filename = Base.dds
[ResourceOther]
filename = Other.dds`)
			records, err := collectModelViewerDirectDrawRecords(sections, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(records) != 1 {
				t.Fatalf("draws = %d, want 1", len(records))
			}
			var mesh modelViewerDirectMesh
			appendModelViewerSlotTextureCandidates(&mesh, records[0].slotTextures, nil)
			for _, check := range test.checks {
				var selected string
				for _, binding := range mesh.slotTextureCandidates {
					if modelViewerDNFSatisfied(binding.conditions, check.state) {
						if selected != "" {
							t.Fatalf("state %v selects both %s and %s", check.state, selected, binding.resource)
						}
						selected = binding.resource
					}
				}
				if selected != check.want {
					t.Errorf("state %v selects %q, want %q", check.state, selected, check.want)
				}
			}
		})
	}
}

func TestModelViewerPoolDrawGuards(t *testing.T) {
	t.Parallel()

	for _, test := range []struct{ name, setup, index string }{
		{"assigned index", "[TextureOverrideBody]\n$i = 1\n$PoolReady[$i] = 1", "1"},
		{"external write", "[TextureOverrideDetect]\n$PoolReady[$instance] = 1\n[TextureOverrideBody]", "$instance"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			sections := parseModINI(`[PoolReady]
pool_variable_default_value = 0
` + test.setup + `
handling = skip
vb0 = ResourcePos
ib = ResourceIB
if $PoolReady[` + test.index + `] == 1
drawindexed = 3,0,0
endif`)
			records, err := collectModelViewerDirectDrawRecords(sections, nil)
			if err != nil || len(records) != 1 {
				t.Fatalf("draws = %d, error = %v, want one possible draw", len(records), err)
			}
		})
	}
}

func TestModelViewerPoolSelectedAccessory(t *testing.T) {
	t.Parallel()

	sections := parseModINI(`[Constants]
global persist $edit = 1
global persist $hide = 0
global persist $alternate = 0
[KeyAccessory]
type = cycle
$hide = 0, 1
[PoolObserved]
pool_variable_default_value = -1
[PoolChosen]
pool_variable_default_value = 0
[CommandListSelect]
$PoolChosen[$id] = $PoolObserved[$id]
if $PoolChosen[$id] < 0
$PoolChosen[$id] = $edit
endif
local $other = $PoolChosen[$id] != $edit
if $other
$hidden = $alternate
else
$hidden = $hide
endif
[TextureOverrideBody]
ib = ResourceIB
vb0 = ResourcePos
if $enabled
run = CommandListSelect
if $hidden
drawindexed = 3, 0, 0
else
drawindexed = 3, 3, 0
endif
endif`)
	sections, _ = scopeModelViewerSections(sections, 1, "", "")
	records, err := collectModelViewerDirectDrawRecords(sections, collectModelViewerDefaultVariables(sections))
	if err != nil {
		t.Fatal(err)
	}
	hide := modelViewerScopeToken(1, "hide")
	for value, want := range []int{3, 0} {
		var got []int
		for _, record := range records {
			when := normalizeModelViewerDNFWithTracked(record.conditions, map[string]bool{hide: true})
			if modelViewerDNFSatisfied(when, map[string]string{hide: fmt.Sprint(value)}) {
				got = append(got, record.draw.StartIndex)
			}
		}
		if !reflect.DeepEqual(got, []int{want}) {
			t.Fatalf("hide = %d: draws = %v, want [%d]", value, got, want)
		}
	}
}

func TestModelViewerSymbolicDerivedBodySelector(t *testing.T) {
	t.Parallel()

	var ini strings.Builder
	ini.WriteString(`[Constants]
global persist $top = 2
global persist $bottom = 1
global persist $sleeve = 1
global persist $stocking = 1
global $body_variant = 15
global $mod_enabled = 0
[KeyTop]
type = cycle
$top = 2, 1, 0
[KeyBottom]
type = cycle
$bottom = 1, 0
[KeySleeve]
type = cycle
$sleeve = 1, 0
[KeyStocking]
type = cycle
$stocking = 1, 0
[TextureOverrideBody]
ib = ResourceIB
vb0 = ResourcePos
if $mod_enabled
$body_variant = $bottom * 4 + $sleeve * 2 + $stocking
if $top == 2
$body_variant = $body_variant + 8
endif
`)
	for variant := range 16 {
		branch := "else if"
		if variant == 0 {
			branch = "if"
		}
		fmt.Fprintf(&ini, "%s $body_variant == %d\ndrawindexed = 3, %d, 0\n", branch, variant, variant*3)
	}
	ini.WriteString("endif\nif $sleeve == 1\ndrawindexed = 3, 48, 0\nendif\nendif\n")
	sections := parseModINI(ini.String())
	records, err := collectModelViewerDirectDrawRecords(sections, collectModelViewerDefaultVariables(sections))
	if err != nil {
		t.Fatal(err)
	}
	tracked := map[string]bool{"top": true, "bottom": true, "sleeve": true, "stocking": true}
	for top := range 3 {
		for bottom := range 2 {
			for sleeve := range 2 {
				for stocking := range 2 {
					state := map[string]string{
						"top": fmt.Sprint(top), "bottom": fmt.Sprint(bottom),
						"sleeve": fmt.Sprint(sleeve), "stocking": fmt.Sprint(stocking),
					}
					variant := bottom*4 + sleeve*2 + stocking
					if top == 2 {
						variant += 8
					}
					want := []int{variant * 3}
					if sleeve == 1 {
						want = append(want, 48)
					}
					var got []int
					for _, record := range records {
						if modelViewerDNFSatisfied(
							normalizeModelViewerDNFWithTracked(record.conditions, tracked),
							state,
						) {
							got = append(got, record.draw.StartIndex)
						}
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("state %v: draws = %v, want %v", state, got, want)
					}
				}
			}
		}
	}
}

func TestModelViewerSymbolicElifPreservesParentAlternatives(t *testing.T) {
	t.Parallel()

	var alternatives []string
	for value := range 12 {
		alternatives = append(alternatives, fmt.Sprintf("$color == %d", value))
	}
	sections := parseModINI(`[TextureOverrideBody]
ib = ResourceIB
vb0 = ResourcePos
if ` + strings.Join(alternatives, " || ") + `
if $mode == 0
drawindexed = 3, 0, 0
elif $mode == 1
drawindexed = 3, 3, 0
endif
endif
`)
	records, err := collectModelViewerDirectDrawRecords(sections, nil)
	if err != nil {
		t.Fatal(err)
	}
	for color := range 13 {
		for mode := range 3 {
			state := map[string]string{"color": fmt.Sprint(color), "mode": fmt.Sprint(mode)}
			var got []int
			for _, record := range records {
				if modelViewerDNFSatisfied(record.conditions, state) {
					got = append(got, record.draw.StartIndex)
				}
			}
			var want []int
			if color < 12 && mode < 2 {
				want = []int{mode * 3}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("state %v: draws = %v, want %v", state, got, want)
			}
		}
	}
}

func TestModelViewerSymbolicNumericRuntimeGuardStaysUnknown(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name       string
		expression string
		condition  string
	}{
		{name: "guard alias", expression: "$mod_enabled", condition: "$copy"},
		{name: "guard arithmetic", expression: "$mod_enabled + 1", condition: "$copy == 2"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			sections := parseModINI(`[Constants]
global $mod_enabled = 0
global persist $outfit = 1
[KeyOutfit]
type = cycle
$outfit = 0, 1
[TextureOverrideBody]
handling = skip
ib = ResourceIB
vb0 = ResourcePos
if $mod_enabled
$copy = ` + test.expression + `
if ` + test.condition + `
if $outfit == 1
drawindexed = 3, 0, 0
endif
endif
endif
`)
			records, err := collectModelViewerDirectDrawRecords(sections, collectModelViewerDefaultVariables(sections))
			if err != nil {
				t.Fatal(err)
			}
			if len(records) != 1 {
				t.Fatalf("draw count = %d, want 1", len(records))
			}
			conditions := normalizeModelViewerDNFWithTracked(records[0].conditions, map[string]bool{"outfit": true})
			for outfit := range 2 {
				state := map[string]string{"outfit": fmt.Sprint(outfit)}
				if got := modelViewerDNFSatisfied(conditions, state); got != (outfit == 1) {
					t.Fatalf("outfit %d: visible = %t, want %t", outfit, got, outfit == 1)
				}
			}
		})
	}
}

func TestModelViewerSymbolicUnknownAssignmentKeepsOtherStates(t *testing.T) {
	t.Parallel()

	sections := parseModINI(`[Constants]
global $mod_enabled = 0
global persist $outfit = 0
[KeyOutfit]
type = cycle
$outfit = 0, 1
[TextureOverrideBody]
ib = ResourceIB
vb0 = ResourcePos
$selector = $outfit + 1
if $outfit == 1
$selector = $mod_enabled + 1
endif
$copy = $selector + 0
if $copy == 1
drawindexed = 3, 0, 0
elif $copy == 2
drawindexed = 3, 3, 0
endif
`)
	records, err := collectModelViewerDirectDrawRecords(sections, collectModelViewerDefaultVariables(sections))
	if err != nil {
		t.Fatal(err)
	}
	for outfit := range 2 {
		state := map[string]string{"outfit": fmt.Sprint(outfit)}
		var got []int
		for _, record := range records {
			conditions := normalizeModelViewerDNFWithTracked(record.conditions, map[string]bool{"outfit": true})
			if modelViewerDNFSatisfied(conditions, state) {
				got = append(got, record.draw.StartIndex)
			}
		}
		want := []int{0}
		if outfit == 1 {
			want = append(want, 3)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("outfit %d: draws = %v, want %v", outfit, got, want)
		}
	}
}

func TestModelViewerDisjointSelectorWrites(t *testing.T) {
	t.Parallel()

	var body strings.Builder
	body.WriteString(`[TextureOverrideBody]
ib = ResourceIB
vb0 = ResourcePos
$selector = 0 + 0
if $outfit == 0
$selector = 1
endif
`)
	for i := 1; i <= 8; i++ {
		fmt.Fprintf(&body, "if $outfit == %d && $part%d\n$selector = 2\nendif\n", i, i)
	}
	body.WriteString("if $selector == 1\ndrawindexed = 3, 0, 0\nendif")
	records, err := collectModelViewerDirectDrawRecords(parseModINI(body.String()), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("draws = %d, want 1", len(records))
	}
	for outfit := range 9 {
		state := map[string]string{"outfit": fmt.Sprint(outfit)}
		if modelViewerDNFSatisfied(records[0].conditions, state) != (outfit == 0) {
			t.Fatalf("outfit %d: unexpected visibility for base outfit", outfit)
		}
	}
}

func TestModelViewerSymbolicPairedBufferOverrides(t *testing.T) {
	t.Parallel()

	var ini strings.Builder
	ini.WriteString("[TextureOverrideBody]\nib = ResourceIB\nvb0 = ResourcePosBase\nvb1 = ResourceUVBase\n")

	// Eight independent pairs give 256 alternatives for the condition that keeps the base buffers.
	for i := range 8 {
		fmt.Fprintf(&ini, "if $a%[1]d == 1 && $b%[1]d == 1\nvb0 = ResourcePos%[1]d\nvb1 = ResourceUV%[1]d\nendif\n", i)
	}
	ini.WriteString("drawindexed = 3, 0, 0\n")
	records, err := collectModelViewerDirectDrawRecords(parseModINI(ini.String()), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		state map[string]string
		want  string
	}{
		{map[string]string{"a0": "1", "b1": "1"}, "Base"},
		{map[string]string{"a0": "1", "b0": "1", "a7": "1"}, "0"},
		{map[string]string{"a0": "1", "b0": "1", "a7": "1", "b7": "1"}, "7"},
	} {
		var got []modelViewerDirectBufferState
		for _, record := range records {
			if modelViewerDNFSatisfied(record.conditions, tc.state) {
				got = append(got, record.state)
			}
		}
		want := modelViewerDirectBufferState{ib: "IB", vb0: "Pos" + tc.want, vb1: "UV" + tc.want}
		if len(got) != 1 || got[0] != want {
			t.Errorf("state %v: got %v, want only %v", tc.state, got, want)
		}
	}
}

func TestModelViewerAccessoryRestoresBuffers(t *testing.T) {
	t.Parallel()

	sections := parseModINI(`[TextureOverrideBody]
ib = ResourceBody
vb0 = ResourcePos
vb2 = ResourceUV
ps-t1 = ref ResourceBodyMap
if $accessory
ResourceSavedIB = ref ib
ResourceSavedUV = ref vb2
ResourceSavedMap = ref ps-t1
ResourceSavedEmpty = ref ps-t2
ib = ResourceAccessory
vb2 = ResourceTrim
ps-t0 = ref ResourceTrimNormal
ps-t1 = ref ResourceTrimMap
ps-t2 = ref ResourceTrimMap
ps-t3 = ref ResourceTrimAlbedo
drawindexed = 3, 0, 0
ib = ref ResourceSavedIB
vb2 = ref ResourceSavedUV
ps-t1 = ref ResourceSavedMap
ps-t2 = ref ResourceSavedEmpty
endif
drawindexed = 3, 3, 0
[ResourceSavedMap]
[ResourceSavedEmpty]
[ResourceBodyMap]
filename = Body.dds
[ResourceTrimMap]
filename = Trim.dds
[ResourceTrimNormal]
filename = Normal.dds
[ResourceTrimAlbedo]
filename = Albedo.dds`)
	records, err := collectModelViewerDirectDrawRecords(sections, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range records {
		if record.draw.StartIndex == 0 {
			if len(record.textureHistory) != 1 || record.textureHistory[0].resource != "TrimAlbedo" {
				t.Errorf("accessory textures = %v, want TrimAlbedo", record.textureHistory)
			}
			if len(record.slotTextures) != 2 || record.slotTextures[0].resource != "TrimMap" ||
				record.slotTextures[1].resource != "TrimMap" {
				t.Errorf("accessory slots = %v, want both TrimMap", record.slotTextures)
			}
		} else if record.state.ib != "Body" || record.state.vb2 != "UV" {
			t.Errorf("restored buffers = %v, want Body and UV", record.state)
		} else if len(record.slotTextures) != 1 || record.slotTextures[0].resource != "BodyMap" {
			t.Errorf("restored slots = %v, want only BodyMap", record.slotTextures)
		}
	}
	if len(records) != 2 {
		t.Fatalf("got %d draws, want one accessory and one body", len(records))
	}
}

func TestModelViewerSymbolicBufferWritesPreserveDrawSnapshots(t *testing.T) {
	sections := parseModINI(`[TextureOverrideBody]
vb0 = ResourcePos
ib = ResourceA
drawindexed = 3, 0, 0
if $swap == 1
ib = ResourceB
post run = CommandListAfterDraw
endif
drawindexed = 3, 3, 0
run = CommandListNested
drawindexed = 3, 9, 0
[CommandListNested]
if $detail == 1
vb0 = ResourceAlt
endif
drawindexed = 3, 6, 0
ib = ResourceC
[CommandListAfterDraw]
vb0 = ResourcePostPos
drawindexed = 3, 12, 0
[TextureOverrideOther]
vb0 = ResourceOtherPos
ib = ResourceOtherIB
drawindexed = 3, 0, 0`)
	records, err := collectModelViewerDirectDrawRecords(sections, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, swap := range []string{"0", "1", "2"} {
		for _, detail := range []string{"0", "1"} {
			state := map[string]string{"swap": swap, "detail": detail}
			ib, position := "A", "Pos"
			if swap == "1" {
				ib = "B"
			}
			if detail == "1" {
				position = "Alt"
			}
			wanted := map[string]modelViewerDirectBufferState{
				"Body:0":  {ib: "A", vb0: "Pos"},
				"Body:3":  {ib: ib, vb0: "Pos"},
				"Body:6":  {ib: ib, vb0: position},
				"Body:9":  {ib: "C", vb0: position},
				"Other:0": {ib: "OtherIB", vb0: "OtherPos"},
			}
			if swap == "1" {
				wanted["Body:12"] = modelViewerDirectBufferState{ib: "C", vb0: "PostPos"}
			}
			got := make(map[string]modelViewerDirectBufferState)
			for _, record := range records {
				if !modelViewerDNFSatisfied(record.conditions, state) {
					continue
				}
				key := fmt.Sprintf("%s:%d", record.sectionName, record.draw.StartIndex)
				if _, duplicate := got[key]; duplicate {
					t.Fatalf("state %v has duplicate draw %s", state, key)
				}
				got[key] = record.state
			}
			if !reflect.DeepEqual(got, wanted) {
				t.Fatalf("state %v: got %v, want %v", state, got, wanted)
			}
		}
	}
}

// A material set inside an enclosing branch replaces every material set before
// it, however long the chain of per-value variants it follows.
func TestModelViewerSymbolicTextureReplacementSurvivesLongBranchChain(t *testing.T) {
	var chain strings.Builder
	for value := 1; value <= 8; value++ {
		fmt.Fprintf(&chain, "if $color == %d\nResource\\Lib\\Diffuse = ref ResourceOld%d\nendif\n", value, value)
	}
	sections := parseModINI(`[TextureOverrideBody]
vb0 = ResourcePos
ib = ResourceIB
if $enabled == 1
Resource\Lib\Diffuse = ref ResourceOld
` + chain.String() + `Resource\Lib\Diffuse = ref ResourceNew
drawindexed = 3, 0, 0
endif`)
	records, err := collectModelViewerDirectDrawRecords(sections, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || len(records[0].textureHistory) != 1 ||
		!strings.HasSuffix(records[0].textureHistory[0].resource, "New") {
		t.Fatalf("records = %#v", records)
	}
}

// Parts that swap the material around their own draw and restore it afterwards
// draw with their own material only, however many parts come before them.
func TestModelViewerSymbolicTextureSwapAroundDrawHidesEarlierParts(t *testing.T) {
	const parts = 12
	var body strings.Builder
	for part := range parts {
		fmt.Fprintf(&body, `if $part == %d && ($size == 0 || $size == 2)
Resource\Lib\Diffuse = ref ResourceSwap%d
drawindexed = 3, %d, 0
Resource\Lib\Diffuse = ref ResourceBase
endif
`, part, part, part*3)
	}
	sections := parseModINI(`[TextureOverrideBody]
vb0 = ResourcePos
ib = ResourceIB
Resource\Lib\Diffuse = ref ResourceBase
` + body.String())
	records, err := collectModelViewerDirectDrawRecords(sections, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != parts {
		t.Fatalf("records = %d, want %d", len(records), parts)
	}
	for _, record := range records {
		want := fmt.Sprintf("Swap%d", record.draw.StartIndex/3)
		if len(record.textureHistory) != 1 || !strings.HasSuffix(record.textureHistory[0].resource, want) {
			t.Fatalf("draw at %d: texture history = %#v, want only %s", record.draw.StartIndex, record.textureHistory,
				want)
		}
	}
}

func TestModelViewerSymbolicTextureRebindHidesHistoryBeyondExpansionLimit(t *testing.T) {
	// The swap conditions share no variables, so their negation multiplies out to 2^8 groups. Resolving the whole
	// history therefore passes the expansion limit and must not decide what the later draws show.
	var body strings.Builder
	for swap := range 8 {
		fmt.Fprintf(&body, "if $a%d == 1 && $b%d == 1\nResource\\Lib\\NormalMap = ref ResourceSwap%d\nendif\n",
			swap, swap, swap)
	}
	sections := parseModINI(`[TextureOverrideBody]
vb0 = ResourcePos
ib = ResourceIB
Resource\Lib\NormalMap = ref ResourceBase
` + body.String() + `if $skirt == 0
Resource\Lib\NormalMap = ref ResourceSkirt
if $size == 0
drawindexed = 3, 0, 0
elif $size == 1
drawindexed = 3, 3, 0
else
drawindexed = 3, 6, 0
endif
endif
`)
	records, err := collectModelViewerDirectDrawRecords(sections, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 3 {
		t.Fatalf("records = %d, want 3", len(records))
	}
	for _, record := range records {
		if len(record.textureHistory) != 1 || !strings.HasSuffix(record.textureHistory[0].resource, "Skirt") {
			t.Fatalf("draw at %d: texture history = %#v, want only the skirt normal map", record.draw.StartIndex,
				record.textureHistory)
		}
	}
}

func TestModelViewerSymbolicResourceScanPreservesHistories(t *testing.T) {
	sections := parseModINI(`[CommandListRoot]
ib = ResourceA
vb0 = ResourcePos
Resource\ZZMI\Diffuse = ref ResourceDiffuse
this = ResourceDiffuse
drawindexed = 3, 0, 0
run = CommandListNested
[CommandListNested]
if $swap == 1
ib = ResourceB
ps-t1 = ResourceNormalMap
this = ResourceOtherDiffuse
endif
drawindexed = 3, 3, 0`)
	lookup := make(map[string]modINISection)
	for _, section := range sections {
		lookup[modelViewerNormalizeKey(section.Header+section.Name)] = section
	}
	full := &modelViewerSymbolicSectionState{
		buffers:  make(map[string][]modelViewerSymbolicAssignment),
		textures: make(map[string][]modelViewerSymbolicAssignment),
	}
	ctx := &modelViewerSymbolicScanContext{
		lookup:    lookup,
		variables: buildModelViewerConditionVariables(sections, modelViewerConditionVariables{}),
	}
	if err := ctx.scan(
		t.Context(),
		sections[0].Lines,
		full,
		nil,
		map[string]bool{"commandlistroot": true},
	); err != nil {
		t.Fatal(err)
	}
	resources, _, err := newModelViewerSymbolicRootScanner(
		sections,
		modelViewerConditionVariables{},
	).scan(sections[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(full.draws) == 0 || len(resources.draws) != 0 || !resources.explicitDraw ||
		!reflect.DeepEqual(full.buffers, resources.buffers) ||
		!reflect.DeepEqual(full.textures, resources.textures) ||
		!reflect.DeepEqual(full.thisHistory, resources.thisHistory) ||
		!reflect.DeepEqual(full.nonDiffuse, resources.nonDiffuse) {
		t.Fatalf("resource scan changed histories: full=%+v resources=%+v", full, resources)
	}
}

func TestModelViewerHashImageSlotsRejectNestedDraws(t *testing.T) {
	for _, draw := range []string{"", "drawindexed = 3, 0, 0", "drawindexedinstanced = 3, 2, 0, 0, 0"} {
		t.Run(draw, func(t *testing.T) {
			sections := parseModINI(`[TextureOverrideImage]
run = CommandListOuter
[CommandListOuter]
run = CommandListInner
[CommandListInner]
this = ResourceDiffuse
if $swap == 1
` + draw + `
endif`)
			slots := collectHashImageSlots(nil, sections, map[string]modelViewerResource{
				"diffuse": {Name: "Diffuse", Filename: "diffuse.png"},
			}, modelViewerConditionVariables{}, t.TempDir())
			if draw != "" {
				if len(slots) != 0 {
					t.Fatalf("nested draw became a hash-image slot: %+v", slots)
				}
				return
			}
			if len(slots) != 1 || len(slots[0].files) != 1 || slots[0].files[0].file != "diffuse.png" {
				t.Fatalf("nested image assignment was lost: %+v", slots)
			}
		})
	}
}

func TestBindHashImageTexturesResolvesTiedSlotsStably(t *testing.T) {
	t.Parallel()

	resources := []modelViewerResource{
		{Name: "Body", Filename: "BodyDiffuse.dds"},
		{Name: "BodyB", Filename: "BodyDiffuse-B.dds"},
		{Name: "Ult", Filename: "UltDiffuse.dds"},
		{Name: "UltB", Filename: "UltDiffuse-B.dds"},
	}
	for _, test := range []struct {
		name string
		ini  string
		want string
	}{
		{
			name: "declaration order",
			ini: `[TextureOverrideBody]
if $t == 0
this = ResourceBody
else if $t == 1
this = ResourceBodyB
endif
[TextureOverrideUlt]
if $t == 0
this = ResourceUlt
else if $t == 1
this = ResourceUltB
endif`,
			want: "BodyDiffuse.dds",
		},
		{
			name: "default state",
			ini: `[TextureOverrideUlt]
if $t == 0
this = ResourceUlt
endif
[TextureOverrideBody]
if $t == 1
this = ResourceBodyB
endif`,
			want: "BodyDiffuse-B.dds",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			sections := parseModINI(test.ini)
			for range 64 {
				meshes := []modelViewerDirectMesh{{
					component:  "Component3",
					ibName:     "IndexBuffer",
					conditions: ModelViewerDNF{{{Var: "t", Value: "1"}}},
				}}
				bindHashImageTextures(nil,
					meshes,
					sections,
					resources,
					"",
					modelViewerConditionVariables{defaults: map[string]any{"t": 1.0}},
				)
				if meshes[0].textureDefaultFile != test.want {
					t.Fatalf("default file = %q, want %q", meshes[0].textureDefaultFile, test.want)
				}
			}
		})
	}
}

func modelViewerAnimatedDrawSections(frames, draws int) []modINISection {
	var ini strings.Builder
	ini.WriteString("[TextureOverrideBody]\nrun = CommandListFrames\n[CommandListFrames]\n")
	for frame := range frames {
		if frame != 0 {
			ini.WriteString("else ")
		}
		fmt.Fprintf(&ini, "if $frame == %d\nib = ResourceIB%d\nvb0 = ResourcePos%d\n", frame, frame, frame)
		for draw := range draws {
			fmt.Fprintf(&ini, "drawindexed = 3, %d, 0\n", draw*3)
		}
	}
	ini.WriteString("endif\n")
	return parseModINI(ini.String())
}

func TestModelViewerSymbolicAnimationFramesRemainExclusive(t *testing.T) {
	sections := modelViewerAnimatedDrawSections(40, 3)
	records, err := collectModelViewerDirectDrawRecords(sections, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 120 {
		t.Fatalf("records = %d, want 120", len(records))
	}
	for frame := -1; frame <= 40; frame++ {
		count := 0
		for _, record := range records {
			if len(record.conditions) != 1 || len(record.conditions[0]) != 1 {
				t.Fatalf("redundant frame conditions: %#v", record.conditions)
			}
			if !modelViewerDNFSatisfied(record.conditions, map[string]string{"frame": modelViewerString(frame)}) {
				continue
			}
			count++
			if record.state.ib != fmt.Sprintf("IB%d", frame) || record.state.vb0 != fmt.Sprintf("Pos%d", frame) {
				t.Fatalf("frame %d selects %+v", frame, record.state)
			}
		}
		wanted := 3
		if frame < 0 || frame >= 40 {
			wanted = 0
		}
		if count != wanted {
			t.Fatalf("frame %d selects %d draws, want %d", frame, count, wanted)
		}
	}
}

func BenchmarkModelViewerSymbolicAnimationScan(b *testing.B) {
	sections := modelViewerAnimatedDrawSections(40, 30)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		records, err := collectModelViewerDirectDrawRecords(sections, nil)
		if err != nil || len(records) != 1200 {
			b.Fatalf("records=%d err=%v", len(records), err)
		}
	}
}
