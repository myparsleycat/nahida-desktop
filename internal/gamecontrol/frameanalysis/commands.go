package frameanalysis

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"
)

type commandRow struct {
	Version    int    `json:"version"`
	ID         uint32 `json:"id"`
	Section    string `json:"section"`
	Text       string `json:"text"`
	Execution  uint32 `json:"execution"`
	Frame      uint32 `json:"frame"`
	Draw       uint32 `json:"draw"`
	Mod        bool   `json:"mod"`
	Outcome    string `json:"outcome"`
	Count      int    `json:"count"`
	Definition uint32 `json:"definition"`
	Parent     int    `json:"parent"`
	Depth      int    `json:"depth"`
	Post       bool   `json:"post"`
	Result     string `json:"result"`
	Slot       string `json:"slot"`
	Value      string `json:"value"`
}

func (idx *Index) commandTrace(
	ctx context.Context,
	d Draw,
	o TraceOptions,
	f File,
	read ReadBuffer,
	out Trace,
) (Trace, error) {
	if f.Bytes > 16<<20 {
		return out, errors.New("TRACE_LIMIT: commands.jsonl exceeds 16 MiB")
	}
	invalid := errors.New("INVALID_COMMAND_TRACE: expected version 1 execution records")
	target, _, mod := strings.Cut(d.ID, "/")
	err := read(f, func(r io.ReaderAt) error {
		scanner := bufio.NewScanner(io.NewSectionReader(r, 0, f.Bytes))
		definitions := make(map[uint32]TraceEvent)
		var execution uint32
		var draws []string
		var count, seq int
		var parents []int
		events := 0
		for scanner.Scan() {
			if err := ctx.Err(); err != nil {
				return err
			}
			var row commandRow
			if err := json.Unmarshal(
				scanner.Bytes(),
				&row,
				json.RejectUnknownMembers(true),
			); err != nil ||
				row.Version != 1 {
				return invalid
			}
			switch {
			case row.ID != 0:
				if execution != 0 || len(definitions) >= 100000 {
					return invalid
				}
				if _, ok := definitions[row.ID]; ok {
					return invalid
				}
				e := parseCommand(traceText(row.Text))
				if e.Section == "" {
					e.Section = traceText(row.Section)
				}
				definitions[row.ID] = e
			case row.Execution != 0:
				if row.Execution != execution {
					if seq != count || row.Execution < execution || row.Count < 0 || row.Count > 100000 {
						return invalid
					}
					if out.Execution != 0 {
						return nil
					}
					execution = row.Execution
					draws = draws[:0]
					seq, count = 0, row.Count
					parents = parents[:0]
				} else if seq != 0 || count != row.Count {
					return invalid
				}
				linked, ok := idx.RecordDraw(row.Frame, row.Draw)
				if !ok || row.Mod != (linked.Origin == "mod") {
					return invalid
				}
				draws = append(draws, linked.ID)
				if linked.ID == target {
					out.Execution = execution
					out.Source = "commands"
					out.Outcome = traceText(row.Outcome)
					if !mod && !row.Mod {
						out.Skipped = row.Outcome == "skipped" || row.Outcome == "index_unbound"
					}
				}
				if out.Execution == execution {
					out.Related = draws[:min(len(draws), 200)]
				}
			case row.Definition != 0:
				e, ok := definitions[row.Definition]
				events++
				if !ok || seq >= count || events > 100000 || row.Depth < 0 || row.Depth > len(parents) ||
					row.Depth > 256 {
					return invalid
				}
				parents = parents[:row.Depth]
				if row.Depth == 0 && row.Parent != 0 || row.Depth > 0 && row.Parent != parents[row.Depth-1] {
					return invalid
				}
				seq++
				parents = append(parents, seq)
				if out.Execution == 0 {
					continue
				}
				e.Seq, e.Parent, e.Depth = seq, row.Parent, row.Depth
				e.Phase = "pre"
				if row.Post {
					e.Phase = "post"
				}
				if row.Slot != "" {
					e.Kind = "binding"
					e.Slot = traceText(row.Slot)
				}
				if row.Result != "" {
					e.Result = traceText(row.Result)
				}
				if row.Value != "" {
					e.Value = traceText(row.Value)
				}
				if e.Result == "true" || e.Result == "false" {
					e.Kind = "condition"
				}
				if o.matches(e) {
					out.Events = append(out.Events, e)
				}
			default:
				return invalid
			}
		}
		if err := scanner.Err(); err != nil {
			return err
		}
		if seq != count {
			return invalid
		}
		return nil
	})
	if err != nil {
		return Trace{}, err
	}
	if out.Execution == 0 {
		out.Issues = append(out.Issues, "COMMANDS_NOT_RECORDED")
	} else {
		if mod {
			out.Issues = append(out.Issues, "PARENT_DRAW_SCOPE")
		}
		out.Issues = append(out.Issues, "FRAME_ANALYSIS_EXECUTION")
	}
	out.Total = len(out.Events)
	return out, nil
}
