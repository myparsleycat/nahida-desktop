package frameanalysis

import (
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
)

var errDuplicate = errors.New("INVALID_LOG: duplicate draw ID")

type parser struct {
	index    *Index
	active   map[string]Binding
	current  *Draw
	prefix   string
	uavStart uint32
	modID    int
}

func hexValue(s string, n int) string {
	if len(s) != n {
		return ""
	}
	if _, err := strconv.ParseUint(s, 16, 64); err != nil {
		return ""
	}
	return strings.Clone(strings.ToLower(s))
}

func shaderStage(s string) bool {
	switch s {
	case "vs", "hs", "ds", "gs", "ps", "cs":
		return true
	}
	return false
}

func validSlot(s string) bool {
	if s == "ib" || s == "oD" || shaderStage(s) {
		return true
	}
	if stage, reg, ok := strings.Cut(s, "-"); ok {
		if !shaderStage(stage) {
			return false
		}
		s = reg
	}
	for _, prefix := range []string{"vb", "cb", "t", "o", "u"} {
		if n, ok := strings.CutPrefix(s, prefix); ok {
			v, err := strconv.ParseUint(n, 10, 10)
			return err == nil && strconv.FormatUint(v, 10) == n
		}
	}
	return false
}

func number(s string) uint32 {
	v, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0
	}
	return uint32(v)
}

func fields(b *Binding, values string) {
	var first, count *uint32
	for token := range strings.FieldsSeq(values) {
		k, v, ok := strings.Cut(token, "=")
		if !ok {
			if w, h, ok := strings.Cut(k, "x"); ok && number(w) > 0 {
				b.Width, b.Height = number(w), number(h)
			}
			continue
		}
		switch k {
		case "view":
			b.view = strings.Clone(v)
		case "first_constant", "num_constants":
			if n, err := strconv.ParseUint(v, 10, 32); err == nil {
				if k == "first_constant" {
					first = new(uint32(n))
				} else {
					count = new(uint32(n))
				}
			}
		case "hash":
			b.Hash = hexValue(v, 8)
		case "orig_hash":
			b.Original = hexValue(v, 8)
		case "hash_contamination":
			b.Contaminated = true
		case "format", "fp_format":
			b.Format = number(v)
		case "mips":
			b.Mips = number(v)
		case "dhash":
			b.DHash = hexValue(v, 16)
		case "fingerprint":
			if len(v) == 131 && strings.HasPrefix(v, "v1:") {
				if _, err := hex.DecodeString(v[3:]); err == nil {
					b.Fingerprint = strings.Clone(strings.ToLower(v))
				}
			}
		case "fp_mip":
			if mip, err := strconv.ParseUint(v, 10, 32); err == nil {
				b.Mip = new(uint32(mip))
			}
		}
	}
	if first != nil && count != nil && *count > 0 {
		b.Constants = &ConstantRange{First: *first, Count: *count}
	}
}

func drawArgs(d *Draw, args string) {
	var names []string
	switch d.Kind {
	case "Dispatch":
		names = []string{"ThreadGroupCountX", "ThreadGroupCountY", "ThreadGroupCountZ"}
	case "Draw":
		names = []string{"VertexCount", "StartVertexLocation"}
	case "DrawIndexed":
		names = []string{"IndexCount", "StartIndexLocation", "BaseVertexLocation"}
	case "DrawInstanced":
		names = []string{"VertexCount", "InstanceCount", "StartVertexLocation", "StartInstanceLocation"}
	case "DrawIndexedInstanced":
		names = []string{
			"IndexCount",
			"InstanceCount",
			"StartIndexLocation",
			"BaseVertexLocation",
			"StartInstanceLocation",
		}
	}
	var groups [3]uint32
	n := 0
	for arg := range strings.SplitSeq(args, ",") {
		key, value, named := strings.Cut(strings.TrimSpace(arg), ":")
		if !named {
			if n >= len(names) {
				break
			}
			key, value = names[n], key
		}
		n++
		if key == "BaseVertexLocation" {
			v, err := strconv.ParseInt(value, 10, 32)
			if err == nil {
				d.BaseVertex = new(int32(v))
			} else if unsigned, err := strconv.ParseUint(value, 10, 32); err == nil {
				d.BaseVertex = new(int32(unsigned))
			}
			continue
		}
		v, err := strconv.ParseUint(value, 10, 32)
		if err != nil {
			continue
		}
		u := uint32(v)
		switch key {
		case "IndexCount", "IndexCountPerInstance":
			d.IndexCount = &u
		case "VertexCount", "VertexCountPerInstance":
			d.VertexCount = &u
		case "StartIndexLocation":
			d.FirstIndex = &u
		case "StartVertexLocation":
			d.FirstVertex = &u
		case "InstanceCount":
			d.Instances = &u
		case "StartInstanceLocation":
			d.FirstInstance = &u
		case "ThreadGroupCountX":
			groups[0] = u
		case "ThreadGroupCountY":
			groups[1] = u
		case "ThreadGroupCountZ":
			groups[2] = u
			d.Groups = groups[:]
		}
	}
}

func (p *parser) line(line string, start, end int64) error {
	if strings.HasPrefix(line, "D3D12:") || strings.HasPrefix(line, "Vulkan:") {
		api, _, _ := strings.Cut(line, ":")
		p.index.API = strings.Clone(api)
		return nil
	}
	if strings.HasPrefix(line, " ") {
		return p.binding(strings.TrimSpace(line))
	}
	p.prefix = ""
	id, body, ok := strings.Cut(line, " ")
	if !ok || len(id) > 18 {
		return nil
	}
	frame, num, hold := strings.Cut(id, ".")
	if !hold {
		frame, num = "1", id
	}
	if number(frame) == 0 || number(num) == 0 {
		return nil
	}
	body, mod := strings.CutPrefix(body, "mod ")
	var section string
	if command, yes := strings.CutPrefix(body, "3DMigoto"); yes {
		parent, hasParent := p.index.byID[id]
		if hasParent {
			key := p.index.Draws[parent].ID
			r, found := p.index.traces[key]
			if !found {
				r.Start = start
			}
			r.End = end
			p.index.traces[key] = r
		}
		prefix, text, found := strings.Cut(strings.TrimSpace(command), "] ")
		if !found || !strings.HasPrefix(prefix, "[") || len(prefix) > 257 {
			return nil
		}
		section = prefix[1:]
		if hasParent {
			d := &p.index.Draws[parent]
			if len(d.Sections) < 16 && !slices.Contains(d.Sections, section) {
				d.Sections = append(d.Sections, strings.Clone(section))
			}
			if strings.Contains(text, "handling = skip") {
				d.Skipped = true
			}
		}
		_, after, arrow := strings.Cut(text, " -> ")
		if arrow {
			text = after
		}
		body = text
		mod = true
	}
	name, args, _ := strings.Cut(body, "(")
	name, _, _ = strings.Cut(name, " ")
	args, _, _ = strings.Cut(args, ")")
	switch name {
	case "Draw",
		"DrawIndexed",
		"DrawAuto",
		"DrawInstanced",
		"DrawIndexedInstanced",
		"DrawIndexedInstancedIndirect",
		"DrawInstancedIndirect",
		"Dispatch",
		"DispatchIndirect":
	default:
		if p.index.API == "D3D11" && !mod {
			p.set(name, args, body)
		}
		return nil
	}
	if section != "" {
		p.modID++
		id += "/mod" + strconv.Itoa(p.modID)
	}
	if len(p.index.Draws) >= 50000 {
		return errLarge
	}
	if _, duplicate := p.index.byID[id]; duplicate {
		return errDuplicate
	}
	d := Draw{
		ID:      strings.Clone(id),
		Number:  number(num),
		Frame:   number(frame),
		Kind:    strings.Clone(name),
		Origin:  "game",
		Skipped: strings.Contains(body, ") skipped") || strings.HasPrefix(body, name+" skipped "),
	}
	if _, list, ok := strings.Cut(body, " list="); ok {
		d.list = strings.Clone(list)
	}
	if mod {
		d.Origin = "mod"
	}
	if section != "" {
		d.Sections = []string{strings.Clone(section)}
	}
	drawArgs(&d, args)
	p.index.multiFrame = p.index.multiFrame || hold
	if p.index.API == "D3D11" && !mod {
		compute := strings.HasPrefix(name, "Dispatch")
		for slot, b := range p.active {
			if compute != strings.HasPrefix(slot, "cs") {
				continue
			}
			if strings.HasPrefix(slot, "cs-u") || strings.HasPrefix(slot, "ps-u") {
				b.Slot = slot[3:]
			}
			b.Draw = d.ID
			d.Bindings = append(d.Bindings, b)
		}
		p.index.count += len(d.Bindings)
		if p.index.count > 150000 {
			return errLarge
		}
	}
	p.index.byID[id] = len(p.index.Draws)
	p.index.Draws = append(p.index.Draws, d)
	p.current = &p.index.Draws[len(p.index.Draws)-1]
	return nil
}

func parseSkinning(values string) *Skinning {
	var skin Skinning
	for token := range strings.FieldsSeq(values) {
		key, value, _ := strings.Cut(token, "=")
		switch key {
		case "vertex_count":
			skin.VertexCount = number(value)
		case "vertex_stride":
			skin.VertexStride = number(value)
		case "virtual_vlr_hash":
			skin.VirtualVLRHash = hexValue(value, 8)
		case "virtual_blend_hash":
			skin.VirtualBlendHash = hexValue(value, 8)
		case "virtual_position_hash":
			skin.VirtualPositionHash = hexValue(value, 8)
		case "original_position_hash":
			skin.OriginalPositionHash = hexValue(value, 8)
		}
	}
	if skin.VertexCount == 0 || skin.VertexStride == 0 {
		return nil
	}
	return &skin
}

func (p *parser) binding(line string) error {
	token, values, _ := strings.Cut(line, " ")
	if p.index.API != "D3D11" {
		if p.current == nil {
			return nil
		}
		if token == "skinning" && p.index.API == "D3D12" && p.current.Kind == "Dispatch" && p.current.Origin == "game" {
			p.current.Skinning = parseSkinning(values)
			return nil
		}
		slot, hash, _ := strings.Cut(token, "=")
		if !validSlot(slot) {
			return nil
		}
		if shaderStage(slot) {
			for part := range strings.SplitSeq(token, "-") {
				stage, v, _ := strings.Cut(part, "=")
				if h := hexValue(v, 16); shaderStage(stage) && h != "" {
					p.current.bind(Binding{Slot: strings.Clone(stage), Hash: h})
				}
			}
		} else {
			b := Binding{Slot: strings.Clone(slot), Hash: hexValue(hash, 8)}
			fields(&b, values)
			p.current.bind(b)
		}
		p.index.count++
		if p.index.count > 150000 || len(p.current.Bindings) > 1024 {
			return errLarge
		}
		return nil
	}
	if p.prefix == "" || !strings.HasSuffix(token, ":") {
		return nil
	}
	n := strings.TrimSuffix(token, ":")
	slot := p.prefix + n
	if p.prefix == "o" && n != "D" && number(n) >= p.uavStart {
		slot = "ps-u" + n
	}
	if validSlot(slot) {
		b := Binding{Slot: slot}
		fields(&b, values)
		p.active[slot] = b
	}
	return nil
}

func (p *parser) set(name, args, line string) {
	if name == "ClearState" {
		clear(p.active)
		return
	}
	if name == "IASetIndexBuffer" ||
		len(name) == 11 && shaderStage(strings.ToLower(name[:2])) && name[2:] == "SetShader" {
		slot := "ib"
		if name != "IASetIndexBuffer" {
			slot = strings.ToLower(name[:2])
		}
		delete(p.active, slot)
		b := Binding{Slot: slot}
		fields(&b, line)
		if b.Hash == "" && slot != "ib" {
			_, value, found := strings.Cut(line, ") hash=")
			if found {
				b.Hash = hexValue(value, 16)
			}
		}
		if b.Hash != "" {
			p.active[slot] = b
		}
		return
	}
	if !strings.Contains(name, "Set") {
		return
	}
	var start, count, uavStart, uavCount uint32
	for arg := range strings.SplitSeq(args, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(arg), ":")
		switch k {
		case "StartSlot":
			start = number(v)
		case "NumBuffers", "NumViews", "NumUAVs":
			if k == "NumUAVs" && strings.HasPrefix(name, "OM") {
				uavCount = number(v)
			} else {
				count = number(v)
			}
		case "UAVStartSlot":
			uavStart = number(v)
		}
	}
	switch name {
	case "IASetVertexBuffers":
		p.prefix = "vb"
	case "OMSetRenderTargets", "OMSetRenderTargetsAndUnorderedAccessViews":
		p.prefix = "o"
		p.uavStart = ^uint32(0)
		if !strings.Contains(args, "NumRTVs:-1") {
			for slot := range p.active {
				if strings.HasPrefix(slot, "o") {
					delete(p.active, slot)
				}
			}
		}
		if uavCount == 0 {
			return
		}
		p.uavStart = uavStart
		for i := range min(uavCount, 1024) {
			delete(p.active, "ps-u"+strconv.Itoa(int(uavStart+i)))
		}
		return
	default:
		if len(name) < 3 {
			return
		}
		stage := strings.ToLower(name[:2])
		if !shaderStage(stage) {
			return
		}
		switch name[2:] {
		case "SetConstantBuffers", "SetConstantBuffers1":
			p.prefix = stage + "-cb"
		case "SetShaderResources":
			p.prefix = stage + "-t"
		case "SetUnorderedAccessViews":
			p.prefix = stage + "-u"
		default:
			return
		}
	}
	for i := range min(count, 1024) {
		delete(p.active, p.prefix+strconv.Itoa(int(start+i)))
	}
}
