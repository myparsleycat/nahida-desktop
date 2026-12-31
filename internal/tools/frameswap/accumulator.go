package frameswap

import (
	"slices"
	"strings"

	"nahida.live/desktop/internal/modini"
)

// Accumulator is a fractional playback cursor sampled by a frame selector.
// Stops are frames before a control-flow boundary, where the next pose is
// not necessarily the next numbered resource.
type Accumulator struct {
	Variable string
	Stops    map[int]bool
}

// AddAccumulators is opt-in: consumers that need a fixed rate cannot use
// a cursor whose speed and loop boundaries change during playback.
func (m *ClockMatches) AddAccumulators(file *File, loaded []*File) {
	var present *Section
	for _, section := range file.Sections {
		if strings.EqualFold(section.Name, "Present") {
			if present != nil {
				return
			}
			present = section
		}
	}
	if present == nil {
		return
	}
	for _, stmt := range present.Body {
		if stmt.Kind != StatementPlain {
			continue
		}
		match := clockLineRE.FindStringSubmatch(stmt.Text)
		if match == nil || strings.HasPrefix(strings.ToLower(match[1]), "post") {
			continue
		}
		expr, ok := ParseExpr(match[3])
		if !ok || expr.op != "//" || expr.right.leaf != "1" {
			continue
		}
		cursor := counterVariableRE.FindStringSubmatch(expr.left.leaf)
		if cursor == nil {
			continue
		}
		name := strings.ToLower(match[2])
		c := &Clock{
			File:        file,
			Variable:    name,
			Line:        stmt.Line,
			Accumulator: &Accumulator{Variable: strings.ToLower(cursor[1]), Stops: map[int]bool{}},
		}
		if !c.selectionRange() {
			continue
		}
		part := file.Rel + ": $" + match[2]
		if AssignedElsewhere(loaded, file, name, true, stmt.Line) {
			m.add(nil, part, ReasonClockWrittenElsewhere, "")
			continue
		}
		if !c.validAccumulator(loaded, present) {
			m.add(nil, part, ReasonClockUnsupported, match[3])
			continue
		}
		m.add(c, part, "", "")
	}
}

func (c *Clock) selectionRange() bool {
	clocks := map[string]*Clock{c.Variable: c}
	for _, section := range c.File.Sections {
		if strings.EqualFold(section.Name, "Present") {
			continue
		}
		modini.Walk(section.Body, func(s *Statement) {
			if s.Kind != StatementIf {
				return
			}
			for _, branch := range s.Branches {
				_, frame, ok := FrameCondition(branch.Cond, clocks)
				if !ok || frame < 0 || frame > 1<<20 {
					continue
				}
				if c.Frames == 0 {
					c.Start, c.Frames = frame, 1
				} else {
					end := max(c.Start+c.Frames, frame+1)
					c.Start = min(c.Start, frame)
					c.Frames = end - c.Start
				}
			}
		})
	}
	return c.Frames >= 2
}

func (c *Clock) validAccumulator(loaded []*File, present *Section) bool {
	a := c.Accumulator
	constants := ConstantValues(c.File, loaded)
	var writes []int
	fractional := false
	var visit func([]*Statement, string) bool
	visit = func(body []*Statement, condition string) bool {
		for _, stmt := range body {
			before := len(writes)
			for _, b := range stmt.Branches {
				if !visit(b.Body, b.Cond) {
					return false
				}
			}
			if len(writes) != before {
				for _, b := range stmt.Branches {
					if !c.recordBoundaries(b.Cond, constants) {
						return false
					}
				}
			}
			value, assigned := counterAssignment(stmt, a.Variable, false)
			if !assigned {
				continue
			}
			if stmt.Line >= c.Line {
				return false
			}
			writes = append(writes, stmt.Line)
			expr, ok := ParseExpr(value)
			if !ok {
				return false
			}
			if _, reset := EvalInt(expr, constants); reset {
				continue
			}
			if expr.op != "+" || !strings.EqualFold(expr.left.leaf, "$"+a.Variable) {
				return false
			}
			step := expr.right
			if n, constant := step.Eval(constants); constant {
				if !(n > 0 && n <= 1) {
					return false
				}
				fractional = fractional || n < 1
			} else {
				if step.op != "/" || step.left.leaf != "1" || !counterVariableRE.MatchString(step.right.leaf) {
					return false
				}
				if _, known := step.right.Eval(constants); known {
					return false
				}
				fractional = true
			}

			// A guarded increment can reset to any frame on the other branch.
			if condition != "" {
				left, _, found := strings.Cut(condition, "<")
				if !found {
					return false
				}
				next, ok := ParseExpr(left)
				if !ok || !strings.EqualFold(next.String(), expr.String()) {
					return false
				}
			}
		}
		return true
	}
	return visit(present.Body, "") && fractional && !AssignedElsewhere(loaded, c.File, a.Variable, true, writes...)
}

// A separate test after the increment can wrap the cursor before sampling.
// A boundary in any playback mode excludes that transition for all modes.
func (c *Clock) recordBoundaries(condition string, constants map[string]float64) bool {
	cursor, selector := "$"+c.Accumulator.Variable, "$"+c.Variable
	for clause := range strings.SplitSeq(strings.ToLower(condition), "&&") {
		tokens := exprTokenRE.FindAllString(clause, -1)
		if !slices.Contains(tokens, cursor) && !slices.Contains(tokens, selector) {
			continue
		}
		clause = unwrapCond(clause)
		var left, right string
		for _, op := range []string{">=", "==", "<"} {
			if lhs, rhs, ok := strings.Cut(clause, op); ok {
				left, right = lhs, rhs
				break
			}
		}
		lhs, ok := ParseExpr(left)
		if !ok {
			return false
		}
		if lhs.op == "+" {
			lhs = lhs.left
		}
		if lhs.leaf != cursor && lhs.leaf != selector {
			return false
		}
		rhs, ok := ParseExpr(right)
		if !ok {
			return false
		}
		end, ok := EvalInt(rhs, constants)
		if !ok {
			return false
		}
		c.Accumulator.Stops[end-1] = true
	}
	return true
}
