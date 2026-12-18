// Package integrity implements the kernel's closed integrity check engine (N2):
// three closed set predicates over a restricted path grammar (unique, refs, covers),
// plan unit interface closure (inputs/outputs along transitive dependencies), and
// per-repository hierarchical scope non-overlap via prefix tries.
//
// All entry points are pure, deterministic functions with zero external dependencies
// so both pack loading (kernel/packs) and the flow engine (kernel/proactive/flow)
// share one implementation.
package integrity

import (
	"cmp"
	"fmt"
	"slices"
)

// MaxViolations caps the number of violations returned by a check so malformed or
// adversarial plans cannot cause unbounded output or quadratic memory growth.
const MaxViolations = 50

// Violation codes produced by the closed integrity engine.
const (
	// Predicate evaluation codes.
	CodeDup           = "dup"
	CodeDangling      = "dangling"
	CodeUncovered     = "uncovered"
	CodeType          = "type"
	CodeSourceMissing = "source_missing"

	// Interface closure codes.
	CodeOutputDuplicate  = "output_duplicate"
	CodeInputUnproduced  = "input_unproduced"
	CodeInputNotUpstream = "input_not_upstream"

	// Hierarchical scope codes.
	CodeScopeInvalid = "scope_invalid"
	CodeScopeOverlap = "scope_overlap"
)

// Built-in path source names. Any other source name refers to a material kind
// declared in the same capability pack.
const (
	SourceThis = "this"
	SourcePlan = "plan"
	SourceUnit = "unit"
)

// Closed set of predicate names.
const (
	PredUnique = "unique"
	PredRefs   = "refs"
	PredCovers = "covers"
)

// Violation is one deterministic integrity violation.
type Violation struct {
	Code   string `json:"code"`
	Unit   string `json:"unit,omitempty"`
	Check  string `json:"check,omitempty"`
	Value  string `json:"value,omitempty"`
	Detail string `json:"detail"`
}

func (v Violation) String() string {
	if v.Unit != "" {
		return fmt.Sprintf("%s %s %s", v.Code, v.Unit, v.Detail)
	}
	return fmt.Sprintf("%s %s", v.Code, v.Detail)
}

// UnitStatus classifies a plan unit's lifecycle for N2 checks.
type UnitStatus string

const (
	StatusPending   UnitStatus = "pending"
	StatusRunning   UnitStatus = "running"
	StatusDone      UnitStatus = "done"
	StatusAbandoned UnitStatus = "abandoned"
	StatusSkipped   UnitStatus = "skipped"
)

// Claim is one generic claim entry ({kind, id}) on a plan unit.
type Claim struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Unit is the domain-neutral projection of a plan unit consumed by N2 checks.
// Unit contracts are intentionally excluded: the kernel never reads contract fields.
type Unit struct {
	ID        string     `json:"id"`
	Repo      string     `json:"repo,omitempty"`
	Deps      []string   `json:"deps,omitempty"`
	Inputs    []string   `json:"inputs,omitempty"`
	Outputs   []string   `json:"outputs,omitempty"`
	Scope     []string   `json:"scope,omitempty"`
	Claims    []Claim    `json:"claims,omitempty"`
	FixOf     []string   `json:"fix_of,omitempty"`
	Status    UnitStatus `json:"status,omitempty"`    // empty defaults to StatusPending
	Satisfies bool       `json:"satisfies,omitempty"` // for StatusAbandoned: outputs still satisfy dependents
}

func (u Unit) status() UnitStatus {
	if u.Status == "" {
		return StatusPending
	}
	return u.Status
}

// Live reports whether the unit is surviving (neither abandoned nor skipped).
func (u Unit) Live() bool {
	s := u.status()
	return s != StatusAbandoned && s != StatusSkipped
}

// Unfinished reports whether the unit has not ended yet (pending or running).
func (u Unit) Unfinished() bool {
	s := u.status()
	return s == StatusPending || s == StatusRunning
}

// ProducesOutputs reports whether the unit's outputs count as produced in
// interface closure: all live units, plus abandoned units that satisfy dependents.
func (u Unit) ProducesOutputs() bool {
	return u.Live() || (u.status() == StatusAbandoned && u.Satisfies)
}

// UnitDocument builds the generic top-level document for source "unit".
// Only the seven allowed generic fields are exposed; contract is never included.
func UnitDocument(u Unit) map[string]any {
	claims := make([]any, len(u.Claims))
	for i, c := range u.Claims {
		claims[i] = map[string]any{"kind": c.Kind, "id": c.ID}
	}
	return map[string]any{
		"id":      u.ID,
		"repo":    u.Repo,
		"inputs":  stringSliceAny(u.Inputs),
		"outputs": stringSliceAny(u.Outputs),
		"scope":   stringSliceAny(u.Scope),
		"claims":  claims,
		"fix_of":  stringSliceAny(u.FixOf),
	}
}

// PlanDocument builds the document for source "plan": {units: [...]}, containing
// only surviving (live) units sorted by unit id for deterministic evaluation.
func PlanDocument(units []Unit) map[string]any {
	live := make([]Unit, 0, len(units))
	for _, u := range units {
		if u.Live() {
			live = append(live, u)
		}
	}
	slices.SortFunc(live, func(a, b Unit) int { return cmp.Compare(a.ID, b.ID) })
	docs := make([]any, len(live))
	for i, u := range live {
		docs[i] = UnitDocument(u)
	}
	return map[string]any{"units": docs}
}

func stringSliceAny(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

// CheckPlan runs the N2 checks on a plan in canonical order: interface closure,
// hierarchical scope non-overlap, and plan-level predicates (with source "plan"
// populated from PlanDocument(units)). At most MaxViolations violations are returned.
func CheckPlan(units []Unit, checks []Predicate, sources map[string]any) []Violation {
	anc := buildAncestors(units)
	var out []Violation
	out = append(out, checkClosure(units, anc, MaxViolations)...)
	if len(out) >= MaxViolations {
		return out[:MaxViolations]
	}
	out = append(out, checkScopes(units, anc, MaxViolations-len(out))...)
	if len(out) >= MaxViolations || len(checks) == 0 {
		return out
	}
	merged := make(map[string]any, len(sources)+1)
	for k, v := range sources {
		merged[k] = v
	}
	merged[SourcePlan] = PlanDocument(units)
	out = append(out, evalPredicates(checks, merged, MaxViolations-len(out))...)
	return out
}
