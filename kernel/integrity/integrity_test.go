package integrity

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
)

func TestParsePathValid(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw        string
		wantSource string
		wantSegs   int
	}{
		{"$", SourceThis, 0},
		{"this:$", SourceThis, 0},
		{"$.flows[].id", SourceThis, 2},
		{"this:$.flows[].actions[kind=business].id", SourceThis, 3},
		{"acceptance_doc:$.requirements[class=action].id", "acceptance_doc", 2},
		{"$.items[id=reg:http].name", SourceThis, 2},
		{"$.items[version=v1.0].path", SourceThis, 2},
		{"$.items[scope=pkg/a].id", SourceThis, 2},
		{"design-doc:$.registries[].id", "design-doc", 2},
		{"plan:$.units[].claims[kind=flow].id", SourcePlan, 3},
		{"plan:$.units[].claims[].kind", SourcePlan, 3},
		{"plan:$.units[repo=api-v2].outputs[]", SourcePlan, 2},
		{"plan:$.units[].id", SourcePlan, 2},
		{"unit:$.claims[kind=flow].id", SourceUnit, 2},
		{"unit:$.fix_of[]", SourceUnit, 1},
		{"unit:$.inputs[]", SourceUnit, 1},
		{"unit:$.outputs[]", SourceUnit, 1},
		{"unit:$.scope[]", SourceUnit, 1},
		{"unit:$.repo", SourceUnit, 1},
		{"unit:$.id", SourceUnit, 1},
	}
	for _, tc := range cases {
		p, err := ParsePath(tc.raw)
		if err != nil {
			t.Errorf("ParsePath(%q) unexpected error: %v", tc.raw, err)
			continue
		}
		if p.Source != tc.wantSource || len(p.Segments) != tc.wantSegs {
			t.Errorf("ParsePath(%q) = (source=%q, segs=%d), want (%q, %d)",
				tc.raw, p.Source, len(p.Segments), tc.wantSource, tc.wantSegs)
		}
	}
}

func TestParsePathInvalid(t *testing.T) {
	t.Parallel()
	bad := []struct {
		raw     string
		wantSub string
	}{
		{"", "empty"},
		{" $.a", "whitespace"},
		{"foo", "$"},
		{":$.a", "invalid source"},
		{"a:b:$.c", "$"},
		{"$.", "invalid field"},
		{"$.a.", "invalid field"},
		{"$..a", "invalid field"},
		{"$[]", "expected '.'"},
		{"$.a[k=v", "unclosed"},
		{"$.a[k=v][k2=v2]", "at most one selector"},
		{"$.a[][k=v]", "at most one selector"},
		{"$.a[k=v][]", "at most one selector"},
		{"$.a[][]", "at most one selector"},
		{"$.a[]extra", "expected '.'"},
		{"$.a[k]", "must be [key=value]"},
		{"$.a[=v]", "invalid selector key"},
		{"$.a[k=]", "invalid selector literal"},
		{"$.a[k=v=w]", "invalid selector literal"},
		{"$.a[k=v,w]", "invalid selector literal"},
		{"$.a[k= v]", "invalid selector literal"},
		// Invariant 31 / load check 13: plan & unit cannot enter contract or non-generic fields.
		{"unit:$", "requires a unit field"},
		{"unit:$.contract", "contract"},
		{"unit:$.contract.objective", "contract"},
		{"unit:$.held", "not an allowed generic"},
		{"unit:$.title", "not an allowed generic"},
		{"unit:$.claims[other=x].id", "kind or id"},
		{"unit:$.claims[kind=flow].extra", "plain .kind or .id"},
		{"unit:$.id.nested", "no nested fields"},
		{"unit:$.inputs[x=y]", "does not hold objects"},
		{"plan:$", "must traverse units"},
		{"plan:$.other[].id", "must start with $.units"},
		{"plan:$.units.id", "must start with $.units"},
		{"plan:$.units[].contract.objective", "contract"},
		{"plan:$.units[contract=x].id", "contract"},
		{"plan:$.units[held=true].id", "not an allowed generic"},
		{"plan:$.units[].title", "not an allowed generic"},
	}
	for _, tc := range bad {
		if _, err := ParsePath(tc.raw); err == nil {
			t.Errorf("ParsePath(%q) succeeded, want error containing %q", tc.raw, tc.wantSub)
		} else if !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("ParsePath(%q) error = %q, want substring %q", tc.raw, err.Error(), tc.wantSub)
		}
	}
}

func TestValidatePathAndPredicateScope(t *testing.T) {
	t.Parallel()
	kinds := map[string]bool{"design_doc": true, "acceptance_doc": true}

	matScope := Scope{AllowThis: true, MaterialKinds: kinds}
	expandScope := Scope{AllowPlan: true, MaterialKinds: kinds}
	unitScope := Scope{AllowUnit: true, MaterialKinds: kinds}

	okPreds := []struct {
		raw   string
		scope Scope
	}{
		{"unique($.flows[].id)", matScope},
		{"refs($.flows[].id, acceptance_doc:$.flows[].id)", matScope},
		{"covers(acceptance_doc:$.flows[].id, plan:$.units[].claims[kind=flow].id)", expandScope},
		{"refs(plan:$.units[].claims[kind=registry].id, design_doc:$.registries[].id)", expandScope},
	}
	for _, tc := range okPreds {
		pred, err := ParsePredicate(tc.raw)
		if err != nil {
			t.Fatalf("ParsePredicate(%q): %v", tc.raw, err)
		}
		if err := ValidatePredicate(pred, tc.scope); err != nil {
			t.Errorf("ValidatePredicate(%q) unexpected error: %v", tc.raw, err)
		}
	}

	pUnit, err := ParsePath("unit:$.claims[kind=flow].id")
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidatePath(pUnit, unitScope); err != nil {
		t.Errorf("ValidatePath(unit) in unit scope: %v", err)
	}
	if err := ValidatePath(pUnit, expandScope); err == nil {
		t.Error("unit source should be rejected in expand scope")
	}

	pPlan, err := ParsePath("plan:$.units[].id")
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidatePath(pPlan, unitScope); err == nil {
		t.Error("plan source should be rejected in unit scope")
	}

	pThis, err := ParsePath("$.flows[].id")
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidatePath(pThis, expandScope); err == nil {
		t.Error("this source should be rejected in expand scope")
	}

	pUndeclared, err := ParsePath("unknown_doc:$.items[].id")
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidatePath(pUndeclared, expandScope); err == nil {
		t.Error("undeclared material kind should be rejected")
	}
}

func TestParsePredicateErrors(t *testing.T) {
	t.Parallel()
	bad := []string{
		"",
		"unique",
		"unique()",
		"unique($.a[], $.b[])",
		"unique ($.a[])",
		"refs($.a[])",
		"refs($.a[], $.b[], $.c[])",
		"covers($.a[], )",
		"subset($.a[], $.b[])",
		"unique($.a[]) trailing",
		"unique($.a[]",
		"refs($.a[], unique($.b[]))",
	}
	for _, raw := range bad {
		if _, err := ParsePredicate(raw); err == nil {
			t.Errorf("ParsePredicate(%q) succeeded, want error", raw)
		}
	}
}

func mustPred(t *testing.T, raw string) Predicate {
	t.Helper()
	p, err := ParsePredicate(raw)
	if err != nil {
		t.Fatalf("ParsePredicate(%q): %v", raw, err)
	}
	return p
}

func decodeJSON(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	return v
}

func TestPredicatesAcceptanceAndPlanChecks(t *testing.T) {
	t.Parallel()
	designDoc := decodeJSON(t, `{
		"registries": [{"id": "reg-http", "path": "api/routes.go"}, {"id": "reg-cmd", "path": "kernel/cmd.go"}]
	}`)
	acceptanceDoc := decodeJSON(t, `{
		"flows": [
			{"id": "F1", "actions": [
				{"id": "A1", "kind": "business", "requirement_ids": ["R1", "R2"]},
				{"id": "A2", "kind": "step", "requirement_ids": ["R1"]}
			]},
			{"id": "F2", "actions": [
				{"id": "A3", "kind": "business", "requirement_ids": ["R3"]}
			]}
		],
		"requirements": [
			{"id": "R1", "class": "action"},
			{"id": "R2", "class": "action"},
			{"id": "R3", "class": "action"},
			{"id": "T1", "class": "technical"},
			{"id": "O1", "class": "out_of_scope"}
		]
	}`)

	// 1. acceptance_doc's own 5 predicates pass.
	accPreds := []Predicate{
		mustPred(t, "unique($.flows[].id)"),
		mustPred(t, "unique($.flows[].actions[].id)"),
		mustPred(t, "unique($.requirements[].id)"),
		mustPred(t, "refs($.flows[].actions[].requirement_ids[], $.requirements[class=action].id)"),
		mustPred(t, "covers($.requirements[class=action].id, $.flows[].actions[].requirement_ids[])"),
	}
	if vs := EvalPredicates(accPreds, map[string]any{SourceThis: acceptanceDoc}); len(vs) != 0 {
		t.Fatalf("acceptance_doc checks failed: %v", vs)
	}

	// 2. Plan's 6 expand.checks pass; abandoned/skipped units are excluded from plan view.
	units := []Unit{
		{
			ID: "u1", Repo: "main", Scope: []string{"pkg/a"},
			Claims: []Claim{
				{Kind: "flow", ID: "F1"},
				{Kind: "action", ID: "A1"},
				{Kind: "requirement", ID: "T1"},
				{Kind: "registry", ID: "reg-http"},
			},
		},
		{
			ID: "u2", Repo: "main", Scope: []string{"pkg/b"},
			Claims: []Claim{
				{Kind: "flow", ID: "F2"},
				{Kind: "action", ID: "A3"},
			},
		},
		{
			ID: "u-dead", Status: StatusAbandoned,
			Claims: []Claim{{Kind: "flow", ID: "F-BOGUS"}, {Kind: "registry", ID: "reg-missing"}},
		},
		{
			ID: "u-skip", Status: StatusSkipped,
			Claims: []Claim{{Kind: "flow", ID: "F-BOGUS-2"}},
		},
	}
	expandPreds := []Predicate{
		mustPred(t, "refs(plan:$.units[].claims[kind=flow].id, acceptance_doc:$.flows[].id)"),
		mustPred(t, "covers(acceptance_doc:$.flows[].id, plan:$.units[].claims[kind=flow].id)"),
		mustPred(t, "covers(acceptance_doc:$.flows[].actions[kind=business].id, plan:$.units[].claims[kind=action].id)"),
		mustPred(t, "refs(plan:$.units[].claims[kind=requirement].id, acceptance_doc:$.requirements[class=technical].id)"),
		mustPred(t, "covers(acceptance_doc:$.requirements[class=technical].id, plan:$.units[].claims[kind=requirement].id)"),
		mustPred(t, "refs(plan:$.units[].claims[kind=registry].id, design_doc:$.registries[].id)"),
	}
	sources := map[string]any{
		"acceptance_doc": acceptanceDoc,
		"design_doc":     designDoc,
	}
	if vs := CheckPlan(units, expandPreds, sources); len(vs) != 0 {
		t.Fatalf("CheckPlan failed on valid plan: %v", vs)
	}
}

func TestPredicateViolationsAndEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("unique_dup_and_dedup", func(t *testing.T) {
		doc := map[string]any{
			"items": []any{
				map[string]any{"id": "a"},
				map[string]any{"id": "b"},
				map[string]any{"id": "a"},
				map[string]any{"id": "a"},
				map[string]any{"id": int(7)},
				map[string]any{"id": float64(7)},
			},
		}
		vs := EvalPredicate(mustPred(t, "unique($.items[].id)"), map[string]any{SourceThis: doc})
		if len(vs) != 2 || vs[0].Code != CodeDup || vs[0].Value != "a" || vs[1].Code != CodeDup || vs[1].Value != "7" {
			t.Fatalf("got %+v, want dup a and dup 7", vs)
		}
	})

	t.Run("refs_dangling_and_covers_uncovered", func(t *testing.T) {
		doc := decodeJSON(t, `{
			"refs": ["R1", "R9", "R9"],
			"targets": ["R1", "R2"]
		}`)
		vsRef := EvalPredicate(mustPred(t, "refs($.refs[], $.targets[])"), map[string]any{SourceThis: doc})
		if len(vsRef) != 1 || vsRef[0].Code != CodeDangling || vsRef[0].Value != "R9" {
			t.Fatalf("refs got %+v, want single dangling R9", vsRef)
		}
		vsCov := EvalPredicate(mustPred(t, "covers($.targets[], $.refs[])"), map[string]any{SourceThis: doc})
		if len(vsCov) != 1 || vsCov[0].Code != CodeUncovered || vsCov[0].Value != "R2" {
			t.Fatalf("covers got %+v, want single uncovered R2", vsCov)
		}
	})

	t.Run("missing_source_reports_source_missing_not_dangling", func(t *testing.T) {
		doc := decodeJSON(t, `{"flows": [{"id": "F1"}]}`)
		vs := EvalPredicate(mustPred(t, "refs($.flows[].id, acceptance_doc:$.flows[].id)"), map[string]any{SourceThis: doc})
		if len(vs) != 1 || vs[0].Code != CodeSourceMissing || vs[0].Value != "acceptance_doc" {
			t.Fatalf("got %+v, want source_missing for acceptance_doc", vs)
		}
	})

	t.Run("type_errors_and_scalars", func(t *testing.T) {
		p, _ := ParsePath("$.vals[]")
		okVals, vs := EvalPath(p, map[string]any{SourceThis: map[string]any{
			"vals": []any{"s", int(1), int64(-2), uint64(3), float64(4), json.Number("5")},
		}})
		if len(vs) != 0 || !slices.Equal(okVals, []string{"s", "1", "-2", "3", "4", "5"}) {
			t.Fatalf("valid scalars got vals=%v vs=%v", okVals, vs)
		}

		badLeaves := []any{true, 1.5, nil, map[string]any{"k": "v"}, []any{"nested"}, math.NaN(), math.Inf(1), json.Number("1.5")}
		for _, leaf := range badLeaves {
			_, ev := EvalPath(p, map[string]any{SourceThis: map[string]any{"vals": []any{leaf}}})
			if len(ev) != 1 || ev[0].Code != CodeType {
				t.Errorf("leaf %#v: got %+v, want CodeType", leaf, ev)
			}
		}

		// Non-array on [] and non-object before .field.
		pNested, _ := ParsePath("$.a[].b")
		if _, ev := EvalPath(pNested, map[string]any{SourceThis: map[string]any{"a": "not-array"}}); len(ev) != 1 || ev[0].Code != CodeType {
			t.Errorf("non-array: got %+v, want CodeType", ev)
		}
		if _, ev := EvalPath(pNested, map[string]any{SourceThis: map[string]any{"a": []any{"not-object"}}}); len(ev) != 1 || ev[0].Code != CodeType {
			t.Errorf("non-object before .b: got %+v, want CodeType", ev)
		}

		// Integer selector value matching + optional missing field skipped.
		pSel, _ := ParsePath("$.items[tier=2].id")
		got, ev := EvalPath(pSel, map[string]any{SourceThis: map[string]any{
			"items": []any{
				map[string]any{"id": "x", "tier": float64(2)},
				map[string]any{"id": "y", "tier": float64(1)},
				map[string]any{"id": "z"}, // missing tier
			},
		}})
		if len(ev) != 0 || !slices.Equal(got, []string{"x"}) {
			t.Errorf("int selector got vals=%v ev=%v", got, ev)
		}
	})

	t.Run("unit_document_evaluates_obligations_paths", func(t *testing.T) {
		u := Unit{
			ID:      "u1",
			Outputs: []string{"api:v1", "api:v2"},
			Claims:  []Claim{{Kind: "flow", ID: "F1"}, {Kind: "action", ID: "A1"}},
			FixOf:   []string{"dfx-1234"},
		}
		src := map[string]any{SourceUnit: UnitDocument(u)}
		pFlow, _ := ParsePath("unit:$.claims[kind=flow].id")
		pFix, _ := ParsePath("unit:$.fix_of[]")
		pOut, _ := ParsePath("unit:$.outputs[]")
		v1, e1 := EvalPath(pFlow, src)
		v2, e2 := EvalPath(pFix, src)
		v3, e3 := EvalPath(pOut, src)
		if len(e1)+len(e2)+len(e3) != 0 || !slices.Equal(v1, []string{"F1"}) || !slices.Equal(v2, []string{"dfx-1234"}) || !slices.Equal(v3, []string{"api:v1", "api:v2"}) {
			t.Fatalf("unexpected unit eval: %v %v %v errs=%v %v %v", v1, v2, v3, e1, e2, e3)
		}
	})
}

func TestCheckClosure(t *testing.T) {
	t.Parallel()

	t.Run("valid_transitive_dag", func(t *testing.T) {
		units := []Unit{
			{ID: "u1", Outputs: []string{"iface-a"}},
			{ID: "u2", Deps: []string{"u1"}, Inputs: []string{"iface-a"}, Outputs: []string{"iface-b"}},
			{ID: "u3", Deps: []string{"u2"}, Inputs: []string{"iface-a", "iface-b"}}, // iface-a is transitive upstream
		}
		if vs := CheckClosure(units); len(vs) != 0 {
			t.Fatalf("expected valid closure, got %v", vs)
		}
	})

	t.Run("output_duplicate_across_and_within_units", func(t *testing.T) {
		units := []Unit{
			{ID: "u1", Outputs: []string{"dup-cross", "dup-self", "dup-self"}},
			{ID: "u2", Outputs: []string{"dup-cross"}},
		}
		vs := CheckClosure(units)
		if len(vs) != 2 {
			t.Fatalf("got %+v, want 2 output_duplicate violations", vs)
		}
		if vs[0].Code != CodeOutputDuplicate || vs[0].Value != "dup-cross" || vs[0].Unit != "u2" {
			t.Errorf("vs[0] = %+v, want dup-cross on u2", vs[0])
		}
		if vs[1].Code != CodeOutputDuplicate || vs[1].Value != "dup-self" || vs[1].Unit != "u1" {
			t.Errorf("vs[1] = %+v, want dup-self on u1", vs[1])
		}
	})

	t.Run("input_unproduced_and_not_upstream_and_self", func(t *testing.T) {
		units := []Unit{
			{ID: "u1", Outputs: []string{"x", "self"}, Inputs: []string{"self", "missing"}},
			{ID: "u2", Inputs: []string{"x"}}, // parallel sibling, not upstream
			{ID: "u3", Deps: []string{"u4"}, Outputs: []string{"y"}},
			{ID: "u4", Inputs: []string{"y"}}, // reversed dep: producer is downstream
		}
		vs := CheckClosure(units)
		want := []struct {
			code, unit, val string
		}{
			{CodeInputNotUpstream, "u1", "self"},
			{CodeInputUnproduced, "u1", "missing"},
			{CodeInputNotUpstream, "u2", "x"},
			{CodeInputNotUpstream, "u4", "y"},
		}
		if len(vs) != len(want) {
			t.Fatalf("got %d violations %+v, want %d", len(vs), vs, len(want))
		}
		for i, w := range want {
			if vs[i].Code != w.code || vs[i].Unit != w.unit || vs[i].Value != w.val {
				t.Errorf("vs[%d] = %+v, want (%s, %s, %s)", i, vs[i], w.code, w.unit, w.val)
			}
		}
	})

	t.Run("abandoned_and_skipped_lifecycle", func(t *testing.T) {
		// Abandoned with Satisfies=true satisfies downstream u2, and its own unproduced input is ignored.
		unitsOK := []Unit{
			{ID: "u1", Status: StatusAbandoned, Satisfies: true, Inputs: []string{"ignored"}, Outputs: []string{"x"}},
			{ID: "u2", Deps: []string{"u1"}, Inputs: []string{"x"}},
			{ID: "u3", Status: StatusAbandoned, Satisfies: false, Outputs: []string{"x"}}, // does not collide
			{ID: "u4", Status: StatusSkipped, Inputs: []string{"missing"}, Outputs: []string{"x"}},
		}
		if vs := CheckClosure(unitsOK); len(vs) != 0 {
			t.Fatalf("expected valid closure with satisfied abandoned unit, got %v", vs)
		}

		// Abandoned with Satisfies=false does NOT satisfy downstream consumer.
		unitsFail := []Unit{
			{ID: "u1", Status: StatusAbandoned, Satisfies: false, Outputs: []string{"x"}},
			{ID: "u2", Deps: []string{"u1"}, Inputs: []string{"x"}},
		}
		vs := CheckClosure(unitsFail)
		if len(vs) != 1 || vs[0].Code != CodeInputUnproduced || vs[0].Unit != "u2" {
			t.Fatalf("got %+v, want input_unproduced on u2", vs)
		}

		// Abandoned with Satisfies=true still conflicts if a live unit produces the same output.
		unitsDup := []Unit{
			{ID: "u1", Status: StatusAbandoned, Satisfies: true, Outputs: []string{"x"}},
			{ID: "u2", Outputs: []string{"x"}},
		}
		vsDup := CheckClosure(unitsDup)
		if len(vsDup) != 1 || vsDup[0].Code != CodeOutputDuplicate {
			t.Fatalf("got %+v, want output_duplicate", vsDup)
		}
	})

	t.Run("cycle_safe_standalone", func(t *testing.T) {
		units := []Unit{
			{ID: "a", Deps: []string{"b"}, Outputs: []string{"oa"}, Inputs: []string{"oa", "ob"}},
			{ID: "b", Deps: []string{"a"}, Outputs: []string{"ob"}, Inputs: []string{"oa"}},
		}
		vs := CheckClosure(units)
		// a cannot consume its own output oa even in a cycle; ob from b and oa from a are cross-reachable.
		if len(vs) != 1 || vs[0].Code != CodeInputNotUpstream || vs[0].Unit != "a" || vs[0].Value != "oa" {
			t.Fatalf("cycle-safe closure got %+v, want self-input violation on a/oa", vs)
		}
	})
}

func TestParseScopeKey(t *testing.T) {
	t.Parallel()
	valid := []struct {
		key  string
		want []string
	}{
		{"kernel", []string{"kernel"}},
		{"kernel/proactive/flow", []string{"kernel", "proactive", "flow"}},
		{"kernel/items.go", []string{"kernel", "items.go"}},
		{"第1章/第2节", []string{"第1章", "第2节"}},
		{"db:users/shard_0", []string{"db:users", "shard_0"}},
	}
	for _, tc := range valid {
		segs, err := ParseScopeKey(tc.key)
		if err != nil || !slices.Equal(segs, tc.want) {
			t.Errorf("ParseScopeKey(%q) = (%v, %v), want (%v, nil)", tc.key, segs, err, tc.want)
		}
	}

	invalid := []string{"", "/", "/a", "/a/b", "a/", "a//b", "a/*", "a/**", "a/?", "a/b*c", "a\nb", "a\tb"}
	for _, key := range invalid {
		if _, err := ParseScopeKey(key); err == nil {
			t.Errorf("ParseScopeKey(%q) succeeded, want error", key)
		}
	}
}

func TestCheckScopes(t *testing.T) {
	t.Parallel()

	t.Run("invalid_scope_reported", func(t *testing.T) {
		units := []Unit{
			{ID: "u1", Scope: []string{"/abs", "pkg/**", "ok/path"}},
			{ID: "u2", Status: StatusAbandoned, Scope: []string{"/ignored"}},
		}
		vs := CheckScopes(units)
		if len(vs) != 2 || vs[0].Code != CodeScopeInvalid || vs[0].Value != "/abs" || vs[1].Code != CodeScopeInvalid || vs[1].Value != "pkg/**" {
			t.Fatalf("got %+v, want 2 scope_invalid on u1", vs)
		}
	})

	t.Run("prefix_overlap_and_segment_boundaries", func(t *testing.T) {
		units := []Unit{
			{ID: "u1", Repo: "r1", Scope: []string{"api", "api/v1"}},          // self-overlap allowed
			{ID: "u2", Repo: "r1", Scope: []string{"api-v2", "other/branch"}}, // segment boundary: api != api-v2
			{ID: "u3", Repo: "r2", Scope: []string{"api"}},                    // different repo allowed
		}
		if vs := CheckScopes(units); len(vs) != 0 {
			t.Fatalf("expected no overlap, got %v", vs)
		}

		// Exact match and strict prefix overlap (both shallow->deep and deep->shallow).
		overlapUnits := []Unit{
			{ID: "u1", Repo: "r1", Scope: []string{"pkg/auth"}},
			{ID: "u2", Repo: "r1", Scope: []string{"pkg/auth"}},       // exact
			{ID: "u3", Repo: "r1", Scope: []string{"pkg/auth/token"}}, // descendant of u1 & u2
			{ID: "u4", Repo: "r1", Scope: []string{"pkg"}},            // ancestor of u1, u2, u3
		}
		vs := CheckScopes(overlapUnits)
		// Pairs overlapping among {u1,u2,u3,u4}: (u1,u2), (u4,u1), (u4,u2), (u1,u3), (u2,u3), (u4,u3) = 6 pairs.
		if len(vs) != 6 {
			t.Fatalf("got %d overlaps %+v, want 6", len(vs), vs)
		}
		for _, v := range vs {
			if v.Code != CodeScopeOverlap {
				t.Errorf("unexpected code %+v", v)
			}
		}
	})

	t.Run("dependency_ordered_and_finished_units_exempt", func(t *testing.T) {
		// Diamond: u1 -> u2, u1 -> u3, u2 -> u4, u3 -> u4.
		// u1 and u4 share "core" (transitively ordered -> OK).
		// u2 and u3 share "shared/sub" vs "shared" (unordered siblings -> OVERLAP).
		// u5 is done on "shared" (finished -> OK); u6 is running on "core/sub" (unordered with u1/u4 -> OVERLAP).
		units := []Unit{
			{ID: "u1", Repo: "r1", Status: StatusPending, Scope: []string{"core"}},
			{ID: "u2", Repo: "r1", Deps: []string{"u1"}, Status: StatusPending, Scope: []string{"shared"}},
			{ID: "u3", Repo: "r1", Deps: []string{"u1"}, Status: StatusRunning, Scope: []string{"shared/sub"}},
			{ID: "u4", Repo: "r1", Deps: []string{"u2", "u3"}, Status: StatusPending, Scope: []string{"core"}},
			{ID: "u5", Repo: "r1", Status: StatusDone, Scope: []string{"shared"}},
			{ID: "u6", Repo: "r1", Status: StatusAbandoned, Scope: []string{"core"}},
			{ID: "u7", Repo: "r1", Status: StatusSkipped, Scope: []string{"core"}},
		}
		vs := CheckScopes(units)
		if len(vs) != 1 || vs[0].Code != CodeScopeOverlap || vs[0].Unit != "u3" || vs[0].Value != "shared/sub" {
			t.Fatalf("got %+v, want single overlap between u2 and u3", vs)
		}
	})
}

func TestDeterminismAndScaleCap(t *testing.T) {
	t.Parallel()

	// Permuting input units must produce identical violations.
	base := []Unit{
		{ID: "u3", Repo: "r1", Inputs: []string{"missing"}, Scope: []string{"a/b"}},
		{ID: "u1", Repo: "r1", Outputs: []string{"dup"}, Scope: []string{"a"}},
		{ID: "u2", Repo: "r1", Outputs: []string{"dup"}, Scope: []string{"a/b/c"}},
	}
	rev := slices.Clone(base)
	slices.Reverse(rev)
	v1 := CheckPlan(base, nil, nil)
	v2 := CheckPlan(rev, nil, nil)
	if !slices.Equal(v1, v2) {
		t.Fatalf("non-deterministic output:\nbase: %+v\nrev:  %+v", v1, v2)
	}

	// Adversarial: 500 unordered units all claiming the same scope -> capped cleanly at MaxViolations.
	allOverlap := make([]Unit, 500)
	for i := range allOverlap {
		allOverlap[i] = Unit{ID: fmt.Sprintf("u%03d", i), Repo: "r1", Scope: []string{"root"}}
	}
	vsCap := CheckScopes(allOverlap)
	if len(vsCap) != MaxViolations {
		t.Fatalf("adversarial overlap count = %d, want cap %d", len(vsCap), MaxViolations)
	}

	// Scale: 500 units with ~4000 edges, interface chain and disjoint scopes passes cleanly.
	scale := make([]Unit, 500)
	for i := range scale {
		u := Unit{
			ID:      fmt.Sprintf("u%03d", i),
			Repo:    fmt.Sprintf("repo-%d", i%4),
			Outputs: []string{fmt.Sprintf("out-%03d", i)},
			Scope:   []string{fmt.Sprintf("mod-%d/u%03d", i%10, i)},
		}
		if i > 0 {
			for d := max(0, i-8); d < i; d++ {
				u.Deps = append(u.Deps, fmt.Sprintf("u%03d", d))
			}
			u.Inputs = []string{fmt.Sprintf("out-%03d", i-1)}
		}
		scale[i] = u
	}
	if vs := CheckPlan(scale, nil, nil); len(vs) != 0 {
		t.Fatalf("500-unit valid plan failed: %v", vs[:min(5, len(vs))])
	}
}
