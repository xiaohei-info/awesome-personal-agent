package flow

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/integrity"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// T-AMEND: a revision is checked whole against the plan as it would be; each op has its rule, and only fix units and
// dependencies from them to parked units leave the scope unchanged.
func TestCheckDelta(t *testing.T) {
	repos := []string{"github.com/o/a"}
	plan := []UnitFact{
		{ID: "done", Title: "d", State: UnitDone, Seq: 1, Repo: repos[0], Outputs: []string{"api"}},
		{ID: "run", Title: "r", State: UnitRunning, Phase: domain.PhaseOpen, Seq: 2, Repo: repos[0], Deps: []string{"done"}},
		{ID: "park", Title: "p", State: UnitRunning, Phase: domain.PhaseWaiting, Parked: true, Seq: 3, Repo: repos[0]},
		{ID: "back", Title: "b", State: UnitRunning, Phase: domain.PhaseNeedsInput, Seq: 4, Repo: repos[0]},
		{ID: "wait", Title: "w", State: UnitPending, Seq: 5, Repo: repos[0], Scope: []string{"docs/api"}},
	}
	open := map[string]bool{"accept/F1": true}
	fix := func(id string, fixOf ...string) PlanOp {
		return PlanOp{Op: OpAddUnit, PlanUnit: PlanUnit{ID: id, Title: id}, Purpose: PurposeFix, FixOf: fixOf}
	}
	scopeUnit := func(u PlanUnit) PlanOp { return PlanOp{Op: OpAddUnit, PlanUnit: u, Purpose: PurposeScope} }
	contract := PlanRules{Contract: map[string]any{"type": "object", "required": []any{"objective"}}}
	covers, _ := integrity.ParsePredicate("covers(acceptance_doc:$.flows[].id, plan:$.units[].claims[kind=flow].id)")
	cases := []struct {
		name  string
		ops   []PlanOp
		rules PlanRules
		want  string // the first finding's prefix; "" when it holds
		scope bool
	}{
		{"a fix unit for an open blocker", []PlanOp{fix("f1", "accept/F1")}, PlanRules{}, "", false},
		{"a fix unit and a dependency from it to a parked unit", []PlanOp{fix("f1", "accept/F1"), {Op: OpAddDep, From: "f1", To: "park"}}, PlanRules{}, "", false},
		{"a dependency to a unit not parked changes the scope", []PlanOp{fix("f1", "accept/F1"), {Op: OpAddDep, From: "f1", To: "wait"}}, PlanRules{}, "", true},
		{"a fix unit names what it fixes", []PlanOp{fix("f1")}, PlanRules{}, "plan_invalid:fix_of f1", false},
		{"a fix unit fixes an open blocker only", []PlanOp{fix("f1", "review/F9")}, PlanRules{}, "plan_invalid:fix_of f1", false},
		{"a scope unit", []PlanOp{scopeUnit(PlanUnit{ID: "s1", Title: "s", Deps: []string{"done"}})}, PlanRules{}, "", true},
		{"an id is never reused", []PlanOp{scopeUnit(PlanUnit{ID: "done", Title: "again"})}, PlanRules{}, "plan_invalid:id", true},
		{"a done unit takes no dependency", []PlanOp{{Op: OpAddDep, From: "wait", To: "done"}}, PlanRules{}, "plan_invalid:dep done", true},
		{"no cycle", []PlanOp{{Op: OpAddDep, From: "run", To: "done"}}, PlanRules{}, "plan_invalid:dep done", true},
		{"a cycle through pending units", []PlanOp{scopeUnit(PlanUnit{ID: "s1", Title: "s", Deps: []string{"wait"}}), {Op: OpAddDep, From: "s1", To: "wait"}},
			PlanRules{}, "plan_invalid:cycle", true},
		{"a pending unit is abandoned", []PlanOp{{Op: OpAbandon, Unit: "wait", Satisfies: true}}, PlanRules{}, "", true},
		{"a handed-back unit is abandoned", []PlanOp{{Op: OpAbandon, Unit: "back"}}, PlanRules{}, "", true},
		{"a running unit is not abandoned", []PlanOp{{Op: OpAbandon, Unit: "run"}}, PlanRules{}, "plan_invalid:op run", true},
		{"only a pending unit is held", []PlanOp{{Op: OpHold, Unit: "run", PlanUnit: PlanUnit{Held: true}}}, PlanRules{}, "plan_invalid:op run", true},
		{"the complexity of pending and running units", []PlanOp{{Op: OpComplexity, Unit: "run", PlanUnit: PlanUnit{Complexity: "heavy"}}, {Op: OpComplexity, Unit: "wait"}}, PlanRules{}, "", false},
		{"no complexity on a done unit", []PlanOp{{Op: OpComplexity, Unit: "done", PlanUnit: PlanUnit{Complexity: "light"}}}, PlanRules{}, "plan_invalid:op done", false},
		{"an unknown complexity", []PlanOp{{Op: OpComplexity, Unit: "wait", PlanUnit: PlanUnit{Complexity: "huge"}}}, PlanRules{}, "plan_invalid:complexity wait", false},
		{"interface closure", []PlanOp{scopeUnit(PlanUnit{ID: "s1", Title: "s", Inputs: []string{"db"}})}, PlanRules{}, "plan_invalid:" + integrity.CodeInputUnproduced, true},
		{"an input from an upstream", []PlanOp{scopeUnit(PlanUnit{ID: "s1", Title: "s", Inputs: []string{"api"}, Deps: []string{"done"}})}, PlanRules{}, "", true},
		{"scopes of units that may run together", []PlanOp{scopeUnit(PlanUnit{ID: "s1", Title: "s", Scope: []string{"docs"}})}, PlanRules{}, "plan_invalid:" + integrity.CodeScopeOverlap, true},
		{"a repo the project does not have", []PlanOp{scopeUnit(PlanUnit{ID: "s1", Title: "s", Repo: "github.com/elsewhere/x"})}, PlanRules{}, "plan_invalid:repo s1", true},
		{"the repo is resolved before scopes compare", []PlanOp{scopeUnit(PlanUnit{ID: "s1", Title: "s", Repo: "https://github.com/o/a.git", Scope: []string{"docs/api/v2"}})},
			PlanRules{}, "plan_invalid:" + integrity.CodeScopeOverlap, true},
		{"the contract schema", []PlanOp{scopeUnit(PlanUnit{ID: "s1", Title: "s", Contract: json.RawMessage(`{"goal":"x"}`)})}, contract, "plan_invalid:contract s1", true},
		{"a contract that holds", []PlanOp{scopeUnit(PlanUnit{ID: "s1", Title: "s", Contract: json.RawMessage(`{"objective":"x"}`)})}, contract, "", true},
		{"a check reading a material", []PlanOp{scopeUnit(PlanUnit{ID: "s1", Title: "s", Claims: []Claim{{Kind: "flow", ID: "f2"}}})},
			PlanRules{Checks: []integrity.Predicate{covers}, Sources: map[string]any{"acceptance_doc": map[string]any{"flows": []any{map[string]any{"id": "f1"}}}}},
			"plan_invalid:" + integrity.CodeUncovered, true},
		{"a check without its material", []PlanOp{scopeUnit(PlanUnit{ID: "s1", Title: "s"})}, PlanRules{Checks: []integrity.Predicate{covers}},
			"plan_invalid:" + integrity.CodeSourceMissing, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := slices.Clone(plan)
			after, bad, scope := checkDelta(c.ops, plan, repos, open, c.rules)
			switch {
			case c.want == "" && len(bad) > 0:
				t.Fatalf("findings %v, want none", bad)
			case c.want != "" && (len(bad) == 0 || !strings.HasPrefix(bad[0], c.want)):
				t.Fatalf("findings %v, want %q first", bad, c.want)
			case c.want == "" && scope != c.scope:
				t.Fatalf("scope %v, want %v", scope, c.scope)
			}
			if !slices.EqualFunc(plan, before, func(a, b UnitFact) bool { return a.State == b.State && slices.Equal(a.Deps, b.Deps) }) {
				t.Fatal("the plan read was changed in place")
			}
			if c.want == "" && c.ops[0].Op == OpAbandon && c.ops[0].Unit == "wait" {
				if u := after[4]; u.State != UnitDropped || !u.Satisfies {
					t.Fatalf("abandoned unit %+v", u)
				}
			}
		})
	}
}

// A unit abandoned with satisfies_dependents lets the units that depend on it start; abandoned without, they are skipped.
func TestAbandonedSatisfies(t *testing.T) {
	for _, satisfies := range []bool{true, false} {
		in := unitsStep([]UnitFact{{ID: "a", Item: "ia", State: UnitDropped, Satisfies: satisfies}, {ID: "b", Item: "ib", State: UnitPending, Seq: 2, Deps: []string{"a"}}}, nil)
		o := Decide(in)
		if got := started(o); satisfies != slices.Equal(got, []string{"b"}) || satisfies == hasKind(o, ActSkip) {
			t.Errorf("satisfies %v: started %v, actions %v", satisfies, got, kinds(o.Actions))
		}
	}
}

// Decide's side of a revision a turn reports (Q2 = B): fixes apply at once (via work) against the blockers open before
// the turn; a scope change waits for the owner as flow_plan_change; a stale base revision sends the step back.
func TestDecideDelta(t *testing.T) {
	report := func(ops []PlanOp, base int) Output {
		s := pbInFlight("fix", "impl")
		s.State.Plan = &PlanState{Rev: 1}
		s.State.Fingerprints = map[string]Fingerprint{"review/F1": {Open: true}}
		f, sigs := pbReport(Result{Conclusion: ResAdvance, Summary: "s", Progress: Progress{Progressed: true},
			PlanDelta: &PlanDelta{BaseRev: base, Blob: "apa://blob/d", Reason: "fix F1"}}, Facts{Units: []UnitFact{{ID: "a", Title: "a", State: UnitDone, Seq: 1}}})
		f.Turn.Delta = ops
		return Decide(Input{Flow: "f", Now: now, Spec: s, Phase: domain.PhaseOpen, Signals: sigs, Facts: f})
	}
	// The turn itself closes review/F1 (it is not among its findings): the fix still counts it as open.
	o := report([]PlanOp{{Op: OpAddUnit, PlanUnit: PlanUnit{ID: "fx", Title: "fix"}, Purpose: PurposeFix, FixOf: []string{"review/F1"}}}, 1)
	i := slices.IndexFunc(o.Actions, func(a Action) bool { return a.Kind == ActAmend })
	if i < 0 || o.Spec.State.Plan.Rev != 2 || o.Actions[i].Params["via"] != ViaWork || o.Actions[i].Params["by"] != "x-impl" || o.Spec.State.Asked != nil {
		t.Fatalf("fix: actions %v plan %+v asked %+v", kinds(o.Actions), o.Spec.State.Plan, o.Spec.State.Asked)
	}
	o = report([]PlanOp{{Op: OpAddUnit, PlanUnit: PlanUnit{ID: "s", Title: "new"}, Purpose: PurposeScope}}, 1)
	q := o.Spec.State.Asked
	if hasKind(o, ActAmend) || o.Spec.State.Plan.Rev != 1 || o.Spec.State.Plan.Change == nil || q == nil || q.Code != domain.AskFlowPlanChange ||
		q.Params["by"] != "x-impl" || q.Params["delta_blob"] != "apa://blob/d" || q.Params["ops"] != "add_unit:s(scope)" || o.Phase != domain.PhaseNeedsInput {
		t.Fatalf("scope: actions %v plan %+v asked %+v phase %s", kinds(o.Actions), o.Spec.State.Plan, q, o.Phase)
	}
	o = report([]PlanOp{{Op: OpAbandon, Unit: "a"}}, 0)
	if st := o.Spec.State; hasKind(o, ActAmend) || st.Again["fix"] != 1 || len(st.Gates) != 1 || !strings.HasPrefix(st.Gates[0], FindingPlanInvalid+ReasonPlanRevChanged) {
		t.Fatalf("stale: again %v gates %v", st.Again, st.Gates)
	}
}

// The owner's answer to flow_plan_change: apply checks again and applies via owner, or leaves plan_stale when the plan
// moved on; decline applies nothing. Either way the flow is back at its expand step and the generation stays.
func TestPlanChangeAnswer(t *testing.T) {
	answer := func(choice string, rev int) Output {
		s := pbSpec("units")
		s.State.Plan = &PlanState{Rev: rev, Change: &PlanChange{Blob: "apa://blob/d", BaseRev: 1, By: "x-impl", Ops: "add_unit:s(scope)"}}
		s.State.Wait = &WaitState{Kind: WaitUnits, Since: now, Ref: "units"}
		s.State.Asked = &Pending{Origin: FromPlan, Code: domain.AskFlowPlanChange}
		f := pbFacts(Facts{Units: []UnitFact{{ID: "a", Item: "ia", Title: "a", State: UnitRunning, Seq: 1}},
			Change: []PlanOp{{Op: OpAddUnit, PlanUnit: PlanUnit{ID: "s", Title: "new"}, Purpose: PurposeScope}}})
		return Decide(Input{Flow: "f", Now: now, Spec: s, Phase: domain.PhaseNeedsInput, Facts: f,
			Signals: []Signal{{Kind: SigAnswered, Ev: 42, Detail: map[string]string{"choice": choice, "text": "why"}}}})
	}
	o := answer(ChoiceApply, 1)
	i := slices.IndexFunc(o.Actions, func(a Action) bool { return a.Kind == ActAmend })
	if i < 0 || o.Actions[i].Params["via"] != ViaOwner || o.Actions[i].Params["decision"] != "42" || o.Spec.State.Plan.Rev != 2 || o.Spec.State.Plan.Change != nil ||
		!slices.Equal(started(o), []string{"s"}) || o.Spec.State.Gen != 1 || o.Phase != domain.PhaseWaiting {
		t.Fatalf("apply: actions %v plan %+v started %v gen %d phase %s", kinds(o.Actions), o.Spec.State.Plan, started(o), o.Spec.State.Gen, o.Phase)
	}
	for choice, mark := range map[string]string{ChoiceApply: MarkPlanStale, ChoiceDecline: MarkPlanDeclined} {
		rev := 1
		if choice == ChoiceApply {
			rev = 2 // the plan moved on while the question waited
		}
		o = answer(choice, rev)
		d := o.Spec.State.Decided
		if hasKind(o, ActAmend) || o.Spec.State.Plan.Rev != rev || o.Spec.State.Plan.Change != nil || len(d) != 1 || d[0].Choice != mark || d[0].Text != "why" ||
			o.Phase != domain.PhaseWaiting {
			t.Fatalf("%s: actions %v plan %+v decided %+v phase %s", choice, kinds(o.Actions), o.Spec.State.Plan, d, o.Phase)
		}
	}
}

// flow.amend end to end: an Agent's scope change waits for the owner (person-only), the owner's answer applies it and
// the new unit starts; the owner's own revision applies at once; a stale base revision is refused; a declined change
// leaves the plan as it was; the projection matches the event fold throughout.
func TestAmendLedger(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "orders v2")
	e.startPlaybook(y, "plan-units")
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "schema"}, {ID: "u2", Title: "api", Deps: []string{"u1"}}})})
	add := func(id string) map[string]any {
		return map[string]any{"op": OpAddUnit, "contract": testContract, "id": id, "title": id, "brief": "the " + id, "purpose": PurposeScope, "deps": []string{"u1"}}
	}
	var out struct {
		Routed, Question string
		Rev              int
		Via              string
	}
	_ = json.Unmarshal(e.must(mainAgent, "flow.amend", map[string]any{"id": y, "base_rev": 1, "ops": []any{map[string]any{"op": OpAddUnit, "contract": testContract, "id": "u3", "title": "ui",
		"brief": "the ui", "purpose": PurposeScope}}, "reason": "the ui was missed"}), &out)
	e.sync()
	it := e.item(y)
	if out.Routed != "asked" || out.Question != y || it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Code != domain.AskFlowPlanChange || len(e.units(y)) != 2 {
		t.Fatalf("scope change by an Agent: answered %+v, flow %s ask %+v", out, it.Phase, it.Ask)
	}
	if _, err := e.do(command.Trusted{Actor: mainAgent.Actor, Level: mainAgent.Level}, "decision.answer", map[string]any{"id": y, "choice": ChoiceApply}); exitOf(err) != domain.ExitTierClosed {
		t.Fatalf("an Agent without decide answers flow_plan_change: %v", err)
	}
	if _, err := e.do(mainAgent, "flow.amend", map[string]any{"id": y, "base_rev": 1, "ops": []any{add("u9")}}); reasonOf(err) != ReasonPlanRevChanged {
		t.Fatalf("a revision while one waits for the owner: %v", err)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": y, "choice": ChoiceApply})
	e.sync()
	u3 := e.unit(y, "u3")
	if sp := e.spec(y); sp.State.Plan.Rev != 2 || sp.State.Plan.Change != nil || u3.State != UnitRunning || e.item(u3.Item).Body != "the ui" || e.count(domain.EvFlowPlanAmended, y) != 1 {
		t.Fatalf("applied: plan %+v u3 %+v", sp.State.Plan, u3)
	}
	if spec, _ := unitSpecOf(e.item(u3.Item)); spec.Rev != 2 || spec.Seq != 3 {
		t.Fatalf("u3 spec.unit %+v", spec)
	}

	if _, err := e.do(ownerID, "flow.amend", map[string]any{"id": y, "base_rev": 1, "ops": []any{add("u4")}}); reasonOf(err) != ReasonPlanRevChanged {
		t.Fatalf("stale base_rev: %v", err)
	}
	if _, err := e.do(ownerID, "flow.amend", map[string]any{"id": y, "base_rev": 2, "ops": []any{map[string]any{"op": OpAbandon, "unit": "u1"}}}); reasonOf(err) != ReasonAmendInvalid {
		t.Fatalf("abandoning a running unit: %v", err)
	}
	_ = json.Unmarshal(e.must(ownerID, "flow.amend", map[string]any{"id": y, "base_rev": 2, "ops": []any{
		map[string]any{"op": OpAbandon, "unit": "u2", "satisfies_dependents": true}, add("u4"), map[string]any{"op": OpAddDep, "from": "u4", "to": "u3"}}}), &out)
	e.sync()
	if u2 := e.unit(y, "u2"); out.Rev != 3 || out.Via != ViaOwner || u2.State != UnitDropped || !u2.Satisfies || e.unit(y, "u4").State != UnitPending ||
		!slices.Equal(e.unit(y, "u3").Deps, []string{"u4"}) {
		t.Fatalf("the owner's revision: answered %+v u2 %+v u3 %+v", out, u2, e.unit(y, "u3"))
	}

	e.must(mainAgent, "flow.amend", map[string]any{"id": y, "base_rev": 3, "ops": []any{map[string]any{"op": OpHold, "unit": "u4", "held": true}}})
	e.sync()
	e.must(ownerID, "decision.answer", map[string]any{"id": y, "choice": ChoiceDecline, "text": "keep it"})
	e.sync()
	sp := e.spec(y)
	if sp.State.Plan.Rev != 3 || sp.State.Plan.Change != nil || e.unit(y, "u4").Held || e.item(y).Phase == domain.PhaseNeedsInput ||
		!slices.ContainsFunc(sp.State.Decided, func(d Decided) bool { return d.Choice == MarkPlanDeclined && d.Text == "keep it" }) {
		t.Fatalf("declined: plan %+v decided %+v phase %s", sp.State.Plan, sp.State.Decided, e.item(y).Phase)
	}
	e.guaranteed(y)
	e.verify()
}

// flow.report: plan_delta shares the 2 MB attachment budget with plan, cannot name a blob itself, and has a closed op set.
func TestReportDeltaContract(t *testing.T) {
	head := `{"conclusion":"advance","summary":"s","progress":{"progressed":true},`
	for _, c := range []struct{ name, raw, want string }{
		{"forged blob", head + `"plan_delta":{"base_rev":1,"blob":"apa://blob/x"}}`, "base_rev, ops and reason only"},
		{"unknown op", head + `"plan_delta":{"base_rev":1,"ops":[{"op":"edit_unit","unit":"a"}]}}`, "edit_unit"},
		{"no ops and no reason", head + `"plan_delta":{"base_rev":1}}`, "needs a reason"},
		{"over 2 MB with the plan", head + `"plan":{"units":[{"id":"a","title":"` + strings.Repeat("x", MaxAttachBytes/2) + `"}]},` +
			`"plan_delta":{"base_rev":1,"ops":[{"op":"add_unit","id":"b","title":"` + strings.Repeat("x", MaxAttachBytes/2) + `"}]}}`, "2 MB"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := CheckResult(json.RawMessage(c.raw))
			de, ok := err.(*domain.Error)
			if !ok || de.Reason != "result_invalid" || !strings.Contains(de.Why, c.want) {
				t.Fatalf("err %v", err)
			}
		})
	}
}

func reasonOf(err error) string {
	if de, ok := err.(*domain.Error); ok {
		return de.Reason
	}
	return ""
}

// B-1: new units are created upstream first, whatever order the batch lists them in, so a new unit's dependency on
// another new unit is its blocks relation (none from an empty id) and it waits for it. B-3: a repo the project does not
// have is refused, not resolved to the first one.
func TestAmendNewUnitsUpstreamFirst(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "reverse order")
	e.startPlaybook(y, "plan-units")
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "root"}})})
	scope := func(id string, deps ...string) map[string]any {
		return map[string]any{"op": OpAddUnit, "contract": testContract, "id": id, "title": id, "purpose": PurposeScope, "deps": deps}
	}
	if _, err := e.do(ownerID, "flow.amend", map[string]any{"id": y, "base_rev": 1, "ops": []any{map[string]any{"op": OpAddUnit, "contract": testContract, "id": "ux", "title": "x",
		"purpose": PurposeScope, "repo": "github.com/elsewhere/not-in-project"}}}); reasonOf(err) != ReasonAmendInvalid || !strings.Contains(err.Error(), "plan_invalid:repo") {
		t.Fatalf("a repo the project does not have: %v", err)
	}
	e.must(ownerID, "flow.amend", map[string]any{"id": y, "base_rev": 1, "ops": []any{scope("u4", "u3"), scope("u3")}})
	e.sync()
	e.must(ownerID, "flow.amend", map[string]any{"id": y, "base_rev": 2, "ops": []any{scope("u6"), scope("u5"), map[string]any{"op": OpAddDep, "from": "u5", "to": "u6"}}})
	e.sync()
	for down, up := range map[string]string{"u4": "u3", "u6": "u5"} {
		if d, u := e.unit(y, down), e.unit(y, up); !slices.Equal(d.Deps, []string{up}) || d.State != UnitPending || u.State != UnitRunning {
			t.Fatalf("%s after %s: %+v, %+v", down, up, d, u)
		}
	}
	var empty int64
	e.update(func(tx *store.Tx) error {
		r, err := tx.Query(`SELECT count(*) FROM item_relations WHERE from_id = '' OR to_id = ''`)
		if err != nil {
			return err
		}
		defer r.Close()
		r.Next()
		return r.Scan(&empty)
	})
	if empty != 0 {
		t.Fatalf("%d relations with an empty end", empty)
	}
	e.guaranteed(y)
	e.verify()
}

// B-2: abandoning a skipped unit with satisfies_dependents records it abandoned, so a unit that depends on it starts.
func TestAbandonSkippedUnit(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "abandon skipped")
	e.startPlaybook(y, "plan-units")
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "u1", Held: true}, {ID: "u2", Title: "u2", Deps: []string{"u1"}},
		{ID: "u3", Title: "u3"}})})
	e.must(ownerID, "flow.amend", map[string]any{"id": y, "base_rev": 1, "ops": []any{map[string]any{"op": OpAbandon, "unit": "u1"}}})
	e.sync()
	if u2 := e.unit(y, "u2"); u2.State != UnitSkipped {
		t.Fatalf("u2 %+v, want skipped", u2)
	}
	e.must(ownerID, "flow.amend", map[string]any{"id": y, "base_rev": 2, "ops": []any{map[string]any{"op": OpAbandon, "unit": "u2", "satisfies_dependents": true},
		map[string]any{"op": OpAddUnit, "contract": testContract, "id": "u4", "title": "u4", "purpose": PurposeScope, "deps": []string{"u2"}}}})
	e.sync()
	u2, u4 := e.unit(y, "u2"), e.unit(y, "u4")
	if spec, _ := unitSpecOf(e.item(u2.Item)); u2.State != UnitDropped || !u2.Satisfies || spec.Dropped != DroppedAbandoned || u4.State != UnitRunning {
		t.Fatalf("u2 %+v (spec %+v), u4 %+v", u2, spec, u4)
	}
	e.verify()
}

// B-5: replaying a revision whose dependency is already there still applies the ops after it and records
// flow.plan_amended.
func TestApplyDeltaReplayedDep(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "replayed dep")
	e.startPlaybook(y, "plan-units")
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "u1"}, {ID: "u2", Title: "u2", Deps: []string{"u1"}}})})
	dep := PlanOp{Op: OpAddDep, From: "u3", To: "u2"}
	e.must(ownerID, "flow.amend", map[string]any{"id": y, "base_rev": 1, "ops": []any{
		map[string]any{"op": OpAddUnit, "contract": testContract, "id": "u3", "title": "u3", "purpose": PurposeScope}, dep}})
	e.sync()
	after := e.units(y)
	if err := e.x.Register(command.Spec{Name: "test.apply_delta", Action: authz.ActionEditAnyItem, Group: authz.GroupOrganize,
		Object: func(*store.Tx, json.RawMessage) (authz.Object, error) { return authz.Object{ID: y}, nil },
		Apply: func(c *command.Ctx) (any, error) {
			it, err := items.Get(c.Tx, y)
			if err != nil {
				return nil, err
			}
			sp, _ := specOf(it)
			a := Action{Kind: ActAmend, Ops: []PlanOp{dep, {Op: OpHold, Unit: "u2", PlanUnit: PlanUnit{Held: true}}}, After: after,
				Params: map[string]string{"via": ViaOwner, "by": "owner"}}
			return nil, e.f.applyDelta(c, it, sp, a, nil, &unitIndex{flow: y})
		}}); err != nil {
		t.Fatal(err)
	}
	e.must(ownerID, "test.apply_delta", map[string]any{})
	if !e.unit(y, "u2").Held || e.count(domain.EvFlowPlanAmended, y) != 2 {
		t.Fatalf("u2 %+v, flow.plan_amended %d", e.unit(y, "u2"), e.count(domain.EvFlowPlanAmended, y))
	}
}

// B-4: a turn's revision with a fix and a scope change waits for the owner; apply checks the fix against the findings
// open when the revision was checked (the fix turn leaves the review's fingerprints to the next review). B-6c: a turn
// concluding done does not end the flow over a revision waiting for the owner.
func TestDeltaWaitingForOwner(t *testing.T) {
	fx := PlanOp{Op: OpAddUnit, PlanUnit: PlanUnit{ID: "fx", Title: "fix F1"}, Purpose: PurposeFix, FixOf: []string{"review/F1"}}
	sc := PlanOp{Op: OpAddUnit, PlanUnit: PlanUnit{ID: "sc", Title: "more"}, Purpose: PurposeScope}
	units := []UnitFact{{ID: "a", Title: "a", State: UnitDone, Seq: 1}}
	for _, conclusion := range []Conclusion{ResAdvance, ResDone} {
		s := pbInFlight("fix", "impl")
		s.Integration = ""
		s.State.Plan = &PlanState{Rev: 1}
		s.State.Fingerprints = map[string]Fingerprint{"review/F1": {Open: true}}
		f, sigs := pbReport(Result{Conclusion: conclusion, Summary: "s", Verification: "ok", Progress: Progress{Progressed: true},
			PlanDelta: &PlanDelta{BaseRev: 1, Blob: "apa://blob/d", Reason: "fix and more"}}, Facts{Units: units})
		f.Turn.Delta = []PlanOp{fx, sc}
		o := Decide(Input{Flow: "f", Now: now, Spec: s, Phase: domain.PhaseOpen, Signals: sigs, Facts: f})
		if q := o.Spec.State.Asked; o.Phase != domain.PhaseNeedsInput || q == nil || q.Code != domain.AskFlowPlanChange ||
			!slices.Equal(o.Spec.State.Plan.Change.Open, []string{"review/F1"}) || !o.Spec.State.Fingerprints["review/F1"].Open {
			t.Fatalf("%s: phase %s asked %+v plan %+v", conclusion, o.Phase, q, o.Spec.State.Plan)
		}
		o = Decide(Input{Flow: "f", Now: now, Spec: o.Spec, Phase: domain.PhaseNeedsInput, Facts: pbFacts(Facts{Units: units, Change: []PlanOp{fx, sc}}),
			Signals: []Signal{{Kind: SigAnswered, Ev: 99, Detail: map[string]string{"choice": ChoiceApply}}}})
		if i := slices.IndexFunc(o.Actions, func(a Action) bool { return a.Kind == ActAmend }); i < 0 || o.Actions[i].Params["via"] != ViaOwner ||
			o.Spec.State.Plan.Rev != 2 || len(o.Spec.State.Decided) != 0 {
			t.Fatalf("%s apply: actions %v plan %+v decided %+v", conclusion, kinds(o.Actions), o.Spec.State.Plan, o.Spec.State.Decided)
		}
	}
}

// B-6a: a revision waiting for the owner whose question was never put (the step that took it failed) leaves the flow
// without a wake guarantee though its units run; the scan asks it.
func TestPlanChangeGuarantee(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "missed step")
	e.startPlaybook(y, "plan-units")
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "running"}})})
	e.must(mainAgent, "flow.amend", map[string]any{"id": y, "base_rev": 1, "ops": []any{map[string]any{"op": OpAddUnit, "contract": testContract, "id": "u2", "title": "u2", "purpose": PurposeScope}}})
	e.update(func(tx *store.Tx) error { // Sync moved past the revision without stepping the flow
		head, err := eventlog.Head(tx)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE flow_cursor SET seq = ?`, head)
		return err
	})
	var missing []string
	e.update(func(tx *store.Tx) (err error) { missing, err = Missing(tx); return })
	if !slices.Contains(missing, y) {
		t.Fatalf("a revision not asked counts as guaranteed: missing %v", missing)
	}
	if err := e.f.Scan(bg); err != nil {
		t.Fatal(err)
	}
	if it := e.item(y); it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Code != domain.AskFlowPlanChange {
		t.Fatalf("after the scan: %s %+v", it.Phase, it.Ask)
	}
	e.guaranteed(y)
}

// B-6b: once the flow is past its expand step (acceptance, merge, the owner's review), nothing would start the units a
// revision adds: flow.amend is refused.
func TestAmendPastExpand(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "past expand")
	e.startPlaybook(y, "plan-units")
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "only"}})})
	e.must(ownerID, "flow.stop", map[string]any{"id": e.unit(y, "u1").Item})
	e.sync()
	if st := e.spec(y).State; st.Step != "accept" {
		t.Fatalf("step %s", st.Step)
	}
	if _, err := e.do(ownerID, "flow.amend", map[string]any{"id": y, "base_rev": 1, "ops": []any{
		map[string]any{"op": OpAddUnit, "contract": testContract, "id": "u2", "title": "late", "purpose": PurposeScope}}}); exitOf(err) != domain.ExitConflict {
		t.Fatalf("a revision past the expand step: %v", err)
	}
	if len(e.units(y)) != 1 || e.spec(y).State.Plan.Rev != 1 {
		t.Fatalf("units %+v plan %+v", e.units(y), e.spec(y).State.Plan)
	}
}
