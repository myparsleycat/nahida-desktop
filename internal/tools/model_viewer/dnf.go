package modelviewer

import (
	"math"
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
	return andModelViewerDNF(left, right, mergeModelViewerDNFGroup)
}

// andModelViewerDNF is modelViewerDNFAnd with merge in place of mergeModelViewerDNFGroup, for callers that know more
// about their groups.
func andModelViewerDNF(
	left, right ModelViewerDNF,
	merge func(left, right []ModelViewerDNFClause) ([]ModelViewerDNFClause, bool),
) ModelViewerDNF {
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
	// Hashes skip the comparison with groups that cannot be equal, which dominated large products.
	var hashes []uint64
	for _, leftGroup := range left {
		for _, rightGroup := range right {
			merged, possible := merge(leftGroup, rightGroup)
			if !possible {
				continue
			}
			hash := hashModelViewerDNFGroup(merged)
			duplicate := false
			for index, existing := range hashes {
				if existing == hash && slices.Equal(output[index], merged) {
					duplicate = true
					break
				}
			}
			if duplicate {
				continue
			}
			output = append(output, merged)
			hashes = append(hashes, hash)
			if len(output) > maxModelViewerDNFGroups {
				return modelViewerDNFTrue()
			}
		}
	}
	return output
}

// hashModelViewerDNFGroup hashes the clauses of group in order, as containsModelViewerDNFGroup compares them.
func hashModelViewerDNFGroup(group []ModelViewerDNFClause) uint64 {
	hash := uint64(14695981039346656037)
	for _, clause := range group {
		hash = (hash ^ hashModelViewerDNFClause(clause)) * 1099511628211
	}
	return hash
}

func hashModelViewerDNFClause(clause ModelViewerDNFClause) uint64 {
	hash := uint64(14695981039346656037)
	for index := range len(clause.Var) {
		hash = (hash ^ uint64(clause.Var[index])) * 1099511628211
	}
	hash = (hash ^ 0xff) * 1099511628211
	for index := range len(clause.Value) {
		hash = (hash ^ uint64(clause.Value[index])) * 1099511628211
	}
	if clause.Negate {
		hash = (hash ^ 0x1ff) * 1099511628211
	}
	return hash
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
	// Normalizing each variable once instead of once per pair keeps this cheap for the long groups of branch chains.
	var scratch [32]string
	keys := scratch[:0]
	for _, group := range [2][]ModelViewerDNFClause{left, right} {
		for _, clause := range group {
			keys = append(keys, modelViewerNormalizeKey(clause.Var))
		}
	}
	clause := func(index int) ModelViewerDNFClause {
		if index < len(left) {
			return left[index]
		}
		return right[index-len(left)]
	}
	for i := range keys {
		for j := i + 1; j < len(keys); j++ {
			if keys[i] == keys[j] && modelViewerDNFClausesConflict(clause(i), clause(j)) {
				return false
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
	normalized := make(ModelViewerDNF, len(input))
	// A group implies another only if it holds each of its clauses, so a clause of the candidate whose bit the group
	// lacks rules the pair out without comparing their clauses.
	signatures := make([]uint64, len(input))
	for index, group := range input {
		normalized[index] = group
		copied := false
		for clause, value := range group {
			if key := modelViewerNormalizeKey(value.Var); key != value.Var {
				if !copied {
					normalized[index] = slices.Clone(group)
					copied = true
				}
				value.Var = key
				normalized[index][clause].Var = key
			}
			signatures[index] |= 1 << (hashModelViewerDNFClause(value) % 64)
		}
	}

	output := make(ModelViewerDNF, 0, len(input))
	for index, group := range input {
		absorbed := false
		for other, candidate := range input {
			if other == index || signatures[other]&^signatures[index] != 0 ||
				!modelViewerDNFNormalizedGroupHolds(normalized[index], normalized[other]) {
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

// modelViewerDNFNormalizedGroupHolds is modelViewerDNFGroupImplies for groups of normalized clauses.
func modelViewerDNFNormalizedGroupHolds(group, candidate []ModelViewerDNFClause) bool {
	for _, wanted := range candidate {
		if !slices.Contains(group, wanted) {
			return false
		}
	}
	return true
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
	negation := newModelViewerDNFNegation()
	negation.negate(input)
	return negation.result, negation.exact
}

// modelViewerDNFNegation is modelViewerDNFNotExact part way through an expression. It negates group after group,
// so the negation of an expression that grows by more groups, as the branches an else-if chain has seen do,
// continues from the state it reached instead of starting again.
type modelViewerDNFNegation struct {
	read   ModelViewerDNF
	result ModelViewerDNF
	exact  bool
	// canonical reports whether every group of result is canonical as mergeCanonicalModelViewerDNFClause needs.
	// Groups merged by mergeModelViewerDNFGroup are, and so is result once its first groups are.
	canonical bool
	// done is set by an empty group, which makes the negation of every longer expression False as well.
	done bool
}

func newModelViewerDNFNegation() modelViewerDNFNegation {
	return modelViewerDNFNegation{result: modelViewerDNFTrue(), exact: true, canonical: true}
}

// extend returns the negation of input, continuing from n when input starts with the groups n has read. The zero
// value has no result and starts again, as does a negation whose result went empty, which only costs time.
func (n modelViewerDNFNegation) extend(input ModelViewerDNF) modelViewerDNFNegation {
	if n.result == nil || len(n.read) > len(input) || !equalModelViewerDNF(n.read, input[:len(n.read)]) {
		n = newModelViewerDNFNegation()
	}
	n.negate(input[len(n.read):])
	n.read = cloneModelViewerDNF(input)
	return n
}

func (n *modelViewerDNFNegation) negate(groups ModelViewerDNF) {
	for _, group := range groups {
		if n.done {
			return
		}
		if len(group) == 0 {
			n.result, n.exact, n.done = modelViewerDNFFalse(), true, true
			return
		}
		var alternatives ModelViewerDNF
		for _, clause := range group {
			clause.Negate = !clause.Negate
			alternatives = append(alternatives, []ModelViewerDNFClause{clause})
			n.canonical = n.canonical && modelViewerNormalizeKey(clause.Var) == clause.Var
		}
		// Absorbing keeps the negation of overlapping groups, such as branches of one chain, within the limit.
		// Small results seldom shrink, so absorbing them costs more than it saves.
		if n.canonical {
			n.result = andModelViewerDNF(n.result, alternatives, mergeCanonicalModelViewerDNFClause)
		} else {
			n.result = modelViewerDNFAnd(n.result, alternatives)
		}
		if len(n.result) > minModelViewerDNFNotAbsorbGroups {
			n.result = absorbModelViewerDNF(n.result)
		}
		if modelViewerDNFIsTrue(n.result) {
			n.exact = false
		}
	}
}

func modelViewerConditionsToDNF(
	conditions []modelViewerConditionClause,
	variables modelViewerConditionVariables,
) ModelViewerDNF {
	result := modelViewerDNFTrue()
	for _, condition := range conditions {
		parsed := parseModelViewerConditionDNF(condition.Expression, variables.aliases, variables.domains)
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
	tokens   []string
	position int
	aliases  map[string]ModelViewerDNF
	domains  map[string][]any
	assigned map[string]modelViewerAssignedValue
	derived  map[string]modelViewerSymbolicNumber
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
	domains map[string][]any,
) ModelViewerDNF {
	parser := &modelViewerDNFParser{tokens: tokenizeModelViewerDNF(expression), aliases: aliases, domains: domains}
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
	return modelViewerDNFAtom(token, p.aliases, p.domains)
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

func modelViewerDNFAtom(raw string, aliases map[string]ModelViewerDNF, domains map[string][]any) ModelViewerDNF {
	atom := strings.TrimSpace(raw)
	if atom == "" {
		return modelViewerDNFTrue()
	}
	if match := modelViewerDNFClauseRE.FindStringSubmatch(atom); match != nil {
		variable := modelViewerNormalizeKey(match[1])
		op, value := match[2], match[3]
		if op == "==" || op == "!=" {
			return ModelViewerDNF{{{Var: variable, Value: canonicalModelViewerDNFValue(value), Negate: op == "!="}}}
		}
		return expandModelViewerDNFComparison(variable, op, value, domains)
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

func canonicalModelViewerDNFValue(value string) string {
	number, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
		return value
	}
	if number == 0 {
		return "0"
	}
	return modelViewerString(number)
}

func equalModelViewerDNFValues(left, right string) bool {
	if left == right {
		return true
	}
	a, err := strconv.ParseFloat(left, 64)
	if err != nil || math.IsInf(a, 0) {
		return false
	}
	b, err := strconv.ParseFloat(right, 64)
	return err == nil && a == b
}

func expandModelViewerDNFComparison(variable, operator, rawRight string, domains map[string][]any) ModelViewerDNF {
	domain := domains[variable]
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
			number := canonicalModelViewerDNFValue(modelViewerString(value))
			output = append(output, []ModelViewerDNFClause{{Var: variable, Value: number}})
		}
	}
	if len(output) == len(domain) {
		return modelViewerDNFTrue()
	}
	return output
}

func buildModelViewerBoolAliases(sections []modINISection, domains map[string][]any) map[string]ModelViewerDNF {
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
			dnf := parseModelViewerConditionDNF(expression, aliases, domains)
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
	// Pairwise checks stay cheaper than building the maps up to a few dozen clauses.
	if len(left)+len(right) <= 32 {
		var scratch [32]ModelViewerDNFClause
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
	positive := make(map[string]string, len(group))
	negative := make(map[[2]string]bool, len(group))
	for _, clause := range group {
		key := modelViewerNormalizeKey(clause.Var)
		clause.Var = key
		// A clause equal to an earlier one finds its variable and value already recorded, so the records also tell
		// duplicates apart without comparing every earlier clause.
		duplicate := false
		if clause.Negate {
			if value, exists := positive[key]; exists && value == clause.Value {
				return nil, false
			}
			excluded := [2]string{key, clause.Value}
			duplicate = negative[excluded]
			negative[excluded] = true
		} else {
			existing, exists := positive[key]
			if exists && existing != clause.Value || negative[[2]string{key, clause.Value}] {
				return nil, false
			}
			duplicate = exists
			positive[key] = clause.Value
		}
		if !duplicate {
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

// mergeCanonicalModelViewerDNFClause is mergeModelViewerDNFGroup for a canonical left group, as that function
// returns them, and a right group of one clause with a normalized variable. A canonical group has normalized
// variables, no clause twice and no contradiction, and holds either one value or exclusions for each variable, so the
// clause needs only one pass over it.
func mergeCanonicalModelViewerDNFClause(group, right []ModelViewerDNFClause) ([]ModelViewerDNFClause, bool) {
	clause := right[0]
	fixed, duplicate := false, false
	for _, existing := range group {
		if existing.Var != clause.Var {
			continue
		}
		if existing == clause {
			duplicate = true
			continue
		}
		if modelViewerDNFClausesConflict(existing, clause) {
			return nil, false
		}
		fixed = fixed || !existing.Negate
	}
	if duplicate || clause.Negate && fixed {
		return append([]ModelViewerDNFClause(nil), group...), true
	}

	output := make([]ModelViewerDNFClause, 0, len(group)+1)
	for _, existing := range group {
		// The value the clause fixes makes exclusions of its other values redundant.
		if !clause.Negate && existing.Negate && existing.Var == clause.Var {
			continue
		}
		output = append(output, existing)
	}
	return append(output, clause), true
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

func normalizeModelViewerDNFWithDomains(dnf ModelViewerDNF, variableDomains map[string][]any) ModelViewerDNF {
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
		domain := variableDomains[name]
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
			equal := equalModelViewerDNFValues(state[modelViewerNormalizeKey(clause.Var)], clause.Value)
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
