package frameswap

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type Clock struct {
	File *File
	// Variable is the lowercase name without $.
	Variable string
	// Line is the clock update, or the endif of the counter gate.
	Line int
	Post bool
	// Rate is the time expression of a time-based clock.
	Rate                 string
	Counter              *Counter
	Accumulator          *Accumulator
	Frames               int
	Start                int
	InitialFrame         int
	MayStartOutsideRange bool
	UnknownInitialFrame  bool
}

var clockLineRE = regexp.MustCompile(`(?i)^(post\s+|pre\s+)?\$([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.+)$`)

// Expr is a parsed 3DMigoto expression.
type Expr struct {
	op          string
	left, right *Expr
	// leaf holds a number, a $variable or time.
	leaf string
}

type exprParser struct {
	tokens []string
	at     int
}

var exprTokenRE = regexp.MustCompile(`//|\$\\?[A-Za-z_][A-Za-z0-9_\\]*|\d+(?:\.\d+)?|[A-Za-z_]+|[-+*/%()]`)

func ParseExpr(text string) (*Expr, bool) {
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

func (p *exprParser) additive() (*Expr, bool) {
	left, ok := p.multiplicative()
	for ok && (p.peek() == "+" || p.peek() == "-") {
		op := p.tokens[p.at]
		p.at++
		var right *Expr
		right, ok = p.multiplicative()
		left = &Expr{op: op, left: left, right: right}
	}
	return left, ok
}

func (p *exprParser) multiplicative() (*Expr, bool) {
	left, ok := p.primary()
	for ok && (p.peek() == "*" || p.peek() == "/" || p.peek() == "%" || p.peek() == "//") {
		op := p.tokens[p.at]
		p.at++
		var right *Expr
		right, ok = p.primary()
		left = &Expr{op: op, left: left, right: right}
	}
	return left, ok
}

func (p *exprParser) primary() (*Expr, bool) {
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
	return &Expr{leaf: token}, true
}

func (n *Expr) String() string {
	if n.op == "" {
		return n.leaf
	}
	return "(" + n.left.String() + " " + n.op + " " + n.right.String() + ")"
}

func (n *Expr) HasTime() bool {
	if n == nil {
		return false
	}
	if n.op == "" {
		return strings.EqualFold(n.leaf, "time")
	}
	return n.left.HasTime() || n.right.HasTime()
}

// IsRate reports a product with time as exactly one factor and constants or
// variables as the others.
func (n *Expr) IsRate() bool {
	times := 0
	var visit func(*Expr) bool
	visit = func(node *Expr) bool {
		switch node.op {
		case "":
			if strings.EqualFold(node.leaf, "time") {
				times++
			}
			return true
		case "*":
			return visit(node.left) && visit(node.right)
		case "/":
			return visit(node.left) && !node.right.HasTime() && visit(node.right)
		}
		return false
	}
	return visit(n) && times == 1
}

// RateVariables lists the variable factors of a rate accepted by IsRate, including repeated factors.
func (n *Expr) RateVariables() (multipliers, divisors []string) {
	var walk func(*Expr, bool)
	walk = func(node *Expr, divide bool) {
		if node.op != "" {
			walk(node.left, divide)
			walk(node.right, divide != (node.op == "/"))
		} else if name, ok := strings.CutPrefix(node.leaf, "$"); ok {
			if divide {
				divisors = append(divisors, strings.ToLower(name))
			} else {
				multipliers = append(multipliers, strings.ToLower(name))
			}
		}
	}
	walk(n, false)
	return
}

// Eval evaluates a constant expression over the values of constants.
func (n *Expr) Eval(constants map[string]float64) (float64, bool) {
	return n.eval(constants, nil)
}

func (n *Expr) EvalAtTime(constants map[string]float64, time float64) (float64, bool) {
	return n.eval(constants, &time)
}

func (n *Expr) eval(constants map[string]float64, time *float64) (float64, bool) {
	if n.op == "" {
		if time != nil && strings.EqualFold(n.leaf, "time") {
			return *time, true
		}
		if strings.HasPrefix(n.leaf, "$") {
			value, ok := constants[strings.ToLower(strings.TrimPrefix(n.leaf, "$"))]
			return value, ok
		}
		value, err := strconv.ParseFloat(n.leaf, 64)
		return value, err == nil
	}
	left, ok := n.left.eval(constants, time)
	if !ok {
		return 0, false
	}
	right, ok := n.right.eval(constants, time)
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

func EvalInt(n *Expr, constants map[string]float64) (int, bool) {
	value, ok := n.Eval(constants)
	if !ok || value != math.Trunc(value) || math.Abs(value) > 1<<20 {
		return 0, false
	}
	return int(value), true
}

// ConstantValues returns the [Constants] variables of file given a literal
// value that no other statement assigns. Persisted variables are left out,
// since their saved value replaces the declared one.
func ConstantValues(file *File, loaded []*File) map[string]float64 {
	declared := make(map[string]float64)
	for _, section := range file.Sections {
		if !strings.EqualFold(section.Name, "Constants") {
			continue
		}
		for _, stmt := range section.Body {
			if stmt.Kind != StatementPlain {
				continue
			}
			match := constantDeclRE.FindStringSubmatch(stmt.Text)
			if match == nil {
				continue
			}
			name := strings.ToLower(match[1])
			value, err := strconv.ParseFloat(strings.TrimSpace(match[2]), 64)
			if err == nil && !AssignedElsewhere(loaded, file, name, false, stmt.Line) {
				declared[name] = value
			}
		}
	}
	return declared
}

var constantDeclRE = regexp.MustCompile(`(?i)^global\s+\$([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.+)$`)

func FindClocks(file *File, loaded []*File) ClockMatches {
	var matches ClockMatches
	constants := ConstantValues(file, loaded)
	var present []*Section
	for _, section := range file.Sections {
		if strings.EqualFold(section.Name, "Present") {
			present = append(present, section)
		}
	}
	for _, section := range present {
		Walk(section.Body, func(s *Statement) {
			if s.Kind != StatementPlain {
				return
			}
			match := clockLineRE.FindStringSubmatch(s.Text)
			if match == nil {
				return
			}
			expr, ok := ParseExpr(match[3])
			if !ok || !expr.HasTime() {
				return
			}
			name := strings.ToLower(match[2])
			c, reason := ParseClock(expr, constants)
			part := file.Rel + ": $" + match[2]
			if reason != "" {
				if SelectsFrames(file, name) {
					matches.add(nil, part, reason, strings.TrimSpace(match[3]))
				}
				return
			}
			if AssignedElsewhere(loaded, file, name, true, s.Line) {
				matches.add(nil, part, ReasonClockWrittenElsewhere, "")
				return
			}
			c.File, c.Variable, c.Line = file, name, s.Line
			initial, known := initialClockValue(file, c.Variable, constants)
			c.UnknownInitialFrame = !known
			c.MayStartOutsideRange = !known || initial < c.Start || initial-c.Start >= c.Frames
			if !c.MayStartOutsideRange {
				c.InitialFrame = initial - c.Start
			}
			c.Post = strings.HasPrefix(strings.ToLower(match[1]), "post")
			matches.add(c, part, "", "")
		})
	}
	if len(present) == 1 {
		findCounterClocks(&matches, file, loaded, present[0], constants)
	}
	return matches
}

func initialClockValue(file *File, variable string, constants map[string]float64) (int, bool) {
	initial := 0
	for _, section := range file.Sections {
		if !strings.EqualFold(section.Name, "Constants") {
			continue
		}
		for _, stmt := range section.Body {
			fields := strings.Fields(strings.ToLower(strings.SplitN(stmt.Text, "=", 2)[0]))
			if len(fields) < 2 || fields[0] != "global" || fields[len(fields)-1] != "$"+variable {
				continue
			}
			if slices.Contains(fields, "persist") {
				return 0, false
			}
			if _, expr, ok := strings.Cut(stmt.Text, "="); ok {
				node, parsed := ParseExpr(expr)
				if !parsed {
					node = &Expr{leaf: strings.TrimSpace(expr)}
				}
				value, valid := EvalInt(node, constants)
				if !valid {
					return 0, false
				}
				initial = value
			}
		}
	}
	return initial, true
}

func SelectsFrames(file *File, name string) bool {
	pattern := regexp.MustCompile(`(?i)\$` + regexp.QuoteMeta(name) + `\s*==\s*-?\d+\b`)
	return slices.ContainsFunc(file.Text.Lines, func(line string) bool {
		return pattern.MatchString(StatementText(line))
	})
}

type variableWrite struct {
	line        int
	namespace   string
	initializer bool
	local       bool
}

func (f *File) indexVariables() {
	if len(f.Sections) == 0 {
		return
	}
	for _, line := range f.Text.Lines[:f.Sections[0].Header] {
		stmt := Statement{Kind: StatementPlain, Text: StatementText(line)}
		if stmt.Key() == "namespace" {
			f.Namespace = strings.ToLower(stmt.Value())
		}
	}

	f.writes = make(map[string][]variableWrite)
	for _, section := range f.Sections {
		constants := strings.EqualFold(section.Name, "Constants")
		if section.Body == nil {
			// Unbalanced blocks cannot establish where a local stops masking a global.
			for line := section.Header + 1; line < section.End; line++ {
				f.indexWrite(StatementText(f.Text.Lines[line]), line, constants, nil)
			}
			continue
		}
		f.indexBlock(section.Body, constants, nil)
	}
}

func (f *File) indexBlock(body []*Statement, constants bool, locals []string) {
	for _, stmt := range body {
		if stmt.Kind == StatementIf {
			for _, branch := range stmt.Branches {
				f.indexBlock(branch.Body, constants, locals)
			}
			continue
		}
		locals = f.indexWrite(stmt.Text, stmt.Line, constants, locals)
	}
}

func (f *File) indexWrite(text string, line int, constants bool, locals []string) []string {
	key, value, assigned := strings.Cut(text, "=")
	prefix, target, ok := strings.Cut(key, "$")
	if !ok || strings.HasPrefix(value, "=") {
		return locals
	}
	modifiers := strings.Fields(strings.ToLower(prefix))
	for _, word := range modifiers {
		switch word {
		case "pre", "post", "global", "persist", "local":
		default:
			return locals
		}
	}

	write := variableWrite{line: line, initializer: constants && slices.Contains(modifiers, "global")}
	name := strings.ToLower(strings.TrimSpace(target))
	if path, qualified := strings.CutPrefix(name, "\\"); qualified {
		if last := strings.LastIndexByte(path, '\\'); last >= 0 {
			write.namespace, name = path[:last], path[last+1:]
		}
	} else if slices.Contains(modifiers, "local") {
		locals = append(locals, name)
		write.local = true
	} else {
		write.local = slices.Contains(locals, name)
	}
	if assigned || write.initializer {
		f.writes[name] = append(f.writes[name], write)
	}
	return locals
}

func (f *File) WritesQualified(namespace, variable string) bool {
	for _, write := range f.writes[variable] {
		if write.namespace == namespace || write.namespace == "" && !write.local && f.Namespace == namespace {
			return true
		}
	}
	return false
}

func AssignedElsewhere(loaded []*File, file *File, name string, allowInitializer bool, lines ...int) bool {
	for _, other := range loaded {
		for _, write := range other.writes[name] {
			// Frame selectors in this INI are matched by name and may refer to a shadowing local.
			// A local in another INI cannot shadow them, even in a shared namespace.
			if write.local && other != file {
				continue
			}
			if other == file && (slices.Contains(lines, write.line) || allowInitializer && write.initializer) {
				continue
			}
			if write.namespace != "" {
				// The importer's implicit namespace is unknown when loading a mod in isolation.
				if file.Namespace == "" || file.Namespace == write.namespace {
					return true
				}
			} else if other == file || file.Namespace != "" && other.Namespace == file.Namespace {
				return true
			}
		}
	}
	return false
}

// ParseClock matches (rate % frames + start) // 1 and its variants without
// a start or with the start first.
func ParseClock(expr *Expr, constants map[string]float64) (*Clock, string) {
	if expr.op != "//" || expr.right.op != "" || expr.right.leaf != "1" {
		return nil, ReasonClockUnsupported
	}
	inner := expr.left
	var mod, start *Expr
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
	if !mod.left.IsRate() || mod.right.HasTime() || (start != nil && start.HasTime()) {
		return nil, ReasonClockUnsupported
	}
	frames, ok := EvalInt(mod.right, constants)
	if !ok {
		return nil, ReasonClockRangeMutable
	}
	first := 0
	if start != nil {
		if first, ok = EvalInt(start, constants); !ok {
			return nil, ReasonClockRangeMutable
		}
	}
	if frames < 2 {
		return nil, ReasonTooFewFrames
	}
	return &Clock{Rate: mod.left.String(), Frames: frames, Start: first}, ""
}

type ClockMatches struct {
	matches []clockMatch
}

type clockMatch struct {
	clock     *Clock
	rejection Rejection
}

func (m *ClockMatches) add(clock *Clock, part, reason, detail string) {
	m.matches = append(
		m.matches,
		clockMatch{clock: clock, rejection: Rejection{Part: part, Reason: reason, Detail: detail}},
	)
}

// Resolve applies a converter's counter limits before reporting initializer or assignment errors.
// Matches stay in detection order even when the converter rejects a counter.
func (m ClockMatches) Resolve(rejectCounter func(*Clock) string) ([]*Clock, []Rejection) {
	var clocks []*Clock
	var rejected []Rejection
	for _, match := range m.matches {
		c, rejection := match.clock, match.rejection
		if c != nil && c.Counter != nil && rejectCounter != nil {
			if detail := rejectCounter(c); detail != "" {
				rejection.Reason, rejection.Detail = ReasonClockUnsupported, detail
			}
		}
		if rejection.Reason != "" {
			rejected = append(rejected, rejection)
		} else {
			clocks = append(clocks, c)
		}
	}
	return clocks, rejected
}
