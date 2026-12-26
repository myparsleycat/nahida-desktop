package frameanalysis

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"

	"nahida.live/desktop/internal/meshfmt"
)

func (s ConstantSource) sameBinding(other ConstantSource) bool {
	if s.API != other.API || s.Slot != other.Slot {
		return false
	}
	if s.API != "Vulkan" {
		return true
	}
	if s.Native == nil || other.Native == nil {
		return s.Native == other.Native
	}
	return *s.Native.Space == *other.Native.Space && *s.Native.Binding == *other.Native.Binding
}

type ResourceSlot struct {
	Resource int    `json:"resource" jsonschema:"Zero-based index into resources"`
	Slot     string `json:"slot"`
}

type BufferView struct {
	Kind          string  `json:"kind"`
	Bytes         int64   `json:"bytes"`
	Offset        int64   `json:"dump_offset"`
	SourceOffset  int64   `json:"source_offset"`
	Stride        int     `json:"stride,omitempty"`
	Format        string  `json:"format,omitempty"`
	Topology      string  `json:"topology,omitempty"`
	Space         *uint32 `json:"space,omitempty"`
	Binding       *uint32 `json:"binding,omitempty"`
	DynamicOffset *uint32 `json:"dynamic_offset,omitempty"`
	elements      []meshfmt.Element
}

func (idx *Index) LoadBindings(ctx context.Context, r io.Reader) error {
	const budget = 8 << 20
	limited := &io.LimitedReader{R: r, N: budget + 1}
	scanner := bufio.NewScanner(limited)
	layouts := make(map[uint32][]meshfmt.Element)
	// A partial capture can end mid-row. Publish the views only after the entire file validates.
	type location struct {
		draw int
		slot string
	}
	pending := make(map[location]*BufferView)
	invalid := errors.New("INVALID_BINDING_METADATA: expected version 1 bindings")
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var row struct {
			Version  int               `json:"version"`
			Frame    uint32            `json:"frame"`
			Draw     uint32            `json:"draw"`
			Layout   uint32            `json:"layout"`
			Slot     string            `json:"slot"`
			Elements []meshfmt.Element `json:"elements"`
			BufferView
		}
		if err := json.Unmarshal(
			scanner.Bytes(),
			&row,
			json.RejectUnknownMembers(true),
		); err != nil ||
			row.Version != 1 {
			return invalid
		}
		if row.Elements != nil {
			if row.Layout == 0 || layouts[row.Layout] != nil || len(row.Elements) == 0 || len(row.Elements) > 32 ||
				row.Slot != "" {
				return invalid
			}
			layouts[row.Layout] = row.Elements
			continue
		}
		d, ok := idx.RecordDraw(row.Frame, row.Draw)
		if !ok || !validSlot(row.Slot) || row.Stride < 0 || row.Stride > 65536 ||
			row.Bytes < 0 || row.SourceOffset < 0 || row.Offset < 0 || row.Offset > 1<<32 || row.Bytes > 1<<40 ||
			row.Layout != 0 && layouts[row.Layout] == nil {
			return invalid
		}
		switch row.Kind {
		case "cb":
			if !strings.Contains(row.Slot, "-cb") || row.Space == nil || row.Binding == nil {
				return invalid
			}
		case "ib":
			if row.Slot != "ib" {
				return invalid
			}
		case "vb":
			if !strings.HasPrefix(row.Slot, "vb") {
				return invalid
			}
		case "ssbo":
			if idx.API != "Vulkan" || row.Space == nil || row.Binding == nil ||
				!strings.Contains(row.Slot, "-t") && !strings.Contains(row.Slot, "-u") {
				return invalid
			}
		default:
			return invalid
		}
		row.elements = layouts[row.Layout]
		key := location{idx.byID[d.ID], row.Slot}
		if pending[key] != nil {
			return invalid
		}
		pending[key] = &row.BufferView
	}
	if limited.N == 0 {
		return invalid
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	for key, view := range pending {
		idx.Draws[key.draw].bind(Binding{Slot: key.slot, Native: view})
	}
	return nil
}
