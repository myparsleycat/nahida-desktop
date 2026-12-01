package frameinterp

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// clock is a frame clock: a [Present] assignment of the form
// $v = (time * F % N + S) // 1 that picks frame S..S+N-1 every frame.
type clock struct {
	file *iniFile
	// variable is the lowercase name without $.
	variable string
	// line is the assignment's line in file; post tells whether it runs
	// after Present.
	line int
	post bool
	// rate is time * F, written back as an expression; frames is N.
	rate        string
	frames      int
	start       int
	frameValues map[int]bool
}

var clockLineRE = regexp.MustCompile(`(?i)^(post\s+|pre\s+)?\$([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.+)$`)

// exprNode is a parsed 3DMigoto expression.
type exprNode struct {
	op          string
	left, right *exprNode
	// leaf holds a number, a $variable or time.
	leaf string
}

type exprParser struct {
	tokens []string
	at     int
}

var exprTokenRE = regexp.MustCompile(`//|\$\\?[A-Za-z_][A-Za-z0-9_\\]*|\d+(?:\.\d+)?|[A-Za-z_]+|[-+*/%()]`)

func parseExpr(text string) (*exprNode, bool) {
	clean := strings.Join(strings.Fields(text), " ")
	tokens := exprTokenRE.FindAllString(clean, -1)
	if strings.ReplaceAll(strings.Join(tokens, ""), " ", "") != strings.ReplaceAll(clean, " ", "") {
		return nil, false
	}
	p := &exprParser{tokens: tokens}
	node, ok := p.additive()
	return node, ok && p.at == len(tokens)
}

func (p *exprParser) peek() string {
	if p.at < len(p.tokens) {
		return p.tokens[p.at]
	}
	return ""
}

func (p *exprParser) additive() (*exprNode, bool) {
	left, ok := p.multiplicative()
	for ok && (p.peek() == "+" || p.peek() == "-") {
		op := p.tokens[p.at]
		p.at++
		var right *exprNode
		right, ok = p.multiplicative()
		left = &exprNode{op: op, left: left, right: right}
	}
	return left, ok
}

func (p *exprParser) multiplicative() (*exprNode, bool) {
	left, ok := p.primary()
	for ok && (p.peek() == "*" || p.peek() == "/" || p.peek() == "%" || p.peek() == "//") {
		op := p.tokens[p.at]
		p.at++
		var right *exprNode
		right, ok = p.primary()
		left = &exprNode{op: op, left: left, right: right}
	}
	return left, ok
}

func (p *exprParser) primary() (*exprNode, bool) {
	token := p.peek()
	switch {
	case token == "(":
		p.at++
		node, ok := p.additive()
		if !ok || p.peek() != ")" {
			return nil, false
		}
		p.at++
		return node, true
	case token == "" || strings.ContainsAny(token, "+-*/%)"):
		return nil, false
	}
	p.at++
	return &exprNode{leaf: token}, true
}

func (n *exprNode) String() string {
	if n.op == "" {
		return n.leaf
	}
	return "(" + n.left.String() + " " + n.op + " " + n.right.String() + ")"
}

func (n *exprNode) hasTime() bool {
	if n == nil {
		return false
	}
	if n.op == "" {
		return strings.EqualFold(n.leaf, "time")
	}
	return n.left.hasTime() || n.right.hasTime()
}

// isRate reports a product with time as exactly one factor and constants or
// variables as the others.
func (n *exprNode) isRate() bool {
	times := 0
	var visit func(*exprNode) bool
	visit = func(node *exprNode) bool {
		switch node.op {
		case "":
			if strings.EqualFold(node.leaf, "time") {
				times++
			}
			return true
		case "*":
			return visit(node.left) && visit(node.right)
		case "/":
			return visit(node.left) && !node.right.hasTime() && visit(node.right)
		}
		return false
	}
	return visit(n) && times == 1
}

// eval evaluates a constant expression over the values of constants.
func (n *exprNode) eval(constants map[string]float64) (float64, bool) {
	if n.op == "" {
		if strings.HasPrefix(n.leaf, "$") {
			value, ok := constants[strings.ToLower(strings.TrimPrefix(n.leaf, "$"))]
			return value, ok
		}
		value, err := strconv.ParseFloat(n.leaf, 64)
		return value, err == nil
	}
	left, ok := n.left.eval(constants)
	if !ok {
		return 0, false
	}
	right, ok := n.right.eval(constants)
	if !ok {
		return 0, false
	}
	switch n.op {
	case "+":
		return left + right, true
	case "-":
		return left - right, true
	case "*":
		return left * right, true
	case "/":
		return left / right, right != 0
	case "//":
		return math.Floor(left / right), right != 0
	case "%":
		return math.Mod(left, right), right != 0
	}
	return 0, false
}

func evalInt(n *exprNode, constants map[string]float64) (int, bool) {
	value, ok := n.eval(constants)
	if !ok || value != math.Trunc(value) || math.Abs(value) > 1<<20 {
		return 0, false
	}
	return int(value), true
}

// constantValues returns the [Constants] variables of file given a literal
// value that no other statement assigns. Persisted variables are left out,
// since their saved value replaces the declared one.
func constantValues(file *iniFile, loaded []*iniFile) map[string]float64 {
	declared := make(map[string]float64)
	for _, section := range file.sections {
		if !strings.EqualFold(section.name, "Constants") {
			continue
		}
		for _, stmt := range section.body {
			if stmt.kind != statementPlain {
				continue
			}
			match := constantDeclRE.FindStringSubmatch(stmt.text)
			if match == nil {
				continue
			}
			name := strings.ToLower(match[1])
			value, err := strconv.ParseFloat(strings.TrimSpace(match[2]), 64)
			if err == nil && !assignedElsewhere(loaded, file, name, stmt.line, false) {
				declared[name] = value
			}
		}
	}
	return declared
}

var constantDeclRE = regexp.MustCompile(`(?i)^global\s+\$([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.+)$`)

// findClocks returns the frame clocks of file, and for every [Present]
// assignment of a time expression that is not one, why.
func findClocks(file *iniFile, loaded []*iniFile) ([]*clock, []Kept) {
	var clocks []*clock
	var kept []Kept
	constants := constantValues(file, loaded)
	for _, section := range file.sections {
		if !strings.EqualFold(section.name, "Present") {
			continue
		}
		walk(section.body, func(s *statement) {
			if s.kind != statementPlain {
				return
			}
			match := clockLineRE.FindStringSubmatch(s.text)
			if match == nil {
				return
			}
			expr, ok := parseExpr(match[3])
			if !ok || !expr.hasTime() {
				return
			}
			name := strings.ToLower(match[2])
			c, reason := parseClock(expr, constants)
			part := file.rel + ": $" + match[2]
			if reason != "" {
				if selectsFrames(file, name) {
					kept = append(kept, Kept{Part: part, Reason: reason, Detail: strings.TrimSpace(match[3])})
				}
				return
			}
			if assignedElsewhere(loaded, file, name, s.line, true) {
				kept = append(kept, Kept{Part: part, Reason: ReasonClockWrittenElsewhere})
				return
			}
			c.file, c.variable, c.line = file, name, s.line
			c.post = strings.HasPrefix(strings.ToLower(match[1]), "post")
			clocks = append(clocks, c)
		})
	}
	return clocks, kept
}

// selectsFrames reports a $name == k condition in the file, which makes a
// time variable the converter rejects worth reporting.
func selectsFrames(file *iniFile, name string) bool {
	pattern := regexp.MustCompile(`(?i)\$` + regexp.QuoteMeta(name) + `\s*==\s*-?\d+\b`)
	return slices.ContainsFunc(file.text.lines, func(line string) bool {
		return pattern.MatchString(statementText(line))
	})
}

func assignedElsewhere(loaded []*iniFile, file *iniFile, name string, line int, allowInitializer bool) bool {
	variable := regexp.QuoteMeta(name)
	pattern := regexp.MustCompile(`(?i)^(?:post\s+|pre\s+|global\s+|persist\s+|local\s+)*\$` + variable + `\s*=`)
	declaration := regexp.MustCompile(`(?i)^global\s+(?:persist\s+)?\$` + variable + `(?:\s*=|$)`)
	namespaced := regexp.MustCompile(`(?i)\$\\[^=\s]*\\` + regexp.QuoteMeta(name) + `\s*=`)
	for _, other := range loaded {
		for _, section := range other.sections {
			constants := strings.EqualFold(section.name, "Constants")
			for index := section.header + 1; index < section.end; index++ {
				if other == file && index == line {
					continue
				}
				text := statementText(other.text.lines[index])
				if namespaced.MatchString(text) {
					return true
				}
				if other != file {
					continue
				}
				if constants && declaration.MatchString(text) {
					if !allowInitializer {
						return true
					}
					continue
				}
				if pattern.MatchString(text) {
					return true
				}
			}
		}
	}
	return false
}

// parseClock matches (rate % frames + start) // 1 and its variants without
// a start or with the start first.
func parseClock(expr *exprNode, constants map[string]float64) (*clock, string) {
	if expr.op != "//" || expr.right.op != "" || expr.right.leaf != "1" {
		return nil, ReasonClockUnsupported
	}
	inner := expr.left
	var mod, start *exprNode
	switch {
	case inner.op == "%":
		mod = inner
	case inner.op == "+" && inner.left.op == "%":
		mod, start = inner.left, inner.right
	case inner.op == "+" && inner.right.op == "%":
		mod, start = inner.right, inner.left
	default:
		return nil, ReasonClockUnsupported
	}
	if !mod.left.isRate() || mod.right.hasTime() || (start != nil && start.hasTime()) {
		return nil, ReasonClockUnsupported
	}
	frames, ok := evalInt(mod.right, constants)
	if !ok {
		return nil, ReasonClockRangeMutable
	}
	first := 0
	if start != nil {
		if first, ok = evalInt(start, constants); !ok {
			return nil, ReasonClockRangeMutable
		}
	}
	if frames < 2 {
		return nil, ReasonTooFewFrames
	}
	values := make(map[int]bool, frames)
	for k := range frames {
		values[first+k] = true
	}
	return &clock{rate: mod.left.String(), frames: frames, start: first, frameValues: values}, ""
}

// phaseExpr is the expression of the clock's phase inside its frame range,
// whose integer part is the frame shown minus the start.
func (c *clock) phaseExpr() string {
	return fmt.Sprintf("%s %% %d", c.rate, c.frames)
}
