package flow

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// The built-in design-plan playbook (flow 2.0.0) on the ledger: the design and acceptance artifacts pass their schemas
// and checks, the reviews answer the seven dimensions and the per-flow obligations, the plan's claims hold the expand
// checks, the plan draft is in the plan_review and confirm briefs, confirm asks the owner, a unit's turns carry its scope
// and contract, a unit goes through unit-delivery, final acceptance reports every flow, and the integrator merges.
func TestDesignPlanPlaybook(t *testing.T) {
	e, proj := deliveryEnv(t)
	e.must(ownerID, "project.automation", map[string]any{"id": proj, "autonomy": map[string]string{"deploy": "owner"},
		"role_executor": map[string]string{"planner": "planner", "plan_reviewer": "rev", "acceptor": "ops", "implementer": "impl",
			"verifier": "rev", "reviewer": "rev", "integrator": "ops"}})
	y := e.projectItem(proj, "orders v3")
	e.startPlaybook(y, "design-plan")

	design := "---\nproblem: orders lose their id\nnon_goals: [billing]\nmodules: [orders]\ncontracts: [POST /orders]\n" +
		"registries: [{id: routes, path: api/routes.go}]\ncompat: [old orders keep their ids]\n---\n# Design\n"
	e.play(y, "design", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "design_doc", Content: design}}})
	e.play(y, "design_review", Result{Conclusion: ResAdvance})
	acceptance := `{"flows":[{"id":"place","actions":[{"id":"submit","kind":"business","requirement_ids":["R1"]}]}],` +
		`"requirements":[{"id":"R1","class":"action","reason":"r"},{"id":"T1","class":"technical","reason":"r"}]}`
	e.play(y, "acceptance", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "acceptance_doc", Content: acceptance}}})

	// A decompose turn that reports no plan does not pass plan_ready: the step runs again with the kernel finding.
	e.play(y, "decompose", Result{Conclusion: ResAdvance})
	if tn := e.current(y); tn.Step != "decompose" || !strings.Contains(e.item(tn.ID).Body, "gate:"+"plan_ready") {
		t.Fatalf("decompose without a plan: step %s\n%s", tn.Step, e.item(tn.ID).Body)
	}

	// A plan that leaves the technical requirement unclaimed does not hold the expand checks.
	claims := []Claim{{Kind: "flow", ID: "place"}, {Kind: "action", ID: "submit"}, {Kind: "registry", ID: "routes"}}
	e.play(y, "decompose", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "api", Claims: claims}})})
	if st := e.spec(y).State; st.Step != "decompose" || st.Plan != nil {
		t.Fatalf("a plan missing a claim was taken: step %s plan %+v", st.Step, st.Plan)
	}
	claims = append(claims, Claim{Kind: "requirement", ID: "T1"})
	contract := json.RawMessage(`{"objective":"keep order ids stable","source_of_truth":[],"non_goals":[],"verification_notes":"v"}`)
	e.play(y, "decompose", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{{ID: "u1", Title: "api", Claims: claims,
		Scope: []string{"kernel/orders"}, Contract: contract}})})
	hasPlan := func(step, body string) {
		t.Helper()
		for _, want := range []string{"u1", "scope: kernel/orders", "claims: flow:place", "keep order ids stable"} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s brief lacks %q:\n%s", step, want, body)
			}
		}
	}
	hasPlan("plan_review", e.item(e.current(y).ID).Body)
	pr := e.play(y, "plan_review", Result{Conclusion: ResAdvance})
	e.view(func(tx *store.Tx) error { // the seven dimensions and runtime:entrypoints, then one obligation per acceptance flow
		v, err := e.f.TurnObligations(tx, pr.ID)
		if n := len(v.Obligations); err == nil && (n != 9 || v.Obligations[6].ID != "dimension:norms" || v.Obligations[7].ID != "runtime:entrypoints" || v.Obligations[8].ID != "flow:place" || v.Verdict == nil || !v.Verdict.Met) {
			t.Fatalf("plan review obligations %+v verdict %+v", v.Obligations, v.Verdict)
		}
		return err
	})
	hasPlan("confirm", e.item(e.current(y).ID).Body)
	// confirm puts the plan to the owner; once answered, the confirm step runs again with the decision and advances.
	e.play(y, "confirm", Result{Conclusion: ResDecide, Decision: &Decision{Class: domain.ClassAcceptProposal, Question: "start on the plan?",
		Options: []domain.AskOption{{ID: "go", Label: "start"}, {ID: "redo", Label: "split again"}}}})
	if it := e.item(y); it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Code != domain.AskFlowDecision {
		t.Fatalf("confirm did not ask the owner: %s %+v", it.Phase, it.Ask)
	}
	e.must(ownerID, "decision.answer", map[string]any{"id": y, "choice": "go"})
	e.sync()
	e.play(y, "confirm", Result{Conclusion: ResAdvance})

	u1 := e.unit(y, "u1").Item
	if body := e.item(e.current(u1).ID).Body; !strings.Contains(body, "scope: kernel/orders") || !strings.Contains(body, `"objective":"keep order ids stable"`) {
		t.Fatalf("the implement brief lacks the unit's scope and contract:\n%s", body)
	}
	e.play(u1, "implement", Result{Conclusion: ResAdvance, Change: smallChange, Verification: "ok"})
	e.play(u1, "verify", Result{Conclusion: ResAdvance, Verification: "ci:test=pass@abc1234"})
	e.play(u1, "review", Result{Conclusion: ResAdvance})
	e.play(u1, "integrate", Result{Conclusion: ResAdvance, Verification: "merged"})

	report, _ := json.Marshal(map[string]any{"flows": []map[string]string{{"id": "place", "status": "pass", "evidence": "placed an order"}}})
	e.play(y, "final_accept", Result{Conclusion: ResAdvance, Verification: "walked through",
		Artifacts: []Artifact{{Kind: "acceptance_report", Content: string(report)}}})
	e.play(y, "merge", Result{Conclusion: ResAdvance, Verification: "merged"})
	if w := e.spec(y).State.Wait; w == nil || w.Kind != WaitTrain {
		t.Fatalf("not on the train: %+v", w)
	}
	e.guaranteed(y)
	e.verify()
}

// doc-plan's intake turn lists every design source related to the flow item as basis and takes the design_doc it
// reports; with no source related it reports fail and the flow is handed back.
func TestDocPlanIntake(t *testing.T) {
	e, proj := deliveryEnv(t)
	if err := materials.RegisterWith(e.x, packMaterialSource{e.f.o.Packs}); err != nil { // material.commit for the sources
		t.Fatal(err)
	}
	e.must(ownerID, "project.automation", map[string]any{"id": proj, "role_executor": map[string]string{"planner": "planner",
		"plan_reviewer": "rev", "acceptor": "ops", "integrator": "ops", "implementer": "impl", "verifier": "rev", "reviewer": "rev2"}})

	bare := e.projectItem(proj, "no sources")
	e.startPlaybook(bare, "doc-plan")
	e.play(bare, "intake", Result{Conclusion: ResFail, Summary: "no design source is related"})
	if it := e.item(bare); it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Code != domain.AskFlowStepFailed {
		t.Fatalf("intake without sources not handed back: %s %+v", it.Phase, it.Ask)
	}

	y := e.projectItem(proj, "orders v3")
	var ids []string
	for _, title := range []string{"api design", "storage design"} {
		var m materials.Result
		_ = json.Unmarshal(e.must(ownerID, "material.commit", map[string]any{"project": proj, "kind": "design_source", "title": title,
			"content": "# " + title + "\n", "reason": "final"}), &m)
		e.must(ownerID, "item.relate", map[string]any{"from": y, "to": m.Material, "type": domain.RelBasis, "reason": "design source"})
		ids = append(ids, m.Material)
	}
	e.startPlaybook(y, "doc-plan")
	if body := e.item(e.current(y).ID).Body; !strings.Contains(body, ids[0]) || !strings.Contains(body, ids[1]) {
		t.Fatalf("the intake brief lacks a design source %v:\n%s", ids, body)
	}
	design := "---\nproblem: orders lose their id\nnon_goals: []\nmodules: [orders]\ncontracts: []\nregistries: []\ncompat: []\n---\n# Design\n"
	e.play(y, "intake", Result{Conclusion: ResAdvance, Artifacts: []Artifact{{Kind: "design_doc", Content: design}}})
	if tn := e.current(y); tn.Step != "acceptance" {
		t.Fatalf("intake did not advance: step %s", tn.Step)
	}
	e.guaranteed(y)
	e.verify()
}
