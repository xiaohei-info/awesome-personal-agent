package integrity

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// ancestorGraph stores strict transitive upstream reachability for a set of units
// as compact bitsets (one bit per unit). For 500 units each row is 8 uint64s (64B).
type ancestorGraph struct {
	idx   map[string]int
	words int
	bits  []uint64 // row u occupies [u*words : (u+1)*words]
}

func buildAncestors(units []Unit) ancestorGraph {
	n := len(units)
	idx := make(map[string]int, n)
	for i, u := range units {
		if _, dup := idx[u.ID]; !dup {
			idx[u.ID] = i
		}
	}
	words := (n + 63) / 64
	g := ancestorGraph{idx: idx, words: words, bits: make([]uint64, n*words)}
	if n == 0 {
		return g
	}
	// Build adjacency: deps[u] are direct upstream indices; dependents[d] are downstream indices.
	deps := make([][]int, n)
	dependents := make([][]int, n)
	inDeg := make([]int, n)
	for i, u := range units {
		if idx[u.ID] != i {
			continue
		}
		for _, d := range u.Deps {
			di, ok := idx[d]
			if !ok {
				continue
			}
			deps[i] = append(deps[i], di)
			dependents[di] = append(dependents[di], i)
			inDeg[i]++
		}
	}
	// Fast path for DAGs: Kahn's topological order propagates ancestor bitsets in O(E * N/64).
	queue := make([]int, 0, n)
	for i := 0; i < n; i++ {
		if inDeg[i] == 0 {
			queue = append(queue, i)
		}
	}
	processed := 0
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		processed++
		uRow := g.bits[u*words : (u+1)*words]
		for _, d := range deps[u] {
			uRow[d/64] |= 1 << (uint(d) % 64)
			dRow := g.bits[d*words : (d+1)*words]
			for w := 0; w < words; w++ {
				uRow[w] |= dRow[w]
			}
		}
		uRow[u/64] &^= 1 << (uint(u) % 64)
		for _, child := range dependents[u] {
			inDeg[child]--
			if inDeg[child] == 0 {
				queue = append(queue, child)
			}
		}
	}
	if processed == n {
		return g
	}
	// Cycle-safe fallback when standalone callers pass a cyclic dependency graph.
	for i := 0; i < n; i++ {
		if inDeg[i] == 0 {
			continue
		}
		row := g.bits[i*words : (i+1)*words]
		clear(row)
		stack := append([]int(nil), deps[i]...)
		for len(stack) > 0 {
			d := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if d == i || (row[d/64]&(1<<(uint(d)%64))) != 0 {
				continue
			}
			row[d/64] |= 1 << (uint(d) % 64)
			stack = append(stack, deps[d]...)
		}
	}
	return g
}

// has reports whether ancID is a strict transitive upstream of unitID.
func (g ancestorGraph) has(unitID, ancID string) bool {
	u, ok1 := g.idx[unitID]
	a, ok2 := g.idx[ancID]
	if !ok1 || !ok2 || u == a {
		return false
	}
	return (g.bits[u*g.words+a/64] & (1 << (uint(a) % 64))) != 0
}

// ordered reports whether either unit is a strict transitive upstream of the other.
func (g ancestorGraph) ordered(aID, bID string) bool {
	return g.has(aID, bID) || g.has(bID, aID)
}

// CheckClosure validates interface closure across surviving units:
//  1. Each output has at most one producer (output_duplicate).
//  2. Each input of a live unit has a producer (input_unproduced).
//  3. That producer is a strict transitive upstream of the consumer (input_not_upstream).
//
// Live units and abandoned units with Satisfies=true count as producers; only live
// units are checked as consumers. At most MaxViolations violations are returned.
func CheckClosure(units []Unit) []Violation {
	return checkClosure(units, buildAncestors(units), MaxViolations)
}

func checkClosure(units []Unit, anc ancestorGraph, limit int) []Violation {
	if limit <= 0 || len(units) == 0 {
		return nil
	}
	sorted := slices.Clone(units)
	slices.SortFunc(sorted, func(a, b Unit) int { return cmp.Compare(a.ID, b.ID) })

	producers := map[string][]string{}
	for _, u := range sorted {
		if !u.ProducesOutputs() {
			continue
		}
		for _, out := range u.Outputs {
			producers[out] = append(producers[out], u.ID)
		}
	}

	var vs []Violation
	for _, out := range slices.Sorted(maps.Keys(producers)) {
		ps := producers[out]
		if len(ps) <= 1 {
			continue
		}
		detail := fmt.Sprintf("output %q produced by multiple units: %s", out, strings.Join(ps, ", "))
		if ps[0] == ps[1] && allEqual(ps) {
			detail = fmt.Sprintf("output %q declared multiple times by %s", out, ps[0])
		}
		vs = append(vs, Violation{
			Code:   CodeOutputDuplicate,
			Unit:   ps[1],
			Value:  out,
			Detail: detail,
		})
		if len(vs) >= limit {
			return vs
		}
	}

	for _, u := range sorted {
		if !u.Live() {
			continue
		}
		seenIn := map[string]bool{}
		for _, in := range u.Inputs {
			if seenIn[in] {
				continue
			}
			seenIn[in] = true
			ps := producers[in]
			switch len(ps) {
			case 0:
				vs = append(vs, Violation{
					Code:   CodeInputUnproduced,
					Unit:   u.ID,
					Value:  in,
					Detail: fmt.Sprintf("input %q has no producer", in),
				})
			case 1:
				prod := ps[0]
				if prod == u.ID {
					vs = append(vs, Violation{
						Code:   CodeInputNotUpstream,
						Unit:   u.ID,
						Value:  in,
						Detail: fmt.Sprintf("input %q is produced by unit %s itself, not an upstream unit", in, u.ID),
					})
				} else if !anc.has(u.ID, prod) {
					vs = append(vs, Violation{
						Code:   CodeInputNotUpstream,
						Unit:   u.ID,
						Value:  in,
						Detail: fmt.Sprintf("input %q producer %s is not a transitive upstream of %s", in, prod, u.ID),
					})
				}
			}
			if len(vs) >= limit {
				return vs
			}
		}
	}
	return vs
}

func allEqual(s []string) bool {
	for i := 1; i < len(s); i++ {
		if s[i] != s[0] {
			return false
		}
	}
	return true
}

// ParseScopeKey validates a hierarchical scope key and splits it into segments.
// A scope key is '/'-delimited, must not start with '/', has no empty segments,
// and contains no wildcards ('*', '?') or control characters. The kernel assigns
// no file-path meaning to keys.
func ParseScopeKey(key string) ([]string, error) {
	if key == "" {
		return nil, fmt.Errorf("scope key must not be empty")
	}
	if key[0] == '/' {
		return nil, fmt.Errorf("scope key %q must not start with '/'", key)
	}
	for _, r := range key {
		if r == '*' || r == '?' {
			return nil, fmt.Errorf("scope key %q must not contain wildcards", key)
		}
		if r < 0x20 || r == 0x7f {
			return nil, fmt.Errorf("scope key %q contains control characters", key)
		}
	}
	segs := strings.Split(key, "/")
	for _, seg := range segs {
		if seg == "" {
			return nil, fmt.Errorf("scope key %q contains an empty segment", key)
		}
	}
	return segs, nil
}

// CheckScopes validates scope key syntax on live units (scope_invalid) and checks
// hierarchical prefix non-overlap across pairs of unfinished units in the same
// repository that are not transitively ordered by dependencies (scope_overlap),
// using one prefix trie per repository. At most MaxViolations violations are returned.
func CheckScopes(units []Unit) []Violation {
	return checkScopes(units, buildAncestors(units), MaxViolations)
}

type scopeOwner struct {
	unitID string
	scope  string
}

type scopeNode struct {
	children map[string]*scopeNode
	owners   []scopeOwner
}

func (n *scopeNode) insert(segs []string, owner scopeOwner) {
	cur := n
	for _, s := range segs {
		if cur.children == nil {
			cur.children = map[string]*scopeNode{}
		}
		nxt := cur.children[s]
		if nxt == nil {
			nxt = &scopeNode{}
			cur.children[s] = nxt
		}
		cur = nxt
	}
	cur.owners = append(cur.owners, owner)
}

func checkScopes(units []Unit, anc ancestorGraph, limit int) []Violation {
	if limit <= 0 || len(units) == 0 {
		return nil
	}
	sorted := slices.Clone(units)
	slices.SortFunc(sorted, func(a, b Unit) int { return cmp.Compare(a.ID, b.ID) })

	var vs []Violation
	tries := map[string]*scopeNode{}

	for _, u := range sorted {
		if !u.Live() {
			continue
		}
		unfinished := u.Unfinished()
		seenScope := map[string]bool{}
		for _, raw := range u.Scope {
			if seenScope[raw] {
				continue
			}
			seenScope[raw] = true
			segs, err := ParseScopeKey(raw)
			if err != nil {
				vs = append(vs, Violation{
					Code:   CodeScopeInvalid,
					Unit:   u.ID,
					Value:  raw,
					Detail: err.Error(),
				})
				if len(vs) >= limit {
					return vs
				}
				continue
			}
			if !unfinished {
				continue
			}
			root := tries[u.Repo]
			if root == nil {
				root = &scopeNode{}
				tries[u.Repo] = root
			}
			root.insert(segs, scopeOwner{unitID: u.ID, scope: raw})
		}
	}

	type overlapKey struct {
		u1, u2, s1, s2 string
	}
	for _, repo := range slices.Sorted(maps.Keys(tries)) {
		seenPair := map[overlapKey]bool{}
		var ancestors []scopeOwner
		var walk func(n *scopeNode)
		walk = func(n *scopeNode) {
			if len(vs) >= limit {
				return
			}
			// Owners at this node were inserted in sorted unitID order; sort defensively
			// by (unitID, scope) to guarantee determinism.
			owners := n.owners
			if len(owners) > 1 {
				slices.SortFunc(owners, func(a, b scopeOwner) int {
					if c := cmp.Compare(a.unitID, b.unitID); c != 0 {
						return c
					}
					return cmp.Compare(a.scope, b.scope)
				})
			}
			record := func(a, b scopeOwner) {
				if len(vs) >= limit || a.unitID == b.unitID || anc.ordered(a.unitID, b.unitID) {
					return
				}
				u1, s1, u2, s2 := a.unitID, a.scope, b.unitID, b.scope
				if u1 > u2 || (u1 == u2 && s1 > s2) {
					u1, s1, u2, s2 = u2, s2, u1, s1
				}
				key := overlapKey{u1, u2, s1, s2}
				if seenPair[key] {
					return
				}
				seenPair[key] = true
				detail := fmt.Sprintf("scope %q overlaps with %s (%q)", b.scope, a.unitID, a.scope)
				if repo != "" {
					detail += fmt.Sprintf(" in repo %q", repo)
				}
				vs = append(vs, Violation{
					Code:   CodeScopeOverlap,
					Unit:   b.unitID,
					Value:  b.scope,
					Detail: detail,
				})
			}
			// Exact-match overlaps among owners at this node.
			for i := 0; i < len(owners) && len(vs) < limit; i++ {
				for j := i + 1; j < len(owners) && len(vs) < limit; j++ {
					record(owners[i], owners[j])
				}
			}
			// Strict-prefix overlaps between ancestor owners and this node's owners.
			for _, cur := range owners {
				for _, prev := range ancestors {
					record(prev, cur)
					if len(vs) >= limit {
						return
					}
				}
			}
			if len(n.children) == 0 || len(vs) >= limit {
				return
			}
			base := len(ancestors)
			ancestors = append(ancestors, owners...)
			for _, seg := range slices.Sorted(maps.Keys(n.children)) {
				walk(n.children[seg])
				if len(vs) >= limit {
					break
				}
			}
			ancestors = ancestors[:base]
		}
		walk(tries[repo])
		if len(vs) >= limit {
			return vs
		}
	}
	return vs
}
