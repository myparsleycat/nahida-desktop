package frameanalysis

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

type ShaderOptions struct {
	Draw    string   `json:"draw,omitempty"`
	Stage   string   `json:"stage" jsonschema:"vs, hs, ds, gs, ps or cs"`
	Hash    string   `json:"hash,omitempty" jsonschema:"16 hexadecimal digits. Prefers a matching draw with a shader record."`
	Include []string `json:"include,omitempty" jsonschema:"signature, resources, usage or fingerprint; captures also support bindings, overrides and draws. Defaults to all available sections except fingerprint. Request fingerprint for a shader_id."`
	Offset  int      `json:"offset,omitempty"`
	Limit   int      `json:"limit,omitempty" jsonschema:"Related draw page size, defaults to 50, maximum 200"`
}
type ShaderUse struct {
	Draw   string `json:"draw"`
	Origin string `json:"origin"`
	Record string `json:"record,omitempty"`
}
type ShaderUsage struct {
	Operations  int    `json:"operations"`
	Samples     uint32 `json:"samples"`
	Discards    uint32 `json:"discards"`
	Specialized bool   `json:"specialized"`
}
type ShaderReport struct {
	RecordData     []byte           `json:"-"`
	API            string           `json:"api"`
	Draw           string           `json:"draw"`
	Stage          string           `json:"stage"`
	Hash           string           `json:"hash"`
	Record         string           `json:"record,omitempty"`
	Entry          string           `json:"entry,omitempty"`
	Format         string           `json:"format,omitempty"`
	Inputs         []ShaderField    `json:"inputs,omitempty"`
	Outputs        []ShaderField    `json:"outputs,omitempty"`
	ResourcesKnown *bool            `json:"resources_known,omitempty"`
	Resources      []ShaderResource `json:"resources,omitempty"`
	ResourceSlots  []ResourceSlot   `json:"resource_slots,omitempty"`
	Bindings       []Binding        `json:"bindings,omitempty"`
	Usage          *ShaderUsage     `json:"usage,omitempty"`
	Sections       []string         `json:"observed_sections,omitempty" jsonschema:"Sections observed on this draw. They may include unrelated overrides."`
	Draws          []ShaderUse      `json:"draws,omitempty"`
	Total          int              `json:"total"`
	Issues         []string         `json:"issues,omitempty"`
}

func (idx *Index) shaderRefs(ctx context.Context, stage string, read ReadBuffer) (map[string]map[string]uint64, error) {
	file, ok := idx.metadata[shaderDraws]
	if !ok {
		return nil, nil
	}
	if file.Bytes > 16<<20 {
		return nil, errors.New("SHADER_INDEX_LIMIT: shader-draws.tsv exceeds 16 MiB")
	}
	refs := make(map[string]map[string]uint64)
	err := read(file, func(r io.ReaderAt) error {
		scanner := bufio.NewScanner(io.NewSectionReader(r, 0, file.Bytes))
		scanner.Buffer(make([]byte, 256), 256)
		for scanner.Scan() {
			if err := ctx.Err(); err != nil {
				return err
			}
			fields := strings.Split(scanner.Text(), "\t")
			if len(fields) != 5 || fields[0] != idx.API || !shaderStage(fields[3]) {
				return errors.New("INVALID_SHADER_INDEX: invalid API or stage")
			}
			if stage != "" && fields[3] != stage {
				continue
			}
			frame, e1 := strconv.ParseUint(fields[1], 10, 32)
			number, e2 := strconv.ParseUint(fields[2], 10, 32)
			id, e3 := strconv.ParseUint(fields[4], 10, 64)
			if e1 != nil || e2 != nil || e3 != nil || id == 0 {
				return errors.New("INVALID_SHADER_INDEX: invalid coordinates")
			}
			d, ok := idx.RecordDraw(uint32(frame), uint32(number))
			if !ok {
				continue
			}
			byDraw := refs[fields[3]]
			if byDraw == nil {
				byDraw = make(map[string]uint64)
				refs[fields[3]] = byDraw
			}
			if prev := byDraw[d.ID]; prev != 0 && prev != id {
				return errors.New("INVALID_SHADER_INDEX: ambiguous draw record")
			}
			byDraw[d.ID] = id
		}
		return scanner.Err()
	})
	return refs, err
}

var ErrShaderNotObserved = errors.New("SHADER_NOT_OBSERVED")

func (idx *Index) InspectShader(ctx context.Context, o ShaderOptions, read ReadBuffer) (ShaderReport, error) {
	var out ShaderReport
	if o.Limit == 0 {
		o.Limit = 50
	}
	if !shaderStage(o.Stage) || (o.Draw == "") == (o.Hash == "") || o.Hash != "" && hexValue(o.Hash, 16) == "" ||
		o.Offset < 0 ||
		o.Limit < 1 ||
		o.Limit > 200 {
		return out, errors.New(
			"INVALID_ARGUMENT: specify stage and either a draw or a 16-digit shader hash, with valid pagination",
		)
	}
	for _, part := range o.Include {
		if !slices.Contains(
			[]string{"signature", "resources", "bindings", "usage", "overrides", "draws", "fingerprint"},
			part,
		) {
			return out, errors.New("INVALID_ARGUMENT: unknown shader section")
		}
	}
	include := func(part string) bool { return len(o.Include) == 0 || slices.Contains(o.Include, part) }
	byStage, err := idx.shaderRefs(ctx, o.Stage, read)
	refs := byStage[o.Stage]
	if err != nil {
		return out, err
	}
	hash := strings.ToLower(o.Hash)
	var selected Draw
	if o.Draw != "" {
		var ok bool
		selected, ok = idx.Draw(o.Draw)
		if !ok {
			return out, errors.New("UNKNOWN_DRAW")
		}
		b, _ := selected.Binding(o.Stage)
		hash = b.Hash
	} else {
		for _, i := range idx.byHash[hash] {
			d := idx.Draws[i]
			b, _ := d.Binding(o.Stage)
			if b.Hash != hash {
				continue
			}
			if refs[d.ID] != 0 {
				selected = d
				break
			}
			if selected.ID == "" {
				selected = d
			}
		}
	}
	if o.Draw == "" && refs[selected.ID] == 0 && len(refs) != 0 {
		seen := make(map[uint64]bool)
		var scanned int64
		for _, d := range idx.Draws {
			b, _ := d.Binding(o.Stage)
			id := refs[d.ID]
			if b.Hash != "" || id == 0 || seen[id] {
				continue
			}
			seen[id] = true
			scanned += idx.metadata[fmt.Sprintf("shader-%d.sfc", id)].Bytes
			if scanned > 32<<20 || len(seen) > 1024 {
				return out, errors.New("SHADER_SCAN_LIMIT: select a draw")
			}
			record, err := idx.shaderRecord(id, o.Stage, read)
			if err != nil {
				return out, err
			}
			if fmt.Sprintf("%016x", *record.Hash) == hash {
				selected = d
				break
			}
		}
	}
	if selected.ID == "" {
		return out, ErrShaderNotObserved
	}
	out = ShaderReport{API: idx.API, Stage: o.Stage, Draw: selected.ID, Hash: hash}
	out.Issues = slices.Clone(idx.BindingIssues)
	id := refs[selected.ID]
	if id != 0 {
		record, err := idx.shaderRecord(id, o.Stage, read)
		if err != nil {
			return out, err
		}
		out.Hash = fmt.Sprintf("%016x", *record.Hash)
		if hash != "" && hash != out.Hash {
			return out, errShaderRecord
		}
		v := record.Features
		out.RecordData = record.raw
		out.Record = strconv.FormatUint(id, 10)
		out.Entry = record.Entry
		out.Format = [...]string{"DXBC", "DXIL", "SPIR-V"}[*v.Format]
		if include("signature") {
			out.Inputs, out.Outputs = v.Inputs, v.Outputs
		}
		if include("resources") {
			out.ResourcesKnown = v.ResourcesKnown
			out.Resources = v.Resources
			for i, r := range v.Resources {
				for _, b := range selected.Bindings {
					view := b.Native
					if view == nil || view.Space == nil || view.Binding == nil ||
						!strings.HasPrefix(b.Slot, o.Stage+"-") ||
						*view.Space != r.Space ||
						*view.Binding != r.Slot {
						continue
					}
					if view.Kind == "cb" && r.Kind == 0 || view.Kind == "ssbo" && (r.Kind == 3 || r.Kind == 5) {
						out.ResourceSlots = append(out.ResourceSlots, ResourceSlot{Resource: i, Slot: b.Slot})
					}
				}
			}
		}
		if include("usage") {
			out.Usage = &ShaderUsage{
				Operations:  len(v.Operations),
				Samples:     v.Samples,
				Discards:    v.Discards,
				Specialized: v.Specialized,
			}
		}
	} else {
		if hash == "" {
			return out, ErrShaderNotObserved
		}
		out.Issues = append(out.Issues, "NO_SHADER_RECORD")
	}
	if include("bindings") {
		uav := "ps"
		if strings.HasPrefix(selected.Kind, "Dispatch") {
			uav = "cs"
		}
		for _, b := range selected.Bindings {
			if strings.HasPrefix(b.Slot, o.Stage+"-") ||
				idx.API == "D3D11" && o.Stage == uav && strings.HasPrefix(b.Slot, "u") ||
				o.Stage == "vs" && (strings.HasPrefix(b.Slot, "vb") || b.Slot == "ib") ||
				o.Stage == "ps" && strings.HasPrefix(b.Slot, "o") {
				out.Bindings = append(out.Bindings, b)
			}
		}
		if idx.API == "Vulkan" {
			out.Issues = append(out.Issues, "LOGICAL_SLOTS_ARE_NOT_DESCRIPTOR_BINDINGS")
		}
	}
	if include("overrides") {
		out.Sections = selected.Sections
	}
	for _, d := range idx.Draws {
		b, _ := d.Binding(o.Stage)
		ref := refs[d.ID]
		if b.Hash != out.Hash && (b.Hash != "" || id == 0 || id != ref) {
			continue
		}
		if include("draws") && out.Total >= o.Offset && len(out.Draws) < o.Limit {
			u := ShaderUse{Draw: d.ID, Origin: d.Origin}
			if ref != 0 {
				u.Record = strconv.FormatUint(ref, 10)
			}
			out.Draws = append(out.Draws, u)
		}
		out.Total++
	}
	data, err := json.Marshal(out)
	if err != nil {
		return out, err
	}
	if len(data) > 512<<10 {
		return ShaderReport{}, errors.New("RESPONSE_TOO_LARGE: request fewer shader sections")
	}
	return out, nil
}

func LiveShader(api string, id uint64, data []byte, o ShaderOptions) (ShaderReport, error) {
	r, err := decodeShader(data, api, id, o.Stage)
	if err != nil {
		return ShaderReport{}, err
	}
	v := r.Features
	out := ShaderReport{
		API:    api,
		Stage:  o.Stage,
		Entry:  r.Entry,
		Hash:   fmt.Sprintf("%016x", *r.Hash),
		Format: [...]string{"DXBC", "DXIL", "SPIR-V"}[*v.Format],
	}
	for _, part := range o.Include {
		if !slices.Contains([]string{"signature", "resources", "usage", "fingerprint"}, part) {
			return ShaderReport{}, errors.New(
				"INVALID_ARGUMENT: live inspection supports signature, resources, usage and fingerprint",
			)
		}
	}
	if len(o.Include) == 0 || slices.Contains(o.Include, "signature") {
		out.Inputs, out.Outputs = v.Inputs, v.Outputs
	}
	if len(o.Include) == 0 || slices.Contains(o.Include, "resources") {
		out.ResourcesKnown, out.Resources = v.ResourcesKnown, v.Resources
	}
	if len(o.Include) == 0 || slices.Contains(o.Include, "usage") {
		out.Usage = &ShaderUsage{
			Operations:  len(v.Operations),
			Samples:     v.Samples,
			Discards:    v.Discards,
			Specialized: v.Specialized,
		}
	}
	return out, nil
}
