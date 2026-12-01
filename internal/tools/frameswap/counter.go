package frameswap

import (
	"fmt"
	"regexp"
	"strings"
)

type Counter struct {
	Variable string
	Period   int
}

const counterVariable = `[A-Za-z_][A-Za-z0-9_]*`
const counterValue = `(?:\$` + counterVariable + `|[+-]?\d+(?:\.\d+)?)`

var (
	counterGateRE     = regexp.MustCompile(`^\$(` + counterVariable + `)\s*%\s*(` + counterValue + `)\s*==\s*0$`)
	counterRangeRE    = regexp.MustCompile(`^\$(` + counterVariable + `)\s*<\s*(` + counterValue + `)$`)
	counterVariableRE = regexp.MustCompile(`^\$(` + counterVariable + `)$`)
)

func findCounterClocks(
	matches *ClockMatches, file *File, loaded []*File, section *Section, constants map[string]float64,
) {
	for _, gate := range section.Body {
		if gate.Kind != StatementIf || len(gate.Branches[0].Body) == 0 {
			continue
		}
		match := counterGateRE.FindStringSubmatch(unwrapCond(gate.Branches[0].Cond))
		loop := gate.Branches[0].Body[0]
		if match == nil || loop.Kind != StatementIf {
			continue
		}
		bound := counterRangeRE.FindStringSubmatch(unwrapCond(loop.Branches[0].Cond))
		if bound == nil || !SelectsFrames(file, bound[1]) {
			continue
		}

		counter, frame := strings.ToLower(match[1]), strings.ToLower(bound[1])
		c, reason, detail := parseCounterClock(
			file,
			loaded,
			section,
			gate,
			loop,
			constants,
			counter,
			frame,
			match[2],
			bound[2],
		)
		matches.add(c, file.Rel+": $"+bound[1], reason, detail)
	}
}

func parseCounterClock(
	file *File, loaded []*File, section *Section, gate, loop *Statement,
	constants map[string]float64, counter, frame, periodValue, endValue string,
) (*Clock, string, string) {
	if counter == frame || len(gate.Branches) != 1 || len(gate.Branches[0].Body) != 1 ||
		len(loop.Branches) != 2 || !loop.Branches[1].IsElse ||
		len(loop.Branches[0].Body) != 1 || len(loop.Branches[1].Body) != 1 {
		return nil, ReasonClockUnsupported, gate.Text
	}
	advance, reset := loop.Branches[0].Body[0], loop.Branches[1].Body[0]
	startValue, ok := counterAssignment(reset, frame, false)
	if !ok || !incrementsCounter(advance, frame, false) {
		return nil, ReasonClockUnsupported, loop.Text
	}
	var tick *Statement
	for _, stmt := range section.Body {
		if incrementsCounter(stmt, counter, true) {
			tick = stmt
			break
		}
	}
	if tick == nil {
		return nil, ReasonClockUnsupported, "post $" + counter + " = $" + counter + " + 1"
	}

	period, reason := counterBound(periodValue, constants)
	if reason != "" {
		return nil, reason, gate.Text
	}
	start, reason := counterBound(unwrapCond(startValue), constants)
	if reason != "" {
		return nil, reason, reset.Text
	}
	end, reason := counterBound(endValue, constants)
	if reason != "" {
		return nil, reason, loop.Text
	}
	frames := end - start + 1
	if frames < 2 {
		return nil, ReasonTooFewFrames, fmt.Sprintf("%d..%d", start, end)
	}
	c := &Clock{
		File: file, Variable: frame, Line: gate.End, Counter: &Counter{Variable: counter, Period: period},
		Start: start, Frames: frames,
	}
	if period < 1 {
		return c, ReasonClockUnsupported, fmt.Sprintf("%d..%d, period %d", start, end, period)
	}

	initialCounter, counterDecl, counterOK := counterInitializer(file, counter)
	initialFrame, frameDecl, frameOK := counterInitializer(file, frame)
	if !counterOK || initialCounter < 0 || !frameOK || initialFrame < start || initialFrame > end {
		return c, ReasonClockUnsupported, fmt.Sprintf(
			"initial $%s or $%s, frame range %d..%d",
			counter,
			frame,
			start,
			end,
		)
	}
	if AssignedElsewhere(loaded, file, counter, false, counterDecl, tick.Line) {
		return c, ReasonClockWrittenElsewhere, "$" + counter
	}
	if AssignedElsewhere(loaded, file, frame, false, frameDecl, advance.Line, reset.Line) {
		return c, ReasonClockWrittenElsewhere, "$" + frame
	}

	c.InitialFrame = initialFrame - start
	return c, "", ""
}

func counterAssignment(stmt *Statement, variable string, post bool) (string, bool) {
	if stmt.Kind == StatementPlain {
		match := clockLineRE.FindStringSubmatch(stmt.Text)
		if match != nil && strings.EqualFold(match[2], variable) &&
			strings.EqualFold(strings.TrimSpace(match[1]), "post") == post {
			return match[3], true
		}
	}
	return "", false
}

func incrementsCounter(stmt *Statement, variable string, post bool) bool {
	value, ok := counterAssignment(stmt, variable, post)
	if !ok {
		return false
	}
	expr, ok := ParseExpr(value)
	return ok && expr.op == "+" && strings.EqualFold(expr.left.leaf, "$"+variable) && expr.right.leaf == "1"
}

func counterBound(value string, constants map[string]float64) (int, string) {
	if match := counterVariableRE.FindStringSubmatch(value); match != nil {
		if _, ok := constants[strings.ToLower(match[1])]; !ok {
			return 0, ReasonClockRangeMutable
		}
	}
	n, ok := EvalInt(&Expr{leaf: value}, constants)
	if !ok {
		return 0, ReasonClockUnsupported
	}
	return n, ""
}

func counterInitializer(file *File, variable string) (value, line int, ok bool) {
	for _, section := range file.Sections {
		if !strings.EqualFold(section.Name, "Constants") {
			continue
		}
		for _, stmt := range section.Body {
			if stmt.Kind != StatementPlain {
				continue
			}
			match := constantDeclRE.FindStringSubmatch(stmt.Text)
			if match != nil && strings.EqualFold(match[1], variable) {
				value, ok = EvalInt(&Expr{leaf: strings.TrimSpace(match[2])}, nil)
				return value, stmt.Line, ok
			}
		}
	}
	return 0, 0, false
}
