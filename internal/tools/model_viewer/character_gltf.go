package modelviewer

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
)

// characterGLTF holds the parts of the character GLB files written by scripts/import-character-motion.mjs and
// scripts/import-character-original.mjs that the viewer reads.
type characterGLTF struct {
	Extras struct {
		Format    int                     `json:"format"`
		FPS       float64                 `json:"fps"`
		Game      string                  `json:"game"`
		Character string                  `json:"character"`
		Embedded  map[string]int          `json:"embedded"`
		Emitters  map[int]particleEmitter `json:"emitters"`
		Clips     []struct {
			Name  string `json:"name"`
			Group string `json:"group"`
			Mode  string `json:"mode"`
			// LoopFrom is the second a clip that plays once repeats from after its last frame.
			LoopFrom *float64 `json:"loopFrom"`
			// Segments split a Zenless clip into its start, loop and end parts, in seconds.
			Segments []struct {
				Part string  `json:"part"`
				From float64 `json:"from"`
				To   float64 `json:"to"`
			} `json:"segments"`
		} `json:"clips"`
	} `json:"extras"`
	Nodes []struct {
		Name        string       `json:"name"`
		Translation *[3]float64  `json:"translation"`
		Rotation    *[4]float64  `json:"rotation"`
		Scale       *[3]float64  `json:"scale"`
		Matrix      *[16]float64 `json:"matrix"`
		Children    []int        `json:"children"`
		Mesh        *int         `json:"mesh"`
		Skin        *int         `json:"skin"`
		Extras      struct {
			Attach string                `json:"attach"`
			Moves  map[string]propWindow `json:"moves"`
			Effect *struct {
				Clips map[string]int `json:"clips"`
			} `json:"effect"`
			// Morph names the mesh whose shape keys the node's weight channels drive, and those keys in order.
			Morph *struct {
				Mesh    string   `json:"mesh"`
				Targets []string `json:"targets"`
			} `json:"morph"`
		} `json:"extras"`
	} `json:"nodes"`
	Meshes []struct {
		Name       string `json:"name"`
		Primitives []struct {
			Attributes map[string]int   `json:"attributes"`
			Indices    *int             `json:"indices"`
			Material   *int             `json:"material"`
			Targets    []map[string]int `json:"targets"`
			Extras     struct {
				Role string `json:"role"`
			} `json:"extras"`
		} `json:"primitives"`
		// Weights holds the default weight of each shape key.
		Weights []float32 `json:"weights"`
		Extras  struct {
			TargetNames []string `json:"targetNames"`
			// Blink lists the shape keys that close the eyes.
			Blink []string `json:"blink"`
		} `json:"extras"`
	} `json:"meshes"`
	Materials []struct {
		Name   string `json:"name"`
		Extras struct {
			Shader   string                              `json:"shader"`
			Effect   *CharacterEffectMaterial            `json:"effect"`
			Textures map[string]originalTextureReference `json:"textures"`
		} `json:"extras"`
	} `json:"materials"`
	Skins []struct {
		Joints              []int `json:"joints"`
		InverseBindMatrices *int  `json:"inverseBindMatrices"`
	} `json:"skins"`
	Animations []struct {
		Name     string `json:"name"`
		Channels []struct {
			Sampler int `json:"sampler"`
			Target  struct {
				Node int    `json:"node"`
				Path string `json:"path"`
			} `json:"target"`
		} `json:"channels"`
		Samplers []struct {
			Output int `json:"output"`
		} `json:"samplers"`
	} `json:"animations"`
	Accessors []struct {
		BufferView    *int   `json:"bufferView"`
		ByteOffset    int    `json:"byteOffset"`
		ComponentType int    `json:"componentType"`
		Normalized    bool   `json:"normalized"`
		Count         int    `json:"count"`
		Type          string `json:"type"`
	} `json:"accessors"`
	BufferViews []struct {
		ByteOffset int `json:"byteOffset"`
		ByteLength int `json:"byteLength"`
		ByteStride int `json:"byteStride"`
	} `json:"bufferViews"`
}

func splitCharacterGLB(glb []byte) (*characterGLTF, []byte, error) {
	jsonLength, err := characterGLBJSONLength(glb)
	if err != nil {
		return nil, nil, err
	}
	if jsonLength > len(glb)-20 {
		return nil, nil, errors.New("invalid glTF JSON chunk")
	}
	var doc characterGLTF
	if err := json.Unmarshal(glb[20:20+jsonLength], &doc); err != nil {
		return nil, nil, fmt.Errorf("decode glTF JSON: %w", err)
	}
	rest := glb[20+jsonLength:]
	if len(rest) < 8 || binary.LittleEndian.Uint32(rest[4:]) != 0x004e4942 {
		return nil, nil, errors.New("missing glTF binary chunk")
	}
	binLength := int(binary.LittleEndian.Uint32(rest))
	if binLength > len(rest)-8 {
		return nil, nil, errors.New("invalid glTF binary chunk")
	}
	return &doc, rest[8 : 8+binLength], nil
}

func characterGLBJSONLength(header []byte) (int, error) {
	if len(header) < 20 || string(header[:4]) != "glTF" || binary.LittleEndian.Uint32(header[4:]) != 2 {
		return 0, errors.New("not a glTF 2 binary")
	}
	if binary.LittleEndian.Uint32(header[16:]) != 0x4e4f534a {
		return 0, errors.New("invalid glTF JSON chunk")
	}
	return int(binary.LittleEndian.Uint32(header[12:])), nil
}

// readCharacterAccessor decodes an accessor of components values per element into floats.
func readCharacterAccessor(doc *characterGLTF, bin []byte, index, components int) ([]float32, error) {
	if index < 0 || index >= len(doc.Accessors) {
		return nil, fmt.Errorf("accessor %d does not exist", index)
	}
	accessor := doc.Accessors[index]
	var width int
	switch accessor.Type {
	case "SCALAR":
		width = 1
	case "VEC2":
		width = 2
	case "VEC3":
		width = 3
	case "VEC4":
		width = 4
	case "MAT4":
		width = 16
	}
	var size int
	switch accessor.ComponentType {
	case 5120, 5121:
		size = 1
	case 5122, 5123:
		size = 2
	case 5125, 5126:
		size = 4
	}
	if width != components || size == 0 || accessor.BufferView == nil || accessor.Count < 0 {
		return nil, fmt.Errorf("accessor %d has an unexpected layout", index)
	}
	if *accessor.BufferView < 0 || *accessor.BufferView >= len(doc.BufferViews) {
		return nil, fmt.Errorf("accessor %d buffer view does not exist", index)
	}
	view := doc.BufferViews[*accessor.BufferView]
	stride := view.ByteStride
	if stride == 0 {
		stride = width * size
	}
	start := view.ByteOffset + accessor.ByteOffset
	if accessor.Count > 0 {
		end := start + (accessor.Count-1)*stride + width*size
		if view.ByteOffset < 0 || start < view.ByteOffset || end > view.ByteOffset+view.ByteLength || end > len(bin) {
			return nil, fmt.Errorf("accessor %d exceeds its buffer", index)
		}
	}
	out := make([]float32, accessor.Count*width)
	if accessor.Count == 0 {
		return out, nil
	}
	packed := stride == width*size
	switch accessor.ComponentType {
	case 5126:
		if packed {
			raw := bin[start : start+len(out)*4]
			for i := range out {
				out[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
			}
			return out, nil
		}
		for element := range accessor.Count {
			at := start + element*stride
			for component := range width {
				out[element*width+component] = math.Float32frombits(binary.LittleEndian.Uint32(bin[at+component*4:]))
			}
		}
	case 5125:
		if packed {
			raw := bin[start : start+len(out)*4]
			for i := range out {
				out[i] = float32(binary.LittleEndian.Uint32(raw[i*4:]))
			}
			return out, nil
		}
		for element := range accessor.Count {
			at := start + element*stride
			for component := range width {
				out[element*width+component] = float32(binary.LittleEndian.Uint32(bin[at+component*4:]))
			}
		}
	case 5123:
		if accessor.Normalized {
			if packed {
				raw := bin[start : start+len(out)*2]
				for i := range out {
					out[i] = float32(binary.LittleEndian.Uint16(raw[i*2:])) / 65535
				}
				return out, nil
			}
			for element := range accessor.Count {
				at := start + element*stride
				for component := range width {
					out[element*width+component] = float32(binary.LittleEndian.Uint16(bin[at+component*2:])) / 65535
				}
			}
			return out, nil
		}
		if packed {
			raw := bin[start : start+len(out)*2]
			for i := range out {
				out[i] = float32(binary.LittleEndian.Uint16(raw[i*2:]))
			}
			return out, nil
		}
		for element := range accessor.Count {
			at := start + element*stride
			for component := range width {
				out[element*width+component] = float32(binary.LittleEndian.Uint16(bin[at+component*2:]))
			}
		}
	case 5122:
		if accessor.Normalized {
			if packed {
				raw := bin[start : start+len(out)*2]
				for i := range out {
					out[i] = max(float32(int16(binary.LittleEndian.Uint16(raw[i*2:])))/32767, -1)
				}
				return out, nil
			}
			for element := range accessor.Count {
				at := start + element*stride
				for component := range width {
					v := float32(int16(binary.LittleEndian.Uint16(bin[at+component*2:])))
					out[element*width+component] = max(v/32767, -1)
				}
			}
			return out, nil
		}
		if packed {
			raw := bin[start : start+len(out)*2]
			for i := range out {
				out[i] = float32(int16(binary.LittleEndian.Uint16(raw[i*2:])))
			}
			return out, nil
		}
		for element := range accessor.Count {
			at := start + element*stride
			for component := range width {
				out[element*width+component] = float32(int16(binary.LittleEndian.Uint16(bin[at+component*2:])))
			}
		}
	case 5121:
		if accessor.Normalized {
			if packed {
				raw := bin[start : start+len(out)]
				for i, b := range raw {
					out[i] = float32(b) / 255
				}
				return out, nil
			}
			for element := range accessor.Count {
				at := start + element*stride
				for component := range width {
					out[element*width+component] = float32(bin[at+component]) / 255
				}
			}
			return out, nil
		}
		if packed {
			raw := bin[start : start+len(out)]
			for i, b := range raw {
				out[i] = float32(b)
			}
			return out, nil
		}
		for element := range accessor.Count {
			at := start + element*stride
			for component := range width {
				out[element*width+component] = float32(bin[at+component])
			}
		}
	case 5120:
		if accessor.Normalized {
			if packed {
				raw := bin[start : start+len(out)]
				for i, b := range raw {
					out[i] = max(float32(int8(b))/127, -1)
				}
				return out, nil
			}
			for element := range accessor.Count {
				at := start + element*stride
				for component := range width {
					out[element*width+component] = max(float32(int8(bin[at+component]))/127, -1)
				}
			}
			return out, nil
		}
		if packed {
			raw := bin[start : start+len(out)]
			for i, b := range raw {
				out[i] = float32(int8(b))
			}
			return out, nil
		}
		for element := range accessor.Count {
			at := start + element*stride
			for component := range width {
				out[element*width+component] = float32(int8(bin[at+component]))
			}
		}
	}
	return out, nil
}
