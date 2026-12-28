package modelviewer

import (
	"slices"

	"nahida.live/desktop/internal/infra"
)

// A section shares an ordered multi-valued decision diagram. Each node tests one
// variable, in first-use order. Its sorted edges list only exceptions to the
// default, which also covers values absent from the mod's declared domains.
type bindingDiagram struct {
	variables     map[string]int
	names         []string
	nodes         []bindingNode
	unique        map[string]bindingCondition
	intersections map[[2]bindingCondition]bindingCondition
	expressions   map[bindingExpression]bindingCondition
	expanded      map[bindingCondition]ModelViewerDNF
	edges         int
	clauses       int
	err           error
}

type bindingNode struct {
	variable int
	other    bindingCondition
	edges    []bindingEdge
}

type bindingEdge struct {
	value  string
	target bindingCondition
}

// Complemented references avoid expanding a negated history. The stored default
// is always nonnegative, so a condition and its complement share a single node.
type bindingCondition int

const (
	bindingFalse bindingCondition = 0
	bindingTrue                   = ^bindingFalse
)

// Assignment and draw conditions are immutable for the lifetime of a section.
type bindingExpression struct {
	first  *[]ModelViewerDNFClause
	length int
}

func newBindingDiagram() *bindingDiagram {
	return &bindingDiagram{
		variables:     make(map[string]int),
		nodes:         []bindingNode{{}},
		unique:        make(map[string]bindingCondition),
		intersections: make(map[[2]bindingCondition]bindingCondition),
		expressions:   make(map[bindingExpression]bindingCondition),
		expanded:      make(map[bindingCondition]ModelViewerDNF),
	}
}

func (d *bindingDiagram) intern(variable int, other bindingCondition, edges []bindingEdge) bindingCondition {
	if len(edges) == 0 {
		return other
	}
	if other < 0 {
		for i := range edges {
			edges[i].target = ^edges[i].target
		}
		return ^d.intern(variable, ^other, edges)
	}

	var key modelViewerIdentityKey
	key.num(variable)
	key.num(int(other))
	for _, edge := range edges {
		key.str(edge.value)
		key.num(int(edge.target))
	}
	if id, ok := d.unique[string(key)]; ok {
		return id
	}

	d.edges += len(edges)
	if d.edges > maxBindingEdges {
		d.err = infra.ContractError("Mod has too many conditional resource bindings.")
		return bindingFalse
	}
	id := bindingCondition(len(d.nodes))
	d.unique[string(key)] = id
	d.nodes = append(d.nodes, bindingNode{variable, other, edges})
	return id
}

func (d *bindingDiagram) compile(conditions ModelViewerDNF) bindingCondition {
	if len(conditions) == 0 {
		return bindingFalse
	}
	if modelViewerDNFIsTrue(conditions) {
		return bindingTrue
	}
	key := bindingExpression{&conditions[0], len(conditions)}
	if id, ok := d.expressions[key]; ok {
		return id
	}

	result := bindingFalse
	for _, group := range conditions {
		term := bindingTrue
		for _, clause := range group {
			name := modelViewerNormalizeKey(clause.Var)
			variable, ok := d.variables[name]
			if !ok {
				variable = len(d.names)
				d.variables[name] = variable
				d.names = append(d.names, name)
			}
			atom := d.intern(variable, bindingFalse, []bindingEdge{{clause.Value, bindingTrue}})
			if clause.Negate {
				atom = ^atom
			}
			term = d.and(term, atom)
			if term == bindingFalse {
				break
			}
		}
		result = d.or(result, term)
		if result == bindingTrue || d.err != nil {
			break
		}
	}
	// A compact disjunction can have exponentially many disjoint paths.
	if result != bindingTrue && result != bindingFalse && d.err == nil {
		if prior, ok := d.expanded[result]; !ok || len(conditions) < len(prior) {
			d.expanded[result] = conditions
		}
	}
	d.expressions[key] = result
	return result
}

func (d *bindingDiagram) or(a, b bindingCondition) bindingCondition {
	return ^d.and(^a, ^b)
}

func (d *bindingDiagram) and(a, b bindingCondition) bindingCondition {
	switch {
	case a == bindingFalse || b == bindingFalse || a == ^b || d.err != nil:
		return bindingFalse
	case a == bindingTrue:
		return b
	case b == bindingTrue || a == b:
		return a
	}
	if a > b {
		a, b = b, a
	}
	key := [2]bindingCondition{a, b}
	if id, ok := d.intersections[key]; ok {
		return id
	}

	left, right := d.node(a), d.node(b)
	variable := min(left.variable, right.variable)
	if left.variable != variable {
		left = bindingNode{other: a}
	}
	if right.variable != variable {
		right = bindingNode{other: b}
	}
	other := d.and(left.other, right.other)
	var edges []bindingEdge
	for len(left.edges) > 0 || len(right.edges) > 0 {
		var value string
		if len(right.edges) == 0 || len(left.edges) > 0 && left.edges[0].value < right.edges[0].value {
			value = left.edges[0].value
		} else {
			value = right.edges[0].value
		}
		target := d.and(left.take(value), right.take(value))
		if target != other {
			edges = append(edges, bindingEdge{value, target})
		}
	}
	result := d.intern(variable, other, edges)
	if len(d.intersections) >= maxBindingIntersections {
		clear(d.intersections)
	}
	d.intersections[key] = result
	return result
}

func (d *bindingDiagram) node(id bindingCondition) bindingNode {
	if id >= 0 {
		return d.nodes[id]
	}
	node := d.nodes[^id]
	node.other = ^node.other
	node.edges = slices.Clone(node.edges)
	for i := range node.edges {
		node.edges[i].target = ^node.edges[i].target
	}
	return node
}

func (n *bindingNode) take(value string) bindingCondition {
	if len(n.edges) == 0 || n.edges[0].value != value {
		return n.other
	}
	target := n.edges[0].target
	n.edges = n.edges[1:]
	return target
}

func (d *bindingDiagram) expand(id bindingCondition) ModelViewerDNF {
	if conditions, ok := d.expanded[id]; ok {
		return conditions
	}

	var result ModelViewerDNF
	var visit func(bindingCondition, bindingCondition, []ModelViewerDNFClause)
	visit = func(current, covered bindingCondition, path []ModelViewerDNFClause) {
		if current == bindingFalse || current == covered || d.err != nil {
			return
		}
		if current == bindingTrue {
			d.clauses += len(path)
			if d.clauses > maxBindingClauses {
				d.err = infra.ContractError("Mod has too many conditional resource alternatives.")
				return
			}
			result = append(result, slices.Clone(path))
			return
		}
		node := d.node(current)
		name := d.names[node.variable]

		// When the default implies a branch, it covers that part of the
		// branch for every value. Emit the shared suffix only once.
		var exclusions []ModelViewerDNFClause
		for _, edge := range node.edges {
			shared := node.other != bindingFalse && d.and(node.other, ^edge.target) == bindingFalse
			skip := covered
			if shared {
				skip = node.other
			} else if node.other != bindingFalse {
				exclusions = append(exclusions, ModelViewerDNFClause{Var: name, Value: edge.value, Negate: true})
			}
			visit(edge.target, skip, append(path, ModelViewerDNFClause{Var: name, Value: edge.value}))
		}
		visit(node.other, covered, append(path, exclusions...))
	}
	visit(id, bindingFalse, nil)
	d.expanded[id] = result
	return result
}
