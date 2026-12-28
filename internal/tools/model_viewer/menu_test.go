package modelviewer

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
)

func TestModelViewerSlotBindingsFindCycle(t *testing.T) {
	sections := parseModINI(`[Constants]
global persist $dress = 1

[KeyDress]
type = cycle
$dress = 0, 1, 2`)
	bindings := collectModelViewerSlotBindings(sections, collectModelViewerDefaultVariables(sections))
	if len(bindings) != 1 || bindings[0].Variable != "dress" || len(bindings[0].Values) != 3 {
		t.Fatalf("bindings = %#v", bindings)
	}
}

func TestModelViewerKeyAccessorySelectors(t *testing.T) {
	t.Parallel()

	sections := parseModINI(`[Constants]
global persist $style = 0
global persist $fitted = 1
global persist $metal = 0
global persist $ribbon = 0
global $cache = -1
[KeyPair]
run = CommandListPair
[CommandListPair]
$metal = 1 - $metal
$ribbon = 1 - $ribbon
[KeyWarm]
run = CommandListWarm
[CommandListWarm]
$style = 0
$cache = 7
[KeyCool]
$style = 1
$cache = -1
[KeyFit]
run = CommandListToggle
[CommandListToggle]
$fitted = 1 - $fitted
$cache = -1`)
	got := collectModelViewerBindingDomains(sections)
	want := map[string][]any{
		"style":  {float64(0), float64(1)},
		"fitted": {float64(0), float64(1)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("domains = %v, want %v", got, want)
	}
	viewer := ModelViewerTransport{DefaultState: make(map[string]any)}
	configureModelViewerState(&viewer, &modelViewerPreparedGeometry{sections: sections}, true)
	for _, variable := range viewer.Variables {
		if variable.ID != "style" {
			continue
		}
		state := viewer.DefaultState
		for value, want := range []string{"7", "-1"} {
			state = ApplyViewerVariableSelection(state, variable, value)
			if modelViewerString(state["cache"]) != want {
				t.Errorf("style %d: cache = %v, want %s", value, state["cache"], want)
			}
		}
		return
	}
	t.Fatal("missing style selector")
}

func TestModelViewerSlotBindingsMergeKeyAndMenuValues(t *testing.T) {
	sections := parseModINI(`[Constants]
global persist $dress = 0
global persist $other = 1
global $clickedSlot
[KeyDress]
type = cycle
$dress = 0,1,2
[CommandListClickedSlot]
if $clickedSlot == 1
$dress = ($dress + 1) % 2
$other = 0
endif`)
	bindings := collectModelViewerSlotBindings(sections, collectModelViewerDefaultVariables(sections))
	if len(bindings) != 1 || bindings[0].Variable != "dress" || !bindings[0].AlwaysVisible ||
		len(bindings[0].Effects) != 1 || bindings[0].Effects[0].Var != "other" {
		t.Fatalf("bindings = %#v, want one dress binding with menu visibility and effects", bindings)
	}
	want := []any{float64(0), float64(1), float64(2)}
	if !reflect.DeepEqual(bindings[0].Values, want) {
		t.Errorf("values = %v, want %v", bindings[0].Values, want)
	}
	condition := parseModelViewerConditionDNF("$dress > 1", nil, collectModelViewerBindingDomains(sections))
	for _, value := range []string{"0", "1", "2"} {
		if modelViewerDNFSatisfied(condition, map[string]string{"dress": value}) != (value == "2") {
			t.Errorf("condition $dress > 1 = %#v does not preserve dress=%s", condition, value)
		}
	}
}

// An on-screen button steps its variable and wraps it back to zero; the bound
// may be a literal or another variable's default.
func TestModelViewerSlotBindingsFindIncrementWrap(t *testing.T) {
	sections := parseModINI(`[Constants]
global persist $bra = 2
global persist $skin = 0
global persist $max_skin = 3
global $counter = 0

[CommandListDrawButtons]
if $clicked == 1
    $bra = $bra + 1
    if $bra > 2
        $bra = 0
    endif
endif
$skin = $skin + 1
if $skin > $max_skin
    $skin = 0
endif
$counter = $counter + 1`)
	got := make(map[string][]any)
	for _, binding := range collectModelViewerSlotBindings(sections, collectModelViewerDefaultVariables(sections)) {
		got[binding.Variable] = binding.Values
	}
	want := map[string][]any{
		"bra":  {float64(0), float64(1), float64(2)},
		"skin": {float64(0), float64(1), float64(2), float64(3)},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("bindings = %v, want %v", got, want)
	}
}

// XXMI Menu Maker replaces a cycle key's assignments with a step counter and a list
// that selects each value by step.
func TestModelViewerSlotBindingsFindMenuMakerStepDispatch(t *testing.T) {
	sections := parseModINI(`[Constants]
global $active = 0
global persist $hair = 1
global $ks_step_KeyHair = 0

[KeyHair]
key = vk_up
condition = $active == 1
run = CommandListCycleKeyHair

[CommandListGuiClick]
$gui_clicked = $gui_hovered
if $gui_clicked == 1
  if $active == 1
    run = CommandListCycleKeyHair
  endif
endif

[CommandListCycleKeyHair]
$ks_step_KeyHair = $ks_step_KeyHair + 1
if $ks_step_KeyHair >= 2
  $ks_step_KeyHair = 0
endif
if $ks_step_KeyHair == 0
  $hair = 0
elif $ks_step_KeyHair == 1
  $hair = 1
endif

[CommandListCycleKeyHairBack]
$ks_step_KeyHair = $ks_step_KeyHair - 1
if $ks_step_KeyHair < 0
  $ks_step_KeyHair = 1
endif
if $ks_step_KeyHair == 0
  $hair = 0
elif $ks_step_KeyHair == 1
  $hair = 1
endif`)
	defaults := collectModelViewerDefaultVariables(sections)
	variables := buildModelViewerDirectVariables(
		sections,
		collectModelViewerSlotBindings(sections, defaults),
		defaults,
	)
	index := slices.IndexFunc(variables, func(variable ModelViewerVariable) bool { return variable.ID == "hair" })
	if index < 0 || variables[index].Label != "Hair" {
		t.Fatalf("variables = %#v, want a hair variable labeled Hair", variables)
	}
	values := make([]any, 0, len(variables[index].Values))
	for _, value := range variables[index].Values {
		values = append(values, value.Value)
	}
	if want := []any{float64(0), float64(1)}; !reflect.DeepEqual(values, want) {
		t.Errorf("values = %v, want %v", values, want)
	}
}

// A hand-written counter may gate draws itself, so it keeps its own binding next to
// the variables its steps set; a variable set to one value on every step is an effect.
func TestModelViewerSlotBindingsKeepStepCounterAndDispatchEffects(t *testing.T) {
	sections := parseModINI(`[Constants]
global persist $outfit = 0
global persist $hat = 0
global persist $glow = 0

[KeyOutfit]
key = x
run = CommandListNext

[CommandListNext]
$outfit = $outfit + 1
if $outfit > 2
  $outfit = 0
endif
if $outfit == 0
  $hat = 0
  $glow = 1
elif $outfit == 1
  $hat = 1
  $glow = 1
elif $outfit == 2
  $hat = 1
  $glow = 1
endif`)
	got := make(map[string]modelViewerSlotBinding)
	for _, binding := range collectModelViewerSlotBindings(sections, collectModelViewerDefaultVariables(sections)) {
		got[binding.Variable] = binding
	}
	if want := []any{float64(0), float64(1), float64(2)}; !reflect.DeepEqual(got["outfit"].Values, want) {
		t.Errorf("outfit values = %v, want %v", got["outfit"].Values, want)
	}
	hat := got["hat"]
	if want := []any{float64(0), float64(1)}; !reflect.DeepEqual(hat.Values, want) || hat.Label != "Outfit" {
		t.Errorf("hat = %#v, want values %v labeled Outfit", hat, want)
	}
	if want := []ModelViewerMenuEffect{{Var: "glow", Value: "1"}}; !reflect.DeepEqual(hat.Effects, want) {
		t.Errorf("hat effects = %#v, want %#v", hat.Effects, want)
	}
	if _, ok := got["glow"]; ok {
		t.Errorf("glow has a binding; it takes one value and belongs in effects")
	}
}

func TestModelViewerMenuParsesCaseInsensitiveIncrementCycles(t *testing.T) {
	tests := []struct {
		name, body string
		count      int
	}{
		{name: "increment modulo", body: `$swapvar = ($SwapVar + 1) % 3`, count: 3},
		{name: "separate modulo", body: "$swapvar = $SwapVar + 1\n$swapvar = $SwapVar % 4", count: 4},
		{name: "wrap else", body: "if $SwapVar < 2\n$swapvar = $SwapVar + 1\nelse\n$swapvar = 0\nendif", count: 3},
		{name: "increment reset", body: "$swapvar = $SwapVar + 1\nif $SwapVar > 2\n$swapvar = 0\nendif", count: 3},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sections := parseModINI(fmt.Sprintf(`[Constants]
global persist $swapvar = 0
global persist $other = 0
global $clickedSlot
[CommandListClickedSlot]
if $clickedSlot == 1
%s
elif $clickedSlot == 2
$other = ($other + 1) %% 2
endif`, test.body))
			bindings := collectModelViewerSlotBindings(sections, collectModelViewerDefaultVariables(sections))
			var found *modelViewerSlotBinding
			for index := range bindings {
				if bindings[index].Variable == "swapvar" {
					found = &bindings[index]
					break
				}
			}
			if found == nil || len(found.Values) != test.count {
				t.Fatalf("bindings = %#v", bindings)
			}
		})
	}
}

func TestModelViewerMenuRejectsExcessiveCycleAndKeepsOtherSlots(t *testing.T) {
	sections := parseModINI(`[Constants]
global persist $swapvar = 0
global persist $other = 0
global persist $fine = 0
global $clickedSlot
[CommandListClickedSlot]
if $clickedSlot == 1
$swapvar = ($swapvar + 1) % 100000
elif $clickedSlot == 2
$other = ($other + 1) % 2
elif $clickedSlot == 3
$fine = ($fine + 1) % 2
endif`)
	bindings := collectModelViewerSlotBindings(sections, collectModelViewerDefaultVariables(sections))
	found := make(map[string]int)
	for _, binding := range bindings {
		found[binding.Variable] = len(binding.Values)
	}
	if found["swapvar"] != 0 || found["other"] != 2 || found["fine"] != 2 {
		t.Fatalf("bindings = %#v", bindings)
	}
}

func TestModelViewerMenuParsesBoundedArrowButtons(t *testing.T) {
	sections := parseModINI(`[CommandListButton1Right]
$swapvar = $SwapVar + 1
if $swapvar > 2
$swapvar = 0
endif
[CommandListButton1Left]
$swapvar = $SwapVar - 1
if $swapvar < 0
$swapvar = 2
endif
[CommandListButton2Right]
$other = $other + 1
if $other >= 2
$other = 0
endif
[CommandListButton2Left]
$other = $other - 1
if $other <= -1
$other = 1
endif`)
	bindings := collectModelViewerSlotBindings(sections, nil)
	if len(bindings) != 2 || bindings[0].Variable != "swapvar" || len(bindings[0].Values) != 3 ||
		bindings[1].Variable != "other" ||
		len(bindings[1].Values) != 2 {
		t.Fatalf("bindings = %#v", bindings)
	}
}

func TestModelViewerMenuRejectsExcessiveIncrementResetAndKeepsOtherSlots(t *testing.T) {
	sections := parseModINI(`[Constants]
global persist $swapvar = 0
global persist $other = 0
global persist $fine = 0
global $clickedSlot
[CommandListClickedSlot]
if $clickedSlot == 1
$swapvar = $swapvar + 1
if $swapvar > 100000
$swapvar = 0
endif
elif $clickedSlot == 2
$other = ($other + 1) % 2
elif $clickedSlot == 3
$fine = ($fine + 1) % 2
endif`)
	bindings := collectModelViewerSlotBindings(sections, collectModelViewerDefaultVariables(sections))
	found := make(map[string]int)
	for _, binding := range bindings {
		found[binding.Variable] = len(binding.Values)
	}
	if found["swapvar"] != 0 || found["other"] != 2 || found["fine"] != 2 {
		t.Fatalf("bindings = %#v", bindings)
	}
}

func TestModelViewerMenuRejectsExcessiveArrowButtonRanges(t *testing.T) {
	sections := parseModINI(`[Constants]
global persist $swapvar = 0
global persist $other = 0
global persist $fine = 0
[CommandListButton1Right]
$swapvar = $swapvar + 1
if $swapvar > 100000
$swapvar = 0
endif
[CommandListButton1Left]
$swapvar = $swapvar - 1
if $swapvar < 0
$swapvar = 100000
endif
[CommandListButton2Right]
$other = $other + 1
if $other > 1
$other = 0
endif
[CommandListButton2Left]
$other = $other - 1
if $other < 0
$other = 1
endif
[CommandListButton3Right]
$fine = $fine + 1
if $fine > 1
$fine = 0
endif
[CommandListButton3Left]
$fine = $fine - 1
if $fine < 0
$fine = 1
endif`)
	bindings := collectModelViewerSlotBindings(sections, collectModelViewerDefaultVariables(sections))
	found := make(map[string]int)
	for _, binding := range bindings {
		found[binding.Variable] = len(binding.Values)
	}
	if found["swapvar"] != 0 || found["other"] != 2 || found["fine"] != 2 {
		t.Fatalf("bindings = %#v", bindings)
	}
}
