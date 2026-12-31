package glossmask

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	gimifx "nahida.live/desktop/internal/tools/gimi_fx"
)

// The layers are kept next to the mask in the numpy archive of the Python tool
// this one was ported from, so mods edited with either open in both.

const maxSavedTexels = 1 << 26

var (
	errSaved = errors.New("unreadable layer file")

	savedPresets = map[Preset]string{
		PresetBlackStocking: "검은 스타킹", PresetWhiteStocking: "흰 스타킹", PresetSkin: "피부 윤기",
		PresetShinyClothes: "광택 옷", PresetWetSkin: "젖은 피부",
	}
)

const (
	savedLine  = "선"
	savedRound = "둥근"
)

type savedLayer struct {
	Name     string        `json:"name"`
	Preset   string        `json:"preset"`
	Settings savedSettings `json:"P"`
	Gloss    string        `json:"gloss"`
	Visible  bool          `json:"visible"`
	Fixed    bool          `json:"base"`
}

type savedSettings struct {
	Skin   float64 `json:"G"`
	Edge   float64 `json:"B"`
	Top    float64 `json:"top"`
	Bottom float64 `json:"bot"`
	Start  float64 `json:"g0"`
	End    float64 `json:"g1"`
	Wet    float64 `json:"wet"`
	Drop   float64 `json:"drop"`
}

func saveLayers(layers []*Layer, width, height int) ([]byte, error) {
	meta := make([]savedLayer, len(layers))
	bits := make([]byte, (len(layers)*width*height+7)/8)
	var fixed *Fixed
	for n, layer := range layers {
		p := layer.Settings
		meta[n] = savedLayer{
			Name: layer.Name, Preset: savedPresets[layer.Preset], Gloss: savedLine, Visible: !layer.Hidden,
			Settings: savedSettings{
				Skin: p.Skin, Edge: p.Edge, Top: p.Top, Bottom: p.Bottom, Start: p.Start, End: p.End, Wet: p.Wet,
			},
		}
		if layer.Round {
			meta[n].Gloss = savedRound
		}
		if layer.Fixed != nil {
			fixed = layer.Fixed
			meta[n].Fixed, meta[n].Gloss, meta[n].Preset = true, "", ""
		}
		for i, on := range layer.Area {
			if at := n*width*height + i; on {
				bits[at/8] |= 0x80 >> (at % 8)
			}
		}
	}
	text, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}
	var wide, shape []byte
	for _, r := range string(text) {
		wide = binary.LittleEndian.AppendUint32(wide, uint32(r)) //nolint:gosec // Runes are not negative.
	}
	for _, size := range []int{len(layers), height, width} {
		shape = binary.LittleEndian.AppendUint64(shape, uint64(size)) //nolint:gosec // Sizes are not negative.
	}
	arrays := []array{
		{"meta", "<U" + strconv.Itoa(utf8.RuneCount(text)), nil, wide},
		{"shape", "<i8", []int{3}, shape},
		{"bits", "|u1", []int{len(bits)}, bits},
	}
	if fixed != nil {
		arrays = append(arrays, array{"base_main", "|u1", []int{height, width, 4}, fixed.Main.Pix})
		if fixed.Gloss != nil {
			arrays = append(arrays, array{"base_gloss", "|u1", []int{height, width, 4}, fixed.Gloss.Pix})
		}
	}

	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for _, a := range arrays {
		file, err := archive.Create(a.name + ".npy")
		if err != nil {
			return nil, err
		}
		if _, err := file.Write(a.encode()); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// array is one numpy array of bytes in row order.
type array struct {
	name, kind string
	shape      []int
	data       []byte
}

func (a array) encode() []byte {
	sizes := make([]string, len(a.shape))
	for i, size := range a.shape {
		sizes[i] = strconv.Itoa(size)
	}
	shape := strings.Join(sizes, ", ")
	if len(sizes) == 1 {
		shape += ","
	}
	header := fmt.Sprintf("{'descr': '%s', 'fortran_order': False, 'shape': (%s), }", a.kind, shape)
	const prefix, align = 10, 64
	header += strings.Repeat(" ", align-(prefix+len(header)+1)%align) + "\n"
	out := append([]byte("\x93NUMPY\x01\x00"), byte(len(header)), byte(len(header)>>8))
	return append(append(out, header...), a.data...)
}

var arrayHeaderRE = regexp.MustCompile(`'descr': '([^']+)', 'fortran_order': False, 'shape': \(([^)]*)\)`)

func decodeArray(name string, data []byte) (array, error) {
	const prefix = 10
	if len(data) < prefix || !bytes.HasPrefix(data, []byte("\x93NUMPY\x01")) {
		return array{}, errSaved
	}
	end := prefix + int(binary.LittleEndian.Uint16(data[8:]))
	if end > len(data) {
		return array{}, errSaved
	}
	match := arrayHeaderRE.FindSubmatch(data[prefix:end])
	if match == nil {
		return array{}, errSaved
	}
	out := array{name: name, kind: string(match[1]), data: data[end:]}
	for field := range strings.SplitSeq(string(match[2]), ",") {
		if field = strings.TrimSpace(field); field == "" {
			continue
		}
		size, err := strconv.Atoi(field)
		if err != nil || size < 0 {
			return array{}, errSaved
		}
		out.shape = append(out.shape, size)
	}
	return out, nil
}

func (a array) image() (*image.NRGBA, error) {
	if a.kind != "|u1" || len(a.shape) != 3 || a.shape[2] != 4 || a.shape[0]*a.shape[1]*4 != len(a.data) {
		return nil, errSaved
	}
	return &image.NRGBA{Pix: a.data, Stride: a.shape[1] * 4, Rect: image.Rect(0, 0, a.shape[1], a.shape[0])}, nil
}

func loadLayers(data []byte, width, height int) ([]*Layer, error) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errors.Join(errSaved, err)
	}
	arrays := map[string]array{}
	for _, entry := range archive.File {
		if entry.UncompressedSize64 > maxSavedTexels {
			return nil, errSaved
		}
		file, err := entry.Open()
		if err != nil {
			return nil, err
		}
		content, err := io.ReadAll(io.LimitReader(file, maxSavedTexels))
		_ = file.Close()
		if err != nil {
			return nil, err
		}
		name := strings.TrimSuffix(entry.Name, ".npy")
		if arrays[name], err = decodeArray(name, content); err != nil {
			return nil, err
		}
	}

	var text strings.Builder
	wide := arrays["meta"].data
	for ; len(wide) >= 4; wide = wide[4:] {
		if r := binary.LittleEndian.Uint32(wide); r != 0 && r <= utf8.MaxRune {
			text.WriteRune(rune(r))
		}
	}
	var meta []savedLayer
	if err := json.Unmarshal([]byte(text.String()), &meta); err != nil {
		return nil, errors.Join(errSaved, err)
	}
	var shape [3]int
	for i := range shape {
		raw := arrays["shape"].data
		switch arrays["shape"].kind {
		case "<i8":
			if len(raw) != 24 {
				return nil, errSaved
			}
			shape[i] = int(binary.LittleEndian.Uint64(raw[i*8:])) //nolint:gosec // Checked below.
		case "<i4":
			if len(raw) != 12 {
				return nil, errSaved
			}
			shape[i] = int(binary.LittleEndian.Uint32(raw[i*4:]))
		default:
			return nil, errSaved
		}
		if shape[i] < 0 || shape[i] > math.MaxUint16 {
			return nil, errSaved
		}
	}
	count, fromHeight, fromWidth := shape[0], shape[1], shape[2]
	bits := arrays["bits"].data
	if count != len(meta) || count*fromHeight*fromWidth > len(bits)*8 {
		return nil, errSaved
	}

	fixed, err := loadFixed(arrays, width, height)
	if err != nil {
		return nil, err
	}
	layers := make([]*Layer, len(meta))
	for n, saved := range meta {
		p := saved.Settings
		layer := &Layer{
			Name: saved.Name, Round: saved.Gloss == savedRound, Hidden: !saved.Visible,
			Area: make([]bool, width*height),
			Settings: Settings{
				Skin: p.Skin, Edge: p.Edge, Top: p.Top, Bottom: p.Bottom, Start: p.Start, End: p.End, Wet: p.Wet,
			},
		}
		for preset, name := range savedPresets {
			if name == saved.Preset {
				layer.Preset = preset
			}
		}
		if saved.Fixed {
			if fixed == nil {
				return nil, errSaved
			}
			layer.Fixed = fixed
		}
		for i := range layer.Area {
			x, y := i%width*fromWidth/width, i/width*fromHeight/height
			at := (n*fromHeight+y)*fromWidth + x
			layer.Area[i] = bits[at/8]&(0x80>>(at%8)) != 0
		}
		layers[n] = layer
	}
	return layers, nil
}

func loadFixed(arrays map[string]array, width, height int) (*Fixed, error) {
	main, ok := arrays["base_main"]
	if !ok {
		return nil, nil
	}
	img, err := main.image()
	if err != nil {
		return nil, err
	}
	fixed := &Fixed{Main: gimifx.Resize(img, width, height)}
	if gloss, ok := arrays["base_gloss"]; ok {
		if img, err = gloss.image(); err != nil {
			return nil, err
		}
		fixed.Gloss = gimifx.Resize(img, width, height)
	}
	return fixed, nil
}
