package modelviewer

import (
	"encoding/binary"
	"slices"
	"strconv"
	"strings"
)

// GeneratedTexture describes a selected material input. Only the active page is
// expanded, when the renderer needs to upload it on a specific device.
type GeneratedTexture struct {
	Key                   string
	Width, Height, Format uint32
	Source                *DDS
	tiles                 *materialTiles
	operations            int
	Filter                string
	Inputs                []MaterialInput
	Samplers              []uint32
	Fallback              *GeneratedTexture
}

type MaterialInput struct {
	Slot    uint32
	Texture *GeneratedTexture
}

type materialTiles struct {
	atlas, layout *DDS
	page, size    uint32
}

func (t *GeneratedTexture) Pixels() *DDS {
	if t.tiles == nil {
		return t.Source
	}
	a, m := t.tiles.atlas, t.tiles.layout
	size := t.tiles.size
	cols := a.Width / size
	rows := t.Height / size
	unit, bytes := uint32(4), uint32(ddsBlockBytes(a.Format))
	if a.Format == 61 {
		unit, bytes = 1, 1
	}
	span := size / unit * bytes
	pitch := t.Width / unit * bytes
	pixels := make([]byte, int(pitch)*int(t.Height/unit))
	for y := range rows {
		line := m.Mips[0][(t.tiles.page*rows+y)*m.Pitches[0]:]
		for x := range m.Width {
			id := binary.LittleEndian.Uint32(line[x*4:])
			if id >= cols*(a.Height/size) {
				return nil
			}
			src := (id/cols)*(size/unit)*a.Pitches[0] + (id%cols)*span
			dst := y*(size/unit)*pitch + x*span
			for range size / unit {
				copy(pixels[dst:dst+span], a.Mips[0][src:src+span])
				src += a.Pitches[0]
				dst += pitch
			}
		}
	}
	return &DDS{Format: a.Format, Width: t.Width, Height: t.Height, Mips: [][]byte{pixels}, Pitches: []uint32{pitch}}
}

type tileLookup struct {
	atlas, layout        int
	shift, columns, rows int
	constant             int
	parameter            string
}

func (lookup tileLookup) selectPage(
	target materialTarget,
	inputs map[int]*GeneratedTexture,
	vars map[string]any,
) *GeneratedTexture {
	a, m := inputs[lookup.atlas], inputs[lookup.layout]
	if a == nil || m == nil || a.Source == nil || m.Source == nil || m.Format != 42 {
		return nil
	}
	switch a.Format {
	case 61:
		if target.format != 61 {
			return nil
		}
	case 71, 72, 74, 75, 77, 78, 98, 99:
		if target.format != 28 && target.format != 29 {
			return nil
		}
	default:
		return nil
	}
	size := uint32(1) << lookup.shift
	if size < 4 || size > target.width || a.Width != size<<lookup.columns || a.Height%size != 0 ||
		m.Width*size != target.width || target.height != size<<lookup.rows || m.Height%(1<<lookup.rows) != 0 {
		return nil
	}
	page := lookup.constant
	if lookup.parameter != "" {
		value, ok := vars[lookup.parameter]
		if !ok {
			return nil
		}
		n, err := modelViewerNumber(value)
		if err != nil || n < 0 || n >= float64(m.Height) {
			return nil
		}
		page = int(n + 0.5)
	}
	if page < 0 || page >= int(m.Height>>lookup.rows) {
		return nil
	}
	return &GeneratedTexture{
		Key:    materialKey(a.Key, m.Key, strconv.Itoa(page), strconv.Itoa(int(target.height))),
		Width:  target.width,
		Height: target.height,
		Format: a.Format,
		tiles:  &materialTiles{a.Source, m.Source, uint32(page), size},
	}
}

type tileFunction struct {
	x, y string
	body []string
}

// A repeated placeholder must match the same token in every occurrence.
func tileMatch(tokens []string, pattern string) map[string]string {
	parts := strings.Fields(pattern)
	if len(tokens) != len(parts) {
		return nil
	}
	fields := make(map[string]string)
	for i, part := range parts {
		if key, field := strings.CutPrefix(part, "$"); field {
			if prev, ok := fields[key]; ok && prev != tokens[i] {
				return nil
			}
			fields[key] = tokens[i]
		} else if tokens[i] != part {
			return nil
		}
	}
	return fields
}

// Tile shaders are straight-line programs. Inline their two-argument lookup
// helpers before matching the address calculation of each returned field.
func materialTileLookup(tokens []string, textures []materialSlot, params string, output int) (tileLookup, bool) {
	var empty tileLookup
	var field string
	semantic := "SV_Target" + strconv.Itoa(output)
	functions := make(map[string]tileFunction)
	for len(tokens) > 0 {
		start := slices.Index(tokens, "{")
		if start < 0 {
			return empty, false
		}
		head := tokens[:start]
		for i := len(head) - 1; i >= 0; i-- {
			if head[i] == ";" {
				head = head[i+1:]
				break
			}
		}
		tokens = tokens[start+1:]
		end := slices.Index(tokens, "}")
		if end < 0 {
			return empty, false
		}
		body := tokens[:end]
		tokens = tokens[end+1:]
		if len(head) == 2 && head[0] == "struct" {
			for j := 2; j+1 < len(body); j++ {
				if body[j] == ":" && body[j+1] == semantic {
					field = body[j-1]
				}
			}
			continue
		}
		if sig := tileMatch(head, "$type main ( float4 $position : SV_Position ) : "+semantic); sig != nil {
			return tileMain(body, sig["position"], "", params, textures, functions)
		}
		if sig := tileMatch(head, "$type main ( float4 $position : SV_Position )"); sig != nil && field != "" {
			return tileMain(body, sig["position"], field, params, textures, functions)
		}
		sig := tileMatch(head, "$type $name ( uint2 $pixel , uint $id )")
		if sig == nil || functions[sig["name"]].body != nil {
			return empty, false
		}
		functions[sig["name"]] = tileFunction{sig["pixel"], sig["id"], body}
	}
	return empty, false
}

func tileMain(
	body []string,
	position, field, params string,
	textures []materialSlot,
	functions map[string]tileFunction,
) (tileLookup, bool) {
	var lookup tileLookup
	locals := map[string][]string{position: {"@position"}}
	var result []string
	var output string
	returned := false
	budget := 8192
	for len(body) > 0 {
		end := slices.Index(body, ";")
		if end < 2 {
			return lookup, false
		}
		stmt := body[:end]
		body = body[end+1:]
		if stmt[0] == "const" {
			stmt = stmt[1:]
		}
		switch {
		case stmt[0] == "return":
			if len(body) != 0 {
				return lookup, false
			}
			returned = true
			if field == "" {
				result = tileExpand(stmt[1:], locals, functions, 0, &budget)
			} else if len(stmt) != 2 || stmt[1] != output {
				return lookup, false
			}
		case len(stmt) == 2 && field != "":
			output = stmt[1]
		case len(stmt) > 4 && stmt[1] == "." && stmt[3] == "=":
			if stmt[0] != output {
				return lookup, false
			}
			if stmt[2] == field {
				if result != nil {
					return lookup, false
				}
				result = tileExpand(stmt[4:], locals, functions, 0, &budget)
			}
		case len(stmt) > 3 && stmt[2] == "=":
			value := stmt[3:]
			if args := tileMatch(
				value,
				"uint2 ( $input . Load ( int2 ( $reg , 0 ) ) . $pair + 0.5 )",
			); args != nil && args["input"] == params &&
				stmt[0] == "uint2" {
				reg, swizzle := args["reg"], args["pair"]
				if _, err := strconv.ParseUint(
					reg,
					10,
					8,
				); err != nil || len(swizzle) != 2 ||
					strings.Trim(swizzle, "xyzw") != "" {
					return lookup, false
				}
				for j, c := range "xy" {
					locals[stmt[1]+"."+string(c)] = []string{"@" + string(swizzle[j]) + reg}
				}
			} else {
				v := tileExpand(value, locals, functions, 0, &budget)
				if len(v) == 0 {
					return lookup, false
				}
				locals[stmt[1]] = v
			}
		default:
			return lookup, false
		}
	}
	if !returned {
		return lookup, false
	}
	// The exact same layout fetch supplies both coordinates. The address
	// masks, tile shifts and page stride must agree with the DDS dimensions.
	const fetch = "$grid . Load ( uint3 ( @p . x >> $shift , ( @p . y >> $shift ) + ( $page << $rows ) , 0 ) )"
	const address = "$atlas . Load ( uint3 ( ( uint2 ( " + fetch + " & $columnMask , " + fetch +
		" >> $columns ) << $shift ) | ( @p & $pixelMask ) , 0 ) )"
	args := tileMatch(result, address)
	if args == nil {
		return lookup, false
	}
	shift, e1 := strconv.ParseUint(args["shift"], 10, 4)
	columns, e2 := strconv.ParseUint(args["columns"], 10, 4)
	rows, e3 := strconv.ParseUint(args["rows"], 10, 4)
	if e1 != nil || e2 != nil || e3 != nil || shift < 2 || shift > 12 || rows+shift > 14 || columns+shift > 14 ||
		args["columnMask"] != strconv.Itoa(1<<columns-1) || args["pixelMask"] != strconv.Itoa(1<<shift-1) {
		return lookup, false
	}
	lookup.shift, lookup.columns, lookup.rows = int(shift), int(columns), int(rows)
	page := args["page"]
	lookup.atlas, lookup.layout = -1, -1
	for _, tex := range textures {
		if tex.name == args["grid"] && tex.kind == "uint" {
			lookup.layout = tex.slot
		}
		if tex.name == args["atlas"] && (tex.kind == "float4" || tex.kind == "float") {
			lookup.atlas = tex.slot
		}
	}
	if strings.HasPrefix(page, "@") && len(page) > 2 && strings.IndexByte("xyzw", page[1]) >= 0 {
		lookup.parameter = page[1:]
	} else {
		n, err := strconv.ParseUint(page, 10, 16)
		if err != nil {
			return lookup, false
		}
		lookup.constant = int(n)
	}
	return lookup, lookup.atlas >= 0 && lookup.layout >= 0
}

func tileExpand(
	expr []string,
	locals map[string][]string,
	functions map[string]tileFunction,
	depth int,
	budget *int,
) []string {
	*budget -= len(expr)
	if depth > 5 || *budget < 0 {
		return nil
	}
	var result []string
	for i := 0; i < len(expr); i++ {
		if len(result) > 128 {
			return nil
		}
		t := expr[i]
		switch {
		case i+2 < len(expr) && expr[i+1] == "." && locals[t+"."+expr[i+2]] != nil:
			result = append(result, locals[t+"."+expr[i+2]]...)
			i += 2
		case locals[t] != nil:
			result = append(result, locals[t]...)
		case functions[t].body != nil:
			f := functions[t]
			if i+1 >= len(expr) || expr[i+1] != "(" {
				return nil
			}
			level, sep, end := 0, -1, -1
			for j := i + 2; j < len(expr); j++ {
				switch expr[j] {
				case "(":
					level++
				case ")":
					level--
				case ",":
					if level == 0 {
						sep = j
					}
				}
				if level < 0 {
					end = j
					break
				}
			}
			if sep < 0 || end < 0 {
				return nil
			}
			x := tileExpand(expr[i+2:sep], locals, functions, depth+1, budget)
			y := tileExpand(expr[sep+1:end], locals, functions, depth+1, budget)
			if len(x) == 0 || len(y) == 0 {
				return nil
			}
			vars := map[string][]string{f.x: x, f.y: y}
			b := f.body
			if len(b) > 4 && b[0] == "uint" && b[2] == "=" {
				stop := slices.Index(b, ";")
				if stop < 4 {
					return nil
				}
				vars[b[1]] = tileExpand(b[3:stop], vars, functions, depth+1, budget)
				if len(vars[b[1]]) == 0 {
					return nil
				}
				b = b[stop+1:]
			}
			if len(b) < 3 || b[0] != "return" || b[len(b)-1] != ";" {
				return nil
			}
			v := tileExpand(b[1:len(b)-1], vars, functions, depth+1, budget)
			if len(v) == 0 {
				return nil
			}
			result = append(result, v...)
			i = end
		case t == "u" && i > 0 && expr[i-1][0] >= '0' && expr[i-1][0] <= '9':
		default:
			result = append(result, t)
		}
	}
	if slices.Equal(result, []string{"uint2", "(", "@position", ".", "xy", ")"}) {
		return []string{"@p"}
	}
	return result
}
