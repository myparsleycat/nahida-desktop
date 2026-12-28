package frameanalysis

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
)

type Draw struct {
	pass          *passData
	list          string
	ID            string    `json:"id"`
	Frame         uint32    `json:"frame"`
	Number        uint32    `json:"number"`
	Kind          string    `json:"kind"`
	Origin        string    `json:"origin"`
	Skipped       bool      `json:"skipped,omitempty"`
	FirstIndex    *uint32   `json:"first_index,omitempty"`
	IndexCount    *uint32   `json:"index_count,omitempty"`
	FirstVertex   *uint32   `json:"first_vertex,omitempty"`
	VertexCount   *uint32   `json:"vertex_count,omitempty"`
	BaseVertex    *int32    `json:"base_vertex,omitempty"`
	Instances     *uint32   `json:"instances,omitempty"`
	FirstInstance *uint32   `json:"first_instance,omitempty"`
	Groups        []uint32  `json:"groups,omitempty"`
	Skinning      *Skinning `json:"skinning,omitempty"`
	Sections      []string  `json:"sections,omitempty"`
	Bindings      []Binding `json:"-"`
}

type Skinning struct {
	VertexCount          uint32 `json:"vertex_count"`
	VertexStride         uint32 `json:"vertex_stride"`
	VirtualVLRHash       string `json:"virtual_vlr_hash,omitempty"`
	VirtualBlendHash     string `json:"virtual_blend_hash,omitempty"`
	VirtualPositionHash  string `json:"virtual_position_hash,omitempty"`
	OriginalPositionHash string `json:"original_position_hash,omitempty"`
}

func (s *Skinning) hashes() [4]string {
	return [4]string{s.VirtualVLRHash, s.VirtualBlendHash, s.VirtualPositionHash, s.OriginalPositionHash}
}

type File struct {
	ID     string `json:"resource"`
	Format string `json:"format"`
	Bytes  int64  `json:"bytes"`
	Name   string `json:"-"`
}

type Binding struct {
	view         string
	Draw         string         `json:"draw"`
	Slot         string         `json:"slot"`
	Hash         string         `json:"hash,omitempty"`
	Original     string         `json:"original_hash,omitempty"`
	Contaminated bool           `json:"contaminated,omitempty"`
	Width        uint32         `json:"width,omitempty"`
	Height       uint32         `json:"height,omitempty"`
	Format       uint32         `json:"dxgi_format,omitempty"`
	Mips         uint32         `json:"mips,omitempty"`
	Constants    *ConstantRange `json:"constants,omitempty"`
	Native       *BufferView    `json:"native,omitempty"`
	Fingerprint  string         `json:"fingerprint,omitempty"`
	Mip          *uint32        `json:"fp_mip,omitempty"`
	DHash        string         `json:"dhash,omitempty"`
	Files        []File         `json:"files,omitempty"`
}

type ConstantRange struct {
	First uint32 `json:"first"`
	Count uint32 `json:"count"`
}

type LogRange struct {
	Start int64
	End   int64
}

type Index struct {
	owners        map[string]string
	API           string
	BindingIssues []string
	LogBytes      int64
	traces        map[string]LogRange
	multiFrame    bool
	Draws         []Draw
	byID          map[string]int
	byHash        map[string][]int
	files         map[string]File
	metadata      map[string]File
	count         int
}

var errLarge = errors.New("INDEX_LIMIT: narrow the capture to fewer frames or bindings")

func Parse(ctx context.Context, log io.Reader) (*Index, error) {
	limit := &io.LimitedReader{R: log, N: 256 << 20}
	scanner := bufio.NewScanner(limit)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	var start, end int64
	scanner.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		advance, token, err := bufio.ScanLines(data, atEOF)
		start, end = end, end+int64(advance)
		return advance, token, err
	})
	p := parser{
		index: &Index{
			API:    "D3D11",
			traces: make(map[string]LogRange),
			byID:   make(map[string]int),
			byHash: make(map[string][]int),
			files:  make(map[string]File),
		},
		active: make(map[string]Binding),
	}
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := p.line(scanner.Text(), start, end); err != nil {
			return nil, err
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read frame log: %w", err)
	}
	if limit.N == 0 {
		return nil, errLarge
	}
	if len(p.index.Draws) == 0 {
		return nil, errors.New("NO_DRAWS: no recognizable draw or dispatch in log")
	}
	p.index.LogBytes = end
	return p.index, nil
}

func (index *Index) TraceRange(id string) (LogRange, bool) {
	if _, ok := index.byID[id]; !ok {
		return LogRange{}, false
	}
	parent, _, _ := strings.Cut(id, "/")
	r, ok := index.traces[parent]
	return r, ok
}

func (index *Index) RecordDraw(frame, number uint32) (Draw, bool) {
	// Single-frame shader records use frame 0 on D3D12 and Vulkan and 1 on D3D11.
	if index.multiFrame {
		return index.Draw(fmt.Sprintf("%d.%06d", frame, number))
	}
	if frame > 1 {
		return Draw{}, false
	}
	return index.Draw(fmt.Sprintf("%06d", number))
}

func (index *Index) Draw(id string) (Draw, bool) {
	i, ok := index.byID[id]
	if !ok {
		return Draw{}, false
	}
	return index.Draws[i], true
}

func (index *Index) File(id string) (File, bool) {
	f, ok := index.files[id]
	return f, ok
}

func (d Draw) Binding(slot string) (Binding, bool) {
	i, ok := slices.BinarySearchFunc(
		d.Bindings,
		slot,
		func(b Binding, s string) int { return strings.Compare(b.Slot, s) },
	)
	if !ok {
		return Binding{}, false
	}
	return d.Bindings[i], true
}

func (b Binding) File(format string) (File, bool) {
	for _, f := range b.Files {
		if f.Format == format {
			return f, true
		}
	}
	return File{}, false
}

func (d *Draw) bind(b Binding) {
	b.Draw = d.ID
	for i, prev := range d.Bindings {
		if prev.Slot == b.Slot {
			if b.Native != nil {
				prev.Native = b.Native
				if b.Native.Kind == "cb" {
					prev.Constants = nil
				}
			}
			if b.Hash != "" && prev.Hash != b.Hash {
				if prev.Hash != "" {
					prev.Fingerprint, prev.DHash, prev.Mip = "", "", nil
					prev.Constants = nil
					prev.Original = prev.Hash
				}
				prev.Hash = b.Hash
			}
			if b.Original != "" {
				prev.Original = b.Original
			}
			prev.Contaminated = prev.Contaminated || b.Contaminated
			prev.Files = append(prev.Files, b.Files...)
			d.Bindings[i] = prev
			return
		}
	}
	d.Bindings = append(d.Bindings, b)
}

func (index *Index) Attach(name string, size int64) {
	if MetadataName(name) {
		if index.metadata == nil {
			index.metadata = make(map[string]File)
		}
		index.metadata[name] = File{Name: name, Bytes: size}
		return
	}
	if strings.ContainsAny(name, `/\:`) {
		return
	}
	ext := path.Ext(name)
	if ext != ".dds" && ext != ".buf" && ext != ".txt" {
		return
	}
	id, parts, ok := strings.Cut(strings.TrimSuffix(name, ext), "-")
	i, exists := index.byID[id]
	if !ok || !exists {
		return
	}
	d := &index.Draws[i]
	slot, tail, _ := strings.Cut(parts, "-")
	if shaderStage(slot) {
		reg, rest, _ := strings.Cut(tail, "-")
		slot += "-" + reg
		tail = rest
	}
	slot, hash, _ := strings.Cut(slot, "=")
	if !validSlot(slot) || shaderStage(slot) {
		return
	}
	b := Binding{Slot: slot}
	if strings.HasPrefix(hash, "!") {
		b.Contaminated = true
		_, hash, _ = strings.Cut(hash, "!=")
	}
	raw, original, _ := strings.Cut(hash, "(")
	b.Hash = hexValue(raw, 8)
	b.Original = hexValue(strings.TrimSuffix(original, ")"), 8)
	file := File{ID: id + ":" + slot + ext, Format: ext[1:], Bytes: size, Name: name}
	if _, duplicate := index.files[file.ID]; duplicate {
		return
	}
	index.files[file.ID] = file
	b.Files = []File{file}
	d.bind(b)
	for part := range strings.SplitSeq(tail, "-") {
		stage, hash, _ := strings.Cut(part, "=")
		if shaderStage(stage) && hexValue(hash, 16) != "" {
			d.bind(Binding{Slot: stage, Hash: hexValue(hash, 16)})
		}
	}
}

func (index *Index) addHash(key string, draw int) {
	if key == "" {
		return
	}
	ids := index.byHash[key]
	if len(ids) == 0 || ids[len(ids)-1] != draw {
		index.byHash[key] = append(ids, draw)
	}
}

func (index *Index) Finalize() error {
	remaining := 150000
	for i := range index.Draws {
		remaining -= len(index.Draws[i].Bindings)
		if remaining < 0 || len(index.Draws[i].Bindings) > 1024 {
			return errLarge
		}
	}

	// Optional metadata must never displace the log or attached files.
	slots := make(map[string]int)
	truncated := false
	for i := range index.Draws {
		d := &index.Draws[i]
		if d.pass != nil && len(d.pass.views) > 0 {
			clear(slots)
			for j := range d.Bindings {
				slots[d.Bindings[j].Slot] = j
			}
			for _, v := range d.pass.views {
				if v.Slot == "skin" {
					continue
				}
				j, ok := slots[v.Slot]
				if !ok {
					if remaining == 0 || len(d.Bindings) >= 1024 {
						truncated = true
						continue
					}
					remaining--
					j = len(d.Bindings)
					d.Bindings = append(d.Bindings, Binding{Draw: d.ID, Slot: v.Slot})
				}
				b := &d.Bindings[j]
				if v.Width != 0 && v.Height != 0 && (b.Width == 0 || strings.HasPrefix(v.Slot, "o")) {
					b.Width, b.Height, b.Format = v.Width, v.Height, v.Format
				}
			}
		}
		slices.SortFunc(d.Bindings, func(a, b Binding) int { return strings.Compare(a.Slot, b.Slot) })
		for _, b := range d.Bindings {
			index.addHash(b.Hash, i)
			index.addHash(b.Original, i)
		}
		if d.Skinning != nil {
			for _, hash := range d.Skinning.hashes() {
				index.addHash(hash, i)
			}
		}
	}
	if truncated {
		index.BindingIssues = append(index.BindingIssues, "PASS_BINDING_LIMIT")
	}
	return nil
}

type Query struct {
	FirstDraw uint32  `json:"first_draw,omitempty" jsonschema:"Inclusive one-based lower bound per frame"`
	LastDraw  uint32  `json:"last_draw,omitempty" jsonschema:"Inclusive one-based upper bound per frame"`
	Frame     uint32  `json:"frame,omitempty" jsonschema:"Capture-relative frame, one based"`
	Draw      string  `json:"draw,omitempty" jsonschema:"Exact draw ID from search results"`
	Kind      string  `json:"kind,omitempty" jsonschema:"Exact call name such as DrawIndexed or Dispatch"`
	Origin    string  `json:"origin,omitempty" jsonschema:"game or mod"`
	Shader    string  `json:"shader,omitempty" jsonschema:"Hexadecimal shader hash (16 digits)"`
	Hash      string  `json:"hash,omitempty" jsonschema:"Hexadecimal buffer or texture hash (8 digits), including the original hash"`
	Slot      string  `json:"slot,omitempty" jsonschema:"Binding such as ps-t0, vs-cb0, cs-u0, ib, vb0, o0 or oD"`
	Index     *uint32 `json:"index,omitempty" jsonschema:"Require an index range containing this position"`
	Vertex    *uint32 `json:"vertex,omitempty" jsonschema:"Require a non-indexed vertex range containing this position"`
}

func (q Query) Match(b Binding) bool {
	if q.Slot != "" && !strings.EqualFold(q.Slot, b.Slot) {
		return false
	}
	if q.Hash != "" {
		return b.Hash == q.Hash || b.Original == q.Hash
	}
	return true
}

func contains(start, count, point *uint32) bool {
	return point == nil || start != nil && count != nil && *point >= *start && *point-*start < *count
}

func (q *Query) Normalize() error {
	if q.LastDraw != 0 && q.FirstDraw > q.LastDraw {
		return errors.New("INVALID_ARGUMENT: first_draw exceeds last_draw")
	}
	q.Hash = strings.ToLower(q.Hash)
	q.Shader = strings.ToLower(q.Shader)
	if q.Hash != hexValue(q.Hash, 8) || q.Shader != hexValue(q.Shader, 16) ||
		q.Origin != "" && q.Origin != "game" && q.Origin != "mod" {
		return errors.New("INVALID_ARGUMENT: check hash lengths and origin")
	}
	return nil
}

func (index *Index) Search(ctx context.Context, q Query) ([]*Draw, error) {
	if err := q.Normalize(); err != nil {
		return nil, err
	}
	key := q.Hash
	if q.Shader != "" && (key == "" || len(index.byHash[q.Shader]) < len(index.byHash[key])) {
		key = q.Shader
	}
	n := len(index.Draws)
	if key != "" {
		n = len(index.byHash[key])
	}
	out := make([]*Draw, 0, n)
	for pos := range n {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		i := pos
		if key != "" {
			i = index.byHash[key][pos]
		}
		d := &index.Draws[i]
		if d.Number < q.FirstDraw || q.LastDraw != 0 && d.Number > q.LastDraw ||
			q.Draw != "" && d.ID != q.Draw || q.Frame != 0 && q.Frame != d.Frame ||
			q.Kind != "" && !strings.EqualFold(q.Kind, d.Kind) ||
			q.Origin != "" && q.Origin != d.Origin ||
			!contains(d.FirstIndex, d.IndexCount, q.Index) ||
			!contains(d.FirstVertex, d.VertexCount, q.Vertex) {
			continue
		}
		shader, bound := q.Shader == "", q.Hash == "" && q.Slot == ""
		if d.Skinning != nil && q.Slot == "" && q.Hash != "" {
			hashes := d.Skinning.hashes()
			bound = slices.Contains(hashes[:], q.Hash)
		}
		for _, b := range d.Bindings {
			if shader && bound {
				break
			}
			shader = shader || b.Hash == q.Shader && shaderStage(b.Slot)
			bound = bound || q.Match(b)
		}
		if shader && bound {
			out = append(out, d)
		}
	}
	return out, nil
}
