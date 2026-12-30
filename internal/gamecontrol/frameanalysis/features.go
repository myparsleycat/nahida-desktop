package frameanalysis

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"nahida.live/desktop/internal/meshfmt"
)

type Inventory struct {
	API       string
	Resources []ResourceFeatures
	Issues    []string
}

type ResourceFeatures struct {
	ShaderRecord []byte `json:",omitempty"`
	Hash         string
	Kind         string
	Draw         string
	Slot         string
	Original     string       `json:",omitempty"`
	Related      []string     `json:",omitempty"`
	Slots        []string     `json:",omitempty"`
	Width        uint32       `json:",omitempty"`
	Height       uint32       `json:",omitempty"`
	Format       string       `json:",omitempty"`
	Mips         uint32       `json:",omitempty"`
	Mip          *uint32      `json:",omitempty"`
	DHash        string       `json:",omitempty"`
	Fingerprint  string       `json:",omitempty"`
	DDS          bool         `json:",omitempty"`
	Stride       int          `json:",omitempty"`
	Bytes        int64        `json:",omitempty"`
	Count        uint32       `json:",omitempty"`
	First        *uint32      `json:",omitempty"`
	Layout       string       `json:",omitempty"`
	Geometry     []float64    `json:",omitempty"`
	Attributes   string       `json:",omitempty"`
	Signature    string       `json:",omitempty"`
	Declarations string       `json:",omitempty"`
	Usage        *ShaderUsage `json:",omitempty"`
	shaderID     uint64
	dhash        Signature
	fingerprint  Signature
	dumped       bool
}

func (inv *Inventory) issue(s string) {
	if !slices.Contains(inv.Issues, s) {
		inv.Issues = append(inv.Issues, s)
	}
}

func featureID(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum[:16])
}

func (idx *Index) shaderFeatures(
	ctx context.Context,
	read ReadBuffer,
	inv *Inventory,
) (map[string][]ResourceFeatures, error) {
	byDraw := map[string][]ResourceFeatures{}
	byStage, err := idx.shaderRefs(ctx, "", read)
	if err != nil {
		inv.issue("SHADER_INDEX_UNAVAILABLE")
		return nil, ctx.Err()
	}
	var total int64
	var scanned int
	for _, stage := range []string{"vs", "hs", "ds", "gs", "ps", "cs"} {
		refs := byStage[stage]
		if len(refs) == 0 {
			continue
		}
		records := map[uint64]ResourceFeatures{}
		for _, d := range idx.Draws {
			id := refs[d.ID]
			if id == 0 || d.Origin == "mod" {
				continue
			}
			r, ok := records[id]
			if !ok {
				scanned++
				total += idx.metadata[fmt.Sprintf("shader-%d.sfc", id)].Bytes
				if total > 32<<20 || scanned > 4096 {
					inv.issue("SHADER_SCAN_LIMIT")
					return byDraw, nil
				}
				record, err := idx.shaderRecord(id, stage, read)
				if err != nil {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					inv.issue("SHADER_RECORD_UNAVAILABLE")
					records[id] = ResourceFeatures{}
					continue
				}
				v := record.Features
				r = ResourceFeatures{
					ShaderRecord: record.raw,
					shaderID:     id,
					Hash:         fmt.Sprintf("%016x", *record.Hash),
					Slot:         stage,
					Kind:         "shader",
					Format:       [...]string{"DXBC", "DXIL", "SPIR-V"}[*v.Format],
					Usage: &ShaderUsage{
						Operations:  len(v.Operations),
						Samples:     v.Samples,
						Discards:    v.Discards,
						Specialized: v.Specialized,
					},
				}
				if len(v.Inputs)+len(v.Outputs) > 0 {
					r.Signature = featureID([2][]ShaderField{v.Inputs, v.Outputs})
				}
				if *v.ResourcesKnown && len(v.Resources) > 0 {
					r.Declarations = featureID(v.Resources)
				}
				records[id] = r
			}
			if r.Hash == "" {
				continue
			}
			if b, ok := d.Binding(stage); ok && b.Hash != "" && b.Hash != r.Hash {
				inv.issue("SHADER_RECORD_MISMATCH")
				continue
			}
			r.Draw = d.ID
			byDraw[d.ID] = append(byDraw[d.ID], r)
		}
	}
	return byDraw, nil
}

func featuresFor(d Draw, b Binding) ResourceFeatures {
	r := ResourceFeatures{Hash: b.Hash, Original: b.Original, Draw: d.ID, Slot: b.Slot}
	r.dumped = len(b.Files) > 0
	switch {
	case shaderStage(b.Slot):
		r.Kind = "shader"
	case b.Slot == "ib":
		r.Kind = "ib"
	case strings.HasPrefix(b.Slot, "vb"):
		r.Kind = "vb"
	default:
		_, dds := b.File("dds")
		if !dds && b.Width == 0 && b.DHash == "" && b.Fingerprint == "" {
			return r
		}
		r.Kind = "texture"
		r.Width, r.Height, r.Mips, r.Mip = b.Width, b.Height, b.Mips, b.Mip
		if b.Format != 0 {
			r.Format = strconv.FormatUint(uint64(b.Format), 10)
		}
		r.DHash, r.Fingerprint = b.DHash, b.Fingerprint
	}
	if r.Kind == "ib" || r.Kind == "vb" {
		if d.IndexCount != nil {
			r.Count = *d.IndexCount
			r.First = d.FirstIndex
		} else if d.VertexCount != nil {
			r.Count = *d.VertexCount
			r.First = d.FirstVertex
		}
		if v := b.Native; v != nil {
			r.Stride, r.Bytes, r.Format = v.Stride, v.Bytes, v.Format
			if len(v.elements) > 0 {
				r.Layout = featureID(v.elements)
			}
		} else if f, ok := b.File("buf"); ok {
			r.Bytes = f.Bytes
		}
	}
	return r
}

func (idx *Index) Inventory(ctx context.Context, include []string, read ReadBuffer) (Inventory, error) {
	inv := Inventory{API: idx.API, Issues: slices.Clone(idx.BindingIssues)}
	enabled := func(kind string) bool { return len(include) == 0 || slices.Contains(include, kind) }
	var shaders map[string][]ResourceFeatures
	if enabled("shaders") {
		var err error
		shaders, err = idx.shaderFeatures(ctx, read, &inv)
		if err != nil {
			return inv, err
		}
	}
	type key struct{ hash, kind, stage string }
	seen := map[key]int{}
	for _, d := range idx.Draws {
		if err := ctx.Err(); err != nil {
			return inv, err
		}
		if d.Origin == "mod" {
			continue
		}
		var related []string
		for _, shader := range shaders[d.ID] {
			related = append(related, shader.Hash)
		}
		for _, b := range d.Bindings {
			if b.Hash != "" && !b.Contaminated &&
				(shaderStage(b.Slot) || b.Slot == "ib" || strings.HasPrefix(b.Slot, "vb") || b.Fingerprint != "" || b.Width > 0) {
				related = append(related, b.Hash)
			}
		}
		add := func(r ResourceFeatures) {
			if r.Kind == "" || r.Hash == "" {
				return
			}
			k := key{hash: r.Hash, kind: r.Kind}
			switch r.Kind {
			case "shader":
				if !enabled("shaders") {
					return
				}
				k.stage = r.Slot
			case "texture":
				if !enabled("textures") {
					return
				}
			default:
				if !enabled("buffers") {
					return
				}
			}
			i, ok := seen[k]
			if !ok {
				i = len(inv.Resources)
				seen[k] = i
				inv.Resources = append(inv.Resources, r)
			}
			target := &inv.Resources[i]
			if r.Kind == "shader" && r.Usage != nil && target.shaderID != 0 && target.shaderID != r.shaderID {
				target.ShaderRecord = nil
				inv.issue("AMBIGUOUS_SHADER")
			}
			if r.Usage != nil && target.Usage == nil || r.Fingerprint != "" && target.Fingerprint == "" ||
				r.Stride > 0 &&
					target.Stride == 0 || r.dumped && target.Usage == nil && !target.dumped && target.Fingerprint == "" && r.Stride >= target.Stride {
				r.Related, r.Slots = target.Related, target.Slots
				*target = r
			}
			if len(target.Slots) < 8 && !slices.Contains(target.Slots, r.Slot) {
				target.Slots = append(target.Slots, r.Slot)
			}
			for _, hash := range related {
				if len(target.Related) >= 16 {
					break
				}
				if hash != r.Hash && !slices.Contains(target.Related, hash) {
					target.Related = append(target.Related, hash)
				}
			}
		}
		for _, r := range shaders[d.ID] {
			add(r)
		}
		for _, b := range d.Bindings {
			if b.Contaminated {
				inv.issue("CONTAMINATED_BINDINGS_EXCLUDED")
				continue
			}
			if b.Hash != "" {
				add(featuresFor(d, b))
			}
		}
		if len(inv.Resources) > 16384 {
			return inv, errors.New("INVENTORY_LIMIT: narrow the capture or resource types")
		}
	}
	return inv, nil
}

const maxDetailFiles = 256

func (idx *Index) Enrich(ctx context.Context, inv *Inventory, selected []int, read ReadBuffer) error {
	var total int64
	var files int
	for _, i := range selected {
		if err := ctx.Err(); err != nil {
			return err
		}
		r := &inv.Resources[i]
		d, _ := idx.Draw(r.Draw)
		b, _ := d.Binding(r.Slot)
		if r.Kind == "shader" {
			continue
		}
		format := "buf"
		if r.Kind == "texture" {
			if r.Fingerprint != "" || r.DHash != "" {
				continue
			}
			format = "dds"
		}
		f, ok := b.File(format)
		if !ok {
			continue
		}
		if f.Bytes <= 0 || f.Bytes > 64<<20 || total+f.Bytes > 256<<20 || files >= maxDetailFiles {
			inv.issue("DETAIL_LIMIT")
			continue
		}
		total += f.Bytes
		files++
		if r.Kind == "texture" {
			var data []byte
			err := read(
				f,
				func(src io.ReaderAt) error { data = make([]byte, f.Bytes); _, err := src.ReadAt(data, 0); return err },
			)
			if err != nil {
				inv.issue("DDS_UNAVAILABLE")
				continue
			}
			t, err := Decode(data, 0, 0)
			if err != nil {
				inv.issue("DDS_UNAVAILABLE")
				continue
			}
			r.DDS = true
			r.Width, r.Height, r.Mips = uint32(t.Width), uint32(t.Height), t.Mips
			if r.Format == "" {
				r.Format = t.Format
			}
			r.Fingerprint, r.DHash = t.Fingerprint, t.DHash
			continue
		}
		report, _, err := idx.InspectBuffer(ctx, BufferOptions{Draw: r.Draw, Slot: r.Slot, Scope: "buffer"}, read)
		if err != nil {
			inv.issue("MESH_DETAIL_UNAVAILABLE")
			continue
		}
		s := report.Streams[0]
		r.Stride = s.Stride
		if r.Kind == "ib" {
			r.Format = report.IndexFormat
			r.Geometry = []float64{
				float64(report.UniqueVertices),
				float64(report.Triangles),
				float64(report.Degenerate),
			}
			continue
		}
		var layout []meshfmt.Element
		var stats []float64
		for _, a := range s.Attributes {
			layout = append(layout, a.Element)
			switch a.SemanticName {
			case "POSITION":
				r.Geometry = append(slices.Clone(a.Min), a.Max...)
			case "TEXCOORD", "BLENDWEIGHTS", "BLENDWEIGHT", "BLENDINDICES":
				stats = append(stats, a.Min...)
				stats = append(stats, a.Max...)
				for _, count := range a.Influences {
					stats = append(stats, float64(count))
				}
			}
		}
		if len(stats) > 0 {
			r.Attributes = featureID(stats)
		}
		if len(layout) > 0 {
			r.Layout = featureID(layout)
		}
	}
	return ctx.Err()
}
