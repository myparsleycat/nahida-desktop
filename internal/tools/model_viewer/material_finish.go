package modelviewer

import (
	"path/filepath"

	"strconv"
	"strings"
	"text/scanner"
)

type MaterialFinish struct {
	Mask                              string
	Threshold, Sheen, Coating, Fabric float32
}

type materialFinish struct {
	coverage, material, draw string
	threshold                float32
	coating, fabric          string
}

// A second additive draw can be approximated only if the shader tests both
// coverage and the active material ID. Follow the sampled values to their
// discard/step tests, and the two sides of any material-dependent control.
func readMaterialFinish(scan modelViewerGeometryScan, folder, path string) (materialFinish, bool) {
	var f materialFinish
	src, ok := readModelViewerComputeShader(scan.paths.source, folder, scan.iniDir, path)
	if !ok {
		return f, false
	}
	code := strings.TrimSpace(modelViewerShaderCommentRE.ReplaceAllString(src, ""))
	if tail, include := strings.CutPrefix(code, "#include"); include {
		file, err := strconv.Unquote(strings.TrimSpace(tail))
		if err != nil {
			return f, false
		}
		src, ok = readModelViewerComputeShader(
			scan.paths.source,
			folder,
			filepath.Join(scan.iniDir, filepath.Dir(path)),
			file,
		)
		if !ok {
			return f, false
		}
	}
	var lex scanner.Scanner
	lex.Init(strings.NewReader(src))
	lex.Error = func(*scanner.Scanner, string) {}
	var tokens []string
	for lex.Scan() != scanner.EOF {
		if len(tokens) > 16384 {
			return f, false
		}
		tokens = append(tokens, lex.TokenText())
	}
	slots := make(map[string]string)
	samples := make(map[string]string)
	params := make(map[string]string)
	var inverse string
	var coverage, threshold float64
	if lex.ErrorCount != 0 {
		return f, false
	}
	for i := 0; i+6 < len(tokens); i++ {
		t := tokens[i:]
		if len(t) >= 11 && t[0] == "Texture2D" && t[2] == "float" && t[6] == "register" &&
			strings.HasPrefix(t[8], "t") {
			slots[t[4]] = "ps" + t[8]
		}
		if t[1] == "=" && t[3] == "." && t[4] == "SampleLevel" {
			samples[t[0]] = slots[t[2]]
		}
		if len(t) >= 9 && t[1] == "=" && t[3] == "." && t[4] == "Load" && t[6] == "int2" {
			params[t[0]] = t[8]
		}
		if t[0] == "if" && t[1] == "(" && t[3] == "<" && samples[t[2]] != "" {
			n, err := strconv.ParseFloat(t[4], 32)
			if err != nil || n <= 0 || n > 1 {
				continue
			}
			// Match the discard controlled by this sample, including nested conditions.
			depth := 1
			end := 5
			for end < len(t) && depth > 0 {
				switch t[end] {
				case "(":
					depth++
				case ")":
					depth--
				}
				end++
			}
			if end < len(t) && t[end] == "discard" {
				coverage = n
				f.coverage = samples[t[2]]
			}
		}
		if t[0] == "step" && t[1] == "(" && t[3] == "," {
			slot := samples[t[4]]
			if t[5] == "." && t[6] == "SampleLevel" {
				slot = slots[t[4]]
			}
			if slot == "" {
				continue
			}
			threshold, _ = strconv.ParseFloat(t[2], 32)
			f.material = slot
			if i >= 4 && tokens[i-1] == "-" && tokens[i-3] == "=" {
				inverse = tokens[i-4]
			}
		}
		if len(t) >= 11 && inverse != "" && t[0] == "lerp" && t[3] == "." && t[7] == "." && t[10] == inverse &&
			params[t[2]] != "" &&
			t[2] == t[6] {
			f.coating = t[4] + params[t[2]]
			f.fabric = t[8] + params[t[6]]
		}
	}
	f.threshold = float32(threshold)
	return f, coverage > 0 && threshold == coverage && f.coverage != f.material && (inverse == "" || f.fabric != "")
}

func (r *materialRun) finish(f materialFinish) {
	mask, material := r.bindings[f.coverage], r.bindings[f.material]
	if mask == nil || material == nil || mask.Format != 61 || material.Format != 61 {
		return
	}
	d, ok := parseModelViewerDrawIndexed("drawindexed", f.draw, r.vars, nil)
	if !ok {
		return
	}
	for _, i := range r.draws[materialDraw{r.root, r.ib, d.IndexCount, d.StartIndex, d.BaseVertex}] {
		state := &r.states[i]
		if state.MaterialMapKey != material.Key {
			continue
		}
		effect := &state.Finish
		coating, fabric := modelViewerAsFloat(r.vars[f.coating]) > 0, modelViewerAsFloat(r.vars[f.fabric]) > 0
		if f.fabric != "" && !coating && !fabric {
			continue
		}
		if effect.Mask == "" {
			effect.Mask = mask.Key
			effect.Threshold = f.threshold
			state.Generated = append(state.Generated, mask)
		}
		if effect.Mask != mask.Key {
			continue
		}
		if f.fabric == "" {
			effect.Sheen = .055
			continue
		}
		if coating {
			effect.Coating = .12
		}
		if fabric {
			effect.Fabric = .085
		}
	}
}
