package flow

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func stub(id, status string) Finding {
	return Finding{ID: id, Severity: "important", Status: status, Stub: true, Evidence: "returns a fixed value", Anchors: []string{"cmd/app/main.go:wire"}}
}

// A stub debt a unit registers blocks the final acceptance (stubs_clear) and sends the flow to its increment turn, which
// names it stub:<id>@<unit>; a fix unit with fix_of stub:<id> applies without the owner, reports the stub fixed, and the
// acceptance passes.
func TestStubDebtBlocksUntilWired(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "orders")
	e.startPlaybook(y, "plan-units")
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "api"}})})
	u1 := e.unit(y, "u1").Item
	e.play(u1, "implement", Result{Conclusion: ResAdvance, Change: smallChange, Findings: []Finding{stub("wire", "open")}})
	e.play(u1, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	e.play(u1, "review", Result{Conclusion: ResAdvance})
	e.play(u1, "integrate", Result{Conclusion: ResAdvance, Verification: "merged"})
	if s := e.unit(y, "u1").Stubs["wire"]; !s.Open {
		t.Fatalf("u1 did not record its stub debt: %+v", e.unit(y, "u1").Stubs)
	}

	e.play(y, "accept", Result{Conclusion: ResAdvance, Verification: "walked through"})
	inc := e.current(y)
	if inc.Step != "increment" || !strings.Contains(e.item(inc.ID).Body, FixOfStubPrefix+"wire@u1") {
		t.Fatalf("an open stub debt passed the acceptance: step %s\n%s", inc.Step, e.item(inc.ID).Body)
	}
	e.play(y, "increment", Result{Conclusion: ResAdvance, PlanDelta: &PlanDelta{BaseRev: 1, Reason: "wire the api", Ops: []PlanOp{
		{Op: OpAddUnit, PlanUnit: PlanUnit{ID: "wire", Title: "wire the api", Deps: []string{"u1"}, Contract: testContract}, Purpose: PurposeFix,
			FixOf: []string{FixOfStubPrefix + "wire"}}}}})
	if sp := e.spec(y); sp.State.Plan.Rev != 2 || sp.State.Plan.Change != nil {
		t.Fatalf("the wiring unit did not apply at once: %+v", sp.State.Plan)
	}
	w := e.unit(y, "wire").Item
	e.tick(time.Second) // a later report than u1's
	e.play(w, "implement", Result{Conclusion: ResAdvance, Change: smallChange, Findings: []Finding{stub("wire", "fixed")}})
	e.play(w, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	e.play(w, "review", Result{Conclusion: ResAdvance})
	e.play(w, "integrate", Result{Conclusion: ResAdvance, Verification: "merged"})
	e.play(y, "accept", Result{Conclusion: ResAdvance, Verification: "walked through"})
	if st := e.spec(y).State; st.Step != "merge" {
		t.Fatalf("the wired flow did not pass the acceptance: step %s gates %v", st.Step, st.Gates)
	}
	e.guaranteed(y)
	e.verify()
}

// A flow pinned before stubs_clear existed (its graph has no such gate) goes on with a stub debt open: the new gate
// holds only for flows started on the pack that declares it.
func TestStubDebtPinnedGraphUnaffected(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "orders")
	e.startPlaybook(y, "plan-units")
	e.update(func(tx *store.Tx) error { // as pinned by an older pack: no stubs_clear anywhere
		e.writeItem(tx, y, func(it *domain.Item) {
			sp, _ := specOf(*it)
			for i := range sp.Graph.Steps {
				sp.Graph.Steps[i].Pass = slices.DeleteFunc(sp.Graph.Steps[i].Pass, func(g string) bool { return g == packs.GateStubsClear })
			}
			it.Spec, _ = withSpec(it.Spec, "flow", sp)
		})
		return nil
	})
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "api"}})})
	u1 := e.unit(y, "u1").Item
	e.play(u1, "implement", Result{Conclusion: ResAdvance, Change: smallChange, Findings: []Finding{stub("wire", "open")}})
	e.play(u1, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	e.play(u1, "review", Result{Conclusion: ResAdvance})
	e.play(u1, "integrate", Result{Conclusion: ResAdvance, Verification: "merged"})
	e.play(y, "accept", Result{Conclusion: ResAdvance, Verification: "walked through"})
	if st := e.spec(y).State; st.Step != "merge" {
		t.Fatalf("a pinned flow was held by the new gate: step %s gates %v", st.Step, st.Gates)
	}
}

// The latest report of a stub id wins across the flow and its done units; a unit that did not get done does not count.
func TestOpenStubsLatestReportWins(t *testing.T) {
	d := &decider{in: Input{Now: time.Unix(10, 0), Facts: Facts{Units: []UnitFact{
		{ID: "a", State: UnitDone, Stubs: map[string]StubDebt{"x": {Open: true, At: 1}, "y": {Open: true, At: 1}}},
		{ID: "b", State: UnitDone, Stubs: map[string]StubDebt{"x": {At: 2}}},
		{ID: "c", State: UnitDropped, Stubs: map[string]StubDebt{"y": {At: 3}, "z": {Open: true, At: 3}}},
	}}}}
	d.s.State = State{Stubs: map[string]StubDebt{"y": {Open: true, At: 1}}}
	if got := d.openStubs(nil); len(got) != 1 || got["y"] != "a" && got["y"] != "" {
		t.Fatalf("open stubs %v, want only y", got)
	}
	if got := d.openStubs(&Result{Findings: []Finding{stub("y", "fixed")}}); len(got) != 0 {
		t.Fatalf("a result reporting y fixed left %v open", got)
	}
	if f := stubsFinding(map[string]string{"y": "a", "q": ""}); f != "gate:stubs_clear (open: stub:q, stub:y@a)" {
		t.Fatalf("finding %q", f)
	}
}

// flow.report refuses a stub debt without anchors, with an upstream, or past MaxStubs debts in one flow.
func TestStubDebtReportChecks(t *testing.T) {
	for _, f := range []Finding{
		{ID: "s", Severity: "important", Status: "open", Stub: true},
		{ID: "s", Severity: "important", Status: "open", Stub: true, Upstream: "u1", Anchors: []string{"a"}},
		{ID: "has space", Severity: "important", Status: "open", Stub: true, Anchors: []string{"a"}},
	} {
		if errs := checkFields(Result{Conclusion: ResAdvance, Summary: "s", Findings: []Finding{f}}); len(errs) == 0 {
			t.Errorf("stub %+v accepted", f)
		}
	}
	if errs := checkFields(Result{Conclusion: ResAdvance, Summary: "s", Findings: []Finding{stub("s", "open")}}); len(errs) != 0 {
		t.Errorf("a well-formed stub refused: %v", errs)
	}

	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "orders")
	e.startPlaybook(y, "change-delivery")
	var fs []Finding
	for i := range MaxStubs + 1 {
		fs = append(fs, stub(fmt.Sprintf("s%02d", i), "open"))
	}
	raw, _ := json.Marshal(Result{Conclusion: ResAdvance, Summary: "s", Progress: Progress{Progressed: true}, Findings: fs})
	if _, err := e.do(as(e.current(y).Executor), "flow.report", map[string]any{"id": e.current(y).ID, "result": json.RawMessage(raw)}); reasonOf(err) != "result_invalid" {
		t.Fatalf("%d stub debts in one flow: %v", MaxStubs+1, err)
	}
}

// change-delivery: a stub the implementer leaves sends the implement step back (a single change has no later unit to
// wire it); reported fixed, the change goes on.
func TestStubDebtChangeDelivery(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "orders")
	e.startPlaybook(y, "change-delivery")
	e.play(y, "implement", Result{Conclusion: ResAdvance, Change: smallChange, Verification: "ok", Findings: []Finding{stub("wire", "open")}})
	if tn := e.current(y); tn.Step != "implement" || !strings.Contains(e.item(tn.ID).Body, FixOfStubPrefix+"wire") {
		t.Fatalf("an open stub passed implement: step %s\n%s", tn.Step, e.item(tn.ID).Body)
	}
	e.tick(time.Second)
	e.play(y, "implement", Result{Conclusion: ResAdvance, Change: smallChange, Verification: "ok", Findings: []Finding{stub("wire", "fixed")}})
	if st := e.spec(y).State; st.Step == "implement" {
		t.Fatalf("the wired change did not go on: gates %v", st.Gates)
	}
}

// Runtime entry points (design-plan): an entry point the design_doc declares must be in the acceptance_doc, one unit
// must claim it as entrypoint (expand checks), and the plan review and final acceptance each derive one obligation per
// entry point, which the acceptance_report answers with a row (real start, doubles, evidence).
func TestEntrypointsDeriveObligations(t *testing.T) {
	e, proj := deliveryEnv(t)
	e.must(ownerID, "project.automation", map[string]any{"id": proj, "autonomy": map[string]string{"deploy": "owner"},
		"role_executor": map[string]string{"planner": "planner", "plan_reviewer": "rev", "acceptor": "ops", "implementer": "impl",
			"verifier": "rev", "reviewer": "rev", "integrator": "ops"}})
	y := e.projectItem(proj, "orders v3")
	e.startPlaybook(y, "design-plan")
	design := "---\nproblem: p\nnon_goals: []\nmodules: [orders]\ncontracts: []\nregistries: []\ncompat: []\nentrypoints: [server]\n---\n# Design\n"
	e.play(y, "design", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "design_doc", Content: design}}})
	e.play(y, "design_review", Result{Conclusion: ResAdvance})

	flows := `{"flows":[{"id":"place","actions":[{"id":"submit","kind":"step","requirement_ids":[]}]}],"requirements":[]`
	e.play(y, "acceptance", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "acceptance_doc", Content: flows + `}`}}})
	if tn := e.current(y); tn.Step != "acceptance" || !strings.Contains(e.item(tn.ID).Body, "design_doc:$.entrypoints[]") {
		t.Fatalf("an acceptance_doc without the design's entry point was taken: step %s\n%s", tn.Step, e.item(tn.ID).Body)
	}
	entry := `,"entrypoints":[{"id":"server","start":"go run ./cmd/server","wiring":["orders store"],"boundaries":["http"]}]}`
	e.play(y, "acceptance", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "acceptance_doc", Content: flows + entry}}})

	claims := []Claim{{Kind: "flow", ID: "place"}}
	e.play(y, "decompose", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "api", Claims: claims, Contract: testContract}})})
	if tn := e.current(y); tn.Step != "decompose" || e.spec(y).State.Plan != nil || !strings.Contains(e.item(tn.ID).Body, "kind=entrypoint") {
		t.Fatalf("a plan leaving the entry point unclaimed was taken: step %s\n%s", tn.Step, e.item(tn.ID).Body)
	}
	claims = append(claims, Claim{Kind: "entrypoint", ID: "server"})
	e.play(y, "decompose", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "api", Claims: claims, Contract: testContract}})})
	obligations := func(turn string) []string {
		var ids []string
		e.view(func(tx *store.Tx) error {
			v, err := e.f.TurnObligations(tx, turn)
			for _, o := range v.Obligations {
				ids = append(ids, o.ID)
			}
			return err
		})
		return ids
	}
	if ids := obligations(e.current(y).ID); !slices.Contains(ids, "runtime:entrypoints") || !slices.Contains(ids, "entrypoint:server") {
		t.Fatalf("plan review obligations %v", ids)
	}
	e.play(y, "plan_review", Result{Conclusion: ResAdvance})
	e.play(y, "confirm", Result{Conclusion: ResAdvance})
	e.deliver(e.unit(y, "u1").Item)

	if ids := obligations(e.current(y).ID); !slices.Equal(ids, []string{"runtime:stubs", "flow:place", "entrypoint:server"}) {
		t.Fatalf("final acceptance obligations %v", ids)
	}
	report := `{"flows":[{"id":"place","status":"pass","evidence":"placed an order"}],` +
		`"entrypoints":[{"id":"server","status":"pass","start":"go run ./cmd/server","doubles":["payment gateway"],"evidence":"smoke ok"}]}`
	e.play(y, "final_accept", Result{Conclusion: ResAdvance, Verification: "walked through", Artifacts: []Artifact{{Kind: "acceptance_report", Content: report}}})
	if st := e.spec(y).State; st.Step != "merge" {
		t.Fatalf("final acceptance did not pass: step %s gates %v", st.Step, st.Gates)
	}
	e.guaranteed(y)
}

// The acceptance_report must answer every declared entry point with a row; an acceptance_doc without entrypoints (as
// written before they existed) needs none.
func TestAcceptanceReportCoversEntrypoints(t *testing.T) {
	flowPk, _ := packFS(t)
	pk, ok := flowPk.MaterialKind("acceptance_report")
	if !ok {
		t.Fatal("no acceptance_report kind")
	}
	report := `{"flows":[{"id":"place","status":"pass","evidence":"e"}]}`
	for doc, wantOK := range map[string]bool{
		`{"flows":[{"id":"place","actions":[]}],"requirements":[]}`:                                                                               true,
		`{"flows":[{"id":"place","actions":[]}],"requirements":[],"entrypoints":[{"id":"server","start":"s","wiring":["w"],"boundaries":["b"]}]}`: false,
	} {
		var acc any
		_ = json.Unmarshal([]byte(doc), &acc)
		_, why, err := checkArtifact(pk, "acceptance_report", report, func(string) (any, string, error) { return acc, "", nil })
		if err != nil || (why == "") != wantOK {
			t.Errorf("acceptance_doc %s: why %q err %v", doc, why, err)
		}
	}
}

// flow.amend takes the same fixable set as the engine (openFixable): while the flow is at its units step, a fix unit
// whose fix_of names an open stub debt of a done unit (stub:<id>) applies at once.
func TestAmendFixesStubDebt(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "orders")
	e.startPlaybook(y, "plan-units")
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "api"}, {ID: "u2", Title: "ui", Deps: []string{"u1"}}})})
	u1 := e.unit(y, "u1").Item
	e.play(u1, "implement", Result{Conclusion: ResAdvance, Change: smallChange, Findings: []Finding{stub("wire", "open")}})
	e.play(u1, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	e.play(u1, "review", Result{Conclusion: ResAdvance})
	e.play(u1, "integrate", Result{Conclusion: ResAdvance, Verification: "merged"})
	if st := e.spec(y).State; st.Step != "units" {
		t.Fatalf("the flow left its units step: %s", st.Step)
	}
	e.must(mainAgent, "flow.amend", map[string]any{"id": y, "base_rev": 1, "reason": "wire the api", "ops": []any{map[string]any{"op": OpAddUnit,
		"contract": testContract, "id": "wire", "title": "wire the api", "deps": []string{"u1"}, "purpose": PurposeFix, "fix_of": []string{FixOfStubPrefix + "wire"}}}})
	if sp := e.spec(y); sp.State.Plan.Rev != 2 || sp.State.Plan.Change != nil || e.unit(y, "wire").Item == "" {
		t.Fatalf("the stub fix unit did not apply at once: %+v", sp.State.Plan)
	}
}

// change-delivery has no integration branch, so done ends it at once: the flow's requires carry stubs_clear, and a done
// with an open stub debt is reworked like a failed pass gate instead of ending the flow.
func TestStubDebtBlocksDone(t *testing.T) {
	e, proj := deliveryEnv(t)
	y := e.projectItem(proj, "orders")
	e.startPlaybook(y, "change-delivery")
	e.play(y, "implement", Result{Conclusion: ResDone, Change: smallChange, Verification: "ok", Findings: []Finding{stub("wire", "open")}})
	if tn := e.current(y); e.item(y).Phase == domain.PhaseDone || tn.Step != "implement" || !strings.Contains(e.item(tn.ID).Body, FixOfStubPrefix+"wire") {
		t.Fatalf("done with an open stub debt ended the flow: phase %s", e.item(y).Phase)
	}
}

// An unregistered placeholder a reviewer or the final acceptance finds is a plain open blocker (no stub: true): the unit
// review sends the unit to fix and passes once it is fixed; the final acceptance goes to the increment turn, whose fix
// unit names the finding (final_accept/<id>), and passes once the placeholder is wired.
func TestUnregisteredPlaceholderIsBlocker(t *testing.T) {
	e, proj := deliveryEnv(t)
	e.must(ownerID, "project.automation", map[string]any{"id": proj, "autonomy": map[string]string{"deploy": "owner"},
		"role_executor": map[string]string{"planner": "planner", "plan_reviewer": "rev", "acceptor": "ops", "implementer": "impl",
			"verifier": "rev", "reviewer": "rev", "integrator": "ops"}})
	y := e.projectItem(proj, "orders v3")
	e.startPlaybook(y, "design-plan")
	e.play(y, "design", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "design_doc", Content: "---\nproblem: p\nnon_goals: []\nmodules: [orders]\ncontracts: []\nregistries: []\ncompat: []\n---\n# Design\n"}}})
	e.play(y, "design_review", Result{Conclusion: ResAdvance})
	e.play(y, "acceptance", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "acceptance_doc",
		Content: `{"flows":[{"id":"place","actions":[{"id":"submit","kind":"step","requirement_ids":[]}]}],"requirements":[]}`}}})
	e.play(y, "decompose", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "api", Claims: []Claim{{Kind: "flow", ID: "place"}}, Contract: testContract}})})
	e.play(y, "plan_review", Result{Conclusion: ResAdvance})
	e.play(y, "confirm", Result{Conclusion: ResAdvance})

	placeholder := func(status string) Finding {
		return Finding{ID: "hardcoded-store", Severity: "blocker", Status: status, Evidence: "main.go wires a fixed in-memory store"}
	}
	u1 := e.unit(y, "u1").Item
	e.play(u1, "implement", Result{Conclusion: ResAdvance, Change: smallChange})
	e.play(u1, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	e.play(u1, "review", Result{Conclusion: ResAgain, Findings: []Finding{placeholder("open")}})
	e.play(u1, "fix", Result{Conclusion: ResAdvance, Change: smallChange})
	e.play(u1, "verify", Result{Conclusion: ResAdvance, Verification: "ok"})
	e.play(u1, "review", Result{Conclusion: ResAdvance, Findings: []Finding{placeholder("fixed")}})
	e.play(u1, "integrate", Result{Conclusion: ResAdvance, Verification: "merged"})

	report := `{"flows":[{"id":"place","status":"pass","evidence":"placed an order"}]}`
	e.play(y, "final_accept", Result{Conclusion: ResAgain, Findings: []Finding{placeholder("open")}})
	e.play(y, "increment", Result{Conclusion: ResAdvance, PlanDelta: &PlanDelta{BaseRev: 1, Reason: "wire the store", Ops: []PlanOp{
		{Op: OpAddUnit, PlanUnit: PlanUnit{ID: "wire", Title: "wire the store", Deps: []string{"u1"}, Contract: testContract}, Purpose: PurposeFix,
			FixOf: []string{"final_accept/hardcoded-store"}}}}})
	e.deliver(e.unit(y, "wire").Item)
	e.play(y, "final_accept", Result{Conclusion: ResAdvance, Verification: "walked through", Findings: []Finding{placeholder("fixed")},
		Artifacts: []Artifact{{Kind: "acceptance_report", Content: report}}})
	if st := e.spec(y).State; st.Step != "merge" || len(st.Stubs) != 0 {
		t.Fatalf("the wired flow did not pass the acceptance: step %s gates %v stubs %v\n%s", st.Step, st.Gates, st.Stubs, e.item(e.current(y).ID).Body)
	}
}
