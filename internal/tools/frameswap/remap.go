package frameswap

import (
	"math"
	"slices"
	"strings"

	"nahida.live/desktop/internal/modini"
)

// SourceFrame maps a zero-based playback slot to the zero-based resource index.
func (c *Clock) SourceFrame(slot int) int {
	if c.sourceFrames == nil {
		return slot
	}
	return c.sourceFrames[slot]
}

// ParseFrameRemaps recovers resource selections from the Constants and Present sections of a converted INI.
func ParseFrameRemaps(text *modini.Document) map[string]*Clock {
	file := &File{Text: text, Sections: text.CommandSections()}
	file.indexVariables()
	clocks, _ := FindAnimationClocks(file, []*File{file}).Resolve(nil)
	remaps := make(map[string]*Clock)
	for _, c := range clocks {
		if c.sourceFrames != nil {
			remaps[c.Variable] = c
		}
	}
	return remaps
}

// A rule outside the clock's guard could also run when the clock did not advance.
func afterClock(body []*Statement, line int) []*Statement {
	for i, stmt := range body {
		if stmt.Line == line {
			return body[i+1:]
		}
		if stmt.Line < line && line < stmt.End {
			for _, branch := range stmt.Branches {
				if tail := afterClock(branch.Body, line); tail != nil {
					return tail
				}
			}
		}
	}
	return nil
}

func (c *Clock) resolveRemap(section *Section, loaded []*File, constants map[string]float64) bool {
	tail := afterClock(section.Body, c.Line)
	writes := c.File.writes[c.Variable]
	var rules []*Statement
	expressions := make(map[int]*Expr)
	c.remapBlocks = make(map[int]bool)
	for _, stmt := range tail {
		// Both the statement tree and the write index are in source order.
		for len(writes) > 0 && writes[0].line < stmt.Line {
			writes = writes[1:]
		}
		if len(writes) == 0 {
			break
		}
		if writes[0].line > max(stmt.Line, stmt.End) {
			continue
		}
		valid := true
		modini.Walk([]*Statement{stmt}, func(s *Statement) {
			if !valid {
				return
			}
			if s.Kind == StatementIf {
				c.remapBlocks[s.Line] = true
				for _, b := range s.Branches {
					if !b.IsElse {
						expressions[b.Line], valid = parseExpr(b.Cond, true)
						if !valid {
							return
						}
					}
				}
				return
			}
			m := clockLineRE.FindStringSubmatch(s.Text)
			if m == nil || !strings.EqualFold(m[2], c.Variable) ||
				strings.EqualFold(strings.TrimSpace(m[1]), "post") != c.Post {
				valid = false
				return
			}
			expressions[s.Line], valid = parseExpr(m[3], true)
		})
		if !valid {
			return false
		}
		rules = append(rules, stmt)
	}
	if len(rules) == 0 || assignedOutside(loaded, c.File, c.Variable, true, func(line int) bool {
		return line == c.Line || expressions[line] != nil
	}) {
		return false
	}

	defer delete(constants, c.Variable)
	c.sourceFrames = make([]int, c.Frames)
	for i := range c.sourceFrames {
		constants[c.Variable] = float64(c.Start + i)
		if !applyRemap(rules, expressions, constants, c.Variable) {
			return false
		}
		frame := constants[c.Variable] - float64(c.Start)
		if frame < 0 || frame >= float64(c.Frames) || math.Trunc(frame) != frame {
			return false
		}
		c.sourceFrames[i] = int(frame)
	}

	// A guarded clock may dispatch before its first update, using the declared initial pose.
	return slices.ContainsFunc(section.Body, func(s *Statement) bool { return s.Line == c.Line }) ||
		c.SourceFrame(c.InitialFrame) == c.InitialFrame
}

func applyRemap(body []*Statement, expressions map[int]*Expr, values map[string]float64, variable string) bool {
	for _, s := range body {
		if s.Kind == StatementPlain {
			value, ok := evalExpr[float32](expressions[s.Line], values, nil)
			if !ok {
				return false
			}
			values[variable] = float64(value)
			continue
		}
		for _, branch := range s.Branches {
			if !branch.IsElse {
				condition, ok := evalExpr[float32](expressions[branch.Line], values, nil)
				if !ok || math.IsNaN(float64(condition)) || math.IsInf(float64(condition), 0) {
					return false
				}
				if condition == 0 {
					continue
				}
			}
			if !applyRemap(branch.Body, expressions, values, variable) {
				return false
			}
			break
		}
	}
	return true
}
