package modelviewer

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	maxModelViewerDNFGroups          = 128
	minModelViewerDNFNotAbsorbGroups = 8
)

var (
	modelViewerDNFClauseRE = regexp.MustCompile(`^\$(\w+)\s*(==|!=|<=|>=|<|>)\s*(-?[\w.]+)$`)
	modelViewerDNFBareRE   = regexp.MustCompile(`^\$(\w+)$`)
	modelViewerAliasRE     = regexp.MustCompile(`^\$(\w+)\s*=\s*(.+)$`)
)

func modelViewerDNFTrue() ModelViewerDNF { return ModelViewerDNF{[]ModelViewerDNFClause{}} }

func modelViewerDNFFalse() ModelViewerDNF { return ModelViewerDNF{} }

func modelViewerDNFIsTrue(dnf ModelViewerDNF) bool {
	return len(dnf) == 1 && len(dnf[0]) == 0
}

func modelViewerDNFAnd(left, right ModelViewerDNF) ModelViewerDNF {
	if len(left) == 0 || len(right) == 0 {
		return modelViewerDNFFalse()
	}
	if modelViewerDNFIsTrue(left) {
		return cloneModelViewerDNF(right)
	}
	if modelViewerDNFIsTrue(right) {
		return cloneModelViewerDNF(left)
	}

	// Shared parent conditions make many input pairs contradictory or duplicates;
	// only surviving alternatives count toward the expansion limit.
	var output ModelViewerDNF
	for _, leftGroup := range left {
		for _, rightGroup := range right {
			merged, possible := mergeModelViewerDNFGroup(leftGroup, rightGroup)
			if possible && !containsModelViewerDNFGroup(output, merged) {
				output = append(output, merged)
				if len(output) > maxModelViewerDNFGroups {
					return modelViewerDNFTrue()
				}
			}
		}
	}
	return output
}

// modelViewerDNFIntersects reports whether the two expressions select at
// least one common state. Unlike modelViewerDNFAnd it never materializes the
// Cartesian product, so it remains exact when either expression has more than
// maxModelViewerDNFGroups alternatives.
func modelViewerDNFIntersects(left, right ModelViewerDNF) bool {
	if len(left) == 0 || len(right) == 0 {
		return false
	}
	for _, leftGroup := range left {
		for _, rightGroup := range right {
			if modelViewerDNFGroupsCompatible(leftGroup, rightGroup) {
				return true
			}
		}
	}
	return false
}

// modelViewerDNFClausesConflict reports whether two clauses about the same
// variable contradict each other: two assignments with different values, or an
// assignment and its negation.
func modelViewerDNFClausesConflict(left, right ModelViewerDNFClause) bool {
	if left.Negate != right.Negate {
		return left.Value == right.Value
	}
	return !left.Negate && left.Value != right.Value
}

// Intersection only needs a contradiction check, not a materialized group.
func modelViewerDNFGroupsCompatible(left, right []ModelViewerDNFClause) bool {
	groups := [2][]ModelViewerDNFClause{left, right}
	for gi, group := range groups {
		for i, clause := range group {
			key := modelViewerNormalizeKey(clause.Var)
			for gj := gi; gj < len(groups); gj++ {
				start := 0
				if gi == gj {
					start = i + 1
				}
				for _, other := range groups[gj][start:] {
					if key == modelViewerNormalizeKey(other.Var) && modelViewerDNFClausesConflict(clause, other) {
						return false
					}
				}
			}
		}
	}
	return true
}

func modelViewerDNFOr(left, right ModelViewerDNF) ModelViewerDNF {
	if modelViewerDNFIsTrue(left) || modelViewerDNFIsTrue(right) {
		return modelViewerDNFTrue()
	}
	if len(left) == 0 {
		return cloneModelViewerDNF(right)
	}
	if len(right) == 0 {
		return cloneModelViewerDNF(left)
	}
	output := cloneModelViewerDNF(left)
	for _, group := range right {
		if !containsModelViewerDNFGroup(output, group) {
			output = append(output, append([]ModelViewerDNFClause(nil), group...))
		}
	}
	if len(output) > maxModelViewerDNFGroups {
		return modelViewerDNFTrue()
	}
	return output
}

// absorbModelViewerDNF drops each group that another group of the expression
// already implies: A || (A && B) selects the same states as A.
func absorbModelViewerDNF(input ModelViewerDNF) ModelViewerDNF {
	// Normalized, sorted and distinct clauses let the pairwise checks below run as one merge per pair.
	normalized := make(ModelViewerDNF, len(input))
	for index, group := range input {
		clauses := make([]ModelViewerDNFClause, len(group))
		for clause, value := range group {
			value.Var = modelViewerNormalizeKey(value.Var)
			clauses[clause] = value
		}
		slices.SortFunc(clauses, compareModelViewerDNFClause)
		normalized[index] = slices.Compact(clauses)
	}

	output := make(ModelViewerDNF, 0, len(input))
	for index, group := range input {
		absorbed := false
		for other, candidate := range input {
			if other == index || !modelViewerDNFNormalizedGroupImplies(normalized[index], normalized[other]) {
				continue
			}
			// Of two equal groups, the first one stays.
			if len(candidate) < len(group) || other < index {
				absorbed = true
				break
			}
		}
		if !absorbed {
			output = append(output, group)
		}
	}
	return output
}

// modelViewerDNFGroupImplies reports whether group holds every clause of
// candidate, so each state group selects candidate selects too.
func modelViewerDNFGroupImplies(group, candidate []ModelViewerDNFClause) bool {
	for _, wanted := range candidate {
		if !slices.ContainsFunc(group, func(clause ModelViewerDNFClause) bool {
			return clause.Negate == wanted.Negate && clause.Value == wanted.Value &&
				modelViewerNormalizeKey(clause.Var) == modelViewerNormalizeKey(wanted.Var)
		}) {
			return false
		}
	}
	return true
}

// modelViewerDNFNormalizedGroupImplies is modelViewerDNFGroupImplies for groups of normalized clauses sorted by
// compareModelViewerDNFClause without duplicates.
func modelViewerDNFNormalizedGroupImplies(group, candidate []ModelViewerDNFClause) bool {
	if len(candidate) > len(group) {
		return false
	}
	index := 0
	for _, wanted := range candidate {
		for index < len(group) && compareModelViewerDNFClause(group[index], wanted) < 0 {
			index++
		}
		if index == len(group) || group[index] != wanted {
			return false
		}
		index++
	}
	return true
}

func compareModelViewerDNFClause(left, right ModelViewerDNFClause) int {
	if order := cmp.Compare(left.Var, right.Var); order != 0 {
		return order
	}
	if order := cmp.Compare(left.Value, right.Value); order != 0 {
		return order
	}
	switch {
	case left.Negate == right.Negate:
		return 0
	case right.Negate:
		return -1
	default:
		return 1
	}
}

// modelViewerDNFGroupsCover reports whether each group of scope implies some group of covered, so every state scope
// selects is covered. It misses coverage that only several covered groups give together.
func modelViewerDNFGroupsCover(covered, scope ModelViewerDNF) bool {
	for _, group := range scope {
		if !slices.ContainsFunc(covered, func(candidate []ModelViewerDNFClause) bool {
			return modelViewerDNFGroupImplies(group, candidate)
		}) {
			return false
		}
	}
	return true
}

func modelViewerDNFNot(input ModelViewerDNF) ModelViewerDNF {
	result, _ := modelViewerDNFNotExact(input)
	return result
}

// modelViewerDNFNotExact also reports whether the negation stayed within maxModelViewerDNFGroups. When it did not,
// the result may select states the negation does not.
func modelViewerDNFNotExact(input ModelViewerDNF) (ModelViewerDNF, bool) {
	if len(input) == 0 {
		return modelViewerDNFTrue(), true
	}
	if modelViewerDNFIsTrue(input) {
		return modelViewerDNFFalse(), true
	}
	result := modelViewerDNFTrue()
	exact := true
	for _, group := range input {
		if len(group) == 0 {
			return modelViewerDNFFalse(), true
		}
		var alternatives ModelViewerDNF
		for _, clause := range group {
			clause.Negate = !clause.Negate
			alternatives = append(alternatives, []ModelViewerDNFClause{clause})
		}
		// Absorbing keeps the negation of overlapping groups, such as branches of one chain, within the limit.
		// Small results seldom shrink, so absorbing them costs more than it saves.
		result = modelViewerDNFAnd(result, alternatives)
		if len(result) > minModelViewerDNFNotAbsorbGroups {
			result = absorbModelViewerDNF(result)
		}
		if modelViewerDNFIsTrue(result) {
			exact = false
		}
	}
	return result, exact
}

func modelViewerConditionsToDNF(conditions []modelViewerConditionClause, variables map[string]any) ModelViewerDNF {
	result := modelViewerDNFTrue()
	aliases, _ := variables["__aliases"].(map[string]ModelViewerDNF)
	for _, condition := range conditions {
		parsed := parseModelViewerConditionDNF(condition.Expression, aliases, variables)
		if !condition.Expected {
			parsed = modelViewerDNFNot(parsed)
		}
		result = modelViewerDNFAnd(result, parsed)
		if len(result) == 0 {
			return result
		}
	}
	return result
}

type modelViewerDNFParser struct {
	tokens    []string
	position  int
	aliases   map[string]ModelViewerDNF
	variables map[string]any
	assigned  map[string]modelViewerAssignedValue
	derived   map[string]modelViewerSymbolicNumber
}

// modelViewerAssignedValue is a literal a section assigned to a variable. Depth
// is the branch nesting of the assignment, which ends when that branch does.
type modelViewerAssignedValue struct {
	value float64
	depth int
}

func parseModelViewerConditionDNF(
	expression string,
	aliases map[string]ModelViewerDNF,
	variables map[string]any,
) ModelViewerDNF {
	parser := &modelViewerDNFParser{tokens: tokenizeModelViewerDNF(expression), aliases: aliases, variables: variables}
	return parser.parseOr()
}

func (p *modelViewerDNFParser) parseOr() ModelViewerDNF {
	node := p.parseAnd()
	for p.peek() == "||" {
		p.position++
		node = modelViewerDNFOr(node, p.parseAnd())
	}
	return node
}

func (p *modelViewerDNFParser) parseAnd() ModelViewerDNF {
	node := p.parseAtom()
	for p.peek() == "&&" {
		p.position++
		node = modelViewerDNFAnd(node, p.parseAtom())
	}
	return node
}

func (p *modelViewerDNFParser) parseAtom() ModelViewerDNF {
	token := p.peek()
	if token == "" {
		return modelViewerDNFTrue()
	}
	if token == "!" {
		p.position++
		return modelViewerDNFNot(p.parseAtom())
	}
	if token == "(" {
		p.position++
		node := p.parseOr()
		if p.peek() == ")" {
			p.position++
		}
		return node
	}
	if token == ")" || token == "&&" || token == "||" {
		p.position++
		return modelViewerDNFTrue()
	}
	p.position++
	if derived, ok := foldModelViewerDerivedAtom(token, p.derived); ok {
		return derived
	}
	if folded, ok := foldModelViewerAssignedAtom(token, p.assigned); ok {
		return folded
	}
	return modelViewerDNFAtom(token, p.aliases, p.variables)
}

// foldModelViewerAssignedAtom decides a comparison of a variable the running
// section has just set to a literal. Such a variable selects what a shared
// CommandList binds for the next draw, so it is not a state the user can toggle.
func foldModelViewerAssignedAtom(raw string, assigned map[string]modelViewerAssignedValue) (ModelViewerDNF, bool) {
	if len(assigned) == 0 {
		return nil, false
	}
	atom := strings.TrimSpace(raw)
	name, op, right := "", "!=", 0.0
	if match := modelViewerDNFClauseRE.FindStringSubmatch(atom); match != nil {
		parsed, err := strconv.ParseFloat(match[3], 64)
		if err != nil {
			return nil, false
		}
		name, op, right = match[1], match[2], parsed
	} else if match := modelViewerDNFBareRE.FindStringSubmatch(atom); match != nil {
		name = match[1]
	}
	left, ok := assigned[modelViewerNormalizeKey(name)]
	if !ok {
		return nil, false
	}
	holds := false
	switch op {
	case "==":
		holds = left.value == right
	case "!=":
		holds = left.value != right
	case "<":
		holds = left.value < right
	case "<=":
		holds = left.value <= right
	case ">":
		holds = left.value > right
	case ">=":
		holds = left.value >= right
	}
	if holds {
		return modelViewerDNFTrue(), true
	}
	return modelViewerDNFFalse(), true
}

func (p *modelViewerDNFParser) peek() string {
	if p.position >= len(p.tokens) {
		return ""
	}
	return p.tokens[p.position]
}

func tokenizeModelViewerDNF(expression string) []string {
	var tokens []string
	for position := 0; position < len(expression); {
		if expression[position] == ' ' || expression[position] == '\t' || expression[position] == '\r' ||
			expression[position] == '\n' {
			position++
			continue
		}
		if position+1 < len(expression) &&
			(expression[position:position+2] == "&&" || expression[position:position+2] == "||") {
			tokens = append(tokens, expression[position:position+2])
			position += 2
			continue
		}
		if expression[position] == '(' || expression[position] == ')' ||
			expression[position] == '!' && (position+1 >= len(expression) || expression[position+1] != '=') {
			tokens = append(tokens, expression[position:position+1])
			position++
			continue
		}
		start := position
		for position < len(expression) {
			if expression[position] == '(' || expression[position] == ')' ||
				expression[position] == '!' && (position+1 >= len(expression) || expression[position+1] != '=') ||
				position+1 < len(expression) &&
					(expression[position:position+2] == "&&" || expression[position:position+2] == "||") {
				break
			}
			position++
		}
		if token := strings.TrimSpace(expression[start:position]); token != "" {
			tokens = append(tokens, token)
		}
	}
	return tokens
}

func modelViewerDNFAtom(raw string, aliases map[string]ModelViewerDNF, variables map[string]any) ModelViewerDNF {
	atom := strings.TrimSpace(raw)
	if atom == "" {
		return modelViewerDNFTrue()
	}
	if match := modelViewerDNFClauseRE.FindStringSubmatch(atom); match != nil {
		variable := modelViewerNormalizeKey(match[1])
		op, value := match[2], match[3]
		if op == "==" || op == "!=" {
			return ModelViewerDNF{{{Var: variable, Value: value, Negate: op == "!="}}}
		}
		return expandModelViewerDNFComparison(variable, op, value, variables)
	}
	if match := modelViewerDNFBareRE.FindStringSubmatch(atom); match != nil {
		if alias, exists := aliases[match[1]]; exists {
			return cloneModelViewerDNF(alias)
		}
		variable := modelViewerNormalizeKey(match[1])
		return ModelViewerDNF{{{Var: variable, Value: "0", Negate: true}}}
	}
	if value, err := strconv.ParseFloat(atom, 64); err == nil && value == 0 {
		return modelViewerDNFFalse()
	}
	return modelViewerDNFTrue()
}

func expandModelViewerDNFComparison(variable, operator, rawRight string, variables map[string]any) ModelViewerDNF {
	domain, _ := variables["__domain:"+variable].([]any)
	right, err := strconv.ParseFloat(rawRight, 64)
	if len(domain) == 0 || err != nil {
		return modelViewerDNFTrue()
	}
	var output ModelViewerDNF
	for _, value := range domain {
		left, numberErr := modelViewerNumber(value)
		if numberErr != nil {
			continue
		}
		matched := false
		switch operator {
		case "<":
			matched = left < right
		case "<=":
			matched = left <= right
		case ">":
			matched = left > right
		case ">=":
			matched = left >= right
		}
		if matched {
			output = append(output, []ModelViewerDNFClause{{Var: variable, Value: modelViewerString(value)}})
		}
	}
	if len(output) == len(domain) {
		return modelViewerDNFTrue()
	}
	return output
}

func buildModelViewerBoolAliases(sections []modINISection, variables map[string]any) map[string]ModelViewerDNF {
	rawDefinitions := make(map[string]string)
	for _, section := range sections {
		for _, raw := range section.Lines {
			line := strings.TrimSpace(strings.SplitN(raw, ";", 2)[0])
			match := modelViewerAliasRE.FindStringSubmatch(line)
			if match == nil || !strings.Contains(match[2], "==") && !strings.Contains(match[2], "!=") {
				continue
			}
			key := match[1]
			if _, exists := rawDefinitions[key]; !exists {
				rawDefinitions[key] = strings.TrimSpace(match[2])
			}
		}
	}
	aliases := make(map[string]ModelViewerDNF)
	for range 2 {
		for alias, expression := range rawDefinitions {
			dnf := parseModelViewerConditionDNF(expression, aliases, variables)
			if len(dnf) > 0 && !modelViewerDNFIsTrue(dnf) {
				aliases[alias] = dnf
			}
		}
	}
	return aliases
}

func simplifyModelViewerDNFGroup(group []ModelViewerDNFClause) ([]ModelViewerDNFClause, bool) {
	return mergeModelViewerDNFGroup(group, nil)
}

func mergeModelViewerDNFGroup(left, right []ModelViewerDNFClause) ([]ModelViewerDNFClause, bool) {
	// Small groups dominate draw conditions. Avoid temporary concatenation and
	// nested maps while preserving the original clause order and normalization.
	if len(left)+len(right) <= 8 {
		var scratch [8]ModelViewerDNFClause
		count := 0
		for _, group := range [][]ModelViewerDNFClause{left, right} {
			for _, clause := range group {
				clause.Var = modelViewerNormalizeKey(clause.Var)
				duplicate := false
				for _, previous := range scratch[:count] {
					if previous.Var != clause.Var {
						continue
					}
					if previous == clause {
						duplicate = true
						break
					}
					if modelViewerDNFClausesConflict(previous, clause) {
						return nil, false
					}
				}
				if !duplicate {
					scratch[count] = clause
					count++
				}
			}
		}
		var output []ModelViewerDNFClause
		for _, clause := range scratch[:count] {
			fixed := false
			if clause.Negate {
				for _, other := range scratch[:count] {
					if other.Var == clause.Var && !other.Negate {
						fixed = true
						break
					}
				}
			}
			if !fixed {
				output = append(output, clause)
			}
		}
		return output, true
	}
	group := make([]ModelViewerDNFClause, 0, len(left)+len(right))
	group = append(group, left...)
	group = append(group, right...)
	var output []ModelViewerDNFClause
	positive := make(map[string]string)
	negative := make(map[string]map[string]bool)
	for _, clause := range group {
		key := modelViewerNormalizeKey(clause.Var)
		clause.Var = key
		if clause.Negate {
			if value, exists := positive[key]; exists && value == clause.Value {
				return nil, false
			}
			if negative[key] == nil {
				negative[key] = make(map[string]bool)
			}
			negative[key][clause.Value] = true
		} else {
			if existing, exists := positive[key]; exists && existing != clause.Value || negative[key][clause.Value] {
				return nil, false
			}
			positive[key] = clause.Value
		}
		if !containsModelViewerDNFClause(output, clause) {
			output = append(output, clause)
		}
	}

	// Once a variable equals one value, exclusions of other values add no constraint.
	// Keeping them makes long else-if chains expensive to negate and intersect.
	kept := output[:0]
	for _, clause := range output {
		if _, fixed := positive[clause.Var]; clause.Negate && fixed {
			continue
		}
		kept = append(kept, clause)
	}
	return kept, true
}

func cloneModelViewerDNF(input ModelViewerDNF) ModelViewerDNF {
	output := make(ModelViewerDNF, len(input))
	for index, group := range input {
		output[index] = append([]ModelViewerDNFClause(nil), group...)
	}
	return output
}

func containsModelViewerDNFGroup(dnf ModelViewerDNF, wanted []ModelViewerDNFClause) bool {
	for _, group := range dnf {
		if len(group) != len(wanted) {
			continue
		}
		matched := true
		for index := range group {
			if group[index] != wanted[index] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func containsModelViewerDNFClause(group []ModelViewerDNFClause, wanted ModelViewerDNFClause) bool {
	for _, clause := range group {
		if clause == wanted {
			return true
		}
	}
	return false
}

func normalizeModelViewerDNFWithDomains(dnf ModelViewerDNF, variables map[string]any) ModelViewerDNF {
	if len(dnf) == 0 || modelViewerDNFIsTrue(dnf) {
		return dnf
	}
	var names []string
	for _, group := range dnf {
		for _, clause := range group {
			name := modelViewerNormalizeKey(clause.Var)
			found := false
			for _, existing := range names {
				if existing == name {
					found = true
					break
				}
			}
			if !found {
				names = append(names, name)
			}
		}
	}
	domains := make([][]any, len(names))
	combinations := 1
	for index, name := range names {
		domain, _ := variables["__domain:"+name].([]any)
		if len(domain) == 0 || combinations > 4096/len(domain) {
			return dnf
		}
		domains[index] = domain
		combinations *= len(domain)
	}
	state := make(map[string]string, len(names))
	var visit func(int) bool
	visit = func(index int) bool {
		if index == len(names) {
			return modelViewerDNFSatisfied(dnf, state)
		}
		for _, value := range domains[index] {
			state[names[index]] = modelViewerString(value)
			if !visit(index + 1) {
				return false
			}
		}
		return true
	}
	if visit(0) {
		return modelViewerDNFTrue()
	}
	return dnf
}

// normalizeModelViewerDNFWithTracked keeps only state that the viewer can
// actually control. Runtime guards such as WWMI's $mod_enabled and
// $object_detected are established by the game/plugin lifecycle; retaining
// them would leave every draw hidden at their declared bootstrap defaults.
func normalizeModelViewerDNFWithTracked(dnf ModelViewerDNF, tracked map[string]bool) ModelViewerDNF {
	if len(dnf) == 0 || modelViewerDNFIsTrue(dnf) {
		return dnf
	}
	output := make(ModelViewerDNF, 0, len(dnf))
	for _, group := range dnf {
		kept := make([]ModelViewerDNFClause, 0, len(group))
		for _, clause := range group {
			if !tracked[modelViewerNormalizeKey(clause.Var)] {
				continue
			}
			if !containsModelViewerDNFClause(kept, clause) {
				kept = append(kept, clause)
			}
		}
		if len(kept) == 0 {
			return modelViewerDNFTrue()
		}
		if !containsModelViewerDNFGroup(output, kept) {
			output = append(output, kept)
		}
	}
	return output
}

func modelViewerDNFSatisfied(dnf ModelViewerDNF, state map[string]string) bool {
	for _, group := range dnf {
		matched := true
		for _, clause := range group {
			equal := state[modelViewerNormalizeKey(clause.Var)] == clause.Value
			if equal == clause.Negate {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// modelViewerDNFCovers reports whether every state selected by draw is also
// selected by at least one variant group. It mirrors Electron's dnfCovers and
// is used when attaching condition-scoped resource histories to draw snapshots.
func modelViewerDNFCovers(draw, variant ModelViewerDNF) bool {
	if modelViewerDNFIsTrue(variant) {
		return true
	}
	if modelViewerDNFIsTrue(draw) || len(draw) == 0 || len(variant) == 0 {
		return false
	}
	for _, variantGroup := range variant {
		for _, drawGroup := range draw {
			covered := true
			for _, clause := range variantGroup {
				if !containsModelViewerDNFClause(drawGroup, clause) {
					covered = false
					break
				}
			}
			if covered {
				return true
			}
		}
	}
	return false
}
