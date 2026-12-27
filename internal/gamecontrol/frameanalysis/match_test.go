package frameanalysis

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/myparsleycat/ddsutil"
)

func TestRankChangedTexture(t *testing.T) {
	for _, api := range []string{"D3D11", "D3D12", "Vulkan"} {
		t.Run(api, func(t *testing.T) {
			base := Binding{
				Hash:        "000000ab",
				Slot:        "ps-t0",
				DHash:       "0000000000000000",
				Fingerprint: "v1:" + strings.Repeat("af", 64),
				Width:       256,
				Height:      256,
			}
			before := Index{API: api, Draws: []Draw{{ID: "000001", Bindings: []Binding{base}}}}
			ref, err := before.Inventory(t.Context(), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			correct, wrong, sparse := base, base, base
			correct.Hash, wrong.Hash, sparse.Hash = "000000cd", "00000001", "00000002"
			correct.Fingerprint = "v1:" + strings.Repeat("ae", 64)
			wrong.Fingerprint = "v1:" + strings.Repeat("00", 64)
			sparse.DHash, sparse.Fingerprint = "", ""
			after := Index{API: api, Draws: []Draw{
				{ID: "000001", Bindings: []Binding{wrong}},
				{ID: "000002", Bindings: []Binding{correct}},
				{ID: "000003", Bindings: []Binding{sparse}},
				{ID: "000004", Origin: "mod", Bindings: []Binding{base}},
			}}
			check := func(idx *Index, status, hash string) {
				t.Helper()
				next, err := idx.Inventory(t.Context(), nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				got, _, err := idx.Match(t.Context(), ref, next, ref.Hashes(), 1, true, nil)
				if err != nil || len(got) != 1 || got[0].Status != status {
					t.Fatalf("want %s, got %+v %v", status, got, err)
				}
				if hash != "" && (len(got[0].Candidates) != 1 || got[0].Candidates[0].Hash != hash) {
					t.Fatalf("wrong best candidate %+v", got)
				}
			}
			check(&before, "unchanged", "")
			check(&after, "candidate", correct.Hash)
			after.Draws[0].Bindings[0].Fingerprint = correct.Fingerprint
			check(&after, "ambiguous", wrong.Hash)
			after.Draws = after.Draws[2:]
			check(&after, "insufficient_evidence", sparse.Hash)
			after.Draws = nil
			check(&after, "not_observed", "")
		})
	}
}

func TestMatchTiedDDSCandidates(t *testing.T) {
	dds, err := ddsutil.NewDxgi(ddsutil.DxgiParams{
		Width: 4, Height: 4, Format: ddsutil.DxgiFormatR8G8B8A8_UNorm,
		ResourceDimension: ddsutil.D3D10ResourceDimensionTexture2D,
	})
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string][]byte)
	var log strings.Builder
	const count = 65
	for i := 1; i <= count; i++ {
		fmt.Fprintf(&log, "%06d DrawIndexed(3, 0, 0)\n", i)
		if i == count {
			for j := range dds.Data {
				dds.Data[j] = 255
			}
		}
		var buf bytes.Buffer
		if err := dds.Write(&buf); err != nil {
			t.Fatal(err)
		}
		files[fmt.Sprintf("%06d-ps-t0=%08x.dds", i, i)] = buf.Bytes()
	}
	idx, err := Parse(t.Context(), strings.NewReader(log.String()))
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range files {
		idx.Attach(name, int64(len(data)))
	}
	if err := idx.Finalize(); err != nil {
		t.Fatal(err)
	}
	read := func(f File, visit func(io.ReaderAt) error) error {
		return visit(bytes.NewReader(files[f.Name]))
	}
	before := Inventory{API: idx.API, Resources: []ResourceFeatures{{
		Hash: "deadbeef", Kind: "texture", Width: 4, Height: 4, Slots: []string{"ps-t0"}, DDS: true,
		DHash: "ffffffffffffffff", Fingerprint: "v1:" + strings.Repeat("ff", 64),
	}}}
	for _, k := range []int{1, 10} {
		after, err := idx.Inventory(t.Context(), nil, read)
		if err != nil {
			t.Fatal(err)
		}
		got, issues, err := idx.Match(t.Context(), before, after, before.Hashes(), k, false, read)
		if err != nil || len(got) != 1 || got[0].Status != "candidate" || len(got[0].Candidates) != k ||
			got[0].Candidates[0].Hash != fmt.Sprintf("%08x", count) {
			t.Errorf("top_k=%d: %+v %v %v", k, got, issues, err)
		}
	}
}

func TestMatchTruncatedCutoffTie(t *testing.T) {
	base := ResourceFeatures{
		Kind: "texture", Hash: "deadbeef", Width: 4, Height: 4,
		Slots: []string{"ps-t0"}, Fingerprint: "v1:" + strings.Repeat("ff", 64),
		DHash: "ffffffffffffffff",
	}
	leader := base
	leader.Hash = "00000000"
	after := Inventory{Resources: []ResourceFeatures{leader}}
	for i := 1; i <= maxDetailFiles; i++ {
		candidate := ResourceFeatures{Kind: "texture", Hash: fmt.Sprintf("%08x", i), Slots: []string{"ps-t1"}}
		after.Resources = append(after.Resources, candidate)
	}

	before := Inventory{Resources: []ResourceFeatures{base}}
	got, issues, err := new(Index).Match(t.Context(), before, after, before.Hashes(), 1, false, nil)
	if err != nil || !slices.Contains(issues, "SHORTLIST_TIE") || len(got) != 1 || got[0].Status != "ambiguous" {
		t.Fatalf("truncated tie: %+v, %v, %v", got, issues, err)
	}
}

func TestMatchRecordedShaderAndMesh(t *testing.T) {
	for _, api := range []string{"D3D12", "Vulkan"} {
		t.Run(api, func(t *testing.T) {
			inventory := func(hash int) (*Index, Inventory) {
				idx, err := Parse(
					t.Context(),
					strings.NewReader(api+": commands in recording order\n000001 DrawIndexed(3, 0, 0)\n"),
				)
				if err != nil {
					t.Fatal(err)
				}
				entry, format := "", 1
				if api == "Vulkan" {
					entry, format = "main", 2
				}
				files := map[string]string{
					"shader-draws.tsv": api + "\t0\t1\tvs\t7\n",
					"shader-7.sfc": fmt.Sprintf(
						`{"version":1,"id":7,"hash":%d,"entry":"%s","features":{"stage":0,"format":%d,"inputs":[],"outputs":[],"resources":[{"kind":0,"space":1,"slot":2}],"operations":[1],"resources_known":true}}`,
						hash,
						entry,
						format,
					),
				}
				for name, v := range files {
					idx.Attach(name, int64(len(v)))
				}
				idx.Draws[0].Bindings = []Binding{
					{
						Slot:   "ib",
						Hash:   fmt.Sprintf("%08x", hash+32),
						Native: &BufferView{Kind: "ib", Stride: 2, Bytes: 6, Format: "R16_UINT"},
					},
					{
						Slot:   "vb0",
						Hash:   fmt.Sprintf("%08x", hash+16),
						Native: &BufferView{Kind: "vb", Stride: 12, Bytes: 36},
					},
					{Slot: "ps", Hash: "123456789abcdef0"},
				}
				if err := idx.Finalize(); err != nil {
					t.Fatal(err)
				}
				inv, err := idx.Inventory(
					t.Context(),
					nil,
					func(f File, read func(io.ReaderAt) error) error { return read(strings.NewReader(files[f.Name])) },
				)
				if err != nil {
					t.Fatal(err)
				}
				return idx, inv
			}
			_, old := inventory(1)
			idx, current := inventory(2)
			got, _, err := idx.Match(
				t.Context(),
				old,
				current,
				[]string{"0000000000000001", "00000011", "00000021"},
				1,
				true,
				nil,
			)
			if err != nil {
				t.Fatal(err)
			}
			for i, want := range []string{"0000000000000002", "00000012", "00000022"} {
				if got[i].Status != "candidate" || got[i].Candidates[0].Hash != want {
					t.Fatalf("missing %s: %+v", want, got[i])
				}
			}
		})
	}
}
