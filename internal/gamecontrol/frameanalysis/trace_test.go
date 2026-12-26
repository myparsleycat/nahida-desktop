package frameanalysis

import (
	"io"
	"strings"
	"testing"
)

func TestCommandTrace(t *testing.T) {
	const log = `000001 Draw(3, 0)
000001 3DMigoto pre {
000001 3DMigoto  [TextureOverrideBody] if $show: true {
000001 3DMigoto   [TextureOverrideBody] run = CommandListOutfit
000001 3DMigoto   pre {
000001 3DMigoto    [CommandListOutfit] $x = 1
000001 3DMigoto      = 1
000001 3DMigoto    [CommandListOutfit] ps-t0 = ResourceBody
000001 3DMigoto      copying by reference
000001 3DMigoto    [CommandListOutfit] Draw = from_caller -> Draw(3, 0)
000001 3DMigoto   }
000001 3DMigoto  } endif
000001 3DMigoto }
000001 3DMigoto post {
000001 3DMigoto  [TextureOverrideBody] ps-t0 = null
000001 3DMigoto }
000002 Draw(3, 0)
000002 3DMigoto pre {
000002 3DMigoto  [TextureOverrideBody] if $show: false
000002 3DMigoto  [TextureOverrideBody] else {
000002 3DMigoto   [TextureOverrideBody] handling = skip
000002 3DMigoto  } endif
000002 3DMigoto }`
	idx, err := Parse(t.Context(), strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	if err = idx.Finalize(); err != nil {
		t.Fatal(err)
	}
	trace := func(id string, o TraceOptions) Trace {
		out, err := idx.Trace(
			t.Context(),
			id,
			o,
			func(_ File, fn func(io.ReaderAt) error) error { return fn(strings.NewReader(log)) },
		)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	a := trace("000001", TraceOptions{})
	b := trace("000002", TraceOptions{})
	if !b.Skipped || len(a.Events) < 9 || a.Events[8].Draw != "000001/mod1" || a.Events[8].Depth != 3 ||
		a.Events[5].Variable != "$x" ||
		a.Events[5].Value != "1" {
		t.Fatalf("nested trace: %+v %+v", a, b)
	}
	a.Compare(b)
	if a.Difference == nil || a.Difference.Before == nil || a.Difference.After == nil ||
		a.Difference.Before.Result != "true" ||
		a.Difference.After.Result != "false" ||
		a.Difference.Before.Text != "if $show" {
		t.Fatalf("condition: %+v", a.Difference)
	}
	history := trace("000001/mod1", TraceOptions{View: "binding_history", Slot: "ps-t0"})
	if history.Total != 3 || history.Events[0].Result != "requested" ||
		history.Events[1].Section != "CommandListOutfit" ||
		history.Events[2].Phase != "post" {
		t.Fatalf("slot changes: %+v", history)
	}
}
