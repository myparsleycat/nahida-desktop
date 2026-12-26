package frameanalysis

import (
	"bufio"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"unicode"
)

type TraceEvent struct {
	Seq      int    `json:"seq"`
	Parent   int    `json:"parent,omitempty"`
	Depth    int    `json:"depth,omitempty"`
	Phase    string `json:"phase,omitempty"`
	Section  string `json:"section,omitempty"`
	Kind     string `json:"kind"`
	Text     string `json:"text,omitempty"`
	Slot     string `json:"slot,omitempty"`
	Variable string `json:"variable,omitempty"`
	Value    string `json:"value,omitempty"`
	Result   string `json:"result,omitempty"`
	Draw     string `json:"draw,omitempty"`
}
type TraceOptions struct {
	View     string `json:"view,omitempty" jsonschema:"tree, binding_history or first_difference"`
	Section  string `json:"section,omitempty"`
	Slot     string `json:"slot,omitempty"`
	Variable string `json:"variable,omitempty"`
	Phase    string `json:"phase,omitempty" jsonschema:"pre or post"`
	Offset   int    `json:"offset,omitempty"`
	Limit    int    `json:"limit,omitempty" jsonschema:"Page size, default 50, maximum 200"`
}
type Trace struct {
	Execution  uint32           `json:"execution,omitempty"`
	Related    []string         `json:"related_draws,omitempty"`
	Outcome    string           `json:"original_outcome,omitempty"`
	API        string           `json:"api"`
	Draw       string           `json:"draw"`
	Source     string           `json:"source"`
	Skipped    bool             `json:"skipped"`
	Issues     []string         `json:"issues,omitempty"`
	Events     []TraceEvent     `json:"events,omitempty"`
	Total      int              `json:"total"`
	Observed   []Binding        `json:"observed_bindings,omitempty"`
	Difference *TraceDifference `json:"first_difference,omitempty"`
}
type TraceDifference struct {
	BeforeOutcome string         `json:"before_outcome,omitempty"`
	AfterOutcome  string         `json:"after_outcome,omitempty"`
	Before        *TraceEvent    `json:"before,omitempty"`
	After         *TraceEvent    `json:"after,omitempty"`
	Binding       *BindingChange `json:"binding,omitempty"`
}

func (o TraceOptions) matches(e TraceEvent) bool {
	return (o.Phase == "" || o.Phase == e.Phase) && (o.Section == "" || strings.EqualFold(o.Section, e.Section)) &&
		(o.Slot == "" || o.Slot == e.Slot) && (o.Variable == "" || strings.EqualFold(o.Variable, e.Variable)) && (o.View != "binding_history" || e.Slot != "")
}
func traceText(s string) string {
	s = strings.ToValidUTF8(s, "�")
	if len(s) > 1024 {
		s = strings.ToValidUTF8(s[:1021], "") + "…"
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

func (e *TraceEvent) display() *TraceEvent {
	if e == nil {
		return nil
	}
	out := *e
	out.Text = traceText(e.Text)
	out.Section = traceText(e.Section)
	out.Slot = traceText(e.Slot)
	out.Variable = traceText(e.Variable)
	out.Result = traceText(e.Result)
	out.Value = traceText(e.Value)
	return &out
}

func parseCommand(text string) TraceEvent {
	e := TraceEvent{Kind: "detail", Text: text}
	if section, cmd, ok := strings.Cut(text, "] "); ok && strings.HasPrefix(section, "[") {
		e.Section = section[1:]
		e.Text = cmd
		e.Kind = "command"
	}
	cmd := strings.ToLower(e.Text)
	lhs, rhs, assigned := strings.Cut(cmd, "=")
	key := strings.TrimSpace(lhs)
	switch {
	case cmd == "pre {" || cmd == "post {":
		e.Kind = "phase"
		e.Phase = key[:len(key)-2]
	case cmd == "else {":
		e.Kind = "else"
	case cmd == "}" || cmd == "} endif":
		e.Kind = "end"
	case strings.HasSuffix(cmd, ": true {"):
		e.Kind = "condition"
		e.Result = "true"
		e.Text = e.Text[:len(e.Text)-8]
	case strings.HasSuffix(cmd, ": false"):
		e.Kind = "condition"
		e.Result = "false"
		e.Text = e.Text[:len(e.Text)-7]
	case strings.HasPrefix(cmd, "draw") || strings.HasPrefix(cmd, "dispatch"):
		e.Kind = "draw"
	case key == "handling":
		e.Kind = "handling"
		e.Result = strings.TrimSpace(rhs)
	case key == "run":
		e.Kind = "run"
	case key == "checktextureoverride":
		e.Kind = "check"
		if slot := strings.TrimSpace(rhs); validSlot(slot) {
			e.Slot = slot
		}
	case assigned && validSlot(key):
		e.Kind = "binding"
		e.Slot = key
		e.Result = "requested"
	case assigned && strings.HasPrefix(key, "$"):
		e.Kind = "variable"
		e.Variable = key
	case assigned && key == "":
		e.Kind = "value"
		e.Value = strings.TrimSpace(e.Text[1:])
	}
	return e
}

func (idx *Index) Trace(ctx context.Context, id string, o TraceOptions, read ReadBuffer) (Trace, error) {
	var out Trace
	d, ok := idx.Draw(id)
	if !ok {
		return out, errors.New("UNKNOWN_DRAW")
	}
	if !slices.Contains([]string{"", "tree", "binding_history", "first_difference"}, o.View) ||
		o.Slot != "" && !validSlot(o.Slot) ||
		o.Phase != "" && o.Phase != "pre" && o.Phase != "post" ||
		o.Limit < 0 ||
		o.Limit > 200 ||
		o.Offset < 0 {
		return out, errors.New("INVALID_ARGUMENT: check trace filters and page size")
	}
	out = Trace{Draw: id, API: idx.API, Skipped: d.Skipped, Source: "draw"}
	out.Issues = slices.Clone(idx.BindingIssues)
	for _, b := range d.Bindings {
		if o.Variable == "" && o.Section == "" && o.Phase == "" && (o.Slot == "" || o.Slot == b.Slot) {
			b.Files = nil
			out.Observed = append(out.Observed, b)
		}
	}
	if f, found := idx.metadata["commands.jsonl"]; found {
		return idx.commandTrace(ctx, d, o, f, read, out)
	}
	span, ok := idx.TraceRange(id)
	if !ok {
		out.Issues = append(out.Issues, "COMMANDS_NOT_RECORDED")
		return out, nil
	}
	if span.End-span.Start > 8<<20 {
		return out, errors.New("TRACE_LIMIT: draw log exceeds 8 MiB")
	}
	parent, _, mod := strings.Cut(id, "/")
	if mod {
		out.Issues = append(out.Issues, "PARENT_DRAW_SCOPE")
	}
	out.Source = "log"
	out.Issues = append(out.Issues, "REQUESTS_ONLY")
	start := idx.byID[parent] + 1
	err := read(File{Name: "log.txt", Bytes: idx.LogBytes}, func(r io.ReaderAt) error {
		scanner := bufio.NewScanner(io.NewSectionReader(r, span.Start, span.End-span.Start))
		scanner.Buffer(make([]byte, 4096), 1<<20)
		var stack []TraceEvent
		var last TraceEvent
		seq := 0
		for scanner.Scan() {
			body, ok := strings.CutPrefix(scanner.Text(), parent+" 3DMigoto")
			if !ok {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			seq++
			if seq > 100000 || len(stack) > 256 {
				return errors.New("TRACE_LIMIT: too many events or nested commands")
			}
			e := parseCommand(strings.TrimSpace(body))
			e.Seq = seq
			if e.Kind == "end" {
				if len(stack) == 0 {
					if !slices.Contains(out.Issues, "UNMATCHED_END") {
						out.Issues = append(out.Issues, "UNMATCHED_END")
					}
				} else {
					stack = stack[:len(stack)-1]
				}
				continue
			}
			e.Depth = len(stack)
			if e.Depth > 0 {
				block := stack[e.Depth-1]
				e.Parent = block.Seq
				if e.Phase == "" {
					e.Phase = block.Phase
				}
				if e.Section == "" && e.Kind != "phase" {
					e.Section = block.Section
				}
			}
			if e.Kind == "value" || e.Kind == "detail" {
				if last.Depth == e.Depth && last.Phase == e.Phase {
					e.Section, e.Slot, e.Variable = last.Section, last.Slot, last.Variable
				}
			}
			if e.Kind == "draw" && start < len(idx.Draws) {
				next := idx.Draws[start]
				if strings.HasPrefix(next.ID, parent+"/mod") && strings.Contains(e.Text, next.Kind+"(") {
					e.Draw = next.ID
					start++
				}
			}
			if e.Kind == "phase" || e.Kind == "else" || e.Kind == "condition" && e.Result == "true" {
				stack = append(stack, e)
			}
			if o.matches(e) {
				out.Events = append(out.Events, e)
			}
			last = e
		}
		if len(stack) != 0 {
			out.Issues = append(out.Issues, "INCOMPLETE_NESTING")
		}
		return scanner.Err()
	})
	out.Total = len(out.Events)
	return out, err
}

func (t *Trace) Page(o TraceOptions) {
	if o.Limit == 0 {
		o.Limit = 50
	}
	start := min(o.Offset, len(t.Events))
	t.Events = t.Events[start:min(start+o.Limit, len(t.Events))]
	for i := range t.Events {
		t.Events[i] = *t.Events[i].display()
	}
}

func (t *Trace) Compare(other Trace) {
	defer func() { t.Events = nil }()
	for _, issue := range other.Issues {
		if !slices.Contains(t.Issues, issue) {
			t.Issues = append(t.Issues, issue)
		}
	}
	if t.Source != other.Source {
		t.Issues = append(t.Issues, "DIFFERENT_TRACE_SOURCES")
	} else {
		for i := range max(len(t.Events), len(other.Events)) {
			var a, b *TraceEvent
			if i < len(t.Events) {
				a = &t.Events[i]
			}
			if i < len(other.Events) {
				b = &other.Events[i]
			}
			if a != nil && b != nil && a.Kind == b.Kind && a.Section == b.Section && a.Phase == b.Phase &&
				a.Depth == b.Depth &&
				a.Text == b.Text &&
				a.Result == b.Result &&
				a.Slot == b.Slot &&
				a.Variable == b.Variable &&
				a.Value == b.Value {
				continue
			}
			t.Difference = &TraceDifference{Before: a.display(), After: b.display()}
			return
		}
	}
	if t.Outcome != other.Outcome && t.Source == other.Source {
		t.Difference = &TraceDifference{BeforeOutcome: t.Outcome, AfterOutcome: other.Outcome}
		return
	}
	if t.Outcome == "" && other.Outcome == "" && t.Skipped != other.Skipped {
		before, after := "not_skipped", "skipped"
		if t.Skipped {
			before, after = after, before
		}
		t.Difference = &TraceDifference{BeforeOutcome: before, AfterOutcome: after}
		return
	}
	changes, incomplete := (Draw{Bindings: t.Observed}).BindingChanges(Draw{Bindings: other.Observed})
	if incomplete {
		t.Issues = append(t.Issues, "INCOMPLETE_BINDING_METADATA")
	}
	if len(changes) > 0 {
		t.Difference = &TraceDifference{Binding: &changes[0]}
	}
}
