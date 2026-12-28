package frameanalysis

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"
)

const PassFile = "passes.jsonl"

type passView struct {
	Slot     string `json:"slot"`
	Resource uint64 `json:"resource"`
	Width    uint32 `json:"width,omitempty"`
	Height   uint32 `json:"height,omitempty"`
	Format   uint32 `json:"format,omitempty"`
	Samples  uint32 `json:"samples,omitempty"`
	Mip      uint32 `json:"mip,omitempty"`
	Layer    uint32 `json:"layer,omitempty"`
	Plane    uint32 `json:"plane,omitempty"`
	Offset   uint64 `json:"offset,omitempty"`
	Bytes    uint64 `json:"bytes,omitempty"`
}

func (v passView) valid() bool {
	if v.Resource == 0 || v.Offset+v.Bytes < v.Offset || v.Bytes == 0 && v.Offset != 0 {
		return false
	}
	if v.Slot == "skin" {
		return v.Bytes > 0
	}
	if !validSlot(v.Slot) {
		return false
	}
	switch {
	case strings.HasPrefix(v.Slot, "vb"):
		return v.Bytes > 0
	case strings.HasPrefix(v.Slot, "o"):
		return v.Bytes == 0 && len(v.Slot) == 2 && (v.Slot == "oD" || v.Slot[1] <= '7')
	default:
		return strings.Contains(v.Slot, "-t") || strings.Contains(v.Slot, "-u")
	}
}

type passRecord struct {
	Fallback bool     `json:"fallback"`
	Blended  bool     `json:"blended"`
	ID       uint32   `json:"id"`
	Path     string   `json:"path"`
	Frame    uint32   `json:"frame"`
	Draw     uint32   `json:"draw"`
	Boundary uint64   `json:"boundary"`
	Partial  bool     `json:"partial"`
	Views    []uint32 `json:"views"`
	INIs     []uint32 `json:"inis"`
	passView
}

type passData struct {
	fallback    bool
	inisPartial bool
	boundary    uint64
	partial     bool
	blended     bool
	views       []passView
	inis        []string
}

var errPassData = errors.New("INVALID_PASS_METADATA")

func readPassRecords(ctx context.Context, r io.Reader, visit func(passRecord) error) error {
	limited := &io.LimitedReader{R: r, N: 32<<20 + 1}
	s := bufio.NewScanner(limited)
	if !s.Scan() {
		return errPassData
	}
	var header struct {
		Version int `json:"version"`
	}
	if json.Unmarshal(s.Bytes(), &header, json.RejectUnknownMembers(true)) != nil || header.Version != 1 {
		return errPassData
	}
	for s.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var row passRecord
		if err := json.Unmarshal(s.Bytes(), &row, json.RejectUnknownMembers(true)); err != nil {
			return errPassData
		}
		if err := visit(row); err != nil {
			return err
		}
	}
	if limited.N == 0 {
		return errLarge
	}
	return s.Err()
}

func PassPaths(ctx context.Context, r io.Reader) ([]string, error) {
	var paths []string
	err := readPassRecords(ctx, r, func(row passRecord) error {
		if row.Path == "" {
			return io.EOF
		}
		if len(paths) >= 8192 || len(row.Path) > 4096 {
			return errLarge
		}
		paths = append(paths, row.Path)
		return nil
	})
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return paths, err
}

func (idx *Index) LoadPasses(ctx context.Context, r io.Reader, owners map[string]string) error {
	paths := make(map[uint32]string)
	views := make(map[uint32]passView)
	records := make(map[string]*passData)
	var current []passView
	budget := 500000
	err := readPassRecords(ctx, r, func(row passRecord) error {
		switch {
		case row.Path != "":
			if row.ID == 0 || paths[row.ID] != "" || len(row.Path) > 4096 || len(paths) >= 8192 {
				return errPassData
			}
			paths[row.ID] = strings.ToLower(row.Path)
		case row.Slot != "":
			if row.ID == 0 || views[row.ID].Slot != "" || len(views) >= 150000 || !row.valid() {
				return errPassData
			}
			views[row.ID] = row.passView
		default:
			d, ok := idx.RecordDraw(row.Frame, row.Draw)
			if !ok || records[d.ID] != nil || len(row.Views) > 1024 || len(row.INIs) > 257 {
				return errPassData
			}
			if row.Fallback &&
				(idx.API != "D3D12" || d.Origin != "game" || !d.Skipped || !strings.HasPrefix(d.Kind, "Draw")) {
				return errPassData
			}
			if row.Views != nil {
				current = make([]passView, 0, len(row.Views))
				slots := make(map[string]bool, len(row.Views))
				for _, id := range row.Views {
					v, ok := views[id]
					if !ok || slots[v.Slot] {
						return errPassData
					}
					slots[v.Slot] = true
					current = append(current, v)
				}
			}
			budget -= len(current) + len(row.INIs)
			if budget < 0 {
				return errLarge
			}
			data := &passData{
				fallback: row.Fallback,
				boundary: row.Boundary,
				views:    current,
				partial:  row.Partial,
				blended:  row.Blended,
			}
			if row.INIs != nil {
				data.inis = make([]string, 0, len(row.INIs))
				for _, id := range row.INIs {
					if id == 0 {
						data.inisPartial = true
						break
					}
					path, ok := paths[id]
					if !ok {
						return errPassData
					}
					data.inis = append(data.inis, path)
				}
			}
			records[d.ID] = data
		}
		return nil
	})
	if err != nil {
		return err
	}
	for i := range idx.Draws {
		d := &idx.Draws[i]
		d.pass = records[d.ID]
		if d.pass != nil && d.pass.fallback {
			d.Skipped = false
		}
	}
	idx.owners = owners
	return nil
}
