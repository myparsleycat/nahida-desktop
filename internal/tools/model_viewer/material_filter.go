package modelviewer

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"slices"
	"strconv"
	"strings"
	"text/scanner"
)

type materialSlot struct {
	name, kind string
	slot       int
}

type materialTarget struct {
	name                  string
	width, height, format uint32
	lookup                *tileLookup
	filter                string
}

type materialShader struct {
	inputs     []materialSlot
	samplers   []uint32
	targets    []materialTarget
	registers  []int
	components map[int]uint8
}

func materialKey(parts ...string) string {
	h := sha256.New()
	for _, s := range parts {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return "generated::" + hex.EncodeToString(h.Sum(nil))
}

func (s *materialShader) render(
	target materialTarget,
	inputs map[int]*GeneratedTexture,
	vars map[string]any,
) *GeneratedTexture {
	if target.lookup != nil {
		return target.lookup.selectPage(target, inputs, vars)
	}
	if target.filter == "" {
		return nil
	}
	t := &GeneratedTexture{Width: target.width, Height: target.height, Format: target.format, Samplers: s.samplers}
	var src strings.Builder
	for _, reg := range s.registers {
		suffix := strconv.Itoa(reg)
		src.WriteString("static const float4 viewerParam" + suffix + "=float4(")
		for i, c := range "xyzw" {
			if i > 0 {
				src.WriteByte(',')
			}
			var n float64
			if s.components[reg]&(1<<i) != 0 {
				value, err := modelViewerNumber(vars[string(c)+suffix])
				if err != nil {
					return nil
				}
				n = value
			}
			if math.Abs(n) > math.MaxFloat32 || math.IsNaN(n) {
				return nil
			}
			src.WriteString(strconv.FormatFloat(n, 'e', -1, 32))
		}
		src.WriteString(");\n")
	}
	t.Filter = src.String() + target.filter
	keys := []string{
		t.Filter,
		target.name,
		strconv.Itoa(int(t.Width)),
		strconv.Itoa(int(t.Height)),
		strconv.Itoa(int(t.Format)),
	}
	matches := 0
	for _, slot := range s.inputs {
		input := inputs[slot.slot]
		if input == nil {
			return nil
		}
		t.operations += input.operations + 1
		if t.operations > 24 {
			return nil
		}
		if input.Width == target.width && input.Height == target.height && slot.kind == "float4" &&
			target.format != 61 {
			t.Fallback = input
			matches++
		}
		t.Inputs = append(t.Inputs, MaterialInput{uint32(slot.slot), input})
		keys = append(keys, input.Key)
	}
	if matches != 1 {
		t.Fallback = nil
	}
	t.Key = materialKey(keys...)
	return t
}

func materialTokens(src string) []string {
	var lex scanner.Scanner
	lex.Init(strings.NewReader(src))
	lex.Mode = scanner.ScanIdents | scanner.ScanInts | scanner.ScanFloats | scanner.ScanComments | scanner.SkipComments
	lex.Error = func(*scanner.Scanner, string) {}
	var tokens []string
	for k := lex.Scan(); k != scanner.EOF; k = lex.Scan() {
		if len(tokens) >= 4096 || lex.ErrorCount != 0 {
			return nil
		}
		value := lex.TokenText()
		if len(value) > 96 || k >= 0 && !strings.ContainsRune(".,(){}[]:;+-*/<>=!&|?", k) {
			return nil
		}
		if k >= 0 && len(tokens) > 0 &&
			slices.Contains(
				[]string{"<=", ">=", "==", "!=", "&&", "||", "+=", "-=", "*=", "/=", "++", "<<", ">>"},
				tokens[len(tokens)-1]+value,
			) {
			tokens[len(tokens)-1] += value
		} else {
			tokens = append(tokens, value)
		}
	}
	if lex.ErrorCount != 0 {
		return nil
	}
	return tokens
}

func parseMaterialShader(src string, targets []materialTarget) *materialShader {
	tokens := materialTokens(src)
	if len(tokens) == 0 || len(targets) == 0 {
		return nil
	}
	s := &materialShader{targets: slices.Clone(targets), components: make(map[int]uint8)}
	targets = s.targets
	used := make(map[string]bool)
	var params string
	tiled := false
	var body []string
	for i := 0; i < len(tokens); {
		kind := tokens[i]
		if kind != "Texture2D" && kind != "Texture1D" && kind != "SamplerState" {
			body = append(body, kind)
			i++
			continue
		}
		j := i + 1
		typ := ""
		if kind != "SamplerState" {
			if j+3 >= len(tokens) || tokens[j] != "<" || tokens[j+2] != ">" {
				return nil
			}
			typ = tokens[j+1]
			j += 3
		}
		if j+7 > len(tokens) || !slices.Equal(tokens[j+1:j+4], []string{":", "register", "("}) || tokens[j+5] != ")" ||
			tokens[j+6] != ";" {
			return nil
		}
		name, reg := tokens[j], tokens[j+4]
		if len(reg) < 2 || !isMaterialIdentifier(name) || used[name] || used[reg] || name == reg {
			return nil
		}
		used[name], used[reg] = true, true
		slot, err := strconv.ParseUint(reg[1:], 10, 7)
		if err != nil || strconv.Itoa(int(slot)) != reg[1:] {
			return nil
		}
		switch {
		case kind == "SamplerState" && reg[0] == 's' && slot < 16:
			s.samplers = append(s.samplers, uint32(slot))
		case kind == "Texture1D" && reg[0] == 't' && typ == "float4" && params == "":
			params = name
		case kind == "Texture2D" && reg[0] == 't' && slices.Contains([]string{"float", "float2", "float4", "uint"}, typ):
			s.inputs = append(s.inputs, materialSlot{name, typ, int(slot)})
			tiled = tiled || typ == "uint"
		default:
			return nil
		}
		if kind != "Texture1D" {
			body = append(body, tokens[i:j+7]...)
		}
		i = j + 7
	}
	if len(s.inputs) == 0 || len(s.inputs) > 8 || !slices.Contains(body, "SV_Position") ||
		!slices.Contains(body, "SV_Target0") {
		return nil
	}
	supported := false
	for i := range targets {
		if !slices.Contains(body, "SV_Target"+strconv.Itoa(i)) {
			continue
		}
		if tiled {
			if l, ok := materialTileLookup(tokens, s.inputs, params, i); ok {
				targets[i].lookup = &l
				supported = true
			}
		} else {
			targets[i].filter = s.pixelFilter(body, params, i)
			supported = supported || targets[i].filter != ""
		}
	}
	if !supported {
		return nil
	}
	return s
}

// Emit only a bounded texture filter. Resource declarations have already been
// checked. No includes, external constants, storage writes or dynamic loops.
func (s *materialShader) pixelFilter(tokens []string, params string, output int) string {
	var out []string
	depth, calls := 0, 0
	var function string
	cost := make(map[string]int)
	var work int
	var counters []string
	iterations := 1
	functions := strings.Fields(
		"if register float float2 float3 float4 int int2 int3 int4 abs min max saturate lerp dot exp pow smoothstep any all ddx ddy Load SampleLevel",
	)
	intrinsics := len(functions)
	types := strings.Fields("float float2 float3 float4 int int2 int3 int4 bool void")
	words := strings.Fields(
		"main Texture2D SamplerState SV_Position SV_Target0 SV_Target1 out true false branch unroll for return const else",
	)
	aliases := make(map[string]string)
	for _, input := range s.inputs {
		aliases[input.name] = "viewerSource" + strconv.Itoa(input.slot)
		words = append(words, "t"+strconv.Itoa(input.slot))
	}
	for _, slot := range s.samplers {
		words = append(words, "s"+strconv.Itoa(int(slot)))
	}
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == params {
			if i+11 > len(tokens) || !slices.Equal(tokens[i+1:i+5], []string{".", "Load", "(", "int2"}) ||
				tokens[i+5] != "(" ||
				!slices.Equal(tokens[i+7:i+11], []string{",", "0", ")", ")"}) {
				return ""
			}
			n, err := strconv.ParseUint(tokens[i+6], 10, 8)
			if err != nil {
				return ""
			}
			if !slices.Contains(s.registers, int(n)) {
				s.registers = append(s.registers, int(n))
			}
			mask := uint8(15)
			if i+12 < len(tokens) && tokens[i+11] == "." {
				mask = 0
				for _, c := range tokens[i+12] {
					component := strings.IndexRune("xyzwrgba", c)
					if component < 0 {
						return ""
					}
					mask |= 1 << (component % 4)
				}
			}
			s.components[int(n)] |= mask
			out = append(out, "viewerParam"+strconv.Itoa(int(n)))
			i += 10
			continue
		}
		switch tok {
		case "{":
			depth++
		case "}":
			depth--
			if depth == 0 {
				if function == "" {
					return ""
				}
				cost[function] = work
				function = ""
				work = 0
			}
		case "[":
			if i+2 >= len(tokens) || tokens[i+2] != "]" || tokens[i+1] != "branch" && tokens[i+1] != "unroll" {
				return ""
			}
		case "for":
			if i < 3 || tokens[i-2] != "unroll" || i+14 > len(tokens) || len(counters) >= 2 {
				return ""
			}
			v := tokens[i+3]
			limit, err := strconv.ParseUint(tokens[i+9], 10, 5)
			if err != nil || limit == 0 || limit > 16 || iterations*int(limit) > 16 || slices.Contains(counters, v) {
				return ""
			}
			counters = append(counters, v)
			iterations *= int(limit)
			if !slices.Equal(
				tokens[i:i+14],
				[]string{"for", "(", "int", v, "=", "0", ";", v, "<", tokens[i+9], ";", v, "++", ")"},
			) {
				return ""
			}
			if i+15 >= len(tokens) {
				return ""
			}
			// The only loop body is an accumulation over fixed sample offsets.
			if tokens[i+14] == "[" {
				if i+18 > len(tokens) || !slices.Equal(tokens[i+14:i+18], []string{"[", "unroll", "]", "for"}) {
					return ""
				}
			} else {
				if tokens[i+15] != "+=" || slices.Contains(counters, tokens[i+14]) {
					return ""
				}
				end := slices.Index(tokens[i+16:], ";")
				if end < 0 || end > 96 {
					return ""
				}
				for _, op := range tokens[i+16 : i+16+end] {
					if strings.ContainsAny(op, "{}[]=") || op == "++" || op == "for" {
						return ""
					}
				}
			}
		case "out":
			if function != "main" {
				return ""
			}
		case "while",
			"do",
			"discard",
			"switch",
			"asm",
			"cbuffer",
			"tbuffer",
			"struct",
			"class",
			"namespace",
			"groupshared",
			"shared",
			"static",
			"extern":
			return ""
		case ":":
			if i+1 >= len(tokens) {
				return ""
			}
			if strings.HasPrefix(strings.ToUpper(tokens[i+1]), "SV_") &&
				!slices.Contains([]string{"SV_Position", "SV_Target0", "SV_Target1"}, tokens[i+1]) {
				return ""
			}
		case "(":
			if i > 0 && isMaterialIdentifier(tokens[i-1]) {
				name := tokens[i-1]
				if depth == 0 && i >= 2 &&
					slices.Contains([]string{"float", "float2", "float3", "float4", "void"}, tokens[i-2]) {
					if function != "" || slices.Contains(functions, name) {
						return ""
					}
					function = name
					functions = append(functions, name)
				} else if name != "for" && name != "return" &&
					!slices.Contains(functions, name) {
					return ""
				} else if name == function {
					return ""
				} else {
					work += cost[name]
				}
				calls++
			}
		}
		work++
		if depth < 0 || depth > 12 || calls > 256 || work > 8192 {
			return ""
		}
		if isMaterialIdentifier(tok) {
			switch {
			case i > 0 && tokens[i-1] == "." && (tok == "Load" || tok == "SampleLevel" || len(tok) <= 4 && strings.Trim(tok, "rgbaxyzw") == ""):
			case slices.Contains(words, tok) || slices.Contains(types, tok) || slices.Contains(functions[:intrinsics], tok):
			case aliases[tok] != "":
				tok = aliases[tok]
			case i > 0 && (slices.Contains(types, tokens[i-1]) || tokens[i-1] == "SamplerState" || tokens[i-1] == "," && i+1 < len(tokens) && tokens[i+1] == "="):
				aliases[tok] = "viewerLocal" + strconv.Itoa(len(aliases))
				tok = aliases[tok]
			default:
				return ""
			}
		}
		if output == 1 {
			switch tok {
			case "SV_Target0":
				tok = "SV_Target1"
			case "SV_Target1":
				tok = "SV_Target0"
			}
		}
		out = append(out, tok)
	}
	if depth != 0 || !slices.Contains(functions, "main") {
		return ""
	}
	return strings.Join(out, " ")
}

func isMaterialIdentifier(token string) bool {
	return token != "" && (token[0] == '_' || token[0] >= 'a' && token[0] <= 'z' || token[0] >= 'A' && token[0] <= 'Z')
}
