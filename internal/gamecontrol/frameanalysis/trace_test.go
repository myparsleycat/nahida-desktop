package frameanalysis

import (
	"io"
	"strings"
	"testing"
)

func TestStructuredCommands(t *testing.T) {
	for _, api := range []string{"D3D12", "Vulkan"} {
		t.Run(api, func(t *testing.T) {
			log := api + ": commands in recording order\n000001 mod Draw(3, 0)\n000002 Draw(3, 0)\n000003 Draw(3, 0)\n"
			idx, err := Parse(t.Context(), strings.NewReader(log))
			if err != nil {
				t.Fatal(err)
			}
			rows := `{"version":1,"id":1,"section":"main","text":"[main] if $show"}
{"version":1,"id":2,"section":"inner","text":"[inner] ps-t0 = Resource"}
{"version":1,"frame":0,"draw":1,"mod":true,"execution":2,"outcome":"skipped","count":2}
{"version":1,"frame":0,"draw":2,"mod":false,"execution":2,"outcome":"skipped","count":2}
{"version":1,"definition":1,"result":"true","parent":0,"depth":0}
{"version":1,"definition":2,"result":"staged","parent":1,"depth":1,"slot":"ps-t0"}
{"version":1,"frame":0,"draw":3,"mod":false,"execution":3,"outcome":"issued","count":0}`
			idx.Attach("commands.jsonl", int64(len(rows)))
			if err = idx.Finalize(); err != nil {
				t.Fatal(err)
			}
			read := func(f File, fn func(io.ReaderAt) error) error { return fn(strings.NewReader(rows)) }
			a, err := idx.Trace(t.Context(), "000001", TraceOptions{}, read)
			if err != nil || a.Skipped || a.Execution != 2 || len(a.Related) != 2 || a.Total != 2 ||
				a.Events[1].Parent != 1 {
				t.Fatalf("mod association: %+v %v", a, err)
			}
			b, err := idx.Trace(t.Context(), "000002", TraceOptions{Slot: "ps-t0"}, read)
			if err != nil || !b.Skipped || b.Total != 1 || b.Events[0].Result != "staged" ||
				b.Execution != a.Execution {
				t.Fatalf("original association: %+v %v", b, err)
			}
			rows = strings.Replace(rows, `"parent":1`, `"parent":2`, 1)
			if _, err = idx.Trace(t.Context(), "000002", TraceOptions{}, read); err == nil {
				t.Fatal("accepted a cyclic command tree")
			}
		})
	}
}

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
