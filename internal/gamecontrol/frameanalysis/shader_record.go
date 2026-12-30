package frameanalysis

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const shaderDraws = "shader-draws.tsv"

func MetadataName(name string) bool {
	if name == shaderDraws || name == "bindings.jsonl" || name == "commands.jsonl" || name == PassFile {
		return true
	}
	stem, ok := strings.CutPrefix(name, "shader-")
	if !ok {
		return false
	}
	s, ok := strings.CutSuffix(stem, ".sfc")
	if !ok {
		return false
	}
	id, err := strconv.ParseUint(s, 10, 64)
	return err == nil && id != 0 && strconv.FormatUint(id, 10) == s
}

type ShaderField struct {
	Location      uint32 `json:"location"`
	Mask          uint8  `json:"mask"`
	Active        uint8  `json:"active"`
	Semantic      string `json:"semantic"`
	Index         uint32 `json:"index"`
	Scalar        uint8  `json:"scalar" jsonschema:"0 unknown, 1 float, 2 signed, 3 unsigned"`
	Interpolation uint8  `json:"interpolation,omitempty"`
}
type ShaderArray struct {
	Count  uint32 `json:"count"`
	Stride uint32 `json:"stride"`
}
type ShaderUniform struct {
	Offset     uint32        `json:"offset"`
	Scalar     uint8         `json:"scalar"`
	Bits       uint8         `json:"bits"`
	Components uint8         `json:"components"`
	Arrays     []ShaderArray `json:"arrays,omitempty"`
}
type ShaderMatrix struct {
	Offset   uint32        `json:"offset"`
	Stride   uint32        `json:"stride"`
	Rows     uint32        `json:"rows"`
	Columns  uint32        `json:"columns"`
	Bits     uint32        `json:"bits"`
	RowMajor bool          `json:"row_major"`
	Arrays   []ShaderArray `json:"arrays,omitempty"`
}
type ShaderResource struct {
	Kind              uint8           `json:"kind" jsonschema:"0 constants, 1 sampler, 2 texture, 3 structured, 4 raw, 5 storage"`
	Dimension         uint8           `json:"dimension"`
	Space             uint32          `json:"space"`
	Slot              uint32          `json:"slot"`
	Bytes             uint32          `json:"bytes"`
	Used              *uint32         `json:"used,omitempty"`
	Dynamic           *bool           `json:"dynamic,omitempty"`
	SamplerMode       uint8           `json:"sampler_mode,omitempty"`
	TextureType       uint8           `json:"texture_type,omitempty"`
	SampleCount       uint8           `json:"sample_count,omitempty"`
	Counter           bool            `json:"has_counter,omitempty"`
	Coherent          bool            `json:"globally_coherent,omitempty"`
	Ordered           bool            `json:"rasterizer_ordered,omitempty"`
	Depth             bool            `json:"depth,omitempty"`
	ElementType       uint8           `json:"element_type,omitempty"`
	ElementBits       uint8           `json:"element_bits,omitempty"`
	ElementComponents uint8           `json:"element_components,omitempty"`
	ArrayOffset       uint32          `json:"array_offset,omitempty"`
	ArrayCount        uint32          `json:"array_count,omitempty"`
	Members           []ShaderUniform `json:"members,omitempty"`
	Matrices          []ShaderMatrix  `json:"matrices,omitempty"`
}

type shaderUse struct {
	Kind    uint8  `json:"kind"`
	Space   uint32 `json:"space"`
	Binding uint32 `json:"binding"`
	Slot    uint32 `json:"slot"`
	Reads   uint32 `json:"reads"`
	Outputs uint64 `json:"outputs"`
}

type textureAccess struct {
	Keys          [4]uint64 `json:"keys"`
	Unknown       uint32    `json:"unknown"`
	ReadsComplete bool      `json:"reads_complete"`
}

type shaderSemantics struct {
	FamilyOutputs uint64    `json:"family_outputs"`
	InputChannels uint32    `json:"input_channels"`
	Colors        [8]uint64 `json:"colors"`
	Coordinates   uint64    `json:"coordinates"`
	Branches      uint64    `json:"branches"`
	Predicates    uint64    `json:"predicates"`
	Outputs       uint64    `json:"outputs"`
	Loads         uint32    `json:"loads"`
}

type shaderRecord struct {
	raw      []byte
	Version  int     `json:"version"`
	ID       uint64  `json:"id"`
	Hash     *uint64 `json:"hash"`
	Entry    string  `json:"entry"`
	Features struct {
		Format         *uint8           `json:"format"`
		Stage          *uint8           `json:"stage"`
		Inputs         []ShaderField    `json:"inputs"`
		Outputs        []ShaderField    `json:"outputs"`
		Resources      []ShaderResource `json:"resources"`
		Execution      uint64           `json:"execution"`
		Access         uint64           `json:"access"`
		Textures       *textureAccess   `json:"textures"`
		TexelAddresses uint64           `json:"texel_addresses"`
		Uses           []shaderUse      `json:"uses"`
		Semantics      shaderSemantics  `json:"semantics"`
		Operations     []uint32         `json:"operations"`
		Samples        uint32           `json:"samples"`
		Discards       uint32           `json:"discards"`
		ResourcesKnown *bool            `json:"resources_known"`
		Specialized    bool             `json:"specialized"`
	} `json:"features"`
}

var errShaderRecord = errors.New("INVALID_SHADER_RECORD: expected a matching version 1 shader fingerprint")
var ErrMissingShaderRecord = errors.New("MISSING_SHADER_RECORD: incomplete capture")

func (idx *Index) shaderRecord(id uint64, stage string, read ReadBuffer) (shaderRecord, error) {
	var record shaderRecord
	f, ok := idx.metadata[fmt.Sprintf("shader-%d.sfc", id)]
	if !ok {
		return record, ErrMissingShaderRecord
	}
	if f.Bytes <= 0 || f.Bytes > 4<<20 {
		return record, errShaderRecord
	}
	data := make([]byte, f.Bytes)
	err := read(f, func(r io.ReaderAt) error {
		_, err := r.ReadAt(data, 0)
		return err
	})
	if err != nil {
		return record, err
	}
	return decodeShader(data, idx.API, id, stage)
}

func decodeShader(data []byte, api string, id uint64, stage string) (shaderRecord, error) {
	var record shaderRecord
	if len(data) > 4<<20 || json.Unmarshal(data, &record, json.RejectUnknownMembers(true)) != nil {
		return record, errShaderRecord
	}
	record.raw = data
	v := &record.Features
	stages := [...]string{"vs", "hs", "ds", "gs", "ps", "cs"}
	if record.Version != 1 || record.ID != id || record.Hash == nil || v.Stage == nil || v.Format == nil ||
		*v.Format > 2 || int(*v.Stage) >= len(stages) || stages[*v.Stage] != stage {
		return record, errShaderRecord
	}
	if (*v.Format == 2) != (api == "Vulkan") || (*v.Format == 2) != (record.Entry != "") ||
		strings.ContainsRune(record.Entry, 0) || len(v.Operations) == 0 ||
		int(v.Samples) > len(v.Operations) || int(v.Discards) > len(v.Operations) ||
		v.Execution != 0 && (stage == "ps" || stage == "vs") ||
		v.TexelAddresses != 0 && stage != "ps" && stage != "vs" ||
		len(v.Uses) > len(v.Resources) ||
		v.ResourcesKnown == nil ||
		v.Inputs == nil ||
		v.Outputs == nil ||
		v.Resources == nil {
		return record, errShaderRecord
	}
	s := v.Semantics
	if (s.Loads != 0) != (s.Coordinates != 0) || int(s.Loads) > len(v.Operations) ||
		s.Branches != 0 && stage != "vs" || s.Predicates != 0 && v.Discards == 0 ||
		s.Outputs != 0 && v.Discards != 0 || s.FamilyOutputs != 0 && (s.Outputs == 0 || stage != "ps") ||
		(s.InputChannels != 0) != (s.Colors != [8]uint64{}) || s.InputChannels != 0 && (s.Outputs == 0 || stage != "ps" || len(v.Resources) != 0) {
		return record, errShaderRecord
	}
	if t := v.Textures; t != nil {
		if t.Unknown>>4 != 0 {
			return record, errShaderRecord
		}
		for i, key := range t.Keys {
			if key != 0 && t.Unknown&(1<<i) != 0 {
				return record, errShaderRecord
			}
		}
	}
	if len(v.Uses) != 0 {
		type binding struct {
			kind        uint8
			space, slot uint32
		}
		declared := make(map[binding]bool, len(v.Resources))
		for _, resource := range v.Resources {
			declared[binding{resource.Kind, resource.Space, resource.Slot}] = true
		}
		for _, use := range v.Uses {
			key := binding{use.Kind, use.Space, use.Binding}
			if !declared[key] || *v.Format != 2 && (use.Kind != 2 || use.Space != 0 || use.Binding != use.Slot) ||
				use.Kind != 2 && (use.Reads != 0 || use.Outputs != 0 || use.Kind != 0 && use.Kind != 3) ||
				int(use.Reads>>16+use.Reads&0xffff) > len(v.Operations) {
				return record, errShaderRecord
			}
			delete(declared, key)
		}
	}
	for i, fields := range [][]ShaderField{v.Inputs, v.Outputs} {
		for _, field := range fields {
			if field.Scalar > 3 || field.Mask > 15 || field.Active&^field.Mask != 0 ||
				field.Mask == 0 && field.Scalar != 0 ||
				field.Interpolation > 7 ||
				field.Interpolation != 0 && (stage != "ps" || i != 0) {
				return record, errShaderRecord
			}
		}
	}
	for _, r := range v.Resources {
		structured := v.Execution != 0 && (r.Kind == 3 || r.Kind == 5)
		if r.Kind > 5 || r.Dimension > 10 || r.ElementType > 3 || r.TextureType > 3 ||
			len(r.Members)+len(r.Matrices) > 0 && (*v.Format != 2 || r.Kind != 0 && !structured) ||
			r.SampleCount != 0 && (*v.Format == 2 || r.Kind != 2 || r.Dimension != 6 && r.Dimension != 7) ||
			(r.Counter || r.Coherent || r.Ordered) && (*v.Format == 2 || r.Kind != 5) ||
			r.Depth && (*v.Format != 2 || r.Kind != 2) ||
			r.TextureType != 0 && r.Kind != 2 && r.Kind != 5 ||
			r.SamplerMode != 0 && r.Kind != 1 {
			return record, errShaderRecord
		}
	}
	return record, nil
}
