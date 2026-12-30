package frameanalysis

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestShaderExecutionRecord(t *testing.T) {
	const record = `{"version":1,"id":1,"hash":2,"entry":"","features":{
		"stage":5,"format":1,"inputs":[],"outputs":[],"operations":[1,2,3],
		"textures":{"keys":[0,0,0,0],"unknown":0,"reads_complete":true},
		"execution":16850489719359497948,"access":12175529134864766148,
		"resources_known":true,"resources":[{"kind":5,"dimension":4,"texture_type":1}],
		"uses":[]}}`
	idx, err := Parse(t.Context(), strings.NewReader("D3D12: commands in recording order\n000001 Dispatch(1,1,1)\n"))
	if err != nil {
		t.Fatal(err)
	}
	idx.Attach("shader-1.sfc", int64(len(record)))
	read := func(_ File, fn func(io.ReaderAt) error) error {
		return fn(strings.NewReader(record))
	}
	got, err := idx.shaderRecord(1, "cs", read)
	if err != nil || len(got.Features.Resources) != 1 || got.Features.Resources[0].TextureType != 1 {
		t.Fatalf("compute record: %+v %v", got, err)
	}
}

func TestShaderRecords(t *testing.T) {
	for format, api := range []string{"D3D11", "D3D12", "Vulkan"} {
		t.Run(api, func(t *testing.T) {
			log := "000001 Draw(3, 0)\n000002 Draw(3, 0)\n"
			entry := ""
			frame := 1
			if format > 0 {
				log = api + ": commands in recording order\n" + log
				frame = 0
			}
			if api == "Vulkan" {
				entry = "main"
			}
			idx, err := Parse(t.Context(), strings.NewReader(log))
			if err != nil {
				t.Fatal(err)
			}
			const name = "shader-18446744073709551614.sfc"
			record := fmt.Sprintf(
				`{"version":1,"id":18446744073709551614,"hash":18446744073709551615,"entry":"%s","features":{"stage":0,"format":%d,"inputs":[],"outputs":[{"location":0,"mask":15,"active":7,"scalar":1,"semantic":"sv_position","index":0}],"resources":[{"kind":0,"dimension":0,"space":1,"slot":3,"bytes":64,"dynamic":false,"used":4}],"operations":[1,2,3],"semantics":{"coordinates":0,"branches":0,"predicates":0,"outputs":1,"family_outputs":0,"loads":0,"input_channels":0,"colors":[0,0,0,0,0,0,0,0]},"samples":0,"discards":0,"resources_known":true,"specialized":false}}`,
				entry,
				format,
			)
			refs := fmt.Sprintf(
				"%s\t%d\t1\tvs\t18446744073709551614\r\n%s\t%d\t2\tvs\t18446744073709551614\r\n",
				api,
				frame,
				api,
				frame,
			)
			idx.Attach(name, int64(len(record)))
			idx.Attach(shaderDraws, int64(len(refs)))
			if err = idx.Finalize(); err != nil {
				t.Fatal(err)
			}
			read := func(f File, fn func(io.ReaderAt) error) error {
				if f.Name == name {
					return fn(strings.NewReader(record))
				}
				return fn(strings.NewReader(refs))
			}
			o := ShaderOptions{Draw: "000001", Stage: "vs", Offset: 1, Limit: 1}
			report, err := idx.InspectShader(t.Context(), o, read)
			if err != nil || report.Entry != entry || report.Hash != "ffffffffffffffff" ||
				report.Record != "18446744073709551614" {
				t.Fatalf("shader identity: %+v %v", report, err)
			}
			if report.Total != 2 || len(report.Draws) != 1 ||
				report.Draws[0].Draw != "000002" ||
				len(report.Resources) != 1 ||
				len(report.Outputs) != 1 ||
				report.Resources[0].Space != 1 ||
				report.Outputs[0].Active != 7 {
				t.Fatalf("draw reference: %+v %v", report, err)
			}
			o.Draw, o.Hash = "", "ffffffffffffffff"
			if byHash, err := idx.InspectShader(t.Context(), o, read); err != nil || byHash.Draw != "000001" {
				t.Fatalf("hash without logged binding: %+v %v", byHash, err)
			}
			idx, err = Parse(t.Context(), strings.NewReader(log))
			if err != nil {
				t.Fatal(err)
			}
			_, refs, _ = strings.Cut(refs, "\n")
			idx.Attach(name, int64(len(record)))
			idx.Attach(shaderDraws, int64(len(refs)))
			for i := range idx.Draws {
				idx.Draws[i].bind(Binding{Slot: "vs", Hash: report.Hash})
			}
			if err = idx.Finalize(); err != nil {
				t.Fatal(err)
			}
			byHash, err := idx.InspectShader(t.Context(), o, read)
			if err != nil || byHash.Draw != "000002" || byHash.Record != report.Record || byHash.Total != 2 {
				t.Fatalf("filtered capture: %+v %v", byHash, err)
			}
			record = strings.Replace(record, `"stage":0`, `"stage":4`, 1)
			o.Hash, o.Draw = "", "000002"
			if _, err = idx.InspectShader(t.Context(), o, read); err == nil {
				t.Fatal("accepted wrong shader stage")
			}
		})
	}
}

func TestDX11ShaderUAV(t *testing.T) {
	idx, err := Parse(t.Context(), strings.NewReader("000001 Dispatch(1, 1, 1)\n000002 Draw(3, 0)\n"))
	if err != nil {
		t.Fatal(err)
	}
	idx.Attach("000001-u0=11223344-cs=0000000000001122.buf", 64)
	idx.Attach("000002-u1=55667788-vs=0000000000003344-ps=0000000000005566.dds", 64)
	if err = idx.Finalize(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ draw, stage, slot string }{
		{"000001", "cs", "u0"}, {"000002", "ps", "u1"}, {"000002", "vs", ""},
	} {
		r, err := idx.InspectShader(t.Context(), ShaderOptions{Draw: tc.draw, Stage: tc.stage}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tc.slot == "" && len(r.Bindings) != 0 ||
			tc.slot != "" && (len(r.Bindings) != 1 || r.Bindings[0].Slot != tc.slot) {
			t.Errorf("%s bindings: %+v", tc.stage, r.Bindings)
		}
	}
}
