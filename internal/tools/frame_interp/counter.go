package frameinterp

import (
	"fmt"
	"regexp"
	"strings"
)

type counterClock struct {
	variable string
	period   int
}

const counterVariable = `[A-Za-z_][A-Za-z0-9_]*`
const counterValue = `(?:\$` + counterVariable + `|[+-]?\d+(?:\.\d+)?)`

var (
	counterGateRE     = regexp.MustCompile(`^\$(` + counterVariable + `)\s*%\s*(` + counterValue + `)\s*==\s*0$`)
	counterRangeRE    = regexp.MustCompile(`^\$(` + counterVariable + `)\s*<\s*(` + counterValue + `)$`)
	counterVariableRE = regexp.MustCompile(`^\$(` + counterVariable + `)$`)
)

func findCounterClocks(
	file *iniFile, loaded []*iniFile, section *iniSection, constants map[string]float64,
) ([]*clock, []Kept) {
	var clocks []*clock
	var kept []Kept
	for _, gate := range section.body {
		if gate.kind != statementIf || len(gate.branches[0].body) == 0 {
			continue
		}
		match := counterGateRE.FindStringSubmatch(unwrapCond(gate.branches[0].cond))
		loop := gate.branches[0].body[0]
		if match == nil || loop.kind != statementIf {
			continue
		}
		bound := counterRangeRE.FindStringSubmatch(unwrapCond(loop.branches[0].cond))
		if bound == nil || !selectsFrames(file, bound[1]) {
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
		if reason != "" {
			kept = append(kept, Kept{Part: file.rel + ": $" + bound[1], Reason: reason, Detail: detail})
			continue
		}
		clocks = append(clocks, c)
	}
	return clocks, kept
}

func parseCounterClock(
	file *iniFile, loaded []*iniFile, section *iniSection, gate, loop *statement,
	constants map[string]float64, counter, frame, periodValue, endValue string,
) (*clock, string, string) {
	if counter == frame || len(gate.branches) != 1 || len(gate.branches[0].body) != 1 ||
		len(loop.branches) != 2 || !loop.branches[1].isElse ||
		len(loop.branches[0].body) != 1 || len(loop.branches[1].body) != 1 {
		return nil, ReasonClockUnsupported, gate.text
	}
	advance, reset := loop.branches[0].body[0], loop.branches[1].body[0]
	startValue, ok := counterAssignment(reset, frame, false)
	if !ok || !incrementsCounter(advance, frame, false) {
		return nil, ReasonClockUnsupported, loop.text
	}
	var tick *statement
	for _, stmt := range section.body {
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
		return nil, reason, gate.text
	}
	start, reason := counterBound(unwrapCond(startValue), constants)
	if reason != "" {
		return nil, reason, reset.text
	}
	end, reason := counterBound(endValue, constants)
	if reason != "" {
		return nil, reason, loop.text
	}
	frames := end - start + 1
	if frames < 2 {
		return nil, ReasonTooFewFrames, fmt.Sprintf("%d..%d", start, end)
	}
	// 3DMigoto and the shader use float32. The last fractional phase must not round up to the next frame.
	if period < 2 || frames > 1<<20 || float32(frames-1)+float32(period-1)/float32(period) >= float32(frames) {
		return nil, ReasonClockUnsupported, fmt.Sprintf("%d..%d, period %d", start, end, period)
	}

	initialCounter, counterDecl, counterOK := counterInitializer(file, counter)
	initialFrame, frameDecl, frameOK := counterInitializer(file, frame)
	if !counterOK || initialCounter < 0 || !frameOK || initialFrame < start || initialFrame > end {
		return nil, ReasonClockUnsupported, fmt.Sprintf(
			"initial $%s or $%s, frame range %d..%d",
			counter,
			frame,
			start,
			end,
		)
	}
	if assignedElsewhere(loaded, file, counter, false, counterDecl, tick.line) {
		return nil, ReasonClockWrittenElsewhere, "$" + counter
	}
	if assignedElsewhere(loaded, file, frame, false, frameDecl, advance.line, reset.line) {
		return nil, ReasonClockWrittenElsewhere, "$" + frame
	}

	return &clock{
		file: file, variable: frame, line: gate.end, counter: &counterClock{variable: counter, period: period},
		start: start, frames: frames, initialFrame: initialFrame - start,
	}, "", ""
}

func counterAssignment(stmt *statement, variable string, post bool) (string, bool) {
	if stmt.kind == statementPlain {
		match := clockLineRE.FindStringSubmatch(stmt.text)
		if match != nil && strings.EqualFold(match[2], variable) &&
			strings.EqualFold(strings.TrimSpace(match[1]), "post") == post {
			return match[3], true
		}
	}
	return "", false
}

func incrementsCounter(stmt *statement, variable string, post bool) bool {
	value, ok := counterAssignment(stmt, variable, post)
	if !ok {
		return false
	}
	expr, ok := parseExpr(value)
	return ok && expr.op == "+" && strings.EqualFold(expr.left.leaf, "$"+variable) && expr.right.leaf == "1"
}

func counterBound(value string, constants map[string]float64) (int, string) {
	if match := counterVariableRE.FindStringSubmatch(value); match != nil {
		if _, ok := constants[strings.ToLower(match[1])]; !ok {
			return 0, ReasonClockRangeMutable
		}
	}
	n, ok := evalInt(&exprNode{leaf: value}, constants)
	if !ok {
		return 0, ReasonClockUnsupported
	}
	return n, ""
}

func counterInitializer(file *iniFile, variable string) (value, line int, ok bool) {
	for _, section := range file.sections {
		if !strings.EqualFold(section.name, "Constants") {
			continue
		}
		for _, stmt := range section.body {
			if stmt.kind != statementPlain {
				continue
			}
			match := constantDeclRE.FindStringSubmatch(stmt.text)
			if match != nil && strings.EqualFold(match[1], variable) {
				value, ok = evalInt(&exprNode{leaf: strings.TrimSpace(match[2])}, nil)
				return value, stmt.line, ok
			}
		}
	}
	return 0, 0, false
}
