package meshfmt

import (
	"fmt"
	"strconv"
	"strings"
)

type Element struct {
	SemanticName         string `json:"semantic"`
	SemanticIndex        int    `json:"index,omitempty"`
	Format               string `json:"format"`
	InputSlot            int    `json:"slot,omitempty"`
	AlignedByteOffset    int    `json:"offset"`
	InputSlotClass       string `json:"class,omitempty"`
	InstanceDataStepRate int    `json:"step,omitempty"`
}

type Layout struct {
	ByteOffset  int
	Stride      int
	Topology    string
	IndexFormat string
	Elements    []Element
}

type AppendMode uint8

const (
	AppendAligned AppendMode = iota
	AppendPacked
)

func Parse(text string, layout Layout, mode AppendMode) (Layout, error) {
	type pendingElement struct {
		value  Element
		active bool
	}
	current := pendingElement{}
	next := make(map[int]int)
	var parseErr error
	parse := func(s string) int {
		n, err := strconv.ParseUint(s, 10, 32)
		if err != nil {
			parseErr = fmt.Errorf("parse FMT field: %w", err)
		}
		return int(n)
	}
	finish := func() {
		if !current.active {
			return
		}
		if current.value.Format == "" {
			current.value.Format = "DXGI_FORMAT_UNKNOWN"
		}
		if current.value.InputSlotClass == "" {
			current.value.InputSlotClass = "per-vertex"
		}
		e := current.value
		size := ByteSize(e.Format)
		if e.AlignedByteOffset < 0 {
			e.AlignedByteOffset = next[e.InputSlot]
			if mode == AppendAligned {
				// D3D11 section 4.4.6 aligns by element size. Legacy .fmt files pack consecutive elements.
				alignment := max(1, min(size, 4))
				e.AlignedByteOffset = (e.AlignedByteOffset + alignment - 1) / alignment * alignment
			}
		}
		layout.Elements = append(layout.Elements, e)
		next[e.InputSlot] = e.AlignedByteOffset + size
		current = pendingElement{}
	}
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "byte offset:"):
			layout.ByteOffset = parse(strings.TrimSpace(strings.TrimPrefix(line, "byte offset:")))
		case strings.HasPrefix(line, "stride:"):
			value, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "stride:")))
			if err != nil {
				return layout, fmt.Errorf("parse FMT stride: %w", err)
			}
			layout.Stride = value
		case strings.HasPrefix(line, "topology:"):
			layout.Topology = strings.TrimSpace(strings.TrimPrefix(line, "topology:"))
		case strings.HasPrefix(line, "format:"):
			layout.IndexFormat = strings.TrimSpace(strings.TrimPrefix(line, "format:"))
		case strings.HasPrefix(line, "element["):
			finish()
			current.active = true
		default:
			if !current.active {
				continue
			}
			key, value, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			key, value = strings.TrimSpace(key), strings.TrimSpace(value)
			switch key {
			case "SemanticName":
				current.value.SemanticName = value
			case "SemanticIndex":
				current.value.SemanticIndex = parse(value)
			case "Format":
				current.value.Format = value
			case "InputSlot":
				current.value.InputSlot = parse(value)
			case "AlignedByteOffset":
				if value == "append" {
					current.value.AlignedByteOffset = -1
				} else {
					current.value.AlignedByteOffset = parse(value)
				}
			case "InputSlotClass":
				current.value.InputSlotClass = value
			case "InstanceDataStepRate":
				current.value.InstanceDataStepRate = parse(value)
			}
		}
	}
	finish()
	return layout, parseErr
}
